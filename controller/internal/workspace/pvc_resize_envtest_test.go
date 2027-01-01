//go:build envtest

// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// pvc_resize_envtest_test.go — online storage grow at the real-apiserver
// tier: spec.storage.size > the PVC request → the controller patches the
// request up through the production Reconcile; a smaller spec is ignored
// (PVCs never shrink); the PVC's Resizing / FileSystemResizePending
// conditions are mirrored onto the Workspace and removed once the grow
// completes; a refused patch surfaces Resizing=False/ResizeRefused. The
// PVC update validation (bound claims only, resources.requests only) and
// the PersistentVolumeClaimResize admission (StorageClass
// allowVolumeExpansion) are real apiserver semantics no fake models.
//
// Run: go test ./controller/internal/workspace/ -tags envtest -run TestEnvtestPVCResize
// Requires KUBEBUILDER_ASSETS (see .github/workflows/envtest.yml).

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

func createStorageClass(t *testing.T, c client.Client, name string, expandable bool) {
	t.Helper()
	require.NoError(t, c.Create(context.Background(), &storagev1.StorageClass{
		ObjectMeta:           metav1.ObjectMeta{Name: name},
		Provisioner:          "example.com/csi",
		AllowVolumeExpansion: &expandable,
	}))
}

// createSuspendedWorkspaceWithBoundPVC: a Suspended workspace (the phase
// handler is a no-op with no TTL, so Reconcile exercises only the grow
// pass) owning a Bound PVC at size with capacity == request.
func createSuspendedWorkspaceWithBoundPVC(t *testing.T, r *WorkspaceReconciler, name, size, storageClass string) {
	t.Helper()
	ctx := context.Background()
	ws := &v1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec: v1.WorkspaceSpec{
			Owner:   v1.WorkspaceOwner{UserID: "user-1"},
			Runtime: "ghcr.io/test/python:3.11",
			Harness: v1.HarnessOpencode,
			Storage: v1.WorkspaceStorageConfig{Size: size, StorageClassName: storageClass, AccessMode: "ReadWriteOnce"},
		},
	}
	require.NoError(t, r.Create(ctx, ws))
	ws.Status.Phase = v1.WorkspacePhaseSuspended
	require.NoError(t, r.Status().Update(ctx, ws))

	pvc := r.buildPVC(ws, fmt.Sprintf("workspace-%s", name))
	require.NoError(t, controllerutil.SetControllerReference(ws, pvc, r.Scheme))
	require.NoError(t, r.Create(ctx, pvc))
	pvc.Status.Phase = corev1.ClaimBound
	pvc.Status.Capacity = corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(size)}
	require.NoError(t, r.Status().Update(ctx, pvc))
}

func setSpecStorageSize(t *testing.T, c client.Client, name, size string) {
	t.Helper()
	ws := getLifecycleWs(t, c, name)
	ws.Spec.Storage.Size = size
	require.NoError(t, c.Update(context.Background(), ws))
}

func reconcileOnce(t *testing.T, r *WorkspaceReconciler, name string) {
	t.Helper()
	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: "default"}})
	require.NoError(t, err)
}

func getPVC(t *testing.T, c client.Client, name string) *corev1.PersistentVolumeClaim {
	t.Helper()
	pvc := &corev1.PersistentVolumeClaim{}
	require.NoError(t, c.Get(context.Background(), types.NamespacedName{Name: "workspace-" + name, Namespace: "default"}, pvc))
	return pvc
}

func pvcRequest(pvc *corev1.PersistentVolumeClaim) string {
	q := pvc.Spec.Resources.Requests[corev1.ResourceStorage]
	return q.String()
}

// setPVCStatus writes the resizer/kubelet half through the status subresource.
func setPVCStatus(t *testing.T, c client.Client, name, capacity string, conds ...corev1.PersistentVolumeClaimConditionType) {
	t.Helper()
	pvc := getPVC(t, c, name)
	pvc.Status.Capacity = corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(capacity)}
	pvc.Status.Conditions = nil
	for _, ct := range conds {
		pvc.Status.Conditions = append(pvc.Status.Conditions, corev1.PersistentVolumeClaimCondition{
			Type: ct, Status: corev1.ConditionTrue, Message: string(ct) + " from the PVC",
		})
	}
	require.NoError(t, c.Status().Update(context.Background(), pvc))
}

func wsCondition(ws *v1.Workspace, t v1.WorkspaceConditionType) *v1.WorkspaceCondition {
	for i := range ws.Status.Conditions {
		if ws.Status.Conditions[i].Type == t {
			return &ws.Status.Conditions[i]
		}
	}
	return nil
}

func TestEnvtestPVCResize_GrowPatchesRequest_ConditionsSetAndCleared(t *testing.T) {
	cfg := startCurrentCRDEnvtest(t)
	r, _ := lifecycleReconciler(t, cfg)
	createStorageClass(t, r.Client, "expandable", true)
	createSuspendedWorkspaceWithBoundPVC(t, r, "ws-grow", "10Gi", "expandable")

	// Steady state: spec == request → no patch, no conditions.
	reconcileOnce(t, r, "ws-grow")
	assert.Equal(t, "10Gi", pvcRequest(getPVC(t, r.Client, "ws-grow")))
	assert.Nil(t, wsCondition(getLifecycleWs(t, r.Client, "ws-grow"), v1.WorkspaceConditionResizing))

	// Grow: the PVC request is patched up; Resizing=True/ResizeRequested
	// while request > capacity.
	setSpecStorageSize(t, r.Client, "ws-grow", "20Gi")
	reconcileOnce(t, r, "ws-grow")
	assert.Equal(t, "20Gi", pvcRequest(getPVC(t, r.Client, "ws-grow")))
	c := wsCondition(getLifecycleWs(t, r.Client, "ws-grow"), v1.WorkspaceConditionResizing)
	require.NotNil(t, c)
	assert.Equal(t, "True", c.Status)
	assert.Equal(t, v1.ReasonResizeRequested, c.Reason)

	// The resizer reports Resizing on the PVC → mirrored.
	setPVCStatus(t, r.Client, "ws-grow", "10Gi", corev1.PersistentVolumeClaimResizing)
	reconcileOnce(t, r, "ws-grow")
	c = wsCondition(getLifecycleWs(t, r.Client, "ws-grow"), v1.WorkspaceConditionResizing)
	require.NotNil(t, c)
	assert.Equal(t, v1.ReasonResizeInProgress, c.Reason)
	assert.Equal(t, "Resizing from the PVC", c.Message)

	// Volume grown, filesystem pending → Resizing cleared,
	// FileSystemResizePending set.
	setPVCStatus(t, r.Client, "ws-grow", "20Gi", corev1.PersistentVolumeClaimFileSystemResizePending)
	reconcileOnce(t, r, "ws-grow")
	ws := getLifecycleWs(t, r.Client, "ws-grow")
	assert.Nil(t, wsCondition(ws, v1.WorkspaceConditionResizing))
	fs := wsCondition(ws, v1.WorkspaceConditionFileSystemResizePending)
	require.NotNil(t, fs)
	assert.Equal(t, "True", fs.Status)
	assert.Equal(t, v1.ReasonFileSystemResizePending, fs.Reason)

	// The kubelet grew the filesystem → both conditions cleared.
	setPVCStatus(t, r.Client, "ws-grow", "20Gi")
	reconcileOnce(t, r, "ws-grow")
	ws = getLifecycleWs(t, r.Client, "ws-grow")
	assert.Nil(t, wsCondition(ws, v1.WorkspaceConditionResizing))
	assert.Nil(t, wsCondition(ws, v1.WorkspaceConditionFileSystemResizePending))
	assert.Equal(t, v1.WorkspacePhaseSuspended, ws.Status.Phase, "the grow pass never moves the phase")
}

func TestEnvtestPVCResize_SpecShrinkIgnored(t *testing.T) {
	cfg := startCurrentCRDEnvtest(t)
	r, _ := lifecycleReconciler(t, cfg)
	createStorageClass(t, r.Client, "expandable", true)
	createSuspendedWorkspaceWithBoundPVC(t, r, "ws-shrink", "20Gi", "expandable")

	// envtest runs no admission webhook, so the shrink lands on the CR —
	// the controller is the last line: it never lowers the request.
	setSpecStorageSize(t, r.Client, "ws-shrink", "10Gi")
	reconcileOnce(t, r, "ws-shrink")
	assert.Equal(t, "20Gi", pvcRequest(getPVC(t, r.Client, "ws-shrink")), "a PVC never shrinks")
	ws := getLifecycleWs(t, r.Client, "ws-shrink")
	assert.Nil(t, wsCondition(ws, v1.WorkspaceConditionResizing))
	assert.Nil(t, wsCondition(ws, v1.WorkspaceConditionFileSystemResizePending))
}

func TestEnvtestPVCResize_RefusedPatchSurfacesCondition(t *testing.T) {
	cfg := startCurrentCRDEnvtest(t)
	r, rec := lifecycleReconciler(t, cfg)
	createStorageClass(t, r.Client, "fixed", false)
	createSuspendedWorkspaceWithBoundPVC(t, r, "ws-fixed", "10Gi", "fixed")

	setSpecStorageSize(t, r.Client, "ws-fixed", "20Gi")
	reconcileOnce(t, r, "ws-fixed")
	assert.Equal(t, "10Gi", pvcRequest(getPVC(t, r.Client, "ws-fixed")), "the apiserver refused the grow")
	c := wsCondition(getLifecycleWs(t, r.Client, "ws-fixed"), v1.WorkspaceConditionResizing)
	require.NotNil(t, c, "a refused grow must be visible on the Workspace")
	assert.Equal(t, "False", c.Status)
	assert.Equal(t, v1.ReasonResizeRefused, c.Reason)
	assert.Contains(t, c.Message, "20Gi")

	// Edge-triggered: a second pass with the same refusal emits no new event.
	drain := func() int {
		n := 0
		for {
			select {
			case <-rec.Events:
				n++
			default:
				return n
			}
		}
	}
	require.Equal(t, 1, drain(), "one warning event for the refusal")
	reconcileOnce(t, r, "ws-fixed")
	assert.Equal(t, 0, drain(), "a repeated identical refusal is not re-evented")
}
