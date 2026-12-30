// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// makeMainCrashLoopPod is a pod whose inits all completed and whose MAIN
// (user-plane) workspace container is Waiting in CrashLoopBackOff. Pod
// RestartPolicy is Always, so the pod phase stays Running and the pod is
// never Ready.
func makeMainCrashLoopPod(name, namespace string, age time.Duration) *corev1.Pod {
	created := metav1.NewTime(time.Now().Add(-age))
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, CreationTimestamp: created},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			PodIP: "10.0.0.9",
			Conditions: []corev1.PodCondition{
				{Type: corev1.PodScheduled, Status: corev1.ConditionTrue},
				{Type: corev1.PodReady, Status: corev1.ConditionFalse},
			},
			InitContainerStatuses: []corev1.ContainerStatus{
				{Name: "platform-init", State: corev1.ContainerState{
					Terminated: &corev1.ContainerStateTerminated{Reason: "Completed", ExitCode: 0},
				}},
			},
			ContainerStatuses: []corev1.ContainerStatus{
				{Name: "workspace", Ready: false,
					State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
					LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
						Reason: "Error", ExitCode: 1,
					}},
					RestartCount: 40},
			},
		},
	}
}

// TestReconcile_Creating_MainCrashLoop_BeyondTimeout_EntersRecovery: the
// WorkspaceLifecycle model's CreateResolves counterexample. A workspace
// whose main container crash-loops (at first boot, or after handleActive's
// crashloop branch funneled it back to Creating WITHOUT deleting the pod)
// must not sit in Creating forever with no condition and no recovery.
func TestReconcile_Creating_MainCrashLoop_BeyondTimeout_EntersRecovery(t *testing.T) {
	ws := makeWorkspace("ws-mcl", "default", v1.WorkspacePhaseCreating)
	ws.Status.PVCName = "workspace-ws-mcl"
	pn := podName("ws-mcl", string(ws.UID))
	r := reconcilerFor(t, ws, makeMainCrashLoopPod(pn, "default", 12*time.Hour))

	for i := 0; i < 5; i++ {
		_, err := r.Reconcile(context.Background(), reqFor("ws-mcl", "default"))
		require.NoError(t, err)
	}
	updated := &v1.Workspace{}
	require.NoError(t, r.Get(context.Background(), types.NamespacedName{Name: "ws-mcl", Namespace: "default"}, updated))
	assert.GreaterOrEqual(t, updated.Status.ConsecutiveFailures, int32(1),
		"a main-container crashloop in Creating must engage recovery")
	assert.Equal(t, string(FailureClassProcess), updated.Status.LastFailureClass)
	podErr := r.Get(context.Background(), types.NamespacedName{Name: pn, Namespace: "default"}, &corev1.Pod{})
	assert.Error(t, podErr, "the crash-looping pod must be deleted so the rebuild runs")
}

// TestReconcile_Creating_MainCrashLoop_BelowTimeout_NoRecovery is the
// false-positive guard: a young crash loop (a slow dependency at boot)
// keeps waiting for the kubelet's own restarts.
func TestReconcile_Creating_MainCrashLoop_BelowTimeout_NoRecovery(t *testing.T) {
	ws := makeWorkspace("ws-mcl-young", "default", v1.WorkspacePhaseCreating)
	ws.Status.PVCName = "workspace-ws-mcl-young"
	pn := podName("ws-mcl-young", string(ws.UID))
	r := reconcilerFor(t, ws, makeMainCrashLoopPod(pn, "default", 2*time.Minute))

	_, err := r.Reconcile(context.Background(), reqFor("ws-mcl-young", "default"))
	require.NoError(t, err)
	updated := &v1.Workspace{}
	require.NoError(t, r.Get(context.Background(), types.NamespacedName{Name: "ws-mcl-young", Namespace: "default"}, updated))
	assert.Equal(t, int32(0), updated.Status.ConsecutiveFailures)
	assert.Equal(t, v1.WorkspacePhaseCreating, updated.Status.Phase)
	require.NoError(t, r.Get(context.Background(), types.NamespacedName{Name: pn, Namespace: "default"}, &corev1.Pod{}),
		"a young crash loop keeps its pod")
}

func TestMainContainerCrashLooping_IgnoresPlatformContainers(t *testing.T) {
	pod := makeMainCrashLoopPod("p", "default", time.Hour)
	assert.True(t, mainContainerCrashLooping(pod))
	pod.Status.ContainerStatuses[0].Name = "agentd"
	assert.False(t, mainContainerCrashLooping(pod),
		"platform containers are surfaced by detectPlatformBootFailure, not recovered")
	pod.Status.ContainerStatuses[0].Name = "workspace"
	pod.Status.ContainerStatuses[0].State = corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	assert.False(t, mainContainerCrashLooping(pod))
}
