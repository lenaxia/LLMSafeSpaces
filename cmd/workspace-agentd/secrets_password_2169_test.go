// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// secrets_password_2169_test.go — #2169 (parent #2164, review Am. 7)
// pins: the materialize password read's topology. The sidecar (uid
// 2000) cannot read /sandbox-cfg/password (0600 uid-1000 — installed
// by the uid-1000 platform-init), so the read failed on EVERY sidecar
// pod and the platform MCP entry was stamped DISABLED (the warn:
// "materialize: password read failed, MCP entry stamped disabled: open
// /sandbox-cfg/password: permission denied"). On opencode pods the
// ensureBootAgentConfig re-stamp (env password) self-healed the entry;
// on pi pods nothing re-stamped it — the platform MCP surface (the
// ONLY heartbeat source for board claims on pi, 0073 §3.4) never
// landed. The fix: the read resolves the credential through the
// sidecar's documented ENV channel (AGENTD_SIDECAR_PASSWORD, wired by
// the controller from the same Secret) when the file channel is
// unavailable — harness-blind, so the read behaves identically across
// harness types (the Am. 7 pin).

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// withPasswordFileAt redirects the materialize password file path (the
// passwordFileTestPath override, the freeModelsTestPath pattern) for the
// duration of the test — the arms under test need the file channel to be
// deterministically present or absent.
func withPasswordFileAt(t *testing.T, path string) {
	t.Helper()
	orig := passwordFileTestPath
	passwordFileTestPath = path
	t.Cleanup(func() { passwordFileTestPath = orig })
}

// TestApplyPreBootRelay_SidecarEnvPasswordStampsCredentialedEntry is
// the born-red #2169 pin: the sidecar-topology read (file channel
// unavailable, env channel present) must stamp the platform MCP entry
// ENABLED with the Basic credential — at HEAD it stamped DISABLED.
func TestApplyPreBootRelay_SidecarEnvPasswordStampsCredentialedEntry(t *testing.T) {
	withFreeModelsAtTmp(t, mustCatalogBytes(t, "ring-2.6-1t-free"))
	// The production sidecar's arm: /sandbox-cfg/password unreadable
	// cross-uid (absent here — the same failure class), the
	// controller-wired env credential present.
	withPasswordFileAt(t, filepath.Join(t.TempDir(), "absent-password"))
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "agent-config.json")
	require.NoError(t, os.WriteFile(cfgPath, []byte(`{"$schema":"x"}`), 0o600))
	// auth.json absent → no personal-key skip; HOME under the temp dir
	// so preBootAuthJSONPath resolves inside the sandbox.

	t.Setenv("INFERENCE_RELAY_BASEURL", "https://relay.example/")
	t.Setenv("AGENTD_SIDECAR_PASSWORD", "sidecar-env-pw")

	cfg := materializeConfig{home: dir, agentConfigPath: cfgPath}
	var stderr bytes.Buffer
	require.True(t, applyPreBootRelay(&stderr, cfg, zap.NewNop()),
		"the pre-boot relay apply itself must succeed; only the password stamp is under test")

	entry := platformMCPEntryFromConfig(t, cfgPath)
	assert.Equal(t, true, entry["enabled"],
		"the sidecar's env credential must stamp the platform MCP entry ENABLED — a disabled entry means board claims on pi have no heartbeat source")
	headers, ok := entry["headers"].(map[string]any)
	require.True(t, ok, "the credentialed entry carries the Basic header (#847)")
	assert.Equal(t, "Basic "+basicAuth("sidecar-env-pw"), headers["Authorization"])
}

// TestApplyPreBootRelay_NoCredentialChannel_StillStampsDisabled pins
// the preserved degraded arm: neither channel available → the entry is
// stamped DISABLED (never an enabled-but-unauthenticated entry that
// would 401 every call, #847) with the operator-visible warn.
func TestApplyPreBootRelay_NoCredentialChannel_StillStampsDisabled(t *testing.T) {
	withFreeModelsAtTmp(t, mustCatalogBytes(t, "ring-2.6-1t-free"))
	withPasswordFileAt(t, filepath.Join(t.TempDir(), "absent-password"))
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "agent-config.json")
	require.NoError(t, os.WriteFile(cfgPath, []byte(`{"$schema":"x"}`), 0o600))

	t.Setenv("INFERENCE_RELAY_BASEURL", "https://relay.example/")
	// No AGENTD_SIDECAR_PASSWORD, no readable file: the no-channel arm.

	cfg := materializeConfig{home: dir, agentConfigPath: cfgPath}
	var stderr bytes.Buffer
	require.True(t, applyPreBootRelay(&stderr, cfg, zap.NewNop()))

	entry := platformMCPEntryFromConfig(t, cfgPath)
	assert.Equal(t, false, entry["enabled"])
	assert.NotContains(t, entry, "headers")
	assert.Contains(t, stderr.String(), "password read failed",
		"the no-channel arm keeps its operator-visible warn")
}

// TestResolveAgentPasswordFrom_HarnessBlind is the Am. 7 parity pin:
// the resolution is keyed on the pod TOPOLOGY (file channel for
// uid-1000 spaces, env channel for the sidecar's uid-2000 space),
// never on the harness — identical inputs resolve identically whether
// the pod runs opencode or pi.
func TestResolveAgentPasswordFrom_HarnessBlind(t *testing.T) {
	for _, harness := range []string{"", "pi", "opencode"} {
		t.Run("harness="+harness, func(t *testing.T) {
			if harness != "" {
				t.Setenv(agentd.EnvAgentdHarness, harness)
			}
			t.Setenv("AGENTD_SIDECAR_PASSWORD", "env-pw")
			pw, err := resolveAgentPasswordFrom(filepath.Join(t.TempDir(), "absent-password"), os.Getenv)
			require.NoError(t, err)
			assert.Equal(t, "env-pw", pw,
				"the password resolution must not branch on the harness — the read behaves identically across harness types")
		})
	}
}

// TestResolveAgentPasswordFrom_FileChannelWins pins the channel
// precedence: a readable file wins over the env — the single-container
// (uid-1000) doctrine stays primary and its behavior is byte-identical
// (the env is unset in that topology anyway).
func TestResolveAgentPasswordFrom_FileChannelWins(t *testing.T) {
	pwFile := filepath.Join(t.TempDir(), "password")
	require.NoError(t, os.WriteFile(pwFile, []byte("file-pw\n"), 0o600))
	t.Setenv("AGENTD_SIDECAR_PASSWORD", "env-pw")

	pw, err := resolveAgentPasswordFrom(pwFile, os.Getenv)
	require.NoError(t, err)
	assert.Equal(t, "file-pw", pw)
}

// TestResolveAgentPasswordFrom_NoChannelErrors pins the failure arm:
// neither channel available → the original file error surfaces (the
// caller stamps the disabled entry and warns).
func TestResolveAgentPasswordFrom_NoChannelErrors(t *testing.T) {
	_, err := resolveAgentPasswordFrom(filepath.Join(t.TempDir(), "absent-password"), func(string) string { return "" })
	require.Error(t, err)
}

// platformMCPEntryFromConfig extracts the built-in llmsafespaces MCP
// entry from a written agent-config.json (the pre-marshal hook's
// stamp).
func platformMCPEntryFromConfig(t *testing.T, path string) map[string]any {
	t.Helper()
	cfg := readAgentConfig(t, path)
	mcp, ok := cfg["mcp"].(map[string]any)
	require.True(t, ok, "agent-config.json must carry the mcp section")
	entry, ok := mcp["llmsafespaces"].(map[string]any)
	require.True(t, ok, "the platform MCP entry must be present")
	return entry
}
