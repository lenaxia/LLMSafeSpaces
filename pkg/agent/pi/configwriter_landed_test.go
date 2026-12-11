// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// configwriter_landed_test.go — the landed-where-read invariant
// (#2164 scope 3, review Am. 3b — acceptance-mandatory): a torn
// render (restart between the per-file atomic writes — each file is
// atomic, there is no cross-file transaction) must be DETECTABLE, and
// the next Apply's full re-render must heal it observably. Plus the
// platform MCP entry's every-render stamping (the pre-marshal-hook
// parity).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

func landedFixtureInput() agent.AgentConfigInput {
	model := agent.ModelSelection("acme/acme-large")
	return agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: agentShapedProviders()},
		Model:     &model,
		AdminPrompt: &agent.AdminPromptChange{
			Text: "You are running inside an LLMSafeSpaces workspace.",
		},
	}
}

// TestConfigLandedWhereRead_CompleteRenderIsLanded: after a full
// render, every manifest receipt matches disk — landed, no tears.
func TestConfigLandedWhereRead_CompleteRenderIsLanded(t *testing.T) {
	w, dir := newTestWriter(t)
	_, err := w.Apply(landedFixtureInput())
	require.NoError(t, err)

	state := w.ConfigLandedWhereRead()
	assert.True(t, state.Landed, "a completed render is landed; state=%+v", state)
	assert.Empty(t, state.Torn)
	assert.Equal(t, dir, state.Location)
}

// TestConfigLandedWhereRead_TornRenderIsDetectable simulates the
// documented failure window (configwriter.go's Apply comment): a
// restart between per-file writes leaves one file from render N and
// the rest from render N-1. The tamper stands in for the partial
// write; the manifest's receipts must flag exactly the torn file.
func TestConfigLandedWhereRead_TornRenderIsDetectable(t *testing.T) {
	w, dir := newTestWriter(t)
	_, err := w.Apply(landedFixtureInput())
	require.NoError(t, err)

	// The tear: settings.json regresses to a PREVIOUS render's bytes
	// (the manifest still certifies the newer render).
	require.NoError(t, os.WriteFile(filepath.Join(dir, "settings.json"),
		[]byte("{\n  \"defaultModel\": \"stale-model\"\n}"), 0o640))

	state := w.ConfigLandedWhereRead()
	assert.False(t, state.Landed, "a torn render must NOT report landed")
	assert.Equal(t, []string{"settings.json"}, state.Torn, "exactly the torn file is named")
}

// TestConfigLandedWhereRead_AbsentFileIsTorn: a receipt for a removed
// file (receipt "absent") flags the file's reappearance — the
// inverse tear.
func TestConfigLandedWhereRead_AbsentFileIsTorn(t *testing.T) {
	w, dir := newTestWriter(t)
	// Providers only: no admin prompt → APPEND_SYSTEM.md removed, its
	// receipt is "absent".
	_, err := w.Apply(agent.AgentConfigInput{Providers: &agent.AgentProvidersChange{
		Providers: agentShapedProviders(),
	}})
	require.NoError(t, err)
	assert.True(t, w.ConfigLandedWhereRead().Landed)

	// The tear: the removed file reappears (a stale mount, a partial
	// rollback).
	require.NoError(t, os.WriteFile(filepath.Join(dir, "APPEND_SYSTEM.md"),
		[]byte("stale prompt"), 0o640))

	state := w.ConfigLandedWhereRead()
	assert.False(t, state.Landed)
	assert.Equal(t, []string{"APPEND_SYSTEM.md"}, state.Torn)
}

// TestConfigLandedWhereRead_NextApplySelfHeals: the observability
// half of Am. 3b — the next resync's Apply re-renders every file and
// the invariant flips back to landed (the "self-heal observable"
// requirement).
func TestConfigLandedWhereRead_NextApplySelfHeals(t *testing.T) {
	w, dir := newTestWriter(t)
	_, err := w.Apply(landedFixtureInput())
	require.NoError(t, err)

	// Tear it.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "models.json"),
		[]byte(`{"providers":{}}`), 0o640))
	require.False(t, w.ConfigLandedWhereRead().Landed)

	// The resync re-apply heals it (the same source set — the resync
	// replays the batch).
	_, err = w.Apply(landedFixtureInput())
	require.NoError(t, err)
	state := w.ConfigLandedWhereRead()
	assert.True(t, state.Landed, "the next Apply's full re-render heals the tear; state=%+v", state)
}

// TestConfigLandedWhereRead_NoManifest: before any render there is
// nothing to certify — not-landed with a reason, never a false
// healthy.
func TestConfigLandedWhereRead_NoManifest(t *testing.T) {
	w, _ := newTestWriter(t)
	state := w.ConfigLandedWhereRead()
	assert.False(t, state.Landed)
	assert.NotEmpty(t, state.Reason)
	assert.Empty(t, state.Torn)
}

// TestConfigLandedWhereRead_UnmanagedFilesAreNotCertified: a
// fileLeave receipt (pi-owned unparseable file) is skipped — the
// invariant vouches only for files the writer renders.
func TestConfigLandedWhereRead_UnmanagedFilesAreNotCertified(t *testing.T) {
	dir := t.TempDir()
	// A corrupt auth.json: the writer leaves it alone (fileLeave).
	require.NoError(t, os.WriteFile(filepath.Join(dir, "auth.json"), []byte("{not json"), 0o640))
	w := NewConfigWriter(dir)
	_, err := w.Apply(agent.AgentConfigInput{Providers: &agent.AgentProvidersChange{
		Providers: agentShapedProviders(),
	}})
	require.NoError(t, err)

	state := w.ConfigLandedWhereRead()
	assert.True(t, state.Landed, "the unmanaged auth.json is not certified; state=%+v", state)
}

// TestWithPlatformMCPEntry_EveryRenderStamp pins the pre-marshal-hook
// parity: the platform entry lands in mcp.json on EVERY render —
// staged branch, raw re-emit branch, and empty (no source at all)
// branch — and a staged clear cannot drop it.
func TestWithPlatformMCPEntry_EveryRenderStamp(t *testing.T) {
	entry := agent.MCPServerEntry{
		Name:      "llmsafespaces",
		Transport: "http",
		URL:       "http://127.0.0.1:4097/v1/mcp",
		Headers:   map[string]string{"Authorization": "Basic cHc6cHc="},
	}

	readEntry := func(t *testing.T, dir string) map[string]struct {
		URL     string            `json:"url"`
		Headers map[string]string `json:"headers"`
	} {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, "mcp.json"))
		require.NoError(t, err)
		var doc struct {
			MCPServers map[string]struct {
				URL     string            `json:"url"`
				Headers map[string]string `json:"headers"`
			} `json:"mcpServers"`
		}
		require.NoError(t, json.Unmarshal(raw, &doc))
		return doc.MCPServers
	}

	t.Run("staged servers render alongside it", func(t *testing.T) {
		w, dir := newTestWriter(t)
		w.platformMCP = entry
		_, err := w.Apply(agent.AgentConfigInput{
			MCPServers: &agent.MCPServerChange{Servers: []agent.MCPServerEntry{
				{Name: "docs", Transport: "http", URL: "https://docs.example.test/mcp"},
			}},
		})
		require.NoError(t, err)
		servers := readEntry(t, dir)
		require.Contains(t, servers, "llmsafespaces")
		assert.Equal(t, "http://127.0.0.1:4097/v1/mcp", servers["llmsafespaces"].URL)
		assert.Equal(t, "Basic cHc6cHc=", servers["llmsafespaces"].Headers["Authorization"])
		require.Contains(t, servers, "docs")
	})

	t.Run("staged clear keeps the platform entry", func(t *testing.T) {
		w, dir := newTestWriter(t)
		w.platformMCP = entry
		_, err := w.Apply(agent.AgentConfigInput{
			MCPServers: &agent.MCPServerChange{Servers: []agent.MCPServerEntry{
				{Name: "docs", Transport: "http", URL: "https://docs.example.test/mcp"},
			}},
		})
		require.NoError(t, err)
		// The clear: an explicit empty staged source (the resync shape).
		_, err = w.Apply(agent.AgentConfigInput{MCPServers: &agent.MCPServerChange{}})
		require.NoError(t, err)
		servers := readEntry(t, dir)
		assert.NotContains(t, servers, "docs", "the staged clear removes the user server")
		assert.Contains(t, servers, "llmsafespaces", "the platform entry is re-stamped — never dropped by a staged clear")
	})

	t.Run("raw section re-emit stamps it", func(t *testing.T) {
		dir := t.TempDir()
		// User-staged servers on disk (no staged source ever).
		require.NoError(t, os.WriteFile(filepath.Join(dir, "mcp.json"),
			[]byte(`{"mcpServers":{"user":{"url":"https://user.example.test/mcp"}}}`), 0o640))
		w := NewConfigWriter(dir)
		w.platformMCP = entry
		_, err := w.Apply(agent.AgentConfigInput{})
		require.NoError(t, err)
		servers := readEntry(t, dir)
		assert.Contains(t, servers, "user", "the captured raw section is re-emitted")
		assert.Contains(t, servers, "llmsafespaces")
	})

	t.Run("no source at all still stamps it", func(t *testing.T) {
		w, dir := newTestWriter(t)
		w.platformMCP = entry
		_, err := w.Apply(agent.AgentConfigInput{})
		require.NoError(t, err)
		servers := readEntry(t, dir)
		assert.Contains(t, servers, "llmsafespaces", "a pinned platform entry renders mcp.json even with no other source")
	})

	t.Run("zero entry pins nothing", func(t *testing.T) {
		w, dir := newTestWriter(t)
		_, err := w.Apply(agent.AgentConfigInput{})
		require.NoError(t, err)
		assert.NoFileExists(t, filepath.Join(dir, "mcp.json"))
	})
}

// TestPlatformMCPEntryTimeout_Renders pins the platform entry's
// long-verb timeout: the platform MCP verbs are either fast or
// legitimately long (compact's synchronous summarization turn — the
// #2282 CompactCallBudget is 10m at the wire ends; call_with_model
// drives real LLM turns). The MCP client's default is 60s; without
// the entry's `timeout`, every long-but-healthy verb times out at the
// CALLER while the server-side budget keeps running (live-verified
// 2026-12-11: a compact landed server-side at ~60s in — the caller
// had already timed out). The render must carry 660 (seconds).
func TestPlatformMCPEntryTimeout_Renders(t *testing.T) {
	entry := agent.MCPServerEntry{
		Name:      "llmsafespaces",
		Transport: "http",
		URL:       "http://127.0.0.1:4097/v1/mcp",
		TimeoutMs: 660_000,
		Headers:   map[string]string{"Authorization": "Basic cHc6cHc="},
	}
	w, dir := newTestWriter(t)
	w.platformMCP = entry
	_, err := w.Apply(agent.AgentConfigInput{})
	require.NoError(t, err)
	raw, err := os.ReadFile(filepath.Join(dir, "mcp.json"))
	require.NoError(t, err)
	var doc struct {
		MCPServers map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
			Timeout int               `json:"timeout"`
		} `json:"mcpServers"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc))
	require.Contains(t, doc.MCPServers, "llmsafespaces")
	assert.Equal(t, 660, doc.MCPServers["llmsafespaces"].Timeout,
		"the platform entry's timeout is 660s — the compact budget + margin; without it long verbs time out at the 60s MCP default")
}
