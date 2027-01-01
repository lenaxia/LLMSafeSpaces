// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// disk_consumers_test.go — the 2027-01-02 top-consumers pins: the list
// is bounded (topN), ordered largest first, spans both roots, reports a
// budget-truncated walk as partial, and rides the pressure sample only
// in the disk band (with the reopen marks always present).

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeFileOfSize(t *testing.T, path string, n int) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, make([]byte, n), 0o600))
}

func TestMeasureDiskConsumers_BoundedOrderedBothRoots(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "workspace")
	tmp := filepath.Join(base, "tmp")
	// Eight children across two roots, distinct sizes (non-zero bytes so
	// the allocation is real, not sparse).
	sizes := map[string]int{
		filepath.Join(ws, "wt-big", "a", "blob"):  3 << 20,
		filepath.Join(ws, "wt-mid", "blob"):       1 << 20,
		filepath.Join(ws, "small1"):               4 << 10,
		filepath.Join(ws, "small2", "x"):          8 << 10,
		filepath.Join(tmp, "build", "cache.bin"):  2 << 20,
		filepath.Join(tmp, "go-build", "o1"):      768 << 10,
		filepath.Join(tmp, "go-build", "nest/o2"): 768 << 10,
		filepath.Join(tmp, "tiny"):                1 << 10,
	}
	for p, n := range sizes {
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		b := []byte(strings.Repeat("x", n))
		require.NoError(t, os.WriteFile(p, b, 0o600))
	}

	top, partial := measureDiskConsumers(ws, []string{ws, tmp, ws}, 5, 1_000_000, time.Now().Add(time.Minute))
	assert.False(t, partial)
	require.Len(t, top, 5, "bounded to topN even with eight candidates")
	assert.Equal(t, filepath.Join(ws, "wt-big"), top[0].Path)
	assert.Equal(t, filepath.Join(tmp, "build"), top[1].Path, "/tmp's consumers rank beside /workspace's")
	assert.Equal(t, filepath.Join(tmp, "go-build"), top[2].Path, "a child's whole tree is summed (2 × 768 KiB)")
	assert.Equal(t, filepath.Join(ws, "wt-mid"), top[3].Path)
	for i := 1; i < len(top); i++ {
		assert.GreaterOrEqual(t, top[i-1].Bytes, top[i].Bytes, "largest first")
	}
	assert.GreaterOrEqual(t, top[0].Bytes, int64(3<<20))
	// The duplicate root is measured once.
	seen := map[string]bool{}
	for _, c := range top {
		assert.False(t, seen[c.Path], "no duplicate entries: %s", c.Path)
		seen[c.Path] = true
	}
}

func TestMeasureDiskConsumers_BudgetIsPartial(t *testing.T) {
	ws := t.TempDir()
	for i := 0; i < 50; i++ {
		writeFileOfSize(t, filepath.Join(ws, "many", fmt.Sprintf("f%02d", i)), 1024)
	}
	writeFileOfSize(t, filepath.Join(ws, "zz-other", "f"), 1024)
	top, partial := measureDiskConsumers(ws, []string{ws}, 5, 10, time.Now().Add(time.Minute))
	assert.True(t, partial, "the entry budget truncates the walk — reported, never silent")
	assert.LessOrEqual(t, len(top), 5)

	// A missing volume is no measurement at all.
	top, partial = measureDiskConsumers(filepath.Join(ws, "absent"), []string{ws}, 5, 10, time.Now().Add(time.Minute))
	assert.Empty(t, top)
	assert.False(t, partial)
}

func TestDiskConsumersCache_OnlyInTheBandAndOncePerTTL(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	c := &diskConsumersCache{roots: []string{"/r"}, volume: "/v",
		measure: func(string, []string, int, int, time.Time) ([]diskConsumer, bool) {
			mu.Lock()
			calls++
			mu.Unlock()
			return []diskConsumer{{Path: "/workspace/wt-a", Bytes: 21 << 30}}, false
		}}
	now := time.Now()
	c.refreshIfDue(0.60, 0.85, now)
	assert.Empty(t, c.snapshot(now).top, "below the disk exit mark: no walk")
	c.refreshIfDue(0.96, 0.85, now)
	require.Eventually(t, func() bool { return len(c.snapshot(time.Now()).top) == 1 }, 2*time.Second, 5*time.Millisecond)
	c.refreshIfDue(0.96, 0.85, time.Now())
	time.Sleep(20 * time.Millisecond)
	mu.Lock()
	assert.Equal(t, 1, calls, "cached for the TTL — one walk, not one per push")
	mu.Unlock()
	c.refreshIfDue(0.96, 0.85, time.Now().Add(diskConsumersTTL+time.Second))
	require.Eventually(t, func() bool { mu.Lock(); defer mu.Unlock(); return calls == 2 }, 2*time.Second, 5*time.Millisecond)
	assert.Empty(t, c.snapshot(time.Now().Add(4*diskConsumersTTL)).top, "a stale measurement is not reported")
}

func TestSampleBoardPressure_CarriesReopenMarks(t *testing.T) {
	sample := sampleBoardPressure(&boardPressureState{}, boardPressureDefault, spawnFloorDefaultBytes)
	assert.Equal(t, boardPressureDefault.diskExit, sample["disk_reopen_below"])
	assert.Equal(t, boardPressureDefault.cpuExit, sample["cpu_reopen_below"])
	assert.Equal(t, boardPressureDefault.memExit, sample["mem_reopen_below"])
}
