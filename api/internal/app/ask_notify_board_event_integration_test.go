// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/asknotify"
	"github.com/lenaxia/llmsafespaces/api/internal/testharness"
)

// ask_notify_board_event_integration_test.go — #2152's loud-expiry
// board-event pin (the PG half; testharness skips without a DB): an
// undeliverable ask past TTL escalates onto the board of the task its
// session claims — one notify_undeliverable audit row (deterministic
// id: a replayed pass cannot double-write), carrying the ask and the
// channel ledger. This is the task-killing class the issue exists
// for: the board row a human scans names the worker whose question
// never reached anyone.

func askNotifyTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return testharness.New(t).Pool()
}

// askNotifyTestStore returns the asknotify store on the harness's
// Redis (one harness per test — pool and store share it).
func askNotifyTestStore(t *testing.T) (*pgxpool.Pool, *asknotify.Service) {
	t.Helper()
	h := testharness.New(t)
	return h.Pool(), asknotify.New(h.Redis())
}

func TestIntegration_AskNotify_BoardEventEscalation(t *testing.T) {
	pool, store := askNotifyTestStore(t)
	ctx := context.Background()

	owner := "user-asknotify-" + uuid.NewString()[:8]
	ws := uuid.NewString()
	project := uuid.NewString()
	epic := uuid.NewString()
	taskID := uuid.NewString()
	phrase := "phrase-" + uuid.NewString()[:8]
	harness := "ses-" + uuid.NewString()[:8]

	_, err := pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $1, $1 || '@example.test', 'h', true, 'user')`, owner)
	require.NoError(t, err, "users row (FK target)")
	_, err = pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1::uuid, $2, 'ws-2152', 'ns-2152', now(), now())`, ws, owner)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO projects (id, short_id, user_id, name, target_workspace_id, worker_slots, status, created_at, updated_at)
		VALUES ($1::uuid, $2, $3, 'p-2152', $4::uuid, 2, 'active', now(), now())`,
		project, "prj-"+uuid.NewString()[:8], owner, ws)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO epics (id, short_id, project_id, title, project_name, status)
		VALUES ($1::uuid, $2, $3::uuid, 'E-2152', 'p-2152', 'active')`,
		epic, "epc-"+uuid.NewString()[:8], project)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO tasks (id, short_id, project_id, epic_id, title, project_name, epic_name,
		                   stage, assignee_session, claim_token, lease_expires_at, pending_input)
		VALUES ($1::uuid, $2, $3::uuid, $4::uuid, 'ask-notify escalation pin', 'p-2152', 'E-2152',
		        'in_progress', $5, gen_random_uuid(), now() + interval '10 minutes', true)`,
		taskID, "tsk-"+uuid.NewString()[:8], project, epic, phrase)
	require.NoError(t, err, "the claimed, waiting-on-user task (the program's task-killing shape)")

	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = pool.Exec(cctx, `DELETE FROM tasks WHERE project_id=$1::uuid`, project)
		_, _ = pool.Exec(cctx, `DELETE FROM epics WHERE project_id=$1::uuid`, project)
		_, _ = pool.Exec(cctx, `DELETE FROM projects WHERE id=$1::uuid`, project)
		_, _ = pool.Exec(cctx, `DELETE FROM workspaces WHERE id=$1::uuid`, ws)
		_, _ = pool.Exec(cctx, `DELETE FROM users WHERE id=$1`, owner)
	})

	require.NotNil(t, store)
	rec := asknotify.Record{
		ID: "per_" + uuid.NewString()[:8], SessionID: harness,
		Kind: asknotify.KindPermission, Summary: "Run rm -rf on the prod volume?",
		Status: asknotify.StatusPending,
		// Past TTL, never acked (no tab ever confirmed) — the loud shape.
		CreatedAt: time.Now().UTC().Add(-asknotify.TTL - time.Minute),
	}
	created, err := store.Mint(ctx, ws, rec)
	require.NoError(t, err)
	require.True(t, created)

	esc := &fakeEscalator{}
	w := newAskNotifyWorker(askNotifyWorkerDeps{
		Store: store,
		Pool:  pool,
		Esc:   esc,
		// The phrase↔harness linkage the assignee match consults.
		PhraseFor: func(workspaceID, sessionID string) string {
			if sessionID == harness {
				return phrase
			}
			return sessionID
		},
	})
	w.expiryArm(ctx, ws, time.Now().UTC())

	// The board event: one notify_undeliverable audit row on the task
	// the ask's session claims.
	var n int
	err = pool.QueryRow(ctx, `
		SELECT count(*) FROM board_events
		WHERE project_id=$1::uuid AND item_id=$2::uuid AND action='notify_undeliverable'`,
		project, taskID).Scan(&n)
	require.NoError(t, err)
	require.Equal(t, 1, n, "the loud expiry writes exactly one board event on the claimed task")

	var payload string
	err = pool.QueryRow(ctx, `
		SELECT payload FROM board_events
		WHERE project_id=$1::uuid AND item_id=$2::uuid AND action='notify_undeliverable'`,
		project, taskID).Scan(&payload)
	require.NoError(t, err)
	require.Contains(t, payload, rec.ID, "the escalation names the ask")
	require.Contains(t, payload, harness, "the escalation names the session")

	// The D6 leg fired alongside (the always-on surfaces).
	require.Len(t, esc.calls, 1, "the session-alerts/SSE escalation fired once")

	// A replayed pass cannot double-escalate (the deterministic event id
	// + the store's terminal flip).
	w.expiryArm(ctx, ws, time.Now().UTC())
	err = pool.QueryRow(ctx, `
		SELECT count(*) FROM board_events
		WHERE project_id=$1::uuid AND item_id=$2::uuid AND action='notify_undeliverable'`,
		project, taskID).Scan(&n)
	require.NoError(t, err)
	require.Equal(t, 1, n, "the escalation is once per record (deduped)")
	require.Len(t, esc.calls, 1)
}
