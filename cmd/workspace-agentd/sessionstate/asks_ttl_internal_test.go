// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate

import (
	"context"
	"testing"
	"time"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// tsk-granite-diagram-loses defense in depth: a recovered ask (the harness
// lost it) has a fixed lifetime, recoveredAskTTL from when it was first
// asked. The 2026-12-30 shape: an answer that never reached agentd left
// the durable copy in pending-asks.json, and every reseed or restart
// re-surfaced the card for 38 hours until a human deleted it.

// shiftAskClock moves the TTL clock forward by d for the rest of the test.
func shiftAskClock(t *testing.T, d time.Duration) {
	t.Helper()
	prev := askNow
	askNow = func() time.Time { return prev().Add(d) }
	t.Cleanup(func() { askNow = prev })
}

func durableHas(a *Authority, id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, _, ok := a.asks.get(id)
	return ok
}

// An expired recovered ask is retired at the reseed, not re-surfaced, and
// its durable row is gone, so an agentd restart does not bring it back.
func TestAsks_ExpiredRecoveredAskIsNotReSurfacedByAReseedOrARestart(t *testing.T) {
	r := newAskRig(t)
	a := r.authority(t)
	ctx := context.Background()
	if err := a.Reseed(ctx, ReseedReasonBoot); err != nil {
		t.Fatal(err)
	}
	r.store.set("ses_a", SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	shiftAskClock(t, recoveredAskTTL+time.Minute)
	if err := a.Reseed(ctx, ReseedReasonGenerationChange); err != nil {
		t.Fatal(err)
	}
	if _, ok := pendingOf(a, "ses_a"); ok {
		t.Fatal("a recovered ask past recoveredAskTTL was re-surfaced at a reseed")
	}
	if durableHas(a, "frm_q1") {
		t.Fatal("the expired ask is still in the durable store")
	}
	if got := a.Metrics().AsksExpired; got != 1 {
		t.Fatalf("AsksExpired = %d, want 1", got)
	}
	_ = a.Close()
	b := r.authority(t) // same PlatformDir: an agentd restart
	if err := b.Reseed(ctx, ReseedReasonBoot); err != nil {
		t.Fatal(err)
	}
	if _, ok := pendingOf(b, "ses_a"); ok {
		t.Fatal("an agentd restart re-surfaced an expired recovered ask")
	}
}

// Inside the TTL the recovered ask is still re-surfaced (the TTL bounds
// recovery, it does not replace it).
func TestAsks_RecoveredAskInsideTheTTLIsStillReSurfaced(t *testing.T) {
	r := newAskRig(t)
	a := r.authority(t)
	ctx := context.Background()
	_ = a.Reseed(ctx, ReseedReasonBoot)
	r.store.set("ses_a", SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	shiftAskClock(t, recoveredAskTTL-time.Minute)
	_ = a.Reseed(ctx, ReseedReasonGenerationChange)
	if _, ok := pendingOf(a, "ses_a"); !ok {
		t.Fatal("a recovered ask inside its TTL must still be re-surfaced")
	}
}

// A LIVE ask never expires: the TTL applies only once the harness lost it.
func TestAsks_LiveAskNeverExpires(t *testing.T) {
	r := newAskRig(t)
	a := r.authority(t)
	ctx := context.Background()
	_ = a.Reseed(ctx, ReseedReasonBoot)
	shiftAskClock(t, 10*recoveredAskTTL)
	_ = a.Reseed(ctx, ReseedReasonGenerationChange) // the harness still holds it
	if _, ok := pendingOf(a, "ses_a"); !ok {
		t.Fatal("a live ask was dropped by the recovered-ask TTL")
	}
	if !durableHas(a, "frm_q1") {
		t.Fatal("a live ask's durable row was retired by the recovered-ask TTL")
	}
}

// A recovered card already on screen is retired by the lost-input sweep
// once it passes the TTL, without waiting for the next reseed.
func TestAsks_ReaperSweepRetiresAnExpiredRecoveredCard(t *testing.T) {
	r := newAskRig(t)
	a := r.authority(t)
	ctx := context.Background()
	_ = a.Reseed(ctx, ReseedReasonBoot)
	r.store.set("ses_a", SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	_ = a.Reseed(ctx, ReseedReasonGenerationChange)
	if _, ok := pendingOf(a, "ses_a"); !ok {
		t.Fatal("precondition: the recovered card is projected")
	}
	shiftAskClock(t, recoveredAskTTL+time.Minute)
	if _, _, err := a.diffPendingLeases(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := pendingOf(a, "ses_a"); ok {
		t.Fatal("an expired recovered card stayed projected")
	}
	if durableHas(a, "frm_q1") {
		t.Fatal("an expired recovered card's durable row survived the sweep")
	}
}

// The reaper stops the stuck turn for a dropped ask past the TTL, but
// retires the ask instead of re-surfacing it.
func TestAsks_ReaperRetiresAnExpiredDroppedAsk(t *testing.T) {
	r := newAskRig(t)
	a := r.authority(t)
	a.cfg.LostAskConfirmSweeps, a.cfg.LostAskConfirmSpan, a.cfg.LostAskRegistrationGrace = 2, time.Millisecond, time.Millisecond
	ctx := context.Background()
	_ = a.Reseed(ctx, ReseedReasonBoot)
	a.mu.Lock()
	a.sessions["ses_a"].busy = true
	a.mu.Unlock()
	shiftAskClock(t, recoveredAskTTL+time.Minute)
	time.Sleep(5 * time.Millisecond)
	r.store.set("ses_a", SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_BUSY})
	_, _, _ = a.diffPendingLeases(ctx)
	time.Sleep(5 * time.Millisecond)
	_, _, _ = a.diffPendingLeases(ctx)
	if _, ok := pendingOf(a, "ses_a"); ok {
		t.Fatal("the reaper re-surfaced an ask past its TTL")
	}
	if durableHas(a, "frm_q1") {
		t.Fatal("the expired dropped ask's durable row survived the reaper")
	}
	r.actor.mu.Lock()
	calls := r.actor.calls
	r.actor.mu.Unlock()
	if calls != 1 {
		t.Fatalf("the stuck BUSY turn must still be stopped once (actor calls=%d)", calls)
	}
}
