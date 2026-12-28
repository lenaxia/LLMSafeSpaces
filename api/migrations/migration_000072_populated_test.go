// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// migration_000072_populated_test.go — the populated-database pin for
// story CF1's 000072: the config-plane manifest table, and MCP auto-apply
// bindings becoming DERIVED (stored source_type='auto' rows deleted).
// On a throwaway database parked at 000071 with a rule-backed auto row,
// an orphan auto row (its rule already deleted — inventory B-G7) and an
// explicit row, it asserts: up deletes both auto rows and keeps the
// explicit one, and creates workspace_config_manifests; down drops the
// table and re-materializes an auto row for the rule-backed server only
// (pre-000072 code reads stored rows alone), never the orphan, and never
// demotes the explicit row. Skips without TEST_DATABASE_URL.
package migrations_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMigration000072_DerivedAutoBindingsUpAndDown(t *testing.T) {
	dsn := scratchDB(t)
	m := migrateAt(t, dsn)
	require.NoError(t, m.Migrate(71), "park at 71")

	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()

	const (
		user     = "72727272-0000-0000-0000-000000000001"
		ws       = "72727272-0000-0000-0000-0000000000a1"
		ruled    = "72727272-0000-0000-0000-0000000000b1"
		orphan   = "72727272-0000-0000-0000-0000000000b2"
		explicit = "72727272-0000-0000-0000-0000000000b3"
	)
	_, err = conn.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, role, status, active, created_at, updated_at)
		VALUES ($1, 'mig72', 'mig72@test.com', 'x', 'user', 'active', true, now(), now());
	`, user)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, `INSERT INTO workspaces (id, user_id, name, created_at, updated_at) VALUES ($1, $2, 'mig72', now(), now())`, ws, user)
	require.NoError(t, err)
	for _, id := range []string{ruled, orphan, explicit} {
		_, err = conn.Exec(ctx, `
			INSERT INTO mcp_servers (id, owner_type, owner_id, name, transport, url, command, args, ciphertext, key_version, version, enabled)
			VALUES ($1, 'admin', '_platform', $2, 'http', 'https://x.example.com', '', '[]'::jsonb, '\x00'::bytea, 1, 1, true)`,
			id, "srv-"+id[len(id)-2:])
		require.NoError(t, err)
	}
	_, err = conn.Exec(ctx, `INSERT INTO mcp_server_auto_apply (server_id, target_type, target_id) VALUES ($1, 'all', NULL)`, ruled)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, `
		INSERT INTO mcp_server_bindings (server_id, workspace_id, source_type) VALUES
		  ($1, $4, 'auto'), ($2, $4, 'auto'), ($3, $4, 'explicit')`, ruled, orphan, explicit, ws)
	require.NoError(t, err)

	bindings := func() map[string]string {
		rows, err := conn.Query(ctx, `SELECT server_id::text, source_type FROM mcp_server_bindings WHERE workspace_id = $1`, ws)
		require.NoError(t, err)
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var id, src string
			require.NoError(t, rows.Scan(&id, &src))
			out[id] = src
		}
		require.NoError(t, rows.Err())
		return out
	}
	tableExists := func() bool {
		var ok bool
		require.NoError(t, conn.QueryRow(ctx, `SELECT to_regclass('public.workspace_config_manifests') IS NOT NULL`).Scan(&ok))
		return ok
	}

	// UP.
	require.NoError(t, m.Migrate(72), "up to 72")
	assert.Equal(t, map[string]string{explicit: "explicit"}, bindings(), "stored auto rows are deleted; explicit kept")
	assert.True(t, tableExists())
	_, err = conn.Exec(ctx, `INSERT INTO workspace_config_manifests (workspace_id, rev, entries) VALUES ($1, 1, '[]')`, ws)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, `INSERT INTO workspace_config_manifests (workspace_id, rev, entries) VALUES ($1, 0, '[]')`, "72727272-0000-0000-0000-0000000000a2")
	assert.Error(t, err, "rev must be positive (and the workspace must exist)")

	// DOWN.
	require.NoError(t, m.Migrate(71), "down to 71")
	assert.False(t, tableExists())
	assert.Equal(t, map[string]string{ruled: "auto", explicit: "explicit"}, bindings(),
		"down re-materializes the rule-backed auto row only; the orphan stays gone; explicit stays explicit")
}
