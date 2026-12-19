// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// provider429_pins_test.go — the pi leg's provider-429 first-line-of-
// defense pins (2026-12-13 provider-exhaustion incident,
// tsk-regal-rodeo-pricks). The bridge owns the bounded retry: a 429
// whose verbatim text carries retry semantics ("Try again in 300
// seconds") is waited out and the SAME prompt re-issued, with a notice
// part emitted per retry so the pause is visible on the session
// surface — never a silent empty turn, never a hang.
//
// Born-red (AC5): on pre-fix code the injected 429-with-Retry-After-
// then-success rig produces NO notice, NO wait, NO re-prompt — the
// incident's "no retry, no notice, no trace" shape (the failed turn
// comes back as the answer). The pins below go green only with the
// retry loop in Send.
//
// The class table (AC6) is parametrized over the incident's 429
// classes — capacity+Retry-After, quota-exhausted, Retry-After: 0,
// malformed Retry-After — against THIS leg's scripted fixture; the
// opencode leg pins the identical table against its own rig
// (opencode/provider429_pins_test.go), both consuming the ONE
// harness-agnostic policy (pkg/agent/provider429.go).

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// The incident's verbatim gateway texts (the classifier's anchors).
const (
	piCapacity429  = `429 "No deployments available for selected model, Try again in 300 seconds. Passed model=glm-5.3-flash"`
	piFreeLimit429 = `429 FreeUsageLimitError: free-tier quota exhausted`
	piRAZero429    = `429 "gateway saturated" Retry-After: 0`
	piMalformed429 = `429 "upstream busy" Try again in soon seconds`
)

// pi429AssistantEntry scripts one failed assistant turn the incident's
// transcripts carried: content=[] (the empty completion), pi's
// provider-error stopReason, the verbatim 429 riding errorMessage —
// the shape the translation surfaces as a structured provider_error.
func pi429AssistantEntry(verbatim string) map[string]any {
	return map[string]any{
		"role": "assistant", "content": []any{},
		"api": "openai-completions", "provider": "fixture", "model": "fixture-model",
		"stopReason":   "error",
		"errorMessage": verbatim,
	}
}

// piFake429Policy records waits, never waits them (a 300s pin runs
// instantly; the recorded intervals assert the instructed wait).
func piFake429Policy(max int) (*agent.Provider429Policy, *[]time.Duration) {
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

// piPromptMessages returns the message text of every prompt command
// issued against the fixture session, in order (the same-request
// evidence: retries re-issue the IDENTICAL prompt).
func piPromptMessages(ft *fixtureTransport) []string {
	var out []string
	for _, c := range ft.calls {
		if c.Command == "prompt" {
			m, _ := c.Cmd["message"].(string)
			out = append(out, m)
		}
	}
	return out
}

// TestAdapterSend_Provider429RetryLands_BornRed is the born-red pin
// (AC5, pi leg): an injected 429-with-Retry-After on the first attempt
// followed by success produces the notice part, the instructed 300s
// wait, the same-prompt re-issue, and a NORMAL completion. Pre-fix,
// the first attempt's failed turn came back as the answer with no
// retry, no notice, no trace.
func TestAdapterSend_Provider429RetryLands_BornRed(t *testing.T) {
	ft := newFixtureTransport(t)
	attempts := 0
	ft.assistantReply = func(n int) map[string]any {
		attempts = n
		if n == 1 {
			return pi429AssistantEntry(piCapacity429)
		}
		return nil // the recorded success
	}
	policy, waits := piFake429Policy(5)
	var notices []session.Part
	ad := NewAdapter(ft, nil,
		With429Policy(policy),
		With429NoticeSink(func(sid string, p session.Part) {
			if sid != fixtureSessionID {
				t.Errorf("notice session: %q", sid)
			}
			notices = append(notices, p)
		}),
	)
	msg, err := ad.Send(context.Background(), "", "", fixtureSessionID, "the golden prompt", session.SendOpts{})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("prompt attempts: %d, want 2 (the same request re-issued once)", attempts)
	}
	prompts := piPromptMessages(ft)
	if len(prompts) != 2 || prompts[0] != prompts[1] || prompts[0] != "the golden prompt" {
		t.Fatalf("prompts: %q — retries re-issue the IDENTICAL prompt (no charter re-entry, no new user message)", prompts)
	}
	if len(*waits) != 1 || (*waits)[0] != 300*time.Second {
		t.Fatalf("waits: %v, want exactly [300s] (the instructed interval)", *waits)
	}
	if len(notices) != 1 {
		t.Fatalf("notices: %d, want 1", len(notices))
	}
	if notices[0].Type != session.PartText {
		t.Fatalf("notice part type: %q", notices[0].Type)
	}
	if notices[0].Text != "provider rate-limited — retrying in 300s (attempt 2/5): "+piCapacity429 {
		t.Fatalf("notice text: %q", notices[0].Text)
	}
	if msg.Error != nil || len(msg.Parts) == 0 {
		t.Fatalf("retry did not land as a normal completion: %+v", msg)
	}
}

// TestAdapterSend_Provider429ClassTable is the class-level pin (AC6,
// pi leg): parametrized over the incident's 429 classes — every class
// must behave per the harness-agnostic policy.
func TestAdapterSend_Provider429ClassTable(t *testing.T) {
	cases := []struct {
		kind       string
		verbatim   string
		wantCalls  int
		wantWaits  []time.Duration
		wantNotice bool
	}{
		{"capacity_retry_after", piCapacity429, 2, []time.Duration{300 * time.Second}, true},
		{"quota_exhausted_fail_fast", piFreeLimit429, 1, nil, false},
		{"retry_after_zero", piRAZero429, 2, nil, true},
		{"malformed_retry_after_backoff", piMalformed429, 2, []time.Duration{2 * time.Second}, true},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			ft := newFixtureTransport(t)
			attempts := 0
			ft.assistantReply = func(n int) map[string]any {
				attempts = n
				if n == 1 {
					return pi429AssistantEntry(tc.verbatim)
				}
				return nil
			}
			policy, waits := piFake429Policy(5)
			var notices []session.Part
			ad := NewAdapter(ft, nil,
				With429Policy(policy),
				With429NoticeSink(func(_ string, p session.Part) { notices = append(notices, p) }),
			)
			msg, err := ad.Send(context.Background(), "", "", fixtureSessionID, "class pin", session.SendOpts{})
			if err != nil {
				t.Fatalf("send: %v", err)
			}
			if attempts != tc.wantCalls {
				t.Fatalf("attempts: %d, want %d", attempts, tc.wantCalls)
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
	ft := newFixtureTransport(t)
	ft.assistantReply = func(n int) map[string]any {
		if n == 5 {
			return pi429AssistantEntry(`429 "No deployments available for selected model, Try again in 300 seconds"`)
		}
		return pi429AssistantEntry(`429 "earlier attempt" Try again in 10 seconds`)
	}
	policy, waits := piFake429Policy(5)
	var notices []session.Part
	ad := NewAdapter(ft, nil,
		With429Policy(policy),
		With429NoticeSink(func(_ string, p session.Part) { notices = append(notices, p) }),
	)
	msg, err := ad.Send(context.Background(), "", "", fixtureSessionID, "exhaustion pin", session.SendOpts{})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if got := len(piPromptMessages(ft)); got != 5 {
		t.Fatalf("prompts: %d, want 5 (the bound)", got)
	}
	if len(notices) != 4 || len(*waits) != 4 {
		t.Fatalf("notices %d waits %d, want 4/4 (one per retry)", len(notices), len(*waits))
	}
	if msg.Error == nil {
		t.Fatalf("exhaustion must return the failed turn: %+v", msg)
	}
	const lastVerbatim = `429 "No deployments available for selected model, Try again in 300 seconds"`
	if !strings.HasPrefix(msg.Error.Message, lastVerbatim) {
		t.Fatalf("last verbatim must ride first: %q", msg.Error.Message)
	}
	if !strings.Contains(msg.Error.Message, "retries exhausted after 5 attempts") {
		t.Fatalf("attempts-made missing: %q", msg.Error.Message)
	}
}

// TestAdapterSend_Provider429_SteerSingleAttempt: steer/queue
// admissions keep their single-attempt semantics — the retry loop is
// the default prompt path only.
func TestAdapterSend_Provider429_SteerSingleAttempt(t *testing.T) {
	ft := newFixtureTransport(t)
	attempts := 0
	ft.assistantReply = func(n int) map[string]any {
		attempts = n
		return pi429AssistantEntry(piCapacity429)
	}
	policy, waits := piFake429Policy(5)
	ad := NewAdapter(ft, nil, With429Policy(policy))
	msg, err := ad.Send(context.Background(), "", "", fixtureSessionID, "steer pin", session.SendOpts{Admission: session.AdmissionSteer})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if attempts != 1 || len(*waits) != 0 {
		t.Fatalf("attempts %d waits %d — steer must stay single-attempt", attempts, len(*waits))
	}
	if msg.Error == nil || msg.Error.Message != piCapacity429 {
		t.Fatalf("steer 429 surfaces verbatim, untouched: %+v", msg.Error)
	}
}

// TestAdapterSend_Provider429_FailedAttemptStaysFailedInTheTranscript:
// the retry does not erase the failed attempt — the transcript reads
// the failed turn (structured provider_error, the verbatim) followed by
// the retry's success; the user's message is never replayed as a NEW
// platform-level turn (the harness's own entries are its store's
// business, the delivery key is unchanged).
func TestAdapterSend_Provider429_FailedAttemptStaysFailedInTheTranscript(t *testing.T) {
	ft := newFixtureTransport(t)
	ft.assistantReply = func(n int) map[string]any {
		if n == 1 {
			return pi429AssistantEntry(piCapacity429)
		}
		return nil
	}
	policy, _ := piFake429Policy(5)
	ad := NewAdapter(ft, nil, With429Policy(policy))
	if _, err := ad.Send(context.Background(), "", "", fixtureSessionID, "history pin", session.SendOpts{}); err != nil {
		t.Fatalf("send: %v", err)
	}
	hist, err := ad.GetHistory(context.Background(), "", "", fixtureSessionID)
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	var failed int
	var lastOK bool
	pinUsers := 0
	for _, m := range hist {
		switch {
		case m.Type == session.MessageAssistant && m.Error != nil:
			failed++
			if m.Error.Message != piCapacity429 {
				t.Fatalf("failed attempt reason: %q", m.Error.Message)
			}
		case m.Type == session.MessageAssistant:
			lastOK = m.Error == nil && len(m.Parts) > 0
		case m.Type == session.MessageUser && m.Text == "history pin":
			pinUsers++
		}
	}
	if failed != 1 {
		t.Fatalf("transcript: failed=%d, want exactly the one failed attempt", failed)
	}
	if !lastOK {
		t.Fatalf("the transcript tail is not the retry's success")
	}
	// Both user entries carry the SAME text (the harness store's honest
	// record of the same request re-issued); the PLATFORM-level delivery
	// was one message with one dedupe key (the prompts asserted above).
	if pinUsers != 2 {
		t.Fatalf("pin user entries: %d, want 2 (the same request, re-issued)", pinUsers)
	}
}

// TestAdapterSend_Provider429_InstructedWaitCappedAtMaxWait: a
// pathological instructed interval ("Try again in 3600 seconds") waits
// the policy's MaxWait cap — and the NOTICE says the wait the loop will
// actually take (one honest wait, one honest notice; the same
// discipline SendWith429Retry pins at the unit level). The cap keeps
// the policy's worst case — and the delivery driver's admission budget
// (the Admission429Budget seam) — finite.
func TestAdapterSend_Provider429_InstructedWaitCappedAtMaxWait(t *testing.T) {
	const verbatim = `429 "No deployments available for selected model, Try again in 3600 seconds"`
	ft := newFixtureTransport(t)
	attempts := 0
	ft.assistantReply = func(n int) map[string]any {
		attempts = n
		if n == 1 {
			return pi429AssistantEntry(verbatim)
		}
		return nil // the recorded success
	}
	policy, waits := piFake429Policy(5)
	var notices []session.Part
	ad := NewAdapter(ft, nil,
		With429Policy(policy),
		With429NoticeSink(func(_ string, p session.Part) { notices = append(notices, p) }),
	)
	msg, err := ad.Send(context.Background(), "", "", fixtureSessionID, "the golden prompt", session.SendOpts{})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("prompt attempts: %d, want 2 (the capped retry re-issued once)", attempts)
	}
	if len(*waits) != 1 || (*waits)[0] != 600*time.Second {
		t.Fatalf("waits: %v, want exactly [600s] — the cap, not the instructed 3600s", *waits)
	}
	if len(notices) != 1 {
		t.Fatalf("notices: %d, want 1", len(notices))
	}
	if want := "provider rate-limited — retrying in 600s (attempt 2/5): " + verbatim; notices[0].Text != want {
		t.Fatalf("notice must say the ACTUAL wait:\n got: %s\nwant: %s", notices[0].Text, want)
	}
	if msg.Error != nil || len(msg.Parts) == 0 {
		t.Fatalf("the capped retry did not land as a normal completion: %+v", msg)
	}
}

// TestAdapter_Admission429Budget: the budget the board-path delivery
// driver widens the DEFAULT admission window by (the
// sessionstate.Admission429Budgeter seam) reflects the policy the send
// actually runs under — nil policy = the env-resolved default; an
// explicit policy is authoritative. The budget query and the loop must
// never disagree about the bound in force.
func TestAdapter_Admission429Budget(t *testing.T) {
	ft := newFixtureTransport(t)
	if got := NewAdapter(ft, nil).Admission429Budget(); got != 40*time.Minute {
		t.Fatalf("nil policy budget: %v, want the env-resolved default 4 × 600s = 40m", got)
	}
	p, _ := piFake429Policy(3)
	p.MaxWait = 50 * time.Second
	p.BackoffCap = 60 * time.Second
	if got := NewAdapter(ft, nil, With429Policy(p)).Admission429Budget(); got != 2*60*time.Second {
		t.Fatalf("explicit policy budget: %v, want 2 × 60s (the ceiling is the larger of MaxWait/BackoffCap)", got)
	}
	pd := &agent.Provider429Policy{MaxAttempts: 0}
	if got := NewAdapter(ft, nil, With429Policy(pd)).Admission429Budget(); got != 0 {
		t.Fatalf("disable lever budget: %v, want 0 (a single attempt has no waits)", got)
	}
}
