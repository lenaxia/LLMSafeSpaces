// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// seamclient_compact_test.go — the pi seam arm's compaction verb pins
// (#2222's compact-verb closure). The pinned binary (v1.5.2,
// re-verified identical on the now-pinned v1.8.0) serves
// the compact RPC command (rpc-commands.md #compact); the seam's
// SessionSummarize IS that command. Pins: the capability probe
// answers true (the parity audit's "pi has no manual compaction verb"
// was a mis-read of the pinned surface), the outgoing wire is exactly
// {"type":"compact"} (no model routing — pi summarizes with the
// session's current model), and a provider/model override is refused
// typed (never silently dropped). The busy/queueing POLICY lives in
// compactSession (cmd/workspace-agentd/compact.go — the ONE
// mechanism); these pins hold the arm's VERB honest.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// newSeamFixtureClient builds the seam arm over the recorded-fixture
// transport (the same construction stance the contract suite rides).
func newSeamFixtureClient(t *testing.T) (*SeamBridgeClient, *fixtureTransport) {
	t.Helper()
	ft := newFixtureTransport(t)
	return &SeamBridgeClient{a: NewAdapter(ft, nil), t: ft, logger: zap.NewNop()}, ft
}

// TestSeamClient_CompactionCapable pins the capability probe: pi HAS
// a manual compaction verb. Born-red: the probe answered false (the
// declared-divergence posture) and compactSession refused every pi
// compaction with the bare "this harness has no compaction verb"
// verdict before any branch ran — exactly the live report.
func TestSeamClient_CompactionCapable(t *testing.T) {
	c, _ := newSeamFixtureClient(t)
	require.True(t, c.SessionCompactionCapable(),
		"pi's compact RPC command IS a manual compaction verb (rpc-commands.md #compact, pinned v1.8.0 (verified identical on v1.5.2))")
}

// TestSeamClient_SessionSummarize_CompactCommand pins the verb's
// wire: one {"type":"compact"} command against the session's child,
// success-envelope-gated (a success:false verdict — "Already
// compacted", "Nothing to compact (session too small)", "No model
// selected" — surfaces through the piCallError family).
func TestSeamClient_SessionSummarize_CompactCommand(t *testing.T) {
	c, ft := newSeamFixtureClient(t)
	err := c.SessionSummarize(context.Background(), fixtureSessionID, "", "")
	require.NoError(t, err)

	cmd := ft.lastCommand(fixtureSessionID, "compact")
	require.NotNil(t, cmd, "the compact command must be issued")
	require.Equal(t, map[string]any{"type": "compact"}, cmd,
		"the outgoing wire is exactly the compact command — pi takes no model, no instructions, from this seam")
}

// TestSeamClient_SessionSummarize_ModelOverrideRefused pins the
// override refusal at the SEAM (defense in depth under
// compactSession's own refusal): pi's compact carries no
// per-compaction model — the override is refused typed, never
// silently dropped (the A8 posture: refusing the parameter, never a
// silent approximation of it).
func TestSeamClient_SessionSummarize_ModelOverrideRefused(t *testing.T) {
	c, ft := newSeamFixtureClient(t)
	err := c.SessionSummarize(context.Background(), fixtureSessionID, "p", "vision")
	require.Error(t, err)
	require.Contains(t, err.Error(), "session's current model", "the refusal names pi's real behavior")
	require.Contains(t, err.Error(), "omit model", "the refusal is actionable")
	require.Nil(t, ft.lastCommand(fixtureSessionID, "compact"),
		"no compact may hit the wire under a refused override")
}

// TestSeamClient_SessionSummarize_UnknownSessionRefused pins the id
// guard: the seam validates the session id BEFORE any wire call (the
// transport's charset contract — an id pi could never accept fails
// fast, never at the child).
func TestSeamClient_SessionSummarize_UnknownSessionRefused(t *testing.T) {
	c, ft := newSeamFixtureClient(t)
	err := c.SessionSummarize(context.Background(), "not a pi id!", "", "")
	require.Error(t, err)
	require.Nil(t, ft.lastCommand("not a pi id!", "compact"))
}

// TestSeamClient_SessionSummarize_BenignVerdictsAreSuccess pins the
// retry-after-success shape (the 2026-12-11 incident's second act):
// pi's compact answers success:false "Already compacted" when the
// session is already in the compacted state (and "Nothing to compact
// (session too small)" below its floor) — postconditions that already
// HOLD, not failures. The seam maps them to success so every compact
// caller (the idle arm, the boundary watcher's fire, the MCP tool)
// answers the goal-state verdict instead of a 502-class error a
// confused retry would keep hitting.
func TestSeamClient_SessionSummarize_BenignVerdictsAreSuccess(t *testing.T) {
	for _, tc := range []struct{ verdict, why string }{
		{"Already compacted", "a retry after a compaction that completed"},
		{"Nothing to compact (session too small)", "a session below pi's compaction floor"},
	} {
		t.Run(tc.verdict, func(t *testing.T) {
			c, ft := newSeamFixtureClient(t)
			ft.armVerdict("compact", tc.verdict)
			err := c.SessionSummarize(context.Background(), fixtureSessionID, "", "")
			require.NoError(t, err,
				"pi's %q verdict means the compaction postcondition already holds (%s) — done, not failed", tc.verdict, tc.why)
			require.NotNil(t, ft.lastCommand(fixtureSessionID, "compact"),
				"the compact command must still hit the wire — the verdict is pi's answer, never a skipped call")
		})
	}
}

// TestSeamClient_SessionSummarize_ActionableVerdictStaysError pins the
// refusal family that stays an error: "No model selected" names a real
// defect (the session has no current model to summarize with) and an
// unknown verdict is never silently flattened into success.
func TestSeamClient_SessionSummarize_ActionableVerdictStaysError(t *testing.T) {
	for _, verdict := range []string{"No model selected", "banana verdict"} {
		t.Run(verdict, func(t *testing.T) {
			c, ft := newSeamFixtureClient(t)
			ft.armVerdict("compact", verdict)
			err := c.SessionSummarize(context.Background(), fixtureSessionID, "", "")
			require.Error(t, err,
				"a verdict outside the benign family stays an error — the caller must see pi's refusal text")
			require.Contains(t, err.Error(), verdict, "pi's own text surfaces verbatim")
		})
	}
}

// TestBridgeSessionClient_CompactRidesTheSlowDoer pins the wire
// routing: compact is the one command whose response envelope arrives
// only after a full LLM summarization turn (the 2026-12-11 incident:
// 57s live), so it rides the compact-budget doer while every other
// command stays on the bounded 120s-class client.
func TestBridgeSessionClient_CompactRidesTheSlowDoer(t *testing.T) {
	const delay = 300 * time.Millisecond
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(delay)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"type":"response","command":"compact","success":true}`))
	}))
	t.Cleanup(srv.Close)

	c := &bridgeSessionClient{
		doer:      &http.Client{Timeout: 60 * time.Millisecond},
		slow:      &http.Client{Timeout: 2 * time.Second},
		tgt:       target{baseURL: srv.URL},
		sessionID: "aaaabbbb-cccc-dddd-eeee-ffff00002222",
	}
	if _, err := c.Call(context.Background(), map[string]any{"type": "compact"}); err != nil {
		t.Fatalf("compact must ride the compact-budget doer (the response arrives only after the summarization turn): %v", err)
	}
	if _, err := c.Call(context.Background(), map[string]any{"type": "get_state"}); err == nil {
		t.Fatal("every other command stays on the bounded doer — only compact rides the slow one")
	}
}

// TestTransport_SlowDoerCarriesCompactBudget pins the production
// constructions: both transports (the in-pod loopback the agentd seam
// client drives, and the API-side pod transport) arm the compact
// doer with the ONE shared budget, and the fast doers stay the
// bounded 120s client (compact is the only command promoted).
func TestTransport_SlowDoerCarriesCompactBudget(t *testing.T) {
	lt := newLoopbackTransport("http://127.0.0.1:4096", "pw")
	require.Equal(t, CompactCallBudget, lt.slowClient.Timeout,
		"the loopback compact doer carries the shared compact budget")
	require.Equal(t, 120*time.Second, lt.client.Timeout,
		"the loopback fast doer stays the bounded client")

	pt := NewPodTransport(nil, nil, zap.NewNop())
	require.Equal(t, CompactCallBudget, pt.slowClient.Timeout,
		"the pod transport's compact doer carries the shared compact budget")
	require.Equal(t, 120*time.Second, pt.client.Timeout,
		"the pod transport's fast doer stays the bounded client")
}
