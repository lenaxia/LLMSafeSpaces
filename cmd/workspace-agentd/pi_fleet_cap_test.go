// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_fleet_cap_test.go — the C1 hard-fleet-cap pins (the 2026-12-18
// incident): the reap's activity-keyed TTLs reset on every attach, so
// the re-attach storm outgrew every clock and the fleet hit 191
// children against a cap that existed only as an observability field.
// The cap is a COUNT — the one bound an attach cannot outgrow. The
// pins hold:
//
//   - eviction: an over-cap attach evicts the never-commanded /
//     least-recently-active idle children (LRU, deterministic) and the
//     new attach succeeds — the evicted session re-attaches on demand
//     past its recorded epoch (the #1627 reversible contract);
//   - refusal: a fleet of all-busy children refuses with the typed
//     ErrPiFleetCapReached (a mid-turn is never killed for capacity —
//     the settle contract's busy truth);
//   - the prompt-race guard: a child commanded within the quiet window
//     is NOT evictable even though the settle contract already sees it
//     idle (the prompt→first-write gap);
//   - the direct-construction posture: cap 0 keeps today's unlimited
//     semantics (the unarmed zero value).

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// capFixture builds a per-session policy with the fleet cap armed
// (the supervisor's env arm shape: the config rides the reap struct).
func capFixture(t *testing.T, fleetCap int) *piPolicyFixture {
	f := newPerSessionFixture(t)
	f.policy.reap = reapConfig{
		childCap:         fleetCap,
		idleTTL:          15 * time.Minute,
		neverPromptedTTL: 5 * time.Minute,
	}
	return f
}

// busyChildren counts the aggregator's mid-turn truth.
func busyChildren(p *processPerSessionPolicy) map[string]bool {
	return p.agg.busySessions()
}

func TestPiPolicyFleetCapEvictsIdleLRU(t *testing.T) {
	f := capFixture(t, 2)

	h1 := attachWait(t, f.policy, "s-one")
	attachWait(t, f.policy, "s-two")
	require.Len(t, f.policy.childIDs(), 2)

	// The third attach is over cap: both children are idle and never
	// commanded (cmdAt zero — the re-attach storm's shape), so the
	// oldest-attached (s-one) is evicted and the attach succeeds.
	h3 := attachWait(t, f.policy, "s-three")
	require.NotNil(t, h3)
	ids := f.policy.childIDs()
	require.Len(t, ids, 2)
	require.Contains(t, ids, "s-three")
	require.Contains(t, ids, "s-two")
	require.NotContains(t, ids, "s-one", "the LRU victim was evicted")

	// The evicted session re-attaches on demand, seeded past its
	// predecessor's epoch (the dedupe loss guard).
	h1b := attachWait(t, f.policy, "s-one")
	require.NotNil(t, h1b)
	require.Greater(t, h1b.Generation(), h1.Generation(),
		"the re-attach seeds past the evicted child's generation")

	require.NoError(t, f.policy.Shutdown(context.Background()))
}

func TestPiPolicyFleetCapEvictsOldestCommandedFirst(t *testing.T) {
	f := capFixture(t, 2)

	attachWait(t, f.policy, "s-old")
	hMid := attachWait(t, f.policy, "s-mid")
	f.writeScript("s-mid", evtAgentStart, evtUserEnd, evtAssistant, evtAgentEnd, evtSettled)
	prompt(t, hMid) // s-mid is commanded (recently) — s-old is not

	// Both idle; s-mid's command is inside the quiet window, s-old was
	// never commanded: s-old is the victim even though s-mid attached
	// later... wait — s-old attached FIRST and was never commanded
	// (cmdAt zero sorts first); s-mid was commanded seconds ago. The
	// LRU order must pick s-old, and the quiet window must not flip it.
	hNew := attachWait(t, f.policy, "s-new")
	require.NotNil(t, hNew)
	ids := f.policy.childIDs()
	require.Len(t, ids, 2)
	require.NotContains(t, ids, "s-old", "the never-commanded child is the victim")
	require.Contains(t, ids, "s-mid", "the quiet-window child survives")

	require.NoError(t, f.policy.Shutdown(context.Background()))
}

func TestPiPolicyFleetCapRefusesWhenAllBusy(t *testing.T) {
	f := capFixture(t, 2)

	// Both children mid-turn (started, never settled): the settle
	// contract's busy truth.
	f.writeScript("s-busy-a", evtAgentStart, evtUserEnd, evtRetryStart, evtRetryEnd)
	f.writeScript("s-busy-b", evtAgentStart, evtUserEnd, evtRetryStart, evtRetryEnd)
	ha := attachWait(t, f.policy, "s-busy-a")
	hb := attachWait(t, f.policy, "s-busy-b")
	prompt(t, ha)
	prompt(t, hb)
	require.Eventually(t, func() bool {
		b := busyChildren(f.policy)
		return b["s-busy-a"] && b["s-busy-b"]
	}, 10*time.Second, 50*time.Millisecond, "both children mid-turn")

	_, err := f.policy.Attach(context.Background(), "s-c")
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrPiFleetCapReached),
		"a all-busy fleet refuses with the typed cap error, got: %v", err)

	// The refusal left the fleet untouched: no victim was killed.
	ids := f.policy.childIDs()
	require.Len(t, ids, 2)
	require.Contains(t, ids, "s-busy-a")
	require.Contains(t, ids, "s-busy-b")

	require.NoError(t, f.policy.Shutdown(context.Background()))
}

func TestPiPolicyFleetCapQuietWindowProtectsRecentCommand(t *testing.T) {
	f := capFixture(t, 2)

	attachWait(t, f.policy, "s-idle-old")
	hb := attachWait(t, f.policy, "s-idle-recent")
	f.writeScript("s-idle-recent", evtAgentStart, evtUserEnd, evtAssistant, evtAgentEnd, evtSettled)
	prompt(t, hb) // completed a turn seconds ago: idle by the settle contract, commanded inside the window

	// s-idle-old was never commanded (evictable); the cap evicts IT —
	// and even if it were busy, a fleet whose only other child was
	// commanded seconds ago must refuse, never evict mid-prompt.
	_, err := f.policy.Attach(context.Background(), "s-new")
	require.NoError(t, err)
	ids := f.policy.childIDs()
	require.Len(t, ids, 2)
	require.Contains(t, ids, "s-idle-recent", "the quiet-window child survives the eviction")

	// Now both remaining children are recently commanded (s-new was
	// just attached — attach alone does not command; command s-new to
	// enter its quiet window), so a third attach finds no evictable.
	f.writeScript("s-new", evtAgentStart, evtUserEnd, evtAssistant, evtAgentEnd, evtSettled)
	hn, _ := f.policy.Attach(context.Background(), "s-new")
	require.NotNil(t, hn)
	prompt(t, hn)
	require.Eventually(t, func() bool {
		b := busyChildren(f.policy)
		return !b["s-idle-recent"] && !b["s-new"] // both settled → idle
	}, 10*time.Second, 50*time.Millisecond)

	_, err = f.policy.Attach(context.Background(), "s-fresh")
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrPiFleetCapReached))

	require.NoError(t, f.policy.Shutdown(context.Background()))
}

func TestPiPolicyFleetCapDisabledWhenUnarmed(t *testing.T) {
	// The direct-construction posture (reap zero value): unlimited
	// attaches — today's semantics byte-identical.
	f := newPerSessionFixture(t)
	f.policy.reap = reapConfig{} // explicitly unarmed
	for _, id := range []string{"s-a", "s-b", "s-c", "s-d", "s-e"} {
		attachWait(t, f.policy, id)
	}
	require.Len(t, f.policy.childIDs(), 5)
	require.NoError(t, f.policy.Shutdown(context.Background()))
}

func TestAttachErrorStatusMapsCapTo429(t *testing.T) {
	require.Equal(t, 429, attachErrorStatus(ErrPiFleetCapReached))
	require.Equal(t, 502, attachErrorStatus(errors.New("pi per-session policy: session \"x\" supervisor exited")))
}

// The eviction's stop must run OFF the policy lock: a concurrent attach
// during a victim's graceful ladder must not deadlock. The pin drives
// the race shape (cap 1, one idle victim, concurrent attach) and bounds
// the attach latency instead of asserting internal locking.
func TestPiPolicyFleetCapEvictionDoesNotStallAttach(t *testing.T) {
	f := capFixture(t, 1)
	attachWait(t, f.policy, "s-victim")

	done := make(chan error, 1)
	go func() {
		_, err := f.policy.Attach(context.Background(), "s-arriving")
		done <- err
	}()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(20 * time.Second):
		t.Fatal("the attach stalled behind the victim's graceful ladder")
	}
	require.NoError(t, f.policy.Shutdown(context.Background()))
}
