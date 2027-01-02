// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_supervisor.go — the `supervise-pi` subcommand: the in-pod
// supervisor driver for the pi second harness (story S2; scoping
// report §1.2-§1.4, §2.3 item 4). Where supervise-opencode spawns ONE
// multi-session HTTP server, supervise-pi owns the §1.4 process-model
// policy: zero or more `pi --mode rpc` children speaking JSONL on
// stdio, their event streams folded into the statusz parity surface.
//
// Scope for S2 (the recorded ruling, docs/operator/pi-supervisor.md):
// this process is self-contained plumbing — verify, spawn, pipes,
// health derivation, shutdown. The control socket and HTTP statusz
// wiring are opencode-shaped and land with S5's harness-selection
// plumbing; until then the parity surface is Snapshot(), consumed by
// tests here. Nothing else grows in this file.
//
// Health semantics (#1632 agentz contract, moved into the supervisor
// per scoping §1.3): the health loop polls get_state/get_session_stats
// on every live child (corroboration + the model/context facts the
// event stream does not carry) and restarts a child ONLY on mechanical
// wedge evidence (stdin not draining — the child stopped reading
// commands). Busy-age (OldestBusySeconds et al.) is SURFACED for
// upstream escalation, never auto-killed — the D6 rule: "the API
// escalates to the owner, never executes". A restart is a fresh
// generation: the busy episode dies with the dead child
// (piStateAggregator.GenerationStart), so the remedy is visible in the
// same snapshot that would have shown the wedge.
//
// Shutdown (rpc.md, commits #11752/#11812): stdin EOF disposes the
// runtime and WAITS FOR PENDING WORK (an in-flight turn) before
// exiting; "a stdin EOF or a single signal does not interrupt it; a
// second signal exits at once" — the first SIGTERM/SIGINT runs the
// graceful ladder per child (EOF → grace → SIGTERM → SIGKILL), a
// second signal collapses every ladder to immediate SIGKILL and exits.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/agentd/delivery"
)

const (
	envPiSessionDir    = "LLMSAFESPACES_PI_SESSION_DIR"
	envPiAgentDir      = agentd.EnvPiAgentDir
	envPiPolicy        = "LLMSAFESPACES_PI_POLICY"
	envPiPollInterval  = "LLMSAFESPACES_PI_POLL_INTERVAL_SECONDS"
	envPiShutdownGrace = "LLMSAFESPACES_PI_SHUTDOWN_GRACE_SECONDS"
	// envPiAttachOnBoot is the bring-up/test knob: comma-separated
	// session ids to Attach at boot (S5's HTTP surface replaces it as
	// the attach driver; the knob stays for cluster bring-up and the
	// exec-level suite).
	envPiAttachOnBoot = "LLMSAFESPACES_PI_ATTACH_ON_BOOT"
	// piSessionDirDefault sits on the workspace PVC (scoping §5.3) so
	// sessions survive container restart; the supervisor creates it.
	piSessionDirDefault = "/workspace/pi-sessions"

	// piAgentDirDefault hosts PI_CODING_AGENT_DIR state (settings,
	// models.json, mcp.json — S3's config writer populates it) on the
	// writable PVC tree, readOnlyRootFilesystem-safe.
	piAgentDirDefault = "/workspace/.local/pi"

	// piPolicyPerSession / piPolicySingle are the §1.4 policy switch's
	// two legal values (the interface lives in pi_policy.go).
	piPolicyPerSession = "per-session"
	piPolicySingle     = "single"

	piDefaultPollInterval  = 5 * time.Second
	piDefaultShutdownGrace = 15 * time.Second
)

// runSupervisePiCommand is the `workspace-agentd supervise-pi` entry
// point. It never returns normally; the exit code communicates failure.
func runSupervisePiCommand(_ []string) int {
	log := newLogger()
	defer func() { _ = log.Sync() }()

	// Fail-closed self-verify first — this is the same agentd binary
	// serving as PID 1; exit 81 keeps the controller's
	// AgentdVerificationFailed detection contract identical to
	// supervise-opencode's.
	if err := runSupervisorSelfVerify("/proc/self/exe"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		_ = writeTerminationLog(err.Error())
		return verifyExitCode(err)
	}

	// The pi overlay verify (exit 85/86 on tamper — pi_overlay.go).
	// No-op unless PI_IMAGE_VOLUME=1; the binary resolution below then
	// fails loudly for an unmounted tree (pi has no PATH-lookup legacy:
	// pins are mandatory, scoping §2.3).
	verifyPiOverlayAtBoot()

	// The 0.44.47 models incident's fix (#2348, the #2331
	// follow-up): the /pi-agent config links are OWNED by THIS
	// uid-1000 process. The kernel's fs.protected_symlinks rule — in
	// the emptyDir's world-writable STICKY /pi-agent, only the dir
	// owner (root) or the LINK's owner may follow a symlink — made
	// the uid-2000 sidecar's links permanently unreadable for the pi
	// children (models.json EACCES → get_available_models: [] → no
	// model dropdown, unresolvable default model). This boot step
	// runs BEFORE any child spawns and is LINKS-ONLY by design:
	// newPiConfigWriter constructs the pi writer whose supervisor-mode
	// store-ensure CREATES the links as this uid (the sidecar's
	// deferred store never did) — but NO Apply ever runs here, so the
	// uid-1000 side never writes the sidecar-owned render targets
	// (the target dir stays 0750: the credential-bearing targets are
	// replaceable by exactly one uid — the sidecar's; the supervisor's
	// stamp would only duplicate the sidecar's startup-probe-gated
	// render). The children that spawn below read their config
	// through links they are allowed to follow.
	piBootConflicts := ensurePiSupervisorConfigLinks()
	// tsk-gilded-harvest-notices: pi's npm package root moves onto the
	// PVC before any child can install into the agent-dir tmpfs.
	ensurePiAgentStateLinksFromEnv()
	// The conflicts ride the control socket's status seam (the
	// legacyScrubSnapshot pattern) to the sidecar's healthz mirror —
	// the supervisor's store is otherwise local to this boot step.
	supervisorLinkConflicts.Store(&piBootConflicts)

	// #2261 (design 0060 §4.3/§9.2 — supervise_opencode.go:98's
	// construction, verbatim): the uid-1000 destination scrub + the
	// upload_apply engine, ONE instance shared by the sweeper and the
	// control server. The engine is harness-neutral by design — env
	// for the staging dir and the destination path — so file uploads
	// work on pi sessions: the sidecar stages on the shared tmpfs and
	// forwards upload_apply over the control socket exactly as on an
	// opencode pod; before this the pi control socket answered the
	// "upload_apply engine unwired" error (the issue's reproduction).
	uploadEngine := uploadApplyEngineFromEnv()
	if n := uploadEngine.scrubDestination(0); n > 0 {
		log.Info("supervise-pi: upload destination scrub: reclaimed crashed temps", zap.Int("count", n))
	}
	uploadEngine.startDestinationSweeper(context.Background(), 10*time.Minute)

	// #2226/#2245 (design 0075 §4.3): the delivery core's pulls ride
	// the supervisor lifetime context — a shutdown signal cancels
	// in-flight pull I/O, matching opencode's pullCtx (the arm's
	// newSupervisorProcess(ctx) construction shape). The context
	// exists BEFORE the supervisor so newPiSupervisorFromEnv wires the
	// core with it at construction; the pre-core post-construction
	// re-point (the old "set before the socket serves" assignment) is
	// gone — the control-socket bind below can never race the wiring.
	rootCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stopSignals()

	sup, err := newPiSupervisorFromEnv(rootCtx, log)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		_ = writeTerminationLog(err.Error())
		return 1
	}

	// #2061/#2064 story 1: the pi leg's board turn-end emission — the
	// pump's harness-attested settle fold drives the observer (the
	// shared-emitter machinery journals the event for claim-holders;
	// pi_board_turnend.go). Installed before the loops start.
	sup.agg.setTurnEndObserver(piBoardTurnEndObserver)

	// The empty-turn circuit breaker's pi leg (2026-12-13): the pump's
	// message_end + auto-retry folds feed the shared breaker.
	sup.agg.setGenerationObserver(generationBreakerInst().observeAssistantTurn)

	// PID 1 duties, same as supervise-opencode (#904/#908): reparent
	// orphans to this process and run the reap loop, or crashed
	// harness grandchildren accumulate as <defunct> forever (the
	// 2026-10-08 incident).
	if err := becomeSubreaper(); err != nil {
		log.Warn("supervise-pi: subreaper setup failed (continuing)", zap.Error(err))
	}
	go pkgOrphanReaper.run(rootCtx)
	// The PVC-backed Go build cache's size bound (gocache_trim.go).
	go runGoCacheTrimmer(rootCtx)

	// The repeat-signal channel rides BESIDE NotifyContext: ctx feeds
	// the health loop, while sigCh — consumed exactly once per signal —
	// drives the shutdown ladder. The FIRST receive leaves the loop;
	// shutdown() then watches sigCh for a genuine SECOND signal (the
	// buffered first is consumed here, never double-counted).
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)

	// S5: the design-0051 control socket (the sidecar's poller contract)
	// and the harness-port HTTP bridge (the S4 Transport's in-pod end).
	// Both bind before run() so a fast sidecar poll never races a
	// missing listener; both close on every exit path. The control
	// socket is the FULL production construction (#2261): every
	// harness-neutral engine wired — the parity gate's pi arm.
	ctrl, err := newPiControlSocketServer(ControlSocketAddr(), sup, uploadEngine)
	if err != nil {
		log.Error("supervise-pi: control socket construction failed", zap.Error(err))
		return 1
	}
	go ctrl.serve()

	// US-72.6 (run 36135708380, the opencode arm's two lines verbatim):
	// this uid-1000 supervisor is the ONLY process that can see
	// /workspace in sidecar mode — fire the one-time legacy-key scrub
	// at boot here too. The report rides the control socket's status
	// method to the sidecar's healthz mirror (newPiControlSocketServer
	// wires the snapshot seam over this global).
	legacyScrub := legacyScrubBootWiring(legacyScrubRootFromEnv())
	supervisorLegacyScrub.Store(legacyScrub)

	bridge := newPiBridge(sup, readBridgePasswordEnv())
	harnessLn, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", agentd.AgentHarnessAddr)
	if err != nil {
		_ = ctrl.close()
		log.Error("supervise-pi: harness-port bind failed", zap.Error(err))
		return 1
	}
	go func() {
		if err := bridge.serve(harnessLn); err != nil && err != http.ErrServerClosed {
			log.Error("supervise-pi: bridge serve failed", zap.Error(err))
		}
	}()
	defer func() {
		bridge.close()
		_ = ctrl.close()
	}()

	runErr := sup.run(rootCtx, sigCh)
	// #1808 belt: flush dirty PVC pages (pi's session JSONL appends
	// included) while the RW mount is still ours.
	flushWorkspaceWritesLogged()
	if runErr != nil {
		_ = writeTerminationLog(runErr.Error())
		return 1
	}
	return 0
}

// readBridgePasswordEnv resolves the harness-port bridge's basic-auth
// password from the supervisor's environment (OPENCODE_SERVER_PASSWORD
// — the secretKeyRef env the controller wires into the main container
// for BOTH harness branches; the /sandbox-cfg password FILE is sidecar-
// container-only, so the file-based readAgentPassword would be
// boot-fatal here). Fatal on empty, the G46 parity: a bridge without a
// password would silently disable the S4 transport's auth gate.
func readBridgePasswordEnv() string {
	pw := strings.TrimSpace(os.Getenv("OPENCODE_SERVER_PASSWORD"))
	if pw == "" {
		log.Error("FATAL: OPENCODE_SERVER_PASSWORD is empty — the harness-port bridge cannot start safely")
		os.Exit(1)
	}
	return pw
}

// piSupervisor is the driver core: the policy, its aggregator, and the
// health loop. Constructed from env by the subcommand; constructed
// directly by tests.
type piSupervisor struct {
	log    *zap.Logger
	policy piProcessPolicy
	agg    *piStateAggregator
	// archivedDirect is the C2 supervisor-direct release pass's
	// single-flight guard (pi_fleet_release.go): a drain is already
	// running detached — the next health pass skips its pull.
	archivedDirect atomic.Bool
	// cfg is the spawn contract (binary/dir/env) — S5's bridge reads
	// it for the ephemeral control child; the policies keep their own
	// copies for the session children.
	cfg       piSpawnConfig
	pollEvery time.Duration
	// pollTimeout bounds ONE health-poll command against ONE child. pi
	// queues RPC responses behind in-flight agent work, so a busy
	// child's get_state legitimately outruns a short timeout — the
	// event pump stays primary; a timed-out poll is a no-op, never a
	// wedge verdict.
	pollTimeout   time.Duration
	shutdownGrace time.Duration
	// agentVersion is the pinned binary's --version (probed once at
	// construction, non-fatal on failure) — surfaced through
	// HarnessStatus into statusz's AgentVersion (the RC-A fleet-
	// currency field; empty = unreported).
	agentVersion string
	// childCap is the declared child fleet budget
	// (LLMSAFESPACES_PI_CHILD_CAP, pi_reap.go) — surfaced through
	// HarnessStatus's ChildCap for the statusz/healthz count-vs-cap
	// line. Observability only: the reap sweep's TTLs are the
	// enforcement.
	childCap int

	// deliveryCore owns the delivery state machine (design 0075 §4.3,
	// the #2252 embedding): the #2226/#2245 twins' pull+apply chains,
	// typed-degrade latches, served anchors, derived revs, and push
	// slot — the twelve hand-rolled fields this struct previously
	// carried (filesPuller, delivery, envPuller, envDelta, envRev,
	// envReason, envAnchor, filesMu, envMu, filesRev, filesReason,
	// servedFilesRevAnchor) are DELETED in its favor. Design 0057 I7:
	// the state is memory only — no PVC, no logs of values, no socket
	// read-back. newPiSupervisorFromEnv installs the FULL production
	// core (§D1 puller pair, uid-owned applier, pi's BoundaryDropKeys
	// declaration, the pi-prefixed transition-log seam); the pin
	// families wire it directly with their scripted puller/applier
	// pairs. The supervisor's own surface is the embedding contract:
	// the cfg.beforeSpawn/envProvider hook wiring below plus the
	// piSupervisorProc forwards.
	deliveryCore *delivery.Core
	// pullCtx bounds the core's pulls — the supervisor lifetime
	// context newPiSupervisorFromEnv receives (a shutdown signal
	// cancels in-flight pull I/O, matching opencode's pullCtx). It
	// feeds the core's Config directly and the lazily-wired
	// zero-value core (coreOrInit below); nil falls back to
	// context.Background() per pass.
	pullCtx context.Context
	// coreMu guards the ONE-TIME lazy core wiring (coreOrInit) for the
	// zero-value constructions the bridge/policy pin suites build —
	// deliberately NOT delivery state: that is the core's own
	// mutex's business (design 0075 §5.2's single-lock ruling; pi's
	// historical envMu/filesMu pair is deleted with the state it
	// guarded — no code path ever nested the two).
	coreMu sync.Mutex
}

// newPiSupervisorFromEnv resolves the spawn contract + policy from the
// environment. The binary path comes from the overlay resolution
// (LLMSAFESPACES_PI_BINARY or /pi/pi); a missing binary with no marker
// is a config error (the overlay did not land), not tampering. ctx is
// the supervisor lifetime context the delivery core's pulls ride
// (runSupervisePiCommand passes the signal-derived rootCtx — a
// shutdown signal cancels in-flight pull I/O, the opencode arm's
// newSupervisorProcess(ctx) construction shape).
func newPiSupervisorFromEnv(ctx context.Context, log *zap.Logger) (*piSupervisor, error) {
	bin := piOverlayBinaryPath(os.Getenv(envPiBinary))
	if !piBinaryPresent(bin) {
		return nil, fmt.Errorf("supervise-pi: pi binary %q not found — is the pi overlay mounted? (PI_IMAGE_VOLUME=%q)",
			bin, os.Getenv(envPiImageVolume))
	}

	sessionDir := piEnvDefault(envPiSessionDir, piSessionDirDefault)
	if err := os.MkdirAll(sessionDir, 0o750); err != nil {
		return nil, fmt.Errorf("supervise-pi: session dir %s: %w", sessionDir, err)
	}
	agentDir := piEnvDefault(envPiAgentDir, piAgentDirDefault)
	if err := os.MkdirAll(agentDir, 0o750); err != nil {
		return nil, fmt.Errorf("supervise-pi: agent dir %s: %w", agentDir, err)
	}

	cfg := piSpawnConfig{
		Binary:     bin,
		AgentDir:   agentDir,
		SessionDir: sessionDir,
		// Offline mirrors PI_OFFLINE=1 semantics explicitly (scoping
		// §8 R4: egress-restricted pods must not do startup catalog
		// refreshes; the flag is wired, not inherited-by-accident).
		Offline: os.Getenv("PI_OFFLINE") == "1",
	}

	agg := newPiStateAggregator()
	pollEvery := piEnvDuration(log, envPiPollInterval, piDefaultPollInterval)
	grace := piEnvDuration(log, envPiShutdownGrace, piDefaultShutdownGrace)
	// The idle-child reap sweep (pi_reap.go — the idle-child attach
	// leak fix): resolved here, armed on the per-session policy below.
	reaping := reapConfigFromEnv(log, os.Getenv)
	sup := &piSupervisor{
		log:           log.With(zap.String("component", "pi_supervisor")),
		agg:           agg,
		cfg:           cfg,
		pollEvery:     pollEvery,
		pollTimeout:   pollEvery,
		shutdownGrace: grace,
		agentVersion:  probePiVersion(ctx, bin, log),
		childCap:      reaping.childCap,
		pullCtx:       ctx,
	}
	// Design 0075 §4.3 — the delivery-core embedding (the #2252
	// extraction): the FULL production core replaces the #2226/#2245
	// hand-rolled twins. The §D1 puller pair — the #2245 env-class
	// spawn-time pull over the user-mux seam and the #2226 file-class
	// pull (same address, same credential, applied by THIS uid through
	// fileDeliveryFromEnv's roots+ledger+sshDir applier — ownership by
	// construction, the property OpenSSH's config check demands and a
	// uid-2000 sidecar writer could never confer) — plus pi's boundary
	// declaration and the transition-log seam (the core's frozen
	// message set rendered through the supervisor's own logger with
	// pi's historical "pi " prefix, reason-change-only).
	sup.deliveryCore = delivery.New(delivery.Config{
		EnvPuller:   newSpawnEnvPuller(spawnEnvPullAddr(), supervisorSpawnCredential()),
		FilesPuller: newSpawnFilesPuller(spawnEnvPullAddr(), supervisorSpawnCredential()),
		Delivery:    fileDeliveryFromEnv(),
		PullCtx:     ctx,
		// §5.5: pi declares the password boundary explicitly — a pi
		// child has no HTTP surface and must never receive the
		// workspace credential, so the provider drops the pair BEFORE
		// the rev computation (r4: counting a pair the child never
		// receives is the over-claim family; piChildCmd's per-pair
		// filter is the belt-and-suspenders mirror of this side of the
		// boundary). The opencode arm declares none — its parent env
		// carries the key and parent-wins shadows it structurally, and
		// its child legitimately receives it.
		BoundaryDropKeys: []string{supervisorCredentialEnv},
		LogWarn: func(msg, reason string, err error) {
			sup.log.Warn("pi "+msg, zap.String("reason", reason), zap.Error(err))
		},
	})
	// The embedding contract's two hook wirings; the policies copy cfg
	// below and the hooks ride along. beforeSpawn is the CORE's hook —
	// BOTH pulls before EVERY child build (first attach, crash
	// respawn, watchdog restart; the preSpawn translation), files then
	// env (the #2226 ordering, unchanged). envProvider routes through
	// the core's provider: parent env in, effective pairs out — read
	// live at build time, so the policies' by-value cfg copies never
	// serve a stale credential set.
	sup.cfg.beforeSpawn = sup.deliveryCore.BeforeChildSpawn
	sup.cfg.envProvider = sup.deliveryCore.EnvProvider()

	policyName := piEnvDefault(envPiPolicy, piPolicyPerSession)
	var policy piProcessPolicy
	switch policyName {
	case piPolicyPerSession:
		perSession := newProcessPerSessionPolicy(sup.cfg, log, agg)
		// pi_reap.go: arm the idle-child sweep (the env's defaults arm
		// it; a direct construction without this assignment stays
		// unarmed — today's semantics).
		perSession.reap = reaping
		policy = perSession
	case piPolicySingle:
		policy = newSingleProcessPolicy(sup.cfg, log, agg)
	default:
		return nil, fmt.Errorf("supervise-pi: unknown %s=%q (legal: %s | %s)",
			envPiPolicy, policyName, piPolicyPerSession, piPolicySingle)
	}
	sup.policy = policy
	return sup, nil
}

// coreOrInit returns the supervisor's delivery core, wiring an empty
// one lazily on first use: production (newPiSupervisorFromEnv) and
// the pin families install their core at construction; the zero-value
// constructions the bridge/policy pin suites build (whose own
// surfaces never touch delivery) get BOTH families disabled — the
// historical nil-puller semantics (a refresh no-ops; the provider
// renders nothing, never an invented set). The opencode arm's
// coreOrInit precedent, one story up.
func (sup *piSupervisor) coreOrInit() *delivery.Core {
	sup.coreMu.Lock()
	defer sup.coreMu.Unlock()
	if sup.deliveryCore == nil {
		sup.deliveryCore = delivery.New(delivery.Config{PullCtx: sup.pullCtx})
	}
	return sup.deliveryCore
}

// probePiVersion runs `<bin> --version` once, bounded, non-fatal: a
// version probe failure must never block the supervisor (statusz then
// reports an empty AgentVersion — unreported, not wrong). ctx is the
// supervisor lifetime context (the bounded probe rides it — a shutdown
// signal cancels the probe too, review round 1's contextcheck).
func probePiVersion(ctx context.Context, bin string, log *zap.Logger) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// #nosec G702 -- bin is the sha256-verified overlay binary path
	// (verifyPiBinary, exit 85) with a fixed argv – no shell, no
	// caller-controlled strings reach this exec.
	cmd := exec.CommandContext(ctx, bin, "--version")
	// The ctx kill alone does NOT bound Output(): a killed process's
	// orphaned children (a runtime that forked before hanging) keep
	// the stdout pipe open and Output blocks on the copy until they
	// exit — caught by TestProbePiVersion_BoundedOnHang. WaitDelay
	// caps the post-kill pipe wait so the probe stays bounded (~10s
	// worst case) even then; empty = unreported, never a boot block.
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.Output()
	if err != nil {
		if log != nil {
			log.Warn("supervise-pi: pi --version probe failed (AgentVersion stays unreported)", zap.Error(err))
		}
		return ""
	}
	return strings.TrimSpace(string(out))
}

// HarnessStatus is the in-process harness-driver implementation (S5,
// harness_driver.go): the aggregator's parity snapshot with the boot
// version. Served on the control socket (method harness_status) for
// the sidecar's poller and read directly by the bridge's statusz.
func (sup *piSupervisor) HarnessStatus() harnessStatusSnapshot {
	snap := sup.agg.Snapshot(time.Now())
	snap.AgentVersion = sup.agentVersion
	// The child fleet line (pi_reap.go): live children vs the declared
	// budget — statusz/healthz render the count, the memory guard's
	// admission signal becomes debuggable against the fleet that
	// drives it.
	snap.ChildrenLive = sup.agg.liveChildren()
	snap.ChildCap = sup.childCap
	return snap
}

// piSupervisorProc adapts the pi supervisor onto the control socket's
// supervised-process surface (design 0051 Appendix A) so the SIDECAR's
// existing status poller keeps its contract on a pi pod. Every method
// maps honestly: pi is process-per-session (no single child pid), and
// the credential flow splits by class — provider-class credentials
// ride the S3 ConfigWriter's agent-dir files (models.json, auth,
// relay, MCP), file-class credentials (ssh keys, git-credentials,
// secret files) are pulled and applied by THIS uid-1000 supervisor
// (#2226 — the opt-out below left them staged forever), and
// env-class credentials ride the spawn-env pull/push into every
// child build's environment (#2245 — the twin opt-out below left
// GH_TOKEN and the App ID served but never delivered). Since design
// 0075 §4.3 the three delivery methods (SpawnEnvState / RefreshFiles /
// SetSpawnEnv) are pure one-line forwards onto the core
// (StateReport / OnResync / SetSpawnEnv) — same wire shapes, same
// reason vocabulary; Restart/State stay pi policy (§5.6), not
// delivery.
type piSupervisorProc struct{ sup *piSupervisor }

// SupervisorName names the serving arm (hello's self-identification,
// the supervisorNamer capability): this proc is supervise-pi's, so a
// pi pod's control socket introduces itself as the pi supervisor —
// not the opencode default the pre-#2261 wire hardcoded.
func (p *piSupervisorProc) SupervisorName() string { return "supervise-pi" }

func (p *piSupervisorProc) State() (pid int, state string, restarts int, lastRestartAt time.Time) {
	// Multi-child supervisor: no single child pid to report. State is
	// the supervisor loop itself (serving until shutdown); per-child
	// restart attribution rides S7's validation-epic scope, recorded
	// here so status consumers read 0 as "not attributed", matching
	// the mixed-fleet semantics of a pre-#1776 supervisor.
	return 0, "running", 0, time.Time{}
}

func (p *piSupervisorProc) Restart(reason string, graceSeconds int) (restarted, inProgress bool) {
	// The opencode single-process restart path has no pi analog: a
	// provider-class change applies through the ConfigWriter seam
	// (restartRequired per source — pi hot-reloads !command/env-keyed
	// models.json at request time); a file-class change needs no
	// restart at all (files land on disk, the children's tools read
	// them at invocation time — RefreshFiles above); an env-class
	// change applies at the NEXT child build through cfg.envProvider
	// (#2245 — env applies at process start, opencode's own contract
	// semantics); a blanket child restart would cut in-flight turns
	// for nothing. (false,false) reports honestly: nothing restarted.
	_ = reason
	_ = graceSeconds
	return false, false
}

func (p *piSupervisorProc) SetSpawnEnv(env map[string]string) {
	// #2245 (design 0075 §4.3): the push contract forwards to the
	// core's slot — the delta becomes the last-good set; the NEXT
	// child build serves it through cfg.envProvider, and the next
	// beforeSpawn pull re-syncs from the served rev. In-flight
	// children keep their start-time env — env applies at process
	// start, the same contract opencode runs under. The push carries
	// no revision, so the reported rev stays the last build's, never a
	// fabricated one (memory-only, I7).
	p.sup.coreOrInit().SetSpawnEnv(env)
}

func (p *piSupervisorProc) SpawnEnvState() spawnEnvStateReport {
	// #2245/#2226 (design 0075 §4.3): the state report is the core's —
	// the derived rev on success, the typed degrade reasons when the
	// last pull failed (never the zero report the issues were filed
	// on; the healthz mirror surfaces both). The wire shape is frozen:
	// spawnEnvStateReport aliases delivery.StateReport, so the
	// control socket's status method and the sidecar mirror decode
	// byte-identically.
	return p.sup.coreOrInit().StateReport()
}

// RefreshFiles is the control-socket entry point for refresh_files on a
// pi pod (#2226, design 0075 §4.3): the core's OnResync — re-pull the
// staged spawn-files manifest and apply it in this uid-1000 process
// WITHOUT touching the child. The sidecar calls it after a secrets batch
// with file-class entries materialized (the credential-change reload)
// and once shortly after its own boot (the boot-race heal); pi children
// read the delivered files at tool-invocation time, so no child
// restart is warranted. Returns the applied set's terminal revision or
// the typed degrade reason — never the silent empty pair the issue was
// filed on.
func (p *piSupervisorProc) RefreshFiles() (filesRev string, filesReason string) {
	return p.sup.coreOrInit().OnResync()
}

// QuarantineForeignFile is the control-socket agent_config_quarantine
// body on a pi pod (the 2026-12-13 incident's cross-uid escalation):
// THIS uid-1000 process renames the foreign file blocking one of the
// sidecar writer's /pi-agent config paths into .agentd-quarantine/
// and reports the destination — the writer side never gains
// foreign-file rights; the two uids cooperate instead of deadlocking.
func (p *piSupervisorProc) QuarantineForeignFile(path string) (string, error) {
	return quarantineForeignFile(path)
}

// piEnvDefault reads env with a default; empty means the default.
func piEnvDefault(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// piEnvDuration parses a seconds-valued env knob; malformed values log
// and fall back (a supervisor must boot on bad env, not crash-loop).
func piEnvDuration(log *zap.Logger, name string, def time.Duration) time.Duration {
	v := os.Getenv(name)
	if v == "" {
		return def
	}
	secs, err := strconv.ParseFloat(v, 64)
	if err != nil || secs <= 0 {
		if log != nil {
			log.Warn("supervise-pi: ignoring malformed env knob", zap.String("name", name), zap.String("value", v))
		}
		return def
	}
	return time.Duration(secs * float64(time.Second))
}

// run drives the supervisor until ctx ends (first signal) or a second
// signal arrives (immediate exit). It reconciles the session dir into
// the aggregator on every pass so persisted-but-unattached sessions
// keep rendering (idle, no live truth — by design, the recorded
// ruling), runs the health pass, and snapshots transitions for the
// log. Returns an error only for unrecoverable setup states.
func (sup *piSupervisor) run(ctx context.Context, sigCh <-chan os.Signal) error {
	sup.log.Info("supervise-pi: driver up",
		zap.Duration("poll_every", sup.pollEvery),
		zap.Duration("shutdown_grace", sup.shutdownGrace))

	// #2226 boot ordering (design 0075 §5.3): the consuming-uid deliver
	// runs at boot — before any boot-attach child spawns and before the
	// socket can report state. The sidecar materializes in parallel; a
	// lost race here heals at the next child build (cfg.beforeSpawn) or
	// the sidecar's own refresh_files boot heal — never silently. The
	// pass is the core's AtBoot — the boot FILES pass (pi calls it;
	// opencode does not — its boot pass is the supervisor loop's first
	// BeforeChildSpawn. There is no boot env pass: env applies at child
	// builds only, the #2245 r1 docs-truth).
	sup.coreOrInit().AtBoot() //nolint:contextcheck // the core's pulls ride Config.PullCtx — the SAME lifetime ctx run() holds, wired at construction (newPiSupervisorFromEnv); design 0075 §4.2's hooks take no ctx parameter by design

	// Boot attach (env knob): bring-up/tests drive children without
	// the S5 HTTP surface. Failures are loud but not fatal — a bad
	// session id must never wedge the supervisor loop.
	for _, sid := range strings.Split(os.Getenv(envPiAttachOnBoot), ",") {
		if sid = strings.TrimSpace(sid); sid == "" {
			continue
		}
		if _, err := sup.policy.Attach(ctx, sid); err != nil {
			sup.log.Error("supervise-pi: boot attach failed",
				zap.String("session", sid), zap.Error(err))
		}
	}

	ticker := time.NewTicker(sup.pollEvery)
	defer ticker.Stop()
	for {
		select {
		case <-sigCh:
			// The triggering signal is consumed HERE — shutdown's
			// repeat watch starts empty, so only a genuine second
			// signal collapses the ladders. A FRESH context on
			// purpose: rootCtx is already canceled by the signal,
			// and the ladder must outlive it (contextcheck's
			// inherit-the-cancel would abort every rung instantly).
			//nolint:contextcheck // deliberate fresh ladder context
			return sup.shutdown(context.Background(), sup.shutdownGrace, sigCh)
		case <-ticker.C:
			sup.healthPass(ctx)
		}
	}
}

// shutdown runs the graceful ladder across the policy's children.
// A second signal (sigCh receives while ladders are in flight)
// collapses to immediate SIGKILL — rpc.md's "a second signal exits at
// once".
func (sup *piSupervisor) shutdown(ctx context.Context, grace time.Duration, sigCh <-chan os.Signal) error {
	sup.log.Info("supervise-pi: shutdown signal; running rpc.md ladder",
		zap.Duration("grace", grace))
	//nolint:contextcheck // the ladder context is fresh on purpose (see run)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- sup.policy.Shutdown(ctx) }()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
		return nil
	case <-sigCh:
		sup.log.Warn("supervise-pi: second signal — immediate exit (pending work abandoned)")
		cancel()
		// ladders collapse: EOF→TERM→KILL with no waits; the collapsed
		// error is surfaced, never fatal on the immediate-exit path
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			sup.log.Warn("supervise-pi: ladder collapse error", zap.Error(err))
		}
		return nil
	}
}

// healthPass is one #1632-semantics pass: reconcile the session-dir
// truth into the aggregator, run the idle-child reap sweep (pi_reap.go
// — the idle-child attach leak fix: children no active turn needs are
// released; the transcript survives, re-attach is on demand), then
// poll every live child. Restart is reserved for mechanical wedge
// (stdin not draining); busy-age is surfaced, never executed upon.
func (sup *piSupervisor) healthPass(ctx context.Context) {
	sup.policy.ReconcileDir()
	if released := sup.policy.ReapIdle(time.Now()); released > 0 {
		sup.log.Info("supervise-pi: idle-child reap pass",
			zap.Int("released", released),
			zap.Int("children_live", sup.agg.liveChildren()),
			zap.Int("child_cap", sup.childCap))
	}
	// C2: the supervisor-direct archived-set release — the incident's
	// deadlock breaker. The sidecar loop's releases route through THIS
	// container's bridge mux, which starves under exactly the
	// saturation the releases exist to relieve (115 archived children,
	// every release POST timing out, the fleet frozen at the limit).
	// This leg releases through the policy — the process that owns the
	// children — with no bridge round-trip.
	sup.releaseArchivedDirect(ctx)
	pollCtx, cancel := context.WithTimeout(ctx, sup.pollEvery+sup.pollTimeout)
	defer cancel()
	sup.policy.HealthPoll(pollCtx)
}

// HealthPoll implementation shared by both policies: one get_state +
// one get_session_stats against the child attached to sessionID,
// folded as corroboration; wedge → restart (the remedy, not a crash —
// no backoff penalty, fresh generation).
func (s *supervisedPiChild) healthPoll(ctx context.Context, log *zap.Logger) {
	child := s.currentChild()
	if child == nil {
		return
	}
	if child.Wedged() {
		log.Warn("pi child wedged (stdin not draining); restarting",
			zap.String("session", s.sessionOf()),
			zap.Int("pid", child.pid()),
			zap.Duration("stdout_quiet", child.LastReadAge()))
		s.requestRestart() //nolint:contextcheck // the respawn ladder is detached by design
		return
	}
	sid := s.sessionOf()
	if sid == "" {
		return
	}
	if data, err := child.Call(ctx, map[string]any{"type": "get_state"}); err == nil {
		s.agg.ApplyStatePoll(sid, data, time.Now())
	} else {
		log.Debug("pi get_state poll missed", zap.String("session", sid), zap.Error(err))
	}
	if data, err := child.Call(ctx, map[string]any{"type": "get_session_stats"}); err == nil {
		s.agg.ApplyStatsPoll(sid, data)
	} else {
		log.Debug("pi get_session_stats poll missed", zap.String("session", sid), zap.Error(err))
	}
}

// --- policy plumbing: HealthPoll + ReconcileDir on both policies ---

// HealthPoll runs one pass over the policy's live children.
func (p *processPerSessionPolicy) HealthPoll(ctx context.Context) {
	p.mu.Lock()
	kids := make([]*supervisedPiChild, 0, len(p.children))
	for _, s := range p.children {
		kids = append(kids, s)
	}
	p.mu.Unlock()
	for _, s := range kids {
		s.healthPoll(ctx, p.log)
	}
}

// ReconcileDir folds the session-dir scan into the aggregator so
// persisted-but-unattached sessions keep rendering idle rows (parity:
// opencode's server lists every stored session; pi has no list-sessions
// RPC — the dir IS the list, scoping §1.4 validated fact).
func (p *processPerSessionPolicy) ReconcileDir() {
	if ids, err := piScanSessionDir(p.sessionDir); err == nil {
		for _, id := range ids {
			p.agg.cell(id)
		}
	}
}

// HealthPoll polls the singleton's active session (other sessions have
// no live truth under this policy — the recorded limitation).
func (p *singleProcessPolicy) HealthPoll(ctx context.Context) {
	p.mu.Lock()
	child := p.child
	p.mu.Unlock()
	if child != nil {
		child.healthPoll(ctx, p.log)
	}
}

// ReconcileDir is a no-op for the single-process policy: the singleton
// holds one in-memory active session; dir rows would render idle state
// this policy cannot know (never fabricate truth — design 0055).
func (p *singleProcessPolicy) ReconcileDir() {}
