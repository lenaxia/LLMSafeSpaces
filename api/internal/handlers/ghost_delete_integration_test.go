// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package handlers

// ghost_delete_integration_test.go — tsk-lacy-henna-squeals over
// Postgres: deleting a ghost row (a history-bearing session_index row
// whose session the harness answers not-found for) through the REAL
// session index service and SQL tombstones it and removes the row, and
// neither the late writers nor the next reconcile pass re-mint it. An
// indeterminate harness answer leaves the row and writes no tombstone.

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/database"
	"github.com/lenaxia/llmsafespaces/api/internal/services/sessionindex"
	"github.com/lenaxia/llmsafespaces/api/internal/testharness"
	agent "github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

func ghostDeleteFixture(t *testing.T) (*testharness.Harness, context.Context, string, *sessionindex.Service) {
	t.Helper()
	th := testharness.New(t)
	ctx := th.NewContext()
	ws := "ws-ghostdel-" + th.ID()
	t.Cleanup(func() {
		_, _ = th.Pool().Exec(context.Background(), `DELETE FROM session_index WHERE workspace_id = $1`, ws)
		_, _ = th.Pool().Exec(context.Background(), `DELETE FROM session_tombstones WHERE workspace_id = $1`, ws)
	})
	old := time.Now().Add(-48 * time.Hour).UTC()
	for sid, count := range map[string]int{"ses_live": 5, ghostID: 40} {
		_, err := th.Pool().Exec(ctx, `
			INSERT INTO session_index (workspace_id, session_id, title, message_count, created_at, updated_at)
			VALUES ($1, $2, $2, $3, $4, $4)`, ws, sid, count, old)
		require.NoError(t, err)
	}
	return th, ctx, ws, sessionindex.New(&database.Service{DB: th.SQLDB()}, nil)
}

func pgHasRow(t *testing.T, th *testharness.Harness, ctx context.Context, table, ws, sid string) bool {
	t.Helper()
	var n int
	require.NoError(t, th.Pool().QueryRow(ctx,
		`SELECT count(*) FROM `+table+` WHERE workspace_id = $1 AND session_id = $2`, ws, sid).Scan(&n))
	return n > 0
}

func TestIntegrationGhostDelete_TombstonesAndNeverReMints(t *testing.T) {
	th, ctx, ws, idx := ghostDeleteFixture(t)
	h, _ := reconcileTestHandler(t, map[string]bool{"ses_live": true}, nil)
	h.sessionIndex = idx
	ma := h.adapter.(*mockAdapter)
	ma.deleteSessionFn = func(_ context.Context, _, _, id string) error {
		return &agent.SessionNotFoundError{Err: errors.New("DELETE /api/session/" + id + " (2.x) returned 404")}
	}

	w := ghostDeleteRequest(h, ws, ghostID)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	require.True(t, pgHasRow(t, th, ctx, "session_tombstones", ws, ghostID), "the durable tombstone is written")
	require.False(t, pgHasRow(t, th, ctx, "session_index", ws, ghostID), "the index row is gone")
	require.True(t, pgHasRow(t, th, ctx, "session_index", ws, "ses_live"), "the live row is untouched")

	// Late writers and the next passes never bring it back.
	_, err := idx.Create(ctx, ws, ghostID, types.SessionBirth{Evidence: types.SessionEvidenceCreated, Harness: "opencode"})
	require.ErrorIs(t, err, types.ErrSessionTombstoned, "a late Create is refused")
	require.Empty(t, idx.Observe(ctx, ws, ghostID), "a late Observe mints nothing")
	_ = idx.UpsertTitle(ctx, ws, ghostID, "late title")
	runReconcile(t, h, ws)
	runReconcile(t, h, ws)
	require.False(t, pgHasRow(t, th, ctx, "session_index", ws, ghostID), "not re-minted")
	n, err := idx.CountTopLevelSessions(ctx, ws)
	require.NoError(t, err)
	require.Equal(t, 1, n, "the quota counts only the live session")
}

func TestIntegrationGhostDelete_IndeterminateLeavesRow(t *testing.T) {
	th, ctx, ws, idx := ghostDeleteFixture(t)
	h, _ := reconcileTestHandler(t, map[string]bool{"ses_live": true}, nil)
	h.sessionIndex = idx
	h.adapter.(*mockAdapter).deleteSessionFn = func(context.Context, string, string, string) error {
		return errors.New("DELETE /api/session/x (2.x) returned 503: upstream")
	}

	w := ghostDeleteRequest(h, ws, ghostID)
	require.Equal(t, http.StatusBadGateway, w.Code)
	require.False(t, pgHasRow(t, th, ctx, "session_tombstones", ws, ghostID), "no tombstone on an indeterminate answer")
	require.True(t, pgHasRow(t, th, ctx, "session_index", ws, ghostID), "the row stays")
}
