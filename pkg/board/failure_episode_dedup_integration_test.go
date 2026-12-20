// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// failure_episode_dedup_integration_test.go — the 2026-12-20
// pickup-starvation storm's accounting half, pinned born-red. The live
// data: the #2420 stories parked at failure_count=6 against attempts=3
// — two counts per claim episode. The proven chain: the phantom reap
// clears a live claim whose owner is a registry ghost (the row STAYS
// in_progress with lease NULL), and RC1's lapse arm matches
// `lease_expires_at IS NULL` the very next sweep — two #1813 accounting
// writes for one claim episode. The gate (failure_episode_gate.go)
// counts the episode's FIRST failure only; the requeue always lands.
//
// The invariant this pins: failure_count ≤ attempts, for any arm
// sequence, per episode.

import (
	"context"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// accountingRow is the failure-accounting view of a task row (the gate's
// own columns — FailureCount/Attempts/LastFailureAt/CooldownUntil —
// plus the convergence shape the pins assert).
type accountingRow struct {
	FailureCount  int
	Attempts      int
	LastFailureAt *time.Time
	CooldownUntil *time.Time
	Stage         string
	ClaimToken    *string
}

func (s *BoardSuite) accountingRow(taskID string) accountingRow {
	var r accountingRow
	err := s.pool.QueryRow(context.Background(),
		`SELECT failure_count, attempts, last_failure_at, cooldown_until, stage, claim_token::text
		 FROM tasks WHERE id=$1`, taskID).
		Scan(&r.FailureCount, &r.Attempts, &r.LastFailureAt, &r.CooldownUntil, &r.Stage, &r.ClaimToken)
	s.Require().NoError(err)
	return r
}

// TestFailureEpisode_PhantomThenRC1CountsOnce — the storm's exact chain,
// driven through the REAL arms: phantom reap (sweep 1) then RC1's lapse
// reclaim (sweep 2) on ONE claim episode. The count lands once; the
// requeue lands twice (the row converges to backlog). Born-RED: the
// ungated arms counted the episode twice — the failure_count=6 /
// attempts=3 shape that parked the #2420 stories behind doubled
// backoff.
func (s *BoardSuite) TestFailureEpisode_PhantomThenRC1CountsOnce() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "dedup-phantom-rc1", nil, false)

	msg := &fakeMessenger{}
	lives := &fakeLiveness{}
	death := &fakeDeath{} // alive: the ghost shape rides the registry absence, not the death seam
	turns := &fakeTurnSource{counts: map[string]int{}}
	s.svc = s.new2124Service(msg, lives, death, turns)
	c := s.claimOrFail(ws)
	s.Require().Equal(t.ID, c.TaskID)
	assignee := *s.rawTask(t.ID).Assignee
	turns.counts[assignee] = 3 // turned: the spawn-fire scan stays out of the way

	// The registry ghost: no session_index row for the assignee (a
	// fresh workspace — none exist), no presence (SetupTest truncates).
	// The mint ages past the phantom grace; the lease is deliberately
	// STILL armed (the phantom's jurisdiction is LIVE claims — the
	// deterministic phantom-then-RC1 ordering).
	_, err := s.pool.Exec(ctx,
		`UPDATE tasks SET stage_entered_at = now() - interval '1 hour',
			last_progress_at = now() - interval '1 hour',
			lease_expires_at = now() + interval '10 minutes' WHERE id=$1`, t.ID)
	s.Require().NoError(err)

	recon := s.scanRecon(death, turns)

	// Sweep 1: the phantom reap fires — the episode's ONE count.
	_, err = recon.Sweep(ctx)
	s.Require().NoError(err)
	row := s.accountingRow(t.ID)
	require.EqualValues(s.T(), 1, row.FailureCount, "the phantom reap counts the episode once")
	require.Nil(s.T(), row.ClaimToken, "the phantom cleared the claim")
	require.Equal(s.T(), board.StageInProgress, row.Stage, "the reap leaves the stage (the RC1 convergence is next sweep's)")
	require.NotNil(s.T(), row.LastFailureAt, "the episode's failure is stamped")

	// Sweep 2: RC1's lapse arm requeues the tokenless row — the SAME
	// episode (the mint clock has not moved): the requeue lands, the
	// count does not.
	_, err = recon.Sweep(ctx)
	s.Require().NoError(err)
	row = s.accountingRow(t.ID)
	require.Equal(s.T(), board.StageBacklog, row.Stage, "the row converged to the claimable pool")
	require.EqualValues(s.T(), 1, row.FailureCount,
		"SAME episode: RC1's requeue adds NO second count (born-red: the ungated arm counted twice — the storm's 6-vs-3 shape)")
	require.EqualValues(s.T(), 1, row.Attempts, "failure_count ≤ attempts holds")
	require.NotNil(s.T(), row.CooldownUntil, "the episode parks once, on its real count")
	require.NotNil(s.T(), row.LastFailureAt, "the requeue still stamps the failure time (the count is what dedups)")

	// The fresh episode: a new claim mints a fresh clock (the gate
	// re-arms), the lapse counts AGAIN — per-EPISODE accounting, not a
	// frozen counter.
	s.clearTaskBackoff(t.ID)
	c2, err := s.svc.ClaimNext(ctx, "worker-"+ws, ws)
	s.Require().NoError(err)
	s.Require().Equal(t.ID, c2.TaskID, "the requeued row re-claims")
	s.expireLease(t.ID)
	_, err = recon.Sweep(ctx)
	s.Require().NoError(err)
	row = s.accountingRow(t.ID)
	require.EqualValues(s.T(), 2, row.FailureCount, "a FRESH episode counts (the gate re-arms on the new mint)")
	require.EqualValues(s.T(), 2, row.Attempts, "the invariant: failure_count == attempts after two episodes")
}
