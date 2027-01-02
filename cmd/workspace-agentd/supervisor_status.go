// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// supervisor_status.go — US-70.1 (design 0057 I10/I13): the sidecar's
// periodic mirror of the supervisor's terminal-verified spawn-env state
// into healthz. The supervisor owns the fact (it measured the env the
// child actually spawned with); the sidecar owns the scrape surface
// (kubelet + controller hit its admin mux). Pull-only and cached — the
// healthz handler never touches the socket, preserving the US-22.1
// process-only liveness contract.

import (
	"context"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// supervisorStatusPollInterval matches the controller's healthz poll
// cadence: a degrade observed at spawn surfaces in healthz within one
// controller cycle.
const supervisorStatusPollInterval = 15 * time.Second

// supervisorStatusStore caches the last successfully-read supervisor
// status. A failed poll keeps the previous snapshot — the supervisor
// restarting (socket briefly down) must not flap healthz; the NEXT
// successful poll restores freshness. Nil until the first successful
// poll: healthz then omits the spawnEnv field entirely (no evidence is
// not a degrade).
type supervisorStatusStore struct {
	mu   sync.Mutex
	last *controlStatus
}

func (s *supervisorStatusStore) set(st *controlStatus) {
	s.mu.Lock()
	s.last = st
	s.mu.Unlock()
}

func (s *supervisorStatusStore) snapshot() *controlStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last
}

// legacyScrubHealth mirrors the supervisor's boot-scrub report (US-72.6,
// run 36135708380): the scrub runs in the uid-1000 supervisor (the sole
// /workspace-visible process in sidecar mode); the sidecar's healthz
// serves this snapshot so the controller's LegacyKeysScrubbed mirror
// works in BOTH container topologies.
func (s *supervisorStatusStore) legacyScrubHealth() *agentd.LegacyScrubHealth {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last == nil {
		return nil
	}
	return s.last.LegacyScrub
}

// linkConflicts mirrors the supervisor's boot config-link pass's typed
// conflicts (#2348 — the foreign_link_unfollowable class): the store
// caches the control-socket status poll, so the sidecar's healthz can
// merge the set into HealthzResponse.configConflicts exactly as it
// mirrors the scrub report. Nil until the first successful poll or
// when the supervisor recorded none — no evidence is not a conflict.
func (s *supervisorStatusStore) linkConflicts() []agentd.AgentConfigConflict {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last == nil {
		return nil
	}
	return s.last.ConfigLinkConflicts
}

// spawnEnvHealth projects the cached supervisor status into the healthz
// spawn-env field.
func (s *supervisorStatusStore) spawnEnvHealth() *agentd.SpawnEnvHealth {
	st := s.snapshot()
	if st == nil {
		return nil
	}
	return &agentd.SpawnEnvHealth{
		SpawnedRev:    st.SpawnedRev,
		Degraded:      st.SpawnEnvDegraded,
		Reason:        st.SpawnEnvReason,
		FilesRev:      st.FilesRev,
		FilesDegraded: st.SpawnFilesReason != "",
		FilesReason:   st.SpawnFilesReason,
	}
}

// crashRestartTracker derives NEW supervisor-side crash restarts from
// successive status observations (#1776). The supervisor's counter is a
// lifetime-since-supervisor-boot count, so the FIRST observation
// reports it in full — a sidecar that booted (or re-booted) after early
// crashes must re-derive the truthful count, not read 0 (the exact
// asymmetry #1776 closes). A monotonic increase reports the delta; a
// DECREASE (the workspace container restarted, taking the in-process
// counter with it) rebases silently — a container restart is
// kubelet-visible, not supervisor crash-respawn attribution.
type crashRestartTracker struct {
	mu       sync.Mutex
	seen     bool
	baseline int
}

// rebase resets the baseline to zero after a container restart
// (#2596): the next observation's count is the new supervisor's
// lifetime count, all of it new.
func (t *crashRestartTracker) rebase() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.seen = true
	t.baseline = 0
}

// observe records one observation and returns how many crash restarts
// it newly carries (0 = none).
func (t *crashRestartTracker) observe(crashes int) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.seen {
		t.seen = true
		t.baseline = crashes
		return crashes
	}
	if crashes <= t.baseline {
		t.baseline = crashes
		return 0
	}
	delta := crashes - t.baseline
	t.baseline = crashes
	return delta
}

// supervisorBootTracker detects workspace-container restarts (#2596)
// from the supervisor's per-boot id. The supervisor dies with the
// container, so a CHANGED boot id after a first sighting is one
// container restart the sidecar outlived: kubelet restarted the
// workspace container (an OOM kill, a crash of the supervisor itself).
// The first sighting is the sidecar's own boot and records nothing (no
// evidence the container restarted). An empty id (a supervisor that
// predates the field) is no evidence either way.
type supervisorBootTracker struct {
	mu   sync.Mutex
	last string
}

// observe returns true when bootID shows the container restarted since
// the previous non-empty sighting.
func (t *supervisorBootTracker) observe(bootID string) bool {
	if bootID == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	prev := t.last
	t.last = bootID
	return prev != "" && prev != bootID
}

// startSupervisorStatusPoller polls the supervisor's control-socket
// status until ctx is done. First poll fires immediately so a boot-time
// degrade (e.g. first spawn with a dead sidecar) surfaces without
// waiting a full interval.
func startSupervisorStatusPoller(ctx context.Context, wg *sync.WaitGroup, cc *controlClient, store *supervisorStatusStore) {
	startSupervisorStatusPollerWithInterval(ctx, wg, cc, store, nil, nil, supervisorStatusPollInterval)
}

// startSupervisorStatusPollerWithInterval is the injectable form:
// onGeneration, when non-nil, fires with the new child PID at every
// generation boundary the poll observes (#1576 layer 1's signal — the
// boot observation and every respawn; a nil callback is the
// pre-#1576 no-op, kept for constructions without a tracker).
// restarts, when non-nil, receives crash-respawn attribution derived
// from the supervisor's status (#1776): each new crash records into
// the agent-restart log with the supervisor's classification (reason
// crash/oom, EMPTY verdict) and crash clock. Recording lives HERE, in
// the poller goroutine — the healthz handler keeps reading the log's
// cached snapshot only (US-22.1 no-I/O contract).
func startSupervisorStatusPollerWithInterval(ctx context.Context, wg *sync.WaitGroup, cc *controlClient, store *supervisorStatusStore, onGeneration func(genPID int), restarts *agentRestartLog, interval time.Duration) {
	wg.Add(1)
	go func() {
		defer wg.Done()
		gen := newGenerationSignal()
		crashes := &crashRestartTracker{}
		boots := &supervisorBootTracker{}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		poll := func() {
			st, err := cc.Status(ctx)
			if err != nil {
				// Keep the last snapshot — see supervisorStatusStore.
				return
			}
			store.set(st)
			if onGeneration != nil {
				// The presence generation (presence_generation.go): the
				// production poller (the one wired with a generation
				// consumer) is the sidecar's only view of the child.
				presenceGeneration.observeSupervisor(st)
			}
			containerRestarted := boots.observe(st.SupervisorBootID)
			if onGeneration != nil && st.ChildPID != 0 && gen.observeBoot(st.SupervisorBootID, st.ChildPID, st.Restarts) {
				onGeneration(st.ChildPID)
			}
			if containerRestarted {
				// #2596: the new supervisor's crash counter starts from
				// zero; every crash it reports is new.
				crashes.rebase()
				if restarts != nil {
					// The death is kubelet's to classify (the controller
					// refines this reason to "oom" from the container's
					// lastState.terminated.reason); the sidecar knows only
					// that the container it shares a pod with restarted.
					restarts.record(RestartReasonContainerRestart, "", "", time.Now())
				}
			}
			if restarts != nil {
				// The count is exact across a window collision (two
				// crashes between polls record twice); "last" carries
				// the latest crash's attribution — the surfaced shape
				// stays truthful either way.
				if n := crashes.observe(st.CrashRestarts); n > 0 {
					at := st.LastCrashAt
					if at.IsZero() {
						at = time.Now()
					}
					for i := 0; i < n; i++ {
						restarts.record(st.LastCrashReason, "", "", at)
					}
				}
			}
		}
		poll()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				poll()
			}
		}
	}()
}

// spawnEnvWarning renders the machine-readable degrade line for the
// healthz warnings array (relayed by the controller into the
// AgentHealthy condition message; the copy must not contain semicolons).
// Empty string when there is no degrade to report.
func spawnEnvWarning(h *agentd.SpawnEnvHealth) string {
	if h == nil {
		return ""
	}
	switch {
	case h.Degraded && h.Reason != "":
		return "degraded:" + h.Reason
	case h.FilesDegraded && h.FilesReason != "":
		return "degraded:" + h.FilesReason
	default:
		return ""
	}
}
