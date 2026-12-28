// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// recovery_error_arms_test.go — the legacy Failed-phase self-heal
// (handleFailed) and the Reconcile entry Get: apiserver-failure arms
// (coverage audit S8). enterRecovery's own status-write arm is pinned
// via handleActive in phase_active_error_arms_test.go.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// --- handleFailed (legacy Failed self-heal) --------------------------------

func TestHandleFailed_GenBumpStatusError_StaysFailed(t *testing.T) {
	ws := makeWorkspace("ws-fa-gen", "default", v1.WorkspacePhaseFailed)
	ws.Spec.RestartGeneration = 2
	ws.Status.ObservedRestartGeneration = 1
	r, cur := storedFixture(t, ws)
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	_, err := r.handleFailed(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	got := storedWs(t, raw, ws.Name)
	assert.Equal(t, v1.WorkspacePhaseFailed, got.Status.Phase)
	assert.Equal(t, int64(1), got.Status.ObservedRestartGeneration, "the bump stays unobserved for the retry")
}

func TestHandleFailed_PodGetError_PropagatesWithoutTransition(t *testing.T) {
	ws := makeWorkspace("ws-fa-podget", "default", v1.WorkspacePhaseFailed)
	r, cur := storedFixture(t, ws)
	raw := injectFaults(t, r, interceptor.Funcs{Get: failGet[*corev1.Pod]()})

	_, err := r.handleFailed(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	assert.Equal(t, v1.WorkspacePhaseFailed, storedWs(t, raw, ws.Name).Status.Phase)
}

func TestHandleFailed_NoPodStatusError_StaysFailed(t *testing.T) {
	ws := makeWorkspace("ws-fa-nopod", "default", v1.WorkspacePhaseFailed)
	r, cur := storedFixture(t, ws)
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	_, err := r.handleFailed(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	assert.Equal(t, v1.WorkspacePhaseFailed, storedWs(t, raw, ws.Name).Status.Phase)
}

func TestHandleFailed_SelfHealStatusError_RollsBackGauge(t *testing.T) {
	ws := makeWorkspace("ws-fa-heal", "default", v1.WorkspacePhaseFailed)
	pod := makeRunningPod(podName(ws.Name, string(ws.UID)), "default", "10.0.0.20")
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	r, cur := storedFixture(t, ws, pod)
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	delta := gaugeDelta(t, cur.Spec.Runtime, string(cur.Spec.SecurityLevel), func() {
		_, err := r.handleFailed(context.Background(), cur)
		require.ErrorIs(t, err, errInjected)
	})
	assert.Equal(t, 0.0, delta, "the self-heal Inc is rolled back when the Active write fails")
	assert.Equal(t, v1.WorkspacePhaseFailed, storedWs(t, raw, ws.Name).Status.Phase)
}

func TestHandleFailed_UnhealthyPodRetryStatusError_StaysFailed(t *testing.T) {
	ws := makeWorkspace("ws-fa-retry", "default", v1.WorkspacePhaseFailed)
	pod := makeRunningPodNotReady(podName(ws.Name, string(ws.UID)), "default", "10.0.0.21")
	pod.Status.Phase = corev1.PodPending
	r, cur := storedFixture(t, ws, pod)
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	_, err := r.handleFailed(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	assert.Equal(t, v1.WorkspacePhaseFailed, storedWs(t, raw, ws.Name).Status.Phase)
	objAbsent(t, raw, pod.Name, &corev1.Pod{}, "the unhealthy pod was deleted before the write")
}

// --- Reconcile entry -------------------------------------------------------

func TestReconcile_WorkspaceGetError_Propagates(t *testing.T) {
	ws := makeWorkspace("ws-rc-get", "default", v1.WorkspacePhaseActive)
	r := reconcilerFor(t, ws)
	injectFaults(t, r, interceptor.Funcs{Get: failGet[*v1.Workspace]()})

	res, err := r.Reconcile(context.Background(), reqFor(ws.Name, "default"))
	require.ErrorIs(t, err, errInjected, "only NotFound is swallowed; any other Get error retries")
	assert.Zero(t, res)
}
