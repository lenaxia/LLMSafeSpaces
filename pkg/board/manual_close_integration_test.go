// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// The manual close (manual_close.go; owner report, thread 149): a story
// whose work landed outside the board moves backlog (or paused
// in-flight) → done with a reason, audited; workers cannot; dependents
// unblock; nothing the row does not hold is released.

func (s *BoardSuite) moveEventPayload(taskID string) map[string]any {
	var raw []byte
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT payload FROM board_events WHERE action='move_stage' AND item_id=$1 ORDER BY created_at DESC LIMIT 1`, taskID).Scan(&raw))
	out := map[string]any{}
	s.Require().NoError(json.Unmarshal(raw, &out))
	return out
}

func (s *BoardSuite) transitionEvidence(taskID, toStage string) *string {
	var ev *string
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT evidence_url FROM board_transitions WHERE task_id=$1 AND to_stage=$2`, taskID, toStage).Scan(&ev))
	return ev
}

func (s *BoardSuite) requireGuard(err error, code string) {
	s.Require().Error(err)
	var ge *board.GuardError
	s.Require().ErrorAs(err, &ge)
	s.Equal(code, ge.Code, ge.Detail)
}

func (s *BoardSuite) TestManualClose_BacklogToDone_OwnerAuditedDependentsUnblock() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	a := s.seedTask(e, "merged-elsewhere", nil, false) // criteria NOT met: the reason replaces the Done guard
	b := s.seedTask(e, "dependent", nil, true)
	s.Require().NoError(s.svc.AddDependency(ctx, s.owner(), b.ID, "", a.ID, ""))
	s.Require().True(s.rawTask(b.ID).IsBlocked, "fixture: the dependent starts blocked")

	out, err := s.svc.MoveStageWith(ctx, s.owner(), a.ID, "", board.StageDone,
		board.MoveStageOptions{Reason: "landed in #2731 before the board existed", PRRef: "https://github.com/o/r/pull/2731"})
	s.Require().NoError(err)
	s.Equal(board.StageDone, out.Stage)

	row := s.rawTask(a.ID)
	s.Equal(board.StageDone, row.Stage)
	s.Nil(row.ClaimToken, "a backlog row held no claim, and none appears")
	s.Equal(0, row.Attempts, "no attempt is consumed")
	s.False(criteriaMet(out), "the criteria stay as they were — the close does not forge them")

	// The audit: the transition row carries the PR ref; the event row the reason.
	s.Equal(1, s.countTransitions(a.ID, board.StageDone))
	ev := s.transitionEvidence(a.ID, board.StageDone)
	s.Require().NotNil(ev)
	s.Equal("https://github.com/o/r/pull/2731", *ev)
	pl := s.moveEventPayload(a.ID)
	s.Equal(true, pl["manual_close"])
	s.Equal("landed in #2731 before the board existed", pl["close_reason"])
	s.Equal("https://github.com/o/r/pull/2731", pl["pr_ref"])
	s.Equal(false, pl["released_claim"])
	s.Equal(board.StageBacklog, pl["from_stage"])
	s.Equal(board.StageDone, pl["resulting_stage"])

	// Dependents see the story as done: unblocked and claimable.
	s.False(s.rawTask(b.ID).IsBlocked, "the →done cascade unblocks the dependent")
	c := s.claimOrFail(ws)
	s.Equal(b.ID, c.TaskID)
}

func criteriaMet(t *board.Task) bool {
	for _, c := range t.AcceptanceCriteria {
		if !c.Met {
			return false
		}
	}
	return len(t.AcceptanceCriteria) > 0
}

func (s *BoardSuite) TestManualClose_Authorisation_ManagerAllowedWorkerRefused() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "close-me", nil, false)
	opt := board.MoveStageOptions{Reason: "done outside the board"}

	// The worker surface: refused, with or without a token in hand.
	_, err := s.svc.MoveStageWith(ctx, s.agent("sess", ""), t.ID, "", board.StageDone, opt)
	s.requireGuard(err, board.GuardManagerSurface)
	_, err = s.svc.MoveStageWith(ctx, s.agent("sess", "some-token"), t.ID, "", board.StageDone, opt)
	s.Require().Error(err)
	s.Equal(board.StageBacklog, s.rawTask(t.ID).Stage)

	// A manager without a reason: refused (the reason is required).
	_, err = s.svc.MoveStageWith(ctx, s.agentManager(ws, "mgr-sess"), t.ID, "", board.StageDone, board.MoveStageOptions{Reason: "   "})
	s.requireGuard(err, board.GuardInput)
	s.Equal(board.StageBacklog, s.rawTask(t.ID).Stage)
	s.Equal(0, s.countTransitions(t.ID, board.StageDone), "a refused close writes nothing")

	// The manager-grade session: allowed.
	_, err = s.svc.MoveStageWith(ctx, s.agentManager(ws, "mgr-sess"), t.ID, "", board.StageDone, opt)
	s.Require().NoError(err)
	s.Equal(board.StageDone, s.rawTask(t.ID).Stage)
	ev := s.transitionEvidence(t.ID, board.StageDone)
	s.Nil(ev, "no PR ref and no evidence: the transition's evidence stays empty")
}

func (s *BoardSuite) TestManualClose_PausedBacklogStory() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "paused-backlog", nil, false)
	_, err := s.svc.PauseTask(ctx, s.owner(), t.ID, "", "")
	s.Require().NoError(err)

	_, err = s.svc.MoveStageWith(ctx, s.owner(), t.ID, "", board.StageDone, board.MoveStageOptions{Reason: "shipped", PRRef: "#12"})
	s.Require().NoError(err, "the pause gates claims and forward work — not the human close")
	s.Equal(board.StageDone, s.rawTask(t.ID).Stage)
}

// A PAUSED claimed story: the holder's own session is refused, a
// different manager closes it, the claim it held is released (its slot
// frees), and an unpaused claimed story keeps its old answers.
func (s *BoardSuite) TestManualClose_PausedInFlight_ReleasesItsClaim_NotForItsWorker() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 1)
	e := s.seedEpic(p, board.EpicActive)
	a := s.seedTask(e, "in-flight", nil, false)
	b := s.seedTask(e, "next", nil, false)
	c := s.claimOrFail(ws)
	s.Require().Equal(a.ID, c.TaskID)
	_, err := s.pool.Exec(ctx, `UPDATE tasks SET assignee_session='worker-sess-a' WHERE id=$1`, a.ID)
	s.Require().NoError(err)
	opt := board.MoveStageOptions{Reason: "the PR merged by hand", PRRef: "#99"}

	// Unpaused: the in-flight close does not exist (the claim-token guard answers).
	_, err = s.svc.MoveStageWith(ctx, s.owner(), a.ID, "", board.StageDone, opt)
	s.requireGuard(err, board.GuardClaimToken)

	_, err = s.svc.PauseTask(ctx, s.owner(), a.ID, "", "")
	s.Require().NoError(err)

	// Paused, no reason: the pause answers as before.
	_, err = s.svc.MoveStageWith(ctx, s.owner(), a.ID, "", board.StageDone, board.MoveStageOptions{})
	s.requireGuard(err, board.GuardPaused)
	// The worker with its own token (worker surface): the pause answers.
	_, err = s.svc.MoveStageWith(ctx, s.agent("worker-sess-a", c.ClaimToken), a.ID, "", board.StageDone, opt)
	s.requireGuard(err, board.GuardPaused)
	// The worker's own session on the manager surface: refused.
	_, err = s.svc.MoveStageWith(ctx, s.agentManager(ws, "worker-sess-a"), a.ID, "", board.StageDone, opt)
	s.requireGuard(err, board.GuardManagerSurface)
	s.Equal(board.StageInProgress, s.rawTask(a.ID).Stage)

	// Another manager: allowed; the claim the row held is released.
	_, err = s.svc.MoveStageWith(ctx, s.agentManager(ws, "mgr-sess"), a.ID, "", board.StageDone, opt)
	s.Require().NoError(err)
	row := s.rawTask(a.ID)
	s.Equal(board.StageDone, row.Stage)
	s.Nil(row.ClaimToken)
	s.Nil(row.LeaseExp)
	pl := s.moveEventPayload(a.ID)
	s.Equal(true, pl["manual_close"])
	s.Equal(true, pl["released_claim"])
	s.Equal("#99", pl["pr_ref"])

	// The slot it held is free: the 1-slot project claims the next story.
	c2 := s.claimOrFail(ws)
	s.Equal(b.ID, c2.TaskID)
}

func (s *BoardSuite) TestManualClose_RefusesFlaggedRows() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "flagged", nil, false)
	c := s.claimOrFail(ws)
	s.Require().Equal(t.ID, c.TaskID)
	_, err := s.svc.MoveStage(ctx, s.agent("sess", c.ClaimToken), t.ID, "", board.StagePendingInput, "", "")
	s.Require().NoError(err)

	_, err = s.svc.MoveStageWith(ctx, s.owner(), t.ID, "", board.StageDone, board.MoveStageOptions{Reason: "done"})
	s.requireGuard(err, board.GuardStage)
	_, err = s.svc.PauseTask(ctx, s.owner(), t.ID, "", "")
	s.Require().NoError(err)
	_, err = s.svc.MoveStageWith(ctx, s.owner(), t.ID, "", board.StageDone, board.MoveStageOptions{Reason: "done"})
	s.requireGuard(err, board.GuardPaused)
	s.Equal(board.StageInProgress, s.rawTask(t.ID).Stage, "a pending_input row keeps its own exits")
}

// A story whose prerequisites are still open may be closed (the human's
// call): the done row reads unblocked, and the prerequisite is untouched.
func (s *BoardSuite) TestManualClose_BlockedStoryClosesUnblocked() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	a := s.seedTask(e, "prereq", nil, false)
	b := s.seedTask(e, "dependent", nil, false)
	s.Require().NoError(s.svc.AddDependency(ctx, s.owner(), b.ID, "", a.ID, ""))
	s.Require().True(s.rawTask(b.ID).IsBlocked)

	_, err := s.svc.MoveStageWith(ctx, s.owner(), b.ID, "", board.StageDone, board.MoveStageOptions{Reason: "shipped with the prerequisite's PR"})
	s.Require().NoError(err)
	row := s.rawTask(b.ID)
	s.Equal(board.StageDone, row.Stage)
	s.False(row.IsBlocked, "a done row is never blocked")
	s.Equal(board.StageBacklog, s.rawTask(a.ID).Stage)
}

// The input bounds: the reason is capped at 2000 runes and the PR
// reference at 512 (both ride the audit trail verbatim). Each boundary
// passes; one rune over refuses with invalid_input and writes nothing.
func (s *BoardSuite) TestManualClose_InputBounds() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	// Multi-byte runes: the bound counts runes, not bytes.
	runes := func(n int) string { return strings.Repeat("é", n) }

	over := s.seedTask(e, "reason-over", nil, false)
	_, err := s.svc.MoveStageWith(ctx, s.owner(), over.ID, "", board.StageDone, board.MoveStageOptions{Reason: runes(2001)})
	s.requireGuard(err, board.GuardInput)
	s.Equal(board.StageBacklog, s.rawTask(over.ID).Stage)
	s.Equal(0, s.countTransitions(over.ID, board.StageDone))

	at := s.seedTask(e, "reason-at", nil, false)
	_, err = s.svc.MoveStageWith(ctx, s.owner(), at.ID, "", board.StageDone, board.MoveStageOptions{Reason: runes(2000)})
	s.Require().NoError(err, "exactly 2000 runes is inside the bound")
	s.Equal(board.StageDone, s.rawTask(at.ID).Stage)

	prOver := s.seedTask(e, "prref-over", nil, false)
	_, err = s.svc.MoveStageWith(ctx, s.owner(), prOver.ID, "", board.StageDone, board.MoveStageOptions{Reason: "landed", PRRef: runes(513)})
	s.requireGuard(err, board.GuardInput)
	s.Equal(board.StageBacklog, s.rawTask(prOver.ID).Stage)
	s.Equal(0, s.countTransitions(prOver.ID, board.StageDone))

	prAt := s.seedTask(e, "prref-at", nil, false)
	_, err = s.svc.MoveStageWith(ctx, s.owner(), prAt.ID, "", board.StageDone, board.MoveStageOptions{Reason: "landed", PRRef: runes(512)})
	s.Require().NoError(err, "exactly 512 runes is inside the bound")
	ev := s.transitionEvidence(prAt.ID, board.StageDone)
	s.Require().NotNil(ev)
	s.Equal(runes(512), *ev)
}
