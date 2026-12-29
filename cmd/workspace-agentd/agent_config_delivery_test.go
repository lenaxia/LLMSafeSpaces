// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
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
	// The target dir is still established (the /tmp discipline: both
	// uids create, the sticky bit protects the side's renders).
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

// TestForeignLinkConflict_SurfacesOnHealthz pins the #2348 seam: the
// supervisor's boot link pass records a foreign-owned link (the
// fs.protected_symlinks class), and the set REACHES healthz's
// configConflicts — the supervisor's own healthz via the process
// global, the sidecar topology's via the status mirror. The record is
// otherwise boot-log-only: the store the pass runs on is discarded.
func TestForeignLinkConflict_SurfacesOnHealthz(t *testing.T) {
	conflicts := []agentd.AgentConfigConflict{{
		File:   "models.json",
		Path:   "/pi-agent/models.json",
		Reason: "foreign_link_unfollowable",
		Detail: "fs.protected_symlinks denies the harness uid",
	}}
	supervisorLinkConflicts.Store(&conflicts)
	t.Cleanup(func() { supervisorLinkConflicts.Store(nil) })

	// The supervisor's own healthz: deps carry no mirror — the global
	// is the source.
	deps := serverDeps{}
	snapshot := agentConfigConflictSnapshotFor(deps)
	got := snapshot()
	require.Len(t, got, 1, "the supervisor's global surfaces on its own healthz")
	assert.Equal(t, "foreign_link_unfollowable", got[0].Reason)

	// The SIDECAR topology: the status mirror overrides the (empty)
	// global — the sidecar's process global is not the supervisor's.
	supervisorLinkConflicts.Store(nil)
	deps = serverDeps{supervisorLinkConflicts: func() []agentd.AgentConfigConflict { return conflicts }}
	got = agentConfigConflictSnapshotFor(deps)()
	require.Len(t, got, 1, "the sidecar's status mirror surfaces the same set")
	assert.Equal(t, "models.json", got[0].File)
}

// TestSupervisorBootEnsure_DoesNotWriteTargets pins the links-only
// contract: the supervisor-mode construction never writes the
// sidecar-owned render targets (its Apply-less shape). A uid-1000
// target write would break the 0750 integrity property (the
// credential-bearing files replaceable by the harness's own uid).
func TestSupervisorBootEnsure_DoesNotWriteTargets(t *testing.T) {
	dir := t.TempDir()
	harness := filepath.Join(dir, "pi-agent")
	target := filepath.Join(dir, "targets")
	require.NoError(t, os.MkdirAll(harness, 0o1777))
	// The sidecar's rendered state, owned by the "other" side: content
	// + a fixed mtime.
	require.NoError(t, os.MkdirAll(target, 0o770))
	targets := map[string]string{
		"models.json":      `{"providers":{"opencode-relay":{"baseUrl":"http://relay","apiKey":"public","models":[{"id":"glm-5-free"}]}}}`,
		"settings.json":    `{"defaultProvider":"opencode-relay","defaultModel":"glm-5-free"}`,
		"auth.json":        `{"opencode-free-tier":{"type":"api_key","key":"public"}}`,
		"mcp.json":         `{}`,
		"APPEND_SYSTEM.md": `platform`,
	}
	before := map[string]time.Time{}
	for n, body := range targets {
		require.NoError(t, os.WriteFile(filepath.Join(target, n), []byte(body), 0o640))
		st, err := os.Stat(filepath.Join(target, n))
		require.NoError(t, err)
		before[n] = st.ModTime()
	}

	t.Setenv(agentConfigTargetDirEnv, target)
	orig := agentdRunsAsSidecar
	t.Cleanup(func() { agentdRunsAsSidecar = orig })
	agentdRunsAsSidecar = false
	_ = newPiConfigWriter(harness) // supervisor mode — links-only

	for n, body := range targets {
		st, err := os.Stat(filepath.Join(target, n))
		require.NoError(t, err, "target %s untouched", n)
		assert.Equal(t, before[n], st.ModTime(), "target %s never rewritten", n)
		data, err := os.ReadFile(filepath.Join(target, n))
		require.NoError(t, err)
		assert.Equal(t, body, string(data), "target %s content byte-identical", n)
	}
	// The links exist (the pass's actual job) and are followable.
	link := filepath.Join(harness, "models.json")
	existing, err := os.Readlink(link)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(target, "models.json"), existing)
	data, err := os.ReadFile(link)
	require.NoError(t, err)
	assert.Contains(t, string(data), "opencode-relay")
}

// TestPiAgentFilePath_TargetsInFarmMode (tsk-scenic-factory-loses): the
// sidecar's own reads/writes of pi config files — the relay-bypass
// auth.json read and the model-resolution marker (healthz, the spawn
// pre-flight, the boot chain's write/remove) — address the render
// TARGET in farm mode, never the /pi-agent link: fs.protected_symlinks
// refuses the uid-2000 follow of the supervisor's uid-1000 link (and the
// sticky bit its unlink/rename), so the pre-fix coordinate read nothing
// and wrote nothing. Flat mode keeps the agent-dir coordinate.
func TestPiAgentFilePath_TargetsInFarmMode(t *testing.T) {
	dir := t.TempDir()
	harness := filepath.Join(dir, "pi-agent")
	target := filepath.Join(dir, "targets")
	t.Setenv(piAgentDirEnv, harness)

	t.Setenv(agentConfigTargetDirEnv, "")
	assert.Equal(t, filepath.Join(harness, "auth.json"), piAgentFilePath("auth.json"), "flat mode: the agent dir itself")

	t.Setenv(agentConfigTargetDirEnv, target)
	assert.Equal(t, filepath.Join(target, "auth.json"), piAgentFilePath("auth.json"))
	assert.Equal(t, filepath.Join(target, filepath.Base(agentd.ModelResolutionWarningPath)), piModelWarnPathFromEnv(),
		"the marker reader agrees with the writer's store (which lands it on the target)")
	assert.Equal(t, filepath.Join(target, "auth.json"), (&piMaterializeChain{}).piAuthJSONPath())

	// The relay bypass reads the rendered auth.json off the target.
	require.NoError(t, os.MkdirAll(target, 0o770))
	require.NoError(t, os.WriteFile(filepath.Join(target, "auth.json"), []byte(`{"opencode":{"type":"api","key":"sk-personal"}}`), 0o640))
	t.Setenv(agentd.EnvAgentdHarness, "pi")
	kit, err := newRelayInjectorKit(os.Getenv)
	require.NoError(t, err)
	skip, _ := kit.SkipRelayReport("/ignored")
	assert.True(t, skip, "a personal zen key in the target-side auth.json bypasses the relay")
}
