// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// ladder_v3_observed_active_pins_test.go — the 2026-12-12 incident's
// born-red end-to-end pins: two campaign stories (tsk-fallow-pamphlet-
// pearls, tsk-sober-column-masks) reached the `failed` terminus while
// their workers were ALIVE, attached, and streaming — both later
// landed APPROVED, merged PRs. Root pattern: a pi worker deep in a
// multi-hour review-remediation/coding turn cannot answer a board
// lease nudge (a pi session sees messages only at turn boundaries),
// so the wedge clock runs out on a heartbeat-cadence measurement while
// the platform's own observation — the pi publisher's fresh mid_turn
// row, the same observation the docs' liveness contract names ("a
// session streaming or tool-calling for an hour never trips") — says
// the session is demonstrably working.
//
// The fix's pins, store-backed (the sweep, the writes, the audit):
//
//   - OA1: a claimed row whose assignee's pi presence row freshly
//     attests mid_turn, with NO heartbeat across the full wedge
//     window (repeated lapses, sentinel never answerable), STAYS
//     CLAIMED — defer (source observed_active), lease held, no
//     nudge, no wedge. Born-red: pre-fix the first lapse nudges and
//     the second lands the wedge verdict (stage=failed,
//     failure_count+1 — the incident's terminus).
//   - OA1b: the sentinel was armed while the session was idle (the
//     worker CAN be nudged), then the session went mid-turn: the
//     wedge still never lands while the mid_turn attestation holds —
//     the queued sentinel stays answerable at the turn boundary.
//   - OA2: the deferral's bound — a mid_turn row whose turn is past
//     MidTurnCeiling escalates the owner question (stuck_turn), never
//     a silent hold and never a kill.
//   - OA3 (CONTROL, the true-wedge class): a session with NO activity
//     for the wedge window — no row at all, or a mid_turn row the
//     publisher stopped re-publishing (decayed to unknown) — still
//     nudges, still wedges, still lands failed exactly as today.
//   - OA4: the nudge UX for workers that CAN answer is unchanged: a
//     fresh pi IDLE row (alive but silent) is nudged, and the
//     post-nudge heartbeat response renews and clears the slot.

import (
	"context"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// seedPiPresence publishes one DIAGNOSTIC-class (harness='pi') row for
// the claim's assignee plus the channel beat — the pi publisher's
// shape: ordinals zero by design (no durable tool-event log), the
// turn anchor from the statusz busy age, mid_turn exactly while the
// session is streaming/tool-calling.
func (s *BoardSuite) seedPiPresence(ws, assignee, state string, publishedAgo, turnStartAgo time.Duration) {
	now := time.Now().UTC()
	row := board.PresenceRowIn{
		SessionID: assignee, State: state, StateSince: now.Add(-2 * time.Second),
		Harness: board.PresenceHarnessPi,
	}
	if state == board.PresenceStateMidTurn || state == board.PresenceStateSuspendedAsk {
		anchor := now.Add(-10 * time.Minute)
		if turnStartAgo > 0 {
			anchor = now.Add(-turnStartAgo)
		}
		row.TurnStartedAt = &anchor
	}
	store := board.NewPresenceStore(s.pool)
	s.Require().NoError(store.UpsertPresence(context.Background(), ws, []board.PresenceRowIn{row},
		board.PresenceChannelIn{AgentdInstance: "pin-agentd-pi"}))
	if publishedAgo > 0 {
		_, err := s.pool.Exec(context.Background(),
			`UPDATE session_presence SET published_at = published_at - make_interval(secs=>$1::float8) WHERE session_id=$2`,
			publishedAgo.Seconds(), assignee)
		s.Require().NoError(err)
	}
}

// TestPin_V3_OA1_ObservedActivePiWorkerStaysClaimedAcrossWedgeWindow —
// THE INCIDENT (born-red): the worker's session is platform-observed
// active (fresh mid_turn pi row: streaming/tool-calling) and sends NO
// heartbeat — it cannot, mid-turn — across the full wedge window.
// Pre-fix: lapse 1 nudges, lapse 2 lands the WEDGE (the failure
// terminus, failure_count+1) while the worker streams on. Post-fix:
// every lapse defers (source observed_active), the claim survives.
func (s *BoardSuite) TestPin_V3_OA1_ObservedActivePiWorkerStaysClaimedAcrossWedgeWindow() {
	ws, taskID, assignee, _ := s.claimForV3("oa1-incident")
	s.seedPiPresence(ws, assignee, board.PresenceStateMidTurn, 0, 0)
	nudger := &fakeNudger{}
	recon := s.v3Recon(nudger)

	// The full wedge window, crossed with no response on the
	// heartbeat channel: the row re-lapses window after window (the
	// worker is mid-turn; a pi session answers only at a boundary).
	for i := 1; i <= 3; i++ {
		s.expireLease(taskID)
		s.v3Sweep(recon)
		t := s.reloadTask(taskID)
		s.Equal(board.StageInProgress, t.Stage,
			"wedge-window pass %d: a platform-observed-active worker is never reclaimed for lease quiet", i)
		s.Require().NotNil(s.rawTask(taskID).ClaimToken, "pass %d: the claim stays the worker's", i)
		s.Greater(s.rawLeaseRemaining(taskID), time.Second,
			"pass %d: the observed-active deferral renewed the lease in place", i)
	}
	s.Equal(0, nudger.count(), "a mid-turn worker is never nudged — the queued sentinel presents at turn end")
	s.Equal(0, s.noAdvanceCount(taskID), "a deferral is not a strike — its bounds are freshness and ceiling")
	s.hasEventWith(taskID, "defer", `"source": "observed_active"`)
	for _, e := range s.boardEventsOf(taskID) {
		s.NotEqual("wedge", e.Action, "no wedge verdict exists for an observed-active session")
		s.NotEqual("reclaim", e.Action, "no reclaim exists for an observed-active session")
	}
}

// TestPin_V3_OA1b_SentinelArmedThenWorkerGoesMidTurnNeverWedges — the
// sentinel's queued shape (born-red): the nudge armed while the
// session was idle (answerable), then the worker entered its long
// turn. The pi row cannot answer the wedge ordinal (diagnostic class,
// §3.4) and the worker cannot heartbeat mid-turn — pre-fix the next
// lapse lands the wedge. Post-fix: the mid_turn attestation holds the
// claim, the slot survives for the boundary's response.
func (s *BoardSuite) TestPin_V3_OA1b_SentinelArmedThenWorkerGoesMidTurnNeverWedges() {
	ws, taskID, assignee, _ := s.claimForV3("oa1b-queued-sentinel")
	// Idle at first lapse: the ordinary quiet arms arm the sentinel.
	s.seedPiPresence(ws, assignee, board.PresenceStateIdle, 0, 0)
	nudger := &fakeNudger{}
	recon := s.v3Recon(nudger)
	s.expireLease(taskID)
	s.v3Sweep(recon)
	s.Require().Equal(1, nudger.count(), "an idle (silent) session is nudged exactly as today")
	armed, _ := s.nudgeState(taskID)
	s.Require().NotEmpty(armed, "the sentinel's slot is live")

	// The worker starts its long turn (the statusz fold re-publishes
	// mid_turn — the pi publisher's 30s tick), and the wedge window
	// passes with no answerable response.
	s.seedPiPresence(ws, assignee, board.PresenceStateMidTurn, 0, 0)
	for i := 1; i <= 2; i++ {
		s.expireLease(taskID)
		s.v3Sweep(recon)
		s.Equal(board.StageInProgress, s.reloadTask(taskID).Stage,
			"mid-turn pass %d: a live sentinel never converts to a wedge while the session is observed active", i)
	}
	slot, _ := s.nudgeState(taskID)
	s.Equal(armed, slot, "the deferral keeps the queued sentinel live — answerable at the turn boundary")
	s.hasEventWith(taskID, "defer", `"source": "observed_active"`)
	s.Equal(1, nudger.count(), "no second sentinel: the first is queued, not expired")
}

// TestPin_V3_OA2_ObservedActiveCeilingEscalatesOwnerQuestion — the
// deferral's honest bound: activity-without-progress past
// MidTurnCeiling is the OWNER QUESTION (stuck_turn — pending_input,
// claim held, visible in board_health), exactly the authority R4
// ceiling's posture. Never a silent hold, never a silent kill.
func (s *BoardSuite) TestPin_V3_OA2_ObservedActiveCeilingEscalatesOwnerQuestion() {
	ws, taskID, assignee, _ := s.claimForV3("oa2-ceiling")
	s.seedPiPresence(ws, assignee, board.PresenceStateMidTurn, 0, 5*time.Hour)
	nudger := &fakeNudger{}
	recon := s.v3Recon(nudger)

	s.expireLease(taskID)
	s.v3Sweep(recon)
	s.Equal(0, nudger.count(), "the ceiling escalation is never a nudge")
	t := s.reloadTask(taskID)
	s.Equal(board.StageInProgress, t.Stage, "never a silent re-pool")
	s.True(t.PendingInput, "the owner question landed (the 4h turn is an owner decision, not a machine verdict)")
	s.Equal(board.PendingOriginStuckTurn, s.rawTask(taskID).pendingOriginDeref())
	s.Require().NotNil(s.rawTask(taskID).ClaimToken, "the owner question holds the claim")
	s.hasEventWith(taskID, "stuck_turn_escalation", "stuck_turn")
}

// TestPin_V3_OA3_Control_SilentPiSessionStillWedges — the CONTROL (the
// true-wedge class, unchanged): a session with NO activity for the
// wedge window — no row at all, or a mid_turn row the publisher
// stopped re-publishing (decayed to unknown — the measurement-gap
// floor) — runs today's ladder exactly: nudge, then the unanswered
// sentinel lands the wedge verdict (failed, failure_count+1).
func (s *BoardSuite) TestPin_V3_OA3_Control_SilentPiSessionStillWedges() {
	shapes := []struct {
		name        string
		seed        func(ws, assignee string)
		description string
	}{
		{"no row at all", func(ws, assignee string) {}, "the never-published shape (the no-evidence floor)"},
		{"publication stopped mid-turn", func(ws, assignee string) {
			// A mid_turn row whose publication stopped 10m ago: the
			// freshness decay reads unknown — no turns, no streaming,
			// no tool calls for the window.
			s.seedPiPresence(ws, assignee, board.PresenceStateMidTurn, 10*time.Minute, 10*time.Minute)
		}, "the decayed row (the publisher stopped attesting)"},
	}
	for _, shape := range shapes {
		s.Run(shape.name, func() {
			ws, taskID, assignee, _ := s.claimForV3("oa3-" + shape.name)
			shape.seed(ws, assignee)
			nudger := &fakeNudger{}
			recon := s.v3Recon(nudger)

			// Lapse 1: the sentinel arms (the quiet arms own a silent
			// session, exactly today).
			s.expireLease(taskID)
			s.v3Sweep(recon)
			s.Equal(1, nudger.count(), "%s: the silent session is nudged", shape.description)

			// The wedge window passes with no answer: the verdict.
			s.expireLease(taskID)
			s.v3Sweep(recon)
			s.Equal(board.StageFailed, s.reloadTask(taskID).Stage,
				"%s: the true-wedge class still terminates in the failure terminus", shape.description)
			s.hasEventWith(taskID, "wedge", "")
			s.Equal(1, nudger.count(), "no second sentinel was needed")
		})
	}
}

// TestPin_V3_OA4_IdlePiRowStillNudges_HeartbeatStillAnswers — the nudge
// UX for workers that CAN answer is unchanged: a fresh pi IDLE row
// (alive but silent — never the fast reclaim, never a deferral) takes
// the ordinary quiet arms, and the post-nudge heartbeat response
// renews and clears the slot exactly as today.
func (s *BoardSuite) TestPin_V3_OA4_IdlePiRowStillNudges_HeartbeatStillAnswers() {
	ws, taskID, assignee, token := s.claimForV3("oa4-response-channel")
	s.seedPiPresence(ws, assignee, board.PresenceStateIdle, 0, 0)
	nudger := &fakeNudger{}
	recon := s.v3Recon(nudger)
	v3svc := board.NewService(s.pool, s.v3Config())

	s.expireLease(taskID)
	s.v3Sweep(recon)
	s.Equal(1, nudger.count(), "an alive-but-silent (idle) session is nudged — the ordinary ladder")
	for _, e := range s.boardEventsOf(taskID) {
		s.NotEqual("defer", e.Action, "an idle row never defers — activity evidence, not existence, holds a claim")
		s.NotEqual("reclaim", e.Action, "session-alive-but-silent is never the fast reclaim")
	}

	// The worker answers on the response channel (its turn boundary
	// presented the sentinel): today's R1 renewal, slot cleared.
	res := s.v3Heartbeat(v3svc, taskID, token)
	s.True(res.Extended, "the response channel still renews a pi worker that CAN answer")
	slot, _ := s.nudgeState(taskID)
	s.Empty(slot, "the response cleared the sentinel slot")
}

var _ = testing.Short // keep the testing import honest for -short lanes
