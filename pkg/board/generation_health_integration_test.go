// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// generation_health_integration_test.go — the empty-turn circuit
// breaker's platform arm (2026-12-13 incident), BoardSuite pins (CI;
// PG suites skip locally). The breaker's DECISION semantics — trip at
// N, reset on parts, re-fire on report failure — are pinned PG-free in
// cmd/workspace-agentd/board_generation_breaker_test.go; these pins own
// the SQL behaviors: the claim-holder parking, the typed condition's
// ride on wait_reason, the no-candidate no-op, the wire refusals, and
// the waiting section's cause render.

import (
	"context"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

func (s *BoardSuite) TestGenerationUnhealthy_ParksClaimedRow() {
	ws, c := s.seedClaimedTask("breaker-park")
	store := board.NewGenerationStore(s.pool)

	const capacity429 = `429 "No deployments available for selected model, Try again in 300 seconds. Passed model=glm-5.3-flash"`
	parked, err := store.RecordGenerationUnhealthy(context.Background(), ws, board.GenerationUnhealthyIn{
		SessionID:             c.Task.AssigneeSession,
		ConsecutiveEmptyTurns: 3,
		LastProviderError:     capacity429,
	})
	s.Require().NoError(err)
	s.Require().True(parked, "a live claimed row must park")

	s.parkedPin(c.TaskID, board.StageInProgress, board.PendingOriginProviderUnhealthy)

	var reason string
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT wait_reason FROM tasks WHERE id=$1`, c.TaskID).Scan(&reason))
	s.Require().Equal(board.GenerationUnhealthyCausePrefix+capacity429, reason,
		"the typed condition carries the provider error VERBATIM")

	// The attempt ledger records WHY (the audit event, deterministic id).
	var n int
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM board_events WHERE item_id=$1 AND action=$2`,
		c.TaskID, board.ActionGenerationUnhealthy).Scan(&n))
	s.Require().Equal(1, n)

	// Idempotence: a re-trip on the parked episode is a no-op (the row
	// no longer matches the claimable predicate).
	parked, err = store.RecordGenerationUnhealthy(context.Background(), ws, board.GenerationUnhealthyIn{
		SessionID:             c.Task.AssigneeSession,
		ConsecutiveEmptyTurns: 4,
		LastProviderError:     capacity429,
	})
	s.Require().NoError(err)
	s.Require().False(parked, "an already-parked episode is a no-op")
}

func (s *BoardSuite) TestGenerationUnhealthy_NoClaimedRow_NoOp() {
	ws := s.seedWorkspace()
	store := board.NewGenerationStore(s.pool)
	parked, err := store.RecordGenerationUnhealthy(context.Background(), ws, board.GenerationUnhealthyIn{
		SessionID:             "sess-nobody",
		ConsecutiveEmptyTurns: 3,
	})
	s.Require().NoError(err)
	s.Require().False(parked, "user chats and unknown sessions never park anything")
}

func (s *BoardSuite) TestGenerationUnhealthy_WireRefusals() {
	ws := s.seedWorkspace()
	store := board.NewGenerationStore(s.pool)
	_, err := store.RecordGenerationUnhealthy(context.Background(), ws, board.GenerationUnhealthyIn{ConsecutiveEmptyTurns: 3})
	s.Require().ErrorIs(err, board.ErrGenerationWireDrift, "empty sessionId refused at the writer")
	_, err = store.RecordGenerationUnhealthy(context.Background(), ws, board.GenerationUnhealthyIn{SessionID: "sess-x", ConsecutiveEmptyTurns: 0})
	s.Require().ErrorIs(err, board.ErrGenerationWireDrift, "zero streak refused at the writer")
}

func (s *BoardSuite) TestGenerationUnhealthy_CauseFallsBackCanonical() {
	ws, c := s.seedClaimedTask("breaker-canonical")
	store := board.NewGenerationStore(s.pool)
	parked, err := store.RecordGenerationUnhealthy(context.Background(), ws, board.GenerationUnhealthyIn{
		SessionID:             c.Task.AssigneeSession,
		ConsecutiveEmptyTurns: 3,
	})
	s.Require().NoError(err)
	s.Require().True(parked)
	var reason string
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT wait_reason FROM tasks WHERE id=$1`, c.TaskID).Scan(&reason))
	s.Require().Equal(board.GenerationUnhealthyCausePrefix+board.GenerationUnhealthyCauseDefault, reason)
}

func (s *BoardSuite) TestGenerationUnhealthy_WaitingSectionRendersCause() {
	ws, c := s.seedClaimedTask("breaker-waiting")
	store := board.NewGenerationStore(s.pool)
	_, err := store.RecordGenerationUnhealthy(context.Background(), ws, board.GenerationUnhealthyIn{
		SessionID:             c.Task.AssigneeSession,
		ConsecutiveEmptyTurns: 3,
		LastProviderError:     "429 FreeUsageLimitError",
	})
	s.Require().NoError(err)

	// The workspace-surface health (the agent surface — the seam the
	// orchestrator reads) renders the parked row in Waiting with its
	// cause; pending_input_by_origin counts the new origin.
	h, err := s.svc.BoardHealthInWorkspace(context.Background(), ws)
	s.Require().NoError(err)
	var found bool
	for _, w := range h.Waiting {
		if w.TaskID == c.TaskID {
			found = true
			s.Require().Equal("user", w.WaitOn)
			s.Require().Equal(board.GenerationUnhealthyCausePrefix+"429 FreeUsageLimitError", w.WaitReason)
		}
	}
	s.Require().True(found, "the breaker-parked row renders in the waiting section")
	s.Require().Equal(1, h.PendingInputByOrigin[board.PendingOriginProviderUnhealthy],
		"pending_input_by_origin counts the breaker's origin")
}
