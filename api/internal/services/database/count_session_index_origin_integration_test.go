// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// count_session_index_origin_integration_test.go — S8 of the session
// anti-entropy root cause (N7 / inventory-A G1, G2): the top-level
// quota counts the USER'S OWN sessions. Board workers are spawned
// parent-less and preserved routine sessions are top-level rows, so a
// parent-only WHERE let 50 retained workers plus every PreserveAlways
// routine session consume the user's 75. Born RED against the
// parent-only WHERE: it counts 3 + 50 + 10 + 2 + 1 = 66 here.

package database

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/testharness"
)

func TestIntegration_CountTopLevelSessions_ExcludesWorkerRoutineWorkflowOrigins(t *testing.T) {
	h := testharness.New(t)
	svc := &Service{DB: h.SQLDB()}
	ctx := h.NewContext()

	// session_origins.workspace_id FKs to workspaces (→ users).
	ws := uuid.New().String()
	user := "s8-quota-user"
	_, err := h.Pool().Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $2, $3, 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING`, user, user, user+"@example.com")
	require.NoError(t, err)
	_, err = h.Pool().Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1, $2, 's8-ws', 'default', now(), now())`, ws, user)
	require.NoError(t, err)
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = h.Pool().Exec(bg, `DELETE FROM session_origins WHERE workspace_id = $1`, ws)
		_, _ = h.Pool().Exec(bg, `DELETE FROM session_index WHERE workspace_id = $1`, ws)
		_, _ = h.Pool().Exec(bg, `DELETE FROM workspaces WHERE id = $1`, ws)
	})

	now := time.Now().UTC()
	seed := func(sid string, archived bool) {
		t.Helper()
		_, err := h.Pool().Exec(ctx, `
			INSERT INTO session_index (workspace_id, session_id, title, message_count, archived, created_at, updated_at)
			VALUES ($1, $2, 't', 3, $3, $4, $4)`, ws, sid, archived, now)
		require.NoError(t, err)
	}
	mark := func(sid, origin, kind string) {
		t.Helper()
		_, err := h.Pool().Exec(ctx, `
			INSERT INTO session_origins (session_id, workspace_id, origin, kind, title, created_at)
			VALUES ($1, $2, $3, $4, 't', now())`, sid, ws, origin, kind)
		require.NoError(t, err)
	}

	// The user's own sessions: two live, one archived (archived still
	// counts — the archive is a state, not a deletion), one with a
	// 'manual' origin mark (a user session that happens to be marked).
	seed("ses_user_1", false)
	seed("ses_user_2", false)
	seed("ses_user_arch", true)
	seed("ses_user_manual", false)
	mark("ses_user_manual", "manual", "session")
	const userOwn = 4

	// 50 retained workers (parent-less, origin=worker), one archived.
	for i := 0; i < 50; i++ {
		sid := fmt.Sprintf("ses_worker_%02d", i)
		seed(sid, i == 0)
		mark(sid, "worker", "session")
	}
	// 10 preserved routine sessions.
	for i := 0; i < 10; i++ {
		sid := fmt.Sprintf("ses_routine_%02d", i)
		seed(sid, false)
		mark(sid, "routine", "session")
	}
	// A routine carrier mid-delete and a workflow carrier: never user
	// sessions, whatever their kind.
	seed("ses_routine_carrier", false)
	mark("ses_routine_carrier", "routine", "carrier")
	seed("ses_workflow_carrier", false)
	mark("ses_workflow_carrier", "workflow", "carrier")

	n, err := svc.CountTopLevelSessions(ctx, ws)
	require.NoError(t, err)
	require.Equal(t, userOwn, n,
		"50 retained workers + 10 preserved routine sessions (+ carriers) must leave the top-level count at the user's own sessions")
}
