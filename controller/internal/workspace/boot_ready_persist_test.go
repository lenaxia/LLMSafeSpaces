// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// boot_ready_persist_test.go — the 2026-12-27 sidecar canary: a pod
// recreated from Active reached Active with BootReady never written.
// Pre-fix the only markBootReady call sat on Creating's
// not-yet-Ready fallthrough, which persists no status, and the
// Running+Ready branch returned before reaching it; handleActive never
// called it at all. These pins read the condition back from the API
// (the fake client), not from the in-memory object.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

func persistedBootReady(t *testing.T, r *WorkspaceReconciler, ws *v1.Workspace) *v1.WorkspaceCondition {
	t.Helper()
	got := &v1.Workspace{}
	require.NoError(t, r.Get(context.Background(), types.NamespacedName{Name: ws.Name, Namespace: ws.Namespace}, got))
	return conditionOfTypeLocal(got, v1.WorkspaceConditionBootReady)
}

func bootReadyFixture(t *testing.T, name string, phase v1.WorkspacePhase) (*WorkspaceReconciler, *v1.Workspace, *corev1.Pod) {
	t.Helper()
	r := reconcilerFor(t)
	ws := makeWorkspace(name, "default", phase)
	ws.Status.ObservedRestartGeneration = ws.Spec.RestartGeneration
	ws.Status.StartTime = &metav1.Time{}
	ws.Status.PVCName = "pvc-" + name
	require.NoError(t, r.Create(context.Background(), ws))
	require.NoError(t, r.Create(context.Background(), makePasswordSecret(name, "default")))
	pod := makeRunningPod(podName(ws.Name, string(ws.UID)), "default", "10.0.0.7")
	pod.Status.InitContainerStatuses = []corev1.ContainerStatus{
		{Name: "platform-init", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}}},
		{Name: "platform-dirs", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}}},
		{Name: "agentd", Ready: true, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
	}
	require.NoError(t, r.Create(context.Background(), pod))
	return r, ws, pod
}

// The Active path: a healthy running pod persists BootReady=True.
func TestBootReady_ActivePathPersists(t *testing.T) {
	r, ws, _ := bootReadyFixture(t, "ws-bootready-active", v1.WorkspacePhaseActive)
	require.Nil(t, conditionOfTypeLocal(ws, v1.WorkspaceConditionBootReady))

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	cond := persistedBootReady(t, r, ws)
	require.NotNil(t, cond, "handleActive must persist BootReady for a clean running pod")
	require.Equal(t, "True", cond.Status)
}

// The Creating→Active transition (the recreated-pod path): the
// transition's status write carries BootReady.
func TestBootReady_CreatingToActiveTransitionPersists(t *testing.T) {
	r, ws, _ := bootReadyFixture(t, "ws-bootready-creating", v1.WorkspacePhaseCreating)

	_, err := r.handleCreating(context.Background(), ws)
	require.NoError(t, err)
	require.Equal(t, v1.WorkspacePhaseActive, ws.Status.Phase)

	cond := persistedBootReady(t, r, ws)
	require.NotNil(t, cond, "the Creating→Active write must carry BootReady")
	require.Equal(t, "True", cond.Status)
}

// Never paint a failing boot ready: a platform container whose last
// state is a non-zero exit keeps BootReady unset on the Active path.
func TestBootReady_ActivePathSkipsFailedPlatformBoot(t *testing.T) {
	r, ws, pod := bootReadyFixture(t, "ws-bootready-failed", v1.WorkspacePhaseActive)
	pod.Status.InitContainerStatuses[2].LastTerminationState = corev1.ContainerState{
		Terminated: &corev1.ContainerStateTerminated{ExitCode: 3, Message: "materialize: boom"},
	}
	require.NoError(t, r.Status().Update(context.Background(), pod))

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)
	if cond := persistedBootReady(t, r, ws); cond != nil {
		require.NotEqual(t, "True", cond.Status)
	}
}

func TestPlatformBootContainer_IncludesPlatformDirs(t *testing.T) {
	require.True(t, platformBootContainer("platform-dirs"),
		"the uid-2000 migration init is platform boot code: its failure must surface as BootReady=False")
}
