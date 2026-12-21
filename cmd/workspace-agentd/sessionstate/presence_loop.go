// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate

// presence_loop.go — design 0073 §3.3 (lane 1): the publisher loop's
// cadence and passes. ONE goroutine (RunPresencePublisher — started by
// the wiring when the flag resolves ON and the sink is wired); each
// tick runs, in order:
//
//  1. the forced-settle consult (§3.3 F5): mid_turn cells that are
//     frame-silent past FrameSilenceBound AND hold no in-flight tool
//     are cross-checked against the harness authority (the store's
//     live-registry truth) — idle/dead = settle/reap; busy = the cell
//     stands. Frame silence ALONE never settles (a quiet build is
//     mid-turn truth — the 2026-10-29 class).
//  2. the boot re-derivation (§3.4): sessions still in the unknown
//     window re-derive their ordinals from the DURABLE harness event
//     table (PresenceRederiver — a bounded batch per tick; the rest
//     keep publishing unknown, the honest state).
//  3. the publication: state TRANSITIONS since the last landing (dirty
//     rows — O(transitions), never per-message) + every non-idle row
//     whose last landing is older than PresenceRepublish (the
//     re-publish IS the loop's attestation) + the one-shot dead reaps.
//  4. the channel heartbeat every PresenceChannelEvery (the
//     publisher's own liveness proof — §3.2).
//
// Store I/O (the consult, the recount, the sink POST) happens OUTSIDE
// a.mu; every mutation folds back under it. A nil PresenceSink (the
// flag-off shape) runs nothing — the loop never starts and no
// publication exists anywhere (the kill-switch is real, pinned).

import (
	"context"

	"sort"
	"sync"
	"time"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"go.uber.org/zap"
)

// FoldSyntheticStatusForTest drives ONE synthetic SESSION_STATUS fold
// through applyLocked — the lease's rederiveStatusLocked path verbatim
// (the store-derived settle: the store truth, NEVER harness speech).
// The live-first pin's drive: the synthetic settle must settle the row's
// state honestly and NEVER promote its re-derivation into the
// live-first batch (the reviewer's correctness finding).
func (a *Authority) FoldSyntheticStatusForTest(sessionID string, status abiv1.SessionStatus) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.applyLocked(&abiv1.Event{
		SessionId: sessionID,
		Type:      abiv1.EventType_EVENT_TYPE_SESSION_STATUS,
		Status:    status,
	})
}

// PresencePassForTest drives ONE tick's passes directly (the pin
// suites' pass driver — the cadence itself is a config knob).
func (a *Authority) PresencePassForTest(ctx context.Context) {
	a.presencePass(ctx)
}

// RunPresencePublisher runs the loop for the pod's lifetime. Returns
// immediately when the lane is unwired (nil sink) — the flag-off
// posture is byte-identical to pre-0073.
func (a *Authority) RunPresencePublisher(ctx context.Context) {
	if a.cfg.PresenceSink == nil {
		return
	}
	tick := time.NewTicker(a.cfg.PresenceTick)
	defer tick.Stop()
	for {
		a.presencePass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// presencePass runs ONE tick's passes (forced-settle → re-derivation →
// publication → beat). Each pass is independently bounded and
// fail-open: a store/sink failure costs one tick (the freshness clock
// degrades honestly in the gap — §3.6), never a wedge and never a
// silent loop death (every failure is counted + warned).
func (a *Authority) presencePass(ctx context.Context) {
	if ctx.Err() != nil || a.cfg.PresenceSink == nil {
		return // unwired lane: no pass, no publication, no panic
	}
	a.forcedSettlePass(ctx)
	a.rederivePass(ctx)
	a.publishPass(ctx)
}

// forcedSettleCandidates snapshots the §3.3 F5 predicate: mid_turn
// cells, frame-silent past the bound, no tool in flight, re-derived
// (a boot-unknown cell is not a settle candidate — it is a
// measurement, not a verdict). Returns the candidates with the
// projection seq at snapshot (the consult's staleness gate: a busy
// re-mark folded after the snapshot is a live turn the consult never
// saw — it survives the pass).
func (a *Authority) forcedSettleCandidates(bound time.Duration) (cands []string, seqAtSnapshot uint64) {
	now := a.presenceClock()
	a.mu.Lock()
	defer a.mu.Unlock()
	seqAtSnapshot = a.seq
	for sid, rec := range a.sessions {
		if rec == nil || rec.PresenceState != PresenceStateMidTurn {
			continue
		}
		if rec.lastFrameAt.IsZero() || now.Sub(rec.lastFrameAt) <= bound {
			continue
		}
		if toolInFlight(rec) {
			continue // a silent tool call is mid-turn truth, never settle-able
		}
		cands = append(cands, sid)
	}
	return cands, seqAtSnapshot
}

// forcedSettlePass is the §3.3 F5 arm: consult the harness authority
// (the store's session truth — the statusz cross-check) for the
// frame-silent candidates. The authority says idle (and its live
// registry holds no turn) = SETTLE (the ordered publication, the
// clearBusyFromEvidence discipline); absent = REAP (dead, one-shot);
// busy/live = the cell STANDS. A consult failure is NO verdict (the
// cells stay mid_turn, re-published fresh — the honest direction).
func (a *Authority) forcedSettlePass(ctx context.Context) {
	if a.cfg.Store == nil {
		return
	}
	cands, seqAtSnapshot := a.forcedSettleCandidates(a.cfg.FrameSilenceBound)
	if len(cands) == 0 {
		return
	}
	consultCtx, cancel := context.WithTimeout(ctx, a.reconcileTimeout())
	defer cancel()
	seeds, err := a.cfg.Store.SessionStates(consultCtx)
	a.mu.Lock()
	a.presenceConsults++
	a.mu.Unlock()
	if err != nil {
		// No verdict on a failed consult — retried next tick. Loud
		// (counted), never silent, never a settle without the
		// authority's answer (frame silence ALONE never settles).
		a.logger.Warn("sessionstate presence: forced-settle authority consult failed — cells stand",
			zap.Int("candidates", len(cands)), zap.Error(err))
		return
	}
	for _, sid := range cands {
		seed, inStore := seeds[sid]
		if !inStore {
			// The authority says the session is GONE: reap (§8.3 — the
			// dead publication is one-shot, the record drops).
			a.mu.Lock()
			a.reapPresenceSessionLocked(sid, a.presenceClock())
			a.mu.Unlock()
			continue
		}
		// The live registry must hold no live turn (the #1722 settle
		// gate: the LIST status is idle-biased — records survive the
		// turn).
		turnEnded := seed.Status == abiv1.SessionStatus_SESSION_STATUS_IDLE ||
			seed.Status == abiv1.SessionStatus_SESSION_STATUS_ERROR
		if seed.LiveBusy {
			turnEnded = false
		}
		if !turnEnded {
			continue // the cell stands — a silent turn is mid-turn truth
		}
		a.mu.Lock()
		settled := a.forcedSettleSessionLocked(sid, seed.Status, seqAtSnapshot)
		if settled {
			a.presenceForcedSettles++
		}
		a.mu.Unlock()
		if settled {
			a.logger.Info("sessionstate presence: forced-settle folded the authority-attested idle",
				zap.String("session", sid))
		}
	}
}

// forcedSettleSessionLocked folds the settle through applyLocked (the
// ordered publication: seq-assigned, folded, fanned out — subscribers
// converge exactly as on the harness's own idle event). Gated on the
// candidates snapshot's seq: a busy-mark folded AFTER the consult
// began is a live turn the consult never saw. Returns true when the
// settle actually published (a cursor-persist drop retries next tick).
// a.mu must be held.
func (a *Authority) forcedSettleSessionLocked(sid string, status abiv1.SessionStatus, seqAtSnapshot uint64) bool {
	rec, ok := a.sessions[sid]
	if !ok || !rec.busy {
		return false
	}
	if rec.lastBusySeq > seqAtSnapshot {
		return false // a turn the consult never saw — it survives
	}
	seqBefore := a.seq
	a.applyLocked(&abiv1.Event{
		SessionId: sid,
		Type:      abiv1.EventType_EVENT_TYPE_SESSION_STATUS,
		Status:    status,
	})
	return a.seq > seqBefore
}

// reapPresenceSessionLocked removes the record and queues the ONE-SHOT
// dead publication (§8.3). a.mu must be held.
func (a *Authority) reapPresenceSessionLocked(sid string, at time.Time) {
	delete(a.sessions, sid)
	if a.presencePublishedAt != nil {
		delete(a.presencePublishedAt, sid)
	}
	if a.presencePublishedState != nil {
		delete(a.presencePublishedState, sid)
	}
	a.presenceDeadQueue = append(a.presenceDeadQueue, presenceDeadRow{sessionID: sid, at: at})
}

// rederivePass completes the boot rule (§3.4): sessions still publishing
// unknown re-derive their ordinals from the DURABLE harness event table
// (PresenceRederiver). Bounded to presenceRederiveBatch consults per
// tick; a consult that fails or cannot prove its count leaves the
// session unknown (retried next tick — never a floor, never a false
// idle). The recount INCLUDES events folded since the reseed (the
// store holds them); the counter is SET to the durable count (a
// post-boot double-count costs one measure window, renewal-never-
// wedge — §5's stated failure direction for a false-high ordinal).
func (a *Authority) rederivePass(ctx context.Context) {
	red, ok := a.cfg.Store.(PresenceRederiver)
	if !ok || red == nil {
		// No durable-log reader wired: the boot window stays honest
		// (unknown) — never a fabricated re-derivation.
		return
	}
	ids := a.rederiveCandidates()
	if len(ids) == 0 {
		return
	}
	// The PARALLEL drain (the 2026-12-20 storm's second lesson — the
	// owner's ruling: the serial 32/tick was ~2.1/s and the operator
	// had no indication): the walks are independent per session — the
	// file-scan evidence arm touches no shared mutable state outside
	// a.mu, and no fleet attach (the drain never competes with the
	// workers). The bounded workers keep one tick's wall time inside
	// the budget; the batch caps total consults — 993 ÷ 128 ≈ 8 ticks
	// ≈ 2 minutes for the storm's own boot.
	const rederiveWorkers = 8
	work := make(chan string, len(ids))
	for _, sid := range ids {
		work <- sid
	}
	close(work)
	var wg sync.WaitGroup
	for w := 0; w < rederiveWorkers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for sid := range work {
				if ctx.Err() != nil {
					return
				}
				cctx, cancel := context.WithTimeout(ctx, a.reconcileTimeout())
				toolParts, assistantMsgs, err := red.SessionEventCounts(cctx, sid)
				cancel()
				a.mu.Lock()
				a.presenceConsults++
				if err != nil {
					a.mu.Unlock()
					// Unproven count: the row stays unknown (the honest state),
					// retried next tick. Loud, never a floor.
					a.logger.Warn("sessionstate presence: boot re-derivation count unproven — row stays unknown",
						zap.String("session", sid), zap.Error(err))
					continue
				}
				rec := a.sessions[sid]
				if rec == nil {
					a.mu.Unlock()
					continue
				}
				if toolParts > rec.reactionSeq {
					rec.reactionSeq = toolParts
				}
				if assistantMsgs > rec.turnSeq {
					rec.turnSeq = assistantMsgs
				}
				rec.presenceRederive = false
				// The state derives from the fold NOW (the reseed's seed status
				// is store truth, the projection holds it): the transition
				// accounting settles state_since on the next fold — anchor it
				// here so the first publication carries an honest clock.
				rec.PresenceState = derivePresenceState(rec)
				rec.PresenceStateSince = a.presenceClock()
				a.presenceRederived++
				a.mu.Unlock()
			}
		}()
	}
	wg.Wait()
}

func (a *Authority) rederiveCandidates() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	batch := presenceRederiveBatch
	if a.cfg.PresenceRederiveBatch > 0 {
		batch = a.cfg.PresenceRederiveBatch
	}
	type cand struct {
		id   string
		seen bool // the harness spoke for this session since the boot
	}
	var out []cand
	for sid, rec := range a.sessions {
		if rec != nil && rec.presenceRederive {
			out = append(out, cand{sid, rec.harnessSpoken})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].seen != out[j].seen {
			return out[i].seen
		}
		return out[i].id < out[j].id
	})
	res := make([]string, 0, batch)
	for _, c := range out {
		if len(res) >= batch {
			break
		}
		res = append(res, c.id)
	}
	return res
}

// publishPass lands the tick's rows: the one-shot dead reaps, the dirty
// transitions, the due re-publishes; then the channel beat when due.
// The snapshot happens under a.mu, the POST happens outside it (the
// sink is HTTP — never under the fold's lock), and the bookkeeping
// commits only on success (a failed POST leaves the rows dirty for the
// next tick).
//
// THE CAP: the sink (the api's store upsert) carries at most
// agentd.PresencePublicationMaxBatch rows per POST. A workspace whose
// non-idle session count crosses that cap cannot be published in one
// batch — the unchunked whole-batch POST is refused forever (the
// bookkeeping never commits, the next tick recomposes the same
// oversized batch) and the presence plane goes blind wholesale: the
// 2026-12-21 live class on the 993+-session workspace that started the
// storm (22 publications in 30 minutes, every one refused, the rows
// decaying to stale while the drain's own fix watched from the same
// binary). The phases are chunked at the cap:
//
//  1. the reaps first — one-shot dead publications, re-queued WHOLE on
//     any chunk's failure (accepted is terminal; the re-publish of an
//     accepted dead row is harmless, its loss is not),
//  2. then the live rows — per-chunk bookkeeping; a failed chunk (and
//     everything after it) stays dirty and recomposes next tick.
func (a *Authority) publishPass(ctx context.Context) {
	now := a.presenceClock()
	a.mu.Lock()
	rows, reaps, beatDue, sessionsPublished := a.publicationBatchLocked(now)
	a.mu.Unlock()

	// Phase 1: the reaps (the one-shot dead publications), chunked at
	// the cap. On any chunk's failure the ENTIRE drained set re-queues:
	// the accepted dead rows are terminal (re-publishing one is
	// harmless — same state, fresher attestation), a LOST one is a
	// session the truth plane never buries.
	if len(reaps) > 0 {
		reapRows := make([]PresenceRow, 0, len(reaps))
		for _, dead := range reaps {
			reapRows = append(reapRows, PresenceRow{
				SessionID:  dead.sessionID,
				State:      PresenceStateDead,
				StateSince: dead.at,
				Harness:    a.cfg.PresenceHarness,
			})
		}
		for start := 0; start < len(reapRows); start += agentd.PresencePublicationMaxBatch {
			end := start + agentd.PresencePublicationMaxBatch
			if end > len(reapRows) {
				end = len(reapRows)
			}
			if err := a.cfg.PresenceSink.PublishPresence(ctx, reapRows[start:end]); err != nil {
				a.mu.Lock()
				a.presencePublishFails++
				a.presenceDeadQueue = append(a.presenceDeadQueue, reaps...)
				a.mu.Unlock()
				a.logger.Warn("sessionstate presence: reap publication failed — re-queued, retried next tick",
					zap.Int("rows", len(reapRows[start:end])), zap.Error(err))
				return
			}
		}
		a.mu.Lock()
		a.presenceDeadPublished += int64(len(reaps))
		a.mu.Unlock()
	}

	// Phase 2: the live rows (the reaps are NOT in this slice —
	// publicationBatchLocked returns them separately), chunked at the
	// cap with per-chunk bookkeeping: an accepted chunk commits its
	// rows' published-state even when a later chunk fails (a refused
	// tail must not un-attest the delivered head).
	for start := 0; start < len(rows); start += agentd.PresencePublicationMaxBatch {
		end := start + agentd.PresencePublicationMaxBatch
		if end > len(rows) {
			end = len(rows)
		}
		chunk := rows[start:end]
		if err := a.cfg.PresenceSink.PublishPresence(ctx, chunk); err != nil {
			a.mu.Lock()
			a.presencePublishFails++
			a.mu.Unlock()
			a.logger.Warn("sessionstate presence: publication chunk failed — the tail stays dirty, retried next tick",
				zap.Int("chunkRows", len(chunk)), zap.Int("pendingRows", len(rows)-end), zap.Error(err))
			return
		}
		a.mu.Lock()
		a.presenceRowsPublished += int64(len(chunk))
		for _, r := range chunk {
			a.presenceMarkPublishedLocked(r.SessionID, r.State, now)
		}
		a.mu.Unlock()
	}
	if beatDue {
		if err := a.cfg.PresenceSink.PublishChannel(ctx, sessionsPublished); err != nil {
			a.mu.Lock()
			a.presencePublishFails++
			a.mu.Unlock()
			a.logger.Warn("sessionstate presence: channel heartbeat failed — retried next tick", zap.Error(err))
			return
		}
		a.mu.Lock()
		a.presenceChannelBeats++
		a.presenceLastBeat = now
		a.mu.Unlock()
	}
}

// publicationBatchLocked composes this tick's publication: the queued
// dead reaps (one-shot), the dirty state transitions, the non-idle
// rows due for their re-publish attestation, and whether the channel
// beat is due. The reaps are DRAINED into the returned slice — the
// caller re-queues them on a failed POST, forgets them on success.
// a.mu must be held.
func (a *Authority) publicationBatchLocked(now time.Time) (rows []PresenceRow, reaps []presenceDeadRow, beatDue bool, sessionsPublished int) {
	if a.presencePublishedAt == nil {
		a.presencePublishedAt = map[string]time.Time{}
	}
	if a.presencePublishedState == nil {
		a.presencePublishedState = map[string]PresenceState{}
	}
	// The one-shot dead reaps: returned SEPARATELY (the caller's reap
	// phase composes and posts them — never in the live-row slice, so a
	// chunk boundary can never split the reap set from its re-queue
	// bookkeeping, and a fold-level dead row can never be mistaken for
	// one).
	reaps = a.presenceDeadQueue
	a.presenceDeadQueue = nil
	for sid, rec := range a.sessions {
		if rec == nil {
			continue
		}
		row := PresenceRow{
			SessionID:   sid,
			State:       rec.PresenceState,
			StateSince:  rec.PresenceStateSince,
			ReactionSeq: rec.reactionSeq,
			TurnSeq:     rec.turnSeq,
			AskEpisodes: rec.askEpisodes,
			Harness:     a.cfg.PresenceHarness,
		}
		switch rec.PresenceState {
		case PresenceStateMidTurn, PresenceStateSuspendedAsk:
			if !rec.busySince.IsZero() {
				t := rec.busySince
				row.TurnStartedAt = &t
			}
		}
		if !rec.lastFrameAt.IsZero() {
			t := rec.lastFrameAt
			row.LastFrameAt = &t
		}
		lastAt, published := a.presencePublishedAt[sid]
		lastState := a.presencePublishedState[sid]
		dirty := !published || lastState != rec.PresenceState
		// The re-publish: every NON-IDLE row (mid_turn, suspended_ask,
		// and the boot rule's unknown — all states whose truth needs the
		// loop's ongoing attestation). Idle rows publish ONCE at the
		// settle transition, then stop (a settle is terminal until a
		// new turn; §8.4's staleness-stable idle).
		due := lastAt.IsZero() || now.Sub(lastAt) >= a.cfg.PresenceRepublish
		if dirty || (rec.PresenceState != PresenceStateIdle && due) {
			rows = append(rows, row)
		}
	}
	sessionsPublished = len(a.sessions)
	if a.presenceLastBeat.IsZero() || now.Sub(a.presenceLastBeat) >= a.cfg.PresenceChannelEvery {
		beatDue = true
	}
	return rows, reaps, beatDue, sessionsPublished
}

// presenceMarkPublishedLocked commits the bookkeeping on success only.
// a.mu must be held.
func (a *Authority) presenceMarkPublishedLocked(sid string, state PresenceState, at time.Time) {
	if a.presencePublishedAt == nil {
		a.presencePublishedAt = map[string]time.Time{}
	}
	if a.presencePublishedState == nil {
		a.presencePublishedState = map[string]PresenceState{}
	}
	a.presencePublishedAt[sid] = at
	a.presencePublishedState[sid] = state
}
