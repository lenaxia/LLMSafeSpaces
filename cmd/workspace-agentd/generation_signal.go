// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// generation_signal.go — #1576 layer 1's missing half: the generation
// SIGNAL. The projection's orphan fold (Reseed(GenerationChange) → the
// S12 abort) existed but never fired in split mode: the sidecar never
// learned the supervisor respawned opencode (#1573's live finding —
// the D2 reset fired on NEITHER boot-restore NOR respawn). The signal
// rides observable truth that already flows: the sidecar's status
// poller fetches the supervisor's ChildPID — a PID change IS a
// generation boundary, and the FIRST observation is the boot boundary
// (tracker flags held at boot are unverified SSE cache, orphaned by
// definition). The D2 reset itself (resetBusyFlags — clears, logs, and
// counts into workspace_tracker_busy_resets_total, the orphaned-flag
// datum for the owner's deferral decision) lives on the tracker; the
// authority's generation reseed composes at the wiring sites (they own
// the context). See worklog NNNN_2026-09-26 (sentinel; bot assigns at merge).

import (
	"sync"
)

// generationSignal detects generation boundaries from the supervisor's
// boot id + child PID + restart epoch: the first observation (boot) and
// every change of ANY component. The (PID, epoch) pair covers
// SAME-SUPERVISOR boundaries: PID reuse within one supervisor (the
// epoch is monotone in-process) and respawns that bump the epoch.
//
// The boot id (#2596) covers the boundary the pair cannot see: the
// workspace CONTAINER restarts (an OOM kill under kubelet's
// memory.oom.group takes the supervisor with opencode), the new
// supervisor's epoch starts at 0 again, and its deterministic early
// spawn can reproduce the old child PID. With the pre-restart epoch at
// 0 (the common healthy case) the pair was identical and the boundary
// was silently missed: no reseed, no orphan sweep, no restart record
// (J3 in local/s4-failure-journeys-e2e.sh; TurnLifecycle.tla's
// NEG_RestartUnobserved). An older supervisor serves no boot id; ""
// then compares equal and the pair alone decides, as before.
type generationSignal struct {
	mu       sync.Mutex
	lastBoot string
	lastPID  int
	lastGen  int
}

func newGenerationSignal() *generationSignal { return &generationSignal{} }

// observe records a (ChildPID, Restarts) observation from a supervisor
// with no boot id; true when it opens a new generation (including the
// boot observation).
func (g *generationSignal) observe(pid, restarts int) bool {
	return g.observeBoot("", pid, restarts)
}

// observeBoot records a (boot id, ChildPID, Restarts) observation; true
// when it opens a new generation (including the boot observation).
func (g *generationSignal) observeBoot(bootID string, pid, restarts int) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.lastBoot == bootID && g.lastPID == pid && g.lastGen == restarts {
		return false
	}
	g.lastBoot = bootID
	g.lastPID = pid
	g.lastGen = restarts
	return true
}

// lastKnown returns the last observed generation PID (0 = none yet).
func (g *generationSignal) lastKnown() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.lastPID
}
