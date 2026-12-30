// ladder_metrics.go — the #2040 always-on ladder telemetry (issue #2042).
//
// The 2026-11-15 incident was invisible for hours because every ladder
// decision surface was silent-by-default: renewals write no audit
// events by design ("renewals never flood the trail"), and the lease
// event bus is knob-gated (OFF in this deployment). A single renewal
// counter with a source label would have identified the poisoning in
// one scrape — renewals with a movement/heartbeat source on sessions
// that emitted nothing are the incident's signature. These counters
// are knob-independent and always armed; the Redis lease-event bus
// stays a separate, optional projection.

package board

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

const (
	// LeaseRenewalsMetricName / label — renewal decisions by source.
	LeaseRenewalsMetricName = "board_lease_renewals_total"
	// LadderNudgesMetricName — sentinels armed (delivery attempted).
	LadderNudgesMetricName = "board_ladder_nudges_total"
	// LadderWedgesMetricName — ordinal wedge verdicts landed.
	LadderWedgesMetricName = "board_ladder_wedges_total"
	// PhantomReapsMetricName — phantom claims reaped by the claim-ledger
	// integrity arm (phantom_reap.go): a live claim whose owning session
	// does not resolve in the session index. Always-on: the restart-
	// pollution class (the 2026-12-14 finding) is invisible unless the
	// reap is counted.
	PhantomReapsMetricName = "board_phantom_reaps_total"
	// StaleLeaseReapsMetricName — stale lease claims reaped by the chain
	// reconcile (resume_reconcile.go): a live claim whose
	// lease→session→claim-token chain is broken (the owning session
	// shows no live-process evidence — the session-index existence vouch
	// is not evidence). Always-on: the 2026-12-15 dispatch-starvation
	// class is invisible unless the reap is counted.
	StaleLeaseReapsMetricName = "board_stale_lease_reaps_total"
	// LadderHeartbeatLapseMetricName — renewal evidence suppressed by
	// the heartbeat-lapse arm (#2043). Deliberately NOT a label on
	// LeaseRenewalsMetricName: a lapse suppression is the OPPOSITE of a
	// renewal decision, and the renewals counter's forensic value is
	// exactly its honesty ("renewals with a movement/heartbeat source
	// on sessions that emitted nothing" is the #2040 signature) — a
	// non-renewal label there would blur the scrape the incident made
	// necessary. The issue's R3 offered "or the nudge payload carries
	// it" as the alternative arm; this counter plus the payload reason
	// NudgeReasonHeartbeatLapse are that arm, always-on.
	LadderHeartbeatLapseMetricName = "board_ladder_heartbeat_lapse_total"
	// LadderWedgeActivityMetricName counts the wedge verdicts re-examined
	// against session activity (the 2026-12-27 fix, session_activity.go),
	// by outcome: idle (the verdict stands), deferred (session_active
	// hold), escalated (stuck_turn owner question at the cap).
	LadderWedgeActivityMetricName = "board_ladder_wedge_activity_checks_total"
	// LadderFreshDueMarkGuardMetricName — would-be renewal evidence
	// denied by the #2128 fresh-due-mark veto: a lease-due,
	// sentinel-less row whose due-mark stamp is younger than
	// DueMarkObservationLag had its movement/busy evidence zeroed (the
	// observation plane's trailing-frame lag) and fell through to the
	// quiet arms — the probe-B counterfactual (the v0.44.20 shape: the
	// masking ladderRenew silently deferred the nudge by a full lease
	// window). NOT a renewal label on LeaseRenewalsMetricName for the
	// same reason as the lapse counter above: it is a suppressed
	// renewal, and the counterfactual scrape is the incident's signal.
	LadderFreshDueMarkGuardMetricName = "board_ladder_fresh_due_mark_guard_total"
	// HeartbeatNoAdvanceCyclesMetricName — motionless heartbeat
	// responses counted against the no-advance budget (#2044): every
	// response whose declared watermark did not cross the claim mint,
	// renewing (below cap) or declined (at cap). The orbit's
	// always-on signature — the counterfactual scrape for the
	// keystone incident (a presence-only worker holding its slot for
	// hours reads as a monotonically climbing count with zero stage
	// advance anywhere else).
	HeartbeatNoAdvanceCyclesMetricName = "board_heartbeat_noadvance_cycles_total"
	// DueMarksMetricName / label — due-mark writes by trigger
	// (#2061/#2065 story 2). trigger=event: the turn-end(no-advance)
	// consumer's guarded write made a live claim lease-due (the
	// entry-acceleration path). trigger=sweep_lapse: rows the sweep's
	// lease-due scan discovered (the backstop's own entry count —
	// rows the event path pre-marked converge INTO this count one
	// sweep later, so rate(event)/rate(sweep_lapse) is the event
	// path's share of ladder entries, the adoption signal #2060 R6).
	DueMarksMetricName = "board_due_marks_total"
	// TurnAdvancesMetricName — turn-end events whose turn carried a
	// board advance (advance=yes): telemetry ONLY (#2065 — the
	// advance leg due-marks nothing; the counter exists so the
	// no-advance share of emitted turn-ends is derivable).
	TurnAdvancesMetricName = "board_turn_advances_total"
	// SpawnFiresFailedMetricName — #2124's failed-fire counter: claim
	// episodes whose claim-then-spawn leg died before the worker's
	// first turn (spawner error / session record gone / never turned),
	// minted by the immediate and sweep legs of spawn_fire.go.
	SpawnFiresFailedMetricName = "board_spawn_fires_failed_total"
	// LadderV3EscalationsMetricName — 0073's v3 owner questions by
	// origin (stuck_turn | stale_presence): every escalation the v3
	// consult parks. "Escalations are never silent" (#2124's lesson,
	// red-team confirmation note 3): the audit row,
	// board_health.pending_input_by_origin, and this counter all carry
	// the same landing.
	LadderV3EscalationsMetricName = "board_ladder_v3_escalations_total"
	// LadderV3DefersMetricName — 0073's R4 deferrals by source
	// (mid_turn | suspended_ask | stale_mid_turn): the freeze-class
	// renewals. #2132's counterfactual: a renewal/deferral without a
	// named source and an audit row is a bug class, not a posture (the
	// 90+min silent busy-hold read as zero rows anywhere).
	LadderV3DefersMetricName = "board_ladder_v3_defers_total"
	// LadderSweepAbortsMetricName — WHOLE-SWEEP aborts of the RC1
	// renewal pass (#2420 class 2, the #2043/#2128 transport plane's
	// auditability arm): pre-fix a faulted renewal write aborted the
	// entire sweep transaction — every renewal, nudge, and reclaim
	// decision in the pass discarded — and the failure was a bare log
	// line, invisible on every surface an operator reads. The bounded
	// per-write savepoint retry below removes the renewal-write
	// aborts; the residual abort surface (the scan, the commit, the
	// non-renewal arms' writes, ctx death) is REAL and stays loud:
	// this counter is the rate-bounded signature (renewals are
	// one-per-expiry, the #2100-R4 precedent) — a climbing count under
	// load is sustained PG contention eating whole passes, exactly the
	// #2043/#2128 class's measured shape.
	LadderSweepAbortsMetricName = "board_ladder_sweep_aborts_total"
	// RenewalWriteRetriesMetricName — bounded retry attempts of one
	// renewal-plane write (applyRenewTx / applyLadderDeferTx), by op
	// (renew | defer): the #2420 class-2 fix's retry budget at work.
	// A healthy plane ticks zero; a contended plane ticks the
	// transient faults the savepoint guard absorbed (they NEVER
	// abort the sweep); a climbing-exhaustion pairing (retries at
	// ceiling + exhausted climbing) is the sustained-contention
	// signature.
	RenewalWriteRetriesMetricName = "board_renewal_write_retries_total"
	// RenewalWriteExhaustedMetricName — renewal-plane writes whose
	// bounded retry budget exhausted, by op: the LOUD exhaustion the
	// pre-fix plane never had (the failure was a bare log line and
	// the pass's decisions a silent drop). Each exhaustion DEFERS the
	// victim — no write, no nudge, no wedge, no attempt burn,
	// re-decided next sweep — and emits the typed S4 event
	// (lease.{task}.deferred, reason=renewal_write_exhausted).
	RenewalWriteExhaustedMetricName = "board_renewal_write_exhausted_total"
	// ConsultDegradedMetricName — v2 victims whose observation consult
	// answered TYPED-DEGRADED (#2420 class 2): the transport fault the
	// pre-fix ladder read as evidence-absence (routing healthy
	// mid-turn workers to the quiet arms — the nudge-a-mid-turn-worker
	// shape). Post-fix the fault routes to the consult_degraded defer
	// posture; this counter counts the fault itself (including the
	// rows the worker-anchored #2043/#2128 arms still outrank), the
	// always-on visibility the liveness seam's own contract demands
	// ("the degraded state must be VISIBLE — a gauge/counter").
	ConsultDegradedMetricName = "board_assignee_consult_degraded_total"
	// QuietWakesMetricName — the quiet-threshold wake's fired sentinels:
	// CONTINUE nudges armed because a claim holder's worker activity
	// crossed QuietWakeThreshold, INDEPENDENT of the lease TTL. The
	// arm covers the lane the #2061 due-mark cannot (a turn-end event
	// that never lands leaves the row on its CLAIM-time lease,
	// invisible to the ladder until expiry) and composes over the
	// upstream empty-turn class (an empty turn re-enters the candidate
	// set one threshold later — a fresh sentinel, never silent).
	// Forensic value: this counter answers "were the turn-idle workers
	// woken?" from one scrape, whatever the lease says.
	QuietWakesMetricName = "board_quiet_wakes_total"
)

var (
	leaseRenewalsBySource = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: LeaseRenewalsMetricName,
		Help: "Seamless-lease renewal decisions by rung source (movement/heartbeat_response/post_nudge_reaction/busy_gate). Opaque (management-frame) movement has ZERO renewal authority (#2042) — it arms quiet arms, never renewals; a movement-class renewal on a session with no worker activity is the evidence-poisoning signature (#2040).",
	}, []string{"source"})

	ladderNudges = promauto.NewCounter(prometheus.CounterOpts{
		Name: LadderNudgesMetricName,
		Help: "Board ladder nudges armed (delivery attempted, before outcome).",
	})

	ladderWedges = promauto.NewCounter(prometheus.CounterOpts{
		Name: LadderWedgesMetricName,
		Help: "Board ladder ordinal wedge verdicts (sentinel positioned, worker-activity silence after it).",
	})

	phantomReaps = promauto.NewCounter(prometheus.CounterOpts{
		Name: PhantomReapsMetricName,
		Help: "Phantom claims reaped (a live claim whose owning session does not resolve in the session index — the claim-ledger integrity ruling).",
	})

	staleLeaseReaps = promauto.NewCounter(prometheus.CounterOpts{
		Name: StaleLeaseReapsMetricName,
		Help: "Stale lease claims reaped (a live claim whose lease→session→claim-token chain is broken — the owning session shows no live-process evidence; the 2026-12-15 dispatch-starvation fix, resume_reconcile.go).",
	})

	ladderHeartbeatLapse = promauto.NewCounter(prometheus.CounterOpts{
		Name: LadderHeartbeatLapseMetricName,
		Help: "Board ladder heartbeat-lapse arms fired (#2043): lease-due rows whose worker-anchored progress clock (last_progress_at) is stale past HeartbeatLapseThreshold (nil = lapsed by default) had their observation renewal evidence (movement/busy/post-nudge reaction) overridden into the quiet arms (nudge → heartbeat-or-wedge). The suppressed-renewal count is the two-clock split's always-on signature — the 2026-11-15 incident was invisible because renewal masqueraded as progress.",
	})

	ladderWedgeActivityChecks = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: LadderWedgeActivityMetricName,
		Help: "Board ladder wedge verdicts re-examined against the holder session's activity (the 2026-12-27 incident fix): outcome=idle — no worker-activity frame inside SessionActivityWindow and not busy inside SessionBusyQuietBound, the wedge stands; outcome=deferred — the session was executing (fresh frame or a tool call in flight), the wedge is vetoed into a session_active deferral (busy-cap bounded); outcome=escalated — vetoed at the cap, parked as the stuck_turn owner question with the claim held.",
	}, []string{"outcome"})

	ladderFreshDueMarkGuard = promauto.NewCounter(prometheus.CounterOpts{
		Name: LadderFreshDueMarkGuardMetricName,
		Help: "Board ladder fresh-due-mark vetoes fired (#2128): lease-due, sentinel-less rows whose due-mark stamp is younger than DueMarkObservationLag had movement/busy renewal evidence zeroed (the observation plane trails reality by ~1s — a parking turn's trailing frames still read as liveness inside the window) and fell through to the quiet arms. The counterfactual scrape for the v0.44.20 probe-B shape: pre-fix, the masking ladderRenew silently erased the fresh due-mark and deferred the park's nudge by a full lease window (45m) with no nudge and no event until the deferred lapse.",
	})

	quietWakesFired = promauto.NewCounter(prometheus.CounterOpts{
		Name: QuietWakesMetricName,
		Help: "Quiet-threshold wakes fired — CONTINUE sentinels armed on worker-activity quiet past QuietWakeThreshold, independent of the lease TTL (covers the lost-turn-end-evidence lane the due-mark cannot, and re-sentinels a holder whose turns die empty at the quiet cadence).",
	})

	heartbeatNoAdvanceCycles = promauto.NewCounter(prometheus.CounterOpts{
		Name: HeartbeatNoAdvanceCyclesMetricName,
		Help: "Motionless heartbeat responses counted against the no-advance budget (#2044): EVERY nudge-response (declared OR arrival-only) counts one no-advance cycle — the heartbeat handler COUNTS, it never CREDITS, and stores the declared stamp nowhere (the v0.44.19 defect let a now()-stamping responder credit motion and reset the budget at every write, so the cap never tripped for a declarer). Below NoAdvanceHeartbeatCap the response renews and clears the sentinel slot; at the cap it DECLINES (arrival recorded, cycle counted, lease frozen, sentinel kept armed). Motion resets are observer-side only: a movement/busy reconciler renewal, or a claim/persona/stage mint. The heartbeat-orbit signature: climbing count + zero stage advance = a worker satisfying the nudge contract's letter with none of its substance.",
	})

	dueMarksByTrigger = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: DueMarksMetricName,
		Help: "Board claim due-mark entries by trigger (#2061/#2065): trigger=event counts guarded due-mark writes issued by the turn-end(no-advance) consumer (entry acceleration — the row enters the existing quiet arms one sweep after the worker's turn ends without a board advance); trigger=sweep_lapse counts rows the reconciler's lease-due scan discovered (the backstop's own entry count, including rows the event path pre-marked — they converge into the sweep one cycle later). rate(event)/rate(sweep_lapse) is the event path's share of ladder entries, the adoption/health signal (#2060 R6).",
	}, []string{"trigger"})

	turnAdvances = promauto.NewCounter(prometheus.CounterOpts{
		Name: TurnAdvancesMetricName,
		Help: "Board turn-end events whose turn carried a board advance (advance=yes; the advance set is record_progress | stage move | verdict). Telemetry ONLY — the advance leg due-marks nothing and touches no lease (#2065); emitted so the no-advance share of turn-ends is derivable against the emitter's published count.",
	})

	spawnFiresFailed = promauto.NewCounter(prometheus.CounterOpts{
		Name: SpawnFiresFailedMetricName,
		Help: "Board failed fires (#2124): claim episodes whose claim-then-spawn leg died before the worker's first turn — the spawner erroring (provider 429 at boot), the assignee's session record provably gone, or a never-turned assignee past the dead-claim grace. The event class the #2124 incident made necessary: five dead claimants on one story left no record at all; a climbing count with a flat stage-advance rate is the provider-eating-boots signature.",
	})

	ladderV3Escalations = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: LadderV3EscalationsMetricName,
		Help: "Board ladder v3 owner questions by origin (0073): stuck_turn (the F4 rule — a tool-answered sentinel whose renewal the advance-lapse or the #2044 cap suppressed; the MidTurnCeiling bound) and stale_presence (MidTurnStaleEscalation — the stale-mid_turn row's escalation bound). An escalation parks the row as pending_input KEEPING the claim — an owner question, never a wedge, never a re-pool; the counter, the audit row, and board_health.pending_input_by_origin carry every landing (never silent).",
	}, []string{"origin"})

	ladderV3Defers = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: LadderV3DefersMetricName,
		Help: "Board ladder v3 R4 deferrals by source (0073): mid_turn / suspended_ask (fresh, authority-class — the agentd fold attests the session mid-activity; lease-holding, not liveness proof) and stale_mid_turn (the unknown-with-last-mid_turn freeze — a measurement gap, never a verdict). Each deferral renews in place, keeps the nudge slot, and mints an audit row naming its source — no silent renewal exists in the v3 graph (#2132's counterfactual: the silent 90+min busy-hold).",
	}, []string{"source"})

	presenceInconsistent = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "board_presence_inconsistent_total",
		Help: "Advisory-vs-published presence disagreements observed by the sweep (0073 §2/§8.4, lane 3): an advisory sensor (the derived busy map) claiming mid-turn while the authority-class presence row publishes idle/dead — the loudest signal the publisher OR the map broke. kind=busy_vs_idle is the #2132 shape (a stale-latched map; the published truth wins and the map renews nothing); kind=busy_vs_dead adds the dead-evidence direction. Diagnostics ONLY: the alert never writes, never renews, never defers — the belt's row veto already decided the row.",
	}, []string{"kind"})

	ladderSweepAborts = promauto.NewCounter(prometheus.CounterOpts{
		Name: LadderSweepAbortsMetricName,
		Help: "Whole-sweep aborts of the RC1 renewal pass (#2420 class 2): a fault that discarded every renewal/nudge/reclaim decision in the pass — pre-fix the ONLY failure surface was a bare log line (the #2043/#2128 class's silent drop under sustained PG contention). The renewal-plane writes no longer abort (the per-write savepoint retry absorbs them); the residual abort surface (scan, commit, non-renewal arms, ctx death) is rate-bounded by the lease cadence, the #2100-R4 auditability precedent.",
	})

	quotaEvictions = promauto.NewCounter(prometheus.CounterOpts{
		Name: "llmsafespaces_board_quota_evictions_total",
		Help: "Worker quota evictions: the oldest surplus worker archived to make room for dispatch (the owner's 2026-12-21 ruling — dispatch never blocks, the sweep converges).",
	})
	renewalWriteRetries = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: RenewalWriteRetriesMetricName,
		Help: "Bounded retry attempts of one renewal-plane write (applyRenewTx / applyLadderDeferTx — #2420 class 2), by op (renew|defer): each tick is one fault the per-write savepoint guard absorbed (rollback to savepoint, bounded backoff, re-attempt) that pre-fix aborted the ENTIRE sweep transaction. Healthy plane: zero. Retries at ceiling + exhaustion climbing = sustained contention.",
	}, []string{"op"})

	renewalWriteExhausted = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: RenewalWriteExhaustedMetricName,
		Help: "Renewal-plane writes whose bounded retry budget exhausted (#2420 class 2), by op (renew|defer): the LOUD exhaustion — each one DEFERS its victim (no write, no nudge, no wedge, no attempt burn; re-decided next sweep with evidence re-consulted) and emits the typed S4 event lease.{task}.deferred (reason=renewal_write_exhausted). Pre-fix the same fault silently dropped the pass's decisions behind a log line.",
	}, []string{"op"})

	consultDegraded = promauto.NewCounter(prometheus.CounterOpts{
		Name: ConsultDegradedMetricName,
		Help: "Victims whose observation consult answered TYPED-DEGRADED (#2420 class 2): the transport fault pre-fix read as evidence-absence, routing healthy mid-turn workers to the quiet arms (nudge → wedge). Post-fix the fault routes to the consult_degraded defer posture (bounded by the #2043 lapse arm and the #2128 fresh-due-mark arm — worker-anchored truth outranks the fault); this counter counts the fault itself, the always-on visibility the liveness seam's contract demands.",
	})
)

// PresenceInconsistent exposes the advisory-vs-published disagreement
// counter (by kind) for tests and dashboards.
func PresenceInconsistent() *prometheus.CounterVec { return presenceInconsistent }

// Trigger label values for DueMarksMetricName.
const (
	DueMarkTriggerEvent      = "event"
	DueMarkTriggerSweepLapse = "sweep_lapse"
	// DueMarkTriggerPresence — 0073 §3.5's store-native leg: due-marks
	// written by the sweep's presence scan (authority-class idle rows
	// whose settle is newer than the claim's advance clock), closing
	// #2118 (board-only workspaces: no usagestream gate, no fold —
	// sweep-side detection at ≤1 sweep + freshness lag). The lane-4
	// soak reads rate(event)/rate(presence) as the two fast paths'
	// share of ladder entries.
	DueMarkTriggerPresence = "presence"
)

// LeaseRenewals exposes the renewal counter (by source) for tests and
// dashboards — the StampWriteFailures accessor pattern: the counters are
// package-private; this is the read handle the increment pins assert
// deltas through (#2042 AC5).
func LeaseRenewals() *prometheus.CounterVec           { return leaseRenewalsBySource }
func LadderNudgesCounter() prometheus.Counter         { return ladderNudges }
func LadderWedgesCounter() prometheus.Counter         { return ladderWedges }
func LadderHeartbeatLapseCounter() prometheus.Counter { return ladderHeartbeatLapse }

// LadderFreshDueMarkGuardCounter exposes the #2128 fresh-due-mark
// veto's counter for tests and dashboards — the accessor pattern above.
func LadderFreshDueMarkGuardCounter() prometheus.Counter { return ladderFreshDueMarkGuard }

// HeartbeatNoAdvanceCyclesCounter exposes the no-advance budget's
// cycle counter for tests and dashboards.
func HeartbeatNoAdvanceCyclesCounter() prometheus.Counter { return heartbeatNoAdvanceCycles }

// DueMarks exposes the due-mark counter (by trigger) for tests and
// dashboards — the accessor pattern above.
func DueMarks() *prometheus.CounterVec { return dueMarksByTrigger }

// TurnAdvancesCounter exposes the turn-end advance telemetry counter
// for tests and dashboards.
func TurnAdvancesCounter() prometheus.Counter { return turnAdvances }

// SpawnFiresFailedCounter exposes the #2124 failed-fire counter for
// tests and dashboards — the accessor pattern above.
func SpawnFiresFailedCounter() prometheus.Counter { return spawnFiresFailed }

// LadderV3Escalations exposes the v3 owner-question counter (by
// origin) for tests and dashboards — the accessor pattern above.
func LadderV3Escalations() *prometheus.CounterVec { return ladderV3Escalations }

// LadderV3Defers exposes the v3 R4 deferral counter (by source) for
// tests and dashboards.
func LadderV3Defers() *prometheus.CounterVec { return ladderV3Defers }

// LadderSweepAbortsCounter exposes the whole-sweep abort counter for
// tests and dashboards (#2420 class 2 — the abort is counted, never a
// bare log line).
func LadderSweepAbortsCounter() prometheus.Counter { return ladderSweepAborts }

// QuotaEvictionsCounter is the worker quota eviction counter's read
// seam (the pins' assertion surface — the counter follows the
// persisted eviction, never the pre-commit attempt).
func QuotaEvictionsCounter() prometheus.Counter { return quotaEvictions }

// RenewalWriteRetries exposes the bounded retry counter (by op) for
// tests and dashboards (#2420 class 2).
func RenewalWriteRetries() *prometheus.CounterVec { return renewalWriteRetries }

// RenewalWriteExhausted exposes the loud-exhaustion counter (by op)
// for tests and dashboards (#2420 class 2).
func RenewalWriteExhausted() *prometheus.CounterVec { return renewalWriteExhausted }

// ConsultDegradedCounter exposes the typed-degraded consult counter
// for tests and dashboards (#2420 class 2).
func ConsultDegradedCounter() prometheus.Counter { return consultDegraded }

// QuietWakesCounter exposes the quiet-threshold wake's fired counter
// for tests and dashboards — the accessor pattern above.
func QuietWakesCounter() prometheus.Counter { return quietWakesFired }
