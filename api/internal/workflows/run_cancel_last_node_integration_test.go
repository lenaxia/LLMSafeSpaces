// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package workflows

// Coverage audit S11 / finding L1 (TLA+ TriggerFiring TerminalAbsorbing,
// NEG_RunUnguarded), end to end: the REAL reconciler executes a two-node
// run against the REAL store; while the LAST node is in flight the cancel
// API commits `canceled` (its write, through the same store verb). The
// node then returns. The run must stay canceled, keep no output, and the
// late outcome's side effects (the fire mirror, the trigger's failure
// breaker) must not run. Pre-#2587 the success write overwrote the cancel
// (`WHERE id = $1`), and a late node failure charged the breaker.

import (
	"context"
	"encoding/json"
	"errors"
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

func cancelTestPool(t *testing.T) *pgxpool.Pool {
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

// lastNodeGate runs every node but `end` at once; `end` signals that it
// started and then waits for release, returning success or failure.
type lastNodeGate struct {
	once     sync.Once
	started  chan struct{}
	release  chan struct{}
	failLast bool
}

func (g *lastNodeGate) Execute(ctx context.Context, _, _ string, req *NodeExecRequest) (*NodeExecResponse, error) {
	if req.NodeID != "end" {
		return &NodeExecResponse{Output: json.RawMessage(`{"x":1}`)}, nil
	}
	g.once.Do(func() { close(g.started) })
	select {
	case <-g.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if g.failLast {
		return nil, errors.New("late node failure")
	}
	return &NodeExecResponse{Output: json.RawMessage(`{"result":"late"}`)}, nil
}

func TestIntegration_RunCanceledDuringLastNode_StaysCanceled(t *testing.T) {
	pool := cancelTestPool(t)
	store := wf.NewStore(pool)

	for _, failLast := range []bool{false, true} {
		name := "lastNodeSucceeds"
		if failLast {
			name = "lastNodeFails"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			suffix := uuid.New().String()[:8]
			userID := "s11-cancel-" + suffix
			_, err := pool.Exec(ctx, `INSERT INTO users (id, username, email, password_hash, active, role)
				VALUES ($1, $2, $3, 'x', true, 'user')`, userID, userID, userID+"@test.invalid")
			require.NoError(t, err)
			wsID := uuid.New().String()
			_, err = pool.Exec(ctx, `INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
				VALUES ($1, $2, $3, 'default', now(), now())`, wsID, userID, "ws-"+suffix)
			require.NoError(t, err)
			now := time.Now()
			wfID := uuid.New().String()
			require.NoError(t, store.CreateWorkflow(ctx, &wf.WorkflowRow{
				ID: wfID, OwnerType: "user", OwnerID: userID, Name: "cancel-" + suffix, Slug: "cancel-" + suffix,
				SpecYAML: "x", SpecJSON: linearSpec(), Status: "active", CreatedAt: now, UpdatedAt: now,
			}))
			triggerID := uuid.New().String()
			require.NoError(t, store.CreateTrigger(ctx, &wf.TriggerRow{
				ID: triggerID, OwnerType: "user", OwnerID: userID, Name: "cancel-trigger-" + suffix, Enabled: true,
				SourceType: "cron", SourceConfig: json.RawMessage(`{}`), WorkflowID: &wfID,
				AutoDisableAfter: 1, ConsecutiveFailures: 0, CreatedAt: now, UpdatedAt: now,
			}))
			bg := context.WithoutCancel(ctx)
			t.Cleanup(func() {
				_, _ = pool.Exec(bg, `DELETE FROM workflow_runs WHERE workflow_id = $1`, wfID)
				_, _ = pool.Exec(bg, `DELETE FROM trigger_fires WHERE trigger_id = $1`, triggerID)
				_, _ = pool.Exec(bg, `DELETE FROM triggers WHERE id = $1`, triggerID)
				_, _ = pool.Exec(bg, `DELETE FROM workflows WHERE id = $1`, wfID)
				_, _ = pool.Exec(bg, `DELETE FROM workspaces WHERE id = $1`, wsID)
				_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = $1`, userID)
			})
			runID, fireID := uuid.New().String(), uuid.New().String()
			require.NoError(t, store.CreateWorkflowRunWithFire(ctx,
				&wf.TriggerFireRow{ID: fireID, TriggerID: triggerID, SourceType: "cron", ActionType: "run_workflow", Status: "fired", FiredAt: now},
				&wf.WorkflowRunRow{
					ID: runID, WorkflowID: wfID, WorkspaceID: wsID, SpecSnapshot: linearSpec(), TriggerID: &triggerID,
					Input: json.RawMessage(`{}`), Status: types.RunStatusQueued, CreatedAt: now, UpdatedAt: now,
				}))

			gate := &lastNodeGate{started: make(chan struct{}), release: make(chan struct{}), failLast: failLast}
			rec := &Reconciler{Store: store, AgentdClient: gate, Activator: &mockActivator{}, Logger: noopLogger{}}
			claimed, err := store.ClaimQueuedRuns(ctx, 10)
			require.NoError(t, err)
			var run *wf.WorkflowRunRow
			for _, c := range claimed {
				if c.ID == runID {
					run = c
				}
			}
			require.NotNil(t, run, "the run must be claimed")

			done := make(chan struct{})
			go func() { rec.executeRun(ctx, noopLogger{}, run); close(done) }()
			select {
			case <-gate.started:
			case <-time.After(10 * time.Second):
				t.Fatal("the last node never started")
			}

			// The cancel API's write, committed from another replica while
			// the last node runs (so the reconciler's in-memory isCanceled
			// never sees it).
			ec := types.RunErrorCodeCanceled
			require.NoError(t, store.UpdateWorkflowRunStatus(ctx, runID, types.RunStatusCanceled, &ec, nil, nil))
			close(gate.release)
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("executeRun did not return after the last node")
			}

			got, err := store.GetWorkflowRun(ctx, runID)
			require.NoError(t, err)
			assert.Equal(t, types.RunStatusCanceled, got.Status, "a run canceled during its last node must stay canceled")
			assert.Nil(t, got.Output, "the late outcome must not write output onto the canceled run")
			if assert.NotNil(t, got.ErrorCode) {
				assert.Equal(t, types.RunErrorCodeCanceled, *got.ErrorCode)
			}

			var fireStatus string
			require.NoError(t, pool.QueryRow(ctx, `SELECT status FROM trigger_fires WHERE id = $1`, fireID).Scan(&fireStatus))
			assert.NotEqual(t, types.TriggerFireDelivered, fireStatus, "the late success must not be mirrored onto the fire")
			assert.NotEqual(t, types.TriggerFireFailed, fireStatus, "the late failure must not be mirrored onto the fire")
			trig, err := store.GetTriggerByID(ctx, triggerID)
			require.NoError(t, err)
			assert.Zero(t, trig.ConsecutiveFailures, "a canceled run must not charge the breaker")
			assert.True(t, trig.Enabled, "a canceled run must not trip auto-disable (threshold 1)")
		})
	}
}
