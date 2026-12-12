// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// tsk-thematic-verdict-wiggles, round 1 (review finding
// orphan-dead-payload-misclassified): the create/update boundary enforces
// the receiver's orphan-vs-routine classification premise — a workflow-mode
// trigger never carries prompt/agent/scriptPath. Pre-gate, create and
// update stored them unconditionally for workflow targets (triggers.go
// create/update; only the inline #1812 script object was refused), so a
// workflow-mode trigger created with a prompt became an
// orphan-with-payload after the workflow_id FK SET NULL'd the reference —
// a shape the receiver cannot distinguish from a genuine routine trigger
// whose workspace went missing.
//
// The pins:
//   - create refuses every routine-payload field on a workflow target
//     (born-red on main: 201), and the workflow-target happy path (no
//     payload) plus the routine-target payload path stay green;
//   - update refuses the payload on a workflow target in either direction
//     (payload onto a DAG target, retargeting a payload-bearing routine
//     to a DAG), born-red on main: 200;
//   - the legacy repair path — CLEARING the payload on a workflow
//     target — stays open (200).

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

const errWorkflowTargetPayloadCreate = "prompt/agent/scriptPath require a routine target — a workflow-mode trigger's DAG carries its own nodes and never runs the routine leg; drop them or use workspaceId"

// TestTriggerCreate_WorkflowTargetRefusesRoutinePayload is the create-side
// boundary pin: every routine-payload field on a workflow target is
// refused at the door, alone or combined — the API can no longer mint the
// orphan-with-payload shape. The two happy paths (workflow target with no
// payload; routine target with payload) are pinned green in the same
// table so the gate is proven not to over-block.
func TestTriggerCreate_WorkflowTargetRefusesRoutinePayload(t *testing.T) {
	for _, tc := range []struct {
		name       string
		target     map[string]any
		payload    map[string]any
		wantStatus int
	}{
		{
			name:       "workflow target + prompt (the probe shape)",
			target:     map[string]any{"workflowId": "wf_123"},
			payload:    map[string]any{"prompt": "never executed"},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "workflow target + agent",
			target:     map[string]any{"workflowId": "wf_123"},
			payload:    map[string]any{"agent": "default"},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "workflow target + scriptPath",
			target:     map[string]any{"workflowId": "wf_123"},
			payload:    map[string]any{"scriptPath": "/bin/notify"},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "workflow target + all three",
			target:     map[string]any{"workflowId": "wf_123"},
			payload:    map[string]any{"prompt": "p", "agent": "a", "scriptPath": "/bin/x"},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "workflow target, no payload — the happy path stays green",
			target:     map[string]any{"workflowId": "wf_123"},
			payload:    map[string]any{},
			wantStatus: http.StatusCreated,
		},
		{
			name:       "routine target + prompt — the routine leg is unaffected",
			target:     map[string]any{"workspaceId": "ws-1"},
			payload:    map[string]any{"prompt": "summarize the body"},
			wantStatus: http.StatusCreated,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newMockTriggerStore()
			store.workflows["wf_123"] = &wf.WorkflowRow{
				ID: "wf_123", SpecJSON: []byte(`{}`), OwnerType: "user", OwnerID: "test-user",
			}
			r := setupTriggerRouter(t, store, quota0(), &mockEncryptor{})

			body := map[string]any{"name": "trg-1", "sourceType": "webhook", "sourceConfig": map[string]any{}}
			for k, v := range tc.target {
				body[k] = v
			}
			for k, v := range tc.payload {
				body[k] = v
			}
			w := doTriggerRequest(t, r, "POST", "/api/v1/me/triggers", body)

			assert.Equal(t, tc.wantStatus, w.Code)
			if tc.wantStatus == http.StatusBadRequest {
				assert.Contains(t, w.Body.String(), errWorkflowTargetPayloadCreate,
					"the gate's message names the fields, the rule, and the remedy")
				assert.Empty(t, store.triggers,
					"a refused create persists nothing")
				return
			}
			assert.Len(t, store.triggers, 1, "the happy path still creates")
		})
	}
}

// TestTriggerUpdate_WorkflowTargetPayloadConflict is the update-side
// boundary pin (the validateUpdateScriptConflict analog, on the
// POST-PATCH MERGED view): a patch that would leave prompt/agent/
// scriptPath on a workflow-targeted trigger 400s, in either direction.
// The repair path — clearing the payload on a workflow target — and the
// routine-target payload patch both stay open.
func TestTriggerUpdate_WorkflowTargetPayloadConflict(t *testing.T) {
	seedWorkflowTarget := func(store *mockTriggerStore) {
		store.triggers["t-wf"] = &wf.TriggerRow{
			ID: "t-wf", OwnerType: "user", OwnerID: "test-user",
			Name: "wf-targeted", Enabled: true, SourceType: "webhook",
			WorkflowID: strPtrWF("wf_123"),
		}
		store.workflows["wf_123"] = &wf.WorkflowRow{
			ID: "wf_123", SpecJSON: []byte(`{}`), OwnerType: "user", OwnerID: "test-user",
		}
	}
	seedRoutineTarget := func(store *mockTriggerStore) {
		store.triggers["t-rt"] = &wf.TriggerRow{
			ID: "t-rt", OwnerType: "user", OwnerID: "test-user",
			Name: "routine", Enabled: true, SourceType: "webhook",
			WorkspaceID: strPtrWF("ws-1"), Prompt: "summarize the body",
		}
	}
	for _, tc := range []struct {
		name       string
		seed       func(*mockTriggerStore)
		path       string
		patch      map[string]any
		wantStatus int
	}{
		{
			name:       "prompt onto a workflow-targeted row",
			seed:       seedWorkflowTarget,
			path:       "/api/v1/me/triggers/t-wf",
			patch:      map[string]any{"prompt": "p"},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "agent onto a workflow-targeted row",
			seed:       seedWorkflowTarget,
			path:       "/api/v1/me/triggers/t-wf",
			patch:      map[string]any{"agent": "default"},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "scriptPath onto a workflow-targeted row",
			seed:       seedWorkflowTarget,
			path:       "/api/v1/me/triggers/t-wf",
			patch:      map[string]any{"scriptPath": "/bin/notify"},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "retargeting a payload-bearing routine to the DAG",
			seed:       seedRoutineTarget,
			path:       "/api/v1/me/triggers/t-rt",
			patch:      map[string]any{"workflowId": "wf_123"},
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "clearing the payload on a workflow target — the legacy repair path stays open",
			seed: func(store *mockTriggerStore) {
				seedWorkflowTarget(store)
				store.triggers["t-wf"].Prompt = "legacy dead payload"
			},
			path:       "/api/v1/me/triggers/t-wf",
			patch:      map[string]any{"prompt": ""},
			wantStatus: http.StatusOK,
		},
		{
			name:       "payload patch on a routine target — unaffected",
			seed:       seedRoutineTarget,
			path:       "/api/v1/me/triggers/t-rt",
			patch:      map[string]any{"prompt": "new prompt"},
			wantStatus: http.StatusOK,
		},
		{
			name:       "rename-only patch on a workflow target — no payload conflict",
			seed:       seedWorkflowTarget,
			path:       "/api/v1/me/triggers/t-wf",
			patch:      map[string]any{"name": "renamed"},
			wantStatus: http.StatusOK,
		},
		{
			name: "unrelated patch (enable flip) on a legacy orphan-with-payload row — stored state never re-validated",
			seed: func(store *mockTriggerStore) {
				seedWorkflowTarget(store)
				store.triggers["t-wf"].Prompt = "legacy dead payload"
			},
			path:       "/api/v1/me/triggers/t-wf",
			patch:      map[string]any{"enabled": false},
			wantStatus: http.StatusOK,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newMockTriggerStore()
			tc.seed(store)
			r := setupTriggerRouter(t, store, quota0(), &mockEncryptor{})

			w := doTriggerRequest(t, r, "PUT", tc.path, tc.patch)

			assert.Equal(t, tc.wantStatus, w.Code)
			if tc.wantStatus == http.StatusBadRequest {
				assert.Contains(t, w.Body.String(),
					"prompt/agent/scriptPath require a routine target",
					"the update gate's message names the fields, the rule, and the remedy")
			}
		})
	}
}

// TestTriggerUpdate_WorkflowTargetPayloadConflict_Message pins the exact
// update-gate wire vocabulary (the create gate's message with the
// update-path remedy).
func TestTriggerUpdate_WorkflowTargetPayloadConflict_Message(t *testing.T) {
	store := newMockTriggerStore()
	store.triggers["t-wf"] = &wf.TriggerRow{
		ID: "t-wf", OwnerType: "user", OwnerID: "test-user",
		Name: "wf-targeted", Enabled: true, SourceType: "webhook",
		WorkflowID: strPtrWF("wf_123"),
	}
	store.workflows["wf_123"] = &wf.WorkflowRow{
		ID: "wf_123", SpecJSON: []byte(`{}`), OwnerType: "user", OwnerID: "test-user",
	}
	r := setupTriggerRouter(t, store, quota0(), &mockEncryptor{})

	w := doTriggerRequest(t, r, "PUT", "/api/v1/me/triggers/t-wf", map[string]any{"prompt": "p"})
	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(),
		"prompt/agent/scriptPath require a routine target — a workflow-mode trigger's DAG carries its own nodes and never runs the routine leg; clear them (empty string) or drop the workflowId patch")
}
