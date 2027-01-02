// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// boot_harness_pi_password_test.go — the 2026-12-27 sidecar canary's
// pi leg: agentd in the uid-2000 sidecar logged "materialize: password
// read failed, pi MCP entry not stamped: open /sandbox-cfg/password:
// permission denied" on a FRESH-PVC pi workspace (57d76dfa). The file
// is 0600 uid 1000 by design 0051 (the sidecar's credential channel is
// ENV); the pi arm read the file only, bypassing #2169's
// resolveAgentPasswordFrom fallback the opencode arm already used.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func piPlatformMCPEntry(t *testing.T, agentDir string) (map[string]any, bool) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(agentDir, "mcp.json"))
	require.NoError(t, err)
	var doc struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc), "mcp.json=%s", raw)
	e, ok := doc.MCPServers[platformMCPServerName]
	return e, ok
}

// Sidecar topology: the password file is unreadable to this uid (absent
// here — the same failure class) and the controller-projected
// AGENTD_SIDECAR_PASSWORD is present → the platform entry is stamped
// with the Basic credential.
func TestMaterializePi_SidecarEnvPasswordStampsPlatformMCPEntry(t *testing.T) {
	agentDir := t.TempDir()
	from := piMaterializeFixture(t, agentDir)
	withPasswordFileAt(t, filepath.Join(t.TempDir(), "unreadable-password"))
	t.Setenv("AGENTD_SIDECAR_PASSWORD", "sidecar-env-pw")

	var stderr bytes.Buffer
	require.Equal(t, 0, runMaterializeCommand([]string{"--from", from}, nil, &stderr), "stderr=%s", stderr.String())
	assert.NotContains(t, stderr.String(), "pi MCP entry not stamped")

	entry, ok := piPlatformMCPEntry(t, agentDir)
	require.True(t, ok, "the platform MCP entry must land in the pi sidecar's mcp.json")
	headers, _ := entry["headers"].(map[string]any)
	assert.Equal(t, "Basic "+basicAuth("sidecar-env-pw"), headers["Authorization"])
}

// Single-container topology is unchanged: the file channel wins.
func TestMaterializePi_FilePasswordStillPrimary(t *testing.T) {
	agentDir := t.TempDir()
	from := piMaterializeFixture(t, agentDir)
	pwFile := filepath.Join(t.TempDir(), "password")
	require.NoError(t, os.WriteFile(pwFile, []byte("file-pw\n"), 0o600))
	withPasswordFileAt(t, pwFile)
	t.Setenv("AGENTD_SIDECAR_PASSWORD", "")

	var stderr bytes.Buffer
	require.Equal(t, 0, runMaterializeCommand([]string{"--from", from}, nil, &stderr), "stderr=%s", stderr.String())
	entry, ok := piPlatformMCPEntry(t, agentDir)
	require.True(t, ok)
	headers, _ := entry["headers"].(map[string]any)
	assert.Equal(t, "Basic "+basicAuth("file-pw"), headers["Authorization"])
}

// Neither channel: no entry (never an enabled-but-unauthenticated one,
// #847) and the loud warning.
func TestMaterializePi_NoPasswordChannelStampsNoEntry(t *testing.T) {
	agentDir := t.TempDir()
	from := piMaterializeFixture(t, agentDir)
	withPasswordFileAt(t, filepath.Join(t.TempDir(), "absent"))
	t.Setenv("AGENTD_SIDECAR_PASSWORD", "")

	var stderr bytes.Buffer
	require.Equal(t, 0, runMaterializeCommand([]string{"--from", from}, nil, &stderr), "stderr=%s", stderr.String())
	assert.Contains(t, stderr.String(), "pi MCP entry not stamped")
	_, ok := piPlatformMCPEntry(t, agentDir)
	assert.False(t, ok)
}
