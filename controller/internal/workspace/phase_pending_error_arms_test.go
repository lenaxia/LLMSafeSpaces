// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// phase_pending_error_arms_test.go — handlePending's apiserver-failure
// arms (coverage audit S8): every failure propagates the error (the
// controller-runtime backoff retries) and leaves the stored phase on
// Pending, so the retry re-runs the same step.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

func pendingWs(name string) *v1.Workspace {
	ws := makeWorkspace(name, "default", v1.WorkspacePhasePending)
	ws.Finalizers = []string{WorkspaceFinalizer}
	return ws
}

func TestHandlePending_FinalizerUpdateError_PropagatesBeforePVCCreate(t *testing.T) {
	ws := makeWorkspace("ws-pe-fin", "default", v1.WorkspacePhasePending)
	r := reconcilerFor(t, ws)
	cur := freshWs(t, r, ws.Name)
	raw := injectFaults(t, r, interceptor.Funcs{Update: failUpdate[*v1.Workspace]()})

	_, err := r.handlePending(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	objAbsent(t, raw, "workspace-ws-pe-fin", &corev1.PersistentVolumeClaim{},
		"no PVC may be created before the finalizer that guarantees its cleanup is persisted")
	assert.NotContains(t, storedWs(t, raw, ws.Name).Finalizers, WorkspaceFinalizer)
}

func TestHandlePending_PVCGetError_PropagatesWithoutCreate(t *testing.T) {
	ws := pendingWs("ws-pe-pvcget")
	r := reconcilerFor(t, ws)
	cur := freshWs(t, r, ws.Name)
	raw := injectFaults(t, r, interceptor.Funcs{Get: failGet[*corev1.PersistentVolumeClaim]()})

	_, err := r.handlePending(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	objAbsent(t, raw, "workspace-ws-pe-pvcget", &corev1.PersistentVolumeClaim{},
		"an unknown PVC state (transient Get error) must not be treated as NotFound")
	assert.Empty(t, storedWs(t, raw, ws.Name).Status.PVCName)
}

func TestHandlePending_PVCOwnerRefError_PropagatesWithoutCreate(t *testing.T) {
	ws := pendingWs("ws-pe-pvcowner")
	r := reconcilerFor(t, ws)
	cur := freshWs(t, r, ws.Name)
	raw := injectFaults(t, r, interceptor.Funcs{})
	r.Scheme = ownerlessScheme(t)

	_, err := r.handlePending(context.Background(), cur)
	require.Error(t, err, "an un-ownable PVC must not be created (it would leak past workspace deletion)")
	objAbsent(t, raw, "workspace-ws-pe-pvcowner", &corev1.PersistentVolumeClaim{}, "no ownerless PVC")
}

func TestHandlePending_PVCCreateError_PropagatesAndStatusUnchanged(t *testing.T) {
	ws := pendingWs("ws-pe-pvccreate")
	r := reconcilerFor(t, ws)
	cur := freshWs(t, r, ws.Name)
	raw := injectFaults(t, r, interceptor.Funcs{Create: failCreate[*corev1.PersistentVolumeClaim]()})

	res, err := r.handlePending(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	assert.Zero(t, res.RequeueAfter, "a non-AlreadyExists create error is returned, not parked as a requeue")
	assert.Empty(t, storedWs(t, raw, ws.Name).Status.PVCName,
		"status must not claim a PVC that was never created")
}

func TestHandlePending_StatusUpdateAfterPVCCreate_Propagates(t *testing.T) {
	ws := pendingWs("ws-pe-pvcstatus")
	r := reconcilerFor(t, ws)
	cur := freshWs(t, r, ws.Name)
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	_, err := r.handlePending(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	objPresent(t, raw, "workspace-ws-pe-pvcstatus", &corev1.PersistentVolumeClaim{},
		"the PVC create landed; only the status record failed")
	assert.Empty(t, storedWs(t, raw, ws.Name).Status.PVCName,
		"the failed status write leaves PVCName unrecorded — the retry re-reads the PVC by its derived name")
}

func TestHandlePending_WaitForFirstConsumerStatusError_StaysPending(t *testing.T) {
	ws := pendingWs("ws-pe-wffc")
	sc := &storagev1.StorageClass{
		ObjectMeta:        metav1.ObjectMeta{Name: "wffc"},
		VolumeBindingMode: ptr.To(storagev1.VolumeBindingWaitForFirstConsumer),
	}
	pvc := makeBoundPVC("workspace-ws-pe-wffc", "default", ws.UID)
	pvc.Status.Phase = corev1.ClaimPending
	pvc.Spec.StorageClassName = ptr.To("wffc")
	r := reconcilerFor(t, ws, sc, pvc)
	cur := freshWs(t, r, ws.Name)
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	_, err := r.handlePending(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	assert.Equal(t, v1.WorkspacePhasePending, storedWs(t, raw, ws.Name).Status.Phase,
		"the WFFC Pending→Creating transition did not persist")
}

func TestHandlePending_PasswordSecretCreateError_StaysPending(t *testing.T) {
	ws := pendingWs("ws-pe-pw")
	pvc := makeBoundPVC("workspace-ws-pe-pw", "default", ws.UID)
	r := reconcilerFor(t, ws, pvc)
	cur := freshWs(t, r, ws.Name)
	raw := injectFaults(t, r, interceptor.Funcs{Create: failCreate[*corev1.Secret]()})

	_, err := r.handlePending(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	assert.Equal(t, v1.WorkspacePhasePending, storedWs(t, raw, ws.Name).Status.Phase,
		"no transition to Creating without the password Secret the pod mounts")
	objAbsent(t, raw, bootstrapSAName(ws.Name), &corev1.ServiceAccount{},
		"the SA step must not run after the Secret step failed")
}

func TestHandlePending_PasswordSecretOwnerRefError_StaysPending(t *testing.T) {
	ws := pendingWs("ws-pe-pwowner")
	pvc := makeBoundPVC("workspace-ws-pe-pwowner", "default", ws.UID)
	r := reconcilerFor(t, ws, pvc)
	cur := freshWs(t, r, ws.Name)
	raw := injectFaults(t, r, interceptor.Funcs{})
	r.Scheme = ownerlessScheme(t)

	_, err := r.handlePending(context.Background(), cur)
	require.Error(t, err)
	objAbsent(t, raw, passwordSecretName(ws.Name), &corev1.Secret{}, "no ownerless password Secret")
	assert.Equal(t, v1.WorkspacePhasePending, storedWs(t, raw, ws.Name).Status.Phase)
}

func TestHandlePending_ServiceAccountCreateError_StaysPending(t *testing.T) {
	ws := pendingWs("ws-pe-sa")
	pvc := makeBoundPVC("workspace-ws-pe-sa", "default", ws.UID)
	pw := makePasswordSecret(ws.Name, "default")
	r := reconcilerFor(t, ws, pvc, pw)
	cur := freshWs(t, r, ws.Name)
	raw := injectFaults(t, r, interceptor.Funcs{Create: failCreate[*corev1.ServiceAccount]()})

	_, err := r.handlePending(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	assert.Equal(t, v1.WorkspacePhasePending, storedWs(t, raw, ws.Name).Status.Phase,
		"no transition to Creating without the bootstrap ServiceAccount (its projected token mounts in the pod)")
}

func TestHandlePending_ServiceAccountOwnerRefError_StaysPending(t *testing.T) {
	ws := pendingWs("ws-pe-saowner")
	pvc := makeBoundPVC("workspace-ws-pe-saowner", "default", ws.UID)
	pw := makePasswordSecret(ws.Name, "default")
	r := reconcilerFor(t, ws, pvc, pw)
	cur := freshWs(t, r, ws.Name)
	raw := injectFaults(t, r, interceptor.Funcs{})
	r.Scheme = ownerlessScheme(t)

	_, err := r.handlePending(context.Background(), cur)
	require.Error(t, err)
	objAbsent(t, raw, bootstrapSAName(ws.Name), &corev1.ServiceAccount{}, "no ownerless ServiceAccount")
	assert.Equal(t, v1.WorkspacePhasePending, storedWs(t, raw, ws.Name).Status.Phase)
}

func TestHandlePending_BoundTransitionStatusError_StaysPending(t *testing.T) {
	ws := pendingWs("ws-pe-bound")
	pvc := makeBoundPVC("workspace-ws-pe-bound", "default", ws.UID)
	pw := makePasswordSecret(ws.Name, "default")
	r := reconcilerFor(t, ws, pvc, pw)
	cur := freshWs(t, r, ws.Name)
	raw := injectFaults(t, r, interceptor.Funcs{SubResourceUpdate: failStatus()})

	_, err := r.handlePending(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	got := storedWs(t, raw, ws.Name)
	assert.Equal(t, v1.WorkspacePhasePending, got.Status.Phase)
	assert.Nil(t, got.Status.PendingAt, "the latency anchor rides the failed write and is not persisted")
	objPresent(t, raw, bootstrapSAName(ws.Name), &corev1.ServiceAccount{},
		"the idempotent prerequisites landed; only the transition failed")
}
