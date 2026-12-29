// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"context"
	"fmt"
	"time"
)

// idle_activity.go — the idle detector's agent-side activity sources
// (tsk-visioned-toybox-restricts; 2026-12-29 incident, workspace 091fa3f6:
// idle-suspended at 07:33Z mid-release while the orchestrator was merging
// and tagging. The board was parked, so the pending-work veto counted
// nothing, and the idle clock reads only the user-proxy path — the
// orchestrator's tool calls never touched it. The suspend killed the
// in-pod release scripts).
//
// Two facts the platform already holds, answered beside the pending-work
// counts on the controller's one board consult:
//
//   - LastActivityAt: the newest agent activity the platform has seen on
//     the workspace — agentd's presence publication (session_presence
//     .last_frame_at: the harness's MESSAGE_*/PART_* frames, i.e.
//     streamed assistant output and tool calls, for EVERY session on the
//     pod, the orchestrator included), and the board clocks of live
//     claims (last_heartbeat_at, last_progress_at — paused rows
//     included). It is a TIMESTAMP, not a verdict: the controller counts
//     it as activity only while it is younger than the idle timeout, so
//     an abandoned workspace (no frames, no heartbeats) ages out exactly
//     like a workspace with no proxied traffic.
//   - LiveClaims / DeclaredWaits: claims the board still holds on the
//     workspace in ANY pause state (the parked board of the incident —
//     the pending-work counts exclude paused rows by design). A live
//     claim is an unexpired lease; a declared wait is a claimed
//     in_progress row with wait_on set or the pending_input flag (a user
//     ask — pre-000060 rows carry only the flag — or an event-wait, whose
//     lease the event-wait hold renews up to EventWaitMax). The
//     controller treats these as a DEFERRAL, so the IdleSuspendMaxDeferral
//     ceiling bounds them like every other deferral.
//
// Presence timestamps are agentd's clock; a row stamped in the future
// (pod clock skew) is clamped to now() so it cannot pin a workspace awake
// past its timeout.

// WorkspaceIdleActivity is the activity answer for one workspace.
type WorkspaceIdleActivity struct {
	// LastActivityAt is the newest agent activity (session frame or live
	// claim heartbeat/progress); nil when the platform has seen none.
	LastActivityAt *time.Time `json:"lastActivityAt,omitempty"`
	// LastSessionFrameAt is the presence component of LastActivityAt.
	LastSessionFrameAt *time.Time `json:"lastSessionFrameAt,omitempty"`
	// LastClaimActivityAt is the live-claim component of LastActivityAt.
	LastClaimActivityAt *time.Time `json:"lastClaimActivityAt,omitempty"`
	// LiveClaims counts rows holding an unexpired lease, paused or not.
	LiveClaims int `json:"liveClaims"`
	// DeclaredWaits counts claimed in_progress rows carrying a wait
	// (wait_on set, or the pending_input flag).
	DeclaredWaits int `json:"declaredWaits"`
}

// HoldsClaims reports whether the board holds claims or waits on the
// workspace (the controller's claim deferral).
func (a *WorkspaceIdleActivity) HoldsClaims() bool {
	return a != nil && (a.LiveClaims > 0 || a.DeclaredWaits > 0)
}

const idleSessionFrameSQL = `
	SELECT max(LEAST(last_frame_at, now()))
	FROM session_presence
	WHERE workspace_id = $1::uuid AND last_frame_at IS NOT NULL`

const idleClaimActivitySQL = `
	SELECT COUNT(*) FILTER (WHERE t.lease_expires_at > now()),
	       COUNT(*) FILTER (WHERE t.stage = $2 AND (t.wait_on IS NOT NULL OR t.pending_input)),
	       max(LEAST(GREATEST(t.last_heartbeat_at, t.last_progress_at), now()))
	         FILTER (WHERE t.lease_expires_at > now())
	FROM tasks t
	JOIN projects p ON p.id = t.project_id
	WHERE p.target_workspace_id = $1::uuid
	  AND p.status <> 'archived'
	  AND t.claim_token IS NOT NULL
	  AND t.stage IN ($2, $3)`

// IdleActivityForWorkspace answers the activity question for one
// workspace. The caller validates workspaceID as a UUID (the
// PendingWorkForWorkspace contract: a cast failure must decode as source
// unavailable, never as "no activity").
func (s *Service) IdleActivityForWorkspace(ctx context.Context, workspaceID string) (*WorkspaceIdleActivity, error) {
	if workspaceID == "" {
		return &WorkspaceIdleActivity{}, nil
	}
	var a WorkspaceIdleActivity
	if err := s.q().QueryRow(ctx, idleSessionFrameSQL, workspaceID).Scan(&a.LastSessionFrameAt); err != nil {
		return nil, fmt.Errorf("board: session activity for workspace %s: %w", workspaceID, err)
	}
	if err := s.q().QueryRow(ctx, idleClaimActivitySQL, workspaceID, StageInProgress, StageInReview).Scan(
		&a.LiveClaims, &a.DeclaredWaits, &a.LastClaimActivityAt); err != nil {
		return nil, fmt.Errorf("board: claim activity for workspace %s: %w", workspaceID, err)
	}
	a.LastActivityAt = latestTime(a.LastSessionFrameAt, a.LastClaimActivityAt)
	return &a, nil
}

func latestTime(a, b *time.Time) *time.Time {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	case b.After(*a):
		return b
	default:
		return a
	}
}
