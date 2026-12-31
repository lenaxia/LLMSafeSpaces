// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// user_wait_rewake_exits_integration_test.go — the user-wait re-wake
// stops with the wait (tsk-thematic-trinket-scores, prompted by the
// 2026-12-30 tsk-outland-abbey-reprints read). The arm
// (userWaitRewakes) reads only the live tasks row, so every exit from a
// worker-declared user wait must stop further re-wakes. These pins hold
// that over real verbs and real Postgres: the worker declares the wait,
// one re-wake fires past the window, then for each exit — the worker's
// own retraction, the manager re-claim, the manager re-queue, a new
// claim, a verdict bounce then done, failed, and the delete of the
// story / its epic / its project — no further re-wake is minted in later window buckets.

import (
	"context"
	"strings"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

const uwrReason = "owner decision: which reprint run ships"

// uwrDeclare declares the worker's user wait through the real verb.
func (s *BoardSuite) uwrDeclare(c *board.Claim, token string) {
	_, err := s.svc.DeclareWait(context.Background(), s.agent(c.Assignee, token), c.TaskID, "",
		board.WaitOnUser, uwrReason, "", "")
	s.Require().NoError(err)
	s.Require().True(s.rawTask(c.TaskID).PendingInput, "the declared wait set the flag")
}

// uwrAge backdates the row's updated_at (the wait's age — the sweep's
// threshold reads it). The BEFORE UPDATE trigger steps aside for the
// backdate only.
func (s *BoardSuite) uwrAge(taskID string, age time.Duration) {
	ctx := context.Background()
	_, err := s.pool.Exec(ctx, `ALTER TABLE tasks DISABLE TRIGGER trg_tasks_updated_at`)
	s.Require().NoError(err)
	defer func() {
		_, err := s.pool.Exec(ctx, `ALTER TABLE tasks ENABLE TRIGGER trg_tasks_updated_at`)
		s.Require().NoError(err)
	}()
	_, err = s.pool.Exec(ctx, `UPDATE tasks SET updated_at = now() - ($2 * interval '1 second') WHERE id=$1`,
		taskID, int64(age/time.Second))
	s.Require().NoError(err)
}

// uwrSweep runs the re-wake leg at the given wall clock (the window
// bucket) and returns the published count.
func (s *BoardSuite) uwrSweep(at time.Time) int {
	restore := board.SetUserWaitRewakeNowForTest(func() time.Time { return at })
	defer restore()
	n, err := board.UserWaitRewakesForTest(context.Background(), s.svc)
	s.Require().NoError(err)
	return n
}

// uwrEvents lists the task's minted re-wake event ids (oldest first).
func (s *BoardSuite) uwrEvents(taskID string) []string {
	rows, err := s.pool.Query(context.Background(),
		`SELECT id FROM board_events WHERE item_id=$1 AND action=$2 ORDER BY created_at, id`,
		taskID, board.ActionUserWaitRewake)
	s.Require().NoError(err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		s.Require().NoError(rows.Scan(&id))
		out = append(out, id)
	}
	s.Require().NoError(rows.Err())
	return out
}

// uwrClaimOf returns the claim token a minted re-wake id carries
// ("reconciler:user_wait_rewake:<task>:<claim>:<bucket>").
func (s *BoardSuite) uwrClaimOf(eventID, taskID string) string {
	rest, ok := strings.CutPrefix(eventID, "reconciler:"+board.ActionUserWaitRewake+":"+taskID+":")
	s.Require().True(ok, "a re-wake id names its task: %s", eventID)
	parts := strings.Split(rest, ":")
	s.Require().Len(parts, 2, "the id is <claim>:<bucket>: %s", eventID)
	return parts[0]
}

// uwrStanding drives the common prefix: a claimed story whose worker
// declared a user wait that has stood past the window, and the ONE
// re-wake the sweep mints for it. Returns the claim, the minted event
// id, and the sweep's base clock.
func (s *BoardSuite) uwrStanding(title string) (ws string, p *board.Project, e *board.Epic, c *board.Claim, evt string, base time.Time) {
	ws = s.seedWorkspace()
	p = s.seedProject(ws, 4)
	e = s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, title, nil, true)
	c = s.claimOrFail(ws)
	s.Require().Equal(t.ID, c.TaskID)

	s.uwrDeclare(c, c.ClaimToken)
	base = time.Date(2026, 12, 30, 14, 30, 0, 0, time.UTC)
	s.Require().Equal(0, s.uwrSweep(base), "a fresh ask under the window re-wakes nothing")

	s.uwrAge(c.TaskID, 45*time.Minute)
	s.Require().Equal(1, s.uwrSweep(base), "the standing wait past the window re-wakes once")
	s.Require().Equal(0, s.uwrSweep(base), "the same window dedups")
	evts := s.uwrEvents(c.TaskID)
	s.Require().Len(evts, 1)
	evt = evts[0]
	s.Require().Equal(c.ClaimToken, s.uwrClaimOf(evt, c.TaskID), "the re-wake is keyed by the claim it was minted under")
	s.Require().Equal(1, s.uwrSweep(base.Add(31*time.Minute)), "while the wait stands, the next window re-wakes again")
	s.Require().Len(s.uwrEvents(c.TaskID), 2)
	return ws, p, e, c, evt, base
}

// uwrNoMoreRewakes ages whatever the row now is far past the window and
// sweeps several later windows: nothing new may mint.
func (s *BoardSuite) uwrNoMoreRewakes(taskID string, base time.Time, want int) {
	if s.rowExists(taskID) {
		s.uwrAge(taskID, 3*time.Hour)
	}
	for i := 1; i <= 3; i++ {
		s.Require().Equal(0, s.uwrSweep(base.Add(time.Duration(i+1)*31*time.Minute)),
			"window +%d after the wait ended: no re-wake", i)
	}
	s.Require().Len(s.uwrEvents(taskID), want, "no re-wake minted after the wait ended")
}

func (s *BoardSuite) rowExists(taskID string) bool {
	var n int
	s.Require().NoError(s.pool.QueryRow(context.Background(), `SELECT count(*) FROM tasks WHERE id=$1`, taskID).Scan(&n))
	return n == 1
}

// THE INCIDENT: the worker retracts its own wait (the worker-surface
// same-stage move with its live claim token). The claim, the stage, and
// the lease are untouched — the row looks like any active lease — and
// the re-wake must still end.
func (s *BoardSuite) TestPin_UWR_WorkerRetractionStopsTheRewake() {
	_, _, _, c, _, base := s.uwrStanding("uwr-retract")

	_, err := s.svc.MoveStage(context.Background(), s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInProgress, "", "")
	s.Require().NoError(err, "the setter's retraction")
	row := s.rawTask(c.TaskID)
	s.Require().False(row.PendingInput)
	s.Require().Equal(board.StageInProgress, row.Stage, "the stage never moved")
	s.Require().NotNil(row.ClaimToken)
	s.Require().Equal(c.ClaimToken, *row.ClaimToken, "the SAME claim — only the wait ended")

	s.uwrNoMoreRewakes(c.TaskID, base, 2)
}

func (s *BoardSuite) TestPin_UWR_ManagerReclaimStopsTheRewake() {
	ws, _, _, c, _, base := s.uwrStanding("uwr-reclaim")
	_, err := s.svc.MoveStage(context.Background(), s.agentManager(ws, "orchestrator-uwr"), "", c.ShortID, board.StageInProgress, "", "")
	s.Require().NoError(err, "the manager's resume re-claim")
	row := s.rawTask(c.TaskID)
	s.Require().False(row.PendingInput)
	s.Require().NotNil(row.ClaimToken)
	s.Require().NotEqual(c.ClaimToken, *row.ClaimToken, "a fresh claim")
	s.uwrNoMoreRewakes(c.TaskID, base, 2)
}

func (s *BoardSuite) TestPin_UWR_ManagerRequeueStopsTheRewake() {
	ws, _, _, c, _, base := s.uwrStanding("uwr-requeue")
	_, err := s.svc.MoveStage(context.Background(), s.agentManager(ws, "orchestrator-uwr"), "", c.ShortID, board.StageBacklog, "", "")
	s.Require().NoError(err, "the manager's re-queue")
	s.Require().Equal(board.StageBacklog, s.rawTask(c.TaskID).Stage)
	s.uwrNoMoreRewakes(c.TaskID, base, 2)
}

// A NEW CLAIM that re-declares its own user wait: the row is back in
// the exact standing shape (in_progress, pending, worker, user) — only
// the claim differs. The prior claim never re-wakes again; the new
// wait re-wakes under its own claim.
func (s *BoardSuite) TestPin_UWR_NewClaimDoesNotRevivePriorRewake() {
	ws, _, _, c, _, base := s.uwrStanding("uwr-new-claim")
	_, err := s.svc.MoveStage(context.Background(), s.agentManager(ws, "orchestrator-uwr"), "", c.ShortID, board.StageBacklog, "", "")
	s.Require().NoError(err)
	c2 := s.claimOrFail(ws)
	s.Require().Equal(c.TaskID, c2.TaskID)
	s.Require().NotEqual(c.ClaimToken, c2.ClaimToken)
	s.uwrAge(c.TaskID, 3*time.Hour)
	s.Require().Equal(0, s.uwrSweep(base.Add(62*time.Minute)), "the new claim without a wait re-wakes nothing")

	s.uwrDeclare(c2, c2.ClaimToken)
	s.uwrAge(c.TaskID, 45*time.Minute)
	s.Require().Equal(1, s.uwrSweep(base.Add(93*time.Minute)), "the new claim's own wait re-wakes")
	evts := s.uwrEvents(c.TaskID)
	s.Require().Len(evts, 3)
	s.Require().Equal(c.ClaimToken, s.uwrClaimOf(evts[0], c.TaskID))
	s.Require().Equal(c.ClaimToken, s.uwrClaimOf(evts[1], c.TaskID))
	s.Require().Equal(c2.ClaimToken, s.uwrClaimOf(evts[2], c.TaskID), "only under the NEW claim — the prior claim never re-wakes again")
}

// A FAIL VERDICT re-queues the story to backlog (#2730); the next pick
// lands it back in in_progress under a fresh claim (the stage matches
// the arm again) — no re-wake either way. Then done: nothing minted.
func (s *BoardSuite) TestPin_UWR_VerdictAndDoneStopTheRewake() {
	ctx := context.Background()
	ws, p, _, c, _, base := s.uwrStanding("uwr-verdict")
	s.setStagePersonas(s.svc, p, map[string]board.PersonaConfig{"in_review": reviewerCfg()})

	_, err := s.svc.MoveStage(ctx, s.agentManager(ws, "orchestrator-uwr"), "", c.ShortID, board.StageInProgress, "", "")
	s.Require().NoError(err)
	tok2 := s.rawTask(c.TaskID).ClaimToken
	s.Require().NotNil(tok2)
	_, err = s.svc.MoveStage(ctx, s.agent(c.Assignee, *tok2), "", c.ShortID, board.StageInReview, "https://evidence.example/uwr", "")
	s.Require().NoError(err)
	revTok, _ := s.claimPersona(c.TaskID)
	s.Require().NotNil(revTok)

	_, v, err := s.svc.RecordVerdict(ctx, s.agent("reviewer-x", *revTok), "", c.ShortID, failVerdict(), "")
	s.Require().NoError(err)
	s.Require().True(v.Applied)
	row := s.rawTask(c.TaskID)
	s.Require().Equal(board.StageBacklog, row.Stage, "the fail verdict re-queues to backlog")
	s.uwrNoMoreRewakes(c.TaskID, base, 2)

	c3 := s.claimOrFail(ws)
	s.Require().Equal(c.TaskID, c3.TaskID, "the next pick resumes the re-queued story")
	s.Require().Equal(board.StageInProgress, s.rawTask(c.TaskID).Stage)
	s.uwrNoMoreRewakes(c.TaskID, base, 2)

	_, err = s.svc.MoveStage(ctx, s.agent(c3.Assignee, c3.ClaimToken), "", c.ShortID, board.StageInReview, "https://evidence.example/uwr2", "")
	s.Require().NoError(err)
	revTok, _ = s.claimPersona(c.TaskID)
	s.Require().NotNil(revTok)
	_, v, err = s.svc.RecordVerdict(ctx, s.agent("reviewer-x", *revTok), "", c.ShortID,
		board.VerdictInput{Verdict: board.VerdictApprove, Reviewer: "reviewer-x", EvidenceURL: "https://evidence.example/uwr-review"}, "")
	s.Require().NoError(err)
	s.Require().True(v.Applied, "the approve verdict applied: %s", v.Transition)
	s.Require().Equal(board.StageDone, s.rawTask(c.TaskID).Stage)
	s.uwrNoMoreRewakes(c.TaskID, base, 2)
}

func (s *BoardSuite) TestPin_UWR_FailedStopsTheRewake() {
	ctx := context.Background()
	ws, _, _, c, _, base := s.uwrStanding("uwr-failed")
	_, err := s.svc.MoveStage(ctx, s.agentManager(ws, "orchestrator-uwr"), "", c.ShortID, board.StageInProgress, "", "")
	s.Require().NoError(err)
	tok2 := s.rawTask(c.TaskID).ClaimToken
	s.Require().NotNil(tok2)
	_, err = s.svc.MoveStage(ctx, s.agent(c.Assignee, *tok2), "", c.ShortID, board.StageFailed, "", "")
	s.Require().NoError(err, "the worker declares failure")
	s.Require().Equal(board.StageFailed, s.rawTask(c.TaskID).Stage)
	s.uwrNoMoreRewakes(c.TaskID, base, 2)
}

// The story deleted while its wait stands (no retraction first): the
// row is gone, nothing mints.
func (s *BoardSuite) TestPin_UWR_DeleteStoryStopsTheRewake() {
	_, _, _, c, _, base := s.uwrStanding("uwr-delete-story")
	_, err := s.svc.DeleteTask(context.Background(), s.owner(), "", c.ShortID, false, "")
	s.Require().NoError(err)
	s.Require().False(s.rowExists(c.TaskID))
	s.uwrNoMoreRewakes(c.TaskID, base, 2)
}

func (s *BoardSuite) TestPin_UWR_DeleteEpicStopsTheRewake() {
	_, _, e, c, _, base := s.uwrStanding("uwr-delete-epic")
	_, err := s.svc.DeleteEpic(context.Background(), s.owner(), e.ID, "", true, "")
	s.Require().NoError(err)
	s.Require().False(s.rowExists(c.TaskID))
	s.uwrNoMoreRewakes(c.TaskID, base, 2)
}

// The project's removal (no service verb deletes a project row; the
// row-level cascade is the path).
func (s *BoardSuite) TestPin_UWR_ProjectDeleteStopsTheRewake() {
	_, p, _, c, _, base := s.uwrStanding("uwr-delete-project")
	_, err := s.pool.Exec(context.Background(), `DELETE FROM projects WHERE id=$1`, p.ID)
	s.Require().NoError(err)
	s.Require().False(s.rowExists(c.TaskID))
	s.uwrNoMoreRewakes(c.TaskID, base, 2)
}
