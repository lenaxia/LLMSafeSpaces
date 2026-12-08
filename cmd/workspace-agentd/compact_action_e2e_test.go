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

	"fmt"

	"connectrpc.com/connect"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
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

// incapableSeam wraps the real loopback opencode client with a
// HYPOTHETICAL third arm's compaction verdict: SessionSummarize
// returns the typed ErrSeamUnsupported and the capability probe
// reports false. NO in-tree arm behaves this way anymore — pi's
// SeamBridgeClient drives the real compact command (#2222) and
// opencode answers true — but the claret-persimmon guard must hold
// for any FUTURE arm without a compaction verb, so this fake stands
// in for one. Everything else rides the wrapped client.
type incapableSeam struct {
	*opencode.Client
}

func (incapableSeam) SessionSummarize(ctx context.Context, sessionID, providerID, modelID string) error {
	return fmt.Errorf("harness-x: manual compaction is not a harness-x command: %w", agent.ErrSeamUnsupported)
}

func (incapableSeam) SessionCompactionCapable() bool { return false }

// TestCompactSession_IncapableArm_RefusesEvenWhenBusy pins the
// 2026-12-07 claret-persimmon finding: the MCP compact tool on a busy
// pi session answered {"status":"scheduled"} and the detached
// goroutine swallowed the arm's typed ErrSeamUnsupported into a
// sidecar WARN — the tool promised a boundary compaction that could
// never run, and the turn-end arrived with nothing. An arm with no
// compaction verb must REFUSE at call time, busy or not.
func TestCompactSession_IncapableArm_RefusesEvenWhenBusy(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("one")
	f.busySet[s1] = true
	withAgentServer(t, f.handler(t))
	seam := incapableSeam{opencode.NewLoopbackClient(getAgentAddr(), mcpTestPassword)}

	status, err := compactSession(context.Background(), seam, s1, "p/vision")
	require.Error(t, err, "an incapable arm must refuse, never answer scheduled")
	require.Empty(t, status)
	require.ErrorIs(t, err, agent.ErrSeamUnsupported, "the refusal is the typed seam verdict (the loud-fail contract)")
	assert.Nil(t, f.lastSummary(s1), "no summarize may fire on an incapable arm")
}

// TestCompactSession_ModelLookupResolvesPhrase pins the id-space half
// of the same finding: busy-resolution emits PHRASES (the #1816
// emission closure) while the arm's SessionList speaks harness ids —
// the model fallback answered "has no current model" for a session
// whose model the list DID carry, under the other key space. The
// fallback must translate the phrase through the short-id replica
// before giving up.
func TestCompactSession_ModelLookupResolvesPhrase(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("one")
	withAgentServer(t, f.handler(t))

	old := sessionShortIDsAtomic.Swap(&sessionShortIDStore{byShort: map[string]string{"silver-fox-leaps": s1}, bySession: map[string]string{s1: "silver-fox-leaps"}})
	t.Cleanup(func() { sessionShortIDsAtomic.Store(old) })

	status, err := compactSession(context.Background(), seamClientWithPassword(mcpTestPassword), "silver-fox-leaps", "")
	require.NoError(t, err, "the phrase-resolved model fallback must find the harness-keyed row: %v", err)
	require.Equal(t, "compacted", status)
	// The summarize must land under the RESOLVED harness id — the wire
	// speaks harness ids only (POST /session/{id}/summarize 404s on
	// phrases on the real harness); the phrase is caller-facing text.
	summary := f.lastSummary(s1)
	require.NotNil(t, summary, "the summarize fired under the resolved harness id")
	assert.Equal(t, "p", summary["providerID"], "the model resolved through the phrase→harness translation")
	assert.Equal(t, "text", summary["modelID"])
	assert.Nil(t, f.lastSummary("silver-fox-leaps"), "no phrase-keyed summarize may hit the wire")
}

// TestCompactSession_BusyPhraseResolvesToHarnessID pins the r1 review's
// finding: the Act /compact route delivers the platform PHRASE
// verbatim — the busy map is harness-id-keyed (GET /session/status),
// so a phrase-keyed lookup read a BUSY session as idle and the
// synchronous POST /session/{phrase}/summarize would 404 on the real
// harness. A phrase-addressed BUSY target must read busy (scheduled,
// detached) and the detached summarize must land under the resolved
// harness id.
func TestCompactSession_BusyPhraseResolvesToHarnessID(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("one")
	f.busySet[s1] = true
	withAgentServer(t, f.handler(t))

	old := sessionShortIDsAtomic.Swap(&sessionShortIDStore{byShort: map[string]string{"amber-vulture-rises": s1}, bySession: map[string]string{s1: "amber-vulture-rises"}})
	t.Cleanup(func() { sessionShortIDsAtomic.Store(old) })

	start := time.Now()
	status, err := compactSession(context.Background(), seamClientWithPassword(mcpTestPassword), "amber-vulture-rises", "p/vision")
	require.NoError(t, err)
	require.Less(t, time.Since(start), time.Second, "a busy target schedules — the caller must not block")
	require.Equal(t, "scheduled", status, "the phrase must resolve BEFORE the busy verdict — a busy session never reads idle through the id-space gap")

	// The detached fire lands under the resolved harness id.
	require.Eventually(t, func() bool {
		return f.lastSummary(s1) != nil
	}, 5*time.Second, 50*time.Millisecond, "the detached summarize must land under the resolved harness id")
	assert.Equal(t, "p", f.lastSummary(s1)["providerID"])
	assert.Nil(t, f.lastSummary("amber-vulture-rises"), "no phrase-keyed summarize may hit the wire")
}
