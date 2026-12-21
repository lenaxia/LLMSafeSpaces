// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board

// quota_evict_internal_test.go — the quota arm's INTERNAL pins (the
// reviewer's test-integrity findings: the pending_input-last ordering
// and the >10 burst bound). The arm driven DIRECTLY (rcQuotaEvictions
// in isolation — the sweep's other arms would re-stage/re-claim the
// evicted rows mid-pass, racing the assertions). The harness: the
// pool + the minimal cfg (the cap dialed per pin).

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

// seedQuotaWorld inserts the pin's workspace + project + epic rows
// (the reconciler's internal harness — the board suite's seeds are
// suite-scoped). Returns the workspace id.
func seedQuotaWorld(svc *Service, t *testing.T) string {
	ctx := context.Background()
	wsID := fmt.Sprintf("aaaa1111-2222-3333-4444-%012d", time.Now().UnixNano()%1000000000000)
	_, err := svc.q().Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $1, 'quota-pin@example.com', 'hash', true, 'user') ON CONFLICT (id) DO NOTHING`,
		"quota-pin-user")
	require.NoError(t, err)
	_, err = svc.q().Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace)
		VALUES ($1::uuid, 'quota-pin-user', 'quota-pin-ws', 'default')`, wsID)
	require.NoError(t, err)
	var projID string
	err = svc.q().QueryRow(ctx, `
		INSERT INTO projects (id, user_id, name, target_workspace_id, status, short_id)
		VALUES (gen_random_uuid(), 'quota-pin-user', 'quota-pin-proj', $1::uuid, 'active', 'prj-' || substr(md5(random()::text), 1, 8))
		RETURNING id`, wsID).Scan(&projID)
	require.NoError(t, err)
	_, err = svc.q().Exec(ctx, `
		INSERT INTO epics (id, project_id, title, short_id, project_name, status, quantum, deficit)
		VALUES (gen_random_uuid(), $1, 'quota-pin-epic', 'epc-' || substr(md5(random()::text), 1, 8), 'quota-pin-proj', 'active', 128, 0)`, projID)
	require.NoError(t, err)
	return wsID
}

// seedQuotaClaim inserts one claimed worker row DIRECTLY (the SQL
// stamps bypass claimOnce's dispatch eviction — the drift arises from
// the cap LOWERED after the claims, the reconciliation's own
// scenario). The stage_entered_at staggered oldest-first (the
// eviction's ORDER BY).
func seedQuotaClaim(svc *Service, t *testing.T, epicID, wsID, worker string, ageMins int) string {
	var taskID string
	err := svc.q().QueryRow(context.Background(), `
		INSERT INTO tasks (id, epic_id, project_id, title, short_id, project_name, epic_name, description, kind, stage, stage_entered_at,
			claim_token, assignee_session, lease_expires_at, acceptance_criteria)
		VALUES (gen_random_uuid(), $1, (SELECT project_id FROM epics WHERE id = $1), $2, 'tsk-' || substr(md5(random()::text), 1, 8), 'quota-pin-proj', 'quota-pin-epic', 'seeded charter', 'story',
			'in_progress', now() - make_interval(mins=>$3), $4, $5,
			now() + interval '1 hour', '[{"text":"c1","met":false}]'::jsonb)
		RETURNING id`,
		epicID, "quota-"+worker, ageMins,
		fmt.Sprintf("22222222-3333-4444-5555-%012d", ageMins), "sess-"+worker).Scan(&taskID)
	require.NoError(t, err)
	return taskID
}

// TestQuotaEvictionArm_PendingInputSurvives — the ordering pin: the
// owner question (pending_input) survives the eviction while a normal
// worker is evicted. A regression flipping the ORDER BY evicts the
// owner-question session FIRST (the owner's question lost) — ships
// green without this pin.
func TestQuotaEvictionArm_PendingInputSurvives(t *testing.T) {
	ctx := context.Background()
	svc := newQuotaPinService(t)
	ws := seedQuotaWorld(svc, t)
	var epicID string
	err := svc.q().QueryRow(ctx, `SELECT id FROM epics WHERE project_id IN (SELECT id FROM projects WHERE target_workspace_id = $1::uuid) LIMIT 1`, ws).Scan(&epicID)
	require.NoError(t, err)
	// The cap dialed to 2: three workers — two normal, one
	// mid-question (pending_input). ONE eviction: the pending_input
	// row evicted LAST (a normal worker evicted).
	svc.cfg.WorkerCap = 2

	var normalA, normalB, pending string
	for i, name := range []string{"norm-a", "norm-b", "asker"} {
		tid := seedQuotaClaim(svc, t, epicID, ws, name, 10-i)
		switch name {
		case "norm-a":
			normalA = tid
		case "norm-b":
			normalB = tid
		case "asker":
			pending = tid
			_, err := svc.q().Exec(ctx,
				`UPDATE tasks SET pending_input = true, pending_origin = 'worker', wait_on = 'user', wait_reason = 'needs a decision' WHERE id = $1`, tid)
			require.NoError(t, err)
		}
		_ = i
	}
	n, err := svc.WorkspaceFleetCount(ctx, ws)
	require.NoError(t, err)
	require.Equal(t, 3, n, "the fleet at the cap 2 is over by 1 (the drift)")

	applied, err := svc.rcQuotaEvictions(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, applied, "one eviction (the surplus)")

	var stage string
	var pendingInput bool
	err = svc.q().QueryRow(ctx, `
		SELECT stage, pending_input FROM tasks WHERE id = $1`, pending).Scan(&stage, &pendingInput)
	require.NoError(t, err)
	require.True(t, pendingInput && stage != "backlog",
		"the pending_input row SURVIVES the eviction (the owner question lost = the ordering regression)")

	// The eviction removes the SURPLUS (1): the OLDEST normal evicted,
	// the newer normal SURVIVES (the fleet back to the cap 2 — the
	// eviction never over-shoots past the cap).
	var stA, stB string
	err = svc.q().QueryRow(ctx, `SELECT stage FROM tasks WHERE id = $1`, normalA).Scan(&stA)
	require.NoError(t, err)
	require.Equal(t, "backlog", stA, "the OLDEST normal evicted (the surplus)")
	err = svc.q().QueryRow(ctx, `SELECT stage FROM tasks WHERE id = $1`, normalB).Scan(&stB)
	require.NoError(t, err)
	require.Equal(t, "in_progress", stB, "the newer normal SURVIVES (the eviction removes the surplus, never one past it)")

	// The fleet: back to the cap 2.
	n2, err2 := svc.WorkspaceFleetCount(ctx, ws)
	require.NoError(t, err2)
	require.Equal(t, 2, n2, "the fleet back to the cap (the surplus removed)")
}

// TestQuotaEvictionArm_BurstBound_TenPerPass — the burst bound's pin:
// surplus 30 → exactly 10 per pass, the next pass continues (the churn
// spread across sweeps — a wrong bound ships green: 30 in one pass, 3,
// or unbounded).
func TestQuotaEvictionArm_BurstBound_TenPerPass(t *testing.T) {
	ctx := context.Background()
	svc := newQuotaPinService(t)
	ws := seedQuotaWorld(svc, t)
	var epicID string
	err := svc.q().QueryRow(ctx, `SELECT id FROM epics WHERE project_id IN (SELECT id FROM projects WHERE target_workspace_id = $1::uuid) LIMIT 1`, ws).Scan(&epicID)
	require.NoError(t, err)
	svc.cfg.WorkerCap = 25

	for i := 0; i < 55; i++ {
		seedQuotaClaim(svc, t, epicID, ws, fmt.Sprintf("burst-%03d", i), 55-i)
	}
	n, err := svc.WorkspaceFleetCount(ctx, ws)
	require.NoError(t, err)
	require.Equal(t, 55, n, "30 over the 25 cap")

	applied, err := svc.rcQuotaEvictions(ctx)
	require.NoError(t, err)
	require.Equal(t, 10, applied, "the burst bound: exactly 10 per pass")

	n, err = svc.WorkspaceFleetCount(ctx, ws)
	require.NoError(t, err)
	require.Equal(t, 45, n, "the fleet after the burst")

	applied, err = svc.rcQuotaEvictions(ctx)
	require.NoError(t, err)
	require.Equal(t, 10, applied, "the next pass continues (the convergence is the contract)")

	n, err = svc.WorkspaceFleetCount(ctx, ws)
	require.NoError(t, err)
	require.Equal(t, 35, n, "the fleet after the second burst")
}

// seedQuotaWorkspace inserts the pin's workspace row (the reconciler's

// newQuotaPinPool constructs the pins' pool (the board suite's dsn
// pattern — the same DB the integration battery runs against).
func newQuotaPinPool(t *testing.T) *pgxpool.Pool {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres:testpass@localhost:5433/llmsafespaces_test?sslmode=disable"
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// newQuotaPinService constructs the minimal Service for the quota arm's
// internal pins (the pool from the testharness; the cfg dialed per pin).
func newQuotaPinService(t *testing.T) *Service {
	return NewService(newQuotaPinPool(t), EngineConfig{SweepInterval: time.Second})
}
