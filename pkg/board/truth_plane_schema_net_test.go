// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// truth_plane_schema_net_test.go — the SCHEMA-INTEGRITY NET (the
// regression pin for the CI class this branch shipped once: a test
// dropped session_presence and recreated it with a hand-rolled DDL,
// silently losing the PK the production upsert's ON CONFLICT targets,
// the CHECK constraints, the FK, and the 000063 nudge_reaction_seq
// column — every later pin in the suite then failed with SQLSTATE
// 42P10, twenty failures deep in a job named for a different package).
//
// The pin asserts the LIVE table's contract in the suite's own
// database. Any test that corrupts the schema — whatever its
// mechanism — fails here. Born-RED against the corrupted shape
// (first-hand: the 7cb4a6205 CI cascade, and the local 9-failure run
// after the destructive pin's first landing).

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func TestSessionPresenceSchema_ConstraintsSurviveTheSuite(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres:testpass@localhost:5433/llmsafespaces_test?sslmode=disable"
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	defer pool.Close()
	if err := pool.Ping(context.Background()); err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	ctx := context.Background()

	// THE PRIMARY KEY: the production upsert's ON CONFLICT target. Its
	// loss is the SQLSTATE 42P10 cascade's root — every
	// INSERT ... ON CONFLICT (session_id) in the suite fails.
	var pk string
	err = pool.QueryRow(ctx, `
		SELECT conname FROM pg_constraint
		WHERE conrelid = 'session_presence'::regclass AND contype = 'p'`).Scan(&pk)
	require.NoError(t, err, "session_presence must exist")
	require.Equal(t, "session_presence_pkey", pk,
		"the session_id PRIMARY KEY survives — the production upsert's ON CONFLICT target (its loss is the 42P10 cascade)")

	// THE CHECK CONSTRAINTS: the state/harness vocabularies and the
	// ask-episode floor — the D9 honest-unknown arm's database guard.
	var checks []string
	rows, err := pool.Query(ctx, `
		SELECT conname FROM pg_constraint
		WHERE conrelid = 'session_presence'::regclass AND contype = 'c'
		ORDER BY conname`)
	require.NoError(t, err)
	for rows.Next() {
		var name string
		require.NoError(t, rows.Scan(&name))
		checks = append(checks, name)
	}
	rows.Close()
	require.ElementsMatch(t, []string{
		"session_presence_state_check",
		"session_presence_harness_check",
		"session_presence_ask_episodes_check",
	}, checks, "the state/harness/ask-episode CHECK constraints survive")

	// THE FOREIGN KEY: the workspace scope (the workspace delete
	// cascade's integrity — an orphaned presence row is a lie the
	// consults would read).
	var fk string
	err = pool.QueryRow(ctx, `
		SELECT conname FROM pg_constraint
		WHERE conrelid = 'session_presence'::regclass AND contype = 'f'`).Scan(&fk)
	require.NoError(t, err)
	require.Equal(t, "session_presence_workspace_id_fkey", fk,
		"the workspace FK survives (the workspace delete's cascade integrity)")

	// THE 000063 COLUMN: nudge_reaction_seq — the wedge predicate's
	// anchor read. The migration adds it to TASKS (the stamp pass's
	// read is `tasks.nudge_reaction_seq`, anchored at stamp time on the
	// assignee's session_presence row); asserting it on session_presence
	// was this pin's own first-landing bug (the local repair had added
	// it to the wrong table, masking the pin green against a schema no
	// migration produces — the CI fresh-apply caught it).
	var col string
	err = pool.QueryRow(ctx, `
		SELECT column_name FROM information_schema.columns
		WHERE table_name = 'tasks' AND column_name = 'nudge_reaction_seq'`).Scan(&col)
	require.NoError(t, err)
	require.Equal(t, "nudge_reaction_seq", col,
		"the 000063 nudge_reaction_seq anchor column survives on tasks (the wedge predicate's store read)")

	// THE CHANNEL TABLE: the publisher's liveness proof keeps its own
	// PK (the one-row-per-workspace contract).
	var chanPK string
	err = pool.QueryRow(ctx, `
		SELECT conname FROM pg_constraint
		WHERE conrelid = 'presence_channels'::regclass AND contype = 'p'`).Scan(&chanPK)
	require.NoError(t, err)
	require.Equal(t, "presence_channels_pkey", chanPK,
		"presence_channels keeps its workspace PK (the one-row-per-workspace liveness contract)")
}
