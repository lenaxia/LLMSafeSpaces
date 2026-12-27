// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// workflow_execute_title_test.go — tsk-spurious-wagon-types: the agent
// node's CREATE carries the spec's title to the harness (the board
// spawner's "<short id> <story title>" worker title), on both opencode
// generations. Pre-fix the create always passed "" — every board worker
// was born untitled (and, on 2.x, with the explicit "" that disarmed
// the binary's auto-title), so the sidebar rendered "New chat" rows.

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func titledBoardWorkerBody(title string) string {
	return `{"nodeId":"board-worker","nodeType":"agent","spec":{"prompt":"work the charter","session":"new","title":"` + title + `"},"workflowId":"board:p-1","runId":"t-1-w-tok"}`
}

func TestAgentNode_CreateCarriesSpecTitle(t *testing.T) {
	const title = "tsk-alpha Fix missing session titles"
	for _, tc := range []struct {
		name string
		mk   func(*testing.T) *modelApplyHarness
	}{
		{"opencode 1.x", newModelApplyHarness},
		{"opencode 2.x", newModelApplyHarnessV2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := tc.mk(t)
			pointAgentAddrAt(t, h.srv.URL)
			w := postStampedDispatch(t, titledBoardWorkerBody(title))
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			errCode, detail, sessionID, _, _ := decodeAgentNodeEnvelope(t, w)
			require.Empty(t, errCode, "%s (%s)", w.Body.String(), detail)
			require.NotEmpty(t, sessionID)
			waitForCharter(t, h)
			require.Equal(t, []string{`{"title":"` + title + `"}`}, h.creates(),
				"the worker session is created titled — never left untitled for generation")
		})
	}

	t.Run("untitled spec creates untitled (the key omitted — the harness auto-titles)", func(t *testing.T) {
		h := newModelApplyHarnessV2(t)
		pointAgentAddrAt(t, h.srv.URL)
		w := postStampedDispatch(t, `{"nodeId":"board-worker","nodeType":"agent","spec":{"prompt":"p","session":"new"},"workflowId":"board:p-1","runId":"t-2-w-tok"}`)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		waitForCharter(t, h)
		require.Equal(t, []string{`{}`}, h.creates())
	})
}
