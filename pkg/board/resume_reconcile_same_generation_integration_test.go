// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// resume_reconcile_same_generation_integration_test.go — the liveness
// source for agentd-spawned board workers (tsk-olive-drifter-verifies,
// found while root-causing the 0.44.81 reaps). wsstate ACTIVE admission
// happens only on the user proxy path, so a board worker is never in
// LiveSessions once its turn is idle; a worker idle WITHOUT a declared
// wait (a turn that forgot board_wait) had no evidence at all and was
// reaped as a refresh ghost.
//
// The chosen source is the same-generation leg (resume_reconcile.go):
// the session's presence row was published under the harness generation
// (one run of the supervised child) that is still the workspace's live
// channel generation, and that generation started before the claim mint.
// The pins: an idle-but-alive worker is held, including across a
// sidecar-only restart (same generation re-derived); the same worker
// after a child respawn inside the SAME agentd process (review r1: the
// reseed re-publishes fresh idle rows) is reaped, as is a full pod
// refresh; and every degraded shape (dead row, stale channel, a publisher
// without the fields, a row from another generation) is no evidence.

import (
	"context"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// publishIdleBeat lands one presence publication through the production
// store from the given agentd instance: the session's idle row plus the
// channel beat, stamped with the harness generation and its age (gen ""
// = a publisher without the fields, or no generation observed yet).
func (s *BoardSuite) publishIdleBeat(ws, instance, sessionID, gen string, age time.Duration) {
	now := time.Now().UTC()
	s.Require().NoError(board.NewPresenceStore(s.pool).UpsertPresence(context.Background(), ws,
		[]board.PresenceRowIn{{SessionID: sessionID, State: board.PresenceStateIdle,
			StateSince: now.Add(-time.Minute), Harness: "opencode"}}, genChannel(instance, gen, age)))
}

// publishChannelOnly lands a bare channel beat (no rows).
func (s *BoardSuite) publishChannelOnly(ws, instance, gen string, age time.Duration) {
	s.Require().NoError(board.NewPresenceStore(s.pool).UpsertPresence(context.Background(), ws, nil,
		genChannel(instance, gen, age)))
}

func genChannel(instance, gen string, age time.Duration) board.PresenceChannelIn {
	ch := board.PresenceChannelIn{AgentdInstance: instance}
	if gen != "" {
		up := int64(age.Seconds())
		ch.HarnessGeneration, ch.HarnessGenerationUptimeSeconds = gen, &up
	}
	return ch
}

// sameGenFixture claims one task on a fresh workspace with an EMPTY live
// set (the agentd-spawned worker's shape: never admitted to ACTIVE), no
// declared wait, and a mint aged an hour past the grace.
func (s *BoardSuite) sameGenFixture(title string) (ws string, c *board.Claim, recon *board.Reconciler) {
	ws = s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	s.seedTask(e, title, nil, false)
	liveSrc := &fakeSessionLiveSource{}
	frozenSrc := &fakeSuspendSource{}
	s.svc = board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithSuspendSource(frozenSrc),
		board.WithSessionLiveSource(liveSrc))
	c = s.claimRegistered(ws)
	s.ageMintRefreshLeaseLong(c.TaskID) // mint = now - 1h
	return ws, c, s.resumeRecon(frozenSrc, liveSrc, 500*time.Millisecond)
}

// idleAliveUnderGenA puts the fixture's worker in the idle-but-alive
// shape: generation gen-a started two hours ago (before the mint), its
// idle row published once and aged past the row freshness bound, the
// channel still beating on gen-a.
func (s *BoardSuite) idleAliveUnderGenA(ws, sess string) {
	s.publishIdleBeat(ws, "agentd-1", sess, "gen-a", 2*time.Hour)
	_, err := s.pool.Exec(context.Background(),
		`UPDATE session_presence SET published_at = now() - interval '30 minutes' WHERE session_id=$1`, sess)
	s.Require().NoError(err)
	s.publishChannelOnly(ws, "agentd-1", "gen-a", 2*time.Hour)
}

// TestResumeReconcile_SameGenerationIdleWorkerHeld_RefreshKilledReaped —
// the acceptance pair on ONE row: alive-and-idle under the generation
// that hosted the claim holds (also across a sidecar-only restart); a
// full pod refresh (a new generation after the mint) reaps.
func (s *BoardSuite) TestResumeReconcile_SameGenerationIdleWorkerHeld_RefreshKilledReaped() {
	ctx := context.Background()
	ws, c, recon := s.sameGenFixture("same-gen-idle")
	sess := "sess-" + c.Task.ShortID
	s.idleAliveUnderGenA(ws, sess)

	res, err := recon.Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 0, res.ResumeReaps, "an idle worker whose harness child has not restarted since the claim is alive: the claim holds")
	require.NotNil(s.T(), s.rawTask(c.TaskID).ClaimToken, "the idle-but-alive claim keeps its token")

	// THE SIDECAR-ONLY RESTART MIRROR (review r1): a new agentd process
	// re-derives the SAME generation for the still-running child and its
	// reseed re-publishes the session; the workers are alive, so the claim
	// must still hold.
	s.publishIdleBeat(ws, "agentd-2", sess, "gen-a", 2*time.Hour)
	res, err = recon.Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 0, res.ResumeReaps, "a sidecar-only restart leaves the child running: the same generation keeps the claim")
	require.NotNil(s.T(), s.rawTask(c.TaskID).ClaimToken)

	// THE REFRESH: the pod is recreated ten minutes ago (after the mint).
	// The new generation's reseed re-publishes the historical session as
	// idle, fresh, on a fresh channel — the exact rows that must NOT vouch.
	s.publishIdleBeat(ws, "agentd-3", sess, "gen-b", 10*time.Minute)
	res, err = recon.Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 1, res.ResumeReaps, "a refresh-killed worker is still reaped: the new generation postdates the mint")
	require.Nil(s.T(), s.rawTask(c.TaskID).ClaimToken, "the ghost claim cleared")
	s.hasEventWith(c.TaskID, "reclaim", "stale_lease_owner")
}

// TestResumeReconcile_SameGeneration_InGenerationReseedDoesNotVouch — the
// review r1 finding: the harness child respawns (opencode crash, an OOM'd
// workspace container) while the SAME agentd process keeps running and
// beating. Reseed(GenerationChange) re-publishes fresh non-dead rows for
// every historical session from the unchanged agentd instance; because the
// rows carry the NEW generation (started after the mint), the killed
// worker's claim is reaped.
func (s *BoardSuite) TestResumeReconcile_SameGeneration_InGenerationReseedDoesNotVouch() {
	ctx := context.Background()
	ws, c, recon := s.sameGenFixture("in-agentd-respawn")
	sess := "sess-" + c.Task.ShortID
	s.idleAliveUnderGenA(ws, sess)

	// The child respawns five minutes ago; agentd-1 is unchanged.
	s.publishIdleBeat(ws, "agentd-1", sess, "gen-a2", 5*time.Minute)
	res, err := recon.Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 1, res.ResumeReaps, "a child respawn inside one agentd process kills the worker: the reseed's fresh idle row must not vouch")
	require.Nil(s.T(), s.rawTask(c.TaskID).ClaimToken)
}

// TestResumeReconcile_SameGenerationLeg_DegradedShapesAreNoEvidence —
// every shape that cannot prove the claim's child is still up reads as no
// evidence (the reap proceeds): the absence of evidence never decodes as
// life.
func (s *BoardSuite) TestResumeReconcile_SameGenerationLeg_DegradedShapesAreNoEvidence() {
	cases := []struct {
		name  string
		setup func(ws, sess string)
	}{
		{"dead row from the claim's generation", func(ws, sess string) {
			s.publishIdleBeat(ws, "agentd-1", sess, "gen-a", 2*time.Hour)
			_, err := s.pool.Exec(context.Background(), `UPDATE session_presence SET state='dead' WHERE session_id=$1`, sess)
			s.Require().NoError(err)
		}},
		{"stale channel (agentd stopped beating)", func(ws, sess string) {
			s.publishIdleBeat(ws, "agentd-1", sess, "gen-a", 2*time.Hour)
			_, err := s.pool.Exec(context.Background(), `UPDATE presence_channels SET last_beat_at = now() - interval '10 minutes' WHERE workspace_id=$1`, ws)
			s.Require().NoError(err)
		}},
		{"publisher without generation fields (older agentd, or child not observed)", func(ws, sess string) {
			s.publishIdleBeat(ws, "agentd-1", sess, "", 0)
		}},
		{"row from a different generation than the live channel", func(ws, sess string) {
			s.publishIdleBeat(ws, "agentd-1", sess, "gen-old", 3*time.Hour)
			s.publishChannelOnly(ws, "agentd-1", "gen-a", 2*time.Hour)
		}},
		{"no session row at all", func(ws, _ string) {
			s.publishChannelOnly(ws, "agentd-1", "gen-a", 2*time.Hour)
		}},
	}
	for _, tc := range cases {
		s.Run(tc.name, func() {
			ws, c, recon := s.sameGenFixture("degraded-" + tc.name)
			tc.setup(ws, "sess-"+c.Task.ShortID)
			res, err := recon.Sweep(context.Background())
			s.Require().NoError(err)
			require.Equal(s.T(), 1, res.ResumeReaps, "%s: no live evidence, the claim is reaped", tc.name)
			require.Nil(s.T(), s.rawTask(c.TaskID).ClaimToken)
		})
	}
}

// TestPresenceStore_HarnessGenerationColumns — the store's generation
// writes (migration 000074): the generation lands on rows and channel; the
// channel's start instant is write time minus age and stays at the
// EARLIEST rendering for one generation (later beats only drift later); a
// new generation overwrites it; a publisher without the fields nulls both.
func (s *BoardSuite) TestPresenceStore_HarnessGenerationColumns() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	read := func() (rowGen, chGen *string, startedAt *time.Time) {
		s.Require().NoError(s.pool.QueryRow(ctx, `
			SELECT sp.harness_generation, pc.harness_generation, pc.harness_generation_started_at
			FROM presence_channels pc LEFT JOIN session_presence sp ON sp.workspace_id = pc.workspace_id
			WHERE pc.workspace_id=$1`, ws).Scan(&rowGen, &chGen, &startedAt))
		return
	}

	s.publishIdleBeat(ws, "agentd-1", "ses_gen_cols", "gen-a", time.Hour)
	rg, cg, at := read()
	require.NotNil(s.T(), rg)
	require.Equal(s.T(), "gen-a", *rg)
	require.Equal(s.T(), "gen-a", *cg)
	require.NotNil(s.T(), at)
	require.WithinDuration(s.T(), time.Now().Add(-time.Hour), *at, time.Minute)
	first := *at

	// Same generation, a later beat whose rendering drifts later: the earliest stays.
	s.publishChannelOnly(ws, "agentd-1", "gen-a", time.Hour-30*time.Second)
	_, _, at = read()
	require.True(s.T(), at.Equal(first), "one generation keeps its earliest start instant (got %v, want %v)", at, first)

	// A new generation overwrites.
	s.publishIdleBeat(ws, "agentd-1", "ses_gen_cols", "gen-b", time.Minute)
	rg, cg, at = read()
	require.Equal(s.T(), "gen-b", *rg)
	require.Equal(s.T(), "gen-b", *cg)
	require.WithinDuration(s.T(), time.Now().Add(-time.Minute), *at, 30*time.Second)

	// A publisher without the fields nulls both — never a lingering generation.
	s.publishIdleBeat(ws, "agentd-1", "ses_gen_cols", "", 0)
	rg, cg, at = read()
	require.Nil(s.T(), rg)
	require.Nil(s.T(), cg)
	require.Nil(s.T(), at)

	// A negative age is wire drift.
	neg := int64(-1)
	err := board.NewPresenceStore(s.pool).UpsertPresence(ctx, ws, nil,
		board.PresenceChannelIn{HarnessGeneration: "gen-c", HarnessGenerationUptimeSeconds: &neg})
	require.ErrorIs(s.T(), err, board.ErrPresenceWireDrift)
}
