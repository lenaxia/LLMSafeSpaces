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
	"encoding/json"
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
	Assignee      *string
}

func (s *BoardSuite) accountingRow(taskID string) accountingRow {
	var r accountingRow
	err := s.pool.QueryRow(context.Background(),
		`SELECT failure_count, attempts, last_failure_at, cooldown_until, stage, claim_token::text, assignee_session
		 FROM tasks WHERE id=$1`, taskID).
		Scan(&r.FailureCount, &r.Attempts, &r.LastFailureAt, &r.CooldownUntil, &r.Stage, &r.ClaimToken, &r.Assignee)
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

// reclaimEvents reads the minted reclaim events for one task (payloads),
// in creation order.
func (s *BoardSuite) reclaimEvents(taskID string) []map[string]any {
	rows, err := s.pool.Query(context.Background(),
		`SELECT payload FROM board_events WHERE action='reclaim' AND item_id=$1 ORDER BY created_at`, taskID)
	s.Require().NoError(err)
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var raw []byte
		s.Require().NoError(rows.Scan(&raw))
		var p map[string]any
		s.Require().NoError(json.Unmarshal(raw, &p))
		out = append(out, p)
	}
	s.Require().NoError(rows.Err())
	return out
}

// TestFailureEpisode_AuditChannelReportsTheRealCount — the review-round
// follow-up pin: the gate suppresses the ROW's count, so the audit
// channel must report the row's REAL post-write count — never a phantom
// +1. The lease_events.go contract: FailureCount is the row's count as
// of the decision, AFTER the increment for reclaims. Born-RED: the gated
// arms' events and LeaseEvents reported failures+1 unconditionally —
// the row said 1, the audit said 2: the storm's 2-counts-per-episode
// shape re-minted in the audit channel.
func (s *BoardSuite) TestFailureEpisode_AuditChannelReportsTheRealCount() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)

	// Leg A — the RC1 suppressed requeue: BOTH reclaim events (the
	// phantom reap's count, RC1's suppressed requeue) must carry the
	// row's real post-write count.
	t := s.seedTask(e, "dedup-audit-rc1", nil, false)
	msg := &fakeMessenger{}
	lives := &fakeLiveness{}
	death := &fakeDeath{} // alive: the ghost shape rides the registry absence
	turns := &fakeTurnSource{counts: map[string]int{}}
	s.svc = s.new2124Service(msg, lives, death, turns)
	c := s.claimOrFail(ws)
	s.Require().Equal(t.ID, c.TaskID)
	turns.counts[*s.rawTask(t.ID).Assignee] = 3 // turned: the spawn-fire scan stays out of the way
	_, err := s.pool.Exec(ctx,
		`UPDATE tasks SET stage_entered_at = now() - interval '1 hour',
			last_progress_at = now() - interval '1 hour',
			lease_expires_at = now() + interval '10 minutes' WHERE id=$1`, t.ID)
	s.Require().NoError(err)
	recon := s.scanRecon(death, turns)
	_, err = recon.Sweep(ctx) // sweep 1: the phantom reap — the episode's ONE count
	s.Require().NoError(err)
	_, err = recon.Sweep(ctx) // sweep 2: RC1's requeue — the count suppressed
	s.Require().NoError(err)
	row := s.accountingRow(t.ID)
	require.EqualValues(s.T(), 1, row.FailureCount, "the storm chain counts once (the row is the truth)")
	evts := s.reclaimEvents(t.ID)
	require.Len(s.T(), evts, 2, "both arms minted their reclaim event")
	for i, evt := range evts {
		require.EqualValues(s.T(), row.FailureCount, evt["failure_count"],
			"reclaim event %d: the audit channel reports the row's real count — never a phantom +1", i)
	}

	// Leg B — the depose requeue on the same-episode row: the sink's
	// LeaseEvent reports the row's real count too (the phantom reap
	// counted; the depose requeue lands ungated on the ROW — gated on
	// the count — and must not out-voice it).
	t2 := s.seedTask(e, "dedup-audit-depose", nil, false)
	rec := &recordingLeaseSink{}
	s.svc = board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithWorkerMessenger((&fakeMessenger{}).Deliver),
		board.WithFailpoint(s.fps.fp),
		board.WithRoleDirectory(personaRoleDirectory()),
		board.WithLivenessSource(&fakeLiveness{}),
		board.WithDeathSource(death),
		board.WithTurnEvidenceSource(turns),
		board.WithLeaseEventSink(rec.Sink),
	)
	c2 := s.claimOrFail(ws)
	s.Require().Equal(t2.ID, c2.TaskID)
	turns.counts[*s.rawTask(t2.ID).Assignee] = 3
	_, err = s.pool.Exec(ctx,
		`UPDATE tasks SET stage_entered_at = now() - interval '1 hour',
			last_progress_at = now() - interval '1 hour',
			lease_expires_at = now() + interval '10 minutes' WHERE id=$1`, t2.ID)
	s.Require().NoError(err)
	recon2 := s.scanRecon(death, turns)
	_, err = recon2.Sweep(ctx) // the phantom reap counts the episode once
	s.Require().NoError(err)
	out, err := s.svc.DeposeTask(ctx, s.agentManager(ws, "orchestrator-dedup-audit"), "", t2.ShortID, deposePtr(), "req-dedup-audit")
	s.Require().NoError(err)
	require.Equal(s.T(), board.StageBacklog, out.Stage, "the depose requeue landed on the phantom-reapped in_progress row")
	row2 := s.accountingRow(t2.ID)
	require.EqualValues(s.T(), 1, row2.FailureCount, "the depose requeue adds NO second count (same episode)")
	var deposeEvt *board.LeaseEvent
	for i := range rec.events {
		if rec.events[i].Reason == board.ReclaimReasonDeposed && rec.events[i].TaskID == t2.ID {
			deposeEvt = &rec.events[i]
		}
	}
	s.Require().NotNil(deposeEvt, "the depose requeue projected its LeaseEvent")
	require.EqualValues(s.T(), row2.FailureCount, deposeEvt.FailureCount,
		"the depose LeaseEvent reports the row's real count — never a phantom +1")
}
