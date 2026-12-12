// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// Ledger regression tests — the 2026-12-12 error-message quality sweep
// (/workspace/automation-exercise/ERROR-MESSAGES.md). Every case pins the
// exact platform message at its ledger site and asserts the response
// carries NO gin/validator internals (struct names, field tags). The
// class-level tables are born-red on the pre-sweep code: item 1 leaked
// `Key: 'CreateTriggerRequest.Name' Error:Field validation for 'Name'
// failed on the 'required' tag`, item 2 answered the generic "input
// mapping requires a workflow target" for body-mode wiring, and item 3
// answered 200 to sourceType patches (silently ignoring them).

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ginInternalsLeak reports whether a response body carries framework
// internals — validator tag names, Go struct paths — the leak class
// ledger item 1 demands gone from every trigger create/update response.
func ginInternalsLeak(body string) bool {
	for _, marker := range []string{
		"Field validation", "Key: '",
		"CreateTriggerRequest", "UpdateTriggerRequest",
		"failed on the", "go value of type",
	} {
		if strings.Contains(body, marker) {
			return true
		}
	}
	return false
}

// doTriggerRawRequest posts an exact raw string body (the tables carry
// literal JSON — malformed shapes included — which doTriggerRequest's
// map marshalling cannot express).
func doTriggerRawRequest(t *testing.T, r *gin.Engine, method, path, raw string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader([]byte(raw)))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// --- Ledger item 1: platform messages on the create path -----------

func TestTriggerCreate_Ledger1_PlatformMessages(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		wantMsg string
	}{
		{
			name:    "empty name",
			body:    `{"sourceType":"cron","sourceConfig":{"expr":"0 2 * * *"},"workspaceId":"ws-1"}`,
			wantMsg: "trigger name is required",
		},
		{
			name:    "missing source type",
			body:    `{"name":"t1","sourceConfig":{"expr":"0 2 * * *"},"workspaceId":"ws-1"}`,
			wantMsg: "invalid source type",
		},
		{
			name:    "empty source config",
			body:    `{"name":"t2","sourceType":"cron","workspaceId":"ws-1"}`,
			wantMsg: "sourceConfig is required",
		},
		{
			name:    "malformed json body",
			body:    `{not json`,
			wantMsg: "invalid request body",
		},
		{
			name:    "json array body",
			body:    `[1,2,3]`,
			wantMsg: "invalid request body",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newMockTriggerStore()
			r := setupTriggerRouter(t, store, &mockQuotaChecker{values: map[string]int{}}, &mockEncryptor{})

			w := doTriggerRawRequest(t, r, "POST", "/api/v1/me/triggers", tc.body)
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			var body map[string]string
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			assert.Equal(t, tc.wantMsg, body["error"],
				"the ledger item 1 site must answer the platform message, not binding internals")
			assert.False(t, ginInternalsLeak(w.Body.String()),
				"trigger create response must not leak gin/validator internals: %s", w.Body.String())
			assert.Empty(t, store.triggers, "rejected create must not be stored")
		})
	}
}

// --- Ledger item 1: the update path's binding failures -----------

func TestTriggerUpdate_Ledger1_PlatformMessages(t *testing.T) {
	store := newMockTriggerStore()
	r := setupTriggerRouter(t, store, &mockQuotaChecker{values: map[string]int{}}, &mockEncryptor{})
	w := doTriggerRequest(t, r, "POST", "/api/v1/me/triggers", map[string]any{
		"name": "leg-upd", "sourceType": "cron",
		"sourceConfig": map[string]any{"expr": "0 2 * * *"}, "workspaceId": "ws-1",
	})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var created map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	triggerID := created["id"].(string)

	cases := []struct {
		name    string
		body    string
		wantMsg string
	}{
		{
			name:    "malformed json body",
			body:    `{oops`,
			wantMsg: "invalid request body",
		},
		{
			name:    "json array body",
			body:    `[]`,
			wantMsg: "invalid request body",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := doTriggerRawRequest(t, r, "PUT", "/api/v1/me/triggers/"+triggerID, tc.body)
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			var body map[string]string
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			assert.Equal(t, tc.wantMsg, body["error"])
			assert.False(t, ginInternalsLeak(w.Body.String()),
				"trigger update response must not leak gin/validator internals: %s", w.Body.String())
		})
	}
}

// --- Ledger item 2: body-mode input mapping message -----------

const ledgerBodyModeMsg = `inputFrom "body" requires a webhook trigger with a workflow target (workflowId); it is not valid for cron sources or routine targets`

func TestTriggerCreate_Ledger2_BodyInputFromMessage(t *testing.T) {
	store := newMockTriggerStore()
	seedWorkflowWithSchema(t, store, "wf-1", `null`)
	r := setupTriggerRouter(t, store, &mockQuotaChecker{values: map[string]int{}}, &mockEncryptor{})

	cases := []struct {
		name string
		body string
	}{
		{
			name: "cron source with workflow target",
			body: `{"name":"a","sourceType":"cron","sourceConfig":{"expr":"0 2 * * *"},"workflowId":"wf-1","inputFrom":"body"}`,
		},
		{
			name: "webhook source with routine target",
			body: `{"name":"b","sourceType":"webhook","sourceConfig":{},"workspaceId":"ws-1","inputFrom":"body"}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := doTriggerRawRequest(t, r, "POST", "/api/v1/me/triggers", tc.body)
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			var body map[string]string
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			assert.Equal(t, ledgerBodyModeMsg, body["error"],
				"body mode is webhook-only AND workflow-target-only — one message must name both requirements")
		})
	}

	// A body-mode create with no target at all is answered by the
	// target-required gate (which runs first) — pinned so the ordering
	// is deliberate, not accidental.
	t.Run("webhook source with no target at all", func(t *testing.T) {
		w := doTriggerRawRequest(t, r, "POST", "/api/v1/me/triggers",
			`{"name":"c","sourceType":"webhook","sourceConfig":{},"inputFrom":"body"}`)
		require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
		var body map[string]string
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		assert.Equal(t, "either workflowId or workspaceId is required", body["error"])
		assert.False(t, ginInternalsLeak(w.Body.String()))
	})

	// Control: the legal wiring (webhook source + workflow target) still
	// passes the mapping gate.
	w := doTriggerRequest(t, r, "POST", "/api/v1/me/triggers", map[string]any{
		"name": "legal-body", "sourceType": "webhook", "sourceConfig": map[string]any{},
		"workflowId": "wf-1", "inputFrom": "body",
	})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
}

// --- Ledger item 3: sourceType patches are rejected, not ignored -----------

const ledgerSourceImmutableMsg = `sourceType is create-only: a trigger's fire source (cron/webhook) defines its identity — delete and recreate the trigger`

func TestTriggerUpdate_Ledger3_SourceTypePatchRejected(t *testing.T) {
	store := newMockTriggerStore()
	r := setupTriggerRouter(t, store, &mockQuotaChecker{values: map[string]int{}}, &mockEncryptor{})
	w := doTriggerRequest(t, r, "POST", "/api/v1/me/triggers", map[string]any{
		"name": "src-imm", "sourceType": "cron",
		"sourceConfig": map[string]any{"expr": "0 2 * * *"}, "workspaceId": "ws-1",
	})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var created map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	triggerID := created["id"].(string)

	t.Run("camelCase key", func(t *testing.T) {
		w := doTriggerRawRequest(t, r, "PUT", "/api/v1/me/triggers/"+triggerID, `{"sourceType":"webhook"}`)
		require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
		var body map[string]string
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		assert.Equal(t, ledgerSourceImmutableMsg, body["error"],
			"a sourceType patch must be rejected like targetWorkspaceId's create-only rejection, not silently ignored")
	})

	t.Run("snake_case key", func(t *testing.T) {
		w := doTriggerRawRequest(t, r, "PUT", "/api/v1/me/triggers/"+triggerID, `{"source_type":"cron"}`)
		require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
		var body map[string]string
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		assert.Equal(t, ledgerSourceImmutableMsg, body["error"])
	})

	// The stored identity is untouched either way.
	for _, row := range store.triggers {
		if row.ID == triggerID {
			assert.Equal(t, "cron", row.SourceType)
		}
	}

	// Control: a legal patch still applies (the probe must not poison
	// the update path).
	w = doTriggerRequest(t, r, "PUT", "/api/v1/me/triggers/"+triggerID, map[string]any{
		"name": "src-imm-renamed",
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	for _, row := range store.triggers {
		if row.ID == triggerID {
			assert.Equal(t, "src-imm-renamed", row.Name)
		}
	}
}

// --- Ledger item 7c: the create response's two-envelope contract, pinned ---
//
// A documented wontfix (see the PR): webhook-trigger creates answer
// {"trigger": {...}, "webhookUrl": ...} while cron creates answer the
// bare trigger object — same endpoint, two envelopes. Unifying would
// break raw-API consumers (the MCP layer tolerates both); the pin keeps
// the contract explicit so any future unification is a conscious,
// announced change rather than drift.

func TestTriggerCreate_Ledger7c_EnvelopeContractPinned(t *testing.T) {
	store := newMockTriggerStore()
	seedWorkflowWithSchema(t, store, "wf-1", `null`)
	r := setupTriggerRouter(t, store, &mockQuotaChecker{values: map[string]int{}}, &mockEncryptor{})

	w := doTriggerRequest(t, r, "POST", "/api/v1/me/triggers", map[string]any{
		"name": "env-cron", "sourceType": "cron",
		"sourceConfig": map[string]any{"expr": "0 2 * * *"}, "workspaceId": "ws-1",
	})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var bare map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &bare))
	require.NotEmpty(t, bare["id"], "cron create answers the bare trigger object")
	assert.Nil(t, bare["trigger"])
	assert.Nil(t, bare["webhookUrl"])

	w = doTriggerRequest(t, r, "POST", "/api/v1/me/triggers", map[string]any{
		"name": "env-hook", "sourceType": "webhook", "sourceConfig": map[string]any{},
		"workspaceId": "ws-1",
	})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var wrapped map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &wrapped))
	require.NotNil(t, wrapped["trigger"], "webhook create wraps the trigger object")
	require.NotEmpty(t, wrapped["webhookUrl"], "webhook create advertises the hook URL")
	inner, ok := wrapped["trigger"].(map[string]any)
	require.True(t, ok)
	innerID, _ := inner["id"].(string)
	require.NotEmpty(t, innerID)
	assert.Equal(t, "/api/v1/hooks/"+innerID, wrapped["webhookUrl"])
}
