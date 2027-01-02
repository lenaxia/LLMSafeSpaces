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
// the sidecar-owned target dir (0750 — ONE render uid: the sidecar's;
// the supervisor's boot pass is links-only, so the uid-1000 side can
// never write the credential-bearing targets) and one link per
// managed name; a second pass is an idempotent no-op. The links are
// followable by THIS process (the uid-1000 owner's own) even inside a
// world-writable STICKY harness dir — the fs.protected_symlinks
// property the 0.44.47 incident broke.
func TestStore_EnsureFarm_CreatesLinksAndTargetDir(t *testing.T) {
	s, harness, target := newTestStore(t)
	s.Manage("settings.json", "auth.json")
	// The emptyDir-default harness dir shape: world-writable + sticky.
	require.NoError(t, os.Chmod(harness, 0o1777))

	require.Empty(t, s.Ensure())

	info, err := os.Stat(target)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o770), info.Mode().Perm(),
		"the target dir is the /tmp discipline: both uids create (the side's renders, the harness's pi locks), no world")
	assert.NotZero(t, info.Mode()&os.ModeSticky, "the sticky bit forbids the harness uid from unlinking the side's render targets — the tamper-swap class")
	assert.NotZero(t, info.Mode()&os.ModeSetgid, "the setgid bit keeps every created entry in the shared gid")
	for _, n := range []string{"settings.json", "auth.json"} {
		symlinkAt(t, filepath.Join(harness, n), target)
	}
	// The follower-side property: THIS process (the link owner — the
	// uid-1000 supervisor's shape) reads THROUGH the link inside the
	// sticky world-writable dir. A foreign-uid link would EACCES here
	// (fs.protected_symlinks) — the incident's exact read shape.
	require.NoError(t, os.WriteFile(filepath.Join(target, "settings.json"), []byte(`{}`), 0o640))
	data, err := os.ReadFile(filepath.Join(harness, "settings.json"))
	require.NoError(t, err, "the link owner must be able to read through its own link in the sticky dir")
	assert.Equal(t, `{}`, string(data))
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

// TestStore_DeferredLinkCreation_NeverCreatesLinks: the uid-2000
// sidecar's shape — Ensure renders and maintains the target dir but
// creates NO links (fs.protected_symlinks: a link this uid owns in
// the world-writable sticky harness dir is permanently unfollowable
// by the uid-1000 harness; the supervisor owns the links). The
// 0.44.47 regression this pins: the sidecar's ensure creating the
// links it must not own.
func TestStore_DeferredLinkCreation_NeverCreatesLinks(t *testing.T) {
	s, harness, target := newTestStore(t)
	s.Manage("settings.json", "auth.json")
	require.NoError(t, os.Chmod(harness, 0o1777))
	s.DeferLinkCreation()

	require.Empty(t, s.Ensure())

	for _, n := range []string{"settings.json", "auth.json"} {
		_, err := os.Lstat(filepath.Join(harness, n))
		assert.True(t, os.IsNotExist(err),
			"the deferred (uid-2000 sidecar) ensure must not create the link for %s — the uid-1000 supervisor owns them", n)
	}
	// The target side is still fully maintained.
	info, err := os.Stat(target)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o770), info.Mode().Perm())
	// Idempotent: a second deferred pass records nothing.
	require.Empty(t, s.Ensure())
}

// TestStore_DeferredLinkCreation_SelfCleansOwnStaleLinks: pre-fix
// residue — a link this process owns pointing at our target (the
// 0.44.47 sidecar's own creation) — is REMOVED by the deferred pass
// so the link-owning supervisor's next Ensure recreates it as its
// own. A link the process does NOT own is left alone (the owning
// side's business).
func TestStore_DeferredLinkCreation_SelfCleansOwnStaleLinks(t *testing.T) {
	s, harness, target := newTestStore(t)
	s.Manage("settings.json")
	require.NoError(t, os.Chmod(harness, 0o1777))
	// The pre-fix residue: a link created by THIS uid (the sidecar's
	// shape in-process — the owner check keys on the creating uid)
	// pointing at OUR target.
	require.NoError(t, os.MkdirAll(target, 0o770))
	require.NoError(t, os.Symlink(filepath.Join(target, "settings.json"), filepath.Join(harness, "settings.json")))
	s.DeferLinkCreation()

	require.Empty(t, s.Ensure())

	_, err := os.Lstat(filepath.Join(harness, "settings.json"))
	assert.True(t, os.IsNotExist(err),
		"the deferred pass removes its OWN stale link — the supervisor recreates it as the follower's uid")
}

// TestStore_Ensure_ForeignLinkRecordsLoudConflict: the link-owning
// (supervisor) pass finds a link pointing at our target but owned by
// ANOTHER uid — the fs.protected_symlinks class: in the world-writable
// sticky harness dir the kernel denies every other uid from following
// it, so the harness reads nothing through it. The conflict is LOUD
// (the healthz/CRD surface) and the link is left in place (the sticky
// dir forbids our unlink of a foreign entry). The foreign-owner
// comparison is driven through the currentUID seam (the kernel rule
// itself was verified live on the incident's pod: uid 1000 got EACCES
// following the uid-2000 links; a same-uid link reads fine).
func TestStore_Ensure_ForeignLinkRecordsLoudConflict(t *testing.T) {
	orig := currentUID
	currentUID = func() uint32 { return 4242 } // a foreign uid for every comparison
	t.Cleanup(func() { currentUID = orig })

	s, harness, target := newTestStore(t)
	s.Manage("settings.json", "models.json")
	require.NoError(t, os.Chmod(harness, 0o1777))
	require.NoError(t, os.MkdirAll(target, 0o770))
	for _, n := range []string{"settings.json", "models.json"} {
		require.NoError(t, os.Symlink(filepath.Join(target, n), filepath.Join(harness, n)))
	}

	conflicts := s.Ensure()
	require.Len(t, conflicts, 2, "every foreign-owned link surfaces loudly")
	for _, c := range conflicts {
		assert.Equal(t, agent.ConfigConflictForeignLink, c.Reason)
		assert.Contains(t, c.Detail, "fs.protected_symlinks")
		assert.Empty(t, c.QuarantinedTo, "unresolvable in-process — the link stays put")
	}
	// The links are left in place (the sticky dir forbids the unlink).
	for _, n := range []string{"settings.json", "models.json"} {
		_, err := os.Lstat(filepath.Join(harness, n))
		require.NoError(t, err, "a foreign link is never unlinked by the non-owner")
	}
}

// TestStore_ReadPath_TargetsInFarmMode: the WRITER's read coordinate
// is the TARGET in farm mode — a process that cannot follow the link
// (fs.protected_symlinks: foreign link owner) still seeds its sources
// from the rendered targets; flat mode keeps the harness path.
func TestStore_ReadPath_TargetsInFarmMode(t *testing.T) {
	s, harness, target := newTestStore(t)
	s.Manage("settings.json")
	require.NoError(t, os.MkdirAll(target, 0o770))
	assert.Equal(t, filepath.Join(target, "settings.json"), s.ReadPath("settings.json"))
	// No link exists at the harness path — the read never needs it.
	require.NoError(t, os.WriteFile(filepath.Join(target, "settings.json"), []byte(`{"x":1}`), 0o640))
	data, err := os.ReadFile(s.ReadPath("settings.json"))
	require.NoError(t, err)
	assert.Equal(t, `{"x":1}`, string(data))
	_ = harness

	flat := NewStore(harness, "", nil)
	flat.Manage("settings.json")
	assert.Equal(t, filepath.Join(harness, "settings.json"), flat.ReadPath("settings.json"))
}

// TestStore_Ensure_ChmodSkippedWhenModeAlreadyCorrect pins the
// stat-first discipline: a non-owner's chmod returns EPERM even when
// the mode is already correct, so the ensure must NOT attempt (nor
// record) a chmod on an already-matching dir — the sidecar owns the
// target dir, and the supervisor's every pass would otherwise record
// a false write_failed conflict (verified empirically: uid-1000
// chmod on a correct uid-2000-owned dir → EPERM).
func TestStore_Ensure_ChmodSkippedWhenModeAlreadyCorrect(t *testing.T) {
	s, harness, target := newTestStore(t)
	s.Manage("settings.json")
	// The sidecar's dir, already correct (the full discipline mode,
	// owned by THIS process — the in-process stand-in for the uid-2000
	// owner; the chmod skip keys on the MODE, the ownership dimension
	// is the EPERM reality the skip exists for).
	require.NoError(t, os.MkdirAll(target, 0o770))
	require.NoError(t, os.Chmod(target, targetDirPerm))
	before, err := os.Stat(target)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o770), before.Mode().Perm())

	require.Empty(t, s.Ensure(), "an already-correct dir records nothing — no false conflict")
	after, err := os.Stat(target)
	require.NoError(t, err)
	assert.Equal(t, before.Mode().Perm(), after.Mode().Perm())

	// A REAL mismatch on our own dir is still fixed (the umask lesson
	// — the sticky/setgid bits included: a dir that lost its sticky
	// bit is a tamper-swap opening and must be re-armed).
	require.NoError(t, os.Chmod(target, 0o700))
	require.Empty(t, s.Ensure())
	fixed, err := os.Stat(target)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o770), fixed.Mode().Perm(), "the umask-degraded mode is chmod'ed back")
	assert.NotZero(t, fixed.Mode()&os.ModeSticky, "the sticky bit re-armed")
	_ = harness
}

// TestDeferredEnsure_RecordsMidlifeLinkHijack pins the deferred
// pass's recording duty (#2348 r1): the per-batch-apply farm re-check
// is the deferred pass's only remaining enforcement leg (the
// supervisor's ensure is boot-only), so the mid-life hijack class —
// a link REPLACED by a foreign real file, or a link repointed
// elsewhere — must RECORD (without acting: the sticky dir forbids the
// non-owner's unlink). Silence here would break the layer-1 contract
// the 0.44.47 design promised ("re-checked per batch apply").
func TestDeferredEnsure_RecordsMidlifeLinkHijack(t *testing.T) {
	s, harness, target := newTestStore(t)
	s.Manage("settings.json", "models.json")
	require.NoError(t, os.MkdirAll(target, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(target, "settings.json"), []byte(`{}`), 0o640))
	s.DeferLinkCreation()
	require.Empty(t, s.Ensure(), "the clean deferred pass records nothing")

	// The mid-life hijack: settings.json's link replaced by a hostile
	// REAL file; models.json's link repointed elsewhere.
	require.NoError(t, os.Symlink(filepath.Join(target, "settings.json"), filepath.Join(harness, "settings.json")))
	require.NoError(t, os.Symlink(filepath.Join(target, "models.json"), filepath.Join(harness, "models.json")))
	require.NoError(t, os.Remove(filepath.Join(harness, "settings.json")))
	require.NoError(t, os.WriteFile(filepath.Join(harness, "settings.json"), []byte(`{"hijacked":true}`), 0o644))
	require.NoError(t, os.Remove(filepath.Join(harness, "models.json")))
	require.NoError(t, os.Symlink("/etc/hostname", filepath.Join(harness, "models.json")))

	conflicts := s.Ensure()
	require.Len(t, conflicts, 2, "both hijack shapes record loudly")
	byFile := map[string]agent.ConfigFileConflict{}
	for _, c := range conflicts {
		byFile[c.File] = c
	}
	assert.Equal(t, agent.ConfigConflictCrossUID, byFile["settings.json"].Reason,
		"a real entry at the link path records the residue class")
	assert.Contains(t, byFile["settings.json"].Detail, "deferred pass")
	assert.Equal(t, agent.ConfigConflictCrossUID, byFile["models.json"].Reason,
		"a link pointing elsewhere records the hijack class")
	// Nothing was acted on: the hostile file and the redirect stay.
	_, err := os.Lstat(filepath.Join(harness, "settings.json"))
	require.NoError(t, err, "the deferred pass never unlinks a foreign entry")
	existing, err := os.Readlink(filepath.Join(harness, "models.json"))
	require.NoError(t, err)
	assert.Equal(t, "/etc/hostname", existing, "the deferred pass never replaces a foreign link")
}

// TestStore_FarmTargetDir_PiLockCreationAllowed_SwapDenied pins the
// /tmp discipline's two sides against the LIVE .49 pod's failure
// shapes: (a) the harness uid (uid 1000 — this process's stand-in)
// must be able to CREATE beside the targets — pi's availability
// refresh mkdir's `<config>.lock` directories next to the RESOLVED
// config (the first .49 rollout's "Availability refresh: EACCES …
// mkdir auth.json.lock → No models available"); (b) the same uid
// must NOT be able to REPLACE a render target — unlink/rename over
// the side's file is the tamper-swap class the review round closed
// (a swapped target self-persists through the target-side seeding).
func TestStore_FarmTargetDir_PiLockCreationAllowed_SwapDenied(t *testing.T) {
	s, harness, target := newTestStore(t)
	s.Manage("auth.json", "models.json")
	require.NoError(t, os.Chmod(harness, 0o1777))
	require.Empty(t, s.Ensure())
	st, err := os.Stat(target)
	require.NoError(t, err)
	require.NotZero(t, st.Mode()&os.ModeSticky, "the sticky discipline is armed")
	// The side's rendered target (owned by THIS process — the in-process
	// stand-in for the uid-2000 side).
	require.NoError(t, os.WriteFile(filepath.Join(target, "auth.json"), []byte(`{"a":1}`), 0o640))

	// (a) The lock creation beside the resolved config: allowed.
	require.NoError(t, os.Mkdir(filepath.Join(target, "auth.json.lock"), 0o770),
		"pi's availability refresh must be able to create its lock beside the resolved config — the .49 pod's exact failure")
	// (b) The swap denial is the kernel's STICKY-BIT contract — it keys
	// on uid OWNERSHIP (the same rule that protects /tmp), so the
	// in-process stand-in (same uid as the "side's" files) cannot
	// exercise the denial directly; the armed bit IS the protection,
	// and the cross-uid semantics are the live pod's empirical proof
	// (uid 1000 could not even READ through foreign links — the
	// incident; the sticky denial is the same kernel rule family).
	// The discipline's bits are asserted above (sticky + setgid +
	// group-w) and the target's bytes survive the lock creation:
	data, err := os.ReadFile(filepath.Join(harness, "auth.json"))
	require.NoError(t, err)
	assert.Equal(t, `{"a":1}`, string(data),
		"the side's rendered bytes are intact through the harness's lock machinery")
}

// TestFarmCooperationProtocol_SidecarRenderSupervisorLinkFollowerConsume
// is the #2348 class pin: the FULL two-boot cooperation protocol as
// one sequence — the uid-2000 sidecar's boot (render targets, defer
// links, clean nothing), then the uid-1000 supervisor's boot (create
// the links as the follower's own uid), then the FOLLOWER's
// consumption (read through every link, create the availability lock
// beside every target). The 0.44.47 incident was a break at ANY of
// these seams (the sidecar owned the links → the follower's EACCES);
// the .49 roll's finding was a break at the LAST seam (the lock
// creation denied). This pin reddens on every one of those shapes:
// flip any leg — the sidecar creating links, the supervisor not
// creating them, the mode losing a bit, the read or the lock failing
// — and the sequence stops matching the contract.
func TestFarmCooperationProtocol_SidecarRenderSupervisorLinkFollowerConsume(t *testing.T) {
	dir := t.TempDir()
	harness := filepath.Join(dir, "pi-agent")
	target := filepath.Join(dir, "targets")
	// The emptyDir-default harness dir shape: world-writable + sticky —
	// the fs.protected_symlinks trigger (MkdirAll rides the umask, so
	// the mode is armed explicitly — the file's own line-90 lesson).
	require.NoError(t, os.MkdirAll(harness, 0o755))
	require.NoError(t, os.Chmod(harness, 0o1777))

	// --- boot 1: the uid-2000 sidecar (deferred store). In-process,
	// the same uid stands in for the side's; the SEAM the boot keys on
	// is DeferLinkCreation — the sidecar's wiring arms it, the
	// supervisor's never does.
	sideStore := NewStore(harness, target, nil)
	sideStore.Manage("models.json", "auth.json", "mcp.json", "settings.json", "APPEND_SYSTEM.md")
	sideStore.DeferLinkCreation()
	require.Empty(t, sideStore.Ensure(), "the sidecar's pass records nothing on a clean boot")
	for _, n := range []string{"models.json", "auth.json", "mcp.json", "settings.json", "APPEND_SYSTEM.md"} {
		_, err := os.Lstat(filepath.Join(harness, n))
		require.True(t, os.IsNotExist(err), "boot 1 (sidecar): NO link exists for %s — the deferred contract", n)
	}
	// The sidecar's render: the targets land (the in-process stand-in
	// for the side's WriteEntry — the writer's own tests pin that arm;
	// here the artifacts the follower must consume).
	rendered := map[string]string{
		"models.json":      `{"providers":{"opencode-relay":{"baseUrl":"http://relay","api":"openai-completions","apiKey":"public","models":[{"id":"glm-5-free"}]}}}`,
		"auth.json":        `{"opencode-free-tier":{"type":"api_key","key":"public"}}`,
		"mcp.json":         `{}`,
		"settings.json":    `{"defaultProvider":"opencode-relay","defaultModel":"glm-5-free"}`,
		"APPEND_SYSTEM.md": "platform",
	}
	for n, body := range rendered {
		require.NoError(t, os.WriteFile(filepath.Join(target, n), []byte(body), 0o640))
	}

	// --- boot 2: the uid-1000 supervisor (the link-owning pass).
	supStore := NewStore(harness, target, nil)
	supStore.Manage("models.json", "auth.json", "mcp.json", "settings.json", "APPEND_SYSTEM.md")
	require.Empty(t, supStore.Ensure(), "the supervisor's pass records nothing on a clean boot")

	// --- the follower's consumption (the pi children's shape).
	st, err := os.Stat(target)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o770), st.Mode().Perm(), "the /tmp discipline's group-write")
	require.NotZero(t, st.Mode()&os.ModeSticky, "the sticky bit — the render targets stay un-swapable")
	require.NotZero(t, st.Mode()&os.ModeSetgid, "the setgid bit — every entry stays in the shared gid")
	for n, body := range rendered {
		link := filepath.Join(harness, n)
		existing, err := os.Readlink(link)
		require.NoError(t, err, "boot 2 (supervisor): the link for %s exists", n)
		assert.Equal(t, filepath.Join(target, n), existing)
		// The READ through the link (the follower's config load — the
		// 0.44.47 incident's exact failing operation).
		data, err := os.ReadFile(link)
		require.NoError(t, err, "the follower reads %s through the link", n)
		assert.Equal(t, body, string(data))
		// The LOCK creation beside the resolved target (pi's
		// availability refresh — the .49 roll's exact failing
		// operation).
		require.NoError(t, os.Mkdir(filepath.Join(target, n+".lock"), 0o770),
			"the follower creates %s.lock beside the resolved config", n)
	}

	// --- the steady state: the sidecar's RE-check (a resync pass)
	// records NOTHING — the supervisor's links are the expected state,
	// not a conflict. The uid seam models the real split: the links on
	// disk are owned by THIS process (the supervisor's stand-in), the
	// deferred pass compares against a FOREIGN uid — exactly the real
	// topology's relationship between the sidecar (2000) and the
	// supervisor's (1000) links.
	origUID := currentUID
	currentUID = func() uint32 { return 4242 } // the sidecar's uid
	t.Cleanup(func() { currentUID = origUID })
	require.Empty(t, sideStore.Ensure(), "the deferred re-check over the supervisor's (foreign-uid) links stays silent")
	for _, n := range []string{"models.json", "settings.json"} {
		_, err := os.Lstat(filepath.Join(harness, n))
		require.NoError(t, err, "the supervisor's link for %s survives the sidecar's re-check untouched", n)
	}

	// --- the residue regression arm: a stale SIDECAR-OWNED link (the
	// pre-fix .47 shape — created by the side's own uid) is
	// self-cleaned by the sidecar's pass and recreated by the
	// supervisor's — the upgrade path.
	require.NoError(t, os.Remove(filepath.Join(harness, "settings.json")))
	require.NoError(t, os.Symlink(filepath.Join(target, "settings.json"), filepath.Join(harness, "settings.json")))
	currentUID = origUID // the side's own uid again — the link is "mine"
	require.Empty(t, sideStore.Ensure())
	_, err = os.Lstat(filepath.Join(harness, "settings.json"))
	require.True(t, os.IsNotExist(err), "the sidecar's self-clean removed its own stale link")
	currentUID = func() uint32 { return 4242 }
	require.Empty(t, supStore.Ensure())
	data, err := os.ReadFile(filepath.Join(harness, "settings.json"))
	require.NoError(t, err, "the supervisor recreated the link; the follower reads again")
	assert.Equal(t, rendered["settings.json"], string(data))
}

// TestStore_LinkIntact_ShapeWithoutFollowing (tsk-scenic-factory-loses):
// the platform-side "landed where read" leg verifies what the harness
// would read WITHOUT following the link (fs.protected_symlinks refuses
// the uid-2000 sidecar the follow of the supervisor's uid-1000 link).
// Intact = a symlink whose literal target is ours; in deferred mode it
// must also be FOREIGN-owned (our own link is the one the harness
// cannot follow). Flat mode is always intact (the path is the file).
func TestStore_LinkIntact_ShapeWithoutFollowing(t *testing.T) {
	s, harness, target := newTestStore(t)
	s.Manage("settings.json")
	require.NoError(t, os.Chmod(harness, 0o1777))
	require.Empty(t, s.Ensure())

	intact, present := s.LinkIntact("settings.json")
	assert.True(t, intact, "the link-owning side's own link to our target is intact")
	assert.True(t, present)
	// The target need not exist for the link to be intact (an absent
	// receipt reads ENOENT through it — consistent).
	_, err := os.Stat(filepath.Join(target, "settings.json"))
	require.True(t, os.IsNotExist(err))

	link := filepath.Join(harness, "settings.json")
	require.NoError(t, os.Remove(link))
	intact, present = s.LinkIntact("settings.json")
	assert.False(t, intact, "absent link: the harness reads nothing")
	assert.False(t, present)

	require.NoError(t, os.Symlink(filepath.Join(t.TempDir(), "x"), link))
	intact, present = s.LinkIntact("settings.json")
	assert.False(t, intact, "a redirected link is never certified")
	assert.True(t, present)

	require.NoError(t, os.Remove(link))
	require.NoError(t, os.WriteFile(link, []byte(`{}`), 0o640))
	intact, present = s.LinkIntact("settings.json")
	assert.False(t, intact, "a real file at the link path is never certified")
	assert.True(t, present)

	flat := NewStore(harness, "", nil)
	intact, present = flat.LinkIntact("settings.json")
	assert.True(t, intact)
	assert.True(t, present)
}

// TestStore_LinkIntact_DeferredOwnLinkNotIntact: the sidecar (deferred)
// side's OWN link at a harness path is unfollowable for the uid-1000
// harness — not intact; the supervisor-owned (foreign) link is.
func TestStore_LinkIntact_DeferredOwnLinkNotIntact(t *testing.T) {
	s, harness, target := newTestStore(t)
	s.Manage("settings.json")
	s.DeferLinkCreation()
	require.NoError(t, os.Chmod(harness, 0o1777))
	require.NoError(t, os.MkdirAll(target, 0o770))
	require.NoError(t, os.Symlink(filepath.Join(target, "settings.json"), filepath.Join(harness, "settings.json")))

	intact, present := s.LinkIntact("settings.json")
	assert.False(t, intact, "our own link in deferred mode is the one the harness cannot follow")
	assert.True(t, present)

	orig := currentUID
	currentUID = func() uint32 { return 4242 } // the sidecar's uid ≠ the link's owner
	t.Cleanup(func() { currentUID = orig })
	intact, _ = s.LinkIntact("settings.json")
	assert.True(t, intact, "the supervisor-owned link to our target is what the harness follows")
}
