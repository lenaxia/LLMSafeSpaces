// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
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
		VALUES ($1, $1, $2, 'h', true, 'user')`, owner, owner+"@example.test")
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
		                   stage, assignee_session, claim_token, lease_expires_at, pending_input, pending_origin)
		VALUES ($1::uuid, $2, $3::uuid, $4::uuid, 'ask-notify escalation pin', 'p-2152', 'E-2152',
		        'in_progress', $5, gen_random_uuid(), now() + interval '10 minutes', true, 'worker')`,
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

// The rows.Err() pin (the #2152 review round-2 robustness finding,
// born red): pgx v5 surfaces mid-iteration failures ONLY through
// Rows.Err() — a connection failing mid-results reads as "the loop
// ended" (zero claimed tasks), which the unguarded code treated as
// "no board row needed" → bare return nil → the loud expiry logged
// board_event=written with no row written: the exact silent-drop
// shape the round-1 finding closed, reopened one level deeper. This
// pin cancels the escalation's context MID-ITERATION (a deadline
// calibrated to half of a measured full pass, so it lands inside the
// scan phase on any machine speed): the failure must Warn by name,
// tick the drop counter, and the escalation log must NOT claim the
// board-event leg was written — while the always-on surfaces still
// fire.
//
// The mid-iteration cut is deterministic by construction: the
// lookup's result set is made large (200k claimed tasks), so the scan
// phase is ~an order of magnitude longer than the query phase — a
// deadline at warm/2 lands inside the scan whether the host is fast
// or slow.
func TestIntegration_AskNotify_EscalateBoardEventRowsErr(t *testing.T) {
	pool, store := askNotifyTestStore(t)
	ctx := context.Background()

	owner := "user-asknotify-" + uuid.NewString()[:8]
	ws := uuid.NewString()
	project := uuid.NewString()
	epic := uuid.NewString()
	phrase := "phrase-" + uuid.NewString()[:8]
	harness := "ses-" + uuid.NewString()[:8]

	_, err := pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $1, $2, 'h', true, 'user')`, owner, owner+"@example.test")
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
	// One INSERT…SELECT: 200k claimed tasks for the phrase (the scan's
	// runway — deterministic ids, no per-row uuid generation).
	_, err = pool.Exec(ctx, `
		INSERT INTO tasks (id, short_id, project_id, epic_id, title, project_name, epic_name,
		                   stage, assignee_session, claim_token, lease_expires_at, pending_input, pending_origin)
		SELECT ('00000000-0000-0000-0000-' || lpad(g::text, 12, '0'))::uuid,
		       'tsk-' || lpad(g::text, 8, '0'),
		       $1::uuid, $2::uuid, 'rows-err pin', 'p-2152', 'E-2152',
		       'in_progress', $3, ('00000000-0000-0001-0000-' || lpad(g::text, 12, '0'))::uuid,
		       now() + interval '10 minutes', true, 'worker'
		FROM generate_series(1, 200000) g`, project, epic, phrase)
	require.NoError(t, err, "the 200k-row claimed-task set (the scan's runway)")

	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = pool.Exec(cctx, `DELETE FROM tasks WHERE project_id=$1::uuid`, project)
		_, _ = pool.Exec(cctx, `DELETE FROM epics WHERE project_id=$1::uuid`, project)
		_, _ = pool.Exec(cctx, `DELETE FROM projects WHERE id=$1::uuid`, project)
		_, _ = pool.Exec(cctx, `DELETE FROM workspaces WHERE id=$1::uuid`, ws)
		_, _ = pool.Exec(cctx, `DELETE FROM users WHERE id=$1`, owner)
	})

	rec := asknotify.Record{
		ID: "per_" + uuid.NewString()[:8], SessionID: harness,
		Kind: asknotify.KindPermission, Summary: "Run rm -rf on the prod volume?",
		Status: asknotify.StatusPending,
		// Past TTL, never acked — the loud shape.
		CreatedAt: time.Now().UTC().Add(-asknotify.TTL - time.Minute),
	}
	created, err := store.Mint(ctx, ws, rec)
	require.NoError(t, err)
	require.True(t, created)

	// Calibrate: one FULL pass of the escalation's own task lookup (the
	// same SQL, same pool, same parameters) measures the scan's
	// duration on THIS machine — the pin's deadline lands at half of
	// it, inside the scan phase.
	warmStart := time.Now()
	warmRows, err := pool.Query(ctx, `
		SELECT t.id, t.project_id FROM tasks t
		JOIN projects p ON p.id = t.project_id
		WHERE p.target_workspace_id = $1::uuid
		  AND t.assignee_session = ANY($2)`, ws, []string{harness, phrase})
	require.NoError(t, err)
	warm := 0
	for warmRows.Next() {
		warm++
	}
	require.NoError(t, warmRows.Err())
	warmRows.Close()
	passTime := time.Since(warmStart)
	require.Equal(t, 200000, warm, "the calibration pass reads the full claimed set")
	require.Greater(t, passTime, 5*time.Millisecond, "the scan phase must be measurable (the runway exists)")

	esc := &fakeEscalator{}
	lg := &recordingLogger{}
	w := newAskNotifyWorker(askNotifyWorkerDeps{
		Store: store,
		Pool:  pool,
		Esc:   esc,
		PhraseFor: func(workspaceID, sessionID string) string {
			if sessionID == harness {
				return phrase
			}
			return sessionID
		},
		Logger: lg,
	})
	before := askNotifyEscalationBoardFailures.Value()

	// THE PIN: the escalation's context dies mid-iteration (the
	// deadline is inside the scan phase by calibration).
	pinCtx, cancel := context.WithTimeout(ctx, passTime/2)
	defer cancel()
	w.expiryArm(pinCtx, ws, time.Now().UTC())

	assert.GreaterOrEqual(t, lg.warnsContaining("task rows"), 1,
		"the rows-iterator terminal error is surfaced by name — never misread as zero claimed tasks")
	assert.GreaterOrEqual(t, lg.warnsContaining("DROPPED its board-event leg"), 1,
		"the dropped board-event row is Warned (the audit row is never retried)")
	assert.Equal(t, int64(1), askNotifyEscalationBoardFailures.Value()-before,
		"the mid-iteration drop is countable on /debug/vars")
	assert.GreaterOrEqual(t, lg.warnsContaining("failed: board-event escalation"), 1,
		"the escalation log names the board-event leg's outcome — it does NOT claim board_event=written")
	var n int
	err = pool.QueryRow(ctx, `
		SELECT count(*) FROM board_events
		WHERE project_id=$1::uuid AND action='notify_undeliverable'`, project).Scan(&n)
	require.NoError(t, err)
	assert.Zero(t, n, "no board event was written for a lookup that failed mid-iteration")
	require.Len(t, esc.calls, 1,
		"the SSE/session-alerts escalation surfaces still fire — a failed leg degrades, never drops the escalation")

	// The record itself terminalized loudly (the expiry flip ran before
	// the failing lookup).
	got, err := store.List(ctx, ws)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, asknotify.StatusExpired, got[0].Status)
	assert.True(t, got[0].Escalated)
}
