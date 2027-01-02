// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package gocachetrim bounds the Go build cache (GOCACHE) by SIZE.
//
// The workspace Go build cache lives on the workspace PVC
// ($HOME/.cache/go-build — the controller's platformBaseEnv). Go's own
// trim is age-only (entries unused for 5 days, at most once a day), so
// on its own the cache is unbounded within that window: #1758 measured
// an unbounded PVC cache filling a workspace 55%→93% in minutes under
// concurrent Go lanes. This package is the size bound: when the cache
// exceeds MaxBytes, its oldest entry files are removed (least recently
// used first — Go refreshes an entry's mtime on use) until it is at or
// below TargetBytes.
//
// Safety:
//
//   - Only a directory carrying Go's own cache README is ever trimmed
//     (ErrNotGoCache otherwise) — a misconfigured GOCACHE pointing at
//     user data is never a deletion root.
//   - Only regular files named like Go cache entries (<64 hex>-a /
//     <64 hex>-d) inside a 2-hex-char shard directory are counted or
//     removed. README, trim.txt, the fuzz cache, foreign files and
//     symlinks are never touched.
//   - Entries modified within MinAge are never removed. Go refreshes an
//     entry's mtime on use only when it is more than 1h stale, so an
//     entry a running build already resolved can carry an mtime up to
//     1h old; a 2h MinAge keeps a live (<1h) build from losing a file it
//     is about to read. Deleting older entries is exactly what Go's own
//     trim does concurrently with other go commands: a missing entry is
//     a cache miss (rebuild), never a corruption.
//   - Mixed architectures: GOOS/GOARCH and the toolchain version are
//     inputs to every action ID, so amd64 and arm64 builds sharing one
//     PVC never share entries. The other arch's entries simply stop
//     being used and are the first to go under the size bound.
package gocachetrim

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// goCacheREADMEPrefix is the first line of the README the go command
// writes into every cache directory it initializes
// (cmd/go/internal/cache/default.go).
const goCacheREADMEPrefix = "This directory holds cached build artifacts from the Go build system."

// ErrNotGoCache refuses a directory without Go's cache README.
var ErrNotGoCache = errors.New("gocachetrim: directory is not a Go build cache (no Go README)")

// Config is one trim pass.
type Config struct {
	// Dir is the GOCACHE directory.
	Dir string
	// MaxBytes is the trigger: at or below it the pass removes nothing.
	// <= 0 disables trimming.
	MaxBytes int64
	// TargetBytes is the low watermark a triggered pass trims down to
	// (hysteresis — avoids trimming a few files every pass).
	TargetBytes int64
	// MinAge protects recently used entries (see the package doc).
	MinAge time.Duration
	// Now is the clock (tests); nil = time.Now.
	Now func() time.Time
}

// Result reports one pass.
type Result struct {
	BytesBefore int64
	BytesAfter  int64
	BytesFreed  int64
	Removed     int
}

const (
	// ceilingBytes caps the derived bound (the #1758 addendum's 8Gi
	// per-pod cache bound).
	ceilingBytes = int64(8) << 30
	// DefaultMinAge — see the package doc.
	DefaultMinAge = 2 * time.Hour
)

// CapFor derives (MaxBytes, TargetBytes) from the PVC filesystem size:
// max = min(fsTotal/5, 8Gi), target = 3/4 of max. A 15Gi default PVC
// gets a 3Gi cache; the cache can never by itself push a workspace past
// the disk-pressure warning tier (90%). fsTotal <= 0 (unknown) returns
// (0, 0): trimming disabled.
func CapFor(fsTotal int64) (maxBytes, targetBytes int64) {
	if fsTotal <= 0 {
		return 0, 0
	}
	maxBytes = fsTotal / 5
	if maxBytes > ceilingBytes {
		maxBytes = ceilingBytes
	}
	return maxBytes, maxBytes * 3 / 4
}

type entry struct {
	path  string
	size  int64
	mtime time.Time
}

// Trim runs one pass. A missing Dir is a no-op (nothing built yet).
func Trim(ctx context.Context, c Config) (Result, error) {
	var res Result
	if c.Dir == "" {
		return res, nil
	}
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	readme, err := os.ReadFile(filepath.Join(c.Dir, "README"))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if _, serr := os.Stat(c.Dir); errors.Is(serr, fs.ErrNotExist) {
				return res, nil
			}
			return res, ErrNotGoCache
		}
		return res, fmt.Errorf("gocachetrim: read README: %w", err)
	}
	if !bytes.HasPrefix(readme, []byte(goCacheREADMEPrefix)) {
		return res, ErrNotGoCache
	}

	entries, err := scan(ctx, c.Dir)
	if err != nil {
		return res, err
	}
	for _, e := range entries {
		res.BytesBefore += e.size
	}
	res.BytesAfter = res.BytesBefore
	if c.MaxBytes <= 0 || res.BytesBefore <= c.MaxBytes {
		return res, nil
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].mtime.Before(entries[j].mtime) })
	cutoff := now().Add(-c.MinAge)
	for _, e := range entries {
		if res.BytesAfter <= c.TargetBytes {
			break
		}
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if !e.mtime.Before(cutoff) {
			break // sorted: everything after is younger still
		}
		if err := os.Remove(e.path); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				res.BytesAfter -= e.size // a concurrent go trim beat us
			}
			continue
		}
		res.Removed++
		res.BytesFreed += e.size
		res.BytesAfter -= e.size
	}
	return res, nil
}

// scan lists the cache entry files: regular files named
// <64 hex>-{a,d} inside a 2-hex-char shard directory directly under dir.
func scan(ctx context.Context, dir string) ([]entry, error) {
	top, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("gocachetrim: read %s: %w", dir, err)
	}
	var out []entry
	for _, d := range top {
		if !d.IsDir() || !isShardName(d.Name()) { // DirEntry.IsDir is false for a symlink
			continue
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		shard := filepath.Join(dir, d.Name())
		files, err := os.ReadDir(shard)
		if err != nil {
			continue
		}
		for _, f := range files {
			if !f.Type().IsRegular() || !isEntryName(f.Name(), d.Name()) {
				continue
			}
			info, err := f.Info()
			if err != nil {
				continue
			}
			out = append(out, entry{path: filepath.Join(shard, f.Name()), size: info.Size(), mtime: info.ModTime()})
		}
	}
	return out, nil
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func isShardName(s string) bool { return len(s) == 2 && isHex(s) }

// isEntryName matches Go's cache file naming: the hex SHA-256 of the
// action/output ID, "-a" (action entry) or "-d" (output data), in the
// shard named by its first two hex digits.
func isEntryName(name, shard string) bool {
	if len(name) != 66 || name[64] != '-' || (name[65] != 'a' && name[65] != 'd') {
		return false
	}
	return name[:2] == shard && isHex(name[:64])
}
