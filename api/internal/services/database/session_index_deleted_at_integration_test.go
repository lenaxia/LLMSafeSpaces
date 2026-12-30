// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

// #1882 / S4: the delete marks' SEMANTICS against real Postgres — the
// sqlmock pins assert the SQL text, this suite asserts the S4 recursive
// tombstone (session + descendants, rows removed, idempotent re-delete)
// and the ListSessionIndex death filter the sidebar's read path still
// depends on for pre-S4 death-marked rows.

import (
	"context"
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/testharness"
)

func seedDeletedAtTree(t *testing.T, h *testharness.Harness) {
	t.Helper()
	pool := h.Pool()
	_, _ = pool.Exec(context.Background(), "DELETE FROM session_index WHERE workspace_id = $1", "int-ws-delmark")
	_, err := pool.Exec(context.Background(), `
		INSERT INTO session_index (workspace_id, session_id, title) VALUES
		('int-ws-delmark', 'ses_live', 'Live'),
		('int-ws-delmark', 'ses_ghost_parent', 'Ghost parent'),
		('int-ws-delmark', 'ses_ghost_child', 'Ghost child'),
		('int-ws-delmark', 'ses_ghost_grandchild', 'Ghost grandchild')
	`)
	require.NoError(t, err, "seed rows")
	_, err = pool.Exec(context.Background(), `
		UPDATE session_index SET parent_session_id = 'ses_ghost_parent'
		WHERE workspace_id = 'int-ws-delmark' AND session_id = 'ses_ghost_child'
	`)
	require.NoError(t, err, "link child")
	_, err = pool.Exec(context.Background(), `
		UPDATE session_index SET parent_session_id = 'ses_ghost_child'
		WHERE workspace_id = 'int-ws-delmark' AND session_id = 'ses_ghost_grandchild'
	`)
	require.NoError(t, err, "link grandchild")
}

// stampDeathMark writes a pre-S4 #1882 death mark directly (the method
// that wrote it is gone; rows marked before S4 can still linger).
func stampDeathMark(t *testing.T, h *testharness.Harness, ws, sessionID string) {
	t.Helper()
	_, err := h.Pool().Exec(context.Background(),
		`UPDATE session_index SET deleted_at = NOW() WHERE workspace_id = $1 AND session_id = $2`, ws, sessionID)
	require.NoError(t, err)
}

// TestIntegration_ListSessionIndex_FiltersDeathMarkedRows: the
// sidebar's read path returns nothing for a deleted session even when
// its row lingers — the simulated-residue pin against real Postgres.
func TestIntegration_ListSessionIndex_FiltersDeathMarkedRows(t *testing.T) {
	h := testharness.New(t)
	defer h.Close()
	seedDeletedAtTree(t, h)
	ctx := h.NewContext()

	for _, id := range []string{"ses_ghost_parent", "ses_ghost_child", "ses_ghost_grandchild"} {
		stampDeathMark(t, h, "int-ws-delmark", id)
	}

	svc := &Service{DB: h.SQLDB()}
	items, err := svc.ListSessionIndex(ctx, "int-ws-delmark")
	require.NoError(t, err)
	require.Len(t, items, 1, "only the live row renders — the lingering death-marked tree is filtered")
	assert.Equal(t, "ses_live", items[0].InternalID)
}

// TestIntegration_TombstoneSessionTree_TombstonesAndRemovesTree: the S4
// commit point tombstones the session AND its recursive descendants and
// removes their rows; the unrelated live row is untouched. A second call
// is idempotent (the original tombstone time survives).
func TestIntegration_TombstoneSessionTree_TombstonesAndRemovesTree(t *testing.T) {
	h := testharness.New(t)
	defer h.Close()
	seedDeletedAtTree(t, h)
	pool := h.Pool()
	ctx := h.NewContext()
	_, _ = pool.Exec(ctx, "DELETE FROM session_tombstones WHERE workspace_id = $1", "int-ws-delmark")

	svc := &Service{DB: h.SQLDB()}
	ids, err := svc.TombstoneSessionTree(ctx, "int-ws-delmark", "ses_ghost_parent")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"ses_ghost_parent", "ses_ghost_child", "ses_ghost_grandchild"}, ids)

	var rows, tombs int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM session_index WHERE workspace_id = $1`, "int-ws-delmark").Scan(&rows))
	assert.Equal(t, 1, rows, "only the live row remains")
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM session_tombstones WHERE workspace_id = $1`, "int-ws-delmark").Scan(&tombs))
	assert.Equal(t, 3, tombs, "parent + child + grandchild tombstoned")

	var first sql.NullTime
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT deleted_at FROM session_tombstones WHERE workspace_id = $1 AND session_id = 'ses_ghost_parent'`,
		"int-ws-delmark").Scan(&first))
	ids, err = svc.TombstoneSessionTree(ctx, "int-ws-delmark", "ses_ghost_parent")
	require.NoError(t, err)
	assert.Equal(t, []string{"ses_ghost_parent"}, ids, "a re-delete tombstones the (rowless) root only")
	var second sql.NullTime
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT deleted_at FROM session_tombstones WHERE workspace_id = $1 AND session_id = 'ses_ghost_parent'`,
		"int-ws-delmark").Scan(&second))
	assert.Equal(t, first.Time, second.Time, "the second delete is a no-op on the tombstone")
}
