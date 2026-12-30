// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package app

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/orchestrator"
	"github.com/lenaxia/llmsafespaces/api/internal/testharness"
	apiwf "github.com/lenaxia/llmsafespaces/api/internal/workflows"
)

// TestTriggerGateDirectory — the production directory adapter against real
// persisted state: the pointer's unset/pending states read as "" (the
// temporary orchestrator_pending class), a gone workspace is the typed
// permanent ErrGateWorkspaceNotFound, a live pointer is its session id,
// and ResolveSession / IsTombstoned are workspace-scoped.
func TestTriggerGateDirectory(t *testing.T) {
	h := testharness.New(t)
	ctx := h.NewContext()
	ws := uuid.New().String()
	user := "gate-dir-" + ws[:8]
	_, err := h.Pool().Exec(ctx, `INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $2, $3, 'hash', true, 'user') ON CONFLICT (id) DO NOTHING`, user, user, user+"@example.com")
	require.NoError(t, err)
	_, err = h.Pool().Exec(ctx, `INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1, $2, 'gate-dir', 'default', now(), now())`, ws, user)
	require.NoError(t, err)
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = h.Pool().Exec(bg, `DELETE FROM session_index WHERE workspace_id = $1`, ws)
		_, _ = h.Pool().Exec(bg, `DELETE FROM session_tombstones WHERE workspace_id = $1`, ws)
		_, _ = h.Pool().Exec(bg, `DELETE FROM workspaces WHERE id = $1`, ws)
	})
	_, err = h.Pool().Exec(ctx, `INSERT INTO session_index (workspace_id, session_id, short_id, title) VALUES ($1, 'ses_live', 'brave-otter', 't')`, ws)
	require.NoError(t, err)
	_, err = h.Pool().Exec(ctx, `INSERT INTO session_tombstones (workspace_id, session_id) VALUES ($1, 'ses_dead')`, ws)
	require.NoError(t, err)

	store := &orchestrator.Store{DB: h.SQLDB()}
	dir := &triggerGateDirectory{store: store}

	id, err := dir.OrchestratorSessionID(ctx, ws)
	require.NoError(t, err)
	assert.Equal(t, "", id, "a pending pointer (the new-workspace default) is never a literal session id")

	_, err = h.Pool().Exec(ctx, `UPDATE workspaces SET orchestrator_session_id = NULL WHERE id = $1`, ws)
	require.NoError(t, err)
	id, err = dir.OrchestratorSessionID(ctx, ws)
	require.NoError(t, err)
	assert.Equal(t, "", id, "an unset pointer reads as pending")

	ok, _, err := store.CAS(ctx, ws, orchestrator.Unset, orchestrator.SessionPointer("ses_live"), "")
	require.NoError(t, err)
	require.True(t, ok)
	id, err = dir.OrchestratorSessionID(ctx, ws)
	require.NoError(t, err)
	assert.Equal(t, "ses_live", id)

	got, err := dir.ResolveSession(ctx, ws, "brave-otter")
	require.NoError(t, err)
	assert.Equal(t, "ses_live", got)
	got, err = dir.ResolveSession(ctx, uuid.New().String(), "brave-otter")
	require.NoError(t, err)
	assert.Equal(t, "", got, "never another workspace's session")

	tomb, err := dir.IsTombstoned(ctx, ws, "ses_dead")
	require.NoError(t, err)
	assert.True(t, tomb)
	tomb, err = dir.IsTombstoned(ctx, ws, "ses_live")
	require.NoError(t, err)
	assert.False(t, tomb)

	_, err = dir.OrchestratorSessionID(ctx, uuid.New().String())
	assert.True(t, errors.Is(err, apiwf.ErrGateWorkspaceNotFound), "a missing workspace is the typed permanent class, got %v", err)
	_, err = h.Pool().Exec(ctx, `UPDATE workspaces SET deleted_at = now() WHERE id = $1`, ws)
	require.NoError(t, err)
	_, err = dir.OrchestratorSessionID(ctx, ws)
	assert.True(t, errors.Is(err, apiwf.ErrGateWorkspaceNotFound), "a soft-deleted workspace is gone too, got %v", err)
}
