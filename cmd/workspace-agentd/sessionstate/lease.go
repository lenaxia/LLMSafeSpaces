// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate

import (
	"context"
	"sync"
	"time"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"go.uber.org/zap"
)

// lease.go — epic-71 / 2a (#1310 slice B): pending inputs are leases.
// An opencode ask exists exactly as long as a tool call is blocked on it;
// the harness drops it with no lifecycle event when the turn aborts.
// The projection therefore re-verifies its pending set against the live
// ask registries (Store.PendingInputs — STRICT failure semantics: an
// endpoint failure is indeterminate, never empty) on every snapshot serve
// and on the reconcile cadence. Diff semantics: projected−live resolves
// (InputResolved emitted — browsers clear); live−projected appears
// (InputRequest emitted); a gather failure never mutates the projection.
//
// BUSY re-derivation runs on the cadence pass from SessionStates status.
// In the LEDGER-WIRED topology (production), 1b's evidence sweep is the
// authoritative busy-clear (seq-gated against the evidence read — a
// busy-mark newer than the evidence is never cleared); the lease window
// below governs the ledger-less topology and is a backstop behind the
// sweep's faster seq gate.
//
// Invariants: S5 (projection ⊆ truth modulo the lease window), S8 (the
// reseed clears the pending set; the lease pass keeps it true), L3 (one
// ReconcileCadence tick), L4 (the same pass).

// leaseBound returns the busy-lease window (test-overridable).
func (a *Authority) leaseBound() time.Duration {
	if a.leaseBoundOverride != 0 {
		return a.leaseBoundOverride
	}
	return LeaseConvergenceBound
}

// SetLeaseBoundForTest overrides the busy-lease expiry bound (≤0 forces
// immediate expiry; 0 restores the default).
func (a *Authority) SetLeaseBoundForTest(d time.Duration) { a.leaseBoundOverride = d }

// leaseGather is the serve-path singleflight: concurrent snapshot serves
// coalesce onto one in-flight gather, and a fresh result (gatherTTL) is
// reused — a refresh storm costs one gather per TTL window, not per
// serve (leg 9).
const gatherTTL = 500 * time.Millisecond

// serveGatherMapLimit bounds the serve-gather cache: beyond it, stale
// entries are pruned before insertion. serveGatherPruneHorizon is the
// staleness threshold (var for tests).
var serveGatherMapLimit = 4096 // var for tests

// serveGatherPruneHorizon is the staleness threshold for pruning (var
// for tests).
var serveGatherPruneHorizon = 10 * gatherTTL

// serveGatherTimeout bounds ONE serve's lease gather: tighter than the
// reconcile pass budget — a snapshot serve must degrade fast, never hold
// a browser refresh hostage to a hung store (r1 finding 2).
const serveGatherTimeout = 2 * time.Second

// pendingSessions lists sessions with a non-empty projected pending set.
func (a *Authority) pendingSessions() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []string
	for sid, rec := range a.sessions {
		if rec != nil && len(rec.pending) > 0 {
			out = append(out, sid)
		}
	}
	return out
}

// knownSessionCount counts projected session records (the lease pass's
// cadence gate: known sessions stay on the gather cadence).
func (a *Authority) knownSessionCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.sessions)
}

// diffPendingLeases reconciles the projected pending set against the
// live ask registries. Sessions mid-admission are skipped (TryLock, the
// 1b concurrency shape); the next tick converges them. Lock order:
// session single-flight, then a.mu — the acyclic order resolveByAbsence
// established. A PendingInputs failure skips the pending diff entirely
// (statuses still converge — their gather has its own error path).
func (a *Authority) diffPendingLeases(ctx context.Context) (resolved, appeared int, err error) {
	seqAtGather := a.currentSeq()
	live, err := a.cfg.Store.PendingInputs(ctx)
	if err != nil {
		// Counted, not just logged: an unnoticed pending-source failure
		// was r1's incident shape (the flap only exists because nobody
		// saw the 503s). Under a.mu — Metrics() reads the field there
		// (the module's race convention).
		a.mu.Lock()
		a.leaseGatherFails++
		a.mu.Unlock()
		a.logger.Warn("sessionstate lease: pending gather failed — projection untouched",
			zap.Error(err))
		return 0, 0, err
	}
	scope := map[string]bool{}
	for sid := range live {
		scope[sid] = true
	}
	a.mu.Lock()
	for sid, rec := range a.sessions {
		if rec != nil && len(rec.pending) > 0 {
			scope[sid] = true
		}
	}
	a.mu.Unlock()

	for sid := range scope {
		lock := a.sessionLock(sid)
		if !lock.TryLock() {
			continue // a live admission owns the session; next tick converges
		}
		r, ap := a.diffSessionLease(sid, live[sid], seqAtGather)
		resolved += r
		appeared += ap
		lock.Unlock()
	}
	// TurnLifecycle.tla A3/G3: the lost-input reaper over the same
	// gather — a durable ask the live registry dropped WITHOUT a
	// generation change agentd can see.
	a.reapLostAsks(ctx, live)
	return resolved, appeared, nil
}

// diffSessionLease applies the lease diff for one session; the session
// single-flight must be held. seqAtGather is the projection seq when the
// truth read began: entries folded AFTER the gather are left alone — an
// ask that arrived post-gather is not "missing from truth" (stale read),
// and an ask resolved post-gather must not resurrect (r5 findings 2-3).
func (a *Authority) diffSessionLease(sid string, liveIn []*abiv1.InputRequest, seqAtGather uint64) (resolved, appeared int) {
	live := map[string]*abiv1.InputRequest{}
	for _, in := range liveIn {
		if in != nil && in.GetId() != "" {
			live[in.GetId()] = in
		}
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	rec := a.sessions[sid]
	if rec == nil {
		if len(live) == 0 {
			return 0, 0
		}
		// Live asks for a session the projection never saw (restart
		// window, lost events): materialize through the event fold. The
		// nil/empty-ID filter matches the live map — a malformed seed
		// entry consumes no seq and emits no garbage frame.
		for _, in := range liveIn {
			if in == nil || in.GetId() == "" {
				continue
			}
			a.applyLocked(&abiv1.Event{SessionId: sid, Type: abiv1.EventType_EVENT_TYPE_INPUT_REQUEST, Input: in})
			appeared++
		}
		return 0, appeared
	}

	for id := range rec.pending {
		if _, stillLive := live[id]; !stillLive {
			if rec.recovered[id] {
				continue // re-surfaced after a restart: absent by construction (design 0081 §3C)
			}
			if rec.pendingSince != nil && rec.pendingSince[id] > seqAtGather {
				continue // folded after the gather — the truth read never saw it
			}
			a.applyLocked(&abiv1.Event{SessionId: sid, Type: abiv1.EventType_EVENT_TYPE_INPUT_RESOLVED, Input: &abiv1.InputRequest{Id: id}})
			resolved++
		}
	}
	for _, in := range liveIn {
		if in == nil || in.GetId() == "" {
			continue
		}
		if _, projected := rec.pending[in.GetId()]; !projected {
			if rec.resolvedSeq != nil && rec.resolvedSeq[in.GetId()] > seqAtGather {
				continue // resolved after the gather — never resurrect a just-clicked ask
			}
			a.applyLocked(&abiv1.Event{SessionId: sid, Type: abiv1.EventType_EVENT_TYPE_INPUT_REQUEST, Input: in})
			appeared++
		}
	}
	return resolved, appeared
}

// rederiveStatusLocked converges BUSY/IDLE from harness status, gated by
// the lease window: a busy-mark inside the window holds (its status event
// may simply be late); past it, harness truth wins. In the ledger-wired
// topology 1b's evidence sweep clears busy first (seq-gated); this is the
// ledger-less governing rule and the sweep's backstop.
//
// #1722/#1727 r1 F1: the IDLE/ERROR arm carries the SAME settle signal
// the sweep leg does — the live registry (seed.LiveBusy) must hold no
// live turn before the turn-end verdict publishes. The LIST status is
// idle-biased (records survive the turn) and this arm fires past the
// lease bound, i.e. exactly for silent long turns, whose busySince is
// stale after the first half-minute; without the gate the sibling leg
// published IDLE mid-turn through the same fanout the bridge consumes.
// a.mu must be held.
func (a *Authority) rederiveStatusLocked(sid string, rec *sessionRecord, seed SessionSeed) {
	truth := seed.Status
	switch truth {
	case abiv1.SessionStatus_SESSION_STATUS_BUSY:
		// The #1576 layer-2 fold-dead hold: a session the
		// declared-timeout fold terminated must not re-latch busy
		// from the store's stale BUSY (the dead harness's table
		// never writes IDLE). The hold lifts only at the
		// HARNESS-event boundary (liftFoldDeadLocked, authority.go —
		// Ingest and its test shim), never here: re-derivation is
		// store truth, not harness speech.
		if !rec.busy && !rec.foldedDead {
			a.applyLocked(&abiv1.Event{SessionId: sid, Type: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, Status: abiv1.SessionStatus_SESSION_STATUS_BUSY})
		}
	case abiv1.SessionStatus_SESSION_STATUS_IDLE, abiv1.SessionStatus_SESSION_STATUS_ERROR:
		if seed.LiveBusy {
			return // the live registry still sees the turn — no settle
		}
		if rec.busy && time.Since(rec.busySince) > a.leaseBound() {
			a.applyLocked(&abiv1.Event{SessionId: sid, Type: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, Status: truth})
		}
	}
}

// rederiveStatuses applies status re-derivation for every session in the
// gathered seeds (the cadence pass's status half).
func (a *Authority) rederiveStatuses(seeds map[string]SessionSeed) {
	for sid, seed := range seeds {
		lock := a.sessionLock(sid)
		if !lock.TryLock() {
			continue
		}
		a.mu.Lock()
		if rec := a.sessions[sid]; rec != nil {
			a.rederiveStatusLocked(sid, rec, seed)
		}
		a.mu.Unlock()
		lock.Unlock()
	}
}

// serveGather coalesces serve-path pending gathers: one in-flight gather
// at a time, results reused within gatherTTL. A refresh storm costs one
// gather per TTL window (leg 9).
type serveGather struct {
	mu sync.Mutex
	// inFlight coalesces concurrent serves onto one gather.
	inFlight bool
	// gatherSeq is the projection seq when the cached gather began —
	// the staleness gate for applying the cached slice.
	gatherSeq uint64
	// slice is THIS session's pending from the last completed gather
	// (never the full workspace map — an entry must not pin the whole
	// payload), fresh for gatherTTL. Cached slices are trusted for the
	// RESOLVE half only (see applyServeDiff): a stale addition could
	// resurrect an ask a just-folded resolve cleared.
	slice      []*abiv1.InputRequest
	cached     bool
	gatheredAt time.Time
}

// refreshSessionLeaseOnServe refreshes one session's pending lease before
// a snapshot is built (browser refresh is exactly when humans notice
// staleness). The gather is deadline-bounded (a hung store must not wedge
// the serve — the same discipline as the reconcile pass) and coalesced
// across concurrent serves; failure serves the projection degraded.
func (a *Authority) refreshSessionLeaseOnServe(ctx context.Context, sid string) {
	if a.cfg.Store == nil {
		return
	}
	a.serveGathersMu.Lock()
	if len(a.serveGathers) > serveGatherMapLimit {
		// Prune stale entries (idle past the TTL horizon): the map is
		// attacker-shaped in size only (reads are unauthenticated-rate),
		// and this is the sessionLimiter's own pruning discipline.
		now := time.Now()
		for k, g := range a.serveGathers {
			if g == nil {
				delete(a.serveGathers, k)
				continue
			}
			// g.mu for the staleness read: gatheredAt is written under
			// g.mu by the gather path (r3 finding 3 — the two-mutex
			// read had no happens-before edge).
			g.mu.Lock()
			stale := now.Sub(g.gatheredAt) > serveGatherPruneHorizon
			g.mu.Unlock()
			if stale {
				delete(a.serveGathers, k)
			}
		}
	}
	g, ok := a.serveGathers[sid]
	if !ok {
		g = &serveGather{}
		a.serveGathers[sid] = g
	}
	a.serveGathersMu.Unlock()

	g.mu.Lock()
	if g.inFlight {
		g.mu.Unlock()
		return // a concurrent serve is gathering; this serve reads the projection as-is
	}
	if g.cached && time.Since(g.gatheredAt) < gatherTTL {
		slice := g.slice
		seq := g.gatherSeq
		g.mu.Unlock()
		a.applyServeDiff(sid, slice, true, seq)
		return
	}
	g.inFlight = true
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		g.inFlight = false
		g.mu.Unlock()
	}()

	gctx, cancel := context.WithTimeout(ctx, serveGatherTimeout)
	defer cancel()
	seqAtGather := a.currentSeq()
	live, err := a.cfg.Store.PendingInputs(gctx)
	if err != nil {
		a.logger.Warn("sessionstate: lease gather on serve failed — serving projection degraded",
			zap.String("session", sid), zap.Error(err))
		return
	}
	g.mu.Lock()
	g.slice = live[sid]
	g.gatherSeq = seqAtGather
	g.cached = true
	g.gatheredAt = time.Now()
	g.mu.Unlock()
	a.applyServeDiff(sid, g.slice, false, seqAtGather)
}

// applyServeDiff applies the session's lease diff from a gather result.
// cached=true (a TTL-window reuse) applies the RESOLVE half only: cached
// additions could resurrect an ask a just-folded resolve cleared — the
// click-then-refresh flicker. Fresh gathers apply both halves.
func (a *Authority) applyServeDiff(sid string, liveIn []*abiv1.InputRequest, cached bool, seqAtGather uint64) {
	lock := a.sessionLock(sid)
	if !lock.TryLock() {
		return // an admission owns the session; the snapshot serves current projection
	}
	defer lock.Unlock()
	if cached {
		a.diffSessionResolveOnly(sid, liveIn, seqAtGather)
		return
	}
	a.diffSessionLease(sid, liveIn, seqAtGather)
}

// diffSessionResolveOnly drops projected asks absent from liveIn and adds
// nothing — the cached-slice half-trust rule. seqAtGather gates the same
// staleness rule as the full diff: an ask folded after the cached gather
// is invisible to it and must survive (r5 finding 2).
func (a *Authority) diffSessionResolveOnly(sid string, liveIn []*abiv1.InputRequest, seqAtGather uint64) {
	live := map[string]bool{}
	for _, in := range liveIn {
		if in != nil && in.GetId() != "" {
			live[in.GetId()] = true
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	rec := a.sessions[sid]
	if rec == nil {
		return
	}
	for id := range rec.pending {
		if !live[id] {
			if rec.recovered[id] {
				continue // re-surfaced after a restart: absent by construction (design 0081 §3C)
			}
			if rec.pendingSince != nil && rec.pendingSince[id] > seqAtGather {
				continue // folded after the cached gather — not stale truth's to clear
			}
			a.applyLocked(&abiv1.Event{SessionId: sid, Type: abiv1.EventType_EVENT_TYPE_INPUT_RESOLVED, Input: &abiv1.InputRequest{Id: id}})
		}
	}
}
