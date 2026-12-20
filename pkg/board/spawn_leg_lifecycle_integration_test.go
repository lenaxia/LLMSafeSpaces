// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// spawn_leg_lifecycle_integration_test.go — the spawn leg's LIFECYCLE
// pin (the 2026-12-20 storm's live shape, driven end to end over the
// REAL store): the claim mints → the spawner errors (the transient
// class — the model-catalog probe's gateway HTML: "parse: invalid
// character '<'") → the claim sits with a NULL assignee (no worker was
// ever minted — the storm's five null-assignee rows, live evidence) →
// the sweep converges it (the requeue, the count ONCE — the dedup) →
// the spawner RECOVERS (the transient window passed) → the re-dispatch
// lands a REAL worker → the row proceeds with honest accounting.
//
// The arc's unhappy leg and its happy continuation are ONE lifecycle:
// the storm's failure was the arc's middle (the accounting burned 2×
// per episode and the verdicts minted from unreachability); the fix's
// discipline is that the arc CONVERGES — every unhappy leg requeues, no
// verdict from unreachability, the counts honest, and the recovery
// re-delivers. Born-RED: the pre-fix tree double-counted the converged
// episode (the 6-vs-3 shape) — the recovery leg then re-claimed past
// the attempts cap on inflated accounting.

import (
	"context"
	"errors"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

func (s *BoardSuite) TestSpawnLeg_FailedSpawnConvergesThenRecoveredSpawnerRedelivers() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "spawn-leg-lifecycle", nil, false)

	msg := &fakeMessenger{}
	lives := &fakeLiveness{}
	death := &fakeDeath{} // alive: the storm's false-verdict class must stay out of this arc
	turns := &fakeTurnSource{counts: map[string]int{}}
	s.svc = s.new2124Service(msg, lives, death, turns)

	// PHASE 1 — the transient failure: the spawner errors (the
	// catalog-probe class). The claim mints, the spawn fails, the claim
	// sits with NO worker: the null-assignee shape, the failed-fire
	// event minted in the claim's own aftermath (the immediate leg).
	s.spawner.failWith(errors.New("model catalog probe: parse: invalid character '<'"))
	c, err := s.svc.ClaimNext(ctx, "worker-"+ws, ws)
	s.Require().NoError(err, "the claim grant stands — a spawn failure never revokes the claim")
	s.Require().Equal(task.ID, c.TaskID)
	row := s.accountingRow(task.ID)
	s.Require().Equal(board.StageInProgress, row.Stage)
	s.Require().NotNil(row.ClaimToken, "the claim sits (the lease-lapse ladder owns convergence)")
	s.Require().Equal(1, row.Attempts, "the claim minted (attempts count CLAIMS)")
	requireNullAssignee(s.T(), row.Assignee, "no worker was ever minted — the null-assignee shape")
	s.Require().Equal(0, row.FailureCount, "the spawn failure is not a failure_count event yet (the count lands at convergence)")
	s.Require().Len(s.spawnFailedEvents(task.ID), 1, "the immediate leg: one failed-fire event in the claim's own aftermath")
	s.Require().Equal("spawn_error", s.spawnFailedEvents(task.ID)[0].Payload["reason"])

	// PHASE 2 — the convergence: the lease lapses, RC1 requeues — the
	// episode's ONE count, the row back to the claimable pool.
	s.expireLease(task.ID)
	_, err = s.scanRecon(death, turns).Sweep(ctx)
	s.Require().NoError(err)
	row = s.accountingRow(task.ID)
	s.Require().Equal(board.StageBacklog, row.Stage, "the claim converged to the claimable pool")
	s.Require().Equal(1, row.FailureCount, "the episode counts ONCE (the gate)")
	s.Require().Equal(1, row.Attempts, "failure_count ≤ attempts")

	// PHASE 3 — the transient window is still closed: the re-claim
	// mints, the spawn fails AGAIN — the fresh episode's own first
	// failure is honest and the event is per-EPISODE (a second event:
	// the new claim token's deterministic id).
	s.clearTaskBackoff(task.ID)
	claim2, err := s.svc.ClaimNext(ctx, "worker-"+ws, ws)
	s.Require().NoError(err)
	s.Require().Equal(task.ID, claim2.TaskID, "the re-dispatch lands the SAME task (the wrong-task re-dispatch would invalidate the whole arc)")
	row = s.accountingRow(task.ID)
	requireNullAssignee(s.T(), row.Assignee, "the second episode's spawn also failed — still no worker")
	s.Require().Equal(2, row.Attempts, "the fresh episode's claim minted")
	s.Require().Equal(1, row.FailureCount, "the fresh episode has not failed yet")
	s.Require().Len(s.spawnFailedEvents(task.ID), 2, "one failed-fire event per EPISODE (the id rides the claim token)")

	// PHASE 4 — the convergence again: the fresh episode counts its own
	// first failure (the gate re-armed on the fresh mint).
	s.expireLease(task.ID)
	_, err = s.scanRecon(death, turns).Sweep(ctx)
	s.Require().NoError(err)
	row = s.accountingRow(task.ID)
	s.Require().Equal(board.StageBacklog, row.Stage)
	s.Require().Equal(2, row.FailureCount, "the fresh episode counts its own ONCE — the total is the real episodes, never the double")
	s.Require().Equal(2, row.Attempts, "the invariant: failure_count == attempts across the whole arc")

	// PHASE 5 — the RECOVERY: the transient window passes (the spawner
	// heals — the catalog probe's retries succeed). The re-claim mints,
	// the spawn SUCCEEDS, the worker lands: the arc completes with the
	// worker doing the work the storm's husks never did.
	s.clearTaskBackoff(task.ID)
	s.spawner.failWith(nil)
	claimFinal, err := s.svc.ClaimNext(ctx, "worker-"+ws, ws)
	s.Require().NoError(err)
	s.Require().Equal(task.ID, claimFinal.TaskID)
	s.Require().NotEmpty(claimFinal.Assignee, "the recovery landed a REAL worker")
	row = s.accountingRow(task.ID)
	s.Require().Equal(board.StageInProgress, row.Stage)
	s.Require().Equal(3, row.Attempts, "the recovery claim minted (3 of cap 3)")
	s.Require().Equal(2, row.FailureCount, "the recovery episode has not failed — the two real episodes' counts stand")
	s.Require().NotNil(row.Assignee, "the worker's spawn-stamp landed")
}

// requireNullAssignee is the null-assignee shape's named assert — the
// storm's own evidence class (five claims, no workers).
func requireNullAssignee(t interface {
	Helper()
	Fatalf(string, ...interface{})
}, assignee *string, msg string) {
	t.Helper()
	if assignee != nil {
		t.Fatalf("%s (got %q)", msg, *assignee)
	}
}
