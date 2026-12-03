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

// TestPin_2127_ReasonRefreshesOnClassChange (round-0 finding 4): the
// staged wait_reason FOLLOWS the ask class, not the first stage's
// snapshot — a permission ask answered while a question ask rises must
// not leave board_health naming the wrong class until full resolution.
// The refresh is a row write, never a second stage EVENT (the
// id-keyed pending_stage id is idempotent); the refresh leg is
// worker-origin-only by construction.
func (s *BoardSuite) TestPin_2127_ReasonRefreshesOnClassChange() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "2127-class-change", nil, false)

	s.claimOrFail(ws)
	assignee := s.reloadTask(task.ID).AssigneeSession

	// Stage on a permission ask.
	s.pending.setState(assignee, board.PendingInputState{HasPendingInput: true, PendingPermissions: 1})
	res := s.sweep()
	s.Equal(1, res.PendingStaged)
	s.parkedPin(task.ID, board.StageInProgress, board.PendingOriginWorker)
	_, reason := s.waitDress(task.ID)
	s.Contains(reason, "permission")

	// Class transition: the permission is answered, a question rises.
	s.pending.setState(assignee, board.PendingInputState{HasPendingInput: true, PendingQuestions: 1})
	res = s.sweep()
	s.Equal(1, res.PendingStaged, "the refresh writes the row (the stage arm's row predicate matched)")
	_, reason = s.waitDress(task.ID)
	s.Contains(reason, "question", "the reason follows the ask class")
	s.NotContains(reason, "permission")
	s.Equal(1, s.countEvents("pending_stage"),
		"the refresh mints NO second audit event (the id-keyed stage id is idempotent)")
}

// TestPin_2127_DeclaredReasonNotClobbered (the refresh leg's guard):
// a DECLARED user-wait's reason is worker-authored prose — richer than
// the coupling's composed line and authoritative. The coupling may
// refresh only its OWN staged reasons (the composer's prefix); a
// declared reason survives the sweep even while the session still
// holds the ask the declaration was about.
func (s *BoardSuite) TestPin_2127_DeclaredReasonNotClobbered() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "2127-declared", nil, false)

	c := s.claimOrFail(ws)
	assignee := s.reloadTask(task.ID).AssigneeSession

	// The worker declares a user-wait with its own reason.
	declared := "owner decision: runtime bump scope"
	_, err := s.svc.DeclareWait(context.Background(), s.agent(assignee, c.ClaimToken), task.ID, "",
		board.WaitOnUser, declared, "", "")
	s.Require().NoError(err)
	waitOn, reason := s.waitDress(task.ID)
	s.Equal("user", waitOn)
	s.Equal(declared, reason)

	// The sweep sees the SAME still-pending ask — the composed reason
	// differs, but the declared prose is NOT the coupling's to rewrite.
	s.pending.setState(assignee, board.PendingInputState{HasPendingInput: true, PendingPermissions: 1})
	res := s.sweep()
	s.Equal(0, res.PendingStaged, "a declared wait is not a stage-arm write")
	_, reason = s.waitDress(task.ID)
	s.Equal(declared, reason, "the declared reason survives the coupling sweep")
	s.True(s.rawTask(task.ID).PendingInput)
}
