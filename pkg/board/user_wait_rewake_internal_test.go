// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// user_wait_rewake_internal_test.go — the standing user-wait's
// manager-lane re-delivery (the 2026-12-20 freeze class), BoardSuite
// pins (CI; PG suites skip locally). In-package because the sweep leg
// (userWaitRewakes) and the clock seam (userWaitRewakeNow) are
// unexported: the freeze's whole defect was SILENCE — the entry wake
// fired once on 12-20 and the row emitted nothing for five days while
// the human was absent — so these pins own the delivery rhythm: a
// standing declared wait re-wakes its subscribers per window bucket
// with the story identity, the declaring session, the wait's age, and
// the ask itself; the task row is never touched (notify-only, the exit
// stays the human's); a fresh ask under the floor stays silent; a
// coupling-staged park (the reserved-prefix reason, #2203) is out of
// scope; and the deterministic event id dedups concurrent replicas to
// one wake per window while the NEXT window re-wakes.

package board

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// seedRewakeTask rows the minimum board shape for one claimed
// in_progress story (the deterministic-uuid internal-test precedent).
func seedRewakeTask(ctx context.Context, t *testing.T, pool *pgxpool.Pool, shortID, assignee string) (taskID, projectID, epicID string) {
	t.Helper()
	const owner = "rewake-user"
	const wsID = "77777777-7777-4777-8777-777777777771"
	projectID = "77777777-7777-4777-8777-777777777772"
	epicID = "77777777-7777-4777-8777-777777777773"
	taskID = "77777777-7777-4777-8777-777777777774"

	_, err := pool.Exec(ctx, `TRUNCATE TABLE board_events, board_transitions, board_dependencies, board_sweeps, tasks, epics, projects, workspaces CASCADE`)
	require.NoError(t, err, "truncate")
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $1, 'rewake@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING`, owner)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1::uuid, $2, 'rewake-ws', 'default', now(), now())`, wsID, owner)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO projects (id, short_id, user_id, name, target_workspace_id, worker_slots, tags)
		VALUES ($1::uuid, 'prj-user-wait-rewake', $2, 'rewake-proj', $3::uuid, 2, '{}')`, projectID, owner, wsID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO epics (id, project_id, short_id, title, project_name, status)
		VALUES ($1::uuid, $2::uuid, 'epc-user-wait-rewake', 'rewake epic', 'rewake-proj', 'active')`, epicID, projectID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO tasks (id, project_id, epic_id, short_id, title, description, stage, kind,
		                   project_name, epic_name, tags, acceptance_criteria,
		                   assignee_session, claim_token, lease_expires_at, stage_entered_at)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4, 'standing wait pin', 'charter', 'in_progress', 'story',
		        'rewake-proj', 'rewake epic', '{}',
		        '[{"text":"c1"}]'::jsonb,
		        $5, gen_random_uuid(), now() + interval '10 minutes', now())`,
		taskID, projectID, epicID, shortID, assignee)
	require.NoError(t, err)
	return taskID, projectID, epicID
}

// declareUserWait rows the worker-declared waitOn='user' posture the
// verb writes (byte-identical flag-op enter, wait.go) — plus the age
// backdate the freeze class lived in. The tasks table carries a BEFORE
// UPDATE trigger stamping updated_at=now() on every write; the wait's
// AGE is this fixture's evidence, so the trigger steps aside for the
// backdate and returns (the suite is sequential; the trigger is back
// ON before the leg runs — the leg's own sweep-phases UPDATE rows and
// must see production stamping).
func declareUserWait(ctx context.Context, t *testing.T, pool *pgxpool.Pool, taskID, reason string, ageSeconds int) {
	t.Helper()
	_, err := pool.Exec(ctx, `ALTER TABLE tasks DISABLE TRIGGER trg_tasks_updated_at`)
	require.NoError(t, err)
	reenable := func() {
		_, err := pool.Exec(ctx, `ALTER TABLE tasks ENABLE TRIGGER trg_tasks_updated_at`)
		require.NoError(t, err)
	}
	_, err = pool.Exec(ctx, `
		UPDATE tasks SET pending_input=true, pending_origin='worker', wait_on='user', wait_reason=$2,
		       updated_at=now() - ($3 * interval '1 second')
		WHERE id=$1`, taskID, reason, ageSeconds)
	require.NoError(t, err)
	reenable()
	t.Cleanup(reenable)
}

// rewakePublisher collects the leg's post-commit publications (the
// delivery truth the counter must report).
func rewakePublisher(collected *[]Event) func(Event) {
	var mu sync.Mutex
	return func(evt Event) {
		mu.Lock()
		defer mu.Unlock()
		*collected = append(*collected, evt)
	}
}

// rewakeEventCount reads the audit trail's row count for the task.
func rewakeEventCount(ctx context.Context, t *testing.T, pool *pgxpool.Pool, taskID string) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM board_events WHERE item_id=$1 AND action=$2`,
		taskID, ActionUserWaitRewake).Scan(&n))
	return n
}

// rewakeLatestPayload unmarshals the newest re-wake event's payload.
func rewakeLatestPayload(ctx context.Context, t *testing.T, pool *pgxpool.Pool, taskID string) map[string]any {
	t.Helper()
	var blob []byte
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT payload FROM board_events WHERE item_id=$1 AND action=$2 ORDER BY created_at DESC LIMIT 1`,
		taskID, ActionUserWaitRewake).Scan(&blob))
	var p map[string]any
	require.NoError(t, json.Unmarshal(blob, &p))
	return p
}

// rewakeRawTask reads the row's notify-only posture (the untouched
// state the pin holds).
func rewakeRawTask(ctx context.Context, t *testing.T, pool *pgxpool.Pool, taskID string) (stage string, pending bool, attempts int, updatedAt time.Time) {
	t.Helper()
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT stage, pending_input, attempts, updated_at FROM tasks WHERE id=$1`, taskID).
		Scan(&stage, &pending, &attempts, &updatedAt))
	return
}

// rewakeSvc builds the leg's service with the publisher installed.
func rewakeSvc(pool *pgxpool.Pool, collected *[]Event) *Service {
	return NewService(pool, EngineConfig{
		AttemptsCap:             3,
		LeaseDuration:           10 * time.Minute,
		NudgeMeasureWindow:      300 * time.Millisecond,
		HeartbeatLapseThreshold: 90 * time.Minute,
	}, WithEventPublisher(rewakePublisher(collected)))
}

// TestUserWaitRewake_StandingDeclaredWaitRewakesFactsAndLeavesRowUntouched:
// the freeze's cure rides ONE committed board event per window — the
// story identity, the declaring session, the wait's age, the ask
// itself (the rendered detail) — and the task row is UNTOUCHED (the
// ladder stays frozen, the claim stays, no attempt burn, not even an
// updated_at bump: the age is the delivery's evidence).
func TestUserWaitRewake_StandingDeclaredWaitRewakesFactsAndLeavesRowUntouched(t *testing.T) {
	pool := wrapupReviewerPool(t)
	ctx := context.Background()
	taskID, projectID, _ := seedRewakeTask(ctx, t, pool, "tsk-standing-wait-pin", "ses-frozen-worker")
	declareUserWait(ctx, t, pool, taskID, "decide the rollout window", 45*60)

	var collected []Event
	svc := rewakeSvc(pool, &collected)
	beforeStage, beforePending, beforeAttempts, beforeUpdated := rewakeRawTask(ctx, t, pool, taskID)
	n, err := svc.userWaitRewakes(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "one standing wait, one published re-wake")
	assert.Len(t, collected, 1, "the recorded event rode the post-commit publish exactly once")
	assert.Equal(t, projectID, collected[0].ProjectID)

	p := rewakeLatestPayload(ctx, t, pool, taskID)
	assert.Equal(t, taskID, p["task_id"], "the story identity rides the payload")
	assert.Equal(t, "tsk-standing-wait-pin", p["short_id"], "the story's short id rides the payload")
	assert.Equal(t, "ses-frozen-worker", p["session_id"], "the declaring session rides the payload")
	assert.Equal(t, "decide the rollout window", p["wait_reason"], "the ask rides the payload")
	assert.Equal(t, "user", p["wait_on"])
	assert.Equal(t, "worker", p["origin"])
	assert.Equal(t, "notify_only", p["policy"], "no exit taken — the wait stands")
	age, ok := p["wait_age_seconds"].(float64)
	require.True(t, ok, "the wait's age rides the payload")
	assert.GreaterOrEqual(t, age, float64(45*60-5), "the age is the frozen wait's honest age")

	stage, pending, attempts, _ := rewakeRawTask(ctx, t, pool, taskID)
	assert.Equal(t, StageInProgress, stage, "no stage move — the re-wake is advisory")
	assert.True(t, pending, "the wait still stands")
	assert.Equal(t, beforeAttempts, attempts, "no attempt burn")
	_, _, _, afterUpdated := rewakeRawTask(ctx, t, pool, taskID)
	assert.Equal(t, beforeUpdated.UTC(), afterUpdated.UTC(), "updated_at untouched — the age stays honest")
	assert.Equal(t, beforeStage, stage)
	assert.Equal(t, beforePending, pending)
}

// TestUserWaitRewake_DedupOnePerWindowThenFreshWindowRewakes: the event
// id is deterministic per (task, claim, window bucket) — two sweeps
// inside one window dedup to ONE wake (the cross-replica posture), and
// the next window's sweep gets a fresh id and a fresh wake — a standing
// question re-delivers rather than going silent after the first ask.
func TestUserWaitRewake_DedupOnePerWindowThenFreshWindowRewakes(t *testing.T) {
	pool := wrapupReviewerPool(t)
	ctx := context.Background()
	taskID, _, _ := seedRewakeTask(ctx, t, pool, "tsk-standing-wait-dedup", "ses-frozen-worker")
	declareUserWait(ctx, t, pool, taskID, "awaiting the owner's call", 90*60)

	base := time.Date(2026, 12, 25, 3, 0, 0, 0, time.UTC)
	userWaitRewakeNow = func() time.Time { return base }
	t.Cleanup(func() { userWaitRewakeNow = time.Now })

	var collected []Event
	svc := rewakeSvc(pool, &collected)

	n, err := svc.userWaitRewakes(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "window one: the re-wake publishes")
	n, err = svc.userWaitRewakes(ctx)
	require.NoError(t, err)
	assert.Equal(t, 0, n, "same window: the dedup no-op publishes nothing")
	assert.Equal(t, 1, rewakeEventCount(ctx, t, pool, taskID), "one audit row per window")

	userWaitRewakeNow = func() time.Time { return base.Add(31 * time.Minute) }
	n, err = svc.userWaitRewakes(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "next window: a fresh wake — the standing question re-delivers")
	assert.Equal(t, 2, rewakeEventCount(ctx, t, pool, taskID), "two windows, two wakes")
	assert.Len(t, collected, 2, "the publish truth rides every real record only")
}

// TestUserWaitRewake_FreshWaitUnderTheFloorStaysSilent: a FRESH ask (age
// under the window) re-wakes nothing — the entry wake is its delivery;
// the re-wake rhythm exists for the ABSENT human, not the present one.
func TestUserWaitRewake_FreshWaitUnderTheFloorStaysSilent(t *testing.T) {
	pool := wrapupReviewerPool(t)
	ctx := context.Background()
	taskID, _, _ := seedRewakeTask(ctx, t, pool, "tsk-standing-wait-fresh", "ses-waiting-worker")
	declareUserWait(ctx, t, pool, taskID, "just asked", 5*60)

	var collected []Event
	svc := rewakeSvc(pool, &collected)
	n, err := svc.userWaitRewakes(ctx)
	require.NoError(t, err)
	assert.Equal(t, 0, n, "a fresh ask stays silent")
	assert.Empty(t, collected)
	assert.Equal(t, 0, rewakeEventCount(ctx, t, pool, taskID))
}

// TestUserWaitRewake_CouplingParkIsOutOfScope: the pendingCoupling owns
// its parks' lifecycle (the reserved-prefix reason, #2203 — a declared
// reason may never carry it) and the ask machinery runs its own rhythm;
// the freeze class that cannot self-heal is the worker-DECLARED wait.
// A coupling park (reason NULL pre-refresh, or prefix-carrying
// post-refresh) re-wakes nothing here.
func TestUserWaitRewake_CouplingParkIsOutOfScope(t *testing.T) {
	pool := wrapupReviewerPool(t)
	ctx := context.Background()

	// The fresh coupling park: the stage write's shape (wait_reason NULL).
	taskID, _, _ := seedRewakeTask(ctx, t, pool, "tsk-standing-wait-park", "ses-parked-worker")
	_, err := pool.Exec(ctx, `ALTER TABLE tasks DISABLE TRIGGER trg_tasks_updated_at`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		UPDATE tasks SET pending_input=true, pending_origin='worker', wait_on='user', wait_reason=NULL,
		       updated_at=now() - interval '2 hours' WHERE id=$1`, taskID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `ALTER TABLE tasks ENABLE TRIGGER trg_tasks_updated_at`)
	require.NoError(t, err)
	var collected []Event
	svc := rewakeSvc(pool, &collected)
	n, err := svc.userWaitRewakes(ctx)
	require.NoError(t, err)
	assert.Equal(t, 0, n, "a coupling park (NULL reason) is out of scope")

	// The refreshed coupling park: the composed reason carries the
	// coupling's reserved prefix.
	taskID2, _, _ := seedRewakeTask(ctx, t, pool, "tsk-standing-wait-couple", "ses-parked-worker-couple")
	declareUserWait(ctx, t, pool, taskID2,
		pendingWaitReasonPrefix+" an unanswered permission ask (waiting on a human)", 2*60*60)
	n, err = svc.userWaitRewakes(ctx)
	require.NoError(t, err)
	assert.Equal(t, 0, n, "a coupling park (reserved-prefix reason) is out of scope")
	assert.Empty(t, collected)
}

// TestUserWaitRewake_SweepCarriesTheCounter: the production path — the
// reconciler's Sweep calls the leg after the pending coupling and the
// result reports the publish truth.
func TestUserWaitRewake_SweepCarriesTheCounter(t *testing.T) {
	pool := wrapupReviewerPool(t)
	ctx := context.Background()
	taskID, _, _ := seedRewakeTask(ctx, t, pool, "tsk-standing-wait-sweep", "ses-frozen-worker")
	declareUserWait(ctx, t, pool, taskID, "the owner decides", 2*60*60)

	var collected []Event
	recon := NewReconciler(pool, EngineConfig{
		AttemptsCap:             3,
		LeaseDuration:           10 * time.Minute,
		NudgeMeasureWindow:      300 * time.Millisecond,
		HeartbeatLapseThreshold: 90 * time.Minute,
	})
	recon.SetEventPublisher(rewakePublisher(&collected))
	res, err := recon.Sweep(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, res.UserWaitRewakes, "the sweep's result carries the re-wake count")
	assert.Equal(t, 1, rewakeEventCount(ctx, t, pool, taskID))
	assert.Len(t, collected, 1, "the event rode the reconciler's post-commit publisher")
}
