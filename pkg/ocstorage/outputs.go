// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ocstorage

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// outputDirs are the data-dir subtrees whose files age out: the 2.x
// shell tool's command output (shell/<project>/sh_<id>.out) and the
// truncated tool output (tool-output/tool_<id>).
var outputDirs = []string{"shell", "tool-output"}

// walkExpired calls fn for every REGULAR file under root whose mtime is
// before cutoff. Symlinks are never followed or reported.
func walkExpired(root string, cutoff time.Time, fn func(path string, size int64)) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // best-effort walk
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil || !info.ModTime().Before(cutoff) {
			return nil //nolint:nilerr // vanished: skip
		}
		fn(p, info.Size())
		return nil
	})
}

// gcOutputs removes expired shell/ and tool-output/ files.
func (e *Engine) gcOutputs(ctx context.Context, res *GCResult) {
	cutoff := e.cfg.Now().Add(-e.cfg.OutputMaxAge)
	for _, d := range outputDirs {
		root := filepath.Join(e.cfg.DataDir, d)
		cat := CatShell
		if d == "tool-output" {
			cat = CatToolOutput
		}
		var victims []string
		var sizes []int64
		_ = walkExpired(root, cutoff, func(p string, size int64) {
			victims = append(victims, p)
			sizes = append(sizes, size)
		})
		for i, p := range victims {
			if ctx.Err() != nil {
				res.Errors = append(res.Errors, ctx.Err().Error())
				return
			}
			if err := os.Remove(p); err != nil {
				if !os.IsNotExist(err) {
					res.Errors = append(res.Errors, "remove output file: "+err.Error())
				}
				continue
			}
			res.OutputFilesRemoved++
			res.FreedByCategory[cat] += sizes[i]
		}
		// Directories are never removed: opencode may hold a created
		// shell/<project> dir and write the next sh_<id>.out into it.
	}
}
