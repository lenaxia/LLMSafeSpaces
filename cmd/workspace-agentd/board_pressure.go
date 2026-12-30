// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// board_pressure.go — the #1747 round-3 resource-pressure reporter
// (r1 SHOULD, landed minimal): agentd samples its own pod's CPU /
// memory / disk state from the cgroup + filesystem primitives
// (sysmetrics.go), applies STATIC thresholds with HYSTERESIS (r1
// posture — adaptive later), and pushes the sample over the seam to
// the engine, which stops claiming into a pressured workspace and
// surfaces the informational note on reads.

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// boardPressureThresholds: enter/exit pairs (hysteresis — a dimension
// pressures at the high mark and clears only below the low mark; a
// sticky signal, never a flapping one).
type boardPressureThresholds struct {
	cpuEnter, cpuExit   float64 // fractions of the cgroup CPU quota rate
	memEnter, memExit   float64 // fractions of the memory limit
	diskEnter, diskExit float64 // fractions of the filesystem capacity
}

var boardPressureDefault = boardPressureThresholds{
	cpuEnter: 0.90, cpuExit: 0.75,
	memEnter: 0.90, memExit: 0.80,
	diskEnter: 0.90, diskExit: 0.85,
}

// boardPressureState carries the hysteresis latches (process-lifetime):
// the three #1747 pod-health dimensions plus the #2265 spawn-admission
// latch (design 0076 §5.3 — defer below the floor, clear only at
// floor + 25% of the limit: a latched guard does not flap on the
// boundary, a cleared one means real headroom returned).
type boardPressureState struct {
	cpu, mem, disk bool
	spawnDefer     bool
}

// The spawn-admission floor (#2265 M3, design 0076 §5.3): available
// memory below min(15% × limit, absolute) defers every board claim
// mint into the workspace. The absolute default is the issue's own 8 GiB
// (4-20× one worker's measured footprint — a spawn admitted at the
// floor cannot itself push the pod over); the 15% fraction scales the
// floor DOWN for small pods so the guard stays a circuit breaker, never
// a brick (a 2 GiB pod defers below ~307 MiB — honest, not total
// starvation). The clear mark adds 25% of the limit (hysteresis).
const (
	spawnAdmissionFraction = 0.15
	spawnAdmissionClear    = 0.25
	spawnFloorDefaultBytes = 8 << 30
)

// spawnFloorAbsoluteBytes resolves the floor's absolute half from
// LLMSAFESPACES_AGENTD_SPAWN_FLOOR_BYTES (an unparseable value falls
// back to the default with a warn — a misconfigured knob must never
// invert the guard).
func spawnFloorAbsoluteBytes(log *slog.Logger) int64 {
	if v := os.Getenv("LLMSAFESPACES_AGENTD_SPAWN_FLOOR_BYTES"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			return n
		}
		if log != nil {
			log.Warn("board: LLMSAFESPACES_AGENTD_SPAWN_FLOOR_BYTES unparseable — using the 8 GiB default",
				"value", v)
		}
	}
	return spawnFloorDefaultBytes
}

// spawnAdmissionFloor computes the floor for one sample's limit.
func spawnAdmissionFloor(limit, absoluteBytes int64) int64 {
	if limit <= 0 {
		return 0
	}
	frac := int64(float64(limit) * spawnAdmissionFraction)
	if frac < absoluteBytes {
		return frac
	}
	return absoluteBytes
}

// spawnAdmissionReopen is the latched guard's release mark: floor +
// 25% × limit (the ONE place the band is computed — spawnAdmission and
// the sample's mem_reopen_bytes both read it).
func spawnAdmissionReopen(limit, absoluteBytes int64) int64 {
	if limit <= 0 {
		return 0
	}
	return spawnAdmissionFloor(limit, absoluteBytes) + int64(float64(limit)*spawnAdmissionClear)
}

// spawnAdmission hysteresis: defer latches below the floor; clear only
// at floor + 25% × limit (real headroom returned, not a page-cache
// blip). A zero/unreadable limit reads OPEN (no sample = no guard —
// the honest F5 degradation, silence heals).
func spawnAdmission(latched bool, avail, limit, absoluteBytes int64) bool {
	if limit <= 0 {
		return false
	}
	if latched {
		return avail < spawnAdmissionReopen(limit, absoluteBytes)
	}
	return avail < spawnAdmissionFloor(limit, absoluteBytes)
}

// sampleBoardPressure computes one sample from the sysmetrics
// primitives with the latched thresholds. #2265 M3: the sample also
// carries the spawn-admission verdict (SpawnDefer + the raw memory
// numbers for the engine's log line and waiting note — the same
// getMemoryUsage cgroup read the #1747 memory rate uses; the pod
// cgroup IS the fleet's footprint). absoluteFloorBytes is the floor's
// absolute half (env-resolved by the caller, one place).
func sampleBoardPressure(st *boardPressureState, th boardPressureThresholds, absoluteFloorBytes int64) map[string]any {
	cpuRate, cpuOK := boardCPUUtilizationRate()
	memRate, memOK := boardMemoryUtilizationRate()
	diskRate, diskOK := boardDiskUtilizationRate()

	if cpuOK {
		st.cpu = hysteresis(st.cpu, cpuRate, th.cpuEnter, th.cpuExit)
	}
	if memOK {
		st.mem = hysteresis(st.mem, memRate, th.memEnter, th.memExit)
	}
	if diskOK {
		st.disk = hysteresis(st.disk, diskRate, th.diskEnter, th.diskExit)
	}

	sample := map[string]any{
		"at":        time.Now().UTC().Format(time.RFC3339Nano),
		"cpu":       st.cpu,
		"memory":    st.mem,
		"disk":      st.disk,
		"cpu_rate":  round3(cpuRate),
		"mem_rate":  round3(memRate),
		"disk_rate": round3(diskRate),
	}
	// #2265 M3: the guard verdict rides the same sample (one push, no
	// new transport). memOK=false (cgroup v2 absent, the F5 host) → no
	// fields, no gate: silence heals engine-side.
	if memOK {
		memAvail := boardMemoryAvailable()
		memLimit := boardMemoryLimit()
		st.spawnDefer = spawnAdmission(st.spawnDefer, memAvail, memLimit, absoluteFloorBytes)
		sample["spawn_defer"] = st.spawnDefer
		if memLimit > 0 {
			sample["mem_avail_bytes"] = memAvail
			// The reclaim credit inside memAvail (inactive_file +
			// active_file) — rides the sample so the engine's numbers
			// are auditable ("available 12.1 GiB, 7.9 GiB of it page
			// cache").
			sample["mem_reclaimable_bytes"] = boardReclaimableSource()
			sample["mem_limit_bytes"] = memLimit
			floor := spawnAdmissionFloor(memLimit, absoluteFloorBytes)
			sample["mem_floor_bytes"] = floor
			// The hysteresis release mark (floor + 25% × limit): the
			// engine's reason text names it while the latch is in the
			// recovering band — "admission reopens above Y" — instead
			// of claiming available is below a floor it is above.
			sample["mem_reopen_bytes"] = spawnAdmissionReopen(memLimit, absoluteFloorBytes)
		}
	}
	return sample
}

// boardMemoryAvailable is the pod cgroup's ADMISSION headroom: the
// memory a new worker could actually get before the cgroup OOMs.
//
// How it is computed (2026-12-27, the orchestrator's 07:45 finding):
//
//	available = limit − (memory.current − reclaimable_file)
//	reclaimable_file = memory.stat inactive_file + active_file
//
// i.e. limit − (anon + shmem + kernel + everything else unreclaimable).
// The pre-fix measure was limit − memory.current, and memory.current
// CHARGES PAGE CACHE: the incident pod read memory.current 11.8 GiB of
// 16 GiB while anon was only 0.67 GiB — file was 10.2 GiB of it
// (inactive_file 3.7 GiB + active_file 4.2 GiB + shmem 2.3 GiB). The
// guard reported "available 4.5 GiB" and held six stories in the
// hysteresis band for 17+ minutes on memory the kernel would have
// handed a new worker by dropping clean cache.
//
// Why the two file LRUs and nothing else:
//
//   - inactive_file + active_file are clean-or-writeback page cache the
//     kernel reclaims under memory.max pressure BEFORE it OOM-kills
//     (cgroup v2 reclaim scans both file LRUs; the host's own
//     MemAvailable counts the same page cache as available). Counting
//     only inactive_file (the kubelet's working-set measure) answers a
//     different question — "what is hot" for eviction ranking — and
//     would still have read the incident pod as 3.7 GiB short.
//   - shmem/tmpfs STAYS USED: cgroup v2 reports shmem inside `file`
//     but keeps it on the ANON LRUs (it can only leave via swap, and
//     the workspace pods run swapless). The incident's 2.3 GiB of
//     tmpfs was genuinely unavailable — subtracting `file` wholesale
//     would have over-reported by exactly that much. Using the two
//     file LRUs (which exclude shmem by construction) instead of
//     `file − shmem` keeps the arithmetic on the kernel's own split.
//   - kernel memory (slab, stacks, page tables, sock) stays USED, even
//     slab_reclaimable — the conservative direction: the guard may
//     under-report headroom by a few hundred MiB, never over-report it.
//
// The /proc/meminfo fallback (no cgroup v2 limit) already nets
// MemAvailable out, so no reclaim credit is applied there (the
// reclaimable seam answers 0 when memory.max is not a number).
//
// The difference is CLAMPED at zero (r0 review's finding #2): the
// kernel's charge-then-reclaim window can read memory.current ABOVE
// memory.max (a transient over-commit, or a lowered limit) — a
// negative emit would fail the WHOLE sample push's JSON decode on the
// receiver's uint64 fields (verified: `json: cannot unmarshal number
// -536870912 … of type uint64`), dropping the SpawnDefer verdict AND
// the #1747 pressure latch for up to the sample TTL — the guard
// disarming exactly at the limit, the incident's scenario. Zero is
// the honest reading of that window: no headroom either way.
//
// The 2.4 GiB floor (min(15% × limit, 8 GiB)) itself is UNCHANGED —
// only the measure compared against it became truthful.
func boardMemoryAvailable() int64 {
	m := boardMemorySource()
	if m == nil || m.TotalBytes <= 0 {
		return 0
	}
	if avail := m.TotalBytes - boardMemoryWorkingSet(m); avail > 0 {
		return avail
	}
	return 0
}

// boardMemoryWorkingSet is the unreclaimable charge: memory.current
// minus the reclaimable file LRUs (clamped at zero — a stat read racing
// the current read must never invert the guard).
func boardMemoryWorkingSet(m *agentd.MemoryUsage) int64 {
	used := m.UsedBytes - boardReclaimableSource()
	if used < 0 {
		return 0
	}
	return used
}

// boardReclaimableSource is the reclaimable-page-cache seam (tests
// substitute fixtures; production reads the pod cgroup's memory.stat).
var boardReclaimableSource = cgroupReclaimableFileBytes

// cgroupMemoryStatPath / cgroupMemoryMaxPath are the cgroup v2 files
// the reclaimable seam reads (package vars for the fixture tests).
var (
	cgroupMemoryStatPath = "/sys/fs/cgroup/memory.stat"
	cgroupMemoryMaxPath  = "/sys/fs/cgroup/memory.max"
)

// cgroupReclaimableFileBytes reads the reclaim credit from the pod
// cgroup: 0 unless memory.max is a NUMBER (the cgroup leg of
// getMemoryUsage is the one in force — the meminfo fallback already
// nets page cache out, and double-crediting would inflate headroom).
func cgroupReclaimableFileBytes() int64 {
	maxRaw, err := os.ReadFile(cgroupMemoryMaxPath)
	if err != nil {
		return 0
	}
	if _, err := strconv.ParseInt(strings.TrimSpace(string(maxRaw)), 10, 64); err != nil {
		return 0 // "max" (unlimited) — getMemoryUsage fell back to /proc/meminfo
	}
	stat, err := os.ReadFile(cgroupMemoryStatPath)
	if err != nil {
		return 0
	}
	return reclaimableFromMemoryStat(string(stat))
}

// reclaimableFromMemoryStat is the pure parse: inactive_file +
// active_file from a cgroup v2 memory.stat body (shmem is NOT a file
// LRU member — it stays counted as used). Unparseable lines are
// skipped; a body without either key credits 0 (the conservative
// direction).
func reclaimableFromMemoryStat(stat string) int64 {
	var total int64
	for _, line := range strings.Split(stat, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 || (f[0] != "inactive_file" && f[0] != "active_file") {
			continue
		}
		if n, err := strconv.ParseInt(f[1], 10, 64); err == nil && n > 0 {
			total += n
		}
	}
	return total
}

// boardMemoryLimit is the pod cgroup's memory.max.
func boardMemoryLimit() int64 {
	m := boardMemorySource()
	if m == nil {
		return 0
	}
	return m.TotalBytes
}

// boardCPUUtilizationRate computes the pod's CPU utilization fraction
// over the inter-sample window (cumulative cpu.stat deltas against the
// quota rate). ok=false when the cgroup or quota is unreadable.
func boardCPUUtilizationRate() (float64, bool) {
	cur := getCPUUsage()
	if cur == nil || cur.LimitMicrosPerSec <= 0 {
		return 0, false
	}
	last := boardCPULastSample
	now := time.Now()
	boardCPULastSample = &cpuWindow{usage: cur.UsageMicros, at: now}
	if last == nil || last.usage <= 0 || cur.UsageMicros < last.usage {
		return 0, false // first sample (or counter reset): no window yet
	}
	elapsed := now.Sub(last.at).Seconds()
	if elapsed <= 0 {
		return 0, false
	}
	rate := float64(cur.UsageMicros-last.usage) / 1e6 / elapsed // cores used
	return rate / (float64(cur.LimitMicrosPerSec) / 1e6), true
}

type cpuWindow struct {
	usage int64
	at    time.Time
}

var boardCPULastSample *cpuWindow

// hysteresis latches: pressurize at enter, clear only below exit.
func hysteresis(latched bool, v, enter, exit float64) bool {
	if latched {
		return v >= exit
	}
	return v >= enter
}

// boardMemorySource is the cgroup read seam for the pressure
// reporter's memory legs (sysmetrics.go's package-var pattern): the
// production wiring is getMemoryUsage; tests substitute the kernel's
// charge-then-reclaim window (memory.current transiently above
// memory.max) — the r0 review's negative-avail shape.
var boardMemorySource = getMemoryUsage

// boardMemoryUtilizationRate is the working-set fraction of the limit
// — the SAME measure the spawn guard's available figure uses (charge
// minus the reclaimable file LRUs; shmem counted used), so the #1747
// memory latch and the guard never disagree about what "used" means
// (pre-2026-12-27 the latch read page cache as pressure: "memory 99%"
// on a pod whose anon was 0.67 GiB).
func boardMemoryUtilizationRate() (float64, bool) {
	m := boardMemorySource()
	if m == nil || m.TotalBytes <= 0 {
		return 0, false
	}
	return float64(boardMemoryWorkingSet(m)) / float64(m.TotalBytes), true
}

// boardDiskUtilizationRate is the workspace filesystem's used fraction.
func boardDiskUtilizationRate() (float64, bool) {
	d := getDiskUsage()
	if d == nil || d.TotalBytes <= 0 {
		return 0, false
	}
	return float64(d.UsedBytes) / float64(d.TotalBytes), true
}

func round3(v float64) float64 {
	return float64(int(v*1000+0.5)) / 1000
}

// boardPressureLoop pushes one sample per interval until the context
// ends (the rearm-loop pattern: quiet failure, next tick retries).
func boardPressureLoop(ctx context.Context, log *slog.Logger, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	st := &boardPressureState{}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pushBoardPressure(ctx, log, st)
		}
	}
}

// pushBoardPressure resolves the automation deps and posts one sample.
func pushBoardPressure(ctx context.Context, log *slog.Logger, st *boardPressureState) {
	saToken, apiURL, workspaceID, err := automationDeps()
	if err != nil {
		return // automation not configured on this pod — nothing to do
	}
	sample := sampleBoardPressure(st, boardPressureDefault, spawnFloorAbsoluteBytes(log))
	body, err := json.Marshal(sample)
	if err != nil {
		return
	}
	client := opencode.NewLoopbackClient(apiURL, "")
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := client.BoardResourcePressure(cctx, saToken, workspaceID, body); err != nil && log != nil {
		log.Debug("board: resource-pressure push failed (next tick retries)", "error", err.Error())
	}
}
