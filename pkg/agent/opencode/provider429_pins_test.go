// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// provider429_pins_test.go — the opencode leg's provider-429 first-
// line-of-defense pins (2026-12-13 provider-exhaustion incident,
// tsk-regal-rodeo-pricks). The bridge owns the bounded retry: a 429
// whose verbatim text carries retry semantics ("Try again in 300
// seconds") is waited out and the SAME prompt re-issued (identical
// prompt body — same text, same delivery), with a notice part
// emitted per retry so the pause is visible on the session surface —
// never a silent empty turn, never a hang.
//
// The class table (AC6) is the SAME table the pi leg pins
// (pi/provider429_pins_test.go), both consuming the ONE harness-
// agnostic policy (pkg/agent/provider429.go) — the legs differ only in
// their wire rigs. The normalized notice part is byte-identical across
// the legs (AC4 — asserted here against agent.NoticePart's shape).
//
// Wire limits, honestly pinned: the 2.x store wire carries the
// provider error verbatim on the assistant message's own error record
// when the harness wrote one (decoded since design 0081 PR-1) — it is
// the 429 surface. A turn-end with NO record stays single-attempt for
// unclassifiable failures (pinned below) — the sibling story's
// failed-turn surfacing is that shape's net.

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// The incident's verbatim gateway texts (the classifier's anchors —
// kept byte-identical to the pi leg's table).
const (
	ocCapacity429  = `429 "No deployments available for selected model, Try again in 300 seconds. Passed model=glm-5.3-flash"`
	ocFreeLimit429 = `429 FreeUsageLimitError: free-tier quota exhausted`
	ocRAZero429    = `429 "gateway saturated" Retry-After: 0`
	ocMalformed429 = `429 "upstream busy" Try again in soon seconds`
)

// ocFake429Policy records waits, never waits them.
func ocFake429Policy(max int) (*agent.Provider429Policy, *[]time.Duration) {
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

// ocStoreWire renders the 2.x message-store page a send awaits: the
// turn's terminal assistant message — carrying the provider failure
// on its error record when verbatim is non-empty, the real answer
// otherwise.
func ocStoreWire(verbatim string) string {
	if verbatim == "" {
		return `{"data":[{"type":"assistant","id":"m_ok","finish":"stop","content":[{"type":"text","id":"p1","text":"the real answer"}]}],"cursor":{"next":null}}`
	}
	rec, _ := json.Marshal(map[string]string{"type": "provider.rate_limit", "message": verbatim})
	return `{"data":[{"type":"assistant","id":"m_err","finish":"error","content":[],"error":` + string(rec) + `}],"cursor":{"next":null}}`
}

// oc429Rig builds a 2.x fake whose send serves a scripted sequence:
// attempt n's awaited turn carries errFor(n)'s provider error ("" = the
// success answer). Returns the fake, the attempt counter, and the
// observed prompt bodies (the same-request evidence).
func oc429Rig(t *testing.T, errFor func(attempt int32) string) (*v2WireFake, *int32, *[]string) {
	t.Helper()
	var attempts int32
	var bodies []string
	f := newV2WireFake(t, true)
	f.respond["POST /api/session/ses_v2/prompt"] = func(w http.ResponseWriter, body string) {
		bodies = append(bodies, body)
		atomic.AddInt32(&attempts, 1)
		writeJSON(w, http.StatusOK, `{"data":{"id":"msg_u","sessionID":"ses_v2"}}`)
	}
	f.respond["GET /api/session/ses_v2/message"] = func(w http.ResponseWriter, _ string) {
		writeJSON(w, http.StatusOK, ocStoreWire(errFor(atomic.LoadInt32(&attempts))))
	}
	return f, &attempts, &bodies
}

// firstAttemptFails scripts attempt 1 to fail with verbatim and every
// later attempt to succeed.
func firstAttemptFails(verbatim string) func(int32) string {
	return func(n int32) string {
		if n == 1 {
			return verbatim
		}
		return ""
	}
}

// ocAdapter429 wires an adapter at the fake with the injected policy
// and notice sink (the REAL production path — the resolution's
// generation gate; no hand-built client).
func ocAdapter429(t *testing.T, f *v2WireFake, policy *agent.Provider429Policy, sink agent.NoticeSink) *Adapter {
	t.Helper()
	a := adapterAt(t, f)
	if policy != nil {
		With429Policy(policy)(a)
	}
	if sink != nil {
		With429NoticeSink(sink)(a)
	}
	return a
}

// TestAdapterSend_Provider429RetryLands_BornRed is the born-red pin
// (AC5, opencode leg): an injected 429-with-Retry-After on the first
// attempt followed by success produces the notice part, the instructed
// 300s wait, the same-body re-issue, and a NORMAL completion. Pre-fix,
// the first attempt's failed turn came back as the answer with no
// retry, no notice, no trace.
func TestAdapterSend_Provider429RetryLands_BornRed(t *testing.T) {
	f, attempts, bodies := oc429Rig(t, firstAttemptFails(ocCapacity429))
	policy, waits := ocFake429Policy(5)
	var notices []session.Part
	a := ocAdapter429(t, f, policy,
		func(sid string, p session.Part) {
			if sid != "ses_v2" {
				t.Errorf("notice session: %q", sid)
			}
			notices = append(notices, p)
		})
	msg, err := a.Send(context.Background(), "", "ws", "ses_v2", "the golden prompt", session.SendOpts{})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if got := atomic.LoadInt32(attempts); got != 2 { //nolint: the rig returns *int32
		t.Fatalf("attempts: %d, want 2 (the same request re-issued once)", got)
	}
	if len(*bodies) != 2 || (*bodies)[0] != (*bodies)[1] {
		t.Fatalf("request bodies drifted across the retry: %q vs %q — the SAME request must be re-issued", (*bodies)[0], (*bodies)[1])
	}
	if !strings.Contains((*bodies)[0], `"text":"the golden prompt"`) {
		t.Fatalf("request body: %q", (*bodies)[0])
	}
	if len(*waits) != 1 || (*waits)[0] != 300*time.Second {
		t.Fatalf("waits: %v, want exactly [300s] (the instructed interval)", *waits)
	}
	if len(notices) != 1 {
		t.Fatalf("notices: %d, want 1", len(notices))
	}
	// AC4: the normalized notice part is THE shared shape — identical
	// to the pi leg's emission (agent.NoticePart).
	if notices[0].Type != session.PartText {
		t.Fatalf("notice part type: %q", notices[0].Type)
	}
	if notices[0].Text != "provider rate-limited — retrying in 300s (attempt 2/5): "+ocCapacity429 {
		t.Fatalf("notice text: %q", notices[0].Text)
	}
	if notices[0].Text != agent.NoticePart(1, 5, 300*time.Second, ocCapacity429).Text {
		t.Fatalf("notice drifted from the harness-agnostic shape: %q", notices[0].Text)
	}
	if msg.Error != nil || len(msg.Parts) == 0 {
		t.Fatalf("retry did not land as a normal completion: %+v", msg)
	}
}

// TestAdapterSend_Provider429ClassTable is the class-level pin (AC6,
// opencode leg): the SAME table the pi leg pins, per class.
func TestAdapterSend_Provider429ClassTable(t *testing.T) {
	cases := []struct {
		kind       string
		verbatim   string
		wantCalls  int32
		wantWaits  []time.Duration
		wantNotice bool
	}{
		{"capacity_retry_after", ocCapacity429, 2, []time.Duration{300 * time.Second}, true},
		{"quota_exhausted_fail_fast", ocFreeLimit429, 1, nil, false},
		{"retry_after_zero", ocRAZero429, 2, nil, true},
		{"malformed_retry_after_backoff", ocMalformed429, 2, []time.Duration{2 * time.Second}, true},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			f, attempts, _ := oc429Rig(t, firstAttemptFails(tc.verbatim))
			policy, waits := ocFake429Policy(5)
			var notices []session.Part
			a := ocAdapter429(t, f, policy,
				func(_ string, p session.Part) { notices = append(notices, p) })
			msg, err := a.Send(context.Background(), "", "ws", "ses_v2", "class pin", session.SendOpts{})
			if err != nil {
				t.Fatalf("send: %v", err)
			}
			if got := atomic.LoadInt32(attempts); got != tc.wantCalls {
				t.Fatalf("attempts: %d, want %d", got, tc.wantCalls)
			}
			if len(*waits) != len(tc.wantWaits) {
				t.Fatalf("waits: %v, want %v", *waits, tc.wantWaits)
			}
			for i, w := range tc.wantWaits {
				if (*waits)[i] != w {
					t.Fatalf("wait %d: %v, want %v", i, (*waits)[i], w)
				}
			}
			if (len(notices) > 0) != tc.wantNotice {
				t.Fatalf("notices: %d, wantNotice %v", len(notices), tc.wantNotice)
			}
			if tc.wantNotice && !strings.Contains(notices[0].Text, tc.verbatim) {
				t.Fatalf("notice lost the verbatim: %q", notices[0].Text)
			}
			if tc.wantCalls == 1 && (msg.Error == nil || msg.Error.Message != tc.verbatim) {
				t.Fatalf("fail-fast class must return the verbatim failed turn: %+v", msg.Error)
			}
			if tc.wantCalls > 1 && msg.Error != nil {
				t.Fatalf("retrying class must land normally: %+v", msg.Error)
			}
		})
	}
}

// TestAdapterSend_Provider429Exhaustion: bounded retries all failed →
// the structured failed turn carries the LAST verbatim provider error
// and the attempts-made count — never a completed-empty turn.
func TestAdapterSend_Provider429Exhaustion(t *testing.T) {
	const lastVerbatim = `429 "No deployments available for selected model, Try again in 300 seconds"`
	f, attemptsP, bodiesP := oc429Rig(t, func(n int32) string {
		if n == 5 {
			return lastVerbatim
		}
		return `429 "earlier attempt" Try again in 10 seconds`
	})
	policy, waits := ocFake429Policy(5)
	var notices []session.Part
	a := ocAdapter429(t, f, policy,
		func(_ string, p session.Part) { notices = append(notices, p) })
	msg, err := a.Send(context.Background(), "", "ws", "ses_v2", "exhaustion pin", session.SendOpts{})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if got := atomic.LoadInt32(attemptsP); got != 5 {
		t.Fatalf("attempts: %d, want 5 (the bound)", got)
	}
	if len(*bodiesP) != 5 {
		t.Fatalf("request bodies: %d", len(*bodiesP))
	}
	if len(notices) != 4 || len(*waits) != 4 {
		t.Fatalf("notices %d waits %d, want 4/4 (one per retry)", len(notices), len(*waits))
	}
	if msg.Error == nil {
		t.Fatalf("exhaustion must return the failed turn: %+v", msg)
	}
	if !strings.HasPrefix(msg.Error.Message, lastVerbatim) {
		t.Fatalf("last verbatim must ride first: %q", msg.Error.Message)
	}
	if !strings.Contains(msg.Error.Message, "retries exhausted after 5 attempts") {
		t.Fatalf("attempts-made missing: %q", msg.Error.Message)
	}
}

// TestAdapterSend_Provider429_SteerSingleAttempt: steer admissions
// keep their single-attempt semantics — the retry loop is the default
// send path only.
func TestAdapterSend_Provider429_SteerSingleAttempt(t *testing.T) {
	f, attempts, _ := oc429Rig(t, firstAttemptFails(ocCapacity429))
	policy, waits := ocFake429Policy(5)
	a := ocAdapter429(t, f, policy, nil)
	msg, err := a.Send(context.Background(), "", "ws", "ses_v2", "steer pin", session.SendOpts{Admission: session.AdmissionSteer})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if got := atomic.LoadInt32(attempts); got != 1 || len(*waits) != 0 {
		t.Fatalf("attempts %d waits %d — steer must stay single-attempt", got, len(*waits))
	}
	if msg.Error == nil || msg.Error.Message != ocCapacity429 {
		t.Fatalf("steer 429 surfaces verbatim, untouched: %+v", msg.Error)
	}
}

// TestAdapterSendV2_Provider429_NoVerbatimSingleAttempt: a V2 turn-end
// whose assistant message carries NO error record has no verbatim
// provider error to classify, so it stays single-attempt —
// the loop is wired into the dispatch but cannot invent a retry
// reason; the sibling story's failed-turn surfacing is that shape's
// net. The pin proves the dispatch arm participates in the same
// contract without fabricating classification.
func TestAdapterSendV2_Provider429_NoVerbatimSingleAttempt(t *testing.T) {
	f := newV2WireFake(t, true)
	var attempts int32
	f.respond["POST /api/session/ses_v2/prompt"] = func(w http.ResponseWriter, _ string) {
		atomic.AddInt32(&attempts, 1)
		writeJSON(w, http.StatusOK, `{"data":{"id":"msg_u","sessionID":"ses_v2"}}`)
	}
	f.respond["GET /api/session/ses_v2/message"] = func(w http.ResponseWriter, _ string) {
		// The turn's terminal record: a zero-part assistant with finish
		// "stop" and NO provider error anywhere on the V2 wire.
		writeJSON(w, http.StatusOK, `{"data":[{"type":"assistant","id":"a1","finish":"stop","content":[]}]}`)
	}
	policy, waits := ocFake429Policy(5)
	a := ocAdapter429(t, f, policy, nil)
	msg, err := a.Send(context.Background(), "", "ws", "ses_v2", "v2 pin", session.SendOpts{})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if got := atomic.LoadInt32(&attempts); got != 1 {
		t.Fatalf("attempts: %d, want 1 (no verbatim — nothing to classify)", got)
	}
	if len(*waits) != 0 {
		t.Fatalf("waits: %v, want none", *waits)
	}
	if msg.Type != session.MessageAssistant {
		t.Fatalf("message type: %q", msg.Type)
	}
}

// TestAdapterSendV2_Provider429RecordRetries (design 0081 PR-1): the V2
// store wire DOES carry the provider failure on the assistant message's
// own error record; decoded, it reaches the SAME harness-agnostic 429
// policy the V1 leg uses — a retryable 429 waits its instructed interval
// and re-issues the prompt. Red before the record was decoded: the
// failure was dropped, nothing could be classified, and the first
// attempt's empty turn came back as "generation produced no content".
func TestAdapterSendV2_Provider429RecordRetries(t *testing.T) {
	f := newV2WireFake(t, true)
	var attempts int32
	f.respond["POST /api/session/ses_v2/prompt"] = func(w http.ResponseWriter, _ string) {
		atomic.AddInt32(&attempts, 1)
		writeJSON(w, http.StatusOK, `{"data":{"id":"msg_u","sessionID":"ses_v2"}}`)
	}
	errRec, _ := json.Marshal(map[string]string{"type": "provider.rate_limit", "message": ocCapacity429})
	f.respond["GET /api/session/ses_v2/message"] = func(w http.ResponseWriter, _ string) {
		if atomic.LoadInt32(&attempts) <= 1 {
			writeJSON(w, http.StatusOK, `{"data":[{"type":"assistant","id":"a1","finish":"error","content":[],"error":`+string(errRec)+`}]}`)
			return
		}
		writeJSON(w, http.StatusOK, `{"data":[{"type":"assistant","id":"a2","finish":"stop","content":[{"type":"text","id":"p1","text":"the real answer"}]}]}`)
	}
	policy, waits := ocFake429Policy(5)
	a := ocAdapter429(t, f, policy, nil)
	msg, err := a.Send(context.Background(), "", "ws", "ses_v2", "v2 pin", session.SendOpts{})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if got := atomic.LoadInt32(&attempts); got != 2 {
		t.Fatalf("attempts: %d, want 2 (the decoded 429 record is retryable)", got)
	}
	if len(*waits) != 1 || (*waits)[0] != 300*time.Second {
		t.Fatalf("waits: %v, want [300s] (the instructed interval)", *waits)
	}
	if msg.Error != nil || len(msg.Parts) == 0 {
		t.Fatalf("retry did not land as a normal completion: %+v", msg)
	}
}
