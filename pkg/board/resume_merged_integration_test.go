// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// The resume-time merged-PR hold (resume_merged.go; owner report,
// thread 149 — story 28 got a fresh worker after its work had merged):
// a resumed story whose recorded PR is merged is NOT handed to the claim
// pool (it stays paused, 409 already_merged, audited); the explicit
// rerun lever dispatches it; a story with no PR record resumes as today.

import (
	"context"
	"errors"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// requireGuard asserts a GuardError with the given code.
func (s *BoardSuite) requireGuard(err error, code string) {
	s.Require().Error(err)
	var ge *board.GuardError
	require.True(s.T(), errors.As(err, &ge), "want a GuardError, got %v", err)
	s.Equal(code, ge.Code)
}

// pausedBacklogStory seeds one backlog story (tags as given) and pauses
// it — the parked row a resume hands back to the pool.
func (s *BoardSuite) pausedBacklogStory(tags []string) (string, *board.Task) {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "landed-elsewhere", tags, false)
	_, err := s.svc.PauseTask(context.Background(), s.owner(), t.ID, "", "")
	s.Require().NoError(err)
	return ws, t
}

func (s *BoardSuite) requireAlreadyMerged(err error) {
	s.requireGuard(err, board.GuardAlreadyMerged)
}

// A merged pr:N tag: the resume refuses, the story stays paused, the
// pool never serves it, and the hold is audited with its reason.
func (s *BoardSuite) TestResumeMerged_TagMergedHeldPaused() {
	s.drift.set(4101, board.PRState{Merged: true, URL: "https://git.example/pull/4101"})
	ws, t := s.pausedBacklogStory([]string{"pr:4101"})

	_, err := s.svc.ResumeTask(context.Background(), s.owner(), t.ID, "", "", board.ResumeOptions{})
	s.requireAlreadyMerged(err)
	s.Contains(err.Error(), "#4101")
	s.Contains(err.Error(), "rerun")

	s.True(s.reloadTask(t.ID).Paused, "the hold leaves the story paused")
	s.expectNoCandidate(ws)
	s.Equal(1, s.countEventsFor("resume_held_pr", t.ID), "the hold's reason is audited")
	s.Equal(0, s.countEventsFor("resume_task", t.ID), "no resume was recorded")
}

// The explicit rerun lever dispatches the same story.
func (s *BoardSuite) TestResumeMerged_RerunDispatches() {
	s.drift.set(4101, board.PRState{Merged: true})
	ws, t := s.pausedBacklogStory([]string{"pr:4101"})

	out, err := s.svc.ResumeTask(context.Background(), s.owner(), t.ID, "", "", board.ResumeOptions{Rerun: true})
	s.Require().NoError(err)
	s.False(out.Paused)
	c := s.claimOrFail(ws)
	s.Equal(t.ID, c.TaskID, "rerun hands the story to the pool")
	s.Equal(0, s.drift.askCount(), "rerun skips the host check")

	var rerun bool
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT COALESCE((payload->>'rerun')::boolean, false) FROM board_events WHERE action='resume_task' AND item_id=$1`,
		t.ID).Scan(&rerun))
	s.True(rerun, "the resume event records the explicit re-run")
}

// No PR record: today's behavior — resumed and claimable, the host is
// never asked.
func (s *BoardSuite) TestResumeMerged_NoRecordResumesAsToday() {
	ws, t := s.pausedBacklogStory(nil)

	out, err := s.svc.ResumeTask(context.Background(), s.owner(), t.ID, "", "", board.ResumeOptions{})
	s.Require().NoError(err)
	s.False(out.Paused)
	s.Equal(t.ID, s.claimOrFail(ws).TaskID)
	s.Equal(0, s.drift.askCount(), "no record, no host question")
	s.Equal(0, s.countEventsFor("resume_held_pr", t.ID))
}

// A recorded PR the host answers open does not hold the resume.
func (s *BoardSuite) TestResumeMerged_OpenPRResumes() {
	s.drift.set(4104, board.PRState{})
	ws, t := s.pausedBacklogStory([]string{"pr:4104"})
	_, err := s.svc.ResumeTask(context.Background(), s.owner(), t.ID, "", "", board.ResumeOptions{})
	s.Require().NoError(err, "an open PR never holds")
	s.Equal(t.ID, s.claimOrFail(ws).TaskID)
}

// Fail-closed: a recorded PR the host cannot answer (pr:4199 is unknown
// to the fixture host — GetPullRequest errors) holds the story paused
// with merge_state_unknown; rerun still dispatches it.
func (s *BoardSuite) TestResumeMerged_HostErrorHoldsFailClosed() {
	ws, t := s.pausedBacklogStory([]string{"pr:4199"})
	_, err := s.svc.ResumeTask(context.Background(), s.owner(), t.ID, "", "", board.ResumeOptions{})
	s.requireGuard(err, board.GuardMergeStateUnknown)
	s.Contains(err.Error(), "#4199")
	s.Contains(err.Error(), "could not answer")
	s.True(s.reloadTask(t.ID).Paused)
	s.expectNoCandidate(ws)
	s.Equal(1, s.countEventsFor("resume_held_pr", t.ID))

	_, err = s.svc.ResumeTask(context.Background(), s.owner(), t.ID, "", "", board.ResumeOptions{Rerun: true})
	s.Require().NoError(err)
	s.Equal(t.ID, s.claimOrFail(ws).TaskID, "rerun overrides the unknown hold")
}

// A merged answer outranks an unknown one: a story recording both an
// unanswerable and a merged PR holds as already_merged.
func (s *BoardSuite) TestResumeMerged_MergedOutranksUnknown() {
	s.drift.set(4106, board.PRState{Merged: true})
	_, t := s.pausedBacklogStory([]string{"pr:4199"})
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET salvage='{"pr":"4106"}'::jsonb WHERE id=$1`, t.ID)
	s.Require().NoError(err)
	_, err = s.svc.ResumeTask(context.Background(), s.owner(), t.ID, "", "", board.ResumeOptions{})
	s.requireAlreadyMerged(err)
	s.Contains(err.Error(), "#4106")
}

// The production wiring today: NO PR host installed. Story 28's exact
// path — a PR-waited story whose lease lapsed under the pause — is held
// fail-closed (merge_state_unknown), never handed to the pool; rerun
// dispatches it; a story with no PR record resumes as today.
func (s *BoardSuite) TestResumeMerged_NoHostRecordedPRHeldFailClosed() {
	noHost := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithWorkerAborter(s.aborter.Abort),
	)
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "story-28-shape", nil, false)
	c := s.claimOrFail(ws)
	s.Require().Equal(t.ID, c.TaskID)
	_, err := s.svc.DeclareWait(context.Background(), s.agent("sess", c.ClaimToken), t.ID, "",
		board.WaitOnEvent, "waiting for PR 4107 to merge", "pr_merged(4107)", "")
	s.Require().NoError(err)
	_, err = s.svc.PauseTask(context.Background(), s.owner(), t.ID, "", "")
	s.Require().NoError(err)
	_, err = s.pool.Exec(context.Background(),
		`UPDATE tasks SET lease_expires_at = now() - interval '1 second' WHERE id=$1`, t.ID)
	s.Require().NoError(err)

	_, err = noHost.ResumeTask(context.Background(), s.owner(), t.ID, "", "", board.ResumeOptions{})
	s.requireGuard(err, board.GuardMergeStateUnknown)
	s.Contains(err.Error(), "#4107")
	s.Contains(err.Error(), "no PR host")
	s.True(s.reloadTask(t.ID).Paused, "the fail-closed hold leaves the story paused")
	s.Equal(1, s.countEventsFor("resume_held_pr", t.ID))

	_, err = noHost.ResumeTask(context.Background(), s.owner(), t.ID, "", "", board.ResumeOptions{Rerun: true})
	s.Require().NoError(err, "rerun overrides the fail-closed hold")
	s.False(s.reloadTask(t.ID).Paused)

	// No PR record, no host: today's behavior.
	ws2 := s.seedWorkspace()
	e2 := s.seedEpic(s.seedProject(ws2, 2), board.EpicActive)
	t2 := s.seedTask(e2, "no-record", nil, false)
	_, err = s.svc.PauseTask(context.Background(), s.owner(), t2.ID, "", "")
	s.Require().NoError(err)
	_, err = noHost.ResumeTask(context.Background(), s.owner(), t2.ID, "", "", board.ResumeOptions{})
	s.Require().NoError(err, "no record resumes as today, host or not")
	s.Equal(t2.ID, s.claimOrFail(ws2).TaskID)
}

// The salvage pointer's PR (a .../pull/N URL) is a PR record.
func (s *BoardSuite) TestResumeMerged_SalvagePRHeld() {
	s.drift.set(4103, board.PRState{Merged: true})
	ws, t := s.pausedBacklogStory(nil)
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET salvage='{"branch":"fix/x","pr":"https://github.com/o/r/pull/4103"}'::jsonb WHERE id=$1`, t.ID)
	s.Require().NoError(err)

	_, err = s.svc.ResumeTask(context.Background(), s.owner(), t.ID, "", "", board.ResumeOptions{})
	s.requireAlreadyMerged(err)
	s.Contains(err.Error(), "salvage")
	s.expectNoCandidate(ws)
}

// The story's event-wait reference (pr_merged(N)) is a PR record; an
// in_progress row whose lease lapsed under the pause re-enters the pool
// on resume, so it is held too.
func (s *BoardSuite) TestResumeMerged_WaitReferenceLapsedClaimHeld() {
	s.drift.set(4102, board.PRState{Merged: true})
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "waits-on-merge", nil, false)
	c := s.claimOrFail(ws)
	s.Require().Equal(t.ID, c.TaskID)
	_, err := s.svc.DeclareWait(context.Background(), s.agent("sess", c.ClaimToken), t.ID, "",
		board.WaitOnEvent, "waiting for PR 4102 to merge", "pr_merged(4102)", "")
	s.Require().NoError(err)
	_, err = s.svc.PauseTask(context.Background(), s.owner(), t.ID, "", "")
	s.Require().NoError(err)
	_, err = s.pool.Exec(context.Background(),
		`UPDATE tasks SET lease_expires_at = now() - interval '1 second' WHERE id=$1`, t.ID)
	s.Require().NoError(err)

	_, err = s.svc.ResumeTask(context.Background(), s.owner(), t.ID, "", "", board.ResumeOptions{})
	s.requireAlreadyMerged(err)
	s.Contains(err.Error(), "wait")
	s.True(s.reloadTask(t.ID).Paused)
}

// A LIVE held claim is not a dispatch: its own session continues, so a
// merged PR never holds that resume.
func (s *BoardSuite) TestResumeMerged_LiveClaimContinues() {
	s.drift.set(4105, board.PRState{Merged: true})
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "live-worker", []string{"pr:4105"}, false)
	c := s.claimOrFail(ws)
	s.Require().Equal(t.ID, c.TaskID)
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET lease_expires_at = now() + interval '1 hour' WHERE id=$1`, t.ID)
	s.Require().NoError(err)
	_, err = s.svc.PauseTask(context.Background(), s.owner(), t.ID, "", "")
	s.Require().NoError(err)

	_, err = s.svc.ResumeTask(context.Background(), s.owner(), t.ID, "", "", board.ResumeOptions{})
	s.Require().NoError(err)
	s.False(s.reloadTask(t.ID).Paused)
	s.Equal(0, s.drift.askCount(), "a live claim is never checked")
}

// The hold's board-read arm: a failed wait-record read refuses the
// resume before any mutation — the story stays paused, no resume_task
// event, the pool never serves it (fail-closed, never warn-and-proceed).
func (s *BoardSuite) TestResumeMerged_WaitRecordReadErrorHoldsFailClosed() {
	s.drift.set(4108, board.PRState{})
	ws, t := s.pausedBacklogStory([]string{"pr:4108"})
	s.fps.armAt("resume.wait_record", errors.New("injected board_events read failure"))
	defer s.fps.disarm("resume.wait_record")

	_, err := s.svc.ResumeTask(context.Background(), s.owner(), t.ID, "", "", board.ResumeOptions{})
	s.Require().Error(err)
	s.Contains(err.Error(), "injected board_events read failure")
	s.Equal(1, s.fps.hitsFor("resume.wait_record"))
	s.True(s.reloadTask(t.ID).Paused, "a failed record read leaves the story paused")
	s.Equal(0, s.countEventsFor("resume_task", t.ID), "no resume was recorded")
	s.expectNoCandidate(ws)

	s.fps.disarm("resume.wait_record")
	_, err = s.svc.ResumeTask(context.Background(), s.owner(), t.ID, "", "", board.ResumeOptions{})
	s.Require().NoError(err, "once the read recovers, an open PR resumes")
	s.Equal(t.ID, s.claimOrFail(ws).TaskID)
}
