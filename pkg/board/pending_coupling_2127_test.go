// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// Pending-input coupling pins for #2127: the reconciler's pendingCoupling
// is the AUTOMATIC user-wait — a board-spawned worker whose tool call
// raised an unanswered question/permission ask gets the row staged
// pending_input (wait_on='user') on the sweep cadence, WITH the ask
// named in the wait_reason, surfaced in board_health's Waiting section
// instead of wedging the ladder on a live-but-blocked worker. The
// coupling is workspace-scoped: the source is consulted with the ROW's
// workspace (the project's target — the pod that holds the session),
// never a bare session ref.
//
// Red discipline: neutering the wait_reason composition or the
// workspace pass-through reddens these pins (the seam-level red; the
// stage/resume lifecycle itself is pinned by TestKill_PendingInput*).
package board_test

import (
	"context"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// waitDress reads the row's typed-wait dress directly.
func (s *BoardSuite) waitDress(taskID string) (waitOn, waitReason string) {
	var on, reason *string
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT wait_on, wait_reason FROM tasks WHERE id=$1`, taskID).Scan(&on, &reason))
	if on != nil {
		waitOn = *on
	}
	if reason != nil {
		waitReason = *reason
	}
	return
}

// TestPin_2127_AutoStageNamesTheAsk: a permission ask on the assignee
// stages the row with wait_on='user' and a wait_reason that NAMES the
// permission class (the operator reading board_health knows what the
// worker is blocked on), and the row is visible in the Waiting
// section — the "invisible to the board" half of #2127.
func (s *BoardSuite) TestPin_2127_AutoStageNamesTheAsk() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "2127-permission-stall", nil, false)

	c := s.claimOrFail(ws)
	assignee := s.reloadTask(task.ID).AssigneeSession
	s.Require().NotEmpty(assignee)

	s.pending.setState(assignee, board.PendingInputState{HasPendingInput: true, PendingPermissions: 1})
	res := s.sweep()
	s.Equal(1, res.PendingStaged)

	s.parkedPin(task.ID, board.StageInProgress, board.PendingOriginWorker)
	waitOn, waitReason := s.waitDress(task.ID)
	s.Equal("user", waitOn)
	s.Contains(waitReason, "permission", "the wait_reason names the ask class")
	s.Equal(c.ClaimToken, *s.rawTask(task.ID).ClaimToken, "the auto-stage keeps the claim (no mint)")

	h, err := s.svc.BoardHealth(context.Background(), testUser)
	s.Require().NoError(err)
	found := false
	for _, w := range h.Waiting {
		if w.TaskID == task.ID {
			found = true
			s.Equal("user", w.WaitOn)
			s.Contains(w.WaitReason, "permission")
		}
	}
	s.True(found, "the staged row surfaces in board_health waiting[]")
}

// TestPin_2127_AutoStageQuestionNamesTheAsk: the question class composes
// its own reason (both classes ride the same coupling; only the deny
// bound is permission-scoped, agentd-side).
func (s *BoardSuite) TestPin_2127_AutoStageQuestionNamesTheAsk() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "2127-question-stall", nil, false)

	s.claimOrFail(ws)
	assignee := s.reloadTask(task.ID).AssigneeSession

	s.pending.setState(assignee, board.PendingInputState{HasPendingInput: true, PendingQuestions: 1})
	res := s.sweep()
	s.Equal(1, res.PendingStaged)
	s.parkedPin(task.ID, board.StageInProgress, board.PendingOriginWorker)
	_, waitReason := s.waitDress(task.ID)
	s.Contains(waitReason, "question")
}

// TestPin_2127_CouplingIsWorkspaceScoped: the source is consulted with
// the ROW's workspace — the project's target_workspace_id, resolved by
// the coupling's own join, never guessed by the source. This is the
// seam contract the production PendingInputSource (the pod consult)
// keys its endpoint resolution on.
func (s *BoardSuite) TestPin_2127_CouplingIsWorkspaceScoped() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "2127-scope", nil, false)

	s.claimOrFail(ws)
	assignee := s.reloadTask(task.ID).AssigneeSession

	s.pending.setState(assignee, board.PendingInputState{HasPendingInput: true, PendingPermissions: 1})
	s.sweep()

	s.Equal(ws, s.pending.workspaceOf(assignee), "the coupling passed the row's target workspace")
}

// TestPin_2127_NoAskNoStageNoReason: a source that reports no pending
// input stages nothing and writes no wait dress — the flag and its
// reason move together or not at all.
func (s *BoardSuite) TestPin_2127_NoAskNoStageNoReason() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "2127-quiet", nil, false)

	s.claimOrFail(ws)
	assignee := s.reloadTask(task.ID).AssigneeSession
	s.pending.setState(assignee, board.PendingInputState{})

	res := s.sweep()
	s.Equal(0, res.PendingStaged)
	s.False(s.rawTask(task.ID).PendingInput)
	waitOn, waitReason := s.waitDress(task.ID)
	s.Empty(waitOn)
	s.Empty(waitReason)
}
