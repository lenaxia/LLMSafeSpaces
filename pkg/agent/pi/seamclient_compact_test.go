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
	"testing"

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
