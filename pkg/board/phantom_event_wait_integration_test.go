// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// phantom_event_wait_integration_test.go — the 2026-12-30 chain
// (tsk-thematic-cathedral-squeals): a reviewer idled on CI past the
// #1966 retainer's 1h grace, the retainer hard-deleted its session (and
// the session_index row with it), and the phantom reap — which had no
// event-wait consult — struck the live claim. The reapers now hold a
// claim whose event-wait is ACTIVE (declared, younger than
// EventWaitMax) even when its session is gone, and reap it as before
// once the wait ages past the bound.

import (
	"context"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// deleteIndexedSession hard-deletes the session's index row (the
// retainer's #1882 delete tail: the row is gone, not death-marked).
func (s *BoardSuite) deleteIndexedSession(ws, sessionID string) {
	tag, err := s.pool.Exec(context.Background(),
		`DELETE FROM session_index WHERE workspace_id=$1 AND session_id=$2`, ws, sessionID)
	s.Require().NoError(err)
	s.Require().EqualValues(1, tag.RowsAffected())
}

// goneSessionEventWaiter claims a row for a registered session, declares
// an event-wait through the real verb, puts the claim in the reapers'
// window (old mint, live lease), optionally moves it to stage (the
// reviewer shape), and deletes the session's index row.
func (s *BoardSuite) goneSessionEventWaiter(ws, stage string) *board.Claim {
	c := s.claimRegistered(ws)
	s.declareEventWait(c.TaskID, c.Assignee, c.ClaimToken)
	s.ageMintRefreshLeaseLong(c.TaskID)
	if stage != board.StageInProgress {
		_, err := s.pool.Exec(context.Background(), `UPDATE tasks SET stage=$2 WHERE id=$1`, c.TaskID, stage)
		s.Require().NoError(err)
	}
	s.deleteIndexedSession(ws, "sess-"+c.Task.ShortID)
	return c
}

func (s *BoardSuite) requireEventWaitClaimHeld(c *board.Claim) {
	row := s.rawTask(c.TaskID)
	s.Require().NotNil(row.ClaimToken, "the event-waiting claim must survive the sweep")
	s.Equal(c.ClaimToken, *row.ClaimToken)
	s.EqualValues(0, row.FailureCount, "no strike")
	s.Equal(0, s.countEventsFor("reclaim", c.TaskID))
	s.Equal(board.WaitOnEvent, s.waitOn(c.TaskID))
}

// TestPhantomReap_ActiveEventWaitHoldsGoneSession_ThenBoundReaps: the
// phantom arm alone (the chain check disabled). An implementer and a
// reviewer claim, each with an active declared event-wait and a deleted
// session, are held; past EventWaitMax each is reaped as a phantom.
func (s *BoardSuite) TestPhantomReap_ActiveEventWaitHoldsGoneSession_ThenBoundReaps() {
	ctx := context.Background()
	for _, stage := range []string{board.StageInProgress, board.StageInReview} {
		ws := s.seedWorkspace()
		p := s.seedProject(ws, 2)
		e := s.seedEpic(p, board.EpicActive)
		s.seedTask(e, "phantom-event-waiter-"+stage, nil, false)
		s.svc = board.NewService(s.pool, s.cfg, board.WithWorkerSpawner(s.spawner.Spawn))
		c := s.goneSessionEventWaiter(ws, stage)

		recon := s.phantomRecon(nil)
		res, err := recon.Sweep(ctx)
		s.Require().NoError(err)
		require.Equal(s.T(), 0, res.PhantomReaps, "%s: an active event-wait holds the claim though its session is gone", stage)
		s.requireEventWaitClaimHeld(c)

		// Past the bound the wait no longer shelters: the phantom is reaped.
		s.ageEventWait(c.TaskID, board.EventWaitMaxDefault+time.Minute)
		res, err = recon.Sweep(ctx)
		s.Require().NoError(err)
		require.Equal(s.T(), 1, res.PhantomReaps, "%s: past EventWaitMax the phantom reap takes the claim", stage)
		require.Nil(s.T(), s.rawTask(c.TaskID).ClaimToken)
		s.hasEventWith(c.TaskID, "reclaim", "phantom_owner_unresolved")
	}
}

// TestPhantomReap_UndeclaredEventWaitStillReaped: a wait_on='event' row
// with no wait_declared row is unmeasurable, hence never active — the
// hold must not become an unbounded shelter.
func (s *BoardSuite) TestPhantomReap_UndeclaredEventWaitStillReaped() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	s.seedTask(e, "undeclared-event-waiter", nil, false)
	s.svc = board.NewService(s.pool, s.cfg, board.WithWorkerSpawner(s.spawner.Spawn))
	c := s.goneSessionEventWaiter(ws, board.StageInProgress)
	_, err := s.pool.Exec(ctx, `DELETE FROM board_events WHERE item_id=$1 AND action='wait_declared'`, c.TaskID)
	s.Require().NoError(err)

	res, err := s.phantomRecon(nil).Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 1, res.PhantomReaps, "an unmeasurable wait never shelters")
	require.Nil(s.T(), s.rawTask(c.TaskID).ClaimToken)
}

// TestReapers_ActiveEventWaitHoldsGoneSession_ThenBoundReaps: the
// production posture, both live-lease reapers armed (the phantom reap,
// then the chain check in the same sweep). Neither strikes the held
// claim; past the bound it is reaped exactly once.
func (s *BoardSuite) TestReapers_ActiveEventWaitHoldsGoneSession_ThenBoundReaps() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	s.seedTask(e, "event-waiter-gone-session", nil, false)

	liveSrc := &fakeSessionLiveSource{}
	frozenSrc := &fakeSuspendSource{}
	s.svc = board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithSuspendSource(frozenSrc),
		board.WithSessionLiveSource(liveSrc))
	c := s.goneSessionEventWaiter(ws, board.StageInProgress)
	time.Sleep(600 * time.Millisecond)

	enabled := s.resumeRecon(frozenSrc, liveSrc, 500*time.Millisecond)
	res, err := enabled.Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 0, res.PhantomReaps+res.ResumeReaps, "an active event-wait holds the claim in both reapers")
	s.requireEventWaitClaimHeld(c)

	s.ageEventWait(c.TaskID, board.EventWaitMaxDefault+time.Minute)
	res, err = enabled.Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 1, res.PhantomReaps+res.ResumeReaps, "past EventWaitMax exactly one arm reaps it")
	require.Nil(s.T(), s.rawTask(c.TaskID).ClaimToken)
}

// TestResumeReconcile_ActiveEventWaitHoldsGoneSession_ThenBoundReaps:
// the chain check's own active-wait leg (the phantom arm kept out by a
// grace wider than the row's mint age, as in
// TestResumeReconcile_TombstonedEventWaiterReapedByChainCheck).
func (s *BoardSuite) TestResumeReconcile_ActiveEventWaitHoldsGoneSession_ThenBoundReaps() {
	ctx := context.Background()
	saved := s.cfg
	defer func() { s.cfg = saved }()
	s.cfg.PhantomReapGrace = 3 * time.Hour

	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	s.seedTask(e, "chain-event-waiter-gone-session", nil, false)

	liveSrc := &fakeSessionLiveSource{}
	frozenSrc := &fakeSuspendSource{}
	s.svc = board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithSuspendSource(frozenSrc),
		board.WithSessionLiveSource(liveSrc))
	c := s.goneSessionEventWaiter(ws, board.StageInProgress)
	time.Sleep(600 * time.Millisecond)

	enabled := s.resumeRecon(frozenSrc, liveSrc, 500*time.Millisecond)
	res, err := enabled.Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 0, res.PhantomReaps, "the widened phantom grace keeps the phantom arm out")
	require.Equal(s.T(), 0, res.ResumeReaps, "the chain check holds an active declared event-wait whose session is gone")
	s.requireEventWaitClaimHeld(c)

	s.ageEventWait(c.TaskID, board.EventWaitMaxDefault+time.Minute)
	res, err = enabled.Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 1, res.ResumeReaps, "past EventWaitMax the chain check reaps it")
	require.Nil(s.T(), s.rawTask(c.TaskID).ClaimToken)
}
