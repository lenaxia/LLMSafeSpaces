// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// pressure_hold.go — the liveness ladder's backpressure interplay
// (2026-12-27): starvation is never read as a wedge.
//
// The incident: three stories whose workers were mid-tool-call on a pod
// pinned at 100% CPU / 98% memory lapsed their leases, took the nudge
// they could not answer in time, and were wedge-failed. Their pod was
// under the very backpressure the guard was reporting.
//
// THE MECHANISM (its own small arm — independent of the sibling wedge
// story's session-activity veto, PR #2554, which it composes with):
//
//  1. The HOLD. While the workspace's DEBOUNCED backpressure state is
//     active (pressure_state.go), a lease-due victim never reaches the
//     ladder: it is renewed in place (freezeLeaseSQL — the suspension
//     freeze's write: one full window, the nudge slot cleared, the busy
//     and no-advance budgets reset — a sentinel positioned while the
//     worker was starved must not anchor a verdict), one audit row per
//     lapse (action pressure_hold), and the S4 Renewed projection with
//     source=backpressure. Bounded by PressureHoldMax per episode (a pod
//     pinned at its limit for half a day must not shelter a genuinely
//     dead worker forever) — past it the ladder runs as before.
//
//  2. The progress-clock FREEZE. The #2043 heartbeat-lapse arm keys on
//     last_progress_at's age past HeartbeatLapseThreshold. The hold
//     alone would leave that clock aging through the episode, so the
//     first post-clear lapse would read a 2h-starved worker as 2h
//     silent. Instead the arm's age EXCLUDES the pressured time:
//     age' = (now − last_progress_at) − pressured overlap since then.
//     The column itself is untouched (the #2043 two-clock discipline —
//     the platform never writes the worker's progress clock); the
//     credit is computed from the tracker's episode history at sweep
//     time. Once the pressure clears the clock ages normally again from
//     where it froze — the freeze is pressure-scoped, never a permanent
//     lease (the TLA+ model's PressureAgingResumes).
//
// For PR #2554: its veto runs AFTER the decision arms on the victims
// that reach the ladder; a held victim never gets there, and a credited
// victim's progressLapsed is already corrected when the arms (and the
// veto) read it. Neither mechanism depends on the other's code.

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// RenewSourceBackpressure is the backpressure hold — the workspace's pod
// is under debounced backpressure, the worker may be starved of CPU or
// memory and unable to answer the ladder in time, so the claim is
// renewed without evaluation (no nudge, no wedge, no attempt burn).
const RenewSourceBackpressure = "backpressure"

// ActionPressureHold is the hold's audit-row action (one per lapse).
const ActionPressureHold = "pressure_hold"

// pressureHoldSnapshot is the sweep's one read of the hold set: every
// workspace whose debounced state is active and whose episode is still
// inside PressureHoldMax.
func (s *Service) pressureHoldSnapshot(now time.Time) map[string]time.Time {
	t := s.pressureState()
	holdMax := s.cfg.pressureHoldMaxOrDefault()
	t.mu.Lock()
	defer t.mu.Unlock()
	var out map[string]time.Time
	for ws, e := range t.ws {
		if !e.active || now.Sub(e.since) >= holdMax {
			continue
		}
		if out == nil {
			out = map[string]time.Time{}
		}
		out[ws] = e.since
	}
	return out
}

// pressureProgressCredit is the progress-clock freeze for ONE victim:
// when the heartbeat-lapse arm says lapsed, re-judge the age with the
// pressured time since last_progress_at excluded. Returns the victim's
// corrected progressLapsed (and whether the credit flipped it). A nil
// progress clock stays lapsed (no evidence of progress is no veto).
func (s *Service) pressureProgressCredit(v victim, now time.Time) (lapsed, credited bool) {
	if !v.progressLapsed || v.lastProgress == nil || v.ws == "" {
		return v.progressLapsed, false
	}
	credit := s.pressureState().credit(v.ws, *v.lastProgress, now)
	if credit <= 0 {
		return true, false
	}
	if now.Sub(*v.lastProgress)-credit < s.cfg.HeartbeatLapseThreshold {
		return false, true
	}
	return true, false
}

// applyPressureHold runs the hold over the sweep's victims inside the
// sweep transaction: held victims are renewed and REMOVED from the set
// (they never reach the ladder); the rest get the progress-clock
// credit. Returns the remaining victims, the audit events, the S4
// projections, and the applied count.
func (s *Service) applyPressureHold(ctx context.Context, tx pgx.Tx, victims []victim, now time.Time) ([]victim, []Event, []LeaseEvent, int, error) {
	var pending []Event
	var out []LeaseEvent
	applied := 0
	held := s.pressureHoldSnapshot(now)
	sys := Actor{Kind: ActorSystem, Surface: SurfaceReconciler}
	for i := len(victims) - 1; i >= 0; i-- {
		v := victims[i]
		since, ok := held[v.ws]
		if !ok {
			continue
		}
		tag, err := tx.Exec(ctx, freezeLeaseSQL, v.id, s.cfg.LeaseDuration.Seconds(), StageInProgress)
		if err != nil {
			return victims, pending, out, applied, err
		}
		if tag.RowsAffected() == 0 {
			continue // raced a concurrent writer: converged by them
		}
		evt, err := recordEventTx(ctx, tx, v.project,
			fmt.Sprintf("reconciler:pressurehold:%s:%s", v.id, v.episode),
			ActionPressureHold, "task", v.id, sys, map[string]any{
				"task_id":      v.id,
				"source":       RenewSourceBackpressure,
				"workspace_id": v.ws,
				"since":        since.UTC().Format(time.RFC3339),
			})
		if err != nil {
			return victims, pending, out, applied, err
		}
		if evt.ID != "" {
			pending = append(pending, evt)
		}
		leaseRenewalsBySource.WithLabelValues(RenewSourceBackpressure).Inc()
		out = append(out, LeaseEvent{
			Kind: LeaseEventRenewed, TaskID: v.id, TaskShortID: v.shortID, ProjectID: v.project,
			Assignee: v.assignee, Source: RenewSourceBackpressure, FailureCount: v.failures,
		})
		applied++
		victims = append(victims[:i], victims[i+1:]...)
	}
	for i := range victims {
		if lapsed, credited := s.pressureProgressCredit(victims[i], now); credited {
			victims[i].progressLapsed = lapsed
			backpressureProgressCredits.Inc()
		}
	}
	return victims, pending, out, applied, nil
}
