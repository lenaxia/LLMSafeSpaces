// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// ttl_board_gate_test.go — settings audit S2 / F11 (tsk-gusty-shanty-upholds):
// TTL deletion (Suspended → Terminating deletes the PVC: all workspace data)
// must not fire while the board still has pending work targeting the
// workspace. Pre-fix handleSuspended moved to Terminating the moment the TTL
// elapsed, with no board consult and no Event — every "deferred" assertion
// below is born-red on main.

// ttlExpiredFixture is a Suspended workspace whose TTL (1h) elapsed 10m ago.
func ttlExpiredFixture(t *testing.T, r *WorkspaceReconciler, name string) *v1.Workspace {
	t.Helper()
	r.Recorder = record.NewFakeRecorder(64)
	ws := makeWorkspace(name, "default", v1.WorkspacePhaseSuspended)
	ws.Spec.TTLSecondsAfterSuspended = 3600
	suspendedAt := metav1.NewTime(time.Now().Add(-70 * time.Minute))
	ws.Status.SuspendedAt = &suspendedAt
	require.NoError(t, r.Create(context.Background(), ws))
	return ws
}

func ttlDeferredCondition(ws *v1.Workspace) *v1.WorkspaceCondition {
	for i := range ws.Status.Conditions {
		if ws.Status.Conditions[i].Type == v1.WorkspaceConditionTTLDeletionDeferred {
			return &ws.Status.Conditions[i]
		}
	}
	return nil
}

func TestTTLDeletion_DeferredByPendingBoardWork(t *testing.T) {
	r := reconcilerFor(t)
	ws := ttlExpiredFixture(t, r, "ws-ttl-pending")
	stub := &stubBoardPendingClient{counts: incidentCounts(), ok: true}
	r.BoardPendingClient = stub

	res, err := r.handleSuspended(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, v1.WorkspacePhaseSuspended, ws.Status.Phase,
		"pending board rows must block TTL deletion (it deletes the workspace volume)")
	require.Equal(t, 1, stub.calls, "the TTL path must consult the board before deleting")
	require.Greater(t, res.RequeueAfter, time.Duration(0), "a deferred deletion must re-check later")
	require.LessOrEqual(t, res.RequeueAfter, ttlBoardDeferRequeue)

	cond := ttlDeferredCondition(ws)
	require.NotNil(t, cond, "the deferral is observable on the CRD")
	require.Equal(t, "True", cond.Status)
	require.Equal(t, v1.ReasonIdleSuspendDeferredByBoardWork, cond.Reason)
	require.Contains(t, cond.Message, "6 pending row(s)")

	// The condition was persisted (not just set in memory).
	stored := &v1.Workspace{}
	require.NoError(t, r.Get(context.Background(), reqFor(ws.Name, "default").NamespacedName, stored))
	require.NotNil(t, ttlDeferredCondition(stored))
	require.Equal(t, v1.WorkspacePhaseSuspended, stored.Status.Phase)

	events := drainEvents(r)
	require.Len(t, events, 1, "one Event per deferral edge")
	require.Contains(t, events[0], "TTLDeletionDeferred")
	require.Contains(t, events[0], "6 pending row(s)")
}

func TestTTLDeletion_DeferralIsEdgeTriggered(t *testing.T) {
	r := reconcilerFor(t)
	ws := ttlExpiredFixture(t, r, "ws-ttl-edge")
	r.BoardPendingClient = &stubBoardPendingClient{counts: incidentCounts(), ok: true}

	_, err := r.handleSuspended(context.Background(), ws)
	require.NoError(t, err)
	require.Len(t, drainEvents(r), 1)

	again := &v1.Workspace{}
	require.NoError(t, r.Get(context.Background(), reqFor(ws.Name, "default").NamespacedName, again))
	_, err = r.handleSuspended(context.Background(), again)
	require.NoError(t, err)
	require.Empty(t, drainEvents(r), "identical counts on the requeue must not re-emit")
	require.Equal(t, v1.WorkspacePhaseSuspended, again.Status.Phase)
}

func TestTTLDeletion_DefersWhenBoardSourceUnavailable(t *testing.T) {
	r := reconcilerFor(t)
	ws := ttlExpiredFixture(t, r, "ws-ttl-unavailable")
	r.BoardPendingClient = &stubBoardPendingClient{counts: nil, ok: false}

	res, err := r.handleSuspended(context.Background(), ws)
	require.NoError(t, err)
	require.Equal(t, v1.WorkspacePhaseSuspended, ws.Status.Phase,
		"an unknown board is not an empty board: never delete data on absence of evidence")
	require.Greater(t, res.RequeueAfter, time.Duration(0))
	cond := ttlDeferredCondition(ws)
	require.NotNil(t, cond)
	require.Equal(t, v1.ReasonIdleSuspendSourceUnavailable, cond.Reason)
	events := drainEvents(r)
	require.Len(t, events, 1)
	require.Contains(t, events[0], "TTLDeletionDeferred")
}

func TestTTLDeletion_ProceedsOnEmptyBoard(t *testing.T) {
	r := reconcilerFor(t)
	ws := ttlExpiredFixture(t, r, "ws-ttl-empty")
	r.BoardPendingClient = &stubBoardPendingClient{counts: &BoardPendingWork{}, ok: true}

	_, err := r.handleSuspended(context.Background(), ws)
	require.NoError(t, err)
	require.Equal(t, v1.WorkspacePhaseTerminating, ws.Status.Phase, "an empty board lets the TTL deletion proceed")
	require.Nil(t, ttlDeferredCondition(ws))
}

func TestTTLDeletion_ProceedsWhenClientUnwired(t *testing.T) {
	r := reconcilerFor(t)
	ws := ttlExpiredFixture(t, r, "ws-ttl-unwired")
	require.Nil(t, r.BoardPendingClient)

	_, err := r.handleSuspended(context.Background(), ws)
	require.NoError(t, err)
	require.Equal(t, v1.WorkspacePhaseTerminating, ws.Status.Phase, "unwired seam = pre-fix semantics")
}

func TestTTLDeletion_ProceedsAndClearsConditionOnceBoardEmpties(t *testing.T) {
	r := reconcilerFor(t)
	ws := ttlExpiredFixture(t, r, "ws-ttl-drains")
	stub := &stubBoardPendingClient{counts: incidentCounts(), ok: true}
	r.BoardPendingClient = stub

	_, err := r.handleSuspended(context.Background(), ws)
	require.NoError(t, err)
	require.NotNil(t, ttlDeferredCondition(ws))

	stub.counts = &BoardPendingWork{}
	fresh := &v1.Workspace{}
	require.NoError(t, r.Get(context.Background(), reqFor(ws.Name, "default").NamespacedName, fresh))
	_, err = r.handleSuspended(context.Background(), fresh)
	require.NoError(t, err)
	require.Equal(t, v1.WorkspacePhaseTerminating, fresh.Status.Phase)
	require.Nil(t, ttlDeferredCondition(fresh), "a stale deferral must not outlive the deletion it deferred")
}

func TestTTLDeletion_NotExpired_NoConsult(t *testing.T) {
	r := reconcilerFor(t)
	r.Recorder = record.NewFakeRecorder(8)
	ws := makeWorkspace("ws-ttl-young", "default", v1.WorkspacePhaseSuspended)
	ws.Spec.TTLSecondsAfterSuspended = 3600
	suspendedAt := metav1.NewTime(time.Now().Add(-10 * time.Minute))
	ws.Status.SuspendedAt = &suspendedAt
	require.NoError(t, r.Create(context.Background(), ws))
	stub := &stubBoardPendingClient{counts: incidentCounts(), ok: true}
	r.BoardPendingClient = stub

	res, err := r.handleSuspended(context.Background(), ws)
	require.NoError(t, err)
	require.Equal(t, 0, stub.calls, "the board is consulted only at the deletion edge")
	require.Equal(t, v1.WorkspacePhaseSuspended, ws.Status.Phase)
	require.Greater(t, res.RequeueAfter, 45*time.Minute)
}

func TestTTLDeletion_ResumeClearsDeferral(t *testing.T) {
	r := reconcilerFor(t)
	ws := ttlExpiredFixture(t, r, "ws-ttl-resume")
	r.BoardPendingClient = &stubBoardPendingClient{counts: incidentCounts(), ok: true}
	_, err := r.handleSuspended(context.Background(), ws)
	require.NoError(t, err)
	require.NotNil(t, ttlDeferredCondition(ws))

	fresh := &v1.Workspace{}
	require.NoError(t, r.Get(context.Background(), reqFor(ws.Name, "default").NamespacedName, fresh))
	f := false
	fresh.Spec.Suspend = &f
	require.NoError(t, r.Update(context.Background(), fresh))
	_, err = r.handleSuspended(context.Background(), fresh)
	require.NoError(t, err)
	require.Equal(t, v1.WorkspacePhaseResuming, fresh.Status.Phase)
	require.Nil(t, ttlDeferredCondition(fresh), "a resumed workspace carries no TTL deferral")
}

func TestTTLDeletion_TTLClearedRemovesStaleDeferral(t *testing.T) {
	r := reconcilerFor(t)
	ws := ttlExpiredFixture(t, r, "ws-ttl-zeroed")
	r.BoardPendingClient = &stubBoardPendingClient{counts: incidentCounts(), ok: true}
	_, err := r.handleSuspended(context.Background(), ws)
	require.NoError(t, err)
	require.NotNil(t, ttlDeferredCondition(ws))

	// Admin sets TTL to 0 and applies defaults: the deletion is off, so the
	// "deletion deferred" surface must go too.
	fresh := &v1.Workspace{}
	require.NoError(t, r.Get(context.Background(), reqFor(ws.Name, "default").NamespacedName, fresh))
	fresh.Spec.TTLSecondsAfterSuspended = 0
	require.NoError(t, r.Update(context.Background(), fresh))
	_, err = r.handleSuspended(context.Background(), fresh)
	require.NoError(t, err)
	require.Nil(t, ttlDeferredCondition(fresh))
	stored := &v1.Workspace{}
	require.NoError(t, r.Get(context.Background(), reqFor(ws.Name, "default").NamespacedName, stored))
	require.Nil(t, ttlDeferredCondition(stored), "the clear is persisted")
	require.Equal(t, v1.WorkspacePhaseSuspended, stored.Status.Phase)
}
