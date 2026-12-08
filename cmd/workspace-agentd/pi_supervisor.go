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
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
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

	sup, err := newPiSupervisorFromEnv(log)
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

	// PID 1 duties, same as supervise-opencode (#904/#908): reparent
	// orphans to this process and run the reap loop, or crashed
	// harness grandchildren accumulate as <defunct> forever (the
	// 2026-10-08 incident).
	if err := becomeSubreaper(); err != nil {
		log.Warn("supervise-pi: subreaper setup failed (continuing)", zap.Error(err))
	}
	rootCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stopSignals()
	// #2226: file-class pulls ride the supervisor lifetime context (a
	// shutdown signal cancels in-flight pull I/O, matching opencode's
	// pullCtx). Set BEFORE the control socket serves below so a fast
	// refresh_files request never races the assignment.
	sup.pullCtx = rootCtx
	go pkgOrphanReaper.run(rootCtx)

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
	// missing listener; both close on every exit path.
	ctrl, err := newControlSocketServer(ControlSocketAddr(), &piSupervisorProc{sup: sup})
	if err != nil {
		log.Error("supervise-pi: control socket bind failed", zap.Error(err))
		return 1
	}
	ctrl.harnessStatus = sup
	go ctrl.serve()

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

	// #2226 file-class delivery (pi parity with opencode's
	// managedProcAdapter): the staged-manifest pull plus the uid-owned
	// apply. The boot pass (run), every child build (cfg.beforeSpawn),
	// and the control socket's refresh_files are the writers;
	// SpawnEnvState/RefreshFiles are the readers. filesPuller nil (the
	// zero-value construction tests use) disables the pass entirely.
	filesPuller *spawnEnvPuller
	delivery    fileDelivery
	// #2245 env-class delivery — the env twin of the file state above:
	// the US-70.1 spawn-time PULL (refreshEnv, run before every child
	// build via the same beforeSpawn chain) plus the legacy control-
	// socket PUSH (SetSpawnEnv). envDelta is the last-good set in
	// supervisor memory ONLY (design 0057 I7 — no PVC, no logs, no
	// socket read-back of values); an EMPTY delta is revocation (I12:
	// absence is the delete). envPuller nil (zero-value tests)
	// disables the pull; cfg.envProvider reads the live state at every
	// child build.
	envPuller *spawnEnvPuller
	envMu     sync.Mutex
	envDelta  map[string]string
	envRev    string
	envReason string
	envAnchor string
	// pullCtx bounds the pulls. runSupervisePiCommand points it at the
	// supervisor lifetime context BEFORE the control socket binds (a
	// shutdown signal cancels in-flight pull I/O); nil falls back to
	// context.Background() per pass.
	pullCtx context.Context
	// filesMu guards the last-good state below (the opencode adapter's
	// pullMu discipline: the supervisor-side writers serialize here,
	// the socket's status reader reads snapshot-only).
	filesMu              sync.Mutex
	filesRev             string
	servedFilesRevAnchor string
	filesReason          string
}

// newPiSupervisorFromEnv resolves the spawn contract + policy from the
// environment. The binary path comes from the overlay resolution
// (LLMSAFESPACES_PI_BINARY or /pi/pi); a missing binary with no marker
// is a config error (the overlay did not land), not tampering.
func newPiSupervisorFromEnv(log *zap.Logger) (*piSupervisor, error) {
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
	sup := &piSupervisor{
		log:           log.With(zap.String("component", "pi_supervisor")),
		agg:           agg,
		cfg:           cfg,
		pollEvery:     pollEvery,
		pollTimeout:   pollEvery,
		shutdownGrace: grace,
		agentVersion:  probePiVersion(bin, log),
		// #2226: the file-class twin of the opencode spawn pull — the
		// same puller (sidecar user mux, same credential), the same
		// applier (delivery.apply), the same typed-degrade reporting.
		filesPuller: newSpawnFilesPuller(spawnEnvPullAddr(), supervisorSpawnCredential()),
		delivery:    fileDeliveryFromEnv(),
		// #2245: the env-class twin — the US-70.1 spawn-time pull over
		// the same §D1 seam, the same credential.
		envPuller: newSpawnEnvPuller(spawnEnvPullAddr(), supervisorSpawnCredential()),
		pullCtx:   context.Background(),
	}
	// The spawn hook closes over the supervisor: every child build
	// (first attach, crash respawn, watchdog restart) re-pulls and
	// re-applies the manifest before newPiChild runs — the preSpawn
	// translation. The env pull rides the SAME chain (files first: the
	// #2226 ordering is unchanged), and the provider closure reads the
	// live delta at build time so the policies' by-value cfg copies
	// never serve a stale credential set. The policies copy cfg below;
	// the hook and provider ride along.
	sup.cfg.beforeSpawn = func() {
		sup.refreshFiles()
		sup.refreshEnv()
	}
	sup.cfg.envProvider = sup.currentSpawnEnvFor

	policyName := piEnvDefault(envPiPolicy, piPolicyPerSession)
	var policy piProcessPolicy
	switch policyName {
	case piPolicyPerSession:
		policy = newProcessPerSessionPolicy(sup.cfg, log, agg)
	case piPolicySingle:
		policy = newSingleProcessPolicy(sup.cfg, log, agg)
	default:
		return nil, fmt.Errorf("supervise-pi: unknown %s=%q (legal: %s | %s)",
			envPiPolicy, policyName, piPolicyPerSession, piPolicySingle)
	}
	sup.policy = policy
	return sup, nil
}

// refreshFiles is the pi twin of managedProcAdapter.refreshFiles
// (#2226): one bounded pull of the staged spawn-files manifest,
// applied by THIS uid-1000 process — ~/.ssh/*, ~/.git-credentials, and
// the secrets base land owned by the consuming uid (the ownership
// property OpenSSH's config check and git's credential store demand and
// a uid-2000 sidecar writer could never confer). Runs at boot (run's
// ordering pass), before every child build (cfg.beforeSpawn), and on
// the control socket's refresh_files (the credential-change reload).
// A failed pull or apply keeps the last-good delivered set and latches
// the typed machine-readable reason — never the silent empty degrade
// the issue was filed on; the next pass heals.
func (sup *piSupervisor) refreshFiles() {
	if sup.filesPuller == nil {
		return
	}
	out := pullAndApplySpawnFiles(sup.filesPuller, sup.pullCtx, sup.delivery)
	sup.filesMu.Lock()
	defer sup.filesMu.Unlock()
	if out.Err != nil {
		if sup.filesReason != out.Reason {
			if out.ApplyFailed {
				sup.log.Warn("pi spawn-files delivery failed; keeping the delivered set",
					zap.String("reason", out.Reason), zap.Error(out.Err))
			} else {
				sup.log.Warn("pi spawn-files pull failed; keeping the delivered set",
					zap.String("reason", out.Reason), zap.Error(out.Err))
			}
		}
		sup.filesReason = out.Reason
		return
	}
	sup.filesReason = ""
	sup.servedFilesRevAnchor = out.Anchor
	sup.filesRev = out.Rev
}

// refreshEnv is the #2245 env twin of refreshFiles: one bounded pull
// of /v1/spawn-env, folded into the in-memory last-good delta — the
// pairs the NEXT child build inherits through cfg.envProvider (a
// running child keeps its start-time env; env applies at process
// start, exactly the opencode contract's semantics). A successful
// pull INCLUDING AN EMPTY DELTA becomes current (I12: absence is the
// delete — revocation lands without a restart); a failed pull keeps
// the last-good set and latches the typed reason (the healthz mirror
// surfaces it — never the silent zero report the issue was filed
// on); the next pass heals.
func (sup *piSupervisor) refreshEnv() {
	if sup.envPuller == nil {
		return
	}
	res, reason, err := sup.envPuller.pullBounded(sup.pullCtx)
	sup.envMu.Lock()
	defer sup.envMu.Unlock()
	if err != nil {
		if sup.envReason != reason {
			sup.log.Warn("pi spawn-env pull failed; keeping the last-good delta",
				zap.String("reason", reason), zap.Error(err))
		}
		sup.envReason = reason
		return
	}
	sup.envReason = ""
	// I4 (rev_anchor.go): the served Rev is a CLAIM, not truth — the
	// anchor prefix ("<seq>:<manifestHash>") is the identity the
	// derived rev rides on; the content hash is ALWAYS recomputed at
	// child build over the delta that actually lands. envRev stays
	// the last build's derived rev until the next build recomputes it
	// (composeChild parity: no build, no spawn claim).
	sup.envAnchor = anchoredPrefix(res.Rev)
	sup.envDelta = res.Env
}

// currentSpawnEnvFor is the pi translation of the opencode adapter's
// composeChild: given the child build's assembled parent env, resolve
// the EFFECTIVE delta (parent-wins — spawn_env_consumer.go's
// effectiveDelta parity: a delta key colliding with a parent entry
// drops out), render it as sorted K=V pairs, and record the derived
// spawned revision (anchoredSpawnRev over spawnDeltaRev of the
// effective delta — I4: the rev covers what ACTUALLY lands in the
// child's env, never the served claim, and no build means no spawn
// claim). Supervisor memory only (design 0057 I7). Nil puller
// (zero-value construction) renders nothing: no contract claimed,
// never an invented set.
func (sup *piSupervisor) currentSpawnEnvFor(parent []string) []string {
	sup.envMu.Lock()
	defer sup.envMu.Unlock()
	// composeChild parity: the rev recomputation runs UNCONDITIONALLY —
	// an empty delta is a REVOCATION (I12) and must move SpawnedRev to
	// the derived empty rev, not leave a stale claim over the revoked
	// set (the twin computes spawnedRev even when the delta is empty;
	// the stale-rev alternative reads as permanent seq divergence in
	// the convergence chain downstream).
	effective := effectiveDelta(parent, sup.envDelta)
	// r4: the exec-boundary guard (piChildCmd drops OPENCODE_SERVER_
	// PASSWORD pairs) must be mirrored here BEFORE the rev computation
	// — counting a pair the child never receives is the over-claim
	// family (the twin shadows the key structurally: its parent env
	// carries the password, so parent-wins drops it from delivery AND
	// rev; the pi parent deliberately filters it, so the exclusion is
	// explicit on both sides of the boundary).
	delete(effective, "OPENCODE_SERVER_PASSWORD")
	sup.envRev = anchoredSpawnRev(sup.envAnchor, spawnDeltaRev(effective))
	if len(effective) == 0 {
		return nil
	}
	pairs := make([]string, 0, len(effective))
	for k, v := range effective {
		pairs = append(pairs, k+"="+v)
	}
	sort.Strings(pairs)
	return pairs
}

// setSpawnEnv stores a PUSHED delta (the legacy control-socket push
// contract — the opencode adapter's SetSpawnEnv stores the same
// last-good slot). The next child build serves it via the provider;
// the next beforeSpawn pull re-syncs from the served rev. The push
// carries no revision, so envRev stays the last pull's (the state
// reader reports the pulled rev, never a fabricated one).
func (sup *piSupervisor) setSpawnEnv(env map[string]string) {
	sup.envMu.Lock()
	defer sup.envMu.Unlock()
	sup.envDelta = env
}

// probePiVersion runs `<bin> --version` once, bounded, non-fatal: a
// version probe failure must never block the supervisor (statusz then
// reports an empty AgentVersion — unreported, not wrong).
func probePiVersion(bin string, log *zap.Logger) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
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
// GH_TOKEN and the App ID served but never delivered).
type piSupervisorProc struct{ sup *piSupervisor }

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
	// #2245: the push contract is now HONORED — the delta becomes the
	// last-good set (the opencode adapter's SetSpawnEnv semantics); the
	// NEXT child build serves it through cfg.envProvider, and the next
	// beforeSpawn pull re-syncs from the served rev. In-flight children
	// keep their start-time env — env applies at process start, the
	// same contract opencode runs under.
	p.sup.setSpawnEnv(env)
}

func (p *piSupervisorProc) SpawnEnvState() spawnEnvStateReport {
	// #2245: the env family is now claimed and reported honestly — rev
	// on success, typed degrade reason when the last pull failed
	// (never the zero report the issue was filed on; the healthz mirror
	// surfaces both). The files family keeps its #2226 report unchanged.
	p.sup.envMu.Lock()
	envRev, envReason := p.sup.envRev, p.sup.envReason
	p.sup.envMu.Unlock()
	p.sup.filesMu.Lock()
	defer p.sup.filesMu.Unlock()
	return spawnEnvStateReport{
		SpawnedRev:  envRev,
		Degraded:    envReason != "" || p.sup.filesReason != "",
		Reason:      envReason,
		FilesRev:    p.sup.filesRev,
		FilesReason: p.sup.filesReason,
	}
}

// RefreshFiles is the control-socket entry point for refresh_files on a
// pi pod (#2226): re-pull the staged spawn-files manifest and apply it
// in this uid-1000 process. The sidecar calls it after a secrets batch
// with file-class entries materialized (the credential-change reload)
// and once shortly after its own boot (the boot-race heal); pi children
// read the delivered files at tool-invocation time, so no child
// restart is warranted. Returns the applied set's terminal revision or
// the typed degrade reason — never the silent empty pair the issue was
// filed on.
func (p *piSupervisorProc) RefreshFiles() (filesRev string, filesReason string) {
	p.sup.refreshFiles()
	p.sup.filesMu.Lock()
	defer p.sup.filesMu.Unlock()
	return p.sup.filesRev, p.sup.filesReason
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

	// #2226 boot ordering: the consuming-uid deliver runs at boot —
	// before any boot-attach child spawns and before the socket can
	// report state. The sidecar materializes in parallel; a lost race
	// here heals at the next child build (cfg.beforeSpawn) or the
	// sidecar's own refresh_files boot heal — never silently.
	sup.refreshFiles()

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
// truth into the aggregator, then poll every live child. Restart is
// reserved for mechanical wedge (stdin not draining); busy-age is
// surfaced, never executed upon.
func (sup *piSupervisor) healthPass(ctx context.Context) {
	sup.policy.ReconcileDir()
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
