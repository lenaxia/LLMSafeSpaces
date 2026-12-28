// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// phase_suspend_error_arms_test.go — the suspend/resume handlers'
// apiserver-failure arms (coverage audit S8):
// the error propagates, the stored phase is not advanced, request
// fields (Spec.Suspend) are not acknowledged, and any gauge moved
// before the failed write is rolled back.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	ctrMetrics "github.com/lenaxia/llmsafespaces/controller/internal/metrics"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

func storedFixture(t *testing.T, ws *v1.Workspace, objs ...any) (*WorkspaceReconciler, *v1.Workspace) {
	t.Helper()
	r := reconcilerFor(t, ws)
	for _, o := range objs {
		switch obj := o.(type) {
		case *corev1.Pod:
			require.NoError(t, r.Create(context.Background(), obj))
		case *corev1.Secret:
			require.NoError(t, r.Create(context.Background(), obj))
		default:
			t.Fatalf("unsupported fixture object %T", o)
		}
	}
	return r, freshWs(t, r, ws.Name)
}

func inRecoveryGauge(t *testing.T) float64 {
	t.Helper()
	return readPlainGaugeValue(t, ctrMetrics.WorkspacesInRecovery)
}

// --- suspendFromPreActive / handleSuspending ------------------------------

func TestSuspendFromPreActive_StatusError_RollsBackInRecoveryGauge(t *testing.T) {
	ws := pendingWs("ws-su-pre")
	ws.Spec.Suspend = ptr.To(true)
	ws.Status.ConsecutiveFailures = 2
	r, cur := storedFixture(t, ws)
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	before := inRecoveryGauge(t)
	_, err := r.handlePending(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	assert.Equal(t, before, inRecoveryGauge(t),
		"WorkspacesInRecovery Dec must be rolled back when the Suspended write fails")
	got := storedWs(t, raw, ws.Name)
	assert.Equal(t, v1.WorkspacePhasePending, got.Status.Phase)
	require.NotNil(t, got.Spec.Suspend)
	assert.True(t, *got.Spec.Suspend, "the request is not acknowledged when the transition did not commit")
}

func TestHandleSuspending_StatusError_RollsBackBothGauges(t *testing.T) {
	ws := makeWorkspace("ws-su-ing", "default", v1.WorkspacePhaseSuspending)
	ws.Status.ConsecutiveFailures = 1
	r, cur := storedFixture(t, ws)
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	recBefore := inRecoveryGauge(t)
	delta := gaugeDelta(t, cur.Spec.Runtime, string(cur.Spec.SecurityLevel), func() {
		_, err := r.handleSuspending(context.Background(), cur)
		require.ErrorIs(t, err, errInjected)
	})
	assert.Equal(t, 0.0, delta, "WorkspacesRunning Dec rolled back")
	assert.Equal(t, recBefore, inRecoveryGauge(t), "WorkspacesInRecovery Dec rolled back")
	assert.Equal(t, v1.WorkspacePhaseSuspending, storedWs(t, raw, ws.Name).Status.Phase)
}

// --- handleSuspended ------------------------------------------------------

func TestHandleSuspended_ResumeStatusError_KeepsResumeRequest(t *testing.T) {
	ws := makeWorkspace("ws-su-resume", "default", v1.WorkspacePhaseSuspended)
	ws.Spec.Suspend = ptr.To(false)
	r, cur := storedFixture(t, ws)
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	_, err := r.handleSuspended(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	got := storedWs(t, raw, ws.Name)
	assert.Equal(t, v1.WorkspacePhaseSuspended, got.Status.Phase)
	require.NotNil(t, got.Spec.Suspend, "the resume request (&false) survives for the retry")
	assert.False(t, *got.Spec.Suspend)
}

func staleTTLDeferral() v1.WorkspaceCondition {
	return v1.WorkspaceCondition{
		Type: v1.WorkspaceConditionTTLDeletionDeferred, Status: "True",
		Reason: v1.ReasonIdleSuspendSourceUnavailable, Message: "deferred", LastTransitionTime: metav1.Now(),
	}
}

func TestHandleSuspended_TTLRemovedClearStatusError_Propagates(t *testing.T) {
	ws := makeWorkspace("ws-su-ttloff", "default", v1.WorkspacePhaseSuspended)
	ws.Spec.TTLSecondsAfterSuspended = 0
	ws.Status.Conditions = []v1.WorkspaceCondition{staleTTLDeferral()}
	r, cur := storedFixture(t, ws)
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	_, err := r.handleSuspended(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	assert.NotNil(t, conditionOfType(storedWs(t, raw, ws.Name), v1.WorkspaceConditionTTLDeletionDeferred),
		"the stale deferral stays until a write strips it")
}

func TestHandleSuspended_TTLDeferredStatusError_Propagates(t *testing.T) {
	ws := makeWorkspace("ws-su-ttldefer", "default", v1.WorkspacePhaseSuspended)
	ws.Spec.TTLSecondsAfterSuspended = 60
	at := metav1.NewTime(time.Now().Add(-time.Hour))
	ws.Status.SuspendedAt = &at
	r, cur := storedFixture(t, ws)
	r.BoardPendingClient = &stubBoardPendingClient{ok: false}
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	res, err := r.handleSuspended(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	assert.Zero(t, res.RequeueAfter, "the board-defer cadence applies only once the deferral is recorded")
	got := storedWs(t, raw, ws.Name)
	assert.Equal(t, v1.WorkspacePhaseSuspended, got.Status.Phase, "a deferred TTL never advances to Terminating")
	assert.Nil(t, conditionOfType(got, v1.WorkspaceConditionTTLDeletionDeferred))
}

func TestHandleSuspended_TTLExpiredStatusError_StaysSuspended(t *testing.T) {
	ws := makeWorkspace("ws-su-ttlexp", "default", v1.WorkspacePhaseSuspended)
	ws.Spec.TTLSecondsAfterSuspended = 60
	at := metav1.NewTime(time.Now().Add(-time.Hour))
	ws.Status.SuspendedAt = &at
	r, cur := storedFixture(t, ws)
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	_, err := r.handleSuspended(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	assert.Equal(t, v1.WorkspacePhaseSuspended, storedWs(t, raw, ws.Name).Status.Phase)
}

// --- handleResuming -------------------------------------------------------

func TestHandleResuming_PasswordSecretError_StaysResuming(t *testing.T) {
	ws := makeWorkspace("ws-su-respw", "default", v1.WorkspacePhaseResuming)
	r, cur := storedFixture(t, ws)
	raw := injectFaults(t, r, interceptor.Funcs{Create: failCreate[*corev1.Secret]()})

	_, err := r.handleResuming(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	assert.Equal(t, v1.WorkspacePhaseResuming, storedWs(t, raw, ws.Name).Status.Phase,
		"no transition to Creating without the password Secret")
}

func TestHandleResuming_StatusError_StaysResuming(t *testing.T) {
	ws := makeWorkspace("ws-su-resst", "default", v1.WorkspacePhaseResuming)
	r, cur := storedFixture(t, ws, makePasswordSecret("ws-su-resst", "default"))
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	_, err := r.handleResuming(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	got := storedWs(t, raw, ws.Name)
	assert.Equal(t, v1.WorkspacePhaseResuming, got.Status.Phase)
	assert.Nil(t, got.Status.ResumedAt)
}
