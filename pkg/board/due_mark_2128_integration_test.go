// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// due_mark_2128_integration_test.go — issue #2128's born-red pins: the
// fresh-due-mark renewal veto. Live evidence (probe B on deployed
// v0.44.20, reports/evidence/tsk-spherical-factory-generates/
// post-deploy-ladder-probes-v0.44.20.md §2): park 05:23:13.2 (turn
// activity ended 0.65s prior) → due-mark 05:23:13.5 → sweep renewed
// 05:23:13.887 (+45m, NO nudge) — the renewal WHERE carried no
// fresh-due-mark guard, and the parking turn's trailing frames still
// read as movement/busy liveness inside the ~1s observation-lag
// window, so the renewal erased a due-mark 0.4s old and deferred the
// park's nudge by a full lease.
//
// Fix under test: DueMarkObservationLag (default 1s, zero = disabled)
// bounds a renewal veto — a lease-due, sentinel-less row whose
// due-mark stamp is younger than the lag falls through to the quiet
// arms instead of renewing on the observation legs; the renewal write
// itself re-checks the predicate (the applyRenewTx WHERE belt).
//
//	2128-A  the masking shape, born-red: park → due-mark → ONE sweep
//	        whose observation still reports the trailing frames
//	        (movement) ⇒ NUDGE, not renewal — no renew event, the
//	        sentinel armed, the lease re-armed at the MEASURE WINDOW
//	        scale (the pin: a park whose trailing frames land inside
//	        the lag window is nudged well within one measure window;
//	        pre-fix the due-mark was erased and the nudge deferred by
//	        a full lease).
//	2128-B  the busy leg of the same window (probe B's evidence
//	        hedged "movement/busy-liveness"): Busy ALONE as the
//	        would-be renewal evidence routes to the nudge arm too.
//	2128-C  the boundary: a due-mark AGED PAST the lag renews on
//	        movement exactly as before — the veto is a WINDOW, never
//	        a ban (the over-block counter-scenario, pinned green).
//	2128-D  the control: a quiet row with a fresh due-mark nudges
//	        (the #2065-A shape with the guard armed — the ordinary
//	        event-acceleration path is unbroken).
//
// Clock: the house DB-clock seam — the due-mark itself writes
// lease_expires_at=now() (ConsumeTurnEnd), and aging a mark past the
// lag rewinds the stamp (expireLease-style), so every pin asserts
// state deltas with no sleep on the critical path.

package board_test

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// pin2128Recon arms the fresh-due-mark guard on a custom config (the
// pin2100Recon pattern): a LONG lease (the only thing that can due
// this row is the event), a sub-floor measure window (the nudge arm's
// lease extension must not read as a renewal), and a lag WIDER than
// the sweep's own latency so the due-mark is deterministically fresh
// inside the window (the mark lands milliseconds before the sweep).
func (s *BoardSuite) pin2128Recon(lives board.AssigneeLivenessSource, nudger board.NudgeSender) *board.Reconciler {
	cfg := s.cfg
	cfg.LeaseDuration = 10 * time.Minute
	cfg.NudgeMeasureWindow = 300 * time.Millisecond
	cfg.DueMarkObservationLag = 2 * time.Second
	return board.NewReconciler(s.pool, cfg,
		board.WithLivenessSource(lives),
		board.WithNudgeSender(nudger),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
	)
}

// parkDueMark reproduces probe B's park: the worker's turn ended with
// no advance while its lease was armed far into the future, the
// turn-end fold marked the row due (the event-driven entry), and the
// sweep's observation still carries the parking turn's trailing
// frames. Returns the assignee for observation scripting.
func (s *BoardSuite) parkDueMark(c *board.Claim) string {
	assignee := s.reloadTask(c.TaskID).AssigneeSession
	s.Require().NotEmpty(assignee, "the harness spawner stamps the assignee")
	s.armLiveLease(c.TaskID)
	marked, err := s.svc.ConsumeTurnEnd(context.Background(), board.TurnEndDueMark{
		WorkspaceID: s.taskWorkspace(c.TaskID),
		SessionRefs: []string{assignee},
		Epoch:       1,
		Advanced:    false,
	})
	s.Require().NoError(err)
	s.Require().True(marked, "the no-advance park must due-mark the live claim")
	return assignee
}

// taskWorkspace resolves the row's target workspace (the due-mark's
// project join scope).
func (s *BoardSuite) taskWorkspace(taskID string) string {
	var ws string
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT p.target_workspace_id::text FROM tasks t JOIN projects p ON p.id=t.project_id WHERE t.id=$1`,
		taskID).Scan(&ws))
	return ws
}

// leaseScale asserts the row's lease sits in the MEASURE-WINDOW scale
// (a nudge re-arm), never the LeaseDuration scale (a masking renewal
// would write +10m here — the observable the born-red pin hangs on).
func (s *BoardSuite) leaseScale(taskID string) {
	var lease time.Time
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT lease_expires_at FROM tasks WHERE id=$1`, taskID).Scan(&lease))
	s.True(lease.After(time.Now()), "the lease is re-armed (the nudge's measurement point)")
	s.True(lease.Before(time.Now().Add(time.Minute)),
		"the extension is the MEASURE WINDOW (300ms-class), not the 10m lease — a masking renewal wrote this")
}

// freshGuardCount reads the #2128 veto's counter (the delta basis).
func freshGuardCount() float64 {
	return testutil.ToFloat64(board.LadderFreshDueMarkGuardCounter())
}

func (s *BoardSuite) TestPin_2128A_TrailingFramesInsideLagNudgeNotRenew() {
	_, c := s.seedClaimedTask("2128-trailing-frames")
	assignee := s.parkDueMark(c)

	// The parking turn's trailing frames: the sweep's observation still
	// reads them as movement (probe B's exact evidence class — the
	// ~1s observation lag the window bounds).
	lives := &fakeLiveness{}
	lives.set(assignee, liveMoving())
	nudger := &fakeNudger{}
	recon := s.pin2128Recon(lives, nudger.Send)

	before := freshGuardCount()
	s.rc1Sweep(recon)

	require.Equal(s.T(), 1, nudger.count(),
		"the FIRST sweep after park sends the sentinel — the masking renewal may not eat the fresh due-mark (probe B: park→nudge deferred 45m pre-fix)")
	nudgeID, nudgedAt := s.nudgeState(c.TaskID)
	require.NotEmpty(s.T(), nudgeID, "the sentinel is recorded on the row")
	require.NotNil(s.T(), nudgedAt)
	require.Equal(s.T(), 0, s.countEventsFor("renew", c.TaskID),
		"no ladderRenew on a due-mark younger than the observation lag — the WHERE belt and the decision arm hold")
	require.InDelta(s.T(), before+1, freshGuardCount(), 0.0001,
		"the veto's counterfactual scrape moves (the #2128 observability)")
	s.leaseScale(c.TaskID)
	row := s.rawTask(c.TaskID)
	require.Equal(s.T(), board.StageInProgress, row.Stage, "the nudge episode opened; the row is not reclaimed")
	require.NotNil(s.T(), row.ClaimToken, "the claim survives — a parked worker is asked, not deposed")
}

func (s *BoardSuite) TestPin_2128B_BusyLivenessInsideLagNudgeNotRenew() {
	_, c := s.seedClaimedTask("2128-busy-liveness")
	assignee := s.parkDueMark(c)

	// The busy leg (probe B's hedged evidence: "movement/busy
	// liveness"): Busy ALONE would renew (the busy-gate rung); inside
	// the lag it routes to the nudge arm with the trailing frames.
	lives := &fakeLiveness{}
	lives.set(assignee, board.AssigneeObservation{Observed: true, Exists: true, Busy: true})
	nudger := &fakeNudger{}
	recon := s.pin2128Recon(lives, nudger.Send)

	before := freshGuardCount()
	s.rc1Sweep(recon)

	require.Equal(s.T(), 1, nudger.count(), "the busy leg of the masking window nudges too")
	require.Equal(s.T(), 0, s.countEventsFor("renew", c.TaskID), "no busy-gate renewal inside the lag window")
	require.InDelta(s.T(), before+1, freshGuardCount(), 0.0001)
	s.leaseScale(c.TaskID)
}

func (s *BoardSuite) TestPin_2128C_DueMarkOlderThanLagRenewsOnMovement() {
	_, c := s.seedClaimedTask("2128-aged-mark")
	assignee := s.parkDueMark(c)

	// Age the due-mark past the lag (the house clock seam: the stamp IS
	// the mark's clock — rewinding it 3s is a mark that landed 3s ago,
	// observation-lag evidence now trustworthy).
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET lease_expires_at = now() - interval '3 seconds' WHERE id=$1`, c.TaskID)
	s.Require().NoError(err)

	lives := &fakeLiveness{}
	lives.set(assignee, liveMoving())
	nudger := &fakeNudger{}
	recon := s.pin2128Recon(lives, nudger.Send)

	before := freshGuardCount()
	s.rc1Sweep(recon)

	s.leaseFuture(c.TaskID)
	require.Equal(s.T(), 0, nudger.count(), "an AGED due-mark with real movement renews — the veto is a window, never a ban")
	require.Equal(s.T(), 1, s.countEventsFor("renew", c.TaskID), "the ordinary movement renewal lands (with its #2100-R4 audit row)")
	require.InDelta(s.T(), before, freshGuardCount(), 0.0001, "the veto did not fire — the mark is outside the window")
}

func (s *BoardSuite) TestPin_2128D_QuiteFreshMarkStillNudges() {
	_, c := s.seedClaimedTask("2128-quiet-control")
	assignee := s.parkDueMark(c)

	// The control: a QUIET row with a fresh due-mark takes the quiet
	// arms exactly as before (the #2065-A event-acceleration path, with
	// the guard armed — nothing about the veto changes the quiet case).
	lives := &fakeLiveness{}
	lives.set(assignee, liveQuiet())
	nudger := &fakeNudger{}
	recon := s.pin2128Recon(lives, nudger.Send)

	before := freshGuardCount()
	s.rc1Sweep(recon)

	require.Equal(s.T(), 1, nudger.count(), "the ordinary quiet path nudges a fresh due-mark")
	require.Equal(s.T(), 0, s.countEventsFor("renew", c.TaskID))
	require.InDelta(s.T(), before, freshGuardCount(), 0.0001,
		"quiet evidence never trips the veto (nothing was suppressed)")
	s.leaseScale(c.TaskID)
}

// TestPin_2128E_GuardDisabledByZeroIsTodayBehavior — the inert
// posture: DueMarkObservationLag=0 keeps the pre-#2128 renewal
// verbatim (the kill-switch/rollback lever AND the hand-built-config
// contract — every EngineConfig constructed without the knob behaves
// byte-identically). The probe-B shape renews on the trailing frames.
func (s *BoardSuite) TestPin_2128E_GuardDisabledByZeroIsTodayBehavior() {
	_, c := s.seedClaimedTask("2128-guard-off")
	assignee := s.parkDueMark(c)

	cfg := s.cfg
	cfg.LeaseDuration = 10 * time.Minute
	cfg.NudgeMeasureWindow = 300 * time.Millisecond
	cfg.DueMarkObservationLag = 0 // disabled: pre-#2128 behavior
	lives := &fakeLiveness{}
	lives.set(assignee, liveMoving())
	nudger := &fakeNudger{}
	recon := board.NewReconciler(s.pool, cfg,
		board.WithLivenessSource(lives),
		board.WithNudgeSender(nudger.Send),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
	)

	before := freshGuardCount()
	s.rc1Sweep(recon)

	require.Equal(s.T(), 0, nudger.count(), "guard off: the trailing-frames renewal fires (today's behavior, byte-identical)")
	require.Equal(s.T(), 1, s.countEventsFor("renew", c.TaskID))
	s.leaseFuture(c.TaskID)
	require.InDelta(s.T(), before, freshGuardCount(), 0.0001)
}
