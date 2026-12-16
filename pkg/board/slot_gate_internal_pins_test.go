// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// slot_gate_internal_pins_test.go — in-package because bounceTx is
// unexported: the terminal-row refusal (the 2026-12-14 dispatch-race
// finding's statement-level predicate) is only reachable by calling
// the primitive directly — every production caller (moveStageTx's
// bounce arm) holds the row lock having read in_review, so the
// predicate is lock-shielded there. The pin holds the mint's own
// contract for every FUTURE caller too: a done/failed row can never
// take the bounce re-claim, whatever the caller believed.
package board

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jackc/pgx/v5/pgxpool"
)

// seedTerminalBounceFixture rows the minimum board shape: one project
// (2 slots), one story. The task is left in `stage` with a claim shape
// the caller controls.
func seedTerminalBounceFixture(ctx context.Context, t *testing.T, pool *pgxpool.Pool, stage string) (svc *Service, taskID string) {
	t.Helper()
	const owner = "slot-gate-internal-user"
	const wsID = "77777777-7777-4777-8777-777777777771"
	const projID = "77777777-7777-4777-8777-777777777772"
	const epicID = "77777777-7777-4777-8777-777777777773"
	taskID = "77777777-7777-4777-8777-777777777774"

	_, err := pool.Exec(ctx, `TRUNCATE TABLE board_events, board_transitions, board_dependencies, board_sweeps, tasks, epics, projects, workspaces CASCADE`)
	require.NoError(t, err, "truncate")
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $1, 'slotgate-internal@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING`, owner)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1::uuid, $2, 'slot-gate-internal-ws', 'default', now(), now())`, wsID, owner)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO projects (id, short_id, user_id, name, target_workspace_id, worker_slots, tags)
		VALUES ($1::uuid, 'prj-slot-gate-internal', $2, 'slot-gate-internal-proj', $3::uuid, 2, '{}')`, projID, owner, wsID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO epics (id, project_id, short_id, title, project_name, status)
		VALUES ($1::uuid, $2::uuid, 'epc-slot-gate-internal', 'slot gate internal epic', 'slot-gate-internal-proj', 'active')`, epicID, projID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO tasks (id, project_id, epic_id, short_id, title, description, stage, kind,
		                   project_name, epic_name, tags, acceptance_criteria)
		VALUES ($1::uuid, $2::uuid, $3::uuid, 'tsk-slot-gate-internal', 'terminal mint pin', 'charter', $4, 'story',
		        'slot-gate-internal-proj', 'slot-gate-internal-proj', '{}',
		        '[{"text":"c1"}]'::jsonb)`,
		taskID, projID, epicID, stage)
	require.NoError(t, err)
	return NewService(pool, DefaultEngineConfig()), taskID
}

// TestSlotGate_BounceTxRefusesTerminalRowMint — the terminal-mint
// ruling's primitive pin: bounceTx's write carries its legal source
// stage (in_review). A done row (the dispatch raced the settlement —
// the 2026-12-14 finding) never mints a worker; the refusal is the
// loud GuardStage the caller's own guard would have raised, and the
// row keeps its terminal stage and zero claim.
func TestSlotGate_BounceTxRefusesTerminalRowMint(t *testing.T) {
	pool := integrationPool(t)
	ctx := context.Background()
	svc, taskID := seedTerminalBounceFixture(ctx, t, pool, StageDone)
	sys := Actor{Kind: ActorSystem, Surface: SurfaceReconciler}

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	_, _, err = svc.bounceTx(ctx, tx, taskID, "sess-dead-implementer", sys)
	require.Error(t, err, "a terminal row never mints a bounce re-claim")
	var guard *GuardError
	require.ErrorAs(t, err, &guard)
	assert.Equal(t, GuardStage, guard.Code, "the refusal names the stage guard")
	require.NoError(t, tx.Rollback(ctx))

	var stage string
	var token *string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT stage, claim_token FROM tasks WHERE id=$1`, taskID).Scan(&stage, &token))
	assert.Equal(t, StageDone, stage, "the row keeps its terminal stage")
	assert.Nil(t, token, "no claim rode the terminal row")
}

// TestSlotGate_BounceTxMintsFromInReview — the control: the legal
// source stage still mints exactly the #1959 shape (fresh token+lease,
// identity stamped in the mint, attempts untouched).
func TestSlotGate_BounceTxMintsFromInReview(t *testing.T) {
	pool := integrationPool(t)
	ctx := context.Background()
	svc, taskID := seedTerminalBounceFixture(ctx, t, pool, StageInReview)
	sys := Actor{Kind: ActorSystem, Surface: SurfaceReconciler}

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	stage, _, err := svc.bounceTx(ctx, tx, taskID, "sess-live-implementer", sys)
	require.NoError(t, err)
	assert.Equal(t, StageInProgress, stage)
	require.NoError(t, tx.Commit(ctx))

	var stageNow, token, assignee *string
	var lease *time.Time
	var attempts int
	var incr bool
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT stage, claim_token::text, assignee_session, lease_expires_at, attempts, claim_incremented_attempts
		FROM tasks WHERE id=$1`, taskID).Scan(&stageNow, &token, &assignee, &lease, &attempts, &incr))
	assert.Equal(t, StageInProgress, *stageNow)
	require.NotNil(t, token, "the re-claim mints a fresh token")
	require.NotNil(t, lease, "the re-claim arms a fresh lease")
	require.NotNil(t, assignee, "the identity is stamped IN the mint (never token-less)")
	assert.Equal(t, "sess-live-implementer", *assignee)
	assert.Equal(t, 0, attempts, "the throttle never rolls attempts")
	assert.False(t, incr, "the bounce mint leaves claim_incremented_attempts false")
}
