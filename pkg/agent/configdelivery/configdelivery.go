// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package configdelivery — the harness-agnostic agent-config apply
// discipline (2026-12-13 orchestrator-incident, tsk-leisure-railroad-sings).
//
// The incident: /pi-agent is a world-writable, sticky-bit directory
// shared by the sidecar (uid 2000, the AgentConfigWriter's process)
// and the workspace container (uid 1000, the harness and its user).
// The writer's atomic replace (temp + rename) needs unlink rights on
// the target entry; POSIX sticky-bit rules grant those only to the
// file owner or the directory owner. A workspace-user-owned
// settings.json therefore made every Apply fail EPERM — and because
// the writer's render was batch-atomic (first file error fails the
// whole render, sources rolled back), one poisoned file starved
// every other entry: the App credential key rotation sat undelivered
// for an hour behind a settings.json it never needed, and the resync
// retry loop burned the whole window.
//
// Three layers fix the class for ANY harness (both the pi and the
// opencode writers route their file writes through this package):
//
//   - Layer 1, symlink delivery: the platform never writes into a
//     directory the harness user can write. The render target MOVES
//     to a sidecar-owned target dir (uid-2000-owned, 0750 + the pod's
//     shared gid 1000 so the harness still reads through the link);
//     the harness config paths become symlinks to those targets,
//     established ONCE at boot (Ensure) and re-checked per batch
//     apply. Apply itself then writes ONLY the targets — never
//     unlinks, renames, or creates inside the user-writable harness
//     dir — so cross-uid unlink contention is structurally
//     impossible: the opencode leg already had this by mount
//     (/agentd-config: sidecar RW, workspace RO); the pi leg's flat
//     shared dir gets it by the link farm. Pre-existing real files
//     at the link paths (boot migration from the flat layout, or
//     hostile/hand-written files) are quarantined and replaced,
//     loudly.
//
//   - Layer 2, per-file fail-soft with loud conflicts: one
//     unreplaceable or unwritable entry never starves the others.
//     Every entry write is isolated; a failure becomes a TYPED
//     agent.ConfigFileConflict (cross_uid_unreplaceable /
//     write_failed) recorded on the store, surfaced through the
//     writer's agent.ConfigConflictReporter → healthz warning line +
//     the configConflicts field → the controller's SecretsDelivery
//     CRD surface, and returned as *agent.ConfigApplyError so the
//     batch caller treats it like ErrPartialFailure (partial state
//     holds, level-triggered retry converges only the conflicted
//     entry). Silence on a conflict is pinned red.
//
//   - Layer 3, cross-uid quarantine escalation: on a typed cross-uid
//     conflict the store NEVER self-serves a rename of a foreign
//     entry — it escalates to the uid-1000 supervisor side (the
//     agent.ForeignEntryQuarantiner seam: the control-socket method
//     in sidecar mode, an in-process rename in single-container
//     mode), which CAN unlink workspace-user files. The supervisor
//     quarantines the foreign file (rename into .agentd-quarantine/,
//     ownership and mode preserved — the user's bytes survive),
//     the conflict record carries the original path and the
//     quarantine destination, and the entry retry lands the
//     platform-owned file. The two uids cooperate instead of
//     deadlocking.
//
// Flat mode: a Store constructed without a target dir (targetDir
// empty) keeps today's write coordinate — the harness path itself —
// and applies layers 2 and 3 only. That is the single-container
// topology (writer and user share uid 1000; nothing is foreign) and
// the mixed-fleet window of an older controller env: per-entry
// isolation and the escalation still hold there, defense in depth
// under the farm.
package configdelivery

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"golang.org/x/sys/unix"
)

// QuarantineDirName is the per-harness-dir quarantine root the
// uid-1000 escalation moves foreign files into. Sits INSIDE the
// harness dir so the quarantined file stays where its owner can find
// it (same volume, same permissions, path surfaced with the original
// location in the conflict record).
const QuarantineDirName = ".agentd-quarantine"

// quarantineDirPerm is the quarantine dir mode: group rwx (0770) with
// no world access. The group must admit WRITES, not just reads — the
// sidecar and the supervisor share the pod's gid 1000, and whichever
// uid created the dir, the OTHER side of the cross-uid escalation
// renames into it through the group. A 0750 variant (read-only group)
// wedges the escalation: the sidecar-created dir denies the uid-1000
// supervisor's rename EACCES on every pass and the conflict never
// converges. The mode is also set explicitly after MkdirAll — the
// mkdir perm rides the process umask, which silently degrades 0770 to
// 0750 under the default umask 022.
const quarantineDirPerm os.FileMode = 0o770

// targetDirPerm is the target dir mode: the /tmp discipline —
// owner+group rwx (BOTH create classes need it: the uid-2000 side's
// renders, AND the uid-1000 harness's OWN availability machinery —
// pi resolves a config link to this dir and creates `<file>.lock`
// directories BESIDE the resolved config for its credential
// availability refresh; a group-read-only dir made every pi model
// "unavailable" on the first .49 pod, live-verified), NOTHING for
// other, plus setgid (every created entry stays in the shared gid)
// and STICKY (the integrity the 0.44.49 review round's tamper
// finding demanded, in its own "or add sticky" spelling: uid 1000
// can CREATE — its locks, never replacements — but can never unlink
// or rename the uid-2000 render targets, so the credential-bearing
// files (models.json's provider keys, mcp.json's bridge password)
// are un-swapable, and a swapped target would self-persist through
// the writers' target-side seeding — the sticky bit is what closes
// that). The supervisor's boot pass stays LINKS-ONLY: the platform's
// uid-1000 side never writes targets; only pi's own lock machinery
// creates beside them.
const targetDirPerm os.FileMode = 0o770 | os.ModeSetgid | os.ModeSticky

// targetFilePerm is the default rendered-file mode (group-read for
// the shared gid; writers may pass their own — e.g. 0640/0660).
const targetFilePerm os.FileMode = 0o640

// Store is the delivery discipline for one harness's config file
// set: the render targets, the link farm, and the conflict ledger.
// Constructed per writer (pi: the five config files + the marker;
// opencode: agent-config.json); harness-agnostic — the writer tells
// the store its managed names, the store owns where bytes land and
// what happens when they cannot.
//
// Thread-safety: a mutex guards the conflict ledger and the ensure
// pass; entry writes rely on same-dir temp+rename atomicity. The
// writer's own lock serializes Apply against Ensure calls from the
// same process.
type Store struct {
	harnessDir string // the harness's user-writable config dir (pi: /pi-agent)
	targetDir  string // the sidecar-owned render target dir; "" = flat mode
	escalator  agent.ForeignEntryQuarantiner

	// deferLinks is the uid-split ownership rule (the 0.44.47 models
	// incident): when the store runs in a process whose uid must NOT
	// own the harness-dir links, Ensure renders/maintains targets but
	// creates no links. The follower-side kernel rule — fs.protected_
	// symlinks: in a world-writable STICKY dir (the emptyDir default
	// 1777), a symlink is followable only by the dir owner or the
	// link's owner — makes a uid-2000-created link permanently
	// EACCES-follower for every uid-1000 harness process, whatever the
	// target's group bits. The links are therefore OWNED by the
	// uid-1000 supervisor (its Ensure creates them before the first
	// child spawns); the uid-2000 sidecar defers.
	deferLinks bool

	mu      sync.Mutex
	managed map[string]struct{} // the file names this harness's writer renders
	ledger  []conflictRecord    // the typed conflict ledger (see conflictRecord)
}

// conflictRecord is one ledger entry: the surfaced conflict plus its
// origin. Ensure-origin records persist until the next ensure pass
// re-derives them (a farm conflict survives a successful target write
// — the harness still reads the foreign file through the missing
// link); apply-origin records are dropped when the next apply of the
// same entry lands or re-conflicts (current-state semantics: a
// conflict surfaces while it exists, resolution clears it).
type conflictRecord struct {
	conflict   agent.ConfigFileConflict
	fromEnsure bool
}

// NewStore builds the store over one harness config dir. targetDir
// non-empty arms the symlink-delivery farm (renders land in the
// sidecar-owned dir; the harness paths become links); empty keeps the
// flat coordinate (layers 2+3 only). escalator may be nil (no
// uid-1000 side available — conflicts surface and retry, foreign
// entries are never self-served).
func NewStore(harnessDir, targetDir string, escalator agent.ForeignEntryQuarantiner) *Store {
	return &Store{
		harnessDir: harnessDir,
		targetDir:  targetDir,
		escalator:  escalator,
		managed:    map[string]struct{}{},
	}
}

// Manage registers the harness writer's rendered file names — the
// set the farm links and the conflict ledger track. Idempotent.
func (s *Store) Manage(names ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, n := range names {
		if n == "" {
			continue
		}
		s.managed[n] = struct{}{}
	}
}

// FarmArmed reports whether the symlink-delivery layer is active
// (target dir set). Flat mode returns false: writes land on the
// harness path itself.
func (s *Store) FarmArmed() bool { return s.targetDir != "" }

// DeferLinkCreation arms the uid-split ownership rule: this process's
// links are NOT the ones the harness must follow. The uid-2000
// sidecar constructs its store with defer set — it renders targets
// and quarantines residue, but the harness-dir links are the uid-1000
// supervisor's to create and own (fs.protected_symlinks makes a
// foreign-owned link in the world-writable sticky harness dir
// unfollowable by the harness's own uid). Deferred mode also
// self-cleans: a link at a harness path that this process owns and
// that points at our target is REMOVED (pre-fix residue — the
// supervisor's next Ensure recreates it as its own).
func (s *Store) DeferLinkCreation() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deferLinks = true
}

// Target is the WRITE coordinate for a managed file: the
// sidecar-owned target in farm mode, the harness path itself in flat
// mode. Apply writes here and nowhere else — the user-writable
// harness dir is never a write coordinate in farm mode.
func (s *Store) Target(name string) string {
	if s.targetDir != "" {
		return filepath.Join(s.targetDir, name)
	}
	return s.HarnessPath(name)
}

// InternalPath is the coordinate for a platform-internal side file
// (a render manifest): target side in farm mode — the harness never
// reads it, so no link is spent — harness side in flat mode.
func (s *Store) InternalPath(name string) string {
	return s.Target(name)
}

// ReadPath is the coordinate for the WRITER's own reads of a managed
// file (the writer's loadExisting — seeding sources from the current
// state): the TARGET side in farm mode, never the link. A uid that
// cannot follow the link (fs.protected_symlinks: foreign link owner
// in the world-writable sticky dir) still seeds correctly from the
// target; flat mode reads the harness path as always.
func (s *Store) ReadPath(name string) string {
	if s.targetDir != "" {
		return s.Target(name)
	}
	return s.HarnessPath(name)
}

// HarnessPath is the harness's READ coordinate for a managed file. In
// farm mode this is the link; only the harness uid (the link's owner)
// may traverse it — platform-side readers use ReadPath + LinkIntact.
func (s *Store) HarnessPath(name string) string {
	return filepath.Join(s.harnessDir, name)
}

// LinkIntact reports whether the harness's read of name resolves to
// our target, WITHOUT following the link (tsk-scenic-factory-loses).
// fs.protected_symlinks refuses the uid-2000 sidecar a follow of the
// uid-1000 supervisor's link in the world-writable sticky harness dir
// (EACCES), so a platform-side "landed where read" check must never
// read through it: it verifies the link shape (Lstat + Readlink) and
// reads the bytes from ReadPath. Intact = a symlink whose literal
// target is Target(name) and — in deferred mode — not owned by this
// process (our own link is the one the harness cannot follow; the
// supervisor recreates it as its own). Flat mode: the harness path is
// the file itself, always "intact". present reports whether ANY entry
// sits at the harness path (an absent link reads ENOENT for the
// harness — the absent-receipt shape is consistent with it).
func (s *Store) LinkIntact(name string) (intact, present bool) {
	if s.targetDir == "" {
		return true, true
	}
	link := s.HarnessPath(name)
	info, err := os.Lstat(link)
	if err != nil {
		return false, !os.IsNotExist(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return false, true
	}
	existing, err := os.Readlink(link)
	if err != nil || existing != s.Target(name) {
		return false, true
	}
	s.mu.Lock()
	deferred := s.deferLinks
	s.mu.Unlock()
	if deferred {
		if owner, ok := entryOwner(link); ok && owner == currentUID() {
			return false, true
		}
	}
	return true, true
}

// Ensure establishes the link farm: for every managed name, the
// harness path must be a symlink to our target. Runs at boot (before
// the first Apply — the #857 stamp-before-read ordering) and again
// per batch apply (a boot-time conflict retries once the uid-1000
// supervisor side is up: at sidecar boot the main container has not
// started, so the escalation is unreachable and the conflict must
// survive loudly to the first resync, not crash the boot).
//
// Per name, the cases (link-owning mode — the uid-1000 supervisor):
//
//   - absent            → create the link (create-in-dir is permitted
//     for any writer the dir's mode admits; no unlink of anything).
//   - link → our target, owned by us → idempotent no-op.
//   - link → our target, foreign owner → the fs.protected_symlinks
//     class (the 0.44.47 incident): a world-writable STICKY dir (the
//     emptyDir default) denies every OTHER uid from following it —
//     the link is functionally dead for the harness. Recorded LOUD
//     (unresolvable in-process: the sticky dir forbids the unlink);
//     heals only when the link's owning side removes it.
//   - link → elsewhere   → a hijacked redirect: quarantined via the
//     escalation (a link the writer did not create is foreign), then
//     replaced.
//   - real file/dir     → boot migration from the flat layout or a
//     hostile/hand-written file: quarantined (escalation when the
//     direct rename is denied — the sticky-dir cross-uid case;
//     direct when the entry is the writer's own, e.g. old-layout
//     residue written by the same uid), then replaced.
//
// Deferred mode (DeferLinkCreation — the uid-2000 sidecar) maintains
// the target dir and the residue quarantine but creates NO links;
// its OWN stale links (pre-fix residue pointing at our targets) are
// removed so the owning side recreates them. Foreign-owned links are
// left alone: they are the supervisor's (or a hostile actor's — the
// supervisor's pass records them loudly).
//
// Every quarantine is RECORDED (typed conflict with the original
// path and the quarantine destination) and every unresolved conflict
// is LOUD — returned for the caller's log and held on the store for
// the ConfigConflictReporter surface. Ensure never fails the boot:
// an unresolvable entry records its conflict and leaves the foreign
// file in place; the platform render still lands on the target side
// and converges on a later pass once the escalation succeeds.
func (s *Store) Ensure() []agent.ConfigFileConflict {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ledger = nil
	if s.targetDir == "" {
		return nil // flat mode: no farm, no link maintenance
	}
	if err := os.MkdirAll(s.targetDir, targetDirPerm); err != nil {
		// The target dir is our own; a failure here is environmental.
		// Record it per-name so the surface stays loud and retried.
		for name := range s.managed {
			s.recordLocked(agent.ConfigFileConflict{
				File:   name,
				Path:   s.HarnessPath(name),
				Reason: agent.ConfigConflictWriteFailed,
				Detail: fmt.Sprintf("target dir: %v", err),
			}, true)
		}
		return s.conflictsSnapshotLocked()
	}
	// The mkdir perm rides the process umask (the quarantine dir's
	// own lesson): chmod explicitly — but STAT-FIRST and only on a
	// real mode mismatch. A non-owner's chmod returns EPERM even when
	// the mode is already correct, and the sidecar OWNS the dir (it
	// creates it at boot, gated before the main container starts), so
	// an unconditional chmod would record false write_failed conflicts
	// on every supervisor-side ensure pass (verified empirically:
	// uid-1000 chmod on a correct uid-2000-owned dir → EPERM).
	if st, err := os.Stat(s.targetDir); err != nil || st.Mode().Perm() != targetDirPerm.Perm() ||
		st.Mode()&(os.ModeSticky|os.ModeSetgid) != targetDirPerm&(os.ModeSticky|os.ModeSetgid) {
		if err := os.Chmod(s.targetDir, targetDirPerm); err != nil {
			// A real mismatch we cannot fix (a foreign-owned dir with
			// the wrong mode). Record it per-name — loud, retried.
			for name := range s.managed {
				s.recordLocked(agent.ConfigFileConflict{
					File:   name,
					Path:   s.HarnessPath(name),
					Reason: agent.ConfigConflictWriteFailed,
					Detail: fmt.Sprintf("target dir chmod: %v", err),
				}, true)
			}
		}
	}
	for name := range s.managed {
		if s.deferLinks {
			s.cleanDeferredLinkLocked(name)
		} else {
			s.ensureLinkLocked(name)
		}
	}
	return s.conflictsSnapshotLocked()
}

// cleanDeferredLinkLocked is the deferred-mode pass for one managed
// name: never create, never replace — only remove OUR OWN stale link
// (pre-fix residue pointing at our target: the follower side cannot
// follow it, and the owning supervisor must be able to recreate it).
// Every OTHER shape at the harness path (a foreign-owned link, a link
// pointing elsewhere, a real entry) is RECORDED without being acted
// on: the deferred pass is the per-batch-apply farm re-check's only
// remaining leg (the supervisor's own ensure is boot-only), so the
// mid-life hijack class must still surface — the record rides the
// writer's conflict surface to healthz + the CRD, and healing is the
// supervisor's next boot or the owning-side escalation. Silence here
// would break the layer-1 contract ("re-checked per batch apply")
// the 0.44.47 design promised. Caller holds mu.
func (s *Store) cleanDeferredLinkLocked(name string) {
	link := s.HarnessPath(name)
	info, err := os.Lstat(link)
	if err != nil {
		return // absent — correctly deferred, nothing to record
	}
	if info.Mode()&os.ModeSymlink == 0 {
		// A real entry where a link must be: the flat-layout residue /
		// hostile-file class — the deferred side records it (the
		// supervisor's boot pass quarantines it; the batch apply's
		// ensure-before-Apply retries the escalation).
		s.recordLocked(agent.ConfigFileConflict{
			File: name, Path: link, Reason: agent.ConfigConflictCrossUID,
			Detail: "deferred pass: a real entry sits at the link path — recorded for the owning side's quarantine pass",
		}, true)
		return
	}
	existing, rErr := os.Readlink(link)
	if rErr != nil || existing != s.Target(name) {
		// A link pointing elsewhere: the hijack class — recorded, not
		// replaced (the sticky dir forbids the non-owner's unlink; the
		// supervisor's next boot handles its own).
		s.recordLocked(agent.ConfigFileConflict{
			File: name, Path: link, Reason: agent.ConfigConflictCrossUID,
			Detail: "deferred pass: a link pointing elsewhere (hijack or stale) — recorded for the owning side's replacement pass",
		}, true)
		return
	}
	if owner, ok := entryOwner(link); ok && owner != currentUID() {
		// Our target, foreign owner — the supervisor's steady state
		// (its uid owns the links; ours never must). NOT a conflict:
		// recording here would noise every healthy resync — the
		// foreign-link class is the SUPERVISOR's to report (its own
		// pass fires the record exactly when IT cannot follow the
		// link), and it surfaces over the supervisor status seam.
		return
	}
	if err := os.Remove(link); err != nil && !os.IsNotExist(err) {
		s.recordLocked(agent.ConfigFileConflict{
			File: name, Path: link, Reason: agent.ConfigConflictWriteFailed,
			Detail: fmt.Sprintf("deferred self-clean: remove: %v", err),
		}, true)
	}
}

// currentUID is the process-uid comparison the link-ownership checks
// key on (a seam: the foreign-owner branch's pin drives it — the
// kernel rule itself was verified live on the 0.44.47 incident pod).
// The uid is non-negative on every supported platform (Linux uids are
// uint32; Go's os.Getuid answers int) — the narrowing is exact.
var currentUID = func() uint32 {
	return uint32(os.Getuid()) //nolint:gosec // G115: uid ≥ 0, the narrowing is exact
}

// entryOwner reports a path entry's owning uid (Lstat — a symlink is
// never followed).
func entryOwner(path string) (uint32, bool) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return st.Uid, true
}

// ensureLinkLocked enforces one managed name's link. Caller holds mu.
func (s *Store) ensureLinkLocked(name string) {
	link := s.HarnessPath(name)
	target := s.Target(name)
	info, err := os.Lstat(link)
	if os.IsNotExist(err) {
		if err := os.Symlink(target, link); err != nil && !os.IsExist(err) {
			s.recordLocked(agent.ConfigFileConflict{
				File: name, Path: link, Reason: agent.ConfigConflictWriteFailed,
				Detail: fmt.Sprintf("create link: %v", err),
			}, true)
		}
		return
	}
	if err != nil {
		s.recordLocked(agent.ConfigFileConflict{
			File: name, Path: link, Reason: agent.ConfigConflictWriteFailed,
			Detail: fmt.Sprintf("lstat: %v", err),
		}, true)
		return
	}
	if info.Mode()&os.ModeSymlink != 0 {
		if existing, rErr := os.Readlink(link); rErr == nil && existing == target {
			if owner, ok := entryOwner(link); ok && owner != currentUID() {
				// Our target, foreign owner: the fs.protected_symlinks
				// class — in the world-writable sticky harness dir the
				// link is unfollowable for every uid except the dir
				// owner (root) and the link's owner. The sticky dir also
				// forbids OUR unlink of a foreign entry, so this is
				// unresolvable from here: record it loudly (the harness
				// reads nothing through a dead link); the owning side
				// must remove it.
				s.recordLocked(agent.ConfigFileConflict{
					File: name, Path: link, Reason: agent.ConfigConflictForeignLink,
					Detail: fmt.Sprintf("link owner uid %d, this process uid %d — fs.protected_symlinks denies the harness uid from following it; the owner must remove it", owner, currentUID()),
				}, true)
			}
			return // our link, intact — the idempotent common case
		}
		// A link that does not point at our target: foreign (hijack or
		// stale layout). Quarantine, then replace.
		if q := s.quarantineForeignLocked(name, link, "symlink redirect", true); q.resolved {
			_ = os.Symlink(target, link)
		}
		return
	}
	// A real file or directory where the link must be: the flat-layout
	// residue / hostile file class. Quarantine, then replace.
	if q := s.quarantineForeignLocked(name, link, "real file", true); q.resolved {
		_ = os.Symlink(target, link)
	}
}

// quarantineResult is the internal outcome of one quarantine attempt.
type quarantineResult struct {
	resolved    bool   // the foreign entry was moved
	destination string // where it went ("" while unresolved)
}

// quarantineForeignLocked moves one foreign entry out of the way,
// escalating when the direct rename is denied. Discipline (layer 3):
// the uid-2000 writer side NEVER self-serves a rename it is not
// POSIX-entitled to — it first tries the direct rename (the entry may
// be its own old-layout residue; same-uid test processes also land
// here, which is what makes the contract unit-testable), and any
// EPERM/EACCES refusal falls through to the uid-1000 escalation. The
// conflict record is kept either way: resolved records carry the
// quarantine destination (the user's file is preserved, its original
// path named); unresolved records carry the refusal detail and stay
// on the surface until a later pass converges them. Caller holds mu.
func (s *Store) quarantineForeignLocked(name, path, class string, fromEnsure bool) quarantineResult {
	conflict := agent.ConfigFileConflict{File: name, Path: path}
	dest, directErr := quarantineMove(path)
	if directErr == nil {
		conflict.Reason = agent.ConfigConflictCrossUID
		conflict.QuarantinedTo = dest
		conflict.Detail = fmt.Sprintf("foreign %s quarantined (writer-uid rename)", class)
		s.recordLocked(conflict, fromEnsure)
		return quarantineResult{resolved: true, destination: dest}
	}
	if !IsReplaceDenied(directErr) {
		// Not a permission refusal (ENOENT race, ENOSPC, ...): surface
		// as the write-failed class; retry on the next pass.
		conflict.Reason = agent.ConfigConflictWriteFailed
		conflict.Detail = fmt.Sprintf("quarantine %s: %v", class, directErr)
		s.recordLocked(conflict, fromEnsure)
		return quarantineResult{}
	}
	if s.escalator == nil {
		conflict.Reason = agent.ConfigConflictCrossUID
		conflict.Detail = fmt.Sprintf("foreign %s unreplaceable and no uid-1000 escalation wired", class)
		s.recordLocked(conflict, fromEnsure)
		return quarantineResult{}
	}
	dest, escErr := s.escalator(path)
	if escErr != nil {
		conflict.Reason = agent.ConfigConflictCrossUID
		conflict.Detail = fmt.Sprintf("foreign %s unreplaceable; uid-1000 escalation failed: %v", class, escErr)
		s.recordLocked(conflict, fromEnsure)
		return quarantineResult{}
	}
	conflict.Reason = agent.ConfigConflictCrossUID
	conflict.QuarantinedTo = dest
	conflict.Detail = fmt.Sprintf("foreign %s quarantined via uid-1000 escalation", class)
	s.recordLocked(conflict, fromEnsure)
	return quarantineResult{resolved: true, destination: dest}
}

// WriteEntry applies one rendered file: atomic temp+rename onto the
// TARGET, with the per-entry conflict discipline (layers 2+3). In
// farm mode the target is sidecar-owned and this cannot hit a
// foreign-uid refusal; in flat mode it can, and the discipline is
// the defense in depth: on a replace-denied error the entry is
// classified cross_uid_unreplaceable, the foreign file is quarantined
// (directly when entitled, else via the escalation), and the write
// retried ONCE — so the entry converges in-pass when the two uids
// cooperate, and records a loud, retried conflict when they cannot
// yet. Any other error class is recorded as write_failed. The entry
// NEVER fails the caller's whole render: the error is folded into the
// conflict ledger and surfaced through Conflicts().
func (s *Store) WriteEntry(name string, data []byte, perm os.FileMode) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if perm == 0 {
		perm = targetFilePerm
	}
	s.dropApplyRecordsLocked(name)
	if err := AtomicWrite(s.Target(name), data, perm); err != nil {
		if !IsReplaceDenied(err) {
			s.recordLocked(agent.ConfigFileConflict{
				File: name, Path: s.Target(name), Reason: agent.ConfigConflictWriteFailed,
				Detail: err.Error(),
			}, false)
			return &agent.ConfigApplyError{Conflicts: s.conflictsSnapshotLocked()}
		}
		// Cross-uid (or unwritable-dir) refusal: quarantine the blocker
		// and retry the entry once. Flat mode only in practice — the
		// farm's target dir is the writer's own.
		path := s.HarnessPath(name)
		if q := s.quarantineForeignLocked(name, path, "file", false); q.resolved {
			if err := AtomicWrite(s.Target(name), data, perm); err != nil {
				s.recordLocked(agent.ConfigFileConflict{
					File: name, Path: path, Reason: agent.ConfigConflictWriteFailed,
					Detail: err.Error(),
				}, false)
				return &agent.ConfigApplyError{Conflicts: s.conflictsSnapshotLocked()}
			}
			return nil // landed after escalation — the record stays surfaced
		}
		return &agent.ConfigApplyError{Conflicts: s.conflictsSnapshotLocked()}
	}
	return nil
}

// RemoveEntry applies one fileRemove action to the TARGET (absence is
// the delete). In farm mode the harness link stays — readers see
// ENOENT through it, pi's default state for an optional file — and
// the writer never unlinks inside the user-writable dir. In flat mode
// the removal targets the harness path and follows the same conflict
// discipline as WriteEntry.
func (s *Store) RemoveEntry(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropApplyRecordsLocked(name)
	if s.targetDir != "" {
		if err := os.Remove(s.Target(name)); err != nil && !os.IsNotExist(err) {
			s.recordLocked(agent.ConfigFileConflict{
				File: name, Path: s.Target(name), Reason: agent.ConfigConflictWriteFailed,
				Detail: err.Error(),
			}, false)
			return &agent.ConfigApplyError{Conflicts: s.conflictsSnapshotLocked()}
		}
		return nil
	}
	if err := os.Remove(s.HarnessPath(name)); err != nil && !os.IsNotExist(err) {
		if IsReplaceDenied(err) {
			path := s.HarnessPath(name)
			if q := s.quarantineForeignLocked(name, path, "file", false); q.resolved {
				if err := os.Remove(s.Target(name)); err != nil && !os.IsNotExist(err) {
					s.recordLocked(agent.ConfigFileConflict{
						File: name, Path: path, Reason: agent.ConfigConflictWriteFailed,
						Detail: err.Error(),
					}, false)
					return &agent.ConfigApplyError{Conflicts: s.conflictsSnapshotLocked()}
				}
				return nil
			}
			return &agent.ConfigApplyError{Conflicts: s.conflictsSnapshotLocked()}
		}
		s.recordLocked(agent.ConfigFileConflict{
			File: name, Path: s.HarnessPath(name), Reason: agent.ConfigConflictWriteFailed,
			Detail: err.Error(),
		}, false)
		return &agent.ConfigApplyError{Conflicts: s.conflictsSnapshotLocked()}
	}
	return nil
}

// Conflicts returns the current typed conflict ledger (the ensure
// pass's records plus any entry conflicts of the last apply). The
// writer's agent.ConfigConflictReporter surface serves this; healthz
// renders it; the controller mirrors it into SecretsDelivery.
func (s *Store) Conflicts() []agent.ConfigFileConflict {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conflictsSnapshotLocked()
}

// recordLocked appends one record. Caller holds mu.
func (s *Store) recordLocked(c agent.ConfigFileConflict, fromEnsure bool) {
	s.ledger = append(s.ledger, conflictRecord{conflict: c, fromEnsure: fromEnsure})
}

// dropApplyRecordsLocked clears the apply-origin records for one
// entry (the entry is being re-applied: its prior apply conflict is
// stale — either it lands now or a fresh record replaces it). Ensure
// records survive: a farm conflict describes the LINK, not the target
// write. Caller holds mu.
func (s *Store) dropApplyRecordsLocked(name string) {
	kept := s.ledger[:0]
	for _, r := range s.ledger {
		if !r.fromEnsure && r.conflict.File == name {
			continue
		}
		kept = append(kept, r)
	}
	s.ledger = kept
}

// conflictsSnapshotLocked copies the ledger to the surfaced shape.
// Caller holds mu.
func (s *Store) conflictsSnapshotLocked() []agent.ConfigFileConflict {
	if len(s.ledger) == 0 {
		return nil
	}
	out := make([]agent.ConfigFileConflict, len(s.ledger))
	for i, r := range s.ledger {
		out[i] = r.conflict
	}
	return out
}

// --- quarantine + classification helpers ---------------------------------

// EnsureQuarantineDir arms the quarantine dir at qdir with fd discipline
// and returns the open dir handle. The O_NOFOLLOW|O_DIRECTORY open
// resolves the coordinate ATOMICALLY at the kernel — the round-4 race
// finding's window is closed by construction, not by a check-then-act
// sequence: a planted `.agentd-quarantine` symlink (standing or
// mid-flight) fails the open (ENOTDIR/ELOOP) and is REFUSED — never
// chmoded or written through. Absent → created (the mkdir mode rides
// the umask, so the FD is fchmod'd explicitly — never a path chmod; a
// sticky parent denies the tenant a post-create swap of our dir, and a
// pre-create plant loses at the open). Existing real dir → best-effort
// fchmod admission (a foreign-owned dir heals on its owner's pass; the
// EPERM is swallowed — the refusal surfaces through the rename). The
// caller renames THROUGH the returned handle (Renameat with the dir fd)
// so a mid-flight plant can neither be chmoded nor written through, and
// owns closing it. Exported because the uid-1000 supervisor side
// (cmd/workspace-agentd) prepares the same coordinate.
func EnsureQuarantineDir(qdir string) (*os.File, error) {
	fd, err := unix.Open(qdir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if os.IsNotExist(err) {
		// 0770 is the deliberate round-1 convergence design: group-rwx
		// admission for the cross-uid escalation's other uid. Lowering it
		// re-wedges the escalation (the round-1 bug class) — gosec G301's
		// 0750 expectation does not apply to a shared-gid coordinate.
		if mkErr := os.Mkdir(qdir, quarantineDirPerm); mkErr != nil && !os.IsExist(mkErr) { //nolint:gosec // G301: 0770 deliberate — the shared-gid escalation admission, see above
			return nil, fmt.Errorf("quarantine dir: %w", mkErr)
		}
		// The Mkdir either created OUR dir (the sticky parent denies the
		// tenant a post-create swap) or hit EEXIST on a won race — the
		// NOFOLLOW open refuses a planted link either way.
		fd, err = unix.Open(qdir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	}
	if err != nil {
		return nil, fmt.Errorf("quarantine dir: %w (a planted link is refused, never followed)", err)
	}
	f := os.NewFile(uintptr(fd), qdir)
	_ = f.Chmod(quarantineDirPerm)
	return f, nil
}

// quarantineRaceHook, when non-nil, runs between the quarantine dir's
// arming and the entry's rename — the injectable seam the mid-flight
// plant pin drives (TestEnsureQuarantineDir_PlantedMidFlight_
// TargetModeUnchanged). Nil in production: a single nil-check on a
// cold quarantine path.
var quarantineRaceHook func(qdir string)

// quarantineMove renames the entry at path into the harness dir's
// .agentd-quarantine/ subtree (ownership and mode preserved — the
// user's bytes survive; the conflict record names both ends). The
// move stays within one directory so it is one atomic rename.
// Refusals (EPERM/EACCES) are the cross-uid signal the caller
// escalates on.
func quarantineMove(path string) (string, error) {
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	qdir := filepath.Join(dir, QuarantineDirName)
	qf, err := EnsureQuarantineDir(qdir)
	if err != nil {
		return "", err
	}
	defer qf.Close() //nolint:errcheck // the dir handle carries no buffered state; the rename's error is the signal
	dirfd := int(qf.Fd())
	if quarantineRaceHook != nil {
		quarantineRaceHook(qdir)
	}
	destBase := fmt.Sprintf("%s.%d", base, os.Getpid())
	if err := unix.Renameat(unix.AT_FDCWD, path, dirfd, destBase); err != nil {
		if IsReplaceDenied(err) {
			// A qdir that predates the group-write admission (an older
			// 0750) heals when this uid owns it — re-arm through the fd
			// discipline (fchmod on the verified handle, never a path
			// chmod) and retry once on the SAME held dirfd (the inode is
			// stable; a mid-flight plant cannot redirect it) — the
			// .retry suffix also disambiguates a same-second/pid
			// collision.
			if rf, chmodErr := EnsureQuarantineDir(qdir); chmodErr == nil {
				_ = rf.Close()
				retryBase := destBase + ".retry"
				if err2 := unix.Renameat(unix.AT_FDCWD, path, dirfd, retryBase); err2 == nil {
					return filepath.Join(qdir, retryBase), nil
				}
			}
		}
		// A same-second/same-pid collision is not a conflict signal —
		// disambiguate once (name-only; the fd-held dir is stable).
		retryBase := destBase + ".retry"
		if err2 := unix.Renameat(unix.AT_FDCWD, path, dirfd, retryBase); err2 == nil {
			return filepath.Join(qdir, retryBase), nil
		}
		return "", fmt.Errorf("quarantine rename %s: %w", path, err)
	}
	return filepath.Join(qdir, destBase), nil
}

// IsReplaceDenied reports whether err is the POSIX refusal class
// behind the incident: unlink/rename/create denied (EPERM — the
// sticky-bit rule; EACCES — the dir-mode rule). Both are the
// "another uid owns this" signal on a shared dir. Exported because
// the uid-1000 supervisor side (cmd/workspace-agentd) classifies the
// same refusal classes on its own rename.
func IsReplaceDenied(err error) bool {
	if errors.Is(err, os.ErrPermission) {
		return true
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno == syscall.EPERM || errno == syscall.EACCES
	}
	return false
}

// AtomicWrite writes data to a temp file in path's directory, then
// renames it into place (readers never observe a partial file; rename
// is atomic on POSIX, same-mount via same-dir temp). Shared by every
// harness writer — one write discipline, one conflict classification.
// Exported for the writers' internal side files (render manifests and
// the like) that ride the store's coordinates without the per-entry
// conflict machinery (a manifest write failure is a render failure,
// not a quarantine candidate).
func AtomicWrite(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".agent-config-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("rename temp to target: %w", err)
	}
	return nil
}
