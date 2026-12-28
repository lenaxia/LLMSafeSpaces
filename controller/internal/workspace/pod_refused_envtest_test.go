//go:build envtest

// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// Envtest for the refused-pod path (coverage audit S8, AC3; the
// WorkspaceLifecycle model's RefusalSurfaced / CreateResolves): the
// 2026-12-27 e845e1d1 incident ("maximum cpu usage per Container is 2,
// but limit is 4") reached nobody, the UI showed "Creating" and the API
// a generic workspace_timeout. The unit pin
// (pod_create_failed_test.go) injects the refusal through a fake-client
// interceptor; this leg lets a REAL kube-apiserver's LimitRanger
// admission plugin refuse the controller's own pod, and proves the
// refusal lands on the stored CR as PodCreateFailed within a bounded
// number of reconciles, then clears once the policy is lifted.
//
// Run: go test ./controller/internal/workspace/ -tags envtest -run TestEnvtestPodRefused
// Requires KUBEBUILDER_ASSETS (see .github/workflows/envtest.yml).

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// maxReconcilesToSurface is the N in "a refused pod is surfaced within N
// reconciles": Pending→Creating is one pass, the refused Create is the
// next. The slack covers the harness-binding/finalizer passes.
const maxReconcilesToSurface = 6

func podCreateFailedCond(ws *v1.Workspace) *v1.WorkspaceCondition {
	for i := range ws.Status.Conditions {
		if ws.Status.Conditions[i].Type == v1.WorkspaceConditionPodCreateFailed {
			return &ws.Status.Conditions[i]
		}
	}
	return nil
}

func TestEnvtestPodRefused_LimitRangeSurfacesPodCreateFailed(t *testing.T) {
	cfg := startEnvtest(t)
	r, _ := lifecycleReconciler(t, cfg)
	c := r.Client
	ctx := context.Background()

	// The namespace policy: no container may exceed 10m CPU. The
	// workspace pod's explicit limit is far above it, so LimitRanger
	// refuses the Create (Forbidden) — no fake, the real plugin.
	lr := &corev1.LimitRange{
		ObjectMeta: metav1.ObjectMeta{Name: "tiny-cpu", Namespace: "default"},
		Spec: corev1.LimitRangeSpec{Limits: []corev1.LimitRangeItem{{
			Type: corev1.LimitTypeContainer,
			Max:  corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("10m")},
		}}},
	}
	require.NoError(t, c.Create(ctx, lr))

	ws := makeWorkspace("ws-refused-envtest", "default", v1.WorkspacePhasePending)
	ws.Spec.Runtime = "ghcr.io/test/python:3.11" // explicit ref: no RuntimeEnvironment lookup
	ws.ResourceVersion = ""
	require.NoError(t, c.Create(ctx, ws))
	stored := getLifecycleWs(t, c, ws.Name)
	createLifecyclePVC(t, c, stored)

	pn := podName(stored.Name, string(stored.UID))
	surfacedAt := -1
	for i := 1; i <= maxReconcilesToSurface; i++ {
		_, err := r.Reconcile(ctx, reqFor(ws.Name, "default"))
		require.NoError(t, err, "reconcile %d: a refusal is surfaced, never returned as an error (the hot-loop shape)", i)
		if cond := podCreateFailedCond(getLifecycleWs(t, c, ws.Name)); cond != nil && cond.Status == "True" {
			surfacedAt = i
			break
		}
	}
	require.NotEqual(t, -1, surfacedAt,
		"a LimitRange-refused pod must surface PodCreateFailed=True within %d reconciles (not a perpetual, reason-less Creating)", maxReconcilesToSurface)

	t.Logf("PodCreateFailed surfaced on reconcile %d (bound %d)", surfacedAt, maxReconcilesToSurface)
	got := getLifecycleWs(t, c, ws.Name)
	cond := podCreateFailedCond(got)
	assert.Equal(t, v1.WorkspacePhaseCreating, got.Status.Phase)
	assert.Equal(t, string(metav1.StatusReasonForbidden), cond.Reason, "the apiserver's own reason")
	assert.Contains(t, cond.Message, "maximum cpu usage per Container", "the apiserver's own words reach the CR")
	assert.True(t, strings.HasPrefix(got.Status.Message, "pod creation refused: "), "status.message: %q", got.Status.Message)
	err := c.Get(ctx, types.NamespacedName{Name: pn, Namespace: "default"}, &corev1.Pod{})
	assert.True(t, apierrors.IsNotFound(err), "no pod object exists after a refusal: %v", err)

	// Parked-state discipline: a repeat refusal writes nothing (no
	// resourceVersion bump → no self-inflicted watch event hot loop).
	rv := got.ResourceVersion
	_, err = r.Reconcile(ctx, reqFor(ws.Name, "default"))
	require.NoError(t, err)
	assert.Equal(t, rv, getLifecycleWs(t, c, ws.Name).ResourceVersion, "an identical refusal must not rewrite status")

	// The operator lifts the policy: the next reconcile builds the pod and
	// flips the condition to False (CreateResolves' recovery edge).
	require.NoError(t, c.Delete(ctx, lr))
	_, err = r.Reconcile(ctx, reqFor(ws.Name, "default"))
	require.NoError(t, err)
	require.NoError(t, c.Get(ctx, types.NamespacedName{Name: pn, Namespace: "default"}, &corev1.Pod{}),
		"with the LimitRange gone the pod is created")
	healed := getLifecycleWs(t, c, ws.Name)
	cond = podCreateFailedCond(healed)
	require.NotNil(t, cond)
	assert.Equal(t, "False", string(cond.Status))
	assert.Empty(t, healed.Status.Message, "the refusal message is dropped once the pod is created")
}
