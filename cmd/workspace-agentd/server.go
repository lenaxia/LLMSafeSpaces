// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// serverDeps bundles the runtime collaborators shared across the
// background loops and HTTP servers. agentd constructs it once at boot
// and threads it through the handlers and goroutines that need it,
// mirroring the applySecretsDeps pattern.
type serverDeps struct {
	client          *OpenCodeClient
	cache           *providerCache
	sseTracker      *sessionStatusTracker
	pressureMonitor *memoryPressureMonitor
	healthCache     *healthzCache
	gr              *gateRecorder
	proc            *managedProcess
	password        string
	// resolvedAdminToken is the admin-mux bearer, resolved ONCE at boot
	// (main) — the mux wrap and every consumer read this field, closing
	// the file/env re-read TOCTOU window between gate and use.
	resolvedAdminToken string
	startedAt          time.Time
	agentConfigWriter  agent.AgentConfigWriter
	// supervisorLinkConflicts (#2348) mirrors the supervise-pi boot
	// link pass's typed conflicts into healthz's configConflicts: the
	// supervisor's OWN healthz reads the process global, the SIDECAR's
	// healthz reads the control-socket status mirror — one field, both
	// topologies, the same CRD surface.
	supervisorLinkConflicts func() []agentd.AgentConfigConflict

	// restarter, when non-nil, is the health-watchdog's restart path.
	// Single-container mode leaves it nil (the loop falls back to
	// deps.proc); sidecar mode wires the control-socket restarter.
	restarter healthWatchdogRestarter

	// uploadStager/uploadApply are the design-0060 sidecar upload leg:
	// sidecar mode wires both (staging admission + the control-socket
	// upload_apply seam); single-container leaves them nil so the
	// direct-write path runs unchanged.
	uploadStager *uploadStager
	uploadApply  uploadApplier

	// scriptExecForwarder (#1878) forwards script-node execution to the
	// workspace-container supervisor over the control socket. Sidecar
	// mode wires it (this mux serves from the scratch sidecar without
	// /tmp or interpreters); single-container leaves it nil so script
	// nodes execute in-process — already the workspace container there.
	scriptExecForwarder scriptExecForwarder
	// stateAuthority is the Epic 69 session-state authority (US-69.2).
	// Nil only when construction failed (degraded, logged at boot).
	stateAuthority *sessionstate.Authority

	// spawnStatus (US-70.1, design 0057 I4/I10) reports the terminal
	// spawn-env state (spawned_rev + degraded reason) from the
	// supervisor in split mode; nil in single-container mode when the
	// supervisor adapter is not wired.
	spawnStatus func() (rev, degraded string)

	// vitals, when non-nil, is the watchdog corroboration probe.
	// Single-container mode leaves it nil (built from deps.proc);
	// sidecar mode wires the socket gatherer. NEVER leave both nil in
	// sidecar mode — nil vitals restores pre-#892 kill-on-timeout
	// semantics (the 2026-08-15 kill-churn class).
	vitals vitalsGatherer
	// restartLog (#1760) records watchdog fires, the unknown-episode
	// escalation, and suppressions for the supervisor slice of
	// healthz/statusz. Nil only in tests — both production topologies
	// wire it (the watchdog loop runs in agentd in both).
	restartLog *agentRestartLog
	// sys supplies statusz's system metrics. Nil → local cgroup reads
	// (single-container mode). Sidecar mode wires socket-backed reads —
	// the sidecar's own cgroup is the wrong container (0050 finding).
	sys sysMetricsSource
	// ledgerInFlight reports the ledger's unresolved delivery count for
	// statusz (the flip gate's drain signal). Nil when no authority —
	// statusz then reports 0.
	ledgerInFlight func() int64
	// controlPlanePassword is the design-0051 §D1 agentdPassword (US-3):
	// accepted on control-plane routes alongside the workspace password
	// (D6.1 mixed-generation window). Empty in single-container mode.
	controlPlanePassword string
	// reloadProc is the secrets-apply path's restarter for sidecar mode
	// (US-4a; US-70.1 removed the pre-restart push — the restarted
	// child's spawn pulls the fresh delta from the user mux). Used only
	// when proc is nil (single-container mode keeps the in-process
	// managedProcess).
	reloadProc restartableProcess
	// spawnEnvSnapshot, when non-nil, supplies the healthz spawnEnv
	// field: the supervisor's terminal-verified spawn-env state mirrored
	// by the sidecar's status poller (US-70.1). Nil in single-container
	// mode (no split supervisor to poll) — healthz then omits the field.
	spawnEnvSnapshot func() *agentd.SpawnEnvHealth
	// relayLiveness (US-72.4, design 0058 §4.5) is the relay-only
	// liveness monitor over the batch's token-emitted providers. Nil in
	// tests / partial wiring — every consumer is nil-safe and the
	// healthz/readyz/statusz fields then stay empty (a flag-off pod is
	// Present=false, never a degrade).
	relayLiveness *relayLivenessMonitor
	// legacyScrub (US-72.6, design 0058 §8) carries the one-time
	// legacy-key scrub's static report to healthz (/v1/healthz — the
	// surface the controller polls). Nil-safe.
	legacyScrub *legacyScrubTracker
	// legacyScrubSnapshot, when non-nil, overrides the tracker-derived
	// healthz snapshot (US-72.6 sidecar mode: the scrub runs in the
	// uid-1000 supervisor and the sidecar reads its report over the
	// control-socket status poll — supervisorStatusStore.legacyScrubHealth).
	legacyScrubSnapshot func() *agentd.LegacyScrubHealth
	// pendingApply surfaces the deferred credential apply on healthz →
	// the controller's CredentialsApplyPending condition (#1342 item 4).
	// Nil-safe by construction (every method tolerates the nil
	// receiver); nil only in tests that never exercise the defer path.
	pendingApply *pendingApplyTracker
	// interrupter issues the Act interrupt per busy session on the
	// session-aware restart force path (#1342 S12). Built from the
	// opencode actor seam; nil only in tests.
	interrupter sessionInterrupter

	// diskRecover (#1601) executes mechanical cache recovery where the
	// filesystem view is: in-process engine in single-container mode,
	// control-socket forwarder in sidecar mode. Nil in tests → the
	// user-mux route answers 503 (never a silent no-op).
	diskRecover diskRecoverEngine

	// fsAudit (#1808) executes the zero-fill corruption scan where the
	// filesystem view is (same topology as diskRecover): in-process
	// engine in single-container mode, control-socket forwarder in
	// sidecar mode. Nil in tests → the user-mux route answers 503
	// (never a silent no-op).
	fsAudit fsAuditEngine
	// ocStorage (tsk-rainy-gondola-exhales) is the opencode data-dir
	// storage engine: in-process (single-container) or the control-
	// socket forwarder (sidecar). Nil = unwired (tools answer so).
	ocStorage opencodeStorageEngine

	// harnessStatus (S5 harness-selection plumbing): the cached
	// harness-driver snapshot a NON-opencode sidecar derives its
	// statusz/readyz truth from (pi: the supervise-pi control-socket
	// poller). Nil = opencode — the existing inline HTTP+SSE path runs
	// unchanged (byte-identical responses).
	harnessStatus *harnessStatusStore
	// harnessName is the harness statusz/readyz report as AgentType
	// ("" = opencode). Wired together with harnessStatus.
	harnessName string
	// piPoller is the harness-status poller instance wired alongside
	// harnessStatus (the loop and the handler share one store).
	piPoller *harnessStatusPoller
	// stateAuthorityGate (#2165 [Am. 12]) optionally wraps the mounted
	// ABI surface (nil = passthrough, the opencode leg's shape): the
	// pi leg mounts a typed-503 gate that answers unavailable while
	// the authority's store reader is failing — mounted-but-degraded
	// is loud, never the silent-absence 404 class.
	stateAuthorityGate func(http.Handler) http.Handler
	// stateAuthorityWarning (#2165 [Am. 12]) renders the statusz
	// degradation line ("" = healthy/unprobed; the pi statusz handler
	// appends it to Warnings).
	stateAuthorityWarning func() string
	// piAgentDirUsage is the pi statusz agent-dir capacity probe
	// (tsk-gilded-harvest-notices; nil = the real statfs). The
	// handler applies it to sidecarPiAgentDir() and appends the
	// near-full line to Warnings.
	piAgentDirUsage func(dir string) (used, total uint64, err error)
}

// sysMetricsSource is the statusz system-metrics seam: typed functions
// so sidecar mode can substitute socket-backed reads for the local
// cgroup ones without globals.
type sysMetricsSource struct {
	memory func() *agentd.MemoryUsage
	cpu    func() *agentd.CPUUsage
	disk   func() *agentd.DiskUsage
}

// defaultSysMetrics reads the local cgroupfs — the single-container
// behavior, unchanged.
func defaultSysMetrics() sysMetricsSource {
	return sysMetricsSource{memory: getMemoryUsage, cpu: getCPUUsage, disk: getDiskUsage}
}

func (s sysMetricsSource) orDefaults() sysMetricsSource {
	out := s
	if out.memory == nil {
		out.memory = getMemoryUsage
	}
	if out.cpu == nil {
		out.cpu = getCPUUsage
	}
	if out.disk == nil {
		out.disk = getDiskUsage
	}
	return out
}

// buildStatuszHandler returns the /v1/statusz HTTP handler, parameterised on
// all runtime dependencies. Extracted from main() so tests can exercise
// the real handler wiring without reimplementing it.
func buildStatuszHandler(
	client *OpenCodeClient,
	cache *providerCache,
	tracker *sessionStatusTracker,
	busyTruth busyTruthFn,
	pressureMon *memoryPressureMonitor,
	startedAt time.Time,
	modelWarnPath string,
	sys sysMetricsSource,
	spawnStatus func() (rev, degraded string),
	inFlightFn func() int64,
	relaySnapshot func() *agentd.RelayHealth,
	supervisorSnapshot func() *agentd.SupervisorStatus,
	configLanded func() *agentd.ConfigLandedReport,
	seamRouting func() *agentd.SeamRoutingReport,
) http.HandlerFunc {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		healthy, version, _ := client.IsHealthy(r.Context())
		// ONE truth snapshot per render: the sessions overlay, the
		// registry floor, and the busy-age filter below judge the same
		// map (never a second authority fetch, never two different
		// truths in one response).
		var truth map[string]busyVerdict
		if busyTruth != nil {
			truth = busyTruth()
		}
		connected, configured, sessions, sessionsOK := cachedState(r.Context(), client, cache, tracker, func() map[string]busyVerdict { return truth })
		ready := healthy && len(connected) > 0

		activeCnt := 0
		for _, s := range sessions {
			if s.Status == "busy" {
				activeCnt++
			}
		}

		// D6 (#998): busy-age escalation inputs. busyAges from the SSE
		// tracker's busy-at timestamps, FILTERED by the authority truth
		// (#1574/#1573 Part 2): a session the authority un-busied must
		// stop contributing fictional age in the SAME response that
		// renders it idle — status and age from one view. Tracker-known
		// sessions the authority has no record of keep the tracker's
		// age (the fallback — pre-#1574 behavior for projection-blind
		// sessions). Derived-busy sessions the tracker never stamped
		// carry no age (0 — fresh truth, no fictional clock).
		// OldestBusySeconds drives the API's alert threshold (0 when
		// nothing is busy).
		oldest := 0
		// busyDurations() returns an RLock'd copy — never read
		// tracker.statuses directly here (the SSE goroutine writes it;
		// -race flags an unlocked len/read).
		busyAges := tracker.busyDurations()
		ages := make(map[string]int, len(busyAges))
		for id, d := range busyAges {
			if v, known := truth[id]; known && !v.Busy {
				continue // authority-unbusied: the age was fiction
			}
			secs := int(d.Seconds())
			ages[id] = secs
			if secs > oldest {
				oldest = secs
			}
		}

		// #1685 (owner ruling): the message-level evidence clock — the
		// longest a BUSY session has gone without a new message from
		// either side (LLM-completed or user-sent; chunks/tools do not
		// stamp). Computed over the SAME authority-filtered busy set as
		// the ages above (status and evidence from one view). 0 when no
		// busy session or no message stamp exists — the API gate reads 0
		// as "evidence unavailable" and does not alert (fails toward
		// silence: the ruling's direction is fewer false alerts).
		lastProgress := 0
		messageAges := tracker.lastMessageAges()
		for id := range busyAges {
			if v, known := truth[id]; known && !v.Busy {
				continue
			}
			if age, known := messageAges[id]; known {
				if secs := int(age.Seconds()); secs > lastProgress {
					lastProgress = secs
				}
			}
		}

		// tsk-atomic-lantern-rushes: the drain's no-progress clock, over
		// the SAME rendered busy set the controller reads (Sessions after
		// the authority overlay — the one busy truth session_metadata
		// and the presence row also read), so a session the authority
		// un-busied never carries an activity age and never holds a drain.
		busyIDs := make([]string, 0, activeCnt)
		for _, s := range sessions {
			if s.Status == "busy" {
				busyIDs = append(busyIDs, s.ID)
			}
		}
		activity := tracker.activityAges(busyIDs)

		// Context usage: per-session ContextUsed from SSE prompt tokens.
		// Top-level TotalTokens = model context limit (same for all sessions).
		// UsedTokens is not meaningful as an aggregate; set to 0.
		var contextUsage *agentd.ContextUsage
		{
			var modelID string
			for i, s := range sessions {
				sessions[i].ContextUsed = tracker.getPromptTokens(s.ID)
				if modelID == "" && s.Model != "" {
					modelID = s.Model
				}
			}
			contextLimit := client.ModelContextLimit(r.Context(), modelID, "")
			contextUsage = &agentd.ContextUsage{
				UsedTokens:  0,
				TotalTokens: contextLimit,
			}
		}

		// US-44.5: surface memory pressure state.
		pressure, _, _ := pressureMon.snapshot()
		memBlind := pressureMon.sourceUnavailable()

		// US-70.1 (design 0057 I4/I10): terminal spawn verification +
		// loud degradation, relayed from the supervisor (nil = not in
		// split mode / not wired: fields stay empty).
		var spawnedRev, degraded string
		if spawnStatus != nil {
			spawnedRev, degraded = spawnStatus()
		}

		sys := sys.orDefaults()
		var inFlight int64
		if inFlightFn != nil {
			inFlight = inFlightFn()
		}
		// US-72.4: the relay liveness slice (cached; never I/O here).
		var relay *agentd.RelayHealth
		if relaySnapshot != nil {
			relay = relaySnapshot()
		}
		// #1760: the supervisor restart slice (cached; never I/O here).
		var supervisor *agentd.SupervisorStatus
		if supervisorSnapshot != nil {
			supervisor = supervisorSnapshot()
		}
		resp := agentd.StatuszResponse{
			Healthy:             healthy,
			InFlightDeliveries:  inFlight,
			Ready:               ready,
			Connected:           connected,
			ProvidersConfigured: configured,
			Sessions:            sessions,
			SessionsActive:      activeCnt,
			SessionsError:       0,
			// #1821 piece 2 / #1848 r0 finding 4: the session-list
			// authority signal — false when ListSessions failed and
			// the slice above is the swallowed empty result. Pointer
			// so older pods (which never set it) stay interpretable
			// as "no signal" by API readers, never as false.
			SessionsOK:              &sessionsOK,
			LastError:               "",
			AgentType:               "opencode", // opencode path only; the pi branch renders buildPiStatuszHandler
			AgentVersion:            version,
			UptimeSeconds:           int(time.Since(startedAt).Seconds()),
			Disk:                    sys.disk(),
			Memory:                  sys.memory(),
			CPU:                     sys.cpu(),
			RelayFreeModels:         RelayFreeModelsState(),
			OldestBusySeconds:       oldest,
			BusyAges:                ages,
			LastProgressSeconds:     lastProgress,
			ActivityAges:            activity,
			Context:                 contextUsage,
			MemoryPressure:          pressure,
			MemorySourceUnavailable: memBlind,
			Warnings:                modelResolutionWarnings(modelWarnPath),
			SpawnedRev:              spawnedRev,
			Degraded:                degraded,
			Relay:                   relay,
			Supervisor:              supervisor,
		}
		// Am. 3b: the landed-where-read invariant — wired by
		// wireHTTPServers from the runtime writer (harness-keyed at the
		// boot_harness selection point); nil keeps the field absent
		// (pre-#2167 call shapes, tests).
		if configLanded != nil {
			resp.ConfigLanded = configLanded()
		}
		// #2192 (epic #2164 Am. 10): the seam-routing block — one leg
		// per epic seam (nil keeps the field absent for pre-#2192 call
		// shapes, tests).
		if seamRouting != nil {
			resp.SeamRouting = seamRouting()
		}
		_ = json.NewEncoder(w).Encode(resp)
	})
}

// buildAgentzHandler is the agent-health-derived LIVENESS endpoint
// (#1632 fix #3): it fails (503) only when an unhealthy EPISODE has
// persisted for at least agentUnhealthyEpisodeSustain.
//
// The decision keys on the EPISODE CLOCK, never the momentary Healthy
// flag (#1632 r1 review): during a sustained episode a single
// answered-healthy poll flips Healthy=true for one refresh (~5s), and a
// Healthy-gated handler would return 200 through it — resetting kubelet's
// consecutive-failure streak, so a wedge with recovery windows denser
// than the probe margin would NEVER be restarted. The episode clock
// survives those blips by construction (refreshOnce resets it only
// after healthyEpisodeResetPolls consecutive healthy polls, or a
// generation boundary — healthzCache.noteAgentGeneration).
//
// Episode re-arm across restarts: every agent generation boundary
// (operator restart, crash recovery, kubelet container restart) clears
// the episode — sidecar mode via the supervisor-status poller's
// onGeneration signal, single-container mode via
// managedProcess.onChildStarted. Without this the replacement child
// would inherit the dead generation's old episode and be killed
// mid-boot (a boot-kill loop). Residual, bounded: a generation change
// observed through an unreachable control socket delays the re-arm
// until the socket returns (a container restart always brings the
// supervisor back with it) — at most one extra restart in that compound
// failure.
//
// Blast radius: the SIDECAR serves this on the admin port (shared
// netns); the workspace container's kubelet liveness probe targets it,
// so sustained failure restarts the WORKSPACE container (opencode +
// supervisor) — the pod, PVC, and sidecar survive. A sidecar CRASH
// cannot cascade into an opencode kill (its own process-only healthz
// liveness restarts the SIDECAR at 80s; the restarted sidecar's cache
// is uninitialized → agentz 200, and the sustain window re-arms). A
// sidecar with a HUNG mux can cost one bounded dual restart: agentz
// refuses alongside everything else until the sidecar's own liveness
// recovers it — the main container's probe failureThreshold is sized
// above that horizon (agentd_sidecar.go).
//
// Performance contract: cache-snapshot read + clock compare only. No
// opencode I/O — never a synchronous fetch (US-22.1 ruling).
func buildAgentzHandler(deps serverDeps) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		snap := deps.healthCache.Snapshot()

		w.Header().Set("Content-Type", "application/json")
		if !snap.Initialized || snap.UnhealthyEpisodeStartedAt.IsZero() {
			// Uninitialized (boot / sidecar restart): no evidence, no
			// kill. No open episode: healthy, or failures below the
			// episode threshold — both fine for liveness. Healthy is
			// deliberately NOT consulted here (see the header).
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(agentd.AgentzResponse{
				OK:    true,
				State: "no-evidence",
			})
			return
		}

		episodeFor := time.Since(snap.UnhealthyEpisodeStartedAt)
		if episodeFor < agentUnhealthyEpisodeSustain {
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(agentd.AgentzResponse{
				OK:             true,
				State:          "unhealthy-episode",
				EpisodeSeconds: int(episodeFor.Seconds()),
			})
			return
		}

		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(agentd.AgentzResponse{
			OK:                 false,
			State:              "unhealthy-episode-sustained",
			EpisodeSeconds:     int(episodeFor.Seconds()),
			SustainSeconds:     int(agentUnhealthyEpisodeSustain.Seconds()),
			ConsecutiveHealthy: snap.ConsecutiveHealthy,
			LastError:          snap.LastError,
		})
	})
}

// buildReadyzHandler returns the /v1/readyz HTTP handler.
//
// Readiness semantics (design 0050 D4, #892): agentd up AND opencode's
// port accepting TCP connections — NOT opencode responsiveness. Under
// CPU starvation (incident 2026-08-15/16) an HTTP round-trip to
// /global/health times out while opencode is alive and progressing;
// readiness flapping on that signal dropped slow-but-alive pods for no
// benefit, and the startup probe built on it killed containers mid-boot
// (kubelet Killing events, restart churn). A TCP connect is answered by
// the kernel for a listening socket regardless of the application's
// event-loop health: refused = booting or dead, accepted = can take
// traffic. It costs microseconds and involves no event-loop work, so it
// is starvation-immune by construction.
//
// readyChecker, when non-nil, supplies that kernel-level answer. nil
// (tests, partial wiring) preserves legacy semantics.
//
// Providers are reported from the provider cache's last-known values —
// readiness never triggers a synchronous opencode fetch (the previous
// cachedState call could block for seconds under load; see the statusz
// comment below for that hazard).
//
// S18.10: providers_connected and readyz_first_200 startup gates are
// recorded here on first observation.
func buildReadyzHandler(deps serverDeps, readyChecker func() bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		snap := deps.healthCache.Snapshot()

		ready := snap.Initialized && snap.Healthy
		if readyChecker != nil {
			ready = snap.Initialized && readyChecker()
		}

		connected, configured := deps.cache.lastKnown()
		if len(connected) > 0 {
			deps.gr.MaybeRecord(gateProvidersConnected)
		}

		status := http.StatusOK
		if !ready {
			status = http.StatusServiceUnavailable
		}
		w.WriteHeader(status)
		// US-72.4: the relay liveness degrade codes on readyz — cached
		// snapshot, observability only, NEVER gates Ready (a relay
		// outage must not drop the pod from endpoints).
		var relay *agentd.RelayHealth
		if deps.relayLiveness != nil {
			relay = deps.relayLiveness.snapshot()
		}
		_ = json.NewEncoder(w).Encode(agentd.ReadyzResponse{
			Ready:               ready,
			ProvidersConnected:  connected,
			ProvidersConfigured: configured,
			AgentVersion:        snap.Version,
			AgentType:           deps.agentTypeName(),
			// RelayInjected: true while the writer holds relay state —
			// evaluated live per request (boot injection, injector run, or a
			// mid-pod-life #910 re-arm cycle); the restart that LOADS the
			// config may still be pending. Full semantics in the
			// ReadyzResponse.RelayInjected doc (pkg/agentd/types.go).
			// Included in readyz (not statusz) because readyz is cache-based and
			// lightweight, making it safe to call on every ListModels cache miss.
			RelayInjected: deps.agentConfigWriter != nil && deps.agentConfigWriter.HasRelay(),
			Relay:         relay,
		})

		// S18.10: Record readyz_first_200 gate on first 200 response.
		if ready {
			deps.gr.MaybeRecord(gateReadyzFirst200)
		}
	})
}

// opencodeTCPReady is the production readiness answer (design 0050 D4):
// can the kernel complete a TCP handshake with opencode's port? The
// kernel services a listening socket's backlog irrespective of the
// application's event-loop health, so this distinguishes booting/dead
// (refused) from alive-but-slow (accepted) without involving either
// event loop. Timeout is generous because nothing normal bounds it —
// localhost handshakes complete in microseconds.
//
// addr is a raw host:port — production wires
// fmt.Sprintf("127.0.0.1:%d", agentd.AgentPort), NOT getAgentAddr():
// the agent addr is a URL (http://localhost:4096) and net.Dial("tcp",
// "http://...") fails on address form regardless of listeners (review
// round 1 on #895: the URL-form dial made readyz 503 forever — a
// deterministic startup-probe kill loop). Parametrized so the production
// form is testable against an arbitrary listener.
func opencodeTCPReady(addr string) func() bool {
	return func() bool {
		conn, err := net.DialTimeout("tcp", addr, 2*time.Second) //nolint:noctx // liveness probe, not a request
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	}
}

// requireBearerToken wraps an http.Handler so that requests must carry
// `Authorization: Bearer <token>` matching the configured token. When
// the token is empty (env unset), the handler runs unprotected — this
// lets development / kind clusters skip the wiring while production
// gets defense-in-depth.
//
// Closes F1.4.2 (Epic 17 Phase 1): pre-fix /v1/statusz, /v1/readyz,
// and /v1/healthz on the agentd admin port were reachable from any
// pod in the workspace namespace that could route to the workspace
// pod IP. The chart's NetPol (G16) blocks workspace-to-workspace
// ingress, but a misconfigured cluster (NetPol disabled, CNI bug,
// operator opted out) would let any tenant probe another's session
// list. Token auth is the application-layer defense.
func requireBearerToken(token string, h http.Handler) http.Handler {
	if token == "" {
		return h
	}
	expected := "Bearer " + token
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != expected {
			w.Header().Set("WWW-Authenticate", `Bearer realm="agentd"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// buildUserMux assembles the user-mux (port 4097) routes — the
// control-plane surface the API server calls (resync-secrets, agent
// reload, workflow dispatch, MCP proxy, dev-preview tunnel, and the
// Epic 68 file-ingest endpoint). Extracted from wireHTTPServers so the
// registration path itself is testable without binding real ports.
func buildUserMux(bgCtx context.Context, bgWg *sync.WaitGroup, deps serverDeps) *http.ServeMux {
	userMux := http.NewServeMux()

	// The session lister probes opencode's /session endpoint to prune
	// stale busy entries from the tracker when opencode dies mid-busy and
	// is respawned (C2a). Used only by pruneFromLister; the (b) cold-start
	// empty-tracker probing use was removed by design 0045 Change 4 (see
	// design/0045_2026-07-06_boot-time-user-dek-delivery.md). Closes over
	// the production OpenCodeClient; tests inject a stub.
	liveSessions := func(ctx context.Context) []string {
		sessions, err := deps.client.ListSessions(ctx)
		if err != nil {
			return nil
		}
		ids := make([]string, len(sessions))
		for i, s := range sessions {
			ids[i] = s.ID
		}
		return ids
	}

	// Typed-nil guard: `restartableProcess(deps.proc)` with a nil
	// *managedProcess yields a NON-nil interface (the classic trap) and
	// the apply would silently no-op in sidecar mode. Compare the
	// CONCRETE pointer, then convert.
	var reloadProc restartableProcess
	if deps.proc != nil {
		reloadProc = deps.proc
	} else {
		// Sidecar mode: files apply in the sidecar; the restart crosses
		// the socket WITH the fresh secrets delta (US-4a — before this,
		// a nil proc meant files applied but opencode never restarted).
		reloadProc = deps.reloadProc
	}
	// Epic 69 US-69.2: the harness-ABI surface (five ops, Basic-auth
	// gated inside the authority, per-session rate limits). Mounted from
	// the authority so the module owns its route subtree (I8). The
	// US-69.12 instrumented wrapper times/sizes the two budget-carrying
	// ops (Deliver ack, GetSnapshot) without touching the harness.
	if deps.stateAuthority != nil {
		if mount, handler := deps.stateAuthority.Handler(); mount != "" {
			if deps.stateAuthorityGate != nil {
				handler = deps.stateAuthorityGate(handler)
			}
			userMux.Handle(mount, instrumentABISurface(handler))
		}
	}

	// US-70.1 (design 0057 R2): the spawn-time env PULL endpoint. The
	// supervisor fetches the current secrets-env delta + revision here at
	// every spawn (bounded wait, last-good fallback). §D1 Basic pair —
	// the supervisor presents the workspace password (the uid-1000
	// carve-out credential), never agentdPassword.
	userMux.HandleFunc("/v1/spawn-env", spawnEnvHandler(deps.password, deps.controlPlanePassword, secretsEnvPathFromEnv()))
	// C2's source end: the platform's archived session set (the
	// supervisor-direct release pull; §D1 Basic pair, same gate as the
	// spawn pullers).
	userMux.HandleFunc(piArchivedSetURLPath, archivedSetHandler(deps.password, deps.controlPlanePassword))

	// R2b (#1165): the file-class pull endpoint — staged manifest +
	// canonical bytes, same §D1 gate. The uid-1000 supervisor delivers
	// them into the consumed paths itself (ownership by construction).
	userMux.HandleFunc("/v1/spawn-files", spawnFilesHandler(deps.password, deps.controlPlanePassword, stagingDirPath()))

	// The resync-secrets pull path's deps bundle — §D1 gate, apply
	// pipeline, restart machinery. The credential stager is
	// harness-keyed at the ONE selection point (Am. 3a): opencode PUTs
	// to the live auth store; pi no-ops (the writer landed the
	// credentials).
	applyDeps := applySecretsDeps{
		Proc:                 reloadProc,
		OpencodePassword:     deps.password,
		ControlPlanePassword: deps.controlPlanePassword,
		Tracker:              deps.sseTracker,
		BgCtx:                bgCtx,
		BgWg:                 bgWg,
		Lister:               liveSessions,
		Interrupter:          deps.interrupter,
		PendingApply:         deps.pendingApply,
		AgentConfigWriter:    deps.agentConfigWriter,
		StageCredentials:     newCredentialStager(os.Getenv, deps.password, log),
	}
	// US-70.3 (design 0057 law 1): the notify-pull target. Bind/rotate
	// handlers and the secrets_resync MCP tool call this instead of
	// receiving pushed batch bodies — the conditional re-pull runs
	// in-process with a fresh projected SA token (304 = no-op). Same §D1
	// gate and the same apply pipeline.
	userMux.HandleFunc("/v1/resync-secrets", resyncSecretsHandler(resyncDeps{
		cfg:         loadMaterializeConfig(),
		apply:       applyDeps,
		apiURL:      os.Getenv("LLMSAFESPACE_API_URL"),
		workspaceID: os.Getenv("WORKSPACE_ID"),
		tokenPath:   bootstrapTokenPathFromEnv(),
		batchPath:   bootstrapSecretsOutFromEnv(),
	}))

	// #2174: the harness name routes the reload arm — deps.harnessName
	// is "pi" only on a pi sidecar (sidecar_mode.go:222; pi is
	// sidecar-only, controller harness_delivery.go), "" everywhere
	// else, so the opencode arm stays byte-identical on every
	// non-pi wiring.
	userMux.HandleFunc("/v1/agent/reload", agentReloadHandler(log, deps.harnessName, deps.password, deps.controlPlanePassword))

	// Live browser timezone: the API pushes the user's IANA zone here on
	// browser (re)connect; get_datetime renders user-local time from it.
	// Same §D1 carve-out credential pair as every API-driven route.
	userMux.HandleFunc("/v1/user-timezone", userTimezoneHandler(deps.password, deps.controlPlanePassword))

	// Live dev-preview state (#1617): the API pushes every toggle here;
	// feature_status / dev_preview_url read it over the boot env.
	userMux.HandleFunc("/v1/dev-preview-state", devPreviewStateHandler(deps.password, deps.controlPlanePassword))

	// Epic 68 US-68.1: file-ingest endpoint. Control-plane route on the
	// user mux, symmetric with the control-plane routes (design epic-68 D1) — the
	// uploads root honors LLMSAFESPACES_UPLOADS_PATH.
	stager := deps.uploadStager
	applyFn := deps.uploadApply
	if stager != nil && applyFn == nil {
		// Design 0060: a stager without its apply seam is a wiring bug;
		// the staged flow clean-fails every upload rather than staging
		// bytes nothing can deliver.
		stager = nil
	}
	userMux.HandleFunc("/v1/files", uploadFilesHandler(log, uploadConfigFromEnv(), deps.password, stager, applyFn, deps.controlPlanePassword))

	// Epic 64: Workflow node execution endpoints. These are called by
	// the API server's workflow engine to dispatch individual nodes.
	// #1878: the script forwarder routes script nodes into the
	// workspace container in sidecar mode (nil single-container).
	userMux.HandleFunc("/v1/workflow/node/execute", workflowExecuteHandlerForward(deps.scriptExecForwarder, modelPreflightGate(deps), deps.password, deps.controlPlanePassword))
	userMux.HandleFunc("/v1/workflow/node/cancel", workflowCancelHandler(deps.password, deps.controlPlanePassword))
	userMux.HandleFunc("/v1/workflow/session/delete", workflowDeleteSessionHandler(deps.password, deps.controlPlanePassword))
	userMux.HandleFunc("/v1/mcp", mcpHandler(deps.password))

	// #1601: mechanical disk recovery. §D1 carve-out pair gate, same as
	// every API-driven route; response-only report (owner ruling — the
	// path must work at 100% full, so it writes nothing).
	userMux.HandleFunc("/v1/disk-recover", diskRecoverHandler(deps.password, deps.controlPlanePassword, deps.diskRecover))

	// #1808: zero-fill corruption audit. Same §D1 carve-out pair gate;
	// response-only report (the detector never writes — zero-filled
	// bytes are unrecoverable, so its job is visibility, and the
	// pre-push guard blocks propagation at the git seam).
	userMux.HandleFunc("/v1/fs-audit", fsAuditHandler(deps.password, deps.controlPlanePassword, deps.fsAudit))

	// Epic 66: Dev Preview — authenticated HTTP/WS tunnel to localhost dev
	// servers. The API server proxies to this endpoint, which forwards to
	// localhost:<port>. Port denylist + Host rewrite per PREVIEW-CONTRACT.md.
	// The configured-headers store is the process-wide default the
	// dev_preview_headers MCP tool mutates (design 0062) — one instance,
	// shared by tool and tunnel in both deployment topologies.
	userMux.HandleFunc("/v1/dev-preview/", devPreviewHandler(deps.password, currentDevPreviewHeaders()))

	return userMux
}

// wireHTTPServers builds the admin (health probes) and user (reload)
// muxes, creates both http.Server instances, starts them, and returns
// them along with the shared error channel. The admin endpoints carry
// agent session metadata and provider-config, so /v1/statusz and
// /v1/readyz are wrapped in requireBearerToken when AGENTD_ADMIN_TOKEN
// is set (F1.4.2). /v1/healthz stays open: it only emits {ok,
// started_at} and the kubelet liveness probe targets it without
// configured headers.
//
// US-22.8: two separate http.Server instances eliminate listener-layer
// head-of-line blocking. Admin port serves health probes (kubelet,
// controller) on a dedicated goroutine pool; user port serves
// the resync and future proxy endpoints independently.
func wireHTTPServers(bgCtx context.Context, bgWg *sync.WaitGroup, deps serverDeps) (adminSrv, userSrv *http.Server, srvErr chan error) {
	adminMux := http.NewServeMux()

	// #887 D5.1: the token resolved once at boot (main) — no re-read
	// here (TOCTOU closed, review note on #934).
	adminToken := deps.resolvedAdminToken

	adminMux.HandleFunc("/v1/healthz", healthzRoute(deps))
	adminMux.Handle("/v1/readyz", requireBearerToken(adminToken,
		buildReadyzHandler(deps, opencodeTCPReady(fmt.Sprintf("127.0.0.1:%d", agentd.AgentPort)))))

	// #1632 fix #3: agent-health-derived LIVENESS. /v1/healthz is
	// process-only (US-22.1 — never reflects opencode) and readyz is
	// deliberately starvation-immune; nothing pre-#1632 failed when the
	// agent was wedged-but-listening. agentz fails ONLY on a sustained
	// unhealthy episode (agentUnhealthyEpisodeSustain) — see
	// buildAgentzHandler. Bearer-gated like readyz: the controller knows
	// the token and sets it on the workspace container's liveness probe
	// headers.
	adminMux.Handle("/v1/agentz", requireBearerToken(adminToken,
		buildAgentzHandler(deps)))

	// /v1/statusz is the EXPENSIVE deep-introspection endpoint. It makes
	// multiple synchronous HTTP calls to opencode (IsHealthy,
	// ConnectedProviders, ConfiguredProviderCount, ListSessions) under a
	// mutex. Under SSE load, these calls can take seconds to complete.
	// Consumers: controller deep-status poll (60s) and API status
	// enrichment (infrequent). Performance contract: NO upper bound —
	// callers must use a generous timeout (controller uses 30s). Do NOT
	// use this endpoint for liveness or readiness probes.
	// S5: a non-opencode harness renders statusz from the harness
	// driver's cached snapshot (sidecar_pi.go); opencode keeps the
	// inline deep-introspection path untouched.
	// #2167 Am. 3b: both branches carry the config:landed-where-read
	// invariant — derived from the runtime AgentConfigWriter at the
	// harness-selection observability seam (configLandedReport,
	// boot_harness.go), never a concrete construction.
	configLanded := func() *agentd.ConfigLandedReport {
		return configLandedReport(deps.agentConfigWriter, deps.agentTypeName())
	}
	// #2192 (epic #2164 Am. 10): both branches carry the seam-routing
	// block — one leg per epic seam, each derived at its seam's own
	// selection point (seam_routing.go), the born-red pi-chat e2e's
	// gate.
	seamRouting := func() *agentd.SeamRoutingReport {
		return buildSeamRoutingReport(deps, configLanded())
	}
	var statuszHandler http.HandlerFunc
	if deps.harnessStatus != nil {
		statuszHandler = buildPiStatuszHandler(deps, configLanded, seamRouting)
	} else {
		statuszHandler = buildStatuszHandler(deps.client, deps.cache, deps.sseTracker, busyTruthFrom(deps.stateAuthority), deps.pressureMonitor, deps.startedAt, modelWarnPathFromEnv(), deps.sys, deps.spawnStatus, deps.ledgerInFlight, relayLivenessSnapshotFor(deps.relayLiveness), supervisorSnapshotFor(deps), configLanded, seamRouting)
	}
	adminMux.Handle("/v1/statusz", requireBearerToken(adminToken, statuszHandler))

	// S18.10: Expose Prometheus metrics on admin port so the cluster-level
	// Prometheus scraper can collect per-pod agentd gate timings.
	adminMux.Handle("/metrics", promhttp.Handler())

	userMux := buildUserMux(bgCtx, bgWg, deps)

	// Start admin server (health probes) on dedicated port.
	adminSrv = &http.Server{
		Addr:              agentd.AgentdAdminAddr,
		Handler:           adminMux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	srvErr = make(chan error, 2)
	go func() {
		log.Info("workspace-agentd admin server starting", zap.String("addr", agentd.AgentdAdminAddr))
		if err := adminSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			srvErr <- fmt.Errorf("admin server: %w", err)
		}
	}()

	// Start user server on the original port.
	log.Info("workspace-agentd user server starting", zap.String("addr", listenAddr))
	userSrv = &http.Server{
		Addr:              listenAddr,
		Handler:           userMux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		if err := userSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			srvErr <- fmt.Errorf("user server: %w", err)
		}
	}()

	return adminSrv, userSrv, srvErr
}

// startBackgroundLoops launches the agentd background goroutines:
// the short-id warm worker, SSE session-status subscriber,
// memory-pressure monitor, periodic ops metrics collector, the fillGaps
// prompt-token backfiller, and the eager-refresh health cache. All are
// tracked on bgWg so shutdown cancels and JOINS them.
func startBackgroundLoops(bgCtx context.Context, bgWg *sync.WaitGroup, deps serverDeps) {
	// #1817 r7: start the emission-warm singleton FIRST, bound to the
	// process bgCtx and registered on bgWg, before any emitter goroutine
	// (SSE subscriber, boot pull) can run. runShutdown's bgCancel then
	// cancels it and bgWg.Wait joins it — no orphan worker past shutdown.
	ensureShortIDWarmWorker(bgCtx, bgWg)

	// S5: a non-opencode harness runs its own readiness loop (the
	// harness-status poller feeds the readiness cache; sidecar_pi.go)
	// and skips the opencode-shaped SSE/refresh loops below — there is
	// no opencode on the other end of deps.client to subscribe to.
	// tsk-rainy-gondola-exhales: the MCP storage tools serve on every
	// harness (pi reports present:false); the loop is opencode-only.
	setOpencodeStorageEngine(deps.ocStorage)

	if deps.harnessStatus != nil && deps.piPoller != nil {
		piSidecarLoops(bgCtx, bgWg, deps, deps.piPoller)
		return
	}

	if deps.ocStorage != nil {
		bgWg.Add(1)
		go func() {
			defer bgWg.Done()
			runOpencodeStorageLoop(bgCtx, deps.ocStorage, func() bool { return trackerHasBusyOrUnknown(deps.sseTracker) })
		}()
	}

	bgWg.Add(1)
	go func() {
		defer bgWg.Done()
		deps.sseTracker.subscribe(bgCtx, deps.client)
	}()

	// Design 0066 §4.3: warm the short-id replica from the platform's
	// registry at boot (best-effort; on-miss pulls and create_session
	// registrations cover any gap).
	bgWg.Add(1)
	go func() {
		defer bgWg.Done()
		bootPullSessionShortIDs(bgCtx)
	}()

	// US-44.5: memory pressure monitor checks cgroup usage against the
	// 85% threshold and surfaces the state via statusz.
	bgWg.Add(1)
	go func() {
		defer bgWg.Done()
		deps.pressureMonitor.run(bgCtx, log)
	}()

	// US-44.8: periodic metrics collection for ops dashboards. Updates
	// memory usage, active sessions, and context token token gauges every
	// 60s. Memory reads cross the control socket in sidecar mode (the
	// sidecar's own cgroup is the wrong container — 0050 finding).
	memCurrent := readCgroupMemoryCurrent
	if deps.sys.memory != nil {
		memCurrent = func() (int64, error) {
			if m := deps.sys.memory(); m != nil {
				return m.UsedBytes, nil
			}
			return 0, fmt.Errorf("no memory metrics available")
		}
	}
	bgWg.Add(1)
	go func() {
		defer bgWg.Done()
		wsID := os.Getenv("WORKSPACE_ID")
		ticker := time.NewTicker(60 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-bgCtx.Done():
				return
			case <-ticker.C:
				if memBytes, err := memCurrent(); err == nil {
					pkgOpsMetrics.SetMemoryUsage(wsID, memBytes)
				}
				pkgOpsMetrics.UpdateFromTracker(wsID, deps.sseTracker)
			}
		}
	}()

	fillState := &fillGapsState{}
	bgWg.Add(1)
	go func() {
		defer bgWg.Done()
		fillGaps(bgCtx, deps.client, deps.sseTracker, func() []agentd.SessionInfo {
			deps.cache.mu.Lock()
			sessions := deps.cache.sessions
			deps.cache.mu.Unlock()
			return sessions
		}, fillState)
	}()

	// US-22.2: Eager-refresh readiness cache. Background goroutine refreshes
	// opencode's IsHealthy every 5s; /v1/readyz reads from this cache without
	// making inline opencode calls.
	//
	// The refresh loop doubles as the health-watchdog; it receives the
	// starvation-corroboration probe (watchdog_vitals.go) so would-fire
	// moments check TCP + CPU evidence before killing opencode. Incident
	// 2026-08-15: six watchdog kills of a healthy-but-throttled opencode.
	//
	// Restarter/vitals seams (US-2): sidecar mode wires the control-
	// socket implementations; single-container mode keeps the in-process
	// ones built from deps.proc.
	restarter := deps.restarter
	if restarter == nil {
		restarter = deps.proc
	}
	var vitals vitalsGatherer
	if deps.vitals != nil {
		vitals = deps.vitals
	} else if deps.proc != nil {
		vitals = buildVitalsGatherer(deps.proc)
	}
	bgWg.Add(1)
	go func() {
		defer bgWg.Done()
		refreshIsHealthyLoop(bgCtx, deps.client, deps.healthCache, log, deps.gr, restarter, &busySessionChecker{tracker: deps.sseTracker}, vitals, deps.restartLog)
	}()

	// #904: orphan zombie reaper. agentd is PID 1 (and a subreaper),
	// so descendants orphaned mid-execution reparent here and would
	// otherwise accumulate as permanent zombies — the Go runtime reaps
	// only children its own os/exec waiters block on.
	bgWg.Add(1)
	go func() {
		defer bgWg.Done()
		pkgOrphanReaper.run(bgCtx)
	}()
}

// buildVitalsGatherer constructs the production vitals probe for the
// health-watchdog (watchdog_vitals.go). The childStartedAt wiring is the
// respawn boot grace: a refused dial on a young pid classifies RESPAWN,
// never HUNG (review round 1 on #898 — the boot window was the surviving
// kill path of the incident's churn loop).
func buildVitalsGatherer(proc *managedProcess) *procVitalsGatherer {
	return newProcVitalsGatherer(
		fmt.Sprintf("127.0.0.1:%d", agentd.AgentPort),
		proc.pid,
		proc.childStartedAt,
	)
}

// legacyScrubHealthSnapshot selects the healthz scrub snapshot source:
// the deps override (sidecar mode — the supervisor's report read over
// the control-socket status poll) when set, else the in-process tracker
// (single-container mode). Extracted from wireHTTPServers so the
// override-wins selection is pinnable (US-72.6 r1: the inline form was
// 0%-covered).
func legacyScrubHealthSnapshot(deps serverDeps) func() *agentd.LegacyScrubHealth {
	if deps.legacyScrubSnapshot != nil {
		return deps.legacyScrubSnapshot
	}
	return legacyScrubSnapshotFor(deps.legacyScrub)
}

// healthzRoute builds the /v1/healthz handler for a deps shape. Extracted
// from wireHTTPServers (US-72.6 r3: the use-site — which snapshot source
// healthz actually serves — had no red mode; reverting it to the tracker
// fallback silently dropped the sidecar mirror, the exact nightly
// regression this PR fixes).
func healthzRoute(deps serverDeps) http.HandlerFunc {
	// #2222 gap 1: the warn-path selection is positively keyed on the
	// registry's resolved harness — the negative pi test read the
	// opencode warn path for any other value. An unknown harness (or
	// a registered harness with no arm here yet) serves NO warn path
	// (the snapshot stays absent — honest unknown, never a wrong
	// file's stale content) and logs the typed refusal.
	warnPath := ""
	if t, err := agentdHarnessType(os.Getenv); err != nil {
		if log != nil {
			log.Warn("healthz: unknown harness — model-warn snapshot not served (fail-closed)",
				zap.Error(err))
		}
	} else {
		switch t {
		case agent.AgentTypePi:
			warnPath = piModelWarnPathFromEnv()
		case agent.AgentTypeOpenCode:
			warnPath = modelWarnPathFromEnv()
		}
	}
	return healthzHandler(deps.startedAt, warnPath, deps.spawnEnvSnapshot, deps.pendingApply.snapshot, relayLivenessSnapshotFor(deps.relayLiveness), legacyScrubHealthSnapshot(deps), supervisorSnapshotFor(deps), piChildFleetSnapshotFor(deps), agentConfigConflictSnapshotFor(deps))
}

// agentConfigConflictSnapshotFor derives healthz's agent-config
// conflict snapshot from three sources, one field: the runtime
// AgentConfigWriter's reporter (a type-assert — the
// ConfigLandedReporter discipline, never a concrete construction; no
// evidence is not a conflict, and a live conflict on a reporting
// writer is NEVER silence), the SIDECAR topology's control-socket
// status mirror (deps.supervisorLinkConflicts — wired by
// applySidecarStatusMirrors, the legacyScrub pattern), and the
// supervisor's own process global (#2348: the boot link pass's
// foreign_link_unfollowable class — otherwise boot-log-only).
func agentConfigConflictSnapshotFor(deps serverDeps) func() []agentd.AgentConfigConflict {
	return func() []agentd.AgentConfigConflict {
		var out []agentd.AgentConfigConflict
		// #2348: the supervise-pi boot link pass's conflicts (the
		// foreign_link_unfollowable class). The SUPERVISOR's own
		// healthz reads the global (set at its boot); the SIDECAR's
		// healthz carries the same set through the
		// supervisorStatusStore mirror (the legacyScrub pattern,
		// applySidecarStatusMirrors) — deps.supervisorStatus.
		if linkConflicts := deps.supervisorLinkConflicts; linkConflicts != nil {
			out = append(out, linkConflicts()...)
		} else if cs := supervisorLinkConflicts.Load(); cs != nil {
			out = append(out, *cs...)
		}
		reporter, ok := deps.agentConfigWriter.(agent.ConfigConflictReporter)
		if ok {
			for _, c := range reporter.ConfigApplyConflicts() {
				out = append(out, agentd.AgentConfigConflict{
					File:          c.File,
					Path:          c.Path,
					Reason:        string(c.Reason),
					QuarantinedTo: c.QuarantinedTo,
				})
			}
		}
		return out
	}
}

// piChildFleetSnapshotFor renders the healthz child-fleet line from
// the harness-status store's cached snapshot (pi pods only — the pi
// branch wires deps.harnessStatus; opencode pods serve nil, the
// honest no-evidence shape). No I/O: the store holds the last control-
// socket poll (US-22.1).
func piChildFleetSnapshotFor(deps serverDeps) func() *agentd.PiChildFleet {
	if deps.harnessStatus == nil {
		return nil
	}
	return func() *agentd.PiChildFleet {
		snap, ok := deps.harnessStatus.snapshot()
		if !ok {
			return nil
		}
		return &agentd.PiChildFleet{Live: snap.ChildrenLive, Cap: snap.ChildCap}
	}
}
