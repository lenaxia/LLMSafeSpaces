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

// Epic 69 US-69.2: the platform/ subPath handling of `init-fs`.
//
//	create — full run creates platform/ alongside the other roots
//	         (single-container: owned by the running uid 1000).
//	skip   — sidecar mode: platform-init must NOT create it (a uid-1000
//	         mkdir would own the dir and the uid-2000 sidecar could not write).
//	only   — the sidecar-mode platform-dirs init (uid 2000) creates only
//	         platform/, owned by the running uid.
//
// Ownership follows the creator because cross-uid chown is impossible for
// non-root; the pod spec pins the container uid (see platform_subpath_test.go).
// Cross-uid behavior itself is validated at the kind layer; these tests pin
// the script contract and modes.

func TestInitFS_PlatformSubPath_Create(t *testing.T) {
	bin := buildAgentdBinary(t)
	tr := newInitFSTree(t)
	tr.writePasswordSource(t, "s3cret-pw\n", "")

	exit, stderr := runInitFSSubcommand(t, bin, tr.args()...)
	require.Equal(t, 0, exit, "stderr=%q", stderr)

	info, err := os.Stat(filepath.Join(tr.pvc, "platform"))
	require.NoError(t, err, "default (create) must make platform/")
	assert.True(t, info.IsDir())
	assert.Equal(t, os.FileMode(0o770), info.Mode().Perm(),
		"platform/ mode 0770 (sharedmode rule) — the other mode's uid must write it after a flip")
}

func TestInitFS_PlatformSubPath_Skip_Sidecar(t *testing.T) {
	bin := buildAgentdBinary(t)
	tr := newInitFSTree(t)
	tr.writePasswordSource(t, "s3cret-pw\n", "")

	exit, stderr := runInitFSSubcommand(t, bin, append(tr.args(), "--platform-subpath=skip")...)
	require.Equal(t, 0, exit, "stderr=%q", stderr)

	_, err := os.Stat(filepath.Join(tr.pvc, "platform"))
	assert.True(t, os.IsNotExist(err),
		"sidecar-mode platform-init must NOT create platform/ — ownership belongs to the uid-2000 init")
}

func TestInitFS_PlatformSubPath_Only(t *testing.T) {
	bin := buildAgentdBinary(t)
	tr := newInitFSTree(t)

	// Only-mode needs no password source (the sidecar-mode platform-dirs
	// init mounts just the PVC + agentd image volume).
	exit, stderr := runInitFSSubcommand(t, bin, "--pvc-root="+tr.pvc, "--platform-subpath=only")
	require.Equal(t, 0, exit, "stderr=%q", stderr)

	info, err := os.Stat(filepath.Join(tr.pvc, "platform"))
	require.NoError(t, err)
	assert.True(t, info.IsDir())
	assert.Equal(t, os.FileMode(0o770), info.Mode().Perm())

	for _, d := range []string{"workspace", "home", "tmp"} {
		_, err := os.Stat(filepath.Join(tr.pvc, d))
		assert.True(t, os.IsNotExist(err), "only-mode must not create %s (platform-init's job)", d)
	}
	_, err = os.Stat(tr.cfg + "/password")
	assert.True(t, os.IsNotExist(err), "only-mode must not install credentials")
}

func TestInitFS_PlatformSubPath_ExistingPVC_Idempotent(t *testing.T) {
	bin := buildAgentdBinary(t)
	tr := newInitFSTree(t)
	tr.writePasswordSource(t, "s3cret-pw\n", "")

	exit, stderr := runInitFSSubcommand(t, bin, tr.args()...)
	require.Equal(t, 0, exit, "stderr=%q", stderr)
	// Pre-existing platform/ with content survives a re-run (existing PVCs
	// boot through the same init every time).
	payload := filepath.Join(tr.pvc, "platform", "seq-cursor")
	require.NoError(t, os.WriteFile(payload, []byte("41\n"), 0o640))

	exit, stderr = runInitFSSubcommand(t, bin, tr.args()...)
	require.Equal(t, 0, exit, "stderr=%q", stderr)
	data, err := os.ReadFile(payload)
	require.NoError(t, err)
	assert.Equal(t, "41\n", string(data), "re-run over an existing platform/ must not disturb payloads")

	info, err := os.Stat(filepath.Join(tr.pvc, "platform"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o770), info.Mode().Perm())
}

// plantLegacyAgentdState plants what a single-container-era PVC holds
// (the 2026-12-27 canary, workspace e845e1d1): agentd's pre-fix writers
// created every state file 0600 and every dir 0750, so the uid-2000
// sidecar hit `open /platform/seq-cursor: permission denied` and
// `open /exchange/.opencode-board-advances: permission denied`.
func plantLegacyAgentdState(t *testing.T, pvc string) {
	t.Helper()
	plat := filepath.Join(pvc, "platform")
	require.NoError(t, os.MkdirAll(filepath.Join(plat, "pi-delivery"), 0o750))
	for _, d := range []string{plat, filepath.Join(plat, "pi-delivery")} {
		require.NoError(t, os.Chmod(d, 0o750))
	}
	exch := filepath.Join(pvc, "exchange")
	require.NoError(t, os.Mkdir(exch, 0o770))
	require.NoError(t, os.Chmod(exch, 0o770))
	for _, f := range []string{
		"platform/seq-cursor", "platform/session-subscriptions.json", "platform/pi-delivery/s.jsonl",
		"platform/pending-asks.json",
		"exchange/.opencode-board-advances", "exchange/.opencode-board-workers", "exchange/user-payload.md",
	} {
		p := filepath.Join(pvc, f)
		require.NoError(t, os.WriteFile(p, []byte("41\n"), 0o600))
		require.NoError(t, os.Chmod(p, 0o600))
	}
}

func modeOf(t *testing.T, p string) os.FileMode {
	t.Helper()
	fi, err := os.Lstat(p)
	require.NoError(t, err)
	return fi.Mode().Perm()
}

func assertLegacyStateMigrated(t *testing.T, pvc string) {
	t.Helper()
	assert.Equal(t, os.FileMode(0o770), modeOf(t, filepath.Join(pvc, "platform")))
	assert.Equal(t, os.FileMode(0o770), modeOf(t, filepath.Join(pvc, "platform", "pi-delivery")))
	for _, f := range []string{
		"platform/seq-cursor", "platform/session-subscriptions.json", "platform/pi-delivery/s.jsonl",
		"platform/pending-asks.json",
		"exchange/.opencode-board-advances", "exchange/.opencode-board-workers",
	} {
		assert.Equal(t, os.FileMode(0o660), modeOf(t, filepath.Join(pvc, f)), f)
	}
	assert.Equal(t, os.FileMode(0o600), modeOf(t, filepath.Join(pvc, "exchange", "user-payload.md")),
		"user payloads under exchange/ are never re-moded")
	data, err := os.ReadFile(filepath.Join(pvc, "platform", "seq-cursor"))
	require.NoError(t, err)
	assert.Equal(t, "41\n", string(data), "the migration never rewrites content")
}

// The FLIP: sidecar mode's uid-1000 platform-init runs with
// --platform-subpath=skip --exchange-subpath=skip — and must still
// re-mode the uid-1000 legacy entries (it is the only init that can).
func TestInitFS_LegacyPVC_SidecarPlatformInitMigratesOwnState(t *testing.T) {
	bin := buildAgentdBinary(t)
	tr := newInitFSTree(t)
	tr.writePasswordSource(t, "s3cret-pw\n", "")
	plantLegacyAgentdState(t, tr.pvc)

	exit, stderr := runInitFSSubcommand(t, bin, append(tr.args(), "--platform-subpath=skip", "--exchange-subpath=skip")...)
	require.Equal(t, 0, exit, "stderr=%q", stderr)
	assertLegacyStateMigrated(t, tr.pvc)
	assert.Contains(t, stderr, "repaired=")
}

// The ROLLBACK direction and the uid-2000 leg: platform-dirs
// (--platform-subpath=only) repairs what ITS uid owns — a pre-fix
// sidecar tree — so the single-container agentd can write it again.
func TestInitFS_LegacyPVC_PlatformDirsMigratesOwnState(t *testing.T) {
	bin := buildAgentdBinary(t)
	tr := newInitFSTree(t)
	plantLegacyAgentdState(t, tr.pvc)

	exit, stderr := runInitFSSubcommand(t, bin, "--pvc-root="+tr.pvc, "--platform-subpath=only", "--exchange-subpath=only")
	require.Equal(t, 0, exit, "stderr=%q", stderr)
	assertLegacyStateMigrated(t, tr.pvc)
}

func TestInitFS_LegacyPVC_MigrationIdempotent(t *testing.T) {
	bin := buildAgentdBinary(t)
	tr := newInitFSTree(t)
	tr.writePasswordSource(t, "s3cret-pw\n", "")
	plantLegacyAgentdState(t, tr.pvc)

	for i := 0; i < 2; i++ {
		exit, stderr := runInitFSSubcommand(t, bin, tr.args()...)
		require.Equal(t, 0, exit, "run %d stderr=%q", i, stderr)
		if i == 1 {
			assert.Contains(t, stderr, "repaired=0", "a converged PVC must be a no-op on the next boot")
		}
	}
	assertLegacyStateMigrated(t, tr.pvc)
}
