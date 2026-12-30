// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// quota_evict.go — the worker quota's eviction arm (the owner's
// 2026-12-21 ruling): 25 workers kept per workspace, dispatch NEVER
// blocked — at the cap the dispatch EVICTS the oldest surplus worker
// (the claim cleared, the task → backlog with the attempts PRESERVED,
// the session archived through the M1 seam), and the reconciliation
// sweep enforces the quota EVENTUALLY (oldest-first until the cap
// holds).
//
// The eviction is the quota's, NEVER the worker's failure: the failure
// accounting (the failure-episode gate's burn) does not run — the
// task's attempts are preserved and the requeue is the same
// claim-release the phantom reap writes minus the failure columns.
// The audit event carries reason=quota_eviction (the operator sees the
// eviction's provenance in the event ledger, not a phantom failure).

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5"
)

// quotaEviction is one evicted worker (the audit event + the archive
// intent's payload).
type quotaEviction struct {
	id, project, shortID, assignee, stage string
	attempts                              int32
}

// oldestQuotaVictim scans the workspace's OLDEST live worker claim
// (stage_entered_at ASC — the first-claimed worker is the first
// evicted; a pending_input row is evicted LAST — the owner question
// survives as long as the quota allows). pgx.ErrNoRows when the
// workspace is under cap (nothing to evict).
func (s *Service) oldestQuotaVictim(ctx context.Context, tx pgx.Tx, workspaceID string) (quotaEviction, error) {
	var v quotaEviction
	err := tx.QueryRow(ctx, `
		SELECT t.id, t.project_id, COALESCE(t.short_id,''), t.assignee_session, t.stage, t.attempts
		FROM tasks t
		JOIN projects p ON p.id = t.project_id
		WHERE p.target_workspace_id = $1::uuid
		  AND t.stage IN ('in_progress','in_review')
		  AND t.claim_token IS NOT NULL
		  AND COALESCE(t.assignee_session,'') <> ''
		ORDER BY (t.pending_input)::int ASC, t.stage_entered_at ASC
		LIMIT 1`, workspaceID).Scan(&v.id, &v.project, &v.shortID, &v.assignee, &v.stage, &v.attempts)
	return v, err
}

// evictQuotaSurplusOnce makes room for ONE dispatch: while the
// workspace's live worker count is at/over the cap, evict the oldest
// surplus worker. Runs INSIDE the fleet lock (the caller — the
// count-then-mint window — holds workspaceFleetLock), so the census is
// atomic with the mint. The attempts are PRESERVED (the eviction is
// the quota's, never the worker's failure — the failure-episode gate's
// burn does not run). The audit event is RECORDED in the caller's
// transaction and RETURNED — the caller owns the commit+publish (the
// dispatch path rides the claim tail's variadic commitPublishing; the
// sweep arm commits per eviction). Returns the zero eviction when the
// workspace was already under cap (nothing to evict).
func (s *Service) evictQuotaSurplusOnce(ctx context.Context, tx pgx.Tx, workspaceID string) (quotaEviction, Event, error) {
	var n int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM tasks tw
		JOIN projects pw ON pw.id = tw.project_id
		WHERE pw.target_workspace_id = $1::uuid
		  AND tw.stage IN ('in_progress','in_review')
		  AND tw.claim_token IS NOT NULL`, workspaceID).Scan(&n); err != nil {
		return quotaEviction{}, Event{}, err
	}
	if n < s.cfg.workerCapOrDefault() {
		return quotaEviction{}, Event{}, nil // under cap — nothing to evict
	}
	v, err := s.oldestQuotaVictim(ctx, tx, workspaceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return quotaEviction{}, Event{}, nil // no live worker to evict (defensive)
	}
	if err != nil {
		return quotaEviction{}, Event{}, err
	}

	evt, ok, err := s.quotaEvictWriteTx(ctx, tx, v)
	if err != nil || !ok {
		return quotaEviction{}, Event{}, err
	}
	// The counter and the operator WARN fire at the CALLER's commit site
	// (the quiet-gate churn rule: an eviction that a later quiet gate
	// rolls back must never have ticked the surface — the review's
	// round-1 robustness finding).
	return v, evt, nil
}

// quotaEvictWriteTx is the eviction's guarded write + audit event (shared
// by the legacy arm and the flat seat-holder arm). ok=false means the
// victim raced a concurrent writer (nothing evicted).
func (s *Service) quotaEvictWriteTx(ctx context.Context, tx pgx.Tx, v quotaEviction) (Event, bool, error) {
	// The guarded write re-checks the claim identity (the phantom-reap
	// shape): a concurrent stage move or re-claim between scan and
	// write yields 0 rows — the eviction is skipped, the count stands,
	// the caller's mint proceeds on the next pass. The attempts are
	// PRESERVED: no failure columns, no episode burn — the task
	// backlogs exactly as it was claimed.
	var id string
	err := tx.QueryRow(ctx, `
		UPDATE tasks SET
			claim_token=NULL, claim_admission=NULL, admission_queued_at=NULL, lease_expires_at=NULL, assignee_session=NULL, claim_persona=NULL,
			nudge_id=NULL, nudged_at=NULL, last_heartbeat_at=NULL, busy_renews=0, no_advance_renews=0,
			wait_on=NULL, wait_reason=NULL,
			stage='backlog', stage_entered_at=now()
		WHERE id=$1 AND stage IN ('in_progress','in_review')
		  AND claim_token IS NOT NULL AND assignee_session=$2
		RETURNING id`,
		v.id, v.assignee).Scan(&id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Event{}, false, nil // raced a concurrent writer: converged by them
		}
		return Event{}, false, err
	}

	// The audit event: reason=quota_eviction (the event ledger's
	// provenance — the operator sees WHY the worker's claim released).
	evt, err := recordEventTx(ctx, tx, v.project, "board:quota:"+v.id+":"+v.stage,
		"reclaim", "task", v.id, Actor{Kind: ActorSystem, Surface: SurfaceReconciler},
		map[string]any{"task_id": v.id, "stage": v.stage,
			"reason":   "quota_eviction",
			"assignee": v.assignee,
			"attempts": v.attempts,
			"note":     "the worker quota's eviction — dispatch never blocks (the owner's 2026-12-21 ruling)",
		})
	if err != nil {
		return Event{}, false, err
	}
	return evt, true, nil
}

// rcQuotaEvictions is the reconciliation sweep's quota arm: every
// workspace over the cap converges (oldest-first, bounded per sweep —
// a burst evicts at most 10 per workspace per pass; the next sweep
// continues). The arm is the owner's "reconciliation feature" — the
// quota holds even when a create path bypassed the dispatch eviction.
// Each eviction commits+publishes its OWN transaction (the phantom
// reap's per-victim shape — the arm composes with the sweep's other
// families through the applied count, never a shared transaction).
func (s *Service) rcQuotaEvictions(ctx context.Context) (int, error) {
	if s.flatAdmission(ctx) {
		return s.rcQuotaEvictionsFlat(ctx)
	}
	rows, err := s.q().Query(ctx, `
		SELECT p.target_workspace_id::text, count(*) AS n
		FROM tasks t
		JOIN projects p ON p.id = t.project_id
		WHERE t.stage IN ('in_progress','in_review')
		  AND t.claim_token IS NOT NULL
		  AND p.target_workspace_id IS NOT NULL
		GROUP BY p.target_workspace_id
		HAVING count(*) >= $1
		ORDER BY n DESC`,
		s.cfg.workerCapOrDefault())
	if err != nil {
		return 0, err
	}
	type overCap struct {
		ws string
		n  int
	}
	var workspaces []overCap
	for rows.Next() {
		var o overCap
		if err := rows.Scan(&o.ws, &o.n); err != nil {
			rows.Close()
			return 0, err
		}
		workspaces = append(workspaces, o)
	}
	rows.Close()

	applied := 0
	for _, o := range workspaces {
		// THE SURPLUS: exactly (count - cap) evictions — the sweep
		// removes the OVERAGE, never one past it (evicting at the cap
		// would leave 24 — the dispatch's own eviction owns the
		// at-cap room-making). Bounded burst: at most 10 per
		// workspace per sweep (the next sweep continues — a burst of
		// 30 evicts over three passes, the churn spread across
		// sweeps).
		surplus := o.n - s.cfg.workerCapOrDefault()
		if surplus <= 0 {
			continue
		}
		burst := surplus
		if burst > 10 {
			burst = 10
		}
		for i := 0; i < burst; i++ {
			tx, err := s.store.pool.Begin(ctx)
			if err != nil {
				return applied, err
			}
			v, evt, err := s.evictQuotaSurplusOnce(ctx, tx, o.ws)
			if err != nil {
				_ = tx.Rollback(ctx)
				return applied, err
			}
			if v.id == "" {
				_ = tx.Rollback(ctx)
				break // under cap (or nothing evictable) — converged
			}
			if err := s.commitPublishing(ctx, tx, evt); err != nil {
				return applied, err
			}
			// The counter + the operator WARN: AT THE COMMIT SITE (the
			// quiet-gate churn rule — the tick follows the persisted
			// eviction, never the pre-commit attempt).
			quotaEvictions.Inc()
			slog.WarnContext(ctx, "board: worker quota eviction — the oldest surplus worker released (dispatch never blocks)",
				"task_id", v.id, "short_id", v.shortID, "project_id", v.project,
				"assignee", v.assignee, "attempts", v.attempts)
			applied++
			// The evicted session archives through the M1 seam
			// (best-effort — the platform archive releases the pod-side
			// resources; the RC6 sweep picks up a missed archive).
			if v.shortID != "" || v.assignee != "" {
				s.archiveSessions(ctx, []sessionArchive{{
					taskID: v.id, taskShort: v.shortID, projectID: v.project,
					session: v.assignee, attempts: int(v.attempts), reason: ArchiveReasonQuota,
				}})
			}
		}
	}
	return applied, nil
}

// --- The flat policy's eviction (design 0082 §4.6 item 1, §4.7 MF-C/MF-D) ---

// seatHolderVictimSQL selects the workspace's oldest SEAT-HOLDING worker
// (the fleet form of seatHeldWhere: a live lease, not parked, not queued)
// that is not effectively paused, reserve rows last, FOR UPDATE SKIP
// LOCKED: an advisory-lock holder never blocks on a row another
// transaction holds (the 40P01 cycle of §1.3.5), so a locked victim is
// skipped for the next oldest.
const seatHolderVictimSQL = `
	SELECT t.id, t.project_id, COALESCE(t.short_id,''), t.assignee_session, t.stage, t.attempts
	FROM tasks t
	JOIN projects p ON p.id = t.project_id
	JOIN epics e ON e.id = t.epic_id
	WHERE p.target_workspace_id = $1::uuid
	  AND t.stage IN ('in_progress','in_review')
	  AND t.claim_token IS NOT NULL
	  AND t.lease_expires_at IS NOT NULL AND t.lease_expires_at >= now()
	  AND NOT t.pending_input
	  AND t.claim_admission IS DISTINCT FROM 'queued'
	  AND NOT t.paused AND NOT p.paused AND e.status <> 'paused'
	  AND COALESCE(t.assignee_session,'') <> ''
	ORDER BY (t.claim_admission IS NOT DISTINCT FROM 'reserve')::int ASC, (t.pending_input)::int ASC, t.stage_entered_at ASC
	FOR UPDATE OF t SKIP LOCKED
	LIMIT 1`

const fleetSeatCountSQL = `
	SELECT count(*) FROM tasks tw
	JOIN projects pw ON pw.id = tw.project_id
	WHERE pw.target_workspace_id = $1::uuid AND ` + fleetSeatHeldWhere

// evictSeatHolderTx is the flat policy's dispatch eviction: at a full
// fleet (the single census' fleet count) evict the oldest seat-holding
// worker. busy=true means the fleet is full and every victim is locked
// or not evictable: the caller does not mint (fleet_busy). The caller
// holds the workspace lock.
func (s *Service) evictSeatHolderTx(ctx context.Context, tx pgx.Tx, workspaceID string) (quotaEviction, Event, bool, error) {
	var n int
	if err := tx.QueryRow(ctx, fleetSeatCountSQL, workspaceID).Scan(&n); err != nil {
		return quotaEviction{}, Event{}, false, err
	}
	if n < s.cfg.workerCapOrDefault() {
		return quotaEviction{}, Event{}, false, nil
	}
	var v quotaEviction
	err := tx.QueryRow(ctx, seatHolderVictimSQL, workspaceID).Scan(&v.id, &v.project, &v.shortID, &v.assignee, &v.stage, &v.attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return quotaEviction{}, Event{}, true, nil
	}
	if err != nil {
		return quotaEviction{}, Event{}, false, err
	}
	evt, ok, err := s.quotaEvictWriteTx(ctx, tx, v)
	if err != nil {
		return quotaEviction{}, Event{}, false, err
	}
	if !ok {
		return quotaEviction{}, Event{}, true, nil
	}
	return v, evt, false, nil
}

// rcQuotaEvictionsFlat is the sweep arm on the SAME census and victim
// predicate (MF-D): the surplus above WorkerCap counted by
// fleetSeatHeldWhere (continuations count hard at the fleet), each
// eviction in its own transaction under the workspace lock.
func (s *Service) rcQuotaEvictionsFlat(ctx context.Context) (int, error) {
	cap := s.cfg.workerCapOrDefault()
	rows, err := s.q().Query(ctx, `
		SELECT pw.target_workspace_id::text, count(*) AS n
		FROM tasks tw
		JOIN projects pw ON pw.id = tw.project_id
		WHERE pw.target_workspace_id IS NOT NULL AND `+fleetSeatHeldWhere+`
		GROUP BY pw.target_workspace_id
		HAVING count(*) > $1
		ORDER BY n DESC`, cap)
	if err != nil {
		return 0, err
	}
	var workspaces []string
	for rows.Next() {
		var ws string
		var n int
		if err := rows.Scan(&ws, &n); err != nil {
			rows.Close()
			return 0, err
		}
		workspaces = append(workspaces, ws)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	applied := 0
	for _, ws := range workspaces {
		for i := 0; i < 10; i++ {
			v, evt, done, err := s.evictSurplusOnceFlat(ctx, ws, cap)
			if err != nil {
				return applied, err
			}
			if done {
				break
			}
			_ = evt
			s.afterEviction(ctx, v)
			applied++
		}
	}
	return applied, nil
}

// evictSurplusOnceFlat evicts one worker when the fleet is OVER the cap
// (the sweep removes exactly the surplus; the at-cap room-making is the
// dispatch's). done=true: converged, or nothing evictable this pass.
func (s *Service) evictSurplusOnceFlat(ctx context.Context, ws string, cap int) (quotaEviction, Event, bool, error) {
	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		return quotaEviction{}, Event{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := s.workspaceFleetLock(ctx, tx, ws); err != nil {
		return quotaEviction{}, Event{}, false, err
	}
	var n int
	if err := tx.QueryRow(ctx, fleetSeatCountSQL, ws).Scan(&n); err != nil {
		return quotaEviction{}, Event{}, false, err
	}
	if n <= cap {
		return quotaEviction{}, Event{}, true, nil
	}
	v, evt, busy, err := s.evictSeatHolderTx(ctx, tx, ws)
	if err != nil {
		return quotaEviction{}, Event{}, false, err
	}
	if busy || v.id == "" {
		return quotaEviction{}, Event{}, true, nil
	}
	if err := s.commitPublishing(ctx, tx, evt); err != nil {
		return quotaEviction{}, Event{}, false, err
	}
	return v, evt, false, nil
}
