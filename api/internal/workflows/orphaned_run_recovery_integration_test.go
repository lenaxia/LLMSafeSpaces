// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package workflows

// Latent defect L4 (coverage audit 01-matrix.md §7.1b): a workflow run is
// driven by an in-process goroutine of whichever API replica claimed it.
// When that replica dies mid-run — an OOM kill, or simply a rollout (the
// run's ctx is canceled, so failRun's own status write fails too) — the row
// stays `running` forever: nothing else ever moves a `running` run, the
// design's "on restart, running runs are marked failed (api_restart)"
// (design/stories/epic-64-triggers-workflows/README.md, edge case 11) was
// never implemented, and the single-in-flight unique index then rejects
// every new run of that workflow — cron fires record "already_running"
// skips indefinitely.

import (
	"context"
	"encoding/json"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/types"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

func orphanTestPool(t *testing.T) *pgxpool.Pool {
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

// blockingAgentd parks every node until its ctx ends — a long agent node
// that is still running when the replica goes away.
type blockingAgentd struct {
	once    sync.Once
	started chan struct{}
}

func (b *blockingAgentd) Execute(ctx context.Context, _, _ string, _ *NodeExecRequest) (*NodeExecResponse, error) {
	b.once.Do(func() { close(b.started) })
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestIntegration_OrphanedRunningRunIsRecovered(t *testing.T) {
	pool := orphanTestPool(t)
	store := wf.NewStore(pool)
	ctx := context.Background()

	userID := "orphan-user-" + uuid.New().String()[:8]
	_, err := pool.Exec(ctx, `INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $1, $2, 'x', true, 'user')`, userID, userID+"@test.invalid")
	require.NoError(t, err)
	wsID := uuid.New().String()
	_, err = pool.Exec(ctx, `INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1, $2, 'orphan-ws', 'default', now(), now())`, wsID, userID)
	require.NoError(t, err)
	wfID := uuid.New().String()
	now := time.Now()
	require.NoError(t, store.CreateWorkflow(ctx, &wf.WorkflowRow{
		ID: wfID, OwnerType: "user", OwnerID: userID, Name: "orphan", Slug: "orphan-" + wfID[:8],
		SpecYAML: "x", SpecJSON: linearSpec(), Status: "active", CreatedAt: now, UpdatedAt: now,
	}))
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM workflows WHERE id = $1`, wfID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM workspaces WHERE id = $1`, wsID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	runID := uuid.New().String()
	require.NoError(t, store.CreateWorkflowRun(ctx, &wf.WorkflowRunRow{
		ID: runID, WorkflowID: wfID, WorkspaceID: wsID, SpecSnapshot: linearSpec(),
		Input: json.RawMessage(`{}`), Status: types.RunStatusQueued, CreatedAt: now, UpdatedAt: now,
	}))

	// Replica A claims the run and is mid-node when it is terminated.
	agentdA := &blockingAgentd{started: make(chan struct{})}
	ctxA, stopA := context.WithCancel(ctx)
	recA := &Reconciler{Store: store, AgentdClient: agentdA, Activator: &mockActivator{}, Logger: noopLogger{}, TickInterval: 50 * time.Millisecond}
	doneA := make(chan struct{})
	go func() { _ = recA.Start(ctxA); close(doneA) }()
	select {
	case <-agentdA.started:
	case <-time.After(10 * time.Second):
		t.Fatal("replica A never started the run")
	}
	stopA()
	<-doneA
	time.Sleep(200 * time.Millisecond) // let A's run goroutine finish unwinding

	got, err := store.GetWorkflowRun(ctx, runID)
	require.NoError(t, err)
	require.Equal(t, types.RunStatusRunning, got.Status, "precondition: replica A's death leaves the run running")

	// Replica B keeps ticking. Its stale window is shrunk to 1s so the
	// test does not wait out the 5m default (updated_at is trigger-stamped
	// on every UPDATE, so it cannot be backdated).
	ctxB, stopB := context.WithCancel(ctx)
	defer stopB()
	recB := &Reconciler{Store: store, AgentdClient: &blockingAgentd{started: make(chan struct{})}, Activator: &mockActivator{}, Logger: noopLogger{},
		TickInterval: 50 * time.Millisecond, RunStaleAfter: time.Second}
	go func() { _ = recB.Start(ctxB) }()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if got, err = store.GetWorkflowRun(ctx, runID); err == nil && types.IsTerminalRunStatus(got.Status) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	require.NoError(t, err)
	assert.Equal(t, types.RunStatusFailed, got.Status, "an orphaned running run must be recovered to a terminal status")
	if assert.NotNil(t, got.ErrorCode) {
		assert.Equal(t, types.RunErrorCodeAPIRestart, *got.ErrorCode)
	}
	// And the workflow is no longer wedged behind it.
	inFlight, err := store.HasInFlightRun(ctx, wfID)
	require.NoError(t, err)
	assert.False(t, inFlight, "the orphan must not block the workflow's next run")
}
