// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// phase_creating_error_arms_test.go — handleCreating's apiserver-failure
// arms (coverage audit S8). The contract on every arm: the error is
// propagated (or, for the documented requeue arms, a requeue without an
// error), nothing past the failed step runs, and the stored status is
// not advanced — the retry re-runs the step from etcd's truth.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// creatingFixture returns a Creating workspace with its bound PVC and the
// runtime environment buildPod resolves.
func creatingFixture(t *testing.T, name string) (*WorkspaceReconciler, *v1.Workspace) {
	t.Helper()
	ws := makeWorkspace(name, "default", v1.WorkspacePhaseCreating)
	ws.Status.PVCName = "workspace-" + name
	ws.Spec.Harness = v1.HarnessOpencode
	pvc := makeBoundPVC("workspace-"+name, "default", ws.UID)
	rte := &v1.RuntimeEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "python-3.11"},
		Spec:       v1.RuntimeEnvironmentSpec{Image: "ghcr.io/test/python:3.11", Language: "python", Version: "3.11"},
	}
	r := reconcilerFor(t, ws, pvc, rte)
	return r, ws
}

func createdPodName(ws *v1.Workspace) string { return podName(ws.Name, string(ws.UID)) }

func TestHandleCreating_PodGetError_PropagatesWithoutCreate(t *testing.T) {
	r, ws := creatingFixture(t, "ws-cr-podget")
	cur := freshWs(t, r, ws.Name)
	raw := injectFaults(t, r, interceptor.Funcs{Get: failGet[*corev1.Pod]()})

	_, err := r.handleCreating(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	objAbsent(t, raw, passwordSecretName(ws.Name), &corev1.Secret{},
		"an unknown pod state must not fall into the create branch (no prerequisites, no pod)")
}

func TestHandleCreating_PasswordSecretError_NoPodBuilt(t *testing.T) {
	r, ws := creatingFixture(t, "ws-cr-pw")
	cur := freshWs(t, r, ws.Name)
	raw := injectFaults(t, r, interceptor.Funcs{Create: failCreate[*corev1.Secret]()})

	_, err := r.handleCreating(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	objAbsent(t, raw, createdPodName(ws), &corev1.Pod{},
		"a pod built without its pw-secret volume source would sit in FailedMount")
}

func TestHandleCreating_ServiceAccountError_NoPodBuilt(t *testing.T) {
	r, ws := creatingFixture(t, "ws-cr-sa")
	require.NoError(t, r.Create(context.Background(), makePasswordSecret(ws.Name, "default")))
	cur := freshWs(t, r, ws.Name)
	raw := injectFaults(t, r, interceptor.Funcs{Create: failCreate[*corev1.ServiceAccount]()})

	_, err := r.handleCreating(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	objAbsent(t, raw, createdPodName(ws), &corev1.Pod{},
		"a pod without its bootstrap SA fails CreateContainerConfigError")
}

func TestHandleCreating_LimitsBackfillPatchError_NoPodBuilt(t *testing.T) {
	r, ws := creatingFixture(t, "ws-cr-backfill")
	require.NoError(t, r.Create(context.Background(), makePasswordSecret(ws.Name, "default")))
	cur := freshWs(t, r, ws.Name)
	cur.Spec.Resources = &v1.ResourceRequirements{CPU: "500m", Memory: "1Gi"} // legacy: no limits
	r.ExplicitLimitsReady = func() bool { return false }
	raw := injectFaults(t, r, interceptor.Funcs{Patch: failPatch[*v1.Workspace]()})

	_, err := r.handleCreating(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	assert.Contains(t, err.Error(), "backfill explicit limits")
	objAbsent(t, raw, createdPodName(ws), &corev1.Pod{},
		"a legacy CR must never build at limit == request while the migration is open")
}

func TestHandleCreating_PodOwnerRefError_NoPodBuilt(t *testing.T) {
	r, ws := creatingFixture(t, "ws-cr-podowner")
	require.NoError(t, r.Create(context.Background(), makePasswordSecret(ws.Name, "default")))
	require.NoError(t, r.Create(context.Background(), &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: bootstrapSAName(ws.Name), Namespace: "default"},
	}))
	cur := freshWs(t, r, ws.Name)
	raw := injectFaults(t, r, interceptor.Funcs{})
	r.Scheme = ownerlessScheme(t)

	_, err := r.handleCreating(context.Background(), cur)
	require.Error(t, err)
	objAbsent(t, raw, createdPodName(ws), &corev1.Pod{}, "no ownerless pod")
	assert.Empty(t, storedWs(t, raw, ws.Name).Status.PodName)
}

func TestHandleCreating_PodCreateTransientError_PropagatesWithoutRefusalCondition(t *testing.T) {
	r, ws := creatingFixture(t, "ws-cr-podcreate")
	cur := freshWs(t, r, ws.Name)
	raw := injectFaults(t, r, interceptor.Funcs{Create: failCreate[*corev1.Pod]()})

	res, err := r.handleCreating(context.Background(), cur)
	require.ErrorIs(t, err, errInjected, "a transient create error is a hot retry, not an admission refusal")
	assert.Zero(t, res.RequeueAfter)
	got := storedWs(t, raw, ws.Name)
	assert.Empty(t, got.Status.PodName)
	assert.Nil(t, conditionOfType(got, v1.WorkspaceConditionPodCreateFailed),
		"only an apiserver REFUSAL surfaces PodCreateFailed")
}

func TestHandleCreating_StatusUpdateAfterPodCreate_Propagates(t *testing.T) {
	r, ws := creatingFixture(t, "ws-cr-podstatus")
	cur := freshWs(t, r, ws.Name)
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	_, err := r.handleCreating(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	objPresent(t, raw, createdPodName(ws), &corev1.Pod{}, "the pod create landed")
	assert.Empty(t, storedWs(t, raw, ws.Name).Status.PodName,
		"PodName is not recorded; the retry finds the pod by its derived name")
}

func TestHandleCreating_PodRefusedStatusError_Propagates(t *testing.T) {
	r, ws := creatingFixture(t, "ws-cr-refused")
	cur := freshWs(t, r, ws.Name)
	raw := injectFaults(t, r, interceptor.Funcs{
		Create:            refusePods(limitRangeRefusal).Create,
		SubResourceUpdate: failStatus(),
	})

	res, err := r.handleCreating(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	assert.Zero(t, res.RequeueAfter, "the refusal backoff applies only once the refusal is recorded")
	assert.Nil(t, conditionOfType(storedWs(t, raw, ws.Name), v1.WorkspaceConditionPodCreateFailed))
}

func TestHandleCreating_GenBumpRebuildStatusError_PropagatesAfterPodDelete(t *testing.T) {
	r, ws := creatingFixture(t, "ws-cr-genbump")
	pod := makeRunningPodNotReady(createdPodName(ws), "default", "10.0.0.9")
	require.NoError(t, r.Create(context.Background(), pod))
	cur := freshWs(t, r, ws.Name)
	cur.Spec.RestartGeneration = 2
	require.NoError(t, r.Update(context.Background(), cur))
	cur.Status.ObservedRestartGeneration = 1
	require.NoError(t, r.Status().Update(context.Background(), cur))
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	_, err := r.handleCreating(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	objAbsent(t, raw, pod.Name, &corev1.Pod{}, "the stale pod is deleted for the rebuild")
	assert.Equal(t, int64(1), storedWs(t, raw, ws.Name).Status.ObservedRestartGeneration,
		"the generation stays unobserved, so the retry still rebuilds")
}

func TestHandleCreating_ActiveTransitionStatusError_RollsBackRunningGauge(t *testing.T) {
	r, ws := creatingFixture(t, "ws-cr-active")
	pod := makeRunningPod(createdPodName(ws), "default", "10.0.0.10")
	require.NoError(t, r.Create(context.Background(), pod))
	cur := freshWs(t, r, ws.Name)
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	delta := gaugeDelta(t, cur.Spec.Runtime, string(cur.Spec.SecurityLevel), func() {
		_, err := r.handleCreating(context.Background(), cur)
		require.ErrorIs(t, err, errInjected)
	})
	assert.Equal(t, 0.0, delta, "WorkspacesRunning Inc must be rolled back when the Active write fails")
	assert.Equal(t, v1.WorkspacePhaseCreating, storedWs(t, raw, ws.Name).Status.Phase)
}

func TestHandleCreating_AgentdVerifyStatusError_Propagates(t *testing.T) {
	r := reconcilerWithAgentd(t)
	ws := makeWorkspace("ws-cr-agentd", "default", v1.WorkspacePhaseCreating)
	ws.Status.PVCName = "pvc-ws-cr-agentd"
	require.NoError(t, r.Create(context.Background(), ws))
	require.NoError(t, r.Create(context.Background(), makeWorkspacePod(ws, "CrashLoopBackOff", agentdExitVerifyFailed,
		"AgentdVerificationFailed: expected=aaaa got=cccc")))
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	res, err := r.handleCreating(context.Background(), ws)
	require.ErrorIs(t, err, errInjected)
	assert.Zero(t, res.RequeueAfter, "the slow verify requeue applies only once the condition is persisted")
	assert.Nil(t, conditionOfType(storedWs(t, raw, ws.Name), v1.WorkspaceConditionAgentdVerified))
}

func TestHandleCreating_OpencodeVerifyStatusError_Propagates(t *testing.T) {
	r := reconcilerWithOpencode(t)
	ws := makeWorkspace("ws-cr-oc", "default", v1.WorkspacePhaseCreating)
	ws.Status.PVCName = "pvc-ws-cr-oc"
	require.NoError(t, r.Create(context.Background(), ws))
	pod := makeWorkspacePod(ws, "CrashLoopBackOff", opencodeExitVerifyFailed, "OpencodeVerificationFailed: expected=cccc got=eeee")
	require.NoError(t, r.Create(context.Background(), withOpencodeOverlayMarker(pod)))
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	res, err := r.handleCreating(context.Background(), ws)
	require.ErrorIs(t, err, errInjected)
	assert.Zero(t, res.RequeueAfter)
	assert.Nil(t, conditionOfType(storedWs(t, raw, ws.Name), v1.WorkspaceConditionOpencodeVerified))
}

func TestHandleCreating_PiVerifyStatusError_Propagates(t *testing.T) {
	r := reconcilerWithPi(t)
	ws := makeWorkspace("ws-cr-pi", "default", v1.WorkspacePhaseCreating)
	ws.Status.PVCName = "pvc-ws-cr-pi"
	require.NoError(t, r.Create(context.Background(), ws))
	pod := makeWorkspacePod(ws, "CrashLoopBackOff", piExitVerifyFailed, "PiVerificationFailed: expected=eeee got=aaaa")
	require.NoError(t, r.Create(context.Background(), withPiOverlayMarker(withOpencodeOverlayMarker(pod))))
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	res, err := r.handleCreating(context.Background(), ws)
	require.ErrorIs(t, err, errInjected)
	assert.Zero(t, res.RequeueAfter)
	assert.Nil(t, conditionOfType(storedWs(t, raw, ws.Name), v1.WorkspaceConditionPiVerified))
}

func TestHandleCreating_PlatformBootStatusError_Propagates(t *testing.T) {
	ws := makeWorkspace("ws-cr-boot", "default", v1.WorkspacePhaseCreating)
	ws.Status.PVCName = "workspace-ws-cr-boot"
	pod := makeInitCrashLoopPod(createdPodName(ws), "default", stuckScheduledPendingTimeout+time.Hour)
	pod.Status.InitContainerStatuses[len(pod.Status.InitContainerStatuses)-1].Name = "platform-materialize"
	r := reconcilerFor(t, ws, pod)
	require.True(t, r.detectPlatformBootFailure(context.Background(), ws.DeepCopy(), pod),
		"fixture must be one the platform-boot detector owns")
	cur := freshWs(t, r, ws.Name)
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	res, err := r.handleCreating(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	assert.Zero(t, res.RequeueAfter)
	assert.Nil(t, conditionOfTypeLocal(storedWs(t, raw, ws.Name), v1.WorkspaceConditionBootReady))
	objPresent(t, raw, pod.Name, &corev1.Pod{}, "a platform boot failure never deletes the pod")
}

func TestHandleCreating_ForceRecycleClearError_RequeuesWithoutPodBuild(t *testing.T) {
	r, ws := creatingFixture(t, "ws-cr-force")
	cur := freshWs(t, r, ws.Name)
	cur.Spec.RestartGeneration = 3
	cur.Status.ObservedRestartGeneration = 2
	cur.Annotations = map[string]string{v1.AnnotationForceRecycle: "3"}
	raw := injectFaults(t, r, interceptor.Funcs{Get: failGet[*v1.Workspace]()})

	res, err := r.handleCreating(context.Background(), cur)
	require.NoError(t, err, "a failed marker clear is logged and requeued, never surfaced")
	assert.True(t, res.Requeue)
	objAbsent(t, raw, createdPodName(ws), &corev1.Pod{},
		"no pod build while the force marker is still on the object")
}

func TestHandleCreating_UnboundGateStatusError_Propagates(t *testing.T) {
	ws := makeWorkspace("ws-cr-unbound", "default", v1.WorkspacePhaseCreating)
	ws.Annotations = map[string]string{v1.AnnotationHarnessUnbound: "true"}
	ws.Spec.Harness = ""
	r := reconcilerFor(t, ws)
	cur := freshWs(t, r, ws.Name)
	require.True(t, bornUnbound(cur), "precondition: a born-unbound workspace")
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	_, err := r.handleCreating(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	assert.Equal(t, "waiting for harness selection", cur.Status.Message, "precondition: the gate arm fired")
	objAbsent(t, raw, createdPodName(ws), &corev1.Pod{}, "an unbound workspace never builds a pod")
	assert.Nil(t, conditionOfType(storedWs(t, raw, ws.Name), v1.WorkspaceConditionHarnessBindingPending))
}
