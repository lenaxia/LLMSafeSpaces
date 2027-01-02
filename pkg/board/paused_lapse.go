// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// paused_lapse.go — PARKING A STORY NEVER COSTS IT A STRIKE OR ITS SESSION
// (tsk-fuzzy-rodeo-pricks, 2027-01-01).
//
// THE INCIDENT: the orchestrator paused tsk-basic-okra-rockets before a
// planned workspace restart (00:12:57 PT). The paused row's lease lapsed
// (pause.go: lease accounting during pause is LAPSE, not freeze), and the
// ladder's paused_lapse reclaim at 00:15:39 ran the ordinary #1813 lapse
// write: failure_count 0→1, a backoff cooldown, implementer_session
// cleared, the worker deposed and its session archived. A manager's park
// was billed to the story as an attempt failure, and the session the
// resume should have continued was gone.
//
// THE FIX — the paused lapse keeps LAPSE (the smaller change: no ladder
// arm learns a new renewal source, no slot is held indefinitely by a
// parked claim, and the #2100-R3 "a paused row takes no arm" rule stays
// intact) but is a NON-STRIKE RELEASE:
//
//   - failure_count, last_attempt_failed, last_failure_at and
//     cooldown_until are untouched (no strike, no backoff);
//   - the claim ends and the row parks in backlog RE-QUEUED: requeued_at
//     stamps (the requeue's attempts-neutral next claim — the pause
//     interrupted an attempt, it did not fail one) and implementer_session
//     keeps the lapsed claim's assignee, so the claim after resume resumes
//     that implementer when its session still exists (the requeue
//     affinity, requeue.go's implementerAffinity);
//   - no depose, no abort, no archive: the HALT directive already stopped
//     the worker at its turn boundary, and the session is exactly what
//     the affinity re-dispatch needs.
//
// The persona (in_review) lapse, the phantom reap, the chain reconcile and
// depose compose the same exemption: a paused row never gains a strike on
// any reclaim arm (spec/tla/FailureAccounting.tla PausedNeverStrikes). The
// phantom reap and the chain reconcile (the restart path) also carry the
// implementer (pausedKeepImplementerSQL). A manual depose deliberately
// still clears the implementer and archives its session — the manager's
// explicit "this claim is dead".
//
// A strike that was recorded anyway (the pre-fix lapse, or any other
// mistaken one) is forgiven by the manager verb below: board_update_story
// {forgiveStrike:{reason}} — failure_count minus one, audited.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	pausedLapseReleases = promauto.NewCounter(prometheus.CounterOpts{
		Name: "board_paused_lapse_releases_total",
		Help: "Paused rows released WITHOUT a strike by any reclaim arm (the paused lease lapse — reason paused_lapse — plus the persona lapse, the phantom reap and the chain reconcile on a paused row, which keep their own reason with paused=true) (tsk-fuzzy-rodeo-pricks).",
	})
	strikesForgiven = promauto.NewCounter(prometheus.CounterOpts{
		Name: "board_strikes_forgiven_total",
		Help: "Strikes a manager forgave via board_update_story forgiveStrike (failure_count minus one, audited as forgive_strike).",
	})
)

// applyPausedLapseTx is the ladder's write for a paused victim whose lease
// expired: the non-strike release described above. ok=false means the
// guarded UPDATE lost a race (converged by a concurrent writer).
func (s *Service) applyPausedLapseTx(ctx context.Context, tx pgx.Tx, sys Actor, v victim) (Event, LeaseEvent, bool, error) {
	var failures int32
	var implementer string
	err := tx.QueryRow(ctx, `
		UPDATE tasks SET stage='backlog', stage_entered_at=now(),
			implementer_session=COALESCE(NULLIF(assignee_session, ''), implementer_session),
			claim_token=NULL, lease_expires_at=NULL, assignee_session=NULL,
			claim_incremented_attempts=false, claim_persona=NULL,
			requeued_at=now(),
			nudge_id=NULL, nudged_at=NULL, last_heartbeat_at=NULL, busy_renews=0, no_advance_renews=0,
			wait_on=NULL, wait_reason=NULL
		WHERE id=$1 AND stage='in_progress' AND (lease_expires_at IS NULL OR lease_expires_at < now())
		RETURNING failure_count, COALESCE(implementer_session, '')`, v.id).Scan(&failures, &implementer)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Event{}, LeaseEvent{}, false, nil
		}
		return Event{}, LeaseEvent{}, false, err
	}
	if err := writeTransition(ctx, txQ{tx}, v.id, StageInProgress, StageBacklog, "", sys); err != nil {
		return Event{}, LeaseEvent{}, false, err
	}
	evt, err := recordEventTx(ctx, tx, v.project, "reconciler:reclaim:"+v.id+":"+v.episode,
		"reclaim", "task", v.id, sys,
		map[string]any{"task_id": v.id, "failure_count": failures,
			"reason":              ReclaimReasonPausedLapse,
			"paused":              true,
			"strike":              false,
			"implementer":         implementer,
			"last_attempt_failed": false,
			"detail":              "the lease lapsed while the story was paused: released without a strike; the story resumes its implementer when it is resumed"})
	if err != nil {
		return Event{}, LeaseEvent{}, false, err
	}
	pausedLapseReleases.Inc()
	slog.InfoContext(ctx, "board: paused story's lease lapsed — released without a strike, implementer kept for resume",
		"task_id", v.id, "short_id", v.shortID, "project_id", v.project,
		"implementer", implementer, "failure_count", failures)
	return evt, LeaseEvent{
		Kind: LeaseEventReclaimed, TaskID: v.id, TaskShortID: v.shortID, ProjectID: v.project,
		Assignee: v.assignee, Reason: ReclaimReasonPausedLapse, FailureCount: failures,
	}, true, nil
}

// requeuedByPausedLapse reports whether the row's LATEST re-queue was a
// paused lapse (a reclaim event with reason paused_lapse) rather than a
// fail-verdict / closed-unmerged requeue. Read pre-mint by the affinity
// claim: a backlog row with requeued_at set carries no later reclaim.
func requeuedByPausedLapse(ctx context.Context, q Queryer, taskID string) (bool, error) {
	var paused bool
	err := q.QueryRow(ctx, `
		SELECT action = 'reclaim' AND COALESCE(payload->>'reason', '') = $2
		FROM board_events
		WHERE item_id = $1 AND item_kind = 'task' AND action IN ('reclaim', 'requeue')
		ORDER BY created_at DESC LIMIT 1`, taskID, ReclaimReasonPausedLapse).Scan(&paused)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return paused, err
}

// redispatchPausedResume re-dispatches the resumed story to the
// implementer whose claim lapsed while it was paused.
func (s *Service) redispatchPausedResume(ctx context.Context, taskID, token, implementer string) {
	s.redispatchTo(ctx, taskID, token, implementer, func(t *Task) string {
		return pausedResumeRedispatchText(t, token)
	})
}

// pausedResumeRedispatchText is the resume turn: no review failed, the
// story was parked and is handed back with a fresh claim token.
func pausedResumeRedispatchText(t *Task, token string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "BOARD RESUME RE-DISPATCH: your task %s was paused, its claim lapsed while paused (no strike), and it has been resumed — it is handed back to you (in_progress).\n", t.ShortID)
	b.WriteString("You are the ORIGINAL implementer — continue where you stopped (re-read the task with board_read if you need its current state).\n\n")
	fmt.Fprintf(&b, "Your FRESH claim token: %s (your prior token is void; this token authorizes your in-flight writes for this task only).\n\n", token)
	if len(t.AcceptanceCriteria) > 0 {
		b.WriteString("Acceptance criteria (all must be met before done, with evidence):\n")
		for _, crit := range t.AcceptanceCriteria {
			mark := " "
			if crit.Met {
				mark = "x"
			}
			fmt.Fprintf(&b, "  [%s] %s\n", mark, crit.Text)
		}
	}
	return b.String()
}

// pausedEffectiveByIDTx reads the row's EFFECTIVE pause (the row, its
// epic, or its project) inside the caller's transaction — the reclaim
// arms' no-strike input, decided under the row lock they write through.
func pausedEffectiveByIDTx(ctx context.Context, tx pgx.Tx, taskID string) (bool, error) {
	var paused bool
	err := tx.QueryRow(ctx, `
		SELECT t.paused OR COALESCE(p.paused, false) OR COALESCE(e.status = 'paused', false)
		FROM tasks t
		LEFT JOIN projects p ON p.id = t.project_id
		LEFT JOIN epics e ON e.id = t.epic_id
		WHERE t.id = $1`, taskID).Scan(&paused)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return paused, err
}

// pausedKeepImplementerSQL carries a paused IMPLEMENTER claim's assignee
// into implementer_session on the reaper arms that clear the claim but
// keep the stage (the phantom reap, the chain reconcile — the restart
// path). Without it the follow-up RC1 paused-lapse release finds both
// columns NULL and the resume spawns fresh although the session lives
// (review r1, tsk-fuzzy-rodeo-pricks). SET expressions read the
// pre-update row, so assignee_session is the claim being cleared. A
// reviewer (persona) claim never overwrites the implementer identity.
func pausedKeepImplementerSQL(paused string) string {
	return `implementer_session=(CASE WHEN ` + paused + `::bool AND stage='in_progress' AND claim_persona IS NULL
		THEN COALESCE(NULLIF(assignee_session, ''), implementer_session) ELSE implementer_session END)`
}

// pausedReclaimReason names a reaper arm's reason with both no-strike
// exemptions: answered wins (verdict_answered), then paused (paused_lapse).
func pausedReclaimReason(answered, paused bool, armReason string) string {
	if paused && !answered {
		return ReclaimReasonPausedLapse
	}
	return reclaimReasonFor(answered, armReason)
}

// countNoStrikeRelease ticks the no-strike release counter that applies.
func countNoStrikeRelease(answered, paused bool) {
	switch {
	case answered:
		verdictAnsweredReleases.Inc()
	case paused:
		pausedLapseReleases.Inc()
	}
}

// deposeUnlessPausedTx is deposeTx for the reaper arms that may take a
// paused claim: a paused holder is NOT deposed — the HALT directive
// already stopped it and its session is what the resume needs.
func (s *Service) deposeUnlessPausedTx(ctx context.Context, tx pgx.Tx, paused bool, project, taskID, episode, assignee, reclaimEventID string) (deposedWorker, Event, bool, error) {
	if paused {
		return deposedWorker{}, Event{}, false, nil
	}
	return s.deposeTx(ctx, tx, project, taskID, episode, assignee, reclaimEventID)
}

// pausedFailureEpisodeCooldownSQL is failureEpisodeCooldownSQL with the
// paused exemption folded in: a paused row's release parks behind no
// backoff (the bool rides $paused, the backoff seconds $n).
func pausedFailureEpisodeCooldownSQL(paused, n string) string {
	return `cooldown_until=(CASE WHEN ` + paused + `::bool THEN cooldown_until WHEN ` + failureEpisodeFirstFailure +
		` THEN now()+make_interval(secs=>` + n + `::float8) ELSE cooldown_until END)`
}

// StrikeForgiveness is board_update_story's forgiveStrike field: forgive
// ONE recorded strike (failure_count minus one) with a mandatory reason.
type StrikeForgiveness struct {
	Reason string `json:"reason"`
}

// StrikeForgiveReasonMax caps the forgiveness reason (bytes).
const StrikeForgiveReasonMax = 1024

// ActionForgiveStrike is the audit action a forgiven strike records.
const ActionForgiveStrike = "forgive_strike"

// forgiveStrike is the manager verb: failure_count minus one (never below
// zero), the failure overlay cleared when the count reaches zero (the
// last_attempt_failed == failure_count > 0 invariant), the strike's
// backoff cooldown released, one forgive_strike audit row naming the
// actor and the reason. The caller has already run the owner/manager
// gates.
func (s *Service) forgiveStrike(ctx context.Context, actor Actor, t *Task, p *Project, in StrikeForgiveness, requestID string) error {
	reason := strings.TrimSpace(in.Reason)
	if reason == "" {
		return &GuardError{Code: GuardInput, Detail: "forgiveStrike.reason is required — say why the strike was wrong (it is audited)"}
	}
	if len(reason) > StrikeForgiveReasonMax {
		return &GuardError{Code: GuardInput, Detail: fmt.Sprintf("forgiveStrike.reason exceeds %d bytes", StrikeForgiveReasonMax)}
	}
	// A claim holder never forgives its own strikes: forgiveness is a
	// manager's judgment about someone else's attempt.
	if actor.SessionID != "" && (actor.SessionID == t.AssigneeSession || actor.SessionID == t.ImplementerSession) {
		return &GuardError{Code: GuardManagerSurface, Detail: "a story's own worker may not forgive its strikes — forgiveness is a manager action"}
	}
	ew := &eventWriter{svc: s, projectID: p.ID, requestID: requestID, action: ActionForgiveStrike, itemKind: "task", itemID: t.ID, actor: actor}
	_, _, err := ew.run(ctx, func(tx pgx.Tx) (map[string]any, error) {
		var after int32
		err := tx.QueryRow(ctx, `
			UPDATE tasks SET failure_count=failure_count - 1,
				last_attempt_failed=(failure_count - 1 > 0),
				last_failure_at=CASE WHEN failure_count - 1 > 0 THEN last_failure_at ELSE NULL END,
				cooldown_until=NULL, updated_at=now()
			WHERE id=$1 AND failure_count > 0
			RETURNING failure_count`, t.ID).Scan(&after)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, &GuardError{Code: GuardInput, Detail: "the story has no recorded strike to forgive (failure_count is 0)"}
		}
		if err != nil {
			return nil, err
		}
		return map[string]any{"task_id": t.ID, "reason": reason,
			"failure_count_before": after + 1, "failure_count_after": after,
			"forgiven_at": time.Now().UTC()}, nil
	})
	if err != nil {
		return err
	}
	strikesForgiven.Inc()
	slog.InfoContext(ctx, "board: strike forgiven",
		"task_id", t.ID, "short_id", t.ShortID, "project_id", p.ID,
		"actor_session", actor.SessionID, "reason", reason)
	return nil
}
