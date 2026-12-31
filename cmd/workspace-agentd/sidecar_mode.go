// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// sidecar_mode.go — US-2 (design 0051 §D1/§4a): the `--sidecar` mode.
//
// agentd becomes a native sidecar (uid 2000/gid 1000) holding the policy
// half of the split: muxes, health watchdog, SSE tracking, relay
// injector, credential reload. It does NOT supervise opencode — that is
// `supervise-opencode`, PID 1 of the workspace container. Every process
// interaction crosses the Appendix-A control socket:
//
//   - watchdog restart   → socketRestarter (reason enum + parity grace)
//   - watchdog vitals    → socketVitalsGatherer (dead-listener evidence)
//   - cgroup numbers     → socket metrics (workspace container's cgroup)
//
// Credentials arrive via ENV (the sidecar's own container env, uid-2000
// space — the 0600/0400 uid-1000 files under /sandbox-cfg are unreadable
// cross-uid). Missing or empty credentials are FATAL (D5.2/D5.3
// doctrine: never boot an ungated mux).

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// sidecarEnvPassword is the env var the controller wires from the
// password Secret's `password` key: the workspace password (§D1
// carve-out secret for /v1/mcp + dev-preview, and the sidecar's CLIENT
// credential for opencode-facing calls).
const sidecarEnvPassword = "AGENTD_SIDECAR_PASSWORD"

// sidecarEnvControlPlanePassword is the §D1 agentdPassword (US-3): the
// control-plane Basic secret from the Secret's `agentdPassword` key,
// delivered env-only to the sidecar. Required at sidecar boot — the
// controller's upsert-once (ensurePasswordSecret) guarantees the key
// before any sidecar-enabled pod build (design Q3), so absence is a bug
// state and the D5.2/D5.3 fail-closed doctrine applies.
const sidecarEnvControlPlanePassword = "AGENTD_CONTROL_PLANE_PASSWORD"

// agentdRunsAsSidecar is true only inside the `--sidecar` process (set
// at runSidecarCommand entry, never reset). It is the runtime mode
// predicate for user-facing prose that must stay mode-honest — e.g. the
// board payload cleanup warning: a consumed file under the LEGACY
// workspace root can NEVER be auto-deleted in this topology (the
// sidecar's /workspace mount is read-only, design 0055 M2), while the
// single-container process mounts /workspace RW and a delete failure
// there is merely transient (review r1 finding 4).
var agentdRunsAsSidecar bool

// readSidecarControlPlanePasswordFromEnv resolves the §D1 control-plane
// secret. Missing/empty is an error the caller treats as fatal.
func readSidecarControlPlanePasswordFromEnv() (string, error) {
	pw := os.Getenv(sidecarEnvControlPlanePassword)
	if pw == "" {
		return "", errSidecarCredentialMissing(sidecarEnvControlPlanePassword)
	}
	return pw, nil
}

// readSidecarPasswordFromEnv resolves the user-mux Basic secret for
// sidecar mode. Empty or unset is an error the caller treats as fatal.
func readSidecarPasswordFromEnv() (string, error) {
	pw := os.Getenv(sidecarEnvPassword)
	if pw == "" {
		return "", errSidecarCredentialMissing(sidecarEnvPassword)
	}
	return pw, nil
}

// resolveSidecarAdminTokenFromEnv resolves the admin-mux bearer. The
// sidecar's container env is uid-2000 space with no child processes
// inheriting it, so env delivery of the #933 distinct token is safe
// here (the no-env rule exists because opencode passes its env to every
// tool child — the sidecar spawns nothing).
func resolveSidecarAdminTokenFromEnv() (string, error) {
	tok := os.Getenv("AGENTD_ADMIN_TOKEN")
	if tok == "" {
		return "", errSidecarCredentialMissing("AGENTD_ADMIN_TOKEN")
	}
	return tok, nil
}

type sidecarCredentialError struct{ envVar string }

func (e *sidecarCredentialError) Error() string {
	return "sidecar mode: required credential env " + e.envVar + " is empty or unset — refusing to boot an ungated mux (D5.2/D5.3)"
}

func errSidecarCredentialMissing(envVar string) error {
	return &sidecarCredentialError{envVar: envVar}
}

// sidecarConfig is the resolved boot configuration for sidecar mode.
// The §D1 control-plane credential is NOT here: buildSidecarDeps
// resolves it from the env directly (single resolution site).
type sidecarConfig struct {
	password    string
	adminToken  string
	controlAddr string
}

// runSidecarCommand is the `workspace-agentd --sidecar` entry point.
// Mirrors main()'s lifecycle shape (servers, background loops, graceful
// shutdown) minus every child-ownership duty. Exit code communicates
// failure; it never returns normally.
func runSidecarCommand(_ []string) int {
	// The mode predicate (see agentdRunsAsSidecar): this process — and
	// only this process, the one serving the user mux /v1/mcp — runs
	// under the sidecar's read-only /workspace mount.
	agentdRunsAsSidecar = true
	log = newLogger()
	defer func() { _ = log.Sync() }()

	password, err := readSidecarPasswordFromEnv()
	if err != nil {
		log.Error("FATAL", zap.Error(err))
		return 1
	}
	adminToken, err := resolveSidecarAdminTokenFromEnv()
	if err != nil {
		log.Error("FATAL", zap.Error(err))
		return 1
	}
	// §D1 control-plane credential: fail fast at boot (buildSidecarDeps
	// re-resolves it for the deps; the upsert-once controller path
	// guarantees presence — absence is a bug state, D5.2/D5.3 doctrine).
	if _, err := readSidecarControlPlanePasswordFromEnv(); err != nil {
		log.Error("FATAL", zap.Error(err))
		return 1
	}

	// tsk-dawning-oregano-reprints: /sandbox-runtime (tmpfs, init-fs
	// materialized) died with the previous pod; re-materialize the
	// restart-reason marker from its PVC twin before the workspace
	// container (gated on this sidecar's startup probe) can read it.
	restoreRestartMarkerAtSidecarBoot(log.Core())

	// Credential boot phase (step-1 migration): bootstrap+materialize
	// run HERE, before ensureBootAgentConfig and the muxes — the #857
	// stamp-before-read guarantee rides this sidecar's startup probe.
	// Fail-fast: a non-zero boot phase exits the sidecar so kubelet
	// surfaces CrashLoopBackOff with a reason, never a never-Ready
	// zombie. Env: WORKSPACE_ID + LLMSAFESPACE_API_URL are already in
	// the sidecar's container env (pod builder); the controller points
	// the LLMSAFESPACES_* materialize paths at /sandbox-runtime.
	// US-70.3: the batch file coordinate comes from the same
	// LLMSAFESPACE_BOOTSTRAP_SECRETS_OUT env the resync endpoint reads —
	// boot pull and in-process re-pulls share one coordinate.
	// Runs before any context allocation — it owns the whole process on
	// failure.
	if code := runSidecarBootSecrets(sidecarBootOpts{
		WorkspaceID: os.Getenv("WORKSPACE_ID"),
		APIURL:      os.Getenv("LLMSAFESPACE_API_URL"),
		TokenFile:   bootstrapTokenPathFromEnv(),
		SecretsOut:  bootstrapSecretsOutFromEnv(),
		Stderr:      os.Stderr,
	}); code != 0 {
		log.Error("FATAL: sidecar credential boot phase failed — refusing to serve",
			zap.Int("exit", code))
		return code
	}

	rootCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	// Epic 68 US-68.1: boot scrub, sidecar edition. The sidecar's
	// /workspace mount is read-only, so removals fail per-file and are
	// skipped (best-effort by design); the scrub stays wired so a future
	// writable uploads mount needs no boot-path change.
	scrubUploadsAtBoot(log, uploadsPathFromEnv())

	bgCtx, bgCancel := context.WithCancel(rootCtx)
	var bgWg sync.WaitGroup

	client := &OpenCodeClient{password: password, client: &http.Client{Timeout: 5 * time.Second}}

	// #2238 production wiring: the ONE boot-time server-generation
	// resolution — same discipline as main.go's (the pin lands from
	// the bounded /api/info body-read once the supervisor's child
	// answers; the latch feeds this client and every later seam
	// construction). See server_generation.go.
	go resolveServerGeneration(bgCtx, client, log, credentialSweepOnGenerationFlip(bgCtx, os.Getenv, password, log))

	// #2534 follow-up: the sidecar twin of main.go's boot credential
	// sweep (boot_credential_sweep.go) — async, bounded, non-fatal; a
	// pi workspace starts nothing.
	_ = startBootCredentialSweep(bgCtx, os.Getenv, password, log)

	// #857 stamp-before-read, harness-keyed (boot_harness.go — the ONE
	// selection point for the boot-time config chain, #2167): the
	// platform blocks — the built-in llmsafespaces MCP server, the
	// admin system prompt, the allowed dirs — are stamped onto the
	// harness's config surface BEFORE the muxes serve. The kubelet
	// gates the main container on this sidecar's startup probe, so the
	// harness's first config read can only happen after the stamp
	// lands. opencode stamps agent-config.json (US-4b env-overridable
	// store coordinates); a pi workspace stamps S3's pi config surface
	// (models.json/auth.json/mcp.json/settings.json/APPEND_SYSTEM.md)
	// under the shared pi-agent dir — and constructs NO opencode
	// writer at all, so agent-config.json is never written on a pi
	// pod. Every later write path (relay injector, credential reload)
	// flows through the same AgentConfigWriter seam unchanged.
	//
	// #2222 gap 1: an unknown harness value is the hard entry
	// failure — the sidecar refuses to serve (the main container's
	// gate stays closed; kubelet surfaces CrashLoopBackOff with the
	// typed reason in this log) — never the opencode-shaped config
	// stamp against a harness this build does not know.
	agentConfigWriter, harnessErr := newRuntimeBootConfigWriter(os.Getenv, password)
	if harnessErr != nil {
		log.Error("FATAL: unknown harness — sidecar refusing to serve (fail-closed)",
			zap.Error(harnessErr))
		bgCancel()
		return 1
	}
	piWorkspace := harnessIsPi(os.Getenv)

	deps := buildSidecarDeps(sidecarConfig{
		password:    password,
		adminToken:  adminToken,
		controlAddr: ControlSocketAddr(),
	})
	deps.client = client
	deps.agentConfigWriter = agentConfigWriter
	deps.interrupter = newSessionInterrupter(password)

	// 2026-12-24: the sidecar twin of main.go's credential-readiness
	// gate (credential_readiness.go). Confirmed live that the SAME
	// race this closes in main.go's --supervise flow exists here too:
	// this command's boot sequence (below) starts
	// startPiTurnResumeSupervisor (the pi branch) or wires
	// deps.sseTracker.onTurnEvent (the opencode-via-sidecar branch) —
	// EITHER can fire a session's very first resumed-turn LLM call
	// before the AWS SDK's own credential chain has resolved, exactly
	// the opencode case already fixed in main.go. Gated here, once,
	// before the piWorkspace branch below, so both arms are covered —
	// neither branch had this gate before today; this command never
	// called waitForCredentialsVerified at all.
	waitForCredentialsVerified(bgCtx, nil, deps.gr, credentialReadinessGetenv)

	// S5 harness branch: pi sidecars derive statusz/readyz from the
	// supervise-pi harness-status poller (sidecar_pi.go) — and #2164
	// scope 1 runs the session-state authority's PI leg (the
	// dialect-free Epic-69 machinery with pi seam implementations,
	// sidecar_pi.go's wirePiSidecarAuthority): HarnessABIService MOUNTS
	// on the user mux — the outbox terminus's Deliver, the usage
	// stream's Events, and the typed Act surface all answer where they
	// 404'd before. The opencode store-projection wiring stays
	// opencode-only (the else branch, byte-identical).
	var sidecarAuthority *sessionstate.Authority
	var piSeam *piAuthoritySeam
	if piWorkspace {
		poller := piStatusPollerForSidecar()
		deps.harnessStatus = poller.store
		deps.harnessName = agentdAgentTypeForEnv(os.Getenv)
		deps.piPoller = poller
		// deps.agentConfigWriter is already the pi writer — the
		// harness-keyed newRuntimeBootConfigWriter above (the former
		// construct-opencode-then-swap-on-pi shape wrote a spurious
		// agent-config.json on every pi boot — #2167).
		// #2165 (scope 1): the authority + delivery ledger wiring.
		sidecarAuthority, piSeam = wirePiSidecarAuthority(bgCtx, &bgWg, &deps, password, deps.controlPlanePassword, poller)
		// #2222 gap 4: the pi twin of #1732's turn-resume supervisor
		// (the else branch below) — a mid-turn pi restart leaves the
		// turn honestly aborted while opencode re-drives it; the pi
		// supervisor detects the interrupted turn from the durable
		// session tail and fires the same bounded re-prompt. Same
		// kill-switch, same bounds (turn_resume_pi.go).
		// tsk-spatial-coach-picnics: a user Stop holds the resume off.
		var stopHold func(string) bool
		if sidecarAuthority != nil {
			stopHold = func(sid string) bool { return sidecarAuthority.UserStopHold(sid, "pi") }
		}
		if os.Getenv("AGENTD_TURN_AUTO_RESUME") != "0" {
			startPiTurnResumeSupervisor(bgCtx, &bgWg, piSeam, password, stopHold)
		}
		// The release-on-archive wiring (pi_fleet_release.go — the
		// idle-child attach leak fix): the archived set's arrival at
		// THIS pod releases the matching pod-side children over the
		// seam's loopback transport (the bridge's #2265 M1 release
		// endpoint, previously uncalled on the user/agent archive
		// path). Idempotent every pass; opencode pods install no hook
		// (the loop stays unwired there).
		setArchivedReleaseHook(installPiArchivedRelease(piSeam))
		go runArchivedReleaseLoop(bgCtx, log)
	} else {
		// Epic 69 US-69.2: the sidecar runs the session-state authority too —
		// same machinery, boot reseed only (the sidecar is not opencode's
		// parent; the generation signal crosses the control socket and lands
		// with the US-69.3/69.4 surface work).
		sidecarAuthority = newStateAuthority(client, password, deps.controlPlanePassword)
		if sidecarAuthority != nil {
			deps.stateAuthority = sidecarAuthority
			deps.sseTracker.onRawEvent = sidecarAuthority.Ingest
			deps.ledgerInFlight = sidecarAuthority.InFlightDeliveries
		}

		// #1732 leg A2 (the sidecar twin of main.go's wiring): the
		// turn-resume supervisor on the sidecar's own tracker. Same
		// kill-switch, same bounds.
		if os.Getenv("AGENTD_TURN_AUTO_RESUME") != "0" {
			sup := newTurnResumeSupervisor(client)
			if sidecarAuthority != nil {
				sup.awaitingInput = sidecarAuthority.HasDurableAsk // TurnLifecycle.tla A1
				sup.userStopHold = func(sid string) bool { return sidecarAuthority.UserStopHold(sid, "opencode") }
			}
			deps.sseTracker.onTurnEvent = sup.Observe
		}
	}

	// Same loop set as single-container mode: SSE tracking, pressure
	// monitor, ops ticker, fillGaps, health watchdog (+reaper loop,
	// which is a no-op — the sidecar spawns no children and never
	// becomes a subreaper).
	//
	// US-70.1 (design 0057 R2): the boot-time spawn-env PUSH is GONE —
	// under native-sidecar startup gating it dialed a control socket in
	// a container that could not have started yet ("connection refused",
	// every boot). The supervisor now PULLS the delta from this sidecar's
	// user mux at every spawn (bounded wait + last-good cache, served by
	// /v1/spawn-env); a dead-sidecar boot degrades loudly via the
	// supervisor-status poller below → healthz → CRD.

	// US-70.1: mirror the supervisor's terminal-verified spawn-env state
	// (spawned_rev + degrade reason) into healthz. Pull-only, periodic —
	// healthz itself stays process-only (US-22.1) and reads the cached
	// snapshot, never the socket.
	supervisorStatus := &supervisorStatusStore{}
	applySidecarStatusMirrors(&deps, supervisorStatus)

	armSidecarAuthorityLoops(bgCtx, sidecarAuthority, piWorkspace, sidecarAuthorityLoopStarters)

	// #2151 lane 7: the harness-store zombie repair — the sidecar's
	// opencode leg (the sweep talks to the harness through the agent-
	// addr seam): boot pass, generation boundaries, interval wake.
	// Harness-gated (review r3, the pi topology gap): a pi pod's agent
	// addr is the supervise-pi bridge (/v1/pi/* only) — /session/status
	// 404s deterministically and the pi store has no opencode part
	// rows: never work, only a permanent false "sweep failing" signal.
	// Order note: after the authority arms (the single-container
	// twin's pinned order — publisher → watchdog → sweep; async
	// starts, semantically inert, kept for the wiring convention).
	if !piWorkspace {
		startHarnessZombieSweeper(bgCtx, client)
	}
	// Design 0071/0072, sidecar edition (the #1332 both-modes
	// convention): the sidecar's muxes serve the MCP subscription
	// surface, so THIS process runs the notifier's delivery engine and
	// the eventbus consumer groups when AGENTD_EVENTBUS_ADDR (wired by
	// agentd_sidecar.go's eventbusEnv) arms a bus. Unset/unreachable →
	// nil bus → the v1 point-to-point leg, same as single-container
	// mode. runShutdown's bgCancel joins the consumers + loops.
	wireSidecarNotifierBus(bgCtx, &bgWg, sidecarAuthority, os.Getenv, password, log)
	startBackgroundLoops(bgCtx, &bgWg, deps)
	// #1576 layer 1's signal: the sidecar learns generation boundaries
	// from the supervisor's ChildPID (boot observation + every respawn)
	// — the D2 reset and the authority's generation reseed both fire on
	// it now (#1573's live finding was that NEITHER ever fired in split
	// mode; the supervisor holds no tracker by design, so the poller's
	// observable PID truth is the channel).
	// #1576 layer 1's signal doubles as the #1776 attribution channel:
	// the same poll that observes generation boundaries derives crash-
	// respawn deltas into deps.restartLog (nil reason-enum restarts
	// never count there — the watchdog's fires already record at fire
	// time), so the sidecar's supervisor slice carries crash restarts
	// too. healthz keeps reading the log's cached snapshot (US-22.1).
	startSupervisorStatusPollerWithInterval(bgCtx, &bgWg, newControlClient(ControlSocketAddr()), supervisorStatus,
		func(genPID int) {
			if deps.sseTracker != nil {
				deps.sseTracker.onOpencodeGenerationStart()
			}
			if sidecarAuthority != nil {
				go startStateAuthorityReseed(bgCtx, sidecarAuthority, sessionstate.ReseedReasonGenerationChange)
			}
			// #2151 lane 7: a harness restart is when store zombies
			// are born — request a sweep for the new generation
			// (harness-gated, review r3: inert on a pi pod — the
			// trigger's entry guard is the belt under this gate).
			if !piWorkspace {
				triggerHarnessZombieSweep()
			}
			// #1632 r1: an agent generation boundary re-arms the
			// unhealthy-episode clock — a restarted child (operator
			// restart, crash recovery, kubelet container restart) must
			// not inherit the dead generation's ≥10m-old episode, or
			// agentz would 503 the booting replacement into a kill loop.
			if deps.healthCache != nil {
				deps.healthCache.noteAgentGeneration()
			}
		}, deps.restartLog, supervisorStatusPollInterval)
	startSidecarBoardPressureReporter(bgCtx, &bgWg, newControlClient(ControlSocketAddr()))
	maybeStartRelayInjector(rootCtx, bgCtx, &bgWg, deps)

	adminSrv, userSrv, srvErr := wireHTTPServers(bgCtx, &bgWg, deps)

	select {
	case <-rootCtx.Done():
		log.Info("sidecar agentd received shutdown signal")
	case err := <-srvErr:
		log.Error("sidecar agentd server error", zap.Error(err))
	}

	runShutdown(adminSrv, userSrv, bgCancel, &bgWg, nil)
	log.Info("sidecar agentd shutdown complete")
	return 0
}

// startSidecarBoardPressureReporter is the sidecar twin of main.go's
// #1747 resource-pressure reporter (2026-12-28 sidecar cgroup fix:
// pre-fix the sidecar started none — runSidecarCommand returns before
// main.go's goroutine — so the board received no samples and read the
// workspace as unpressured). Its memory source is the WORKSPACE
// container's cgroup via the control socket (memory_source.go); the
// sidecar's own cgroup is the wrong container.
func startSidecarBoardPressureReporter(ctx context.Context, wg *sync.WaitGroup, cc *controlClient) {
	src := controlSocketMemoryReading(ctx, cc.Metrics, meminfoUsage)
	wg.Add(1)
	go func() {
		defer wg.Done()
		boardPressureLoopFrom(ctx, slog.New(slog.NewJSONHandler(os.Stderr, nil)), 30*time.Second, src)
	}()
}

// buildSidecarDeps assembles the sidecar's serverDeps. The control
// socket client is the single seam to the supervisor: restarts, status,
// and the workspace container's cgroup numbers all cross it. The §D1
// control-plane credential resolves here (single site) so every
// construction path carries it.
func buildSidecarDeps(cfg sidecarConfig) serverDeps {
	cc := newControlClient(cfg.controlAddr)
	so := &socketOps{cc: cc}
	startedAt := time.Now()
	controlPlanePassword, _ := readSidecarControlPlanePasswordFromEnv()
	// US-70.1: the reload path's socket-backed restarter — restart only;
	// the restarted child's spawn pulls the fresh delta from this
	// sidecar's user mux.
	reloadProc := newSocketReloadProc(cc)

	// Boot-race heal (#1244): the supervisor's preSpawn files pull can
	// beat this sidecar's first staging publish (containers start in
	// parallel), leaving the delivered file set empty until the next
	// resync. One idempotent refresh_files shortly after boot closes the
	// window — re-applying an already-applied set is a same-rev no-op.
	go func() {
		for i := 0; i < 5; i++ {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_, err := cc.RefreshFiles(ctx)
			cancel()
			if err == nil {
				return
			}
			time.Sleep(2 * time.Second)
		}
	}()
	// #1639 r4: resolve the agentz sustain env knob once (floor-clamped)
	// before any consumer reads it.
	agentUnhealthyEpisodeSustain = agentzSustainFromEnv(os.Getenv)
	deps := serverDeps{
		password:             cfg.password,
		controlPlanePassword: controlPlanePassword,
		resolvedAdminToken:   cfg.adminToken,
		reloadProc:           reloadProc,
		startedAt:            startedAt,
		cache:                &providerCache{},
		sseTracker:           newSessionStatusTracker(),
		pressureMonitor:      so.pressureMonitor(),
		healthCache:          newHealthzCache(),
		gr:                   newGateRecorder(startedAt, agentdGateDurationSeconds, log),
		restarter:            so.restarter(),
		vitals:               so.vitals(fmtAgentAddr()),
		sys:                  so.sysMetrics(),
		pendingApply:         newPendingApplyTracker(),
		// #1760: the sidecar runs the watchdog loop (backgroundLoops is
		// shared), so its fires/suppressions land in this log and surface
		// on the sidecar's admin mux. #1776: supervisor crash respawns
		// attribute here too — the status poller derives them from the
		// supervisor's lifetime crash counter over the control socket.
		restartLog: newAgentRestartLog(),
	}

	// #2045: the prompt-path admission canary's fire trigger for the
	// sidecar topology — the wedge restart crosses the control socket
	// with the closed-enum prompt_path_wedge reason (the
	// wedgeRestartProc; never misattributed as credential_reload).
	// Nil-cc leaves the canary in observability-only mode.
	installAdmissionWatchRestartSidecar(cc, deps.restartLog)

	// #1601: the sidecar's /workspace mount is READ-ONLY and /home/sandbox
	// is not mounted at all — recovery executes in the uid-1000
	// supervisor over the control socket (same topology finding as the
	// legacy-key scrub). Typed-nil guard: a nil *controlClient must
	// leave the engine unwired (503), not panic per request.
	if cc != nil {
		client := cc
		deps.diskRecover = socketDiskRecover{client: client}
		// #1878: script nodes execute in the WORKSPACE container — this
		// sidecar has no /tmp, no interpreters, and a read-only
		// /workspace, so script dispatches forward to the supervisor
		// over the same control socket.
		deps.scriptExecForwarder = client.ScriptExec
		// #1808: the fs audit rides the same control-socket leg for the
		// same READ-only-mount reason — the supervisor owns the
		// PVC-facing execution surfaces.
		deps.fsAudit = socketFsAudit{client: client}
		// tsk-rainy-gondola-exhales: the opencode data-dir storage
		// engine runs in the supervisor (the 0600 db is uid-1000).
		deps.ocStorage = socketOpencodeStorage{client: client}
	}

	// Design 0060: the sidecar upload leg — budgeted staging admission
	// on the shared tmpfs + the control-socket upload_apply seam. The
	// boot scrub reclaims any previous incarnation's staging (its
	// in-flight uploads died with it); the sweeper runs the TTL arm and
	// pushes the §4.6 gauge snapshot. No control client = no apply seam:
	// the stager stays unwired and uploads keep today's clean-fail
	// rather than staging bytes nothing can deliver.
	stager := newUploadStager(stagingConfigFromEnv(), pkgOpsMetrics)
	stager.sweepStarted = make(chan struct{})
	// §4.1.1: establish the dir contract (0750, gid-1000 by process
	// inheritance) BEFORE the boot scrub so the scrub observes the same
	// surface the API will write into. A failure logs loudly and rides
	// (the per-request MkdirAll in stageStream surfaces it as a clean
	// 507 — nothing is silently swallowed, just deferred to the seam
	// that can answer the client). The staging surface only exists
	// where the shared tmpfs does: guarded on the parent
	// (/sandbox-runtime — pod-only; test runners and single-container
	// dev shells lack it) so boot never error-logs where the leg cannot
	// run anyway, and the shared metrics singleton sees no boot-time
	// staging gauges outside a real staging context.
	if stagingBootShouldRun(stager.cfg.stagingDir) {
		if err := stager.ensureStagingDir(); err != nil {
			log.Error("upload staging: boot dir establish failed", zap.Error(err))
		}
		stager.scrubStagingDir(0, time.Time{})
		stager.RecordGauges()
		// INSIDE the guard: its tick pushes gauges (the "no shared-
		// metrics writes without a tmpfs" claim must hold for it too).
		stager.startStagingSweeper(context.Background(), 10*time.Minute)
	}
	if cc != nil {
		client := cc
		deps.uploadStager = stager
		deps.uploadApply = func(ctx context.Context, req uploadApplyRequest) (*uploadApplyResult, *uploadApplyError) {
			return client.UploadApply(ctx, req)
		}
	}
	return deps
}

// socketOps bundles the socket-backed implementations.
type socketOps struct {
	cc *controlClient
}

func (o *socketOps) restarter() *socketRestarter { return &socketRestarter{cc: o.cc} }

func (o *socketOps) vitals(agentAddr string) *socketVitalsGatherer {
	return newSocketVitalsGatherer(agentAddr, o.cc)
}

// pressureMonitor returns a monitor whose reads cross the socket: the
// sidecar's own cgroup is the wrong container (0050 finding).
func (o *socketOps) pressureMonitor() *memoryPressureMonitor {
	m := newMemoryPressureMonitor()
	m.sourceLabel = memorySourceControlSocket
	m.readCurrent = o.memCurrent
	m.readMax = o.memMax
	return m
}

// sysMetrics returns statusz memory/cpu sourced from the workspace
// container's cgroup via the socket. Disk stays local (statfs on the
// RO workspace mount is container-independent).
func (o *socketOps) sysMetrics() sysMetricsSource {
	return sysMetricsSource{
		memory: func() *agentd.MemoryUsage {
			m, err := o.cc.Metrics(context.Background())
			if err != nil || m == nil {
				return nil
			}
			if m.MemoryMaxBytes == 0 {
				return nil // unlimited/unreadable — same contract as getMemoryUsage
			}
			return &agentd.MemoryUsage{
				UsedBytes:  m.MemoryCurrentBytes,
				TotalBytes: m.MemoryMaxBytes,
			}
		},
		cpu: func() *agentd.CPUUsage {
			m, err := o.cc.Metrics(context.Background())
			if err != nil || m == nil || m.CPUUsageUsec == 0 {
				return nil
			}
			return &agentd.CPUUsage{
				UsageMicros: m.CPUUsageUsec,
			}
		},
		disk: getDiskUsage,
	}
}

func (o *socketOps) memCurrent() (int64, error) {
	m, err := o.cc.Metrics(context.Background())
	if err != nil {
		return 0, err
	}
	return m.MemoryCurrentBytes, nil
}

func (o *socketOps) memMax() (int64, error) {
	m, err := o.cc.Metrics(context.Background())
	if err != nil {
		return 0, err
	}
	if m.MemoryMaxBytes == 0 {
		// Unlimited: the monitor treats max==0 as no-limit (pressure
		// never fires) — same as readCgroupMemoryMax on "max".
		return 0, nil
	}
	return m.MemoryMaxBytes, nil
}

// socketRestarter adapts the watchdog's narrow restart interface to the
// control socket, carrying the reason enum (A.4 invariant 2) and the
// same 5s grace the in-process path uses.
type socketRestarter struct {
	cc *controlClient
}

func (s *socketRestarter) restart() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, _ = s.cc.Restart(ctx, RestartReasonHealthWatchdog, int(defaultRestartGrace/time.Second))
}

func fmtAgentAddr() string {
	return fmt.Sprintf("127.0.0.1:%d", agentd.AgentPort)
}

// stagingBootShouldRun reports whether the staging boot block (dir
// establish + boot scrub + boot gauges) should run: only where the
// shared tmpfs parent exists (pod-only; test runners and
// single-container dev shells lack it — the CI failure class).
func stagingBootShouldRun(stagingDir string) bool {
	info, err := os.Stat(filepath.Dir(stagingDir))
	return err == nil && info.IsDir()
}

// applySidecarStatusMirrors wires the supervisor-status store's healthz
// mirrors into the sidecar's deps (US-72.6: the boot scrub's report
// mirror — the scrub itself runs in the uid-1000 supervisor; run
// 36135708380 found the #1537 wiring single-container-only, so the
// sidecar's healthz never carried the slice and LegacyKeysScrubbed never
// landed in sidecar installs). Extracted from runSidecarCommand so the
// assignment has a red mode (r3: deleting the inline line kept the suite
// green — the exact nightly regression).
func applySidecarStatusMirrors(deps *serverDeps, store *supervisorStatusStore) {
	deps.spawnEnvSnapshot = store.spawnEnvHealth
	deps.legacyScrubSnapshot = store.legacyScrubHealth
	deps.supervisorLinkConflicts = store.linkConflicts
}

// sidecarAuthorityLoops are the authority-side loop starters the sidecar
// arms after the authority is constructed (a seam so the wiring is
// unit-testable; production uses sidecarAuthorityLoopStarters).
type sidecarAuthorityLoops struct {
	reseed    func(context.Context, *sessionstate.Authority, sessionstate.ReseedReason)
	watchdog  func(context.Context, string, *sessionstate.Authority, time.Duration)
	publisher func(context.Context, *sessionstate.Authority)
}

var sidecarAuthorityLoopStarters = sidecarAuthorityLoops{
	reseed: startStateAuthorityReseed,
	watchdog: func(ctx context.Context, ws string, a *sessionstate.Authority, d time.Duration) {
		go runSessionStateWatchdog(ctx, ws, a, d)
	},
	publisher: startBoardPresencePublisher,
}

// armSidecarAuthorityLoops mirrors single-container mode's pinned order
// (main.go: reseed → watchdog → presence publisher). 2026-12-28 P0: the
// opencode sidecar never started the board presence publisher, so after
// the 0.44.80 sidecar re-flip no opencode workspace published presence
// and the API watchdog froze every claim (channel down → stale_presence
// at +2h). The pi leg already starts its publisher inside
// wirePiSidecarAuthority (piPresencePublisherStart), so it is skipped
// here to avoid a second loop.
func armSidecarAuthorityLoops(ctx context.Context, a *sessionstate.Authority, piWorkspace bool, l sidecarAuthorityLoops) {
	if a == nil {
		return
	}
	l.reseed(ctx, a, sessionstate.ReseedReasonBoot)
	// #1311: sidecar mode previously ran NO watchdog — no stall
	// detection, no metric refresh, and (with the convergence pass)
	// no L4/L5 cadence. Same loop, same cadence as single-container.
	l.watchdog(ctx, os.Getenv("WORKSPACE_ID"), a, sessionstate.ReconcileCadence)
	if !piWorkspace {
		l.publisher(ctx, a)
	}
}
