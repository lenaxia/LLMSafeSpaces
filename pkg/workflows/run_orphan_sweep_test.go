// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workflows

// Audit L4: the orphaned-run lease's store half — HeartbeatWorkflowRun
// refreshes a running run; FailStaleRunningRuns fails only running rows
// whose heartbeat is older than the stale window.

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (s *StoreIntegrationSuite) seedRunWithStatus(status string) string {
	ctx := context.Background()
	now := time.Now()
	wfID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateWorkflow(ctx, &WorkflowRow{
		ID: wfID, OwnerType: "user", OwnerID: "u1",
		Name: "wf-" + wfID[:8], Slug: "wf-" + wfID[:8], SpecYAML: "x", SpecJSON: json.RawMessage(`{}`),
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}))
	id := uuid.New().String()
	require.NoError(s.T(), s.store.CreateWorkflowRun(ctx, &WorkflowRunRow{
		ID: id, WorkflowID: wfID, WorkspaceID: s.newWorkspaceID(),
		SpecSnapshot: json.RawMessage(`{}`), Status: "queued", CreatedAt: now, UpdatedAt: now,
	}))
	if status != "queued" {
		_, err := s.pool.Exec(ctx, `UPDATE workflow_runs SET status = $2 WHERE id = $1`, id, status)
		require.NoError(s.T(), err)
	}
	return id
}

func (s *StoreIntegrationSuite) TestFailStaleRunningRuns_OnlyStaleRunning() {
	ctx := context.Background()
	stale := s.seedRunWithStatus("running")
	queued := s.seedRunWithStatus("queued")
	done := s.seedRunWithStatus("succeeded")
	time.Sleep(1100 * time.Millisecond)
	live := s.seedRunWithStatus("running") // heartbeat fresher than the window

	got, err := s.store.FailStaleRunningRuns(ctx, time.Second, json.RawMessage(`{"code":"api_restart"}`))
	require.NoError(s.T(), err)
	require.Len(s.T(), got, 1)
	assert.Equal(s.T(), stale, got[0].ID)
	assert.Equal(s.T(), "failed", got[0].Status)
	require.NotNil(s.T(), got[0].ErrorCode)
	assert.Equal(s.T(), "api_restart", *got[0].ErrorCode)
	assert.NotNil(s.T(), got[0].FinishedAt)

	for id, want := range map[string]string{queued: "queued", done: "succeeded", live: "running"} {
		r, err := s.store.GetWorkflowRun(ctx, id)
		require.NoError(s.T(), err)
		assert.Equal(s.T(), want, r.Status, "run %s must not be swept", id)
	}
}

func (s *StoreIntegrationSuite) TestHeartbeatWorkflowRun_KeepsRunLiveUntilTerminal() {
	ctx := context.Background()
	id := s.seedRunWithStatus("running")
	time.Sleep(1100 * time.Millisecond)

	alive, err := s.store.HeartbeatWorkflowRun(ctx, id)
	require.NoError(s.T(), err)
	assert.True(s.T(), alive)
	got, err := s.store.FailStaleRunningRuns(ctx, time.Second, nil)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), got, "a heartbeated run is not stale")

	time.Sleep(1100 * time.Millisecond)
	got, err = s.store.FailStaleRunningRuns(ctx, time.Second, nil)
	require.NoError(s.T(), err)
	require.Len(s.T(), got, 1)
	alive, err = s.store.HeartbeatWorkflowRun(ctx, id)
	require.NoError(s.T(), err)
	assert.False(s.T(), alive, "a recovered run tells its (late) executor to stop")
}
