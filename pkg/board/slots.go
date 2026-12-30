// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// slots.go — THE SLOT GATE: one occupancy arithmetic, every consumer.
//
// Owner ruling 2026-12-13 (tsk-fragrant-textile-loses): in_use must
// never exceed worker_slots — claims are minted only when a slot is
// free, the gate binds at claim time under contention, and the health
// panel's arithmetic IS the gate's arithmetic. This supersedes design
// 0076 §4.2's preference downgrade of projects.worker_slots: the dial
// is a claim-time HARD gate again, alongside the workspace fleet cap
// (WorkerCap, unchanged).
//
// THE ARITHMETIC (stated once, here, and true everywhere it is consumed):
//
//   - A PROJECT slot is occupied by a STORY claim: stage='in_progress',
//     a live claim token, a live lease (the RC1 lapse predicate's exact
//     complement: NOT (lease IS NULL OR lease < now())), and NOT parked
//     on pending_input. REVIEWER CLAIMS ARE NOT PROJECT-SLOT MEMBERS —
//     DECIDED (deliverable 3 of the ruling): worker_slots dials a
//     project's story-worker concurrency; a reviewer (in_review persona)
//     claim rides the row's lifecycle tail (the implementer's claim ENDS
//     at review entry) and consumes WORKSPACE fleet capacity instead.
//   - The WORKSPACE fleet (WorkerCap) is occupied by ANY live claim —
//     stories AND reviewers ("reviewers are fleet members", design 0076's
//     own counting), with the same release rules: parked rows and lapsed
//     leases free fleet capacity too. One arithmetic everywhere.
//   - pending_input (user-wait; ruling default (a)): the claim token is
//     RETAINED (a logical claim — RC1 skips parked rows, so the wait's
//     claim cannot be wall-clock-reclaimed out from under it) but the
//     slot RETURNS TO THE POOL the moment the flag sets. The resume is a
//     fresh re-claim THROUGH the gate (exitPendingReclaim: fresh token,
//     fresh spawn; gate-blocked ⇒ the backlog branch — the row parks
//     ready and the drive re-claims when a slot frees).
//   - A LAPSED LEASE NEVER OCCUPIES (project or fleet): RC1 owns its
//     reclaim on the sweep cadence; between lapse and reclaim the row
//     holds a dead claim that frees its slot immediately — the gate's
//     count and RC1's verdict share the same `lease_expires_at < now()`
//     clock domain, so "would be reclaimed" and "not counted" coincide.
//   - A LAPSED LEASE IS NEVER RESURRECTED (the 2026-12-14 pod-restart
//     finding): renewals EXTEND live leases only — the worker channel's
//     heartbeat response arm requires `lease_expires_at >= now()` and
//     its advisory arrival refuses to record under an ARMED sentinel on
//     a lapsed row (stage.go Heartbeat), so a restored session (the
//     supervisor re-adopted pre-restart sessions across a pod restart)
//     heartbeating its pre-restart charter after the lease lapsed gets
//     the honest refusal — the charter is dead, re-read — and feeds no
//     evidence: no renewal, no sentinel clear, and no arrival record
//     under a live sentinel (the ladder's response rung keys on
//     last_heartbeat_at, so a recorded arrival on a lapsed row with an
//     ARMED sentinel would resurrect through the reconciler's belt; a
//     bare arrival on a sentinel-LESS lapsed row is harmless — no
//     renewal rung consumes it, and the RC-B back-fill belt keys on
//     that channel). A claim whose story was
//     RE-ARMED meanwhile is dead by token: every worker write is
//     token-guarded and the fresh claim minted a fresh token. The
//     platform's own observation-driven deferrals (#2100 observed-
//     active) keep their reviewed semantics — this closes the
//     WORKER-CHANNEL resurrection vector only. STORY-PAUSE CANDIDACY
//     (same-day finding): pause removes claim candidacy for the paused
//     story — the drive's candidate predicate, TaskStart's pre-flight
//     AND its under-lock re-check, and the rc2 drift re-entry mint all
//     carry the pause gate (a paused row converges when it resumes,
//     never under the pause).
//   - CLAIM-LEDGER INTEGRITY (the 2026-12-14 finding 5): a live claim
//     whose owning session does not resolve in the session index is a
//     PHANTOM — invisible to every lapse-keyed arm, holding its slot
//     and blocking the real worker (its charter token 409s on every
//     write) for a lease lifetime. The reconciler's phantom-reap arm
//     (phantom_reap.go) reaps it — depose-or-lapse with the honest
//     resolution (no live owner ⇒ the lapse): claim cleared, #1813
//     accounting, the row converges through the ordinary machinery
//     (RC1 reclaim → drive re-claim through the gate). The session
//     index is the verdict surface (it is what wire identity resolution
//     answers to); the mint→spawn→stamp→register window is grace-
//     protected and a fresh presence row vouches the owner alive.
//   - A TERMINAL ROW NEVER MINTS A WORKER (the 2026-12-14 dispatch-race
//     finding 4): every claim-mint write carries its legal source-stage
//     predicate — claimOnce's grant `stage='backlog'`, TaskStart's
//     `stage='backlog'`, bounceTx's `stage='in_review'`, the pending
//     resume re-claim's `NOT IN ('done','failed')`, the persona re-arm
//     and drift re-entry mints' `stage='in_review'` — so a done/failed
//     row is unmintable BY PREDICATE, however fresh the queue entry
//     that drove the dispatch (the candidate SELECT's FOR UPDATE row
//     lock remains the serialization; the predicates are the
//     statement-level statement of the same invariant).
//   - THE REVIEW LANE HOLDS ITS LEASE (the 2026-12-14 finding 3): an
//     in_review row is NEVER a ladder victim (the wedge's victims scan
//     keys `stage='in_progress'` — pinned by the ladder_v3 suite), the
//     reviewer persona claim's spawn-stamp re-arms its lease, the
//     reviewer's own heartbeats renew it, and the persona lapse pass
//     converges a dead reviewer with #1813 accounting + the re-arm
//     mint (which re-arms the lease again). The one timer-feeder left
//     in the lane was the BOUNCE re-claim minted for a PROVABLY dead
//     implementer (a fail verdict bouncing to a session the restart
//     killed): a workerless claim nobody can serve, wedging on the
//     timer. The bounce now consults the platform's death evidence
//     (the session_index death mark, the #2124 record seam) and falls
//     back to the fresh-implementer spawn — a born-alive worker serves
//     the re-claim; the row never wedge-terminalizes on a timer. A
//     story that reached in_review with its deliverable merged has no
//     path to a timer terminal: it is unclaimed in_review (nothing to
//     wedge) until its reviewer claims it (lease held per above).
//
// ENFORCEMENT — every story-claim mint site passes the gate before the
// mint; a blocked mint is quiet-deferred (the #1747 quiet-gate class:
// the row stays ready, the drive re-drives) or loudly refused where the
// caller is a live human decision (the manager bounce; the fail-verdict
// bounce is exempt — item 4):
//
//  1. claimOnce (the drive + every re-arm wave) — the project predicate
//     inside eligibleProjectsSQL, evaluated under the workspace advisory
//     lock (workspaceFleetLock) + the candidate project's row lock:
//     count-then-mint atomic across the whole fleet.
//  2. TaskStart (the manual lever) — the same predicate in its locked
//     project SELECT, same advisory lock; over-cap is a loud 409.
//  3. exitPendingReclaim (the pending resume re-claim) — the gate via
//     storyClaimGateTx; blocked ⇒ the backlog branch (the flag still
//     clears, the row parks ready, the drive re-claims when a slot
//     frees — the admission-deferral's own shape).
//  4. bounceTx (the review bounce re-claim) — RULING 2026-12-29
//     (tsk-salted-hurdle-covers): the FAIL-VERDICT bounce (RecordVerdict)
//     is EXEMPT — it continues an already-admitted story (the reviewer
//     claim converts into the implementer's; the overshoot is bounded by
//     the in_review rows, and every gated mint above counts the bounce
//     claims, so the project drains back under its cap). The manager-
//     surface bounce (MoveStage in_review→in_progress) keeps the gate
//     via storyClaimGateTx; blocked ⇒ a loud 409 to the live caller.
//     The panel's invariant is therefore stated over the GATED claims:
//     in_use − verdict_bounces <= worker_slots (slotGateCondition).
//  5. rc2Reentries (the drift re-entry mint, reconciler) — the gate via
//     storyClaimGateTx; blocked ⇒ the re-entry skips this sweep (the
//     row stays in_review tokenless; the next sweep converges — the
//     persona re-arm's own shape).
//
// REVIEWER MINTS (personaClaimMintTx at review entry and the wrap-up
// mint, plus the rc1 re-arm pass) mint no story claim — they stay under
// their design 0076 §5.1 spawn-admission gate and count only toward the
// workspace fleet.
//
// LOCK DISCIPLINE (no inversion): the advisory lock's holders never
// BLOCK on rows — claimOnce takes rows SKIP LOCKED everywhere, and
// TaskStart's named-task lock is SKIP LOCKED (a busy row is a clean 409,
// never a wait under the fleet lock). The storyClaimGateTx callers hold
// their task row BEFORE taking the advisory lock; because advisory
// holders never wait on rows, that order cannot cycle.
//
// SURFACING: board_health's project_slots.in_use consumes THIS
// arithmetic — the same SQL fragment the gate counts with, so the panel
// cannot drift from the gate — and every snapshot carries the typed
// slot-gate condition (Health.SlotGate): ok:true with an empty
// violations list is the only healthy shape; in_use > worker_slots is
// impossible by construction, so a violation there is a LOUD regression
// pin, never silent accounting drift.

// slotOccupancyWhere is the PROJECT slot occupancy predicate
// (unqualified columns — the caller's FROM item owns them; no column in
// the fragment exists on projects, so a tasks⋈projects join never
// binds them to the wrong table). Story claims only: reviewer claims
// are fleet members, not slot members (the ruling above).
const slotOccupancyWhere = `stage = 'in_progress'
	  AND claim_token IS NOT NULL
	  AND lease_expires_at IS NOT NULL AND lease_expires_at >= now()
	  AND NOT pending_input`

// verdictBounceClaimWhere narrows slotOccupancyWhere to the claims an
// APPLIED fail-verdict bounce minted — the slot-gate-exempt claims (the
// 2026-12-29 ruling). The marker is the bounce's own transaction: the
// review_verdict event (applied, transition in_progress) and bounceTx's
// stage_entered_at=now() share one transaction clock, and the row's
// stage_entered_at only moves with the next stage move — so the claim
// stays marked exactly while it is the bounce's in_progress episode.
// The caller's tasks alias must be t.
const verdictBounceClaimWhere = slotOccupancyWhere + `
	  AND EXISTS (SELECT 1 FROM board_events ve
	              WHERE ve.project_id = t.project_id AND ve.item_kind = 'task' AND ve.item_id = t.id
	                AND ve.action = 'review_verdict'
	                AND (ve.payload->>'applied') = 'true' AND ve.payload->>'transition' = 'in_progress'
	                AND ve.created_at >= t.stage_entered_at)`

// fleetOccupancyWhere is the WORKSPACE fleet occupancy predicate —
// stories and reviewers (in_progress ∪ in_review live claims), the
// same release rules (parked rows and lapsed leases never occupy).
const fleetOccupancyWhere = `stage IN ('in_progress','in_review')
	  AND claim_token IS NOT NULL
	  AND lease_expires_at IS NOT NULL AND lease_expires_at >= now()
	  AND NOT pending_input`

// storyClaimGateBlockedSQL answers, for one project, whether the slot
// gate refuses a further story-claim mint (occupancy at/over
// worker_slots). The drive's copy is the eligibleProjectsSQL predicate
// (the same fragment); this row is the non-drive mint sites' verdict.
const storyClaimGateBlockedSQL = `
	SELECT (SELECT count(*) FROM tasks t
	        WHERE t.project_id = $1 AND ` + slotOccupancyWhere + `
	       ) >= (SELECT p.worker_slots FROM projects p WHERE p.id = $1)`

// storyClaimGateTx is the claim-time slot gate for the non-drive story
// mints (the pending resume re-claim, the bounce re-claim, the drift
// re-entry): it serializes against the drive's claimOnce — the SAME
// workspace advisory lock, one count-then-mint window fleet-wide — then
// answers whether the project's gate blocks. Callers hold their own
// task row first; see the lock-discipline note above for why that order
// cannot invert. The returned ws is the project's target workspace
// (empty when the project row vanished mid-flight — a bounded race the
// caller's own stage guard rejects).
func (s *Service) storyClaimGateTx(ctx context.Context, tx pgx.Tx, projectID string) (blocked bool, ws string, err error) {
	if err := tx.QueryRow(ctx, `SELECT COALESCE(target_workspace_id::text, '') FROM projects WHERE id=$1`, projectID).Scan(&ws); err != nil {
		return false, "", err
	}
	if err := s.workspaceFleetLock(ctx, tx, ws); err != nil {
		return false, "", err
	}
	if err := tx.QueryRow(ctx, storyClaimGateBlockedSQL, projectID).Scan(&blocked); err != nil {
		return false, "", err
	}
	return blocked, ws, nil
}

// slotGateCondition renders the typed condition from the panel's own
// slot rows: ok:true with an empty violations list is the only healthy
// shape (the gate makes in_use > worker_slots impossible; a violation
// is a loud regression, never a silent drift).
//
// Under the flat admission policy (design 0082 §4.2) the invariant is
// admitted_in_use − verdict_bounces ≤ worker_slots: the one continuation,
// the coupling resume (M7), is accounted but never refused, so its
// overshoot is reported beside it (continuation_in_use), not as a
// violation; the fail-verdict bounce keeps the 2026-12-29 exemption under
// both policies (until tsk-torrid-pulley-types re-queues it to backlog).
func slotGateCondition(slots []HealthProjectSlots) *HealthSlotGate {
	return slotGateConditionFor(slots, false)
}

func slotGateConditionFor(slots []HealthProjectSlots, flat bool) *HealthSlotGate {
	g := &HealthSlotGate{OK: true, Violations: []HealthSlotViolation{}}
	for _, ps := range slots {
		if flat {
			if ps.AdmittedInUse-ps.VerdictBounces > ps.WorkerSlots {
				g.OK = false
				g.Violations = append(g.Violations, HealthSlotViolation{
					ProjectID: ps.ProjectID, ShortID: ps.ShortID, InUse: ps.InUse,
					WorkerSlots: ps.WorkerSlots, AdmittedInUse: ps.AdmittedInUse,
					VerdictBounces: ps.VerdictBounces,
				})
			}
			continue
		}
		if ps.InUse-ps.VerdictBounces > ps.WorkerSlots {
			g.OK = false
			g.Violations = append(g.Violations, HealthSlotViolation{
				ProjectID:      ps.ProjectID,
				ShortID:        ps.ShortID,
				InUse:          ps.InUse,
				WorkerSlots:    ps.WorkerSlots,
				VerdictBounces: ps.VerdictBounces,
			})
		}
	}
	return g
}
