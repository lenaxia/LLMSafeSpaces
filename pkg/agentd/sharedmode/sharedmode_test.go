// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sharedmode

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

func perm(t *testing.T, p string) os.FileMode {
	t.Helper()
	fi, err := os.Lstat(p)
	require.NoError(t, err)
	return fi.Mode() & (os.ModePerm | os.ModeSetgid)
}

// legacyPlatform plants the exact single-container legacy layout the
// 2026-12-27 canary hit: every agentd writer used 0600 files / 0750
// dirs, so the OTHER uid could neither read nor write any of it.
func legacyPlatform(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "platform")
	require.NoError(t, os.MkdirAll(filepath.Join(root, "pi-delivery"), 0o750))
	require.NoError(t, os.Chmod(root, 0o750))
	require.NoError(t, os.Chmod(filepath.Join(root, "pi-delivery"), 0o750))
	for _, f := range []string{"seq-cursor", "seq-cursor.tmp", "session-subscriptions.json", "pi-delivery/s1.jsonl"} {
		require.NoError(t, os.WriteFile(filepath.Join(root, f), []byte("7\n"), 0o600))
		require.NoError(t, os.Chmod(filepath.Join(root, f), 0o600))
	}
	return root
}

func TestRepair_LegacyPlatformTreeConvergesToSharedModes(t *testing.T) {
	root := legacyPlatform(t)
	rep := Repair(root, PlatformState, os.Getuid())
	require.Empty(t, rep.Errors)
	require.Equal(t, 6, rep.Repaired, "2 dirs + 4 files")

	require.Equal(t, os.FileMode(0o770), perm(t, root))
	require.Equal(t, os.FileMode(0o770), perm(t, filepath.Join(root, "pi-delivery")))
	for _, f := range []string{"seq-cursor", "seq-cursor.tmp", "session-subscriptions.json", "pi-delivery/s1.jsonl"} {
		require.Equal(t, os.FileMode(0o660), perm(t, filepath.Join(root, f)), f)
	}
}

func TestRepair_Idempotent(t *testing.T) {
	root := legacyPlatform(t)
	first := Repair(root, PlatformState, os.Getuid())
	require.NotZero(t, first.Repaired)
	second := Repair(root, PlatformState, os.Getuid())
	require.Empty(t, second.Errors)
	require.Zero(t, second.Repaired, "a converged tree must be a no-op (repeated boots)")
}

// Additive only: bits already present (setgid from fsGroup, an owner x
// bit) survive; nothing is ever removed.
func TestRepair_AdditiveKeepsSetgidAndExistingBits(t *testing.T) {
	root := filepath.Join(t.TempDir(), "platform")
	require.NoError(t, os.Mkdir(root, 0o700))
	require.NoError(t, os.Chmod(root, 0o700|os.ModeSetgid))
	f := filepath.Join(root, "ledger.wal")
	require.NoError(t, os.WriteFile(f, nil, 0o700))
	require.NoError(t, os.Chmod(f, 0o700))

	rep := Repair(root, PlatformState, os.Getuid())
	require.Empty(t, rep.Errors)
	require.Equal(t, os.FileMode(0o770)|os.ModeSetgid, perm(t, root))
	require.Equal(t, os.FileMode(0o760), perm(t, f))
}

// The other uid's entries are left alone (a non-root init cannot chmod
// them; that uid's own init does) — modeled by repairing as a uid that
// owns nothing here.
func TestRepair_ForeignUIDEntriesUntouched(t *testing.T) {
	root := legacyPlatform(t)
	rep := Repair(root, PlatformState, os.Getuid()+1)
	require.Empty(t, rep.Errors)
	require.Zero(t, rep.Repaired)
	require.Equal(t, 6, rep.Foreign)
	require.Equal(t, os.FileMode(0o600), perm(t, filepath.Join(root, "seq-cursor")))
}

// Rollback: the tree a sidecar (uid 2000) wrote under the new rule is
// already group-writable, so the single-container uid needs no repair
// to write it; and a pre-fix sidecar tree converges by the same pass
// (run by the platform-dirs init, which is present in BOTH modes).
func TestRepair_RollbackDirectionIsTheSamePass(t *testing.T) {
	root := filepath.Join(t.TempDir(), "platform")
	require.NoError(t, MkdirAll(root))
	fh, err := OpenFile(filepath.Join(root, "seq-cursor"), os.O_CREATE|os.O_WRONLY)
	require.NoError(t, err)
	require.NoError(t, fh.Close())
	rep := Repair(root, PlatformState, os.Getuid())
	require.Empty(t, rep.Errors)
	require.Zero(t, rep.Repaired, "writer-created entries are born in-mode: nothing to roll back")
}

func TestRepair_NeverFollowsSymlinks(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(dir, "outside")
	require.NoError(t, os.WriteFile(outside, nil, 0o600))
	require.NoError(t, os.Chmod(outside, 0o600))
	root := filepath.Join(dir, "platform")
	require.NoError(t, os.Mkdir(root, 0o770))
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "seq-cursor")))

	rep := Repair(root, PlatformState, os.Getuid())
	require.Empty(t, rep.Errors)
	require.Equal(t, 1, rep.Skipped)
	require.Equal(t, os.FileMode(0o600), perm(t, outside), "a planted link's target must never be re-moded")

	// A symlinked ROOT is refused outright.
	linkRoot := filepath.Join(dir, "linkroot")
	require.NoError(t, os.Symlink(root, linkRoot))
	rep = Repair(linkRoot, PlatformState, os.Getuid())
	require.NotEmpty(t, rep.Errors)
}

func TestRepair_MissingRootIsNoop(t *testing.T) {
	rep := Repair(filepath.Join(t.TempDir(), "absent"), PlatformState, os.Getuid())
	require.Empty(t, rep.Errors)
	require.Zero(t, rep.Repaired)
}

// exchange/: only agentd's own state files; user payloads keep the
// mode the user gave them, and subdirectories are not entered.
func TestRepair_ExchangeScopeOnlyAgentdState(t *testing.T) {
	root := t.TempDir()
	for _, f := range []string{".opencode-board-advances", ".opencode-board-workers", ".opencode-board-turnends.compact", "user-payload.md"} {
		require.NoError(t, os.WriteFile(filepath.Join(root, f), nil, 0o600))
		require.NoError(t, os.Chmod(filepath.Join(root, f), 0o600))
	}
	require.NoError(t, os.Mkdir(filepath.Join(root, ".opencode-board-dir"), 0o700))

	rep := Repair(root, ExchangeState, os.Getuid())
	require.Empty(t, rep.Errors)
	require.Equal(t, 3, rep.Repaired)
	require.Equal(t, os.FileMode(0o660), perm(t, filepath.Join(root, ".opencode-board-advances")))
	require.Equal(t, os.FileMode(0o660), perm(t, filepath.Join(root, ".opencode-board-turnends.compact")))
	require.Equal(t, os.FileMode(0o600), perm(t, filepath.Join(root, "user-payload.md")), "user payloads are never touched")
	require.Equal(t, os.FileMode(0o700), perm(t, filepath.Join(root, ".opencode-board-dir")))
}

// Writers are umask-proof: under the default 022 umask a plain
// OpenFile(…, 0o660) yields 0640 — the cross-uid write bit lost.
func TestWriters_UmaskProof(t *testing.T) {
	old := syscall.Umask(0o022)
	defer syscall.Umask(old)
	dir := filepath.Join(t.TempDir(), "platform", "pi-delivery")
	require.NoError(t, MkdirAll(dir))
	require.Equal(t, os.FileMode(0o770), perm(t, dir))
	f, err := OpenFile(filepath.Join(dir, "x.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	require.Equal(t, os.FileMode(0o660), perm(t, filepath.Join(dir, "x.jsonl")))
}

// OpenFresh replaces a stale temp the other uid left behind (an O_TRUNC
// open of a foreign 0600 file is EACCES; unlink needs only the dir's
// write bit).
func TestOpenFresh_ReplacesStaleTemp(t *testing.T) {
	dir := t.TempDir()
	tmp := filepath.Join(dir, "seq-cursor.tmp")
	require.NoError(t, os.WriteFile(tmp, []byte("stale"), 0o400))
	f, err := OpenFresh(tmp, os.O_WRONLY)
	require.NoError(t, err)
	_, err = f.WriteString("8\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	got, err := os.ReadFile(tmp)
	require.NoError(t, err)
	require.Equal(t, "8\n", string(got))
	require.Equal(t, os.FileMode(0o660), perm(t, tmp))
}

// A directory at the temp path is never removed (the compaction
// fault-injection contract): the open fails like O_TRUNC would.
func TestOpenFresh_RefusesDirectory(t *testing.T) {
	tmp := filepath.Join(t.TempDir(), "ledger.wal.compact")
	require.NoError(t, os.Mkdir(tmp, 0o750))
	_, err := OpenFresh(tmp, os.O_WRONLY)
	require.Error(t, err)
	fi, statErr := os.Lstat(tmp)
	require.NoError(t, statErr)
	require.True(t, fi.IsDir(), "the directory must survive")
}

// A planted symlink at the temp path is replaced as a LINK; its target
// is never written through.
func TestOpenFresh_ReplacesSymlinkNotTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	require.NoError(t, os.WriteFile(target, []byte("keep"), 0o600))
	tmp := filepath.Join(dir, "x.tmp")
	require.NoError(t, os.Symlink(target, tmp))
	f, err := OpenFresh(tmp, os.O_WRONLY)
	require.NoError(t, err)
	_, _ = f.WriteString("new")
	require.NoError(t, f.Close())
	got, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "keep", string(got))
	fi, err := os.Lstat(tmp)
	require.NoError(t, err)
	require.True(t, fi.Mode().IsRegular())
}

// An existing directory is left exactly as found (a deliberately
// read-only dir stays read-only; the boot Repair converges legacy dirs).
func TestMkdirAll_ExistingDirUntouched(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ro")
	require.NoError(t, os.Mkdir(dir, 0o500))
	require.NoError(t, MkdirAll(dir))
	require.Equal(t, os.FileMode(0o500), perm(t, dir))
}

// The allowlist is the boundary (orchestrator guardrail, 2026-12-28):
// any name under platform/ that is not agentd's known non-secret state
// is refused and left exactly as found — a planted or future
// credential-bearing file is never re-moded group-readable — and an
// unknown directory is not even descended into.
func TestRepair_RefusesEverythingOffTheAllowlist(t *testing.T) {
	root := legacyPlatform(t)
	stray := map[string]os.FileMode{
		"secrets.json":          0o600,
		"admin-token":           0o400,
		"mint-key":              0o600,
		"pi-delivery/notes.txt": 0o600,
		"seq-cursor.bak":        0o600,
	}
	for rel, m := range stray {
		p := filepath.Join(root, rel)
		require.NoError(t, os.WriteFile(p, []byte("x"), m))
		require.NoError(t, os.Chmod(p, m))
	}
	require.NoError(t, os.MkdirAll(filepath.Join(root, "creds", "deep"), 0o700))
	deep := filepath.Join(root, "creds", "deep", "seq-cursor")
	require.NoError(t, os.WriteFile(deep, nil, 0o600))
	require.NoError(t, os.Chmod(deep, 0o600))

	rep := Repair(root, PlatformState, os.Getuid())
	require.Empty(t, rep.Errors)
	for rel, m := range stray {
		require.Equal(t, m, perm(t, filepath.Join(root, rel)), "%s must be untouched", rel)
		require.Contains(t, rep.Refused, rel)
	}
	require.Contains(t, rep.Refused, "creds/")
	require.Equal(t, os.FileMode(0o700), perm(t, filepath.Join(root, "creds")))
	require.Equal(t, os.FileMode(0o600), perm(t, deep), "an unlisted dir is never descended into")
	// The allowlisted state still converged.
	require.Equal(t, os.FileMode(0o660), perm(t, filepath.Join(root, "seq-cursor")))
	require.Equal(t, os.FileMode(0o660), perm(t, filepath.Join(root, "pi-delivery", "s1.jsonl")))
}

// The deny check on top of the allowlist: even a (mis)configured list
// that named a credential-looking file is refused.
func TestRepair_CredentialNamesRefusedEvenIfListed(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "admin-token")
	require.NoError(t, os.WriteFile(p, []byte("t"), 0o400))
	require.NoError(t, os.Chmod(p, 0o400))
	rep := Repair(root, Allowlist{Files: []string{"admin-token"}}, os.Getuid())
	require.Equal(t, []string{"admin-token"}, rep.Refused)
	require.Equal(t, os.FileMode(0o400), perm(t, p))
}

// Every allowlisted name is credential-free by construction.
func TestAllowlists_ContainNoCredentialNames(t *testing.T) {
	for _, a := range []Allowlist{PlatformState, ExchangeState} {
		for _, n := range append(append([]string{}, a.Files...), a.Dirs...) {
			require.False(t, looksCredential(n), "%s", n)
		}
	}
}
