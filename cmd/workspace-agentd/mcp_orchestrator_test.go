// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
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
