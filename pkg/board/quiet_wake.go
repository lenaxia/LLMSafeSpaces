// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// quiet_wake.go — the quiet-threshold wake: the board nudges a claim
// holder after N minutes of turn-idleness — INDEPENDENT of the lease
// TTL.
//
// Provenance, re-diagnosed (2026-12-16 — the closure record in worklog
// 1427): the incident this arm was chartered on — seven workers idle
// 13–28 minutes, next turns never started — was NOT a wake-cadence
// gap. The code proves the cadence was never lease-keyed: the
// event-driven due-mark (#2061) marks a turn-idle holder's lease DUE
// at turn end (the next sweep nudges through the ladder's quiet
// arms), and NudgeMeasureWindow (#2100) decouples the park→nudge→
// verdict latency from LeaseDuration. The fleet transcripts carry the
// incident-window lease-nudges: the sessions WOKE and their turns
// died to provider failures (the 429/stream-tear class), returning
// EMPTY — the response-resilience gap, owned upstream (#2359's filed
// class). The 24h lease-TTL interaction is a NON-issue.
//
// What this pass owns is the lane the due-mark cannot: a turn-end
// event that never lands (the torn-lane class — the same tear family
// the incident's 429s live in — or a harness that stops emitting)
// leaves a claimed row on its CLAIM-time lease, invisible to the
// ladder until expiry (24h deployed), while the presence feed's quiet
// clock still sees the idleness. A claim holder (in_progress, live
// lease, holding a claim) whose WORKER activity has been quiet past
// QuietWakeThreshold receives a CONTINUE sentinel — same nudger seam,
// same stamp discipline, same delivery-failure reclaim — keyed on the
// quiet clock (the #2047 AssigneeQuietSource), never on the lease.
// The pass also composes over the upstream empty-turn class: an empty
// turn leaves no progress evidence and no due-mark, so the holder
// re-enters this candidate set one threshold later and receives a
// FRESH sentinel (the re-wake cadence below) until work resumes or
// the delivery failure reclaims the dead claim — the nudge repeats at
// the quiet cadence instead of going silent until the lease lapses.
// The lease itself is NEVER written here: the wake is independent of
// the lease TTL in both directions (it neither waits for expiry nor
// extends/renews the window).
//
// The quiet clock's honesty is inherited from the seam (#2047):
// unknown (nil QuietSeconds) NEVER alerts — fail toward silence. A
// derived-busy session (BusySeconds set — a mid-turn attestation, the
// 2026-10-29 ruling) is ALIVE by definition and is skipped: the wake
// is for turn-idle holders, never for workers between tool calls. A
// suspended workspace's candidates are skipped too (the suspension
// freeze's philosophy — no nudge into a torn-down pod; the freeze arm
// owns that workspace's rows). Lease-DUE rows are excluded: the ladder
// owns them; two arms nudging one row would double-arm the sentinel.
//
// Escalation after the wake: none here, deliberately. The sentinel
// delivers (an idle session receives it immediately — the wake starts
// the next turn); the worker that continues resets its quiet clock and
// the row leaves the candidate set; a claim holder whose delivery
// FAILS (the provably-dead not-found — the compute-refresh class) is
// reclaimed by the SAME delivery-failure arm the ladder uses, so a
// dead-session claim never outlives its first quiet wake. A session
// that receives the sentinel and never turns again re-arms the wake
// window (nudged_at ages past the threshold → a fresh sentinel every
// threshold interval — bounded, visible, never silent) and the lease
// ladder remains the ultimate backstop at lease expiry, unchanged.

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// quietWakeScanLimit bounds one pass's candidate scan (the sweep's
// bounded-work discipline: one tick, one bounded pass; the next sweep
// converges the remainder — ordering by the oldest wake window first).
const quietWakeScanLimit = 64

// quietWakeCandidatesSQL selects the pass's candidates: claim holders
// on a LIVE lease (the ladder's exact complement — due rows are the
// ladder's victims, never quiet-wake candidates) whose wake window is
// open (no live sentinel, or the sentinel's stamp aged past the
// threshold — the re-wake cadence). Paused/pending_input rows are
// excluded (the victims scan's own guards: a paused row is held by its
// owner, a pending_input row waits on a human — neither is stalled).
// now-domain comparisons ride the scan's now() clock domain (the
// due-mark's server-side predicate discipline).
const quietWakeCandidatesSQL = `
	SELECT t.id, t.project_id, COALESCE(t.lease_expires_at::text,'null'), COALESCE(t.short_id,''), COALESCE(t.assignee_session,''),
		COALESCE(p.target_workspace_id::text,''), t.failure_count
	FROM tasks t
	JOIN projects p ON p.id = t.project_id
	JOIN epics e ON e.id = t.epic_id
	WHERE t.stage='in_progress' AND NOT t.pending_input
	  AND NOT (t.paused OR COALESCE(p.paused, false) OR e.status = 'paused')
	  AND t.claim_token IS NOT NULL
	  AND COALESCE(t.assignee_session,'') <> ''
	  AND t.lease_expires_at IS NOT NULL AND t.lease_expires_at > now()
	  AND (t.nudge_id IS NULL OR t.nudged_at < now() - make_interval(secs=>$1::float8))
	ORDER BY t.nudged_at NULLS FIRST, t.stage_entered_at, t.id
	LIMIT $2`

// quietWakeCandidate is one scanned candidate (the victim struct's
// minimal quiet-wake subset: enough to stamp, deliver, audit, and
// reclaim). episode is the row's lease-expires stamp (the victims
// scan's own episode shape — the deterministic audit ids and the
// deposal's epoch math key on it).
type quietWakeCandidate struct {
	id, project, episode, shortID string
	assignee                      string
	ws                            string
	failures                      int32
}

// quietWakePass is the quiet-threshold wake's sweep step: scan the
// non-due claim holders, ask the quiet seam ONE batched question, and
// wake every holder whose worker activity crossed the threshold. The
// pass is INERT (returns 0, nil) when the arm is disabled (negative
// threshold), the quiet seam is unwired (unknown never alerts — no
// seam means nothing is provably quiet), or the nudger is unwired (a
// wake without a delivery seam is a phantom sentinel — never armed).
// quietWakePass returns the wakes' count AND the pass's lease events
// (the delivery-failure reclaims' LeaseEventReclaimed among them) —
// the caller projects them post-pass (the ladder's post-commit
// projection discipline: a committed reclaim is never invisible on
// the observation plane).
func (s *Service) quietWakePass(ctx context.Context) (int, []LeaseEvent, error) {
	threshold := s.cfg.quietWakeThresholdOrDefault()
	if threshold <= 0 || s.quietSrc == nil || s.nudger == nil {
		return 0, nil, nil
	}
	candidates, err := s.scanQuietWakeCandidates(ctx, threshold)
	if err != nil {
		return 0, nil, err
	}
	wakes := s.filterQuietWakeCandidates(ctx, candidates, threshold)
	if len(wakes) == 0 {
		return 0, nil, nil
	}
	applied, events := s.dispatchQuietWakes(ctx, wakes, threshold)
	return applied, events, nil
}

// scanQuietWakeCandidates reads the candidate scan (bounded; ordering
// by the oldest wake window first).
func (s *Service) scanQuietWakeCandidates(ctx context.Context, threshold time.Duration) ([]quietWakeCandidate, error) {
	rows, err := s.store.pool.Query(ctx, quietWakeCandidatesSQL,
		threshold.Seconds(), quietWakeScanLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var candidates []quietWakeCandidate
	for rows.Next() {
		var c quietWakeCandidate
		if err := rows.Scan(&c.id, &c.project, &c.episode, &c.shortID, &c.assignee,
			&c.ws, &c.failures); err != nil {
			return nil, err
		}
		candidates = append(candidates, c)
	}
	return candidates, rows.Err()
}

// filterQuietWakeCandidates applies the wake's two guards: the
// suspension freeze's candidate-side philosophy (POSITIVE evidence
// only — an unresolvable freeze source suspends nothing) and the quiet
// question (ONE batched call, the seam's contract: wake only
// provably-quiet, provably-not-busy holders; unknown quiet is
// silence's honest answer — never a wake; busy is a mid-turn
// attestation — the 2026-10-29 ruling — and never a wake).
func (s *Service) filterQuietWakeCandidates(ctx context.Context, candidates []quietWakeCandidate, threshold time.Duration) []quietWakeCandidate {
	frozen := s.suspendSnapshot(ctx)
	kept := make([]quietWakeCandidate, 0, len(candidates))
	for _, c := range candidates {
		if frozen[c.ws] {
			continue
		}
		kept = append(kept, c)
	}
	if len(kept) == 0 {
		return nil
	}
	refs := make([]string, 0, len(kept))
	for _, c := range kept {
		refs = append(refs, c.assignee)
	}
	answers := s.quietSrc.AssigneeQuiet(ctx, refs)
	wakes := make([]quietWakeCandidate, 0, len(kept))
	for _, c := range kept {
		ans, ok := answers[c.assignee]
		if !ok || ans.QuietSeconds == nil || ans.BusySeconds != nil {
			continue
		}
		if time.Duration(*ans.QuietSeconds)*time.Second < threshold {
			continue
		}
		wakes = append(wakes, c)
	}
	return wakes
}

// dispatchQuietWakes stamps + delivers each wake (the ladder's #2129
// posture, per sentinel: stamp FIRST in its own short transaction —
// the response arm reads committed state — then deliver; a delivery
// failure takes the delivery-failure reclaim, the dead-claim reaping
// this leg shares with the ladder). Bounded concurrency, the ladder's
// shape. A reclaim's LeaseEvent is COLLECTED (never dropped on a
// no-op emit) and returned for the caller's post-pass projection —
// the ladder's own mirror (deliverLadderNudges), the 2026-10-30
// invisible-reclaim contract: a committed reclaim must reach the
// lease-event plane, the pod-side lease-reclaimed WARN included.
func (s *Service) dispatchQuietWakes(ctx context.Context, wakes []quietWakeCandidate, threshold time.Duration) (int, []LeaseEvent) {
	applied := 0
	var mu sync.Mutex
	var events []LeaseEvent
	var wg sync.WaitGroup
	// #2535 defense-in-depth: the same configured, pool-size-aware
	// bound deliverLadderNudges uses (both legs share
	// boardNudgeDeliveryConcurrency's rationale: concurrent
	// connection holds against one board pool).
	sem := make(chan struct{}, s.cfg.nudgeDeliveryConcurrencyOrDefault())
	sys := Actor{Kind: ActorSystem, Surface: SurfaceReconciler}
	for _, c := range wakes {
		wg.Add(1)
		go func(c quietWakeCandidate) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			pn := outboundNudge{v: c.victim(), id: uuidNew()}
			if !s.stampQuietWakeTx(ctx, pn, threshold) {
				return // the row moved or lost the wake-window race: converged by them
			}
			mu.Lock()
			applied++
			quietWakesFired.Inc()
			mu.Unlock()
			if err := s.nudger(ctx, c.assignee, NudgePayload{
				NudgeID: pn.id, TaskID: c.id, TaskShortID: c.shortID,
				Reason: NudgeReasonQuietWake,
			}); err != nil {
				// Undecidable or provably-dead delivery: the honest
				// wall-clock path — the delivery-failure reclaim (the
				// LOUD cause rides the audit row; a dead session's
				// claim ends here instead of stalling until re-arm).
				// The reclaim's lease event is collected, not dropped:
				// Sweep projects it post-pass (the ladder's mirror).
				s.reclaimFailedNudgeTx(ctx, pn, sys, err, func(ev LeaseEvent) {
					mu.Lock()
					defer mu.Unlock()
					events = append(events, ev)
				})
				return
			}
			s.recordNudgeDeliveredTx(ctx, pn, sys)
		}(c)
	}
	wg.Wait()
	return applied, events
}

// victim renders the candidate as the shared nudge machinery's victim
// (the fields stamp/deliver/audit/reclaim read).
func (c quietWakeCandidate) victim() victim {
	return victim{
		id: c.id, project: c.project, episode: c.episode, shortID: c.shortID,
		assignee: c.assignee, ws: c.ws, failures: c.failures,
	}
}

// stampQuietWakeTx commits the quiet wake's slot: nudge_id, nudged_at,
// and the store-native ordinal anchor — and NOTHING else. The lease is
// deliberately untouched (the wake is independent of the lease TTL:
// it neither waits for expiry nor renews the window — a live 24h lease
// stays exactly what the scan read). The WHERE re-checks the wake
// window under the row lock (the due-mark's cross-replica arbitration:
// two replicas racing one wake collapse into one write). Returns false
// when the row moved (converged by the superseding writer) or the
// write failed (fail-open: the victim lapses to the next sweep — never
// a delivery without a slot).
//
// #2535 defense-in-depth: bounded under nudgeAcquireTimeoutOrDefault
// like stampLadderNudgeTx — see that function's comment.
func (s *Service) stampQuietWakeTx(ctx context.Context, pn outboundNudge, threshold time.Duration) bool {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.nudgeAcquireTimeoutOrDefault())
	defer cancel()
	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		slog.WarnContext(ctx, "board: quiet-wake stamp tx failed (row lapses to next sweep)",
			"task", pn.v.shortID, "err", err.Error())
		return false
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// The v3 ordinal anchor (0073 §3.4): read the assignee's presence
	// reaction_seq AT STAMP TIME, before the slot write and long before
	// the delivery (the markNudge doctrine — an anchor that precedes
	// its sentinel can only err false-alive). NULL is the honest
	// unmeasured ordinal (the no-evidence floor).
	anchor := s.nudgeOrdinalAnchorTx(ctx, tx, pn.v.ws, pn.v.shortID, pn.v.assignee)
	tag, err := tx.Exec(ctx, `
		UPDATE tasks SET nudge_id=$2, nudged_at=now(), nudge_reaction_seq=$3, updated_at=now()
		WHERE id=$1 AND stage='in_progress' AND NOT pending_input
		  AND claim_token IS NOT NULL
		  AND (nudge_id IS NULL OR nudged_at < now() - make_interval(secs=>$4::float8))`,
		pn.v.id, pn.id, anchor, threshold.Seconds())
	if err != nil {
		slog.WarnContext(ctx, "board: quiet-wake stamp failed (row lapses to next sweep)",
			"task", pn.v.shortID, "err", err.Error())
		return false
	}
	if tag.RowsAffected() == 0 {
		_ = tx.Rollback(ctx)
		return false
	}
	if err := tx.Commit(ctx); err != nil {
		slog.WarnContext(ctx, "board: quiet-wake stamp commit failed (row lapses to next sweep)",
			"task", pn.v.shortID, "err", err.Error())
		return false
	}
	return true
}
