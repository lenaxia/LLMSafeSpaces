// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// idle_suspend_veto.go — the idle-suspend BOARD VETO (tsk-fuzzy-whistle-recants;
// 2026-12-15 incident, workspace b7e9c337). The automatic idle-suspend
// heuristic counted live sessions and live leases and suspended a workspace
// holding six pending board stories, because the rows sat between claim
// cycles — zero busy workers, zero live leases is the NORMAL inter-turn
// state, not idleness. The suspend deleted the pod and burned every
// worker's claim.
//
// The veto (owner-approved deliverable): before the automatic idle path
// fires, it consults the board through BoardPendingClient. Pending
// non-terminal rows (backlog / in_progress / in_review / failed — ANY
// project targeting the workspace) VETO the suspend: the idle timer defers
// while work is pending. The veto is LOUD — one structured log line, a
// Workspace CRD condition, and a Kubernetes Event, all carrying the
// pending-work counts (the observable why-not-suspended surface).
//
// Deliberate boundaries:
//
//   - The veto guards the AUTOMATIC path ONLY. Spec.Suspend=true (an
//     explicit owner suspend) is honored in handleActive BEFORE the idle
//     branch ever runs — the owner decides; the board never overrides an
//     owner instruction. Same for org-level suspension (applyOrgSuspension)
//     and the spec-timeout/recycle paths: they are not the idle heuristic.
//   - Source failure FAILS TOWARD DEFER (do not suspend): a suspension
//     with pending work burns claims (the incident); a kept-alive idle pod
//     costs one reconcile cycle. Absence of evidence never decodes as an
//     empty board. The org-status client's fail-open precedent (D20) points
//     the same direction — an unwarranted suspension is the disruptive
//     outcome.
//   - A nil BoardPendingClient is the inert seam: today's pre-fix
//     semantics, unchanged (feature off ⇒ no veto, no consult).
//
// The Born-red pin this file exists to satisfy: pending rows + no live
// sessions at the idle threshold ⇒ NOT suspended (with the counts visible);
// an empty board at the same threshold ⇒ suspended, exactly as before.

// deferIdleSuspendForBoardWork is the idle branch's veto consult. It returns
// true when the suspend must be deferred (pending work, or an authoritative
// answer was unavailable), false when the automatic suspend may proceed
// (board authoritative-empty, or the client is unwired).
func (r *WorkspaceReconciler) deferIdleSuspendForBoardWork(ctx context.Context, workspace *v1.Workspace, idle, timeout time.Duration) bool {
	logger := log.FromContext(ctx)

	// Inert seam: feature off ⇒ pre-fix semantics (the existing suite's
	// contract — an unwired client must not change any decision).
	if r.BoardPendingClient == nil {
		return false
	}

	counts, ok := r.BoardPendingClient.GetBoardPendingWork(ctx, workspace.Name)
	if !ok {
		// Source failure: defer, loudly. No counts exist to report — say
		// WHY the answer is missing instead (the observable degradation).
		msg := "board state unknown: pending-work source unavailable"
		logger.Info("Idle-suspend deferred: board state unknown (fail toward defer)",
			"workspace", workspace.Name, "idle", idle.String(), "timeout", timeout.String(), "reason", msg)
		r.recordIdleSuspendDeferral(workspace, nil, v1.ReasonIdleSuspendSourceUnavailable, msg)
		return true
	}

	if counts.IsZero() {
		// Authoritative empty board: the automatic suspend proceeds exactly
		// as before (the born-red pin's control arm). Strip any lingering
		// deferral condition in the SAME status write the suspend path
		// performs, so a stale "deferred" surface cannot outlive the
		// suspend it once deferred.
		clearIdleSuspendDeferral(workspace)
		return false
	}

	// THE VETO: pending work ⇒ not idle. The deferral is loud — the log,
	// condition, and event all carry the counts (the why-not-suspended
	// surface).
	msg := fmt.Sprintf("idle-suspend deferred by pending board work: %d pending row(s) (%d backlog, %d in_progress, %d in_review, %d failed; %d pending_input) across %d project(s)",
		counts.Total, counts.Backlog, counts.InProgress, counts.InReview, counts.Failed, counts.PendingInput, counts.Projects)
	logger.Info("Idle-suspend DEFERRED: pending board work vetoes the idle-suspend",
		"workspace", workspace.Name,
		"idle", idle.String(),
		"timeout", timeout.String(),
		"pendingTotal", counts.Total,
		"pendingBacklog", counts.Backlog,
		"pendingInProgress", counts.InProgress,
		"pendingInReview", counts.InReview,
		"pendingFailed", counts.Failed,
		"pendingInput", counts.PendingInput,
		"pendingProjects", counts.Projects)
	r.recordIdleSuspendDeferral(workspace, counts, v1.ReasonIdleSuspendDeferredByBoardWork, msg)
	return true
}

// recordIdleSuspendDeferral surfaces the deferral on the Workspace CRD
// (status condition) and the event stream. Both are EDGE-TRIGGERED: a
// requeue-cadence re-veto with identical counts rewrites nothing and emits
// nothing (no per-15s event flood); the counts changing (work granted,
// settled, failed) re-surfaces immediately with the new numbers.
func (r *WorkspaceReconciler) recordIdleSuspendDeferral(workspace *v1.Workspace, counts *BoardPendingWork, reason, message string) {
	for _, existing := range workspace.Status.Conditions {
		if existing.Type == v1.WorkspaceConditionIdleSuspendDeferred &&
			existing.Status == "True" && existing.Reason == reason && existing.Message == message {
			return // unchanged deferral — no write, no event churn
		}
	}

	now := metav1.Now()
	workspace.Status.Conditions = upsertWorkspaceCondition(workspace.Status.Conditions, v1.WorkspaceCondition{
		Type:               v1.WorkspaceConditionIdleSuspendDeferred,
		Status:             "True",
		LastTransitionTime: now,
		Reason:             reason,
		Message:            message,
	})
	if r.Recorder != nil {
		r.Recorder.Eventf(workspace, corev1.EventTypeNormal, string(v1.WorkspaceConditionIdleSuspendDeferred),
			"%s", message)
	}
}

// clearIdleSuspendDeferral removes the IdleSuspendDeferred condition so it
// cannot outlive the suspend it deferred (the suspend proceeds; a True
// "deferred" condition on a Suspending/Suspended workspace would read as
// though the suspend were still pending). In-place on the status object the
// caller writes back — no extra API round trip.
func clearIdleSuspendDeferral(workspace *v1.Workspace) {
	out := workspace.Status.Conditions[:0]
	removed := false
	for _, c := range workspace.Status.Conditions {
		if c.Type == v1.WorkspaceConditionIdleSuspendDeferred {
			removed = true
			continue
		}
		out = append(out, c)
	}
	if removed {
		workspace.Status.Conditions = out
	}
}

// upsertWorkspaceCondition replaces a condition of the same type or appends
// one (order-preserving; the plain-slice conditions contract of
// WorkspaceStatus.Conditions — no controller-runtime helper here, matching
// the existing hand-rolled writers).
func upsertWorkspaceCondition(conditions []v1.WorkspaceCondition, next v1.WorkspaceCondition) []v1.WorkspaceCondition {
	for i := range conditions {
		if conditions[i].Type == next.Type {
			conditions[i] = next
			return conditions
		}
	}
	return append(conditions, next)
}
