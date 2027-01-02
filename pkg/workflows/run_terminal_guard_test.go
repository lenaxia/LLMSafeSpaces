// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workflows

// Latent defect L1 (coverage audit 01-matrix.md §7.1b): the run status
// UPDATE had no state guard (`WHERE id = $1`). The cancel API writes
// `canceled` while the reconciler is still executing the run's last node;
// the reconciler then wrote `succeeded` over it. The cancel handler's own
// check-then-write had the mirror hole: it read `running`, the reconciler
// committed `succeeded`, and the handler overwrote it with `canceled`.
// Terminal statuses must be absorbing (TLA+ M5 `TerminalAbsorbing`).

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newRunningRun seeds a workflow + one run and claims it, leaving it in
// `running` exactly as the reconciler holds it mid-execution.
func (s *StoreIntegrationSuite) newRunningRun() *WorkflowRunRow {
	ctx := context.Background()
	now := time.Now()
	wfID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateWorkflow(ctx, &WorkflowRow{
		ID: wfID, OwnerType: "user", OwnerID: "u1",
		Name: "wf-" + wfID[:8], Slug: "wf-" + wfID[:8], SpecYAML: "x", SpecJSON: json.RawMessage(`{}`),
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}))
	run := &WorkflowRunRow{
		ID: uuid.New().String(), WorkflowID: wfID, WorkspaceID: s.newWorkspaceID(),
		SpecSnapshot: json.RawMessage(`{}`), Status: "queued",
		CreatedAt: now, UpdatedAt: now,
	}
	require.NoError(s.T(), s.store.CreateWorkflowRun(ctx, run))
	claimed, err := s.store.ClaimQueuedRuns(ctx, 10)
	require.NoError(s.T(), err)
	for _, c := range claimed {
		if c.ID == run.ID {
			return c
		}
	}
	s.T().Fatalf("run %s was not claimed", run.ID)
	return nil
}

func (s *StoreIntegrationSuite) TestRunStatus_CancelNotOverwrittenBySuccess() {
	ctx := context.Background()
	run := s.newRunningRun()
	ec := "canceled"

	// The cancel API lands while the reconciler runs the last node.
	require.NoError(s.T(), s.store.UpdateWorkflowRunStatus(ctx, run.ID, "canceled", &ec, nil, nil))
	// The reconciler finishes the node and records success.
	err := s.store.UpdateWorkflowRunStatus(ctx, run.ID, "succeeded", nil, nil, json.RawMessage(`{"result":"late"}`))

	got, gerr := s.store.GetWorkflowRun(ctx, run.ID)
	require.NoError(s.T(), gerr)
	assert.Equal(s.T(), "canceled", got.Status, "a canceled run must stay canceled — terminal statuses are absorbing")
	assert.Nil(s.T(), got.Output, "the late success must not write its output onto the canceled run")
	assert.ErrorIs(s.T(), err, ErrRunTerminal, "the losing writer must be told the run is already terminal")
}

func (s *StoreIntegrationSuite) TestRunStatus_StaleCancelAfterSuccess() {
	ctx := context.Background()
	run := s.newRunningRun()
	ec := "canceled"

	// The cancel handler read `running`; the reconciler then committed
	// success; the handler's write arrives last.
	require.NoError(s.T(), s.store.UpdateWorkflowRunStatus(ctx, run.ID, "succeeded", nil, nil, json.RawMessage(`{"result":"done"}`)))
	err := s.store.UpdateWorkflowRunStatus(ctx, run.ID, "canceled", &ec, nil, nil)

	got, gerr := s.store.GetWorkflowRun(ctx, run.ID)
	require.NoError(s.T(), gerr)
	assert.Equal(s.T(), "succeeded", got.Status, "a stale cancel must not overwrite a committed success")
	assert.Nil(s.T(), got.ErrorCode)
	assert.ErrorIs(s.T(), err, ErrRunTerminal)
}

func (s *StoreIntegrationSuite) TestRunStatus_UnknownRunIsNotFound() {
	err := s.store.UpdateWorkflowRunStatus(context.Background(), uuid.New().String(), "succeeded", nil, nil, nil)
	assert.ErrorIs(s.T(), err, ErrNotFound)
}

// The guard must also absorb failed and timed_out. failed is load-bearing for
// the L4 orphan sweep: it fails a running row while the old replica may still
// be driving the run, and that replica's late outcome must be refused by the
// SQL guard, not just by the engine's mock.
func (s *StoreIntegrationSuite) TestRunStatus_SweepFailedRow_RefusesLateSuccess() {
	for _, current := range []string{"failed", "timed_out"} {
		s.Run(current, func() {
			ctx := context.Background()
			run := s.newRunningRun()
			ec := "api_restart"
			require.NoError(s.T(), s.store.UpdateWorkflowRunStatus(ctx, run.ID, current, &ec, json.RawMessage(`{"error":"swept"}`), nil))

			errSucceeded := s.store.UpdateWorkflowRunStatus(ctx, run.ID, "succeeded", nil, nil, json.RawMessage(`{"result":"late"}`))
			cancelEC := "canceled"
			errCanceled := s.store.UpdateWorkflowRunStatus(ctx, run.ID, "canceled", &cancelEC, nil, nil)

			got, gerr := s.store.GetWorkflowRun(ctx, run.ID)
			require.NoError(s.T(), gerr)
			assert.Equal(s.T(), current, got.Status, "a %s run must stay %s — terminal statuses are absorbing", current, current)
			assert.Nil(s.T(), got.Output, "the late success must not write its output onto the %s run", current)
			require.NotNil(s.T(), got.ErrorCode)
			assert.Equal(s.T(), ec, *got.ErrorCode)
			assert.ErrorIs(s.T(), errSucceeded, ErrRunTerminal)
			assert.ErrorIs(s.T(), errCanceled, ErrRunTerminal)
		})
	}
}
