// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package workflows

// Coverage audit S11 (gap 10; TLA+ TriggerFiring AtMostOncePerSlot,
// NEG_NoRowLock): every API replica runs a Scheduler with no leader
// election, so two replicas tick against the same due cron trigger. The
// only thing that keeps one slot from firing twice is the claim's
// SELECT ... FOR UPDATE SKIP LOCKED in ClaimDueCronTriggers. This drives
// two REAL Schedulers, each on its own pgx pool (its own sessions, as two
// pods have), against the REAL store, and asserts exactly one fire and one
// run per due slot.
//
// The single-in-flight run index would mask a double claim at the run
// level (the second replica's CreateWorkflowRunWithFire hits the unique
// violation and logs a skipped already_running row instead). The assertion
// is therefore on the trigger_fires rows too: a double claim leaves a
// second row for the slot even when it mints no second run.

import (
	"context"
	"encoding/json"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

const cronReplicaIterations = 100

func cronReplicaPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres:testpass@localhost:5433/llmsafespaces_test?sslmode=disable"
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skipf("skipping PG integration test: %v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		pool.Close()
		t.Skipf("skipping PG integration test: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// seedCronWorkflowTrigger creates a user, a workspace, a workflow targeting
// it and an enabled cron trigger targeting the workflow. It returns the
// workflow and trigger ids.
func seedCronWorkflowTrigger(t *testing.T, ctx context.Context, pool *pgxpool.Pool, store *wf.Store) (string, string) {
	t.Helper()
	suffix := uuid.New().String()[:8]
	userID := "s11-cron-" + suffix
	_, err := pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $2, $3, 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING`, userID, userID, userID+"@example.com")
	require.NoError(t, err)
	wsID := uuid.New().String()
	_, err = pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1, $2, $3, 'default', now(), now())`, wsID, userID, "ws-"+suffix)
	require.NoError(t, err)

	now := time.Now().UTC()
	wfID := uuid.New().String()
	require.NoError(t, store.CreateWorkflow(ctx, &wf.WorkflowRow{
		ID: wfID, OwnerType: "user", OwnerID: userID,
		Name: "wf-" + suffix, Slug: "wf-" + suffix, SpecYAML: "x", SpecJSON: json.RawMessage(`{}`),
		TargetWorkspaceID: &wsID,
		Status:            "active", CreatedAt: now, UpdatedAt: now,
	}))
	trigID := uuid.New().String()
	past := now.Add(-time.Second)
	require.NoError(t, store.CreateTrigger(ctx, &wf.TriggerRow{
		ID: trigID, OwnerType: "user", OwnerID: userID,
		Name: "cron-" + suffix, Enabled: true, SourceType: "cron",
		SourceConfig: json.RawMessage(`{"expr":"* * * * *"}`), WorkflowID: &wfID,
		AutoDisableAfter: 1000, NextFireAt: &past, CreatedAt: now, UpdatedAt: now,
	}))
	bg := context.WithoutCancel(ctx)
	t.Cleanup(func() {
		_, _ = pool.Exec(bg, `DELETE FROM workflow_runs WHERE workflow_id = $1`, wfID)
		_, _ = pool.Exec(bg, `DELETE FROM trigger_fires WHERE trigger_id = $1`, trigID)
		_, _ = pool.Exec(bg, `DELETE FROM triggers WHERE id = $1`, trigID)
		_, _ = pool.Exec(bg, `DELETE FROM workflows WHERE id = $1`, wfID)
		_, _ = pool.Exec(bg, `DELETE FROM workspaces WHERE id = $1`, wsID)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = $1`, userID)
	})
	return wfID, trigID
}

func TestIntegration_CronClaim_TwoReplicasAtMostOncePerSlot(t *testing.T) {
	ctx := context.Background()
	admin := cronReplicaPool(t)
	adminStore := wf.NewStore(admin)
	wfID, trigID := seedCronWorkflowTrigger(t, ctx, admin, adminStore)

	// Two replicas: separate pools, so the two claims run on separate PG
	// sessions and genuinely race on the trigger row.
	replicas := make([]*Scheduler, 2)
	for i := range replicas {
		replicas[i] = &Scheduler{Store: wf.NewStore(cronReplicaPool(t)), Logger: noopLogger{}}
	}

	for iter := 0; iter < cronReplicaIterations; iter++ {
		// Make exactly one slot due: next_fire_at one second ago (inside
		// one tick interval, so it fires rather than taking the
		// missed-tick skip). The "* * * * *" advance moves it into the
		// next minute, so the slot cannot come due again this iteration.
		_, err := admin.Exec(ctx, `UPDATE triggers SET next_fire_at = now() - interval '1 second' WHERE id = $1`, trigID)
		require.NoError(t, err)
		var firesBefore int
		require.NoError(t, admin.QueryRow(ctx, `SELECT count(*) FROM trigger_fires WHERE trigger_id = $1`, trigID).Scan(&firesBefore))

		start := make(chan struct{})
		var wg sync.WaitGroup
		for _, s := range replicas {
			wg.Add(1)
			go func(s *Scheduler) {
				defer wg.Done()
				<-start
				s.tick(ctx, noopLogger{}, 50)
			}(s)
		}
		close(start)
		wg.Wait()

		var fires, fired int
		require.NoError(t, admin.QueryRow(ctx, `
			SELECT count(*), count(*) FILTER (WHERE status = 'fired')
			FROM trigger_fires WHERE trigger_id = $1`, trigID).Scan(&fires, &fired))
		newFires := fires - firesBefore
		var inFlight []string
		rows, err := admin.Query(ctx, `SELECT id FROM workflow_runs WHERE workflow_id = $1 AND status IN ('queued','running')`, wfID)
		require.NoError(t, err)
		for rows.Next() {
			var id string
			require.NoError(t, rows.Scan(&id))
			inFlight = append(inFlight, id)
		}
		rows.Close()
		require.NoError(t, rows.Err())

		require.Equalf(t, 1, newFires,
			"iteration %d: the due slot must produce exactly one trigger_fires row across two replicas, got %d (a second row means both replicas claimed the slot)", iter, newFires)
		require.Lenf(t, inFlight, 1, "iteration %d: the due slot must mint exactly one run", iter)
		require.Equalf(t, iter+1, fired, "iteration %d: one fired row per slot so far", iter)

		// Finish the run so the single-in-flight index does not gate the
		// next slot (it would turn a double claim into a skip, not a run).
		require.NoError(t, adminStore.UpdateWorkflowRunStatus(ctx, inFlight[0], "succeeded", nil, nil, nil))
	}

	var runs int
	require.NoError(t, admin.QueryRow(ctx, `SELECT count(*) FROM workflow_runs WHERE workflow_id = $1`, wfID).Scan(&runs))
	require.Equal(t, cronReplicaIterations, runs, "exactly one run per due slot over all iterations")
}
