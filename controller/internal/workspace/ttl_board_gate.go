// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// ttl_board_gate.go — the TTL-deletion BOARD GATE (settings audit S2 / F11,
// tsk-gusty-shanty-upholds). workspace.ttlDaysAfterSuspended moves a
// Suspended workspace to Terminating once the TTL elapses, and Terminating
// deletes the PVC: all workspace data. Before this gate that happened with
// no board consult and no Event, so a workspace parked by a board between
// claim cycles (or suspended by max-active eviction) could lose its working
// tree while stories targeting it were still open.
//
// Same source and same fail direction as the idle-suspend veto
// (idle_suspend_veto.go): pending rows ⇒ defer; source failure ⇒ defer
// (absence of evidence never decodes as an empty board — and here the
// outcome being avoided is irreversible data loss); nil client ⇒ the inert
// seam, pre-fix semantics. Only the AUTOMATIC TTL path is gated; an
// explicit owner delete is unaffected.

// deferTTLDeletionForBoardWork reports whether the elapsed TTL deletion
// must be held back (deferred) and whether the in-memory status changed
// (statusChanged — the caller persists only then, so a holding deferral
// does not rewrite status on every requeue). On a defer it records the
// TTLDeletionDeferred condition (and an edge-triggered Event); on proceed
// it strips any stale deferral.
func (r *WorkspaceReconciler) deferTTLDeletionForBoardWork(ctx context.Context, workspace *v1.Workspace) (deferred, statusChanged bool) {
	if r.BoardPendingClient == nil {
		return false, false
	}
	logger := log.FromContext(ctx)

	counts, ok := r.BoardPendingClient.GetBoardPendingWork(ctx, workspace.Name)
	if !ok {
		msg := "TTL deletion deferred: board state unknown (pending-work source unavailable); the workspace volume is kept until the board answers"
		logger.Info("TTL deletion DEFERRED: board state unknown (fail toward defer)", "workspace", workspace.Name)
		return true, r.recordTTLDeletionDeferral(workspace, v1.ReasonIdleSuspendSourceUnavailable, msg)
	}
	if counts.IsZero() {
		return false, clearTTLDeletionDeferral(workspace)
	}

	msg := fmt.Sprintf("TTL deletion deferred by pending board work: %d pending row(s) (%d backlog, %d in_progress, %d in_review, %d failed; %d pending_input) across %d project(s); the workspace volume is kept until they settle",
		counts.Total, counts.Backlog, counts.InProgress, counts.InReview, counts.Failed, counts.PendingInput, counts.Projects)
	logger.Info("TTL deletion DEFERRED: pending board work",
		"workspace", workspace.Name, "pendingTotal", counts.Total, "pendingProjects", counts.Projects)
	return true, r.recordTTLDeletionDeferral(workspace, v1.ReasonIdleSuspendDeferredByBoardWork, msg)
}

// recordTTLDeletionDeferral upserts the condition and emits a Warning Event
// (the volume is past its retention, so this is operator-relevant) —
// edge-triggered: an unchanged deferral rewrites nothing and emits nothing
// (returns false).
func (r *WorkspaceReconciler) recordTTLDeletionDeferral(workspace *v1.Workspace, reason, message string) bool {
	for _, existing := range workspace.Status.Conditions {
		if existing.Type == v1.WorkspaceConditionTTLDeletionDeferred &&
			existing.Status == "True" && existing.Reason == reason && existing.Message == message {
			return false
		}
	}
	workspace.Status.Conditions = upsertWorkspaceCondition(workspace.Status.Conditions, v1.WorkspaceCondition{
		Type:               v1.WorkspaceConditionTTLDeletionDeferred,
		Status:             "True",
		LastTransitionTime: metav1.Now(),
		Reason:             reason,
		Message:            message,
	})
	if r.Recorder != nil {
		r.Recorder.Eventf(workspace, corev1.EventTypeWarning, string(v1.WorkspaceConditionTTLDeletionDeferred), "%s", message)
	}
	return true
}

// clearTTLDeletionDeferral removes the TTLDeletionDeferred condition in
// place; it reports whether anything was removed (so callers that have no
// other status write can skip a no-op update).
func clearTTLDeletionDeferral(workspace *v1.Workspace) bool {
	out := workspace.Status.Conditions[:0]
	removed := false
	for _, c := range workspace.Status.Conditions {
		if c.Type == v1.WorkspaceConditionTTLDeletionDeferred {
			removed = true
			continue
		}
		out = append(out, c)
	}
	if removed {
		workspace.Status.Conditions = out
	}
	return removed
}
