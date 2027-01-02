// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// board_pressure_reclaim_test.go — the 2026-12-27 'available' fix: the
// spawn guard's headroom counts reclaimable page cache (the two file
// LRUs) as available and keeps shmem/tmpfs counted as used. The fixture
// is the incident pod's own cgroup read at 07:45 (memory.current
// 11.8 GiB of 16 GiB; anon 0.67 GiB; file 10.2 GiB = inactive_file
// 3.7 GiB + active_file 4.2 GiB + shmem 2.3 GiB).

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

const gib = int64(1) << 30

// gibf renders fractional GiB as bytes (the fixture's one-decimal reads).
func gibf(v float64) int64 { return int64(v * float64(gib)) }

// incidentMemoryStat is the 2026-12-27 07:45 memory.stat body (the
// keys the guard reads plus the ones it must NOT credit — shmem, the
// slab and kernel counters — at the incident's magnitudes).
func incidentMemoryStat() string {
	return fmt.Sprintf(`anon %d
file %d
kernel %d
shmem %d
file_mapped %d
inactive_anon %d
active_anon %d
inactive_file %d
active_file %d
slab_reclaimable %d
slab_unreclaimable %d
`, gibf(0.67), gibf(10.2), gibf(0.93), gibf(2.3), gibf(0.07),
		gibf(2.3), gibf(0.67), gibf(3.7), gibf(4.2), gibf(0.9), gibf(0.03))
}

// withIncidentCgroup installs the incident's cgroup read on both seams.
func withIncidentCgroup(t *testing.T, stat string) {
	t.Helper()
	origMem, origRecl := boardMemorySource, boardReclaimableSource
	t.Cleanup(func() { boardMemorySource, boardReclaimableSource = origMem, origRecl })
	boardMemorySource = func() *agentd.MemoryUsage {
		return &agentd.MemoryUsage{TotalBytes: 16 * gib, UsedBytes: gibf(11.8)}
	}
	boardReclaimableSource = func() int64 { return reclaimableFromMemoryStat(stat) }
}

func TestReclaimableFromMemoryStat_FileLRUsOnly(t *testing.T) {
	got := reclaimableFromMemoryStat(incidentMemoryStat())
	assert.Equal(t, gibf(3.7)+gibf(4.2), got,
		"reclaimable = inactive_file + active_file; shmem (inside `file`) and slab are NOT credited")
	assert.Zero(t, reclaimableFromMemoryStat(""), "no stat body credits nothing")
	assert.Zero(t, reclaimableFromMemoryStat("anon 5\nshmem 9\nfile 9\n"), "shmem-only page cache credits nothing")
	assert.Equal(t, int64(10), reclaimableFromMemoryStat("inactive_file 4\nactive_file 6\ngarbage\nactive_file_x 99\n"))
}

// The incident: pre-fix the guard read available = 16 − 11.8 = 4.2 GiB
// and held admission in the hysteresis band (release at 6.4 GiB). With
// the page cache credited the pod has 12.1 GiB of real headroom.
func TestBoardMemoryAvailable_IncidentFixture(t *testing.T) {
	withIncidentCgroup(t, incidentMemoryStat())

	avail := boardMemoryAvailable()
	// 16 − (11.8 − 7.9) = 12.1 GiB = limit − (anon 0.67 + shmem 2.3 + kernel/other 0.93).
	assert.InDelta(t, float64(gibf(12.1)), float64(avail), float64(gib)/100,
		"available counts the 7.9 GiB of file-LRU page cache as reclaimable")
	assert.InDelta(t, float64(16*gib-(gibf(0.67)+gibf(2.3)+gibf(0.93))), float64(avail), float64(gib)/100,
		"== limit − (anon + shmem + kernel/unreclaimable)")

	// The floor is UNCHANGED (min(15% × 16 GiB, 8 GiB) = 2.4 GiB) and so
	// is the release mark (floor + 25% × limit = 6.4 GiB).
	floor := spawnAdmissionFloor(16*gib, spawnFloorDefaultBytes)
	assert.InDelta(t, 2.4, float64(floor)/float64(gib), 0.001)
	assert.InDelta(t, 6.4, float64(spawnAdmissionReopen(16*gib, spawnFloorDefaultBytes))/float64(gib), 0.001)

	// A latched guard (the incident's band) RELEASES on the true figure.
	assert.False(t, spawnAdmission(true, avail, 16*gib, spawnFloorDefaultBytes),
		"12.1 GiB is past the 6.4 GiB release mark — the six deferred stories admit")

	// The sample carries the numbers and the release mark; the memory
	// latch reads the working set (24%), not the page-cache-inflated 74%.
	st := &boardPressureState{spawnDefer: true}
	sample := sampleBoardPressure(st, boardPressureDefault, spawnFloorDefaultBytes)
	assert.False(t, sample["spawn_defer"].(bool))
	assert.Equal(t, gibf(3.7)+gibf(4.2), sample["mem_reclaimable_bytes"].(int64))
	assert.Equal(t, spawnAdmissionReopen(16*gib, spawnFloorDefaultBytes), sample["mem_reopen_bytes"].(int64))
	assert.InDelta(t, 0.244, sample["mem_rate"].(float64), 0.002)
	assert.False(t, sample["memory"].(bool))
}

// shmem/tmpfs stays USED: the same charge with the page cache all
// shmem (file == shmem, empty file LRUs) has only limit − current.
func TestBoardMemoryAvailable_ShmemCountsAsUsed(t *testing.T) {
	stat := fmt.Sprintf("anon %d\nfile %d\nshmem %d\ninactive_file 0\nactive_file 0\n",
		gibf(0.67), gibf(10.2), gibf(10.2))
	withIncidentCgroup(t, stat)
	avail := boardMemoryAvailable()
	assert.InDelta(t, float64(gibf(4.2)), float64(avail), float64(gib)/100,
		"tmpfs pages cannot be reclaimed without swap — no credit")
	assert.True(t, spawnAdmission(true, avail, 16*gib, spawnFloorDefaultBytes),
		"a latched guard stays latched: 4.2 GiB is inside the band")
}

// The stat read itself: credit only when memory.max is a number (the
// cgroup leg of getMemoryUsage is in force); "max" means the meminfo
// fallback answered, whose used figure already nets cache out.
func TestCgroupReclaimableFileBytes_RequiresNumericLimit(t *testing.T) {
	dir := t.TempDir()
	origStat, origMax := cgroupMemoryStatPath, cgroupMemoryMaxPath
	t.Cleanup(func() { cgroupMemoryStatPath, cgroupMemoryMaxPath = origStat, origMax })
	cgroupMemoryStatPath = filepath.Join(dir, "memory.stat")
	cgroupMemoryMaxPath = filepath.Join(dir, "memory.max")
	require.NoError(t, os.WriteFile(cgroupMemoryStatPath, []byte(incidentMemoryStat()), 0o600))

	require.NoError(t, os.WriteFile(cgroupMemoryMaxPath, []byte(fmt.Sprintf("%d\n", 16*gib)), 0o600))
	assert.Equal(t, gibf(3.7)+gibf(4.2), cgroupReclaimableFileBytes())

	require.NoError(t, os.WriteFile(cgroupMemoryMaxPath, []byte("max\n"), 0o600))
	assert.Zero(t, cgroupReclaimableFileBytes(), "unlimited cgroup: the meminfo fallback is in force — no double credit")

	require.NoError(t, os.Remove(cgroupMemoryMaxPath))
	assert.Zero(t, cgroupReclaimableFileBytes(), "no cgroup v2: no credit")
}
