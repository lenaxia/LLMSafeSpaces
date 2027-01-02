// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// presence_generation.go — the harness generation the presence
// publisher stamps on every publication (migration 000074,
// tsk-olive-drifter-verifies). The board's chain reconcile treats a
// session's presence row as liveness evidence only while the generation
// that published it is still the live one and started before the claim
// was minted (pkg/board/resume_reconcile.go, the same-generation leg).
//
// The generation is one run of the supervised harness child, not the
// agentd process (review r1): a child respawn inside one agentd process
// kills the workers and reseeds every historical session's row, so it
// must be a new generation; a sidecar-only restart leaves the child and
// its workers running, so it must be the SAME generation with the same
// start instant. Two producers:
//
//   - single-container mode: managedProcess.onChildStarted mints a fresh
//     id at every child start (startManagedProcess, main.go).
//   - sidecar mode: the supervisor status poller derives the id from the
//     supervisor's own facts (boot id, child PID, restart epoch, child
//     start time) and the start instant from last_restart_at, so a
//     restarted sidecar re-derives both for the same child. A stopped
//     child, or a supervisor that reports no start time, clears it.
//
// Unset (no generation observed yet) publishes no generation: the board
// reads NULL as no evidence, never as life.

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strconv"
	"sync"
	"time"
)

type harnessGenerationEpoch struct {
	mu        sync.Mutex
	id        string
	startedAt time.Time
}

// presenceGeneration is the process-wide generation the publisher reads.
var presenceGeneration = &harnessGenerationEpoch{}

func (g *harnessGenerationEpoch) set(id string, startedAt time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.id, g.startedAt = id, startedAt
}

func (g *harnessGenerationEpoch) clear() { g.set("", time.Time{}) }

func (g *harnessGenerationEpoch) snapshot() (string, time.Time, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.id == "" || g.startedAt.IsZero() {
		return "", time.Time{}, false
	}
	return g.id, g.startedAt, true
}

// childStarted is the single-container producer: a fresh id per child
// start.
func (g *harnessGenerationEpoch) childStarted(at time.Time) {
	g.set(newHarnessGenerationID(), at)
}

// observeSupervisor is the sidecar producer: every status poll
// re-derives the generation from the supervisor's own facts.
func (g *harnessGenerationEpoch) observeSupervisor(st *controlStatus) {
	if st == nil || st.ChildPID <= 0 || st.ChildState == "stopped" || st.LastRestartAt.IsZero() {
		g.clear()
		return
	}
	g.set(fmt.Sprintf("sup:%s/%d/%d/%d", st.SupervisorBootID, st.ChildPID, st.Restarts, st.LastRestartAt.Unix()),
		st.LastRestartAt)
}

func newHarnessGenerationID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "gen:" + strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return "gen:" + hex.EncodeToString(b[:])
}
