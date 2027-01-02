// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// ladder_v3_belt_unit_test.go — design 0073 lane 3's hermetic belt
// pins: the busy BELT (the demoted 2026-10-29 busy-gate — §4 busy
// row's F8 rollout note) at the DECISION level, and the lane's first
// born-red acceptance criterion: **no advisory sensor can move
// lease_expires_at, arm a sentinel, or defer a wedge alone** — the
// #2132 shape verbatim (a stale busy map renewing an idle worker must
// fail). Pure: the belt's inputs are the decision pass's maps and the
// (fake) AssigneeBusySource seam; the store-backed end-to-end pins
// (the freeze, the deferral writes, the veto consult) live in
// ladder_v3_lane3_pins_test.go (integration, CI's secrets lane).

import (
	"context"
	"testing"
	"time"
)

// fakeBusySource is the AssigneeBusySource seam's test double: a fixed
// answer map, keyed by the ref exactly as passed.
type fakeBusySource map[string]bool

func (f fakeBusySource) BusyAssignees(_ context.Context, refs []string) map[string]bool {
	out := make(map[string]bool, len(refs))
	for _, r := range refs {
		if f[r] {
			out[r] = true
		}
	}
	return out
}

// beltTestService builds a store-less Service with the belt's two
// seams faked (nudge sender + busy source): enough surface for the
// DECISION half (decideVictimV3 / decideVictimV2) — nothing here
// touches the pool.
func beltTestService(busy fakeBusySource) *Service {
	return NewService(nil, EngineConfig{
		AttemptsCap:             3,
		LeaseDuration:           2 * time.Second,
		HeartbeatLapseThreshold: 90 * time.Minute,
		NudgeMeasureWindow:      200 * time.Millisecond,
	},
		WithNudgeSender(func(context.Context, string, NudgePayload) error { return nil }),
		WithBusySource(busy),
	)
}

// beltRow mirrors mkV3Row against the real clock (decideVictimV3
// stamps its own now, unlike the decideV3 truth table's fixed one).
func beltRow(state string, publishedAgo time.Duration, authority bool) *PresenceRow {
	now := time.Now().UTC()
	r := &PresenceRow{
		SessionID: "ses_x", WorkspaceID: "ws1", State: state,
		StateSince: now.Add(-2 * time.Second), ReactionSeq: 0,
		PublishedAt: now.Add(-publishedAgo),
	}
	if authority {
		r.Harness = PresenceHarnessOpencode
	} else {
		r.Harness = "pi"
	}
	r.Authority = authority
	r.EffectiveState = effectivePresenceState(state, r.PublishedAt, 5*time.Minute, now)
	return r
}

// **The #2132 pin, v3 leg (AC1): a stale busy map renews NOTHING when
// the published truth says idle.** The map says mid-turn; the
// authority row says the session SETTLED — the row is the busy truth
// (§2), the belt is VETOED (structurally: only absent/non-authority
// floors reach it), and the row takes the honest quiet path (the
// nudge — the same first lapse a clean park takes). The advisory
// sensor neither moved lease_expires_at, nor deferred the wedge
// verdict, nor armed anything: the decision is the quiet arms'.
func TestBeltPin_2132_IdleRowVetoesBusyMap_V3(t *testing.T) {
	s := beltTestService(fakeBusySource{"ses_x": true})
	v := mkV3Victim()
	p := newLadderPass(1)
	s.decideVictimV3(context.Background(), p, v, beltRow(PresenceStateIdle, time.Minute, true))
	if p.decisions[v.id] != ladderNudge {
		t.Fatalf("the idle-published row takes the quiet arms (nudge) — the busy map deferred nothing, got %v", p.decisions[v.id])
	}
	if p.busyOnlyRenew[v.id] {
		t.Fatal("no busy-only renewal was recorded — the map renewed nothing")
	}
	if p.renewSource[v.id] == RenewSourceBusyBelt || p.renewSource[v.id] == RenewSourceBusy {
		t.Fatalf("the renewal source must not be a busy class, got %q", p.renewSource[v.id])
	}
}

// The same pin, v2 leg: the observation's Busy (the map, through the
// lives seam) with a stale busy map on a quiet row still takes the
// BELT here only because no presence store is wired in this hermetic
// universe — the VETO leg (a published idle row) is the integration
// pin's. What this leg pins is the belt's own bound set: WITHOUT the
// map's say the quiet arms own the row outright (the map alone is
// never the verdict).
func TestBeltPin_2132_QuiescentMapAloneNeverRenews_V2(t *testing.T) {
	s := beltTestService(fakeBusySource{})
	v := mkV3Victim()
	p := newLadderPass(1)
	s.decideVictimV2(context.Background(), s.q(), p, v, AssigneeObservation{Observed: true, Exists: true, Busy: false}, true)
	if p.decisions[v.id] != ladderNudge {
		t.Fatalf("no busy say: the quiet arms own the row (nudge), got %v", p.decisions[v.id])
	}
	if p.busyOnlyRenew[v.id] {
		t.Fatal("nothing was renewed")
	}
}

// **The belt's own shape (the F8 soak posture):** a busy map's say on
// a NO-ROW floor (the publisher's blind spot — the absent row is the
// no-evidence floor) holds the row as the LOUD, capped busy_belt
// deferral — never a silent renewal, never a wedge during the soak.
func TestBeltPin_BusyBeltDefersOnTheNoRowFloor(t *testing.T) {
	s := beltTestService(fakeBusySource{"ses_x": true})
	v := mkV3Victim()
	p := newLadderPass(1)
	s.decideVictimV3(context.Background(), p, v, nil)
	if p.decisions[v.id] != ladderDefer || p.renewSource[v.id] != RenewSourceBusyBelt {
		t.Fatalf("the belt holds the no-row floor as a busy_belt deferral, got %v/%q", p.decisions[v.id], p.renewSource[v.id])
	}
	if !p.busyOnlyRenew[v.id] {
		t.Fatal("the belt deferral is busy-only (the cap's input)")
	}
}

// The belt's bounds — every suppression the old busy-gate carried:
// past boardBusyRenewCap the map's evidence is EXHAUSTED (the
// #2132-latched-true bound: 3 deferrals, then the quiet arms);
// #2043-lapsed and #2044-capped rows never defer on the map either.
func TestBeltPin_BeltBounds_CapLapseAndCapDecline(t *testing.T) {
	s := beltTestService(fakeBusySource{"ses_x": true})

	// At the busy cap: the quiet arms own the row.
	v := mkV3Victim()
	v.busyRenews = boardBusyRenewCap
	p := newLadderPass(1)
	s.decideVictimV3(context.Background(), p, v, nil)
	if p.decisions[v.id] == ladderDefer {
		t.Fatal("at the busy cap the belt is exhausted — the quiet arms own the row")
	}

	// #2043-lapsed: the map's evidence is suppressed.
	v = mkV3Victim()
	v.progressLapsed = true
	p = newLadderPass(1)
	s.decideVictimV3(context.Background(), p, v, nil)
	if p.decisions[v.id] == ladderDefer {
		t.Fatal("a lapsed-progress row never defers on the busy map alone")
	}

	// #2044 no-advance cap: a motionless orbit never defers on the
	// map — the budget's demotion owns the row (the quiet arms here
	// for a sentinel-less floor; the F4 verdict arms own it once the
	// sentinel is positioned — the pinned v3Decide cases).
	v = mkV3Victim()
	v.noAdvance = 3
	v.noEpochMotion = true
	p = newLadderPass(1)
	s.decideVictimV3(context.Background(), p, v, nil)
	if p.decisions[v.id] == ladderDefer {
		t.Fatal("a motionless no-advance orbit never defers on the busy map alone (the #2044 strike budget owns it)")
	}
}

// The #2128 belt stays: a FRESH due-mark vetoes the belt's movement
// input exactly as it vetoed the old renewal arms (§4's demote-to-belt
// row — the applyRenewTx WHERE-guard is the write-half belt; this is
// the decision-half one).
func TestBeltPin_FreshDueMarkVetoesTheBelt(t *testing.T) {
	s := beltTestSource2132(t)
	v := mkV3Victim()
	v.dueMarkFresh = true
	p := newLadderPass(1)
	s.decideVictimV3(context.Background(), p, v, nil)
	if p.decisions[v.id] == ladderDefer {
		t.Fatal("a fresh due-mark is never masked by the busy map (the #2128 class stays dead)")
	}
}

func beltTestSource2132(t *testing.T) *Service {
	t.Helper()
	return beltTestService(fakeBusySource{"ses_x": true})
}

// The pi floor keeps the belt (the #2151 review's amendment 11: pi
// rows are diagnostic-class, never authority — the belt is their
// 2026-10-29 protection until the pi journal lane lands).
func TestBeltPin_PiRowsKeepTheBelt(t *testing.T) {
	s := beltTestService(fakeBusySource{"ses_x": true})
	v := mkV3Victim()
	p := newLadderPass(1)
	s.decideVictimV3(context.Background(), p, v, beltRow(PresenceStateIdle, time.Minute, false))
	if p.decisions[v.id] != ladderDefer || p.renewSource[v.id] != RenewSourceBusyBelt {
		t.Fatalf("a non-authority (pi) row does not veto the belt — the soak's protection holds, got %v/%q",
			p.decisions[v.id], p.renewSource[v.id])
	}
}

// The v2 belt: the observation's Busy (the map, through the lives
// seam) defers under the same bounds — the deferral is the R4-shaped
// freeze write, not the old renewal that cleared the nudge slot.
func TestBeltPin_V2BusyBeltIsADeferralNotARenewal(t *testing.T) {
	s := beltTestService(fakeBusySource{})
	v := mkV3Victim()
	p := newLadderPass(1)
	s.decideVictimV2(context.Background(), s.q(), p, v, AssigneeObservation{Observed: true, Exists: true, Busy: true}, true)
	if p.decisions[v.id] != ladderDefer || p.renewSource[v.id] != RenewSourceBusyBelt {
		t.Fatalf("the v2 busy arm is the busy_belt deferral (the slot survives), got %v/%q",
			p.decisions[v.id], p.renewSource[v.id])
	}
	if !p.busyOnlyRenew[v.id] {
		t.Fatal("the v2 belt counts busy_renews (the cap's input)")
	}

	// At the cap: exhausted — the quiet arms proceed.
	v2 := mkV3Victim()
	v2.busyRenews = boardBusyRenewCap
	p2 := newLadderPass(1)
	s.decideVictimV2(context.Background(), s.q(), p2, v2, AssigneeObservation{Observed: true, Exists: true, Busy: true}, true)
	if p2.decisions[v2.id] == ladderDefer {
		t.Fatal("past boardBusyRenewCap the v2 belt is exhausted (the latched-true-forever bound)")
	}
}
