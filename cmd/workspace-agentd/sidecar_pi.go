// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// sidecar_pi.go — the pi leg of the sidecar's harness branch (S5,
// pi-scoping §6 item 3). AGENTD_HARNESS=pi (wired by the controller
// only on pi workspaces) swaps THREE opencode-shaped sidecar facts for
// their pi equivalents and leaves everything else — the muxes, the
// bus, the upload staging, the control-socket status mirrors — on the
// shared, harness-neutral path:
//
//  1. CONFIG: the boot stamp + the AgentConfigWriter seam use S3's pi
//     writer over the shared pi-agent-dir volume (the sidecar writes,
//     the supervisor's children read — both RW, both containers; see
//     the controller's volume wiring for the topology ruling).
//  2. STATUS: statusz/readyz/healthz derive from the harness-status
//     poller (the supervise-pi control-socket snapshot) instead of the
//     opencode HTTP client + SSE tracker.
//  3. LOOPS: the opencode SSE subscribe / fillGaps / IsHealthy refresh
//     loops are replaced by the poller loop (which also feeds the
//     readiness cache — readyz's Initialized/Healthy contract holds).
//
// opencode sidecars never enter this file: AGENTD_HARNESS absent =
// opencode = the pre-S5 wiring, byte-identical.

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// piAgentDirEnv is the shared-volume coordinate the controller wires
// on BOTH containers (RW emptyDir, Memory medium — config-sized). The
// supervisor's own LLMSAFESPACES_PI_AGENT_DIR names the same mount.
const piAgentDirEnv = agentd.EnvPiAgentDir

func sidecarPiAgentDir() string {
	if d := os.Getenv(piAgentDirEnv); d != "" {
		return d
	}
	return piAgentDirDefault
}

// piAgentFilePath is the PLATFORM-side coordinate (reads and marker
// writes) of one pi config file (tsk-scenic-factory-loses): the render
// TARGET when the symlink farm is armed, the agent-dir path otherwise
// (flat / single-container). /pi-agent is the world-writable sticky
// emptyDir and its entries are symlinks owned by the uid-1000
// supervisor; fs.protected_symlinks=1 refuses every other uid
// (the uid-2000 sidecar) the follow — EACCES on open, and the sticky
// bit refuses the unlink/rename too. The links serve pi alone;
// agentd addresses the targets directly. No new reach: the target dir
// is the sidecar's own (2770+sticky, gid 1000) — the same files its
// ConfigWriter already renders.
func piAgentFilePath(name string) string {
	if target := agentConfigTargetDirFromEnv(); target != "" {
		return filepath.Join(target, name)
	}
	return filepath.Join(sidecarPiAgentDir(), name)
}

// ensureBootPiConfig is the pi twin of ensureBootAgentConfig: S3's
// writer over the shared agent dir, with the same unconditional empty
// Apply boot stamp (the incident-2026-08-15 lesson carried verbatim:
// every conditional write path can skip, the boot stamp cannot).
//
// The platform's built-in MCP entry (the llmsafespaces loopback this
// process serves, Basic-credentialed with the workspace password)
// rides every mcp.json render via WithPlatformMCPEntry — the pre-
// marshal-hook parity with injectPlatformAgentConfig. A missing
// password stamps NO entry (never an enabled-but-unauthenticated one
// that would 401 every call, #847); #2169 owns the sidecar
// password-read topology that gates it.
func ensureBootPiConfig(agentDir, adminPromptPath, password string) *pi.ConfigWriter {
	var opts []pi.ConfigWriterOption
	if entry, ok := platformAgentMCPServerEntry(password); ok {
		opts = append(opts, pi.WithPlatformMCPEntry(entry))
	}
	opts = append(opts, pi.WithAdminPromptPath(adminPromptPath))
	w := newPiConfigWriter(agentDir, opts...)
	if _, err := w.Apply(agent.AgentConfigInput{}); err != nil {
		if log != nil {
			log.Warn("boot pi-config normalize failed; config may lack platform blocks until the next write",
				zap.String("dir", agentDir),
				zap.Error(err),
			)
		}
	}
	return w
}

// runPiReadinessLoop is the poller loop plus the readiness-cache leg:
// a successful harness_status poll marks the cache healthy with the
// supervisor's reported pi version; a failed poll counts toward the
// same readinessFailureThreshold the opencode path uses. No watchdog
// restarts here — the supervisor owns child lifecycle (S2's wedge
// ladder); the sidecar escalates, never executes (the D6 rule).
func runPiReadinessLoop(ctx context.Context, poller *harnessStatusPoller, cache *healthzCache, logger *zap.Logger) {
	tick := time.NewTicker(poller.every)
	defer tick.Stop()
	piPollOnce(ctx, poller, cache, logger)
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			piPollOnce(ctx, poller, cache, logger)
		}
	}
}

func piPollOnce(ctx context.Context, poller *harnessStatusPoller, cache *healthzCache, logger *zap.Logger) {
	pollCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	snap, err := fetchHarnessStatus(pollCtx, poller.addr)
	prev := cache.Snapshot()
	if err != nil {
		next := healthzCacheSnapshot{
			Initialized:         true,
			LastRefreshedAt:     time.Now(),
			Version:             prev.Version,
			Healthy:             false,
			ConsecutiveFailures: prev.ConsecutiveFailures + 1,
			LastError:           err.Error(),
		}
		if next.ConsecutiveFailures < readinessFailureThreshold {
			next.Healthy = prev.Healthy
		}
		if !next.Healthy && next.UnhealthyEpisodeStartedAt.IsZero() {
			next.UnhealthyEpisodeStartedAt = time.Now()
		}
		cache.storeResolved(&prev, &next)
		return
	}
	poller.store.store(snap)
	cache.storeResolved(&prev, &healthzCacheSnapshot{
		Initialized:         true,
		LastRefreshedAt:     time.Now(),
		Version:             snap.AgentVersion,
		Healthy:             true,
		ConsecutiveHealthy:  prev.ConsecutiveHealthy + 1,
		ConsecutiveFailures: 0,
	})
}

// buildPiStatuszHandler renders statusz from the harness-status store.
// One consistent snapshot per render (the opencode path's ONE-truth
// rule): sessions, busy ages, and progress all come from the same
// poll's result. configLanded (Am. 3b) supplies the
// config:landed-where-read invariant off the runtime pi writer;
// seamRouting (#2192, epic #2164 Am. 10) supplies the seam-routing
// block the born-red pi-chat e2e gates on.
func buildPiStatuszHandler(deps serverDeps, configLanded func() *agentd.ConfigLandedReport, seamRouting func() *agentd.SeamRoutingReport) func(w http.ResponseWriter, r *http.Request) {
	sys := deps.sys.orDefaults()
	return func(w http.ResponseWriter, r *http.Request) {
		snap, ok := deps.harnessStatus.snapshot()
		resp := piStatuszResponse(snap, ok, deps.startedAt, sys.memory, sys.cpu, sys.disk)
		resp.LastError = func() string {
			if s := deps.healthCache.Snapshot(); !s.Healthy {
				return s.LastError
			}
			return ""
		}()
		if configLanded != nil {
			resp.ConfigLanded = configLanded()
		}
		if seamRouting != nil {
			resp.SeamRouting = seamRouting()
		}
		// #2761: the in-flight stall watchdog's per-session rows.
		if fn := turnStallsFor(deps.stateAuthority); fn != nil {
			resp.TurnStalls = fn()
		}
		// #2165 [Am. 12]: the session-state authority's degradation
		// line — mounted-but-degraded is named on statusz, never the
		// silent-absence posture.
		if deps.stateAuthorityWarning != nil {
			if line := deps.stateAuthorityWarning(); line != "" {
				resp.Warnings = append(resp.Warnings, line)
			}
		}
		// tsk-gilded-harvest-notices: a full agent dir truncates pi's
		// own writes silently — name it on the deep scrape.
		usage := deps.piAgentDirUsage
		if usage == nil {
			usage = piAgentDirUsage
		}
		if line := piAgentDirWarning(sidecarPiAgentDir(), usage); line != "" {
			resp.Warnings = append(resp.Warnings, line)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}
}

// agentTypeName is the harness name statusz/readyz report (the
// AgentType field the frontend and operators switch on).
func (deps serverDeps) agentTypeName() string {
	if deps.harnessName != "" {
		return deps.harnessName
	}
	return "opencode"
}

// piStatusPollerForSidecar wires the poller + store pair for a pi
// sidecar. The addr is the shared-netns control socket (4099).
func piStatusPollerForSidecar() *harnessStatusPoller {
	return newHarnessStatusPoller(ControlSocketAddr(), 5*time.Second)
}

// wirePiSidecarAuthority is the #2164-scope-1 construction: the pi
// session-state authority + delivery ledger, wired into the sidecar's
// deps at the harness branch (the ONE harness-selection point this
// boot already has — the AgentConfigWriter ruling applied to the
// authority seam). Returns the authority and the seam it was built
// over; a construction failure returns (nil, seam) — the callers'
// nil-safe posture stays honest (the interrupter re-point above still
// landed).
//
// The wiring's observable contract (each line pinned by
// sessionstate_pi_wiring_test.go, mutation-verified):
//
//   - deps.stateAuthority: the mount — HarnessABIService serves on
//     the user mux (server.go buildUserMux); pre-#2165 the pi branch
//     left it nil and every ABI op 404'd (the chat blocker: the
//     outbox terminus's Deliver, the usage stream's Events).
//   - deps.ledgerInFlight: the M4 flip-gate drain signal.
//   - deps.interrupter: [Am. 2a] re-pointed through the pi authority's
//     actor — the relay-kill leg, the resync apply, and the
//     admission-watch restarts no longer dispatch a wrong-harness
//     opencode abort at the bridge (404 = the interrupt silently
//     never landed).
//   - deps.stateAuthorityGate / stateAuthorityWarning: [Am. 12] the
//     mounted-but-degraded loud posture — a typed 503 at the ABI
//     surface + a statusz line while the store reader fails.
//   - the event pump: the authority's sole Ingest feeder — the
//     [Am. 2c] single projection the presence fold and every other
//     consumer read.
func wirePiSidecarAuthority(bgCtx context.Context, bgWg *sync.WaitGroup, deps *serverDeps, password, controlPlanePassword string, poller *harnessStatusPoller) (*sessionstate.Authority, *piAuthoritySeam) {
	// #2175: the pi seam arm's busy truth — the same harness-status
	// store statusz reads (the design-0055 busy authority, polled over
	// the control socket). Injected at the ONE wiring point; the seam
	// client and the authority's store reader both consume it.
	piBusy := func(ctx context.Context) map[string]string {
		snap, ok := poller.store.snapshot()
		if !ok || len(snap.Sessions) == 0 {
			return nil
		}
		m := make(map[string]string, len(snap.Sessions))
		for _, s := range snap.Sessions {
			if s.ID != "" {
				m[s.ID] = s.Status
			}
		}
		return m
	}
	setSeamPiBusyStatuses(piBusy)
	// #2227: the pi arm's agent-version source — the supervisor's
	// --version probe as it rides the same harness-status snapshot
	// (AgentVersion). Same injection shape as the busy truth; the
	// metadata render's sessions[0].Version reads it through the seam
	// rows instead of an unset field. "" until the first poll lands —
	// unreported, never a guess.
	setSeamPiAgentVersion(func() string {
		snap, ok := poller.store.snapshot()
		if !ok {
			return ""
		}
		return snap.AgentVersion
	})
	// One seam over the bridge; the authority's own machinery carries
	// the WAL ledger, (entryID, attempt) dedupe, boot replay, the
	// durable seq cursor, and per-session single-flight — the opencode
	// leg's discipline, inherited. The seam's delivery-metadata ledger
	// writes under the same platform/ PVC dir (the #2273 keyed-dedupe
	// channel — deliverykey.go).
	piSeam := newPiAuthoritySeam(password, piBusy, platformDirFromEnv())
	// The event pump is constructed BEFORE the authority: the
	// admitter's bootstrap seam (the first-turn feed arm — the pump's
	// ensureSubscribed + the emission phrase warm) must be set on the
	// seam at authority construction; the loop itself starts below,
	// once the authority exists to Ingest.
	pump := newPiEventPump(getAgentAddr(), password, log)
	piSeam.bootstrapFeed = func(ctx context.Context, sessionID string) {
		bootstrapSessionFeed(ctx, pump, sessionID)
	}
	// [Am. 2a] FIRST and unconditionally: the interrupter re-points
	// through the pi authority's actor the moment the seam exists —
	// even a failed authority construction (nil below) must not leave
	// the wrong-harness opencode actor behind (its abort 404s at the
	// bridge: the interrupt silently never lands).
	deps.interrupter = newPiSessionInterrupter(piActor{seam: piSeam, password: password})
	piAuthority, piHealth := newPiStateAuthority(piSeam, password, controlPlanePassword)
	if piAuthority == nil {
		return nil, piSeam
	}
	deps.stateAuthority = piAuthority
	deps.ledgerInFlight = piAuthority.InFlightDeliveries
	deps.stateAuthorityGate = func(h http.Handler) http.Handler {
		return authorityDegradedGate(h, piHealth)
	}
	deps.stateAuthorityWarning = piHealth.statuszWarning
	// The event pump: the authority's sole Ingest feeder (the opencode
	// leg's SSE-tracker hook twin) — the [Am. 2c] single projection
	// every downstream fold reads. No-attach subscriptions over the
	// bridge (the pump's own SSE client): children exist only while
	// turns run — the admission path's own attach feeds the hub.
	pump.start(bgCtx, bgWg, piAuthority)
	return piAuthority, piSeam
}

// piSidecarLoops replaces the opencode-shaped background loops (SSE
// subscribe, fillGaps, IsHealthy refresh) with the harness-status
// readiness loop. Pressure monitor, ops metrics, short-id warm, and
// the orphan reaper are harness-neutral and run for both.
func piSidecarLoops(bgCtx context.Context, bgWg *sync.WaitGroup, deps serverDeps, poller *harnessStatusPoller) {
	bgWg.Add(1)
	go func() {
		defer bgWg.Done()
		runPiReadinessLoop(bgCtx, poller, deps.healthCache, log)
	}()
	// Design 0073 lane 1 (§3.4): the pi leg's presence publisher —
	// diagnostic-class rows (harness='pi', never authority). Flag-gated
	// identically to the opencode leg; a nil-sink/no-flag boot runs
	// nothing (the kill-switch is one flag for both legs).
	// #2165 [Am. 2c]: with the session-state authority mounted, the
	// fold reads the AUTHORITY's ordered stream — the single projection
	// of the same JSONL records. The harness-status-store derivation is
	// the authority-ABSENT fallback only (degraded boot) — never a
	// second live view beside the authority's.
	piPresencePublisherStart(bgCtx, bgWg, deps, poller)
}

// piPresencePublisherStart selects the presence fold's source (#2165
// [Am. 2c]): the AUTHORITY's publisher when mounted (its fold is the
// ordered stream — the single projection), the harness-status-store
// derivation only when the authority failed to construct (degraded
// boot). Both arms are flag-gated inside (LLMSAFESPACES_BOARD_PRESENCE_
// PUBLISHER, default OFF — the flag-off shape publishes nothing).
func piPresencePublisherStart(ctx context.Context, wg *sync.WaitGroup, deps serverDeps, poller *harnessStatusPoller) {
	if deps.stateAuthority != nil {
		startBoardPresencePublisher(ctx, deps.stateAuthority)
		return
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		runPiPresencePublisher(ctx, poller)
	}()
}

// agentdAgentTypeForEnv resolves the harness name for statusz/readyz
// (AGENTD_HARNESS; absent = opencode — the mixed-fleet encoding).
func agentdAgentTypeForEnv(getenv func(string) string) string {
	return harnessFromEnv(getenv)
}
