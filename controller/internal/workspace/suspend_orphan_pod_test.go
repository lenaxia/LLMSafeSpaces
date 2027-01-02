// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// failFirstPodDelete fails the first n pod deletes.
func failFirstPodDelete(n int) (interceptor.Funcs, *int) {
	calls := 0
	return interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if _, isPod := obj.(*corev1.Pod); isPod {
				calls++
				if calls <= n {
					return errors.New("injected pod delete failure")
				}
			}
			return c.Delete(ctx, obj, opts...)
		},
	}, &calls
}

// LC1 (B-G4): handleSuspending must not commit Suspended when the pod
// delete fails; the error propagates and the next pass heals it.
func TestSuspending_PodDeleteFailurePropagatesAndHeals(t *testing.T) {
	ws := makeWorkspace("ws-lc1-susp", "default", v1.WorkspacePhaseSuspending)
	pod := makeRunningPod(podName(ws.Name, string(ws.UID)), "default", "127.0.0.1")
	f, calls := failFirstPodDelete(1)
	r, _ := reconcilerWithInterceptor(t, f, ws, pod)

	_, err := r.Reconcile(context.Background(), reqFor(ws.Name, "default"))
	require.Error(t, err)
	assert.Equal(t, 1, *calls)
	got := &v1.Workspace{}
	require.NoError(t, r.Get(context.Background(), types.NamespacedName{Name: ws.Name, Namespace: "default"}, got))
	assert.Equal(t, v1.WorkspacePhaseSuspending, got.Status.Phase)
	assert.True(t, podExists(t, r, pod.Name))

	_, err = r.Reconcile(context.Background(), reqFor(ws.Name, "default"))
	require.NoError(t, err)
	require.NoError(t, r.Get(context.Background(), types.NamespacedName{Name: ws.Name, Namespace: "default"}, got))
	assert.Equal(t, v1.WorkspacePhaseSuspended, got.Status.Phase)
	assert.False(t, podExists(t, r, pod.Name))
}

// LC1 (B-G4): suspendFromPreActive (Spec.Suspend on a Pending/Creating
// CR) must not commit Suspended when the pod delete fails; the phase
// stays pre-Active and the next pass heals it.
func TestPreActiveSuspend_PodDeleteFailurePropagatesAndHeals(t *testing.T) {
	for _, phase := range []v1.WorkspacePhase{v1.WorkspacePhasePending, v1.WorkspacePhaseCreating} {
		t.Run(string(phase), func(t *testing.T) {
			ws := makeWorkspace("ws-lc1-pre-"+string(phase), "default", phase)
			suspend := true
			ws.Spec.Suspend = &suspend
			pod := makeRunningPod(podName(ws.Name, string(ws.UID)), "default", "127.0.0.1")
			f, calls := failFirstPodDelete(1)
			r, _ := reconcilerWithInterceptor(t, f, ws, pod)

			_, err := r.Reconcile(context.Background(), reqFor(ws.Name, "default"))
			require.Error(t, err)
			assert.Equal(t, 1, *calls)
			got := &v1.Workspace{}
			require.NoError(t, r.Get(context.Background(), types.NamespacedName{Name: ws.Name, Namespace: "default"}, got))
			assert.Equal(t, phase, got.Status.Phase, "a failed pod delete must not advance to Suspended")
			assert.True(t, podExists(t, r, pod.Name))

			_, err = r.Reconcile(context.Background(), reqFor(ws.Name, "default"))
			require.NoError(t, err)
			require.NoError(t, r.Get(context.Background(), types.NamespacedName{Name: ws.Name, Namespace: "default"}, got))
			assert.Equal(t, v1.WorkspacePhaseSuspended, got.Status.Phase)
			assert.False(t, podExists(t, r, pod.Name))
		})
	}
}

// LC1 (B-G4, NoOrphanPod): a pod under a Suspended CR is deleted.
func TestSuspended_DeletesOrphanPod(t *testing.T) {
	ws := makeWorkspace("ws-lc1-orphan", "default", v1.WorkspacePhaseSuspended)
	pod := makeRunningPod(podName(ws.Name, string(ws.UID)), "default", "127.0.0.1")
	r := reconcilerFor(t, ws, pod)

	_, err := r.Reconcile(context.Background(), reqFor(ws.Name, "default"))
	require.NoError(t, err)
	assert.False(t, podExists(t, r, pod.Name))
}

// LC1: the orphan check runs before the resume branch, so a resume never
// adopts a stale pod.
func TestSuspended_ResumeDeletesOrphanPodFirst(t *testing.T) {
	ws := makeWorkspace("ws-lc1-resume", "default", v1.WorkspacePhaseSuspended)
	resume := false
	ws.Spec.Suspend = &resume
	pod := makeRunningPod(podName(ws.Name, string(ws.UID)), "default", "127.0.0.1")
	r := reconcilerFor(t, ws, pod)

	_, err := r.Reconcile(context.Background(), reqFor(ws.Name, "default"))
	require.NoError(t, err)
	assert.False(t, podExists(t, r, pod.Name))
	got := &v1.Workspace{}
	require.NoError(t, r.Get(context.Background(), types.NamespacedName{Name: ws.Name, Namespace: "default"}, got))
	assert.Equal(t, v1.WorkspacePhaseResuming, got.Status.Phase)
}

// LC1 (B-G10): an Active reconcile converges an existing SA's IRSA
// annotation to the current BedrockInvokeRoleArn.
func TestActive_ConvergesServiceAccountAnnotation(t *testing.T) {
	ws := makeWorkspace("ws-lc1-active-sa", "default", v1.WorkspacePhaseActive)
	ws.Status.PodName = podName(ws.Name, string(ws.UID))
	ws.Status.PodIP = "127.0.0.1"
	pod := makeRunningPod(ws.Status.PodName, "default", "127.0.0.1")
	r := reconcilerFor(t, ws, pod)
	r.BedrockInvokeRoleArn = "arn:aws:iam::111111111111:role/old"
	require.NoError(t, r.ensureWorkspaceServiceAccount(context.Background(), ws))

	r.BedrockInvokeRoleArn = "arn:aws:iam::222222222222:role/new"
	_, _ = r.Reconcile(context.Background(), reqFor(ws.Name, "default"))
	sa := &corev1.ServiceAccount{}
	require.NoError(t, r.Get(context.Background(), types.NamespacedName{Name: bootstrapSAName(ws.Name), Namespace: "default"}, sa))
	assert.Equal(t, "arn:aws:iam::222222222222:role/new", sa.Annotations[irsaRoleArnAnnotation])
}
