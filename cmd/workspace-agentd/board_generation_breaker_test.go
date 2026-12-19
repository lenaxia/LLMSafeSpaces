// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// board_generation_breaker_test.go — the empty-turn circuit breaker's
// decision pins (2026-12-13 provider-exhaustion incident; PG-free —
// the platform arm's SQL behaviors are the BoardSuite pins in
// pkg/board/generation_health_integration_test.go).
//
// AC4b (born-red): "3 injected empty turns trip the breaker with cause
// attached" — on pre-fix code this file does not compile (the breaker
// class does not exist), the new-surface red state; the behavior-level
// red is demonstrated at the pkg/session + translation pins
// (turnfailure_test.go / turnfailure_pins_test.go), which fail on the
// pre-fix translation for every failure kind.

import (
	"context"
	"errors"
	"testing"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

type fakeGenerationSink struct {
	calls []generationReport
	err   error
	failN int // the first N calls fail
}

type generationReport struct {
	sessionID   string
	consecutive int
	lastErr     string
}

func (f *fakeGenerationSink) ReportGenerationUnhealthy(_ context.Context, sessionID string, consecutive int, lastErr string) error {
	if f.failN > 0 {
		f.failN--
		return errors.New("transport down")
	}
	f.calls = append(f.calls, generationReport{sessionID, consecutive, lastErr})
	return f.err
}

func newBreakerForTest(t *testing.T, threshold int, sink GenerationUnhealthySink) *generationBreaker {
	t.Helper()
	b := newGenerationBreaker(sink, nil)
	b.threshold = threshold
	return b
}

// AC4b: three injected zero-part turns trip the breaker; the report
// carries the streak and the captured cause.
func TestGenerationBreaker_ThreeEmptyTurnsTripWithCause(t *testing.T) {
	sink := &fakeGenerationSink{}
	b := newBreakerForTest(t, 3, sink)

	const verbatim = `429 "No deployments available for selected model, Try again in 300 seconds. Passed model=glm-5.3-flash"`
	// The pi pump's observation shape: the auto-retry events carry the
	// provider error verbatim with no message boundary (parts -1).
	b.observeAssistantTurn("s1", -1, verbatim)
	b.observeAssistantTurn("s1", 0, "")
	b.observeAssistantTurn("s1", 0, "")
	b.observeAssistantTurn("s1", 0, "") // trip
	if len(sink.calls) != 1 {
		t.Fatalf("reports: %d", len(sink.calls))
	}
	c := sink.calls[0]
	if c.sessionID != "s1" || c.consecutive != 3 || c.lastErr != verbatim {
		t.Fatalf("report: %+v", c)
	}
}

// The cause composes into the platform arm's typed condition.
func TestGenerationCausePrefixVerbatimAndCanonical(t *testing.T) {
	if got := board.GenerationCause(`429 FreeUsageLimitError`); got != board.GenerationUnhealthyCausePrefix+`429 FreeUsageLimitError` {
		t.Fatalf("cause: %q", got)
	}
	if got := board.GenerationCause(""); got != board.GenerationUnhealthyCausePrefix+board.GenerationUnhealthyCauseDefault {
		t.Fatalf("canonical cause: %q", got)
	}
	if got := board.GenerationCause(string(make([]byte, 600))); len(got) > len(board.GenerationUnhealthyCausePrefix)+512 {
		t.Fatalf("cause unbounded: %d bytes", len(got))
	}
}

// A turn with parts resets the streak and re-arms a tripped breaker.
func TestGenerationBreaker_ResetOnPartsTurn(t *testing.T) {
	sink := &fakeGenerationSink{}
	b := newBreakerForTest(t, 3, sink)
	b.observeAssistantTurn("s1", 0, "")
	b.observeAssistantTurn("s1", 0, "")
	b.observeAssistantTurn("s1", 0, "") // trip at three
	b.observeAssistantTurn("s1", 2, "")
	// Fresh episode: three NEW empty turns trip again (one more report).
	b.observeAssistantTurn("s1", 0, "")
	b.observeAssistantTurn("s1", 0, "")
	b.observeAssistantTurn("s1", 0, "")
	if len(sink.calls) != 2 {
		t.Fatalf("reports after re-arm: %d", len(sink.calls))
	}
}

// The breaker fires at every threshold CROSSING — the claim-episode
// boundary: the platform's audit event is deterministic per claim
// episode and its row guards no-op a repeat inside one episode, while a
// NEW episode (the cooldown requeue re-claimed the story) must re-report
// for the persistence rule to escalate. A once-per-latch breaker goes
// silent across re-claims of a still-dead gateway (no parts-bearing
// turn ever re-arms it) — the second episode's exhaustion never
// surfaces and the burn loop runs on (the chaos chain's first real
// execution caught exactly that).
func TestGenerationBreaker_FiresAtEveryThresholdCrossing(t *testing.T) {
	sink := &fakeGenerationSink{}
	b := newBreakerForTest(t, 3, sink)
	for i := 0; i < 6; i++ {
		b.observeAssistantTurn("s1", 0, "")
	}
	if len(sink.calls) != 2 {
		t.Fatalf("reports: %d (want one per threshold crossing)", len(sink.calls))
	}
	if sink.calls[0].consecutive != 3 || sink.calls[1].consecutive != 6 {
		t.Fatalf("crossings: %+v (want streaks 3 and 6)", sink.calls)
	}
}

// A failed report re-arms: the next observation re-fires (at-least-once;
// the platform side is idempotent per claim episode).
func TestGenerationBreaker_ReportFailureRears(t *testing.T) {
	sink := &fakeGenerationSink{failN: 1}
	b := newBreakerForTest(t, 3, sink)
	b.observeAssistantTurn("s1", 0, "")
	b.observeAssistantTurn("s1", 0, "")
	b.observeAssistantTurn("s1", 0, "") // trip: report fails, re-armed
	b.observeAssistantTurn("s1", 0, "") // the re-fire
	if len(sink.calls) != 1 {
		t.Fatalf("reports: %d", len(sink.calls))
	}
}

// Sessions are independent; a disabled breaker (threshold < 1) never
// fires.
func TestGenerationBreaker_SessionsIndependentAndDisable(t *testing.T) {
	sink := &fakeGenerationSink{}
	b := newBreakerForTest(t, 2, sink)
	b.observeAssistantTurn("a", 0, "")
	b.observeAssistantTurn("a", 0, "") // session a trips at 2
	b.observeAssistantTurn("b", 0, "") // session b's streak is its own
	if len(sink.calls) != 1 || sink.calls[0].sessionID != "a" {
		t.Fatalf("reports: %+v", sink.calls)
	}

	off := newBreakerForTest(t, 0, sink)
	for i := 0; i < 10; i++ {
		off.observeAssistantTurn("s", 0, "")
	}
	if len(sink.calls) != 1 {
		t.Fatal("a disabled breaker never reports")
	}
}

// The threshold resolver: default 3, env override, garbage falls back.
func TestGenerationBreakerThresholdEnv(t *testing.T) {
	t.Setenv("LLMSAFESPACES_BOARD_EMPTYTURNBREAKERTHRESHOLD", "5")
	if got := generationBreakerThreshold(); got != 5 {
		t.Fatalf("env override: %d", got)
	}
	t.Setenv("LLMSAFESPACES_BOARD_EMPTYTURNBREAKERTHRESHOLD", "bogus")
	if got := generationBreakerThreshold(); got != 3 {
		t.Fatalf("garbage env must fall back to the default: %d", got)
	}
	t.Setenv("LLMSAFESPACES_BOARD_EMPTYTURNBREAKERTHRESHOLD", "")
	if got := generationBreakerThreshold(); got != 3 {
		t.Fatalf("empty env must fall back to the default: %d", got)
	}
}
