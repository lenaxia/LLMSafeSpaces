// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// event_wait_hold.go — the liveness ladder's typed event-wait hold
// (2026-12-27): a worker that declared what it is waiting on is not a
// stuck worker.
//
// THE INCIDENT. tsk-suave-textile-paints pushed 4772863c2, declared
// board_wait{waitOn:'event', condition:'ci_green(2579)'} exactly as the
// worker protocol asks, and CI sat with 13 checks pending in a saturated
// runner queue. The reconciler raised stuck_turn twice ("tool activity
// but no board advance for … (the 4h0m0s advance-lapse bound)"), each
// one freezing the row and paging the owner. tsk-scenic-whistle-mines
// took the same escalation while it waited on merges.
//
// THE ROOT CAUSE. An event-wait was a FULL ladder citizen by design
// (wait.go's header: "The ladder does NOT freeze an event-wait (§3:
// event-waits are full ladder citizens)"):
//
//   - the victims scan (reconciler.go, rc1Reclaims) excludes only
//     pending_input rows — an event-wait keeps pending_input=false, so
//     every lease lapse of a waiting row entered the ladder;
//   - the scan's progressLapsed (last_progress_at older than
//     HeartbeatLapseThreshold) kept aging through the wait — the wait
//     declaration writes wait_on/wait_reason, never the progress clock,
//     and nothing in the scan consulted wait_on;
//   - on the v3 graph (ladder_v3.go decideV3) the lapse nudged, the
//     worker's tool activity answered the sentinel, and the F4 rule
//     routed the advance-lapsed tool answer to stuck_turn
//     (composeStuckTurnWaitReason — the incident's reason verbatim);
//   - on the v2 graph the same lapse drove the nudge → wedge verdict,
//     which #2554's session-activity veto (session_activity.go
//     vetoWedgeOnSessionActivity) deferred until busy_renews hit
//     boardBusyRenewCap and then escalated stuck_turn.
//
// THE FIX. Before the ladder (after the suspension / channel-down
// freezes and the backpressure hold), a lease-due victim with an ACTIVE
// event-wait is renewed in place (freezeLeaseSQL: one lease window, the
// nudge slot cleared, the busy/no-advance budgets reset — a sentinel
// positioned before the declaration must not anchor a verdict), one
// audit row per lapse (event_wait_hold), the S4 Renewed projection with
// source=event_wait. It never reaches the heartbeat-lapse arm, the
// sentinel, the wedge verdict, the #2554 veto, or the stuck_turn arms.
//
// THE BOUND. The condition grammar (wait.go parseWaitCondition) carries
// no deadline, so EventWaitMax (default 24h) IS the deadline: the
// wait's age keys on its wait_declared audit row (minted in the same
// transaction as the wait_on write; the scan judges the age in its own
// now() clock domain). Past the bound — or when the declaration row is
// missing (aged out: an unmeasurable wait is never an unbounded one) —
// the next lease-due sweep escalates the OWNER QUESTION:
// pending_input=true, pending_origin=stuck_turn, wait_on='user', a
// "wait expired" reason naming the declared prose, the condition and
// the bound; the claim HELD (never a wedge, never a re-pool, never a
// strike). Audited as wait_expired_escalation + wait_cleared
// {cleared:wait_expired} (the broker's orphan-clean trail).
//
// WHAT THE HOLD DOES NOT SHELTER. Paused and identity-less rows keep
// their ladderLapseReason path (the pause's documented lapse
// accounting). The two live-lease reapers outside the ladder consult
// the wait themselves:
//
//   - the resume reconcile (resume_reconcile.go, 2026-12-29) holds an
//     event-waiting claim while its assignee session still exists in
//     the session index (an event-waiter has no running process by
//     design, live or after a pod refresh, and the event wake resumes it
//     by prompting the session);
//   - both it and the phantom reap (phantom_reap.go, 2026-12-30) hold a
//     claim whose event-wait is ACTIVE — declared, with its
//     wait_declared row younger than EventWaitMax (activeEventWaitSQL) —
//     even when the session no longer resolves. The 2026-12-30 chain: a
//     reviewer idled on CI past the #1966 retainer's 1h grace, the
//     retainer deleted its session and the session_index row with it,
//     and the phantom reap struck the live claim.
//
// An event-waiter whose session is gone is therefore released by the
// first of: the wake's provably-dead verdict when the awaited event
// fires (a session_index miss or a harness not-found clears the wait —
// dead_subscriber.go, wait_cleared {cleared: subscriber_dead}), or the
// wait aging past EventWaitMax; the next sweep's reapers then take it.
// An undeclared or unmeasurable wait (no wait_declared row) is never
// active. The wait's exits are unchanged: any worker-anchored advance
// clears it (stage.go), and the next lapse after a clear takes the
// ordinary ladder.
//
// COMPOSITION WITH THE #2573 PRESSURE HOLD (pressure_hold.go). The
// pressure hold runs first: a pressured victim is renewed there and
// never reaches this arm (both are renew-in-place, so the order only
// decides which audit row names the hold — backpressure wins, it is the
// stronger platform fact). The pressure arm's progress-clock credit is
// irrelevant to a held event-wait (it never reaches the arms that read
// progressLapsed). The wait bound is wall-clock and is NOT credited for
// pressured time: an expiry that falls inside a pressure episode simply
// escalates on the first unpressured lease-due sweep.

import (
	"context"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// EventWaitMaxDefault is the event-wait hold's bound (EngineConfig.
// EventWaitMax <= 0). 24h: a saturated CI queue or a human-paced merge
// queue routinely takes hours (the incident's wait was past 4h); a
// wait older than a day is no longer a wait the platform should hold
// silently — it is an owner question.
const EventWaitMaxDefault = 24 * time.Hour

// RenewSourceEventWait is the hold's renewal source: the holder
// declared a typed event-wait and it is still inside its bound.
const RenewSourceEventWait = "event_wait"

// ActionEventWaitHold is the hold's audit-row action (one per lapse).
const ActionEventWaitHold = "event_wait_hold"

// ActionWaitExpiredEscalation is the bound's terminus audit action.
const ActionWaitExpiredEscalation = "wait_expired_escalation"

// EventWaitHoldsMetricName — event-wait hold outcomes (held|expired).
const EventWaitHoldsMetricName = "board_event_wait_holds_total"

var eventWaitHolds = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: EventWaitHoldsMetricName,
	Help: "Lease-due victims carrying a typed event-wait (board_wait waitOn=event), by outcome: held (inside EventWaitMax — renewed in place, never laddered: no lapse, no sentinel, no wedge, no stuck_turn) or expired (past EventWaitMax — escalated to the owner question, claim held).",
}, []string{"outcome"})

// activeEventWaitSQL is the live-lease reapers' event-wait predicate over
// the tasks row reference task (an alias, or "tasks" inside an UPDATE):
// the row carries a typed event-wait AND its declaration's audit row
// (wait_declared, minted in the same transaction as the wait_on write)
// is younger than the bound bound by the float8 seconds placeholder
// boundParam — the ladder scan's clock and bound (reconciler.go), judged
// in the caller's now(). A missing declaration row is never active (an
// unmeasurable wait is never an unbounded one).
func activeEventWaitSQL(task, boundParam string) string {
	return `(` + task + `.wait_on IS NOT DISTINCT FROM 'event' AND EXISTS (
			SELECT 1 FROM board_events be
			WHERE be.project_id = ` + task + `.project_id AND be.item_kind = 'task'
			  AND be.item_id = ` + task + `.id AND be.action = 'wait_declared'
			  AND be.created_at > now() - make_interval(secs=>` + boundParam + `::float8)))`
}

func (c EngineConfig) eventWaitMaxOrDefault() time.Duration {
	if c.EventWaitMax <= 0 {
		return EventWaitMaxDefault
	}
	return c.EventWaitMax
}

// composeEventWaitExpiredReason dresses the bound's escalation: what the
// worker said it waited on, for how long, and the bound it outlived.
// Never the coupling's reserved prefix (pendingWaitReasonPrefix).
func composeEventWaitExpiredReason(declared, condition string, age *time.Duration, bound time.Duration) string {
	what := clipRunes(declared, maxExpiredDeclaredBytes)
	if what == "" {
		what = "an event"
	}
	if condition != "" {
		what += " [" + condition + "]"
	}
	since := "for an unmeasured time (the wait_declared record is gone)"
	if age != nil {
		since = "for " + nonNeg(*age).String()
	}
	return "wait expired: the worker declared an event-wait on " + what + " " + since +
		", past the " + bound.String() + " max-wait bound — decide (re-declare the wait, nudge, or release the claim)"
}

// maxExpiredDeclaredBytes caps the declared prose quoted in the expiry
// reason (the composed dress stays well under MaxWaitReasonBytes).
const maxExpiredDeclaredBytes = 240

// clipRunes cuts s to at most max bytes on a rune boundary, marking the
// cut with an ellipsis.
func clipRunes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// applyEventWaitHold runs the hold over the sweep's victims inside the
// sweep transaction: active-wait victims are renewed and REMOVED from
// the set; expired-wait victims are escalated and REMOVED; the rest
// pass through untouched. Returns the remaining victims, the audit
// events (published post-commit), the S4 projections, and the applied
// count.
func (s *Service) applyEventWaitHold(ctx context.Context, tx pgx.Tx, victims []victim) ([]victim, []Event, []LeaseEvent, int, error) {
	var pending []Event
	var out []LeaseEvent
	applied := 0
	bound := s.cfg.eventWaitMaxOrDefault()
	sys := Actor{Kind: ActorSystem, Surface: SurfaceReconciler}
	for i := len(victims) - 1; i >= 0; i-- {
		v := victims[i]
		if !v.eventWait || ladderLapseReason(v) != "" {
			continue
		}
		var since string
		var age *time.Duration
		if v.waitSince != nil {
			since = v.waitSince.UTC().Format(time.RFC3339)
			d := time.Since(*v.waitSince)
			age = &d
		}
		if !v.waitExpired {
			tag, err := tx.Exec(ctx, freezeLeaseSQL, v.id, s.cfg.LeaseDuration.Seconds(), StageInProgress)
			if err != nil {
				return victims, pending, out, applied, err
			}
			if tag.RowsAffected() == 0 {
				continue // raced a concurrent writer: converged by them
			}
			evt, err := recordEventTx(ctx, tx, v.project,
				fmt.Sprintf("reconciler:eventwaithold:%s:%s", v.id, v.episode),
				ActionEventWaitHold, "task", v.id, sys, map[string]any{
					"task_id":     v.id,
					"source":      RenewSourceEventWait,
					"condition":   v.waitCondition,
					"wait_reason": v.waitReason,
					"since":       since,
					"max_wait":    bound.String(),
				})
			if err != nil {
				return victims, pending, out, applied, err
			}
			if evt.ID != "" {
				pending = append(pending, evt)
			}
			eventWaitHolds.WithLabelValues("held").Inc()
			leaseRenewalsBySource.WithLabelValues(RenewSourceEventWait).Inc()
			out = append(out, LeaseEvent{
				Kind: LeaseEventRenewed, TaskID: v.id, TaskShortID: v.shortID, ProjectID: v.project,
				Assignee: v.assignee, Source: RenewSourceEventWait, FailureCount: v.failures,
			})
			applied++
			victims = append(victims[:i], victims[i+1:]...)
			continue
		}
		// Past the bound: the owner question (the claim HELD). The
		// wait_on='event' guard keeps the write honest against a
		// concurrent advance (which clears the wait) or conversion.
		reason := composeEventWaitExpiredReason(v.waitReason, v.waitCondition, age, bound)
		tag, err := tx.Exec(ctx, `
			UPDATE tasks SET pending_input=true, pending_origin=$2, wait_on='user', wait_reason=$3,
				updated_at=now()
			WHERE id=$1 AND stage='in_progress' AND NOT pending_input AND wait_on='event'`,
			v.id, PendingOriginStuckTurn, reason)
		if err != nil {
			return victims, pending, out, applied, err
		}
		if tag.RowsAffected() == 0 {
			continue // raced: converged by the superseding writer
		}
		if _, err := recordEventTx(ctx, tx, v.project,
			fmt.Sprintf("reconciler:waitcleared:%s:%s", v.id, v.episode), "wait_cleared",
			"task", v.id, sys, map[string]any{"task_id": v.id, "cleared": "wait_expired"}); err != nil {
			return victims, pending, out, applied, err
		}
		evt, err := recordEventTx(ctx, tx, v.project,
			fmt.Sprintf("reconciler:waitexpired:%s:%s", v.id, v.episode),
			ActionWaitExpiredEscalation, "task", v.id, sys, map[string]any{
				"task_id":     v.id,
				"origin":      PendingOriginStuckTurn,
				"wait_reason": reason,
				"condition":   v.waitCondition,
				"since":       since,
				"max_wait":    bound.String(),
			})
		if err != nil {
			return victims, pending, out, applied, err
		}
		if evt.ID != "" {
			pending = append(pending, evt)
		}
		eventWaitHolds.WithLabelValues("expired").Inc()
		ladderV3Escalations.WithLabelValues(PendingOriginStuckTurn).Inc()
		applied++
		victims = append(victims[:i], victims[i+1:]...)
	}
	return victims, pending, out, applied, nil
}
