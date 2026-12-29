// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// PIN: the agentd pass derives the cap from the PVC filesystem and
// trims an over-cap cache oldest-first (the wiring of pkg/gocachetrim).
func TestGoCacheTrimPass_BoundsCacheByPVCSize(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "go-build")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "ab"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "README"),
		[]byte("This directory holds cached build artifacts from the Go build system.\n"), 0o644))
	old := time.Now().Add(-72 * time.Hour)
	var paths []string
	for i, c := range []string{"0", "1", "2", "3"} {
		p := filepath.Join(dir, "ab", "ab"+repeatHex(c, 62)+"-d")
		require.NoError(t, os.WriteFile(p, make([]byte, 1000), 0o644))
		mt := old.Add(time.Duration(i) * time.Hour)
		require.NoError(t, os.Chtimes(p, mt, mt))
		paths = append(paths, p)
	}
	// fs 10_000 → max 2_000, target 1_500: 4_000 bytes trims the 3 oldest.
	res, err := goCacheTrimPass(context.Background(), dir, func(string) int64 { return 10_000 })
	require.NoError(t, err)
	assert.Equal(t, 3, res.Removed)
	assert.Equal(t, int64(1000), res.BytesAfter)
	_, err = os.Stat(paths[3])
	assert.NoError(t, err, "the most recently used entry survives")

	// Unknown filesystem size: trimming disabled, nothing touched.
	res, err = goCacheTrimPass(context.Background(), dir, func(string) int64 { return 0 })
	require.NoError(t, err)
	assert.Zero(t, res.Removed)
}

// PIN: without GOCACHE in the env (the agentd sidecar), the loop is a
// no-op that returns immediately.
func TestRunGoCacheTrimmer_NoGOCACHEReturns(t *testing.T) {
	t.Setenv("GOCACHE", "")
	done := make(chan struct{})
	go func() { runGoCacheTrimmer(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("runGoCacheTrimmer must return at once without GOCACHE")
	}
}

func repeatHex(c string, n int) string {
	out := make([]byte, n)
	for i := range out {
		out[i] = c[0]
	}
	return string(out)
}
