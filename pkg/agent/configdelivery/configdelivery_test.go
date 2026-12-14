// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package configdelivery

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

func newTestStore(t *testing.T) (*Store, string, string) {
	t.Helper()
	dir := t.TempDir()
	harness := filepath.Join(dir, "harness")
	target := filepath.Join(dir, "targets")
	require.NoError(t, os.MkdirAll(harness, 0o755))
	return NewStore(harness, target, nil), harness, target
}

// TestStore_EnsureFarm_CreatesLinksAndTargetDir: the boot pass builds
// the sidecar-owned target dir (0750 — the uid-2000 writer owns it,
// the shared gid 1000 traverses/reads, no other write) and one link
// per managed name; a second pass is an idempotent no-op.
func TestStore_EnsureFarm_CreatesLinksAndTargetDir(t *testing.T) {
	s, harness, target := newTestStore(t)
	s.Manage("settings.json", "auth.json")

	require.Empty(t, s.Ensure())

	info, err := os.Stat(target)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o750), info.Mode().Perm(),
		"the target dir is sidecar-owned 0750 — group r-x for the shared gid, no world write")
	for _, n := range []string{"settings.json", "auth.json"} {
		symlinkAt(t, filepath.Join(harness, n), target)
	}
	// Idempotent: the second pass records nothing and keeps the links.
	require.Empty(t, s.Ensure())
	symlinkAt(t, filepath.Join(harness, "settings.json"), target)
}

// TestStore_EnsureFarm_OwnResidueDirectQuarantine: a real file the
// writer's own uid owns at a link path (the flat-layout residue of a
// pre-upgrade writer) is quarantined DIRECTLY (the writer is
// POSIX-entitled — the sticky rule grants the file owner) and
// replaced by the link; the record carries both ends.
func TestStore_EnsureFarm_OwnResidueDirectQuarantine(t *testing.T) {
	s, harness, target := newTestStore(t)
	s.Manage("settings.json")
	residue := filepath.Join(harness, "settings.json")
	require.NoError(t, os.WriteFile(residue, []byte(`{"legacy":true}`), 0o640))

	conflicts := s.Ensure()
	require.Len(t, conflicts, 1)
	assert.Equal(t, agent.ConfigConflictCrossUID, conflicts[0].Reason)
	assert.Equal(t, residue, conflicts[0].Path)
	assert.NotEmpty(t, conflicts[0].QuarantinedTo)
	raw, err := os.ReadFile(conflicts[0].QuarantinedTo)
	require.NoError(t, err)
	assert.Contains(t, string(raw), "legacy", "the residue's bytes are preserved")
	symlinkAt(t, residue, target)
}

// TestQuarantineMove_QdirGroupWritable: the quarantine dir admits the
// OTHER uid's rename — the escalation's convergence depends on it. The
// sidecar and the supervisor share the pod's gid 1000, so the dir must
// be group-rwx (0770, no world bits) whoever creates it, and the mode
// must be set EXPLICITLY (MkdirAll's perm rides the process umask —
// 022 silently degrades 0770 to 0750, the exact refusal that would
// wedge the cross-uid escalation: a sidecar-created 0750 qdir denies
// the uid-1000 supervisor's rename on every pass).
func TestQuarantineMove_QdirGroupWritable(t *testing.T) {
	dir := t.TempDir()
	entry := filepath.Join(dir, "settings.json")
	require.NoError(t, os.WriteFile(entry, []byte(`{"user":true}`), 0o640))

	dest, err := quarantineMove(entry)
	require.NoError(t, err)
	info, err := os.Stat(filepath.Dir(dest))
	require.NoError(t, err)
	mode := info.Mode().Perm()
	assert.Equal(t, os.FileMode(0o770), mode&0o777,
		"the quarantine dir is group-rwx: whichever uid created it, the other side of the escalation renames through the shared gid")
	assert.Zero(t, mode&0o007, "no world access")
}

// TestEnsureQuarantineDir_PlantedMidFlight_TargetModeUnchanged: the
// round-4 race finding — between the quarantine dir's arming and the
// entry's rename, a tenant that wins the window plants
// `.agentd-quarantine` as a symlink aimed at a platform-owned dir
// (the render-target dir). The fd discipline (O_NOFOLLOW open,
// fchmod on the handle, Renameat through the dirfd) must never chmod
// or write through the mid-flight plant: the victim's mode is
// untouched and no bytes land inside it. Born-red on the path-based
// sequence (Lstat → MkdirAll → Chmod → rename): the rename resolves
// dest through the planted link and the bytes land in the victim.
func TestEnsureQuarantineDir_PlantedMidFlight_TargetModeUnchanged(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim-target")
	require.NoError(t, os.MkdirAll(victim, 0o750))
	require.NoError(t, os.Chmod(victim, 0o750))
	entry := filepath.Join(dir, "settings.json")
	require.NoError(t, os.WriteFile(entry, []byte(`{"user":true}`), 0o640))

	defer func(prev func(string)) { quarantineRaceHook = prev }(quarantineRaceHook)
	quarantineRaceHook = func(q string) {
		// The tenant wins the window: swap the armed real dir for a
		// symlink aimed at the victim. (Same-uid test — in production
		// the sticky parent denies the swap; the hook models the race
		// window, not a standing plant.)
		require.NoError(t, os.Remove(q))
		require.NoError(t, os.Symlink(victim, q))
	}

	dest, err := quarantineMove(entry)
	if err != nil {
		// The fd-held inode refuses nothing silently: under the killed-dir
		// variant of the hook the rename fails LOUDLY (ENOENT on the dead
		// inode — production sticky parents deny the kill; the refusal is
		// recorded as the typed write_failed conflict).
		t.Logf("mid-flight plant refused loudly (acceptable): %v", err)
	} else {
		assert.NotEmpty(t, dest)
	}
	// The invariant, either way: the victim is never chmoded or written
	// through — no mode flip, no bytes inside it.
	info, err := os.Lstat(victim)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o750), info.Mode().Perm(),
		"the planted target's mode is untouched — no chmod through the mid-flight link")
	planted, err := os.ReadDir(victim)
	require.NoError(t, err)
	assert.Empty(t, planted, "no bytes land inside the planted target")
}

// TestQuarantineMove_PlantedQdirSymlink_TargetModeUnchanged: the
// quarantine coordinate sits inside the user-writable harness dir, so
// a tenant can plant `.agentd-quarantine` as a symlink aimed at a
// platform-owned dir (the render-target dir). The move must NEVER
// follow it — MkdirAll through a planted link is a silent no-op and a
// chmod through one hands the planter's shared gid write on whatever
// the link targets. A non-dir qdir is a hijacked path: refuse loudly,
// leave the planted target's mode and contents untouched.
func TestQuarantineMove_PlantedQdirSymlink_TargetModeUnchanged(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim-target")
	require.NoError(t, os.MkdirAll(victim, 0o750))
	require.NoError(t, os.Chmod(victim, 0o750))
	require.NoError(t, os.Symlink(victim, filepath.Join(dir, QuarantineDirName)))
	entry := filepath.Join(dir, "settings.json")
	require.NoError(t, os.WriteFile(entry, []byte(`{"user":true}`), 0o640))

	_, err := quarantineMove(entry)
	require.Error(t, err, "a planted qdir symlink is refused, never followed")
	info, err := os.Lstat(victim)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o750), info.Mode().Perm(),
		"the planted target's mode is untouched — the chmod never follows the link")
	landed, err := os.ReadDir(victim)
	require.NoError(t, err)
	assert.Empty(t, landed, "no bytes land inside the planted target")
}

// TestStore_EnsureFarm_PlantedQdirSymlink_LoudUnresolvedConflict: the
// Ensure-path foreign-entry quarantine hits the planted-qdir refusal
// and records it LOUDLY (typed, the hijack detail carried) — the
// foreign file stays put, the planted target stays untouched, and no
// escalation can write through the link either (both sides carry the
// guard; the user removes the planted path).
func TestStore_EnsureFarm_PlantedQdirSymlink_LoudUnresolvedConflict(t *testing.T) {
	s, harness, target := newTestStore(t)
	s.Manage("settings.json")
	victim := filepath.Join(harness, "victim-target")
	require.NoError(t, os.MkdirAll(victim, 0o750))
	require.NoError(t, os.Chmod(victim, 0o750))
	require.NoError(t, os.Symlink(victim, filepath.Join(harness, QuarantineDirName)))
	foreign := filepath.Join(harness, "settings.json")
	require.NoError(t, os.WriteFile(foreign, []byte(`{"user":true}`), 0o640))

	conflicts := s.Ensure()
	require.Len(t, conflicts, 1)
	assert.Equal(t, agent.ConfigConflictWriteFailed, conflicts[0].Reason,
		"the hijacked quarantine coordinate is a loud write-failure, never a silent skip")
	assert.Contains(t, conflicts[0].Detail, "planted link is refused")
	assert.Empty(t, conflicts[0].QuarantinedTo, "nothing quarantined through the link")
	info, err := os.Lstat(victim)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o750), info.Mode().Perm(), "the planted target's mode is untouched")
	_, err = os.Lstat(foreign)
	assert.NoError(t, err, "the foreign file stays put — no bytes land through the link")
	_ = target
}

// TestStore_EnsureFarm_HijackedSymlinkReplaced: a symlink at a link
// path that does NOT point at our target (a redirect — the farm's
// paths must never be steered by a foreign link) is quarantined and
// replaced with the platform link.
func TestStore_EnsureFarm_HijackedSymlinkReplaced(t *testing.T) {
	s, harness, target := newTestStore(t)
	s.Manage("settings.json")
	link := filepath.Join(harness, "settings.json")
	require.NoError(t, os.Symlink("/etc/passwd", link))

	conflicts := s.Ensure()
	require.Len(t, conflicts, 1)
	assert.Equal(t, agent.ConfigConflictCrossUID, conflicts[0].Reason)
	symlinkAt(t, link, target)
}

// TestStore_EnsureFarm_EscalationDenied: with the escalation
// unavailable and the direct move denied (the read-only stand-in for
// the sticky-bit refusal), the foreign file stays, the conflict is
// recorded unresolved (typed, loud), and a LATER pass with the
// escalation available converges it — cooperation instead of
// deadlock, never a crash.
func TestStore_EnsureFarm_EscalationDeniedThenConverges(t *testing.T) {
	s, harness, target := newTestStore(t)
	s.Manage("settings.json")
	foreign := filepath.Join(harness, "settings.json")
	require.NoError(t, os.WriteFile(foreign, []byte(`{"user":true}`), 0o644))
	require.NoError(t, os.Chmod(harness, 0o555))
	t.Cleanup(func() { _ = os.Chmod(harness, 0o755) })
	if os.Geteuid() == 0 {
		t.Skip("root — chmod bits are ineffective")
	}

	// Unresolved: no escalator, direct move denied.
	conflicts := s.Ensure()
	require.Len(t, conflicts, 1)
	assert.Empty(t, conflicts[0].QuarantinedTo)
	assert.Equal(t, agent.ConfigConflictCrossUID, conflicts[0].Reason)
	_, err := os.Lstat(foreign)
	require.NoError(t, err, "the foreign file stays in place while unresolved")

	// The escalation becomes available: the pass converges.
	require.NoError(t, os.Chmod(harness, 0o755))
	s.escalator = func(path string) (string, error) {
		dest := filepath.Join(harness, QuarantineDirName, "settings.json.moved")
		require.NoError(t, os.MkdirAll(filepath.Dir(dest), 0o755))
		return dest, os.Rename(path, dest)
	}
	conflicts = s.Ensure()
	require.Len(t, conflicts, 1)
	assert.NotEmpty(t, conflicts[0].QuarantinedTo)
	symlinkAt(t, foreign, target)
}

// TestStore_WriteEntry_FarmWritesTargetsOnly: with the farm armed, a
// conflicted-link entry still writes its TARGET (the harness path is
// never an Apply write coordinate) — the render lands and the
// conflict record survives for the surface.
func TestStore_WriteEntry_FarmWritesTargetsOnly(t *testing.T) {
	s, harness, target := newTestStore(t)
	s.Manage("settings.json")
	require.Empty(t, s.Ensure())

	// Take the link away and put a foreign file in its place, with the
	// escalation unavailable.
	require.NoError(t, os.Remove(filepath.Join(harness, "settings.json")))
	require.NoError(t, os.WriteFile(filepath.Join(harness, "settings.json"), []byte(`{}`), 0o644))
	s.escalator = func(string) (string, error) { return "", os.ErrPermission }
	conflicts := s.Ensure()
	require.Len(t, conflicts, 1)

	// The entry write lands on the TARGET regardless.
	require.NoError(t, s.WriteEntry("settings.json", []byte(`{"ok":true}`), 0o640))
	raw, err := os.ReadFile(filepath.Join(target, "settings.json"))
	require.NoError(t, err)
	assert.Contains(t, string(raw), "ok", "the target write never depends on the harness dir")
	// The unresolved link conflict stays on the ledger (loud).
	assert.NotEmpty(t, s.Conflicts())
}

// TestStore_FlatMode_WriteConflictEscalates: the flat store (no target
// dir — the single-container / mixed-fleet shape) routes its write
// through the per-entry conflict discipline: a replace-denied write
// quarantines the blocker (via the escalation when the direct move is
// denied) and retries ONCE in-pass.
func TestStore_FlatMode_WriteConflictEscalates(t *testing.T) {
	dir := t.TempDir()
	harness := filepath.Join(dir, "harness")
	require.NoError(t, os.MkdirAll(harness, 0o755))
	s := NewStore(harness, "", nil)
	s.Manage("settings.json")
	require.NoError(t, os.WriteFile(filepath.Join(harness, "settings.json"), []byte(`{"user":true}`), 0o644))
	require.NoError(t, os.Chmod(harness, 0o555))
	t.Cleanup(func() { _ = os.Chmod(harness, 0o755) })
	if os.Geteuid() == 0 {
		t.Skip("root — chmod bits are ineffective")
	}

	s.escalator = func(path string) (string, error) {
		// The uid-1000 side holds the write permission the writer lacks.
		require.NoError(t, os.Chmod(harness, 0o755))
		dest := filepath.Join(harness, QuarantineDirName, "settings.json.esc")
		require.NoError(t, os.MkdirAll(filepath.Dir(dest), 0o755))
		if err := os.Rename(path, dest); err != nil {
			return "", err
		}
		// The retry needs the dir writable for the temp file: the real
		// sticky dir (1777) allows creation; the stand-in lifts it.
		require.NoError(t, os.Chmod(harness, 0o755))
		return dest, nil
	}

	err := s.WriteEntry("settings.json", []byte(`{"platform":true}`), 0o640)
	require.NoError(t, err, "the escalation + one retry must converge the entry in-pass")
	raw, err := os.ReadFile(filepath.Join(harness, "settings.json"))
	require.NoError(t, err)
	assert.Contains(t, string(raw), "platform", "the platform bytes landed after the quarantine")
}

// TestStore_FlatMode_NoEscalator_TypedConflict: without any
// escalation, the denied write is a TYPED conflict (never a raw
// error, never a whole-render failure) and the foreign file survives
// untouched.
func TestStore_FlatMode_NoEscalator_TypedConflict(t *testing.T) {
	dir := t.TempDir()
	harness := filepath.Join(dir, "harness")
	require.NoError(t, os.MkdirAll(harness, 0o755))
	s := NewStore(harness, "", nil)
	s.Manage("settings.json")
	foreign := filepath.Join(harness, "settings.json")
	require.NoError(t, os.WriteFile(foreign, []byte(`{"user":true}`), 0o644))
	require.NoError(t, os.Chmod(harness, 0o555))
	t.Cleanup(func() { _ = os.Chmod(harness, 0o755) })
	if os.Geteuid() == 0 {
		t.Skip("root — chmod bits are ineffective")
	}

	err := s.WriteEntry("settings.json", []byte(`{"platform":true}`), 0o640)
	require.ErrorIs(t, err, agent.ErrConfigEntryConflict)
	var conflictErr *agent.ConfigApplyError
	require.ErrorAs(t, err, &conflictErr)
	require.Len(t, conflictErr.Conflicts, 1)
	assert.Equal(t, "settings.json", conflictErr.Conflicts[0].File)
	assert.Equal(t, agent.ConfigConflictCrossUID, conflictErr.Conflicts[0].Reason)
	raw, rErr := os.ReadFile(foreign)
	require.NoError(t, rErr)
	assert.Contains(t, string(raw), "user", "the foreign file is never clobbered while unresolved")
}

// TestStore_RemoveEntry_FarmRemovesTargetNotLink: fileRemove removes
// the TARGET (absence is the delete) and leaves the harness link —
// readers see ENOENT through it, and the writer never unlinks inside
// the user-writable dir.
func TestStore_RemoveEntry_FarmRemovesTargetNotLink(t *testing.T) {
	s, harness, target := newTestStore(t)
	s.Manage("settings.json")
	require.Empty(t, s.Ensure())
	require.NoError(t, s.WriteEntry("settings.json", []byte(`{}`), 0o640))

	require.NoError(t, s.RemoveEntry("settings.json"))
	_, err := os.Stat(filepath.Join(target, "settings.json"))
	assert.True(t, os.IsNotExist(err), "the target is removed — absence is the delete")
	symlinkAt(t, filepath.Join(harness, "settings.json"), target)
}

func symlinkAt(t *testing.T, path, targetDir string) {
	t.Helper()
	info, err := os.Lstat(path)
	require.NoError(t, err, path)
	require.True(t, info.Mode()&os.ModeSymlink != 0, "%s must be a symlink", path)
	link, err := os.Readlink(path)
	require.NoError(t, err)
	assert.Contains(t, link, targetDir)
}
