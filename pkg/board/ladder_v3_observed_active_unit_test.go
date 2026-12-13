// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// ladder_v3_observed_active_unit_test.go — the 2026-12-12 incident's
// hermetic truth table (the campaign's two `failed` termini on ALIVE,
// streaming workers): decideV3's PLATFORM-OBSERVED-ACTIVE arm for
// diagnostic-class (pi) rows. The incident's mechanics, pinned as the
// pure half's own rows:
//
//   - A pi session sees board messages only at TURN BOUNDARIES, so a
//     worker deep in a multi-hour coding/remediation turn cannot
//     answer a sentinel on the response channel — heartbeat cadence
//     measures turn boundaries, not work.
//   - The platform's own observation (the pi publisher's fresh
//     mid_turn row — "streaming or in-flight tool call", the same
//     observation the docs' liveness contract names) is a DIFFERENT
//     channel from heartbeat cadence: activity evidence holds the
//     claim (defer, source observed_active) instead of feeding the
//     nudge→wedge ladder.
//   - The ladder's quiet arms still fire on NO activity: a pi row
//     stale (the publisher stopped attesting), absent, or idle is the
//     true-wedge class, exactly as today.
//
// The diagnostic-class scoping (§3.4) is PRESERVED for everything
// ordinal and everything negative: pi rows never answer the R3 wedge
// ordinal (toolAnswered requires Authority), never drive due-marks,
// and never mint the dead-evidence fast reclaim — the ONLY new
// authority a pi row earns is the fresh mid_turn ATTESTATION, whose
// bounds are the row's own freshness (the 5m decay, §3.3) and the
// MidTurnCeiling owner question.
//
// Born-red discipline: every case below was authored against the
// pre-fix tree, where each first assertion fails (a fresh pi mid_turn
// row falls to the no-evidence floor: nudge, then wedge).

import (
	"testing"
	"time"
)

// mkPiRow is mkV3Row's diagnostic-class twin: the same read-model
// derivations with Harness=pi, Authority=false — the pi publisher's
// shape (ordinals zero by design, turn anchor from the busy age).
func mkPiRow(state string, publishedAgo, stateSinceAgo, turnStartAgo time.Duration, reactionSeq int64) *PresenceRow {
	r := mkV3Row(state, publishedAgo, stateSinceAgo, turnStartAgo, reactionSeq)
	r.Harness = PresenceHarnessPi
	r.Authority = false
	return r
}

// The incident's core row: a FRESH pi mid_turn row (the session is
// streaming/tool-calling RIGHT NOW), no sentinel, no heartbeat — the
// deferral holds the claim, never a nudge.
func TestV3Decide_ObservedActive_FreshPiMidTurnDefers(t *testing.T) {
	d := decideV3(mkV3Facts(mkV3Victim(), mkPiRow(PresenceStateMidTurn, time.Minute, time.Minute, 10*time.Minute, 0)), false)
	if d.kind != v3DecideDefer || d.source != RenewSourceObservedActive {
		t.Fatalf("a fresh pi mid_turn row must defer with source observed_active, got %+v", d)
	}
}

// The incident's sharpest row: a LIVE sentinel (delivered — it queues
// in the mid-turn session and cannot be answered until the boundary)
// and STILL no wedge: the ordinal question is unanswerable for a pi
// row (§3.4), and the activity evidence outranks the silence-of-no-
// answer. Pre-fix this is the wedge verdict.
func TestV3Decide_ObservedActive_LiveSentinelPiMidTurnDefersNeverWedges(t *testing.T) {
	v := mkV3Victim()
	v.nudgeID = "n1" // live sentinel, delivery queued mid-turn
	anchor := int64(0)
	v.nudgeReactionSeq = &anchor
	d := decideV3(mkV3Facts(v, mkPiRow(PresenceStateMidTurn, time.Minute, time.Minute, 10*time.Minute, 0)), false)
	if d.kind != v3DecideDefer || d.source != RenewSourceObservedActive {
		t.Fatalf("a live sentinel over a fresh pi mid_turn row must defer (never the wedge), got %+v", d)
	}
}

// The deferral's bound is the SAME ceiling the authority R4 arm rides:
// activity-without-progress past MidTurnCeiling is the owner question
// (stuck_turn), never a silent hold, never a silent kill.
func TestV3Decide_ObservedActive_OverCeilingEscalatesStuckTurn(t *testing.T) {
	d := decideV3(mkV3Facts(mkV3Victim(), mkPiRow(PresenceStateMidTurn, time.Minute, 5*time.Hour, 5*time.Hour, 0)), false)
	if d.kind != v3DecideEscalate || d.origin != PendingOriginStuckTurn {
		t.Fatalf("an over-ceiling pi mid_turn row must escalate stuck_turn, got %+v", d)
	}
}

// The deferral's other bound is the row's own freshness: a pi mid_turn
// row the publisher stopped re-publishing decays to unknown — a
// measurement gap, never activity evidence — and the row falls to the
// no-evidence floor exactly as today (nudge, then wedge).
func TestV3Decide_ObservedActive_StalePiMidTurnFallsToFloor(t *testing.T) {
	// Stale (10m publication age > 5m freshness), NO sentinel: the
	// ordinary quiet arms arm the sentinel.
	d := decideV3(mkV3Facts(mkV3Victim(), mkPiRow(PresenceStateMidTurn, 10*time.Minute, 10*time.Minute, 10*time.Minute, 0)), false)
	if d.kind != v3DecideNudge {
		t.Fatalf("a stale pi mid_turn row (decayed) must take the quiet arms — nudge, got %+v", d)
	}
	// Stale WITH a live sentinel: the wedge verdict, exactly today —
	// the true-wedge class (no turns, no streaming, no tool calls for
	// the window) is preserved for diagnostic rows.
	v := mkV3Victim()
	v.nudgeID = "n1"
	anchor := int64(0)
	v.nudgeReactionSeq = &anchor
	d = decideV3(mkV3Facts(v, mkPiRow(PresenceStateMidTurn, 10*time.Minute, 10*time.Minute, 10*time.Minute, 0)), false)
	if d.kind != v3DecideWedge {
		t.Fatalf("a stale pi mid_turn row with a live unanswered sentinel must wedge, got %+v", d)
	}
}

// A pi row in any non-activity state is the ordinary quiet class: the
// deferral arm never touches idle (alive but silent — the ladder's
// own nudge→response machinery owns it) or unknown rows.
func TestV3Decide_ObservedActive_PiIdleStaysQuietArms(t *testing.T) {
	d := decideV3(mkV3Facts(mkV3Victim(), mkPiRow(PresenceStateIdle, time.Minute, time.Minute, 0, 0)), false)
	if d.kind != v3DecideNudge {
		t.Fatalf("a fresh pi idle row must still take the quiet arms (nudge), got %+v", d)
	}
}

// The response channel keeps PRECEDENCE over the deferral: a worker
// that CAN answer the sentinel (post-nudge heartbeat) gets today's R1
// renewal exactly — the deferral is the hold for workers that cannot,
// never a shadow over the response UX.
func TestV3Decide_ObservedActive_HeartbeatResponseStillRenews(t *testing.T) {
	v := mkV3Victim()
	v.nudgeID = "n1"
	nudgedAt := v3TestNow().Add(-2 * time.Minute)
	v.nudgedAt = &nudgedAt
	hb := v3TestNow().Add(-time.Minute)
	v.lastHeartbeat = &hb
	d := decideV3(mkV3Facts(v, mkPiRow(PresenceStateMidTurn, time.Minute, time.Minute, 10*time.Minute, 0)), false)
	if d.kind != v3DecideRenew || d.source != RenewSourceHeartbeat {
		t.Fatalf("a post-nudge heartbeat over a pi mid_turn row must renew (R1 precedence), got %+v", d)
	}
}

// The session-GONE decision, pinned: a diagnostic-class row never
// mints the dead-evidence fast reclaim (the pi publisher has no dead
// state; a reaped session simply stops being re-published and decays
// to the floor) — `dead` on a pi row reads as untrusted shape and
// falls to the quiet arms, exactly today.
func TestV3Decide_ObservedActive_PiDeadRowNeverFastReclaims(t *testing.T) {
	d := decideV3(mkV3Facts(mkV3Victim(), mkPiRow(PresenceStateDead, time.Minute, time.Minute, 0, 0)), false)
	if d.kind != v3DecideNudge {
		t.Fatalf("a pi dead row must never take the dead-evidence fast path (nudge instead), got %+v", d)
	}
}

// The authority graph is untouched: an opencode mid_turn row defers
// with source mid_turn (the R4 arm), never observed_active — the seam
// is class-explicit in the audit vocabulary.
func TestV3Decide_ObservedActive_AuthorityMidTurnStillR4(t *testing.T) {
	d := decideV3(mkV3Facts(mkV3Victim(), mkV3Row(PresenceStateMidTurn, time.Minute, time.Minute, 10*time.Minute, 0)), false)
	if d.kind != v3DecideDefer || d.source != RenewSourceMidTurn {
		t.Fatalf("an authority mid_turn row keeps its R4 deferral (source mid_turn), got %+v", d)
	}
}
