// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// The 2026-12-27 57d76dfa incident: a pi workspace on a controller
// running with agentdSidecar.enabled=false. buildPod's harness check
// refused it, the refusal went to enterRecovery(Configuration), the
// workspace hit RecoveryExhausted and retried every 5 minutes forever,
// and the API answered every session with workspace_timeout — the reason
// reached nobody.

func piBuildFixture(t *testing.T, name string) (*v1.Workspace, []runtime.Object) {
	t.Helper()
	ws := makeWorkspace(name, "default", v1.WorkspacePhaseCreating)
	ws.Spec.Harness = v1.HarnessPi
	ws.Status.PVCName = "workspace-" + name
	pvc := makeBoundPVC("workspace-"+name, "default", ws.UID)
	pwSecret := makePasswordSecret(name, "default")
	rte := &v1.RuntimeEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "python-3.11"},
		Spec:       v1.RuntimeEnvironmentSpec{Image: "ghcr.io/test/python:3.11", Language: "python", Version: "3.11"},
	}
	return ws, []runtime.Object{pvc, pwSecret, rte}
}

// statusWriteCounter counts Workspace status-subresource writes.
func statusWriteCounter(writes *int) interceptor.Funcs {
	return interceptor.Funcs{
		SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			if _, ok := obj.(*v1.Workspace); ok && sub == "status" {
				*writes++
			}
			return c.SubResource(sub).Update(ctx, obj, opts...)
		},
	}
}

func sidecarRefusal(t *testing.T, r *WorkspaceReconciler, ws *v1.Workspace) string {
	t.Helper()
	err := r.validateWorkspaceHarness(ws)
	require.Error(t, err)
	return err.Error()
}

func TestReconcile_Creating_UnbuildableHarness_SurfacesPodBuildFailedAndParks(t *testing.T) {
	ws, objs := piBuildFixture(t, "ws-pi-nosidecar")
	writes := 0
	r, _ := reconcilerWithInterceptor(t, statusWriteCounter(&writes), append(objs, ws)...)
	r.AgentdSidecarEnabled = false // ops-prod's configuration

	result, err := r.Reconcile(context.Background(), reqFor(ws.Name, "default"))
	require.NoError(t, err, "a configuration refusal is surfaced on status, not returned as a retried error")
	assert.Equal(t, time.Duration(0), result.RequeueAfter, "parked: no timed retry")
	assert.False(t, result.Requeue, "parked: no immediate requeue")
	require.Positive(t, writes, "the first pass records the condition")

	got := &v1.Workspace{}
	require.NoError(t, r.Get(context.Background(), k8stypes.NamespacedName{Name: ws.Name, Namespace: "default"}, got))
	c := findCondition(got, v1.WorkspaceConditionPodBuildFailed)
	require.NotNil(t, c, "PodBuildFailed must be persisted")
	assert.Equal(t, "True", c.Status)
	assert.Equal(t, "ConfigurationError", c.Reason)
	want := sidecarRefusal(t, r, got)
	assert.Equal(t, want, c.Message, "the controller's error rides verbatim")
	assert.Contains(t, c.Message, "agentdSidecar.enabled")
	assert.Equal(t, "pod build failed: "+want, got.Status.Message)
	// No enterRecovery side effects.
	assert.Equal(t, int32(0), got.Status.ConsecutiveFailures)
	assert.Empty(t, got.Status.LastFailureClass)
	assert.Nil(t, got.Status.NextRetryAt)
	assert.Nil(t, findCondition(got, v1.WorkspaceConditionRecoveryExhausted))
	// No pod.
	pods := &corev1.PodList{}
	require.NoError(t, r.List(context.Background(), pods, client.InNamespace("default")))
	assert.Empty(t, pods.Items)

	// Second pass: identical record → zero status writes (each write fires
	// a watch event; the Workspace watch has no predicate).
	writes = 0
	result, err = r.Reconcile(context.Background(), reqFor(ws.Name, "default"))
	require.NoError(t, err)
	assert.Equal(t, 0, writes, "an unchanged PodBuildFailed must not be re-written")
	assert.Equal(t, time.Duration(0), result.RequeueAfter)
	assert.False(t, result.Requeue)
}

// A workspace that cycled recovery under the pre-fix behavior (6
// failures, RecoveryExhausted, a NextRetryAt that has elapsed) converges:
// the next pass records PodBuildFailed, ends the recovery episode, and
// parks.
func TestReconcile_Creating_UnbuildableHarness_ConvergesFromOldRecoveryLoop(t *testing.T) {
	ws, objs := piBuildFixture(t, "ws-pi-looping")
	past := metav1.NewTime(time.Now().Add(-time.Minute))
	ws.Status.ConsecutiveFailures = 6
	ws.Status.LastFailureClass = string(FailureClassConfiguration)
	ws.Status.LastFailureAt = &past
	ws.Status.NextRetryAt = &past
	ws.Status.Conditions = append(ws.Status.Conditions, v1.WorkspaceCondition{
		Type: v1.WorkspaceConditionRecoveryExhausted, Status: "True", Reason: v1.ReasonRecoveryExhausted,
		Message: "recovery exhausted", LastTransitionTime: metav1.Now(),
	})
	writes := 0
	r, _ := reconcilerWithInterceptor(t, statusWriteCounter(&writes), append(objs, ws)...)

	result, err := r.Reconcile(context.Background(), reqFor(ws.Name, "default"))
	require.NoError(t, err)
	assert.Equal(t, time.Duration(0), result.RequeueAfter)

	got := &v1.Workspace{}
	require.NoError(t, r.Get(context.Background(), k8stypes.NamespacedName{Name: ws.Name, Namespace: "default"}, got))
	c := findCondition(got, v1.WorkspaceConditionPodBuildFailed)
	require.NotNil(t, c)
	assert.Equal(t, "True", c.Status)
	assert.Equal(t, int32(0), got.Status.ConsecutiveFailures, "the recovery episode ends: parked, not recovering")
	assert.Nil(t, got.Status.NextRetryAt)
	assert.Nil(t, findCondition(got, v1.WorkspaceConditionRecoveryExhausted))

	writes = 0
	_, err = r.Reconcile(context.Background(), reqFor(ws.Name, "default"))
	require.NoError(t, err)
	assert.Equal(t, 0, writes, "converged: the next pass writes nothing")
}

// The fix lands (the operator enables the sidecar and restarts the
// controller): the parked workspace builds its pod and the condition
// clears.
func TestReconcile_Creating_PodBuildFailed_ClearedWhenSidecarEnabled(t *testing.T) {
	ws, objs := piBuildFixture(t, "ws-pi-fixed")
	ws.Status.Conditions = append(ws.Status.Conditions, v1.WorkspaceCondition{
		Type: v1.WorkspaceConditionPodBuildFailed, Status: "True", Reason: v1.ReasonPodBuildConfigurationError,
		Message: "workspace harness \"pi\" requires the agentd sidecar topology", LastTransitionTime: metav1.Now(),
	})
	ws.Status.Message = "pod build failed: workspace harness \"pi\" requires the agentd sidecar topology"
	r, _ := reconcilerWithInterceptor(t, interceptor.Funcs{}, append(objs, ws)...)
	r.AgentdSidecarEnabled = true

	_, err := r.Reconcile(context.Background(), reqFor(ws.Name, "default"))
	require.NoError(t, err)

	pod := &corev1.Pod{}
	require.NoError(t, r.Get(context.Background(), k8stypes.NamespacedName{Name: podName(ws.Name, string(ws.UID)), Namespace: "default"}, pod),
		"with the sidecar on, the pi pod builds")
	got := &v1.Workspace{}
	require.NoError(t, r.Get(context.Background(), k8stypes.NamespacedName{Name: ws.Name, Namespace: "default"}, got))
	c := findCondition(got, v1.WorkspaceConditionPodBuildFailed)
	require.NotNil(t, c)
	assert.Equal(t, "False", c.Status, "a successful build clears the condition")
	assert.NotContains(t, got.Status.Message, "pod build failed")
}

// validateWorkspaceHarness's refusals are TYPED deterministic
// configuration errors (handleCreating keys on errors.As).
func TestValidateWorkspaceHarness_ReturnsPodBuildConfigError(t *testing.T) {
	r := reconcilerWithAllOverlays(t, false)
	err := r.validateWorkspaceHarness(piHarnessWorkspace(t))
	var cfgErr *podBuildConfigError
	require.True(t, errors.As(err, &cfgErr), "got %T", err)
}

// --- publisher ---------------------------------------------------------------
