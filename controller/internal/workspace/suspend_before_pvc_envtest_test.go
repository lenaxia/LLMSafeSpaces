//go:build envtest

// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// Envtest for finding L7 (WorkspaceLifecycle.tla, PR #2662): a workspace
// suspended while still Pending — before handlePending created its PVC —
// could never resume. handlePending honours spec.suspend BEFORE the PVC
// step, so Status.PVCName stays ""; the resume path (handleSuspended →
// handleResuming → handleCreating) never ran the PVC step, and buildPod
// stamped persistentVolumeClaim.claimName: Status.PVCName = "". A real
// kube-apiserver refuses that pod (spec.volumes[0].persistentVolumeClaim.
// claimName: Required value) on every attempt: PodCreateFailed=True,
// parked forever. Born-red on pre-fix main.
//
// Run: go test ./controller/internal/workspace/ -tags envtest -run TestEnvtestSuspendBeforePVC
// Requires KUBEBUILDER_ASSETS (see .github/workflows/envtest.yml).

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// bindPVCIfPresent plays the PV controller envtest does not run: a PVC
// the controller created is marked Bound.
func bindPVCIfPresent(t *testing.T, c client.Client, name string) {
	t.Helper()
	ctx := context.Background()
	pvc := &corev1.PersistentVolumeClaim{}
	err := c.Get(ctx, types.NamespacedName{Name: name, Namespace: "default"}, pvc)
	if apierrors.IsNotFound(err) {
		return
	}
	require.NoError(t, err)
	if pvc.Status.Phase == corev1.ClaimBound {
		return
	}
	pvc.Status.Phase = corev1.ClaimBound
	require.NoError(t, c.Status().Update(ctx, pvc))
}

func TestEnvtestSuspendBeforePVC_ResumeConvergesPVCAndReachesActive(t *testing.T) {
	cfg := startEnvtest(t)
	r, _ := lifecycleReconciler(t, cfg)
	c := r.Client
	ctx := context.Background()

	// Create with spec.suspend=&true already set: the "suspend right
	// after create" / auto-suspend-races-a-slow-provision shape — the
	// first Pending pass sees the request before any PVC exists.
	ws := makeWorkspace("ws-l7-suspend-before-pvc", "default", v1.WorkspacePhasePending)
	ws.Spec.Runtime = "ghcr.io/test/python:3.11" // explicit ref: no RuntimeEnvironment lookup
	ws.ResourceVersion = ""
	suspend := true
	ws.Spec.Suspend = &suspend
	require.NoError(t, c.Create(ctx, ws))
	name := ws.Name
	pvcName := "workspace-" + name

	reconcileUntil(t, r, name, "suspend from Pending", func() bool {
		return getLifecycleWs(t, c, name).Status.Phase == v1.WorkspacePhaseSuspended
	})
	parked := getLifecycleWs(t, c, name)
	require.Empty(t, parked.Status.PVCName, "precondition: suspended before the PVC step")
	err := c.Get(ctx, types.NamespacedName{Name: pvcName, Namespace: "default"}, &corev1.PersistentVolumeClaim{})
	require.True(t, apierrors.IsNotFound(err), "precondition: no PVC exists: %v", err)

	// The API's resume: spec.suspend=&false.
	resume := false
	parked.Spec.Suspend = &resume
	require.NoError(t, c.Update(ctx, parked))

	pn := podName(name, string(parked.UID))
	deadline := time.Now().Add(60 * time.Second)
	for i := 0; ; i++ {
		got := getLifecycleWs(t, c, name)
		if cond := conditionOf(got, v1.WorkspaceConditionPodCreateFailed); cond != nil && cond.Status == "True" {
			t.Fatalf("L7: resume after a suspend-before-PVC was refused by the apiserver after %d reconciles (phase %s, status.pvcName %q): %s",
				i, got.Status.Phase, got.Status.PVCName, cond.Message)
		}
		if c.Get(ctx, types.NamespacedName{Name: pn, Namespace: "default"}, &corev1.Pod{}) == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("resume never built the pod after %d reconciles (phase %s)", i, got.Status.Phase)
		}
		_, err := r.Reconcile(ctx, reqFor(name, "default"))
		require.NoError(t, err, "reconcile %d", i)
		bindPVCIfPresent(t, c, pvcName)
		time.Sleep(50 * time.Millisecond)
	}

	pod := &corev1.Pod{}
	require.NoError(t, c.Get(ctx, types.NamespacedName{Name: pn, Namespace: "default"}, pod))
	var claim string
	for _, vol := range pod.Spec.Volumes {
		if vol.Name == "workspace" && vol.PersistentVolumeClaim != nil {
			claim = vol.PersistentVolumeClaim.ClaimName
		}
	}
	assert.Equal(t, pvcName, claim, "the pod mounts the PVC the resume converged")
	require.NoError(t, c.Get(ctx, types.NamespacedName{Name: pvcName, Namespace: "default"}, &corev1.PersistentVolumeClaim{}),
		"resume created the PVC")

	setPodRunningReady(t, c, pn, "10.42.0.21")
	reconcileUntil(t, r, name, "resume reaches Active", func() bool {
		return getLifecycleWs(t, c, name).Status.Phase == v1.WorkspacePhaseActive
	})
	got := getLifecycleWs(t, c, name)
	assert.Equal(t, pvcName, got.Status.PVCName)
	if cond := conditionOf(got, v1.WorkspaceConditionPodCreateFailed); cond != nil {
		assert.NotEqual(t, "True", string(cond.Status), "no standing refusal once Active")
	}
}
