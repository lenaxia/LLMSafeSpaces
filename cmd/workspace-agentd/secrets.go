// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// secrets.go — Glue between the workspace-agentd binary and the
// pkg/agentd/secrets package. This file holds:
//
//   - materializeConfig: typed bundle of filesystem paths.
//   - loadMaterializeConfig: env-var driven path resolution with sensible
//     defaults that match the production pod layout.
//   - runMaterializeCommand: implements the `materialize` subcommand. The
//     subcommand reads /sandbox-cfg/secrets.json (or --from), applies the
//     batch via the secrets package, and exits non-zero ONLY on I/O or
//     parse failures. Per-secret validation skips do not block boot.
//   - applySecretsBatch: the ONE post-parse secrets pipeline shared by
//     every batch entry path (US-70.3 resync pull; the US-70.5 demolition
//     removed the pod-side batch-body push handler that used to live here).
//   - buildEnvFrom: replaces the legacy buildEnv() string-mangling with a
//     proper FormatEnvLine/ParseEnvLine round-trip.
//
// Splitting this out of main.go gives the materialize logic a stable test
// surface and prevents a future change to main.go's HTTP wiring from
// silently regressing the secrets path.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/agentd/secrets"
	sec "github.com/lenaxia/llmsafespaces/pkg/secrets"
)

// applyMu serializes concurrent calls to applySecretsBatch (resync
// pulls racing a secrets_resync MCP call). Two simultaneous applies
// race through Materializer.reset() which calls RemoveAll on
// SecretsBaseDir and RemoveAll on SSHDir, and both then appendFile to
// SecretsEnvPath — producing duplicate env var entries. Holding this
// mutex for the materialize → enrich → flush → re-merge sequence
// ensures exactly one apply runs at a time per pod. The restart at the
// end is excluded from the lock to avoid holding it during the ~5s
// SIGTERM window.
var applyMu sync.Mutex

// restartableProcess is the subset of *managedProcess needed by the
// session-aware restart logic. Extracting it as an interface lets tests
// pass a mock without constructing a real managedProcess supervisor.
type restartableProcess interface {
	restart()
}

// restartIdleCheckInterval is how often the deferred-restart goroutine
// polls the sessionStatusTracker for busy→idle transitions. 5s per
// the US-44.2 design. A var (not a const) so tests can shrink it —
// the established healthz_cache.go seam pattern; the production value
// is unchanged.
var restartIdleCheckInterval = 5 * time.Second

// restartStallBound is the #1342 progress-keyed force bound: a busy
// session with no harness activity for longer than this is stalled
// (force-eligible). It is DERIVED from the #1312 lease-clock family
// (sessionstate.LeaseConvergenceBound — the epic-71 coherence-pinned
// budget table), not a new constant: the same bound that governs lease
// and busy-clear convergence governs restart stall detection. The fixed
// 15-minute maxDefer this replaces force-killed legitimately long turns
// (the 2026-09-11 incident: 30+ minute bash commands killed mid-flight
// by a credential refresh because wall-clock, not progress, decided).
// Owner direction 2026-09-11: a turn silent past this bound has likely
// already wedged — and the force path is interrupt-first, so a false
// stall still lands as a graceful abort, not a kill.
const restartStallBound = sessionstate.LeaseConvergenceBound

// defaultInterruptGrace is the grace window between the force path's
// interrupts and the restart (#1342 S12): the harness gets this long to
// write terminal part state for the interrupted turns before the
// process dies. Matches the supervisor's SIGTERM→SIGKILL window
// (defaultRestartGrace) — same class of controlled-death timing.
const defaultInterruptGrace = 5 * time.Second

// interruptCallTimeout bounds one Act-interrupt call against a wedged
// harness (the force path fires precisely when the harness may be
// unresponsive — each call must fail fast, never block the restart).
const interruptCallTimeout = 3 * time.Second

// sessionInterrupter issues the Act interrupt for one session (#1342
// item 1: the force path's graceful half). Implemented by the actor
// seam (sessionstate_wiring.go newSessionInterrupter); nil disables
// interrupts (the force path degrades to the pre-1342 direct restart).
type sessionInterrupter func(ctx context.Context, sessionID string) error

// deferredRestarts counts outstanding deferred-restart goroutines spawned
// by makeSessionAwareRestartDecision (any path: credential apply, relay
// kill, config watcher). #910's named constraint — re-arm attempts must
// not stack behind deferred kills — reads this gauge: the relay re-arm
// loop's RestartDeferred gate skips its cycle while any deferral is
// outstanding, closing the ≤restartIdleCheckInterval window between the
// last busy→idle transition and the deferred restart firing where a
// second restart could otherwise stack.
var deferredRestarts atomic.Int64

// anyRestartDeferred reports whether a session-aware deferred restart is
// outstanding.
func anyRestartDeferred() bool { return deferredRestarts.Load() > 0 }

// restartDecisionConfig carries the session-aware restart decision's
// collaborators and tunables. StallBound/GraceWindow/PollInterval <= 0
// fall back to their defaults (restartStallBound /
// defaultInterruptGrace / restartIdleCheckInterval).
// deferBusySource is the #1576 design steer's deferral SEAM: the busy
// reads the restart decision consumes. *sessionStatusTracker satisfies
// it today (the defer-until-idle policy: SSE-observed busy + the
// progressing/stall partitions). The seam exists so the owner's
// keep/replace/remove decision lands as a swap — a turn-boundary
// policy (apply at turn-completion edges instead of busy polls) or an
// always-restart policy — without touching the decision machinery.
// This PR adds NO new machinery; it only names the seam.
type deferBusySource interface {
	anyBusyOrUnknown() bool
	listBusy() []string
	busyPartitions(stallBound time.Duration) (progressing, stalled []string)
}

// anyBusyOrUnknown adapts the tracker to the seam (trackerHasBusyOrUnknown's
// logic, method form).
func (t *sessionStatusTracker) anyBusyOrUnknown() bool {
	return trackerHasBusyOrUnknown(t)
}

// The decision numbers (the steer's directive 3): how often deferral
// actually fires, and how long the stalls run — surfaced so the
// owner's keep/replace/remove call is made with data.
var (
	restartDeferralsFired = promauto.NewCounter(prometheus.CounterOpts{
		Namespace: "llmsafespaces",
		Name:      "agentd_restart_deferrals_fired_total",
		Help:      "Session-aware restarts deferred past a busy source (#1576 steer datum: how often deferral fires)",
	})
	restartDeferStallSeconds = promauto.NewHistogram(prometheus.HistogramOpts{
		Namespace: "llmsafespaces",
		Name:      "agentd_restart_defer_stall_seconds",
		Help:      "How long a deferred restart waited before applying/forcing/canceling (#1576 steer datum: the stalls deferral causes)",
		Buckets:   []float64{1, 5, 15, 30, 60, 300, 900, 1800, 3600},
	})
	// restartDeadlineEnforcements counts the supervisor sweep's deadline
	// fires (the armed-restart liveness fix): policy × outcome — both legs
	// (execute = the conservative default, clear = the operator's choice)
	// are loud by construction; this is the alerting surface for HOW OFTEN
	// the liveness backstop had to close the maintenance window.
	restartDeadlineEnforcements = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "llmsafespaces",
		Name:      "agentd_restart_deadline_enforcements_total",
		Help:      "Armed-restart deadline enforcements by the supervisor sweep, by policy and outcome (execute|clear × executed_on_deadline|cleared_on_deadline)",
	}, []string{"policy", "outcome"})
)

type restartDecisionConfig struct {
	PollInterval time.Duration
	// StallBound: busy sessions with no harness activity newer than
	// this are stalled; the force path fires only when NO busy session
	// is progressing (#1342: defer is unbounded while any session
	// streams — the 40-min build rule) — bounded now by ArmTTL: the
	// deadline closes the liveness hole (the armed-forever arm).
	StallBound time.Duration
	// GraceWindow bounds the wait between the force path's interrupts
	// and the restart (S12: terminal part state before death).
	GraceWindow time.Duration
	// Lister probes opencode's live session list for stale-busy pruning
	// (C2a). May be nil.
	Lister sessionLister
	// Interrupter issues the Act interrupt per busy session on the
	// force path. May be nil (degrades to direct restart).
	Interrupter sessionInterrupter
	// PendingApply, when non-nil, surfaces the deferred apply on
	// healthz (item 4). Nil on the relay path (not a credential apply).
	PendingApply *pendingApplyTracker
	// BgWg tracks the deferred goroutine for clean shutdown (H1c). May
	// be nil (tests only).
	BgWg *sync.WaitGroup
	// ArmTTL is the armed-restart deadline — the liveness fix for the
	// 05:14 armed-but-not-executed marker class (spec/tla/
	// SessionPropagation.tla, ArmedResolves). The deferral (the ARM) is
	// bounded by it: when the deadline passes, the sweep enforces —
	// EXECUTE the restart (the conservative default) or CLEAR the arm
	// (the operator's policy), never silent persistence. <= 0 resolves
	// to the env knob (LLMSAFESPACES_RESTART_ARM_TTL_SECONDS), clamped
	// into [minRestartArmTTL, maxRestartArmTTL]: no configuration can
	// reintroduce the unbounded arm.
	ArmTTL time.Duration
	// DeadlinePolicy is the deadline's outcome policy: "execute" (the
	// conservative default) or "clear" (the operator's choice — SILENT
	// is not an option; an invalid env refuses to execute). "" resolves
	// to the env knob (LLMSAFESPACES_RESTART_DEADLINE_POLICY).
	DeadlinePolicy string
	// DeadlineMarkerPath is the restart-reason marker the arm's deadline
	// record and its typed outcome ride (the class's decision-site
	// marker — restart_reason.go). Empty → the deadline machinery still
	// enforces (restart/clear + logs + metric) but stamps no marker:
	// the marker is observability, never a gate.
	DeadlineMarkerPath string
}

// sessionListerProbeTimeout bounds the cost of probing opencode's /session
// endpoint from the restart decision path. If opencode is unreachable the
// probe fails fast; if it is slow, we don't block the reload handler.
const sessionListerProbeTimeout = 3 * time.Second

// sessionLister returns the current live session IDs from opencode, or nil
// if opencode is unreachable. Used by the deferred-restart goroutine for
// pruning stale busy entries from the tracker (C2a): when opencode dies
// mid-busy and the supervisor respawns it, the tracker retains a stale
// "busy" entry for a session that no longer exists. Calling prune() with
// the live session list removes it.
//
// Design 0045 Change 4 removed the second (cold-start / C2b) use of the
// lister — trackerHasBusyOrUnknown no longer probes opencode when the
// tracker is empty; it returns false (not busy) directly. See
// design/0045_2026-07-06_boot-time-user-dek-delivery.md.
//
// Returns a non-nil slice (possibly empty) when opencode is reachable, nil
// when opencode is unreachable. "Empty non-nil" means "opencode is alive
// with zero sessions".
type sessionLister func(ctx context.Context) []string

// pruneFromLister prunes the tracker using the live session list from
// opencode. No-op if tracker is nil, lister is nil, the tracker is empty
// (nothing to prune — an empty tracker has no entries to remove), or the
// probe fails (opencode unreachable — cannot verify, leave tracker as-is).
func pruneFromLister(ctx context.Context, tracker *sessionStatusTracker, lister sessionLister) {
	if tracker == nil || lister == nil || !tracker.hasAnyData() {
		return
	}
	probeCtx, cancel := context.WithTimeout(ctx, sessionListerProbeTimeout)
	defer cancel()
	if ids := lister(probeCtx); ids != nil {
		tracker.prune(ids)
	}
}

// trackerHasBusyOrUnknown reports whether the restart should be deferred.
// Returns true (defer) when:
//   - the tracker has data AND any session is busy.
//
// Returns false (proceed with restart) when:
//   - the tracker has data AND no session is busy, OR
//   - the tracker is empty. Design 0045 Change 4: an empty tracker means
//     the SSE stream (our only truth source for session busyness) has not
//     observed any busy session on this agentd's connection. /session
//     returns a list of session RECORDS from opencode.db, not a busyness
//     indicator: a session that was busy 8 hours ago but idle now still
//     appears in /session. Previously this branch probed /session and
//     deferred if any records existed, which caused cold-boot credential
//     updates to defer for the full maxDefer window (up to 2h) — the
//     RC2 bug from the 2026-07-06 incident.
//
// The remaining edge case is the brief window between agentd start and
// SSE reconnect (bounded by session_tracker.go's backoff, typically ~2s):
// a session that is genuinely busy in that window appears idle to the
// tracker. If a credential push lands in that window, the restart fires
// on a possibly-busy session. That trade is acceptable: (a) the window
// is bounded and short, (b) the previous branch silently held stale
// credentials for hours in the vastly more common cold-boot case, and
// (c) even the old branch was best-effort — SSE can disconnect at any
// time and the same window exists on any reconnect.
func trackerHasBusyOrUnknown(tracker *sessionStatusTracker) bool {
	if tracker != nil && tracker.hasAnyData() {
		return tracker.hasAnyBusy()
	}
	// Empty tracker → definitively not busy (see design 0045 Change 4).
	return false
}

// makeSessionAwareRestartDecision decides whether to restart opencode now or
// defer until sessions are idle. Returns true if the restart was initiated
// (immediately or via a deferred goroutine that has since fired), false if
// the restart was deferred to a background goroutine.
//
// Behavior (#1342 — progress-keyed, interrupt-first):
//
//   - If proc is nil, returns true without doing anything (test/no-op path).
//   - If the tracker shows all sessions idle OR the tracker is empty
//     (design 0045 Change 4 — empty tracker = no busy signal observed via
//     SSE, so restart immediately), restarts immediately.
//   - If sessions are busy per the SSE tracker, defers the restart until
//     they idle — unbounded while any busy session is progressing
//     (harness activity fresher than StallBound; the 40-min build rule),
//     BOUNDED by ArmTTL: the armed-restart deadline. Past the TTL the
//     sweep enforces — EXECUTE (the conservative default, interrupt-
//     first) or CLEAR with a typed reason (the operator's policy; env
//     LLMSAFESPACES_RESTART_DEADLINE_POLICY). Never silent persistence:
//     the typed outcome rides the restart-reason marker.
//
// The deferred goroutine (the supervisor's sweep over the armed restart):
//
//   - Polls every PollInterval, pruning stale entries via lister (C2a) and
//     re-checking busy state; at each tick it checks the arm's deadline
//     FIRST — the deadline overrides the defer (#1342's progress-keyed
//     defer ends at the TTL).
//   - Restarts as soon as all sessions are idle (the maintenance window).
//   - Takes the FORCE path only when NO busy session is progressing (all
//     stalled past StallBound): issues the Act interrupt for each busy
//     session, waits GraceWindow for the harness to write terminal part
//     state, THEN restarts (S12: a controlled death is graceful — never a
//     kill wearing a controlled costume). The sessionstate orphan sweep is
//     the backstop when the harness ignores the interrupt.
//   - Selects on ctx.Done() so it is canceled at agentd shutdown (H1a);
//     the arm's marker keeps its live (unresolved) shape across the
//     shutdown — the boot reader is the deadline's cross-boot sweep.
//   - Is tracked by bgWg (H1c) so shutdown waits for it before proc.stop().
func makeSessionAwareRestartDecision(
	ctx context.Context,
	proc restartableProcess,
	source deferBusySource,
	cfg restartDecisionConfig,
) bool {
	if proc == nil {
		return true
	}
	if cfg.StallBound <= 0 {
		cfg.StallBound = restartStallBound
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = restartIdleCheckInterval
	}
	if cfg.GraceWindow <= 0 {
		cfg.GraceWindow = defaultInterruptGrace
	}
	// The armed-restart deadline (the liveness fix): the arm is born
	// bounded. <= 0 / "" → the env knobs (configurable, clamped — no
	// configured forever, no silent policy).
	if cfg.ArmTTL <= 0 {
		cfg.ArmTTL = restartArmTTLFromEnv()
	}
	if cfg.DeadlinePolicy == "" {
		cfg.DeadlinePolicy = restartDeadlinePolicyFromEnv()
	}
	// ctx is the agentd background lifecycle context (outlives any single HTTP
	// request). When nil (tests, or deps.BgCtx unset), fall back to
	// context.Background() so the deferred goroutine has a cancellable root.
	// This fallback lives here rather than in the handler so the handler's
	// only context source is r.Context() (avoids a contextcheck lint conflict
	// between the request-scoped and background contexts in the same scope).
	if ctx == nil {
		ctx = context.Background() //nolint:contextcheck // root context for a background goroutine that must outlive any HTTP request — intentionally not derived from a parent
	}

	// Prune stale entries before deciding (C2a). Nil-source (no
	// tracker wired) is the immediate-restart path. The concrete-type
	// assertions below are DELIBERATE (orchestrator ruling, #1576
	// steer): prune is tracker-specific C2a hygiene, not policy —
	// folding it into deferBusySource would widen the seam into new
	// machinery, which the steer forbids. A non-tracker source simply
	// skips pruning.
	if source == nil {
		proc.restart()
		return true
	}
	if tr, ok := source.(*sessionStatusTracker); ok {
		pruneFromLister(ctx, tr, cfg.Lister)
	}

	if !source.anyBusyOrUnknown() {
		proc.restart()
		return true
	}

	// Sessions are busy — defer. (Empty tracker is handled as "not busy"
	// above, per design 0045 Change 4; we can only reach here when the
	// tracker has SSE-observed busy state.)
	//
	// TOCTOU note: between the trackerHasBusyOrUnknown check above and the
	// listBusy() call below, an SSE event can transition the last busy
	// session to idle. In that case listBusy returns empty and we log the
	// "unknown status" branch below. The deferred goroutine's next poll
	// tick will observe idle and restart within pollInterval — no
	// permanent stall.
	var busy []string
	if source != nil {
		busy = source.listBusy()
	}
	if len(busy) > 0 {
		log.Info("session-aware restart: deferring restart until idle (maintenance window), sessions are busy",
			zap.Strings("busySessions", busy),
			zap.Duration("stallBound", cfg.StallBound))
		cfg.PendingApply.begin(len(busy))
	} else {
		// TOCTOU race: hasAnyBusy → true was observed, but by the time we
		// called listBusy the last busy session transitioned to idle. The
		// deferred goroutine will observe this on its next poll tick and
		// restart within pollInterval.
		log.Info("session-aware restart: deferring restart, tracker raced to idle between check and log (will restart on next poll tick)",
			zap.Duration("pollInterval", cfg.PollInterval))
	}

	deferredAt := time.Now()
	restartDeferralsFired.Inc()
	// THE ARM (the model's Arm action): the deadline is set ALONGSIDE
	// the flag — the arm is born bounded, and the marker records the
	// live arm (outcome empty: the 05:14 on-disk shape, now with its TTL
	// on it). armKey is the arm's IDENTITY on the shared marker: each
	// resolution stamps only its own record, so overlapping arms (the
	// marker is a single surface; the newest decision supersedes) never
	// cross-stamp. Marker stamping is observability, never a gate: a
	// failed write counts and the sweep still enforces (an unstamped arm
	// resolves with a key that matches nothing — a safe no-op).
	armKey := ""
	if cfg.DeadlineMarkerPath != "" {
		key, err := armRestartDeadline(cfg.DeadlineMarkerPath, cfg.ArmTTL, cfg.DeadlinePolicy)
		armKey = key
		if err != nil {
			log.Warn("session-aware restart: failed to stamp the arm's deadline on the restart-reason marker (the deadline still enforces)",
				zap.String("markerPath", cfg.DeadlineMarkerPath),
				zap.Duration("armTTL", cfg.ArmTTL),
				zap.String("deadlinePolicy", cfg.DeadlinePolicy),
				zap.Error(err))
		}
	}
	// The arm's deadline: the sweep resolves the arm no later than here.
	armDeadline := deferredAt.Add(cfg.ArmTTL)
	runDeferred := func() {
		defer deferredRestarts.Add(-1)
		defer cfg.PendingApply.clear()
		ticker := time.NewTicker(cfg.PollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				log.Info("session-aware restart: deferred restart canceled by shutdown")
				restartDeferStallSeconds.Observe(time.Since(deferredAt).Seconds())
				return
			case <-ticker.C:
				// Same deliberate assertion as the pre-decision prune
				// (tracker hygiene, not policy — see above).
				if tr, ok := source.(*sessionStatusTracker); ok {
					pruneFromLister(ctx, tr, cfg.Lister)
				}
				// THE SUPERVISOR'S SWEEP enforces the arm's deadline (the
				// model's Sweep action: the clock tick and the enforcement
				// are ONE observation — an unobserved deadline is no
				// deadline). Past the TTL the arm resolves NOW — execute
				// (the conservative default) or clear-with-reason (the
				// operator's policy). Never silent persistence: the #1342
				// progress-keyed defer ends here; a churning session can
				// no longer hold an armed restart open forever (the
				// interrupted-turn churn).
				if time.Now().After(armDeadline) {
					enforceArmDeadline(ctx, proc, source, cfg, armKey)
					restartDeferStallSeconds.Observe(time.Since(deferredAt).Seconds())
					return
				}
				if !source.anyBusyOrUnknown() {
					log.Info("session-aware restart: all sessions now idle, applying deferred restart")
					stampArmOutcome(cfg, armKey, RestartDeadlineOutcomeExecuted)
					restartDeferStallSeconds.Observe(time.Since(deferredAt).Seconds())
					proc.restart()
					return
				}
				progressing, stalled := source.busyPartitions(cfg.StallBound)
				cfg.PendingApply.refreshBusy(len(progressing) + len(stalled))
				if len(progressing) > 0 {
					// Progress-keyed defer (#1342): a session streaming
					// part output is never a restart candidate, no
					// matter how long the turn runs.
					log.Debug("session-aware restart: deferring, busy sessions progressing",
						zap.Int("progressing", len(progressing)),
						zap.Int("stalled", len(stalled)))
					continue
				}
				stampArmOutcome(cfg, armKey, RestartDeadlineOutcomeExecuted)
				forceInterruptRestart(ctx, proc, stalled, cfg)
				// The force leg of the stall datum (the metric's own
				// contract: applying/forcing/canceling) — a
				// deferred-then-forced restart is the longest-stall
				// case; observe it before the process tears down.
				restartDeferStallSeconds.Observe(time.Since(deferredAt).Seconds())
				return
			}
		}
	}

	deferredRestarts.Add(1)
	if cfg.BgWg != nil {
		cfg.BgWg.Add(1)
		go func() {
			defer cfg.BgWg.Done()
			runDeferred()
		}()
	} else {
		go runDeferred()
	}

	return false
}

// enforceArmDeadline is the supervisor sweep's deadline enforcement (the
// model's Sweep action, the two operator legs): the armed restart's TTL
// passed without the idle window. Either EXECUTE the restart — the
// conservative default: the restart the operator armed happens,
// interrupt-first through the force path (a controlled death is graceful —
// never a kill wearing a controlled costume) — or CLEAR the arm — the
// operator's clear policy: the deferral retires WITHOUT restarting, its
// typed reason on the marker. Both legs are LOUD: a Warn log + the typed
// outcome riding the restart-reason marker + the enforcement metric.
// SILENT is not an option.
func enforceArmDeadline(ctx context.Context, proc restartableProcess, source deferBusySource, cfg restartDecisionConfig, armKey string) {
	outcome := RestartDeadlineOutcomeExecutedOnDeadline
	if cfg.DeadlinePolicy == RestartDeadlinePolicyClear {
		outcome = RestartDeadlineOutcomeClearedOnDeadline
	}
	restartDeadlineEnforcements.WithLabelValues(cfg.DeadlinePolicy, outcome).Inc()
	busy := source.listBusy()
	// Decision-time write (the house rule): the outcome must survive a
	// pod death mid-restart — stamp it BEFORE the process tears down.
	// Keyed to THIS arm: a superseded record is never stamped.
	stampArmOutcome(cfg, armKey, outcome)
	if cfg.DeadlinePolicy == RestartDeadlinePolicyClear {
		log.Warn("session-aware restart: armed restart deadline expired — clearing the arm (operator policy), the restart will NOT fire; the typed reason is on the restart-reason marker",
			zap.Strings("busySessions", busy),
			zap.Duration("armTTL", cfg.ArmTTL),
			zap.String("deadlinePolicy", cfg.DeadlinePolicy),
			zap.String("outcome", outcome))
		return
	}
	log.Warn("session-aware restart: armed restart deadline expired — executing the armed restart (the conservative default), interrupting busy turns first",
		zap.Strings("busySessions", busy),
		zap.Duration("armTTL", cfg.ArmTTL),
		zap.String("deadlinePolicy", cfg.DeadlinePolicy),
		zap.String("outcome", outcome))
	forceInterruptRestart(ctx, proc, busy, cfg)
}

// stampArmOutcome resolves the arm's marker record — the typed reason
// riding the restart marker, never silent. Observability, never a gate:
// failures are logged and counted at the call sites, the restart
// proceeds. No marker path configured (tests, unwired topologies) → no-op.
func stampArmOutcome(cfg restartDecisionConfig, armKey, outcome string) {
	if cfg.DeadlineMarkerPath == "" {
		return
	}
	if err := resolveRestartDeadlineOutcome(cfg.DeadlineMarkerPath, armKey, outcome); err != nil {
		log.Warn("session-aware restart: failed to stamp the arm's deadline outcome on the restart-reason marker",
			zap.String("markerPath", cfg.DeadlineMarkerPath),
			zap.String("outcome", outcome),
			zap.Error(err))
	}
}

// forceInterruptRestart is the #1342 force path: interrupt every busy
// (all stalled — no session progressing) session, give the harness the
// grace window to write terminal part state, then restart (S12:
// interrupt-then-restart; the sessionstate orphan sweep is the backstop
// when the harness ignores the interrupt). Interrupt errors are logged
// and the restart proceeds — a wedged harness must not wedge the
// credential apply with it.
func forceInterruptRestart(ctx context.Context, proc restartableProcess, stalled []string, cfg restartDecisionConfig) {
	log.Warn("session-aware restart: all busy sessions stalled — interrupting turns before force restart",
		zap.Strings("stalledSessions", stalled),
		zap.Duration("graceWindow", cfg.GraceWindow))
	if cfg.Interrupter != nil {
		for _, sid := range stalled {
			callCtx, cancel := context.WithTimeout(ctx, interruptCallTimeout)
			if err := cfg.Interrupter(callCtx, sid); err != nil {
				log.Warn("session-aware restart: interrupt failed (grace expires, restart proceeds)",
					zap.String("session", sid), zap.Error(err))
			}
			cancel()
		}
	}
	grace := time.NewTimer(cfg.GraceWindow)
	defer grace.Stop()
	select {
	case <-ctx.Done():
		log.Info("session-aware restart: force restart canceled by shutdown during grace window")
		return
	case <-grace.C:
	}
	proc.restart()
}

// materializeConfig is the resolved set of filesystem paths used by the
// materialize subcommand and the reload handler. It maps 1:1 onto
// secrets.Paths but lives here so the binary can override defaults via
// environment variables (which the secrets package, by design, does not
// know about).
type materializeConfig struct {
	home            string
	secretsBaseDir  string
	sshDir          string
	agentConfigPath string
	secretsEnvPath  string
	gitCredsPath    string
	// enricherCacheDir is the directory used by the model enricher to cache
	// provider model lists between credential reloads. It must NOT be inside
	// secretsBaseDir because reset() deletes that directory on every Materialize
	// call, which would destroy the cache before it could be used.
	// Default: $HOME/.local/state/llmsafespaces (on the workspace PVC subPath:home,
	// outside SecretsBaseDir and SSHDir, never cleaned by reset()).
	enricherCacheDir string
	// crossUID arms the materializer's cross-uid modes (design 0051 US-4b):
	// the SIDECAR's reload path re-materializes the tool-consumed rt/*
	// stores as uid 2000 while uid-1000 tools stay their readers — files
	// 0640 / dirs 0770 via the shared gid 1000. Set from
	// LLMSAFESPACES_CROSS_UID_FILES (controller wires it on the sidecar
	// only); every other construction keeps the owner-only modes.
	crossUID bool
	// stagingDir is the R2b staging tree root (see toPaths).
	stagingDir string
}

func (c materializeConfig) toPaths() secrets.Paths {
	staging := c.stagingDir
	if staging == "" {
		staging = stagingDirFor(c.secretsEnvPath, c.crossUID)
	}
	return secrets.Paths{
		Home:            c.home,
		SecretsBaseDir:  c.secretsBaseDir,
		SSHDir:          c.sshDir,
		AgentConfigPath: c.agentConfigPath,
		SecretsEnvPath:  c.secretsEnvPath,
		GitCredsPath:    c.gitCredsPath,
		StagingDir:      staging,
	}
}

// deliveryFromCfg builds the file-class delivery applier for contexts
// where the materializer runs as the CONSUMING uid (single-container boot
// and reload — crossUID false): it applies the just-published staging
// manifest directly, writing the same ledger the supervisor's pull side
// uses, so revocation stays exact across every writer (R2b, #1165).
func (c materializeConfig) deliveryFromCfg() fileDelivery {
	return fileDelivery{
		roots: []string{c.sshDir, c.secretsBaseDir, filepath.Dir(c.gitCredsPath)},
		ledgerPath: func() string {
			if v := os.Getenv(fileDeliveryLedgerEnvOverride); v != "" {
				return v
			}
			return filepath.Join(filepath.Dir(c.secretsEnvPath), "spawn-files-ledger.json")
		}(),
		sshDir: c.sshDir,
	}
}

// loadMaterializeConfig resolves filesystem paths. It honors the same
// LLMSAFESPACES_* env-var overrides used by the test suite; in production
// no overrides are set and defaults match the runtime pod layout.
//
// US-35.7: credential paths point to /sandbox-runtime (tmpfs) so reset()
// operates on tmpfs targets, not PVC-side symlinks. The symlinks are created
// by the credential-setup init container and point into the same tmpfs paths.
func loadMaterializeConfig() materializeConfig {
	home := envOrDefault("HOME", "/home/sandbox")
	return materializeConfig{
		home:             home,
		secretsBaseDir:   envOrDefault("LLMSAFESPACES_SECRETS_BASE_DIR", agentd.SecretsBasePath),
		sshDir:           envOrDefault("LLMSAFESPACES_SSH_DIR", "/sandbox-runtime/rt/ssh"),
		agentConfigPath:  envOrDefault("LLMSAFESPACES_AGENT_CONFIG_PATH", agentd.AgentConfigPath),
		secretsEnvPath:   envOrDefault("LLMSAFESPACES_SECRETS_ENV_PATH", agentd.SecretsEnvPath),
		gitCredsPath:     envOrDefault("LLMSAFESPACES_GIT_CREDS_PATH", "/sandbox-runtime/rt/git-credentials"),
		enricherCacheDir: envOrDefault("LLMSAFESPACES_ENRICHER_CACHE_DIR", home+"/.local/state/llmsafespaces"),
		crossUID:         os.Getenv("LLMSAFESPACES_CROSS_UID_FILES") == "1",
	}
}

// stagingDirFor resolves the R2b staging root: explicit override first;
// sidecar contexts (crossUID) stage on the roomy shared tmpfs; otherwise
// beside the env file (same tmpfs in production, and tests that override
// the env path get an isolated staging tree for free).
func stagingDirFor(envPath string, crossUID bool) string {
	if v := os.Getenv(stagingDirEnvOverride); v != "" {
		return v
	}
	if crossUID {
		return "/sandbox-runtime/staged-secret-files"
	}
	return filepath.Join(filepath.Dir(envPath), "staged-secret-files")
}

func envOrDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// runMaterializeCommand implements the `materialize` subcommand.
//
// Exit codes:
//
//	0 — secrets file applied successfully (every secret either Materialized
//	    or Skipped). Skipped is not a failure: it means the input was
//	    structurally rejected, which is the security policy.
//	0 — secrets file is absent. Pods without user-supplied credentials
//	    boot normally.
//	2 — input file is unreadable or unparseable.
//	3 — at least one secret failed to apply due to an I/O error.
//
// The reason for distinguishing 2 from 3 is operability: 2 means the
// controller wrote a malformed secrets.json (bug in the API server); 3
// means the node filesystem is misbehaving (e.g. tmpfs full).
func runMaterializeCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("materialize", flag.ContinueOnError)
	fs.SetOutput(stderr)
	from := fs.String("from", "/sandbox-cfg/secrets.json", "path to secrets.json")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	cfg := loadMaterializeConfig()
	// #2167: the write stage is harness-keyed at the ONE selection
	// point (boot_harness.go — newMaterializeBootChain): opencode keeps
	// the legacy direct-write sequence byte-for-byte; pi routes every
	// source through the pi ConfigWriter so the config lands where pi
	// reads it. This function stays harness-blind. An unknown harness
	// value is the hard failure (#2222 gap 1): exit 3, kubelet surfaces
	// CrashLoopBackOff with the typed reason — never the opencode write
	// sequence against a harness this build does not know.
	chain, chainErr := newMaterializeBootChain(cfg, os.Getenv, stderr)
	if chainErr != nil {
		return 3
	}
	anchorPath := revAnchorPath(cfg.toPaths().SecretsEnvPath)

	// Load the base batch from the bootstrap-written file — a v2 envelope
	// (entries + revision) or the legacy bare array. Absent is the
	// zero-credential / pre-first-bind state and is handled as an empty
	// batch below.
	baseFile, err := secrets.LoadBatchFile(*from)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) && !strings.Contains(err.Error(), "no such file") {
			_, _ = fmt.Fprintf(stderr, "materialize: %v\n", err)
			return 2
		}
		baseFile = secrets.BatchFile{}
	}

	// US-70.5: the reload-cache replay is gone — the batch file IS the
	// durable state. The resync pull overwrites it atomically on every
	// applied revision, so a container restart re-materializes by applying
	// the same file (the #443 scenario, now by pull).
	secretsList, effectiveRev := baseFile.Secrets, baseFile.Revision

	// W2 apply-guard: a PULLED batch whose seq is ≤ the seq recorded as
	// applied must not re-materialize (idempotent-equal is a no-op; a lower
	// seq is a stale/out-of-order replica race). Legacy effective batches
	// (no revision — pushes, overlays) bypass the guard below and
	// invalidate the anchor. Pod death wipes anchor and state together, so
	// a present anchor always describes present state.
	if effectiveRev != nil {
		if anchor, aErr := readRevAnchor(anchorPath); aErr == nil && anchor.AppliedSeq > 0 && effectiveRev.Seq <= anchor.AppliedSeq {
			_, _ = fmt.Fprintf(stderr, "materialize: batch seq %d not newer than applied seq %d — keeping applied state\n",
				effectiveRev.Seq, anchor.AppliedSeq)
			return 0
		}
	}

	if len(secretsList) == 0 {
		// No credentials at all (first boot, zero-credential user, and no
		// prior reload). The pre-boot relay step still applies — a
		// zero-credential user is exactly the relay audience (free models,
		// no own providers) and their default may be relay-qualified. Then
		// the workspace default model is applied so the default model is
		// written where the harness reads it (resolved against the
		// now-complete provider map — same order as the main path below;
		// the #912 review e2e caught the early path resolving BEFORE the
		// relay block).
		if !chain.ApplyPreBootRelay(stderr, log) {
			return 3
		}
		chain.ApplyWorkspaceModel(*from)
		setRevAnchorAfterApply(anchorPath, effectiveRev, stderr)
		return 0
	}

	m := &secrets.Materializer{FS: secrets.RealFS(), Paths: cfg.toPaths(), CrossUID: cfg.crossUID, Revision: effectiveRev}
	result, err := m.Materialize(secretsList)
	reportResult(stderr, result)

	if err != nil && !errors.Is(err, secrets.ErrPartialFailure) {
		_, _ = fmt.Fprintf(stderr, "materialize: %v\n", err)
		return 3
	}

	// R2b (#1165): the materialize subcommand runs as the CONSUMING uid
	// (single-container boot; the sidecar materializes in-process), so it
	// delivers the staged manifest directly — same applier, same ledger as
	// the supervisor's pull side. Boot keeps today's synchronous
	// file-present guarantee (#443/#1087); ownership is by construction.
	if dErr := deliverStaged(cfg); dErr != nil {
		_, _ = fmt.Fprintf(stderr, "materialize: file delivery: %v\n", dErr)
		return 3
	}

	// Enrich staged providers that have a custom BaseURL but no model list.
	// This fetches the live model list from the provider's /models endpoint
	// (e.g. ai.thekao.cloud/v1/models) so the harness uses the correct model IDs
	// instead of its internal hardcoded list. Results are cached to cacheDir
	// for providerModelCacheTTL so pod restarts don't re-fetch unnecessarily.
	httpClient := &http.Client{Timeout: 15 * time.Second}
	m.EnrichProviders(enrichProviderModels(context.Background(), cfg.enricherCacheDir, httpClient))

	// Write the provider set (with credentials) + the MCP servers section
	// where the harness reads them, then the pre-boot relay block, then the
	// workspace default model. Order matters: providers → MCP → relay →
	// model — the default model may be qualified against the relay provider
	// ("opencode-relay/<model>" — SetModel persists that form when the user
	// picks a free model while relay is injected); resolving the default
	// against a provider map that does not yet include it would omit the
	// model and warn on every HEALTHY relay boot (#912).
	//
	// The chain (boot_harness.go) keys each step's mechanics on the
	// harness: opencode flushes agent-config.json + merges the opencode
	// auth store (byte parity with the pre-#2167 sequence); pi applies
	// the AgentConfigInput sources through the pi writer, whose
	// rendering lands credentials in models.json/auth.json — Am. 3a: no
	// opencode auth-store call runs on the pi arm.
	if err := chain.ApplyProviders(m, stderr); err != nil {
		return 3
	}

	chain.ApplyMCPServers(m, stderr)

	if !chain.ApplyPreBootRelay(stderr, log) {
		return 3
	}

	// Apply workspace-level default model if present. This file is
	// written by the API server alongside secrets.json. Runs AFTER the
	// pre-boot relay step so the provider map already includes the relay
	// provider when the default is relay-qualified (see the ordering note
	// above).
	chain.ApplyWorkspaceModel(*from)

	if result != nil && result.HasFailures() {
		// Some I/O failure already logged via reportResult; exit 3 so the
		// runtime entrypoint can surface this to kubelet (CrashLoopBackOff
		// rather than silent partial-credential boot).
		return 3
	}

	// Skips are intentional; do not fail the boot.
	setRevAnchorAfterApply(anchorPath, effectiveRev, stderr)
	return 0
}

// reportResult writes a human-readable per-secret summary to stderr so
// `kubectl logs <pod>` operators see materialization outcomes.
func reportResult(w io.Writer, r *secrets.MaterializeResult) {
	if r == nil {
		return
	}
	mat, skip, fail := r.Counts()
	_, _ = fmt.Fprintf(w, "materialize: %d materialized, %d skipped, %d failed\n", mat, skip, fail)
	for _, sr := range r.Results {
		if sr.Outcome == secrets.OutcomeMaterialized {
			continue
		}
		_, _ = fmt.Fprintf(w, "  - %s/%s: %s — %s\n", sr.Type, sr.Name, sr.Outcome, sr.Reason)
	}
}

// applyWorkspaceConfig reads workspace-config.json (sibling to secrets.json)
// and merges the default model into the agent config file. This ensures the
// workspace's model selection survives pod restarts.
//
// DefaultModel is stored as either the qualified form ("providerID/modelID"
// — what SetModel persists when the catalog resolves the selection) or the
// legacy flat form ("glm-5.1"). opencode requires the fully-qualified form
// in agent-config.json; the qualified form is verified against the provider
// map (deterministic), the flat form is resolved by scan.
//
// If no provider claims the model, the model key is OMITTED entirely and a
// warning marker is written beside agent-config.json (ModelResolutionWarningPath)
// so agentd's health endpoints can tell the user. Writing the flat ID was the
// 2026-08-16 incident: opencode parses a bare ID as providerID with an EMPTY
// modelID, and every prompt in every session failed with
// "ProviderModelNotFoundError: Model not found: <flat>/." until the pod was
// rebuilt. Omitted, opencode applies its own default and prompts keep working;
// the selection self-heals on the next boot where the provider exists again
// (e.g. the relay injector succeeds).
// applyPreBootRelay runs the 2026-06-23 cold-start optimization (item #1a,
// Phase C): pre-render the relay-provider block in agent-config.json BEFORE
// opencode is started, eliminating the in-pod opencode-restart cycle that
// startRelayInjector imposes when called after opencode is running (saves
// ~6-8s per cold start AND every resume). Shared by the main materialize
// path and the zero-credential early path — both must write the relay
// provider before applyWorkspaceConfig resolves a possibly relay-qualified
// default against the provider map (#912 review e2e).
//
// Inputs (all controlled by the controller's pod_builder):
//   - $INFERENCE_RELAY_BASEURL: relay URL with embedded path-secret.
//     Empty → no-op (relay disabled cluster-wide).
//   - /sandbox-cfg/free-models.json: cluster-wide free-models catalog
//     dropped by the credential-setup init container. Absent → no-op
//     (Phase A refresher hasn't published yet, or it's disabled);
//     the in-pod startRelayInjector will run after opencode boots.
//   - $HOME/.local/opencode/auth.json: bypass check for personal
//     opencode key. Skipped if the user is paying for direct Zen.
//
// Outcome is logged but not fatal; returns false ONLY on a hard failure
// (catalog read or agent-config write), which the caller turns into exit 3
// (the same as a secrets I/O failure) so kubelet sees CrashLoop on a real
// bug. The MCP entry stamped by the pre-boot writer must carry the Basic
// credential (#847) — /v1/mcp rejects unauthenticated JSON-RPC. The
// password resolves through resolveMaterializePassword (#2169): the file
// channel (the credential-setup init installs /sandbox-cfg/password
// BEFORE invoking materialize, pod_builder.go, pinned by
// TestInitContainerScript — the uid-1000/single-container doctrine) or,
// when that file is unreadable (the sidecar's uid-2000 space cannot read
// the 0600 uid-1000 file), the controller-wired sidecar env credential —
// the same Secret through the sidecar's documented channel
// (sidecar_mode.go's file header: "Credentials arrive via ENV"). A read
// that fails on BOTH channels stamps a DISABLED entry (never an enabled
// one that would 401) and logs; the unconditional boot-time re-stamp in
// ensureBootAgentConfig (before startManagedProcess) re-applies the
// credentialed entry, so the failure self-heals within the boot.
// passwordFileTestPath is the in-process override for the materialize
// password file path (the freeModelsTestPath pattern): production reads
// the const agentd.PasswordPath; tests point it at a temp path so the
// read's success/failure arms are deterministic regardless of the
// machine running the suite.
var passwordFileTestPath string

// effectivePasswordFilePath honors the test override, else the const.
func effectivePasswordFilePath() string {
	if passwordFileTestPath != "" {
		return passwordFileTestPath
	}
	return agentd.PasswordPath
}

// resolveMaterializePassword resolves the workspace password for the
// materialize context's platform blocks (#2169). The FILE channel
// (/sandbox-cfg/password, 0600 uid-1000, installed by the platform-init)
// is the single-container doctrine and stays primary; the SIDECAR's
// uid-2000 space cannot read that file cross-uid, and its documented
// credential channel is ENV (AGENTD_SIDECAR_PASSWORD, wired by the
// controller from the same Secret — sidecar_mode.go's file header).
// File-first, env-fallback: the single-container topology is unchanged
// (the env is unset there), and sidecar pods resolve the credential
// instead of stamping the platform MCP entry disabled. The resolution
// is harness-blind — the topology carries the choice, never the
// harness (the #2169 read-parity pin). Neither channel → the original
// file error (the caller stamps the disabled entry and warns).
func resolveMaterializePassword() (string, error) {
	return resolveAgentPasswordFrom(effectivePasswordFilePath(), os.Getenv)
}

// resolveAgentPasswordFrom is resolveMaterializePassword's testable
// core: read the file at path; on failure fall back to the sidecar env
// credential; failing both, surface the original file error.
func resolveAgentPasswordFrom(path string, getenv func(string) string) (string, error) {
	pw, err := readAgentPasswordFromPath(path)
	if err == nil {
		return pw, nil
	}
	if env := getenv(sidecarEnvPassword); env != "" {
		return env, nil
	}
	return "", err
}

func applyPreBootRelay(stderr io.Writer, cfg materializeConfig, log *zap.Logger) bool {
	preBootPW, pwErr := resolveMaterializePassword()
	if pwErr != nil {
		_, _ = fmt.Fprintf(stderr, "materialize: password read failed, MCP entry stamped disabled: %v\n", pwErr)
	}
	if outcome, err := applyRelayConfigPreBoot(
		os.Getenv("INFERENCE_RELAY_BASEURL"),
		preBootAuthJSONPath(cfg.home),
		cfg.toPaths().AgentConfigPath,
		preBootPW,
		log,
	); err != nil {
		_, _ = fmt.Fprintf(stderr, "materialize: pre-boot relay (%s): %v\n", outcome, err)
		return false
	} else if outcome != "skipped_no_relay_url" && outcome != "skipped_no_catalog" {
		// Useful operability signal in pod logs.
		_, _ = fmt.Fprintf(stderr, "materialize: pre-boot relay outcome=%s\n", outcome)
	}
	return true
}

func applyWorkspaceConfig(agentConfigPath, secretsPath string) {
	// workspace-config.json lives alongside secrets.json in /sandbox-cfg/
	dir := filepath.Dir(secretsPath)
	configPath := filepath.Join(dir, "workspace-config.json")

	data, err := os.ReadFile(configPath)
	if err != nil {
		// Absent config: nothing is substituted, so a marker from an
		// earlier run is stale — remove it (same reasoning as the
		// empty-default early return below).
		_ = os.Remove(modelResolutionWarningPath(filepath.Dir(agentConfigPath)))
		return // absent = no workspace config to apply
	}

	var wsCfg struct {
		DefaultModel string `json:"defaultModel"`
	}
	if json.Unmarshal(data, &wsCfg) != nil || wsCfg.DefaultModel == "" {
		// No default selected (or config unreadable as JSON): any warning
		// marker from an earlier boot is stale — nothing is being
		// substituted, so it must not keep rendering (review round 2).
		_ = os.Remove(modelResolutionWarningPath(filepath.Dir(agentConfigPath)))
		return
	}

	// Read existing agent config (written by FlushProviders above).
	var cfg map[string]json.RawMessage
	existing, err := os.ReadFile(agentConfigPath)
	if err == nil && len(existing) > 0 {
		_ = json.Unmarshal(existing, &cfg)
	}
	if cfg == nil {
		cfg = map[string]json.RawMessage{}
	}

	// Resolve providerID from the provider map so opencode gets the fully-
	// qualified "providerID/modelID" form it requires. The provider map is
	// written by FlushProviders (called just before this function), so all
	// user-configured providers are already present.
	model, ok := resolveModelWithProvider(cfg, wsCfg.DefaultModel)

	warnPath := modelResolutionWarningPath(filepath.Dir(agentConfigPath))
	if !ok {
		// Unresolvable against THIS boot's provider set (flat unclaimed, or
		// qualified with an absent provider — e.g. relay-only default while
		// the injector failed). Omit the key (opencode falls back to its
		// default) and record the warning for the health endpoints. Delete
		// any stale model key — an unverifiable value here is guaranteed
		// poison (incident 2026-08-16 and its qualified follow-up).
		delete(cfg, "model")
		writeModelResolutionWarning(warnPath, wsCfg.DefaultModel)
	} else {
		modelJSON, _ := json.Marshal(model)
		cfg["model"] = modelJSON
		// Clear any warning from a previous boot: the default resolved.
		_ = os.Remove(warnPath)
	}

	if _, ok := cfg["$schema"]; !ok {
		schemaJSON, _ := json.Marshal("https://opencode.ai/config.json")
		cfg["$schema"] = schemaJSON
	}

	merged, _ := json.MarshalIndent(cfg, "", "  ")
	_ = os.WriteFile(agentConfigPath, merged, 0o640) //nolint:gosec // G306: design 0051 §D1 cross-uid boot file — group-read by necessity (shared gid 1000), documented T2 exception
}

// modelResolutionWarningPath places the marker beside agent-config.json on
// the /sandbox-runtime tmpfs (same directory convention as the config itself).
func modelResolutionWarningPath(agentConfigDir string) string {
	return filepath.Join(agentConfigDir, filepath.Base(agentd.ModelResolutionWarningPath))
}

// writeModelResolutionWarning records the unresolvable default model. The
// marker survives container restarts (tmpfs emptyDir) and is wiped on pod
// death — exactly the lifetime of the agent-config.json it describes. A
// write failure is non-fatal: the config was still written correctly; only
// the user-visible warning is lost.
func writeModelResolutionWarning(path, defaultModel string) {
	payload := struct {
		DefaultModel string `json:"defaultModel"`
	}{DefaultModel: defaultModel}
	merged, err := json.Marshal(payload)
	if err != nil {
		return
	}
	_ = os.WriteFile(path, merged, 0o640) //nolint:gosec // G306: design 0051 §D1 cross-uid marker — group-read (sidecar 2000 writes, supervisor/sidecar 1000-gid reads)
}

// applyMCPServersToConfig reads the current agent-config.json (written by
// FlushProviders), injects the "mcp" section from staged MCP servers, and
// writes it back. Mirrors applyWorkspaceConfig's read-modify-write pattern.
// No-op when servers is empty (byte-equivalent to pre-Epic-53 output).
func applyMCPServersToConfig(agentConfigPath string, servers []secrets.StagedMCPServer) {
	if len(servers) == 0 {
		return
	}

	var cfg map[string]json.RawMessage
	existing, err := os.ReadFile(agentConfigPath)
	if err == nil && len(existing) > 0 {
		_ = json.Unmarshal(existing, &cfg)
	}
	if cfg == nil {
		cfg = map[string]json.RawMessage{}
	}

	mcp := make(map[string]any, len(servers))
	for _, srv := range servers {
		mcp[srv.Name] = secrets.RenderOpencodeMCPServerEntry(srv)
	}

	mcpJSON, _ := json.Marshal(mcp)
	cfg["mcp"] = mcpJSON

	if _, ok := cfg["$schema"]; !ok {
		schemaJSON, _ := json.Marshal("https://opencode.ai/config.json")
		cfg["$schema"] = schemaJSON
	}

	merged, _ := json.MarshalIndent(cfg, "", "  ")
	_ = os.WriteFile(agentConfigPath, merged, 0o640) //nolint:gosec // G306: design 0051 §D1 cross-uid boot file — group-read by necessity (shared gid 1000), documented T2 exception
}

// resolveModelWithProvider resolves the workspace default model against the
// provider map in agent-config.json.
//
// Returns ("providerID/modelID", true) when the model can be served this
// boot:
//   - a flat modelID claimed by some provider's models map → qualified,
//   - an already-qualified "providerID/modelID" whose provider entry exists
//     → passed through (provider presence is the check we can actually make;
//     SetModel persisted this form precisely so boot resolution is
//     deterministic).
//
// Returns ("", false) when NO provider in this boot's config can serve the
// model — flat unclaimed, qualified with an absent provider entry, missing
// or malformed provider map. The caller must OMIT the model key in that
// case: writing either form unverifiable poisons opencode's model
// resolution (incident 2026-08-16 and its qualified follow-up).
func resolveModelWithProvider(cfg map[string]json.RawMessage, modelID string) (string, bool) {
	if modelID == "" {
		return "", false
	}

	providerRaw, ok := cfg["provider"]
	if !ok {
		return "", false
	}

	// provider map shape: {"providerID": {"models": {"modelID": {...}, ...}, ...}, ...}
	var providers map[string]struct {
		Models map[string]json.RawMessage `json:"models"`
	}
	if json.Unmarshal(providerRaw, &providers) != nil {
		return "", false
	}

	// Already qualified: deterministic — the provider entry either
	// exists in this boot's config WITH the model in its models map, or
	// the default is unusable this boot. #1300 fix-design 2(b):
	// provider-existence alone passed STALE qualified defaults through
	// (a re-render after an allowlist change kept pinning a model the
	// provider no longer lists) — both forms must verify the model.
	// Split on the FIRST "/" — opencode's own routing convention (a
	// bare ID parses as first-segment provider + empty modelID, per the
	// incident), so a catalog-sourced value like
	// "openrouter/anthropic/claude-sonnet" means provider "openrouter",
	// model "anthropic/claude-sonnet".
	// The empty-tail guard ("a/") rejects the incident's own parse shape
	// (provider + EMPTY modelID) rather than passing it downstream.
	if idx := strings.Index(modelID, "/"); idx > 0 && idx < len(modelID)-1 {
		if p, exists := providers[modelID[:idx]]; exists {
			// Providers WITH an allowlist (models map present) must
			// claim the model — provider existence alone would pass
			// stale qualified defaults after an allowlist change.
			// Providers WITHOUT one (first-party keys — catalog-sourced
			// models) cannot be verified config-side; existence stands.
			if len(p.Models) == 0 {
				return modelID, true
			}
			if _, found := p.Models[modelID[idx+1:]]; found {
				return modelID, true
			}
		}
		return "", false
	}

	// Flat: scan providers for one that claims the model.
	for providerID, p := range providers {
		if _, found := p.Models[modelID]; found {
			return providerID + "/" + modelID, true
		}
	}
	return "", false
}

// applySecretsDeps bundles the runtime dependencies that
// applySecretsBatch needs beyond the materialize config. Grouping them
// in a struct keeps the pipeline signature stable as dependencies are
// added and makes call sites self-documenting.
type applySecretsDeps struct {
	// Proc is the supervised opencode process. May be nil in tests; in
	// production it is a *managedProcess (or the sidecar restarter) so
	// the pipeline can restart opencode after env/llm secret changes.
	Proc restartableProcess

	// OpencodePassword is the Basic-auth password every request to opencode
	// (PUT /auth/:providerID, POST /instance/dispose) must carry. Production
	// reads /sandbox-cfg/password at startup; tests pass "" since they
	// either skip the credential push (no llm-provider in the batch) or
	// stub the URL to a server that does not enforce auth.
	OpencodePassword string
	// ControlPlanePassword is the design-0051 §D1 agentdPassword: the
	// Basic secret accepted (alongside the workspace password) on the
	// control-plane surface. Empty in single-container mode.
	ControlPlanePassword string

	// Tracker is the SSE session-status tracker. May be nil.

	Tracker *sessionStatusTracker

	// BgCtx is the agentd background-goroutine context. The deferred-restart
	// goroutine selects on it so it is canceled at shutdown (H1a). When
	// nil, context.Background() is used (goroutine lives until restart fires
	// or the stall-bound force path elapses — tests only).
	BgCtx context.Context

	// BgWg tracks background goroutines for clean shutdown. The deferred-
	// restart goroutine registers here so main's shutdown waits for it
	// before proc.stop() (H1c). May be nil (tests only).
	BgWg *sync.WaitGroup

	// Lister probes opencode's /session endpoint for the live session list.
	// Used by the deferred-restart goroutine to prune stale busy entries
	// (C2a) — when opencode dies mid-busy and respawns, the tracker retains
	// a stale busy entry for a session that no longer exists. May be nil
	// (pruneFromLister is a no-op in that case).
	Lister sessionLister

	// Interrupter issues the Act interrupt per busy session on the force
	// path (#1342 S12: interrupt-then-restart, never a raw kill). May be
	// nil (force path degrades to direct restart).
	Interrupter sessionInterrupter

	// PendingApply, when non-nil, surfaces the deferred credential apply
	// on healthz → the Workspace CredentialsApplyPending condition
	// (#1342 item 4). May be nil.
	PendingApply *pendingApplyTracker

	// AgentConfigWriter is the seam platform code holds after
	// construction. It only knows the agent.AgentConfigWriter
	// interface — never the concrete opencode type.
	AgentConfigWriter agent.AgentConfigWriter

	// StageCredentials is the harness-keyed live-agent credential
	// staging seam (#2167 Am. 3a): how a provider credential batch is
	// pushed to the RUNNING harness process. opencode PUTs to the live
	// auth store; pi is a no-op — children read config at spawn, so the
	// writer's Providers Apply above (models.json/auth.json rendering)
	// IS the staging. Constructed at the harness-selection point
	// (newCredentialStager); nil = the opencode arm (call-site legacy,
	// preserved for tests that construct applySecretsDeps directly).
	StageCredentials credentialStager

	// RestartReasonMarkerPath overrides where the restart-reason marker is
	// written. Empty falls back to the package const RestartReasonMarkerPath
	// (production). Tests inject a path under t.TempDir() (or a sabotaged
	// path) to assert marker-write behavior without polluting /workspace.
	RestartReasonMarkerPath string
}

// applySecretsOutcome is the post-pipeline result shared by every
// secrets-batch applier (the resync pull).
type applySecretsOutcome struct {
	result    *secrets.MaterializeResult
	restarted bool
}

// applyHTTPError is the pipeline's failure shape: an HTTP status plus
// the message the caller's error body carries.
type applyHTTPError struct {
	status  int
	message string
}

func (e *applyHTTPError) Error() string { return e.message }

// applySecretsBatch is the ONE post-parse secrets pipeline: materialize
// → staged file delivery → provider enrichment → AgentConfigWriter.Apply
// → StageCredentials → (anchor) → session-aware restart decision. The
// resync pull is the entry path (US-70.3): rev != nil anchors post-apply
// so reading it back yields the applied truth (I4); a legacy bare-array
// envelope (rev == nil, pre-US-70.2 file or mixed-fleet response)
// bypasses the guard and removes the anchor.
func applySecretsBatch(ctx context.Context, cfg materializeConfig, deps applySecretsDeps, batch []secrets.Secret, rev *sec.BatchRevision) (applySecretsOutcome, *applyHTTPError) {
	proc := deps.Proc
	tracker := deps.Tracker
	lister := deps.Lister
	markerPath := deps.RestartReasonMarkerPath
	if markerPath == "" {
		markerPath = markerPathFromEnv()
	}

	// Serialize the materialize → enrich → flush → re-merge sequence.
	// Concurrent reloads (from two API replicas or parallel credential binds)
	// race through Materializer.reset() which RemoveAlls SecretsBaseDir and
	// SSHDir and appendFiles to SecretsEnvPath — producing duplicate env var
	// entries and interleaved agent-config.json writes. The restart at the
	// end is excluded from the lock to avoid holding it during the ~5s SIGTERM
	// window.
	applyMu.Lock()

	m := &secrets.Materializer{FS: secrets.RealFS(), Paths: cfg.toPaths(), CrossUID: cfg.crossUID, Revision: rev}
	result, mErr := m.Materialize(batch)

	// A legacy batch: whatever revisioned pull the live state came
	// from, the legacy set supersedes it — invalidate the anchor
	// (US-70.2 W2: legacy batches bypass the guard and reset the marker
	// to unknown) so the served spawn revs and the next boot's guard
	// describe the applied set, not a stale pull. A revisioned apply
	// anchors at the END (post-apply truth).
	if rev == nil && (mErr == nil || errors.Is(mErr, secrets.ErrPartialFailure)) {
		removeRevAnchor(revAnchorPath(cfg.toPaths().SecretsEnvPath))
	}

	// R2b (#1165): single-container reload (crossUID false) runs as
	// the consuming uid — deliver now. Sidecar reload only STAGES;
	// the uid-1000 supervisor pull delivers at the next spawn.
	if mErr == nil || errors.Is(mErr, secrets.ErrPartialFailure) {
		if dErr := deliverStaged(cfg); dErr != nil {
			applyMu.Unlock()
			log.Error("secrets apply: file delivery failed", zap.Error(dErr))
			return applySecretsOutcome{}, &applyHTTPError{http.StatusInternalServerError, dErr.Error()}
		}
	}

	if mErr != nil && !errors.Is(mErr, secrets.ErrPartialFailure) {
		applyMu.Unlock()
		log.Error("secrets apply: materialize failed", zap.Error(mErr))
		return applySecretsOutcome{}, &applyHTTPError{http.StatusInternalServerError, mErr.Error()}
	}
	if result == nil {
		result = &secrets.MaterializeResult{}
	}

	// Enrich custom-endpoint providers with their live model list (same as
	// the boot-time materialize path). On reload, any cached model list is
	// reused so this is typically instant.
	reloadHTTPClient := &http.Client{Timeout: 15 * time.Second}
	m.EnrichProviders(enrichProviderModels(ctx, cfg.enricherCacheDir, reloadHTTPClient))

	// Convert the staged llm-provider secrets into agent-neutral
	// entries and update the ConfigWriter. The writer is the sole
	// writer of the agent config — it merges the new providers with
	// any existing model and relay config, then writes atomically.
	// This eliminates the four-writer race that previously required a
	// manual relay re-merge after FlushProviders. #2193: the
	// interchange view is harness-keyed at the ONE selection point
	// (providerInterchangeEntries — boot_harness.go) and the seam
	// carries typed entries — each arm's writer renders its own
	// format; the pi arm additionally carries the auth-store-delivered
	// credentials through the writer.
	entries, viewErr := providerInterchangeEntries(m.StagedProviders(), os.Getenv)
	if viewErr != nil {
		// Fail-closed (#2222 gap 1): the provider source is NOT
		// written against a harness whose interchange view is unknown
		// — the typed refusal is loud, and the next resync retries.
		log.Error("secrets apply: refusing the provider write on an unknown harness (fail-closed)",
			zap.Error(viewErr))
		entries = nil
	}
	if entries != nil && deps.AgentConfigWriter != nil {
		// Build a single partial-update input carrying the
		// sources this caller owns (providers + MCP servers).
		// The AgentConfigWriter merges these onto the model and
		// relay sources already on the writer (set at boot by
		// applyWorkspaceConfig and by the relay injector
		// respectively). Each non-nil field updates one source;
		// the writer's state for the others is preserved.
		input := agent.AgentConfigInput{
			Providers: &agent.AgentProvidersChange{Providers: entries},
		}

		// Stage MCP servers (US-53.8): convert materializer's
		// staged entries to the agent-layer type, then Apply
		// merges them into the "mcp" section of
		// agent-config.json via the opencode adapter.
		stagedMCP := m.StagedMCPServers()
		if len(stagedMCP) > 0 {
			entries := make([]agent.MCPServerEntry, len(stagedMCP))
			for i, s := range stagedMCP {
				entries[i] = agent.MCPServerEntry{
					Name: s.Name, Transport: s.Transport, URL: s.URL,
					Command: s.Command, Args: s.Args, TimeoutMs: s.TimeoutMs,
					Env: s.Env, Headers: s.Headers,
				}
			}
			input.MCPServers = &agent.MCPServerChange{Servers: entries}
		} else {
			input.MCPServers = &agent.MCPServerChange{}
		}

		if _, err := deps.AgentConfigWriter.Apply(input); err != nil {
			// C1 regression fix: reset() already deleted agent-config.json.
			// If Apply fails (e.g. disk full), the file is ABSENT. Restarting
			// opencode now would boot with no provider config — silent credential
			// loss. Abort with 500 (matching the old FlushProviders failure path)
			// so the running opencode keeps its in-memory config.
			applyMu.Unlock()
			log.Error("secrets apply: agent-config writer Apply failed", zap.Error(err))
			return applySecretsOutcome{}, &applyHTTPError{http.StatusInternalServerError, "agent-config apply: " + err.Error()}
		}
	}

	// Anchor a revisioned apply at the END of the locked pipeline —
	// still UNDER applyMu (validation m1): the anchor then describes
	// state that is fully materialized, delivered and staged, and no
	// concurrent apply can interleave between the pipeline and the
	// anchor write (previously the post-Unlock window let a later
	// legacy push invalidate or a parallel apply overwrite the anchor
	// this apply was about to write). The restart below deliberately
	// stays OUTSIDE the lock; it holds no window the anchor write can
	// land in (lock-order: anchor write takes no locks beyond the
	// filesystem). A partial materialize failure does not anchor
	// (mirrors the subcommand: the guard must never vouch for a
	// partially-applied batch).
	if rev != nil && !result.HasFailures() {
		setRevAnchorAfterApply(revAnchorPath(cfg.toPaths().SecretsEnvPath), rev, os.Stderr)
	}

	// Restart-gate bookkeeping — still UNDER applyMu, alongside the rev
	// anchor above (review finding 1, PR #2011, round 2): the gate read,
	// compare, and anchor write must serialize with the pipeline in apply
	// order. The window between applyMu.Unlock() and a post-unlock gate
	// write is seconds-wide in practice (the StageCredentials block below
	// blocks on a real HTTP POST to opencode whenever the batch carries
	// llm-provider entries) — an apply parked there let a LATER apply's
	// anchor land first and then overwrote it with an OLDER payload
	// identity, so a re-apply of that older payload was wrongly suppressed
	// while the child's env held the newer one. The gate only does tmpfs
	// file I/O (the same class as the rev-anchor write); the restart
	// DECISION itself stays OUTSIDE the lock below (the ~5s SIGTERM window
	// must not hold applyMu) and consumes suppressRestart from here.
	payloadHash := restartPayloadHash(batch)
	payloadPath := restartPayloadPath(cfg.toPaths().SecretsEnvPath)
	suppressRestart := false
	if proc != nil && shouldRestart(batch) {
		if prior, rErr := readRestartPayloadHash(payloadPath); rErr == nil && prior != "" && prior == payloadHash {
			suppressRestart = true
			log.Info("secrets apply: restart-relevant payload unchanged since last apply; suppressing agent restart",
				zap.String("payloadHash", payloadHash[:min(12, len(payloadHash))]))
		} else if rErr != nil && !os.IsNotExist(rErr) {
			log.Warn("secrets apply: restart-payload hash unreadable; restart proceeds ungated", zap.Error(rErr))
		}
		// Persist the payload identity only when the applied state is
		// complete — a partial apply must not anchor a hash the on-disk
		// state cannot vouch for (mirrors the rev-anchor semantics). When
		// suppressed this is an idempotent rewrite of the same hash.
		if payloadHash != "" && !result.HasFailures() {
			if wErr := writeRestartPayloadHash(payloadPath, payloadHash); wErr != nil {
				log.Warn("secrets apply: failed to persist restart-payload hash", zap.Error(wErr))
			}
		}
	}

	applyMu.Unlock()

	mat, skip, fail := result.Counts()
	log.Info("secrets reloaded",
		zap.Int("materialized", mat),
		zap.Int("skipped", skip),
		zap.Int("failed", fail),
	)

	// Stage llm-provider credentials with the harness's live-process
	// stager (Am. 3a): the opencode arm PUTs to the live auth store and
	// does NOT dispose the instance (the user triggers reload explicitly
	// via POST /api/v1/workspaces/:id/agent/reload, Epic 27a); the pi
	// arm no-ops — credentials already landed through the writer's
	// Providers Apply, and pi children read config at spawn, so a
	// skipped call is success, never a 404 warn (the recurring
	// warn-noise on pi pods before this seam).
	if hasLLMProviders(batch) {
		staged := m.StagedProviders()
		if len(staged) > 0 {
			stage := deps.StageCredentials
			if stage == nil {
				stage = newCredentialStager(func(string) string { return "" }, deps.OpencodePassword, log)
			}
			if err := stage(ctx, staged); err != nil {
				log.Warn("secrets apply: opencode stage failed; credentials remain in "+
					"auth.json on disk but in-memory provider state will not pick them up "+
					"until the next explicit reload or pod restart",
					zap.Error(err))
			}
		}
	}

	restarted := false
	if proc != nil && shouldRestart(batch) && !suppressRestart {
		if reason, names := classifySecretRestartReason(batch); reason != "" {
			if err := writeRestartReasonMarker(markerPath, reason, names); err != nil {
				log.Error("failed to write restart-reason marker", zap.Error(err))
				pkgOpsMetrics.RecordMarkerWriteFailure(workspaceIDFromEnv(), reason)
			} else {
				logRestartReasonAtWrite(reason, names, log.Core())
			}
			// H2: record the restart in the Prometheus counter so ops
			// dashboards surface credential-change restarts. Recorded
			// UNCONDITIONALLY (after the marker/log block), not gated on
			// marker-write success — a full/read-only PVC must not suppress
			// the metric. This matches the crash path (main.go) and the OOM
			// path (oom_detection.go), which also record the metric
			// regardless of marker outcome. The reason label is the short
			// metric form (env_secrets / api_key) matching the help text and
			// the crash/oom reasons.
			//
			// EXCEPT the socket topology (see shouldPreRecordRestartMetric):
			// *socketReloadProc reaches the supervisor's credential_reload
			// rev gate, which may SUPPRESS the restart — counting here, at
			// request time, would show a restart for every push regardless
			// of the gate's verdict and bury the suppression signal under
			// the exact churn this gate exists to expose.
			// socketReloadProc.restart records the outcome-truthful counter
			// pair (restarts / restarts_suppressed) in the sidecar registry
			// the PodMonitor scrapes.
			if shouldPreRecordRestartMetric(proc) {
				pkgOpsMetrics.RecordRestart(workspaceIDFromEnv(), metricRestartReason(reason))
			}
		}
		//nolint:contextcheck // deps.BgCtx is the agentd lifecycle context (not the request context) — the deferred goroutine must outlive the HTTP request
		restarted = makeSessionAwareRestartDecision(deps.BgCtx, proc, tracker, restartDecisionConfig{
			PollInterval: restartIdleCheckInterval,
			StallBound:   restartStallBound,
			GraceWindow:  defaultInterruptGrace,
			Lister:       lister,
			Interrupter:  deps.Interrupter,
			PendingApply: deps.PendingApply,
			BgWg:         deps.BgWg,
			// The armed restart's deadline rides the credential class's
			// decision-site marker (writeRestartReasonMarker, above).
			DeadlineMarkerPath: markerPath,
		})
	}

	// File-class live reload (#1244): the files half of delivery only ran
	// inside preSpawn, so file binds (ssh-key, git-credential,
	// secret-file) on a RUNNING workspace staged forever — ~/.ssh stayed
	// empty and filesRev hashed the empty set. When the batch carries
	// file-class entries and no restart covers them (preSpawn pulls files
	// too), tell the supervisor to re-pull + apply now — no editor restart
	// needed; files land on disk and the editor reads them at invocation.
	if hasFileClassEntries(batch) && !restarted {
		if fileProc, ok := proc.(fileRefreshProcess); ok {
			fileProc.refreshFiles()
		}
	}

	return applySecretsOutcome{result: result, restarted: restarted}, nil
}

// fileRefreshProcess is the optional extension restartableProcess
// implementations satisfy to apply staged spawn-files live (sidecar mode:
// socketReloadProc over the control socket; single-container and test
// stubs may omit it — the next spawn's preSpawn still applies files).
type fileRefreshProcess interface {
	refreshFiles()
}

// hasFileClassEntries reports whether the batch contains file-delivered
// secret types (applied by the supervisor's spawn-files pull, not env).
func hasFileClassEntries(batch []secrets.Secret) bool {
	for _, s := range batch {
		switch s.Type {
		case "ssh-key", "git-credential", "secret-file":
			return true
		}
	}
	return false
}

// metricRestartReason maps a marker reason (from classifySecretRestartReason,
// used in the on-disk restart-reason marker) to the short Prometheus label
// used by opsMetrics.RecordRestart. The metric help text enumerates:
// env_secrets, api_key, credential_reload, crash, oom, user_requested,
// health_watchdog, health_watchdog_unknown_episode, relay_injector.
// Unknown reasons pass through unchanged so the metric
// remains useful if new reasons are added.
func metricRestartReason(markerReason string) string {
	switch markerReason {
	case "env_secrets_changed":
		return "env_secrets"
	case "api_key_changed":
		return "api_key"
	default:
		return markerReason
	}
}

// shouldPreRecordRestartMetric reports whether the reload handler
// should count the restart at REQUEST time. True for every topology
// except *socketReloadProc: the socket path's OUTCOME is observable
// (the supervisor's credential_reload rev gate answers through the
// control-socket response) and is recorded outcome-truthfully by
// recordSocketReloadOutcome in the sidecar registry the PodMonitor
// scrapes — pre-recording here would double-count real restarts and
// bury suppressions under request-time churn.
func shouldPreRecordRestartMetric(proc restartableProcess) bool {
	_, socket := proc.(*socketReloadProc)
	return !socket
}

func shouldRestart(batch []secrets.Secret) bool {
	for _, s := range batch {
		if s.Type == "env-secret" || s.Type == "api-key" {
			return true
		}
	}
	return false
}

// hasLLMProviders returns true if the batch contains any llm-provider secrets.
func hasLLMProviders(batch []secrets.Secret) bool {
	for _, s := range batch {
		if s.Type == "llm-provider" {
			return true
		}
	}
	return false
}

// buildEnvFrom returns the process environment with secrets-env entries
// merged in.
//
// Implementation: we delegate to bash itself rather than re-implement
// shell parsing in Go. Bash is the source of truth for what `source FILE`
// does, including handling values that contain newlines, single quotes
// (escaped via 'a'\”b'), and other shell-meaningful bytes. A pure Go
// parser would have to mirror bash's quoting rules exactly, which is the
// class of bug that produced G2 in the first place.
//
// We invoke `bash -c 'set -a; source FILE; env -0'` and parse the
// NUL-delimited output. Each record is KEY=VALUE; we filter to keys that
// were not already set in our parent environment so we only forward the
// secrets-introduced variables.
//
// If bash is unavailable or the file is missing/unreadable, we return the
// parent environment unchanged. The agent will run without user-injected
// env-secrets, which is a safe degradation.
func buildEnvFrom(path string) []string {
	parent := os.Environ()
	if _, err := os.Stat(path); err != nil {
		// No secrets-env file — still scrub (#887 D5.1): the admin-token
		// vars must not ride the opencode spawn env on ANY path.
		return scrubAdminEnv(parent)
	}

	// Capture parent env as a set so we can identify which entries the
	// sourced file added.
	parentSet := make(map[string]struct{}, len(parent))
	for _, e := range parent {
		if i := strings.IndexByte(e, '='); i > 0 {
			parentSet[e[:i]] = struct{}{}
		}
	}

	// `set -a` causes every assignment in the sourced file to be exported,
	// even if the file omits the `export` keyword. `env -0` writes
	// NUL-delimited records so values containing newlines survive.
	// G204: bash + script body are constant; only `path` varies and it
	// is bound to $1 (positional argument), so even a path containing
	// shell metachars cannot escape the script body. noctx: this runs
	// at boot before context.Context is meaningful.
	//nolint:gosec,noctx // G204/noctx: positional bind, boot-time call; trackedOutput registers with the orphan reaper (#904)
	out, err := trackedOutput(exec.Command("bash", "-c",
		`set -a; source "$1"; env -0`,
		"_", path,
	))
	if err != nil {
		log.Warn("buildEnvFrom: bash source failed; secrets env not loaded",
			zap.String("path", path), zap.Error(err))
		return scrubAdminEnv(parent)
	}

	added := make([]string, 0)
	for _, rec := range strings.Split(string(out), "\x00") {
		if rec == "" {
			continue
		}
		i := strings.IndexByte(rec, '=')
		if i <= 0 {
			continue
		}
		key, val := rec[:i], rec[i+1:]
		if _, inParent := parentSet[key]; inParent {
			// Skip pre-existing env vars; we only want secrets-introduced ones.
			// (Bash's `env` will print all of them after `set -a; source`.)
			continue
		}
		added = append(added, key+"="+val)
	}
	// #887 D5.1: agentd-only credentials must never ride the opencode
	// spawn env (opencode passes its full env to every tool process).
	// Applied after the merge so a user-staged env-secret with a banned
	// name cannot smuggle one back in.
	return scrubAdminEnv(append(parent, added...))
}

// writeStagedProvidersToAuthStore merges the staged provider credentials
// into opencode's auth.json ({providerID: {key, type:"api"}} shape — the
// same shape the relay injector and opencode's own PUT /auth use). The
// merge preserves unknown entries; the file is created/repaired at 0660
// (#1296: uid-1000 opencode must be able to WRITE its auth store through
// the uid-split symlink).
func writeStagedProvidersToAuthStore(authPath string, staged []sec.LLMProviderData) error {
	return writeStagedProvidersToAuthStoreW(io.Discard, authPath, staged)
}

// writeStagedProvidersToAuthStoreW is writeStagedProvidersToAuthStore with
// an injectable observability writer (the reserved-slug skip and the
// corrupt-store alarm assert through it — os.Stderr in production).
// authStoreEntry is the compile-time contract for one provider entry
// in opencode's auth store (auth.json): {key, type} always;
// metadata ONLY when the provider carries a baseURL. Metadata is a
// POINTER so omitempty actually elides it — a struct field emits
// "metadata":{} even with omitempty, diverging from the live PUT
// path's shape (the r1 review finding; pinned by
// TestAuthStoreEntry_MarshalMatchesLivePutShape).
//
// type is "api" for delivered API-key credentials (the only kind this
// platform writes; opencode's own connection resolver branches on
// key/oauth for its zen login flows, which we never emit).
type authStoreEntry struct {
	Key      string             `json:"key"`
	Type     string             `json:"type"`
	Metadata *authStoreMetadata `json:"metadata,omitempty"`
}

type authStoreMetadata struct {
	BaseURL string `json:"baseURL,omitempty"`
}

const authStoreEntryTypeAPI = "api"

func writeStagedProvidersToAuthStoreW(w io.Writer, authPath string, staged []sec.LLMProviderData) error {
	if len(staged) == 0 {
		return nil
	}
	// The store's directory (or its symlink target) may not exist on a
	// first boot — create it before the merge (MkdirAll through a symlinked
	// dir is a no-op when it already exists).
	// #nosec G301 -- 0755 matches the injector's rt/ and init-fs's
	// managed-dir modes; the dir holds only the 0660 store.
	if err := os.MkdirAll(filepath.Dir(authPath), 0o755); err != nil {
		return fmt.Errorf("mkdir auth store dir: %w", err)
	}
	auth := map[string]json.RawMessage{}
	if existing, err := os.ReadFile(authPath); err == nil && len(existing) > 0 {
		if jErr := json.Unmarshal(existing, &auth); jErr != nil {
			// A non-empty corrupt store at BOOT is anomalous (opencode
			// hasn't written yet) — surface it; the merge replaces it. A
			// 0-byte file is the injector's fresh-create sentinel, not a
			// corruption (the sibling writer guards the same).
			auth = map[string]json.RawMessage{}
			_, _ = fmt.Fprintf(w, "materialize: auth store unparseable at boot (%v) — replacing\n", jErr)
		}
	}
	for _, p := range staged {
		if p.Slug == "" || p.APIKey == "" {
			continue
		}
		// Payload parity with the live PUT /auth path (client.go:258-265,
		// schema pinned by TestStageCredentials_AuthPayloadMatchesOpenCodeSchema):
		// {key, type} always; metadata.baseURL when the provider carries
		// one (the #1296 review's shape-divergence finding — config's
		// options.baseURL is plausibly sufficient, but plausibly-unpinned
		// is what caused the outage). authStoreEntry is the compile-time
		// form of that contract — validated against the 1.18.15 binary
		// (#1300: the auth-service predicate accepts type:"api" entries;
		// key/oauth branch differently and are NOT written here).
		entry := authStoreEntry{
			Key:  p.APIKey,
			Type: authStoreEntryTypeAPI,
		}
		if p.BaseURL != "" {
			entry.Metadata = &authStoreMetadata{BaseURL: p.BaseURL}
		}
		b, err := json.Marshal(entry)
		if err != nil {
			return fmt.Errorf("marshal auth entry %s: %w", p.Slug, err)
		}
		// Reserved slug: a user provider literally named "opencode" would
		// trip shouldSkipRelay's personal-key detection (a non-public key
		// under that slug silently disables relay injection) — skip it and
		// SAY SO (the skipped convention: silent divergence between config
		// and store is how this bug class hides).
		if p.Slug == "opencode" {
			_, _ = fmt.Fprintf(w, "materialize: auth store: provider slug %q is reserved (relay personal-key detection) — credential not delivered to the store\n", p.Slug)
			continue
		}
		auth[p.Slug] = b
	}
	out, err := json.MarshalIndent(auth, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal auth store: %w", err)
	}
	// Atomic replace (r4: the plain read-modify-write raced opencode's own
	// auth writes): write a sibling temp at the #1296 mode, then rename
	// over the target. CRITICAL: resolve the symlink FIRST — a rename
	// onto the LINK path replaces the link with a regular file, breaking
	// the production shape (~/.local/opencode/auth.json ->
	// /sandbox-runtime/rt/auth.json); the rename must land on the TARGET
	// (the e2e symlink fixture pins this). The rename replaces a
	// legacy-mode file outright — the #1119/#1296 mode repair falls out
	// of the create, no chmod chase needed. The temp is removed on every
	// failure path.
	storePath := authPath
	if resolved, rErr := filepath.EvalSymlinks(authPath); rErr == nil {
		storePath = resolved
	} else {
		// FIRST BOOT: the PVC-side link dangles (init plants the link;
		// rt/auth.json does not exist yet — the merge is the store's
		// first writer). Resolving the LINK ITSELF and creating the
		// target keeps the rename on the tmpfs side; renaming onto the
		// dangling link would replace the link with a plaintext file ON
		// THE PVC (US-35.7: no plaintext at rest) — the r5 regression.
		if li, lErr := os.Lstat(authPath); lErr == nil && li.Mode()&os.ModeSymlink != 0 {
			if dest, dErr := os.Readlink(authPath); dErr == nil {
				if abs, aErr := filepath.Abs(dest); aErr == nil {
					storePath = abs
				}
			}
		}
	}
	// Unique temp in the TARGET's directory: CreateTemp's unpredictable
	// O_EXCL name resists pre-planting (a predictable temp path is a
	// symlink-clobber primitive — WriteFile follows symlinks) and never
	// reuses unknown-provenance files (the r5 no-chmod shape published
	// a crashed run's 0600 through WriteFile-on-existing).
	tmpF, err := os.CreateTemp(filepath.Dir(storePath), ".auth-merge-*")
	if err != nil {
		return fmt.Errorf("create auth store temp: %w", err)
	}
	tmp := tmpF.Name()
	// Umask-immune mode (the mkdirExact doctrine): the umask masks
	// CreateTemp's 0600 anyway — chmod to the #1296 mode BEFORE writing
	// the plaintext so no window exists at another mode.
	// #nosec G302 -- 0660 is the #1296 mode: cross-uid read+write via
	// the pod's shared gid 1000 (opencode PUTs /auth through this file
	// at boot and on reload; 0640 wedged every provider fleet-wide).
	if err := tmpF.Chmod(0o660); err != nil {
		_ = tmpF.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("chmod auth store temp: %w", err)
	}
	if _, err := tmpF.Write(append(out, '\n')); err != nil {
		_ = tmpF.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("write auth store temp: %w", err)
	}
	if err := tmpF.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("close auth store temp: %w", err)
	}
	if err := os.Rename(tmp, storePath); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename auth store: %w", err)
	}
	return nil
}
