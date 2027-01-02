// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package gocachetrim

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var testNow = time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

// newCache lays out a Go-shaped build cache (README + 2-hex shard dirs).
func newCache(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "go-build")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "README"), []byte(goCacheREADMEPrefix+"\nRun \"go clean -cache\" if the directory is getting too large.\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "trim.txt"), []byte("1700000000\n"), 0o644))
	return dir
}

// putEntry writes one cache file of size bytes, last used age ago.
func putEntry(t *testing.T, dir, seed, suffix string, size int, age time.Duration) string {
	t.Helper()
	sum := sha256.Sum256([]byte(seed))
	name := hex.EncodeToString(sum[:]) + "-" + suffix
	shard := filepath.Join(dir, name[:2])
	require.NoError(t, os.MkdirAll(shard, 0o755))
	p := filepath.Join(shard, name)
	require.NoError(t, os.WriteFile(p, make([]byte, size), 0o644))
	mt := testNow.Add(-age)
	require.NoError(t, os.Chtimes(p, mt, mt))
	return p
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func cfg(dir string, max, target int64) Config {
	return Config{Dir: dir, MaxBytes: max, TargetBytes: target, MinAge: 2 * time.Hour, Now: func() time.Time { return testNow }}
}

// PIN: under the cap, nothing is touched.
func TestTrim_UnderCapIsNoop(t *testing.T) {
	dir := newCache(t)
	a := putEntry(t, dir, "a", "d", 1000, 48*time.Hour)
	res, err := Trim(context.Background(), cfg(dir, 10_000, 5_000))
	require.NoError(t, err)
	assert.Equal(t, int64(1000), res.BytesBefore)
	assert.Zero(t, res.Removed)
	assert.True(t, exists(a))
}

// PIN: over the cap, the OLDEST entries go first, down to the target —
// the bound #1758 needed (an unbounded PVC cache filled 55%→93%).
func TestTrim_OverCapRemovesOldestFirstToTarget(t *testing.T) {
	dir := newCache(t)
	oldest := putEntry(t, dir, "1", "d", 4000, 96*time.Hour)
	older := putEntry(t, dir, "2", "d", 4000, 72*time.Hour)
	old := putEntry(t, dir, "3", "a", 4000, 48*time.Hour)
	recent := putEntry(t, dir, "4", "d", 4000, 3*time.Hour)
	res, err := Trim(context.Background(), cfg(dir, 12_000, 9_000))
	require.NoError(t, err)
	assert.Equal(t, int64(16_000), res.BytesBefore)
	assert.Equal(t, int64(8_000), res.BytesAfter, "trims to <= target, oldest first")
	assert.Equal(t, 2, res.Removed)
	assert.False(t, exists(oldest))
	assert.False(t, exists(older))
	assert.True(t, exists(old))
	assert.True(t, exists(recent))
}

// PIN: entries used within MinAge are never removed, even over the cap.
// Go refreshes an entry's mtime on use only when it is >1h stale, so a
// file a running build looked up may carry an mtime up to 1h old; the
// 2h floor keeps a live build from losing an entry it already resolved.
func TestTrim_NeverRemovesRecentlyUsedEntries(t *testing.T) {
	dir := newCache(t)
	hot1 := putEntry(t, dir, "h1", "d", 5000, 10*time.Minute)
	hot2 := putEntry(t, dir, "h2", "a", 5000, 90*time.Minute)
	res, err := Trim(context.Background(), cfg(dir, 1000, 500))
	require.NoError(t, err)
	assert.Zero(t, res.Removed)
	assert.True(t, exists(hot1))
	assert.True(t, exists(hot2))
	assert.Equal(t, int64(10_000), res.BytesAfter, "the cache may stay over the cap while all of it is hot — disk-pressure guidance covers that window")
}

// PIN (never user data): a GOCACHE that is not a Go build cache (no Go
// README) is refused outright — a misconfigured GOCACHE=/workspace must
// never become a deletion root.
func TestTrim_RefusesNonGoCacheDir(t *testing.T) {
	dir := t.TempDir()
	shard := filepath.Join(dir, "ab")
	require.NoError(t, os.MkdirAll(shard, 0o755))
	p := filepath.Join(shard, fmt.Sprintf("%064x-d", 1))
	require.NoError(t, os.WriteFile(p, make([]byte, 5000), 0o644))
	old := testNow.Add(-100 * time.Hour)
	require.NoError(t, os.Chtimes(p, old, old))
	_, err := Trim(context.Background(), cfg(dir, 1, 0))
	require.ErrorIs(t, err, ErrNotGoCache)
	assert.True(t, exists(p))
}

// PIN: only Go cache entry files are candidates — README, trim.txt,
// foreign names, non-shard dirs, symlinks and nested dirs are never
// counted nor deleted.
func TestTrim_OnlyTouchesCacheEntryFiles(t *testing.T) {
	dir := newCache(t)
	entry := putEntry(t, dir, "e", "d", 3000, 100*time.Hour)
	foreign := filepath.Join(dir, entry[len(dir)+1:len(dir)+3], "notes.txt")
	require.NoError(t, os.WriteFile(foreign, make([]byte, 3000), 0o644))
	fuzz := filepath.Join(dir, "fuzz", "x")
	require.NoError(t, os.MkdirAll(filepath.Dir(fuzz), 0o755))
	require.NoError(t, os.WriteFile(fuzz, make([]byte, 3000), 0o644))
	target := filepath.Join(t.TempDir(), "user-file")
	require.NoError(t, os.WriteFile(target, make([]byte, 3000), 0o644))
	shardName := entry[len(dir)+1 : len(dir)+3]
	link := filepath.Join(dir, shardName, shardName+strings.Repeat("0", 62)+"-a") // entry-shaped name: only the type guard refuses it
	require.NoError(t, os.Symlink(target, link))
	for _, p := range []string{foreign, fuzz} {
		old := testNow.Add(-200 * time.Hour)
		require.NoError(t, os.Chtimes(p, old, old))
	}

	res, err := Trim(context.Background(), cfg(dir, 1, 0))
	require.NoError(t, err)
	assert.Equal(t, int64(3000), res.BytesBefore, "only the entry file counts")
	assert.Equal(t, 1, res.Removed)
	assert.False(t, exists(entry))
	for _, p := range []string{foreign, fuzz, link, target, filepath.Join(dir, "README"), filepath.Join(dir, "trim.txt")} {
		assert.True(t, exists(p), "%s must survive", p)
	}
}

// PIN: a missing GOCACHE dir is not an error (fresh PVC, nothing built).
func TestTrim_MissingDirIsNoop(t *testing.T) {
	res, err := Trim(context.Background(), cfg(filepath.Join(t.TempDir(), "absent"), 1, 0))
	require.NoError(t, err)
	assert.Zero(t, res.BytesBefore)
}

// PIN: the cap derives from the PVC — 1/5 of the filesystem, ceiling
// 8Gi (the #1758 addendum's per-pod bound); target is 3/4 of the cap.
func TestCapFor(t *testing.T) {
	const gi = int64(1) << 30
	for _, tc := range []struct {
		fs, wantMax int64
	}{
		{15 * gi, 3 * gi},  // the default 15Gi PVC
		{30 * gi, 6 * gi},  //
		{100 * gi, 8 * gi}, // ceiling binds
		{0, 0},             // unknown filesystem: no cap (trim disabled)
	} {
		max, target := CapFor(tc.fs)
		assert.Equal(t, tc.wantMax, max, "fs=%d", tc.fs)
		assert.Equal(t, tc.wantMax*3/4, target, "fs=%d", tc.fs)
	}
}

// PIN: the README guard matches the README the real go command writes
// (the test binary's own toolchain cache). Skips when the env carries
// no initialized cache.
func TestREADMEPrefixMatchesRealGoCache(t *testing.T) {
	dir := os.Getenv("GOCACHE")
	if dir == "" {
		if d, err := os.UserCacheDir(); err == nil {
			dir = filepath.Join(d, "go-build")
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, "README"))
	if err != nil {
		t.Skipf("no initialized Go cache at %q: %v", dir, err)
	}
	assert.True(t, strings.HasPrefix(string(b), goCacheREADMEPrefix),
		"the go command's cache README changed — the guard would refuse every real cache: %q", string(b))
}
