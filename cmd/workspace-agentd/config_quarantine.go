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
)

// quarantineDirPerm: group r-x (the shared gid 1000) so the
// quarantined file's owner reaches their bytes; no world access.
const quarantineDirPerm os.FileMode = 0o750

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
	// 0750: the quarantined file's owner must be able to reach and read
	// their quarantined bytes (group r-x via the shared gid on the
	// sidecar-created variant; the uid-1000 supervisor owns its own).
	qdir := filepath.Join(dir, configdelivery.QuarantineDirName)
	if err := os.MkdirAll(qdir, quarantineDirPerm); err != nil {
		return "", fmt.Errorf("quarantine dir: %w", err)
	}
	dest := filepath.Join(qdir, fmt.Sprintf("%s.%d", base, time.Now().UnixNano()))
	if err := os.Rename(path, dest); err != nil {
		return "", fmt.Errorf("quarantine rename: %w", err)
	}
	return dest, nil
}
