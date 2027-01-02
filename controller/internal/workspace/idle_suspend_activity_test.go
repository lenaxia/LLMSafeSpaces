// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// idle_suspend_activity_test.go — settings audit S3 (F4, F5): the idle
// timer counts real work and every deferral is bounded.
//
//   - F4: an agentd-reported busy session is work in flight. A turn that
//     outlives the idle timeout (human long turn, board worker, workflow,
//     trigger) must not be suspended mid-turn.
//   - F5: a workspace that never received proxied traffic (nil
//     last-activity-at) ages from its creationTimestamp instead of never
//     suspending; and a deferral (busy, board work, unknown board) older
//     than the configured max-age suspends anyway.

func busySessions() []v1.AgentSessionStatus {
	return []v1.AgentSessionStatus{
		{ID: "ses-idle", Status: "idle"},
		{ID: "ses-busy", Status: "busy"},
	}
}

func setDeferredSince(ws *v1.Workspace, since time.Time) {
	ws.Status.Conditions = upsertWorkspaceCondition(ws.Status.Conditions, v1.WorkspaceCondition{
		Type:               v1.WorkspaceConditionIdleSuspendDeferred,
		Status:             "True",
		LastTransitionTime: metav1.NewTime(since),
		Reason:             v1.ReasonIdleSuspendDeferredByBoardWork,
		Message:            "earlier deferral",
	})
}

func TestIdleSuspendDeferredWhileAgentSessionBusy(t *testing.T) {
	r := reconcilerFor(t)
	ws := idleVetoFixture(t, r, "ws-idle-busy")
	ws.Status.Sessions = busySessions()

	res, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, v1.WorkspacePhaseActive, ws.Status.Phase,
		"a busy agent session is work in flight: the idle timer must not suspend mid-turn")
	require.Greater(t, res.RequeueAfter, time.Duration(0))
	cond := idleSuspendDeferredCondition(ws)
	require.NotNil(t, cond, "the busy deferral must be observable")
	require.Equal(t, "True", cond.Status)
	require.Equal(t, string(v1.ReasonIdleSuspendDeferredBySessionBusy), cond.Reason)
	require.Contains(t, cond.Message, "1 agent session(s) busy")
}

func TestIdleSuspendBusySessionTakesPrecedenceOverEmptyBoard(t *testing.T) {
	r := reconcilerFor(t)
	ws := idleVetoFixture(t, r, "ws-idle-busy-board-empty")
	ws.Status.Sessions = busySessions()
	stub := &stubBoardPendingClient{counts: &BoardPendingWork{}, ok: true}
	r.BoardPendingClient = stub

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, v1.WorkspacePhaseActive, ws.Status.Phase,
		"an empty board must not override a busy session")
	// The board is consulted first for recent agent activity (a hold that
	// outranks every bounded deferral); with none, the busy session defers.
	require.Equal(t, string(v1.ReasonIdleSuspendDeferredBySessionBusy), idleSuspendDeferredCondition(ws).Reason)
}

func TestIdleSuspendProceedsWhenAllSessionsIdle(t *testing.T) {
	r := reconcilerFor(t)
	ws := idleVetoFixture(t, r, "ws-idle-all-idle")
	ws.Status.Sessions = []v1.AgentSessionStatus{{ID: "a", Status: "idle"}, {ID: "b", Status: "idle"}}

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, v1.WorkspacePhaseSuspending, ws.Status.Phase)
	require.Nil(t, idleSuspendDeferredCondition(ws))
}

func TestIdleSuspendIgnoresBusyMirrorWhileStatuszPollFailing(t *testing.T) {
	r := reconcilerFor(t)
	ws := idleVetoFixture(t, r, "ws-idle-busy-stale")
	ws.Status.Sessions = busySessions()
	ws.Status.StatuszConsecutiveFailures = 3

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, v1.WorkspacePhaseSuspending, ws.Status.Phase,
		"a session mirror frozen by failing statusz polls is not evidence of a running turn")
}

func TestIdleSuspendNilActivityAgesFromCreationTimestamp(t *testing.T) {
	r := reconcilerFor(t)
	ws := idleVetoFixture(t, r, "ws-idle-never-touched")
	delete(ws.Annotations, v1.AnnotationLastActivityAt)
	ws.Status.LastActivityAt = nil
	ws.CreationTimestamp = metav1.NewTime(time.Now().Add(-10 * time.Minute))

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, v1.WorkspacePhaseSuspending, ws.Status.Phase,
		"a never-touched workspace must suspend once creationTimestamp + timeout passes")
}

func TestIdleSuspendNilActivityRecentCreationStaysActive(t *testing.T) {
	r := reconcilerFor(t)
	ws := idleVetoFixture(t, r, "ws-idle-new")
	delete(ws.Annotations, v1.AnnotationLastActivityAt)
	ws.Status.LastActivityAt = nil
	ws.CreationTimestamp = metav1.NewTime(time.Now().Add(-10 * time.Second))

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, v1.WorkspacePhaseActive, ws.Status.Phase)
}

func TestIdleSuspendDeferralOlderThanDefaultMaxAgeSuspends(t *testing.T) {
	r := reconcilerFor(t)
	ws := idleVetoFixture(t, r, "ws-idle-deferral-expired")
	setDeferredSince(ws, time.Now().Add(-defaultIdleSuspendMaxDeferral-time.Minute))
	r.BoardPendingClient = &stubBoardPendingClient{counts: incidentCounts(), ok: true}

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, v1.WorkspacePhaseSuspending, ws.Status.Phase,
		"a deferral older than the max-age must suspend anyway")
	require.Nil(t, idleSuspendDeferredCondition(ws),
		"the expired deferral must not outlive the suspend")
	events := drainEvents(r)
	require.Len(t, events, 1)
	require.Contains(t, events[0], "IdleSuspendDeferralExpired")
}

func TestIdleSuspendDeferralWithinMaxAgeHolds(t *testing.T) {
	r := reconcilerFor(t)
	ws := idleVetoFixture(t, r, "ws-idle-deferral-young")
	setDeferredSince(ws, time.Now().Add(-time.Hour))
	r.BoardPendingClient = &stubBoardPendingClient{counts: incidentCounts(), ok: true}

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, v1.WorkspacePhaseActive, ws.Status.Phase)
}

func TestIdleSuspendConfiguredMaxAgeBoundsBusyDeferral(t *testing.T) {
	r := reconcilerFor(t)
	r.IdleSuspendMaxDeferral = 30 * time.Minute
	ws := idleVetoFixture(t, r, "ws-idle-busy-expired")
	ws.Status.Sessions = busySessions()
	setDeferredSince(ws, time.Now().Add(-time.Hour))

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, v1.WorkspacePhaseSuspending, ws.Status.Phase,
		"the configured max-age bounds every deferral cause, a busy session included")
}

func TestIdleSuspendSourceUnavailableIsBoundedByMaxAge(t *testing.T) {
	r := reconcilerFor(t)
	r.IdleSuspendMaxDeferral = time.Hour
	ws := idleVetoFixture(t, r, "ws-idle-unavailable-expired")
	setDeferredSince(ws, time.Now().Add(-2*time.Hour))
	r.BoardPendingClient = &stubBoardPendingClient{counts: nil, ok: false}

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, v1.WorkspacePhaseSuspending, ws.Status.Phase,
		"fail-toward-defer must not hold a pod forever while the API is unreachable")
}

func TestIdleSuspendDeferralStartSurvivesCauseChange(t *testing.T) {
	r := reconcilerFor(t)
	ws := idleVetoFixture(t, r, "ws-idle-cause-change")
	since := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	setDeferredSince(ws, since)
	ws.Status.Sessions = busySessions()

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	cond := idleSuspendDeferredCondition(ws)
	require.NotNil(t, cond)
	require.Equal(t, string(v1.ReasonIdleSuspendDeferredBySessionBusy), cond.Reason)
	require.True(t, cond.LastTransitionTime.Time.Equal(since),
		"the deferral start must not reset when the cause changes, or the max-age never fires")
	events := drainEvents(r)
	require.Len(t, events, 1, "a changed cause still re-surfaces once")
}

func TestIdleSuspendDeferralClearedWhenActivityResumes(t *testing.T) {
	r := reconcilerFor(t)
	ws := idleVetoFixture(t, r, "ws-idle-activity-resumed")
	setDeferredSince(ws, time.Now().Add(-defaultIdleSuspendMaxDeferral-time.Hour))
	ws.Annotations[v1.AnnotationLastActivityAt] = time.Now().UTC().Format(time.RFC3339)

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, v1.WorkspacePhaseActive, ws.Status.Phase)
	require.Nil(t, idleSuspendDeferredCondition(ws),
		"fresh activity ends the deferral; a stale start must not carry into the next expiry")
}

func TestIdleSuspendExpiryEventNamesTheCause(t *testing.T) {
	r := reconcilerFor(t)
	r.IdleSuspendMaxDeferral = time.Hour
	ws := idleVetoFixture(t, r, "ws-idle-expiry-msg")
	setDeferredSince(ws, time.Now().Add(-3*time.Hour))
	ws.Status.Sessions = busySessions()

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	events := drainEvents(r)
	require.Len(t, events, 1)
	require.True(t, strings.Contains(events[0], "max-age 1h0m0s"), events[0])
	require.True(t, strings.Contains(events[0], "busy"), events[0])
}
