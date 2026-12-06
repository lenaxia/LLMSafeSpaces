// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// due_mark_2128_internal_test.go — the #2128 WHERE belt's primitive pin.
// In-package because applyRenewTx is unexported: within one sweep the
// decision-side fresh-due-mark arm routes fresh rows to the nudge arm
// long before the renew write (both read the same row under the same
// FOR UPDATE lock), so the belt's refusal — the write-time re-check of
// the same predicate, the house "no lookup-then-write authority"
// discipline — is only reachable by calling the primitive directly.
// The pin holds the belt for every FUTURE caller too: any renewal path
// that bypasses the decision arm still cannot erase a due-mark younger
// than the observation lag.
package board

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// seed2128Task rows the minimum board shape for one in_progress claim
// held by a known assignee: user → workspace → project → epic → task →
// minted claim (deterministic uuids, the wrapup-settle internal-test
// precedent).
func seed2128Task(ctx context.Context, t *testing.T, pool *pgxpool.Pool) (taskID, assignee string) {
	t.Helper()
	const owner = "due-2128-user"
	const wsID = "66666666-6666-4666-8666-666666666661"
	const projID = "66666666-6666-4666-8666-666666666662"
	const epicID = "66666666-6666-4666-8666-666666666663"
	taskID = "66666666-6666-4666-8666-666666666664"
	assignee = "ses_parked_2128"

	_, err := pool.Exec(ctx, `TRUNCATE TABLE board_events, board_transitions, board_dependencies, board_sweeps, tasks, epics, projects, workspaces CASCADE`)
	require.NoError(t, err, "truncate")
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $1, 'due2128@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING`, owner)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1::uuid, $2, 'due-2128-ws', 'default', now(), now())`, wsID, owner)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO projects (id, short_id, user_id, name, target_workspace_id, worker_slots, tags)
		VALUES ($1::uuid, 'prj-due-mark-guard-2128', $2, 'due-2128-proj', $3::uuid, 2, '{}')`, projID, owner, wsID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO epics (id, project_id, short_id, title, project_name, status)
		VALUES ($1::uuid, $2::uuid, 'epc-due-mark-guard-2128', 'due 2128 epic', 'due-2128-proj', 'active')`, epicID, projID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO tasks (id, project_id, epic_id, short_id, title, description, stage, kind,
		                   project_name, epic_name, tags, acceptance_criteria,
		                   assignee_session, claim_token, lease_expires_at, stage_entered_at)
		VALUES ($1::uuid, $2::uuid, $3::uuid, 'tsk-due-mark-guard-2128', 'belt pin', 'charter', 'in_progress', 'story',
		        'due-2128-proj', 'due 2128 epic', '{}',
		        '[{"text":"c1"}]'::jsonb,
		        $4, gen_random_uuid(), now() - interval '1 millisecond', now())`,
		taskID, projID, epicID, assignee)
	require.NoError(t, err)
	return taskID, assignee
}

// applyRenewFor builds the primitive's inputs: a victim carrying the
// row's live facts (the sweep's own scan shape) and a service armed
// with the requested lag.
func applyRenewFor(ctx context.Context, t *testing.T, pool *pgxpool.Pool, taskID string, lag time.Duration) (landed bool) {
	t.Helper()
	svc := NewService(pool, EngineConfig{
		AttemptsCap:             3,
		LeaseDuration:           10 * time.Minute,
		NudgeMeasureWindow:      300 * time.Millisecond,
		HeartbeatLapseThreshold: 90 * time.Minute,
		DueMarkObservationLag:   lag,
	})
	var v victim
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT t.id, t.project_id, COALESCE(t.lease_expires_at::text, 'null'), t.failure_count,
		   COALESCE(t.assignee_session,''), COALESCE(t.nudge_id,''), COALESCE(t.short_id,'')
		 FROM tasks t WHERE t.id=$1`, taskID).
		Scan(&v.id, &v.project, &v.episode, &v.failures, &v.assignee, &v.nudgeID, &v.shortID))

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	evt, landed, err := svc.applyRenewTx(ctx, tx, Actor{Kind: ActorSystem, Surface: SurfaceReconciler}, v,
		RenewSourceMovement, false, false, svc.Config().LeaseDuration)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	_ = evt // the audit row rides the caller's publish; this pin holds the write
	return landed
}

// TestPin_2128E_ApplyRenewTxBeltRefusesFreshDueMark — the WHERE belt,
// primitive-pinned: a fresh due-mark (age ≪ lag, sentinel-less) cannot
// be renewed through applyRenewTx at all (landed=false, the row's
// lease-due stamp untouched — nothing written, no event, no counter);
// the same row AGED past the lag renews (the belt passes); a row with
// a LIVE sentinel renews even fresh (the reaction/heartbeat arms'
// class — the belt exempts sentinel-carrying rows); and lag=0 leaves
// the write byte-identical to pre-#2128 (the disabled posture).
func TestPin_2128E_ApplyRenewTxBeltRefusesFreshDueMark(t *testing.T) {
	pool := wrapupReviewerPool(t)
	ctx := context.Background()

	const lag = 2 * time.Second

	t.Run("fresh due-mark is refused", func(t *testing.T) {
		taskID, _ := seed2128Task(ctx, t, pool)
		landed := applyRenewFor(ctx, t, pool, taskID, lag)
		assert.False(t, landed, "the belt refuses: a due-mark younger than the observation lag cannot be renewed")
		var due bool
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT lease_expires_at <= now() FROM tasks WHERE id=$1`, taskID).Scan(&due))
		assert.True(t, due, "the row stays lease-due — the fresh mark survives the renewal write")
	})

	t.Run("aged due-mark renews", func(t *testing.T) {
		taskID, _ := seed2128Task(ctx, t, pool)
		_, err := pool.Exec(ctx,
			`UPDATE tasks SET lease_expires_at = now() - interval '3 seconds' WHERE id=$1`, taskID)
		require.NoError(t, err)
		landed := applyRenewFor(ctx, t, pool, taskID, lag)
		assert.True(t, landed, "past the lag the belt passes — the ordinary movement renewal")
		var armed bool
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT lease_expires_at > now() FROM tasks WHERE id=$1`, taskID).Scan(&armed))
		assert.True(t, armed, "the lease was re-armed (+10m)")
	})

	t.Run("live sentinel is exempt", func(t *testing.T) {
		taskID, _ := seed2128Task(ctx, t, pool)
		// The nudge arm's shape: sentinel armed at the measure window's
		// start (nudged_at=now, lease=now()) — a reaction renewal of a
		// sentinel-carrying row is the arms' designed class, fresh or not.
		_, err := pool.Exec(ctx, `
			UPDATE tasks SET nudge_id='sentinel-live', nudged_at=now(), lease_expires_at=now() WHERE id=$1`, taskID)
		require.NoError(t, err)
		landed := applyRenewFor(ctx, t, pool, taskID, lag)
		assert.True(t, landed, "a sentinel-carrying row renews through the belt (the NOT(...) arm's nudge_id exemption)")
	})

	t.Run("lag zero is byte-identical to pre-fix", func(t *testing.T) {
		taskID, _ := seed2128Task(ctx, t, pool)
		landed := applyRenewFor(ctx, t, pool, taskID, 0)
		assert.True(t, landed, "guard disabled: the renewal lands exactly as pre-#2128")
		var armed bool
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT lease_expires_at > now() FROM tasks WHERE id=$1`, taskID).Scan(&armed))
		assert.True(t, armed)
	})
}
