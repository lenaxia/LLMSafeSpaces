// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

// provider429_test.go — the harness-agnostic provider-429 contract's
// unit pins (2026-12-13 incident class). The class table is the
// charter's four 429 classes plus the conservative default; the loop
// pins are the retry/fail-fast/exhaustion contract over a scripted
// attempt closure.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// --- Classification (the class table) ------------------------------------

func TestClassifyProvider429_Classes(t *testing.T) {
	const capacity429 = `429 "No deployments available for selected model, Try again in 300 seconds. Passed model=glm-5.3-flash"`
	const freeLimit429 = `429 FreeUsageLimitError: free-tier quota exhausted`
	cases := []struct {
		name       string
		text       string
		want429    bool
		wantRetry  bool
		wantDelay  time.Duration
		wantBackup bool
	}{
		{"capacity_with_interval", capacity429, true, true, 300 * time.Second, false},
		{"quota_exhausted_fail_fast", freeLimit429, true, false, 0, false},
		{"retry_after_zero", `429 "gateway saturated" Retry-After: 0`, true, true, 0, false},
		{"retry_after_header", `429 "gateway saturated" Retry-After: 120`, true, true, 120 * time.Second, false},
		{"malformed_interval_backoff", `429 "upstream busy" Try again in soon seconds`, true, true, 0, true},
		{"retry_language_no_number", `429 "upstream busy" please retry`, true, true, 0, true},
		{"bare_429_backoff", `429 "gateway busy"`, true, true, 0, true},
		{"too_many_requests_backoff", `Too Many Requests: slow down`, true, true, 0, true},
		{"rate_limit_with_interval", `rate limit hit — retry in 45 seconds`, true, true, 45 * time.Second, false},
		{"interval_minutes", `429 try again in 2 minutes`, true, true, 120 * time.Second, false},
		{"not_a_429_5xx", `500 upstream exploded`, false, false, 0, false},
		{"not_a_429_empty", "", false, false, 0, false},
		{"number_containing_429_is_not_a_token", `error code 14293: bad request`, false, false, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, is429 := ClassifyProvider429(tc.text)
			if is429 != tc.want429 {
				t.Fatalf("is429: %v, want %v (text %q)", is429, tc.want429, tc.text)
			}
			if !tc.want429 {
				return
			}
			if v.Retryable != tc.wantRetry {
				t.Fatalf("retryable: %v, want %v", v.Retryable, tc.wantRetry)
			}
			if v.Delay != tc.wantDelay {
				t.Fatalf("delay: %v, want %v", v.Delay, tc.wantDelay)
			}
			if v.UseBackoff != tc.wantBackup {
				t.Fatalf("useBackoff: %v, want %v", v.UseBackoff, tc.wantBackup)
			}
		})
	}
}

// The interval wins over quota words: a provider that says "quota
// exhausted, try again in 60 seconds" is telling the truth about
// waiting helping.
func TestClassifyProvider429_IntervalBeatsQuota(t *testing.T) {
	v, is429 := ClassifyProvider429(`429 quota exhausted for key, try again in 60 seconds`)
	if !is429 || !v.Retryable || v.Delay != 60*time.Second {
		t.Fatalf("verdict: %+v is429 %v", v, is429)
	}
}

// --- The notice part shape (the harness-agnostic normalization) ----------

func TestNoticePart_Shape(t *testing.T) {
	const verbatim = `429 "No deployments available for selected model, Try again in 300 seconds. Passed model=glm-5.3-flash"`
	p := NoticePart(1, 5, 300*time.Second, verbatim)
	if p.Type != session.PartText {
		t.Fatalf("part type: %q", p.Type)
	}
	if p.Text != "provider rate-limited — retrying in 300s (attempt 2/5): "+verbatim {
		t.Fatalf("notice text: %q", p.Text)
	}
}

func TestNoticeText_ZeroDelay(t *testing.T) {
	got := NoticeText(0, 5, 0, `429 Retry-After: 0`)
	if !strings.Contains(got, "retrying in 0s (attempt 1/5)") {
		t.Fatalf("zero-delay notice: %q", got)
	}
}

func TestExhaustedText_VerbatimFirst(t *testing.T) {
	const verbatim = `429 "No deployments available for selected model, Try again in 300 seconds"`
	got := ExhaustedText(verbatim, 5)
	if !strings.HasPrefix(got, verbatim) {
		t.Fatalf("verbatim must ride first: %q", got)
	}
	if !strings.Contains(got, "retries exhausted after 5 attempts") {
		t.Fatalf("attempts count missing: %q", got)
	}
}

// --- The retry loop -------------------------------------------------------

// fakePolicy is a test policy: sleeps are recorded, never waited.
func fakePolicy(max int) (*Provider429Policy, *[]time.Duration) {
	waits := &[]time.Duration{}
	return &Provider429Policy{
		MaxAttempts: max,
		BackoffBase: 2 * time.Second,
		BackoffCap:  60 * time.Second,
		Sleep: func(ctx context.Context, d time.Duration) error {
			*waits = append(*waits, d)
			return nil
		},
	}, waits
}

func msg429(verbatim string) *session.Message {
	return &session.Message{
		ID:   "m1",
		Type: session.MessageAssistant,
		Text: "",
		Parts: []session.Part{
			{Type: session.PartText, ID: "m1:0", Text: "attempt body"},
		},
		Error: &session.Error{Code: "provider_error", Message: verbatim},
	}
}

func msgOK() *session.Message {
	return &session.Message{
		ID:   "m2",
		Type: session.MessageAssistant,
		Parts: []session.Part{
			{Type: session.PartText, ID: "m2:0", Text: "the real answer"},
		},
	}
}

// TestSendWith429Retry_RetryLands: a retryable 429 (capacity + interval)
// waits the instructed interval, re-issues the SAME request, and the
// turn succeeds normally when a retry lands.
func TestSendWith429Retry_RetryLands(t *testing.T) {
	const verbatim = `429 "No deployments available for selected model, Try again in 300 seconds. Passed model=glm-5.3-flash"`
	policy, waits := fakePolicy(5)
	var (
		calls    int
		notices  []session.Part
		sameReq  = true
		firstErr = msg429(verbatim)
	)
	send := func() (*session.Message, error) {
		calls++
		if calls == 1 {
			return firstErr, nil
		}
		return msgOK(), nil
	}
	sink := func(sid string, part session.Part) {
		if sid != "s1" {
			t.Errorf("sink session: %q", sid)
		}
		notices = append(notices, part)
	}
	msg, err := SendWith429Retry(context.Background(), policy, "s1", sink, send)
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if calls != 2 {
		t.Fatalf("attempts: %d, want 2 (the same request re-issued once)", calls)
	}
	if len(*waits) != 1 || (*waits)[0] != 300*time.Second {
		t.Fatalf("waits: %v, want exactly [300s]", *waits)
	}
	if len(notices) != 1 {
		t.Fatalf("notices: %d, want 1", len(notices))
	}
	if !strings.Contains(notices[0].Text, "retrying in 300s (attempt 2/5)") || !strings.Contains(notices[0].Text, verbatim) {
		t.Fatalf("notice text: %q", notices[0].Text)
	}
	if msg.ID != "m2" || msg.Error != nil {
		t.Fatalf("retry did not land normally: %+v", msg)
	}
	if firstErr.Error.Message != verbatim {
		sameReq = false // the failed attempt's record must stay untouched
	}
	if !sameReq {
		t.Fatalf("the failed attempt's verbatim was mutated: %q", firstErr.Error.Message)
	}
}

// TestSendWith429Retry_QuotaFailsFast: a quota/free-limit 429 (no
// Retry-After — waiting cannot help) goes straight to the failed turn
// with NO retry loop, NO sleep, NO notice.
func TestSendWith429Retry_QuotaFailsFast(t *testing.T) {
	const verbatim = `429 FreeUsageLimitError: free-tier quota exhausted`
	policy, waits := fakePolicy(5)
	calls := 0
	sink := func(string, session.Part) { t.Fatalf("quota 429 must not emit a retry notice") }
	msg, err := SendWith429Retry(context.Background(), policy, "s1", sink, func() (*session.Message, error) {
		calls++
		return msg429(verbatim), nil
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if calls != 1 {
		t.Fatalf("attempts: %d, want 1 (fail fast — no retry loop)", calls)
	}
	if len(*waits) != 0 {
		t.Fatalf("waits: %v, want none", *waits)
	}
	if msg.Error == nil || msg.Error.Message != verbatim {
		t.Fatalf("failed turn reason: %+v", msg.Error)
	}
}

// TestSendWith429Retry_Exhaustion: bounded retries all failed → the
// structured failed turn carries the last verbatim provider error and
// the attempts-made count.
func TestSendWith429Retry_Exhaustion(t *testing.T) {
	const verbatim = `429 "No deployments available for selected model, Try again in 300 seconds"`
	policy, waits := fakePolicy(5)
	calls := 0
	var notices []session.Part
	msg, err := SendWith429Retry(context.Background(), policy, "s1", func(_ string, p session.Part) {
		notices = append(notices, p)
	}, func() (*session.Message, error) {
		calls++
		return msg429(verbatim), nil
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if calls != 5 {
		t.Fatalf("attempts: %d, want 5 (the bound)", calls)
	}
	if len(notices) != 4 {
		t.Fatalf("notices: %d, want 4 (one per retry)", len(notices))
	}
	if len(*waits) != 4 {
		t.Fatalf("waits: %v, want 4", *waits)
	}
	if msg.Error == nil {
		t.Fatalf("exhaustion must return the failed turn")
	}
	if !strings.HasPrefix(msg.Error.Message, verbatim) {
		t.Fatalf("last verbatim must ride first: %q", msg.Error.Message)
	}
	if !strings.Contains(msg.Error.Message, "retries exhausted after 5 attempts") {
		t.Fatalf("attempts-made missing: %q", msg.Error.Message)
	}
}

// TestSendWith429Retry_RetryAfterZero: an interval of zero retries
// immediately (no sleep), still bounded.
func TestSendWith429Retry_RetryAfterZero(t *testing.T) {
	policy, waits := fakePolicy(5)
	calls := 0
	_, err := SendWith429Retry(context.Background(), policy, "s1", nil, func() (*session.Message, error) {
		calls++
		if calls == 1 {
			return msg429(`429 "busy" Retry-After: 0`), nil
		}
		return msgOK(), nil
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if calls != 2 || len(*waits) != 0 {
		t.Fatalf("calls %d waits %v — zero interval must retry immediately", calls, *waits)
	}
}

// TestSendWith429Retry_MalformedIntervalBackoff: retry language without
// a parseable interval uses the bounded exponential backoff.
func TestSendWith429Retry_MalformedIntervalBackoff(t *testing.T) {
	policy, waits := fakePolicy(4)
	calls := 0
	_, err := SendWith429Retry(context.Background(), policy, "s1", nil, func() (*session.Message, error) {
		calls++
		if calls < 4 {
			return msg429(`429 "upstream busy" try again in soon`), nil
		}
		return msgOK(), nil
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if calls != 4 {
		t.Fatalf("calls: %d", calls)
	}
	want := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}
	if len(*waits) != len(want) {
		t.Fatalf("waits: %v", *waits)
	}
	for i, w := range *waits {
		if w != want[i] {
			t.Fatalf("wait %d: %v, want %v", i, w, want[i])
		}
	}
}

// TestSendWith429Retry_BackoffCap: the exponential step is bounded.
func TestSendWith429Retry_BackoffCap(t *testing.T) {
	policy, waits := fakePolicy(9)
	calls := 0
	_, err := SendWith429Retry(context.Background(), policy, "s1", nil, func() (*session.Message, error) {
		calls++
		if calls < 9 {
			return msg429(`429 gateway busy`), nil
		}
		return msgOK(), nil
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	for i, w := range *waits {
		if w > 60*time.Second {
			t.Fatalf("wait %d exceeds the cap: %v", i, w)
		}
	}
}

// TestSendWith429Retry_Non429Untouched: other failure classes are never
// this module's business — one attempt, verbatim untouched.
func TestSendWith429Retry_Non429Untouched(t *testing.T) {
	policy, waits := fakePolicy(5)
	calls := 0
	msg, err := SendWith429Retry(context.Background(), policy, "s1", nil, func() (*session.Message, error) {
		calls++
		return msg429(`500 upstream exploded`), nil
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if calls != 1 || len(*waits) != 0 {
		t.Fatalf("calls %d waits %v — non-429 must fail fast", calls, *waits)
	}
	if msg.Error.Message != `500 upstream exploded` {
		t.Fatalf("verbatim mutated: %q", msg.Error.Message)
	}
}

// TestSendWith429Retry_DisabledLever: MaxAttempts < 1 disables retries —
// a single attempt, every 429 fails fast (the test lever).
func TestSendWith429Retry_DisabledLever(t *testing.T) {
	policy, waits := fakePolicy(0)
	calls := 0
	msg, err := SendWith429Retry(context.Background(), policy, "s1", nil, func() (*session.Message, error) {
		calls++
		return msg429(`429 "No deployments available for selected model, Try again in 300 seconds"`), nil
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if calls != 1 || len(*waits) != 0 {
		t.Fatalf("calls %d waits %v — disabled retries must fail fast", calls, *waits)
	}
	if msg.Error == nil || !strings.Contains(msg.Error.Message, "after 1 attempts") {
		t.Fatalf("single-attempt exhaustion: %+v", msg.Error)
	}
}

// TestSendWith429Retry_ContextCancelledDuringWait: a canceled send
// aborts the wait — the retry never outlives its in-flight turn.
func TestSendWith429Retry_ContextCancelledDuringWait(t *testing.T) {
	const verbatim = `429 "No deployments available for selected model, Try again in 300 seconds"`
	policy := &Provider429Policy{MaxAttempts: 5, Sleep: func(ctx context.Context, d time.Duration) error {
		return ctx.Err()
	}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	calls := 0
	msg, err := SendWith429Retry(ctx, policy, "s1", nil, func() (*session.Message, error) {
		calls++
		return msg429(verbatim), nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err: %v, want context.Canceled", err)
	}
	if calls != 1 {
		t.Fatalf("attempts after cancel: %d", calls)
	}
	if msg == nil || msg.Error == nil || !strings.HasPrefix(msg.Error.Message, verbatim) {
		t.Fatalf("abandoned retry must still surface the failed turn: %+v", msg)
	}
}

// TestSendWith429Retry_SendErrorPassthrough: harness-level send failures
// (transport, dial, decode) are NOT 429s — they pass through untouched;
// their own ladders own them.
func TestSendWith429Retry_SendErrorPassthrough(t *testing.T) {
	policy, _ := fakePolicy(5)
	boom := errors.New("dial failed")
	_, err := SendWith429Retry(context.Background(), policy, "s1", nil, func() (*session.Message, error) {
		return nil, boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err: %v", err)
	}
}

// TestDefault429Policy_EnvLever: the env knob resolves the bound.
func TestDefault429Policy_EnvLever(t *testing.T) {
	t.Setenv(Env429MaxAttempts, "3")
	p := Default429Policy()
	if p.MaxAttempts != 3 {
		t.Fatalf("MaxAttempts: %d, want 3", p.MaxAttempts)
	}
	t.Setenv(Env429MaxAttempts, "bogus")
	if p := Default429Policy(); p.MaxAttempts != 5 {
		t.Fatalf("bogus env must keep the default: %d", p.MaxAttempts)
	}
	t.Setenv(Env429MaxAttempts, "0")
	if p := Default429Policy(); p.MaxAttempts != 0 {
		t.Fatalf("disable lever: %d, want 0", p.MaxAttempts)
	}
}

// --- The instructed-wait cap and the worst-case budget --------------------
// (the admitter-retry-wait-3min-truncation finding, PR #2314 review r3:
// the delivery driver's DEFAULT admission budget must cover the retry
// loop's waits, which requires the waits to be bounded and queryable.)

// TestProvider429Policy_MaxWaitDefaultAndBoundWait: the charter's
// exact-Retry-After waits pass through untouched; a pathological larger
// instruction waits the cap — bounded.
func TestProvider429Policy_MaxWaitDefaultAndBoundWait(t *testing.T) {
	if p := Default429Policy(); p.MaxWait != 600*time.Second {
		t.Fatalf("Default429Policy MaxWait: %v, want 600s (2× the incident's flagship 300s)", p.MaxWait)
	}
	p, _ := fakePolicy(5)
	for _, d := range []time.Duration{0, time.Second, 300 * time.Second, 600 * time.Second} {
		if got := p.BoundWait(d); got != d {
			t.Fatalf("BoundWait(%v): %v — the exact instructed wait passes through", d, got)
		}
	}
	if got := p.BoundWait(3600 * time.Second); got != 600*time.Second {
		t.Fatalf("BoundWait(3600s): %v, want the 600s cap — honoring it verbatim would hang the turn past any useful horizon", got)
	}
}

// TestProvider429Policy_MaxWaitExplicitOverride: an explicit MaxWait is
// authoritative (the ops lever for tighter/looser windows); a nil
// policy caps at the documented default.
func TestProvider429Policy_MaxWaitExplicitOverride(t *testing.T) {
	p := &Provider429Policy{MaxAttempts: 5, MaxWait: 45 * time.Second, BackoffCap: 10 * time.Second, Sleep: func(ctx context.Context, d time.Duration) error { return nil }}
	if got := p.BoundWait(300 * time.Second); got != 45*time.Second {
		t.Fatalf("explicit MaxWait (above the explicit BackoffCap): %v, want 45s", got)
	}
	var nilPolicy *Provider429Policy
	if got := nilPolicy.BoundWait(3600 * time.Second); got != 600*time.Second {
		t.Fatalf("nil policy BoundWait(3600s): %v, want the 600s default cap", got)
	}
}

// TestProvider429Policy_WorstCaseWaitBudget: (MaxAttempts-1) × the
// single-wait ceiling — the absolute worst case (every retry instructed
// at the cap). The ceiling is the LARGER of MaxWait and BackoffCap (an
// operator raising BackoffCap above MaxWait still fits the budget).
func TestProvider429Policy_WorstCaseWaitBudget(t *testing.T) {
	if got := Default429Policy().WorstCaseWaitBudget(); got != 40*time.Minute {
		t.Fatalf("default budget: %v, want 4 × 600s = 40m", got)
	}
	var nilPolicy *Provider429Policy
	if got := nilPolicy.WorstCaseWaitBudget(); got != 40*time.Minute {
		t.Fatalf("nil policy budget: %v, want the default 40m", got)
	}
	p := &Provider429Policy{MaxAttempts: 3, MaxWait: 50 * time.Second, BackoffCap: 60 * time.Second}
	if got := p.WorstCaseWaitBudget(); got != 2*60*time.Second {
		t.Fatalf("budget with BackoffCap>MaxWait: %v, want 2 × 60s (the ceiling is the larger)", got)
	}
	p2 := &Provider429Policy{MaxAttempts: 3, MaxWait: 50 * time.Second, BackoffCap: 10 * time.Second}
	if got := p2.WorstCaseWaitBudget(); got != 2*50*time.Second {
		t.Fatalf("budget with MaxWait>BackoffCap: %v, want 2 × 50s", got)
	}
	for _, n := range []int{0, 1, -3} {
		pd := &Provider429Policy{MaxAttempts: n}
		if got := pd.WorstCaseWaitBudget(); got != 0 {
			t.Fatalf("disable lever MaxAttempts=%d: budget %v, want 0 (a single attempt has no waits)", n, got)
		}
	}
}

// TestSendWith429Retry_InstructedWaitCappedAtMaxWait: a pathological
// instructed interval waits the cap — and the NOTICE says the wait the
// loop will actually take (one honest wait, one honest notice; never
// "retrying in 3600s" followed by a 600s wait).
func TestSendWith429Retry_InstructedWaitCappedAtMaxWait(t *testing.T) {
	const verbatim = `429 "No deployments available for selected model, Try again in 3600 seconds"`
	policy, waits := fakePolicy(5)
	var notices []string
	calls := 0
	msg, err := SendWith429Retry(context.Background(), policy, "s1", func(_ string, p session.Part) {
		notices = append(notices, p.Text)
	}, func() (*session.Message, error) {
		calls++
		if calls == 1 {
			return msg429(verbatim), nil
		}
		return msgOK(), nil
	})
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if msg == nil || msg.ID != msgOK().ID {
		t.Fatalf("the capped retry must land the normal completion: %+v", msg)
	}
	if calls != 2 {
		t.Fatalf("attempts: %d, want 2", calls)
	}
	if len(*waits) != 1 || (*waits)[0] != 600*time.Second {
		t.Fatalf("waits: %v, want exactly [600s] — the cap, not the instructed 3600s", *waits)
	}
	if len(notices) != 1 {
		t.Fatalf("notices: %d, want 1", len(notices))
	}
	if want := NoticePart(1, 5, 600*time.Second, verbatim).Text; notices[0] != want {
		t.Fatalf("notice must say the ACTUAL wait:\n got: %s\nwant: %s", notices[0], want)
	}
}

// TestSendWith429Retry_NilPolicyResolvesEnv: the nil-policy send resolves
// the env-resolved default through ONE point (Effective429Policy) — the
// env lever is honored on every send path, and the admission-budget
// queries can never disagree with the loop about the bound in force.
func TestSendWith429Retry_NilPolicyResolvesEnv(t *testing.T) {
	t.Setenv(Env429MaxAttempts, "2")
	const verbatim = `429 "No deployments available for selected model, Try again in 300 seconds"`
	calls := 0
	msg, err := SendWith429Retry(context.Background(), nil, "s1", nil, func() (*session.Message, error) {
		calls++
		return msg429(verbatim), nil
	})
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if calls != 2 {
		t.Fatalf("attempts: %d, want 2 (the env-resolved bound)", calls)
	}
	if msg == nil || msg.Error == nil || !strings.Contains(msg.Error.Message, "after 2 attempts") {
		t.Fatalf("env-resolved exhaustion: %+v", msg.Error)
	}
}
