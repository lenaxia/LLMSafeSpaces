// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// reconcile.go — epic-71 / 1b (#1311): ledger store-evidence convergence.
// The ledger is platform truth for delivery lifecycle, but its non-terminal
// rows are LEASES against the harness store, not facts: rows land in
// LEDGERED/ADMITTED/STALLED and stay there when the events that would
// advance them are lost (harness death mid-turn, agentd restart, promotion
// event dropped). The reconcile pass re-derives every unresolved row from
// store evidence — never assumes, never errors on absence — and re-derives
// BUSY from the same evidence (the ledger side supplies "no un-promoted
// admissions" to #1310's status re-derivation).
//
// Invariants served: S7 (ledger ⊆ evidence past no deadline), S8 (reopen +
// reseed satisfies S7 with no operator action — the sweep runs inside every
// Reseed, so deploying it auto-heals wedged sessions), L4/L5 (bounded
// convergence on the ReconcileCadence ticker).
//
// Concurrency shape (review r1): evidence is gathered OUTSIDE the session
// locks (a live V1 admission holds its session lock for the whole LLM
// turn, up to 3 minutes); the sweep then takes each session's lock with
// TryLock — a session mid-admission is SKIPPED this pass (its rows are
// being driven; the next tick converges), so one long turn can never
// head-of-line-block the sweep. Staleness across the gather→lock window
// is closed two ways: rows whose messageID was not queried for this
// pass's evidence are never resolved on it, and a busy-mark newer than
// the evidence (rec.lastBusySeq > seqAtEvidence) blocks the busy-clear.

// LeaseConvergenceBound is the epic-71 lease clock: the shared convergence
// bound for every lease this authority holds (#1311's ledger deadlines and
// #1310's pending-input lease — ONE constant, proposed 30s per the stress
// matrix, tune before freezing).
const LeaseConvergenceBound = 30 * time.Second

// ReconcileCadence is the background reconcile-pass interval: half the
// convergence bound, so one missed tick still converges inside it.
const ReconcileCadence = LeaseConvergenceBound / 2

// defaultAdmissionDeadline bounds the LEDGERED state: a row that has not
// admitted within this window (retry envelope ~6s + boot replay) is swept
// to FAILED — re-armable at attempt+1 by the outbox.
const defaultAdmissionDeadline = 1 * time.Minute

// defaultReconcileTimeout bounds one pass's evidence I/O: a hung store
// must not wedge the watchdog (page budgets bound the happy path; this
// caps the pathological one).
const defaultReconcileTimeout = 10 * time.Second

// ReconcileStats reports one reconcile pass's outcome (S7's observable
// surface: what the sweep advanced, what it could not).
type ReconcileStats struct {
	// Promoted / TurnEnded / Failed count rows the pass advanced.
	Promoted  int
	TurnEnded int
	Failed    int
	// DeclaredTimeouts counts tool parts terminated by #1576 layer 2 —
	// past their own declared deadline (store-independent, runs first).
	DeclaredTimeouts int
	// PermissionAskDenied (#2127) counts permission asks on
	// board-worker sessions the pass resolved DENIED past the
	// PermissionAskBound (resolve-by-absence races included) — every
	// count is a turn that was suspended on an unanswered ask and
	// proceeded instead of parking forever.
	PermissionAskDenied int
	// BusyCleared counts sessions whose BUSY view was re-derived idle
	// (evidence idle + no unresolved rows remain).
	BusyCleared int
	// EvidenceFailures counts store-evidence reads that errored — rows
	// were left untouched (never an authoritative empty) and retry on the
	// next pass.
	EvidenceFailures int
	// LeaseResolved/LeaseAppeared: #1310 slice B pending-lease diff
	// outcomes (asks resolved by absence; asks appeared from live truth).
	LeaseResolved int
	LeaseAppeared int
}

// Reconcile runs one store-evidence convergence pass over the ledger and
// the BUSY projection. Serialized against Reseed (reseedMu); per-session
// row advancement runs under the session's single-flight lock (TryLock —
// skip, never wait) so it can never interleave with an in-flight admission
// nor block behind one. Store I/O happens outside every authority lock and
// is bounded by the pass deadline (M3.1: no synchronous harness call on a
// hot path — this is a background/ cadence pass, never request-scoped).
func (a *Authority) Reconcile(ctx context.Context) ReconcileStats {
	// #2127 deny bound FIRST, outside reseedMu and store-independent:
	// the arm forwards DENY replies through the answer budget (a
	// harness POST — never held under the reseed serialization that
	// Reseed's embedded sweep keeps tight) and needs no store
	// evidence; an unwired seam (no Actor / no BoardWorkers) is a
	// byte-identical no-op.
	denied := a.enforcePermissionAskBound(ctx, time.Now())
	a.reseedMu.Lock()
	defer a.reseedMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, a.reconcileTimeout())
	defer cancel()
	stats := a.reconcileLocked(ctx)
	stats.PermissionAskDenied = denied
	return stats
}

// enforceDeclaredTimeoutsLocked is #1576 layer 2: tool parts still
// RUNNING past their own DECLARED deadline (input "timeout" ms,
// registered at upsert) fold terminal — ERROR with
// DeclaredTimeoutReason and a completed stamp — so the turn fails
// visibly; the busy derivation drops the dead leg via
// activePartCount (terminal TOOL parts stop counting, projection.go).
// Zero heuristics: parts without a declared timeout are untouched
// (layer 3's process liveness owns that class). Returns how many
// parts terminated.
// a.mu must be held.
func (a *Authority) enforceDeclaredTimeoutsLocked(now time.Time) int64 {
	var terminated int64
	for sid, rec := range a.sessions {
		if rec == nil || len(rec.toolDeadlines) == 0 {
			continue
		}
		for _, p := range rec.inFly {
			id := p.GetId()
			dl, ok := rec.toolDeadlines[id]
			if !ok || !now.After(dl) {
				continue
			}
			tool, isTool := p.GetPayload().(*abiv1.Part_Tool)
			if !isTool {
				delete(rec.toolDeadlines, id)
				continue
			}
			if tool.Tool.GetState().GetStatus() != abiv1.ToolStatus_TOOL_STATUS_RUNNING {
				delete(rec.toolDeadlines, id)
				continue
			}
			// Per-part stamp (r1): a single shared *timestamppb.Timestamp
			// aliased across parts is read-only-safe today but fragile —
			// any future mutation of one part's stamp would corrupt all.
			tool.Tool.State = &abiv1.ToolState{
				Status:      abiv1.ToolStatus_TOOL_STATUS_ERROR,
				Error:       DeclaredTimeoutReason,
				StartedAt:   tool.Tool.GetState().GetStartedAt(),
				CompletedAt: timestamppb.New(now),
			}
			delete(rec.toolDeadlines, id)
			terminated++
			// The busy effect (r1's core finding): rec.busy is the
			// SSE STREAMING flag — in the wedge scenario the harness
			// is dead and NEVER sends the IDLE that would clear it,
			// so dead parts alone kept busy latched true forever.
			// When the fold terminates the session's LAST active
			// part, the turn is dead by the model's own contract:
			// clear the streaming flag and mark the session ERROR
			// ("the turn fails visibly" — and the #1578 terminal veto
			// arms: the residual terminal parts can never flip the
			// view back to BUSY).
			if activePartCount(rec.inFly) == 0 {
				wasBusy := rec.busy
				rec.busy = false
				rec.status = abiv1.SessionStatus_SESSION_STATUS_ERROR
				rec.foldedDead = true
				if wasBusy && a.turnCuts != nil {
					// The turn died under a wedged tool: an interruption,
					// so a restart inside the window re-drives it.
					a.turnCutEndLocked(sid, &abiv1.Error{Code: "aborted_system", Message: DeclaredTimeoutReason})
				}
			}
		}
	}
	return terminated
}

// reconcileLocked is Reconcile's core; reseedMu must be held (Reseed calls
// it with seeds it already read).
func (a *Authority) reconcileLocked(ctx context.Context) ReconcileStats {
	// #1576 layer 2 runs FIRST and store-independent (r1 moved it
	// above the store gate — its three "store-independent" comments
	// were false below it): past-deadline declared timeouts are
	// objective dead signals — no evidence read should sit between
	// the model's own contract and the fold.
	a.mu.Lock()
	declaredTimeouts := a.enforceDeclaredTimeoutsLocked(time.Now())
	a.mu.Unlock()
	if declaredTimeouts > 0 {
		zap.L().Info("sessionstate: declared-timeout fold terminated RUNNING parts",
			zap.Int64("terminated", declaredTimeouts))
	}
	if a.cfg.Store == nil {
		return ReconcileStats{DeclaredTimeouts: int(declaredTimeouts)} //nolint:gosec // G115: bounded by in-flight part count
	}
	var rows map[string]struct{}
	if a.ledger != nil {
		rows = a.ledger.unresolvedSessions()
	}
	busy := a.busySessions()
	pending := a.pendingSessions()
	known := a.knownSessionCount()

	// Cheap no-op gate: no ledger rows, no wedged busy, no projected asks,
	// and no known sessions at all. Known sessions keep the pass on the
	// cadence even from a fully idle projection — status-event loss in the
	// harness→idle→busy direction has no projection-side signal (#1310
	// slice B's L4 leg); the gather IS the slow cadence the lease model
	// prescribes, and it stays pod-local.
	if len(rows) == 0 && len(busy) == 0 && len(pending) == 0 && known == 0 {
		return ReconcileStats{}
	}

	// Stamp the freshness clock BEFORE the evidence read (review r2-1):
	// a busy-fold landing DURING the store read must postdate the stamp,
	// or the busy-clear gate would clear a live turn the evidence never
	// saw.
	seqAtEvidence := a.currentSeq()
	seeds, err := a.cfg.Store.SessionStates(ctx)
	if err != nil {
		a.logger.Warn("sessionstate reconcile: store evidence read failed — rows untouched",
			zap.Error(err))
		stats := ReconcileStats{EvidenceFailures: 1}
		a.recordReconcile(stats)
		return stats
	}
	var stats ReconcileStats
	if a.ledger != nil {
		stats = a.sweepAgainstEvidence(ctx, seeds, seqAtEvidence)
	}
	// AFTER the sweep (r1): the sweep's return REPLACES stats —
	// assigning DeclaredTimeouts earlier let the field be wiped
	// (the r1 test caught the fold counting 0 through the public
	// pass while the deadline was consumed).
	stats.DeclaredTimeouts = int(declaredTimeouts) //nolint:gosec // G115: bounded by in-flight part count
	a.rederiveStatuses(seeds)
	if ctx.Err() != nil {
		// The sweep already returned partial stats; running the lease
		// diff against a dead context would only classify the
		// cancellation itself as a gather failure on the scrape (r4).
		a.recordReconcile(stats)
		return stats
	}
	r, ap, lerr := a.diffPendingLeases(ctx)
	stats.LeaseResolved, stats.LeaseAppeared = r, ap
	a.mu.Lock()
	a.leaseResolvedCum += int64(r)
	a.leaseAppearedCum += int64(ap)
	a.mu.Unlock()
	if lerr != nil {
		// Same observable-surface discipline as evidence failures: a
		// failed pending gather bumps the counter and the watchdog log,
		// never just an inline line (r2 finding: the discarded error).
		stats.EvidenceFailures++
	}
	// Recorded HERE, with the complete stats (ledger sweep + lease diff
	// + failures): sweepAgainstEvidence no longer records on its own, so
	// lease outcomes and gather failures reach the exported counters
	// even on ledger-less authorities (r3 finding 1) — and a canceled
	// sweep's partial outcomes still record.
	a.recordReconcile(stats)
	return stats
}

// sweepAgainstEvidence applies the reconciliation matrix per session:
//
//	LEDGERED  past admission deadline + NO evidence of live work → FAILED (re-armable)
//	ADMITTED/STALLED + message present in store                   → PROMOTED
//	ADMITTED/STALLED + turn ended (idle/ERROR/absent)             → TURN_ENDED
//	anything else (busy session, unqueried messageID)             → stays
//
// "No evidence" for LEDGERED is the session status: a BUSY store session
// is evidence an admission/turn may be live for the row — the sweep holds.
// Message-absence is only consulted from a SUCCESSFUL read: an evidence
// error skips the refinement (counted) but status evidence still applies.
// BUSY is re-derived on the same evidence, gated by seq: a busy-mark newer
// than the evidence read is not cleared.
func (a *Authority) sweepAgainstEvidence(ctx context.Context, seeds map[string]SessionSeed, seqAtEvidence uint64) ReconcileStats {
	var stats ReconcileStats
	if a.ledger == nil {
		return stats
	}

	sessions := make(map[string]struct{}, len(seeds))
	for sid := range a.ledger.unresolvedSessions() {
		sessions[sid] = struct{}{}
	}
	for _, sid := range a.busySessions() {
		sessions[sid] = struct{}{}
	}
	ordered := make([]string, 0, len(sessions))
	for sid := range sessions {
		ordered = append(ordered, sid)
	}
	sort.Strings(ordered)

	for _, sid := range ordered {
		if ctx.Err() != nil {
			// A canceled pass returns partial stats; reconcileLocked
			// records them with the lease outcomes attached (r3: the
			// single recording point is the pass end).
			return stats
		}
		seed, inStore := seeds[sid]
		// #1722's settle signal is EXPLICIT: the turn is observably
		// finished only when the store evidence says so AND the
		// harness's live registry holds no live turn (seed.LiveBusy).
		// The LIST status the evidence reads is idle-biased (opencode's
		// session records survive the turn; the wiring hard-defaults
		// unknown shapes to idle), so a silent long tool run must not
		// settle mid-turn — the registry is the live truth.
		turnEnded := !inStore || seed.Status == abiv1.SessionStatus_SESSION_STATUS_IDLE ||
			seed.Status == abiv1.SessionStatus_SESSION_STATUS_ERROR
		turnEnded = turnEnded && !seed.LiveBusy

		rows := a.ledger.rowsForSweep(sid)
		need := make([]string, 0, len(rows))
		for _, r := range rows {
			if r.MessageID != "" {
				need = append(need, r.MessageID)
			}
		}
		var present map[string]bool
		if len(need) > 0 {
			p, err := a.cfg.Store.MessagePresence(ctx, sid, need)
			if err != nil {
				// No usable message evidence — but status evidence stands:
				// the turn-ended arm still applies (a nil present map is
				// safe in the matrix; rows in busy sessions fall through
				// untouched either way). Counted, retried next pass.
				stats.EvidenceFailures++
				a.logger.Warn("sessionstate reconcile: message evidence read failed — continuing on status evidence",
					zap.String("session", sid), zap.Error(err))
			} else {
				present = p
			}
		}
		queried := make(map[string]bool, len(need))
		for _, id := range need {
			queried[id] = true
		}

		lock := a.sessionLock(sid)
		if !lock.TryLock() {
			// A live admission holds the session (a V1 turn runs up to
			// 3 minutes under this lock): skipping keeps the pass bounded
			// — its rows are being driven, the next tick converges them.
			continue
		}
		promoted, ended, failed := a.ledger.sweepSession(sid, present, queried, turnEnded, time.Now())
		lock.Unlock()
		stats.Promoted += promoted
		stats.TurnEnded += ended
		stats.Failed += failed

		// Busy re-derivation (L4): busy/idle ground truth is the harness
		// (#1312 ownership table — busy iff a turn runs). A LEDGERED row
		// is queued-not-running, so evidence-idle clears busy regardless
		// of queued entries; a busy-mark NEWER than the evidence read is
		// not cleared (a turn started while the pass was gathering).
		if turnEnded {
			evStatus := abiv1.SessionStatus_SESSION_STATUS_IDLE
			if inStore {
				evStatus = seed.Status
			}
			stats.BusyCleared += a.clearBusyFromEvidence(sid, evStatus, seqAtEvidence)
		}
	}
	// The pass end (reconcileLocked) is the single recording site —
	// cadence passes AND reseed-embedded sweeps flow through it.
	return stats
}

// recordReconcile folds one pass's outcomes into the cumulative Metrics
// counters (S7's observable surface).
func (a *Authority) recordReconcile(stats ReconcileStats) {
	if stats == (ReconcileStats{}) {
		return
	}
	a.mu.Lock()
	a.reconPromoted += int64(stats.Promoted)
	a.reconTurnEnded += int64(stats.TurnEnded)
	a.reconFailed += int64(stats.Failed)
	a.reconBusyCleared += int64(stats.BusyCleared)
	a.reconEvidenceFails += int64(stats.EvidenceFailures)
	a.mu.Unlock()
}

// clearBusyFromEvidence re-derives one session's BUSY view from sweep
// evidence: the harness is not running a turn, so busy must not survive
// (L4). evStatus carries the evidence's own status (IDLE for an absent
// session; ERROR keeps the error visible). seqAtEvidence gates staleness:
// a busy-mark folded AFTER the evidence read (rec.lastBusySeq newer) is a
// live turn the evidence never saw — it survives the pass. Returns 1 when
// the view was cleared.
//
// #1722: the clear is an ORDERED PUBLICATION, not a silent mutation. The
// abort case's clear burst (session.error + session.status idle +
// session.idle, ~30ms on the wire) rides the tracker's replay-less /event
// subscription; lost to a recycle gap it never reaches the projection,
// and this pass is then the ONLY holder of the settle — mutating without
// fanout left every downstream bridge (the API consumer publishing
// session.status SSE to the user stream) unaware, so the busy badge
// stuck forever. The transition now crosses applyLocked: seq-assigned,
// folded (same state change as before), and fanned out so subscribers
// converge exactly as they would on the harness's own idle event.
//
// The publication persists the seq cursor under a.mu (fsync — the same
// cost every Ingest pays); a cursor-persist failure drops the event, in
// which case 0 returns so BusyCleared does not overcount the settle —
// the next pass retries it.
func (a *Authority) clearBusyFromEvidence(sid string, evStatus abiv1.SessionStatus, seqAtEvidence uint64) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	rec, ok := a.sessions[sid]
	if !ok || !rec.busy || rec.lastBusySeq > seqAtEvidence {
		return 0
	}
	seqBefore := a.seq
	a.applyLocked(&abiv1.Event{
		SessionId: sid,
		Type:      abiv1.EventType_EVENT_TYPE_SESSION_STATUS,
		Status:    evStatus,
	})
	if a.seq == seqBefore {
		return 0 // cursor persist failed — the settle did not publish
	}
	return 1
}

// PermissionAskBoundDefault is the #2127 bound: how long an
// unanswered PERMISSION ask on a board-worker session may suspend the
// turn before the reconcile pass resolves it DENIED. 10m aligns with
// the board's NudgeMeasureWindow posture (≥3× the worst observed
// legitimate response latency) — the API-side pending-input coupling
// stages the row within one board sweep (30s), so the orchestrator
// holds nearly the whole window to answer before the bound frees the
// worker.
const PermissionAskBoundDefault = 10 * time.Minute

// permissionAskDenyBoundEnv is the #2127 knob's env leg, resolved by New
// (#2191's single site — every harness leg's authority construction flows
// through it): env LLMSAFESPACES_PERMISSION_ASK_DENY_BOUND (seconds).
// Unset, malformed, or non-positive ⇒ PermissionAskBoundDefault — a broken
// knob must never widen into a zero bound.
func permissionAskDenyBoundEnv() time.Duration {
	v := strings.TrimSpace(os.Getenv("LLMSAFESPACES_PERMISSION_ASK_DENY_BOUND"))
	if v == "" {
		return PermissionAskBoundDefault
	}
	secs, err := strconv.Atoi(v)
	if err != nil || secs <= 0 {
		return PermissionAskBoundDefault
	}
	return time.Duration(secs) * time.Second
}

// askDenyCandidate is one permission ask past the bound on a
// board-worker session.
type askDenyCandidate struct {
	sessionID string
	inputID   string
	age       time.Duration
}

// pendingAskSnapshot is one projected PERMISSION ask with its
// first-seen stamp (the collection shape — a.mu only, no seam calls
// under the lock).
type pendingAskSnapshot struct {
	sessionID string
	inputID   string
	firstSeen time.Time
}

// permissionAskBound resolves the effective bound (zero/negative ⇒ the
// default — an unset knob must never become a zero bound). New
// normalizes the field since #2191 (the env knob resolved at the
// construction site), so the guard is belt-only: it holds the
// never-a-zero-bound rule even for an authority shape that skipped the
// constructor.
func (a *Authority) permissionAskBound() time.Duration {
	if a.cfg.PermissionAskBound <= 0 {
		return PermissionAskBoundDefault
	}
	return a.cfg.PermissionAskBound
}

// snapshotPermissionAsks snapshots every projected PERMISSION ask
// with its first-seen stamp. a.mu only: no seam consults under the
// lock (the BoardWorkers gate may hydrate the registry from the
// shared file — the probe's never-block discipline).
func (a *Authority) snapshotPermissionAsks(now time.Time) []pendingAskSnapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []pendingAskSnapshot
	for sid, rec := range a.sessions {
		if rec == nil || len(rec.pending) == 0 {
			continue
		}
		for id, in := range rec.pending {
			if in.GetKind() != abiv1.InputKind_INPUT_KIND_PERMISSION {
				continue
			}
			first, ok := rec.pendingFirstSeen[id]
			if !ok {
				// Defensive: every fold path stamps; a miss (a future
				// producer) starts the window NOW rather than denying an
				// ask of unknown age.
				first = now
				if rec.pendingFirstSeen == nil {
					rec.pendingFirstSeen = map[string]time.Time{}
				}
				rec.pendingFirstSeen[id] = now
			}
			out = append(out, pendingAskSnapshot{sessionID: sid, inputID: id, firstSeen: first})
		}
	}
	return out
}

// permissionAskDenyMessage composes the deny feedback the worker's
// denied tool call carries — the anti-stall remedy in prose (#2127:
// the ask never reached a human; declare the user-wait and end the
// turn rather than retrying the tool).
func permissionAskDenyMessage(bound time.Duration) string {
	return fmt.Sprintf("permission auto-denied after the %s unanswered-ask bound (#2127): the ask never reached a human — declare a user-wait (board_wait waitOn=user), report, and end the turn rather than retrying the tool", bound)
}

// enforcePermissionAskBound is the #2127 arm: every PERMISSION ask on
// a BOARD-WORKER session older than the bound resolves DENIED (reply
// "reject" through the #1396 answer forward — its own budget, its own
// resolve-by-absence on a 404), so the suspended turn proceeds: the
// worker sees the denial and declares its user-wait, reports, and
// ends the turn. USER chat sessions and QUESTION asks are untouched
// by construction (BoardWorkers scope + kind filter). A failed
// forward is warned and retried next pass — the arm is idempotent
// per ask. Returns the number of asks resolved.
func (a *Authority) enforcePermissionAskBound(ctx context.Context, now time.Time) int {
	if a.cfg.Actor == nil || a.cfg.BoardWorkers == nil {
		return 0
	}
	bound := a.permissionAskBound()
	var cands []askDenyCandidate
	for _, s := range a.snapshotPermissionAsks(now) {
		if age := now.Sub(s.firstSeen); age > bound && a.cfg.BoardWorkers(s.sessionID) {
			cands = append(cands, askDenyCandidate{sessionID: s.sessionID, inputID: s.inputID, age: age})
		}
	}
	if len(cands) == 0 {
		return 0
	}
	// #2127 r1 (the round-0 blocker): the arm carries its OWN pass-budget
	// deadline — N aged asks x answerForwardBudget serial forwards must
	// never exceed one reconcile cycle on the SINGLE watchdog goroutine
	// (main.go:280), delaying lease convergence for every session on the
	// pod: the exact #2127 incident class this arm exists to end. The
	// budget is the pass's own reconcileTimeout; a candidate whose
	// forward fails with the budget expired is left for the next pass
	// (the arm is idempotent per ask).
	actx, cancel := context.WithTimeout(ctx, a.reconcileTimeout())
	defer cancel()
	resolved := 0
	for _, c := range cands {
		req := &abiv1.ActionRequest{
			SessionId: c.sessionID,
			Action: &abiv1.ActionRequest_AnswerQuestion{
				AnswerQuestion: &abiv1.AnswerInputAction{
					InputId: c.inputID,
					Reply:   proto.String("reject"),
					Message: proto.String(permissionAskDenyMessage(bound)),
				},
			},
		}
		if _, err := a.actAnswer(actx, req); err != nil {
			a.logger.Warn("sessionstate: permission-ask deny forward failed — retried next pass",
				zap.String("session", c.sessionID), zap.String("input", c.inputID),
				zap.Duration("age", c.age), zap.Error(err))
			// The arm budget is spent: stop forwarding — the remaining
			// candidates retry on the next pass (idempotent per ask), and
			// the watchdog goroutine reaches the store-evidence sweep
			// within ONE cycle as every other pass does.
			if actx.Err() != nil {
				break
			}
			continue
		}
		resolved++
		a.mu.Lock()
		a.permissionAskDeniedCum++
		a.mu.Unlock()
	}
	if resolved > 0 {
		// r1: the authority's own logger (zap.L() is a nop global in this
		// binary — no ReplaceGlobals in cmd/workspace-agentd); the
		// watchdog's own outcome line (sessionstate_metrics.go) stays the
		// per-pass surface.
		a.logger.Info("sessionstate: permission-ask deny bound freed stalled board workers",
			zap.Int("resolved", resolved))
	}
	return resolved
}

// busySessions snapshots the session IDs whose view is BUSY (the wedge
// candidates for re-derivation).
func (a *Authority) busySessions() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]string, 0, len(a.sessions))
	for sid, rec := range a.sessions {
		if rec.busy {
			out = append(out, sid)
		}
	}
	return out
}

// currentSeq reads the projection's seq stamp (the evidence-freshness
// clock for the busy-clear gate).
func (a *Authority) currentSeq() uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.seq
}

// SetReconcileTimeoutForTest reshapes the pass's evidence-I/O deadline
// (fault-injection harnesses).
func (a *Authority) SetReconcileTimeoutForTest(d time.Duration) {
	a.mu.Lock()
	a.reconcileTimeoutVal = d
	a.mu.Unlock()
}

func (a *Authority) reconcileTimeout() time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.reconcileTimeoutVal
}
