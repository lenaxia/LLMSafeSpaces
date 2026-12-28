// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// phase_active_error_arms_test.go — handleActive's (and the
// agentdDelivery roll's) apiserver-failure arms (coverage audit S8).
// Every arm that decremented WorkspacesRunning before its status write
// must re-increment on failure (otherwise the retry double-decrements);
// every arm propagates the error and leaves the stored phase Active.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// activeFixture stores an Active workspace (127.0.0.1 so any statusz or
// health probe fails fast with connection-refused) plus objs.
func activeFixture(t *testing.T, name string, mutate func(ws *v1.Workspace), objs ...func(ws *v1.Workspace) client.Object) (*WorkspaceReconciler, *v1.Workspace) {
	t.Helper()
	ws := makeWorkspace(name, "default", v1.WorkspacePhaseActive)
	ws.Status.PodIP = "127.0.0.1"
	now := metav1.Now()
	ws.Status.StartTime = &now
	if mutate != nil {
		mutate(ws)
	}
	r := reconcilerFor(t, ws)
	for _, mk := range objs {
		require.NoError(t, r.Create(context.Background(), mk(ws)))
	}
	return r, freshWs(t, r, name)
}

func withPod(ws *v1.Workspace) client.Object {
	return makeRunningPod(podName(ws.Name, string(ws.UID)), "default", "127.0.0.1")
}

func withPw(ws *v1.Workspace) client.Object { return makePasswordSecret(ws.Name, "default") }

// runActive runs handleActive under faults and returns the gauge delta.
func runActive(t *testing.T, r *WorkspaceReconciler, ws *v1.Workspace) (float64, error) {
	t.Helper()
	var err error
	delta := gaugeDelta(t, ws.Spec.Runtime, string(ws.Spec.SecurityLevel), func() {
		_, err = r.handleActive(context.Background(), ws)
	})
	return delta, err
}

func TestHandleActive_SuspendRequestStatusError_KeepsSpecSuspend(t *testing.T) {
	r, ws := activeFixture(t, "ws-ac-suspend", func(ws *v1.Workspace) { ws.Spec.Suspend = ptr.To(true) }, withPod, withPw)
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	_, err := r.handleActive(context.Background(), ws)
	require.ErrorIs(t, err, errInjected)
	got := storedWs(t, raw, ws.Name)
	assert.Equal(t, v1.WorkspacePhaseActive, got.Status.Phase)
	require.NotNil(t, got.Spec.Suspend)
	assert.True(t, *got.Spec.Suspend,
		"the suspend request must not be acknowledged (cleared) when the transition did not commit — it would be lost")
}

func TestHandleActive_OrgSuspendedStatusError_Propagates(t *testing.T) {
	r, ws := activeFixture(t, "ws-ac-org", func(ws *v1.Workspace) { ws.Spec.Owner.OrgID = "org-1" }, withPod, withPw)
	r.OrgStatusClient = &fakeOrgStatusClient{status: "suspended", ok: true}
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	_, err := r.handleActive(context.Background(), ws)
	require.ErrorIs(t, err, errInjected)
	assert.Equal(t, v1.WorkspacePhaseActive, storedWs(t, raw, ws.Name).Status.Phase)
}

func TestHandleActive_RestartGenStatusError_RollsBackGauge(t *testing.T) {
	r, ws := activeFixture(t, "ws-ac-gen", func(ws *v1.Workspace) {
		ws.Spec.RestartGeneration = 2
		ws.Status.ObservedRestartGeneration = 1
	}, withPod, withPw)
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	delta, err := runActive(t, r, ws)
	require.ErrorIs(t, err, errInjected)
	assert.Equal(t, 0.0, delta, "the Dec is rolled back when the Creating write fails")
	got := storedWs(t, raw, ws.Name)
	assert.Equal(t, int64(1), got.Status.ObservedRestartGeneration)
	assert.Equal(t, v1.WorkspacePhaseActive, got.Status.Phase)
}

func TestHandleActive_PasswordSecretMissingStatusError_RollsBackGauge(t *testing.T) {
	r, ws := activeFixture(t, "ws-ac-nopw", nil, withPod)
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	delta, err := runActive(t, r, ws)
	require.ErrorIs(t, err, errInjected)
	assert.Equal(t, 0.0, delta)
	got := storedWs(t, raw, ws.Name)
	assert.Equal(t, v1.WorkspacePhaseActive, got.Status.Phase)
	assert.Zero(t, got.Status.RestartCount)
}

func TestHandleActive_PodGetError_PropagatesWithoutRecovery(t *testing.T) {
	r, ws := activeFixture(t, "ws-ac-podget", nil, withPod, withPw)
	raw := injectFaults(t, r, interceptor.Funcs{Get: failGet[*corev1.Pod]()})

	delta, err := runActive(t, r, ws)
	require.ErrorIs(t, err, errInjected)
	assert.Equal(t, 0.0, delta, "an unknown pod state is not a lost pod: no gauge move")
	got := storedWs(t, raw, ws.Name)
	assert.Equal(t, v1.WorkspacePhaseActive, got.Status.Phase)
	assert.Zero(t, got.Status.ConsecutiveFailures, "no recovery entered on a transient Get error")
}

func TestHandleActive_PodMissingRecoveryStatusError_RollsBackGauge(t *testing.T) {
	r, ws := activeFixture(t, "ws-ac-podlost", nil, withPw)
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	var res ctrl.Result
	delta := gaugeDelta(t, ws.Spec.Runtime, string(ws.Spec.SecurityLevel), func() {
		var err error
		res, err = r.handleActive(context.Background(), ws)
		require.ErrorIs(t, err, errInjected, "enterRecovery's status error propagates")
	})
	assert.Equal(t, 0.0, delta)
	assert.Positive(t, res.RequeueAfter, "enterRecovery returns its backoff alongside the error")
	got := storedWs(t, raw, ws.Name)
	assert.Equal(t, v1.WorkspacePhaseActive, got.Status.Phase)
	assert.Zero(t, got.Status.ConsecutiveFailures)
}

func TestHandleActive_PodTerminatingStatusError_RollsBackGauge(t *testing.T) {
	r, ws := activeFixture(t, "ws-ac-term", nil, withPw, func(ws *v1.Workspace) client.Object {
		p := makeRunningPod(podName(ws.Name, string(ws.UID)), "default", "127.0.0.1")
		p.Finalizers = []string{"test/hold"}
		return p
	})
	// Mark the pod terminating (finalizer holds it).
	pod := &corev1.Pod{}
	require.NoError(t, r.Get(context.Background(), client.ObjectKey{Name: podName(ws.Name, string(ws.UID)), Namespace: "default"}, pod))
	require.NoError(t, r.Delete(context.Background(), pod))
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	delta, err := runActive(t, r, ws)
	require.ErrorIs(t, err, errInjected)
	assert.Equal(t, 0.0, delta)
	assert.Equal(t, v1.WorkspacePhaseActive, storedWs(t, raw, ws.Name).Status.Phase)
}

func TestHandleActive_ArchDriftStatusError_RollsBackGauge(t *testing.T) {
	r, ws := activeFixture(t, "ws-ac-arch", nil, withPw, func(ws *v1.Workspace) client.Object {
		p := makeRunningPod(podName(ws.Name, string(ws.UID)), "default", "127.0.0.1")
		other := "amd64"
		if ws.Spec.Architecture == "amd64" {
			other = "arm64"
		}
		p.Spec.NodeSelector = map[string]string{"kubernetes.io/arch": other}
		return p
	})
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	delta, err := runActive(t, r, ws)
	require.ErrorIs(t, err, errInjected)
	assert.Equal(t, 0.0, delta)
	assert.Equal(t, v1.WorkspacePhaseActive, storedWs(t, raw, ws.Name).Status.Phase)
	objAbsent(t, raw, podName(ws.Name, string(ws.UID)), &corev1.Pod{}, "the drifted pod was deleted before the write")
}

func TestHandleActive_AgentdVerifyStatusError_Propagates(t *testing.T) {
	r := reconcilerWithAgentd(t)
	ws := activeOverlayWorkspace(t, r, "ws-ac-agentd")
	require.NoError(t, r.Create(context.Background(), makeWorkspacePod(ws, "CrashLoopBackOff", agentdExitVerifyFailed,
		"AgentdVerificationFailed: expected=aaaa got=cccc")))
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	res, err := r.handleActive(context.Background(), ws)
	require.ErrorIs(t, err, errInjected)
	assert.Zero(t, res.RequeueAfter)
	assert.Nil(t, conditionOfType(storedWs(t, raw, ws.Name), v1.WorkspaceConditionAgentdVerified))
}

func TestHandleActive_OpencodeVerifyStatusError_Propagates(t *testing.T) {
	r := reconcilerWithOpencode(t)
	ws := activeOverlayWorkspace(t, r, "ws-ac-oc")
	pod := makeWorkspacePod(ws, "CrashLoopBackOff", opencodeExitVerifyFailed, "OpencodeVerificationFailed: expected=cccc got=eeee")
	require.NoError(t, r.Create(context.Background(), withOpencodeOverlayMarker(pod)))
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	res, err := r.handleActive(context.Background(), ws)
	require.ErrorIs(t, err, errInjected)
	assert.Zero(t, res.RequeueAfter)
	assert.Nil(t, conditionOfType(storedWs(t, raw, ws.Name), v1.WorkspaceConditionOpencodeVerified))
}

func TestHandleActive_PiVerifyStatusError_Propagates(t *testing.T) {
	r := reconcilerWithPi(t)
	ws := activeOverlayWorkspace(t, r, "ws-ac-pi")
	pod := makeWorkspacePod(ws, "CrashLoopBackOff", piExitVerifyFailed, "PiVerificationFailed: expected=eeee got=aaaa")
	require.NoError(t, r.Create(context.Background(), withPiOverlayMarker(pod)))
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	res, err := r.handleActive(context.Background(), ws)
	require.ErrorIs(t, err, errInjected)
	assert.Zero(t, res.RequeueAfter)
	assert.Nil(t, conditionOfType(storedWs(t, raw, ws.Name), v1.WorkspaceConditionPiVerified))
}

func TestHandleActive_TimeoutSuspendStatusError_StaysActive(t *testing.T) {
	r, ws := activeFixture(t, "ws-ac-timeout", func(ws *v1.Workspace) {
		ws.Spec.Timeout = 60
		start := metav1.NewTime(time.Now().Add(-2 * time.Hour))
		ws.Status.StartTime = &start
	}, withPod, withPw)
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	_, err := r.handleActive(context.Background(), ws)
	require.ErrorIs(t, err, errInjected)
	assert.Equal(t, v1.WorkspacePhaseSuspending, ws.Status.Phase, "precondition: the timeout arm fired")
	assert.Equal(t, v1.WorkspacePhaseActive, storedWs(t, raw, ws.Name).Status.Phase)
}

func TestHandleActive_IdleSuspendStatusError_StaysActive(t *testing.T) {
	r, ws := activeFixture(t, "ws-ac-idle", func(ws *v1.Workspace) {
		ws.Spec.AutoSuspend = &v1.WorkspaceAutoSuspend{Enabled: true, IdleTimeoutSeconds: 60}
		ws.CreationTimestamp = metav1.NewTime(time.Now().Add(-2 * time.Hour))
	}, withPod, withPw)
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	_, err := r.handleActive(context.Background(), ws)
	require.ErrorIs(t, err, errInjected)
	assert.Equal(t, v1.WorkspacePhaseSuspending, ws.Status.Phase, "precondition: the idle arm fired")
	assert.Equal(t, v1.WorkspacePhaseActive, storedWs(t, raw, ws.Name).Status.Phase)
}

func TestHandleActive_SteadyStateStatusError_Propagates(t *testing.T) {
	r, ws := activeFixture(t, "ws-ac-steady", nil, withPod, withPw)
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	delta, err := runActive(t, r, ws)
	require.ErrorIs(t, err, errInjected)
	assert.Equal(t, 0.0, delta, "a steady-state write failure moves no gauge")
	assert.Equal(t, v1.WorkspacePhaseActive, storedWs(t, raw, ws.Name).Status.Phase)
}

// --- agentdDelivery.updatePolicy=Rolling ----------------------------------

func TestAgentdUpdateRolling_DeferStatusError_PropagatesPodKept(t *testing.T) {
	ws, pod, pwSec, _ := makePolicyWorkspace(t, "ws-ap-defer", true)
	ws.Spec.AgentdDelivery = &v1.AgentdDeliverySpec{UpdatePolicy: v1.AgentdUpdatePolicyRolling}
	r, _ := reconcilerForDrain(t, ws, pod, pwSec)
	applyOverlayB(r)
	cur := freshWs(t, r, ws.Name)
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	res, err := r.handleActive(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	assert.Zero(t, res.RequeueAfter, "the drain-poll park applies only once the pending digest is persisted")
	objPresent(t, raw, pod.Name, &corev1.Pod{}, "busy sessions: the roll stays deferred")
	assert.Empty(t, storedWs(t, raw, ws.Name).Status.AgentdPendingDigest)
}

func TestAgentdUpdateRolling_RollStatusError_RollsBackGauge(t *testing.T) {
	ws, pod, pwSec, _ := makePolicyWorkspace(t, "ws-ap-roll", false)
	ws.Spec.AgentdDelivery = &v1.AgentdDeliverySpec{UpdatePolicy: v1.AgentdUpdatePolicyRolling}
	r, _ := reconcilerForDrain(t, ws, pod, pwSec)
	applyOverlayB(r)
	cur := freshWs(t, r, ws.Name)
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	delta, err := runActive(t, r, cur)
	require.ErrorIs(t, err, errInjected)
	assert.Equal(t, 0.0, delta, "the roll's Dec is rolled back when the Creating write fails")
	objAbsent(t, raw, pod.Name, &corev1.Pod{}, "idle: the roll deleted the pod")
	assert.Equal(t, v1.WorkspacePhaseActive, storedWs(t, raw, ws.Name).Status.Phase)
}
