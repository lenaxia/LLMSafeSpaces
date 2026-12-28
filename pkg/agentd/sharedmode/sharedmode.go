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
//	| Path                                    | Owner           | Dirs | Files |
//	|-----------------------------------------|-----------------|------|-------|
//	| platform/ (recursive: seq-cursor,       | the writer uid, | 0770 | 0660  |
//	|   ledger, pi-delivery/, subscriptions,  |   gid 1000      |      |       |
//	|   last-restart-reason.json, *.tmp)      |                 |      |       |
//	| exchange/.opencode-board-* (agentd's    | the writer uid, |  —   | 0660  |
//	|   cross-process tails/journals, *.tmp)  |   gid 1000      |      |       |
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
//     (Repair): uid 1000 platform-init and the uid 2000 platform-dirs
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

// ExchangeStatePrefix names agentd's own files under exchange/ (the
// .opencode-board-{advances,workers,turnends} tails and their .tmp
// compaction siblings). Everything else there is a user payload.
const ExchangeStatePrefix = ".opencode-board-"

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
	Repaired int // entries whose mode changed
	Foreign  int // entries owned by another uid (left to that uid's init)
	Skipped  int // symlinks and special files (never followed or touched)
	Errors   []string
}

func (r *Report) addErr(path string, err error) {
	r.Errors = append(r.Errors, fmt.Sprintf("%s: %v", path, err))
}

// Scope selects what Repair visits under its root.
type Scope int

const (
	// ScopeTree visits the root and everything below it (platform/).
	ScopeTree Scope = iota
	// ScopeExchangeState visits only the root's direct children named
	// ExchangeStatePrefix* (exchange/: agentd state, never payloads).
	ScopeExchangeState
)

// Repair converges the entries under root that uid owns onto the rule:
// group bits added (dirs 0770, files 0660, existing bits and setgid
// kept). The group itself is the pod fsGroup's (setgid-inherited from
// the PVC root) and is never changed. Entries of another uid are counted and
// left alone (a non-root process cannot chmod them; their own uid's
// init repairs them). Symlinks are never followed or modified —
// WalkDir reports them by Lstat type, and the root itself must be a
// real directory. A missing root is not an error (nothing to migrate).
//
// Concurrency: Repair runs in an init container, before any workspace
// process of the pod exists, so the Lstat→Chmod window has no
// concurrent writer to swap a path for a symlink.
func Repair(root string, scope Scope, uid int) Report {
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
	visit := func(path string, d fs.DirEntry) {
		if d.Type()&fs.ModeSymlink != 0 || (!d.IsDir() && !d.Type().IsRegular()) {
			rep.Skipped++
			return
		}
		info, err := os.Lstat(path)
		if err != nil {
			rep.addErr(path, err)
			return
		}
		repairEntry(path, info, uid, &rep)
	}
	switch scope {
	case ScopeExchangeState:
		entries, err := os.ReadDir(root)
		if err != nil {
			rep.addErr(root, err)
			return rep
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ExchangeStatePrefix) && !e.IsDir() {
				visit(filepath.Join(root, e.Name()), e)
			}
		}
	default:
		walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				rep.addErr(path, err)
				if d != nil && d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			visit(path, d)
			return nil
		})
		if walkErr != nil {
			rep.addErr(root, walkErr)
		}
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
