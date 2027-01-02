// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// supervise-opencode subcommand (design 0051 US-1).
//
// Phase 2 splits agentd into a sidecar (policy, credentials, muxes) and
// a same-uid supervisor that is PID 1 of the workspace container and
// owns the opencode child. US-1 delivers the supervisor role against
// the EXISTING binary/image: same agentd image, new mode. The process
// supervision machinery is the existing managedProcess — reused 1:1,
// not forked — with:
//
//   - the Appendix-A control socket on 127.0.0.1:4099 (the sidecar's
//     only interface once US-2 splits the containers);
//   - a supervisedProcIface adapter: control-socket vocabulary
//     (reason-enum restart, in-progress-wins, memory-only spawn env)
//     mapped onto managedProcess's existing restart() semantics.
//
// The supervisor scope invariant (design 0051 D1): this process is
// plumbing — spawn/reap/signal/status/metrics-forward. Nothing else
// grows here.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/agentd/delivery"

	"go.uber.org/zap"
)

// runSuperviseOpencodeCommand is the `workspace-agentd supervise-opencode`
// entry point. It never returns normally; exit code communicates failure.
func runSuperviseOpencodeCommand(_ []string) int {
	log := newLogger()
	defer func() { _ = log.Sync() }()

	// Step-2 migration: verify-before-exec, moved from the baked
	// entrypoint's bash (#863) into the supervisor itself — the main
	// container now starts here directly. Exit 81 keeps the controller's
	// AgentdVerificationFailed detection contract. Runs before ANY work
	// (socket, children, markers) — fail closed.
	//
	//nolint:errcheck // selfExe read failure → empty hash → pin mismatch → 81
	if err := runSupervisorSelfVerify("/proc/self/exe"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		_ = writeTerminationLog(err.Error())
		// #1573: class-specific exit (81 tamper / 87 config / 88 baked
		// refusal) — never a process-group signal.
		return verifyExitCode(err)
	}

	// PID 1 duties: reap orphans exactly like the current in-container
	// agentd does (#904/#908 paths unchanged).
	_ = becomeSubreaper()

	// Relocated entrypoint env work (step-2 migration precedent): rebuild
	// mise shims before the first child spawn. Build-time `mise reshim`
	// wrote to MISE_DATA_DIR, which the /workspace PVC mount shadows at
	// runtime — fresh PVC ⇒ empty shims dirs ⇒ toolchains unresolvable in
	// every non-interactive shell (harness tool shells never see `mise
	// activate`). Best-effort by design (D1: the supervisor is plumbing;
	// a broken mise degrades to the documented `mise which` fallback and
	// must never block boot).
	ensureMiseShims(log)

	// Design 0053 S2: same relocated-entrypoint-work precedent as
	// ensureMiseShims — install the redact PATH wrapper before the first
	// child spawn. Best-effort: a failed install degrades to the PATH
	// fallback and never blocks boot.
	ensureRedactWrapper(log)

	// #1300 root-cause fix: opencode's V2 model registry only ingests
	// provider blocks from the XDG config layer; our OPENCODE_CONFIG
	// file (/agentd-config/agent-config.json) feeds the config service
	// but never the catalog, so every platform-delivered provider was
	// "Model unavailable". Install the XDG symlink (PVC holds only the
	// link — US-35.7 intact), quarantine malformed user configs that
	// would crashloop opencode at boot, and normalize auth-store
	// ownership — all before the first spawn (topology-shared with the
	// single-container boot path in main.go).
	ensureOpencodeBootLayers(log)

	// Design 0060 §4.3/§9.2 — the uid-1000 destination scrub (close the
	// sidecar-mode gap where NOTHING reclaimed crashed temps) + the
	// upload_apply engine, ONE instance shared by the sweeper and the
	// control server (r1 finding 6).
	uploadEngine := uploadApplyEngineFromEnv()
	if n := uploadEngine.scrubDestination(0); n > 0 {
		log.Info("upload destination scrub: reclaimed crashed temps", zap.Int("count", n))
	}
	uploadEngine.startDestinationSweeper(context.Background(), 10*time.Minute)

	rootCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	// #1632: run the orphan-zombie reaper LOOP. becomeSubreaper() above
	// only reparents orphaned descendants to this process; without the
	// loop they still accumulate as <defunct> forever — the 2026-10-08
	// incident's [python]/[esbuild] zombies under `supervise-opencode`
	// PID 1. Same #904 machinery the mux-serving agentd modes run
	// (server.go); the supervisor owns these reaps in sidecar topology.
	go pkgOrphanReaper.run(rootCtx)
	// The PVC-backed Go build cache's size bound (gocache_trim.go):
	// the supervisor is the uid-1000 process with the RW $HOME view.
	go runGoCacheTrimmer(rootCtx)

	proc, adapter := newSupervisorProcess(rootCtx)
	proc.start()

	// US-72.6 (run 36135708380): this uid-1000 supervisor is the ONLY
	// process that can see /workspace in sidecar mode (the sidecar does
	// not mount the PVC home) — fire the one-time legacy-key scrub at
	// boot here, unconditionally of relay Present (M2's fail-open
	// fallback can leave the batch raw on unconverged boots, which
	// starved the #1537 first-Present hook). The report rides the
	// control socket's status method to the sidecar's healthz mirror.
	legacyScrub := legacyScrubBootWiring(legacyScrubRootFromEnv())
	supervisorLegacyScrub.Store(legacyScrub)

	// #1300 heal path: if the agent-config changes AFTER spawn (sidecar
	// resync delivering a late batch), the running opencode may never
	// re-ingest it into its registry (catalog re-transform is
	// unreliable for late config under the sandbox runtime). Watch the
	// file and restart opencode once per change with the existing
	// credential_reload attribution. This topology restarts with grace
	// (matching the sidecar reload path's socket-restart semantics);
	// the single-container path in main.go uses the session-aware
	// decision instead.
	go watchAgentConfigForChanges(rootCtx, effectiveAgentConfigPath(), log, func() {
		proc.restartWithGrace(5 * time.Second)
	})

	// Socket address: the wire CONTRACT fixes 127.0.0.1:4099 in-pod
	// (Appendix A.0) and production never sets the override — it exists
	// so the exec-level integration test can run the real subcommand on
	// an ephemeral port without colliding with anything else on the host
	// (same env-override pattern as LLMSAFESPACES_AGENT_CONFIG_PATH).
	addr := os.Getenv("LLMSAFESPACES_CONTROL_SOCKET_ADDR")
	if addr == "" {
		addr = fmt.Sprintf("127.0.0.1:%d", ControlSocketPort)
	}
	srv, err := newSupervisorControlServer(addr, adapter, uploadEngine)
	if err != nil {
		log.Error("FATAL: control socket listen failed", zap.String("addr", addr), zap.Error(err))
		return 1
	}
	go srv.serve()
	log.Info("supervise-opencode: control socket serving", zap.String("addr", srv.addr()))

	<-rootCtx.Done()
	log.Info("supervise-opencode: shutdown signal")
	_ = srv.close()
	proc.stop()
	// #1808 H1 belt: flush dirty pages (the opencode child's buffered
	// writes included) while this process — the RW-PVC side of the
	// pair — is still alive and the volume is mounted. Bounded; see
	// shutdown_sync.go.
	flushWorkspaceWritesLogged()
	return 0
}

// newSupervisorProcess builds the supervisor's managedProcess and its
// control-socket adapter with supervisor-mode flags. Extracted from
// runSuperviseOpencodeCommand so the configuration is pinnable by test
// (the command itself never returns).
//
//   - onChildStarted nil: no session tracker in supervisor mode (the
//     sidecar owns policy).
//   - skipHealthProbe: the probe URL would hit the sidecar's bearer-gated
//     readyz, and the supervisor never holds that token (D1 keeps it out
//     of uid-1000 space). The sidecar's watchdog + the pod probes own
//     health semantics in the split topology.
//
// Design 0053 S1: the opencode spawn base (overlay verify + binary
// resolution) is resolved ONCE here — before the socket, before any
// child — and shared by the process and the adapter, so the spawn-env
// composition wraps the SAME verified factory instead of re-resolving or
// regressing to the PATH-lookup default. Verify failure exits 83/84 from
// opencodeSpawnBaseFactory before this function returns.
//
// US-70.1 (design 0057 R2) / design 0075 §4.3: the delivery state
// machine is the core's — the adapter embeds `delivery.Core` with the
// full production wiring (env family over the live puller seam, files
// family over the §D1 pair + the uid-owned applier, opencode's
// no-boundary-drops declaration, the transition-log seam). Every spawn
// still PULLS the secrets delta from the sidecar user mux with a
// bounded wait (BeforeChildSpawn, outside managedProcess locks);
// composeChild's one line routes the provider's effective pairs into
// the child env and records spawned_rev at the point of consumption
// (I4 — inside the provider, inside the same build).
func newSupervisorProcess(ctx context.Context) (*managedProcess, *managedProcAdapter) {
	base := opencodeSpawnBaseFactory()
	// Second-harness pi overlay (design 0053 §5.4): verify at the same
	// construction seam — before the socket, before any child. No-op
	// without PI_IMAGE_VOLUME; exits 85/86 on tamper (pi_overlay.go).
	verifyPiOverlayAtBoot()
	puller := newSpawnEnvPuller(spawnEnvPullAddr(), supervisorSpawnCredential())
	a := &managedProcAdapter{
		baseCmdFactory: base,
		puller:         puller,
		pullCtx:        ctx,
	}
	// The FULL production core (the lazy zero-value wiring in coreOrInit
	// covers the env family only — the files family has no adapter
	// fields anymore, production is its only wiring site).
	a.deliveryCore = delivery.New(delivery.Config{
		// EnvPuller is the live seam over the adapter's puller field —
		// the same client the credential_reload gate peeks through (§5.6).
		EnvPuller: adapterEnvPuller{a},
		// The file-class twin (#2226/#1165): same §D1 address/credential
		// pair, applied by THIS uid through the roots+ledger+sshDir
		// applier (ownership by construction).
		FilesPuller: newSpawnFilesPuller(spawnEnvPullAddr(), supervisorSpawnCredential()),
		Delivery:    fileDeliveryFromEnv(),
		PullCtx:     ctx,
		// opencode declares NO boundary drop keys (§5.5): its parent env
		// carries OPENCODE_SERVER_PASSWORD, so parent-wins shadows a
		// user-bound pair out of delivery AND rev structurally — and the
		// opencode child legitimately receives it.
		BoundaryDropKeys: nil,
		LogWarn:          opencodeDeliveryWarn,
	})
	proc := &managedProcess{cmdFactory: a.composeChild, preSpawn: a.preSpawn}
	proc.onChildStarted = nil
	proc.skipHealthProbe = true
	// #1776: the crash observer feeds the adapter's lifetime crash
	// attribution, served on the status method — the sidecar's poller
	// records it into its agentRestartLog (the A11 asymmetry's closure).
	proc.restartObserver = a.observeCrashRestart
	a.p = proc
	return proc, a
}

// newSupervisorControlServer builds the supervisor's control socket with
// the metrics source wired (US-2): the supervisor's own cgroup IS the
// workspace container's (0050 finding) — served over the socket for the
// sidecar's statusz/pressure/ops-metrics surfaces. Extracted so the
// wiring is pinnable by test.
func newSupervisorControlServer(addr string, adapter *managedProcAdapter, uploadEngine *uploadApplyEngine) (*controlSocketServer, error) {
	srv, err := newControlSocketServer(addr, adapter)
	if err != nil {
		return nil, err
	}
	srv.metricsSource = newWorkspaceCgroupReader().read
	srv.uploadApply = uploadEngine
	// #1601: the supervisor (uid 1000, RW PVC view) is the disk-recovery
	// executor in sidecar mode — the sidecar forwards disk_recover over
	// this socket. A bad compiled-in manifest fails the supervisor boot
	// (fail-loud doctrine), mirroring main.go's single-container wiring.
	diskRecover, derr := newDiskRecoverEngine()
	if derr != nil {
		_ = srv.close()
		return nil, derr
	}
	srv.diskRecover = diskRecover
	// #1878: the supervisor is the workspace-container half of script
	// execution — sidecar script dispatches land here and run with the
	// session spawn env (opencodeBaseEnv + the live spawn delta), so
	// script children see exactly what opencode tool children see.
	srv.scriptExec = newScriptExecEngine(func() []string {
		return parentPlusDelta(opencodeBaseEnv(), adapter.snapshotDelta())
	})
	// #1808: the supervisor also owns the fs-audit engine (the RW PVC
	// view — the sidecar forwards fs_audit over this socket).
	srv.fsAudit = newFsAuditEngine()
	// tsk-rainy-gondola-exhales: the opencode data-dir storage engine
	// (the sidecar forwards storage_report / storage_gc here).
	srv.ocStorage = localOpencodeStorage()
	srv.legacyScrubSnapshot = func() *agentd.LegacyScrubHealth {
		if tr := supervisorLegacyScrub.Load(); tr != nil {
			return tr.snapshot()
		}
		return nil
	}
	return srv, nil
}

// spawnEnvStateReport moved to pkg/agentd/delivery (StateReport —
// design 0075 §4.1); the type alias in delivery_shims.go keeps the
// package-level name (same exported fields) for the control socket's
// supervisedProcIface and the pins.

// managedProcAdapter maps control-socket vocabulary (Appendix A) onto
// managedProcess. Since design 0075 §4.3 the DELIVERY state machine is
// the core's: the adapter carries no duplicated delivery state (no env
// delta, no latches, no anchors, no derived revs, no files wiring) —
// every delivery method below is a one-line forward onto
// a.deliveryCore, and composeChild keeps the ONE harness-specific line
// of the embedding contract (where the provider's effective pairs land
// in the child exec). What stays adapter-owned is supervision POLICY:
// Restart/State/ChildVitals, crash attribution (#1776), and the
// credential_reload rev gate (§5.6). Spawn env values stay in supervisor
// memory only (design 0057 I7 — no PVC, no logs, no socket read-back of
// values).
type managedProcAdapter struct {
	p *managedProcess
	// baseCmdFactory builds the child the spawn-env composition wraps.
	// Nil resolves to the overlay-aware production base at first use
	// (opencodeSpawnBaseFactory — legacy PATH lookup, or the
	// sha256-verified overlay binary when OPENCODE_IMAGE_VOLUME=1);
	// tests inject the fake-opencode factory so the wrapper does not
	// silently switch the child to the production `opencode` binary
	// (absent on CI runners — the wrapper then crash-loops a failing
	// Start and restart blocks on upCh forever). Production
	// (newSupervisorProcess) always sets it to the once-resolved base.
	baseCmdFactory func() *exec.Cmd

	// deliveryCore owns the delivery state machine (the env delta, the
	// two families' latches, the served anchors, the derived revs, the
	// push slot — design 0075 §4.3). Production wires the full Config in
	// newSupervisorProcess; nil is wired lazily on first use by
	// coreOrInit (the pin families construct the adapter as a literal —
	// with puller/pullCtx set, or bare — and exercise the same
	// forwarding surface production does).
	deliveryCore *delivery.Core

	// puller is the credential_reload gate's peek source (§5.6: the gate
	// is restart POLICY, it stays adapter-side — it pulls the mux itself
	// and fails open). The core's env family reads the SAME client
	// through the adapterEnvPuller live seam, so there is exactly one
	// env-family client per adapter. Nil: gate inert (restarts), and the
	// lazily-wired core's env family disabled.
	puller credentialPuller
	// pullCtx bounds the gate's own pull (the supervisor lifetime
	// context; also the lazily-wired core's PullCtx). Nil falls back to
	// context.Background().
	pullCtx context.Context

	// pullMu guards the crash attribution below and the one-time lazy
	// core wiring. Deliberately NOT managedProcess's mutex: preSpawn
	// runs outside it (bounded I/O must never block restart/state/metrics
	// readers), and the socket's spawn_env push can land between spawns.
	// The delivery state itself is the core's own mutex's (§5.2's
	// single-lock ruling).
	pullMu          sync.Mutex
	crashRestarts   int
	lastCrashReason string
	lastCrashAt     time.Time
}

// adapterEnvPuller is the live seam between the core's env family and
// the adapter's puller field: the core's pulls and the credential gate's
// peek read the SAME client, and the pin families swap the field
// mid-flight (spawn_env_pull_adapter_test.go's empty-pull supersession
// exchanges the puller between passes), so the seam reads the field at
// call time rather than capturing the construction-time value — the
// extraction story's pins-outrank-the-mechanism precedent (its worklog:
// the pins mutate the concrete clients through package-internal fields,
// the core reaches them through seams), applied one level up.
type adapterEnvPuller struct{ a *managedProcAdapter }

// PullBounded satisfies delivery.EnvPuller: one bounded pull of
// /v1/spawn-env over the adapter's current puller.
func (e adapterEnvPuller) PullBounded(ctx context.Context) (delivery.EnvResponse, string, error) {
	return e.a.puller.pullBounded(ctx)
}

// opencodeDeliveryWarn is the transition-log seam (design 0075 §4.2):
// the core reports a delivery state TRANSITION (a latch moving to a new
// reason — reason-change-only; the steady state never logs) and the
// adapter renders it with the opencode field set. The core's message
// set is the frozen base (the pi migration prefixes at this seam).
func opencodeDeliveryWarn(msg, reason string, err error) {
	log.Warn(msg, zap.String("reason", reason), zap.Error(err))
}

// coreOrInit returns the adapter's delivery core, wiring one lazily on
// first use: production (newSupervisorProcess) installs the FULL core
// (files family + boundary declaration + log seam); the zero-value
// constructions the pin families build get an env-only core whose
// EnvPuller is the live seam over the puller field and whose PullCtx is
// the adapter's. The files family has no lazy path — its adapter fields
// are deleted, so a pin that needs it wires a.deliveryCore explicitly
// (rev_anchor_test.go's files pin).
func (a *managedProcAdapter) coreOrInit() *delivery.Core {
	a.pullMu.Lock()
	core := a.deliveryCore
	if core == nil {
		cfg := delivery.Config{
			PullCtx: a.pullCtx,
			LogWarn: opencodeDeliveryWarn,
		}
		if a.puller != nil {
			cfg.EnvPuller = adapterEnvPuller{a}
		}
		core = delivery.New(cfg)
		a.deliveryCore = core
	}
	a.pullMu.Unlock()
	return core
}

// observeCrashRestart is the supervisor's restartObserver target
// (#1776): the managedProcess crash path's classification (reason
// crash/oom — the same decision point and strings as the restart-
// reason marker) lands here and is served on the control socket's
// status for the sidecar's restart log. Operator-class restarts
// (socket reason-enum requests, config-change restarts) never reach
// this — the observer fires only when neither stop nor restart was
// requested.
func (a *managedProcAdapter) observeCrashRestart(reason string) {
	now := time.Now()
	a.pullMu.Lock()
	a.crashRestarts++
	a.lastCrashReason = reason
	a.lastCrashAt = now
	a.pullMu.Unlock()
}

// CrashRestartReport implements the crashReporter capability (#1776).
func (a *managedProcAdapter) CrashRestartReport() crashRestartReport {
	a.pullMu.Lock()
	defer a.pullMu.Unlock()
	return crashRestartReport{
		CrashRestarts:   a.crashRestarts,
		LastCrashReason: a.lastCrashReason,
		LastCrashAt:     a.lastCrashAt,
	}
}

func (a *managedProcAdapter) factory() func() *exec.Cmd {
	if a.baseCmdFactory != nil {
		return a.baseCmdFactory
	}
	return opencodeSpawnBaseFactory()
}

// Restart maps the reason-enum restart onto managedProcess. In-progress-
// wins is enforced at the socket (restartMu); the adapter is only
// reached when it holds the lock, so no second restart can be
// concurrently in flight here.
func (a *managedProcAdapter) Restart(reason string, graceSeconds int) (bool, bool) {
	if reason != "" {
		log.Info("control: restart requested", zap.String("reason", reason))
	}
	// The credential_reload rev gate: same-rev pushes (controller push
	// churn) are answered without touching the child. Every OTHER
	// reason — crash, oom, health_watchdog, manual — restarts
	// unconditionally; the gate only ever suppresses redundant
	// credential restarts, and it fails OPEN (restarts) on any doubt.
	// Note: the peek runs while the socket's restartMu is held, adding
	// up to pullBounded's bound (~2.5s worst case, mux down) to the
	// in_progress-drop window — bounded, fail-open, and cheaper than
	// the ~5s SIGTERM window every real restart already spends there.
	if reason == "credential_reload" && a.suppressRedundantCredentialRestart() {
		return false, false
	}
	// grace_seconds maps to the SIGTERM→SIGKILL window (US-2 wiring of
	// the deferred US-1 item). Out-of-range values collapse to the
	// 5s default (the socket already clamps to 1..300; this is the
	// adapter-side guard for direct callers).
	grace := defaultRestartGrace
	if graceSeconds > 0 && graceSeconds <= 300 {
		grace = time.Duration(graceSeconds) * time.Second
	}
	a.p.restartWithGrace(grace)
	return true, false
}

// SupervisorName names the serving arm (hello's self-identification,
// the supervisorNamer capability): this adapter is supervise-
// opencode's.
func (a *managedProcAdapter) SupervisorName() string { return "supervise-opencode" }

// QuarantineForeignFile is the control-socket agent_config_quarantine
// body on an opencode pod (the 2026-12-13 incident's cross-uid
// escalation): THIS uid-1000 process renames the foreign file blocking
// one of the sidecar writer's config paths into .agentd-quarantine/.
// The production opencode topology cannot hit the cross-uid class
// (integrity by mount — /agentd-config is workspace-RO), but the
// escalation is harness-neutral: the flat/single-container shapes and
// any future shared-dir topology get the same cooperative remedy, and
// the class pins run the SAME method against both arms.
func (a *managedProcAdapter) QuarantineForeignFile(path string) (string, error) {
	return quarantineForeignFile(path)
}

// State reports child pid/state/restart count for hello/status.
func (a *managedProcAdapter) State() (pid int, state string, restarts int, lastRestartAt time.Time) {
	p := a.p.pid()
	state = "stopped"
	if p > 0 {
		state = "running"
	}
	a.p.mu.Lock()
	restarts = a.p.restartCount
	lastRestartAt = a.p.lastRestartAt
	a.p.mu.Unlock()
	return p, state, restarts, lastRestartAt
}

// ChildVitals implements the control socket's optional vitalsProvider
// capability (#1632 fix #1): one instant /proc + cgroup read of the
// supervised child, taken in THIS process's pidns — the workspace
// container's. The sidecar's watchdog samples it twice across its
// window to derive CPU-delta evidence that cross-container /proc made
// structurally unavailable (the 2026-10-08 incident's cpuKnown=false →
// verdictUnknown → suppress-36-times wedge). Kernel-level reads: they
// succeed even while the child's event loop is wedged.
func (a *managedProcAdapter) ChildVitals() (pid int, cpuTicks float64, throttledUS float64, err error) {
	pid = a.p.pid()
	if pid <= 0 {
		return 0, 0, 0, errors.New("no supervised child")
	}
	cpuTicks, err = readProcCPUTicks(pid)
	if err != nil {
		return pid, 0, 0, err
	}
	return pid, cpuTicks, readCgroupThrottledUS(), nil
}

// SetSpawnEnv stores a pushed secrets delta (the legacy US-0.2(a)/US-4a
// push path — superseded by the spawn-time pull; demolition lands with
// US-70.5): the core's push slot — it becomes the last-good set, serves
// at the NEXT spawn through the provider, and the next BeforeChildSpawn
// pull re-syncs (pull is the sole correctness source, I3). Memory-only
// (A.2): never returned over the socket, never written to disk.
func (a *managedProcAdapter) SetSpawnEnv(env map[string]string) {
	a.coreOrInit().SetSpawnEnv(env)
}

// preSpawn is the spawn-time pull pair (env + files) — the core's
// BeforeChildSpawn (design 0075 §4.3), invoked by the supervisor loop
// before every child build (first boot, restarts, crash recovery).
// Ordering is the core's: files, then env (§5.1's ruling — the two
// pulls touch disjoint state, neither reads the other's output, the
// combined Degraded flag is a disjunction evaluated at read time, and
// both must complete before the child build that consumes them; the
// only observable difference from the adapter's historical env-first
// order is the order of two transition-log lines on a
// both-families-degraded boot). Env: a successful pull — including an
// EMPTY delta, which is revocation (I12: absence is the delete) —
// becomes the current delta; failure keeps the last-good delta in
// memory and degrades loudly. Files: the pulled manifest is applied by
// THIS uid (ownership by construction); the on-disk delivered set is
// the last-good cache — a failed pull keeps it and degrades loudly, and
// tools read files at invocation time, so the next successful apply
// heals without losing the session. Never blocks beyond the pullers'
// bounds: never-block-boot extends to never-block-spawn. Design 0075
// §5.3: opencode does NOT call AtBoot — its boot pass is the supervisor
// loop's first preSpawn (an extra boot files pull would double boot I/O
// for zero semantic gain).
func (a *managedProcAdapter) preSpawn() {
	// tsk-rainy-gondola-exhales: the OFFLINE storage window — the
	// previous child is reaped, the next not yet built, so this is the
	// one place the db conversion VACUUM may run (bounded; the engine
	// still refuses when any process holds the db open).
	opencodeStoragePreSpawn()
	a.coreOrInit().BeforeChildSpawn()
}

// credentialPuller is the read-only seam the credential_reload gate peeks
// through (narrow so tests can pin the rev arithmetic without a live
// mux; production wires *spawnEnvPuller, whose pullBounded is a pure
// read — the state commit happens only inside the core's refreshEnv at
// spawn time). The core's env family reaches the SAME client through
// the adapterEnvPuller seam above.
type credentialPuller interface {
	pullBounded(ctx context.Context) (spawnEnvResponse, string, error)
}

// suppressRedundantCredentialRestart peeks the spawn-env mux and
// suppresses a credential_reload restart when the current child already
// spawned with exactly the revision the mux is serving. This is the
// 2026-10-01 storm gate: the sidecar's credential events fan out one
// control-socket Restart per push, and a controller reconcile burst can
// push the SAME revision several times in a few seconds (observed: 6
// restarts in 11s when the first relay staging landed — an in-flight
// turn was killed and the surviving opencode wedged, aborting every
// subsequent turn until a manual pod bounce).
//
// Suppression requires CERTAINTY — the gate fails OPEN (restarts) on
// any doubt: pull error, a degrade latch, an unanchorable rev, or an
// anchor mismatch all proceed exactly as before. Only the exact triple
// (clean pull ∧ not degraded ∧ served == spawned) is withheld, and the
// withheld request is counted so the suppression itself is observable.
func (a *managedProcAdapter) suppressRedundantCredentialRestart() bool {
	if a.puller == nil {
		return false
	}
	res, _, err := a.puller.pullBounded(a.pullCtx)
	if err != nil {
		return false
	}
	// The peek is the core's (design 0075 §5.6): the anchor + degrade
	// pair is delivery STATE; the gate itself — the fail-open decision,
	// the suppression counter, the restartMu interplay — is restart
	// POLICY and stays here.
	anchor, degraded := a.coreOrInit().CredentialGatePeek()
	serving := anchoredPrefix(res.Rev)
	if degraded || serving == "" || serving != anchor {
		return false
	}
	log.Info("control: credential_reload suppressed — mux already serving the spawned revision",
		zap.String("servedRev", res.Rev),
		zap.String("anchor", anchor))
	pkgOpsMetrics.RecordRestartSuppressed(workspaceIDFromEnv(), "credential_reload")
	return true
}

// RefreshFiles is the control-socket entry point for refresh_files: the
// sidecar calls it after a secrets batch containing file-class entries
// materialized, so the delivered set (~/.ssh, git creds, secret files)
// updates without an editor restart — the core's OnResync (re-pull +
// re-apply WITHOUT touching the child; files land on disk and the
// harness's children read them at invocation time; anchored rev + typed
// reason, never a silent empty pair).
func (a *managedProcAdapter) RefreshFiles() (filesRev string, filesReason string) {
	return a.coreOrInit().OnResync()
}

// composeChild builds the opencode child over the verified base — the
// ONE harness-specific line of the embedding contract (design 0075
// §4.3): the provider's effective pairs (parent-wins, no boundary
// drops for opencode) are appended onto the parent env block, and the
// provider records the derived spawned rev at the same instant, over
// the delta that actually lands (I4 — the recompute runs inside the
// same build, unconditional: an empty delta is the derived EMPTY rev,
// r3). The delta tail is the provider's SORTED pairs (deterministic;
// the historical parentPlusDelta append order was map-iteration order —
// set-identical, and parent-wins keeps the env duplicate-free either
// way). Copy-appended: the base factory's backing array is never
// aliased (the pin factories hand out shared slices).
func (a *managedProcAdapter) composeChild() *exec.Cmd {
	cmd := a.factory()()
	pairs := a.coreOrInit().EnvProvider()(cmd.Env)
	if len(pairs) == 0 {
		return cmd
	}
	env := make([]string, 0, len(cmd.Env)+len(pairs))
	env = append(env, cmd.Env...)
	env = append(env, pairs...)
	cmd.Env = env
	return cmd
}

// snapshotDelta is the core's live last-good delta — the script-exec
// seam (#1878: ParentPlusDelta(opencodeBaseEnv(), SnapshotDelta()), so
// script children see exactly what the harness tool children see).
func (a *managedProcAdapter) snapshotDelta() map[string]string {
	return a.coreOrInit().SnapshotDelta()
}

// SpawnEnvState reports the terminal-verified spawn-env state for the
// control socket's status method (I10/I13: loud, machine-readable) —
// the core's StateReport over the unchanged §3.7 wire shape.
func (a *managedProcAdapter) SpawnEnvState() spawnEnvStateReport {
	return a.coreOrInit().StateReport()
}

// ensureMiseShims regenerates mise's shim directory (best-effort, never
// returns an error). See the call site for the PVC-shadowing rationale.
// Idempotent: mise itself no-ops when shims are current.
func ensureMiseShims(log *zap.Logger) {
	mise, err := exec.LookPath("mise")
	if err != nil {
		if log != nil {
			log.Info("supervise-opencode: mise absent (degraded base?); skipping shim rebuild")
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	// G204: `mise` is resolved via LookPath on the container's PATH — the
	// same trust domain as PID 1 itself (an attacker who can inject PATH
	// here already owns the container). Fixed argv "reshim"; output is
	// only logged, never executed or parsed.
	//nolint:gosec // G204: boot-time, fixed argv, same-uid binary from the runtime image
	out, err := exec.CommandContext(ctx, mise, "reshim").CombinedOutput()
	if err != nil {
		if log != nil {
			log.Warn("supervise-opencode: mise reshim failed (non-fatal; toolchains resolve via 'mise which')",
				zap.Error(err), zap.String("output", string(out)))
		}
		return
	}
	if log != nil {
		log.Info("supervise-opencode: mise shims rebuilt")
	}
}
