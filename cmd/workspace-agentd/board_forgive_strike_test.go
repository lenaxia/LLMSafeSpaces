// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// board_forgive_strike_test.go — tsk-fuzzy-rodeo-pricks: board_update_story
// {forgiveStrike:{reason}} is an inline manager control-plane write (no
// patchFile, like the bare criteria check-off), refused for spawned
// board workers.
func TestMCPBoard_ForgiveStrike(t *testing.T) {
	t.Run("manager: inline, no patchFile, rides the manager PATCH verbatim", func(t *testing.T) {
		api, rec := newAutomationAPI(t, 200, `{"id":"t-1"}`)
		setupRenameWorkspaceEnv(t, api)
		_, err := mcpAutomation(context.Background(), mcpTestPassword, "board_update_story", map[string]any{
			"taskId": "tsk-aaaa1111", "forgiveStrike": map[string]any{"reason": "paused_lapse strike"},
			"lsp_injected_session": "ses-orchestrator"})
		require.NoError(t, err, "forgiveStrike is control-plane — no patch file needed")
		assert.Equal(t, http.MethodPatch, rec.method)
		assert.Equal(t, "/internal/v1/automation/board/tasks/tsk-aaaa1111", rec.path)
		var wire map[string]json.RawMessage
		require.NoError(t, json.Unmarshal([]byte(rec.body), &wire))
		assert.JSONEq(t, `{"reason":"paused_lapse strike"}`, string(wire["forgiveStrike"]))
	})

	t.Run("spawned worker: refused, no wire call", func(t *testing.T) {
		api, rec := newAutomationAPI(t, 200, `{}`)
		setupRenameWorkspaceEnv(t, api)
		boardWorkerSessions.record("ses_forgiver_worker")
		_, err := mcpAutomation(context.Background(), mcpTestPassword, "board_update_story", map[string]any{
			"taskId": "tsk-aaaa1111", "forgiveStrike": map[string]any{"reason": "mine"},
			"lsp_injected_session": "ses_forgiver_worker"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "forgiveStrike is a manager action")
		assert.Empty(t, rec.method, "no wire call for the refused call")
	})
}
