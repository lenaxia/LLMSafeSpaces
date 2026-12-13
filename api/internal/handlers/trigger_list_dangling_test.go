// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// tsk-fragrant-elephant-puzzles born-red pins (PR #2295 follow-up — the
// reported-not-fixed residue).
//
// The defect class: deleting a workflow a trigger still references
// FK-nulls triggers.workflow_id (migration 000020, ON DELETE SET NULL),
// silently converting the workflow-mode trigger into a targetless row.
// PR #2295 fixed the DELIVERY surface (descriptive 410 + the failed
// fire row) and enforced the boundary gates that keep the two target
// shapes disjoint; the cron and drain paths mint trigger_has_no_target
// fires. But trigger_list — the surface an owner checks FIRST — renders
// the row with no signal that its target is gone: it looks like a
// normal trigger until you fire it. A quiet trigger that never fires
// shows nothing anywhere except at delivery time.
//
// These pins require the LIST projection to surface the dangling state:
// a workflowDeleted field on the orphaned workflow-mode row (workflow_id
// NULL, workspace_id NULL, no routine payload — the #2295 sound
// classification), absent on every healthy shape AND on the
// payload-bearing targetless row (the union arm the receiver answers
// honestly as ambiguous).
//
// Born-red on main: the orphan row lists with no workflowDeleted key;
// green on the fix branch.

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/types"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

// TestTriggerList_OrphanedWorkflowTarget_SurfacesWorkflowDeleted is the
// class-level pin: the FK-nulled orphan (the live-repro shape — create
// workflow+trigger, delete the workflow, list) carries workflowDeleted
// true, while the healthy workflow-mode and routine rows carry no key.
func TestTriggerList_OrphanedWorkflowTarget_SurfacesWorkflowDeleted(t *testing.T) {
	store := newMockTriggerStore()
	quota := &mockQuotaChecker{values: map[string]int{}}
	encrypt := &mockEncryptor{}
	r := setupTriggerRouter(t, store, quota, encrypt)

	// The post-deletion row: workflow_id NULL (the FK SET NULL'd it),
	// workspace_id NULL (workflow-mode triggers never carry one — create
	// refuses workflowId+workspaceId together), no routine payload (the
	// #2295 boundary gates refuse prompt/agent/scriptPath on workflow
	// targets) — soundly a workflow-mode trigger whose workflow was
	// deleted.
	store.triggers["t-orphan"] = &wf.TriggerRow{
		ID: "t-orphan", OwnerType: "user", OwnerID: "test-user",
		Name: "orphaned-dag-hook", Enabled: true,
		SourceType: types.TriggerSourceWebhook,
	}
	// The healthy workflow-mode row: the reference survives, the FK keeps
	// it anchored — no signal.
	store.triggers["t-healthy-dag"] = &wf.TriggerRow{
		ID: "t-healthy-dag", OwnerType: "user", OwnerID: "test-user",
		Name: "healthy-dag-hook", Enabled: true,
		SourceType:  types.TriggerSourceWebhook,
		WorkflowID:  strPtrWF("wf-live"),
		WorkspaceID: nil,
	}
	// The healthy routine row: its target is the workspace — untouched.
	store.triggers["t-healthy-routine"] = &wf.TriggerRow{
		ID: "t-healthy-routine", OwnerType: "user", OwnerID: "test-user",
		Name: "healthy-cron", Enabled: true,
		SourceType:  types.TriggerSourceCron,
		WorkspaceID: strPtrWF("ws-live"),
		Prompt:      "test routine",
	}

	w := doTriggerRequest(t, r, "GET", "/api/v1/me/triggers", nil)
	require.Equal(t, http.StatusOK, w.Code)

	var resp struct {
		Triggers []map[string]json.RawMessage `json:"triggers"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Triggers, 3, "the three seeded rows all list")

	byID := map[string]map[string]json.RawMessage{}
	for _, row := range resp.Triggers {
		var id string
		require.NoError(t, json.Unmarshal(row["id"], &id))
		byID[id] = row
	}

	// The orphan: the field is PRESENT and true.
	orphan, ok := byID["t-orphan"]
	require.True(t, ok, "orphan row lists")
	raw, present := orphan["workflowDeleted"]
	require.True(t, present, "the orphaned workflow-mode row must carry workflowDeleted (born-red on main: absent)")
	var flagged bool
	require.NoError(t, json.Unmarshal(raw, &flagged))
	assert.True(t, flagged, "workflowDeleted must be true on the FK-nulled orphan")

	// Healthy rows: the field is ABSENT (omitempty), never a bare false.
	for id, row := range byID {
		if id == "t-orphan" {
			continue
		}
		assert.NotContains(t, row, "workflowDeleted", "healthy row %s must not carry the dangling signal", id)
	}
}

// TestTriggerList_UnionArmRoutineShape_NotFlagged is the contrast pin
// (acceptance: the signal is SPECIFIC to the workflow-target-lost
// shape): the payload-bearing targetless row — the genuinely-routine
// class from #2295's union arm (a routine whose workspace went missing,
// or a legacy pre-gate orphan-with-prompt) — is NOT flagged as dangling.
// The row cannot self-classify, and the list must not lie about it.
func TestTriggerList_UnionArmRoutineShape_NotFlagged(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload func(*wf.TriggerRow)
	}{
		{"prompt-bearing targetless — the genuine routine class (workspace deleted)", func(r *wf.TriggerRow) { r.Prompt = "test routine" }},
		{"agent-bearing targetless", func(r *wf.TriggerRow) { r.Agent = "tester" }},
		{"scriptPath-bearing targetless", func(r *wf.TriggerRow) { r.ScriptPath = "/bin/true" }},
		{"script-handler-bearing targetless (inline gate script)", func(r *wf.TriggerRow) { r.ScriptLanguage, r.ScriptHandler = "python", "def handler(input): ..." }},
		{"legacy pre-gate orphan-with-prompt — the ambiguous arm", func(r *wf.TriggerRow) { r.Prompt = "dead prompt on a deleted DAG" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newMockTriggerStore()
			quota := &mockQuotaChecker{values: map[string]int{}}
			encrypt := &mockEncryptor{}
			r := setupTriggerRouter(t, store, quota, encrypt)

			row := &wf.TriggerRow{
				ID: "t-union", OwnerType: "user", OwnerID: "test-user",
				Name: "union-arm", Enabled: true,
				SourceType: types.TriggerSourceCron,
				// Targetless: workflow_id NULL and workspace_id NULL —
				// but payload-bearing, so the row cannot tell which
				// target died.
				WorkflowID:  nil,
				WorkspaceID: nil,
			}
			tc.payload(row)
			store.triggers["t-union"] = row

			w := doTriggerRequest(t, r, "GET", "/api/v1/me/triggers", nil)
			require.Equal(t, http.StatusOK, w.Code)

			var resp struct {
				Triggers []map[string]json.RawMessage `json:"triggers"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
			require.Len(t, resp.Triggers, 1)
			assert.NotContains(t, resp.Triggers[0], "workflowDeleted",
				"the payload-bearing targetless row is the union arm — NOT the workflow-deleted shape, and must not be flagged")
		})
	}
}

// TestTriggerGet_OrphanedWorkflowTarget_SurfacesWorkflowDeleted pins the
// single-row view: the get projection is the same triggerRowToResponse,
// so the dangling signal surfaces there too — the owner who inspects one
// trigger sees it, not just the list.
func TestTriggerGet_OrphanedWorkflowTarget_SurfacesWorkflowDeleted(t *testing.T) {
	store := newMockTriggerStore()
	quota := &mockQuotaChecker{values: map[string]int{}}
	encrypt := &mockEncryptor{}
	r := setupTriggerRouter(t, store, quota, encrypt)

	store.triggers["t-orphan"] = &wf.TriggerRow{
		ID: "t-orphan", OwnerType: "user", OwnerID: "test-user",
		Name: "orphaned-dag-cron", Enabled: true,
		SourceType: types.TriggerSourceCron,
	}

	w := doTriggerRequest(t, r, "GET", "/api/v1/me/triggers/t-orphan", nil)
	require.Equal(t, http.StatusOK, w.Code)

	var resp map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	raw, present := resp["workflowDeleted"]
	require.True(t, present, "the single-trigger view of the orphan carries workflowDeleted (born-red on main: absent)")
	var flagged bool
	require.NoError(t, json.Unmarshal(raw, &flagged))
	assert.True(t, flagged)
}
