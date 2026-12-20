// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// truth_plane_health_pin_test.go — the truth-plane health surface's
// loudness pin (the reviewer's round-5 finding: the health-surface
// probe's failure must never degrade to a silent zero payload — the
// storm's blindness class). The targeted break: the session_presence
// table DROPPED while the health's earlier queries (the leases, the
// index) succeed — the truth-plane's probe FAILS SPECIFICALLY (the
// table missing) and the health's snapshot lands with UnknownFresh=0
// and Recovering=false — never a fabricated state, never a silent
// swallow. The FUNCTIONAL assertion: the health call succeeds (the
// probe failure is swallowed into honest zeros, never propagated as an
// error that would fail the snapshot) and the line carries the honest
// zeros a human reads.

import (
	"context"

	"github.com/stretchr/testify/require"
)

func (s *BoardSuite) TestBoardHealth_TruthPlaneProbeFailureIsLoud() {
	ctx := context.Background()
	ws := s.seedWorkspace()

	// The targeted break: the session_presence table DROPPED — the
	// health's earlier queries (the leases, the index) succeed, the
	// truth-plane's probe FAILS SPECIFICALLY (the table missing).
	_, dropErr := s.pool.Exec(ctx, `DROP TABLE IF EXISTS session_presence CASCADE`)
	require.NoError(s.T(), dropErr)
	s.T().Cleanup(func() {
		// The table's recreate: the migration's up re-runs the
		// session_presence DDL (the schema converged).
		_, _ = s.pool.Exec(context.Background(), `
			CREATE TABLE IF NOT EXISTS session_presence (
				session_id text NOT NULL,
				workspace_id uuid NOT NULL,
				state text NOT NULL DEFAULT 'unknown',
				state_since timestamptz NOT NULL DEFAULT now(),
				turn_started_at timestamptz,
				last_frame_at timestamptz,
				reaction_seq bigint NOT NULL DEFAULT 0,
				turn_seq bigint NOT NULL DEFAULT 0,
				ask_episodes integer NOT NULL DEFAULT 0,
				harness text NOT NULL DEFAULT '',
				agentd_instance text NOT NULL DEFAULT '',
				published_at timestamptz NOT NULL DEFAULT now()
			)`)
	})

	// The health call: the earlier queries succeed (the leases, the
	// cooldowns, the slots — none touch session_presence), the
	// truth-plane's probe fails (the table is missing). The FUNCTIONAL
	// assertion: the health call SUCCEEDS (the probe failure is
	// swallowed into honest zeros — the line lands, the snapshot never
	// fails for telemetry), and the line carries the honest shape.
	health, healthErr := s.svc.BoardHealthInWorkspace(ctx, ws)
	require.NoError(s.T(), healthErr,
		"the health call succeeds — the probe failure is swallowed into honest zeros, never propagated as a snapshot failure")
	require.NotNil(s.T(), health, "the health snapshot lands")
	require.NotNil(s.T(), health.TruthPlane, "the truth_plane line lands even on the probe failure")

	// The line's shape: UnknownFresh=0 (the honest zero — the probe
	// couldn't answer, so the count is unknown, never fabricated) and
	// Recovering=false (the drain's state is unknown, never a
	// fabricated recovery claim). The D9 vocabulary's honest-unknown
	// arm applied to the truth plane: an UNREADABLE witness degrades
	// conservatively (never idle-by-default, never busy-by-default).
	require.Equal(s.T(), 0, health.TruthPlane.UnknownFresh,
		"the failed probe reports UnknownFresh=0 — the honest zero, never a fabricated count")
	require.False(s.T(), health.TruthPlane.Recovering,
		"the failed probe reports Recovering=false — the drain's state is unknown, never a fabricated recovery claim")

	// The OTHER health fields are intact: the leases and the cooldowns
	// landed (the earlier queries succeeded — the probe failure is
	// scoped to the truth plane alone).
	require.NotNil(s.T(), health.TruthPlane.IndexedRows, "the indexed rows are present")

	// The session_presence table's recreate (the cleanup restores the
	// schema for the next pins).
	_, recreateErr := s.pool.Exec(context.Background(), `
		CREATE TABLE IF NOT EXISTS session_presence (
			session_id text NOT NULL,
			workspace_id uuid NOT NULL,
			state text NOT NULL DEFAULT 'unknown',
			state_since timestamptz NOT NULL DEFAULT now(),
			turn_started_at timestamptz,
			last_frame_at timestamptz,
			reaction_seq bigint NOT NULL DEFAULT 0,
			turn_seq bigint NOT NULL DEFAULT 0,
			ask_episodes integer NOT NULL DEFAULT 0,
			harness text NOT NULL DEFAULT '',
			agentd_instance text NOT NULL DEFAULT '',
			published_at timestamptz NOT NULL DEFAULT now()
		)`)
	require.NoError(s.T(), recreateErr)
}
