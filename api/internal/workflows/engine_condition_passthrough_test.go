// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workflows

// The 2026-12-12 live exercise (automation-exercise/REPORT.md §A
// "Execution semantics — condition node") verified condition-node
// PASSTHROUGH: "passthrough (downstream sees pre-condition input)". The
// engine's DAG loop implements this by NOT updating currentInput for
// condition nodes (engine.go: `if node.Type != condition {
// currentInput = output }`) — the condition's own (empty) output never
// replaces the flowing input.
//
// TestReconciler_ConditionBranching pins the ROUTING arm; this test
// pins the passthrough arm the live exercise verified: the node
// downstream of a condition receives the PRE-condition input, byte for
// byte. A regression that forwards the condition's output would starve
// every downstream node of its data while the suite stays green
// elsewhere.

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
)

// inputCaptureExecutor records the INPUT each node dispatch received.
type inputCaptureExecutor struct {
	inner  *mockAgentd
	inputs map[string]json.RawMessage
}

func (c *inputCaptureExecutor) Execute(ctx context.Context, workspaceID, podIP string, req *NodeExecRequest) (*NodeExecResponse, error) {
	if _, seen := c.inputs[req.NodeID]; !seen {
		c.inputs[req.NodeID] = req.Input
	}
	return c.inner.Execute(ctx, workspaceID, podIP, req)
}

func TestReconciler_ConditionPassthrough(t *testing.T) {
	store := newMockStore()
	agentd := newMockAgentd()
	// start's output flows toward the condition — and must flow THROUGH
	// it to the sink unchanged.
	agentd.outputs["start"] = json.RawMessage(`{"a":1,"b":"two","nested":{"k":true}}`)
	agentd.branches["choice"] = "skip"
	agentd.outputs["sink"] = json.RawMessage(`{"sink":true}`)

	condSpec := json.RawMessage(`{
		"nodes": [
			{"id":"start","type":"script","data":{"language":"python","handler":"x"}},
			{"id":"choice","type":"condition","data":{"conditions":[{"id":"skip","expression":"input.a == 1"}]}},
			{"id":"sink","type":"script","data":{"language":"python","handler":"z"}}
		],
		"edges": [
			{"source":"start","target":"choice"},
			{"source":"choice","target":"sink","sourceHandle":"skip"}
		]
	}`)
	store.addRun("run-pass", "wf-1", "ws-1", condSpec, json.RawMessage(`{}`), "")

	capture := &inputCaptureExecutor{inner: agentd, inputs: make(map[string]json.RawMessage)}
	rec := &Reconciler{Store: store, AgentdClient: capture, Activator: &mockActivator{}, Logger: noopLogger{}}
	rec.cancelMu = sync.Mutex{}
	rec.canceledRuns = make(map[string]struct{})

	runEngine(t, rec, store)

	if store.statuses["run-pass"] != "succeeded" {
		t.Fatalf("expected succeeded, got %s", store.statuses["run-pass"])
	}

	// The passthrough pin: sink's INPUT is start's output (the
	// pre-condition input), NOT the condition node's own (empty) output.
	sinkInput, ok := capture.inputs["sink"]
	if !ok {
		t.Fatal("sink was never dispatched — the branch routing must reach it")
	}
	if string(sinkInput) != string(agentd.outputs["start"]) {
		t.Fatalf("condition passthrough broken: sink input must be the PRE-condition input\n got: %s\nwant: %s",
			sinkInput, agentd.outputs["start"])
	}
}
