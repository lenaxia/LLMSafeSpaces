// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package sharedmode is the single definition of the cross-uid mode
// rule for agentd's PVC-persistent state (design 0051 sidecar flip,
// the legacy-PVC fix).
//
// # The rule
//
// agentd's durable state lives on two PVC subPaths whose WRITER uid
// depends on the deployment mode — uid 1000 in single-container mode
// (agentd runs in the workspace container), uid 2000 in sidecar mode
// (design 0051). Every PVC predates whichever mode the pod runs in
// next, so the state must stay writable across a flip in EITHER
// direction (flip on, and the D6.1 rollback). The bridge is the pod's
// shared gid 1000 (pod RunAsGroup + FSGroup; the sidecar runs
// RunAsGroup 1000):
//
//	| Path (exact allowlist: PlatformState, ExchangeState) | Owner     | Dirs | Files |
//	|-------------------------------------------------------|-----------|------|-------|
//	| platform/, platform/pi-delivery/                      | writer    | 0770 |   —   |
//	| platform/{seq-cursor,ledger.wal,                      | uid,      |  —   | 0660  |
//	|   session-subscriptions.json,last-restart-reason.json,|   gid     |      |       |
//	|   pending-asks.json,inflight-turns.json}              |           |      |       |
//	|   + their .tmp/.compact temps                         |   1000    |      |       |
//	| platform/pi-delivery/<session>.jsonl                  |           |  —   | 0660  |
//	| exchange/.opencode-board-{advances,workers,turnends}  |           |  —   | 0660  |
//	|   + their .compact temps                              |           |      |       |
//
// Never in scope — credential plane, stays 0600/0400 and sidecar-only
// or uid-1000-only exactly as design 0051 sets it: /sandbox-cfg/password,
// /sandbox-cfg/admin-token, the bootstrap batch rt/secrets.json and every
// rt/* credential output, /agentd-secrets, relay mint key material.
// None of those live on the PVC; Repair refuses any unlisted name (and
// any credential-shaped name even if listed) without touching it.
//
// exchange/ itself is 0770 (init_fs.go ensureExchangeDir); user payload
// files under exchange/ are NOT agentd state and are never touched.
//
// # Why group-write does not cross design 0051's boundary
//
// platform/ is mounted ONLY where agentd runs: the main container in
// single-container mode (one uid space — design 0055's documented
// weakening) and the SIDECAR in sidecar mode, where no uid-1000
// user-plane container mounts it or the PVC root (mount topology is the
// integrity control, design 0055 M2 — unchanged). The exchange/ tails
// are already a cross-process channel with the uid-1000 supervise-pi
// reader by design (#2100-A). No credential lives on the PVC
// (US-35.7): /sandbox-cfg/password stays 0600 uid 1000 and the sidecar
// keeps its env channel (AGENTD_SIDECAR_PASSWORD).
//
// # Enforcement
//
//   - Writers create in-mode from the first byte (OpenFile / MkdirAll
//     here: umask-proof — 0660 &^ 022 would silently be 0640).
//   - Each mode's platform init repairs the entries ITS uid owns
//     (Repair), restricted to an explicit allowlist (PlatformState,
//     ExchangeState) — credential-bearing paths are never in it and
//     anything unlisted is refused untouched: uid 1000 platform-init and the uid 2000 platform-dirs
//     run in both modes, so legacy entries of either uid converge on
//     every boot. Additive only (never removes bits), never chowns
//     across uids, never follows a symlink — idempotent by
//     construction.
package sharedmode

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	// DirMode is the group bits every agentd state directory carries.
	DirMode os.FileMode = 0o770
	// FileMode is the group bits every agentd state file carries.
	FileMode os.FileMode = 0o660
)

// OpenFile opens name with flag, creating it 0660, and — umask-proof —
// adds the group bits to a file this process owns. Use it for every
// agentd state file on the platform/ and exchange/ subPaths.
func OpenFile(name string, flag int) (*os.File, error) {
	f, err := os.OpenFile(name, flag, FileMode) //nolint:gosec // G302/G304: agentd state path (package doc rule)
	if err != nil {
		return nil, err
	}
	if fi, sErr := f.Stat(); sErr == nil && ownedByMe(fi) && fi.Mode().Perm()&FileMode != FileMode {
		_ = f.Chmod(fi.Mode().Perm() | FileMode) // best-effort; Repair at boot is the backstop
	}
	return f, nil
}

// OpenFresh replaces any previous FILE at name (a stale compaction or
// rename temp — possibly left by the OTHER mode's uid, whose 0600 file
// an O_TRUNC open could not reopen) and creates it anew in-mode.
// Removal needs only the parent's write bit (0770), never ownership.
// A directory (or anything not a regular file or symlink) at name is
// never removed: the open fails exactly as O_TRUNC would have.
func OpenFresh(name string, flag int) (*os.File, error) {
	if fi, err := os.Lstat(name); err == nil {
		if fi.IsDir() || (!fi.Mode().IsRegular() && fi.Mode()&os.ModeSymlink == 0) {
			return nil, &fs.PathError{Op: "open", Path: name, Err: syscall.EISDIR}
		}
		// Unlink acts on the entry itself: a planted symlink is removed
		// as a link, its target untouched.
		if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return OpenFile(name, flag|os.O_CREATE|os.O_EXCL)
}

// MkdirAll creates path (0770) and, when THIS call created the leaf,
// adds the group bits the umask stripped. An existing directory's mode
// is never changed at runtime — converging existing entries is the boot
// repair's job (Repair), not a writer's side effect.
func MkdirAll(path string) error {
	_, statErr := os.Lstat(path)
	created := errors.Is(statErr, fs.ErrNotExist)
	if err := os.MkdirAll(path, DirMode); err != nil {
		return err
	}
	if !created {
		return nil
	}
	if fi, err := os.Lstat(path); err == nil && fi.IsDir() && ownedByMe(fi) && fi.Mode().Perm()&DirMode != DirMode {
		_ = os.Chmod(path, fi.Mode().Perm()|DirMode|(fi.Mode()&os.ModeSetgid)) //nolint:gosec // G302: directory, package doc rule
	}
	return nil
}

// Report counts one Repair pass.
type Report struct {
	Repaired int // allowlisted entries whose mode changed
	Foreign  int // allowlisted entries owned by another uid (left to that uid's init)
	Skipped  int // symlinks and special files (never followed or touched)
	// Refused lists entries outside the allowlist, relative to the
	// root. They are never touched, whatever their mode or owner: an
	// unknown name under platform/ could be anything, and this rule
	// only ever applies to agentd's own non-secret state.
	Refused []string
	Errors  []string
}

func (r *Report) addErr(path string, err error) {
	r.Errors = append(r.Errors, fmt.Sprintf("%s: %v", path, err))
}

// Allowlist names the entries one Repair root may touch. Every name is
// exact (no globs) except DirFileSuffix, which admits regular files
// directly inside one of Dirs with that suffix (pi-delivery/<session>.jsonl
// — the session id is charset-validated by its writer). The root
// directory itself is always included when RootDir is set.
type Allowlist struct {
	RootDir       bool
	Dirs          []string // relative, one level (no nesting below them)
	Files         []string // relative paths
	DirFileSuffix string   // e.g. ".jsonl"; "" admits none
}

func (a Allowlist) allowsDir(rel string) bool {
	if rel == "." {
		return a.RootDir
	}
	for _, d := range a.Dirs {
		if rel == d {
			return true
		}
	}
	return false
}

func (a Allowlist) allowsFile(rel string) bool {
	for _, f := range a.Files {
		if rel == f {
			return true
		}
	}
	if a.DirFileSuffix == "" {
		return false
	}
	dir, base := filepath.Split(rel)
	dir = strings.TrimSuffix(dir, "/")
	if dir == "" || dir == "." || !strings.HasSuffix(base, a.DirFileSuffix) {
		return false
	}
	for _, d := range a.Dirs {
		if dir == d {
			return true
		}
	}
	return false
}

// credentialNameFragments is a deny check ON TOP of the allowlists: an
// allowlisted name that ever matched one of these would be a rule bug,
// and Repair refuses it rather than re-mode a credential. Nothing in
// the platform/ or exchange/ state carries credential material today
// (seq cursor, delivery WAL rows with message text, pi delivery keys,
// session-subscription registry, restart-reason marker with secret
// NAMES only, durable asks — questions/permission requests and their
// answers, board tails) — the credential plane lives on tmpfs
// (/sandbox-cfg, /sandbox-runtime/rt, /agentd-secrets) and in env.
var credentialNameFragments = []string{"secret", "password", "token", "credential", "mint", "auth", ".key", ".pem"}

func looksCredential(rel string) bool {
	low := strings.ToLower(rel)
	for _, f := range credentialNameFragments {
		if strings.Contains(low, f) {
			return true
		}
	}
	return false
}

// PlatformState is the exact set of agentd state on the platform/
// subPath (writers: sessionstate cursor + delivery WAL + durable asks,
// the session subscription store, the pi delivery ledger, the
// restart-reason PVC marker — each with its temp sibling). A NEW
// platform/ file must be added here in the same PR: the boot repair
// refuses unlisted names (so it would never cross a uid flip), and
// sessionstate's TestPlatformFilesOnSharedModeAllowlist pins its own
// names against this list.
var PlatformState = Allowlist{
	RootDir: true,
	Dirs:    []string{"pi-delivery"},
	Files: []string{
		"seq-cursor", "seq-cursor.tmp",
		"ledger.wal", "ledger.wal.compact",
		"session-subscriptions.json", "session-subscriptions.json.tmp",
		"last-restart-reason.json", "last-restart-reason.json.tmp",
		// design 0081 / #2563 durable asks: question + permission
		// requests and their pending answers (InputRequest has no
		// secret-input kind — same class as the WAL's message text).
		"pending-asks.json", "pending-asks.json.tmp",
		// tsk-vanilla-brochure-reviews: the in-flight turn record (session
		// ids, message ids, timestamps — no message text).
		"inflight-turns.json", "inflight-turns.json.tmp",
	},
	DirFileSuffix: ".jsonl",
}

// ExchangeState is agentd's own state under exchange/ (the board tails
// and their compaction temps). The exchange/ directory itself is owned
// by ensureExchangeDir's mode contract and is not touched here; user
// payload files are never in the list.
var ExchangeState = Allowlist{
	Files: []string{
		".opencode-board-advances", ".opencode-board-advances.compact",
		".opencode-board-workers",
		".opencode-board-turnends", ".opencode-board-turnends.compact",
	},
}

// Repair converges the ALLOWLISTED entries under root that uid owns
// onto the rule: group bits added (dirs 0770, files 0660, existing bits
// and setgid kept). The group itself is the pod fsGroup's
// (setgid-inherited from the PVC root) and is never changed. Anything
// not on the allowlist is refused and reported, never touched, and
// never descended into. Allowlisted entries of another uid are counted
// and left alone (a non-root process cannot chmod them; their own uid's
// init repairs them). Symlinks are never followed or modified, and the
// root itself must be a real directory. A missing root is not an error
// (nothing to migrate).
//
// Concurrency: Repair runs in an init container, before any workspace
// process of the pod exists, so the Lstat→Chmod window has no
// concurrent writer to swap a path for a symlink.
func Repair(root string, allow Allowlist, uid int) Report {
	var rep Report
	fi, err := os.Lstat(root)
	if errors.Is(err, fs.ErrNotExist) {
		return rep
	}
	if err != nil {
		rep.addErr(root, err)
		return rep
	}
	if !fi.IsDir() {
		rep.addErr(root, errors.New("not a directory (symlinks are refused, never followed)"))
		return rep
	}
	walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			rep.addErr(path, err)
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		rel, rErr := filepath.Rel(root, path)
		if rErr != nil {
			rep.addErr(path, rErr)
			return nil
		}
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			rep.Skipped++
			return nil
		case d.IsDir():
			if !allow.allowsDir(rel) {
				if rel != "." {
					rep.Refused = append(rep.Refused, rel+"/")
				}
				if rel == "." {
					return nil // root not itself re-moded, but its listed children are
				}
				return fs.SkipDir
			}
		case !d.Type().IsRegular():
			rep.Skipped++
			return nil
		default:
			if !allow.allowsFile(rel) {
				rep.Refused = append(rep.Refused, rel)
				return nil
			}
		}
		if looksCredential(rel) {
			rep.Refused = append(rep.Refused, rel)
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		info, err := os.Lstat(path)
		if err != nil {
			rep.addErr(path, err)
			return nil
		}
		repairEntry(path, info, uid, &rep)
		return nil
	})
	if walkErr != nil {
		rep.addErr(root, walkErr)
	}
	return rep
}

func repairEntry(path string, info os.FileInfo, uid int, rep *Report) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		rep.Skipped++
		return
	}
	if int(st.Uid) != uid {
		rep.Foreign++
		return
	}
	want := FileMode
	if info.IsDir() {
		want = DirMode
	}
	perm := info.Mode().Perm()
	if perm&want != want {
		// The setgid bit (fsGroup-inherited) is kept: it is what makes
		// new entries inherit the shared gid.
		mode := perm | want | (info.Mode() & os.ModeSetgid)
		if err := os.Chmod(path, mode); err != nil { //nolint:gosec // G302: the package doc rule
			rep.addErr(path, err)
			return
		}
		rep.Repaired++
	}
}

func ownedByMe(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Geteuid()
}
