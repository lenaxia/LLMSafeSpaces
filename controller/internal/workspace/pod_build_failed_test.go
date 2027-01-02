// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/lenaxia/llmsafespaces/controller/internal/metrics"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/types"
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

// HarnessBuildability and validateWorkspaceHarness share ONE check: for
// every harness and both topologies, the published verdict matches the
// pod builder's refusal exactly.
func TestHarnessBuildability_MatchesValidateWorkspaceHarness(t *testing.T) {
	for _, sidecar := range []bool{false, true} {
		r := reconcilerWithAllOverlays(t, sidecar)
		verdicts := r.HarnessBuildability()
		require.Contains(t, verdicts, "opencode")
		require.Contains(t, verdicts, "pi")
		for h, v := range verdicts {
			ws := newWorkspaceForSecurity(t)
			ws.Spec.Harness = v1.HarnessType(h)
			err := r.validateWorkspaceHarness(ws)
			if err == nil {
				assert.True(t, v.Buildable, "sidecar=%v harness=%s", sidecar, h)
				assert.Empty(t, v.Reason)
			} else {
				assert.False(t, v.Buildable, "sidecar=%v harness=%s", sidecar, h)
				assert.Equal(t, err.Error(), v.Reason)
			}
		}
		assert.True(t, verdicts["opencode"].Buildable)
		assert.Equal(t, sidecar, verdicts["pi"].Buildable)
		if !sidecar {
			assert.Contains(t, verdicts["pi"].Reason, "agentdSidecar.enabled")
		}
	}
}

// --- publisher ---------------------------------------------------------------

func publisherFixture(t *testing.T, writes *int, objs ...client.Object) (*HarnessCapabilityPublisher, client.Client) {
	t.Helper()
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				*writes++
				return cl.Create(ctx, obj, opts...)
			},
			Update: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				*writes++
				return cl.Update(ctx, obj, opts...)
			},
		}).Build()
	return &HarnessCapabilityPublisher{
		Client: c, Reader: c, Namespaces: []string{"ws-ns"},
		Verdicts: map[string]types.HarnessBuildability{
			"opencode": {Buildable: true},
			"pi":       {Buildable: false, Reason: "needs the sidecar"},
		},
		retryBase: time.Millisecond, retryMax: time.Millisecond,
	}, c
}

func readPublished(t *testing.T, c client.Client) map[string]types.HarnessBuildability {
	t.Helper()
	cm := &corev1.ConfigMap{}
	require.NoError(t, c.Get(context.Background(), k8stypes.NamespacedName{Namespace: "ws-ns", Name: types.HarnessBuildabilityConfigMapName}, cm))
	out := map[string]types.HarnessBuildability{}
	require.NoError(t, json.Unmarshal([]byte(cm.Data[types.HarnessBuildabilityConfigMapKey]), &out))
	return out
}

func TestHarnessCapabilityPublisher_CreatesThenWritesOnlyOnChange(t *testing.T) {
	writes := 0
	p, c := publisherFixture(t, &writes)
	require.NoError(t, p.Start(context.Background()))
	assert.Equal(t, 1, writes, "absent ConfigMap → one create")
	cm := &corev1.ConfigMap{}
	require.NoError(t, c.Get(context.Background(), k8stypes.NamespacedName{Namespace: "ws-ns", Name: types.HarnessBuildabilityConfigMapName}, cm))
	assert.JSONEq(t, `{"opencode":{"buildable":true},"pi":{"buildable":false,"reason":"needs the sidecar"}}`,
		cm.Data[types.HarnessBuildabilityConfigMapKey])

	writes = 0
	require.NoError(t, p.Start(context.Background()))
	assert.Equal(t, 0, writes, "unchanged content → no write")

	p.Verdicts = map[string]types.HarnessBuildability{"opencode": {Buildable: true}, "pi": {Buildable: true}}
	require.NoError(t, p.Start(context.Background()))
	assert.Equal(t, 1, writes, "changed content → one update")
	assert.True(t, readPublished(t, c)["pi"].Buildable)
}

func TestHarnessCapabilityPublisher_RetriesFailedNamespace(t *testing.T) {
	writes := 0
	p, _ := publisherFixture(t, &writes)
	fails := 2
	inner := p.Client
	p.Client = interceptClient(t, inner, &fails)
	require.NoError(t, p.Start(context.Background()))
	assert.Equal(t, 0, fails, "the failed publish is retried until it lands")
}

// interceptClient fails the first *fails creates with a server timeout.
func interceptClient(t *testing.T, inner client.Client, fails *int) client.Client {
	t.Helper()
	return interceptor.NewClient(inner.(client.WithWatch), interceptor.Funcs{
		Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if *fails > 0 {
				*fails--
				return apierrors.NewServerTimeout(corev1.Resource("configmaps"), "create", 1)
			}
			return cl.Create(ctx, obj, opts...)
		},
	})
}

func TestHarnessCapabilityNamespaces(t *testing.T) {
	assert.Equal(t, []string{"a", "ws"}, HarnessCapabilityNamespaces([]string{"ws", "a", "ws"}, "ws", "rel"))
	assert.Equal(t, []string{"ws"}, HarnessCapabilityNamespaces(nil, "ws", "rel"))
	assert.Equal(t, []string{"rel"}, HarnessCapabilityNamespaces(nil, "", "rel"))
}

// Review r1: the parked exit from a recovery episode decrements the
// in-recovery gauge only once the status write lands. A conflicted write
// re-reads ConsecutiveFailures > 0 on the next pass; decrementing before
// the write would Dec twice for one enterRecovery Inc.
func TestReconcile_Creating_UnbuildableHarness_RecoveryGaugeDecsOnceAcrossAConflict(t *testing.T) {
	ws, objs := piBuildFixture(t, "ws-pi-conflict")
	past := metav1.NewTime(time.Now().Add(-time.Minute))
	ws.Status.ConsecutiveFailures = 3
	ws.Status.LastFailureClass = string(FailureClassConfiguration)
	ws.Status.LastFailureAt = &past
	ws.Status.NextRetryAt = &past
	failed := false
	funcs := interceptor.Funcs{
		SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			if _, ok := obj.(*v1.Workspace); ok && sub == "status" && !failed {
				failed = true
				return apierrors.NewConflict(schema.GroupResource{Group: "llmsafespaces.dev", Resource: "workspaces"}, obj.GetName(), errors.New("the object has been modified"))
			}
			return c.SubResource(sub).Update(ctx, obj, opts...)
		},
	}
	r, _ := reconcilerWithInterceptor(t, funcs, append(objs, ws)...)
	before := testutil.ToFloat64(metrics.WorkspacesInRecovery)

	_, err := r.Reconcile(context.Background(), reqFor(ws.Name, "default"))
	require.Error(t, err, "the first write conflicts")
	_, err = r.Reconcile(context.Background(), reqFor(ws.Name, "default"))
	require.NoError(t, err)

	assert.Equal(t, before-1, testutil.ToFloat64(metrics.WorkspacesInRecovery),
		"one recovery episode ends: exactly one Dec, even across a conflicted write")
}
