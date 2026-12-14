// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

// provider429.go — the harness-agnostic provider-429 first line of
// defense (2026-12-13 provider-exhaustion incident, tsk-regal-rodeo-pricks).
//
// The incident: an exhausted gateway answered worker generations with
// 429s whose verbatim text carried the retry semantics ("No deployments
// available for selected model, Try again in 300 seconds") — and the
// harness bridges surfaced them as failed/empty turns with NO retry,
// NO notice, NO trace. The platform safety net (the sibling story's
// failed-turn surfacing + empty-turn breaker) only fires AFTER the
// turn has failed; this module is the FIRST line of defense INSIDE the
// harness bridges: a 429 that carries retry semantics is waited out
// and the SAME request re-issued (bounded), with a notice part emitted
// per retry so the pause is visible and intentional — never a hang.
//
// Division of labor (owner directive 2026-12-13): the sibling story
// owns the platform side (failed-turn surfacing, cause-class policy,
// breaker, probe); THIS module owns the bridge-level retry. The two
// compose: a retry that lands means the turn succeeds normally; a
// retry that exhausts returns the structured failed turn (the sibling
// story's shape) with the last verbatim provider error and the
// attempts-made count — a 429 path NEVER renders as a completed-empty
// turn.
//
// Harness-agnostic by construction: the classifier reads the VERBATIM
// provider error text (the gateway's own words are the diagnosis AND
// the wire — the provider call happens inside the harness process, so
// no HTTP Retry-After header ever reaches platform code; the interval
// rides the error text or is absent), the policy is one struct shared
// by both in-tree harness legs, and the notice is ONE normalized
// session.Part shape on both legs (pkg/agent/pi, pkg/agent/opencode).
// A third harness complies by driving its own send through
// SendWith429Retry.

import (
	"context"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// Env429MaxAttempts is the retry-bound knob (LLMSAFESPACES_PROVIDER429MAXATTEMPTS):
// the total attempt count per send including the first (default 5).
// Values < 1 disable retries entirely — a single attempt, every 429
// fails fast (the test lever; the breaker remains the safety net).
const Env429MaxAttempts = "LLMSAFESPACES_PROVIDER429MAXATTEMPTS"

// default429Attempts is the charter default: bounded retries, 5 total
// attempts ("attempt 2/5" — attempts are numbered out of the bound).
const default429Attempts = 5

// default429MaxWait is the default ceiling on one INSTRUCTED wait. The
// charter's exact-Retry-After waits (the incident's flagship "Try again
// in 300 seconds") pass through untouched; a pathological larger
// instruction ("Try again in 3600 seconds") waits the cap instead —
// bounded, visible, and it keeps the policy's worst case (and every
// driver's admission budget) FINITE.
const default429MaxWait = 600 * time.Second

// Provider429Policy is the bounded retry policy for retryable provider
// 429s. The zero value is not usable — construct via Default429Policy
// (env-resolved) or set every field explicitly.
type Provider429Policy struct {
	// MaxAttempts is the TOTAL attempt count per send (the first
	// request + up to MaxAttempts-1 retries). Default 5.
	MaxAttempts int
	// BackoffBase is the first backoff step for retryable 429s whose
	// error text carries NO parseable interval (the bounded
	// exponential backoff). Default 2s.
	BackoffBase time.Duration
	// BackoffCap bounds one backoff step (the exponential's ceiling).
	// Default 60s.
	BackoffCap time.Duration
	// MaxWait caps one INSTRUCTED wait: a gateway may instruct
	// arbitrarily long intervals ("Try again in 3600 seconds") and
	// honoring them verbatim would hang the in-flight turn past any
	// useful horizon and make the policy's worst case (and the delivery
	// driver's admission budget) unbounded. The cap keeps the wait
	// bounded and honest — the notice says the ACTUAL wait, the retries
	// stay bounded, and exhaustion still surfaces the last verbatim
	// error. Default 600s (2× the incident's flagship 300s window);
	// zero ⇒ the default.
	MaxWait time.Duration
	// Sleep waits out one interval. Injectable for tests (a fake clock
	// makes 300s waits instantaneous); nil = the real, ctx-aware wait
	// (a canceled send aborts its retry, never outlives it).
	Sleep func(ctx context.Context, d time.Duration) error
}

// Default429Policy resolves the production policy: MaxAttempts from
// Env429MaxAttempts (default 5; values < 1 disable retries), the
// documented backoff defaults, real sleep.
func Default429Policy() *Provider429Policy {
	p := &Provider429Policy{
		MaxAttempts: default429Attempts,
		BackoffBase: 2 * time.Second,
		BackoffCap:  60 * time.Second,
		MaxWait:     default429MaxWait,
	}
	if v, ok := os.LookupEnv(Env429MaxAttempts); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			p.MaxAttempts = n
		}
	}
	return p
}

// sleepCtx waits d or until ctx is done (a canceled send must not
// keep sleeping — the wait is part of the in-flight turn's context).
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Wait sleeps one interval under the policy's injectable clock. A nil
// Sleep (or one the adapter left unset) means the real, ctx-aware wait.
// Exported for the admitter-side retry loop (the adapters drive the
// shared SendWith429Retry, which uses it internally).
func (p *Provider429Policy) Wait(ctx context.Context, d time.Duration) error {
	if p != nil && p.Sleep != nil {
		return p.Sleep(ctx, d)
	}
	return sleepCtx(ctx, d)
}

// Effective429Policy resolves the policy a send actually runs under:
// an explicit policy is authoritative; nil is the env-resolved default.
// ONE resolution point for the retry loop (SendWith429Retry) and the
// drivers' budget queries (the adapters' nil-policy sends and the
// admission budget must never disagree about the bound in force).
func Effective429Policy(p *Provider429Policy) *Provider429Policy {
	if p != nil {
		return p
	}
	return Default429Policy()
}

// effective429MaxWait resolves the policy's single-wait ceiling: the
// larger of the instructed-wait cap and the backoff ceiling (both
// defaulted when unset). A nil policy is the documented default.
func (p *Provider429Policy) effective429MaxWait() time.Duration {
	maxWait, backoffCap := default429MaxWait, 60*time.Second
	if p != nil {
		if p.MaxWait > 0 {
			maxWait = p.MaxWait
		}
		if p.BackoffCap > 0 {
			backoffCap = p.BackoffCap
		}
	}
	if backoffCap > maxWait {
		return backoffCap
	}
	return maxWait
}

// BoundWait caps one honored wait at the policy's single-wait ceiling.
// The charter's exact-Retry-After waits (the incident's 300s) pass
// through untouched; a pathological larger instruction waits the cap —
// bounded. BOTH retry loops (SendWith429Retry and the admitter-side
// loop) call this BEFORE the notice is built and the wait is issued:
// one honest wait, one honest notice.
func (p *Provider429Policy) BoundWait(d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	if c := p.effective429MaxWait(); d > c {
		return c
	}
	return d
}

// WorstCaseWaitBudget is the worst-case wall clock the retry loop's
// WAITS can add to one send: (MaxAttempts-1) × the single-wait ceiling
// (every retry instructed at the cap — the absolute worst case). The
// delivery driver adds it to the DEFAULT admission budget so an
// instructed wait fits INSIDE the send's deadline instead of dying
// mid-wait (the admitter-retry-wait-3min-truncation finding, PR #2314
// review r3): the waits are part of the admission's contract, not an
// overrun of it. The disable lever (MaxAttempts < 1) has no waits —
// zero budget.
func (p *Provider429Policy) WorstCaseWaitBudget() time.Duration {
	attempts := default429Attempts
	if p != nil {
		if p.MaxAttempts > 0 {
			attempts = p.MaxAttempts
		} else {
			attempts = 1 // the disable lever: a single attempt, no waits
		}
	}
	waits := attempts - 1
	if waits <= 0 {
		return 0
	}
	return time.Duration(waits) * p.effective429MaxWait()
}

// BackoffStep is the bounded exponential step for attempt n (1-based
// retry number): base * 2^(n-1), capped. Exported for the admitter-side
// retry loop (same policy, one backoff shape).
func (p *Provider429Policy) BackoffStep(retry int) time.Duration {
	base, cap := 2*time.Second, 60*time.Second
	if p != nil {
		if p.BackoffBase > 0 {
			base = p.BackoffBase
		}
		if p.BackoffCap > 0 {
			cap = p.BackoffCap
		}
	}
	d := base
	for i := 1; i < retry; i++ {
		d *= 2
		if d >= cap {
			return cap
		}
	}
	if d > cap {
		return cap
	}
	return d
}

// --- Classification -----------------------------------------------------
//
// The verbatim provider error text is the wire. Signatures below are
// anchored to the OBSERVED gateway vocabulary (the 2026-12-13 incident
// transcripts) and are deliberately conservative: a text that does not
// carry a 429 signature is never retried by this module (other failure
// classes have their own ladders), and a 429 that carries NO retry
// semantics and NO quota signature falls to the bounded backoff (the
// transient-capacity assumption — the bound caps the damage and the
// sibling's breaker is the safety net).

var (
	// re429Token matches the numeric status where the gateway puts it:
	// "429 \"No deployments available…\"", "APIError 429: …",
	// "HTTP 429". A bare 429 anywhere as a whole token.
	re429Token = regexp.MustCompile(`(?:^|[^\d])429(?:[^\d]|$)`)
	// reRetryAfter parses the header-style echo: "Retry-After: 300",
	// "retry-after 120".
	reRetryAfter = regexp.MustCompile(`(?i)retry-?after["':=\s]+(\d+)`)
	// reTryAgainIn parses the gateway's own phrasing: "Try again in 300
	// seconds", "try again in 5 minutes", "retry in 30s".
	reTryAgainIn = regexp.MustCompile(`(?i)(?:try again|retry)[^.\n]*?in\s+(\d+)\s*(seconds?|secs?|s|minutes?|mins?|m)\b`)
	// reTryAgainBare marks retry semantics whose interval did not parse
	// (the malformed-Retry-After class): retry language present, no
	// number extracted.
	reTryAgainBare = regexp.MustCompile(`(?i)try again|retry`)
	// reQuota marks the waiting-cannot-help class: exhausted quotas and
	// free-tier limits (the FreeUsageLimitError family). Matched only
	// when NO retry interval parsed.
	reQuota = regexp.MustCompile(`(?i)freeusagelimit|usage.?limit|quota|free[- ]tier|billing|subscription`)
)

// Provider429Verdict is the classification of one provider error text.
type Provider429Verdict struct {
	// Retryable is true when waiting can help (an interval parsed, or
	// retry language without one — the backoff class).
	Retryable bool
	// Delay is the parsed instructed interval (exact wait). Zero with
	// UseBackoff false means "retry immediately" (Retry-After: 0).
	Delay time.Duration
	// UseBackoff is true when the error says retry but carries no
	// parseable interval — the policy's bounded exponential backoff
	// picks the wait instead.
	UseBackoff bool
}

// IsProvider429 reports whether the verbatim error text carries a 429
// signature at all. Everything else is not this module's business.
func IsProvider429(errText string) bool {
	if errText == "" {
		return false
	}
	if re429Token.MatchString(errText) {
		return true
	}
	l := strings.ToLower(errText)
	return strings.Contains(l, "too many requests") || strings.Contains(l, "rate limit")
}

// ClassifyProvider429 classifies one verbatim provider error text.
// is429=false means the text is not a 429 (the caller must not retry
// on it — other failure classes own their ladders).
//
// Class table (the charter's four classes + the conservative default):
//
//	capacity + interval    "…No deployments available… Try again in 300
//	                       seconds"            → retryable, exact delay
//	quota exhausted        "429 FreeUsageLimitError: free-tier
//	                       quota exhausted"    → NOT retryable (fail fast)
//	interval zero          "Retry-After: 0"     → retryable, delay 0
//	                       (immediate retry, still bounded)
//	malformed interval     "Try again in soon"  → retryable, backoff
//	no retry semantics,
//	no quota signature     "429 gateway busy"   → retryable, backoff
func ClassifyProvider429(errText string) (v Provider429Verdict, is429 bool) {
	if !IsProvider429(errText) {
		return Provider429Verdict{}, false
	}
	// An instructed interval wins over everything: the provider's own
	// words say waiting helps (even a quota text that echoes one).
	if m := reRetryAfter.FindStringSubmatch(errText); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil {
			return Provider429Verdict{Retryable: true, Delay: time.Duration(n) * time.Second}, true
		}
	}
	if m := reTryAgainIn.FindStringSubmatch(errText); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil {
			d := time.Duration(n) * time.Second
			switch strings.ToLower(m[2]) {
			case "minute", "minutes", "min", "mins", "m":
				d *= 60
			}
			return Provider429Verdict{Retryable: true, Delay: d}, true
		}
	}
	// Retry language without a parseable interval: the malformed class
	// (waiting is still what the error asks for; the backoff picks the
	// interval).
	if reTryAgainBare.MatchString(errText) {
		return Provider429Verdict{Retryable: true, UseBackoff: true}, true
	}
	// No retry semantics: an exhausted quota/waiting-cannot-help class
	// fails fast; any other bare 429 falls to the bounded backoff (the
	// transient-capacity assumption, capped by the bound).
	if reQuota.MatchString(errText) {
		return Provider429Verdict{}, true
	}
	return Provider429Verdict{Retryable: true, UseBackoff: true}, true
}

// classifyMessageError extracts the 429 verdict from a settled turn's
// message: only an assistant message that CARRIES a structured provider
// error is classifiable (the verbatim text rides Error.Message — the
// translation surfaces attach it; the sibling story's zero-part repair
// guarantees the silent-empty shape also carries one once merged).
func classifyMessageError(m *session.Message) (Provider429Verdict, bool) {
	if m == nil || m.Error == nil {
		return Provider429Verdict{}, false
	}
	return ClassifyProvider429(m.Error.Message)
}

// --- The retry loop ------------------------------------------------------

// NoticeSink is the bridge's transcript surface for one retry notice:
// the harness-agnostic normalized part (a text part carrying the
// notice line). Nil sinks are inert — the retry proceeds, the notice is
// logged by the adapter instead.
type NoticeSink func(sessionID string, part session.Part)

// NoticePart builds the normalized notice part — the ONE shape both
// harness legs emit (AC: the same normalized part on pi and opencode).
// The text is the charter's line: "provider rate-limited — retrying in
// 300s (attempt 2/5): <verbatim error>".
func NoticePart(attempt, maxAttempts int, delay time.Duration, verbatim string) session.Part {
	return session.Part{
		Type: session.PartText,
		ID:   "provider429-retry-" + strconv.Itoa(attempt),
		Text: NoticeText(attempt, maxAttempts, delay, verbatim),
	}
}

// NoticePartABI renders the normalized notice part in the ABI wire
// shape — the one conversion both in-pod emitters share (the pi seam's
// sink and the opencode admitter's publisher), so the live frame the
// session surface receives is identical regardless of which harness
// leg is retrying.
func NoticePartABI(attempt, maxAttempts int, delay time.Duration, verbatim string) *abiv1.Part {
	p := NoticePart(attempt, maxAttempts, delay, verbatim)
	return &abiv1.Part{
		Id:      p.ID,
		Type:    abiv1.PartType_PART_TYPE_TEXT,
		Payload: &abiv1.Part_Text{Text: p.Text},
	}
}

// NoticeText formats the notice line. The verbatim error rides INTACT
// (the gateway's words are the diagnosis); the interval and the
// attempt fraction make the pause legible ("300s", "attempt 2/5").
func NoticeText(attempt, maxAttempts int, delay time.Duration, verbatim string) string {
	var b strings.Builder
	b.WriteString("provider rate-limited — retrying in ")
	b.WriteString(FormatDelay(delay))
	b.WriteString(" (attempt ")
	b.WriteString(strconv.Itoa(attempt + 1))
	b.WriteString("/")
	b.WriteString(strconv.Itoa(maxAttempts))
	b.WriteString("): ")
	b.WriteString(verbatim)
	return b.String()
}

// FormatDelay renders one wait interval the way the notice line reads
// it: whole seconds ("300s"), zero ("0s").
func FormatDelay(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}
	return strconv.FormatInt(int64(d/time.Second), 10) + "s"
}

// ExhaustedText renders the retry-exhausted failed-turn reason: the
// last verbatim provider error FIRST (intact — the breaker and every
// diagnosis greps it), the attempts-made count after.
func ExhaustedText(verbatim string, attempts int) string {
	return verbatim + " (provider rate-limited — retries exhausted after " + strconv.Itoa(attempts) + " attempts)"
}

// SendWith429Retry drives ONE logical send — the SAME request, re-issued
// by the attempt closure — through the bounded provider-429 policy. It
// is the harness-agnostic first line of defense: retryable 429s wait
// their instructed interval (bounded backoff when none parses) and
// re-issue; quota 429s fail fast; exhaustion returns the structured
// failed turn with the last verbatim error and the attempts-made count.
//
// The contract (AC, 2026-12-13):
//   - the attempt closure re-issues the IDENTICAL request (same text,
//     same options, same session) — in-flight turn context is
//     preserved across retries: no charter re-entry, no new
//     platform-level user message, no delivery-key change;
//   - every retry emits the notice part through sink (nil = inert);
//   - a non-429 failure (or a non-retryable quota 429) returns the
//     attempt's result untouched — fail fast, no loop;
//   - exhaustion annotates the failed turn's error with the
//     attempts-made count (the verbatim error rides first);
//   - a canceled context aborts the wait and returns the context
//     error — the retry never outlives its send.
func SendWith429Retry(
	ctx context.Context,
	policy *Provider429Policy,
	sessionID string,
	sink NoticeSink,
	send func() (*session.Message, error),
) (*session.Message, error) {
	policy = Effective429Policy(policy) // nil = the env-resolved default — ONE resolution point
	max := policy.MaxAttempts           // an explicit policy is authoritative (0 = the disable lever)
	if max < 1 {
		max = 1 // the disable lever: a single attempt, every 429 fails fast
	}
	var (
		msg *session.Message
		err error
	)
	for attempt := 1; ; attempt++ {
		msg, err = send()
		if err != nil {
			return nil, err // harness-level send failure: not a 429 — its own ladder owns it
		}
		if msg == nil {
			return nil, nil
		}
		verdict, is429 := classifyMessageError(msg)
		if !is429 || !verdict.Retryable {
			return msg, nil // non-429, or the quota class: fail fast, no loop
		}
		if attempt >= max {
			// Exhaustion: the structured failed turn carries the last
			// verbatim provider error + the attempts-made count — the
			// turn NEVER renders completed-empty.
			if msg.Error != nil {
				msg.Error.Message = ExhaustedText(msg.Error.Message, attempt)
			}
			return msg, nil
		}
		delay := verdict.Delay
		if verdict.UseBackoff {
			delay = policy.BackoffStep(attempt)
		}
		// The instructed-wait cap BEFORE the notice and the wait: the
		// notice says the wait the loop will ACTUALLY take (one honest
		// wait, one honest notice — never "retrying in 3600s" followed by
		// a 600s wait).
		delay = policy.BoundWait(delay)
		if sink != nil {
			sink(sessionID, NoticePart(attempt, max, delay, msg.Error.Message))
		}
		if delay <= 0 {
			continue // an instructed zero interval retries immediately
		}
		if werr := policy.Wait(ctx, delay); werr != nil {
			// The send's context died during the wait: the in-flight
			// turn is over — surface the failed attempt annotated as
			// abandoned mid-retry rather than spinning on.
			if msg.Error != nil {
				msg.Error.Message = ExhaustedText(msg.Error.Message, attempt)
			}
			return msg, werr
		}
	}
}
