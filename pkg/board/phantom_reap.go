// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
)

// phantom_reap.go — the claim-ledger integrity arm (the 2026-12-14
// live-validation finding, tsk-fragrant-textile-loses finding 5):
//
//	A working session held charter token 8af7… while the row's LIVE
//	claim token read 25ec… — and the live claim's owning session did
//	not resolve in the session index. The fully-verified worker could
//	not write its own in_review handoff (409 claim_token on both the
//	worker and the manager routes), stalling a merged-PR close for a
//	lease lifetime.
//
// Every existing lease arm (the ladder, RC1's reclaims, the persona
// lapse) keys on LAPSE: a lease that expired, a sentinel that armed, a
// worker that went quiet. A claim that is STILL LIVE — fresh lease,
// no sentinel — but whose owner is a GHOST (the pod restarted, the
// supervisor re-adopted dead sessions, a spawn-stamped identity the
// session index never registered or has since death-marked) is
// invisible to all of them: it holds its slot, holds the row's claim
// authority, and blocks every write from the session actually doing
// the work until the lease wall-clocks out. That blockage is the
// finding. The reap closes it:
//
//   - A live claim whose owning session does not resolve in the
//     session index (no live row for either identity form — the raw
//     harness id the spawn stamps, or the #1756 wire phrase) is a
//     PHANTOM. It is reaped: the claim clears (token, lease, assignee,
//     persona provenance — the #1832 corpse-identity rule), the
//     #1813 accounting counts the episode (a reap that loops must
//     hit the attempts cap exactly like a dead-persona loop), and the
//     row converges through the ordinary machinery (RC1 reclaims the
//     tokenless row next sweep; the drive re-claims it through the
//     slot gate; a fresh worker closes the work — the production
//     recovery's own shape, minus the wasted lease lifetime).
//   - The reap is DEPOSE-OR-LAPSE with the honest resolution: the
//     phantom's owner does not resolve, so there is no session to
//     abort (deposeTx is assignee-gated and would refuse) — the reap
//     is the lapse. The real worker's own charter token stays dead by
//     the ordinary token guard; its WORK is not lost (the deliverable
//     rides the workspace), and the row's next claim is served by a
//     session the ledger can actually see.
//   - Jurisdiction: LIVE claims only (`lease_expires_at >= now()`).
//     A lapsed phantom is RC1's ordinary reclaim — no second writer
//     on the same row class (both sides' guarded writes converge
//     by-them anyway, but the arms must not overlap). pending_input
//     rows are skipped (the park owns the episode; the resume re-claim
//     mints a fresh token regardless, and the parked claim occupies no
//     slot under the slot-gate ruling). A frozen workspace is skipped
//     (the suspension freeze owns the episode; the phantom reaps on
//     the first sweep after resume).
//   - The mint→spawn→stamp→register window is protected by the grace:
//     the scan requires a NON-NULL assignee (the spawn stamp landed —
//     the spawner returned an identity) AND a mint older than
//     PhantomReapGrace (the supervisor's session_index registration
//     rides the spawn's effects; a just-minted claim is never reaped
//     for a registration race). The mint age rides the CLAIM-MINT
//     clock — last_progress_at, written by every mint site (the
//     engine grant, the manual start, the bounce, the pending resume,
//     the persona re-arm, the drift re-entry) and by nothing else —
//     with stage_entered_at the pre-epoch fallback. It deliberately
//     does NOT ride the stage-entry clock: the persona re-arm mints
//     IN PLACE (the row is already in_review), so its stage_entered_at
//     stays at the original stage entry — routinely far past the
//     grace — and a stage-age proxy would reap a healthy re-armed
//     claim inside its own stamp→register window (review r1,
//     rearm-mint-stale-grace-proxy).
//   - Evidence hierarchy: the registry verdict is the SESSION INDEX —
//     no live row for either identity form (the raw harness id the
//     spawn stamps, or the #1756 wire phrase). The registry is what
//     wire identity resolution and the ladder's evidence consults
//     answer to: a session unresolvable there is unaddressable — the
//     operative definition of a restart ghost. Two anti-false-reap
//     guards: the grace (below) and the presence feed — an owner with
//     a FRESH presence row is provably alive and never a phantom
//     (the registry row lands with the session's own activity).
//     #2124's failed-fire scan runs FIRST in the sweep and keeps its
//     record-only contract; the reap composes after it: the episode's
//     evidence is recorded AND the blockage ends in the same sweep
//     instead of a lease lifetime later.
//   - A phantom whose event-wait was ACTIVE (declared, younger than
//     EventWaitMax — activeEventWaitSQL) is released WITHOUT a strike
//     (2026-12-30, tsk-thematic-cathedral-squeals): a reviewer idling on
//     CI lost its session to the #1966 retainer and the reap struck it.
//     The session is definitively gone, so the claim is not held — nobody
//     can finish it — but losing a session while waiting by design is not
//     a failed attempt. Reason session_lost_while_waiting; the story
//     re-queues as for any reap. A phantom without an active wait keeps
//     the strike.

// phantomVictim is one scanned phantom claim (the arm's own row shape —
// the sibling arms' unlocked-scan + guarded-write discipline).
type phantomVictim struct {
	id, project, episode, stage string
	failures                    int32
	shortID, assignee           string
	ws                          string
}

// rcPhantomReaps reaps live claims whose owning session does not resolve
// in the session index. Runs in the sweep's RC1 lease family (after the
// persona claims — the same unlocked-scan, per-row guarded-write shape;
// a fault aborts only its phase, the next sweep converges). Returns the
// number of reaps that landed (r1-C5: count what landed, not what was
// scanned).
func (s *Service) rcPhantomReaps(ctx context.Context) (int, error) {
	grace := s.cfg.phantomReapGraceOrDefault()
	fresh := s.cfg.presenceFreshnessOrDefault().Seconds()
	frozen := s.suspendSnapshot(ctx)
	// The mint-age grace rides the CLAIM-MINT clock: last_progress_at is
	// written by every mint site (the engine grant, the manual start, the
	// bounce, the pending resume, the persona re-arm, the drift re-entry)
	// and by nothing else, so COALESCE(last_progress_at, stage_entered_at)
	// is the exact mint age. It deliberately does NOT ride stage_entered_at
	// alone: the persona re-arm mints IN PLACE on a row already in_review
	// (personaClaimSQL never touches stage_entered_at), so a stage-age
	// proxy reads the ORIGINAL stage entry — routinely far past the grace —
	// and would reap a healthy re-armed claim inside its own
	// stamp→register window (review r1: rearm-mint-stale-grace-proxy).
	rows, err := s.q().Query(ctx, `
		SELECT t.id, t.project_id, COALESCE(t.lease_expires_at::text, 'null'), t.failure_count,
			COALESCE(t.short_id,''), COALESCE(t.assignee_session,''), COALESCE(p.target_workspace_id::text,''), t.stage
		FROM tasks t
		JOIN projects p ON p.id = t.project_id
		WHERE t.stage IN ('in_progress','in_review')
		  AND t.claim_token IS NOT NULL
		  AND COALESCE(t.assignee_session,'') <> ''
		  AND NOT t.pending_input
		  AND t.lease_expires_at >= now()
		  AND COALESCE(t.last_progress_at, t.stage_entered_at) < now() - make_interval(secs=>$1::float8)
		  AND p.target_workspace_id IS NOT NULL
		  AND NOT EXISTS (
			SELECT 1 FROM session_index si
			WHERE si.workspace_id = p.target_workspace_id::text
			  AND si.deleted_at IS NULL
			  AND (si.session_id = t.assignee_session
			       OR lower(si.short_id) = lower(t.assignee_session)))
		  AND NOT EXISTS (
			SELECT 1 FROM session_presence sp
			WHERE sp.workspace_id = p.target_workspace_id
			  AND (sp.session_id = t.assignee_session
			       OR sp.session_id IN (SELECT si2.session_id FROM session_index si2
			                            WHERE si2.workspace_id = p.target_workspace_id::text
			                              AND lower(si2.short_id) = lower(t.assignee_session)))
			  AND sp.published_at > now() - make_interval(secs=>$2::float8))`,
		grace.Seconds(), fresh)
	if err != nil {
		return 0, err
	}
	var victims []phantomVictim
	for rows.Next() {
		var v phantomVictim
		if err := rows.Scan(&v.id, &v.project, &v.episode, &v.failures, &v.shortID, &v.assignee, &v.ws, &v.stage); err != nil {
			rows.Close()
			return 0, err
		}
		victims = append(victims, v)
	}
	rows.Close()

	sys := Actor{Kind: ActorSystem, Surface: SurfaceReconciler}
	applied := 0
	for _, v := range victims {
		if frozen[v.ws] {
			// The suspension freeze owns the episode (the persona-lapse
			// freeze posture): no accounting burn on a suspended
			// workspace; the phantom reaps on the first sweep after
			// resume.
			continue
		}
		tx, err := s.store.pool.Begin(ctx)
		if err != nil {
			return applied, err
		}
		// The guarded write re-checks the CLAIM-IDENTITY subset of the
		// scan's predicates — stage, pending_input, claim token,
		// assignee, lease liveness (the stage guard is the
		// phantom-event belt): a concurrent stage move, re-claim, or
		// identity change between scan and write yields 0 rows —
		// converged by them, no reap. The scan-only predicates (the
		// mint-age grace, the session-index vouch, the presence vouch)
		// are NOT re-checked in the write — the scan→write sub-window
		// is the sweep's own milliseconds, and a vouch landing there is
		// the same boundary race the grace already tolerates at its
		// edge.
		// RETURNING failure_count: the event, the LeaseEvent, and the
		// WARN report the ROW's own post-write count — the gate's CASE
		// decided under this same row lock (the audit channel never
		// outruns the accounting; a gate-suppressed same-episode write
		// reports the real count, not a phantom +1). No row → raced a
		// concurrent writer: converged by them.
		// tsk-salted-hurdle-covers: an ANSWERED reviewer claim (a
		// recorded-but-refused verdict under this claim) ends WITHOUT a
		// strike (verdict_refusal.go) — decided under the row lock.
		answered, err := verdictAnsweredTx(ctx, tx, v.id)
		if err != nil {
			_ = tx.Rollback(ctx)
			return applied, err
		}
		waiting, waitReason, err := eventWaitActiveTx(ctx, tx, v.id, s.cfg.eventWaitMaxOrDefault())
		if err != nil {
			_ = tx.Rollback(ctx)
			return applied, err
		}
		// tsk-fuzzy-rodeo-pricks: a paused row never gains a strike
		// (paused_lapse.go) — the release lands, the count stays.
		paused, err := pausedEffectiveByIDTx(ctx, tx, v.id)
		if err != nil {
			_ = tx.Rollback(ctx)
			return applied, err
		}
		noStrike := answered || waiting || paused
		var failuresAfter int32
		err = tx.QueryRow(ctx, `
			UPDATE tasks SET
				`+pausedKeepImplementerSQL("$5")+`,
				claim_token=NULL, lease_expires_at=NULL, assignee_session=NULL, claim_persona=NULL,
				nudge_id=NULL, nudged_at=NULL, last_heartbeat_at=NULL, busy_renews=0, no_advance_renews=0,
				wait_on=NULL, wait_reason=NULL,
				`+answeredLastAttemptFailedSQL("$4")+`,
				`+answeredFailureEpisodeCountSQL("$4")+`, `+answeredLastFailureAtSQL("$4")+`,
				`+pausedFailureEpisodeCooldownSQL("$5", "$3")+`
			WHERE id=$1 AND stage IN ('in_progress','in_review')
			  AND NOT pending_input
			  AND claim_token IS NOT NULL AND assignee_session=$2
			  AND lease_expires_at >= now()
			RETURNING failure_count`,
			v.id, v.assignee, s.cfg.failureBackoff(int(v.failures)+1).Seconds(), noStrike, paused).Scan(&failuresAfter)
		if err != nil {
			_ = tx.Rollback(ctx)
			if errors.Is(err, pgx.ErrNoRows) {
				continue // raced a concurrent writer: converged by them
			}
			return applied, err
		}
		reason := reclaimReasonFor(answered, ReclaimReasonPhantomOwner)
		if waiting && !answered {
			reason = ReclaimReasonSessionLostWhileWaiting
		}
		payload := map[string]any{"task_id": v.id, "stage": v.stage,
			"reason":              reason,
			"assignee":            v.assignee,
			"failure_count":       failuresAfter,
			"verdict_answered":    answered,
			"paused":              paused,
			"last_attempt_failed": !noStrike, "last_failure_at": time.Now().UTC()}
		if waiting {
			payload["waiting_on"] = waitReason
			payload["detail"] = sessionLostWhileWaitingReason(waitReason)
		}
		evt, err := recordEventTx(ctx, tx, v.project, "reconciler:phantom:"+v.id+":"+v.episode,
			"reclaim", "task", v.id, sys, payload)
		if err != nil {
			_ = tx.Rollback(ctx)
			return applied, err
		}
		if err := s.commitPublishing(ctx, tx, evt); err != nil {
			return applied, err
		}
		// S4: the reap is a reclaim the observation plane reports (which
		// claim went away and why — the invisible-lapse class).
		s.emitLease(ctx, LeaseEvent{
			Kind: LeaseEventReclaimed, TaskID: v.id, TaskShortID: v.shortID, ProjectID: v.project,
			Assignee: v.assignee, Reason: reason, FailureCount: failuresAfter,
		})
		phantomReaps.Inc()
		countNoStrikeRelease(answered, paused)
		if waiting && !answered {
			slog.WarnContext(ctx, "board: phantom claim released without a strike — "+sessionLostWhileWaitingReason(waitReason),
				"task_id", v.id, "short_id", v.shortID, "project_id", v.project,
				"assignee", v.assignee, "failure_count", failuresAfter)
			applied++
			continue
		}
		slog.WarnContext(ctx, "board: phantom claim reaped — the owning session does not resolve in the session index (the real worker is no longer blocked)",
			"task_id", v.id, "short_id", v.shortID, "project_id", v.project,
			"assignee", v.assignee, "failure_count", failuresAfter)
		applied++
	}
	return applied, nil
}
