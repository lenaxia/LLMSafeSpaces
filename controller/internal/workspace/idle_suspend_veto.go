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

// idle_suspend_veto.go — the automatic idle-suspend decision and its
// deferrals.
//
// Board veto (tsk-fuzzy-whistle-recants; 2026-12-15 incident, workspace
// b7e9c337): the idle heuristic suspended a workspace holding six pending
// board stories, because the rows sat between claim cycles — zero busy
// workers, zero live leases is the NORMAL inter-turn state, not idleness.
// The suspend deleted the pod and burned every worker's claim. Before the
// automatic idle path fires it consults the board through
// BoardPendingClient; pending rows (claimable backlog, in_progress, live
// reviewer claims in active, unpaused projects — pkg/board/pending_counts.go)
// defer the suspend.
//
// Settings audit S3 (F4, F5) adds two rules:
//
//   - A busy agent session is work in flight. The controller's statusz
//     mirror (Status.Sessions) reporting any busy session defers the
//     suspend, so a turn longer than the idle timeout (human, board worker,
//     workflow, trigger) is not killed mid-turn. The mirror is trusted only
//     while the statusz poll is succeeding (StatuszConsecutiveFailures == 0):
//     a frozen mirror is not evidence of a running turn.
//   - Every deferral is bounded. The deferral start is the
//     IdleSuspendDeferred condition's LastTransitionTime, which is kept while
//     the condition stays True (a cause change does not reset it) and
//     cleared when activity resumes. A deferral older than
//     IdleSuspendMaxDeferral suspends anyway, loudly; the board resumes the
//     workspace through EnsureActive when it next dispatches.
//
// Deliberate boundaries:
//
//   - The deferrals guard the AUTOMATIC path ONLY. Spec.Suspend=true (an
//     explicit owner suspend) is honored in handleActive BEFORE the idle
//     branch ever runs. Same for org-level suspension (applyOrgSuspension)
//     and the spec-timeout/recycle paths: they are not the idle heuristic.
//   - Board source failure FAILS TOWARD DEFER (do not suspend), bounded by
//     the max-age: a suspension with pending work burns claims; a kept-alive
//     idle pod costs one reconcile cycle.
//   - A nil BoardPendingClient is the inert seam: no board consult.
//
// Agent-side activity (tsk-visioned-toybox-restricts; 2026-12-29 incident,
// workspace 091fa3f6 suspended mid-release while the orchestrator merged
// and tagged on a parked board — the annotation clock sees only the
// user-proxy path). The board consult also answers:
//
//   - the newest agent activity: agentd-published session frames (assistant
//     output and MCP/tool calls, every session including the orchestrator)
//     and live-claim heartbeats/progress. Activity younger than the idle
//     timeout HOLDS the workspace as not idle — a clock reset, not a
//     deferral, so no max-age applies and an active orchestrator can run
//     for days. The timeout is the bound: an abandoned workspace stops
//     producing frames and suspends one timeout later.
//   - claims and declared waits held on the workspace in any pause state
//     (the pending counts exclude paused rows): a deferral
//     (BoardClaimsHeld), bounded by the max-age.
//
// The API also refreshes the last-activity-at annotation on the pod's
// board/workflow tool calls (/internal/v1/automation, minus agentd's
// periodic telemetry), so tool activity counts even without the presence
// publisher.

// defaultIdleSuspendMaxDeferral is the deferral ceiling when
// IdleSuspendMaxDeferral is unset (--idle-suspend-max-deferral default).
const defaultIdleSuspendMaxDeferral = 24 * time.Hour

// idleClockStart is the instant the idle timer counts from: the
// last-activity-at annotation (or the deprecated status field), else the
// workspace's creationTimestamp — a workspace that never received proxied
// traffic (API/MCP/board-only) ages out instead of running forever. Nil only
// when neither is known.
func idleClockStart(workspace *v1.Workspace) *metav1.Time {
	if last := v1.GetLastActivityAt(workspace); last != nil {
		return last
	}
	if !workspace.CreationTimestamp.IsZero() {
		created := workspace.CreationTimestamp
		return &created
	}
	return nil
}

// busyAgentSessions counts the sessions the statusz mirror reports busy,
// or 0 when the mirror is not trustworthy (the last statusz poll failed, so
// Status.Sessions is frozen at its last value).
func busyAgentSessions(workspace *v1.Workspace) int {
	if workspace.Status.StatuszConsecutiveFailures > 0 {
		return 0
	}
	busy := 0
	for _, s := range workspace.Status.Sessions {
		if s.Status == agentSessionStatusBusy {
			busy++
		}
	}
	return busy
}

// agentSessionStatusBusy is the AgentSessionStatus.Status value agentd
// reports for a session with a turn in flight.
const agentSessionStatusBusy = "busy"

func (r *WorkspaceReconciler) idleSuspendMaxDeferral() time.Duration {
	if r.IdleSuspendMaxDeferral > 0 {
		return r.IdleSuspendMaxDeferral
	}
	return defaultIdleSuspendMaxDeferral
}

// idleSuspendDeferral is why the automatic idle-suspend should wait.
// activity marks the agent-activity hold: not a deferral (no condition,
// no max-age) but evidence the workspace is not idle at all.
type idleSuspendDeferral struct {
	reason   string
	message  string
	activity bool
}

// deferIdleSuspend is the idle branch's consult once the timeout has
// passed. It returns true when the suspend must be deferred, false when
// it may proceed (nothing defers it, or the deferral outlived the max-age).
func (r *WorkspaceReconciler) deferIdleSuspend(ctx context.Context, workspace *v1.Workspace, idle, timeout time.Duration) bool {
	logger := log.FromContext(ctx)

	cause := r.idleSuspendDeferralCause(ctx, workspace, idle, timeout)
	if cause == nil {
		clearIdleSuspendDeferral(workspace)
		return false
	}
	if cause.activity {
		// Recent agent activity resets the idle clock: the workspace is
		// active, so no deferral is open and none ages toward the max-age.
		clearIdleSuspendDeferral(workspace)
		logger.V(1).Info("Idle-suspend held: agent activity inside the idle timeout",
			"workspace", workspace.Name, "idle", idle.String(), "timeout", timeout.String(), "detail", cause.message)
		return true
	}

	if since := idleSuspendDeferredSince(workspace); since != nil {
		maxAge := r.idleSuspendMaxDeferral()
		if age := time.Since(since.Time); age > maxAge {
			msg := fmt.Sprintf("idle-suspend deferral exceeded max-age %s (deferred since %s); suspending anyway. Last cause: %s",
				maxAge, since.UTC().Format(time.RFC3339), cause.message)
			logger.Info("Idle-suspend deferral expired; suspending",
				"workspace", workspace.Name, "idle", idle.String(), "timeout", timeout.String(),
				"deferredFor", age.String(), "maxDeferral", maxAge.String(), "reason", cause.reason)
			if r.Recorder != nil {
				r.Recorder.Eventf(workspace, corev1.EventTypeNormal, eventReasonIdleSuspendDeferralExpired, "%s", msg)
			}
			clearIdleSuspendDeferral(workspace)
			return false
		}
	}

	r.recordIdleSuspendDeferral(workspace, cause.reason, cause.message)
	return true
}

// eventReasonIdleSuspendDeferralExpired is the Event reason emitted when a
// deferral outlives the max-age and the suspend proceeds.
const eventReasonIdleSuspendDeferralExpired = "IdleSuspendDeferralExpired"

// recentAgentActivity returns the board answer's newest agent activity
// when it is younger than the idle timeout, else nil. The timeout IS the
// bound: an abandoned workspace stops producing frames and heartbeats and
// ages out on the same clock as one with no proxied traffic.
func recentAgentActivity(counts *BoardPendingWork, timeout time.Duration) *time.Time {
	if counts == nil || counts.Activity == nil || counts.Activity.LastActivityAt == nil {
		return nil
	}
	at := counts.Activity.LastActivityAt
	if time.Since(*at) > timeout {
		return nil
	}
	return at
}

func formatOptionalTime(t *time.Time) string {
	if t == nil {
		return "none"
	}
	return t.UTC().Format(time.RFC3339)
}

// idleSuspendDeferralCause returns the first reason the suspend should
// wait, or nil when nothing defers it. Order: recent agent activity (a
// hold, not a deferral), a busy session, then the board's answer —
// source unavailable, pending work, then claims/waits held in any pause
// state.
func (r *WorkspaceReconciler) idleSuspendDeferralCause(ctx context.Context, workspace *v1.Workspace, idle, timeout time.Duration) *idleSuspendDeferral {
	logger := log.FromContext(ctx)

	var counts *BoardPendingWork
	ok := false
	if r.BoardPendingClient != nil {
		counts, ok = r.BoardPendingClient.GetBoardPendingWork(ctx, workspace.Name)
	}
	if ok {
		if at := recentAgentActivity(counts, timeout); at != nil {
			a := counts.Activity
			return &idleSuspendDeferral{activity: true, message: fmt.Sprintf(
				"agent activity at %s (session frame %s, claim heartbeat/progress %s) is inside the idle timeout %s",
				formatOptionalTime(at), formatOptionalTime(a.LastSessionFrameAt), formatOptionalTime(a.LastClaimActivityAt), timeout)}
		}
	}

	if busy := busyAgentSessions(workspace); busy > 0 {
		msg := fmt.Sprintf("idle-suspend deferred: %d agent session(s) busy", busy)
		logger.Info("Idle-suspend DEFERRED: agent session busy",
			"workspace", workspace.Name, "idle", idle.String(), "timeout", timeout.String(), "busySessions", busy)
		return &idleSuspendDeferral{reason: v1.ReasonIdleSuspendDeferredBySessionBusy, message: msg}
	}

	if r.BoardPendingClient == nil {
		return nil
	}

	if !ok {
		msg := "board state unknown: pending-work source unavailable"
		logger.Info("Idle-suspend deferred: board state unknown (fail toward defer)",
			"workspace", workspace.Name, "idle", idle.String(), "timeout", timeout.String(), "reason", msg)
		return &idleSuspendDeferral{reason: v1.ReasonIdleSuspendSourceUnavailable, message: msg}
	}
	if counts.IsZero() {
		return boardClaimDeferral(ctx, workspace, counts, idle, timeout)
	}

	msg := fmt.Sprintf("idle-suspend deferred by pending board work: %d pending row(s) (%d backlog, %d in_progress, %d review claim(s); %d pending_input) across %d project(s)",
		counts.Total, counts.Backlog, counts.InProgress, counts.ReviewClaims, counts.PendingInput, counts.Projects)
	logger.Info("Idle-suspend DEFERRED: pending board work vetoes the idle-suspend",
		"workspace", workspace.Name,
		"idle", idle.String(),
		"timeout", timeout.String(),
		"pendingTotal", counts.Total,
		"pendingBacklog", counts.Backlog,
		"pendingInProgress", counts.InProgress,
		"pendingReviewClaims", counts.ReviewClaims,
		"pendingInput", counts.PendingInput,
		"pendingProjects", counts.Projects)
	return &idleSuspendDeferral{reason: v1.ReasonIdleSuspendDeferredByBoardWork, message: msg}
}

// boardClaimDeferral defers for claims and declared waits the board holds
// on the workspace outside the pending-work counts (a paused or parked
// board: the counts exclude paused rows). Bounded by the deferral max-age
// like every other deferral.
func boardClaimDeferral(ctx context.Context, workspace *v1.Workspace, counts *BoardPendingWork, idle, timeout time.Duration) *idleSuspendDeferral {
	if counts == nil || counts.Activity == nil {
		return nil
	}
	a := counts.Activity
	if a.LiveClaims == 0 && a.DeclaredWaits == 0 {
		return nil
	}
	msg := fmt.Sprintf("idle-suspend deferred by board claims: %d live claim(s), %d declared wait(s) held on the workspace (paused rows included)",
		a.LiveClaims, a.DeclaredWaits)
	log.FromContext(ctx).Info("Idle-suspend DEFERRED: board claims held on the workspace",
		"workspace", workspace.Name, "idle", idle.String(), "timeout", timeout.String(),
		"liveClaims", a.LiveClaims, "declaredWaits", a.DeclaredWaits)
	return &idleSuspendDeferral{reason: v1.ReasonIdleSuspendDeferredByBoardClaims, message: msg}
}

// idleSuspendDeferredSince is the start of the current deferral, or nil
// when the suspend is not currently deferred.
func idleSuspendDeferredSince(workspace *v1.Workspace) *metav1.Time {
	for i := range workspace.Status.Conditions {
		c := &workspace.Status.Conditions[i]
		if c.Type == v1.WorkspaceConditionIdleSuspendDeferred && c.Status == "True" {
			return &c.LastTransitionTime
		}
	}
	return nil
}

// recordIdleSuspendDeferral surfaces the deferral on the Workspace CRD
// (status condition) and the event stream. Both are EDGE-TRIGGERED: a
// requeue-cadence re-deferral with an identical message rewrites nothing
// and emits nothing (no per-15s event flood); a changed cause or count
// re-surfaces immediately. LastTransitionTime is the deferral start and is
// kept while the condition stays True, so the max-age measures the whole
// deferral, not its latest cause.
func (r *WorkspaceReconciler) recordIdleSuspendDeferral(workspace *v1.Workspace, reason, message string) {
	since := metav1.Now()
	if existing := idleSuspendDeferredSince(workspace); existing != nil {
		since = *existing
	}
	for _, existing := range workspace.Status.Conditions {
		if existing.Type == v1.WorkspaceConditionIdleSuspendDeferred &&
			existing.Status == "True" && existing.Reason == reason && existing.Message == message {
			return
		}
	}

	workspace.Status.Conditions = upsertWorkspaceCondition(workspace.Status.Conditions, v1.WorkspaceCondition{
		Type:               v1.WorkspaceConditionIdleSuspendDeferred,
		Status:             "True",
		LastTransitionTime: since,
		Reason:             reason,
		Message:            message,
	})
	if r.Recorder != nil {
		r.Recorder.Eventf(workspace, corev1.EventTypeNormal, string(v1.WorkspaceConditionIdleSuspendDeferred),
			"%s", message)
	}
}

// clearIdleSuspendDeferral removes the IdleSuspendDeferred condition so it
// cannot outlive the suspend it deferred (a True "deferred" condition on a
// Suspending/Suspended workspace would read as though the suspend were still
// pending), nor the deferral it described once activity resumes (its
// LastTransitionTime would otherwise start the next deferral already aged).
// In-place on the status object the caller writes back — no extra API round
// trip.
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
