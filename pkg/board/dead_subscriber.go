// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// dead_subscriber.go — the wake's provably-dead verdict releases the
// dead session's event-waits (the #2699 review residual).
//
// THE RESIDUAL. Since #2699 the stale-lease chain check
// (resume_reconcile.go) holds an event-waiting claim while its assignee
// session still exists in the session index, because the board's event
// wake resumes the claim by prompting that session. When the index row
// survives but the harness has lost the session, the wake's POST 404s
// and the wake worker drops the subscriber as provably dead — but the
// claim's wait_on='event' stayed set, so the chain check kept sheltering
// it until EventWaitMax (24h) escalated an owner question. The claim and
// its worker slot sat parked for a day.
//
// THE CHOICE: CLEAR THE WAIT, DO NOT REAP. The wake's dead verdict
// clears the event-wait (wait_on=NULL, audited wait_cleared
// {cleared: subscriber_dead}) in the SAME transaction as the subscriber's
// edge drop, and the next sweep's chain check reaps the claim through
// its ordinary path. The chain check stays the one reap writer (its
// failure accounting, cooldown, LeaseEvent projection and slot-state log
// are unchanged), and clearing is fail-safe: it removes only the hold.
// A session that IS still alive keeps its claim through the chain
// check's own live-process evidence (the live set, a working presence
// row), and a lapsed lease takes the ordinary ladder — never a reap on
// the wake's word alone.
//
// SCOPE: only the dead subscriber's own claims (assignee_session equal
// to the raw id, or a phrase the session index maps to it — tombstoned
// rows included, the phrase identity outlives the delete), only active
// event-waits (wait_on='event', not flagged), only in the record's
// workspace. User-waits are untouched: their exit is the human's.

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// WaitClearedSubscriberDead is the wait_cleared payload's cleared value
// for the wake's dead-subscriber release.
const WaitClearedSubscriberDead = "subscriber_dead"

// DeadSubscriberDrop reports what one dead-subscriber drop changed.
type DeadSubscriberDrop struct {
	EdgesDropped int64
	// WaitsCleared lists the short ids of the claims whose event-wait
	// was released (the chain check reaps them on its next sweep).
	WaitsCleared []string
}

// DropDeadSubscriber executes the wake's provably-dead verdict for one
// subscriber in one transaction: the subscriber's every board edge is
// dropped (design 0076 §8) and every active event-wait held by its
// claims in workspaceID is cleared (audited wait_cleared
// {cleared: subscriber_dead}). Callers MUST only invoke it on a
// provable death (a session-index miss or a harness not-found), never
// on a transient delivery error.
func (s *Service) DropDeadSubscriber(ctx context.Context, workspaceID, subscriber string) (DeadSubscriberDrop, error) {
	var out DeadSubscriberDrop
	subscriber = strings.TrimSpace(subscriber)
	if subscriber == "" {
		return out, nil
	}
	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `DELETE FROM board_subscriptions WHERE subscriber=$1`, subscriber)
	if err != nil {
		return out, err
	}
	out.EdgesDropped = tag.RowsAffected()

	rows, err := tx.Query(ctx, `
		UPDATE tasks t SET wait_on=NULL, wait_reason=NULL, updated_at=now()
		FROM projects p
		WHERE p.id = t.project_id
		  AND p.target_workspace_id::text = $1::text
		  AND t.wait_on = 'event'
		  AND NOT t.pending_input
		  AND t.claim_token IS NOT NULL
		  AND t.stage IN ('in_progress','in_review')
		  AND (lower(t.assignee_session) = lower($2::text)
		       OR lower(t.assignee_session) IN (
		            SELECT lower(si.short_id) FROM session_index si
		            WHERE si.workspace_id = $1::text AND si.session_id = $2::text
		              AND si.short_id IS NOT NULL))
		RETURNING t.id, t.project_id, COALESCE(t.short_id,''), t.claim_token, COALESCE(t.assignee_session,'')`,
		workspaceID, subscriber)
	if err != nil {
		return out, err
	}
	type cleared struct{ id, project, shortID, token, assignee string }
	var hits []cleared
	for rows.Next() {
		var c cleared
		if err := rows.Scan(&c.id, &c.project, &c.shortID, &c.token, &c.assignee); err != nil {
			rows.Close()
			return out, err
		}
		hits = append(hits, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}

	sys := Actor{Kind: ActorSystem, Surface: SurfaceReconciler}
	nanos := time.Now().UnixNano()
	var pending []Event
	for _, c := range hits {
		evt, err := recordEventTx(ctx, tx, c.project,
			fmt.Sprintf("wake:waitcleared:%s:%s:%d", c.id, c.token, nanos), "wait_cleared",
			"task", c.id, sys, map[string]any{
				"task_id":    c.id,
				"cleared":    WaitClearedSubscriberDead,
				"subscriber": subscriber,
				"assignee":   c.assignee,
			})
		if err != nil {
			return out, err
		}
		if evt.ID != "" {
			pending = append(pending, evt)
		}
		out.WaitsCleared = append(out.WaitsCleared, c.shortID)
	}
	if err := s.commitPublishing(ctx, tx, pending...); err != nil {
		return DeadSubscriberDrop{}, err
	}
	return out, nil
}
