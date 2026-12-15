// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNewPiConfigWriter_LinkOwnershipByMode pins the uid-split link
// ownership rule (the 0.44.47 models incident): the sidecar-mode
// construction DEFERS link creation (fs.protected_symlinks — a
// uid-2000-owned link in the world-writable sticky /pi-agent is
// permanently unfollowable by the uid-1000 harness), the
// supervisor-mode construction CREATES the links as its own uid —
// the only owner the harness's reads can follow.
func TestNewPiConfigWriter_LinkOwnershipByMode(t *testing.T) {
	dir := t.TempDir()
	harness := filepath.Join(dir, "pi-agent")
	target := filepath.Join(dir, "targets")
	require.NoError(t, os.MkdirAll(harness, 0o1777))
	t.Setenv(agentConfigTargetDirEnv, target)

	orig := agentdRunsAsSidecar
	t.Cleanup(func() { agentdRunsAsSidecar = orig })

	// The sidecar's shape (uid 2000): deferred — NO link is created.
	agentdRunsAsSidecar = true
	_ = newPiConfigWriter(harness)
	for _, n := range []string{"models.json", "settings.json", "auth.json", "mcp.json", "APPEND_SYSTEM.md"} {
		_, err := os.Lstat(filepath.Join(harness, n))
		assert.True(t, os.IsNotExist(err),
			"sidecar mode must not create the %s link — the uid-1000 supervisor owns them (fs.protected_symlinks)", n)
	}
	// The target dir is still established (the shared-gid render side).
	info, err := os.Stat(target)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o770), info.Mode().Perm())

	// The supervisor's shape (uid 1000): the links are created — and
	// FOLLOWABLE by this process (the kernel's protected_symlinks
	// grants the link's owner; the harness runs as this same uid on
	// the pod). This is the read the pi children perform at spawn.
	agentdRunsAsSidecar = false
	_ = newPiConfigWriter(harness)
	require.NoError(t, os.WriteFile(filepath.Join(target, "settings.json"), []byte(`{}`), 0o640))
	link := filepath.Join(harness, "settings.json")
	existing, err := os.Readlink(link)
	require.NoError(t, err, "supervisor mode creates the link")
	assert.Equal(t, filepath.Join(target, "settings.json"), existing)
	data, err := os.ReadFile(link)
	require.NoError(t, err, "the link owner reads through its own link in the sticky world-writable dir — the incident's exact read")
	assert.Equal(t, `{}`, string(data))
}
