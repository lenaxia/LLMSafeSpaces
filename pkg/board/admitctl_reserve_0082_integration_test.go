// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// admitctl_reserve_0082_integration_test.go — design 0082 §8.2's
// PostgreSQL pins for story S4a (the human owner reserve, the
// `hierarchical` policy): §8.2.1's reserve half and §8.2.8, plus the
// eviction's "reserve last" key. Born red: under `flat` (S2, no reserve)
// every human admission at a full owner level is refused.

package board_test

import (
	"context"
	"fmt"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// hier0082 is flat0082 under the hierarchical policy (the reserve's).
func (s *BoardSuite) hier0082(userCap, workerCap int) {
	s.flat0082(userCap, workerCap)
	s.setPolicy(board.AdmissionPolicyHierarchical)
}

func (s *BoardSuite) classOf(id string) string {
	cls, _ := s.admissionCols(id)
	if cls == nil {
		return ""
	}
	return *cls
}

func (s *BoardSuite) reserveConversions(id string) int {
	var n int
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM board_events WHERE action = 'reserve_converted' AND item_id = $1`, id).Scan(&n))
	return n
}

// §8.2.1 (the reserve half) — the incident replay: owner cap 8; W1 holds
// 7 and has a new 1-slot project P_new (0 held, one ready story); W2
// holds 1. The owner's task_start from the UI admits P_new's story at
// once as `reserve` (§4.4.6: P_new has a free slot). Red on main and
// under flat: the owner level is full, so the human waits for a seat.
func (s *BoardSuite) TestAdmit0082_01_IncidentReplayHumanTaskStartUsesReserve() {
	ctx := context.Background()
	w1, w2 := s.seedWorkspace(), s.seedWorkspace()
	pOld, pNew, p2 := s.seedProject(w1, 8), s.seedProject(w1, 1), s.seedProject(w2, 2)
	eOld, eNew, e2 := s.seedEpic(pOld, board.EpicActive), s.seedEpic(pNew, board.EpicActive), s.seedEpic(p2, board.EpicActive)
	for i := 0; i < 7; i++ {
		s.stampSeat(s.seedTask(eOld, fmt.Sprintf("w1-held-%d", i), nil, false), board.StageInProgress, 30+i)
	}
	s.stampSeat(s.seedTask(e2, "w2-held", nil, false), board.StageInProgress, 20)
	s.seedTask(e2, "w2-ready", nil, false)
	blocker := s.seedTask(eNew, "tsk-insular-teapot-tasks", nil, false)

	// Under flat (S2, no reserve) the human is refused at the owner cap.
	s.flat0082(8, 25)
	s.Require().Equal(8, s.ownerSeats())
	_, err := s.svc.TaskStart(ctx, s.owner(), blocker.ID, "", "")
	s.Require().Error(err, "flat has no reserve: the release blocker waits for a seat")
	s.Equal(board.GuardConcurrency, guardCode(err))
	s.Equal(board.StageBacklog, s.rawTask(blocker.ID).Stage)

	// Under hierarchical the owner's own task_start takes the reserve.
	s.setPolicy(board.AdmissionPolicyHierarchical)
	c, err := s.svc.TaskStart(ctx, s.owner(), blocker.ID, "", "")
	s.Require().NoError(err, "the human task_start admits at once as reserve")
	s.Equal(blocker.ID, c.TaskID)
	s.Equal(board.StageInProgress, s.rawTask(blocker.ID).Stage)
	s.Equal(board.ClaimReserve, s.classOf(blocker.ID))
	s.Equal(9, s.ownerSeats(), "the reserve seat counts against the owner (C_O + 1)")

	// Nothing else is admitted while the owner is above its cap.
	s.expectNoCandidate(w2)
}

// §8.2.8 — the reserve: at the owner cap a human task_start mints
// `reserve`; a worker-surface task_start is refused; a second human one
// is refused; worker_slots still binds; the reserve converts to admitted
// once in_use − 1 < C_O (the sweep's arm and the admission's), which
// frees it for the next human action.
func (s *BoardSuite) TestAdmit0082_08_ReserveHumanOnlyAndConverts() {
	s.hier0082(3, 25)
	ctx := context.Background()
	ws := s.seedWorkspace()
	full := s.seedProject(ws, 1) // its one slot is held: worker_slots binds
	open := s.seedProject(ws, 8)
	eFull, eOpen := s.seedEpic(full, board.EpicActive), s.seedEpic(open, board.EpicActive)
	s.wideQuantum(eOpen)
	s.stampSeat(s.seedTask(eFull, "full-held", nil, false), board.StageInProgress, 40)
	held1 := s.seedTask(eOpen, "open-held-1", nil, false)
	s.stampSeat(held1, board.StageInProgress, 30)
	s.stampSeat(s.seedTask(eOpen, "open-held-2", nil, false), board.StageInProgress, 20)
	s.Require().Equal(3, s.ownerSeats())
	intoFull := s.seedTask(eFull, "into-the-full-project", nil, false)
	byWorker := s.seedTask(eOpen, "named-by-a-worker", nil, false)
	byManager := s.seedTask(eOpen, "named-by-an-in-workspace-manager", nil, false)
	human1 := s.seedTask(eOpen, "named-by-the-human", nil, false)
	human2 := s.seedTask(eOpen, "named-by-the-human-again", nil, false)

	// worker_slots still binds: the reserve lifts only the owner level.
	_, err := s.svc.TaskStart(ctx, s.owner(), intoFull.ID, "", "")
	s.Require().Error(err, "the story's project is full: the reserve does not help")
	s.Equal(board.StageBacklog, s.rawTask(intoFull.ID).Stage)

	// Workers delegate as the owner (R7) and never spend it.
	_, err = s.svc.TaskStart(ctx, s.agent("orchestrator", ""), byWorker.ID, "", "")
	s.Require().Error(err)
	s.Equal(board.GuardConcurrency, guardCode(err))
	_, err = s.svc.TaskStart(ctx, s.managerActorOn(ws, "ses-manager"), byManager.ID, "", "")
	s.Require().Error(err)
	s.Equal(board.GuardConcurrency, guardCode(err))
	s.Equal(3, s.ownerSeats())

	// The human's task_start takes the reserve.
	_, err = s.svc.TaskStart(ctx, s.owner(), human1.ID, "", "")
	s.Require().NoError(err)
	s.Equal(board.ClaimReserve, s.classOf(human1.ID))
	s.Equal(4, s.ownerSeats())

	// A second human one is refused: the one-seat reserve is held.
	_, err = s.svc.TaskStart(ctx, s.owner(), human2.ID, "", "")
	s.Require().Error(err)
	s.Equal(board.GuardConcurrency, guardCode(err))
	s.Equal(board.StageBacklog, s.rawTask(human2.ID).Stage)

	// At in_use 4 (4 − 1 = 3, not < 3) the sweep leaves it reserve.
	s.sweep()
	s.Equal(board.ClaimReserve, s.classOf(human1.ID), "no conversion while the owner is above its cap")

	// A seat frees: in_use 3, 3 − 1 < 3 → the sweep converts it.
	s.expireLease(held1.ID)
	s.Require().Equal(3, s.ownerSeats())
	s.sweep()
	s.Equal(board.ClaimAdmitted, s.classOf(human1.ID), "the reserve seat converts once it fits under the cap")
	s.Equal(1, s.reserveConversions(human1.ID), "reserve_converted is audited")
	s.Equal(3, s.ownerSeats(), "conversion moves a class, never a seat")

	// The reserve is free again: the second human action now takes it.
	_, err = s.svc.TaskStart(ctx, s.owner(), human2.ID, "", "")
	s.Require().NoError(err)
	s.Equal(board.ClaimReserve, s.classOf(human2.ID))
	s.Equal(4, s.ownerSeats())
}

// §8.2.8, the admission arm of the conversion: an ordinary admission
// under the owner lock converts the held reserve seat in its own
// transaction when the owner has drained below the cap (no sweep needed).
func (s *BoardSuite) TestAdmit0082_08_AdmissionConvertsReserve() {
	s.hier0082(2, 25)
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 8)
	e := s.seedEpic(p, board.EpicActive)
	s.wideQuantum(e)
	held1 := s.seedTask(e, "held-1", nil, false)
	s.stampSeat(held1, board.StageInProgress, 30)
	held2 := s.seedTask(e, "held-2", nil, false)
	s.stampSeat(held2, board.StageInProgress, 20)
	human := s.seedTask(e, "human", nil, false)
	_, err := s.svc.TaskStart(ctx, s.owner(), human.ID, "", "")
	s.Require().NoError(err)
	s.Require().Equal(board.ClaimReserve, s.classOf(human.ID))

	// Two seats free → in_use 1; the drive's admission converts first.
	s.expireLease(held1.ID)
	s.expireLease(held2.ID)
	ready := s.seedTask(e, "ready", nil, false)
	c := s.claimOrFail(ws)
	s.Equal(ready.ID, c.TaskID)
	s.Equal(board.ClaimAdmitted, s.classOf(human.ID), "the admission transaction converts the reserve")
	s.Equal(1, s.reserveConversions(human.ID))
	s.Equal(board.ClaimAdmitted, s.classOf(ready.ID), "an ordinary drive grant is admitted, never reserve")
}

// §8.2.8, M3: the manager pending exit qualifies when a human answered
// (the REST surface): at the owner cap the re-claim mints `reserve`. The
// same exit from the agent-manager surface (a worker acting as the
// owner) gets the graceful degrade — the row parks ready.
func (s *BoardSuite) TestAdmit0082_08_PendingExitReserveHumanOnly() {
	s.hier0082(2, 25)
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 8)
	e := s.seedEpic(p, board.EpicActive)
	s.wideQuantum(e)
	humanParked := s.seedTask(e, "human-parked", nil, false)
	workerParked := s.seedTask(e, "worker-parked", nil, false)
	s.claimOrFail(ws)
	s.claimOrFail(ws)
	for _, id := range []string{humanParked.ID, workerParked.ID} {
		_, err := s.pool.Exec(ctx, `UPDATE tasks SET pending_input=true, pending_origin='manager', wait_on='user' WHERE id=$1`, id)
		s.Require().NoError(err)
	}
	s.stampSeat(s.seedTask(e, "held-1", nil, false), board.StageInProgress, 20)
	s.stampSeat(s.seedTask(e, "held-2", nil, false), board.StageInProgress, 10)
	s.Require().Equal(2, s.ownerSeats())

	_, err := s.svc.MoveStage(ctx, s.managerActorOn(ws, "ses-manager"), workerParked.ID, "", board.StageInProgress, "", "")
	s.Require().NoError(err, "the exit lands; the degrade is the backlog branch")
	s.Equal(board.StageBacklog, s.rawTask(workerParked.ID).Stage, "a worker never spends the reserve")
	s.Equal(2, s.ownerSeats())

	_, err = s.svc.MoveStage(ctx, s.owner(), humanParked.ID, "", board.StageInProgress, "", "")
	s.Require().NoError(err)
	r := s.rawTask(humanParked.ID)
	s.Equal(board.StageInProgress, r.Stage, "a human's exit re-claims through the reserve")
	s.False(r.PendingInput)
	s.Equal(board.ClaimReserve, s.classOf(humanParked.ID))
	s.Equal(3, s.ownerSeats())
}

// board.ownerReserve = 0 disables the reserve; the default (no source)
// is one seat (the two pins above).
func (s *BoardSuite) TestAdmit0082_08_ReserveSizeZeroDisables() {
	s.hier0082(1, 25)
	ctx := context.Background()
	svc := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithAdmissionPolicySource(s.policySource),
		board.WithOwnerReserveSource(func(context.Context) int { return 0 }))
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 8)
	e := s.seedEpic(p, board.EpicActive)
	s.stampSeat(s.seedTask(e, "held", nil, false), board.StageInProgress, 10)
	named := s.seedTask(e, "named", nil, false)
	_, err := svc.TaskStart(ctx, s.owner(), named.ID, "", "")
	s.Require().Error(err)
	s.Equal(board.GuardConcurrency, guardCode(err))
	s.Equal(board.StageBacklog, s.rawTask(named.ID).Stage)
}

// The eviction's "last" key (§4.5, §4.7 MF-C): the sweep's surplus
// eviction takes the oldest seat holder that is NOT a reserve worker —
// even a claim minted before migration 000074 (claim_admission NULL, read
// as admitted) goes before an older reserve row. Reserve workers are
// last, not exempt: with only reserve rows over the fleet cap, the
// oldest is evicted. (The owner is above its cap throughout, so no
// conversion runs first: a reserve row exists only while it does.)
func (s *BoardSuite) TestAdmit0082_08_ReserveWorkersEvictedLast() {
	s.hier0082(1, 1)
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 16)
	e := s.seedEpic(p, board.EpicActive)
	reserve := s.seedTask(e, "reserve-oldest", nil, false)
	s.stampSeat(reserve, board.StageInProgress, 90)
	legacyRow := s.seedTask(e, "pre-000074-claim", nil, false)
	s.stampSeat(legacyRow, board.StageInProgress, 60)
	_, err := s.pool.Exec(ctx, `UPDATE tasks SET claim_admission='reserve' WHERE id=$1`, reserve.ID)
	s.Require().NoError(err)
	_, err = s.pool.Exec(ctx, `UPDATE tasks SET claim_admission=NULL WHERE id=$1`, legacyRow.ID)
	s.Require().NoError(err)
	s.Require().Equal(2, s.fleetSeats(ws))

	s.sweep()
	s.Equal(board.StageBacklog, s.rawTask(legacyRow.ID).Stage, "the NULL-class (admitted) row goes first")
	s.NotNil(s.rawTask(reserve.ID).ClaimToken, "the older reserve worker is evicted last")
	s.Equal(1, s.fleetSeats(ws))

	// Two reserve workers over the cap: last, not exempt.
	_, err = s.pool.Exec(ctx, `UPDATE tasks SET claim_admission='reserve' WHERE id=$1`, reserve.ID)
	s.Require().NoError(err)
	younger := s.seedTask(e, "reserve-younger", nil, false)
	s.stampSeat(younger, board.StageInProgress, 10)
	_, err = s.pool.Exec(ctx, `UPDATE tasks SET claim_admission='reserve' WHERE id=$1`, younger.ID)
	s.Require().NoError(err)
	s.sweep()
	s.Equal(board.StageBacklog, s.rawTask(reserve.ID).Stage, "the oldest reserve worker is evicted")
	s.NotNil(s.rawTask(younger.ID).ClaimToken)
}
