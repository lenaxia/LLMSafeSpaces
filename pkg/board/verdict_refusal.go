// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// verdict_refusal.go — A REFUSED VERDICT TRANSITION NEVER COSTS A STRIKE
// (tsk-salted-hurdle-covers, 2026-12-29).
//
// THE INCIDENTS: RecordVerdict records a refused transition as an
// OUTCOME (HTTP 200, applied=false, transition="refused:<code>"), and the
// reviewer, having done its one job, goes idle. Nothing held its claim,
// so the stale-lease reaper (rcResumeReconcile) took it 300 s later with
// a #1813 strike; a fresh reviewer re-reviewed, reached the same verdict,
// got the same refusal, and the row climbed to the attempts cap:
//
//   - FAIL → refused:backpressure (tsk-dual-snorkel-covers, 4 reaps in
//     23 min; tsk-wayward-spangle-loses): the bounce re-claim passed the
//     slot gate on a project at worker_slots. Fixed at the source: a
//     fail verdict mints nothing — it re-queues the story to backlog
//     (requeue.go, owner decision 2026-12-30; #2720's interim slot-gate
//     exemption is gone), so no gate can refuse it.
//   - APPROVE → refused:done_guard (tsk-wooden-nutmeg-stencils, escalated
//     at failure_count 5): a criterion the orchestrator accepted was
//     never checked off, and the Done guard refused every approve.
//
// THE AUDIT (every refusal a VALID verdict can still meet after the
// requeue): fail → stage_transition (a raced writer moved the row, or the
// row is pending_input-flagged); fail on a wrap-up row → input; approve →
// stage_transition; approve → task_paused (forward writes refuse
// while paused); approve → done_guard (criteria unmet / no evidence).
// The agent surface's claim_token check refuses BEFORE any record (a
// 409, no verdict — the reviewer is told its claim is gone). Each of the
// recorded refusals leaves the reviewer's claim live and the reviewer
// idle — the reaped-for-a-strike shape.
//
// THE OPTION PICKED (the minimal correct one): the reaper must not count
// a strike against a reviewer claim that ALREADY ANSWERED — it ends the
// claim WITHOUT a failure increment (reason verdict_answered). Re-firing
// the bounce instead was rejected: it only helps the fail arm (an approve
// refused by the Done guard has nothing to re-fire), and a paused row
// would refuse the re-fire again. Holding the claim instead was rejected:
// the reviewer is DONE — holding it would park a dead claim on the fleet.
// The claim stays live until the reaper would fire (never earlier), so
// a reviewer acting on the refusal (checking off a criterion with its
// claim token, then re-posting approve) keeps its token.
//
// THE MARKER: the refused verdict's event payload carries claimRef — the
// sha256 of the row's live claim token at verdict time (never the token
// itself: board_events ride the SSE plane). "This claim already answered"
// is then a claim-bound predicate with no migration and no clear site:
// any re-mint changes the token and voids the marker by construction.
//
// THE LOOP SIGNAL: board_health.verdict_loops lists every in_review row
// with >= 2 refused verdicts since it entered review (an applied verdict
// always leaves in_review, so every verdict there since entry IS a
// consecutive refusal) — the strike-free loop is visible, not silent.

// verdictClaimRefSQL renders the claim-bound marker for the row's LIVE
// claim token, evaluated in SQL (the token never leaves the database
// in any event-plane form). $1 = the task id; NULL when unclaimed.
const verdictClaimRefSQL = `SELECT encode(sha256(convert_to(claim_token::text, 'UTF8')), 'hex') FROM tasks WHERE id=$1 AND claim_token IS NOT NULL`

// verdictAnsweredSQL answers, under the row lock, whether the row's live
// REVIEWER claim already posted a verdict whose transition was refused.
const verdictAnsweredSQL = `
	SELECT EXISTS (
		SELECT 1 FROM board_events ve
		WHERE ve.project_id = t.project_id AND ve.item_kind = 'task' AND ve.item_id = t.id
		  AND ve.action = 'review_verdict'
		  AND (ve.payload->>'applied') = 'false'
		  AND ve.payload->>'claimRef' = encode(sha256(convert_to(t.claim_token::text, 'UTF8')), 'hex'))
	FROM tasks t
	WHERE t.id = $1 AND t.stage = 'in_review' AND t.claim_token IS NOT NULL
	FOR UPDATE OF t`

// verdictAnsweredTx locks the row and reports whether its live reviewer
// claim already answered with a refused verdict. Every reaper arm that
// can strike an in_review claim (the resume reconcile, the phantom reap,
// the persona lapse) consults it inside its write transaction; true ⇒
// the arm ends the claim WITHOUT a failure increment.
func verdictAnsweredTx(ctx context.Context, tx pgx.Tx, taskID string) (bool, error) {
	var answered bool
	err := tx.QueryRow(ctx, verdictAnsweredSQL, taskID).Scan(&answered)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return answered, err
}

// The strike-exempt accounting expressions for the reaper arms' UPDATEs.
// n is the arm's positional parameter carrying verdictAnsweredTx's
// answer (decided under the same row lock as the write). An answered
// claim keeps its failure overlay exactly as it was; the cooldown
// expression stays the arm's own (a backoff before the next reviewer is
// re-armed damps a refusal loop without striking it).
func answeredLastAttemptFailedSQL(n string) string {
	return `last_attempt_failed=(CASE WHEN ` + n + `::bool THEN last_attempt_failed ELSE true END)`
}

func answeredLastFailureAtSQL(n string) string {
	return `last_failure_at=(CASE WHEN ` + n + `::bool THEN last_failure_at ELSE now() END)`
}

// answeredFailureEpisodeCountSQL is failureEpisodeCountSQL with the
// answered exemption folded in (the episode-gated arms).
func answeredFailureEpisodeCountSQL(n string) string {
	return `failure_count=failure_count + (CASE WHEN ` + n + `::bool THEN 0 WHEN ` + failureEpisodeFirstFailure + ` THEN 1 ELSE 0 END)`
}

// answeredFailureCountSQL is the ungated arms' (the resume reconcile's)
// increment with the answered exemption.
func answeredFailureCountSQL(n string) string {
	return `failure_count=failure_count + (CASE WHEN ` + n + `::bool THEN 0 ELSE 1 END)`
}

// reclaimReasonFor names a reaper arm's reason: an answered reviewer's
// claim end is verdict_answered (no strike), never the arm's own class.
func reclaimReasonFor(answered bool, armReason string) string {
	if answered {
		return ReclaimReasonVerdictAnswered
	}
	return armReason
}

var (
	verdictTransitionRefusals = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "board_verdict_transition_refusals_total",
		Help: "Review verdicts recorded with a REFUSED transition (applied=false), by verdict and guard code (tsk-salted-hurdle-covers). A steady rate on one code is a refusal loop: board_health.verdict_loops names the rows.",
	}, []string{"verdict", "code"})
	verdictAnsweredReleases = promauto.NewCounter(prometheus.CounterOpts{
		Name: "board_verdict_answered_releases_total",
		Help: "Reviewer claims ended by a reaper arm WITHOUT a strike because the claim had already answered with a refused verdict (reason verdict_answered).",
	})
)

// verdictRefusalNextStep renders the reviewer-facing instruction for a
// refused verdict transition: what happened (the story did NOT move) and
// exactly what to do next. unmet lists the 0-based indices of the unmet
// criteria (the done_guard arm).
func verdictRefusalNextStep(kind VerdictKind, code string, unmet []int, evidenceMissing bool) string {
	switch code {
	case GuardDone:
		if len(unmet) > 0 {
			idx := make([]string, len(unmet))
			for i, n := range unmet {
				idx[i] = fmt.Sprint(n)
			}
			return "the story did NOT move to done: acceptance criteria " + strings.Join(idx, ", ") +
				" (0-based) are not checked off. If you verified them satisfied, check each off with board_update_story " +
				"{storyId, claimToken: <your claim token>, setCriteriaMet: {index, met: true}} and record approve again; " +
				"otherwise record verdict=fail with findings naming the unmet criteria."
		}
		if evidenceMissing {
			return "the story did NOT move to done: the approve carried no evidenceUrl. Record approve again with evidenceUrl (the artifact you verified)."
		}
		return "the story did NOT move to done: the Done guard refused it. Re-read the story with board_read, fix what the guard names, and record your verdict again."
	case GuardPaused:
		return "the story is PAUSED: your verdict is recorded but the transition did not happen. End your turn — this costs no strike; the orchestrator resumes the story and the review re-runs."
	case GuardBackpressure:
		return "the transition was refused for capacity: your verdict is recorded. End your turn — this costs no strike."
	case GuardStage:
		return "the row moved under your verdict (another writer won): re-read the story with board_read before acting. Your verdict is recorded; this costs no strike."
	}
	if kind == VerdictFail {
		return "the requeue did NOT happen: your verdict is recorded. Re-read the story with board_read; this costs no strike."
	}
	return "the story did NOT move: your verdict is recorded. Re-read the story with board_read; this costs no strike."
}

// VerdictNotice is the plain-language headline a verdict response
// carries beside {task, verdict}: "" when the transition applied; a
// TRANSITION REFUSED line (the transition, the reason, the next step)
// when it did not — so a reviewer never believes a refused requeue or
// done happened.
func VerdictNotice(v *Verdict) string {
	if v == nil || v.Applied {
		return ""
	}
	target := StageDone
	if v.Verdict == VerdictFail {
		target = StageBacklog
	}
	var b strings.Builder
	fmt.Fprintf(&b, "TRANSITION REFUSED (applied=false, %s): your %s verdict was RECORDED but the story stayed %s — the move to %s did not happen.",
		v.Transition, v.Verdict, v.TaskStage, target)
	if v.RefusalReason != "" {
		fmt.Fprintf(&b, " Reason: %s.", strings.TrimSuffix(v.RefusalReason, "."))
	}
	if v.NextStep != "" {
		fmt.Fprintf(&b, " Next: %s", v.NextStep)
	}
	return b.String()
}

// HealthVerdictLoop is one board_health.verdict_loops row: an in_review
// story whose verdicts keep landing refused (>= verdictLoopThreshold
// since it entered review) — a reviewer refusal loop the strike
// exemption makes strike-free, surfaced here so it is never silent.
type HealthVerdictLoop struct {
	TaskID         string    `json:"task_id"`
	ShortID        string    `json:"short_id"`
	Title          string    `json:"title"`
	ProjectID      string    `json:"project_id"`
	RefusedCount   int       `json:"refused_count"`
	LastTransition string    `json:"last_transition"`
	LastVerdict    string    `json:"last_verdict"`
	Since          time.Time `json:"since"`
}

// verdictLoopThreshold — two consecutive refused verdicts on one review
// round is a loop (one is an ordinary refusal the reviewer can act on).
const verdictLoopThreshold = 2

// healthVerdictLoops fills board_health.verdict_loops. A nil bound widens
// the perimeter (the healthWaiting pattern: the owner surface passes the
// user, the agent surface its workspace).
func (s *Service) healthVerdictLoops(ctx context.Context, userID, workspaceID *string, h *Health) error {
	rows, err := s.q().Query(ctx, `
		SELECT t.id, COALESCE(t.short_id,''), t.title, t.project_id, count(*),
		       (array_agg(COALESCE(be.payload->>'transition','') ORDER BY be.created_at DESC))[1],
		       (array_agg(COALESCE(be.payload->>'verdict','') ORDER BY be.created_at DESC))[1],
		       min(be.created_at)
		FROM tasks t
		JOIN projects p ON p.id = t.project_id
		JOIN board_events be ON be.project_id = t.project_id AND be.item_kind = 'task' AND be.item_id = t.id
		     AND be.action = 'review_verdict' AND (be.payload->>'applied') = 'false'
		     AND be.created_at >= t.stage_entered_at
		WHERE t.stage = 'in_review'
		  AND ($1::text IS NULL OR p.user_id = $1)
		  AND ($2::uuid IS NULL OR p.target_workspace_id = $2)
		GROUP BY t.id, t.short_id, t.title, t.project_id
		HAVING count(*) >= $3
		ORDER BY min(be.created_at), t.id`, userID, workspaceID, verdictLoopThreshold)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var l HealthVerdictLoop
		if err := rows.Scan(&l.TaskID, &l.ShortID, &l.Title, &l.ProjectID, &l.RefusedCount,
			&l.LastTransition, &l.LastVerdict, &l.Since); err != nil {
			return err
		}
		h.VerdictLoops = append(h.VerdictLoops, l)
	}
	return rows.Err()
}
