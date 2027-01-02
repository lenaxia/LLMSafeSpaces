// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// Package sendsettle is the harness-behavior contract's B1 suite:
// send/settle totality — every Send produces a settle or a typed
// failure, never silence (docs/harness-behavior-contract.md §B1, the
// #2313 contract restated at behavior level).
//
// ONE implementation parameterized by the harness handle (the owner
// directive's architecture rule): the taxonomy, the matrix, the retry-
// policy interactions, and the totality invariant are written ONCE and
// run across BOTH in-tree harness legs (pi, opencode) — the legs differ
// only in the scripted double their handle constructs, which lives in
// the adapter packages (pkg/agent/pi, pkg/agent/opencode — the
// per-harness wire translation is the adapters' domain,
// tests/harness/README.md's construction note).
//
// The suite drives the REAL production send path end to end: the
// adapter's Send (deliver → settle gate → authoritative read → the ONE
// provider-429 retry loop) against each leg's scripted harness, with
// every failure class of the L1 closed enum injected as the wire shape
// the harness produces for it. Each cell asserts the B1 totality: the
// send resolves to EITHER a settled message (Error nil, non-empty
// parts, the scripted output riding) OR a typed failure
// (ErrCodeProviderError with the verbatim reason — the gateway's own
// words) — never silence (the completed-empty turn, the 2026-12-13
// incident's shape). The empty-turn class is the born-red arm: on a
// tree without the zero-part repair it reddens (documented A/B in the
// worklog).
package sendsettle

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"go.uber.org/zap"
)

// The incident's verbatim gateway texts — the same anchors the in-tree
// pins use (pkg/agent/pi/provider429_pins_test.go,
// pkg/agent/opencode/provider429_pins_test.go), byte-identical across
// the legs: the gateway's own words are the diagnosis AND the wire.
const (
	verbatimCapacity429  = `429 "No deployments available for selected model, Try again in 300 seconds. Passed model=glm-5.3-flash"`
	verbatimFreeLimit429 = `429 FreeUsageLimitError: free-tier quota exhausted`
	verbatim5xx          = `500 Internal Server Error: upstream generation failed`
	verbatimMidstream    = `terminated`
	verbatimTimeout      = `context deadline exceeded: generation did not complete within 60s`
	verbatimAuth         = `401 Unauthorized: invalid API key for provider gateway`
	verbatimUnknown      = `unknown gateway failure: zorp-17 protocol mismatch`
)

const (
	suiteSessionID  = "sess-sendsettle"
	theGoldenPrompt = "the golden prompt"
	settledAnswer   = "the scripted settled answer"
)

// turnSpec is the suite's harness-agnostic one-turn descriptor (the
// same five fields every in-tree scripted double accepts). Each leg's
// handle translates it into its adapter's ScriptedTurn — the
// per-harness wire translation lives at the handle, a field copy; the
// assertions below are written ONCE.
type turnSpec struct {
	text        string
	verbatim    string
	zeroPart    bool
	partial     bool
	partialText string
}

var settledTurnSpec = turnSpec{text: settledAnswer}

// thePartialContent is the content the partial-stream-death arm emits
// before the scripted break (the preservation assertion reads it off
// the settled transcript message).
const thePartialContent = "the answer begins — partial"

// expected is one matrix cell's expected outcome under one retry
// policy.
type expected struct {
	settle    bool            // the send settles (else: a typed failure)
	reason    string          // the exact expected typed-failure reason ("" when settle)
	attempts  int             // the prompt attempts the harness must receive
	notices   int             // the provider-429 retry notices emitted
	waits     []time.Duration // the waits the policy's clock must record, in order
	partsKept bool            // the partial-stream death arm: the emitted content must survive
}

// taxonomyClass is one failure class of the L1 closed enum (the
// contract's B1 bounds) — plus the success settle and the born-red
// empty-turn class — with the expected outcome under each retry
// policy.
type taxonomyClass struct {
	name         string
	turn         turnSpec // the attempt-1 scripted shape
	everyAttempt bool     // the failure repeats on every attempt
	on           expected // the graceful retry ON (bounded 3-attempt policy)
	off          expected // the graceful retry OFF (single attempt)
}

// exhaustionReason composes the retry-exhausted failed-turn reason the
// ONE retry loop annotates (the last verbatim error FIRST, the
// attempts-made count after — pkg/agent.ExhaustedText).
func exhaustionReason(verbatim string, attempts int) string {
	return agent.ExhaustedText(verbatim, attempts)
}

// taxonomy is the full failure taxonomy the suite walks: every class
// the adapter can emit, injected as the wire shape the harness
// produces for it, under both retry policies, on both legs.
func taxonomy() []taxonomyClass {
	return []taxonomyClass{
		{
			// The success path: every deliverable send settles with the
			// output (B1's settle arm).
			name: "success_settles_with_output",
			turn: settledTurnSpec,
			on:   expected{settle: true, attempts: 1},
			off:  expected{settle: true, attempts: 1},
		},
		{
			// Provider 429 (capacity): the incident's verbatim text with
			// its instructed interval. Retry ON: the graceful retry waits
			// the instructed 300s and re-issues the IDENTICAL request —
			// the same-request re-issue lands as a normal completion.
			// Retry OFF: the single attempt fails typed (the exhaustion
			// annotation composes after the verbatim — the breaker/sib-
			// ling surfacing is that shape's net).
			name: "429_capacity_graceful_retry_lands",
			turn: turnSpec{verbatim: verbatimCapacity429},
			on: expected{
				settle:   true,
				attempts: 2,
				notices:  1,
				waits:    []time.Duration{300 * time.Second},
			},
			off: expected{
				settle:   false,
				reason:   exhaustionReason(verbatimCapacity429, 1),
				attempts: 1,
			},
		},
		{
			// Provider 429 (capacity), exhausted: the bound is REAL —
			// every attempt fails and the structured failed turn carries
			// the LAST verbatim error first + the attempts-made count,
			// never a completed-empty turn.
			name:         "429_capacity_exhaustion_is_typed",
			turn:         turnSpec{verbatim: verbatimCapacity429},
			everyAttempt: true,
			on: expected{
				reason:   exhaustionReason(verbatimCapacity429, 3),
				attempts: 3,
				notices:  2,
				waits:    []time.Duration{300 * time.Second, 300 * time.Second},
			},
			off: expected{
				reason:   exhaustionReason(verbatimCapacity429, 1),
				attempts: 1,
			},
		},
		{
			// Provider 429 (free-limit/quota): waiting cannot help — the
			// graceful retry MUST NOT engage even when ON (fail fast;
			// the verbatim rides).
			name:         "429_free_limit_fails_fast",
			turn:         turnSpec{verbatim: verbatimFreeLimit429},
			everyAttempt: true,
			on: expected{
				reason:   verbatimFreeLimit429,
				attempts: 1,
			},
			off: expected{
				reason:   verbatimFreeLimit429,
				attempts: 1,
			},
		},
		{
			// Provider 5xx: not a 429 — the retry loop passes the result
			// through untouched (other classes own their ladders); the
			// verbatim rides.
			name:         "provider_5xx_typed_verbatim",
			turn:         turnSpec{verbatim: verbatim5xx},
			everyAttempt: true,
			on: expected{
				reason:   verbatim5xx,
				attempts: 1,
			},
			off: expected{
				reason:   verbatim5xx,
				attempts: 1,
			},
		},
		{
			// Mid-stream break: the harness's own stream-death verdict
			// rides verbatim.
			name:         "midstream_break_typed_verbatim",
			turn:         turnSpec{verbatim: verbatimMidstream},
			everyAttempt: true,
			on: expected{
				reason:   verbatimMidstream,
				attempts: 1,
			},
			off: expected{
				reason:   verbatimMidstream,
				attempts: 1,
			},
		},
		{
			// Partial-stream death: content WAS emitted, then the stream
			// broke — the transcript keeps the partial content AND the
			// structured failure marker (never a silent truncation).
			name:         "partial_stream_death_preserves_parts",
			turn:         turnSpec{verbatim: verbatimMidstream, partial: true, partialText: thePartialContent},
			everyAttempt: true,
			on: expected{
				reason:    verbatimMidstream,
				attempts:  1,
				partsKept: true,
			},
			off: expected{
				reason:    verbatimMidstream,
				attempts:  1,
				partsKept: true,
			},
		},
		{
			// Timeout: the deadline verbatim rides (no 429 signature —
			// never retried by the graceful loop).
			name:         "timeout_typed_verbatim",
			turn:         turnSpec{verbatim: verbatimTimeout},
			everyAttempt: true,
			on: expected{
				reason:   verbatimTimeout,
				attempts: 1,
			},
			off: expected{
				reason:   verbatimTimeout,
				attempts: 1,
			},
		},
		{
			// Auth failure: the 401 verbatim rides.
			name:         "auth_failure_typed_verbatim",
			turn:         turnSpec{verbatim: verbatimAuth},
			everyAttempt: true,
			on: expected{
				reason:   verbatimAuth,
				attempts: 1,
			},
			off: expected{
				reason:   verbatimAuth,
				attempts: 1,
			},
		},
		{
			// Unknown: an unclassifiable failure text is still typed —
			// verbatim, no silence, no retry.
			name:         "unknown_failure_typed_verbatim",
			turn:         turnSpec{verbatim: verbatimUnknown},
			everyAttempt: true,
			on: expected{
				reason:   verbatimUnknown,
				attempts: 1,
			},
			off: expected{
				reason:   verbatimUnknown,
				attempts: 1,
			},
		},
		{
			// THE BORN-RED CLASS: the empty turn — the provider answers
			// with a clean record and NO content (the 2026-12-13 shape:
			// four completed-empty turns while the sidecar carried the
			// verbatim 429). No verbatim exists; the ONE classifier
			// repairs the shape into the canonical typed failure. On a
			// tree without the zero-part repair this arm reddens — the
			// suite's born-red leg (the B1 invariant against silence).
			name:         "empty_turn_silence_born_red",
			turn:         turnSpec{zeroPart: true},
			everyAttempt: true,
			on: expected{
				reason:   session.ZeroPartTurnReason,
				attempts: 1,
			},
			off: expected{
				reason:   session.ZeroPartTurnReason,
				attempts: 1,
			},
		},
	}
}

// --- The harness legs -----------------------------------------------------

// scriptedSession is the ONE session-level seam the suite drives: the
// production adapter's Send under a policy, the scripted per-attempt
// turns, and the attempt evidence (the same-request re-issue).
type scriptedSession interface {
	arm(script func(attempt int) turnSpec)
	send(ctx context.Context, text string) (*session.Message, error)
	promptAttempts() int
	promptTexts() []string
}

// harnessLeg is the suite's ONE handle type: the harness id + the
// constructor of its scripted world (the double from the adapter
// package — never a suite-local fake).
type harnessLeg struct {
	name  string
	start func(t *testing.T, policy *agent.Provider429Policy, notices *[]session.Part) scriptedSession
}

func legs() []harnessLeg {
	return []harnessLeg{
		{
			name:  "pi",
			start: startPiLeg,
		},
		{
			name:  "opencode",
			start: startOcLeg,
		},
	}
}

// startPiLeg builds the pi leg's world: the adapter package's exported
// scripted harness (Transport over a scripted session dir) wired into
// the production pi.Adapter with the cell's policy + notice sink.
func startPiLeg(t *testing.T, policy *agent.Provider429Policy, notices *[]session.Part) scriptedSession {
	t.Helper()
	h := pi.NewScriptedHarness(t.TempDir())
	opts := []pi.AdapterOption{pi.With429Policy(policy)}
	if notices != nil {
		opts = append(opts, pi.With429NoticeSink(func(_ string, p session.Part) {
			*notices = append(*notices, p)
		}))
	}
	ad := pi.NewAdapter(h, nil, opts...)
	return &piLegSession{h: h, ad: ad}
}

type piLegSession struct {
	h  *pi.ScriptedHarness
	ad *pi.Adapter
}

func (s *piLegSession) arm(script func(attempt int) turnSpec) {
	s.h.ArmTurns(func(n int) pi.ScriptedTurn {
		ts := script(n)
		return pi.ScriptedTurn{
			Text:        ts.text,
			Verbatim:    ts.verbatim,
			ZeroPart:    ts.zeroPart,
			Partial:     ts.partial,
			PartialText: ts.partialText,
		}
	})
}

func (s *piLegSession) send(ctx context.Context, text string) (*session.Message, error) {
	return s.ad.Send(ctx, "suite-user", "suite-ws", suiteSessionID, text, session.SendOpts{})
}

func (s *piLegSession) promptAttempts() int { return len(s.h.PromptTexts()) }
func (s *piLegSession) promptTexts() []string {
	return s.h.PromptTexts()
}

// startOcLeg builds the opencode leg's world: the adapter package's
// exported scripted harness (the 2.x wire over an httptest server)
// wired into the production opencode.Adapter — the generation probe
// gates the 2.x generation and Send rides the inbox prompt + the
// message-store await (the declared witness.settle binding).
func startOcLeg(t *testing.T, policy *agent.Provider429Policy, notices *[]session.Part) scriptedSession {
	t.Helper()
	h := opencode.NewScriptedHarness(suiteSessionID)
	t.Cleanup(h.Close)
	opts := []opencode.AdapterOption{opencode.With429Policy(policy)}
	if notices != nil {
		opts = append(opts, opencode.With429NoticeSink(func(_ string, p session.Part) {
			*notices = append(*notices, p)
		}))
	}
	ad := h.Adapter(zap.NewNop(), opts...)
	return &ocLegSession{h: h, ad: ad}
}

type ocLegSession struct {
	h  *opencode.ScriptedHarness
	ad *opencode.Adapter
}

func (s *ocLegSession) arm(script func(attempt int) turnSpec) {
	s.h.ArmTurns(func(n int) opencode.ScriptedTurn {
		ts := script(n)
		return opencode.ScriptedTurn{
			Text:        ts.text,
			Verbatim:    ts.verbatim,
			ZeroPart:    ts.zeroPart,
			Partial:     ts.partial,
			PartialText: ts.partialText,
		}
	})
}

func (s *ocLegSession) send(ctx context.Context, text string) (*session.Message, error) {
	return s.ad.Send(ctx, "suite-user", "suite-ws", suiteSessionID, text, session.SendOpts{})
}

func (s *ocLegSession) promptAttempts() int { return len(s.h.MessageBodies()) }
func (s *ocLegSession) promptTexts() []string {
	bodies := s.h.MessageBodies()
	out := make([]string, 0, len(bodies))
	for _, b := range bodies {
		out = append(out, promptTextOfBody(b))
	}
	return out
}

// promptTextOfBody extracts the prompt text of one recorded 2.x prompt
// body (the flat {"text", "delivery"} inbox body — the body IS the
// request the adapter re-issued; a parse failure returns the raw body
// so the same-request assertion fails loudly on it).
func promptTextOfBody(body string) string {
	var payload struct {
		Text *string `json:"text"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil || payload.Text == nil {
		return body // not the golden prompt — the assertion names it
	}
	return *payload.Text
}

// --- The retry policies ---------------------------------------------------

// retryOnPolicy is the graceful retry ON: the bounded policy (3 total
// attempts) with an injectable clock so instructed waits record
// instantly.
func retryOnPolicy(waits *[]time.Duration) *agent.Provider429Policy {
	return &agent.Provider429Policy{
		MaxAttempts: 3,
		BackoffBase: 2 * time.Second,
		BackoffCap:  60 * time.Second,
		Sleep: func(_ context.Context, d time.Duration) error {
			*waits = append(*waits, d)
			return nil
		},
	}
}

// retryOffPolicy is the graceful retry OFF: the single-attempt shape
// (the disable lever's bounded form) — every retryable 429 fails fast.
// The clock stays armed: any wait under this policy is a violation the
// waits assertion catches.
func retryOffPolicy(waits *[]time.Duration) *agent.Provider429Policy {
	return &agent.Provider429Policy{
		MaxAttempts: 1,
		Sleep: func(_ context.Context, d time.Duration) error {
			*waits = append(*waits, d)
			return nil
		},
	}
}

// --- The totality classifier ---------------------------------------------

type outcomeKind int

const (
	outcomeSettled outcomeKind = iota
	outcomeTyped
	outcomeSilence
)

// classifyOutcome is the suite's ONE totality classifier: a send's
// outcome is settled (a projectable message — non-empty parts, no
// error), typed (a failure marker — the message's structured error or
// the send's own error return), or SILENCE (the B1 violation: a
// completed-empty turn, a nil-nil return — the send returned and was
// never heard from again).
func classifyOutcome(msg *session.Message, err error) (outcomeKind, string) {
	if err != nil {
		return outcomeTyped, err.Error()
	}
	if msg == nil {
		return outcomeSilence, "send returned (nil, nil) — the turn vanished"
	}
	if msg.Error != nil {
		return outcomeTyped, msg.Error.Message
	}
	if len(msg.Parts) == 0 {
		return outcomeSilence, "completed-empty assistant turn (the 2026-12-13 silence shape)"
	}
	return outcomeSettled, ""
}

// --- The matrix -----------------------------------------------------------

// TestHarnessSendSettleTotality is the taxonomy matrix: every failure
// class × both harness legs × both retry policies, each cell asserting
// the B1 totality (settle-or-typed, never silence) with the verbatim
// reason where one exists. The ledger accumulates every cell's outcome;
// the closing assertion walks the full matrix and fails LOUDLY on any
// silence — the B1 invariant asserted exhaustively.
func TestHarnessSendSettleTotality(t *testing.T) {
	type ledgerRow struct {
		leg, class, policy string
		outcome            outcomeKind
		detail             string
	}
	var (
		ledger  []ledgerRow
		silence []string
	)

	script := func(tc taxonomyClass) func(attempt int) turnSpec {
		return func(n int) turnSpec {
			if n == 1 || tc.everyAttempt {
				return tc.turn
			}
			return settledTurnSpec // the retry lands: attempt ≥ 2 settles
		}
	}

	for _, leg := range legs() {
		for _, tc := range taxonomy() {
			for _, mode := range []struct {
				name   string
				want   expected
				policy func(waits *[]time.Duration) *agent.Provider429Policy
			}{
				{"retry_on", tc.on, retryOnPolicy},
				{"retry_off", tc.off, retryOffPolicy},
			} {
				cell := leg.name + "/" + tc.name + "/" + mode.name
				t.Run(cell, func(t *testing.T) {
					waits := &[]time.Duration{}
					var notices []session.Part
					world := leg.start(t, mode.policy(waits), &notices)
					world.arm(script(tc))

					msg, err := world.send(context.Background(), theGoldenPrompt)

					// The B1 totality: settled-or-typed, NEVER silence.
					outcome, detail := classifyOutcome(msg, err)
					ledger = append(ledger, ledgerRow{leg: leg.name, class: tc.name, policy: mode.name, outcome: outcome, detail: detail})
					if outcome == outcomeSilence {
						silence = append(silence, cell+": "+detail)
						t.Fatalf("B1 VIOLATION — send produced SILENCE: %s", detail)
					}

					// The same-request evidence: every attempt re-issues
					// the IDENTICAL prompt (no re-derivation, no charter
					// re-entry).
					if got := world.promptAttempts(); got != mode.want.attempts {
						t.Fatalf("prompt attempts: %d, want %d", got, mode.want.attempts)
					}
					texts := world.promptTexts()
					for i, p := range texts {
						if p != theGoldenPrompt {
							t.Fatalf("attempt %d re-issued %q — retries must re-issue the IDENTICAL request", i+1, p)
						}
					}

					// The notice + wait ledger (the graceful retry's
					// visible, bounded pause).
					if len(notices) != mode.want.notices {
						t.Fatalf("retry notices: %d, want %d", len(notices), mode.want.notices)
					}
					if mode.want.notices > 0 && tc.turn.verbatim != "" {
						for _, n := range notices {
							if !strings.Contains(n.Text, tc.turn.verbatim) {
								t.Fatalf("retry notice lost the verbatim: %q", n.Text)
							}
						}
					}
					if len(*waits) != len(mode.want.waits) {
						t.Fatalf("policy waits: %v, want %v", *waits, mode.want.waits)
					}
					for i, w := range mode.want.waits {
						if (*waits)[i] != w {
							t.Fatalf("wait %d: %v, want %v", i, (*waits)[i], w)
						}
					}

					// The cell's own expectation.
					if mode.want.settle {
						requireSettle(t, msg, err, settledAnswer)
						return
					}
					requireTyped(t, msg, err, tc, mode.want)
				})
			}
		}
	}

	// The totality invariant, exhaustively: every cell of the full
	// matrix produced settled-or-typed — ZERO silence, no unmarked
	// turn, no send-never-heard-from-again. A red here names every
	// silent cell.
	if len(ledger) != len(legs())*len(taxonomy())*2 {
		t.Fatalf("matrix walk incomplete: %d cells ran, want %d (every leg × class × policy must resolve)", len(ledger), len(legs())*len(taxonomy())*2)
	}
	if len(silence) > 0 {
		t.Fatalf("B1 totality violated on %d/%d matrix cells — SILENCE:\n  %s",
			len(silence), len(ledger), strings.Join(silence, "\n  "))
	}
}

// TestHarnessSendSettleSuccessPath is the success path, named: every
// deliverable send settles with the output — a non-empty projectable
// message whose text part carries the scripted answer, on both legs
// under both retry policies.
func TestHarnessSendSettleSuccessPath(t *testing.T) {
	for _, leg := range legs() {
		for _, policyMode := range []string{"retry_on", "retry_off"} {
			t.Run(leg.name+"/"+policyMode, func(t *testing.T) {
				waits := &[]time.Duration{}
				policy := retryOnPolicy(waits)
				if policyMode == "retry_off" {
					policy = retryOffPolicy(waits)
				}
				world := leg.start(t, policy, nil)
				world.arm(func(int) turnSpec { return settledTurnSpec })

				msg, err := world.send(context.Background(), theGoldenPrompt)
				requireSettle(t, msg, err, settledAnswer)
			})
		}
	}
}

// requireSettle asserts the settle arm: a projectable message — Error
// nil, non-empty parts, the scripted output riding the text part.
func requireSettle(t *testing.T, msg *session.Message, err error, wantText string) {
	t.Helper()
	if err != nil {
		t.Fatalf("send failed (want settle): %v", err)
	}
	if msg == nil {
		t.Fatal("send returned nil message (want settle)")
	}
	if msg.Error != nil {
		t.Fatalf("settled turn carries a failure marker: %+v", msg.Error)
	}
	if len(msg.Parts) == 0 {
		t.Fatal("settled turn carries no parts — not projectable")
	}
	found := false
	for _, p := range msg.Parts {
		if p.Type == session.PartText && p.Text == wantText {
			found = true
		}
	}
	if !found {
		t.Fatalf("settled turn does not carry the output %q: %+v", wantText, msg.Parts)
	}
}

// requireTyped asserts the typed-failure arm: the structured provider
// error with the cell's expected reason — verbatim where the gateway
// spoke, canonical where none exists — plus the partial-content
// preservation on the partial arm.
func requireTyped(t *testing.T, msg *session.Message, err error, tc taxonomyClass, want expected) {
	t.Helper()
	if err != nil {
		// A harness-level send error is typed too, but the injected
		// provider classes must surface through the translation as
		// failed-with-reason TURNS — the transport ladder failing here
		// would mean the wire shape the suite injected never reached
		// the classifier.
		t.Fatalf("send returned a harness-level error (want a typed failed turn): %v", err)
	}
	if msg == nil {
		t.Fatalf("class %s: send returned nil with no error — silence, not a typed failure", tc.name)
	}
	if msg.Error == nil {
		t.Fatalf("class %s rendered WITHOUT a failure marker (want typed with reason %q): %+v", tc.name, want.reason, msg)
	}
	wantCode := session.ErrCodeProviderError
	if want.reason == session.ZeroPartTurnReason {
		wantCode = session.ErrCodeEmptyCompletion // design 0081 §3B: nothing observed
	}
	if msg.Error.Code != wantCode {
		t.Fatalf("class %s: error code %q, want %q", tc.name, msg.Error.Code, wantCode)
	}
	if msg.Error.Message != want.reason {
		t.Fatalf("class %s: reason %q, want %q (the verbatim-or-canonical reason must ride intact)", tc.name, msg.Error.Message, want.reason)
	}
	if want.partsKept {
		found := false
		for _, p := range msg.Parts {
			if p.Type == session.PartText && strings.Contains(p.Text, tc.turn.partialText) {
				found = true
			}
		}
		if !found {
			t.Fatalf("class %s: partial content NOT preserved: %+v", tc.name, msg.Parts)
		}
	}
}
