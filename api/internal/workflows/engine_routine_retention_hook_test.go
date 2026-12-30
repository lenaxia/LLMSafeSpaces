// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workflows

// S8 (session anti-entropy root cause, inventory-A G2): a fire that
// preserves its session triggers the preserved-routine retention cap
// (the RetainPreserved hook) with the fire's pod and the just-preserved
// session as the keep id; a fire whose session is gone never does.
// Born RED — the hook did not exist.

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/types"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

type retainCall struct{ workspaceID, podIP, keep string }

func TestExecuteRoutine_PreserveAlways_TriggersRetentionHook(t *testing.T) {
	store := newMockSchedulerStore()
	agentd := newMockAgentd()
	agentd.outputs["routine-agent"] = json.RawMessage(`{"response":"ok","session_id":"ses_keep1"}`)
	wsID := "ws-1"
	trigger := &wf.TriggerRow{ID: "trig-r1", Name: "Hourly", WorkspaceID: &wsID, Prompt: "test",
		CaptureMode: types.CaptureFull, PreserveSession: types.PreserveAlways}
	fire := &wf.TriggerFireRow{ID: "fire-r1", TriggerID: "trig-r1", InputEnvelope: json.RawMessage(`{}`)}
	calls := make(chan retainCall, 4)
	sched := &Scheduler{Store: store, Activator: &mockActivator{}, AgentdClient: agentd, Logger: noopLogger{},
		RetainPreserved: func(ctx context.Context, workspaceID, podIP, keep string) {
			if _, ok := ctx.Deadline(); !ok {
				t.Error("the detached prune must carry a bounded context")
			}
			calls <- retainCall{workspaceID, podIP, keep}
		}}

	sched.executeRoutine(context.Background(), noopLogger{}, trigger, fire)
	require.Equal(t, "delivered", store.statuses["fire-r1"])

	select {
	case c := <-calls:
		require.Equal(t, retainCall{"ws-1", "10.0.0.1", "ses_keep1"}, c)
	case <-time.After(5 * time.Second):
		t.Fatal("a preserved session must trigger the retention hook")
	}
}

func TestExecuteRoutine_PreserveNever_DoesNotTriggerRetentionHook(t *testing.T) {
	store := newMockSchedulerStore()
	agentd := newMockAgentd()
	agentd.outputs["routine-agent"] = json.RawMessage(`{"response":"ok","session_id":""}`)
	wsID := "ws-1"
	trigger := &wf.TriggerRow{ID: "trig-r2", Name: "Chores", WorkspaceID: &wsID, Prompt: "test",
		CaptureMode: types.CaptureFull, PreserveSession: types.PreserveNever}
	fire := &wf.TriggerFireRow{ID: "fire-r2", TriggerID: "trig-r2", InputEnvelope: json.RawMessage(`{}`)}
	calls := make(chan retainCall, 4)
	sched := &Scheduler{Store: store, Activator: &mockActivator{}, AgentdClient: agentd, Logger: noopLogger{},
		RetainPreserved: func(ctx context.Context, workspaceID, podIP, keep string) {
			calls <- retainCall{workspaceID, podIP, keep}
		}}

	sched.executeRoutine(context.Background(), noopLogger{}, trigger, fire)
	require.Equal(t, "delivered", store.statuses["fire-r2"])
	select {
	case c := <-calls:
		t.Fatalf("no preserved session, yet the hook ran: %+v", c)
	case <-time.After(200 * time.Millisecond):
	}
}
