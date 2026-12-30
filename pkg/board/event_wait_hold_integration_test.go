// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// event_wait_hold_integration_test.go — the 2026-12-27 typed-wait
// incident's store-backed pins (event_wait_hold.go): the FULL
// rc1Reclaims sweep on a real PG board.
//
//   - EW-A (the incident, v3 graph): tsk-suave-textile-paints declared
//     board_wait{waitOn:event, condition:ci_green(2579)} after pushing;
//     CI sat pending in a saturated runner queue for 4h+; the worker's
//     session kept answering sentinels with tool activity. Pre-fix: the
//     lapse nudged, the tool answer past the 4h advance-lapse bound
//     escalated stuck_turn (the reason the incident logged verbatim).
//     Post-fix: every lapse is held (event_wait source) — no sentinel,
//     no stuck_turn, no wedge, the claim and the wait intact.
//   - EW-B (the incident, v2 graph + the #2554 veto): the same wait
//     with an executing session on the v2 graph; pre-fix the veto's
//     busy cap escalated stuck_turn after boardBusyRenewCap deferrals.
//     Post-fix: 20 sweeps, zero escalation.
//   - EW-C (the bound): the same wait past EventWaitMax (default 24h)
//     escalates on the next lease-due sweep: the owner question
//     (pending_origin=stuck_turn, claim HELD) with a "wait expired"
//     reason naming the condition's prose and the bound — never a
//     wedge, never a re-pool.
//   - EW-D (the bound is a knob): a configured EventWaitMax shorter
//     than the wait's age escalates; the default does not.
//   - EW-E (an idle, NON-waiting row is untouched): the hold keys on
//     wait_on='event' only — the ordinary lapse still nudges.

import (
	"context"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// incidentLapse is the deployment's advance-lapse bound the incident
// logged ("the 4h0m0s advance-lapse bound").
const incidentLapse = 4 * time.Hour

func (s *BoardSuite) declareEventWait(taskID, assignee, token string) {
	_, err := s.svc.DeclareWait(context.Background(), s.agent(assignee, token), taskID, "",
		board.WaitOnEvent, "CI on PR 2579 (13 checks pending, saturated runner queue)", "ci_green(2579)", "")
	s.Require().NoError(err)
	on, _ := s.waitDress(taskID)
	s.Require().Equal(board.WaitOnEvent, on)
}

// ageEventWait backdates the wait_declared event (the hold's clock: the
// declaration's own audit timestamp).
func (s *BoardSuite) ageEventWait(taskID string, d time.Duration) {
	tag, err := s.pool.Exec(context.Background(),
		`UPDATE board_events SET created_at = created_at - make_interval(secs=>$2::float8)
		 WHERE item_id=$1 AND action='wait_declared'`, taskID, d.Seconds())
	s.Require().NoError(err)
	s.Require().EqualValues(1, tag.RowsAffected())
}

func (s *BoardSuite) ageMintAndProgress(taskID string, d time.Duration) {
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET stage_entered_at = now() - make_interval(secs=>$2::float8),
		                  last_progress_at = now() - make_interval(secs=>$2::float8) WHERE id=$1`,
		taskID, d.Seconds())
	s.Require().NoError(err)
}

func (s *BoardSuite) assertEventWaitHeld(taskID, token string, nudger *fakeNudger) {
	row := s.rawTask(taskID)
	s.Equal(board.StageInProgress, row.Stage, "an event-waiting row is never wedged")
	s.False(row.PendingInput, "an active event-wait never escalates (no stuck_turn)")
	s.Require().NotNil(row.ClaimToken, "the claim is held")
	s.Equal(token, *row.ClaimToken)
	on, _ := s.waitDress(taskID)
	s.Equal(board.WaitOnEvent, on, "the declared wait survives the sweep")
	s.Equal(0, s.countEventsFor("stuck_turn_escalation", taskID))
	s.Equal(0, s.countEventsFor("wedge", taskID))
	s.Equal(0, s.countEventsFor("reclaim", taskID))
	s.Equal(0, nudger.count(), "no sentinel for a worker that declared what it waits on")
}

func (s *BoardSuite) TestPin_EWA_EventWaitPastAdvanceLapse_V3_NoStuckTurn() {
	ws, taskID, assignee, token := s.claimForV3("ew-a-ci-green-2579")
	s.declareEventWait(taskID, assignee, token)
	s.ageMintAndProgress(taskID, incidentLapse+30*time.Minute)
	s.seedPresence(ws, assignee, board.PresenceStateIdle, 5)
	nudger := &fakeNudger{}
	cfg := s.v3Config()
	cfg.HeartbeatLapseThreshold = incidentLapse
	recon := board.NewReconciler(s.pool, cfg, board.WithNudgeSender(nudger.Send), board.WithFailpoint(s.fps.fp))

	// Several lapse cycles with tool activity between them (the worker
	// polling CI): each would have been a sentinel + a tool answer.
	seq := int64(5)
	for i := 0; i < 4; i++ {
		s.expireLease(taskID)
		s.v3Sweep(recon)
		s.assertEventWaitHeld(taskID, token, nudger)
		s.leaseFuture(taskID)
		seq++
		_, err := s.pool.Exec(context.Background(),
			`UPDATE session_presence SET reaction_seq = $2 WHERE session_id=$1`, assignee, seq)
		s.Require().NoError(err)
	}
	s.Equal(4, s.countEventsFor(board.ActionEventWaitHold, taskID), "every held lapse is audited (one row per lapse)")
	s.hasEventWith(taskID, board.ActionEventWaitHold, "ci_green(2579)")
}

func (s *BoardSuite) TestPin_EWB_EventWaitActiveSession_V2Veto_NoStuckTurn() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "ew-b-v2-veto", nil, false)
	c := s.claimOrFail(ws)
	assignee := s.reloadTask(task.ID).AssigneeSession
	s.Require().NotEmpty(assignee)
	s.declareEventWait(task.ID, assignee, c.ClaimToken)

	lives := &fakeLiveness{}
	lives.set(assignee, board.AssigneeObservation{Observed: true, Exists: true, Busy: true})
	nudger := &fakeNudger{}
	quiet := scriptedQuiet{assignee: quietFor(5*time.Minute, true)}
	cfg := s.cfg
	cfg.HeartbeatLapseThreshold = incidentLapse
	recon := board.NewReconciler(s.pool, cfg,
		board.WithLivenessSource(lives), board.WithNudgeSender(nudger.Send), board.WithQuietSource(quiet),
		board.WithWorkerAborter(s.aborter.Abort), board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending), board.WithFailpoint(s.fps.fp))
	s.ageProgress(task.ID, incidentLapse+30*time.Minute)

	// The D pin's loop bound: pre-fix the busy cap escalated within
	// ≤ 8 sweeps; 20 sweeps must stay held.
	for i := 0; i < 20; i++ {
		s.expireLease(task.ID)
		s.rc1Sweep(recon)
		s.assertEventWaitHeld(task.ID, c.ClaimToken, nudger)
	}
	s.Equal(0, s.busyRenews(task.ID), "the hold spends no busy budget")
	s.Equal(0, s.countEventsFor("defer", task.ID), "the hold is not the session-activity deferral")
}

// assertWaitExpiredEscalated: the bound's terminus — the owner question,
// the claim held, the wait converted to the owner's (wait_on='user').
func (s *BoardSuite) assertWaitExpiredEscalated(taskID, token string) {
	row := s.rawTask(taskID)
	s.Equal(board.StageInProgress, row.Stage, "an expired wait is an owner question, never a wedge")
	s.True(row.PendingInput)
	s.Equal(board.PendingOriginStuckTurn, row.pendingOriginDeref())
	s.Require().NotNil(row.ClaimToken, "the escalation holds the claim")
	s.Equal(token, *row.ClaimToken)
	on, reason := s.waitDress(taskID)
	s.Equal(board.WaitOnUser, on)
	s.Contains(reason, "wait expired")
	s.Contains(reason, "CI on PR 2579", "the reason names what the worker declared it waits on")
	s.Equal(0, s.countEventsFor("wedge", taskID))
	s.Equal(0, s.countEventsFor("stuck_turn_escalation", taskID), "the expiry is its own audited class")
	s.Equal(1, s.countEventsFor(board.ActionWaitExpiredEscalation, taskID))
	s.hasEventWith(taskID, "wait_cleared", "wait_expired")
}

func (s *BoardSuite) TestPin_EWC_EventWaitPastMaxWait_EscalatesWaitExpired() {
	ws, taskID, assignee, token := s.claimForV3("ew-c-max-wait")
	s.declareEventWait(taskID, assignee, token)
	s.ageMintAndProgress(taskID, board.EventWaitMaxDefault+time.Hour)
	s.seedPresence(ws, assignee, board.PresenceStateIdle, 5)
	nudger := &fakeNudger{}
	cfg := s.v3Config()
	cfg.HeartbeatLapseThreshold = incidentLapse
	recon := board.NewReconciler(s.pool, cfg, board.WithNudgeSender(nudger.Send), board.WithFailpoint(s.fps.fp))

	// Inside the bound: held.
	s.ageEventWait(taskID, board.EventWaitMaxDefault-time.Minute)
	s.expireLease(taskID)
	s.v3Sweep(recon)
	s.assertEventWaitHeld(taskID, token, nudger)

	// Past the bound: the next lease-due sweep escalates.
	s.ageEventWait(taskID, 2*time.Minute)
	s.expireLease(taskID)
	s.v3Sweep(recon)
	s.assertWaitExpiredEscalated(taskID, token)
	s.Equal(0, nudger.count())
	_, reason := s.waitDress(taskID)
	s.Contains(reason, board.EventWaitMaxDefault.String(), "the reason names the bound")
}

func (s *BoardSuite) TestPin_EWD_EventWaitMaxIsConfigurable() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "ew-d-knob", nil, false)
	c := s.claimOrFail(ws)
	assignee := s.reloadTask(task.ID).AssigneeSession
	s.declareEventWait(task.ID, assignee, c.ClaimToken)
	s.ageEventWait(task.ID, 2*time.Hour)

	nudger := &fakeNudger{}
	cfg := s.cfg
	cfg.EventWaitMax = time.Hour
	recon := board.NewReconciler(s.pool, cfg, board.WithLivenessSource(&fakeLiveness{}),
		board.WithNudgeSender(nudger.Send), board.WithFailpoint(s.fps.fp))
	s.expireLease(task.ID)
	s.rc1Sweep(recon)
	s.assertWaitExpiredEscalated(task.ID, c.ClaimToken)
	_, reason := s.waitDress(task.ID)
	s.Contains(reason, "1h0m0s")
}

func (s *BoardSuite) TestPin_EWE_NonWaitingRow_LadderUnchanged() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "ew-e-no-wait", nil, false)
	s.claimOrFail(ws)
	assignee := s.reloadTask(task.ID).AssigneeSession
	lives := &fakeLiveness{}
	lives.set(assignee, board.AssigneeObservation{Observed: true, Exists: true})
	nudger := &fakeNudger{}
	recon := board.NewReconciler(s.pool, s.cfg, board.WithLivenessSource(lives),
		board.WithNudgeSender(nudger.Send), board.WithFailpoint(s.fps.fp))
	s.ageProgress(task.ID, 100*time.Minute)
	s.expireLease(task.ID)
	s.rc1Sweep(recon)
	s.Equal(1, nudger.count(), "no declared wait: the lapse nudges exactly as before")
	s.Equal(0, s.countEventsFor(board.ActionEventWaitHold, task.ID))
}

// EW-F (the unmeasurable wait is EXPIRED, never held): the scan's
// absent-row mapping (reconciler.go — `wd.since IS NULL` → waitExpired).
// A wait_on='event' row whose wait_declared audit row is gone (aged out
// of board_events) has no clock; the hold must refuse to shelter it
// indefinitely and escalate on the first lease-due sweep, dressed with
// the "unmeasured time" reason. A regression flipping the NULL leg to
// held would make such waits unbounded — this pin goes red then.
func (s *BoardSuite) TestPin_EWF_EventWaitDeclarationRowAbsent_EscalatesUnmeasured() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "ew-f-absent-declaration", nil, false)
	c := s.claimOrFail(ws)
	assignee := s.reloadTask(task.ID).AssigneeSession
	s.Require().NotEmpty(assignee)
	s.declareEventWait(task.ID, assignee, c.ClaimToken)

	tag, err := s.pool.Exec(context.Background(),
		`DELETE FROM board_events WHERE item_id=$1 AND action='wait_declared'`, task.ID)
	s.Require().NoError(err)
	s.Require().EqualValues(1, tag.RowsAffected(), "exactly the declaration's audit row is removed")

	nudger := &fakeNudger{}
	recon := board.NewReconciler(s.pool, s.cfg, board.WithLivenessSource(&fakeLiveness{}),
		board.WithNudgeSender(nudger.Send), board.WithFailpoint(s.fps.fp))
	s.expireLease(task.ID)
	s.rc1Sweep(recon)

	s.assertWaitExpiredEscalated(task.ID, c.ClaimToken)
	s.Equal(0, s.countEventsFor(board.ActionEventWaitHold, task.ID), "an unmeasurable wait is never held")
	s.Equal(0, nudger.count())
	_, reason := s.waitDress(task.ID)
	s.Contains(reason, "unmeasured time", "the reason says the wait's age is unknown")
}

// EW-G (composition with the #2573 pressure hold): the backpressure
// hold runs FIRST in the same sweep transaction, so a pressured victim
// whose event-wait is already past EventWaitMax is held by the pressure
// arm alone — exactly one pressure_hold row, no event_wait_hold, no
// wait_expired_escalation (no double renewal, no escalation of a
// worker the platform is starving). On the first UNPRESSURED lease-due
// sweep the wall-clock bound (not credited for pressured time) fires.
func (s *BoardSuite) TestPin_EWG_EventWaitUnderPressure_PressureHoldsThenExpiryEscalates() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "ew-g-pressure-composition", nil, false)
	c := s.claimOrFail(ws)
	assignee := s.reloadTask(task.ID).AssigneeSession
	s.Require().NotEmpty(assignee)

	hub := board.NewPressureHub()
	cfg := s.pressureCfg()
	api := board.NewService(s.pool, cfg, board.WithPressureHub(hub))
	lives := &fakeLiveness{}
	lives.set(assignee, board.AssigneeObservation{Observed: true, Exists: true, Busy: true})
	nudger := &fakeNudger{}
	recon := board.NewReconciler(s.pool, cfg,
		board.WithLivenessSource(lives),
		board.WithNudgeSender(nudger.Send),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
		board.WithPressureHub(hub),
	)

	s.declareEventWait(task.ID, assignee, c.ClaimToken)
	s.ageEventWait(task.ID, board.EventWaitMaxDefault+time.Hour)
	s.ageProgress(task.ID, incidentLapse+30*time.Minute)

	// Pressured: the pressure arm holds; the wait arm never sees the row.
	s.pressurize(api, ws)
	s.expireLease(task.ID)
	s.rc1Sweep(recon)
	row := s.rawTask(task.ID)
	s.Equal(board.StageInProgress, row.Stage)
	s.False(row.PendingInput, "no escalation while the workspace is pressured")
	s.Require().NotNil(row.ClaimToken)
	s.Equal(c.ClaimToken, *row.ClaimToken)
	on, _ := s.waitDress(task.ID)
	s.Equal(board.WaitOnEvent, on, "the wait survives the pressured sweep")
	s.Equal(1, s.countEventsFor(board.ActionPressureHold, task.ID), "the pressure arm names the hold")
	s.Equal(0, s.countEventsFor(board.ActionEventWaitHold, task.ID), "no double renewal by the wait arm")
	s.Equal(0, s.countEventsFor(board.ActionWaitExpiredEscalation, task.ID))
	s.Equal(0, nudger.count())

	// Relieved: the first unpressured lease-due sweep escalates the
	// expired wait (wall-clock bound, no pressure credit).
	s.relieve(api, ws)
	s.expireLease(task.ID)
	s.rc1Sweep(recon)
	s.assertWaitExpiredEscalated(task.ID, c.ClaimToken)
	s.Equal(1, s.countEventsFor(board.ActionPressureHold, task.ID), "no further pressure hold once relieved")
	s.Equal(0, s.countEventsFor(board.ActionEventWaitHold, task.ID))
	s.Equal(0, nudger.count())
}
