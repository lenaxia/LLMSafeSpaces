// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// sessionstate_metrics.go — US-69.12 (design 0055 R5 + §Rollout S4):
// seq advance, ledger states, promotion stalls, and snapshot/delivery
// costs become first-class observables. The sessionstate module stays
// prometheus-free (the seal): Authority.Metrics()/CheckStalls() are the
// bridge, and this wiring layer owns the registry.

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	"github.com/lenaxia/llmsafespaces/pkg/obs"
)

var sessionStateMetrics = struct {
	seqStall               *prometheus.GaugeVec
	ledgerDepth            *prometheus.GaugeVec
	stalledEntries         prometheus.Gauge
	promotionStall         *prometheus.GaugeVec
	snapshotSize           prometheus.Histogram
	snapshotLatency        prometheus.Histogram
	deliveryLatency        prometheus.Histogram
	wakeFailures           prometheus.Counter
	droppedEvents          prometheus.Gauge
	parserFailures         prometheus.Gauge
	panicsContained        prometheus.Gauge
	subscribers            prometheus.Gauge
	customValveEvents      prometheus.Counter
	reconciled             *prometheus.CounterVec
	reconcileEvidenceFails prometheus.Counter
	leaseGatherFails       prometheus.Counter
	orphanPartsAborted     prometheus.Counter
	answerBudgetExceeded   prometheus.Counter
	stopLatchAbortFails    prometheus.Counter
	stopRequests           *prometheus.CounterVec
	permissionAsksDenied   prometheus.Counter
	durableAsks            *prometheus.CounterVec
	boardTurnEndsPublished prometheus.Counter
	boardTurnEndProbeFails prometheus.Counter
	ledgerCompactRows      prometheus.Counter
	ledgerCompactFails     prometheus.Counter
}{
	seqStall: promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "llmsafespaces_seq_stall_seconds",
		Help: "Seconds since the sessionstate projection last advanced (R5 starvation signal: seq stalled while the pod runs; a reseed counts as advance).",
	}, []string{"workspace_id"}),
	ledgerDepth: promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "llmsafespaces_ledger_depth",
		Help: "Delivery-ledger row count per state (the funnel: ledgered -> admitted -> promoted/turn_ended, stalled and failed visible).",
	}, []string{"workspace_id", "state"}),
	stalledEntries: promauto.NewGauge(prometheus.GaugeOpts{
		Name: "llmsafespaces_stalled_entries",
		Help: "Delivery-ledger rows in the stalled state (admitted past the promotion deadline; the #1119 silent-strand class, visible).",
	}),
	promotionStall: promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "llmsafespaces_promotion_stall_seconds",
		Help: "Age of the oldest admitted-unpromoted ledger row (0 when none) — promotion stall before it crosses the stall deadline.",
	}, []string{"workspace_id"}),
	snapshotSize: promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "llmsafespaces_snapshot_size_bytes",
		Help:    "GetSnapshot response size in bytes (R9: O(in-flight state), never O(history)).",
		Buckets: []float64{1 << 10, 4 << 10, 16 << 10, 64 << 10, 256 << 10, 1 << 20, 4 << 20},
	}),
	snapshotLatency: promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "llmsafespaces_snapshot_latency_seconds",
		Help:    "GetSnapshot serving latency (the projection read plus ONE coalesced pod-local lease-refresh gather, #1310 slice B; US-69.4 budget unchanged).",
		Buckets: prometheus.ExponentialBuckets(0.001, 2, 13), // 1ms .. ~4s
	}),
	deliveryLatency: promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "llmsafespaces_delivery_202_latency_seconds",
		Help:    "Deliver ack latency — the 202 equivalent (idempotent fsync'd ledger ack; US-69.6/69.8 send-path budget).",
		Buckets: prometheus.ExponentialBuckets(0.001, 2, 13), // 1ms .. ~4s
	}),
	wakeFailures: promauto.NewCounter(prometheus.CounterOpts{
		Name: "llmsafespaces_wake_failures_total",
		Help: "Stall-wake attempts that errored (wake-only recovery failing is the escalation signal).",
	}),
	droppedEvents: promauto.NewGauge(prometheus.GaugeOpts{
		Name: "llmsafespaces_sessionstate_dropped_events",
		Help: "Cumulative harness events the projection dropped (seq-persist failures; integrity over availability).",
	}),
	parserFailures: promauto.NewGauge(prometheus.GaugeOpts{
		Name: "llmsafespaces_sessionstate_parser_failures",
		Help: "Cumulative harness payloads that failed contract translation (the recover wall's containment count).",
	}),
	panicsContained: promauto.NewGauge(prometheus.GaugeOpts{
		Name: "llmsafespaces_sessionstate_panics_contained",
		Help: "Cumulative parser panics contained by the recover wall.",
	}),
	subscribers: promauto.NewGauge(prometheus.GaugeOpts{
		Name: "llmsafespaces_sessionstate_subscribers",
		Help: "Active ABI stream subscribers (on-demand consumption health, D1-B).",
	}),
	customValveEvents: promauto.NewCounter(prometheus.CounterOpts{
		Name: "llmsafespaces_custom_valve_events_total",
		Help: "Custom (PART_TYPE_CUSTOM) part applications folded into the projection — the unknown-taxonomy drift signal's agentd successor (US-69.11): growth means extension kinds the pinned taxonomy does not name are flowing through the valve.",
	}),
	reconciled: promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "llmsafespaces_ledger_reconciled_total",
		Help: "Convergence outcomes per reconcile pass (outcome: ledger rows promoted | turn_ended | failed | busy_cleared by the #1311 store-evidence sweep; input_resolved_by_absence | input_appeared_from_truth pending-input lease diffs by #1310 slice B) — S7/S5's observable surface.",
	}, []string{"outcome"}),
	leaseGatherFails: promauto.NewCounter(prometheus.CounterOpts{
		Name: "llmsafespaces_lease_gather_failures_total",
		Help: "Cadence pending-gather failures (#1310 slice B): the lease truth source errored — the projection is untouched (skipped), and the flap-class outage is visible instead of silent.",
	}),
	reconcileEvidenceFails: promauto.NewCounter(prometheus.CounterOpts{
		Name: "llmsafespaces_reconcile_evidence_failures_total",
		Help: "Store-evidence reads that errored during ledger reconciliation (#1311) — rows untouched, retried next pass; never an authoritative empty.",
	}),
	orphanPartsAborted: promauto.NewCounter(prometheus.CounterOpts{
		Name: "llmsafespaces_orphan_parts_aborted_total",
		Help: "In-flight tool parts folded as aborted by the harness-restart sweep (#1342 S12 backstop) — every count is a turn that died without terminal part state.",
	}),
	answerBudgetExceeded: promauto.NewCounter(prometheus.CounterOpts{
		Name: "llmsafespaces_answer_budget_exceeded_total",
		Help: "Answer forwards that exceeded their 5s deadline budget (#1396) — every count is a would-be multi-minute hang surfaced as a typed retryable DeadlineExceeded instead.",
	}),
	stopLatchAbortFails: promauto.NewCounter(prometheus.CounterOpts{
		Name: "llmsafespaces_stop_latch_abort_failures_total",
		Help: "Latched user stops whose abort failed every attempt (tsk-spatial-coach-picnics) — every count is a Stop that answered success while the turn may still be running.",
	}),
	stopRequests: promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "agentd_stop_requests_total",
		Help: "Session stops by outcome (tsk-ember-pelican-supports): applied = the harness aborted the turn; escalated_kill = the harness process did not complete the abort within the bound (LLMSAFESPACES_PI_STOP_ESCALATE_SECONDS, default 10s) or the stop was forced, and was killed; latched = a user stop raced a turn admission and was latched; refused = a stop could not take the admission lock and was refused as retryable; stale = the named turn had already ended; failed = the abort errored. A latched stop's fired abort is counted again by its own outcome.",
	}, []string{"outcome"}),
	durableAsks: promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "llmsafespaces_durable_asks_total",
		Help: "Durable pending-input outcomes (design 0081 §3C): recovered = re-surfaced after a harness restart; answered_after_recovery = a recovered ask's answer resumed the session; reaped = the lost-input reaper re-surfaced an ask the harness dropped; expired = a recovered ask retired past its fixed 24h TTL instead of being re-surfaced.",
	}, []string{"outcome"}),
	permissionAsksDenied: promauto.NewCounter(prometheus.CounterOpts{
		Name: "llmsafespaces_permission_asks_denied_total",
		Help: "Permission asks on board-worker sessions resolved DENIED past the #2127 unanswered-ask bound — every count is a turn that was suspended on an ask no human answered and proceeded instead of parking forever.",
	}),
	boardTurnEndsPublished: promauto.NewCounter(prometheus.CounterOpts{
		Name: "llmsafespaces_board_turn_ends_published_total",
		Help: "Board turn-end events published at the harness-attested settle fold for claim-holder sessions (#2061/#2064 story 1) — the opencode leg's emission volume (the pi leg journals on the shared volume instead). The event carries zero liveness authority (#2042): a gap means degraded emission and the sweep backstop owns behavior verbatim, never the turn.",
	}),
	boardTurnEndProbeFails: promauto.NewCounter(prometheus.CounterOpts{
		Name: "llmsafespaces_board_turn_end_probe_failures_total",
		Help: "Contained board turn-end probe failures (#2061/#2064): seam panics contained at the emission site — a non-zero rate means the emission path is degraded, never that a harness turn was disturbed (R4).",
	}),
	ledgerCompactRows: promauto.NewCounter(prometheus.CounterOpts{
		Name: "llmsafespaces_ledger_compact_rows_total",
		Help: "Terminal delivery-ledger rows dropped by the #2194 compaction sweep (turn-ended/failed past retention — the WAL's boot-replay bound doing its work).",
	}),
	ledgerCompactFails: promauto.NewCounter(prometheus.CounterOpts{
		Name: "llmsafespaces_ledger_compact_failures_total",
		Help: "Failed delivery-ledger compaction rewrites (#2194): the WAL is untouched and the sweep retries next pass — a sustained non-zero rate is PVC degradation.",
	}),
}

// reconcileLast carries the last cumulative reconcile counters so the
// Prometheus counters advance by DELTAS (r2-2): boot/reseed-embedded
// sweeps record into the cumulative Metrics() counters only — the wiring
// bridge (recordSessionStateMetrics) is the single export path, so every
// sweep outcome (cadence pass AND the reseed-embedded boot heal) reaches
// the scrape surface. A monotonicity break (authority recreated) resets
// the baseline.
var reconcileLast = struct {
	mu sync.Mutex
	m  map[string]*sessionstate.Metrics
}{m: map[string]*sessionstate.Metrics{}}

var leaseLast = struct {
	mu       sync.Mutex
	resolved map[string]int64
	appeared map[string]int64
}{resolved: map[string]int64{}, appeared: map[string]int64{}}

func leaseResolvedDelta(workspaceID string, v int64) float64 {
	leaseLast.mu.Lock()
	defer leaseLast.mu.Unlock()
	prev, seen := leaseLast.resolved[workspaceID]
	leaseLast.resolved[workspaceID] = v
	if !seen || v < prev {
		// First scrape / monotonicity break: the FULL cumulative, per the
		// file's own convention (reconcileDeltas) — outcomes that
		// predate the watchdog's first tick still reach the series.
		return float64(v)
	}
	return float64(v - prev)
}

var leaseFailLast = struct {
	mu sync.Mutex
	m  map[string]int64
}{m: map[string]int64{}}

func leaseGatherFailDelta(workspaceID string, v int64) float64 {
	leaseFailLast.mu.Lock()
	defer leaseFailLast.mu.Unlock()
	prev, seen := leaseFailLast.m[workspaceID]
	leaseFailLast.m[workspaceID] = v
	if !seen || v < prev {
		return float64(v)
	}
	return float64(v - prev)
}

func leaseAppearedDelta(workspaceID string, v int64) float64 {
	leaseLast.mu.Lock()
	defer leaseLast.mu.Unlock()
	prev, seen := leaseLast.appeared[workspaceID]
	leaseLast.appeared[workspaceID] = v
	if !seen || v < prev {
		return float64(v)
	}
	return float64(v - prev)
}

func reconcileDeltas(workspaceID string, m *sessionstate.Metrics) (promoted, turnEnded, failed, busyCleared, evidenceFails float64) {
	reconcileLast.mu.Lock()
	defer reconcileLast.mu.Unlock()
	prev, seen := reconcileLast.m[workspaceID]
	if !seen || m.ReconcilePromoted < prev.ReconcilePromoted {
		reconcileLast.m[workspaceID] = &sessionstate.Metrics{
			ReconcilePromoted:      m.ReconcilePromoted,
			ReconcileTurnEnded:     m.ReconcileTurnEnded,
			ReconcileFailed:        m.ReconcileFailed,
			ReconcileBusyCleared:   m.ReconcileBusyCleared,
			ReconcileEvidenceFails: m.ReconcileEvidenceFails,
		}
		if seen {
			return 0, 0, 0, 0, 0 // baseline reset after authority recreation
		}
		// First scrape carries the full cumulative (customValveDelta's
		// convention): outcomes that predate the watchdog's first tick —
		// the boot-heal sweep — still reach the series.
		return float64(m.ReconcilePromoted), float64(m.ReconcileTurnEnded), float64(m.ReconcileFailed), float64(m.ReconcileBusyCleared), float64(m.ReconcileEvidenceFails)
	}
	promoted = float64(m.ReconcilePromoted - prev.ReconcilePromoted)
	turnEnded = float64(m.ReconcileTurnEnded - prev.ReconcileTurnEnded)
	failed = float64(m.ReconcileFailed - prev.ReconcileFailed)
	busyCleared = float64(m.ReconcileBusyCleared - prev.ReconcileBusyCleared)
	evidenceFails = float64(m.ReconcileEvidenceFails - prev.ReconcileEvidenceFails)
	reconcileLast.m[workspaceID] = &sessionstate.Metrics{
		ReconcilePromoted:      m.ReconcilePromoted,
		ReconcileTurnEnded:     m.ReconcileTurnEnded,
		ReconcileFailed:        m.ReconcileFailed,
		ReconcileBusyCleared:   m.ReconcileBusyCleared,
		ReconcileEvidenceFails: m.ReconcileEvidenceFails,
	}
	return promoted, turnEnded, failed, busyCleared, evidenceFails
}

// customValveLast carries the last cumulative per-workspace snapshot so
// the prometheus counter advances by DELTAS — Metrics() exposes
// cumulative counts and the watchdog scrapes repeatedly; re-Adding the
// cumulative value each pass would over-count. A monotonicity break
// (authority recreated) resets the baseline instead.
var customValveLast = struct {
	mu sync.Mutex
	m  map[string]int64
}{m: map[string]int64{}}

func customValveDelta(workspaceID string, cumulative int64) int64 {
	customValveLast.mu.Lock()
	defer customValveLast.mu.Unlock()
	prev, seen := customValveLast.m[workspaceID]
	if !seen || cumulative < prev {
		customValveLast.m[workspaceID] = cumulative
		if !seen {
			return cumulative
		}
		return 0 // baseline reset after authority recreation: no double count
	}
	customValveLast.m[workspaceID] = cumulative
	return cumulative - prev
}

// orphanPartsLast carries the last cumulative #1342 orphan-sweep count
// per workspace — same delta convention as customValveLast.
var orphanPartsLast = struct {
	mu sync.Mutex
	m  map[string]int64
}{m: map[string]int64{}}

// answerBudgetLast carries the last cumulative #1396 answer-budget count
// per workspace — same delta convention as customValveLast.
var answerBudgetLast = struct {
	mu sync.Mutex
	m  map[string]int64
}{m: map[string]int64{}}

// stopLatchAbortLast carries the last cumulative latched-abort failure
// count per workspace — same delta convention as answerBudgetLast.
var stopLatchAbortLast = struct {
	mu sync.Mutex
	m  map[string]int64
}{m: map[string]int64{}}

func stopLatchAbortDelta(workspaceID string, cumulative int64) int64 {
	stopLatchAbortLast.mu.Lock()
	defer stopLatchAbortLast.mu.Unlock()
	prev, seen := stopLatchAbortLast.m[workspaceID]
	stopLatchAbortLast.m[workspaceID] = cumulative
	if !seen {
		return cumulative
	}
	if cumulative < prev {
		return 0 // baseline reset after authority recreation: no double count
	}
	return cumulative - prev
}

func answerBudgetDelta(workspaceID string, cumulative int64) int64 {
	answerBudgetLast.mu.Lock()
	defer answerBudgetLast.mu.Unlock()
	prev, seen := answerBudgetLast.m[workspaceID]
	answerBudgetLast.m[workspaceID] = cumulative
	if !seen || cumulative < prev {
		if !seen {
			return cumulative
		}
		return 0 // baseline reset after authority recreation: no double count
	}
	return cumulative - prev
}

// durableAskLast carries the last cumulative durable-ask outcome counts per
// workspace and outcome (the delta helper's state).
var durableAskLast = struct {
	mu sync.Mutex
	m  map[string]int64
}{m: map[string]int64{}}

func durableAskDelta(workspaceID, outcome string, cumulative int64) int64 {
	durableAskLast.mu.Lock()
	defer durableAskLast.mu.Unlock()
	k := workspaceID + "\x00" + outcome
	prev, seen := durableAskLast.m[k]
	durableAskLast.m[k] = cumulative
	if !seen {
		return cumulative
	}
	if cumulative < prev {
		return 0 // baseline reset after authority recreation: no double count
	}
	return cumulative - prev
}

// stopOutcomeLast carries the last cumulative stop counts per workspace
// and outcome (the delta helper's state).
var stopOutcomeLast = struct {
	mu sync.Mutex
	m  map[string]int64
}{m: map[string]int64{}}

func stopOutcomeDelta(workspaceID, outcome string, cumulative int64) int64 {
	stopOutcomeLast.mu.Lock()
	defer stopOutcomeLast.mu.Unlock()
	k := workspaceID + "\x00" + outcome
	prev, seen := stopOutcomeLast.m[k]
	stopOutcomeLast.m[k] = cumulative
	if !seen {
		return cumulative
	}
	if cumulative < prev {
		return 0 // baseline reset after authority recreation: no double count
	}
	return cumulative - prev
}

// permissionAskLast carries the last cumulative #2127 permission-ask
// deny count per workspace (the delta helper's state).
var permissionAskLast = struct {
	mu sync.Mutex
	m  map[string]int64
}{m: map[string]int64{}}

// permissionAskDeniedDelta is the #2127 deny counter's delta helper
// (the answerBudgetDelta convention: first scrape counts the whole
// cumulative, a baseline reset after authority recreation counts 0).
func permissionAskDeniedDelta(workspaceID string, cumulative int64) int64 {
	permissionAskLast.mu.Lock()
	defer permissionAskLast.mu.Unlock()
	prev, seen := permissionAskLast.m[workspaceID]
	permissionAskLast.m[workspaceID] = cumulative
	if !seen {
		return cumulative
	}
	if cumulative < prev {
		return 0 // baseline reset after authority recreation: no double count
	}
	return cumulative - prev
}

// boardTurnEndLast carries the last cumulative #2061/#2064 board
// turn-end counters per workspace — same delta convention as
// answerBudgetLast (first scrape carries the full cumulative; a
// monotonicity break resets the baseline instead of double-counting).
var boardTurnEndLast = struct {
	mu         sync.Mutex
	published  map[string]int64
	probeFails map[string]int64
}{published: map[string]int64{}, probeFails: map[string]int64{}}

func boardTurnEndDeltas(workspaceID string, published, probeFails int64) (dp, df int64) {
	boardTurnEndLast.mu.Lock()
	defer boardTurnEndLast.mu.Unlock()
	dp = boardTurnEndDeltaLocked(boardTurnEndLast.published, workspaceID, published)
	df = boardTurnEndDeltaLocked(boardTurnEndLast.probeFails, workspaceID, probeFails)
	return dp, df
}

func boardTurnEndDeltaLocked(m map[string]int64, workspaceID string, v int64) int64 {
	prev, seen := m[workspaceID]
	m[workspaceID] = v
	if !seen {
		return v
	}
	if v < prev {
		return 0 // baseline reset after authority recreation
	}
	return v - prev
}

func orphanPartsDelta(workspaceID string, cumulative int64) int64 {
	orphanPartsLast.mu.Lock()
	defer orphanPartsLast.mu.Unlock()
	prev, seen := orphanPartsLast.m[workspaceID]
	if !seen || cumulative < prev {
		orphanPartsLast.m[workspaceID] = cumulative
		if !seen {
			return cumulative
		}
		return 0
	}
	orphanPartsLast.m[workspaceID] = cumulative
	return cumulative - prev
}

// recordSessionStateMetrics pulls one Metrics() snapshot into the gauges.
func recordSessionStateMetrics(workspaceID string, a *sessionstate.Authority) {
	if a == nil {
		return
	}
	if workspaceID == "" {
		workspaceID = "unknown"
	}
	m := a.Metrics()
	sessionStateMetrics.seqStall.WithLabelValues(workspaceID).Set(m.SecondsSinceSeqAdvance)
	sessionStateMetrics.promotionStall.WithLabelValues(workspaceID).Set(m.OldestPromotionStallSeconds)
	sessionStateMetrics.stalledEntries.Set(float64(m.StalledEntries))
	sessionStateMetrics.droppedEvents.Set(float64(m.DroppedEvents))
	sessionStateMetrics.parserFailures.Set(float64(m.ParserFailures))
	sessionStateMetrics.panicsContained.Set(float64(m.PanicsContained))
	sessionStateMetrics.subscribers.Set(float64(m.Subscribers))
	if d := customValveDelta(workspaceID, m.CustomValveEvents); d > 0 {
		sessionStateMetrics.customValveEvents.Add(float64(d))
	}
	// #1342 S12: harness-restart orphan sweeps — delta of the cumulative
	// counter (customValveDelta's convention; the sweep can also run from
	// the generation-change reseed outside this loop's own pass).
	if d := orphanPartsDelta(workspaceID, m.OrphanPartsAborted); d > 0 {
		sessionStateMetrics.orphanPartsAborted.Add(float64(d))
	}
	// r2-2: the single Prometheus export for reconcile outcomes — deltas
	// of the cumulative counters, so reseed-embedded sweeps (which never
	// pass through this loop's own Reconcile return) are counted too.
	if p, te, f, bc, ev := reconcileDeltas(workspaceID, &m); p+te+f+bc+ev > 0 {
		if p > 0 {
			sessionStateMetrics.reconciled.WithLabelValues("promoted").Add(p)
		}
		if te > 0 {
			sessionStateMetrics.reconciled.WithLabelValues("turn_ended").Add(te)
		}
		if f > 0 {
			sessionStateMetrics.reconciled.WithLabelValues("failed").Add(f)
		}
		if bc > 0 {
			sessionStateMetrics.reconciled.WithLabelValues("busy_cleared").Add(bc)
		}
		if ev > 0 {
			sessionStateMetrics.reconcileEvidenceFails.Add(ev)
		}
	}
	// #1310 slice B: lease outcomes ride the same convergence counter
	// family (resolved_by_absence / appeared_from_truth) so the incident
	// class's heal is as observable as every other one.
	if d := leaseResolvedDelta(workspaceID, m.LeaseResolved); d > 0 {
		sessionStateMetrics.reconciled.WithLabelValues("input_resolved_by_absence").Add(d)
	}
	if d := leaseAppearedDelta(workspaceID, m.LeaseAppeared); d > 0 {
		sessionStateMetrics.reconciled.WithLabelValues("input_appeared_from_truth").Add(d)
	}
	if d := leaseGatherFailDelta(workspaceID, m.LeaseGatherFails); d > 0 {
		sessionStateMetrics.leaseGatherFails.Add(d)
	}
	// #1396: budget-expired answer forwards — same delta convention (the
	// authority exposes the cumulative; the scrape is periodic).
	if d := answerBudgetDelta(workspaceID, m.AnswerBudgetExceeded); d > 0 {
		sessionStateMetrics.answerBudgetExceeded.Add(float64(d))
	}
	// tsk-spatial-coach-picnics: latched stops whose abort failed.
	if d := stopLatchAbortDelta(workspaceID, m.StopLatchAbortFailures); d > 0 {
		sessionStateMetrics.stopLatchAbortFails.Add(float64(d))
	}
	// tsk-ember-pelican-supports: every stop by outcome.
	for outcome, cum := range a.StopOutcomes() {
		if d := stopOutcomeDelta(workspaceID, outcome, cum); d > 0 {
			sessionStateMetrics.stopRequests.WithLabelValues(outcome).Add(float64(d))
		}
	}
	// Design 0081 §3C: durable-ask outcomes — same delta convention.
	for _, o := range []struct {
		name string
		cum  int64
	}{{"recovered", m.AsksRecovered}, {"answered_after_recovery", m.AsksAnsweredAfterRecovery}, {"reaped", m.AsksReaped}, {"expired", m.AsksExpired}} {
		if d := durableAskDelta(workspaceID, o.name, o.cum); d > 0 {
			sessionStateMetrics.durableAsks.WithLabelValues(o.name).Add(float64(d))
		}
	}
	// #2127: permission asks resolved DENIED past the unanswered-ask
	// bound — same delta convention (the authority exposes the
	// cumulative; the scrape is periodic).
	if d := permissionAskDeniedDelta(workspaceID, m.PermissionAskDenied); d > 0 {
		sessionStateMetrics.permissionAsksDenied.Add(float64(d))
	}
	// #2061/#2064 story 1: the board turn-end publication's counters —
	// same delta convention. The pi leg journals on the shared volume
	// (its contained failures live in the supervise-pi process and do
	// not cross this bridge).
	if dp, df := boardTurnEndDeltas(workspaceID, m.BoardTurnEndsPublished, m.BoardTurnEndProbeFailures); dp > 0 || df > 0 {
		if dp > 0 {
			sessionStateMetrics.boardTurnEndsPublished.Add(float64(dp))
		}
		if df > 0 {
			sessionStateMetrics.boardTurnEndProbeFails.Add(float64(df))
		}
	}
	// The funnel: reset-then-set so vanished states drop to zero instead
	// of lingering at their last value.
	for state, n := range m.LedgerDepths {
		sessionStateMetrics.ledgerDepth.WithLabelValues(workspaceID, state).Set(float64(n))
	}
}

// runSessionStateWatchdog drives the ledger convergence pass + stall
// detector + WAL compaction + gauge refresh: one pass per interval
// (production: sessionstate.ReconcileCadence — half the 30s
// lease-convergence bound, so one missed tick still converges inside
// L4/L5; tests shrink it). Wake failures increment the counter per
// errored attempt (the escalation signal). The reconcile pass is
// store-evidence-driven (#1311): stranded rows sweep, BUSY re-derives
// from harness truth, evidence failures are visible and never
// authoritative. The compaction leg is #2194's sweep — its OWN cadence
// (daily evaluation + the row-floor arm), evaluated on this tick; the
// rewrite runs only when a terminal row is past retention.
func runSessionStateWatchdog(ctx context.Context, workspaceID string, a *sessionstate.Authority, every time.Duration) {
	if a == nil {
		return
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			rec := a.Reconcile(ctx)
			if rec.EvidenceFailures > 0 {
				log.Warn("agentd: sessionstate reconcile — store evidence read failed (rows untouched, retrying next pass)",
					zap.Int("evidenceFailures", rec.EvidenceFailures))
			}
			if advanced := rec.Promoted + rec.TurnEnded + rec.Failed + rec.BusyCleared; advanced > 0 {
				log.Info("agentd: sessionstate reconcile — converged stranded state",
					zap.Int("promoted", rec.Promoted), zap.Int("turnEnded", rec.TurnEnded),
					zap.Int("failed", rec.Failed), zap.Int("busyCleared", rec.BusyCleared))
			}
			if rec.LeaseResolved+rec.LeaseAppeared > 0 {
				log.Info("agentd: sessionstate reconcile — pending leases converged",
					zap.Int("resolvedByAbsence", rec.LeaseResolved), zap.Int("appearedFromTruth", rec.LeaseAppeared))
			}
			if rec.PermissionAskDenied > 0 {
				log.Info("agentd: sessionstate reconcile — permission-ask deny bound freed stalled board workers",
					zap.Int("permissionAsksDenied", rec.PermissionAskDenied))
			}
			// Counter export rides recordSessionStateMetrics' delta
			// bridge below — the SINGLE export path, so reseed-embedded
			// sweeps (whose outcomes never appear in this loop's return)
			// are counted identically (r2-2).
			stats := a.CheckStalls(ctx)
			if stats.WakeFailures > 0 {
				sessionStateMetrics.wakeFailures.Add(float64(stats.WakeFailures))
			}
			if stats.Stalled > 0 {
				log.Warn("agentd: sessionstate stall — admitted row crossed the promotion deadline (wake fired)",
					zap.Int("stalled", stats.Stalled), zap.Int("wakeFailures", stats.WakeFailures))
			}
			// #2194: the delivery-WAL compaction sweep, riding this loop
			// (no new process): due daily or at the row floor, it drops
			// terminal rows past retention — the WAL holds in-flight +
			// in-retention rows, so boot replay stays bounded for the
			// pod's lifetime.
			cs := a.DeliveryCompactSweep(time.Now())
			if cs.Err != nil {
				sessionStateMetrics.ledgerCompactFails.Add(1)
				log.Warn("agentd: sessionstate ledger compaction — rewrite failed (WAL untouched, retrying next pass)",
					zap.Error(cs.Err))
			}
			if cs.Swept {
				sessionStateMetrics.ledgerCompactRows.Add(float64(cs.Dropped))
				log.Info("agentd: sessionstate ledger compaction — dropped terminal rows past retention",
					zap.Int("dropped", cs.Dropped))
			}
			recordSessionStateMetrics(workspaceID, a)
			// End-of-pass stamp: the Help contract says last COMPLETED
			// pass — a wedge anywhere in this tick (reconcile, stalls,
			// metrics) freezes the stamp at the previous pass (review r1).
			// The family lives in pkg/obs (single registration shared
			// with the API binary's loops — 0c part 2).
			obs.StampLoopLastRun(obs.LoopReconcileWatchdog)
		}
	}
}

// statusWriter counts response bytes (snapshot-size measurement).
type statusWriter struct {
	http.ResponseWriter
	bytes int64
}

func (w *statusWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}

// instrumentABISurface times + sizes the two budget-carrying ABI ops by
// procedure suffix: Deliver → the 202-equivalent ack latency; GetSnapshot
// → snapshot latency + size. Reads stay unmeasured (they are not budget
// carriers) and nothing here touches the harness.
func instrumentABISurface(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/Deliver"):
			start := time.Now()
			sw := &statusWriter{ResponseWriter: w}
			h.ServeHTTP(sw, r)
			sessionStateMetrics.deliveryLatency.Observe(time.Since(start).Seconds())
		case strings.HasSuffix(r.URL.Path, "/GetSnapshot"):
			start := time.Now()
			sw := &statusWriter{ResponseWriter: w}
			h.ServeHTTP(sw, r)
			sessionStateMetrics.snapshotLatency.Observe(time.Since(start).Seconds())
			sessionStateMetrics.snapshotSize.Observe(float64(sw.bytes))
		default:
			h.ServeHTTP(w, r)
		}
	})
}
