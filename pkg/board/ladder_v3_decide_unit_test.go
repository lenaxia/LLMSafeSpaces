// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// ladder_v3_decide_unit_test.go — design 0073 lane 2's hermetic truth
// table: decideV3 is the §7 loop over ONE victim, pure — this file pins
// the decision half without a store so the matrix rows' LOGIC (not the
// wiring) is the regression suite. The store-backed end-to-end pins
// live in ladder_v3_pins_test.go (integration, CI's secrets lane);
// born-red discipline: these assertions were authored against the
// design's §§1/3.4-3.5/4/7 BEFORE any write-half existed, and every
// case names its matrix row.

import (
	"strings"
	"testing"
	"time"
)

func v3TestNow() time.Time { return time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC) }

func mkV3Victim() victim {
	mint := v3TestNow().Add(-30 * time.Second)
	return victim{
		id: "t1", assignee: "ses_x", nudgeID: "", ws: "ws1",
		lastProgress: &mint, progressLapsed: false,
		noEpochMotion: true,
	}
}

func mkV3Row(state string, publishedAgo, stateSinceAgo, turnStartAgo time.Duration, reactionSeq int64) *PresenceRow {
	now := v3TestNow()
	r := &PresenceRow{
		SessionID: "ses_x", WorkspaceID: "ws1", State: state,
		StateSince: now.Add(-stateSinceAgo), ReactionSeq: reactionSeq,
		Harness: PresenceHarnessOpencode, PublishedAt: now.Add(-publishedAgo),
		Authority: true,
	}
	// The read model's own decay (the consult's input contract): the
	// helper applies effectivePresenceState exactly as the store read
	// would, so the decision table sees production-shaped inputs.
	r.EffectiveState = effectivePresenceState(state, r.PublishedAt, 5*time.Minute, now)
	if turnStartAgo > 0 {
		t := now.Add(-turnStartAgo)
		r.TurnStartedAt = &t
	}
	return r
}

func mkV3Facts(v victim, row *PresenceRow) v3Facts {
	return v3Facts{
		v: v, row: row, now: v3TestNow(),
		ceiling: 4 * time.Hour, staleBound: 2 * time.Hour, lapseBound: 90 * time.Minute,
	}
}

// Row 12 (the 2026-10-29 class): a FRESH mid_turn row under the
// ceiling DEFERS — never a wedge, never a nudge.
func TestV3Decide_Row12_FreshMidTurnUnderCeilingDefers(t *testing.T) {
	d := decideV3(mkV3Facts(mkV3Victim(), mkV3Row(PresenceStateMidTurn, time.Minute, time.Minute, 10*time.Minute, 0)), false)
	if d.kind != v3DecideDefer || d.source != RenewSourceMidTurn {
		t.Fatalf("fresh mid_turn must defer with source mid_turn, got %+v", d)
	}
}

// Row 12's ceiling arm: a fresh mid_turn row past MidTurnCeiling is
// the OWNER QUESTION (origin stuck_turn) — never a silent wedge, never
// a silent re-pool.
func TestV3Decide_Row12_OverCeilingEscalatesStuckTurn(t *testing.T) {
	d := decideV3(mkV3Facts(mkV3Victim(), mkV3Row(PresenceStateMidTurn, time.Minute, 5*time.Hour, 5*time.Hour, 0)), false)
	if d.kind != v3DecideEscalate || d.origin != PendingOriginStuckTurn {
		t.Fatalf("over-ceiling mid_turn must escalate stuck_turn, got %+v", d)
	}
}

// §3.3 (red-team F1): a STALE mid_turn row (the loop stopped
// re-publishing) is a measurement gap — it FREEZES (source
// stale_mid_turn) under the escalation bound and escalates origin
// stale_presence past it. NEVER a wedge, whatever the sentinel state.
func TestV3Decide_StaleMidTurnFreezesThenEscalates(t *testing.T) {
	base := mkV3Victim()
	base.nudgeID = "n1" // a LIVE sentinel: the wedge arm would be reachable without the freeze
	anchor := int64(7)
	base.nudgeReactionSeq = &anchor

	d := decideV3(mkV3Facts(base, mkV3Row(PresenceStateMidTurn, 10*time.Minute, 10*time.Minute, 10*time.Minute, 7)), false)
	if d.kind != v3DecideDefer || d.source != RenewSourceStaleMidTurn {
		t.Fatalf("stale mid_turn under the bound must freeze (source stale_mid_turn), got %+v", d)
	}
	d = decideV3(mkV3Facts(base, mkV3Row(PresenceStateMidTurn, 3*time.Hour, 3*time.Hour, 3*time.Hour, 7)), false)
	if d.kind != v3DecideEscalate || d.origin != PendingOriginStalePresence {
		t.Fatalf("stale mid_turn past MidTurnStaleEscalation must escalate stale_presence, got %+v", d)
	}
}

// The freshness decay itself (the read model's duty, pinned here as the
// consult's input contract): a mid_turn row decays to unknown past the
// bound; idle NEVER decays (a settle is terminal until a new turn).
func TestV3Decide_FreshnessInputContract(t *testing.T) {
	if got := effectivePresenceState(PresenceStateMidTurn, v3TestNow().Add(-6*time.Minute), 5*time.Minute, v3TestNow()); got != PresenceStateUnknown {
		t.Fatalf("mid_turn past the bound decays to unknown, got %q", got)
	}
	if got := effectivePresenceState(PresenceStateIdle, v3TestNow().Add(-6*time.Hour), 5*time.Minute, v3TestNow()); got != PresenceStateIdle {
		t.Fatalf("idle is stable under staleness, got %q", got)
	}
	if got := effectivePresenceState(PresenceStateMidTurn, v3TestNow().Add(-time.Minute), 5*time.Minute, v3TestNow()); got != PresenceStateMidTurn {
		t.Fatalf("fresh mid_turn stays mid_turn, got %q", got)
	}
}

// Row 8 (#2127): a FRESH suspended_ask row defers (the ask is visible
// through the coupling; the ladder holds the claim) — source
// suspended_ask, no nudge to a worker blocked on an invisible ask.
func TestV3Decide_Row8_FreshSuspendedAskDefers(t *testing.T) {
	d := decideV3(mkV3Facts(mkV3Victim(), mkV3Row(PresenceStateSuspendedAsk, time.Minute, time.Minute, 10*time.Minute, 0)), false)
	if d.kind != v3DecideDefer || d.source != RenewSourceSuspendedAsk {
		t.Fatalf("fresh suspended_ask must defer (source suspended_ask), got %+v", d)
	}
}

// A stale suspended_ask decays to unknown and falls through the
// deferral arms honestly (§3.3: unknown never defers) — the ask deny
// bound and the coupling own its lifecycle.
func TestV3Decide_StaleSuspendedAskFallsThrough(t *testing.T) {
	d := decideV3(mkV3Facts(mkV3Victim(), mkV3Row(PresenceStateSuspendedAsk, 10*time.Minute, 10*time.Minute, 10*time.Minute, 0)), false)
	if d.kind == v3DecideDefer {
		t.Fatalf("stale suspended_ask (unknown) must NOT defer, got %+v", d)
	}
}

// Row 2 (the zero-tool shape): a live sentinel with NO tool answer
// after the anchor, no heartbeat, presence idle — the WEDGE verdict.
func TestV3Decide_Row2_ZeroToolSilenceWedges(t *testing.T) {
	v := mkV3Victim()
	v.nudgeID = "n1"
	anchor := int64(7)
	v.nudgeReactionSeq = &anchor
	d := decideV3(mkV3Facts(v, mkV3Row(PresenceStateIdle, time.Minute, time.Minute, 0, 7)), false)
	if d.kind != v3DecideWedge {
		t.Fatalf("zero-tool silence past a positioned sentinel must wedge, got %+v", d)
	}
	if d.evidence == "" {
		t.Fatalf("the wedge verdict carries its evidence prose")
	}
}

// Row 2's first half is the NUDGE arm: no sentinel yet, quiet idle row.
func TestV3Decide_QuietIdleNudges(t *testing.T) {
	d := decideV3(mkV3Facts(mkV3Victim(), mkV3Row(PresenceStateIdle, time.Minute, time.Minute, 0, 0)), false)
	if d.kind != v3DecideNudge {
		t.Fatalf("a quiet un-nudged row must take the nudge arm, got %+v", d)
	}
}

// Row 2's tool-answering shape + the F4 rule: a TOOL answer after the
// anchor with advance FRESH and below cap RENEWS (R3, strike counted
// by the caller); the same answer with the advance LAPSED — or at the
// #2044 cap — routes to the stuck_turn escalation, NEVER the wedge.
func TestV3Decide_Row2_F4_ToolAnswerRenewsOrEscalates_NeverWedges(t *testing.T) {
	v := mkV3Victim()
	v.nudgeID = "n1"
	anchor := int64(7)
	v.nudgeReactionSeq = &anchor
	row := mkV3Row(PresenceStateIdle, time.Minute, time.Minute, 0, 9) // reaction_seq moved: a real tool call

	d := decideV3(mkV3Facts(v, row), false)
	if d.kind != v3DecideRenew || d.source != RenewSourceReaction {
		t.Fatalf("tool answer with fresh advance renews (R3), got %+v", d)
	}

	lapsed := v
	stale := v3TestNow().Add(-2 * time.Hour)
	lapsed.lastProgress = &stale
	lapsed.progressLapsed = true
	d = decideV3(mkV3Facts(lapsed, row), false)
	if d.kind != v3DecideEscalate || d.origin != PendingOriginStuckTurn {
		t.Fatalf("F4: a tool-answered sentinel past the advance lapse escalates stuck_turn, got %+v", d)
	}

	d = decideV3(mkV3Facts(v, row), true)
	if d.kind != v3DecideEscalate || d.origin != PendingOriginStuckTurn {
		t.Fatalf("F4 at cap: a tool-answered sentinel at the strike cap escalates stuck_turn, got %+v", d)
	}
}

// TestV3Decide_F4_NilProgressReasonIsSane — the F4 escalation's dress
// when the victim carries NO progress clock (last_progress_at NULL —
// the victims scan's documented nil-default posture). Pre-fix the
// zero-time deref rendered now.Sub(zero) ≈ 2562047h47m16s (a
// ~17,000-year "advance" age) into the owner's wait_reason; the nil
// leg must name the ABSENT clock and never a garbage duration.
func TestV3Decide_F4_NilProgressReasonIsSane(t *testing.T) {
	v := mkV3Victim()
	v.nudgeID = "n1"
	anchor := int64(7)
	v.nudgeReactionSeq = &anchor
	v.lastProgress = nil
	v.progressLapsed = true                                           // the scan's own predicate lapses a NULL clock
	row := mkV3Row(PresenceStateIdle, time.Minute, time.Minute, 0, 9) // reaction_seq moved: a real tool call

	d := decideV3(mkV3Facts(v, row), false)
	if d.kind != v3DecideEscalate || d.origin != PendingOriginStuckTurn {
		t.Fatalf("F4 nil-progress: a tool-answered lapsed sentinel still escalates stuck_turn, got %+v", d)
	}
	if !strings.Contains(d.reason, "no progress clock") {
		t.Fatalf("the nil-progress dress names the absent clock, got %q", d.reason)
	}
	if strings.Contains(d.reason, "2562047") || strings.Contains(d.reason, "47m16") {
		t.Fatalf("the nil-progress dress must not render the zero-time garbage duration, got %q", d.reason)
	}
	if !strings.Contains(d.reason, "1h30m0s") {
		t.Fatalf("the dress still names the lapse bound, got %q", d.reason)
	}

	// The clocked shape stays byte-identical (the duration renders).
	clocked := v
	stale := v3TestNow().Add(-2 * time.Hour)
	clocked.lastProgress = &stale
	d = decideV3(mkV3Facts(clocked, row), false)
	if !strings.Contains(d.reason, "2h0m0s") {
		t.Fatalf("the clocked dress still renders the measured age, got %q", d.reason)
	}
}

// The R1 response arm: a heartbeat after the sentinel renews below
// cap; at cap it is SKIPPED (the budget's decline — the row falls
// through to the quiet arms).
func TestV3Decide_R1_HeartbeatResponse(t *testing.T) {
	v := mkV3Victim()
	v.nudgeID = "n1"
	hb := v3TestNow().Add(-time.Minute)
	nudged := v3TestNow().Add(-2 * time.Minute)
	v.nudgedAt = &nudged
	v.lastHeartbeat = &hb
	anchor := int64(7)
	v.nudgeReactionSeq = &anchor

	d := decideV3(mkV3Facts(v, mkV3Row(PresenceStateIdle, time.Minute, time.Minute, 0, 7)), false)
	if d.kind != v3DecideRenew || d.source != RenewSourceHeartbeat {
		t.Fatalf("a post-nudge heartbeat renews below cap (R1), got %+v", d)
	}
	d = decideV3(mkV3Facts(v, mkV3Row(PresenceStateIdle, time.Minute, time.Minute, 0, 7)), true)
	if d.kind == v3DecideRenew {
		t.Fatalf("at cap the response arm is skipped (the decline), got %+v", d)
	}
}

// Row 10 (#2124): presence dead is dead-evidence reclaim — the fast
// wall-clock path, never another nudge to a corpse.
func TestV3Decide_Row10_DeadPresenceIsDeadEvidence(t *testing.T) {
	d := decideV3(mkV3Facts(mkV3Victim(), mkV3Row(PresenceStateDead, time.Minute, time.Minute, 0, 0)), false)
	if d.kind != v3DecideReclaim || d.source != ReclaimReasonDeadEvidence {
		t.Fatalf("presence dead must take the dead-evidence reclaim, got %+v", d)
	}
}

// §3.4 (red-team F3, as amended by the 2026-12-12 incident fix):
// pi rows are diagnostic-class — ORDINAL and negative authority
// NEVER applies to them: no R3 reaction evidence (a pi row whose
// reaction_seq moved past a live anchor never renews through the
// reaction rung), no dead-evidence reclaim, no due-mark, no R4
// deferral sources (mid_turn/stale_mid_turn/suspended_ask stay
// opencode-scoped). The ONE authority the class earned — the fresh
// mid_turn attestation as ACTIVITY evidence (source observed_active,
// the incident arm) — is pinned in
// ladder_v3_observed_active_unit_test.go; the pre-fix posture this
// pin carried (a pi mid_turn row as the no-evidence floor, wedge on
// a live sentinel) is EXACTLY the 2026-12-12 failure mode (two
// `failed` termini on ALIVE streaming workers) and is superseded.
func TestV3Decide_PiRowsNeverCarryOrdinalAuthority(t *testing.T) {
	// An IDLE pi row with a live sentinel whose reaction_seq MOVED
	// past the anchor: no R3 renewal (the reaction rung filters on
	// Authority) — the floor's quiet arms decide.
	v := mkV3Victim()
	v.nudgeID = "n1"
	anchor := int64(7)
	v.nudgeReactionSeq = &anchor
	idleMoved := mkV3Row(PresenceStateIdle, time.Minute, time.Minute, 0, 9)
	idleMoved.Harness = PresenceHarnessPi
	idleMoved.Authority = false
	d := decideV3(mkV3Facts(v, idleMoved), false)
	if d.kind != v3DecideWedge {
		t.Fatalf("a pi row's reaction_seq never answers the ordinal (R3 filters on Authority) — the floor wedges, got %+v", d)
	}
	// A pi DEAD row never mints the dead-evidence reclaim (the fast
	// path stays authority-scoped): the quiet arms decide.
	pidead := mkV3Row(PresenceStateDead, time.Minute, time.Minute, 0, 0)
	pidead.Harness = PresenceHarnessPi
	pidead.Authority = false
	d = decideV3(mkV3Facts(mkV3Victim(), pidead), false)
	if d.kind != v3DecideNudge {
		t.Fatalf("a pi dead row never takes the dead-evidence fast reclaim — the quiet arms decide, got %+v", d)
	}
	// A fresh suspended_ask pi row never defers with the R4 source
	// (suspended_ask stays opencode-scoped): it is observed-active's
	// mid_turn-only shape or the floor — here the floor.
	piAsk := mkV3Row(PresenceStateSuspendedAsk, time.Minute, time.Minute, 10*time.Minute, 5)
	piAsk.Harness = PresenceHarnessPi
	piAsk.Authority = false
	d = decideV3(mkV3Facts(mkV3Victim(), piAsk), false)
	if d.kind != v3DecideNudge {
		t.Fatalf("a pi suspended_ask row never defers via the R4 source (opencode-scoped) — the floor, got %+v", d)
	}
}

// §3.6 (the #1906 contract): an ABSENT row is the no-evidence floor —
// the heartbeat floor, never death, never a deferral.
func TestV3Decide_AbsentRowIsTheNoEvidenceFloor(t *testing.T) {
	d := decideV3(mkV3Facts(mkV3Victim(), nil), false)
	if d.kind != v3DecideNudge {
		t.Fatalf("an absent presence row is the no-evidence floor (nudge), got %+v", d)
	}
	v := mkV3Victim()
	v.nudgeID = "n1"
	anchor := int64(7)
	v.nudgeReactionSeq = &anchor
	d = decideV3(mkV3Facts(v, nil), false)
	if d.kind != v3DecideWedge {
		t.Fatalf("an absent row with a live sentinel and no heartbeat takes the floor's wedge, got %+v", d)
	}
}

// The unanchored ordinal (a NULL nudge_reaction_seq — a v2 stamp or a
// stamp that found no presence row) is NEVER evaluated as a tool
// answer: an unmeasured silence is not evidence of reaction, and the
// row takes the floor (never a wedge on an ordinal nobody anchored).
// With a presence row present, the unanchored slot still wedges only
// through the idle/unknown + no-heartbeat predicate — the same floor.
func TestV3Decide_UnanchoredOrdinalNeverFabricatesReaction(t *testing.T) {
	v := mkV3Victim()
	v.nudgeID = "n1" // slot live, anchor NULL (a v2-stamped row under a flipped flag)
	row := mkV3Row(PresenceStateIdle, time.Minute, time.Minute, 0, 99)
	d := decideV3(mkV3Facts(v, row), false)
	if d.kind == v3DecideRenew {
		t.Fatalf("a NULL anchor must not fabricate a reaction renewal, got %+v", d)
	}
	if d.kind != v3DecideWedge {
		t.Fatalf("the unanchored slot evaluates through the idle/no-heartbeat floor (wedge), got %+v", d)
	}
}

// Row 14 (#2121): paused rows never reach the v3 arms at all (the
// caller's ladderLapseReason guard) — the deferral arms included.
func TestV3Decide_PausedNeverReached(t *testing.T) {
	v := mkV3Victim()
	v.paused = true
	if reason := ladderLapseReason(v); reason != ReclaimReasonPausedLapse {
		t.Fatalf("a paused victim lapses before every arm (the caller's guard), got %q", reason)
	}
}

// The ordinal-epoch rule (tsk-windy-magnet-pearls, corner case 5): the
// anchor was stamped from a timestamp-based Lamport ordinal (~1.8e12)
// and the row now carries a count-era value (a ROLLBACK to a
// count-based agentd). The decrease is an ordinal RESET, never evidence
// of silence: the sentinel must not wedge on it (the R3 rung counts the
// motion — renewal). The upgrade direction (count anchor, timestamp
// row) is plain motion upward, also R3. An UNMOVED ordinal still wedges.
func TestV3Decide_OrdinalResetIsNeverAWedge(t *testing.T) {
	for _, tc := range []struct {
		name        string
		anchor, row int64
		wantRenewR3 bool
	}{
		{"rollback: timestamp anchor, count-era row", 1_798_000_000_000, 1_412, true},
		{"upgrade: count anchor, timestamp row", 1_412, 1_798_000_000_000, true},
		{"unmoved: no tool after the anchor", 1_798_000_000_000, 1_798_000_000_000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := mkV3Victim()
			v.nudgeID = "n1"
			anchor := tc.anchor
			v.nudgeReactionSeq = &anchor
			d := decideV3(mkV3Facts(v, mkV3Row(PresenceStateIdle, time.Minute, time.Minute, 0, tc.row)), false)
			if tc.wantRenewR3 {
				if d.kind != v3DecideRenew || d.source != RenewSourceReaction {
					t.Fatalf("ordinal motion (anchor %d → row %d) must renew via R3, got %+v", tc.anchor, tc.row, d)
				}
				return
			}
			if d.kind != v3DecideWedge {
				t.Fatalf("an unmoved ordinal past a positioned sentinel must still wedge, got %+v", d)
			}
		})
	}
}
