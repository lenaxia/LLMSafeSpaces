// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// resume_reconcile_same_boot_integration_test.go — the liveness source for
// agentd-spawned board workers (tsk-olive-drifter-verifies, found while
// root-causing the 0.44.81 reaps). wsstate ACTIVE admission happens only on
// the user proxy path, so a board worker is never in LiveSessions once its
// turn is idle; a worker idle WITHOUT a declared wait (a turn that forgot
// board_wait) had no evidence at all and was reaped as a refresh ghost.
//
// The chosen source is the same-boot leg (resume_reconcile.go): the
// session's presence row was published by the agentd process that is still
// the workspace's live channel, and that process booted before the claim
// mint. The pins: an idle-but-alive worker is held; the same worker after a
// refresh (a new agentd boot that postdates the mint, re-publishing the
// reseed's idle row) is reaped; and every degraded shape (dead row, stale
// channel, a publisher without the boot fields, a row from another boot)
// is no evidence.

import (
	"context"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// publishIdleBeat lands one presence publication through the production
// store: the session's idle row plus the channel beat, stamped with the
// given agentd boot (bootID "" = a publisher that predates the fields).
func (s *BoardSuite) publishIdleBeat(ws, sessionID, bootID string, uptime time.Duration) {
	ch := board.PresenceChannelIn{AgentdInstance: "agentd-sameboot"}
	if bootID != "" {
		up := int64(uptime.Seconds())
		ch.BootID, ch.UptimeSeconds = bootID, &up
	}
	now := time.Now().UTC()
	s.Require().NoError(board.NewPresenceStore(s.pool).UpsertPresence(context.Background(), ws,
		[]board.PresenceRowIn{{SessionID: sessionID, State: board.PresenceStateIdle,
			StateSince: now.Add(-time.Minute), Harness: "opencode"}}, ch))
}

// sameBootFixture claims one task on a fresh workspace with an EMPTY live
// set (the agentd-spawned worker's shape: never admitted to ACTIVE), no
// declared wait, and a mint aged an hour past the grace.
func (s *BoardSuite) sameBootFixture(title string) (ws string, c *board.Claim, recon *board.Reconciler) {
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

// TestResumeReconcile_SameBootIdleWorkerHeld_RefreshKilledReaped — the
// acceptance pair on ONE row: alive-and-idle under the claim's own agentd
// boot holds; the compute refresh (a new boot after the mint) reaps.
func (s *BoardSuite) TestResumeReconcile_SameBootIdleWorkerHeld_RefreshKilledReaped() {
	ctx := context.Background()
	ws, c, recon := s.sameBootFixture("same-boot-idle")
	sess := "sess-" + c.Task.ShortID

	// The worker's turn ended without a declared wait. Its agentd booted
	// two hours ago (before the mint) and is still beating; the session's
	// idle row was published by that boot.
	s.publishIdleBeat(ws, sess, "boot-a", 2*time.Hour)
	// The idle row publishes ONCE at the transition and then ages past the
	// row freshness bound; only the channel keeps beating.
	_, err := s.pool.Exec(ctx, `UPDATE session_presence SET published_at = now() - interval '30 minutes' WHERE session_id=$1`, sess)
	s.Require().NoError(err)
	s.publishChannelOnly(ws, "boot-a", 2*time.Hour)

	res, err := recon.Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 0, res.ResumeReaps, "an idle worker whose agentd has not restarted since the claim is alive: the claim holds")
	row := s.rawTask(c.TaskID)
	require.Equal(s.T(), board.StageInProgress, row.Stage)
	require.NotNil(s.T(), row.ClaimToken, "the idle-but-alive claim keeps its token")

	// THE REFRESH: the pod is recreated ten minutes ago (after the mint).
	// The new agentd's boot reseed re-publishes the historical session as
	// idle, fresh, on a fresh channel — the exact rows that must NOT vouch.
	s.publishIdleBeat(ws, sess, "boot-b", 10*time.Minute)

	res, err = recon.Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 1, res.ResumeReaps, "a refresh-killed worker is still reaped: the reseed's beat postdates the mint")
	row = s.rawTask(c.TaskID)
	require.Nil(s.T(), row.ClaimToken, "the ghost claim cleared")
	s.hasEventWith(c.TaskID, "reclaim", "stale_lease_owner")
}

// publishChannelOnly lands a bare channel beat (no rows) for the boot.
func (s *BoardSuite) publishChannelOnly(ws, bootID string, uptime time.Duration) {
	up := int64(uptime.Seconds())
	s.Require().NoError(board.NewPresenceStore(s.pool).UpsertPresence(context.Background(), ws, nil,
		board.PresenceChannelIn{AgentdInstance: "agentd-sameboot", BootID: bootID, UptimeSeconds: &up}))
}

// TestResumeReconcile_SameBootLeg_DegradedShapesAreNoEvidence — every shape
// that cannot prove the claim's process is still up reads as no evidence
// (the reap proceeds): the absence of evidence never decodes as life.
func (s *BoardSuite) TestResumeReconcile_SameBootLeg_DegradedShapesAreNoEvidence() {
	cases := []struct {
		name  string
		setup func(ws, sess string)
	}{
		{"dead row from the claim's boot", func(ws, sess string) {
			s.publishIdleBeat(ws, sess, "boot-a", 2*time.Hour)
			_, err := s.pool.Exec(context.Background(), `UPDATE session_presence SET state='dead' WHERE session_id=$1`, sess)
			s.Require().NoError(err)
		}},
		{"stale channel (agentd stopped beating)", func(ws, sess string) {
			s.publishIdleBeat(ws, sess, "boot-a", 2*time.Hour)
			_, err := s.pool.Exec(context.Background(), `UPDATE presence_channels SET last_beat_at = now() - interval '10 minutes' WHERE workspace_id=$1`, ws)
			s.Require().NoError(err)
		}},
		{"publisher without boot fields (older agentd)", func(ws, sess string) {
			s.publishIdleBeat(ws, sess, "", 0)
		}},
		{"row from a different boot than the live channel", func(ws, sess string) {
			s.publishIdleBeat(ws, sess, "boot-old", 3*time.Hour)
			s.publishChannelOnly(ws, "boot-a", 2*time.Hour)
		}},
		{"no session row at all", func(ws, _ string) {
			s.publishChannelOnly(ws, "boot-a", 2*time.Hour)
		}},
	}
	for _, tc := range cases {
		s.Run(tc.name, func() {
			ws, c, recon := s.sameBootFixture("degraded-" + tc.name)
			tc.setup(ws, "sess-"+c.Task.ShortID)
			res, err := recon.Sweep(context.Background())
			s.Require().NoError(err)
			require.Equal(s.T(), 1, res.ResumeReaps, "%s: no live evidence, the claim is reaped", tc.name)
			require.Nil(s.T(), s.rawTask(c.TaskID).ClaimToken)
		})
	}
}

// TestPresenceStore_BootEpochColumns — the store's boot-epoch writes
// (migration 000074): the boot id lands on rows and channel; the channel's
// boot instant is write time minus uptime and stays at the EARLIEST
// rendering for one boot (later beats only drift later); a new boot
// overwrites it; a publisher without the fields nulls both.
func (s *BoardSuite) TestPresenceStore_BootEpochColumns() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	read := func() (rowBoot, chBoot *string, bootedAt *time.Time) {
		s.Require().NoError(s.pool.QueryRow(ctx, `
			SELECT sp.agentd_boot_id, pc.agentd_boot_id, pc.agentd_booted_at
			FROM presence_channels pc LEFT JOIN session_presence sp ON sp.workspace_id = pc.workspace_id
			WHERE pc.workspace_id=$1`, ws).Scan(&rowBoot, &chBoot, &bootedAt))
		return
	}

	s.publishIdleBeat(ws, "ses_boot_cols", "boot-a", time.Hour)
	rb, cb, at := read()
	require.NotNil(s.T(), rb)
	require.Equal(s.T(), "boot-a", *rb)
	require.Equal(s.T(), "boot-a", *cb)
	require.NotNil(s.T(), at)
	require.WithinDuration(s.T(), time.Now().Add(-time.Hour), *at, time.Minute)
	first := *at

	// Same boot, a later beat whose rendering drifts later: the earliest stays.
	s.publishChannelOnly(ws, "boot-a", time.Hour-30*time.Second)
	_, _, at = read()
	require.True(s.T(), at.Equal(first), "one boot keeps its earliest boot instant (got %v, want %v)", at, first)

	// A new boot overwrites.
	s.publishIdleBeat(ws, "ses_boot_cols", "boot-b", time.Minute)
	rb, cb, at = read()
	require.Equal(s.T(), "boot-b", *rb)
	require.Equal(s.T(), "boot-b", *cb)
	require.WithinDuration(s.T(), time.Now().Add(-time.Minute), *at, 30*time.Second)

	// An older publisher (no fields) nulls both — never a lingering epoch.
	s.publishIdleBeat(ws, "ses_boot_cols", "", 0)
	rb, cb, at = read()
	require.Nil(s.T(), rb)
	require.Nil(s.T(), cb)
	require.Nil(s.T(), at)

	// A negative uptime is wire drift.
	neg := int64(-1)
	err := board.NewPresenceStore(s.pool).UpsertPresence(ctx, ws, nil,
		board.PresenceChannelIn{BootID: "boot-c", UptimeSeconds: &neg})
	require.ErrorIs(s.T(), err, board.ErrPresenceWireDrift)
}
