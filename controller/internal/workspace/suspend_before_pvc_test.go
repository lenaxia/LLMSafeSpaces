// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// Finding L7 (WorkspaceLifecycle.tla): a workspace suspended in Pending
// before its PVC existed resumed into a pod with claimName "" that the
// apiserver refuses forever. The real-apiserver leg is
// suspend_before_pvc_envtest_test.go; these pin the three seams.

import (
	"context"
	stderrors "errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// buildPod never produces a pod with an empty claimName.
func TestBuildPod_RefusesEmptyPVCName(t *testing.T) {
	ws := makeWorkspace("ws-l7-build", "default", v1.WorkspacePhaseCreating)
	ws.Spec.Runtime = "ghcr.io/test/python:3.11"
	r := reconcilerFor(t, ws)

	pod, err := r.buildPod(context.Background(), ws)
	assert.Nil(t, pod)
	assert.True(t, stderrors.Is(err, errPVCNameUnset), "err = %v", err)

	ws.Status.PVCName = "workspace-" + ws.Name
	pod, err = r.buildPod(context.Background(), ws)
	require.NoError(t, err)
	for _, vol := range pod.Spec.Volumes {
		if vol.Name == "workspace" {
			assert.Equal(t, "workspace-"+ws.Name, vol.PersistentVolumeClaim.ClaimName)
		}
	}
}

// handleResuming converges the PVC before Creating: no PVC → the PVC is
// created and the phase stays Resuming; bound → Creating with PVCName.
func TestResuming_SuspendedBeforePVC_ConvergesPVCFirst(t *testing.T) {
	ws := makeWorkspace("ws-l7-resume", "default", v1.WorkspacePhaseResuming)
	suspendedAt := metav1.Now()
	ws.Status.SuspendedAt = &suspendedAt
	r := reconcilerFor(t, ws, makePasswordSecret(ws.Name, "default"))
	ctx := context.Background()
	pvcKey := types.NamespacedName{Name: "workspace-" + ws.Name, Namespace: "default"}

	_, err := r.Reconcile(ctx, reqFor(ws.Name, "default"))
	require.NoError(t, err)
	pvc := &corev1.PersistentVolumeClaim{}
	require.NoError(t, r.Get(ctx, pvcKey, pvc), "resume creates the missing PVC")
	got := getWs(t, r, ws.Name)
	assert.Equal(t, v1.WorkspacePhaseResuming, got.Status.Phase, "no Creating before the PVC exists")
	assert.Equal(t, pvcKey.Name, got.Status.PVCName)
	require.NotNil(t, got.Status.ResumedAt, "the resume anchor is stamped on the first pass")
	firstResumedAt := got.Status.ResumedAt.DeepCopy()

	// The PVC binds; the next pass proceeds.
	pvc.Status.Phase = corev1.ClaimBound
	require.NoError(t, r.Status().Update(ctx, pvc))
	_, err = r.Reconcile(ctx, reqFor(ws.Name, "default"))
	require.NoError(t, err)
	got = getWs(t, r, ws.Name)
	assert.Equal(t, v1.WorkspacePhaseCreating, got.Status.Phase)
	assert.Equal(t, pvcKey.Name, got.Status.PVCName)
	assert.Nil(t, got.Status.SuspendedAt)
	assert.True(t, got.Status.ResumedAt.Equal(firstResumedAt), "the anchor is not restamped while converging")
}

// The build-time refusal: a workspace in Creating without a PVC name is
// surfaced (VolumeNotProvisioned) and sent back to Pending, which adopts
// the PVC; the next build mounts it and clears the condition.
func TestCreating_EmptyPVCName_SurfacesAndHealsThroughPending(t *testing.T) {
	ws := makeWorkspace("ws-l7-creating", "default", v1.WorkspacePhaseCreating)
	ws.Spec.Runtime = "ghcr.io/test/python:3.11"
	ws.Finalizers = []string{WorkspaceFinalizer}
	pvc := makeBoundPVC("workspace-"+ws.Name, "default", ws.UID)
	r := reconcilerFor(t, ws, pvc, makePasswordSecret(ws.Name, "default"))
	ctx := context.Background()
	pn := podName(ws.Name, string(ws.UID))

	_, err := r.Reconcile(ctx, reqFor(ws.Name, "default"))
	require.NoError(t, err)
	assert.False(t, podExists(t, r, pn), "no pod is built with an empty claimName")
	got := getWs(t, r, ws.Name)
	assert.Equal(t, v1.WorkspacePhasePending, got.Status.Phase)
	cond := conditionOf(got, v1.WorkspaceConditionVolumeNotProvisioned)
	require.NotNil(t, cond)
	assert.Equal(t, "True", string(cond.Status))
	assert.Equal(t, v1.ReasonPVCNameUnset, cond.Reason)
	assert.Nil(t, conditionOf(got, v1.WorkspaceConditionPodBuildFailed),
		"not PodBuildFailed: the API treats that as terminal, this heals")

	for i := 0; i < 4 && !podExists(t, r, pn); i++ {
		_, err = r.Reconcile(ctx, reqFor(ws.Name, "default"))
		require.NoError(t, err)
	}
	require.True(t, podExists(t, r, pn), "Pending adopted the PVC and Creating built the pod")
	pod := &corev1.Pod{}
	require.NoError(t, r.Get(ctx, types.NamespacedName{Name: pn, Namespace: "default"}, pod))
	for _, vol := range pod.Spec.Volumes {
		if vol.Name == "workspace" {
			assert.Equal(t, "workspace-"+ws.Name, vol.PersistentVolumeClaim.ClaimName)
		}
	}
	got = getWs(t, r, ws.Name)
	cond = conditionOf(got, v1.WorkspaceConditionVolumeNotProvisioned)
	require.NotNil(t, cond)
	assert.Equal(t, "False", string(cond.Status), "cleared once the pod builds")
}
