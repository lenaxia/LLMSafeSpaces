// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// memory_source.go — the WORKSPACE memory source, per topology
// (2026-12-28, the 0.44.80 sidecar re-flip canary finding).
//
// ROOT CAUSE (sidecar mode was blind to the workspace's memory):
//
//  1. main.go's #1747 resource-pressure reporter (boardPressureLoop) is
//     started only on the single-container path: runSidecarCommand
//     (sidecar_mode.go) is dispatched by main.go's `--sidecar` branch
//     and returns BEFORE the reporter's goroutine is started, and the
//     sidecar never started one of its own. The board therefore received
//     NO samples from a sidecar-mode workspace — and the engine reads an
//     absent sample as OPEN ("silence heals"): no mem_avail/mem_floor,
//     no spawn_defer, no memory backpressure at all.
//  2. Even started, the reporter's memory seams read the CALLER's own
//     cgroup namespace: board_pressure.go boardMemorySource =
//     getMemoryUsage (sysmetrics.go: /sys/fs/cgroup/memory.current +
//     memory.max) and cgroupReclaimableFileBytes (/sys/fs/cgroup/
//     memory.stat). In the sidecar container (uid 2000, its own cgroupns)
//     that is the SIDECAR's cgroup — no resources are set on it
//     (controller/internal/workspace/agentd_sidecar.go: the agentd
//     container), so memory.max reads "max" and getMemoryUsage falls back
//     to the NODE's /proc/meminfo: a limit of the whole node and an
//     "available" of the node's MemAvailable — the guard never defers.
//  3. The US-44.5 pressure monitor already crosses the control socket in
//     sidecar mode (sidecar_mode.go socketOps.pressureMonitor), but its
//     immediate boot check runs before the supervisor in the workspace
//     container listens (the native sidecar starts first), and its
//     warnOnce then logged the misleading "cgroup v2 memory.current
//     unreadable" — exactly once, consuming the only warning: a later
//     PERSISTENT socket failure was silent.
//
// WHAT THE SIDECAR CAN SEE, and the choice (no extra privilege, no
// weakened isolation — uid 2000, drop ALL caps, read-only rootfs):
//
//   - The pod-level cgroup (parent of both containers): NOT visible. The
//     sidecar's cgroup namespace is rooted at its own container cgroup;
//     /sys/fs/cgroup has no `..`. Reaching it needs a host cgroupfs
//     mount (hostPath /sys/fs/cgroup — a node-wide read surface and a
//     privilege the sidecar must not hold). Also wrong on the numbers:
//     the sidecar carries no limits, so the pod cgroup's memory.max is
//     "max" (kubelet sets a pod limit only when every container has one).
//   - The workspace container's cgroup via the pod hierarchy: the same
//     wall — a sibling cgroup is outside the namespace.
//   - shareProcessNamespace + /proc/<pid>/cgroup of the main container:
//     the path it yields is relative to a cgroupns the sidecar cannot
//     open without the host mount, AND it widens the pod's isolation
//     (every process of each container visible to the other).
//   - Downward API limits.memory of the main container: the LIMIT only,
//     never usage.
//   - CHOSEN: the design-0051 control socket's `metrics` method. The
//     supervisor runs IN the workspace container (uid 1000), so its own
//     /sys/fs/cgroup IS the workspace container's cgroup — where the
//     shell, the harness and the builds run. Read-only, already in place
//     (the pressure monitor and statusz already consume it), no new
//     privilege, and A.4-clean (uid-1000 code reads its own cgroup
//     natively). It now also carries the reclaim credit
//     (memory_reclaimable_file_bytes, additive under A.5) so available
//     has the SAME semantics as single-container mode. The figure is the
//     workspace container's, not the pod's: the sidecar's own footprint
//     is unlimited and outside the workspace limit anyway, and it is the
//     workspace container that OOM-kills.
//
// FAIL LOUD, NOT BLIND: a reading with no usable source (socket down, a
// supervisor reporting no cgroup memory, no cgroup and no meminfo) is an
// explicit unavailable reading. The reporter turns it into
// mem_source_unavailable=true + spawn_defer=true (the engine defers, it
// never reads "no pressure"), the agentd_memory_source_available gauge
// drops to 0, and statusz carries memory_source_unavailable.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// Memory source labels (the sample's mem_source and the gauge's source
// label).
const (
	memorySourceLocal         = "local_cgroup"   // single-container: own cgroup (meminfo fallback when unlimited)
	memorySourceControlSocket = "control_socket" // sidecar: the workspace container's cgroup via the supervisor
)

// errMemorySourceUnavailable is the explicit "blind" verdict.
var errMemorySourceUnavailable = errors.New("memory source unavailable")

// memoryReading is ONE consistent memory observation: usage and limit
// (Usage nil = no usable source — Err says why), the reclaimable page
// cache credit (0 unless Usage came from a numeric cgroup limit), and
// the source label.
type memoryReading struct {
	Usage       *agentd.MemoryUsage
	Reclaimable int64
	Source      string
	Err         error
}

// available reports whether the reading has a usable limit.
func (r memoryReading) available() bool { return r.Usage != nil && r.Usage.TotalBytes > 0 }

// memorySourceAvailableGauge is the fail-loud metric: 1 while the
// source yields a usable reading, 0 while blind.
var memorySourceAvailableGauge = promauto.NewGaugeVec(prometheus.GaugeOpts{
	Name: "agentd_memory_source_available",
	Help: "1 when agentd can read the workspace's memory usage/limit from its memory source (single-container: own cgroup v2; sidecar: the workspace container's cgroup via the control socket), 0 when blind. While 0 the board pressure reporter sends mem_source_unavailable+spawn_defer (the engine defers claims, never reads 'no pressure').",
}, []string{"workspace_id", "source"})

func recordMemorySourceAvailable(source string, ok bool) {
	ws := workspaceIDFromEnv()
	if ws == "" {
		ws = "unknown"
	}
	v := 0.0
	if ok {
		v = 1
	}
	memorySourceAvailableGauge.WithLabelValues(ws, source).Set(v)
}

// localMemoryReading is the single-container source: the board
// reporter's package seams (getMemoryUsage + the memory.stat credit).
func localMemoryReading() memoryReading {
	u := boardMemorySource()
	if u == nil || u.TotalBytes <= 0 {
		return memoryReading{Source: memorySourceLocal,
			Err: fmt.Errorf("%w: no cgroup v2 memory.max and /proc/meminfo unreadable", errMemorySourceUnavailable)}
	}
	return memoryReading{Usage: u, Reclaimable: boardReclaimableSource(), Source: memorySourceLocal}
}

// metricsFetcher is the control-socket seam (controlClient.Metrics).
type metricsFetcher func(ctx context.Context) (*cgroupMetrics, error)

// controlSocketMemoryReading builds the sidecar source: one `metrics`
// round trip per reading (usage, limit and credit from the SAME
// supervisor read). meminfo is the unlimited-workspace fallback — the
// single-container semantics (memory.max "max" → /proc/meminfo, no
// reclaim credit: MemAvailable already nets page cache out).
func controlSocketMemoryReading(parent context.Context, fetch metricsFetcher, meminfo func() *agentd.MemoryUsage) func() memoryReading {
	return func() memoryReading {
		r := memoryReading{Source: memorySourceControlSocket}
		ctx, cancel := context.WithTimeout(parent, 3*time.Second)
		defer cancel()
		m, err := fetch(ctx)
		if err != nil {
			r.Err = fmt.Errorf("%w: control socket metrics: %v", errMemorySourceUnavailable, err)
			return r
		}
		if m == nil || m.MemoryCurrentBytes <= 0 {
			// A live container's memory.current is never 0: the
			// supervisor could not read its cgroup (or is a build with
			// no metrics source — the reserved {} envelope).
			r.Err = fmt.Errorf("%w: supervisor reported no workspace cgroup memory (memory.current unreadable in the workspace container)", errMemorySourceUnavailable)
			return r
		}
		if m.MemoryMaxBytes <= 0 {
			if mi := meminfo(); mi != nil && mi.TotalBytes > 0 {
				r.Usage = mi
				return r
			}
			r.Err = fmt.Errorf("%w: workspace cgroup memory.max unlimited and /proc/meminfo unreadable", errMemorySourceUnavailable)
			return r
		}
		r.Usage = &agentd.MemoryUsage{UsedBytes: m.MemoryCurrentBytes, TotalBytes: m.MemoryMaxBytes}
		r.Reclaimable = m.MemoryReclaimableFileBytes
		return r
	}
}

// meminfoPath is the /proc/meminfo seam (fixture tests).
var meminfoPath = "/proc/meminfo"

// meminfoUsage is the /proc/meminfo leg of getMemoryUsage: used =
// MemTotal − MemAvailable, total = MemTotal. Nil when unreadable.
func meminfoUsage() *agentd.MemoryUsage {
	data, err := os.ReadFile(meminfoPath)
	if err != nil {
		return nil
	}
	var totalKB, availKB int64
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "MemTotal:") {
			_, _ = fmt.Sscanf(line, "MemTotal: %d kB", &totalKB)
		} else if strings.HasPrefix(line, "MemAvailable:") {
			_, _ = fmt.Sscanf(line, "MemAvailable: %d kB", &availKB)
		}
	}
	if totalKB <= 0 {
		return nil
	}
	u := &agentd.MemoryUsage{TotalBytes: totalKB * 1024}
	if availKB > 0 {
		u.UsedBytes = (totalKB - availKB) * 1024
	}
	return u
}
