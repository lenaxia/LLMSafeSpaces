// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// phantom_event_wait_integration_test.go — the 2026-12-30 chain
// (tsk-thematic-cathedral-squeals): a reviewer idled on CI past the
// #1966 retainer's 1h grace, the retainer hard-deleted its session (and
// the session_index row with it), and the phantom reap struck the live
// claim. The retainer no longer deletes a claim-referenced session (the
// primary fix, board_worker_retention_integration_test.go). The belt
// pinned here: a claim whose session is DEFINITIVELY gone is not held
// (nobody can finish it), but when its declared event-wait was still
// active (younger than EventWaitMax) the reapers release it WITHOUT a
// strike (reason session_lost_while_waiting) and the story re-queues. A
// gone session without an active wait keeps the strike.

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
// window (old mint, live lease), and deletes the session's index row.
func (s *BoardSuite) goneSessionEventWaiter(ws string) *board.Claim {
	c := s.claimRegistered(ws)
	s.declareEventWait(c.TaskID, c.Assignee, c.ClaimToken)
	s.ageMintRefreshLeaseLong(c.TaskID)
	s.deleteIndexedSession(ws, "sess-"+c.Task.ShortID)
	return c
}

// requireReleasedWithoutStrike: the claim is gone, the story is not
// billed, and the audit row names the release.
func (s *BoardSuite) requireReleasedWithoutStrike(taskID string) {
	row := s.rawTask(taskID)
	s.Require().Nil(row.ClaimToken, "a gone session's claim is released, never held to the bound")
	s.EqualValues(0, row.FailureCount, "losing the session while waiting by design is not a strike")
	s.hasEventWith(taskID, "reclaim", board.ReclaimReasonSessionLostWhileWaiting)
	s.hasEventWith(taskID, "reclaim", "session lost while waiting on CI on PR 2579")
	var lastFailed bool
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT last_attempt_failed FROM tasks WHERE id=$1`, taskID).Scan(&lastFailed))
	s.False(lastFailed, "the release is not a failed attempt")
}

func (s *BoardSuite) requireStruck(taskID, reason string) {
	row := s.rawTask(taskID)
	s.Require().Nil(row.ClaimToken)
	s.EqualValues(1, row.FailureCount, "a gone session without an active wait keeps today's strike")
	s.hasEventWith(taskID, "reclaim", reason)
}

// The phantom arm alone (the chain check disabled): gone session + active
// wait → released, no strike, and the story re-queues; gone session +
// EXPIRED wait → struck; gone session + no wait → struck.
func (s *BoardSuite) TestPhantomReap_GoneSessionActiveWait_ReleasedWithoutStrike() {
	ctx := context.Background()
	recon := s.phantomRecon(nil)

	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	s.seedTask(e, "phantom-active-waiter", nil, false)
	s.svc = board.NewService(s.pool, s.cfg, board.WithWorkerSpawner(s.spawner.Spawn))
	c := s.goneSessionEventWaiter(ws)

	res, err := recon.Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 1, res.PhantomReaps, "the gone session's claim is released in the first sweep")
	s.requireReleasedWithoutStrike(c.TaskID)
	require.Equal(s.T(), "", s.waitOn(c.TaskID), "the release clears the wait")

	// Re-queued: the next sweep's RC1 reclaims the tokenless row.
	_, err = recon.Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), board.StageBacklog, s.rawTask(c.TaskID).Stage, "the story re-queues")
}

func (s *BoardSuite) TestPhantomReap_GoneSessionExpiredWait_Strikes() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	s.seedTask(e, "phantom-expired-waiter", nil, false)
	s.svc = board.NewService(s.pool, s.cfg, board.WithWorkerSpawner(s.spawner.Spawn))
	c := s.goneSessionEventWaiter(ws)
	s.ageEventWait(c.TaskID, board.EventWaitMaxDefault+time.Minute)

	res, err := s.phantomRecon(nil).Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 1, res.PhantomReaps)
	s.requireStruck(c.TaskID, board.ReclaimReasonPhantomOwner)
}

func (s *BoardSuite) TestPhantomReap_GoneSessionNoWait_Strikes() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	s.seedTask(e, "phantom-no-wait", nil, false)
	s.svc = board.NewService(s.pool, s.cfg, board.WithWorkerSpawner(s.spawner.Spawn))
	c := s.claimRegistered(ws)
	s.ageMintRefreshLeaseLong(c.TaskID)
	s.deleteIndexedSession(ws, "sess-"+c.Task.ShortID)

	res, err := s.phantomRecon(nil).Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 1, res.PhantomReaps)
	s.requireStruck(c.TaskID, board.ReclaimReasonPhantomOwner)
}

// An undeclared wait (wait_on='event' with no wait_declared row) is
// unmeasurable, hence never active: the strike stands.
func (s *BoardSuite) TestPhantomReap_GoneSessionUndeclaredWait_Strikes() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	s.seedTask(e, "phantom-undeclared-waiter", nil, false)
	s.svc = board.NewService(s.pool, s.cfg, board.WithWorkerSpawner(s.spawner.Spawn))
	c := s.goneSessionEventWaiter(ws)
	_, err := s.pool.Exec(ctx, `DELETE FROM board_events WHERE item_id=$1 AND action='wait_declared'`, c.TaskID)
	s.Require().NoError(err)

	res, err := s.phantomRecon(nil).Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 1, res.PhantomReaps)
	s.requireStruck(c.TaskID, board.ReclaimReasonPhantomOwner)
}

// The production posture, both live-lease reapers armed: the gone
// session's waiting claim is released exactly once, without a strike.
func (s *BoardSuite) TestReapers_GoneSessionActiveWait_ReleasedOnceWithoutStrike() {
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
	c := s.goneSessionEventWaiter(ws)
	time.Sleep(600 * time.Millisecond)

	res, err := s.resumeRecon(frozenSrc, liveSrc, 500*time.Millisecond).Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 1, res.PhantomReaps+res.ResumeReaps, "exactly one arm releases it")
	s.requireReleasedWithoutStrike(c.TaskID)
}

// The chain check's own leg (the phantom arm kept out by a grace wider
// than the row's mint age, as in
// TestResumeReconcile_TombstonedEventWaiterReapedByChainCheck).
func (s *BoardSuite) TestResumeReconcile_GoneSessionActiveWait_ReleasedWithoutStrike() {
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
	c := s.goneSessionEventWaiter(ws)
	time.Sleep(600 * time.Millisecond)

	res, err := s.resumeRecon(frozenSrc, liveSrc, 500*time.Millisecond).Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 0, res.PhantomReaps, "the widened phantom grace keeps the phantom arm out")
	require.Equal(s.T(), 1, res.ResumeReaps, "the chain check releases the gone session's claim")
	s.requireReleasedWithoutStrike(c.TaskID)
}

// THE INCIDENT'S SHAPE: a reviewer on its in_review claim declared
// ci_green and idled; its session was deleted mid-wait. Both reapers
// armed: released without a strike (the persona re-arm then mints the
// next reviewer).
func (s *BoardSuite) TestReviewerEventWait_GoneSession_ReleasedWithoutStrike() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 1)
	e := s.seedEpic(p, board.EpicActive)
	a := s.seedTask(e, "reviewer-waits-session-deleted", nil, false)
	s.setStagePersonas(s.svc, p, map[string]board.PersonaConfig{"in_review": reviewerCfg()})

	_, sess := s.reviewerOnCI(ws, a, true)
	s.ageMintRefreshLeaseLong(a.ID)
	s.deleteIndexedSession(ws, sess)
	live := &fakeSessionLiveSource{}
	live.setLive(ws)
	time.Sleep(600 * time.Millisecond)

	res, err := s.reviewerWaitRecon(live, 500*time.Millisecond, 0).Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 1, res.PhantomReaps+res.ResumeReaps, "exactly one arm releases the reviewer")
	s.EqualValues(0, s.rawTask(a.ID).FailureCount, "no strike: the reviewer lost its session while waiting on CI")
	for _, ev := range s.boardEventsOf(a.ID) {
		if ev.Action == "reclaim" {
			s.Contains(ev.Payload, board.ReclaimReasonSessionLostWhileWaiting)
			s.Contains(ev.Payload, "session lost while waiting on CI on PR 2709")
		}
	}
	s.hasEventWith(a.ID, "reclaim", board.ReclaimReasonSessionLostWhileWaiting)
}

// THE RACE WINDOW (review finding eventwait-read-unlocked-in-progress): a
// board_wait that commits between the reaper's no-strike read and its
// guarded UPDATE must be seen. The declaration is held open in a
// concurrent transaction that owns the task row (its wait_on write and its
// wait_declared row, as declareWaitTx does), the sweep starts, and the
// declaration commits while the sweep is in flight. The reaper's wait read
// takes the row lock first, so it waits for the commit and then sees the
// wait: released without a strike. With an unlocked read the reaper saw
// "no wait", blocked only at the UPDATE, and charged the strike.
func (s *BoardSuite) TestPhantomReap_WaitCommittedInReadToWriteWindow_NoStrike() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	s.seedTask(e, "phantom-race-waiter", nil, false)
	s.svc = board.NewService(s.pool, s.cfg, board.WithWorkerSpawner(s.spawner.Spawn))
	c := s.claimRegistered(ws)
	s.ageMintRefreshLeaseLong(c.TaskID)
	s.deleteIndexedSession(ws, "sess-"+c.Task.ShortID)

	decl, err := s.pool.Begin(ctx)
	s.Require().NoError(err)
	defer func() { _ = decl.Rollback(ctx) }()
	_, err = decl.Exec(ctx, `UPDATE tasks SET wait_on='event', wait_reason='CI on PR 2579 (race)' WHERE id=$1`, c.TaskID)
	s.Require().NoError(err)
	_, err = decl.Exec(ctx, `
		INSERT INTO board_events (id, project_id, item_kind, item_id, action, actor, payload)
		VALUES (gen_random_uuid()::text, $1, 'task', $2, 'wait_declared', '{"kind":"user"}'::jsonb,
		        '{"condition":{"text":"ci_green(2579)"}}'::jsonb)`, c.ProjectID, c.TaskID)
	s.Require().NoError(err)

	type out struct {
		res board.SweepResult
		err error
	}
	done := make(chan out, 1)
	go func() {
		res, err := s.phantomRecon(nil).Sweep(ctx)
		done <- out{res, err}
	}()
	select {
	case o := <-done:
		s.FailNow("the sweep finished while the declaration held the row", "%+v", o)
	case <-time.After(1500 * time.Millisecond):
	}
	s.Require().NoError(decl.Commit(ctx))

	var o out
	select {
	case o = <-done:
	case <-time.After(30 * time.Second):
		s.FailNow("the sweep never finished after the declaration committed")
	}
	s.Require().NoError(o.err)
	require.Equal(s.T(), 1, o.res.PhantomReaps, "the gone session's claim is still released")
	row := s.rawTask(c.TaskID)
	s.Require().Nil(row.ClaimToken)
	s.EqualValues(0, row.FailureCount, "the wait committed in the read-to-write window is honored: no strike")
	s.hasEventWith(c.TaskID, "reclaim", board.ReclaimReasonSessionLostWhileWaiting)
	s.hasEventWith(c.TaskID, "reclaim", "session lost while waiting on CI on PR 2579 (race)")
}
