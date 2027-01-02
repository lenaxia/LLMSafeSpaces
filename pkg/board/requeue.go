// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// requeue.go — the fail-verdict requeue (owner decision 2026-12-30,
// tsk-torrid-pulley-types: "why doesn't it go back to the backlog?").
//
// A fail verdict used to bounce the story in_review → in_progress with a
// fresh implementer claim, and #2720 made that mint exempt from the slot
// gate so a reviewer at a full project was not reaped for a strike. The
// exemption let a project run over its worker_slots, and design 0082 then
// needed a whole 'continuation' admission class to bound it. The owner's
// simplification removes the case instead:
//
//  1. A fail verdict ends the reviewer's claim and moves the story
//     in_review → backlog in the verdict's own transaction (no mint, so
//     nothing to gate and nothing to exempt). The verdict chain carries the
//     findings; every next charter renders the latest fail first
//     (RenderVerdictChain).
//  2. The re-queued row carries requeued_at. candidateSQL orders requeued
//     rows ahead of never-started backlog in the SAME project, FIFO by
//     requeued_at. It is an ordering key inside one project's candidate
//     selection, not a priority field (#1747 / design 0082 Q7 stand), and
//     cross-project fairness (eligibleProjectsSQL, design 0082's pick) is
//     unchanged. The claim passes every normal gate: project slots, owner
//     and instance caps, the fleet, spawn admission, suspension.
//  3. Implementer affinity: the claim of a re-queued row resumes the
//     previous implementer's session when it is not provably gone
//     (implementerAffinity) — the worker keeps its context. Affinity is a
//     preference, never a wait: a gone, archived or tombstoned session, or
//     a failed re-dispatch, falls back to a fresh spawn, the normal path.
//  4. Accounting: a requeue is not a failure (failure_count and the
//     #1813 overlay are untouched) and its next claim consumes no attempt
//     (claim_incremented_attempts=false) — a review round is attempts-
//     neutral, exactly as the bounce was. What bounds the loop is the
//     per-story REVIEW-ROUND cap (EngineConfig.ReviewRoundCap, default 5):
//     the fail verdict that brings review_rounds to the cap lands the story
//     failed with pending_origin='escalated' ("review-round cap reached")
//     instead of re-queuing. The cap is also what keeps requeues from
//     starving never-started stories (spec/tla/RequeueFairness.tla).
//  5. RC2's closed-unmerged drift re-entry re-queues the same way (same
//     key, cap and affinity) instead of minting an in_progress claim.
//
// The implementer must be idle before its seat can be handed on: when the
// fail verdict lands while the implementer's turn is still running
// (positive mid-turn evidence from the busy seam), the verdict first
// applies the pause-mode abort (the abort seam with agent.WithPauseAbort —
// on pi the drained steering is not re-queued as a new turn) and then
// delivers HALT, before the row moves to backlog.

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// ReviewRoundCapDefault is the default per-story review-round cap.
const ReviewRoundCapDefault = 5

func (c EngineConfig) reviewRoundCapOrDefault() int {
	if c.ReviewRoundCap <= 0 {
		return ReviewRoundCapDefault
	}
	return c.ReviewRoundCap
}

// requeueReason names who re-queued the story (the audit payload).
const (
	requeueReasonFailVerdict = "fail_verdict"
	requeueReasonDriftReopen = "drift_closed_unmerged"
)

// ReviewRoundCapReason is the escalate event's reason when the
// review-round cap ends the loop.
const ReviewRoundCapReason = "review_round_cap"

// verdictRequeueTx is the fail verdict's transition: in_review → backlog
// (or → failed at the review-round cap). The row is locked and re-read
// (server arbitration). A pending_input-flagged row refuses (the verdict
// routes unlock once the flag clears — pendingInputExitProse); a paused
// row re-queues (parking is exactly what a paused row wants; its paused
// flag keeps it out of candidacy until resume).
func (s *Service) verdictRequeueTx(ctx context.Context, tx pgx.Tx, actor Actor, taskID, evidenceURL string) (moveStageResult, nudge, error) {
	cur, err := s.store.taskForUpdate(ctx, tx, taskID)
	if err != nil {
		return moveStageResult{}, nudge{}, err
	}
	res := moveStageResult{TaskID: taskID, FromStage: cur.Stage, RequestedTo: StageBacklog}
	if cur.PendingInput {
		return res, nudge{}, &GuardError{Code: GuardStage, Detail: pendingInputFrozenRefusal(cur.Stage, StageBacklog)}
	}
	if cur.Stage != StageInReview {
		return res, nudge{}, &GuardError{Code: GuardStage, Detail: "a fail verdict re-queues an in_review story; the row is " + cur.Stage + " (server-arbitrated refusal)"}
	}
	if cur.Kind == TaskKindWrapup {
		return res, nudge{}, &GuardError{Code: GuardInput, Detail: "wrap-up rows take board_record_wrapup_verdict, not a story verdict (epic wrap-up review §7)"}
	}
	var expect *string
	if cur.ClaimToken != "" {
		expect = &cur.ClaimToken
	}
	resulting, n, err := s.requeueStoryTx(ctx, tx, cur, actor, evidenceURL, expect, requeueReasonFailVerdict)
	if err != nil {
		return res, nudge{}, err
	}
	res.ResultingStage = resulting
	return res, n, nil
}

// requeueStoryTx is the shared requeue write (the fail verdict and RC2's
// closed-unmerged re-entry). cur is the caller's in_review snapshot;
// expectToken is the claim the write must still find (nil = tokenless) —
// a raced re-claim misses and returns GuardStage. The reviewer's claim
// ends here; the implementer identity is KEPT (implementer_session) for
// the next claim's affinity. At the review-round cap the row lands failed
// (escalated) instead.
func (s *Service) requeueStoryTx(ctx context.Context, tx pgx.Tx, cur *Task, actor Actor, evidenceURL string, expectToken *string, reason string) (string, nudge, error) {
	var n nudge
	rounds := cur.ReviewRounds + 1
	limit := s.cfg.reviewRoundCapOrDefault()
	imp := bounceImplementer(cur)
	var impArg *string
	if imp != "" {
		impArg = &imp
	}
	if rounds >= limit {
		tag, err := tx.Exec(ctx, `
			UPDATE tasks SET stage='failed', stage_entered_at=now(),
				pending_origin='escalated', pending_input=false, wait_on=NULL, wait_reason=NULL,
				nudge_id=NULL, nudged_at=NULL, last_heartbeat_at=NULL, busy_renews=0, no_advance_renews=0,
				claim_token=NULL, claim_admission=NULL, admission_queued_at=NULL, lease_expires_at=NULL, assignee_session=NULL, implementer_session=NULL,
				claim_persona=NULL, claim_incremented_attempts=false,
				requeued_at=NULL, review_rounds=$2
			WHERE id=$1 AND stage='in_review' AND claim_token IS NOT DISTINCT FROM $3`,
			cur.ID, rounds, expectToken)
		if err != nil {
			return "", n, err
		}
		if tag.RowsAffected() == 0 {
			return "", n, &GuardError{Code: GuardStage, Detail: "the row moved — server-arbitrated refusal"}
		}
		if err := writeTransition(ctx, txQ{tx}, cur.ID, StageInReview, StageFailed, evidenceURL, actor); err != nil {
			return "", n, err
		}
		// The exhaustion signal is the claim path's own: pending_origin=
		// 'escalated' + the exhausted=true escalate event. No #1813
		// overlay write (a review round is not an attempt failure).
		detail := fmt.Sprintf("review-round cap reached: %d of %d review rounds failed — a human decides (rearm to retry)", rounds, limit)
		evt, err := recordEventTx(ctx, tx, cur.ProjectID, engineEventID(ReviewRoundCapReason, cur.ID, rounds), "escalate",
			"task", cur.ID, Actor{Kind: ActorSystem, Surface: "engine"},
			map[string]any{"task_id": cur.ID, "attempts": cur.Attempts, "exhausted": true, "stage": StageInReview,
				"reason": ReviewRoundCapReason, "detail": detail, "review_rounds": rounds, "review_round_cap": limit,
				"requeue_reason": reason})
		if err != nil {
			return "", n, err
		}
		n.events = append(n.events, evt)
		s.collectArchiveCandidates(&n, cur, ArchiveReasonExhausted)
		slog.WarnContext(ctx, "board: review-round cap reached — the story fails for a human instead of re-queuing",
			"task_id", cur.ID, "short_id", cur.ShortID, "review_rounds", rounds, "cap", limit)
		return StageFailed, n, nil
	}
	tag, err := tx.Exec(ctx, `
		UPDATE tasks SET stage='backlog', stage_entered_at=now(),
			claim_token=NULL, claim_admission=NULL, admission_queued_at=NULL, lease_expires_at=NULL, assignee_session=NULL, implementer_session=$4,
			claim_persona=NULL, claim_incremented_attempts=false,
			requeued_at=now(), review_rounds=$2,
			pending_input=false, pending_origin=NULL, wait_on=NULL, wait_reason=NULL,
			nudge_id=NULL, nudged_at=NULL, last_heartbeat_at=NULL, busy_renews=0, no_advance_renews=0
		WHERE id=$1 AND stage='in_review' AND claim_token IS NOT DISTINCT FROM $3`,
		cur.ID, rounds, expectToken, impArg)
	if err != nil {
		return "", n, err
	}
	if tag.RowsAffected() == 0 {
		return "", n, &GuardError{Code: GuardStage, Detail: "the row moved — server-arbitrated refusal"}
	}
	if err := writeTransition(ctx, txQ{tx}, cur.ID, StageInReview, StageBacklog, evidenceURL, actor); err != nil {
		return "", n, err
	}
	evt, err := recordEventTx(ctx, tx, cur.ProjectID, engineEventID("requeue", cur.ID, rounds), "requeue",
		"task", cur.ID, Actor{Kind: ActorSystem, Surface: "engine"},
		map[string]any{"task_id": cur.ID, "reason": reason, "review_rounds": rounds, "review_round_cap": limit,
			"implementer": imp})
	if err != nil {
		return "", n, err
	}
	n.events = append(n.events, evt)
	// The reviewer's claim ended: its session (when distinct from the
	// kept implementer) is an archive candidate. The implementer stays
	// census-alive through the requeued row (sessionLiveClaims).
	if cur.AssigneeSession != "" && cur.AssigneeSession != imp {
		s.collectArchiveCandidate(&n, cur.ID, cur.ShortID, cur.ProjectID, cur.AssigneeSession, cur.Attempts, ArchiveReasonBounce)
	}
	// The re-queued story is ready now: the event-driven drive picks it
	// (ahead of never-started backlog) once a seat frees.
	n.pokeProjects = append(n.pokeProjects, cur.ProjectID)
	return StageBacklog, n, nil
}

// implementerAffinity reports whether a claim should resume imp (the
// previous implementer) instead of spawning fresh: known and not provably
// gone (implementerGone: death mark, archive marker, tombstone, record
// gone) and not reported gone by the live-truth seam. Everything else —
// live, restored, unknown — tries the re-dispatch, whose own failures
// (never turned, delivery error, model switch failure) fall back to a
// fresh spawn (redispatchBounce). Never a wait.
func (s *Service) implementerAffinity(ctx context.Context, q Queryer, ws, imp string) bool {
	if imp == "" {
		return false
	}
	if s.implementerGone(ctx, q, ws, imp) {
		return false
	}
	if s.liveSrc != nil {
		if st, ok := s.liveSrc.LiveAssignees(ctx, []string{imp})[imp]; ok && st == AssigneeLiveStateGone {
			return false
		}
	}
	return true
}

// haltRunningImplementer is the fail verdict's pre-write step: when the
// story's implementer session is still mid-turn (positive evidence from
// the busy seam; no evidence = idle, nothing to stop), apply the
// pause-mode abort (agent.WithPauseAbort: stop the turn; on pi the drained
// steering is not re-queued as a new turn) and then HALT, so no worker
// runs unseated once the row is back in backlog. Best-effort: a failure is
// logged, never fatal to the verdict. Only positive mid-turn evidence
// triggers it, so it never attaches (or spawns) a non-live pi child.
func (s *Service) haltRunningImplementer(ctx context.Context, t *Task) {
	imp := bounceImplementer(t)
	if imp == "" || s.busySrc == nil {
		return
	}
	if !s.busySrc.BusyAssignees(ctx, []string{imp})[imp] {
		return
	}
	slog.InfoContext(ctx, "board: fail verdict while the implementer's turn is running — pause-mode abort, then HALT, before the requeue",
		"task_id", t.ID, "short_id", t.ShortID, "implementer", imp)
	if s.aborter != nil {
		if err := s.aborter(agent.WithPauseAbort(ctx), t.ID, imp); err != nil {
			slog.WarnContext(ctx, "board: implementer pause-mode abort failed (the requeue proceeds; the HALT still lands at the turn boundary)",
				"task_id", t.ID, "implementer", imp, "err", err.Error())
		}
	}
	if s.messenger != nil {
		s.deliverDirective(ctx, t.ProjectID, t.ID, t.ShortID, imp, DirectiveHalt)
	}
}

// dispatchClaim is the post-commit delivery of a granted claim: a
// re-queued row with implementer affinity re-dispatches to the previous
// implementer's existing session (redispatchBounce, which falls back to a
// fresh spawn on any failure); every other grant spawns fresh.
func (s *Service) dispatchClaim(ctx context.Context, c *Claim, affinity string) {
	if affinity == "" {
		s.spawnAfter(ctx, c)
		return
	}
	if s.asyncSpawn {
		go func() { //nolint:gosec,contextcheck // G118/contextcheck: deliberate — same rationale as spawnAfter: the delivery outlives the drive's context; failures heal by lease lapse
			s.redispatchBounce(context.Background(), c.TaskID, c.ClaimToken, affinity)
		}()
		return
	}
	s.redispatchBounce(ctx, c.TaskID, c.ClaimToken, affinity)
}

// withClaimNote marks a claim event that granted a re-queued row (and
// whether it resumed the previous implementer).
func withClaimNote(payload map[string]any, requeued bool, affinity string) map[string]any {
	if requeued {
		payload["requeued"] = true
		payload["affinity"] = affinity != ""
	}
	return payload
}

// nilIfEmpty maps "" to a SQL NULL argument.
func nilIfEmpty(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}
