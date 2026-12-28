// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// support_error_arms_test.go — error arms of the reconcile helpers the
// phase handlers lean on (coverage audit S8): the legacy-harness
// backfill, the one-time explicit-limits migration, the per-workspace
// egress NetworkPolicy, and the startup flag/pin validators.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// --- legacy spec.harness backfill -------------------------------------------

func legacyUnboundWs(t *testing.T, name string) (*WorkspaceReconciler, *v1.Workspace) {
	t.Helper()
	ws := makeWorkspace(name, "default", v1.WorkspacePhaseActive)
	ws.Spec.Harness = "" // legacy: no harness, no born-unbound marker
	r := reconcilerFor(t, ws)
	cur := freshWs(t, r, name)
	require.False(t, bornUnbound(cur), "precondition: legacy, not born-unbound")
	return r, cur
}

func TestHarnessBackfill_FreshReadError_HaltsAndPropagates(t *testing.T) {
	r, ws := legacyUnboundWs(t, "ws-hb-get")
	raw := injectFaults(t, r, interceptor.Funcs{Get: failGet[*v1.Workspace]()})

	handled, res, err := r.reconcileHarnessBinding(context.Background(), ws)
	require.ErrorIs(t, err, errInjected)
	assert.True(t, handled, "a failed backfill stops the pass")
	assert.True(t, res.Requeue)
	assert.Empty(t, storedWs(t, raw, ws.Name).Spec.Harness)
}

func TestHarnessBackfill_UpdateError_HaltsAndPropagates(t *testing.T) {
	r, ws := legacyUnboundWs(t, "ws-hb-update")
	raw := injectFaults(t, r, interceptor.Funcs{Update: failUpdate[*v1.Workspace]()})

	handled, _, err := r.reconcileHarnessBinding(context.Background(), ws)
	require.ErrorIs(t, err, errInjected)
	assert.True(t, handled)
	assert.Empty(t, storedWs(t, raw, ws.Name).Spec.Harness, "the stamp did not land")
}

func TestHarnessBackfill_VerifyReadError_HaltsAndPropagates(t *testing.T) {
	r, ws := legacyUnboundWs(t, "ws-hb-verify")
	raw := injectFaults(t, r, interceptor.Funcs{Get: failGetAfter[*v1.Workspace](1)})

	handled, _, err := r.reconcileHarnessBinding(context.Background(), ws)
	require.ErrorIs(t, err, errInjected, "an unverifiable stamp is not reported as landed")
	assert.True(t, handled)
	assert.Equal(t, v1.HarnessOpencode, storedWs(t, raw, ws.Name).Spec.Harness,
		"precondition: the write itself landed; only the verify read failed")
}

// --- one-time explicit-limits migration -------------------------------------

func backfillWithFaults(t *testing.T, f interceptor.Funcs, objs ...client.Object) (*LegacyLimitsBackfill, client.Client) {
	t.Helper()
	raw := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).Build()
	c := interceptor.NewClient(raw, f)
	return newBackfill(t, c), raw
}

func markerAbsent(t *testing.T, raw client.Client) {
	t.Helper()
	objAbsentNS(t, raw, migrationNS, LimitsMigrationConfigMap, &corev1.ConfigMap{}, "no marker may be recorded after a failed pass")
}

func objAbsentNS(t *testing.T, raw client.Client, ns, name string, obj client.Object, msg string) {
	t.Helper()
	err := raw.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: name}, obj)
	require.True(t, apierrors.IsNotFound(err), "%s (got err=%v)", msg, err)
}

func TestLimitsBackfill_MarkerReadError_NotDone(t *testing.T) {
	b, raw := backfillWithFaults(t, interceptor.Funcs{Get: failGet[*corev1.ConfigMap]()})

	done, err := b.runOnce(context.Background())
	require.ErrorIs(t, err, errInjected)
	assert.Contains(t, err.Error(), "read migration marker")
	assert.False(t, done)
	markerAbsent(t, raw)
}

func TestLimitsBackfill_ListError_NotDone(t *testing.T) {
	legacy := legacyWS("ws-lb-list", &v1.ResourceRequirements{CPU: "500m", Memory: "1Gi"})
	b, raw := backfillWithFaults(t, interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*v1.WorkspaceList); ok {
				return errInjected
			}
			return c.List(ctx, list, opts...)
		},
	}, legacy)

	done, err := b.runOnce(context.Background())
	require.ErrorIs(t, err, errInjected)
	assert.Contains(t, err.Error(), "list workspaces")
	assert.False(t, done)
	markerAbsent(t, raw)
}

func TestLimitsBackfill_WorkspaceReadError_CountsTransient(t *testing.T) {
	legacy := legacyWS("ws-lb-get", &v1.ResourceRequirements{CPU: "500m", Memory: "1Gi"})
	b, raw := backfillWithFaults(t, interceptor.Funcs{Get: failGet[*v1.Workspace]()}, legacy)

	done, err := b.runOnce(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed transiently")
	assert.False(t, done)
	markerAbsent(t, raw)
}

func TestLimitsBackfill_MarkerCreateError_NotDone(t *testing.T) {
	b, raw := backfillWithFaults(t, interceptor.Funcs{Create: failCreate[*corev1.ConfigMap]()})

	done, err := b.runOnce(context.Background())
	require.ErrorIs(t, err, errInjected)
	assert.Contains(t, err.Error(), "record migration marker")
	assert.False(t, done, "the gate must stay closed until the marker lands")
	markerAbsent(t, raw)
}

func TestLimitsBackfill_MarkerUpdateError_NotDone(t *testing.T) {
	marker := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: migrationNS, Name: LimitsMigrationConfigMap},
		Data:       map[string]string{"other": "x"},
	}
	b, raw := backfillWithFaults(t, interceptor.Funcs{Update: failUpdate[*corev1.ConfigMap]()}, marker)

	done, err := b.runOnce(context.Background())
	require.ErrorIs(t, err, errInjected)
	assert.Contains(t, err.Error(), "record migration marker")
	assert.False(t, done)
	cm := &corev1.ConfigMap{}
	require.NoError(t, raw.Get(context.Background(), types.NamespacedName{Namespace: migrationNS, Name: LimitsMigrationConfigMap}, cm))
	assert.Empty(t, cm.Data[LimitsMigrationKey])
}

func TestLimitsBackfill_MarkerRereadError_NotDone(t *testing.T) {
	// The first marker read (markerRecorded) succeeds; the re-read in
	// recordMarker fails.
	b, raw := backfillWithFaults(t, interceptor.Funcs{Get: failGetAfter[*corev1.ConfigMap](1)})

	done, err := b.runOnce(context.Background())
	require.ErrorIs(t, err, errInjected)
	assert.Contains(t, err.Error(), "read migration marker")
	assert.False(t, done)
	markerAbsent(t, raw)
}

// --- per-workspace egress NetworkPolicy ---------------------------------------

func netpolReconciler(t *testing.T, f interceptor.Funcs, objs ...client.Object) (*WorkspaceReconciler, client.Client) {
	t.Helper()
	scheme := testScheme(t)
	require.NoError(t, networkingv1.AddToScheme(scheme))
	raw := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	r := &WorkspaceReconciler{Client: interceptor.NewClient(raw, f), Scheme: scheme}
	r.HostResolver = stubResolver{hosts: map[string][]string{"api.example.com": {"104.18.0.1"}}}
	return r, raw
}

func egressWs(name string) *v1.Workspace {
	ws := makeWorkspace(name, "default", v1.WorkspacePhaseActive)
	ws.Spec.NetworkAccess = &v1.WorkspaceNetworkAccess{Egress: []v1.WorkspaceEgressRule{{Domain: "api.example.com"}}}
	return ws
}

func existingNetpol(ws *v1.Workspace) *networkingv1.NetworkPolicy {
	return &networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: workspaceEgressPolicyName(ws), Namespace: "default"}}
}

func TestEgressNetPol_DeleteError_Propagates(t *testing.T) {
	ws := makeWorkspace("ws-np-del", "default", v1.WorkspacePhaseActive) // NetworkAccess off
	r, raw := netpolReconciler(t, interceptor.Funcs{Delete: failDelete[*networkingv1.NetworkPolicy]()}, existingNetpol(ws))

	err := r.ensureWorkspaceEgressNetworkPolicy(context.Background(), ws)
	require.ErrorIs(t, err, errInjected)
	assert.Contains(t, err.Error(), "deleting per-workspace egress NetPol")
	objPresent(t, raw, workspaceEgressPolicyName(ws), &networkingv1.NetworkPolicy{}, "the stale policy survives the failed delete")
}

func TestEgressNetPol_OwnerRefError_NoCreate(t *testing.T) {
	ws := egressWs("ws-np-owner")
	r, raw := netpolReconciler(t, interceptor.Funcs{})
	r.Scheme = ownerlessScheme(t)

	err := r.ensureWorkspaceEgressNetworkPolicy(context.Background(), ws)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "setting owner ref on egress NetPol")
	objAbsent(t, raw, workspaceEgressPolicyName(ws), &networkingv1.NetworkPolicy{}, "no ownerless NetPol")
}

func TestEgressNetPol_CreateError_Propagates(t *testing.T) {
	ws := egressWs("ws-np-create")
	r, raw := netpolReconciler(t, interceptor.Funcs{Create: failCreate[*networkingv1.NetworkPolicy]()})

	err := r.ensureWorkspaceEgressNetworkPolicy(context.Background(), ws)
	require.ErrorIs(t, err, errInjected)
	assert.Contains(t, err.Error(), "creating per-workspace egress NetPol")
	objAbsent(t, raw, workspaceEgressPolicyName(ws), &networkingv1.NetworkPolicy{}, "create failed")
}

func TestEgressNetPol_GetError_PropagatesWithoutWrite(t *testing.T) {
	ws := egressWs("ws-np-get")
	writes := 0
	count := func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
		writes++
		return c.Create(ctx, obj, opts...)
	}
	r, _ := netpolReconciler(t, interceptor.Funcs{Get: failGet[*networkingv1.NetworkPolicy](), Create: count})

	err := r.ensureWorkspaceEgressNetworkPolicy(context.Background(), ws)
	require.ErrorIs(t, err, errInjected)
	assert.Contains(t, err.Error(), "getting per-workspace egress NetPol")
	assert.Zero(t, writes, "an unknown policy state must not be treated as absent")
}

func TestEgressNetPol_UpdateError_Propagates(t *testing.T) {
	ws := egressWs("ws-np-update")
	r, raw := netpolReconciler(t, interceptor.Funcs{Update: failUpdate[*networkingv1.NetworkPolicy]()}, existingNetpol(ws))

	err := r.ensureWorkspaceEgressNetworkPolicy(context.Background(), ws)
	require.ErrorIs(t, err, errInjected)
	assert.Contains(t, err.Error(), "updating per-workspace egress NetPol")
	got := &networkingv1.NetworkPolicy{}
	objPresent(t, raw, workspaceEgressPolicyName(ws), got, "the stale policy is still there")
	assert.Empty(t, got.Spec.Egress, "the stale spec was not replaced")
}

// --- startup validators --------------------------------------------------------

func TestValidateAgentdUpdatePolicyFlag_RejectsUnknown(t *testing.T) {
	for _, ok := range []string{"", string(v1.AgentdUpdatePolicyOnRefresh), string(v1.AgentdUpdatePolicyRolling)} {
		assert.NoError(t, validateAgentdUpdatePolicyFlag(ok), ok)
	}
	err := validateAgentdUpdatePolicyFlag("Immediate")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `"Immediate"`, "the rejected value is named for the operator")
}

func TestParseUploadStagingFlag_RejectsBadValues(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"floor=-1", "upload staging floor"},
		{"floor=x", "upload staging floor"},
		{"concurrent=0", "upload staging concurrent"},
		{"ttlMs=0", "upload staging ttlMs"},
		{"applyTimeoutMs=abc", "upload staging applyTimeoutMs"},
	} {
		_, err := ParseUploadStagingFlag(tc.raw)
		require.Error(t, err, tc.raw)
		assert.Contains(t, err.Error(), tc.want, tc.raw)
	}
}

func TestValidateOverlayDeliveryPins_FloatingTagRejectedPerArtifact(t *testing.T) {
	const tag = "ghcr.io/lenaxia/llmsafespaces/x:latest"
	for _, tc := range []struct {
		name string
		set  func(r *WorkspaceReconciler)
		want string
	}{
		{"agentd", func(r *WorkspaceReconciler) { r.AgentdImage = tag }, "agentdDelivery invalid"},
		{"opencode", func(r *WorkspaceReconciler) { r.OpencodeImage = tag }, "opencodeDelivery invalid"},
		{"pi", func(r *WorkspaceReconciler) { r.PiImage = tag }, "piDelivery invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := reconcilerFor(t)
			tc.set(r)
			err := r.validateOverlayDeliveryPins()
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestBuildPod_InvalidOverlayPin_FailsBuild(t *testing.T) {
	r := reconcilerFor(t, &v1.RuntimeEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "python-3.11"},
		Spec:       v1.RuntimeEnvironmentSpec{Image: "ghcr.io/test/python:3.11", Language: "python", Version: "3.11"},
	})
	r.AgentdImage = "ghcr.io/lenaxia/llmsafespaces/agentd:latest"
	pod, err := r.buildPod(context.Background(), makeWorkspace("ws-bp-pin", "default", v1.WorkspacePhaseCreating))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "agentdDelivery invalid")
	assert.Nil(t, pod, "no pod from an unverifiable overlay pin")
}

// --- runtime resolver ----------------------------------------------------------

func TestResolveRuntimeImage_LookupErrorArms(t *testing.T) {
	ctx := context.Background()
	scheme := testScheme(t)

	t.Run("dash alias with empty image", func(t *testing.T) {
		c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(&v1.RuntimeEnvironment{
			ObjectMeta: metav1.ObjectMeta{Name: "python-3.11"},
		}).Build()
		_, name, err := resolveRuntimeImage(ctx, c, "python:3.11")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "has empty spec.image")
		assert.Equal(t, "python-3.11", name)
	})

	t.Run("dash alias lookup error", func(t *testing.T) {
		calls := 0
		c := interceptor.NewClient(fake.NewClientBuilder().WithScheme(scheme).Build(), interceptor.Funcs{
			Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				calls++
				if calls == 2 {
					return errInjected
				}
				return cl.Get(ctx, key, obj, opts...)
			},
		})
		_, _, err := resolveRuntimeImage(ctx, c, "python:3.11")
		require.ErrorIs(t, err, errInjected)
		assert.Contains(t, err.Error(), `looking up RuntimeEnvironment "python-3.11"`)
	})

	t.Run("list error", func(t *testing.T) {
		c := interceptor.NewClient(fake.NewClientBuilder().WithScheme(scheme).Build(), interceptor.Funcs{
			List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
				return errInjected
			},
		})
		_, _, err := resolveRuntimeImage(ctx, c, "python:3.11")
		require.ErrorIs(t, err, errInjected)
		assert.Contains(t, err.Error(), "listing RuntimeEnvironments")
	})
}
