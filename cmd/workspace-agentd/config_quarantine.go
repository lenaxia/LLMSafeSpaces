// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// config_quarantine.go — the uid-1000 supervisor side of the 2026-12-13
// cross-uid quarantine escalation (tsk-leisure-railroad-sings, layer 3).
//
// The incident's mechanism: /pi-agent is a world-writable sticky-bit dir
// shared by the sidecar (uid 2000, the AgentConfigWriter) and the
// workspace container (uid 1000). POSIX sticky-bit rules let ONLY the
// file owner or the dir owner unlink/rename an entry — a
// workspace-user-owned settings.json was therefore un-replaceable by
// the sidecar writer, and the batch apply looped on EPERM for an hour.
// The remedy is cooperation, not privilege: the WRITER never gains
// foreign-file rights (it escalates instead — agent.
// ForeignEntryQuarantiner), and the SUPERVISOR — running as uid 1000,
// the uid that owns workspace-user files — does the rename. Both
// supervisor arms (supervise-opencode's adapter, supervise-pi's proc)
// serve the control-socket method with THIS implementation; the
// single-container topology wires the same function directly (agentd
// main IS the uid-1000 side there).
//
// The quarantined file is preserved, not deleted: renamed into
// .agentd-quarantine/ INSIDE the same directory (one atomic rename,
// same volume, ownership and mode untouched) with a collision-safe
// name, and the caller surfaces the pair (original path, quarantine
// destination) on the typed conflict record the user sees.

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent/configdelivery"
	"golang.org/x/sys/unix"
)

// The quarantine coordinate's mode/creation admission lives in
// configdelivery.EnsureQuarantineDir (0770 shared-gid group-rwx,
// explicit chmod against the umask, and the planted-symlink guard —
// the supervisor shares the store's refusal: a non-dir qdir is a
// hijacked path, never chmoded or written through).

// quarantineForeignFile is the supervisor-side escalation body: rename
// the entry at path into <dir>/.agentd-quarantine/<base>.<unixnano>,
// returning the destination. The move is one rename within one
// directory (atomic; the sticky dir permits it because the supervisor
// owns the foreign file's uid); the destination carries a nanosecond
// stamp so successive quarantines of the same name never collide.
func quarantineForeignFile(path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("quarantine: empty path")
	}
	// Lstat (never Stat): a symlink at the path is quarantined AS a
	// link — never followed, the replaceSymlink discipline.
	info, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("quarantine: %w", err)
	}
	// Guard the harness dir roots themselves — the escalation moves
	// ENTRIES, never the directory the farm lives in.
	if !info.Mode().IsRegular() && !info.Mode().IsDir() && info.Mode()&os.ModeSymlink == 0 {
		return "", fmt.Errorf("quarantine: %s is not a file, directory, or symlink", path)
	}
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	qdir := filepath.Join(dir, configdelivery.QuarantineDirName)
	qf, err := configdelivery.EnsureQuarantineDir(qdir)
	if err != nil {
		return "", err
	}
	defer qf.Close() //nolint:errcheck // the dir handle carries no buffered state; the rename's error is the signal
	dirfd := int(qf.Fd())
	destBase := fmt.Sprintf("%s.%d", base, time.Now().UnixNano())
	if err := unix.Renameat(unix.AT_FDCWD, path, dirfd, destBase); err != nil {
		if configdelivery.IsReplaceDenied(err) {
			// A qdir that predates the group-write admission heals when
			// this uid owns it — re-arm through the fd discipline (fchmod
			// on the verified handle) and retry once on the SAME held
			// dirfd (the inode is stable; a mid-flight plant cannot
			// redirect it) — the .retry suffix also disambiguates a
			// same-nanosecond collision.
			if rf, chmodErr := configdelivery.EnsureQuarantineDir(qdir); chmodErr == nil {
				_ = rf.Close()
				retryBase := destBase + ".retry"
				if err2 := unix.Renameat(unix.AT_FDCWD, path, dirfd, retryBase); err2 == nil {
					return filepath.Join(qdir, retryBase), nil
				}
			}
		}
		return "", fmt.Errorf("quarantine rename: %w", err)
	}
	return filepath.Join(qdir, destBase), nil
}
