// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// user_wait_rewake.go — the standing user-wait's manager-lane re-delivery
// (the 2026-12-20 freeze class): a worker that declares waitOn='user'
// parks its row with the ladder FROZEN (no nudge, no reclaim — the
// pending_input victims-scan predicate is untouched) and asks the human
// a question. The ask's ENTRY wakes the story's subscribers ONCE (the
// pending_input_flag question exception) — and then, for as long as the
// human is absent, the row emits NOTHING: the worker session ends (a
// waiting worker is not a busy-hung one, so the D6 session-hung sweep
// never fires on it), the frozen ladder never nudges, and a manager who
// missed the single entry wake learns nothing — five days of silence,
// live-observed (the row sat in a waitOn:user freeze from 12-20 to
// 12-25 with zero events reaching the manager lane). The notify-only
// defect class again: a question nobody hears is a row nobody acts on.
//
// This leg is the DELIVERY only: each sweep, worker-DECLARED user-waits
// whose wait has stood at least one re-wake window re-record ONE
// user_wait_rewake event per window bucket on the SAME subscription
// surface every story transition uses — the matcher classifies it as
// the question exception (SubEventQuestion, wakeException), so the wake
// fans out to the story's own subscribers AND every containing epic's
// and project's (the manager lane), filter-immune, carrying the story
// identity, the declaring session, the wait's age, and the ask itself
// (the rendered detail line — compose-verbatim, no board read to act).
//
// Deliberately NO state change and NO exit: the ladder stays frozen,
// the claim stays, no attempt burns, the task row is never touched (not
// even updated_at — the wait's age is the delivery's evidence and must
// stay honest; the re-wake writes board_events only). The wait's EXIT
// stays the human's decision — the waitOn:user timeout BOUND is a
// separate story's scope (tsk-swarthy-marsh-slogs); this leg only keeps
// the standing question audible. Coupling-origin parks are out of
// scope: the pendingCoupling owns their lifecycle (their staged reason
// carries its reserved prefix, #2203, and the ask machinery runs its
// own reminder rhythm) — the freeze class that cannot self-heal is the
// worker-DECLARED wait, whose reason may never carry that prefix
// (validateWaitReason refuses it).
//
// The event id is deterministic per (task, claim, window bucket): two
// replicas sweeping inside one window land on the same id (the
// board_events PK dedups them — the SKIP LOCKED multi-replica posture),
// and the next window's sweep gets a fresh id and a fresh wake — a
// standing question re-delivers rather than going silent after the
// first ask.

import (
	"context"
	"fmt"
	"time"
)

// ActionUserWaitRewake is the standing user-wait's re-delivery action
// (the matcher classifies it as the question exception — the ask still
// stands, so the delivered vocabulary stays SubEventQuestion).
const ActionUserWaitRewake = "user_wait_rewake"

// userWaitRewakeWindow bounds the event id's bucket (one re-wake per
// window). It mirrors the D6 session-hung wake's window (30m): a
// persistent freeze re-wakes its subscribers on the same rhythm a
// persistent hang does — the entry wake alone is the silence the
// 2026-12-20 freeze class lived in. Vars for tests.
var (
	userWaitRewakeWindow = 30 * time.Minute
	userWaitRewakeNow    = time.Now
)

// UserWaitRewakeWindow reports the re-wake window (the parity pin
// reads it; the production value must stay session-hung-shaped).
func UserWaitRewakeWindow() time.Duration { return userWaitRewakeWindow }

// userWaitRewakeDetail renders the wake's detail line (the compose
// reads it verbatim — the subscriber learns the wait's age and the ask
// without a board read). The writer owns the wording.
func userWaitRewakeDetail(ageSeconds int64, reason string) string {
	if reason == "" {
		reason = "(no reason given)"
	}
	return fmt.Sprintf("user-wait standing %ds: %s — waiting on a human who has not returned (notify-only — the manager may decide, reassign, or bound the wait)",
		ageSeconds, reason)
}

// userWaitRewakes scans worker-DECLARED user-waits whose wait has stood
// at least one window and re-records the escalation event per row —
// ONE per (task, claim, window bucket), the task row untouched (no
// park, no stage move, no attempt burn, no updated_at bump). Returns
// the count of re-wakes that actually PUBLISHED: a dedup re-record
// (another replica won the bucket) publishes nothing — the lying-log
// class must not re-enter through this seam (the #2380 round-0
// dedup-arm lesson: the counter reports the delivery truth).
func (s *Service) userWaitRewakes(ctx context.Context) (int, error) {
	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// The candidates: frozen worker-origin user-waits past the window.
	// The DECLARED-wait discriminator is the reason: a coupling-staged
	// park's reason is NULL (pre-refresh) or carries the coupling's
	// reserved prefix (#2203 — a declared reason may never carry it),
	// so the predicate below selects ONLY the worker's own declared
	// ask — the class whose ladder freeze cannot self-heal.
	rows, err := tx.Query(ctx, `
		SELECT t.id, t.project_id, COALESCE(t.claim_token::text, ''), t.short_id,
		       COALESCE(t.assignee_session, ''), COALESCE(t.wait_reason, ''),
		       (EXTRACT(EPOCH FROM (now() - t.updated_at)))::bigint
		FROM tasks t
		WHERE t.stage = 'in_progress'
		  AND t.pending_input
		  AND t.pending_origin = 'worker'
		  AND t.wait_on = 'user'
		  AND t.wait_reason IS NOT NULL
		  AND t.wait_reason NOT LIKE $2
		  AND t.updated_at <= now() - ($1 * interval '1 second')
		ORDER BY t.updated_at ASC`,
		int64(userWaitRewakeWindow/time.Second), pendingWaitReasonPrefix+"%")
	if err != nil {
		return 0, err
	}
	type candidate struct {
		id, project, claim, shortID, assignee, reason string
		age                                           int64
	}
	var cands []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.project, &c.claim, &c.shortID, &c.assignee, &c.reason, &c.age); err != nil {
			rows.Close()
			return 0, err
		}
		cands = append(cands, c)
	}
	rows.Close()

	sys := Actor{Kind: ActorSystem, Surface: SurfaceReconciler}
	bucket := userWaitRewakeNow().UTC().UnixNano() / int64(userWaitRewakeWindow)
	var published int
	var evts []Event
	for _, c := range cands {
		evtID := fmt.Sprintf("reconciler:user_wait_rewake:%s:%s:%d", c.id, c.claim, bucket)
		payload := map[string]any{
			"task_id":          c.id,
			"short_id":         c.shortID,
			"session_id":       c.assignee,
			"wait_on":          WaitOnUser,
			"wait_reason":      c.reason,
			"wait_age_seconds": c.age,
			"origin":           "worker",
			"policy":           "notify_only",
			"detail":           userWaitRewakeDetail(c.age, c.reason),
		}
		evt, err := recordEventTx(ctx, tx, c.project, evtID, ActionUserWaitRewake, "task", c.id, sys, payload)
		if err != nil {
			return 0, err
		}
		if evt.ID != "" {
			published++
			evts = append(evts, evt)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	// Post-commit publish (§4.6): only the rows THIS sweep actually
	// recorded — a dedup no-op (evt.ID empty) publishes nothing, and a
	// publish must never ride a row that landed nowhere.
	for _, evt := range evts {
		if s.publisher != nil {
			s.publisher(evt)
		}
	}
	return published, nil
}
