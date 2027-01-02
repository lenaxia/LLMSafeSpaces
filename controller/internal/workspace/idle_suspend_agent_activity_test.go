// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// idle_suspend_agent_activity_test.go — tsk-visioned-toybox-restricts
// (2026-12-29 incident, workspace 091fa3f6: idle-suspended mid-release
// while the orchestrator merged and tagged on a parked board; the idle
// clock read only the user-proxy path). Every fixture here has a stale
// user-proxy clock (idleVetoFixture: last activity 10m ago, 60s timeout),
// no busy session, and an EMPTY pending-work count (the parked board) —
// the incident's shape. The agent-side activity answer decides.

func activityAnswer(a *BoardIdleActivity) *stubBoardPendingClient {
	return &stubBoardPendingClient{counts: &BoardPendingWork{Activity: a}, ok: true}
}

func agoPtr(d time.Duration) *time.Time {
	t := time.Now().Add(-d)
	return &t
}

// The incident's fix: an orchestrator-only workspace — tool calls and
// assistant output flowing through agentd's session frames, nothing on
// the user-proxy path, the board parked — stays up.
func TestIdleSuspendHeldByOrchestratorSessionActivity(t *testing.T) {
	r := reconcilerFor(t)
	ws := idleVetoFixture(t, r, "ws-orchestrator-active")
	frame := agoPtr(10 * time.Second)
	r.BoardPendingClient = activityAnswer(&BoardIdleActivity{LastActivityAt: frame, LastSessionFrameAt: frame})

	res, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, v1.WorkspacePhaseActive, ws.Status.Phase,
		"agent activity inside the idle timeout means the workspace is not idle")
	require.Greater(t, res.RequeueAfter, time.Duration(0))
	require.Nil(t, idleSuspendDeferredCondition(ws),
		"activity is a clock reset, not a deferral: no condition, no max-age clock")
}

// Live-claim heartbeats/progress count the same way (pi pods, or the
// presence publisher off).
func TestIdleSuspendHeldByLiveClaimActivity(t *testing.T) {
	r := reconcilerFor(t)
	ws := idleVetoFixture(t, r, "ws-claim-heartbeat")
	hb := agoPtr(20 * time.Second)
	r.BoardPendingClient = activityAnswer(&BoardIdleActivity{LastActivityAt: hb, LastClaimActivityAt: hb, LiveClaims: 1})

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, v1.WorkspacePhaseActive, ws.Status.Phase)
	require.Nil(t, idleSuspendDeferredCondition(ws))
}

// An orchestrator active for longer than the deferral max-age is still
// active: the hold is not a deferral, and it clears a deferral opened
// earlier so the next one starts fresh.
func TestIdleSuspendActivityHoldOutlivesDeferralMaxAge(t *testing.T) {
	r := reconcilerFor(t)
	r.IdleSuspendMaxDeferral = time.Hour
	ws := idleVetoFixture(t, r, "ws-orchestrator-long-run")
	setDeferredSince(ws, time.Now().Add(-3*time.Hour))
	frame := agoPtr(5 * time.Second)
	r.BoardPendingClient = activityAnswer(&BoardIdleActivity{LastActivityAt: frame, LastSessionFrameAt: frame})

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, v1.WorkspacePhaseActive, ws.Status.Phase,
		"a days-long orchestrator run must not be cut by the deferral ceiling")
	require.Nil(t, idleSuspendDeferredCondition(ws), "the stale deferral is cleared by real activity")
}

// The bound: an abandoned workspace — last frame older than the idle
// timeout, no claims, parked board — suspends.
func TestIdleSuspendProceedsForAbandonedWorkspace(t *testing.T) {
	r := reconcilerFor(t)
	ws := idleVetoFixture(t, r, "ws-abandoned")
	frame := agoPtr(5 * time.Minute)
	r.BoardPendingClient = activityAnswer(&BoardIdleActivity{
		LastActivityAt: frame, LastSessionFrameAt: frame, LastClaimActivityAt: agoPtr(2 * time.Hour),
	})

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, v1.WorkspacePhaseSuspending, ws.Status.Phase,
		"activity older than the idle timeout is not activity: an abandoned workspace must suspend")
	require.Nil(t, idleSuspendDeferredCondition(ws))
}

// A pre-activity API build (no "activity" member) keeps today's semantics.
func TestIdleSuspendProceedsWhenActivityAbsent(t *testing.T) {
	r := reconcilerFor(t)
	ws := idleVetoFixture(t, r, "ws-activity-absent")
	r.BoardPendingClient = &stubBoardPendingClient{counts: &BoardPendingWork{}, ok: true}

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, v1.WorkspacePhaseSuspending, ws.Status.Phase)
}

// A parked board still holding claims or declared waits defers the
// suspend (the pending counts exclude paused rows) — visibly.
func TestIdleSuspendDeferredByParkedBoardClaims(t *testing.T) {
	r := reconcilerFor(t)
	ws := idleVetoFixture(t, r, "ws-parked-claims")
	r.BoardPendingClient = activityAnswer(&BoardIdleActivity{
		LastActivityAt: agoPtr(3 * time.Hour), LiveClaims: 1, DeclaredWaits: 1,
	})

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, v1.WorkspacePhaseActive, ws.Status.Phase)
	cond := idleSuspendDeferredCondition(ws)
	require.NotNil(t, cond)
	require.Equal(t, v1.ReasonIdleSuspendDeferredByBoardClaims, cond.Reason)
	require.Contains(t, cond.Message, "1 live claim(s), 1 declared wait(s)")
}

// ...and that deferral is bounded: past the max-age an abandoned
// workspace whose claims linger suspends anyway.
func TestIdleSuspendBoardClaimDeferralIsBounded(t *testing.T) {
	r := reconcilerFor(t)
	r.IdleSuspendMaxDeferral = time.Hour
	ws := idleVetoFixture(t, r, "ws-parked-claims-expired")
	setDeferredSince(ws, time.Now().Add(-2*time.Hour))
	r.BoardPendingClient = activityAnswer(&BoardIdleActivity{LastActivityAt: agoPtr(3 * time.Hour), DeclaredWaits: 1})

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, v1.WorkspacePhaseSuspending, ws.Status.Phase,
		"a claim/wait deferral older than the max-age must not keep an abandoned workspace up")
}

func TestRecentAgentActivityBound(t *testing.T) {
	require.Nil(t, recentAgentActivity(nil, time.Minute))
	require.Nil(t, recentAgentActivity(&BoardPendingWork{}, time.Minute))
	require.Nil(t, recentAgentActivity(&BoardPendingWork{Activity: &BoardIdleActivity{}}, time.Minute))
	require.Nil(t, recentAgentActivity(&BoardPendingWork{Activity: &BoardIdleActivity{LastActivityAt: agoPtr(2 * time.Minute)}}, time.Minute))
	require.NotNil(t, recentAgentActivity(&BoardPendingWork{Activity: &BoardIdleActivity{LastActivityAt: agoPtr(30 * time.Second)}}, time.Minute))
}
