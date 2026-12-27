// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// session_activity_integration_test.go — the 2026-12-27 incident's
// store-backed pins: the FULL rc1Reclaims sweep (scan → decision →
// session-activity veto → write half) on a real PG board.
//
//   - 20261227-A (the regression): board progress stale 100 minutes,
//     the holder's last worker-activity frame 5 minutes ago — the
//     lapse nudges, the unanswered sentinel's verdict is VETOED: the
//     row stays in_progress with its claim, failure_count untouched,
//     zero wedge events, one session_active defer audit row.
//   - 20261227-B (detection kept): the same row with an IDLE session
//     (last frame 30 minutes ago, not busy) is wedged exactly as
//     before.
//
// The existing-behavior pin is heartbeat_lapse_2043's 2043-B: a
// reconciler with NO quiet source (nothing consultable) still lands
// the wedge verdict on a lapsed, unanswered row.

package board_test

import (
	"context"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// scriptedQuiet is the AssigneeQuietSource double for the store pins:
// a fixed answer per holder ref.
type scriptedQuiet map[string]board.AssigneeQuietAnswer

func (q scriptedQuiet) AssigneeQuiet(_ context.Context, refs []string) map[string]board.AssigneeQuietAnswer {
	out := make(map[string]board.AssigneeQuietAnswer, len(refs))
	for _, r := range refs {
		if a, ok := q[r]; ok {
			out[r] = a
		}
	}
	return out
}

func quietFor(d time.Duration, busy bool) board.AssigneeQuietAnswer {
	q := int(d.Seconds())
	a := board.AssigneeQuietAnswer{QuietSeconds: &q}
	if busy {
		b := q
		a.BusySeconds = &b
	}
	return a
}

func (s *BoardSuite) activityRecon(lives board.AssigneeLivenessSource, nudger board.NudgeSender, quiet board.AssigneeQuietSource) *board.Reconciler {
	return board.NewReconciler(s.pool, s.cfg,
		board.WithLivenessSource(lives),
		board.WithNudgeSender(nudger),
		board.WithQuietSource(quiet),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
	)
}

func (s *BoardSuite) failureCount(taskID string) int {
	var fc int
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT failure_count FROM tasks WHERE id=$1`, taskID).Scan(&fc))
	return fc
}

// lapseToVerdict drives the incident's two sweeps: the progress clock
// aged past the 90m threshold → lapse → sentinel; the sentinel's
// window closes unanswered → the verdict sweep.
func (s *BoardSuite) lapseToVerdict(taskID string, recon *board.Reconciler, nudger *fakeNudger) {
	s.ageProgress(taskID, 100*time.Minute)
	s.expireLease(taskID)
	s.rc1Sweep(recon)
	s.Require().Equal(1, nudger.count(), "the lapsed row takes the sentinel first")
	s.Require().Equal(board.StageInProgress, s.rawTask(taskID).Stage)
	s.expireLease(taskID)
	s.rc1Sweep(recon)
}

func (s *BoardSuite) TestPin_20261227A_StaleProgressActiveSession_NotWedged() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "active-not-wedged", nil, false)

	c := s.claimOrFail(ws)
	assignee := s.reloadTask(task.ID).AssigneeSession
	s.Require().NotEmpty(assignee)
	lives := &fakeLiveness{}
	lives.set(assignee, board.AssigneeObservation{Observed: true, Exists: true, Busy: true})
	nudger := &fakeNudger{}
	quiet := scriptedQuiet{assignee: quietFor(5*time.Minute, true)}
	recon := s.activityRecon(lives, nudger.Send, quiet)

	before := s.failureCount(task.ID)
	abortsBefore := s.aborter.count()
	s.lapseToVerdict(task.ID, recon, nudger)

	row := s.rawTask(task.ID)
	s.Equal(board.StageInProgress, row.Stage, "an executing worker is never wedged (the 2026-12-27 incident)")
	s.Require().NotNil(row.ClaimToken, "the claim survives the vetoed verdict")
	s.Equal(c.ClaimToken, *row.ClaimToken)
	s.Equal(before, s.failureCount(task.ID), "no strike for a vetoed verdict")
	s.Equal(0, s.countEventsFor("wedge", task.ID), "no wedge audit row")
	s.Equal(1, s.countEventsFor("defer", task.ID), "the hold is audited (source=session_active)")
	s.leaseFuture(task.ID)
	s.Equal(abortsBefore, s.aborter.count(), "the executing session is never aborted")
}

func (s *BoardSuite) TestPin_20261227B_IdleSession_StillWedged() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "idle-still-wedged", nil, false)

	s.claimOrFail(ws)
	assignee := s.reloadTask(task.ID).AssigneeSession
	lives := &fakeLiveness{}
	lives.set(assignee, board.AssigneeObservation{Observed: true, Exists: true})
	nudger := &fakeNudger{}
	quiet := scriptedQuiet{assignee: quietFor(30*time.Minute, false)}
	recon := s.activityRecon(lives, nudger.Send, quiet)

	s.lapseToVerdict(task.ID, recon, nudger)

	s.Equal(board.StageFailed, s.rawTask(task.ID).Stage, "an idle session with an unanswered sentinel is wedged")
	s.Equal(1, s.countEventsFor("wedge", task.ID))
	s.Equal(0, s.countEventsFor("defer", task.ID))
}
