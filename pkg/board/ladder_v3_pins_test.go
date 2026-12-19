// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// ladder_v3_pins_test.go — design 0073 lane 2's born-red end-to-end
// suite: the 16-row stress matrix (§6) as store-backed pins. Born-red
// discipline: every pin asserts the v3 behavior the matrix names — on
// v3-off main each pin's first behavioral assertion fails (the arms do
// not exist; the due-mark never fires; the anchor is never written),
// and on the v3-on branch they pass. The decision LOGIC truth table
// (decideV3, pure) is pinned hermetically in
// ladder_v3_decide_unit_test.go; this file pins the WIRING: the sweep
// consult, the stamp's ordinal anchor, the deferral/escalation writes,
// the R1 quantum, the due-mark leg, and flag-off parity.
package board_test

import (
	"context"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// v3Config clones the suite's short-lease universe with the flag on
// and a lease DELIBERATELY longer than the measure window — the
// response-quantum rule's observable: a motionless v3 response renews
// for the WINDOW (~200ms), a v2 response for the LEASE (~2s).
func (s *BoardSuite) v3Config() board.EngineConfig {
	cfg := s.cfg
	cfg.LadderV3 = true
	cfg.LeaseDuration = 2 * time.Second
	return cfg
}

// v3Sweep runs one FULL sweep (the due-mark scan included) and
// requires it to converge.
func (s *BoardSuite) v3Sweep(recon *board.Reconciler) {
	_, err := recon.Sweep(context.Background())
	s.Require().NoError(err)
}

// v3Recon builds a flag-armed reconciler with a nudge seam (the
// harness recon has neither; the drive stays spawner-less so claims
// never churn).
func (s *BoardSuite) v3Recon(nudger *fakeNudger, opts ...board.Option) *board.Reconciler {
	all := append([]board.Option{
		board.WithNudgeSender(nudger.Send),
		board.WithFailpoint(s.fps.fp),
	}, opts...)
	return board.NewReconciler(s.pool, s.v3Config(), all...)
}

// v3Heartbeat answers a sentinel through a flag-armed service (the
// response-quantum rule lives in the handler, not the sweep).
func (s *BoardSuite) v3Heartbeat(svc *board.Service, taskID, token string) board.HeartbeatResult {
	res, err := svc.Heartbeat(context.Background(), s.agent("sess", token), taskID, "", time.Now().UTC().Add(-time.Second))
	s.Require().NoError(err)
	return res
}

// seedPresence publishes one authority row for the claim's assignee
// plus the channel beat (the coverage gate's fresh-channel input).
func (s *BoardSuite) seedPresence(ws, assignee, state string, reactionSeq int64) {
	s.seedPresenceRow(ws, assignee, state, reactionSeq, 0, 0)
}

// seedPresenceRow is seedPresence with explicit ages: publishedAgo /
// turnStartAgo (0 = now-1m — the fold's fresh-attestation shape; a
// mid_turn/suspended_ask row REQUIRES a turn anchor).
func (s *BoardSuite) seedPresenceRow(ws, assignee, state string, reactionSeq int64, publishedAgo, turnStartAgo time.Duration) {
	now := time.Now().UTC()
	row := board.PresenceRowIn{
		SessionID: assignee, State: state, StateSince: now.Add(-2 * time.Second),
		ReactionSeq: reactionSeq, Harness: board.PresenceHarnessOpencode,
	}
	if turnStartAgo > 0 {
		t := now.Add(-turnStartAgo)
		row.TurnStartedAt = &t
	} else if state == board.PresenceStateMidTurn || state == board.PresenceStateSuspendedAsk {
		t := now.Add(-time.Minute)
		row.TurnStartedAt = &t
	}
	store := board.NewPresenceStore(s.pool)
	s.Require().NoError(store.UpsertPresence(context.Background(), ws, []board.PresenceRowIn{row},
		board.PresenceChannelIn{AgentdInstance: "pin-agentd"}))
	if publishedAgo > 0 {
		_, err := s.pool.Exec(context.Background(),
			`UPDATE session_presence SET published_at = published_at - make_interval(secs=>$1::float8) WHERE session_id=$2`,
			publishedAgo.Seconds(), assignee)
		s.Require().NoError(err)
	}
}

// staleChannel ages the workspace's channel beat past the staleness
// bound (the F8 coverage gate's down shape).
func (s *BoardSuite) staleChannel(ws string) {
	_, err := s.pool.Exec(context.Background(),
		`UPDATE presence_channels SET last_beat_at = last_beat_at - interval '10 minutes' WHERE workspace_id=$1::uuid`, ws)
	s.Require().NoError(err)
}

// freshChannel re-beats the workspace's channel row (lane 3's
// re-route tests: the freeze consult reads only the beat's age).
func (s *BoardSuite) freshChannel(ws string) {
	_, err := s.pool.Exec(context.Background(),
		`UPDATE presence_channels SET last_beat_at = now() WHERE workspace_id=$1::uuid`, ws)
	s.Require().NoError(err)
}

// rawNudgeAnchor reads the row's store-native ordinal anchor.
func (s *BoardSuite) rawNudgeAnchor(taskID string) *int64 {
	var anchor *int64
	err := s.pool.QueryRow(context.Background(),
		`SELECT nudge_reaction_seq FROM tasks WHERE id=$1`, taskID).Scan(&anchor)
	s.Require().NoError(err)
	return anchor
}

// rawLeaseRemaining reads the row's remaining lease (ms precision —
// the quantum's observable).
func (s *BoardSuite) rawLeaseRemaining(taskID string) time.Duration {
	var exp time.Time
	err := s.pool.QueryRow(context.Background(),
		`SELECT lease_expires_at FROM tasks WHERE id=$1`, taskID).Scan(&exp)
	s.Require().NoError(err)
	return time.Until(exp)
}

// boardEventsOf reads the (action, payload) rows for one task, the
// audit-oracle shape.
func (s *BoardSuite) boardEventsOf(taskID string) []struct {
	Action  string
	Payload string
} {
	rows, err := s.pool.Query(context.Background(),
		`SELECT action, payload::text FROM board_events WHERE item_id=$1 ORDER BY created_at`, taskID)
	s.Require().NoError(err)
	defer rows.Close()
	var out []struct {
		Action  string
		Payload string
	}
	for rows.Next() {
		var e struct {
			Action  string
			Payload string
		}
		s.Require().NoError(rows.Scan(&e.Action, &e.Payload))
		out = append(out, e)
	}
	return out
}

// hasEventWith asserts one audit row exists carrying the needle; the
// failure message dumps the task's WHOLE event trail (the diagnostic
// that makes a missing-row failure decodable from CI logs alone).
func (s *BoardSuite) hasEventWith(taskID, action, needle string) {
	for _, e := range s.boardEventsOf(taskID) {
		if e.Action == action && (needle == "" || contains(e.Payload, needle)) {
			return
		}
	}
	dump := ""
	for _, e := range s.boardEventsOf(taskID) {
		dump += "\n  " + e.Action + " " + e.Payload
	}
	s.Failf("missing audit row", "task %s has no %s event carrying %q; the trail:%s", taskID, action, needle, dump)
}

func contains(haystack, needle string) bool {
	return len(needle) == 0 || (len(haystack) >= len(needle) && indexOf(haystack, needle) >= 0)
}

func indexOf(h, n string) int {
	for i := 0; i+len(n) <= len(h); i++ {
		if h[i:i+len(n)] == n {
			return i
		}
	}
	return -1
}

// claimForV3 seeds the world and claims through the SUITE's service
// (the spawner stamps the assignee; the claim itself is flag-blind),
// then re-arms the lease to the pin universe's 2s window (the suite's
// 200ms claim lease would expire mid-assertion).
func (s *BoardSuite) claimForV3(title string) (ws string, taskID, assignee, token string) {
	ws = s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, title, nil, false)
	c := s.claimOrFail(ws)
	assignee = s.reloadTask(task.ID).AssigneeSession
	s.Require().NotEmpty(assignee, "the spawn stamp landed")
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET lease_expires_at = now() + interval '2 seconds' WHERE id=$1`, task.ID)
	s.Require().NoError(err)
	return ws, task.ID, assignee, c.ClaimToken
}

// --- Row 1: the motionless responder's compression ----------------------------

// TestPin_V3_Row1_MotionlessResponderCompressesToCapWindowThenWedge —
// the probe-A shape: every response renews for the MEASURE window (not
// the lease), the orbit costs cap × window, and the cap-declined
// sentinel lands the wedge. On v3-off main this pin is red at the
// first response's lease assertion (the v2 response renews for the
// full 2s lease).
func (s *BoardSuite) TestPin_V3_Row1_MotionlessResponderCompressesThenWedges() {
	ws, taskID, assignee, token := s.claimForV3("row1-motionless")
	s.seedPresence(ws, assignee, board.PresenceStateIdle, 0)
	nudger := &fakeNudger{}
	recon := s.v3Recon(nudger)
	v3svc := board.NewService(s.pool, s.v3Config())
	capK := v3svc.Config().NoAdvanceHeartbeatCap

	// Cycles 1..K: the response renews for the WINDOW (the quantum
	// rule) — presence is not progress.
	for i := 1; i <= capK; i++ {
		s.expireLease(taskID)
		s.v3Sweep(recon)
		s.Require().Equal(i, nudger.count(), "one sentinel per lapse")
		res := s.v3Heartbeat(v3svc, taskID, token)
		s.True(res.Extended, "cycle %d below cap renews", i)
		remaining := s.rawLeaseRemaining(taskID)
		s.Less(remaining, time.Second, "cycle %d renewed for the MEASURE window (~200ms), not the 2s lease — the response-quantum rule", i)
		s.Greater(remaining, 50*time.Millisecond, "the renewal is real")
	}

	// The K+1th response DECLINES (the #2044 cap — unchanged in v3),
	// then the next sweep lands the wedge: the v3 ordinal predicate
	// over an idle presence row with a live sentinel and no tool
	// answer. Claim→wedge = cap × window + one window, in seconds.
	s.expireLease(taskID)
	s.v3Sweep(recon)
	declined := s.v3Heartbeat(v3svc, taskID, token)
	s.False(declined.Extended, "the K+1th motionless response declines")
	s.expireLease(taskID)
	s.v3Sweep(recon)
	s.Equal(board.StageFailed, s.reloadTask(taskID).Stage, "the wedge verdict landed")
	s.hasEventWith(taskID, "wedge", "no_advance_renews")
}

// --- Row 2: zero-tool silence + the tool-answering non-advancer ----------------

// TestPin_V3_Row2a_ZeroToolSilenceWedgesWithinOneWindow — probe B's
// post-fix shape, source-independent: a silent turn moves
// reaction_seq ZERO (TOOL-parts only, #2130/#2131 semantics carried by
// the store counter), so the first sentinel + one measure window is
// the whole verdict. The #2128 masking class is dead: no frame-shaped
// renewal can erase the due-mark (the presence idle row IS the
// due-mark input).
func (s *BoardSuite) TestPin_V3_Row2a_ZeroToolSilenceWedgesWithinOneWindow() {
	ws, taskID, assignee, _ := s.claimForV3("row2a-silent")
	s.seedPresence(ws, assignee, board.PresenceStateIdle, 5)
	nudger := &fakeNudger{}
	recon := s.v3Recon(nudger)

	s.expireLease(taskID)
	s.v3Sweep(recon)
	s.Require().Equal(1, nudger.count(), "the park's nudge landed in the same sweep as the lapse")
	anchor := s.rawNudgeAnchor(taskID)
	s.Require().NotNil(anchor, "the stamp wrote the store-native ordinal anchor")
	s.Require().EqualValues(5, *anchor, "the anchor is the presence reaction_seq at stamp time")

	// The silent window: nothing moves the counter (message-only
	// non-response), the row re-lapses at +window, the next sweep
	// answers the ordinal — 5 is NOT > 5 — and wedges.
	s.expireLease(taskID)
	s.v3Sweep(recon)
	s.Equal(board.StageFailed, s.reloadTask(taskID).Stage, "zero-tool silence wedges within one measure window of the sentinel")
	s.Equal(1, nudger.count(), "no second sentinel was needed")
}

// TestPin_V3_Row2b_ToolAnsweringNonAdvancerTerminatesInStuckTurn —
// the `bash true` orbit (F9 + the F4 rule): every motionless R3
// renewal counts a strike AND takes the window quantum, so cap cycles
// land the escalation — a tool-answered sentinel NEVER converts to a
// wedge verdict; the claim is kept for the owner's call.
func (s *BoardSuite) TestPin_V3_Row2b_ToolAnsweringNonAdvancerEscalates() {
	ws, taskID, assignee, token := s.claimForV3("row2b-bash-true")
	_ = token
	s.seedPresence(ws, assignee, board.PresenceStateIdle, 5)
	nudger := &fakeNudger{}
	recon := s.v3Recon(nudger)
	presence := board.NewPresenceStore(s.pool)
	v3svc := board.NewService(s.pool, s.v3Config())
	capK := v3svc.Config().NoAdvanceHeartbeatCap

	// capK tool-answer cycles: each moves reaction_seq by exactly one
	// (the one-cheap-tool shape) — the renewal counts a strike
	// (the #2044 widening) and renews for the window.
	for i := 1; i <= capK; i++ {
		s.expireLease(taskID)
		s.v3Sweep(recon)
		// The worker's one trivial tool call lands AFTER the sentinel.
		s.Require().NoError(presence.UpsertPresence(context.Background(), ws,
			[]board.PresenceRowIn{{SessionID: assignee, State: board.PresenceStateIdle,
				StateSince: time.Now().UTC().Add(-time.Minute), ReactionSeq: int64(5 + i),
				Harness: board.PresenceHarnessOpencode}},
			board.PresenceChannelIn{AgentdInstance: "pin-agentd"}))
		s.expireLease(taskID)
		s.v3Sweep(recon)
		remaining := s.rawLeaseRemaining(taskID)
		s.Less(remaining, time.Second, "strike cycle %d: the motionless R3 renewal took the window quantum", i)
		s.NotEqual(board.StageFailed, s.reloadTask(taskID).Stage, "no wedge landed mid-orbit")
	}

	// The orbit's terminus: the next sentinel is answered by a tool
	// (reaction_seq moves again) at the exhausted budget — the F4 rule
	// routes it to the stuck_turn escalation, never the wedge.
	s.expireLease(taskID)
	s.v3Sweep(recon)
	s.Require().NoError(presence.UpsertPresence(context.Background(), ws,
		[]board.PresenceRowIn{{SessionID: assignee, State: board.PresenceStateIdle,
			StateSince: time.Now().UTC().Add(-time.Minute), ReactionSeq: int64(5 + capK + 1),
			Harness: board.PresenceHarnessOpencode}},
		board.PresenceChannelIn{AgentdInstance: "pin-agentd"}))
	s.expireLease(taskID)
	s.v3Sweep(recon)
	t := s.reloadTask(taskID)
	s.Equal(board.StageInProgress, t.Stage, "the escalation keeps the claim — an owner question, never a wedge")
	s.True(t.PendingInput, "the owner question is parked as pending_input")
	s.Equal(board.PendingOriginStuckTurn, s.rawTask(taskID).pendingOriginDeref())
	s.Require().NotNil(s.rawTask(taskID).ClaimToken, "the claim token survives the escalation")
	s.hasEventWith(taskID, "stuck_turn_escalation", "stuck_turn")
}

// --- Row 3: the #2132 class — no silent renewal in the graph -------------------

// TestPin_V3_Row3_StaleBusyMapIsAdvisory_FirstLapseNudges — the busy
// map (and the whole exhaust-plane composition) is NEVER consulted by
// the v3 graph: an idle-after-real-work row is NUDGED at its first
// lapse even when a liveness source would say busy+moved, and the
// graph's every renewal/deferral mints an audit row naming its source
// (the #2132 counterfactual: a 90+min silent hold).
func (s *BoardSuite) TestPin_V3_Row3_ExhaustLegsNeverConsulted_FirstLapseNudges() {
	ws, taskID, assignee, _ := s.claimForV3("row3-stale-busy")
	s.seedPresence(ws, assignee, board.PresenceStateIdle, 0)
	// The v2 source WOULD renew this row (busy-true, moved — the #2132
	// map shape). Installed on the v3 recon, it must never be ASKED.
	lives := &fakeLiveness{}
	lives.set(assignee, board.AssigneeObservation{Observed: true, Exists: true, Busy: true, MovedSinceLastSweep: true})
	nudger := &fakeNudger{}
	recon := s.v3Recon(nudger, board.WithLivenessSource(lives))

	s.expireLease(taskID)
	s.v3Sweep(recon)
	s.Equal(0, lives.askedFor(assignee), "the v3 consult REPLACED the three-exhaust-legs composition — the busy map is never asked")
	s.Equal(1, nudger.count(), "an idle row is NUDGED at its first lapse — no silent renewal exists")
	s.NotEqual(board.StageFailed, s.reloadTask(taskID).Stage)
}

// --- Row 12: the mid-long-tool worker (2026-10-29) ----------------------------

// TestPin_V3_Row12_MidLongToolDefersThenCeilingEscalates — a FRESH
// mid_turn row is NOT wedged and NOT nudged: the R4 deferral (an
// audited freeze-class write, source=mid_turn) holds the claim; past
// the 4h ceiling the owner question (origin stuck_turn) — never an
// auto-wedge.
func (s *BoardSuite) TestPin_V3_Row12_MidLongToolDefersThenCeilingEscalates() {
	ws, taskID, assignee, _ := s.claimForV3("row12-mid-tool")
	s.seedPresenceRow(ws, assignee, board.PresenceStateMidTurn, 0, 0, 10*time.Minute)
	nudger := &fakeNudger{}
	recon := s.v3Recon(nudger)

	s.expireLease(taskID)
	s.v3Sweep(recon)
	s.Equal(0, nudger.count(), "a mid-turn worker is never nudged — the queued sentinel presents at turn end")
	s.Greater(s.rawLeaseRemaining(taskID), time.Second, "the deferral renewed the lease in place")
	s.hasEventWith(taskID, "defer", `"source": "mid_turn"`)
	s.Equal(0, s.noAdvanceCount(taskID), "a deferral is not a strike — its bounds are freshness and ceiling, not counters")

	// The ceiling arm: the same fresh row with a turn older than 4h is
	// the OWNER QUESTION (the pin ages the turn, not the publication —
	// the row stays attested/fresh).
	_, err := s.pool.Exec(context.Background(),
		`UPDATE session_presence SET turn_started_at = now() - interval '5 hours' WHERE session_id=$1`, assignee)
	s.Require().NoError(err)
	s.expireLease(taskID)
	s.v3Sweep(recon)
	s.Equal(0, nudger.count(), "the ceiling escalation is never a nudge")
	t := s.reloadTask(taskID)
	s.Equal(board.StageInProgress, t.Stage, "never a silent re-pool")
	s.True(t.PendingInput, "the owner question landed")
	s.Equal(board.PendingOriginStuckTurn, s.rawTask(taskID).pendingOriginDeref())
}

// --- §3.3 / F1: the stale-mid_turn freeze + MidTurnStaleEscalation ------------

// TestPin_V3_StaleMidTurnFreezesThenEscalatesNeverWedges — a mid_turn
// row the loop stopped re-publishing is a measurement gap: under the
// 2h bound it FREEZES (source=stale_mid_turn, audited, lease held);
// past the bound it is the owner question (origin stale_presence).
// NEVER a wedge, even with a live sentinel and a motionless counter.
func (s *BoardSuite) TestPin_V3_StaleMidTurnFreezesThenEscalatesNeverWedges() {
	ws, taskID, assignee, _ := s.claimForV3("stale-mid-turn")
	// Stale under the bound (10m publication age, 5m freshness): the row
	// decays to unknown, and the FIRST lapse already freezes it (the
	// slot is never armed — the freeze intercepts the quiet arms; the
	// wedge arm is structurally unreachable on this shape).
	s.seedPresenceRow(ws, assignee, board.PresenceStateMidTurn, 7, 10*time.Minute, 10*time.Minute)
	nudger := &fakeNudger{}
	recon := s.v3Recon(nudger)
	s.expireLease(taskID)
	s.v3Sweep(recon)
	s.Equal(0, nudger.count(), "a stale-mid_turn row is never nudged — the freeze owns it from the first lapse")
	s.Equal(board.StageInProgress, s.reloadTask(taskID).Stage, "a stale-mid_turn row NEVER wedges — the freeze owns it")
	s.Greater(s.rawLeaseRemaining(taskID), time.Second, "the freeze renewed in place")
	s.hasEventWith(taskID, "defer", `"source": "stale_mid_turn"`)

	// Past the 2h escalation bound: the owner question.
	_, err := s.pool.Exec(context.Background(),
		`UPDATE session_presence SET published_at = now() - interval '3 hours' WHERE session_id=$1`, assignee)
	s.Require().NoError(err)
	s.expireLease(taskID)
	s.v3Sweep(recon)
	t := s.reloadTask(taskID)
	s.Equal(board.StageInProgress, t.Stage, "never a wedge, never a re-pool")
	s.True(t.PendingInput)
	s.Equal(board.PendingOriginStalePresence, s.rawTask(taskID).pendingOriginDeref())
	s.hasEventWith(taskID, "stale_presence_escalation", "stale_presence")
}

// --- Row 8: the suspended-ask deferral (#2127) --------------------------------

// TestPin_V3_Row8_SuspendedAskDefers_VisibleHoldNoNudge — a fresh
// suspended_ask row defers (source=suspended_ask, audited): the ask is
// VISIBLE through the coupling, and the ladder holds the claim instead
// of nudging a worker that cannot answer (the #2127 2h55m class).
func (s *BoardSuite) TestPin_V3_Row8_SuspendedAskDefers() {
	ws, taskID, assignee, _ := s.claimForV3("row8-ask")
	s.seedPresence(ws, assignee, board.PresenceStateSuspendedAsk, 0)
	nudger := &fakeNudger{}
	recon := s.v3Recon(nudger)

	s.expireLease(taskID)
	s.v3Sweep(recon)
	s.Equal(0, nudger.count(), "a worker blocked on an ask is never nudged")
	s.Greater(s.rawLeaseRemaining(taskID), time.Second, "the deferral holds the claim")
	s.hasEventWith(taskID, "defer", `"source": "suspended_ask"`)
	s.False(s.reloadTask(taskID).PendingInput, "the coupling stages the ask on its own pass; the deferral only holds the lease")
}

// --- Row 10: dead-evidence reclaim (#2124/#1847) -------------------------------

// TestPin_V3_Row10_DeadPresenceIsDeadEvidenceReclaim — a reaped
// session's row takes the FAST wall-clock path (reason dead_evidence):
// no nudge is wasted on a corpse, the claim re-queues.
func (s *BoardSuite) TestPin_V3_Row10_DeadPresenceIsDeadEvidenceReclaim() {
	ws, taskID, assignee, _ := s.claimForV3("row10-dead")
	s.seedPresence(ws, assignee, board.PresenceStateDead, 0)
	nudger := &fakeNudger{}
	recon := s.v3Recon(nudger)

	s.expireLease(taskID)
	s.v3Sweep(recon)
	s.Equal(0, nudger.count(), "a dead session never consumes a sentinel")
	s.Equal(board.StageBacklog, s.reloadTask(taskID).Stage, "the dead-evidence reclaim re-queued the row")
	s.hasEventWith(taskID, "reclaim", "dead_evidence")
}

// --- The F4 rule past the 90m advance-lapse ------------------------------------

// TestPin_V3_F4_AdvanceLapsedToolAnswerEscalatesNeverWedges — a worker
// answering sentinels with non-board tool calls past the 90m
// advance-lapse escalates (stuck_turn), never wedges: the suppressed
// R3 RENEWAL routes to the owner question (red-team F4).
func (s *BoardSuite) TestPin_V3_F4_AdvanceLapsedToolAnswerEscalatesNeverWedges() {
	ws, taskID, assignee, _ := s.claimForV3("f4-lapsed-tool-answer")
	// The mint is 2h old: the advance clock (the #2043 re-key's input)
	// is lapse-stale.
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET stage_entered_at = now() - interval '2 hours', last_progress_at = now() - interval '2 hours' WHERE id=$1`, taskID)
	s.Require().NoError(err)
	s.seedPresence(ws, assignee, board.PresenceStateIdle, 5)
	nudger := &fakeNudger{}
	recon := s.v3Recon(nudger)

	s.expireLease(taskID)
	s.v3Sweep(recon)
	s.Require().Equal(1, nudger.count())
	// The tool answer AFTER the sentinel: reaction_seq moves past the
	// anchor, no board advance anywhere.
	_, err = s.pool.Exec(context.Background(),
		`UPDATE session_presence SET reaction_seq = 6 WHERE session_id=$1`, assignee)
	s.Require().NoError(err)
	s.expireLease(taskID)
	s.v3Sweep(recon)
	t := s.reloadTask(taskID)
	s.NotEqual(board.StageFailed, t.Stage, "F4: a tool-answered sentinel NEVER converts to a wedge verdict")
	s.True(t.PendingInput)
	s.Equal(board.PendingOriginStuckTurn, s.rawTask(taskID).pendingOriginDeref())
}

// --- Row 5/16: the store-native due-mark leg (§3.5, #2118) ---------------------

// TestPin_V3_Row5_PresenceDueMarkParkToNudgeWithinOneSweep — a NOT-yet-
// due claim whose assignee's authority row went idle after the claim's
// advance clock is due-marked and nudged by the SAME sweep: the #2065
// accelerator's store-native leg, closing #2118 (board-only
// workspaces — no gate, no fold, no ABI event). The harness-class
// filter (§3.5) and the state_since guard are the negative legs.
func (s *BoardSuite) TestPin_V3_Row5_PresenceDueMarkParkToNudgeWithinOneSweep() {
	ws, taskID, assignee, _ := s.claimForV3("row5-due-mark")
	// Backdate the mint so the idle settle is unambiguously newer.
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET stage_entered_at = now() - interval '5 seconds' WHERE id=$1`, taskID)
	s.Require().NoError(err)
	s.seedPresence(ws, assignee, board.PresenceStateIdle, 0)
	nudger := &fakeNudger{}
	recon := s.v3Recon(nudger)

	// The lease is LIVE (2s): only the presence leg can make this row
	// a ladder entry. One sweep: due-mark + nudge.
	s.Require().Greater(s.rawLeaseRemaining(taskID), time.Second, "the row was not lease-due")
	s.v3Sweep(recon)
	s.Equal(1, nudger.count(), "park→nudge in ONE sweep — the store-native due-mark closed #2118")
	s.hasEventWith(taskID, "nudge", "")
	_, nudgeID := s.nudgeState(taskID)
	s.Require().NotEmpty(nudgeID, "the sentinel's slot is live")

	// The state_since guard: an idle row whose settle PREDATES the
	// claim's advance clock due-marks nothing (a second task claims
	// AFTER the settle — in ITS OWN workspace, the presence seeded
	// where its project targets).
	ws2, taskID2, assignee2, _ := s.claimForV3("row5-guard")
	s.seedPresence(ws2, assignee2, board.PresenceStateIdle, 0)
	_, err = s.pool.Exec(context.Background(),
		`UPDATE session_presence SET state_since = now() - interval '30 seconds' WHERE session_id=$1`, assignee2)
	s.Require().NoError(err)
	s.expireLease(taskID) // the first task's episode continues; only the guard leg matters below
	s.v3Sweep(recon)
	s.Greater(s.rawLeaseRemaining(taskID2), time.Second, "a settle older than the mint is NOT a due-mark (the advance-clock guard)")
	s.stageResetForNextPin(taskID2)
}

// TestPin_V3_Row5_PiRowsNeverDriveDueMarks — the §3.5 harness-class
// filter: a diagnostic-class (pi) idle row never truncates a live
// lease, however fresh and however newer its settle.
func (s *BoardSuite) TestPin_V3_Row5_PiRowsNeverDriveDueMarks() {
	ws, taskID, assignee, _ := s.claimForV3("row5-pi-filter")
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET stage_entered_at = now() - interval '5 seconds' WHERE id=$1`, taskID)
	s.Require().NoError(err)
	store := board.NewPresenceStore(s.pool)
	s.Require().NoError(store.UpsertPresence(context.Background(), ws,
		[]board.PresenceRowIn{{SessionID: assignee, State: board.PresenceStateIdle,
			StateSince: time.Now().UTC().Add(-time.Second), Harness: board.PresenceHarnessPi}},
		board.PresenceChannelIn{AgentdInstance: "pin-agentd"}))
	nudger := &fakeNudger{}
	recon := s.v3Recon(nudger)
	s.v3Sweep(recon)
	s.Equal(0, nudger.count(), "a pi idle row due-marks nothing")
	s.Greater(s.rawLeaseRemaining(taskID), time.Second, "the live lease was not truncated by a diagnostic row")
}

// --- Row 6: the #2129 stamp-first ordering under v3 -----------------------------

// TestPin_V3_Row6_ResponseWithinDeliveryLagCounts_AnchorStampedInTx —
// the stamp-first ordering is UNCHANGED by the anchor: a heartbeat
// immediately after the sweep's nudge lands the response arm (the
// slot was committed before the delivery), and the anchor rode the
// same stamp transaction (the ordinal question is answerable by every
// replica from the moment the sentinel exists).
func (s *BoardSuite) TestPin_V3_Row6_ResponseWithinDeliveryLagCounts_AnchorStamped() {
	ws, taskID, assignee, token := s.claimForV3("row6-stamp-first")
	s.seedPresence(ws, assignee, board.PresenceStateIdle, 5)
	nudger := &fakeNudger{}
	recon := s.v3Recon(nudger)
	v3svc := board.NewService(s.pool, s.v3Config())

	s.expireLease(taskID)
	s.v3Sweep(recon)
	// The response arrives within the delivery lag: the slot is
	// committed (the stamp tx) BEFORE the sentinel was delivered.
	res := s.v3Heartbeat(v3svc, taskID, token)
	s.True(res.Extended, "a response within delivery lag lands the response arm (the #2129 pin, re-anchored)")
	slot, _ := s.nudgeState(taskID)
	s.Empty(slot, "the response cleared the sentinel slot")
	anchor := s.rawNudgeAnchor(taskID)
	s.Require().NotNil(anchor)
	s.Require().EqualValues(5, *anchor, "the anchor is the presence reaction_seq read at stamp time")
}

// --- Row 7/11: the store-native ordinal across instances ------------------------

// TestPin_V3_Row7_StoreNativeOrdinalAnswersAcrossReplicas — the
// ordinal question is answered by the STORE (tasks.nudge_reaction_seq
// vs session_presence.reaction_seq): a SECOND reconciler instance —
// the multi-replica / post-restart shape — resolves the wedge and the
// renewal with no process-local marks. The R3 re-nudge loop
// (NudgeMarkKnown) is structurally gone.
func (s *BoardSuite) TestPin_V3_Row7_StoreNativeOrdinalAnswersAcrossReplicas() {
	ws, taskID, assignee, _ := s.claimForV3("row7-replica-a")
	ws2, taskID2, assignee2, _ := s.claimForV3("row7-replica-b")
	// B's row is the renewal leg: its worker answers with a tool. EACH
	// claim seeds its OWN workspace — B's presence publishes to ws2 (a
	// cross-ws seed would silently drop B off the v3 consult: no
	// channel row in ws2 → the coverage gate → the v2 floor).
	s.seedPresence(ws, assignee, board.PresenceStateIdle, 5)   // A: silent (5 == anchor)
	s.seedPresence(ws2, assignee2, board.PresenceStateIdle, 5) // B: will move to 6
	sharedNudger := &fakeNudger{}
	reconA := s.v3Recon(sharedNudger)

	// Replica A sweeps: both rows are nudged; the anchors are stamped.
	s.expireLease(taskID)
	s.expireLease(taskID2)
	s.v3Sweep(reconA)
	s.Equal(2, sharedNudger.count())

	// B's worker answers with a real tool call.
	_, err := s.pool.Exec(context.Background(),
		`UPDATE session_presence SET reaction_seq = 6 WHERE session_id=$1`, assignee2)
	s.Require().NoError(err)

	// A SECOND reconciler instance (fresh Service — the post-restart
	// shape; no process-local state exists to lose) resolves both
	// episodes from the store: A wedges (the ordinal never moved), B
	// renews (the tool answer post-anchor).
	reconB := s.v3Recon(&fakeNudger{})
	s.expireLease(taskID)
	s.expireLease(taskID2)
	s.v3Sweep(reconB)
	s.Equal(board.StageFailed, s.reloadTask(taskID).Stage, "replica B answered A's ordinal: silence wedges")
	s.Equal(board.StageInProgress, s.reloadTask(taskID2).Stage, "replica B answered B's ordinal: the tool answer renewed")
	s.hasEventWith(taskID2, "renew", `"source": "post_nudge_reaction"`)
}

// --- Rows 8/12/13/14 graph edges ----------------------------------------------

// TestPin_V3_Row14_PausedRowsSkipEveryArmIncludingDeferrals — a paused
// row takes NO v3 arm (the deferrals included): the #2121
// lapse-at-expiry accounting, unchanged.
func (s *BoardSuite) TestPin_V3_Row14_PausedRowsSkipEveryArmIncludingDeferrals() {
	ws, taskID, assignee, _ := s.claimForV3("row14-paused")
	s.seedPresence(ws, assignee, board.PresenceStateMidTurn, 0)
	_, err := s.pool.Exec(context.Background(), `UPDATE tasks SET paused=true WHERE id=$1`, taskID)
	s.Require().NoError(err)
	nudger := &fakeNudger{}
	recon := s.v3Recon(nudger)

	s.expireLease(taskID)
	s.v3Sweep(recon)
	s.Equal(0, nudger.count(), "a paused row is not even deferred")
	s.hasEventWith(taskID, "reclaim", "paused_lapse")
	s.Equal(board.StageBacklog, s.reloadTask(taskID).Stage)
}

// TestPin_V3_Row13_PersonaRowsUntouchedByWorkerArms — the v3 consult
// keys on IN_PROGRESS victims only: an in_review persona-claim row is
// the persona pass's own lifecycle (unchanged), never a deferral.
func (s *BoardSuite) TestPin_V3_Row13_PersonaRowsUntouchedByWorkerArms() {
	ws, taskID, assignee, _ := s.claimForV3("row13-persona")
	_ = assignee
	s.seedPresence(ws, assignee, board.PresenceStateMidTurn, 0)
	// Move the row to in_review with a live persona-less claim (the
	// persona-removed-mid-flight shape): the persona pass converges it
	// to the unclaimed shape, no v3 arm fires.
	_, err := s.pool.Exec(context.Background(), `
		UPDATE tasks SET stage='in_review', stage_entered_at=now(),
			claim_token=gen_random_uuid(), lease_expires_at=now() - interval '1 millisecond'
		WHERE id=$1`, taskID)
	s.Require().NoError(err)
	nudger := &fakeNudger{}
	recon := s.v3Recon(nudger)

	s.v3Sweep(recon)
	for _, e := range s.boardEventsOf(taskID) {
		s.NotEqual("defer", e.Action, "the in_review persona row took no v3 deferral")
		s.NotEqual("stuck_turn_escalation", e.Action, "no v3 escalation on a persona row")
	}
	s.Equal(0, nudger.count())
}

// --- The F8 coverage gate ------------------------------------------------------

// TestPin_V3_CoverageGate_StaleChannelRunsTodaysGraph — the flag being
// ON is not enough: a workspace whose presence channel went stale runs
// TODAY'S graph (the v2 arms — here NilLiveness's no-evidence rung →
// nudge), never the v3 deferral, so the v3-on/publisher-off skew
// cannot re-create the 2026-10-29 mid-tool false-wedge.
// TestPin_V3_CoverageGate_StaleChannelFreezesNeverWedges — the F8
// coverage gate, RE-PINNED by 0073 lane 3 with the named reason (the
// #2151 design review's amendment 1, accepted): "stale-channel runs
// today's graph verbatim" was a TRANSITIONAL posture — lane 3's
// deletions are process-global (the v2 arms' production inputs die
// with the hub's cursors/marks), so the stale-channel branch is
// RE-ROUTED to the channel-down FREEZE: agentd-down + lease expiry ⇒
// FREEZE (renew-in-place, source=channel_down, the watchdog's own
// lastBeat-keyed audit id — the two writers compose idempotently),
// never a nudge it cannot deliver, never a wedge on a worker the
// platform cannot observe. The 2h ChannelDownEscalation (origin
// stale_presence) stays the watchdog's arm.
func (s *BoardSuite) TestPin_V3_CoverageGate_StaleChannelFreezesNeverWedges() {
	ws, taskID, assignee, _ := s.claimForV3("coverage-gate")
	s.seedPresence(ws, assignee, board.PresenceStateMidTurn, 0)
	s.staleChannel(ws)
	nudger := &fakeNudger{}
	recon := s.v3Recon(nudger)

	s.expireLease(taskID)
	s.v3Sweep(recon)
	s.Equal(0, nudger.count(), "a stale-channel workspace is never nudged (the platform cannot deliver it)")
	s.Equal(board.StageInProgress, s.reloadTask(taskID).Stage, "never wedged — the freeze owns the row")
	s.Greater(s.rawLeaseRemaining(taskID), time.Duration(0), "the freeze renewed the row in place (lease held)")
	s.hasEventWith(taskID, "presence_freeze", `"source": "channel_down"`)
	for _, e := range s.boardEventsOf(taskID) {
		s.NotEqual("wedge", e.Action, "a stale-channel workspace never reaches the wedge verdict (the F8 gate)")
	}
	s.rawNudgeAnchorIsNil(taskID, "no v3 stamp ran — the freeze is pre-consult")
}

// --- The R1 quantum's coverage gate --------------------------------------------

// TestPin_V3_CoverageGate_NeverPublishedRowTakesTheV2Graph — the
// default-on flip's own safety story (review r1's merge-gating find,
// born-red on the pre-fix tree): a workspace whose publisher has NEVER
// published — no channel row, the old-agentd / kill-switched shape
// during the staged rollout — takes the v2 graph even with the flag
// armed. ChannelState answers the missing row Stale=false (absent is
// not down), so the gate keys on the row's EXISTENCE: !Stale alone
// armed v3 for the never-published workspace and the R1 quantum
// compressed its responses. The crisp observable: the heartbeat
// response renews for the FULL LEASE (today's behavior), never the v3
// window; then the workspace's FIRST publication flips its ramp —
// the per-workspace staging is the publisher's own doing.
func (s *BoardSuite) TestPin_V3_CoverageGate_NeverPublishedRowTakesTheV2Graph() {
	ws, taskID, assignee, token := s.claimForV3("never-published")
	// NO seedPresence, NO channel beat: the workspace has never
	// published anything (the pre-flip pod shape).
	nudger := &fakeNudger{}
	recon := s.v3Recon(nudger)
	v3svc := board.NewService(s.pool, s.v3Config())

	s.expireLease(taskID)
	s.v3Sweep(recon)
	// The quiet arms own the row either way (the no-evidence floor):
	// the sentinel is armed and answerable.
	armed, _ := s.nudgeState(taskID)
	s.Require().NotEmpty(armed, "never-published workspace: the no-evidence floor armed the sentinel")
	res := s.v3Heartbeat(v3svc, taskID, token)
	s.True(res.Extended)
	s.Greater(s.rawLeaseRemaining(taskID), time.Second,
		"never-published channel: the coverage gate kept the v2 quantum (the full lease) — the missing row is the feature-off shape, NOT a fresh channel")

	// The ramp leg: the SAME workspace after its first publication
	// (the publisher starts, the channel goes fresh) takes the v3
	// window — the staged rollout advances per workspace.
	s.seedPresence(ws, assignee, board.PresenceStateIdle, 0)
	s.expireLease(taskID)
	s.v3Sweep(recon)
	res = s.v3Heartbeat(v3svc, taskID, token)
	s.True(res.Extended)
	s.Less(s.rawLeaseRemaining(taskID), time.Second,
		"first publication flips the workspace's ramp: fresh channel → the v3 window")
}

// TestPin_V3_R1Quantum_WindowOnlyWhenChannelFresh — the response-quantum
// rule applies per the SAME coverage gate: fresh channel → the window
// (v3); stale channel or flag off → the full lease (today's behavior).
func (s *BoardSuite) TestPin_V3_R1Quantum_WindowOnlyWhenChannelFresh() {
	ws, taskID, assignee, token := s.claimForV3("quantum-gate")
	s.seedPresence(ws, assignee, board.PresenceStateIdle, 0)
	nudger := &fakeNudger{}
	recon := s.v3Recon(nudger)
	v3svc := board.NewService(s.pool, s.v3Config())

	s.expireLease(taskID)
	s.v3Sweep(recon)
	res := s.v3Heartbeat(v3svc, taskID, token)
	s.True(res.Extended)
	s.Less(s.rawLeaseRemaining(taskID), time.Second, "fresh channel: the response renewed for the window")

	// Stale channel: the same response class renews for the FULL lease.
	s.expireLease(taskID)
	s.v3Sweep(recon)
	s.staleChannel(ws)
	res = s.v3Heartbeat(v3svc, taskID, token)
	s.True(res.Extended)
	s.Greater(s.rawLeaseRemaining(taskID), time.Second, "stale channel: the coverage gate kept the v2 quantum (the full lease)")

	// Flag off — re-pinned by 0073 lane 3 (named reason: the lane-3
	// stale-channel re-route is PROCESS-GLOBAL, not flag-gated — the
	// v2 arms' production inputs died with the hub's deltas, so a
	// stale channel freezes under the v2 flag too; the old "flag off
	// is today's graph verbatim" leg inherited a stale channel from
	// the leg above and reddened on the freeze).
	// (a) STILL stale: the v2 sweep freezes the row — the lane-3 pin:
	// agentd-down + lease expiry ⇒ freeze, never a nudge it cannot
	// deliver, whatever the flag reads.
	s.expireLease(taskID)
	v2cfg := s.v3Config()
	v2cfg.LadderV3 = false
	v2recon := board.NewReconciler(s.pool, v2cfg, board.WithNudgeSender(nudger.Send))
	s.v3Sweep(v2recon)
	s.hasEventWith(taskID, "presence_freeze", `"source": "channel_down"`)
	s.Greater(s.rawLeaseRemaining(taskID), time.Second,
		"stale channel under the v2 flag: the freeze renewed the claim in place (the re-route is flag-independent)")
	frozen, _ := s.nudgeState(taskID)
	s.Empty(frozen, "the freeze never arms a sentinel on a channel it cannot observe")

	// (b) FRESH channel, flag off: the v2 graph's own shape — the
	// nudge rung arms the slot, and the response renews for the FULL
	// lease (today's quantum, parity pinned).
	s.freshChannel(ws)
	s.expireLease(taskID)
	s.v3Sweep(v2recon)
	armed, _ := s.nudgeState(taskID)
	s.Require().NotEmpty(armed, "fresh channel under the v2 flag: the quiet arms sent the nudge")
	v2svc := board.NewService(s.pool, v2cfg)
	res = s.v3Heartbeat(v2svc, taskID, token)
	s.True(res.Extended)
	s.Greater(s.rawLeaseRemaining(taskID), time.Second, "flag off: the v2 response renews for the lease — parity pinned")
}

// --- Flag-off parity (the graph, not just the quantum) -------------------------

// TestPin_V3_FlagOff_TodaysGraphVerbatim — with the flag off, presence
// rows are INVISIBLE to the ladder: the stamp writes no anchor, the
// due-mark never fires, and the v2 arms decide exactly as they did
// before the lane existed (the NilLiveness no-evidence rung here:
// nudge → silence → wedge).
func (s *BoardSuite) TestPin_V3_FlagOff_TodaysGraphVerbatim() {
	ws, taskID, assignee, _ := s.claimForV3("flag-off-parity")
	// Presence rows that would defer under v3.
	s.seedPresence(ws, assignee, board.PresenceStateMidTurn, 0)
	// A second row whose presence would due-mark under v3 (its OWN
	// workspace — each claim seeds one).
	ws2, taskID2, assignee2, _ := s.claimForV3("flag-off-parity-2")
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET stage_entered_at = now() - interval '5 seconds' WHERE id=$1`, taskID2)
	s.Require().NoError(err)
	s.seedPresence(ws2, assignee2, board.PresenceStateIdle, 0)

	nudger := &fakeNudger{}
	recon := board.NewReconciler(s.pool, s.cfg, board.WithNudgeSender(nudger.Send))

	s.v3Sweep(recon)
	s.Greater(s.rawLeaseRemaining(taskID2), time.Second, "no presence due-mark under v3-off")
	s.expireLease(taskID)
	s.v3Sweep(recon)
	s.Equal(1, nudger.countFor(taskID), "the v2 no-evidence rung nudged the lapsed row (scoped: taskID2's live lease shares this sweep's database)")
	s.rawNudgeAnchorIsNil(taskID, "the v2 stamp writes no ordinal anchor")
	for _, e := range s.boardEventsOf(taskID) {
		s.NotEqual("defer", e.Action, "no v3 deferral under the flag-off graph")
	}
	// The v2 wedge: silence past the sentinel, the ordinal answered by
	// the (mark-less) NilLiveness no-evidence floor.
	s.expireLease(taskID)
	s.v3Sweep(recon)
	s.Equal(board.StageFailed, s.reloadTask(taskID).Stage, "the v2 graph's own verdict stands")
}

// --- The escalation surface (the #2124 lesson) ----------------------------------

// TestPin_V3_EscalationsSurfaceInBoardHealth — stuck_turn and
// stale_presence escalations are NEVER silent: board_health's
// pending_input_by_origin carries every origin this lane parks.
func (s *BoardSuite) TestPin_V3_EscalationsSurfaceInBoardHealth() {
	// A stuck_turn escalation (the ceiling arm).
	ws1, taskID1, assignee1, _ := s.claimForV3("health-stuck-turn")
	s.seedPresenceRow(ws1, assignee1, board.PresenceStateMidTurn, 0, 0, 5*time.Hour)
	nudger := &fakeNudger{}
	recon := s.v3Recon(nudger)
	s.expireLease(taskID1)
	s.v3Sweep(recon)

	// A stale_presence escalation (the MidTurnStaleEscalation bound).
	ws2, taskID2, assignee2, _ := s.claimForV3("health-stale-presence")
	s.seedPresenceRow(ws2, assignee2, board.PresenceStateMidTurn, 0, 3*time.Hour, 3*time.Hour)
	s.expireLease(taskID2)
	s.v3Sweep(recon)

	s.Require().True(s.reloadTask(taskID1).PendingInput)
	s.Require().True(s.reloadTask(taskID2).PendingInput)

	h, err := board.NewService(s.pool, s.v3Config()).BoardHealth(context.Background(), testUser)
	s.Require().NoError(err)
	s.Require().NotNil(h.PendingInputByOrigin)
	s.GreaterOrEqual(h.PendingInputByOrigin[board.PendingOriginStuckTurn], 1,
		"stuck_turn escalations surface in board_health.pending_input_by_origin")
	s.GreaterOrEqual(h.PendingInputByOrigin[board.PendingOriginStalePresence], 1,
		"stale_presence escalations surface in board_health.pending_input_by_origin")
}

// --- helpers -------------------------------------------------------------------

func (s *BoardSuite) rawNudgeAnchorIsNil(taskID, msg string) {
	anchor := s.rawNudgeAnchor(taskID)
	if anchor != nil {
		s.Failf("anchor not nil", "%s (task %s, anchor %d)", msg, taskID, *anchor)
	}
}

// stageResetForNextPin returns a task to a quiet live-claim state (the
// multi-leg pins' isolation helper).
func (s *BoardSuite) stageResetForNextPin(taskID string) {
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET lease_expires_at = now() + interval '2 seconds' WHERE id=$1`, taskID)
	s.Require().NoError(err)
}

// pendingOriginDeref renders the row's pending_origin for assertions.
func (r taskRow) pendingOriginDeref() string {
	if r.PendingOrigin == nil {
		return ""
	}
	return *r.PendingOrigin
}
