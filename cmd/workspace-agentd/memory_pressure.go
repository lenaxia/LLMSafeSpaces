// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
)

// memoryWarningThreshold is the fraction of the cgroup memory limit at
// which agentd emits a pressure warning. 85% per user requirement
// (US-44.5). Overridable via MEMORY_WARNING_THRESHOLD env var.
var memoryWarningThreshold = 0.85

// memoryCheckInterval is how often agentd polls cgroup memory.
// 60s per US-44.5. Overridable via MEMORY_CHECK_INTERVAL_MS env var.
var memoryCheckInterval = 60 * time.Second

// memoryPressureMonitor periodically reads cgroup v2 memory usage and
// tracks whether the workspace is in a memory-pressure state (>85% of
// limit). The statusz endpoint reads the current state to surface it
// to the controller, which sets the WorkspaceConditionMemoryPressure
// condition.
//
// Worklog 371 H4: cgroup v2 is a documented hard requirement (see
// helm/values.yaml workspace.cgroupV2Required). On cgroup v1
// hosts readCurrent/readMax fail and the monitor silently produces no data.
// To avoid the silent-degradation failure mode, the first cgroup read
// failure is logged at Warn so operators can diagnose why
// workspace_memory_bytes / memory_pressure are empty.
type memoryPressureMonitor struct {
	mu        sync.RWMutex
	pressure  bool  // true when usage > threshold
	usedBytes int64 // last sampled usage
	maxBytes  int64 // cgroup limit (0 if unlimited/unreadable)
	// readCurrent and readMax are injectable for testing. Production
	// uses the package-level readCgroupMemoryCurrent/readCgroupMemoryMax.
	readCurrent func() (int64, error)
	readMax     func() (int64, error)
	// warnOnce ensures the cgroup-v2-unavailable warning is logged exactly
	// once per monitor lifetime rather than on every 60s poll tick.
	// (Local source only — see sourceLabel.)
	warnOnce sync.Once
	// sourceLabel names the memory source (memory_source.go labels).
	// Empty = the local cgroup (single-container: the pre-existing
	// warnOnce discipline — a cgroup v1 host never heals). The sidecar's
	// control-socket monitor sets it: there a failure is usually
	// TRANSIENT (the boot check runs before the supervisor listens) and
	// a persistent one must not stay silent, so the monitor logs every
	// TRANSITION (Warn on entry to unavailable, Info on recovery)
	// instead of consuming one warning forever, and the warning names
	// the socket — never the misleading "memory.current unreadable"
	// (2026-12-28 canary finding).
	sourceLabel string
	// unavailable is the last check's blind state (statusz
	// memory_source_unavailable; the transition logger's latch).
	unavailable bool
	// checked is false until the first check completed.
	checked bool
}

// sourceUnavailable reports whether the last check could not read the
// memory source (statusz memory_source_unavailable).
func (m *memoryPressureMonitor) sourceUnavailable() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.checked && m.unavailable
}

// noteSource records the check's source state and logs a socket
// source's transitions (see sourceLabel).
func (m *memoryPressureMonitor) noteSource(ok bool, err error) {
	m.mu.Lock()
	was, first := m.unavailable, !m.checked
	m.unavailable, m.checked = !ok, true
	m.mu.Unlock()
	label := m.sourceLabel
	if label == "" {
		label = memorySourceLocal
	}
	recordMemorySourceAvailable(label, ok)
	if m.sourceLabel == "" {
		return
	}
	switch {
	case !ok && (first || !was):
		log.Warn("memory pressure monitor: memory source unavailable ("+m.sourceLabel+": the workspace container's cgroup via the supervisor's control socket) — pressure warnings and the workspace_memory_bytes gauge are paused until it answers; a boot-time miss before the supervisor listens heals on the next check",
			zap.Error(err))
	case ok && was:
		log.Info("memory pressure monitor: memory source recovered (" + m.sourceLabel + ")")
	}
}

func newMemoryPressureMonitor() *memoryPressureMonitor {
	return &memoryPressureMonitor{
		readCurrent: readCgroupMemoryCurrent,
		readMax:     readCgroupMemoryMax,
	}
}

// isUnderPressure returns the current pressure state.
func (m *memoryPressureMonitor) isUnderPressure() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.pressure
}

// snapshot returns the current memory stats for statusz enrichment.
func (m *memoryPressureMonitor) snapshot() (pressure bool, usedBytes, maxBytes int64) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.pressure, m.usedBytes, m.maxBytes
}

// check reads memory via the injected readers and updates the pressure
// state. Returns true if the state changed (used for logging).
//
// H4: a failed read (typical on cgroup v1 hosts) is logged once at Warn
// so the silent-degradation failure mode (US-44.5 pressure warnings,
// workspace_memory_bytes gauge, US-44.4 OOM limit all silently dead) is
// observable. After the first warning the monitor continues to no-op
// silently — the condition is a deployment misconfiguration that requires
// a pod redeploy on a cgroup v2 host to fix.
func (m *memoryPressureMonitor) check() bool {
	used, err := m.readCurrent()
	if err == nil && used <= 0 && m.sourceLabel != "" {
		err = errMemorySourceUnavailable // the supervisor's {} envelope: no cgroup read
	}
	if err != nil {
		m.noteSource(false, err)
		if m.sourceLabel != "" {
			return false
		}
		m.warnOnce.Do(func() {
			log.Warn("memory pressure monitor: cgroup v2 memory.current unreadable — pressure warnings, workspace_memory_bytes gauge, and OOM-limit detection will be unavailable. cgroup v2 is a documented hard requirement (see helm/values.yaml workspace.cgroupV2Required).",
				zap.Error(err))
		})
		return false
	}
	max, err := m.readMax()
	m.noteSource(err == nil, err)
	if err != nil || max <= 0 {
		if m.sourceLabel != "" {
			// The socket source's max miss is owned by the transition
			// logger above; an unlimited workspace is not a cgroup-v2 fault.
			return false
		}
		m.warnOnce.Do(func() {
			reason := "cgroup v2 memory.max unreadable"
			if err == nil {
				reason = "cgroup v2 memory.max is zero/unlimited"
			}
			log.Warn("memory pressure monitor: "+reason+" — pressure threshold detection unavailable. cgroup v2 is a documented hard requirement.",
				zap.Error(err))
		})
		return false
	}

	ratio := float64(used) / float64(max)
	newPressure := ratio >= memoryWarningThreshold

	m.mu.Lock()
	changed := m.pressure != newPressure
	m.pressure = newPressure
	m.usedBytes = used
	m.maxBytes = max
	m.mu.Unlock()

	return changed
}

// run starts the periodic memory check loop. Blocks until ctx is done.
func (m *memoryPressureMonitor) run(ctx context.Context, logger *zap.Logger) {
	// Load config from env (allows override without rebuild).
	if v := os.Getenv("MEMORY_WARNING_THRESHOLD"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 && f < 1 {
			memoryWarningThreshold = f
		}
	}
	if v := os.Getenv("MEMORY_CHECK_INTERVAL_MS"); v != "" {
		if ms, err := strconv.Atoi(v); err == nil && ms > 1000 {
			memoryCheckInterval = time.Duration(ms) * time.Millisecond
		}
	}

	ticker := time.NewTicker(memoryCheckInterval)
	defer ticker.Stop()

	// Do an immediate check on startup so statusz has data right away.
	m.check()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if m.check() {
				_, used, max := m.snapshot()
				pct := float64(used) / float64(max) * 100
				logger.Warn("Memory pressure state changed",
					zap.Bool("pressure", m.isUnderPressure()),
					zap.Int64("used_bytes", used),
					zap.Int64("max_bytes", max),
					zap.Float64("percent", pct),
					zap.Float64("threshold", memoryWarningThreshold))
			}
		}
	}
}

// readCgroupMemoryMax reads the memory limit from cgroup v2.
func readCgroupMemoryMax() (int64, error) {
	data, err := os.ReadFile("/sys/fs/cgroup/memory.max")
	if err != nil {
		return 0, err
	}
	s := strings.TrimSpace(string(data))
	if s == "max" {
		return 0, nil // unlimited
	}
	return strconv.ParseInt(s, 10, 64)
}
