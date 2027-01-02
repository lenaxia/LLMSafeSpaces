// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package app

// routine_session_quota_integration_test.go — S8 criteria 1 and 2
// end to end on real Postgres: the production store (the routine
// retention projection and re-verification), the production retainer,
// and the production top-level count (database.Service).
//
// A workspace holds 3 user sessions and 50 retained workers. An hourly
// PreserveAlways routine then fires for a week (168 fires — more than
// twice the 75). After every fire the on-preserve prune runs, as the
// scheduler's RetainPreserved hook does. The deleter stands in for the
// #1882 authorized delete's platform tail: it removes the index row and
// the origin mark.
//
// Expected: the preserved routine set never exceeds the routine cap
// (25); the top-level count stays at the user's 3 the whole week, so
// the 75 is never approached and creation is never refused.

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/database"
	"github.com/lenaxia/llmsafespaces/api/internal/testharness"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

func TestIntegration_HourlyPreserveAlwaysRoutineCannotExhaustTopLevelQuota(t *testing.T) {
	h := testharness.New(t)
	ctx := h.NewContext()
	pool := h.Pool()
	store := wf.NewStore(pool)
	counter := &database.Service{DB: h.SQLDB()}

	user := "s8-routine-quota-user"
	ws := uuid.New().String()
	_, err := pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $2, $3, 'hash', true, 'user') ON CONFLICT (id) DO NOTHING`,
		user, user, user+"@example.com")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1, $2, 's8-routine-ws', 'default', now(), now())`, ws, user)
	require.NoError(t, err)
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM session_origins WHERE workspace_id = $1`, ws)
		_, _ = pool.Exec(bg, `DELETE FROM session_index WHERE workspace_id = $1`, ws)
		_, _ = pool.Exec(bg, `DELETE FROM workspaces WHERE id = $1`, ws)
	})

	// Simulated clock: fire k happens at start + k hours; "now" is the
	// current fire, and rows are stamped relative to the REAL clock so
	// the retainer's real-clock grace floor sees the simulated ages.
	week := 7 * 24
	stamp := func(fireHour, nowHour int) time.Time {
		return time.Now().UTC().Add(-time.Duration(nowHour-fireHour) * time.Hour)
	}
	insert := func(sid string, at time.Time) {
		t.Helper()
		_, err := pool.Exec(ctx, `
			INSERT INTO session_index (workspace_id, session_id, title, message_count, created_at, updated_at, last_message_at)
			VALUES ($1, $2, 't', 2, $3, $3, $3)`, ws, sid, at)
		require.NoError(t, err)
	}
	mark := func(sid, origin string) {
		t.Helper()
		require.NoError(t, store.RecordSessionOrigin(ctx, &wf.SessionOriginRow{
			SessionID: sid, WorkspaceID: ws, Origin: origin, Kind: "session", Title: "t", CreatedAt: time.Now().UTC(),
		}))
	}

	for i := 0; i < 3; i++ {
		insert(fmt.Sprintf("ses_user_%d", i), time.Now().UTC().Add(-200*time.Hour))
	}
	for i := 0; i < 50; i++ {
		sid := fmt.Sprintf("ses_worker_%02d", i)
		insert(sid, time.Now().UTC().Add(-200*time.Hour))
		mark(sid, "worker")
	}

	deleted := 0
	retainer := newRoutineSessionRetainer(store, func(ctx context.Context, workspaceID, podIP, sessionID string) bool {
		// The #1882 platform tail: the row and the mark go.
		if _, err := pool.Exec(ctx, `DELETE FROM session_index WHERE workspace_id = $1 AND session_id = $2`, workspaceID, sessionID); err != nil {
			return false
		}
		if err := store.DeleteSessionOrigin(ctx, sessionID); err != nil {
			return false
		}
		deleted++
		return true
	}, 0, 0) // the production defaults: cap 25, grace 1h

	peak := 0
	for k := 0; k < week; k++ {
		// Re-stamp the surviving routine rows to the new "now" (the
		// simulated clock advanced one hour).
		_, err := pool.Exec(ctx, `
			UPDATE session_index SET updated_at = updated_at - interval '1 hour',
			                         last_message_at = last_message_at - interval '1 hour'
			WHERE workspace_id = $1 AND session_id LIKE 'ses_routine_%'`, ws)
		require.NoError(t, err)
		sid := fmt.Sprintf("ses_routine_%03d", k)
		insert(sid, stamp(k, k))
		mark(sid, "routine")

		retainer.prune(ctx, ws, "10.0.0.1", sid)

		c, err := store.CountSessionClasses(ctx, ws)
		require.NoError(t, err)
		if c.PreservedRoutines > peak {
			peak = c.PreservedRoutines
		}
		n, err := counter.CountTopLevelSessions(ctx, ws)
		require.NoError(t, err)
		require.Equal(t, 3, n, "fire %d: the top-level count must stay at the user's own 3 sessions", k)
	}

	c, err := store.CountSessionClasses(ctx, ws)
	require.NoError(t, err)
	require.LessOrEqual(t, peak, defaultRoutineSessionCap, "the preserved set never exceeds the routine cap")
	require.Equal(t, defaultRoutineSessionCap, c.PreservedRoutines, "a week of hourly fires settles at the cap")
	require.Equal(t, 50, c.RetainedWorkers, "the workers are untouched by the routine retainer")
	require.Equal(t, week-defaultRoutineSessionCap, deleted)

	var newestKept bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM session_index WHERE workspace_id = $1 AND session_id = $2)`,
		ws, fmt.Sprintf("ses_routine_%03d", week-1)).Scan(&newestKept))
	require.True(t, newestKept, "the newest fire's session survives")
}
