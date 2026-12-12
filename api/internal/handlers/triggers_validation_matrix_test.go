// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// The 2026-12-12 live exercise (automation-exercise/REPORT.md §B
// "Create-time validation") verified the trigger-create validation
// matrix live; this file walks the classes whose HANDLER wiring had no
// tests (the enum validators themselves are unit-pinned in
// pkg/types/workflows_test.go, and the memoryMode/captureMode
// cross-constraint in TestTriggerUpdate_MemoryCaptureCrossConstraint):
//
//   - memoryMode / captureMode / preserveSession invalid values → 400
//     with the plain named error, create AND update arms.
//   - invalid webhook idempotency mode → 400 (and nothing stored — the
//     create's rollback runs).
//   - the target mutual-exclusion pairs: workflowId+workspaceId,
//     workflowId+targetWorkspaceId, workspaceId+targetWorkspaceId.
//   - mapped static input revalidated at PATCH (the enum violation
//     rejected with the live-rendered pointer message).
//
// One table per family; rows map to the exercise's verified behaviors.

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/types"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

const matrixTargetWSUUID = "11111111-1111-4111-8111-111111111111"

func TestTriggerValidation_Matrix(t *testing.T) {
	cases := []struct {
		name    string
		method  string
		path    string // "" → /api/v1/me/triggers (create)
		body    map[string]any
		wantErr string
	}{
		// --- create: mode enums --------------------------------------
		{"create: invalid memoryMode", "POST", "",
			map[string]any{"name": "m1", "sourceType": "cron", "sourceConfig": map[string]any{"expr": "0 2 * * *", "tz": "UTC"},
				"workspaceId": "ws-1", "prompt": "p", "memoryMode": "bogus"}, "invalid memoryMode"},
		{"create: invalid captureMode", "POST", "",
			map[string]any{"name": "m2", "sourceType": "cron", "sourceConfig": map[string]any{"expr": "0 2 * * *", "tz": "UTC"},
				"workspaceId": "ws-1", "prompt": "p", "captureMode": "bogus"}, "invalid captureMode"},
		{"create: invalid preserveSession", "POST", "",
			map[string]any{"name": "m3", "sourceType": "cron", "sourceConfig": map[string]any{"expr": "0 2 * * *", "tz": "UTC"},
				"workspaceId": "ws-1", "prompt": "p", "preserveSession": "bogus"}, "invalid preserveSession"},
		{"create: invalid webhook idempotency mode", "POST", "",
			map[string]any{"name": "m4", "sourceType": "webhook", "sourceConfig": map[string]any{},
				"workflowId": "wf-matrix", "webhookIdempotencyMode": "bogus"}, "invalid idempotency mode"},
		// --- create: target mutual exclusion --------------------------
		{"create: workflowId + workspaceId", "POST", "",
			map[string]any{"name": "m5", "sourceType": "cron", "sourceConfig": map[string]any{"expr": "0 2 * * *"},
				"workflowId": "wf-matrix", "workspaceId": "ws-1"}, "cannot set both workflowId and workspaceId"},
		{"create: workflowId + targetWorkspaceId", "POST", "",
			map[string]any{"name": "m6", "sourceType": "cron", "sourceConfig": map[string]any{"expr": "0 2 * * *"},
				"workflowId": "wf-matrix", "targetWorkspaceId": matrixTargetWSUUID}, "cannot set both workflowId and targetWorkspaceId"},
		{"create: workspaceId + targetWorkspaceId", "POST", "",
			map[string]any{"name": "m7", "sourceType": "cron", "sourceConfig": map[string]any{"expr": "0 2 * * *"},
				"workspaceId": "ws-1", "targetWorkspaceId": matrixTargetWSUUID}, "cannot set both workspaceId and targetWorkspaceId"},
		// --- update: mode enums (merged view) -------------------------
		{"update: invalid memoryMode", "PUT", "/api/v1/me/triggers/trig-seed",
			map[string]any{"memoryMode": "bogus"}, "invalid memoryMode"},
		{"update: invalid captureMode", "PUT", "/api/v1/me/triggers/trig-seed",
			map[string]any{"captureMode": "bogus"}, "invalid captureMode"},
		{"update: invalid preserveSession", "PUT", "/api/v1/me/triggers/trig-seed",
			map[string]any{"preserveSession": "bogus"}, "invalid preserveSession"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newMockTriggerStore()
			store.workflows["wf-matrix"] = &wf.WorkflowRow{ID: "wf-matrix", OwnerType: "user", OwnerID: "test-user"}
			if tc.method == "PUT" {
				seedRoutineTriggerRow(store, "trig-seed", types.MemoryNone, types.CaptureErrorsOnly)
			}
			r := setupTriggerRouter(t, store, &mockQuotaChecker{values: map[string]int{}}, &mockEncryptor{})

			path := tc.path
			if path == "" {
				path = "/api/v1/me/triggers"
			}
			w := doTriggerRequest(t, r, tc.method, path, tc.body)
			require.Equal(t, http.StatusBadRequest, w.Code, "body: %s", w.Body.String())

			var resp map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
			assert.Equal(t, tc.wantErr, resp["error"], "the 400 must carry the live-verified named error")

			if tc.method == "POST" {
				assert.Empty(t, store.triggers, "a rejected create must store nothing (rollback included)")
			}
		})
	}
}

// TestTriggerUpdate_MappedInputRevalidatesSchema: the live exercise
// verified "mapped-input patch revalidated against the schema (enum
// violation rejected with pointer)". V4 covers the create arm
// (TestTriggerInputMapping_V4_MappedValidatesSchema); this pins the
// PATCH arm — a divergent static document on a MAPPED trigger 400s with
// the schema violation named, and nothing persists.
func TestTriggerUpdate_MappedInputRevalidatesSchema(t *testing.T) {
	store := newMockTriggerStore()
	seedWorkflowWithSchema(t, store, "wf-enum", `{"type":"object","required":["speed"],"properties":{"speed":{"enum":["fast","slow"]}}}`)
	r := setupTriggerRouter(t, store, &mockQuotaChecker{values: map[string]int{}}, &mockEncryptor{})

	w := doTriggerRequest(t, r, "POST", "/api/v1/me/triggers", map[string]any{
		"name": "mapped-enum", "sourceType": "cron",
		"sourceConfig": map[string]any{"expr": "0 2 * * *", "tz": "UTC"},
		"workflowId":   "wf-enum", "inputFrom": "mapped",
		"input": map[string]any{"speed": "fast"},
	})
	require.Equal(t, http.StatusCreated, w.Code, "the conforming create must land: %s", w.Body.String())
	var created map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	id := created["id"].(string)

	// A divergent patch (enum violation) is revalidated — named, located,
	// nothing persisted.
	w = doTriggerRequest(t, r, "PUT", "/api/v1/me/triggers/"+id, map[string]any{
		"input": map[string]any{"speed": "turbo"},
	})
	require.Equal(t, http.StatusBadRequest, w.Code, "the mapped patch must be revalidated: %s", w.Body.String())
	body := w.Body.String()
	assert.Contains(t, body, "inputSchema")
	assert.Contains(t, body, `'fast', 'slow'`, "the enum violation is named with its allowed values")

	row, err := store.GetTrigger(context.Background(), types.WorkflowOwnerUser, "test-user", id)
	require.NoError(t, err)
	assert.JSONEq(t, `{"speed":"fast"}`, string(row.Input), "the rejected patch must not persist")

	// Control: a conforming patch applies.
	w = doTriggerRequest(t, r, "PUT", "/api/v1/me/triggers/"+id, map[string]any{
		"input": map[string]any{"speed": "slow"},
	})
	require.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body.String())
	row, err = store.GetTrigger(context.Background(), types.WorkflowOwnerUser, "test-user", id)
	require.NoError(t, err)
	assert.JSONEq(t, `{"speed":"slow"}`, string(row.Input))
}
