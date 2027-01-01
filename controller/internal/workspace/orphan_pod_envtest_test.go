//go:build envtest

// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// orphan_pod_envtest_test.go — LC1 (consolidation design §4, B-G4 and
// B-G10) against a REAL Kubernetes API server.
//
//   OP-1  a pod-delete failure during Suspending is healed within one
//         requeue: the failing pass returns the error (controller-runtime
//         requeues) and leaves the phase Suspending; the next pass deletes
//         the pod and commits Suspended. Before LC1 the error was dropped
//         and the CR parked Suspended over a running pod (NoOrphanPod,
//         NEG_SuspendIgnoresPodDelete).
//   OP-2  a pod present under a Suspended CR (a lost delete, an
//         out-of-band recreate) is deleted on the next Suspended reconcile.
//   OP-3  changing BedrockInvokeRoleArn updates the existing per-workspace
//         SA's IRSA annotation on the next reconcile, and clearing it
//         removes the annotation (B-G10: the SA used to be create-only).
//
// Run: go test ./controller/internal/workspace/ -tags envtest -run TestEnvtestLC1
// Requires KUBEBUILDER_ASSETS (see .github/workflows/envtest.yml).

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// createLC1Workspace stores a current-schema workspace and moves its status
// to phase through the status subresource. Returns the stored object.
func createLC1Workspace(t *testing.T, c client.Client, name string, phase v1.WorkspacePhase) *v1.Workspace {
	t.Helper()
	ctx := context.Background()
	ws := makeWorkspace(name, "default", phase)
	ws.UID = ""
	ws.ResourceVersion = ""
	ws.CreationTimestamp = metav1.Time{}
	ws.Spec.Runtime = "ghcr.io/test/python:3.11"
	require.NoError(t, c.Create(ctx, ws))
	stored := &v1.Workspace{}
	require.NoError(t, c.Get(ctx, types.NamespacedName{Name: name, Namespace: "default"}, stored))
	stored.Status.Phase = phase
	if phase == v1.WorkspacePhaseSuspended {
		now := metav1.Now()
		stored.Status.SuspendedAt = &now
	}
	require.NoError(t, c.Status().Update(ctx, stored))
	require.NoError(t, c.Get(ctx, types.NamespacedName{Name: name, Namespace: "default"}, stored))
	return stored
}

// createLC1Pod stores the workspace's pod (unscheduled, so a delete removes
// it at once — there is no kubelet in envtest).
func createLC1Pod(t *testing.T, c client.Client, ws *v1.Workspace) string {
	t.Helper()
	name := podName(ws.Name, string(ws.UID))
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name: "workspace", Image: "ghcr.io/test/python:3.11",
		}}},
	}
	require.NoError(t, c.Create(context.Background(), pod))
	return name
}

func lc1PodExists(t *testing.T, c client.Client, name string) bool {
	t.Helper()
	err := c.Get(context.Background(), types.NamespacedName{Name: name, Namespace: "default"}, &corev1.Pod{})
	if apierrors.IsNotFound(err) {
		return false
	}
	require.NoError(t, err)
	return true
}

// failPodDeletes wraps the real client so the first n pod deletes fail.
func failPodDeletes(c client.WithWatch, n int) (client.WithWatch, *int) {
	calls := 0
	return interceptor.NewClient(c, interceptor.Funcs{
		Delete: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if _, isPod := obj.(*corev1.Pod); isPod {
				calls++
				if calls <= n {
					return errors.New("injected pod delete failure")
				}
			}
			return cl.Delete(ctx, obj, opts...)
		},
	}), &calls
}

func TestEnvtestLC1_SuspendPodDeleteFailureHealsInOneRequeue(t *testing.T) {
	cfg := startEnvtest(t)
	r, _ := lifecycleReconciler(t, cfg)
	real, err := client.NewWithWatch(cfg, client.Options{Scheme: r.Scheme})
	require.NoError(t, err)
	wrapped, deletes := failPodDeletes(real, 1)
	r.Client = wrapped
	ctx := context.Background()

	ws := createLC1Workspace(t, real, "ws-lc1-suspend", v1.WorkspacePhaseSuspending)
	pod := createLC1Pod(t, real, ws)

	// Pass 1: the delete fails. The error is returned (requeue) and the
	// phase does NOT advance over the live pod.
	_, err = r.Reconcile(ctx, reqFor(ws.Name, "default"))
	require.Error(t, err, "a pod-delete failure must propagate so controller-runtime requeues")
	assert.Equal(t, 1, *deletes)
	assert.Equal(t, v1.WorkspacePhaseSuspending, getLifecycleWs(t, real, ws.Name).Status.Phase,
		"the phase must stay Suspending while the pod may still run")
	assert.True(t, lc1PodExists(t, real, pod))

	// Pass 2 (the requeue): healed.
	_, err = r.Reconcile(ctx, reqFor(ws.Name, "default"))
	require.NoError(t, err)
	assert.False(t, lc1PodExists(t, real, pod), "the requeue deletes the pod")
	got := getLifecycleWs(t, real, ws.Name)
	assert.Equal(t, v1.WorkspacePhaseSuspended, got.Status.Phase)
	assert.Empty(t, got.Status.PodName)
}

func TestEnvtestLC1_SuspendedReconcileDeletesOrphanPod(t *testing.T) {
	cfg := startEnvtest(t)
	r, _ := lifecycleReconciler(t, cfg)
	c := r.Client
	ctx := context.Background()

	ws := createLC1Workspace(t, c, "ws-lc1-orphan", v1.WorkspacePhaseSuspended)
	pod := createLC1Pod(t, c, ws)

	_, err := r.Reconcile(ctx, reqFor(ws.Name, "default"))
	require.NoError(t, err)
	assert.False(t, lc1PodExists(t, c, pod), "a pod under a Suspended CR is deleted on the next reconcile")
	assert.Equal(t, v1.WorkspacePhaseSuspended, getLifecycleWs(t, c, ws.Name).Status.Phase)

	// A failing delete under Suspended propagates too (requeue), and the
	// following pass heals it.
	pod = createLC1Pod(t, c, ws)
	real, err := client.NewWithWatch(cfg, client.Options{Scheme: r.Scheme})
	require.NoError(t, err)
	wrapped, _ := failPodDeletes(real, 1)
	r.Client = wrapped
	_, err = r.Reconcile(ctx, reqFor(ws.Name, "default"))
	require.Error(t, err)
	assert.True(t, lc1PodExists(t, c, pod))
	_, err = r.Reconcile(ctx, reqFor(ws.Name, "default"))
	require.NoError(t, err)
	assert.False(t, lc1PodExists(t, c, pod))
}

func TestEnvtestLC1_BedrockRoleArnChangeUpdatesExistingSA(t *testing.T) {
	cfg := startEnvtest(t)
	r, _ := lifecycleReconciler(t, cfg)
	c := r.Client
	ctx := context.Background()

	ws := createLC1Workspace(t, c, "ws-lc1-irsa", v1.WorkspacePhaseSuspended)
	r.BedrockInvokeRoleArn = "arn:aws:iam::111111111111:role/old"
	require.NoError(t, r.ensureWorkspaceServiceAccount(ctx, ws))

	saKey := types.NamespacedName{Name: bootstrapSAName(ws.Name), Namespace: "default"}
	sa := &corev1.ServiceAccount{}
	require.NoError(t, c.Get(ctx, saKey, sa))
	assert.Equal(t, "arn:aws:iam::111111111111:role/old", sa.Annotations[irsaRoleArnAnnotation])
	// An annotation the controller does not own must survive convergence.
	sa.Annotations["example.com/keep"] = "yes"
	require.NoError(t, c.Update(ctx, sa))

	// The instance config changes (a controller restart with a new flag).
	r.BedrockInvokeRoleArn = "arn:aws:iam::222222222222:role/new"
	_, err := r.Reconcile(ctx, reqFor(ws.Name, "default"))
	require.NoError(t, err)
	require.NoError(t, c.Get(ctx, saKey, sa))
	assert.Equal(t, "arn:aws:iam::222222222222:role/new", sa.Annotations[irsaRoleArnAnnotation],
		"the next reconcile updates the existing SA's IRSA annotation")
	assert.Equal(t, "yes", sa.Annotations["example.com/keep"])
	require.NotNil(t, sa.AutomountServiceAccountToken)
	assert.False(t, *sa.AutomountServiceAccountToken)

	// Clearing the role removes the annotation.
	r.BedrockInvokeRoleArn = ""
	_, err = r.Reconcile(ctx, reqFor(ws.Name, "default"))
	require.NoError(t, err)
	require.NoError(t, c.Get(ctx, saKey, sa))
	assert.NotContains(t, sa.Annotations, irsaRoleArnAnnotation)
	assert.Equal(t, "yes", sa.Annotations["example.com/keep"])
}
