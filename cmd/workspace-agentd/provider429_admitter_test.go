// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// provider429_admitter_test.go — the opencode BOARD-path provider-429
// pins (2026-12-13 incident, tsk-regal-rodeo-pricks). The opencode leg's
// board turns are driven by opencodeAdmitter (its own Basic-auth POST,
// NOT the API-side adapter's Send), so the bridge's first line of
// defense rides the admission itself: the V1 POST returns the assistant
// message SYNCHRONOUSLY, the message-level provider error carries the
// verbatim gateway text, and a 429 with retry semantics is waited out
// and the IDENTICAL body re-POSTed — same messageID: the pinned
// harness's keyed upsert makes the re-POST idempotent (no duplicate
// user message, no new delivery key, no charter re-entry).
//
// Class table parity: the SAME classes the adapter legs pin
// (pkg/agent/provider429_test.go, pi/opencode provider429_pins_test.go)
// through the ONE classifier.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// ocAdmitCapacity429 mirrors the incident's verbatim gateway text (the
// classifier's anchor — byte-identical to the adapter legs' pins).
const ocAdmitCapacity429 = `429 "No deployments available for selected model, Try again in 300 seconds. Passed model=glm-5.3-flash"`

// admit429Harness is a scripted opencode V1 message surface: the POST
// /session/{id}/message answers a sequence of canned responses.
type admit429Harness struct {
	server *httptest.Server
	mu     sync.Mutex
	posts  []string // observed request bodies, in order
	reply  func(n int) (int, string)
}

func newAdmit429Harness(t *testing.T, reply func(n int) (int, string)) *admit429Harness {
	t.Helper()
	h := &admit429Harness{reply: reply}
	mux := http.NewServeMux()
	mux.HandleFunc("/session/ses_429/message", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		h.mu.Lock()
		h.posts = append(h.posts, string(body))
		n := len(h.posts)
		h.mu.Unlock()
		status, out := h.reply(n)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(out))
	})
	h.server = httptest.NewServer(mux)
	t.Cleanup(h.server.Close)
	return h
}

func admit429ErrWire(id, verbatim string) string {
	return `{"info":{"role":"assistant","id":"` + id + `","sessionID":"ses_429"},"parts":[],"error":{"code":"provider_error","message":` + ocJSONStr(verbatim) + `}}`
}

func admit429OKWire(id string) string {
	return `{"info":{"role":"assistant","id":"` + id + `","sessionID":"ses_429"},"parts":[{"type":"text","text":"the real answer"}]}`
}

func ocJSONStr(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// fake429Policy records waits, never waits them.
func fake429Policy(max int) (*agent.Provider429Policy, *[]time.Duration) {
	waits := &[]time.Duration{}
	return &agent.Provider429Policy{
		MaxAttempts: max,
		BackoffBase: 2 * time.Second,
		BackoffCap:  60 * time.Second,
		Sleep: func(ctx context.Context, d time.Duration) error {
			*waits = append(*waits, d)
			return nil
		},
	}, waits
}

// TestOpencodeAdmit_Provider429RetryLands: a 429-with-Retry-After on
// the first attempt followed by success — the SAME body (same
// messageID) re-POSTed, the instructed 300s wait, the normalized notice
// part through the publisher, and the admission resolves with the
// retry's message id.
func TestOpencodeAdmit_Provider429RetryLands(t *testing.T) {
	h := newAdmit429Harness(t, func(n int) (int, string) {
		if n == 1 {
			return http.StatusOK, admit429ErrWire("m_err", ocAdmitCapacity429)
		}
		return http.StatusOK, admit429OKWire("m_ok")
	})
	orig := agentAddrAtomic.Load()
	defer agentAddrAtomic.Store(orig)
	agentAddrAtomic.Store(h.server.URL)

	policy, waits := fake429Policy(5)
	var notices []*abiv1.Part
	o := opencodeAdmitter{password: "pw", policy429: policy,
		notice429: func(_ string, p *abiv1.Part) { notices = append(notices, p) }}
	id, err := o.Admit(context.Background(), "ses_429", "msg_1", "the golden prompt", "", time.Time{})
	if err != nil {
		t.Fatalf("admit: %v", err)
	}
	if id != "m_ok" {
		t.Fatalf("admitted id: %q, want m_ok", id)
	}
	if len(h.posts) != 2 {
		t.Fatalf("posts: %d, want 2", len(h.posts))
	}
	if h.posts[0] != h.posts[1] {
		t.Fatalf("bodies drifted: %q vs %q — the IDENTICAL body must be re-POSTed (keyed-upsert idempotence)", h.posts[0], h.posts[1])
	}
	if !strings.Contains(h.posts[0], `"messageID":"msg_1"`) || !strings.Contains(h.posts[0], `"text":"the golden prompt"`) {
		t.Fatalf("body: %q", h.posts[0])
	}
	if len(*waits) != 1 || (*waits)[0] != 300*time.Second {
		t.Fatalf("waits: %v, want exactly [300s]", *waits)
	}
	if len(notices) != 1 {
		t.Fatalf("notices: %d, want 1", len(notices))
	}
	if got := notices[0].GetText(); got != agent.NoticePart(1, 5, 300*time.Second, ocAdmitCapacity429).Text {
		t.Fatalf("notice text: %q", got)
	}
}

// TestOpencodeAdmit_Provider429QuotaFailFast: quota 429 (no retry
// semantics) — ONE post, no wait, no notice; the admission resolves
// with the failed message's id (delivered; the structured failed turn
// rides the store for the sibling story's surfacing).
func TestOpencodeAdmit_Provider429QuotaFailFast(t *testing.T) {
	const verbatim = `429 FreeUsageLimitError: free-tier quota exhausted`
	h := newAdmit429Harness(t, func(n int) (int, string) {
		return http.StatusOK, admit429ErrWire("m_err", verbatim)
	})
	orig := agentAddrAtomic.Load()
	defer agentAddrAtomic.Store(orig)
	agentAddrAtomic.Store(h.server.URL)

	policy, waits := fake429Policy(5)
	o := opencodeAdmitter{password: "pw", policy429: policy}
	id, err := o.Admit(context.Background(), "ses_429", "msg_1", "quota pin", "", time.Time{})
	if err != nil {
		t.Fatalf("admit: %v", err)
	}
	if id != "m_err" {
		t.Fatalf("id: %q, want m_err", id)
	}
	if len(h.posts) != 1 || len(*waits) != 0 {
		t.Fatalf("posts %d waits %d — quota must fail fast (no retry loop)", len(h.posts), len(*waits))
	}
}

// TestOpencodeAdmit_Provider429Exhaustion: bounded retries all failed —
// the admission fails loudly carrying the LAST verbatim provider error
// and the attempts-made count; every retry emitted a notice.
func TestOpencodeAdmit_Provider429Exhaustion(t *testing.T) {
	h := newAdmit429Harness(t, func(n int) (int, string) {
		if n == 5 {
			return http.StatusOK, admit429ErrWire("m_err", ocAdmitCapacity429)
		}
		return http.StatusOK, admit429ErrWire("m_err", `429 "earlier attempt" Try again in 10 seconds`)
	})
	orig := agentAddrAtomic.Load()
	defer agentAddrAtomic.Store(orig)
	agentAddrAtomic.Store(h.server.URL)

	policy, waits := fake429Policy(5)
	var notices []*abiv1.Part
	o := opencodeAdmitter{password: "pw", policy429: policy,
		notice429: func(_ string, p *abiv1.Part) { notices = append(notices, p) }}
	_, err := o.Admit(context.Background(), "ses_429", "msg_1", "exhaustion pin", "", time.Time{})
	if err == nil {
		t.Fatalf("exhaustion must fail the admission loudly")
	}
	if !strings.HasPrefix(err.Error(), "admit: "+ocAdmitCapacity429) {
		t.Fatalf("last verbatim must ride first: %q", err.Error())
	}
	if !strings.Contains(err.Error(), "retries exhausted after 5 attempts") {
		t.Fatalf("attempts-made missing: %q", err.Error())
	}
	if len(h.posts) != 5 || len(notices) != 4 || len(*waits) != 4 {
		t.Fatalf("posts %d notices %d waits %d, want 5/4/4", len(h.posts), len(notices), len(*waits))
	}
}

// TestAuthorityPublishNotice_FansOutPartEndFrame: the notice publisher
// (both harness legs' sink target) lands ONE live PART_END frame
// carrying the normalized text part on the session's stream — the
// visible-and-intentional wait, no harness-state fabrication (no busy
// mark, no turn-end emission).
func TestAuthorityPublishNotice_FansOutPartEndFrame(t *testing.T) {
	a, err := sessionstate.New(sessionstate.Config{
		PlatformDir: t.TempDir(),
		Parser:      noEventsParser{},
		Passwords:   []string{"pw"},
		FastCursor:  true,
	})
	if err != nil {
		t.Fatalf("authority: %v", err)
	}
	t.Cleanup(func() { _ = a.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	frames, stop, err := a.Stream(ctx)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	defer stop()

	a.PublishNotice("ses_notice", agent.NoticePartABI(1, 5, 300*time.Second, ocAdmitCapacity429))

	deadline := time.Now().Add(2 * time.Second)

	for {
		select {
		case f := <-frames:
			evt := f.GetEvent()
			if evt == nil || evt.GetEvent() == nil || evt.GetEvent().GetType() != abiv1.EventType_EVENT_TYPE_PART_END {
				continue
			}
			p := evt.GetEvent().GetPart()
			if p == nil || p.GetId() != "provider429-retry-1" {
				continue
			}
			if !strings.Contains(p.GetText(), "retrying in 300s (attempt 2/5)") || !strings.Contains(p.GetText(), ocAdmitCapacity429) {
				t.Fatalf("notice frame text: %q", p.GetText())
			}
			return
		case <-time.After(time.Until(deadline)):
			t.Fatalf("no notice frame on the stream")
		}
	}
}

// TestOpencodeAdmit_InstructedWaitCappedAtMaxWait: a pathological
// instructed interval ("Try again in 3600 seconds") waits the policy's
// MaxWait cap — and the NOTICE says the wait the loop will actually
// take (one honest wait, one honest notice). The cap keeps the loop's
// worst case — and the admission budget the driver widens the default
// window by (Admission429Budget) — finite.
func TestOpencodeAdmit_InstructedWaitCappedAtMaxWait(t *testing.T) {
	const verbatim = `429 "No deployments available for selected model, Try again in 3600 seconds"`
	h := newAdmit429Harness(t, func(n int) (int, string) {
		if n == 1 {
			return http.StatusOK, admit429ErrWire("m_err", verbatim)
		}
		return http.StatusOK, admit429OKWire("m_ok")
	})
	orig := agentAddrAtomic.Load()
	defer agentAddrAtomic.Store(orig)
	agentAddrAtomic.Store(h.server.URL)

	policy, waits := fake429Policy(5)
	var notices []*abiv1.Part
	o := opencodeAdmitter{password: "pw", policy429: policy,
		notice429: func(_ string, p *abiv1.Part) { notices = append(notices, p) }}
	id, err := o.Admit(context.Background(), "ses_429", "msg_1", "the golden prompt", "", time.Time{})
	if err != nil {
		t.Fatalf("admit: %v", err)
	}
	if id != "m_ok" {
		t.Fatalf("admitted id: %q, want m_ok", id)
	}
	if len(h.posts) != 2 {
		t.Fatalf("posts: %d, want 2", len(h.posts))
	}
	if h.posts[0] != h.posts[1] {
		t.Fatalf("bodies drifted: %q vs %q — the IDENTICAL body must be re-POSTed", h.posts[0], h.posts[1])
	}
	if len(*waits) != 1 || (*waits)[0] != 600*time.Second {
		t.Fatalf("waits: %v, want exactly [600s] — the cap, not the instructed 3600s", *waits)
	}
	if len(notices) != 1 {
		t.Fatalf("notices: %d, want 1", len(notices))
	}
	if want := agent.NoticePartABI(1, 5, 600*time.Second, verbatim).GetText(); notices[0].GetText() != want {
		t.Fatalf("notice must say the ACTUAL wait:\n got: %s\nwant: %s", notices[0].GetText(), want)
	}
}

// TestOpencodeAdmitter_Admission429Budget: the budget the delivery
// driver widens the DEFAULT admission window by (the
// sessionstate.Admission429Budgeter seam) reflects the policy the
// admitter's loop actually runs under — nil policy = the env-resolved
// default; an explicit policy is authoritative; the disable lever has
// no waits.
func TestOpencodeAdmitter_Admission429Budget(t *testing.T) {
	if got := (opencodeAdmitter{}).Admission429Budget(); got != 40*time.Minute {
		t.Fatalf("nil policy budget: %v, want the env-resolved default 4 × 600s = 40m", got)
	}
	p, _ := fake429Policy(3)
	p.MaxWait = 50 * time.Second
	p.BackoffCap = 60 * time.Second
	if got := (opencodeAdmitter{policy429: p}).Admission429Budget(); got != 2*60*time.Second {
		t.Fatalf("explicit policy budget: %v, want 2 × 60s (the ceiling is the larger of MaxWait/BackoffCap)", got)
	}
	pd := &agent.Provider429Policy{MaxAttempts: 0}
	if got := (opencodeAdmitter{policy429: pd}).Admission429Budget(); got != 0 {
		t.Fatalf("disable lever budget: %v, want 0 (a single attempt has no waits)", got)
	}
}
