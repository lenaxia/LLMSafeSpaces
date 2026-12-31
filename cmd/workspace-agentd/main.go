// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	// Embedded tzdata: agentd runs in a FROM-scratch delivery image (no
	// /usr/share/zoneinfo); /v1/user-timezone and get_datetime must
	// resolve arbitrary IANA zones (PR #1389 review finding 1 — the
	// feature's correctness may not rest on undocumented base-image
	// inheritance).
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	_ "time/tzdata"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/redact"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/lenaxia/llmsafespaces/pkg/version"
)

var (
	// agentAddrAtomic holds the current opencode agent base URL.
	// Tests mutate it via setAgentAddr; production sets it once at
	// startup. atomic.Value gives data-race-free read/write so the
	// race detector doesn't flag concurrent test access.
	agentAddrAtomic atomic.Value
	listenAddr      = agentd.AgentdAddr
)

func init() {
	agentAddrAtomic.Store(fmt.Sprintf("http://localhost:%d", agentd.AgentPort))
}

// getAgentAddr returns the current opencode agent base URL.
func getAgentAddr() string {
	return agentAddrAtomic.Load().(string)
}

var log *zap.Logger

// buildVersion is the workspace-agentd build identifier surfaced via
// /v1/healthz. It reads from pkg/version — the single source of truth —
// which the image build stamps via -ldflags "-X
// github.com/lenaxia/llmsafespaces/pkg/version.Version=$VERSION". Un-stamped
// local builds report "unknown".
//
// This is the agentd build version, NOT opencode's version. See
// HealthzResponse.Version: pre-US-22.1, this field carried opencode's
// /global/health version (which conflated agentd liveness with opencode
// availability — see worklog 0096). Post-US-22.1, the field reports the
// agentd build identifier, which is meaningful for the kubelet probe's
// purpose: "is this agentd binary alive and serving HTTP?".
var buildVersion = version.Version

// buildCommit and buildTime carry the rest of the build identity
// (pkg/version). A bare Version string cannot distinguish a release tag
// from a devel hash build stamped with the same VERSION arg — incident
// 2026-08-15, where identifying the deployed code required binary
// disassembly. Resolved via accessor funcs (not direct var reads) so the
// buildinfo fallback in pkg/version runs.
var buildCommit = func() string { return version.Commit() }()
var buildTime = version.BuildTime

func main() {
	log = newLogger()
	defer func() { _ = log.Sync() }()

	// Subcommand dispatch. The materialize subcommand reads
	// /sandbox-cfg/secrets.json and applies it via pkg/agentd/secrets, then
	// exits. This replaces the legacy bash secret-loop in
	// runtimes/base/tools/entrypoints/entrypoint-common.sh and consolidates
	// secret materialization in a single, tested code path. See worklog
	// 0078 (Epic 17 G2/G20 remediation).
	// Design 0051 sidecar migration step 1: `init-fs` subcommand — the
	// uid-1000 PVC filesystem prep (dirs, hardened symlink farm,
	// password/admin-token installs, free-models copy) absorbed from the
	// runtime-image init containers into this digest-pinned artifact.
	if len(os.Args) > 1 && os.Args[1] == "init-fs" {
		os.Exit(runInitFSCommand(os.Args[2:], os.Stderr))
	}

	// Design 0051 US-1: same-uid supervisor mode. Same image, new role —
	// the Phase-2 sidecar split (US-2) keeps this entry point; it becomes
	// PID 1 of the workspace container and serves the Appendix-A control
	// socket on 127.0.0.1:4099. Supervisor scope invariant (0051 D1):
	// plumbing only.
	if len(os.Args) > 1 && os.Args[1] == "supervise-opencode" {
		os.Exit(runSuperviseOpencodeCommand(os.Args[2:]))
	}

	// pi second harness S2 (scoping §1.2-§1.4): the RPC-mode supervisor
	// driver — JSONL pipes + the §1.4 process-model policy, replacing
	// the opencodeServeCmd spawn for pi workspaces. Self-contained
	// plumbing (D1); harness SELECTION between this and the branch
	// above is S5's controller plumbing, never this dispatch.
	if len(os.Args) > 1 && os.Args[1] == "supervise-pi" {
		os.Exit(runSupervisePiCommand(os.Args[2:]))
	}

	// Design 0051 US-2: native-sidecar mode. The pod splits into the
	// sidecar (this branch: policy, credentials, muxes) and a
	// supervise-opencode PID 1 in the workspace container. Dispatch
	// order matters: --sidecar shares the flag-parsing tail below, so
	// it must exit before it.
	if len(os.Args) > 1 && os.Args[1] == "--sidecar" {
		os.Exit(runSidecarCommand(os.Args[2:]))
	}

	if len(os.Args) > 1 && os.Args[1] == "materialize" {
		os.Exit(runMaterializeCommand(os.Args[2:], os.Stdout, os.Stderr))
	}

	// Epic 35 US-35.2: bootstrap subcommand fetches decrypted secrets from
	// the API using a projected SA token. Runs before materialize in the
	// init container. Never blocks pod boot — degrades to empty on failure.
	if len(os.Args) > 1 && os.Args[1] == "bootstrap" {
		os.Exit(runBootstrapCommand(os.Args[2:], os.Stdout, os.Stderr))
	}

	// Design 0053 — platform overlay delivery: redact folds into
	// the agentd binary as a subcommand. The standalone cmd/redact
	// is deleted; the supervisor provides a /sandbox-runtime/bin/redact
	// PATH wrapper so the documented "some-command | redact" UX is
	// preserved with zero bytes of a second executable in the
	// trusted artifact.
	if len(os.Args) > 1 && os.Args[1] == "redact" {
		os.Exit(runRedactCommand(os.Args[2:]))
	}

	// Epic 72 US-72.6 (design 0058 §8): the legacy-key migration scrub —
	// removes pre-flip provider-key plaintext from the two platform-shaped
	// PVC residue surfaces (the design 0051 §3 boundary: nothing else).
	if len(os.Args) > 1 && os.Args[1] == "scrub-legacy-keys" {
		os.Exit(runScrubLegacyKeysCommand(os.Args[2:], os.Stdout, os.Stderr))
	}

	// Design 0053 S3: the pod execs this binary directly (the baked
	// entrypoint's verify_and_select_agentd is deleted). Same
	// fail-closed self-verify as supervise-opencode — exit 81 keeps the
	// controller's AgentdVerificationFailed detection contract. Runs
	// before ANY work; no-op when the overlay marker is unset (dev).
	// #1573: the exit is class-specific (81 tamper / 87 config / 88
	// baked refusal) — never a process-group signal.
	if err := runSupervisorSelfVerify("/proc/self/exe"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		_ = os.WriteFile("/dev/termination-log", []byte(err.Error()), 0o644) //nolint:gosec // best-effort, mirrors runSuperviseOpencodeCommand
		os.Exit(verifyExitCode(err))
	}

	supervise := len(os.Args) > 1 && os.Args[1] == "--supervise"

	// #904: agentd is the container's PID 1 (or a subreaper when run
	// under another init), so orphaned descendants reparent here. The
	// reaper loop is started with the other background loops; this
	// prctl only widens the reparenting set when PID 1 is not us.
	if supervise {
		_ = becomeSubreaper()
	}

	rootCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	bgCtx, bgCancel := context.WithCancel(rootCtx)
	var bgWg sync.WaitGroup
	// The PVC-backed Go build cache's size bound (gocache_trim.go).
	// Single-container mode carries GOCACHE; the sidecar does not, so
	// there this returns at once (the supervisor runs it instead).
	go runGoCacheTrimmer(bgCtx)

	// #1747 round 3: the resource-pressure reporter — samples this
	// pod's CPU/memory/disk (static thresholds + hysteresis) and pushes
	// over the seam; the engine stops claiming into a pressured
	// workspace. Best-effort throughout (the TTL heals silence).
	bgWg.Add(1)
	go func() {
		defer bgWg.Done()
		boardPressureLoop(bgCtx, slog.New(slog.NewJSONHandler(os.Stderr, nil)), 30*time.Second)
	}()

	password := readAgentPassword()
	bootAgentPassword = password
	client := &OpenCodeClient{password: password, client: &http.Client{Timeout: 5 * time.Second}}

	// #2238 production wiring: the ONE boot-time server-generation
	// resolution. The client is constructed BEFORE the supervisor's
	// child answers, so the pin lands from this bounded /api/info
	// body-read (opencode answers /api/info before its DB routes leave
	// the 503 window) — every generation-dispatching arm on this client
	// and every later seam construction (the process latch) converges
	// on it. Without this, the dual-stack arms take V1 routes against
	// the 2.4.5-pinned binary (the #2238 review's critical finding).
	// A V1 mis-latch flipped to 2.x re-runs the 2.x-only boot credential
	// sweep (#2540) — the boot sweep it skipped gave up NotV2.
	go resolveServerGeneration(bgCtx, client, log, credentialSweepOnGenerationFlip(bgCtx, os.Getenv, password, log))

	// #887 D5.2: refuse to boot without an admin-mux credential (unset
	// historically DISABLED the bearer gate — fail open). D5.1 TOCTOU
	// note: resolved ONCE here; mux wrap + health probe read this value.
	bootAdminToken, bootErr := resolveAdminTokenForBoot()
	if bootErr != nil {
		log.Error("FATAL: admin token required — refusing to start with an un-gated admin mux", zap.Error(bootErr))
		os.Exit(1)
	}

	// US-44.7: surface the reason for the previous opencode restart
	// (if any) and consume the one-shot marker before starting the
	// supervisor. No-op when no marker is present (clean boot).
	// #2420 item 6: the pending-turn hint is read BEFORE the one-shot
	// consumption deletes the file — the hint rides the same marker
	// (written at the refresh's DECISION time) and anchors the boot
	// replay's marker arm; the consumption contract (read → log →
	// delete, one-shot) is untouched.
	bootPendingTurnHint, bootHasPendingTurn := readBootPendingTurnHint(
		markerPathFromEnv(), log.Core(), isStaleRestartReason)
	logRestartReason(markerPathFromEnv(), log.Core())

	// Epic 68 US-68.1: boot scrub — uploads interrupted by a crash leave
	// .tmp residue; the atomic-or-absent contract (D3) removes them once
	// at startup. Best-effort: a failed scrub never blocks boot.
	scrubUploadsAtBoot(log, uploadsPathFromEnv())

	// Design 0053 S2: install the redact PATH wrapper before any opencode
	// spawn can inherit the child env. Best-effort (see redact_wrapper.go);
	// unreachable for the subcommands dispatched above and for --sidecar
	// (which exits earlier — the wrapper belongs to uid-1000 space, not
	// the sidecar container's mounts).
	ensureRedactWrapper(log)

	// #1300 boot layers (topology-shared with supervise-opencode):
	// quarantine malformed XDG user configs, install the registry
	// symlink, normalize auth-store ownership — all before the first
	// opencode spawn. Best-effort, loud on failure.
	ensureOpencodeBootLayers(log)

	// Stamp the platform blocks (built-in MCP server, admin prompt,
	// allowed dirs) onto the harness's config surface BEFORE the agent
	// starts, so its first read sees the completed config regardless of
	// which conditional write paths later skip. See boot_config.go.
	// US-4b: all three store coordinates honor the LLMSAFESPACES_*_PATH
	// env overrides (sidecar-mode relocations); unset → the consts,
	// byte-identical single-container behavior.
	// #2167: the construction is harness-keyed at the ONE selection
	// point (boot_harness.go) — opencode stamps agent-config.json; a
	// pi workspace would stamp the pi agent dir (single-container pi is
	// not a shippable topology today — the controller requires the
	// sidecar for pi — but the seam routes it identically anyway).
	// #2222 gap 1: an unknown harness value is the hard entry
	// failure — the process refuses to serve (kubelet surfaces
	// CrashLoopBackOff with the typed reason in the log), never the
	// opencode-shaped stamp against a harness this build does not
	// know.
	agentConfigWriter, harnessErr := newRuntimeBootConfigWriter(os.Getenv, password)
	if harnessErr != nil {
		log.Error("FATAL: unknown harness — refusing to serve (fail-closed)", zap.Error(harnessErr))
		_ = os.WriteFile("/dev/termination-log", []byte(harnessErr.Error()), 0o644) //nolint:gosec // best-effort, mirrors runSupervisorSelfVerify
		os.Exit(1)
	}

	// The tracker must exist before the supervisor starts: its
	// generation-change hook (design 0050 D2) clears orphaned busy flags
	// at every child start.
	sseTracker := newSessionStatusTracker()

	// Epic 69 US-69.2: the session-state authority. S1 shadow — additive
	// machinery only; a non-bootable durable cursor degrades loudly
	// (sessionstate_wiring.go). The authority receives every raw SSE
	// payload, owns seq + reseed + the authenticated ABI surface on the
	// user mux.
	controlPlanePassword, _ := readSidecarControlPlanePasswordFromEnv()
	stateAuthority := newStateAuthority(client, password, controlPlanePassword)
	if stateAuthority != nil {
		sseTracker.onRawEvent = stateAuthority.Ingest
	}

	// #1732 leg A2: the turn-resume supervisor — roll-classified loss
	// (assistant finish "unknown", no session.error) fires ONE bounded
	// re-prompt; user aborts (MessageAbortedError) never resume. The
	// kill-switch exists for a loud rollback if the classification ever
	// misfires in production (AGENTD_TURN_AUTO_RESUME=0).
	// #2420 item 6: the supervisor is held so the boot-time sweep
	// (below) shares the SAME budget ledger and kill-switch — a boot
	// replay is a resume in the ONE-bounded contract's books.
	turnResumeSup := newTurnResumeSupervisor(client)
	if stateAuthority != nil {
		// TurnLifecycle.tla A1: a turn that ended awaiting the user's
		// input is resumed by the answer, never by the blind auto-resume.
		turnResumeSup.awaitingInput = stateAuthority.HasDurableAsk
		// tsk-spatial-coach-picnics: a user Stop holds auto-resume off.
		turnResumeSup.userStopHold = func(sid string) bool { return stateAuthority.UserStopHold(sid, "opencode") }
	}
	if os.Getenv("AGENTD_TURN_AUTO_RESUME") != "0" {
		sseTracker.onTurnEvent = turnResumeSup.Observe
	}

	// Hoisted before the supervisor: the generation hook (every child
	// start) re-arms the health cache's unhealthy-episode clock (#1632
	// r1) — the cache must be the SAME instance deps serves. The env
	// knob (#1639 r4) is resolved once here (floor-clamped; see
	// agentzSustainFromEnv).
	agentUnhealthyEpisodeSustain = agentzSustainFromEnv(os.Getenv)
	servingHealthCache := newHealthzCache()
	// #1760: the supervisor-restart log — watchdog fires (this process
	// runs the watchdog loop) plus the single-container crash observer.
	restartLog := newAgentRestartLog()
	// Hoisted ahead of its historical construction point (previously
	// built just before serverDeps, well after startBootTurnReplay had
	// already fired): the credential-readiness gate below needs a real
	// gateRecorder to record gateCredentialsVerified's reached-at
	// timing, and that gate must run BEFORE the boot replay, not after
	// it. One instance, reused for serverDeps.gr further down — no
	// second gateRecorder is constructed.
	startedAt := time.Now()
	gr := newGateRecorder(startedAt, agentdGateDurationSeconds, log)
	proc := startManagedProcess(bgCtx, supervise, sseTracker, stateAuthority, servingHealthCache, restartLog)

	// #2534 follow-up: remove any stale {"type":"key","key":""}
	// credential opencode's PVC-backed store kept across the restart
	// (boot_credential_sweep.go). Async and bounded — it waits for the
	// 2.x latch and the credential routes itself; the boot replay below
	// waits for it briefly so the first LLM call sees the clean store.
	bootCredentialSweepDone := startBootCredentialSweep(bgCtx, os.Getenv, password, log)
	if stateAuthority != nil {
		startStateAuthorityReseed(bgCtx, stateAuthority, sessionstate.ReseedReasonBoot)
		// US-69.12 + #1311: the convergence watchdog — store-evidence
		// ledger sweep + stall detection + metric refresh (seq stall,
		// ledger funnel, promotion stall; wake failures escalate via
		// alerts). Cadence: half the 30s lease-convergence bound.
		go runSessionStateWatchdog(bgCtx, os.Getenv("WORKSPACE_ID"), stateAuthority, sessionstate.ReconcileCadence)
		// Design 0073 lane 1: the presence publisher loop (flag-gated —
		// default ON since lane 4's flip; the sink was injected at
		// construction only when the flag resolved on, so a flag-off
		// boot starts nothing and publishes nothing, byte-identical to
		// pre-0073).
		startBoardPresencePublisher(bgCtx, stateAuthority)
	}

	// #2151 lane 7: the harness-store zombie repair — settles stuck-
	// running tool parts the live registry proves turnless, writing
	// terminal state back through the harness's own part-update API.
	// Store-side (no projection dependency): boot pass, every harness
	// generation boundary, and the interval wake. Order note: after the
	// authority arms (publisher → watchdog → sweep, the merge
	// adjudication's pinned order) — async starts, semantically inert,
	// kept for the wiring convention. Harness-gated (review r3, the pi
	// topology gap): opencode-store machinery only — the entry guard is
	// the belt under this call-site gate.
	if harnessZombieSweepArmed(os.Getenv) {
		startHarnessZombieSweeper(bgCtx, client)
	}

	// 2026-12-24: close the credential-resolution race confirmed live
	// on a real workspace pod (AI.Error.Authentication: Missing auth
	// credential, opencode's SessionRunner.drain, exactly coincident
	// with the boot replay's "turn auto-resume fired" line) — wait for
	// agentd's OWN AWS SDK credential chain to resolve before firing
	// opencode's first-ever LLM call. See credential_readiness.go for
	// why providers_connected cannot stand in for this. Bounded
	// (credentialReadinessTimeout); never blocks boot indefinitely.
	waitForCredentialsVerified(bgCtx, nil, gr, credentialReadinessGetenv)

	// 2026-12-24: close the SECOND race the same incident exposed —
	// sseTracker.subscribe (server.go) runs as an independent
	// background goroutine with its own 2s-30s reconnect backoff,
	// started roughly concurrently with opencode's own process launch.
	// If the boot replay's resumed turn fails BEFORE that goroutine's
	// first successful SSE connection, the resulting
	// session.execution.failed event is emitted and lost: nothing is
	// subscribed yet to receive it, and turnResumeSup.Observe (the
	// SAME event-driven self-heal that already re-fires correctly on
	// this exact outcome at steady-state runtime, turn_resume.go:330)
	// never sees it. Waiting here means the boot replay's own failure,
	// if the credential gate above still missed the race, is at least
	// visible to the self-heal path that already exists — this is the
	// cheap, bounded half of the fix; the gate above is the real one.
	sseConnectCtx, sseConnectCancel := context.WithTimeout(bgCtx, sseBootConnectTimeout)
	if err := sseTracker.WaitConnected(sseConnectCtx); err != nil {
		log.Warn("boot sequence: SSE subscriber did not connect within the bound — firing the boot replay anyway (never block boot indefinitely); a resumed turn's failure event may be missed by the self-heal path",
			zap.Error(err))
	}
	sseConnectCancel()

	// #2420 item 6 (design 0080 §6.2): the boot-time resume-replay —
	// the ONE pass that re-drives a cut-interrupted turn through the
	// #1732-A2 seam. Async off the boot path, bounded (the harness wait
	// gives up loudly); the shared supervisor keeps the budget ledger
	// common with the runtime classification.
	waitBootCredentialSweep(bgCtx, bootCredentialSweepDone, bootCredentialSweepReplayWait)
	startBootTurnReplay(bgCtx, client, bootPendingTurnHint, bootHasPendingTurn, turnResumeSup)

	// Session idle-subscriptions v1 (design/0071): the fully-wired
	// notifier — a sibling consumer of the authority's ordered frame
	// stream (the same seam the API usagestream consumer dials), the
	// durable registry, the ListSessions lineage facts, and the detached
	// seam-POST deliverer — swapped into the MCP subscription surface
	// (setSessionNotifier) and run on the background context. Shutdown:
	// runShutdown's bgCancel stops the consumer + facts ticker and joins
	// them on bgWg; in-flight deliveries detach (context.WithoutCancel,
	// §4.5) so a wake-up whose intent is durable survives the cancel.
	// Workspace event bus (design 0072): when AGENTD_EVENTBUS_ADDR
	// configures a Redis, the notifier's settle leg switches from the
	// direct per-subscriber fan-out to publish-once + the notifier
	// consumer group (same suppression/rate/compose; consumer-group
	// ack/pending is the at-least-once engine), and the lease
	// consumer group stands ready for the API nudge ladder's
	// publishes. Unset (default) or unreachable → nil bus → the v1
	// point-to-point delivery layer runs verbatim.
	workspaceBus := eventbusFromEnv(os.Getenv, log)
	notifier := wireSessionNotifier(sessionNotifierWiring{
		Authority: stateAuthority,
		Password:  password,
		Bus:       workspaceBus,
		Logger:    log,
	})
	runEventbusConsumers(bgCtx, &bgWg, workspaceBus, notifier, password, log)
	startSessionNotifierLoops(bgCtx, &bgWg, notifier)

	// startedAt and gr are the instances hoisted above, before
	// startManagedProcess — reused here, not re-constructed, so
	// gateOpencodeUp/gateCredentialsVerified/gateProvidersConnected/
	// gateReadyzFirst200 all share one boot-relative clock and one
	// reached-set.
	var ledgerInFlight func() int64
	if stateAuthority != nil {
		ledgerInFlight = stateAuthority.InFlightDeliveries
	}
	deps := serverDeps{
		client:             client,
		cache:              &providerCache{},
		sseTracker:         sseTracker,
		stateAuthority:     stateAuthority,
		ledgerInFlight:     ledgerInFlight,
		pressureMonitor:    newMemoryPressureMonitor(),
		healthCache:        servingHealthCache,
		gr:                 gr,
		proc:               proc,
		password:           password,
		resolvedAdminToken: bootAdminToken,
		startedAt:          startedAt,
		agentConfigWriter:  agentConfigWriter,
		pendingApply:       newPendingApplyTracker(),
		interrupter:        newSessionInterrupter(password),
		restartLog:         restartLog,
	}

	// #1601: in-process disk recovery — this process (PID 1 of the
	// workspace container, uid 1000) holds the full RW PVC view. A bad
	// compiled-in manifest is a boot failure, never a per-request
	// refusal (fail-loud doctrine).
	diskRecover, err := newDiskRecoverEngine()
	if err != nil {
		log.Fatal("disk recovery engine boot failed", zap.Error(err))
	}
	deps.diskRecover = diskRecover

	// #1808: in-process fs audit — same RW-PVC-view reasoning as the
	// disk-recovery engine above (single-container mode; sidecar mode
	// wires the control-socket forwarder instead, see
	// supervise_opencode.go).
	deps.fsAudit = newFsAuditEngine()
	// tsk-rainy-gondola-exhales: in-process opencode storage engine.
	deps.ocStorage = localOpencodeStorage()

	// US-72.4 (design 0058 §4.5/§4.8): relay-only liveness over the
	// batch's token-emitted providers. The monitor scans the durable
	// batch file (relayed entries carry relay metadata), honors token
	// expiry locally, probes the router's credential path, and degrades
	// loudly + re-arms on outage — never a crashloop. Flag-off pods
	// observe no relay entries: the loop idles at one file rescan per
	// tick, zero HTTP.
	// US-72.6 (design 0058 §8): the one-time legacy-key scrub. Run
	// 36135708380 (the sweep's first real execution): the #1537
	// first-Present hook is dead exactly when the migration must run —
	// design 0061 M2's migration-mode fail-open fallback delivers a RAW
	// batch on any boot where controller staging has not converged, and
	// on those boots the batch carries no relay-fronted entries, so the
	// monitor never evaluates Present=true and the hook never fires
	// (LegacyKeysScrubbed stuck at the stale boot mirror while the
	// residue survives). The scrub now fires UNCONDITIONALLY at boot;
	// the first-Present hook stays wired as belt-and-braces (the
	// tracker's sync.Once collapses whichever fires first). Safe on
	// every posture: the scrub strips key material only from legacy
	// platform-shaped residue files, never the live delivery surfaces.
	// The report lands on healthz (/v1/healthz, the surface the
	// controller polls) for the LegacyKeysScrubbed mirror.
	legacyScrub := legacyScrubBootWiring("/workspace")
	relayLiveness := newRelayLivenessMonitorWithHook(bootstrapSecretsOutFromEnv(), nil, legacyScrub.runOnce)
	deps.relayLiveness = relayLiveness
	deps.legacyScrub = legacyScrub
	startRelayLiveness(bgCtx, &bgWg, relayLiveness, relayLivenessConfig{})

	// Nil guard: bare `workspace-agentd` (server-only, no --supervise)
	// runs without a managed process — every deps.proc consumer already
	// tolerates nil (server.go typed-nil guards, maybeStartRelayInjector);
	// this assignment was the one unconditional deref and panicked.
	if proc != nil {
		proc.adminToken = bootAdminToken
	}

	startBackgroundLoops(bgCtx, &bgWg, deps)
	// bgCtx (not rootCtx): the session-aware deferred restart must be
	// canceled by runShutdown's bgCancel so bgWg drains within its 5s wait —
	// same context discipline as the credential-reload path (secrets.go).
	maybeStartRelayInjector(rootCtx, bgCtx, &bgWg, deps)

	// #1300 layer 3, UNCONDITIONAL (r3 review: starting this inside
	// maybeStartRelayInjector left it dead code in the chart-default
	// posture — relay disabled + sidecar disabled — where a mid-life
	// llm-provider reload rewrote agent-config and PUT auth with no
	// restart, freezing the V2 registry until pod recreation; the
	// exact #1300 class). Session-aware restart (in-flight turns
	// defer); nil-proc guard mirrors the injector's.
	if deps.proc != nil {
		liveSessions := liveSessionsLister(deps)
		go watchAgentConfigForChanges(bgCtx, effectiveAgentConfigPath(), log,
			relayKillFunc(bgCtx, &bgWg, deps.proc, deps.sseTracker, liveSessions, deps.interrupter))
	}

	// #2045: the prompt-path admission canary's fire trigger — wedge
	// suspects (≥3 admission timeouts on one session in 10 minutes)
	// request a supervised restart through the SAME session-aware
	// decision seam as the credential/relay/config classes. Installed
	// after the deps exist; the canary itself (pkgAdmissionWatch) has
	// been counting since boot — send-path failures before this point
	// land in observability-only mode (metrics, no restart).
	if deps.proc != nil {
		installAdmissionWatchRestart(bgCtx, &bgWg, deps.proc, deps.sseTracker, liveSessionsLister(deps), deps.interrupter, restartLog)
	}

	adminSrv, userSrv, srvErr := wireHTTPServers(bgCtx, &bgWg, deps)

	select {
	case <-rootCtx.Done():
		log.Info("workspace-agentd received shutdown signal")
	case err := <-srvErr:
		log.Error("workspace-agentd server error", zap.Error(err))
	}

	runShutdown(adminSrv, userSrv, bgCancel, &bgWg, proc)
	log.Info("workspace-agentd shutdown complete")
}

func newLogger() *zap.Logger {
	l, err := zap.NewProduction()
	if err != nil {
		return zap.NewNop()
	}
	return l
}

func readAgentPassword() string {
	pw, err := readAgentPasswordFromPath(agentd.PasswordPath)
	if err != nil {
		// G46: a missing or unreadable password file leaves the
		// workspace silently non-functional — opencode starts without
		// auth and the proxy's basic-auth header comparison fails for
		// every request. Pre-fix this was a Warn and continue, which
		// made the failure invisible in logs. Error + non-zero exit
		// surfaces it as a pod-level CrashLoopBackOff, which is the
		// correct signal — the workspace cannot recover without
		// operator intervention (recreate the workspace, or fix the
		// Secret mount).
		log.Error("FATAL: failed to read password file — workspace cannot start safely",
			zap.String("path", agentd.PasswordPath), zap.Error(err))
		os.Exit(1)
	}
	return pw
}

// readAgentPasswordFromPath reads and trims the password from the given
// path. Extracted from readAgentPassword for testability — the caller
// handles the fatal exit so the test can verify the error return
// without subprocess execution.
func readAgentPasswordFromPath(path string) (string, error) {
	pw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	trimmed := strings.TrimSpace(string(pw))
	if trimmed == "" {
		// #887 D5.3: a readable-but-empty password would arm the
		// guessable Basic credential "b3BlbmNvZGU6" on every gated
		// user-mux endpoint. Fail boot instead (same class as G46).
		return "", fmt.Errorf("password file %s is empty", path)
	}
	return trimmed, nil
}

// runRedactCommand implements the `redact` subcommand (design 0053).
// Folds cmd/redact into the agentd binary; the standalone cmd/redact
// is deleted. Reads stdin, applies the redact pattern set from
// --config (default /sandbox-cfg/redact-patterns.json), writes to
// stdout. Exit 1 on any failure.
func runRedactCommand(args []string) int {
	log = newLogger()
	defer func() { _ = log.Sync() }()

	fs := flag.NewFlagSet("redact", flag.ExitOnError)
	configPath := fs.String("config", "/sandbox-cfg/redact-patterns.json", "path to extra patterns JSON file")
	if err := fs.Parse(args); err != nil {
		// ExitOnError already exits on parse failure; this is the
		// unreachable defensive return for errcheck/completeness.
		return 1
	}

	r, err := redact.NewRedactorFromFile(*configPath)
	if err != nil {
		log.Error("redact: failed to load patterns", zap.Error(err))
		return 1
	}

	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		log.Error("redact: failed to read stdin", zap.Error(err))
		return 1
	}

	result, err := r.Redact(string(input))
	if err != nil {
		log.Error("redact: failed", zap.Error(err))
		return 1
	}

	if _, err := fmt.Fprint(os.Stdout, result); err != nil {
		log.Error("redact: failed to write stdout", zap.Error(err))
		return 1
	}
	return 0
}

// startManagedProcess builds and starts the opencode supervisor when
// agentd is invoked with --supervise; returns nil otherwise. The
// tracker's generation hook is wired here so every child start (first
// boot and each restart/crash recovery) clears orphaned busy flags
// (design 0050 D2). Epic 69 US-69.2: a child start is ALSO the
// authoritative generation-change signal for the session-state authority
// (agentd is opencode's parent — design 0055 A9); the reseed runs async
// so the supervisor path never blocks on store reads.
//
// #1342: the generation-change reseed rides the RETRYING driver (same
// as boot) — opencode may not answer /session for seconds after a
// restart, and a one-shot reseed would leave the orphan sweep (S12's
// backstop) unfired until the NEXT generation. Retries are ctx-bounded
// (bgCtx — canceled at shutdown) and idempotent per attempt.
func startManagedProcess(bgCtx context.Context, supervise bool, sseTracker *sessionStatusTracker, authority *sessionstate.Authority, healthCache *healthzCache, restartLog *agentRestartLog) *managedProcess {
	if !supervise {
		return nil
	}
	proc := &managedProcess{}
	// tsk-rainy-gondola-exhales: the OFFLINE storage window between
	// children (see supervise_opencode.go's preSpawn twin).
	proc.preSpawn = opencodeStoragePreSpawn
	// #1760: single-container crash attribution rides the supervisor
	// loop's crash classification (reason crash/oom, empty verdict —
	// same decision point the restart-reason marker writes). The
	// supervise-opencode process (sidecar mode) wires the SAME hook into
	// its adapter instead (#1776): the sidecar's status poller carries
	// the attribution across the control socket into the sidecar's log.
	if restartLog != nil {
		proc.restartObserver = func(reason string) {
			restartLog.record(reason, "", "", time.Now())
		}
	}
	// The generation boundary now carries three consumers (tracker D2
	// reset, authority reseed, and #1632 r1's episode re-arm) — wire it
	// unconditionally; each consumer is nil-guarded.
	proc.onChildStarted = func() {
		presenceGeneration.childStarted(time.Now())
		if sseTracker != nil {
			sseTracker.onOpencodeGenerationStart()
		}
		if authority != nil {
			go startStateAuthorityReseed(bgCtx, authority, sessionstate.ReseedReasonGenerationChange)
		}
		if healthCache != nil {
			healthCache.noteAgentGeneration()
		}
		// #2151 lane 7: a harness restart is when store zombies are
		// born — request a zombie sweep for the new generation
		// (harness-gated, review r3: inert on a pi pod).
		if harnessZombieSweepArmed(os.Getenv) {
			triggerHarnessZombieSweep()
		}
	}
	proc.start()
	return proc
}

// maybeStartRelayInjector launches the Epic 42 Phase-2 relay injection
// when INFERENCE_RELAY_BASEURL is set and the opencode supervisor is
// running. After opencode is healthy, fetch the live free model list
// and rewrite the config to use the self-hosted relay fleet. The boot
// window runs once; on terminal fetch failure the attempt re-arms on
// the generalized bounded-backoff loop for the pod's lifetime (#910) —
// gated on no busy sessions and no outstanding deferred restart, with
// the HasRelay() short-circuit re-checked every cycle. Skipped
// permanently if the user has a personal opencode API key (paying Zen
// subscriber).
func maybeStartRelayInjector(rootCtx, bgCtx context.Context, bgWg *sync.WaitGroup, deps serverDeps) {
	relayURL := os.Getenv("INFERENCE_RELAY_BASEURL")
	if relayURL == "" || deps.proc == nil {
		return
	}
	xdgData := os.Getenv("XDG_DATA_HOME")
	homeDir, _ := os.UserHomeDir()
	authJSONPath := filepath.Join(homeDir, ".local", "opencode", "auth.json")
	if xdgData != "" {
		authJSONPath = filepath.Join(xdgData, "opencode", "auth.json")
	}
	liveSessions := liveSessionsLister(deps)
	// #2167: the injector's model-list source, auth-update, and bypass
	// are harness-keyed at the ONE selection point (newRelayInjectorKit
	// — boot_harness.go): opencode probes its HTTP /provider; pi reads
	// the cluster-wide catalog file (never the opencode HTTP probe —
	// :4096 is the pi bridge on a pi pod and 404s opencode-shaped
	// calls). #2222 gap 1: an unknown harness refuses the kit (typed,
	// logged) and the injector never starts — the opencode probe is a
	// wrong-shape burn this seam no longer performs.
	kit, kitErr := newRelayInjectorKit(os.Getenv)
	if kitErr != nil {
		log.Error("relay injector: refusing to start on an unknown harness (fail-closed — no model-list probe)",
			zap.Error(kitErr))
		return
	}
	startRelayInjector(rootCtx, relayInjectorConfig{
		RelayURL:          relayURL,
		OpenCodeBaseURL:   getAgentAddr(),
		OpenCodePassword:  deps.password,
		AgentConfigPath:   agentConfigPathFromEnv(),
		AuthJSONPath:      authJSONPath,
		AgentConfigWriter: deps.agentConfigWriter,
		FetchFreeModels:   kit.FetchFreeModels,
		UpdateAuth:        kit.UpdateAuth,
		SkipRelayReport:   kit.SkipRelayReport,
		HealthCheck:       func() bool { snap := deps.healthCache.Snapshot(); return snap.Initialized && snap.Healthy },
		KillOpenCode:      relayKillWithMarker(relayKillFunc(bgCtx, bgWg, deps.proc, deps.sseTracker, liveSessions, deps.interrupter)),
		// #910 gates: no re-arm attempt while any session is busy (the
		// existing tracker oracle — the same busyness source the restart
		// deferral trusts) or while a deferred restart is outstanding
		// (never stack a restart behind a deferred kill).
		Busy:            func() bool { return trackerHasBusyOrUnknown(deps.sseTracker) },
		RestartDeferred: anyRestartDeferred,
	})
}

// liveSessionsLister returns the opencode /session probe used to prune stale
// busy entries from the session tracker. Shared shape with the closure in
// wireHTTPServers (server.go); kept as a function so both sites stay in sync.
func liveSessionsLister(deps serverDeps) sessionLister {
	return func(ctx context.Context) []string {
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
}

// relayKillFunc builds the shared session-aware opencode-restart trigger.
//
// Session-aware kill (US-44.2 semantics): a direct proc.restart() here killed
// any session waiting on a pending question/permission — the in-memory input
// queue dies with the process while SQLite keeps toolState:"running",
// permanently sticking the session. The restart is routed through the same
// deferral the credential-reload path uses: restart now if no session is
// busy, else poll until idle (unbounded while sessions progress; the
// interrupt-first force path fires when every busy session is stalled —
// #1342). No pending-apply surfacing: a relay restart is not a credential
// apply.
//
// This closure is SHARED by two restart classes and carries NO class marker
// of its own: the single-container XDG config watcher's restartNow (below,
// #1300) and the relay injector's KillOpenCode (via relayKillWithMarker,
// #1801). Each class writes its own restart-reason marker at ITS decision
// site (xdg_config_layer.go writes credential_reload before restartNow; the
// injector's wrapper writes relay_injector) — a write here would clobber the
// other class's marker (#1803 review finding 1).
func relayKillFunc(bgCtx context.Context, bgWg *sync.WaitGroup, proc restartableProcess, tracker *sessionStatusTracker, lister sessionLister, interrupter sessionInterrupter) func() {
	if proc == nil {
		return func() {}
	}
	return func() {
		makeSessionAwareRestartDecision(bgCtx, proc, tracker, restartDecisionConfig{
			PollInterval: restartIdleCheckInterval,
			StallBound:   restartStallBound,
			GraceWindow:  defaultInterruptGrace,
			Lister:       lister,
			Interrupter:  interrupter,
			BgWg:         bgWg,
		}) //nolint:contextcheck // bgCtx is the agentd background lifecycle context — the deferred goroutine must outlive the relay injector and be canceled at shutdown
	}
}

// relayKillWithMarker wraps the relay injector's kill with the relay class's
// restart-reason marker write (#1801): the injector is the class's decision
// site, so it owns the write — every restart class writes at its own decision
// site. The write is DECISION-TIME per the accepted M3 semantics
// (restart_reason.go): a deferred restart that never fires (pod death cancels
// it) leaves a stale-at-boot marker — the same trade-off the credential-apply
// and config-watcher classes already make. The marker is observability, never
// a gate: a failed write counts and the restart proceeds.
func relayKillWithMarker(kill func()) func() {
	return func() {
		if err := writeRestartReasonMarker(markerPathFromEnv(), RestartReasonRelayInjector, nil); err != nil {
			log.Error("failed to write restart-reason marker", zap.Error(err))
			pkgOpsMetrics.RecordMarkerWriteFailure(workspaceIDFromEnv(), RestartReasonRelayInjector)
		} else {
			logRestartReasonAtWrite(RestartReasonRelayInjector, nil, log.Core())
		}
		pkgOpsMetrics.RecordRestart(workspaceIDFromEnv(), RestartReasonRelayInjector)
		kill()
	}
}

// runShutdown gracefully stops both HTTP servers, cancels the
// background context, waits (up to 5s) for background goroutines —
// including the short-id warm worker registered on bgWg — to exit, then
// stops the opencode supervisor.
func runShutdown(adminSrv, userSrv *http.Server, bgCancel context.CancelFunc, bgWg *sync.WaitGroup, proc *managedProcess) {
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer shutdownCancel()

	var srvWg sync.WaitGroup
	srvWg.Add(2)
	go func() {
		defer srvWg.Done()
		if err := adminSrv.Shutdown(shutdownCtx); err != nil {
			log.Warn("workspace-agentd admin server shutdown error", zap.Error(err))
		}
	}()
	go func() {
		defer srvWg.Done()
		if err := userSrv.Shutdown(shutdownCtx); err != nil {
			log.Warn("workspace-agentd user server shutdown error", zap.Error(err))
		}
	}()
	srvWg.Wait()

	bgCancel()

	bgWaitDone := make(chan struct{})
	go func() {
		bgWg.Wait()
		close(bgWaitDone)
	}()
	select {
	case <-bgWaitDone:
	case <-time.After(5 * time.Second):
		log.Warn("workspace-agentd background goroutines did not exit within 5s")
	}

	if proc != nil {
		proc.stop()
	}

	// #2061/#2064 story 1: release the board turn-end advance ledger's
	// shared-tail append handle before the #1808 flush below syncs the
	// volume (nil-safe: constructing-if-never-used opens and closes
	// harmlessly; post-close stamps degrade to memory by design).
	boardAdvanceLedgerInst().close()

	// #1808 H1 belt: flush dirty pages (user tooling's buffered writes
	// included) as the last act of agentd's shutdown — while the volume
	// is still mounted and this process still controls the window. This
	// runs in BOTH agentd modes (single-container and sidecar; sync() is
	// system-wide); the sidecar-mode supervisor runs the same belt at
	// its own exit (supervise_opencode.go). Bounded; see
	// shutdown_sync.go.
	flushWorkspaceWritesLogged()
}

// --- session idle-subscriptions v1 (design/0071): production wiring ---------

// notifyFactsRefreshInterval is the lineage-facts refresher cadence
// (§4.6): ParentID lives only on the opencode session list, so the
// subtask set — and the §4.1 lazy prune — ride one bounded pull per
// minute (the ops-metrics ticker's cadence class; lineage changes are
// rare next to the tracker's own list refreshes).
const notifyFactsRefreshInterval = 60 * time.Second

// sessionNotifierWiring carries the main-wiring inputs for the session
// notifier. StorePath "" selects the production registry file
// (/platform/session-subscriptions.json — the PVC-backed platform/ dir,
// the seq cursor's storage class; owner ruling 2026-11-14); tests point
// it at a temp file to exercise the restart/reload semantics
// hermetically.
type sessionNotifierWiring struct {
	Authority *sessionstate.Authority
	Password  string
	StorePath string
	// Bus (design 0072): optional eventbus producer seam; nil keeps
	// the v1 direct delivery leg (the default when
	// AGENTD_EVENTBUS_ADDR is unset or unreachable).
	Bus    settlePublisher
	Logger *zap.Logger
}

// wireSessionNotifier constructs the production subscription engine
// (design/0071 §4) and swaps it into the MCP surface
// (setSessionNotifier — the mcp_tools.go init() default carries only
// the store + facts, so edges registered before this point stay
// durable and simply start firing once the consumer runs):
//
//   - Stream/Snapshot: the authority's ordered frame stream + state
//     projection — every state-changing path (harness folds, the #1722
//     evidence settles, lease rederives) crosses fanout, so one
//     consumer sees every busy→idle transition regardless of origin.
//     A nil authority (degraded boot) wires no stream: Run returns
//     immediately, the MCP surface + boot outbox drain still work.
//   - Deliver: the seam client factory (seamClientWithPassword — the
//     loopback client, resolved per call so agent-addr generation
//     changes ride through) carrying the detached V1 POST vehicle.
//   - Facts/FactsPull: the ListSessions-backed lineage snapshot plus
//     its refresher — the only surface carrying ParentID.
//   - Debounce: AGENTD_NOTIFY_DEBOUNCE (ruling 3; Go duration string,
//     malformed → warn + the 5s default).
//   - Phrase resolution (log bodies, did-you-mean, send-target
//     canonicalization) rides the process-wide short-id replica
//     (session_shortids.go) — currentSessionShortIDs, warmed by its
//     own boot pull and on-miss worker.
func wireSessionNotifier(w sessionNotifierWiring) *sessionNotifier {
	logger := w.Logger
	if logger == nil {
		logger = zap.NewNop()
	}
	seam := func() agent.SeamClient { return seamClientWithPassword(w.Password) }
	cfg := sessionNotifierConfig{
		Store:     newSessionSubscriptionStore(w.StorePath),
		Facts:     newHarnessSessionFacts(),
		FactsPull: func(ctx context.Context) ([]session.Session, error) { return pullHarnessSessionList(ctx, seam()) },
		Debounce:  notifyDebounceFromEnv(os.Getenv, logger),
		Deliver:   newSeamSettleDeliverer(seam, nil, logger),
		Bus:       w.Bus,
		Logger:    logger,
	}
	if w.Authority != nil {
		cfg.Stream = w.Authority.Stream
		cfg.Snapshot = w.Authority.State
	}
	n := newSessionNotifier(cfg)
	setSessionNotifier(n)
	return n
}

// startSessionNotifierLoops runs the engine's lifecycle on the
// background context, every goroutine joined on wg (clean shutdown via
// the caller's cancel): the consumer loop (Run — the single tracker
// mutator, resubscribing after slow-consumer drops), then the boot leg
// — harness-gated outbox drain (ruling 4's retry-ONCE, sequenced after
// the first successful session-list pull: the boot-reseed discipline,
// never spending the one retry on a harness that is not up yet) and
// the lineage-facts ticker. The drain is preceded by the boot-time
// missed-settle reconciliation (ReconcileMissedSettles — the in-flight-
// at-kill window): it enqueues fresh intents whose failed deliveries
// then ride the immediately-following RetryOutbox retry-once, in the
// same boot.
func startSessionNotifierLoops(ctx context.Context, wg *sync.WaitGroup, n *sessionNotifier) {
	if n == nil {
		return
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		n.Run(ctx)
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		notifyWaitForHarness(ctx, n)
		n.ReconcileMissedSettles(ctx)
		n.RetryOutbox(ctx)
		ticker := time.NewTicker(notifyFactsRefreshInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				n.RefreshFacts(ctx)
			}
		}
	}()
}

// notifyWaitForHarness blocks until the lineage pull answers once (the
// startStateAuthorityReseed ladder's cadence: 500ms doubling to 15s) or
// ctx ends. The successful pull is folded through RefreshFacts so the
// subtask set + lazy prune see the same list the drain's deliveries
// address.
func notifyWaitForHarness(ctx context.Context, n *sessionNotifier) {
	if n == nil || n.cfg.FactsPull == nil {
		return
	}
	backoff := 500 * time.Millisecond
	const maxBackoff = 15 * time.Second
	for ctx.Err() == nil {
		if _, err := n.cfg.FactsPull(ctx); err == nil {
			n.RefreshFacts(ctx)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff*2 > maxBackoff {
			backoff = maxBackoff
		} else {
			backoff *= 2
		}
	}
}
