// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package board implements the Task Board backend (design 0067, issue
// #1696/#1698): the BoardService action layer, the Postgres-arbitrated
// dispatch engine (atomic claims, leases, movement-observed renewals, DRR
// fairness), and the self-healing convergence reconciler (RC1-RC5).
//
// Rulings conformed (2026-10-16, #1696): R1 epic+task only; R2 field model
// (no story points — measured stage timestamps only); R3/R4 blocking is
// purely structural via board_dependencies (no criteria evaluator); R5 no
// DAG entities; R6 attempts-cap N=3 default as a platform-deploy knob
// (lease duration + fairness windows join the same class); R7 user-level
// only boards; R8 single target workspace per project; R9 always-fresh
// workers (one fresh-charter session per claimed task, claim-then-spawn).
//
// There is NO in-memory scheduler state: Postgres arbitrates every race
// (atomic claim CTE, guarded reclaims, claim tokens), so any API replica
// can run the sweep and a crashed dispatcher loses nothing.
package board

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Sentinel error classes. Handlers map these to HTTP/MCP outcomes; the
// parity matrix (design §4.3) pins that mapping per surface.
var (
	// ErrNotImplemented is returned by skeleton stubs (red-first lane
	// discipline: the kill-tests pin behavior before the impl lands).
	ErrNotImplemented = errors.New("board: not implemented")

	// ErrNoCandidate is returned by ClaimNext when no claimable task
	// exists in scope (an empty claim is a normal outcome, not an error).
	ErrNoCandidate = errors.New("board: no claimable task in scope")
)

// EngineConfig carries the platform-deploy tunables (ruling R6): code
// defaults + override via helm values.yaml → env → api/internal/config.
// Never user-facing, never per-project (worker_slots stays project data).
type EngineConfig struct {
	// AttemptsCap is N — the attempts ceiling. The (N+1)th claim attempt
	// (pre-increment attempts >= N) escalates to pending_input instead of
	// granting. Default 3.
	AttemptsCap int
	// ReviewRoundCap bounds the fail-verdict review loop per story
	// (requeue.go): a fail verdict re-queues the story to backlog
	// without a strike and without an attempt, so this cap is what ends
	// an endless backlog -> claim -> review -> fail loop. The fail verdict
	// that brings review_rounds to the cap lands the story failed
	// (pending_origin='escalated', "review-round cap reached") instead
	// of re-queuing. Default 5; <=0 clamps to the default at use.
	ReviewRoundCap int
	// LeaseDuration is how long a claim holds without progress evidence
	// (#1685 semantics: elapsed time is not liveness). Default 45m
	// (000050: wall-clock is the DEATH detector, not the liveness
	// detector — the RC1 ladder renews on observed movement and nudges
	// the quiet case, so the window only bounds how long a PROVABLY
	// gone assignee's row can stay pinned; 15m burned live workers
	// mid-verification on long tool calls the watermark never stamped).
	LeaseDuration time.Duration
	// NudgeMeasureWindow is the nudge rung's measurement window (#2100,
	// lease-evidence-core design §3): the sentinel-armed row re-enters
	// the victims scan at +window, so the challenge's cost — the
	// park→nudge→verdict latency — is DECOUPLED from LeaseDuration
	// (which keeps its events-dead backstop and mid-turn coverage
	// duties; the 45→20m lease retune stays a separately-gated phase
	// and is NOT coupled here). Default 10m (≥3× the worst observed
	// legitimate response latency); <=0 clamps to the default at
	// validation. The deploy surface (config loader) floors the knob
	// at 5m; the engine honors any positive value so the integration
	// pins can run sub-floor windows exactly like the 200ms
	// LeaseDuration precedent.
	NudgeMeasureWindow time.Duration
	// AskEpisodeCap (design 0073 §3.3 F2, lane 1): the repeated-ask
	// orbit's bound — ask-resolution cycles counted per session (one
	// board worker per claim, R9 — per-session IS per-claim-epoch) on
	// the presence feed's ask_episodes; at the cap the pendingCoupling
	// escalates pending_input origin ask_loop (the owner question)
	// instead of re-arming. Zero/missing = the default (3). The arm is
	// row-driven: no presence row (the publisher flag off / never
	// published) consults 0 and keeps today's behavior verbatim.
	AskEpisodeCap int
	// PresenceTransportV2 arms the store-native evidence transport
	// (#2100, lease-evidence-core design Phase 2 — the class-kill):
	// turn-end emission is ungated agentd-side (every harness busy→idle
	// publishes; the consumer's assignee-match is the claim filter) and
	// this engine derives the advance verdict from the platform's own
	// store (board_transitions/board_events inside the turn window),
	// never from the agentd-side file artifacts — with v2 armed the
	// frozen-file class carries no authority (frozen-file hydration
	// never wins over store truth). false = the v1 path verbatim (the
	// emitter's declared flag is trusted; no store derivation) — the
	// kill-switch both halves honor (env
	// LLMSAFESPACES_BOARD_PRESENCEV2, default TRUE — the class-kill IS
	// the fix).
	PresenceTransportV2 bool
	// HeartbeatLapseThreshold is how stale the worker-anchored progress
	// clock (tasks.last_progress_at) may get on a lease-due row before
	// the heartbeat-lapse arm fires (#2043, the 2026-11-15 incident's
	// remediation): past the threshold, ALL observation renewal
	// evidence (movement, busy, post-nudge reaction) is overridden and
	// the row proceeds through the quiet arms (nudge →
	// heartbeat-or-wedge). A heartbeat response or any worker progress
	// write resets the arm by refreshing the clock. Nil last_progress_at
	// is lapsed-by-default. Default 90m (2 lease windows: one window of
	// nudge measurement + one of response grace before the arm hardens).
	HeartbeatLapseThreshold time.Duration
	// SessionActivityWindow / SessionBusyQuietBound are the wedge
	// verdict's session-activity veto bounds (the 2026-12-27 incident,
	// session_activity.go): a holder session with a worker-activity
	// frame inside SessionActivityWindow (default 10m), or derived-busy
	// (a tool call in flight) with frame silence inside
	// SessionBusyQuietBound (default 60m), is executing — its wedge is
	// vetoed (deferred below the busy cap, escalated stuck_turn at it).
	// HeartbeatLapseThreshold stays the progress clock; it is no longer
	// sufficient on its own to kill an executing worker. Zero = default.
	SessionActivityWindow time.Duration
	SessionBusyQuietBound time.Duration
	// NoAdvanceHeartbeatCap is K — the heartbeat-orbit budget (#2044,
	// the third #2040 orbit channel): the ceiling on CONSECUTIVE
	// heartbeat responses whose declared watermark never crosses the
	// claim mint (last_progress_at > stage_entered_at, one clock
	// domain). The first K motionless responses renew (presence is
	// alive, the budget counts); the K+1th DECLINES — arrival recorded,
	// sentinel kept armed, lease not extended — and the next lapse
	// demotes every renewal arm for that lapse (the heartbeat's own
	// PART frames are presence, not reaction, after #2042's allowlist),
	// landing the existing wedge verdict. Motion (a declared watermark
	// past the mint), any non-heartbeat renewal, and every claim mint
	// reset the count. Reviewer persona rows are structurally exempt
	// (the ladder never arms sentinels on in_review). Default 3
	// (≈ 2¼ h of presence-only orbiting on the 45 m lease before the
	// verdict — the same epoch-scale bound as boardBusyRenewCap).
	NoAdvanceHeartbeatCap int
	// QuietWakeThreshold is the quiet-threshold wake's cadence: a claim
	// holder whose last WORKER activity has been quiet for this long
	// receives a CONTINUE nudge — INDEPENDENT of the lease TTL (both
	// directions: the ladder's own nudge cadence is already decoupled
	// from the lease — the #2061 due-mark marks a turn-idle holder DUE
	// at turn end and NudgeMeasureWindow (#2100) decouples the
	// park→nudge→verdict latency — so the 2026-12-16 starvation was
	// the empty-turn RESPONSE class, not a cadence gap; see the
	// quiet_wake.go header for the re-diagnosis). This arm covers the
	// lane the due-mark cannot: a turn-end event that never lands
	// leaves the claimed row on its CLAIM-time lease, invisible to the
	// ladder until expiry, while the WORKER-activity quiet clock still
	// sees the idleness. Idle past the threshold, the holder is nudged
	// to continue (the session's own transcript carries its context),
	// the wake re-fires every threshold interval while the idleness
	// lasts, and the row's lease is never read, shortened, or extended
	// by the arm. A mid-turn
	// attestation (the derived-busy truth) holds the session — a
	// frame-silent mid-tool-call worker is ALIVE, never woken
	// (the 2026-10-29 ruling); unknown quiet never alerts (fail toward
	// silence, #1685). Zero (unset) clamps to the default (15m);
	// negative disables the arm (the inert posture — the lease ladder
	// owns every row again, today's semantics verbatim).
	QuietWakeThreshold time.Duration
	// DueMarkObservationLag bounds the fresh-due-mark renewal veto
	// (#2128, probe B on v0.44.20: park 05:23:13.2 → due-mark
	// 05:23:13.5 → sweep renewed 05:23:13.887, +45m, no nudge): the
	// observation plane trails reality by roughly a second — a parking
	// turn's trailing frames still read as movement/busy liveness
	// inside that window — so a renewal whose ONLY evidence is
	// observation may erase a due-mark younger than the lag and defer
	// the nudge by a full lease. The veto (renew arm + the renewal
	// write's WHERE belt) applies ONLY to sentinel-less rows whose
	// lease-due stamp is younger than this: within the window the row
	// falls through to the quiet arms (nudge — the worker answers or
	// the ladder proceeds), and after it observation evidence is
	// trusted again (the boundary is pinned). Zero = the guard is
	// DISABLED — the pre-#2128 renewal posture verbatim (the integration
	// harness's inert-by-default shape; production arms it at the
	// default below through the app wiring).
	DueMarkObservationLag time.Duration
	// RenewalWriteAttempts is the bounded retry budget for one
	// renewal-plane write (applyRenewTx / applyLadderDeferTx — the
	// #2420 class-2 transport plane, the #2043/#2128 decision layers'
	// underside): before this fix one failed write aborted the ENTIRE
	// sweep transaction (every renewal, nudge, and reclaim decision in
	// the pass discarded; the failure a bare log line) and sustained PG
	// contention silently collapsed the effective renewal rate. Each
	// write now runs in its own SAVEPOINT; a fault rolls back to it,
	// ticks the retry counter, backs off, and re-attempts up to this
	// budget; exhaustion DEFERS the victim (no write, no nudge, no
	// wedge, no attempt burn — re-decided next sweep) loudly (counter +
	// lease.{task}.deferred). Zero/negative clamps to the default (3):
	// unlike the #2128 guard, production never sets this field through
	// the app wiring (the compile-time-default posture, the #2043 v1
	// precedent — NO api/internal/config knob, design 0080 §4.2's
	// serialization rule), so "unset" must mean the fixed posture, not
	// the dropped-renewal one.
	RenewalWriteAttempts int
	// RenewalWriteRetryBackoff is the pause between the renewal write's
	// retry attempts (exponential-ish stepping is unnecessary at this
	// scale: the budget is small and the sweep holds FOR UPDATE locks,
	// so the backoff is a bounded micro-pause — clamped to ≤1s — never
	// a lock-holding storm). Zero/negative clamps to 50ms.
	RenewalWriteRetryBackoff time.Duration
	// LadderV3 arms the engine-side presence consult (design 0073 lane
	// 2, §11): the v3 decision rungs on, the nudge stamp writes the
	// store-native ordinal anchor, the R1 response-quantum rule and the
	// #2044 strike widening apply, and the store-native due-mark leg
	// runs. Default OFF — v3-off is today's graph verbatim (the
	// PresenceV2 transport flag stays independent for the v2 emission
	// path). Per-workspace the consult is additionally conditioned on
	// that workspace's presence channel being observed FRESH (the F8
	// coverage gate — ladder_v3.go): a stale or absent channel row
	// falls back to the v2 graph whatever the flag says, so the
	// v3-on/publisher-off skew can never re-create the 2026-10-29
	// mid-tool false-wedge.
	LadderV3 bool
	// PresenceFreshness (0073 §3.3): the re-publication attestation
	// bound — mid_turn/suspended_ask rows older than this decay to
	// unknown at read time. <=0 clamps to the default (~5m).
	PresenceFreshness time.Duration
	// PresenceChannelStaleAfter (0073 §8.1): the channel-down signal's
	// age bound. <=0 clamps to the default (~90s).
	PresenceChannelStaleAfter time.Duration
	// MidTurnCeiling (0073 §3.3): a FRESH authority mid_turn row whose
	// turn is older escalates origin stuck_turn — activity-without-
	// progress is an owner question, never a wedge, never a re-pool.
	// <=0 clamps to the default (4h).
	MidTurnCeiling time.Duration
	// MidTurnStaleEscalation (0073 §3.3): a mid_turn row the loop
	// stopped attesting (stale published_at) escalates origin
	// stale_presence at this age past the last publication — the
	// anti-false-dead rule's bound; before it the row merely freezes.
	// <=0 clamps to the default (2h).
	MidTurnStaleEscalation time.Duration
	// ThrottleBackoff is the cooldown applied by report_throttle to both
	// the task (cooldown_until) and the project (slot_cooldown_until).
	// Default 5m.
	ThrottleBackoff time.Duration
	// FailureBackoff is the BASE auto-return-to-ready backoff for a
	// failed attempt (#1813): the lease-lapse reclaim parks the row
	// behind cooldown_until = now() + FailureBackoff << (n-1) (doubling
	// per CONSECUTIVE failure, capped at 1h). A successful turn or the
	// pending_input human exit clears the overlay + count. Default 60s.
	FailureBackoff time.Duration
	// DRRQuantum is the default per-epic deficit-round-robin round
	// allowance (epics.quantum). Default 1.
	DRRQuantum int
	// SweepInterval is the reconciler cadence (advisory for the sweep
	// runner; the sweep itself is stateless). Default 30s.
	SweepInterval time.Duration
	// UserClaimCap bounds concurrently in_progress tasks PER USER
	// (#1747 round 3 backpressure). Over-cap is NEVER an error: claims
	// quietly wait; task reads surface waiting_on=concurrency_limit.
	// Default 8.
	UserClaimCap int
	// GlobalClaimCap bounds concurrently in_progress tasks per instance
	// (#1747 round 3). Default 64.
	GlobalClaimCap int
	// WorkerCap bounds the workspace's live worker FLEET (#2265 M2,
	// design 0076 §4): concurrently claimed rows (in_progress +
	// in_review carrying a claim token — reviewers are fleet members)
	// per TARGET WORKSPACE, enforced at every claim-mint site
	// (eligibleProjectsSQL, TaskStart's lock, the dispatch drive). The
	// per-project worker_slots becomes a per-project PREFERENCE tier
	// (the project-selection ORDER BY), never a wall — the cap is the
	// real limit, whatever the project count. Never user-facing, never
	// per-project (the hard resource-cap class, R6); over-cap is never
	// an error at the claim path (the #1747 quiet-gate discipline: the
	// row stays ready, the sweep re-drives, reads surface the note).
	// Default 8; <=0 clamps to the default at use (F4: a misconfigured
	// zero must not brick the board).
	WorkerCap int
	// MaxEdgesPerNode is the DAG blast-radius bound (#1747): edges per
	// task node, both directions counted. Default 16.
	MaxEdgesPerNode int
	// MaxNodesPerEpic is the DAG blast-radius bound (#1747): tasks per
	// epic (create + import_plan enforce it). Default 64.
	MaxNodesPerEpic int
	// WrapUpConsecutiveCap bounds consecutive wrap-up review closes per
	// epic before a human ack is required (epic wrap-up review, §2 step
	// 7): at a drain with wrapup_count >= cap and no pending ack the
	// engine arms wrapup_ack_pending (loud event, no mint) — a pedantic
	// reviewer cannot loop forever. The cap bounds the MINT loop only; a
	// PASS verdict is the terminus and is never cap-gated. Default 3.
	WrapUpConsecutiveCap int
	// DeadClaimGrace bounds how long a PROVABLY-dead claimant (no
	// session record — the #2124 class) can hold a claim past its
	// mint-anchored expiry (stage_entered_at + LeaseDuration + this
	// grace) against the deposed/failed-fire machinery. The grace
	// covers the honest lag windows: session-index propagation for the
	// death consult and the async spawn's pod-activation latency — a
	// claim younger than the bound is never treated as dead no matter
	// what a stale index says. The bound anchors at the claim MINT
	// (stage_entered_at), which the nudge wake-loop's lease
	// re-extension cannot move: an old claim whose assignee provably
	// died is actionable immediately, never indefinitely. Default 5m;
	// <=0 clamps to the default at use (the nudgeMeasureWindow
	// precedent — a misconfigured zero must not mint phantom fires or
	// escape-depose fresh claims).
	DeadClaimGrace time.Duration
	// PressureSampleTTL bounds how long a pod's resource-pressure report
	// stays authoritative without a refresh (#1747 round 3). Default 2m.
	PressureSampleTTL time.Duration
	// PressureStartDwell / PressureClearDwell / PressureMinActive are
	// the board backpressure state's TIME debounce over the
	// spawn-admission guard (pressure_state.go, 2026-12-27): the guard
	// must defer continuously for StartDwell before the state goes
	// active, and stay open for ClearDwell (with the episode at least
	// MinActive old) before it clears — no flapping events. Defaults
	// 60s / 2m / 5m; <=0 clamps to the default at use.
	PressureStartDwell time.Duration
	PressureClearDwell time.Duration
	PressureMinActive  time.Duration
	// PressureHoldMax bounds ONE backpressure episode's lease hold
	// (pressure_hold.go): past it the ladder ages a held lease
	// normally even if the pressure persists. Default 6h.
	PressureHoldMax time.Duration
	// PhantomReapGrace bounds how long a live claim's owning session may
	// stay unresolvable in the session index before the reconciler's
	// phantom-reap arm reaps the claim (the claim-ledger integrity
	// ruling, the 2026-12-14 finding: a claim whose owning session does
	// not resolve is a phantom that must be reaped — depose-or-lapse —
	// rather than blocking the real worker for a lease lifetime). The
	// grace covers the mint→spawn→stamp→register window (the stamp's
	// retry budget is ~700ms; the supervisor's registration rides the
	// spawn's own effects), so a just-minted claim is never reaped for
	// a registration race. The mint age rides the claim-mint clock
	// (last_progress_at — every mint site writes it), NOT the
	// stage-entry clock: the persona re-arm mints in place (the row is
	// already in_review), so stage_entered_at stays at the original
	// stage entry and would read as an ancient mint (review r1:
	// rearm-mint-stale-grace-proxy). <=0 clamps to the default at use
	// (the DeadClaimGrace precedent). Default 5m.
	PhantomReapGrace time.Duration
	// ResumeReconcileGrace bounds how long a live claim's owning session
	// may show NO live-process evidence before the chain reconcile reaps
	// it (the lease→session→claim-token chain, resume_reconcile.go — the
	// 2026-12-15 dispatch-starvation fix: a refresh-killed session's
	// index row persists, so session-existence alone must never vouch a
	// claim). The grace rides the claim-mint clock (the phantom arm's
	// standard proxy) and covers the mint→spawn→stamp→register window
	// plus the resume boot window (pod start + session restore + the
	// first wake contact) — a session with a live process (the wsstate
	// ACTIVE set) or a fresh working-state presence row vouches its
	// claim and is never reaped. <= 0 DISABLES the arm entirely — the
	// born-red control whose disabled posture is the pre-fix starved
	// world (pinned); production arms the 5m default through the
	// config loader (board.resumeReconcileGraceSeconds →
	// boardEngineConfigOf — the review r1 wiring fix;
	// DefaultEngineConfig remains the test/hand-built helper).
	// Default 5m.
	ResumeReconcileGrace time.Duration
	// NudgeDeliveryConcurrency bounds deliverLadderNudges' and
	// dispatchQuietWakes' per-sweep concurrent goroutine count — each
	// goroutine holds a board-pool connection across its own short
	// stamp transaction (issue #2535's defense-in-depth half: the
	// double-acquire that caused the deadlock is fixed at its source,
	// but staying comfortably below the board pool's MaxConns means a
	// future regression degrades to slow/serialized delivery instead
	// of hanging the whole sweep). <=0 clamps to
	// boardNudgeDeliveryConcurrency (8) at use — never raised above it
	// (that constant is also the hardcoded default every existing
	// deployment already runs at, so an unset config changes nothing).
	// A deployment with a smaller board-pool MaxConns should set this
	// explicitly below that MaxConns.
	NudgeDeliveryConcurrency int
	// NudgeAcquireTimeout bounds EVERY board-pool acquire the nudge
	// stamp/delivery path makes (stampLadderNudgeTx's Begin(),
	// stampQuietWakeTx's Begin(), and the presence consult each runs
	// inside that transaction) — issue #2535's other defense-in-depth
	// half: before this fix's txQ threading, a full pool meant an
	// unbounded hang; this is the backstop for pool exhaustion from
	// ANY cause (not just this bug), so exhaustion fails loudly with a
	// WARN log line and the row lapses to the next sweep, instead of
	// hanging the delivery goroutine (and, transitively, the whole
	// sweep's wg.Wait()) forever. <=0 clamps to 15s at use — comfortably
	// above a healthy acquire, comfortably below leaving an operator
	// with a silently wedged board engine.
	NudgeAcquireTimeout time.Duration
	// EventWaitMax bounds ONE declared event-wait's hold
	// (event_wait_hold.go — the 2026-12-27 typed-wait incident): while
	// a claimed in_progress row carries an ACTIVE board_wait
	// {waitOn:'event'} younger than this bound, a lease-due sweep
	// renews it in place and it never reaches the ladder (no
	// heartbeat-lapse arm, no sentinel, no wedge, no stuck_turn). The
	// condition grammar carries no deadline, so this is THE deadline:
	// past it the next lease-due sweep escalates the owner question
	// (pending_origin=stuck_turn, the claim HELD, a "wait expired"
	// reason naming the declared prose and the bound). The wait's age
	// keys on the wait_declared audit row's timestamp. Default 24h
	// (EventWaitMaxDefault); <=0 clamps to the default at use.
	EventWaitMax time.Duration
}

// DefaultEngineConfig returns the R6 code defaults (+ the #1747
// backpressure/graph-limit defaults).
func DefaultEngineConfig() EngineConfig {
	return EngineConfig{
		AttemptsCap:             3,
		ReviewRoundCap:          ReviewRoundCapDefault,
		FailureBackoff:          time.Minute,
		LeaseDuration:           45 * time.Minute,
		NudgeMeasureWindow:      10 * time.Minute,
		HeartbeatLapseThreshold: 90 * time.Minute,
		NoAdvanceHeartbeatCap:   3,
		ThrottleBackoff:         5 * time.Minute,
		DRRQuantum:              1,
		SweepInterval:           30 * time.Second,
		UserClaimCap:            8,
		GlobalClaimCap:          64,
		WorkerCap:               25,
		MaxEdgesPerNode:         16,
		MaxNodesPerEpic:         64,
		WrapUpConsecutiveCap:    3,
		PressureSampleTTL:       2 * time.Minute,
		PresenceTransportV2:     true,
		DeadClaimGrace:          5 * time.Minute,
		DueMarkObservationLag:   time.Second,
		PhantomReapGrace:        5 * time.Minute,
		ResumeReconcileGrace:    5 * time.Minute,
	}
}

// Actor identifies who performed a board action (board_events.actor).
type Actor struct {
	// Kind is "user" or "system" (the reconciler is a system actor,
	// exempt from the claim-token guard by construction).
	Kind string
	// UserID is the acting user (workers delegate as the owning user,
	// ruling R7; empty for system actors).
	UserID string
	// Surface is the projection the action arrived on.
	Surface string
	// ClaimToken is the in-flight guard on caller surfaces (empty for
	// the reconciler, delete's clean abort, and the manager pending_input
	// exits — the named caller-side overrides).
	ClaimToken string
	// WorkspaceID is the resolved pod workspace on the agent surface
	// (design §4.4 caller-workspace binding, structural: an in-workspace
	// agent may only touch boards whose project targets ITS workspace —
	// #1747 extends the binding from worker reads to manager actions).
	// Empty on manager surfaces (REST/external MCP scope by ownership).
	WorkspaceID string
	// SessionID attributes the action to the creating session on the
	// agent surface (#1747: "audit events attribute every row to the
	// creating session") — the harness-attested injected identity. It
	// also feeds grant differentiation: a session that is (or was) a
	// board worker is refused manager actions. Empty on surfaces whose
	// callers hold no session identity (REST/external MCP: the user is
	// the actor; the engine).
	SessionID string
}

// Actor kinds.
const (
	ActorUser   = "user"
	ActorSystem = "system"
)

// Surfaces (design §4.3): the four projections.
const (
	SurfaceREST         = "rest"          // (a) REST for UI + SDKs
	SurfaceExternalMCP  = "external_mcp"  // (b) customer-facing platform MCP
	SurfaceAgent        = "agent"         // (c) agent-internal registry (workers)
	SurfaceAgentManager = "agent_manager" // (c-manager) the pod seam's manager projection (#1832 WS2; open to any in-workspace session — the manager-grant gate is repealed, ruling 2026-10-27 / tsk-copper-refectory-generates)
	SurfaceReconciler   = "reconciler"    // system actor, engine-internal
)

// nudgeMeasureWindowOrDefault renders the validated measurement window
// (the reconciler may be constructed with a hand-built config; the
// rung must never extend by zero).
func (c EngineConfig) nudgeMeasureWindowOrDefault() time.Duration {
	if c.NudgeMeasureWindow <= 0 {
		return 10 * time.Minute
	}
	return c.NudgeMeasureWindow
}

// nudgeDeliveryConcurrencyOrDefault renders the validated per-sweep
// nudge/quiet-wake delivery concurrency (#2535 defense-in-depth): an
// unset or non-positive value clamps to boardNudgeDeliveryConcurrency,
// the long-standing hardcoded default every deployment already runs
// at, so leaving this unset changes nothing. A configured value is
// NEVER raised, only ever used as-is or clamped down — this is a cap
// on concurrent board-pool connections held by nudge delivery, not a
// floor.
func (c EngineConfig) nudgeDeliveryConcurrencyOrDefault() int {
	if c.NudgeDeliveryConcurrency <= 0 {
		return boardNudgeDeliveryConcurrency
	}
	return c.NudgeDeliveryConcurrency
}

// nudgeAcquireTimeoutOrDefault renders the validated board-pool
// acquire deadline for the nudge stamp/delivery path (#2535
// defense-in-depth: bounds every Begin()/QueryRow the stamp's
// transaction makes, so pool exhaustion from any cause fails loudly —
// a WARN log line, the row lapsing to the next sweep — instead of
// hanging the delivery goroutine forever).
func (c EngineConfig) nudgeAcquireTimeoutOrDefault() time.Duration {
	if c.NudgeAcquireTimeout <= 0 {
		return 15 * time.Second
	}
	return c.NudgeAcquireTimeout
}

// quietWakeThresholdOrDefault renders the validated quiet-threshold
// wake cadence (the hand-built-config posture: an unset config must
// never collapse the arm to zero — a zero-threshold would fire every
// sweep). Zero (unset) = the 15m default; negative = the explicit OFF
// posture (0, the inert arm).
func (c EngineConfig) quietWakeThresholdOrDefault() time.Duration {
	if c.QuietWakeThreshold < 0 {
		return 0
	}
	if c.QuietWakeThreshold == 0 {
		return 15 * time.Minute
	}
	return c.QuietWakeThreshold
}

// deadClaimGraceOrDefault renders the validated #2124 dead-claim grace
// (the same hand-built-config posture as nudgeMeasureWindowOrDefault:
// the bound must never collapse to zero and mint phantom fires on
// index lag).
func (c EngineConfig) deadClaimGraceOrDefault() time.Duration {
	if c.DeadClaimGrace <= 0 {
		return 5 * time.Minute
	}
	return c.DeadClaimGrace
}

// phantomReapGraceOrDefault renders the validated claim-ledger grace
// (the phantom-reap arm's mint→spawn→stamp→register window; the same
// hand-built-config posture as deadClaimGraceOrDefault — a zero must
// not reap a just-minted claim on a registration race).
func (c EngineConfig) phantomReapGraceOrDefault() time.Duration {
	if c.PhantomReapGrace <= 0 {
		return 5 * time.Minute
	}
	return c.PhantomReapGrace
}

// DefaultBoardWorkerCap is the workspace fleet cap's code default
// (design 0076 §4.4 — the UserClaimCap twin; the owner's 2026-12-21
// quota ruling: 25 workers kept per workspace — the oldest surplus
// evicted at dispatch and by the reconciliation sweep, dispatch never
// blocked).
const DefaultBoardWorkerCap = 25

// workerCapOrDefault renders the validated workspace fleet cap (#2265
// M2, F4): a zero or negative cap clamps to the default at use — the
// DeadClaimGrace posture (a misconfigured zero must not starve the
// board; a too-low cap throttles visibly, a too-high one degrades to
// M3 + retention — the layers are independently safe).
func (c EngineConfig) workerCapOrDefault() int {
	if c.WorkerCap <= 0 {
		return DefaultBoardWorkerCap
	}
	return c.WorkerCap
}

// dueMarkObservationLagOrDefault renders the #2128 fresh-due-mark
// guard's window. ZERO (and negative — a misconfiguration) is DISABLED:
// the guard is a new veto on an existing write path, so its inert
// posture must be today's behavior byte-identical — the integration
// harness and every hand-built EngineConfig ride zero, production arms
// the 1s default through the app wiring (a clamp-to-default here would
// silently change the suite's posture, unlike the other knobs whose
// zero-means-default class CLAMPS at NewService).
func (c EngineConfig) dueMarkObservationLagOrDefault() time.Duration {
	if c.DueMarkObservationLag <= 0 {
		return 0
	}
	return c.DueMarkObservationLag
}

// renewalWriteAttemptsOrDefault renders the #2420 class-2 bounded
// retry budget (the clamp posture — see the field's doc: production
// never sets it, so unset MUST mean the fixed posture). Hard ceiling
// 8: the retry runs INSIDE the sweep transaction holding the victims'
// FOR UPDATE locks, so the budget is a micro-bound, never a stall.
func (c EngineConfig) renewalWriteAttemptsOrDefault() int {
	const (
		renewalWriteAttemptsDefault = 3
		renewalWriteAttemptsCeiling = 8
	)
	if c.RenewalWriteAttempts < 1 {
		return renewalWriteAttemptsDefault
	}
	if c.RenewalWriteAttempts > renewalWriteAttemptsCeiling {
		return renewalWriteAttemptsCeiling
	}
	return c.RenewalWriteAttempts
}

// renewalWriteBackoffOrDefault renders the pause between the renewal
// write's retry attempts — a bounded micro-pause (≤1s hard ceiling):
// the sweep transaction holds the victims' row locks while it waits,
// so the backoff must never balloon a sweep's lock-hold time (the
// design's "no per-sweep storm" discipline, the #2420 class-2 lane).
func (c EngineConfig) renewalWriteBackoffOrDefault() time.Duration {
	const (
		renewalWriteBackoffDefault = 50 * time.Millisecond
		renewalWriteBackoffCeiling = time.Second
	)
	if c.RenewalWriteRetryBackoff <= 0 {
		return renewalWriteBackoffDefault
	}
	if c.RenewalWriteRetryBackoff > renewalWriteBackoffCeiling {
		return renewalWriteBackoffCeiling
	}
	return c.RenewalWriteRetryBackoff
}

// presenceFreshnessOrDefault / presenceChannelStaleAfterOrDefault /
// midTurnCeilingOrDefault / midTurnStaleEscalationOrDefault render the
// 0073 v3 clocks with the hand-built-config clamp (the
// nudgeMeasureWindowOrDefault posture: a zero value means the default,
// never a collapsed bound — presence.go's constants are the code
// defaults).
func (c EngineConfig) presenceFreshnessOrDefault() time.Duration {
	if c.PresenceFreshness <= 0 {
		return PresenceFreshnessDefault
	}
	return c.PresenceFreshness
}

func (c EngineConfig) presenceChannelStaleAfterOrDefault() time.Duration {
	if c.PresenceChannelStaleAfter <= 0 {
		return PresenceChannelStaleAfterDef
	}
	return c.PresenceChannelStaleAfter
}

func (c EngineConfig) midTurnCeilingOrDefault() time.Duration {
	if c.MidTurnCeiling <= 0 {
		return MidTurnCeilingDefault
	}
	return c.MidTurnCeiling
}

func (c EngineConfig) midTurnStaleEscalationOrDefault() time.Duration {
	if c.MidTurnStaleEscalation <= 0 {
		return MidTurnStaleEscalationDefault
	}
	return c.MidTurnStaleEscalation
}

// failureBackoff is the #1813 auto-return-to-ready delay for the nth
// consecutive failure: base << (n-1), capped at one hour (a crash-looping
// row must never park forever — return-to-ready is automatic).
func (c EngineConfig) failureBackoff(n int) time.Duration {
	if n < 1 {
		n = 1
	}
	b := c.FailureBackoff
	if b <= 0 {
		b = time.Minute // misconfigured/zero base: the documented default
	}
	for i := 1; i < n && b < time.Hour; i++ {
		b *= 2
	}
	if b > time.Hour {
		b = time.Hour
	}
	return b
}

// Stages (ruling R2's binding set, as amended by #1747 round 3: the
// eliminated cancel terminal state is GONE — delete_task removes rows
// outright; the machine is forward-moving with the one enumerated
// backward bounce and the human pending_input exits).
const (
	StageBacklog    = "backlog"
	StageInProgress = "in_progress"
	StageInReview   = "in_review"
	StageDone       = "done"
	// StageFailed is the failure terminus (000050: the attempts-exhaustion
	// escalation and the wedge verdict land here; rearm is the exit —
	// NEVER a pending_input costume, per the owner ruling "exhausted
	// retries should be failed status").
	StageFailed = "failed"
	// StagePendingInput remains a WIRE literal only (000050: flag-not-
	// stage). moveStage still ACCEPTS it as the flag-op alias — set the
	// pending_input flag (enter) / clear it + take the enumerated exit
	// (leave) — but no row STORES it; the storable vocabulary below
	// excludes it and the DB CHECK enforces that.
	StagePendingInput = "pending_input"
)

// stageVocabulary is the STORABLE stage set's single source (the read
// filter's vocabulary, the batch move's target vocabulary, and the
// adapters' presence checks all render from here — #1836 review r1:
// the inline literal maps had begun to drift).
var stageVocabulary = []string{StageBacklog, StageInProgress, StageInReview, StageDone, StageFailed}

// wireStageVocabulary is the acceptance set: the storable stages plus
// the pending_input flag-op alias (000050 — surfaces send the literal;
// the engine maps it to flag semantics and never persists it).
var wireStageVocabulary = append(append([]string{}, stageVocabulary...), StagePendingInput)

// StageVocabulary renders the five storable stages (joined) for
// caller-facing validation errors.
func StageVocabulary() string {
	return strings.Join(stageVocabulary, ", ")
}

// WireStageVocabulary renders the WIRE acceptance set (joined) — the
// storable stages plus the pending_input flag-op alias (000050: surfaces
// send the literal; the engine maps it to flag semantics).
func WireStageVocabulary() string {
	return strings.Join(wireStageVocabulary, ", ")
}

// StageInVocabulary reports whether a literal is one of the WIRE
// stages — the storable set PLUS the pending_input flag-op alias
// (000050: surfaces still send the literal; the engine maps it).
func StageInVocabulary(stage string) bool {
	for _, s := range wireStageVocabulary {
		if s == stage {
			return true
		}
	}
	return false
}

// PendingInput origins (§4.1: four origins with distinct exits, plus
// design 0073's three v3 escalation classes — migration 000062 extends
// the tasks vocabulary; every one writes the paired flag shape).
const (
	PendingOriginWorker = "worker"
	// PendingOriginManager: a flag-op set by a NON-worker surface (the
	// REST/UI drag, the manager-grade agent surface — the tsk-smooth-
	// myriad-remembers origin-provenance fix; migration 000068 extends
	// the tasks CHECK). The origin is who the pending question BELONGS
	// to: a worker-set flag is the setter's own question and retains its
	// in-place retraction; a manager-set park keeps its manager-only
	// exits (the worker must not withdraw a park it did not make).
	PendingOriginManager             = "manager"
	PendingOriginEscalated           = "escalated"
	PendingOriginDependencyAbandoned = "dependency_abandoned" // historical only: cancel is eliminated (#1747), nothing new lands this origin
	PendingOriginDriftReview         = "drift_review"
	PendingOriginAskLoop             = "ask_loop"       // 0073 §3.3 F2: AskEpisodeCap reached — the repeated-ask orbit's terminus (an owner question)
	PendingOriginStuckTurn           = "stuck_turn"     // 0073 §3.3: MidTurnCeiling — activity-without-progress is an owner question
	PendingOriginStalePresence       = "stale_presence" // 0073 §3.3/§8.1: MidTurnStaleEscalation / channel-down auto-escalation
	// PendingOriginProviderUnhealthy is the empty-turn circuit breaker's
	// origin (2026-12-13 incident): N consecutive zero-part assistant
	// turns park the claim with the typed condition — the provider
	// exhaustion is an owner question, attempts stop burning.
	PendingOriginProviderUnhealthy = "provider_unhealthy"
)

// Project / epic lifecycle statuses.
const (
	ProjectActive   = "active"
	ProjectArchived = "archived"

	EpicDraft     = "draft"
	EpicActive    = "active"
	EpicPaused    = "paused"
	EpicCompleted = "completed"
	EpicArchived  = "archived"
)

// NotFoundError is the 404-class (resolution failure) — carries
// did-you-mean suggestions per design 0066's helper shape (top-3,
// Levenshtein <= 2, suggest-only, 404-class-only).
type NotFoundError struct {
	Item        string
	Identifier  string
	Suggestions []string
}

func (e *NotFoundError) Error() string {
	if len(e.Suggestions) > 0 {
		return fmt.Sprintf("board: %s %q not found (did you mean: %v?)", e.Item, e.Identifier, e.Suggestions)
	}
	return fmt.Sprintf("board: %s %q not found", e.Item, e.Identifier)
}

// GuardError is the 409-class (stage machine / done guard / claim-token /
// workspace-binding violations). Code names the guard for the parity matrix.
type GuardError struct {
	Code   string
	Detail string
}

func (e *GuardError) Error() string {
	return fmt.Sprintf("board: guard %s: %s", e.Code, e.Detail)
}

// Guard codes.
const (
	GuardStage            = "stage_transition"     // not an enumerated transition
	GuardDone             = "done_guard"           // criteria unmet or evidence missing
	GuardClaimToken       = "claim_token"          // missing/mismatched token on an in-flight write
	GuardClaimReaped      = "claim_reaped"         // the caller's token was reaped by the platform (claim_reaped.go)
	GuardManagerSurface   = "manager_surface_only" // pending_input exits are human exits
	GuardWorkspaceBinding = "workspace_binding"    // caller-workspace != project target (403)
	GuardEpicState        = "epic_state"           // epic lifecycle refuses the action
	GuardDependency       = "dependency"           // edge rejected (same-project/self/acyclic)
	GuardProjectState     = "project_state"        // project lifecycle refuses the action
	GuardAuthz            = "authz"                // user-level ownership (R7)

	// #1747 additions: the pause lever, backpressure caps, and DAG
	// blast-radius limits.
	GuardPaused       = "task_paused"       // pause gates claiming, forward writes, and claim mints (#1747)
	GuardConcurrency  = "concurrency_limit" // user/global concurrent-claim cap refuses a manual dispatch
	GuardGraphLimit   = "graph_limit"       // edges-per-node / nodes-per-epic cap (blast-radius bound)
	GuardBackpressure = "backpressure"      // workspace resource pressure gates claiming (informational class)
	// S5 (the DEPOSED directive): a LIVE healthy claim refuses
	// deposition — the lease has not lapsed, or the assignee shows life.
	GuardClaimLive = "claim_live"
	// Claim-wait lifecycle (typed waits): the story already carries an
	// active event-wait — ONE per story (migration 000060 / board_wait).
	GuardWaitDeclared = "wait_already_declared"
	// Resume-time merged-PR hold (resume_merged.go): the story's
	// recorded PR is merged — the resume refuses, the story stays
	// paused (ResumeOptions.Rerun overrides).
	GuardAlreadyMerged = "already_merged"
	// The hold's fail-closed arm: a PR is recorded but its merge state
	// cannot be read (no PR host installed, or the host errored).
	GuardMergeStateUnknown = "merge_state_unknown"
	// #1699 (#1772): malformed arguments (rendered 400).
	GuardInput = "invalid_input"
)

// DependencyError is the dependency-write 409 (ruling R4a) — carries
// did-you-mean suggestions naming the near-miss existing tasks.
type DependencyError struct {
	Code        string // "cycle" | "cross_project" | "self"
	Detail      string
	Suggestions []string
}

func (e *DependencyError) Error() string {
	if len(e.Suggestions) > 0 {
		return fmt.Sprintf("board: dependency %s: %s (did you mean: %v?)", e.Code, e.Detail, e.Suggestions)
	}
	return fmt.Sprintf("board: dependency %s: %s", e.Code, e.Detail)
}

// DuplicateError is the idempotent-replay outcome ("200-with-original,
// never an error" — the outbox Duplicate{AcceptedID} contract). Result
// carries the original event's recorded outcome so callers re-render it.
type DuplicateError struct {
	EventID string
	Action  string
	Result  map[string]any
}

func (e *DuplicateError) Error() string {
	return fmt.Sprintf("board: duplicate requestId %s (action %s)", e.EventID, e.Action)
}
