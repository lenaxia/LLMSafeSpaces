// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package usagestream

// consumer_latch_belt_test.go — issue #2151 (design 0073 lane 0,
// flag-independent truth fixes), the D1-BELT pins: #2132's immortal
// latch. The derived-busy map g.derived records the last GetSnapshot
// consult per session; a stale-true entry kept the gate open forever —
// an open gate never reconnects, so the onState seed rebuild (the only
// mortality path) never ran. The belt: when the idle-drop decision
// consults g.derived (the fold's all-idle publication AND the
// watchdog's drop tick — the silent-stream latch publishes nothing, so
// only the tick can reach it), entries older than DerivedBusyTTL renew
// NOTHING: the re-consult fires, a fresh busy=true renews (#1602's
// silent tool run posture, bounded), anything else clears.
//
// Pins (born-red against the pre-belt tree — the latch never dropped):
//
//	D1-belt  stale-true + authority now idle ⇒ the re-consult fires and
//	         the gate's idle-drop sees the fresh answer (gate drops).
//	D1-clear stale-true + consult failing ⇒ the entry clears (the gate
//	         drops; DerivedBusy answers unknown — the ladder's clocks
//	         decide, not a stale latch).
//	D1-renew stale-true + authority still busy ⇒ the consult renews and
//	         the gate HOLDS (the belt never drops a live tool run).
//	D1-fresh fresh-true (< TTL) ⇒ no consult fires (the belt does not
//	         thrash a mid-window entry).
//	D1-guard review r0's interleaving: the belt's failed consult parks
//	         mid-flight, the entry is renewed under it, the consult then
//	         fails ⇒ the compare-and-delete SPARES the renewed entry
//	         (unguarded, the delete wipes fresher truth and drops a
//	         mid-turn gate — the pin's born-red).

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// newBeltConsumer arms one consumer with the belt knob wound tight and
// a LONG settle window: DerivedBusyTTL 25ms, IdleDrop 600ms (watchdog
// tick 150ms). The belt flips/clears a stale entry at the first tick
// past the TTL (~150ms), and the drop follows one settle window later
// (~750ms) — a ~600ms observation window in which the pin can SEE the
// fresh answer recorded (the flip) or the entry gone (the clear) while
// the gate still holds, before the drop itself lands.
func newBeltConsumer(t *testing.T) (*Consumer, *fakeClient, *recordedBridge) {
	t.Helper()
	connected := make(chan struct{}, 4)
	fc := &fakeClient{connected: connected}
	br := &recordedBridge{}
	c := New(Config{
		Resolve: func(context.Context, string) (string, string, error) {
			return "http://pod", "pw", nil
		},
		NewClient: func(baseURL, password string) Client { return fc },
		Bridge:    br,
		Logger:    nopLogger{},
		IdleDrop:  600 * time.Millisecond,
		Retry:     5 * time.Millisecond,
		// The belt's trust window, wound for the pin.
		DerivedBusyTTL: 25 * time.Millisecond,
	})
	requireOpen(t, c, fc)
	return c, fc, br
}

// armLatch drives the #2132 shape through REAL paths: the authority
// says busy (mid-tool), the harness publishes its intermediate idle —
// the consult records derived[s1]=true and the all-idle fold ORs it,
// latching busyNow with the stream quiet.
func armLatch(t *testing.T, c *Consumer, fc *fakeClient) {
	t.Helper()
	// #2219 arming: a folded BUSY status event writes the derived-busy
	// baseline directly (the status arm owns it post-#2219 — the
	// consult no longer maintains it), and the authority's snapshot
	// answers busy (the tool-run truth the belt's re-consults read).
	// The latch's production shape is the MISSED TURN-END: no IDLE
	// frame ever folds (the dropped-settle class the belt exists for) —
	// arming applies the busy edge and nothing else.
	fc.setSnapshot("s1", true)
	fc.apply(1, &abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, SessionId: "s1", Status: abiv1.SessionStatus_SESSION_STATUS_BUSY})
	require.Equal(t, 1, c.Gates(), "the folded busy edge holds the gate (the missed-settle posture)")
}

// waitDerivedBusy polls the wedge verdict's read until it answers (busy, ok)
// (bounded — the settle window guarantees the observable window).
func waitDerivedBusy(t *testing.T, c *Consumer, wantBusy, wantOK bool, within time.Duration, msg string) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if busy, ok := c.DerivedBusy("ws1", "s1"); busy == wantBusy && ok == wantOK {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s: DerivedBusy never answered (busy=%v, ok=%v) within %v", msg, wantBusy, wantOK, within)
}

// TestPin_2151_D1Belt_DefaultTTL — the production default is wired (the
// belt is on for every gate New builds, no opt-in): unset ⇒
// DefaultDerivedBusyTTL.
func TestPin_2151_D1Belt_DefaultTTL(t *testing.T) {
	require.Equal(t, DefaultDerivedBusyTTL, New(Config{}).cfg.DerivedBusyTTL,
		"the belt arms by default — #2132's latch is mortal out of the box")
	require.Equal(t, 250*time.Millisecond, New(Config{DerivedBusyTTL: 250 * time.Millisecond}).cfg.DerivedBusyTTL,
		"an explicit knob is respected")
}

// TestPin_2151_D1Belt_StaleTrueRenewsNothing — the AC pin: a stale-true
// derived entry older than the TTL renews nothing. The authority has
// since moved past the turn (busy=false) but NO frame folds (the missed
// turn-end) — pre-belt this exact shape held the gate open forever
// (born-red: the probe never saw the drop). Post-belt the re-consult
// fires and the idle-drop sees the fresh answer.
func TestPin_2151_D1Belt_StaleTrueRenewsNothing(t *testing.T) {
	c, fc, _ := newBeltConsumer(t)
	armLatch(t, c, fc)

	// The turn ended on the pod — the authority answers idle — but no
	// frame folds: the stale-true entry is the only thing holding.
	fc.setSnapshot("s1", false)
	consultsAtArm := fc.consultCount()

	// #2219 re-scope: the belt's value post-consult-removal is the
	// WEDGE VERDICT's freshness — the re-consult's fresh false answer
	// flips the entry so DerivedBusy (the hung-session ladder's input)
	// reads the truth, not the immortal stale-true. The GATE itself
	// rides the fold's own publication (the missed-settle fold latch
	// clears on the next connection's snapshot seed — the reconnect
	// reconcile #1602 path, pinned by its own family).
	waitDerivedBusy(t, c, false, true, 2*time.Second,
		"P-D1-belt: the re-consult's fresh answer is RECORDED — the entry flips to busy=false (the wedge verdict reads the fresh truth, not the immortal stale-true)")
	require.Greater(t, fc.consultCount(), consultsAtArm,
		"the re-consult FIRED: the belt asked the authority again before letting the entry hold")
	require.Equal(t, 1, c.Gates(),
		"#2219: the gate holds the FOLD's own answer (busy published, no idle frame) — the reconnect seed owns that clear, the belt owns the verdict input")
}

// TestPin_2151_D1Belt_FailedConsultClearsEntry — the clear arm: a
// stale-true entry whose re-consult FAILS renews nothing either — the
// entry is cleared (mortality), so the idle-drop proceeds and
// DerivedBusy degrades to unknown (the ladder's own clocks decide, not
// a latch that predates the failure).
func TestPin_2151_D1Belt_FailedConsultClearsEntry(t *testing.T) {
	c, fc, _ := newBeltConsumer(t)
	armLatch(t, c, fc)

	// The authority becomes unanswerable while the entry is stale.
	fc.failSnapshot(errNoSuchSession("s1"))
	consultsAtArm := fc.consultCount()

	// #2219 re-scope (same as the renew pin): the clear is the WEDGE
	// VERDICT's degradation to unknown — the gate rides the fold's own
	// publication (the reconnect seed owns its clear).
	waitDerivedBusy(t, c, false, false, 2*time.Second,
		"P-D1-belt clear: the failed re-consult CLEARS the entry — unknown to the wedge verdict while the gate still holds")
	require.Greater(t, fc.consultCount(), consultsAtArm, "the re-consult fired (and failed)")
	require.Equal(t, 1, c.Gates(),
		"#2219: the gate holds the fold's own answer — the reconnect seed owns that clear")
}

// TestPin_2151_D1Belt_LiveToolRunRenews — the #1602 posture survives
// the belt: a stale entry whose re-consult still answers busy=true
// RENEWS (the stamp refreshes) and the gate HOLDS — the belt bounds the
// trust window, it never drops a live silent tool run.
func TestPin_2151_D1Belt_LiveToolRunRenews(t *testing.T) {
	c, fc, _ := newBeltConsumer(t)
	armLatch(t, c, fc)

	// The authority still says busy (the tool runs on). Let two TTL
	// windows + watchdog ticks elapse: each belt consult renews.
	consultsAtArm := fc.consultCount()
	time.Sleep(400 * time.Millisecond) // 2+ ticks (150ms) past the 25ms TTL

	require.Equal(t, 1, c.Gates(),
		"P-D1-belt renew: the authority's busy=true answer renews the entry — a live tool run keeps the gate (the #1602 posture, bounded not broken)")
	require.Greater(t, fc.consultCount(), consultsAtArm,
		"the renewal consults fired (one per TTL window at most — the belt re-asks, the authority re-answers)")
	busy, ok := c.DerivedBusy("ws1", "s1")
	require.True(t, ok && busy, "the wedge verdict still reads the busy truth for the live tool run")
}

// TestPin_2151_D1Belt_FailedConsultSparesRenewedEntry — review r0's
// interleaving pin, deterministic: the belt's re-consult is in flight
// (blocked inside GetSnapshot) when a concurrent consultBusy RENEWS the
// entry with a fresh stamp; the consult then FAILS. The compare-and-
// delete must spare the renewed entry (it is no longer the scanned
// stale one) — the fresh busy truth keeps busyNow true, the gate HOLDS
// (a mid-turn drop is the stuck-busy aggravator), and the wedge verdict
// keeps its busy evidence.
func TestPin_2151_D1Belt_FailedConsultSparesRenewedEntry(t *testing.T) {
	c, fc, _ := newBeltConsumer(t)
	armLatch(t, c, fc)

	consultStarted := make(chan struct{}, 1)
	release := make(chan struct{})
	fc.setConsultHook(func(string) {
		select {
		case consultStarted <- struct{}{}:
		default:
		}
		<-release // park the belt's consult mid-flight
	})

	// The entry goes stale; the watchdog's belt consult begins and
	// parks inside the hook.
	select {
	case <-consultStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("the belt's stale consult never fired")
	}

	// The interleaving: while the belt's consult is parked, a
	// concurrent flip-leg consultBusy renews the entry (the record
	// consultBusy itself writes — busy, stamped NOW).
	g := c.gates["ws1"]
	require.NotNil(t, g)
	g.mu.Lock()
	g.derived["s1"] = derivedBusy{busy: true, at: time.Now()}
	g.mu.Unlock()

	// The parked consult now FAILS (the pod glitched). The failure
	// barrier: consultBusy's failure path records g.consultFails BEFORE
	// the belt's post-consult decision (unguarded delete vs the
	// compare-and-delete guard) — the next critical section.
	fc.failSnapshot(errNoSuchSession("s1"))
	consultsAtPark := fc.consultCount()
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for func() bool { g.mu.Lock(); defer g.mu.Unlock(); return g.consultFails == 0 }() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	require.Greater(t, fc.consultCount(), consultsAtPark, "the parked consult served (and failed)")

	// The authority recovers (busy=true — the tool run is real): the
	// next tick's belt consult, if the entry is still stale by then,
	// renews it honestly. The recovery races nothing: the in-flight
	// failure already landed (consultFails), and only FUTURE consults
	// read the cleared error. The survival assertion samples across
	// BOTH the belt's post-consult work and the next tick: the entry
	// must STILL be the fresh busy truth — unguarded, the
	// unconditional delete lands inside the first sample window (this
	// pin's born-red).
	fc.failSnapshot(nil)
	fc.setSnapshot("s1", true)
	for _, sample := range []time.Duration{100 * time.Millisecond, 250 * time.Millisecond} {
		time.Sleep(sample)
		busy, ok := c.DerivedBusy("ws1", "s1")
		require.True(t, ok,
			"the renewed entry survives the failing belt consult — a renewed (fresh-stamped) entry is not the stale one the belt scanned")
		require.True(t, busy,
			"the wedge verdict keeps its busy evidence: the fresh renewal, not the failed consult's clearing")
	}
	require.Equal(t, 1, c.Gates(),
		"the fresh busy truth holds the gate — a failed belt consult must never drop a mid-turn gate (the stuck-busy aggravator)")
}

// TestPin_2151_D1Belt_FreshEntryDoesNotThrash — the belt consults only
// entries older than the TTL: a fresh entry (< TTL) triggers NO
// consult at the watchdog's ticks (the trust window is real, not a
// per-tick probe).
func TestPin_2151_D1Belt_FreshEntryDoesNotThrash(t *testing.T) {
	connected := make(chan struct{}, 4)
	fc := &fakeClient{connected: connected}
	c := New(Config{
		Resolve: func(context.Context, string) (string, string, error) {
			return "http://pod", "pw", nil
		},
		NewClient:      func(baseURL, password string) Client { return fc },
		Bridge:         &recordedBridge{},
		Logger:         nopLogger{},
		IdleDrop:       50 * time.Millisecond,
		Retry:          5 * time.Millisecond,
		DerivedBusyTTL: 500 * time.Millisecond, // wide window for the fresh leg
	})
	requireOpen(t, c, fc)
	armLatch(t, c, fc)

	consultsAtArm := fc.consultCount()
	time.Sleep(200 * time.Millisecond) // 1+ watchdog ticks, all inside the fresh window
	require.Equal(t, consultsAtArm, fc.consultCount(),
		"the belt consulted a FRESH entry — the TTL trust window must hold (no thrash)")
	require.Equal(t, 1, c.Gates(), "the fresh derived-busy entry holds the gate (the #1602 posture)")
}
