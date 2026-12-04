// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// compact_action_e2e_test.go — #2145's full-chain pin. The unimplemented
// symptom lived at the AUTHORITY gate: the boot capability report (built
// by opencodeActionSurface from the route probe) did not declare
// action.compact because the probe measured the absent V2
// /api/session/:id/compact endpoint, so Authority.Act answered
// notSupported (connect.CodeUnimplemented → the API's 501) BEFORE the
// actor ever ran — while the MCP tool compacted the same sessions over
// the V1 summarize route.
//
// This file exercises the whole agentd chain with production wiring:
//
//	newStateAuthority (real opencodeActionSurface probe + capability
//	  report + actor) → Authority.Act (the gate that 501'd) →
//	  opencodeActor → compactSession → POST /session/:id/summarize
//
// against the fakeAgent harness, which serves ONLY the V1 routes — the
// pinned 1.18.15 shape (no /api/session/:id/compact). The legs on either
// side are pinned by their own tests: the frontend's POST {"compact":{}}
// (slashCommands.wiring.test.ts), the API's verbatim union forward
// (proxy_actions_test.go), and the MCP tool's identical mechanism
// (mcp_tools_test.go TestMCPCompact_*).
// with2145Harness wraps the fakeAgent with the boot legs the production
// wiring performs before any action: the harness health probe and the
// switchAgent V2 route probe. The V2 namespace answers 204 (catch-all —
// route absent), encoding the pinned 1.18.15 shape the #2145 symptom
// lived in: no /api/session/:id/compact, so the old probe left
// action.compact undeclared and the typed action 501'd.
func with2145Harness(t *testing.T, f *fakeAgent) {
	t.Helper()
	base := f.handler(t)
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/global/health":
			_ = json.NewEncoder(w).Encode(map[string]any{"healthy": true, "version": "1.18.15"})
		case strings.HasPrefix(r.URL.Path, "/api/session/"):
			// The V2 namespace is absent on the pinned harness.
			w.WriteHeader(http.StatusNoContent)
		default:
			base(w, r)
		}
	})
}

func TestAuthorityAct_Compact_EndToEnd(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("one")
	with2145Harness(t, f)

	// Production wiring: the real boot probe runs against the fake
	// harness — switchAgent's V2 route is absent here, and (the fix)
	// compact no longer depends on any V2 route.
	t.Setenv("LLMSAFESPACES_PLATFORM_DIR", t.TempDir())
	const password = mcpTestPassword
	client := &OpenCodeClient{password: password, client: &http.Client{Timeout: 5 * time.Second}}
	authority := newStateAuthority(client, password, "")
	require.NotNil(t, authority)
	t.Cleanup(func() { _ = authority.Close() })

	// The exact request shape the frontend's /compact command produces
	// (the API injects sessionId; the union member is {"compact":{}}).
	res, err := authority.Act(context.Background(), connect.NewRequest(&abiv1.ActionRequest{
		SessionId: s1,
		Action:    &abiv1.ActionRequest_Compact{Compact: &abiv1.CompactAction{}},
	}))

	// The #2145 symptom was here: connect.CodeUnimplemented (the API's
	// 501 not_supported). Now the action executes.
	require.NoError(t, err, "the compact action must not surface unimplemented (#2145)")
	require.NotNil(t, res.Msg.GetCompact())

	// The compaction is observable on the harness wire: the summarize
	// write landed with the session's current model — the SAME
	// mechanism the MCP tool rides.
	summary := f.lastSummary(s1)
	require.NotNil(t, summary, "compaction must land (POST /session/:id/summarize)")
	assert.Equal(t, "p", summary["providerID"])
	assert.Equal(t, "text", summary["modelID"])
}

// TestAuthorityAct_Compact_BusySchedules: a busy session's compaction
// runs at the turn boundary — Authority.Act returns immediately (the
// single-flight lock is held only briefly; the summarize is fired
// detached by compactSession), exactly the MCP tool's semantics.
func TestAuthorityAct_Compact_BusySchedules(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("mine")
	f.busySet[s1] = true
	with2145Harness(t, f)

	t.Setenv("LLMSAFESPACES_PLATFORM_DIR", t.TempDir())
	const password = mcpTestPassword
	client := &OpenCodeClient{password: password, client: &http.Client{Timeout: 5 * time.Second}}
	authority := newStateAuthority(client, password, "")
	require.NotNil(t, authority)
	t.Cleanup(func() { _ = authority.Close() })

	start := time.Now()
	res, err := authority.Act(context.Background(), connect.NewRequest(&abiv1.ActionRequest{
		SessionId: s1,
		Action:    &abiv1.ActionRequest_Compact{Compact: &abiv1.CompactAction{}},
	}))
	require.NoError(t, err)
	require.NotNil(t, res.Msg.GetCompact())
	assert.Less(t, time.Since(start), time.Second, "a busy target schedules at the turn boundary — Act must not block")

	require.Eventually(t, func() bool { return f.lastSummary(s1) != nil },
		5*time.Second, 50*time.Millisecond, "the detached compaction must fire")
}
