// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
)

// tsk-junior-henna-wounds: the orchestrator tools relay the calling
// session's identity, and delete/archive forward the decision.

func TestMCPDeleteSession_ForwardsTheOrchestratorDecision(t *testing.T) {
	var gotBody string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer api.Close()
	setupPodSessionEnv(t, api)

	_, err := mcpDeleteSessionDecision(context.Background(), mcpTestPassword, "ses-1", "ses-other",
		opencode.OrchestratorDecision{Successor: "ses-2"})
	require.NoError(t, err)
	assert.Contains(t, gotBody, `"successor":"ses-2"`)

	_, err = mcpDeleteSessionDecision(context.Background(), mcpTestPassword, "ses-1", "ses-other",
		opencode.OrchestratorDecision{Replace: "fresh"})
	require.NoError(t, err)
	assert.Contains(t, gotBody, `"replace":"fresh"`)

	_, err = mcpDeleteSession(context.Background(), mcpTestPassword, "ses-1", "ses-other")
	require.NoError(t, err)
	assert.NotContains(t, gotBody, "successor")
	assert.NotContains(t, gotBody, "replace", "an ordinary delete carries no decision keys")
}

func TestMCPDeleteSession_Surfaces409NeedsDecision(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"code":"orchestrator_delete_needs_decision","options":["successor","replace=fresh"]}`))
	}))
	defer api.Close()
	setupPodSessionEnv(t, api)

	_, err := mcpDeleteSession(context.Background(), mcpTestPassword, "ses-orch", "ses-other")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "orchestrator_delete_needs_decision")
	assert.Contains(t, err.Error(), "replace=fresh")
}

func TestMCPSessionOrchestratorTools_RelayTheCaller(t *testing.T) {
	var gotQuery, gotBody string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/internal/v1/session-orchestrator", r.URL.Path)
		if r.Method == http.MethodGet {
			gotQuery = r.URL.RawQuery
			_, _ = w.Write([]byte(`{"sessionId":"ses-me","state":"set","you":true}`))
			return
		}
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		_, _ = w.Write([]byte(`{"sessionId":"ses-2","state":"set"}`))
	}))
	defer api.Close()
	setupPodSessionEnv(t, api)

	out, err := callMCPTool(context.Background(), mcpTestPassword, "session_get_orchestrator", map[string]any{"lsp_injected_session": "ses-me"})
	require.NoError(t, err, "the tool is routed by the dispatcher")
	assert.Contains(t, out, `"you":true`)
	assert.Contains(t, gotQuery, "callerSessionID=ses-me")
	assert.Contains(t, gotQuery, "workspaceID=ws-1")

	out, err = mcpSessionSetOrchestrator(context.Background(), mcpTestPassword, "ses-2", "ses-me", "ses-me")
	require.NoError(t, err)
	assert.Contains(t, out, `"sessionId":"ses-2"`)
	assert.Contains(t, gotBody, `"callerSessionID":"ses-me"`)
	assert.Contains(t, gotBody, `"sessionID":"ses-2"`)
	assert.Contains(t, gotBody, `"expected":"ses-me"`)

	_, err = mcpSessionSetOrchestrator(context.Background(), mcpTestPassword, "  ", "", "ses-me")
	require.Error(t, err)
}

// TestMCPBulkDelete_OrchestratorRefusalIsNotTransient — the bulk twins
// carry no decision, so the platform's deterministic 409 renders as its
// own item class, never the retry-converges internal_error.
func TestMCPBulkDelete_OrchestratorRefusalIsNotTransient(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), `"sessionID":"ses-orch"`) {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"code":"orchestrator_delete_needs_decision"}`))
			return
		}
		if r.URL.Path == "/internal/v1/session-archived" {
			_, _ = w.Write([]byte(`{"archived":["ses-plain"]}`))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer api.Close()
	setupPodSessionEnv(t, api)

	for name, run := range map[string]func() (string, error){
		"delete": func() (string, error) {
			return mcpDeleteSessionBulk(context.Background(), mcpTestPassword, []any{"ses-orch", "ses-plain"}, "ses-other")
		},
		"archive": func() (string, error) {
			return mcpSessionArchiveBulk(context.Background(), mcpTestPassword, []any{"ses-orch", "ses-plain"}, true)
		},
	} {
		out, err := run()
		require.NoError(t, err, name)
		var res struct {
			Results []map[string]any `json:"results"`
		}
		require.NoError(t, json.Unmarshal([]byte(out), &res), name)
		require.Len(t, res.Results, 2, name)
		assert.Equal(t, "failed", res.Results[0]["status"], name)
		itemErr, _ := res.Results[0]["error"].(map[string]any)
		assert.Equal(t, sessionBulkErrOrchestrator, itemErr["code"], name)
		assert.Contains(t, itemErr["detail"], "successor", name)
		assert.Equal(t, "done", res.Results[1]["status"], name)
	}
}
