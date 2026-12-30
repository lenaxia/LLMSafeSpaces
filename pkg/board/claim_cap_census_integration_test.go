// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

import (
	"context"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// TestClaimCap_ParkedAndLapsedRowsDoNotHoldSeats (2026-12-28, workspace
// aacdc929): the per-user cap is shared across all the owner's
// workspaces, so a seat held by a row that is not a live claim starves
// every other workspace. Workspace A holds two in_progress rows that the
// slot gate already calls free: one pending_input park (the reconciler
// never reclaims a park) and one lapsed lease. With the cap at 2, a
// ready story in workspace B must still be claimed. Pre-fix the census
// counted both rows, B read concurrency_limit, and ClaimNext returned
// ErrNoCandidate.
func (s *BoardSuite) TestClaimCap_ParkedAndLapsedRowsDoNotHoldSeats() {
	ctx := context.Background()
	wsA := s.seedWorkspace()
	wsB := s.seedWorkspace()
	pA := s.seedProject(wsA, 4)
	eA := s.seedEpic(pA, board.EpicActive)
	parked := s.seedTask(eA, "parked", nil, false)
	lapsed := s.seedTask(eA, "lapsed", nil, false)
	pB := s.seedProject(wsB, 1)
	eB := s.seedEpic(pB, board.EpicActive)
	readyB := s.seedTask(eB, "ready-in-B", nil, false)

	capped := s.cfg
	capped.UserClaimCap = 2
	// The suite's 200ms lease would lapse the "live" claims mid-test;
	// the census now (correctly) ignores lapsed leases, so the live
	// phase needs a lease that outlives it.
	capped.LeaseDuration = time.Hour
	svc := board.NewService(s.pool, capped, board.WithWorkerSpawner(s.spawner.Spawn))

	s.Equal(parked.ID, s.claimWith(svc, wsA).TaskID)
	s.Equal(lapsed.ID, s.claimWith(svc, wsA).TaskID)

	// Two live claims fill the cap: B waits, and says why with numbers.
	_, err := svc.ClaimNext(ctx, "worker-B", wsB)
	s.Require().ErrorIs(err, board.ErrNoCandidate, "two live claims saturate a cap of 2")
	row, err := svc.GetTask(ctx, readyB.ID, "")
	s.Require().NoError(err)
	s.Equal("concurrency_limit", row.WaitingOn)
	s.Contains(row.WaitingDetail, "per-user claim cap: 2 live claims of cap 2")

	// Park one (the stuck_turn shape: real stage kept, lease left to
	// lapse) and let the other's lease lapse without a reclaim.
	_, err = s.pool.Exec(ctx, `UPDATE tasks SET pending_input=true, pending_origin='stuck_turn',
		lease_expires_at = now() - interval '1 hour' WHERE id=$1`, parked.ID)
	s.Require().NoError(err)
	_, err = s.pool.Exec(ctx, `UPDATE tasks SET lease_expires_at = now() - interval '1 minute' WHERE id=$1`, lapsed.ID)
	s.Require().NoError(err)

	row, err = svc.GetTask(ctx, readyB.ID, "")
	s.Require().NoError(err)
	s.Empty(row.WaitingOn, "no live claim holds a seat: the read must not claim the cap is saturated")

	c := s.claimWith(svc, wsB)
	s.Require().NotNil(c.Task, "B's ready story is claimed: parked and lapsed rows hold no cap seat")
	s.Equal(readyB.ID, c.TaskID)
}

// TestWaitingOn_NamesDraftAndPausedEpicsNotTheCap (2026-12-28): with the
// owner's cap saturated by live claims, a ready-looking story in a draft
// or paused epic is outside the claimable set for its own reason and
// must read that reason. Pre-fix both read concurrency_limit, so the
// owner could not tell real capacity from a structural gate.
func (s *BoardSuite) TestWaitingOn_NamesDraftAndPausedEpicsNotTheCap() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	live := s.seedEpic(p, board.EpicActive)
	s.seedTask(live, "live", nil, false)
	inActive := s.seedTask(live, "ready-active", nil, false)
	draft := s.seedEpic(p, board.EpicDraft)
	inDraft := s.seedTask(draft, "in-draft", nil, false)
	paused := s.seedEpic(p, board.EpicPaused)
	inPaused := s.seedTask(paused, "in-paused", nil, false)

	capped := s.cfg
	capped.UserClaimCap = 1
	capped.LeaseDuration = time.Hour // the live claim must stay live through the reads
	svc := board.NewService(s.pool, capped, board.WithWorkerSpawner(s.spawner.Spawn))
	s.Require().NotNil(s.claimWith(svc, ws).Task)

	for _, tc := range []struct {
		id, want string
	}{
		{inActive.ID, "concurrency_limit"},
		{inDraft.ID, board.WaitingEpicDraft},
		{inPaused.ID, board.WaitingEpicPaused},
	} {
		row, err := svc.GetTask(ctx, tc.id, "")
		s.Require().NoError(err)
		s.Equal(tc.want, row.WaitingOn, "task %s", row.ShortID)
		s.NotEmpty(row.WaitingDetail, "task %s names its gate's detail", row.ShortID)
	}

	// The list read carries the same per-row reasons.
	list, err := svc.ListTasks(ctx, p.ID, "", "")
	s.Require().NoError(err)
	got := map[string]string{}
	for _, t := range list {
		got[t.ID] = t.WaitingOn
	}
	s.Equal(board.WaitingEpicDraft, got[inDraft.ID])
	s.Equal(board.WaitingEpicPaused, got[inPaused.ID])
	s.Equal("concurrency_limit", got[inActive.ID])
}
