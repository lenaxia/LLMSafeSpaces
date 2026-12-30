// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// Owner-user pod label (llmsafespaces.dev/owner-user).
//
// The k8s MCP grant is scoped to ALL of the instance owner's workspaces and
// NONE of org members' workspaces. llmsafespaces.dev/tenant cannot be that
// selector: it carries the OrgID for org-attributed workspaces (tenantID).
// LabelOwnerUser carries spec.owner.UserID verbatim — the human who owns
// the workspace — and is derived ONLY from spec.owner (API-stamped from
// the authenticated caller; immutable at the workspace admission webhook).
//
// These tests pin:
//   - the label is present and equal to spec.owner.UserID (personal and
//     org-attributed workspaces alike);
//   - no user-controlled field (CRD metadata labels/annotations, runtime,
//     the tenant label) reaches or overrides it;
//   - an owner ID that is not a valid label value is OMITTED, never
//     sanitized — sanitization is lossy (':' '/' '@' -> '_', truncation)
//     and a lossy mapping lets two distinct IDs collide on one selector
//     value;
//   - existing running pods are backfilled in place by handleActive (a
//     metadata patch — no pod restart), and a drifted value is restored.

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

const (
	ownerUUID    = "5f0c8e2a-1b3d-4c5e-8f9a-0b1c2d3e4f50"
	attackerUUID = "deadbeef-0000-4000-8000-000000000bad"
)

func TestOwnerUserLabel_KeyIsTheContractedName(t *testing.T) {
	// The k8s MCP selector keys on this exact string; renaming it is a
	// cross-component break, so it is pinned literally.
	require.Equal(t, "llmsafespaces.dev/owner-user", LabelOwnerUser)
	require.Empty(t, validation.IsQualifiedName(LabelOwnerUser), "label key must be a valid qualified name")
}

func TestOwnerUserLabel_PersonalWorkspace_EqualsOwnerUserID(t *testing.T) {
	ws := newWorkspaceForSecurity(t)
	ws.Spec.Owner = v1.WorkspaceOwner{UserID: ownerUUID}
	r := reconcilerFor(t)

	pod, err := r.buildPod(context.Background(), ws)
	require.NoError(t, err)

	got, ok := pod.Labels[LabelOwnerUser]
	require.True(t, ok, "pod must carry %s", LabelOwnerUser)
	require.Equal(t, ownerUUID, got)
}

func TestOwnerUserLabel_OrgWorkspace_IsUserNotOrg(t *testing.T) {
	// The reason the label exists: on an org-attributed workspace the
	// tenant label is the OrgID, but owner-user stays the human owner.
	ws := newWorkspaceForSecurity(t)
	ws.Spec.Owner = v1.WorkspaceOwner{UserID: ownerUUID, OrgID: "org-xyz"}
	r := reconcilerFor(t)

	pod, err := r.buildPod(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, ownerUUID, pod.Labels[LabelOwnerUser], "owner-user must be the UserID, never the OrgID")
	require.Equal(t, "org-xyz", pod.Labels[LabelTenant], "tenant label semantics unchanged")
}

func TestOwnerUserLabel_DifferentOwnersDoNotShareAValue(t *testing.T) {
	// An org member's workspace in the owner's org must NOT match the
	// owner's selector.
	r := reconcilerFor(t)
	mine := newWorkspaceForSecurity(t)
	mine.Spec.Owner = v1.WorkspaceOwner{UserID: ownerUUID, OrgID: "org-1"}
	member := newWorkspaceForSecurity(t)
	member.Name = "ws-member"
	member.Spec.Owner = v1.WorkspaceOwner{UserID: attackerUUID, OrgID: "org-1"}

	p1, err := r.buildPod(context.Background(), mine)
	require.NoError(t, err)
	p2, err := r.buildPod(context.Background(), member)
	require.NoError(t, err)

	require.Equal(t, p1.Labels[LabelTenant], p2.Labels[LabelTenant], "same org => same tenant label (why tenant can't be the selector)")
	require.NotEqual(t, p1.Labels[LabelOwnerUser], p2.Labels[LabelOwnerUser], "different owners => different owner-user labels")
}

func TestOwnerUserLabel_UserControlledMetadataCannotInjectOrOverride(t *testing.T) {
	// Every user-controlled surface on the Workspace object: the API's
	// CreateWorkspaceRequest.Labels lands in CRD metadata.labels; set the
	// key there, in annotations, and in the free-form runtime string. The
	// pod's label map is a closed literal derived from spec.owner only.
	ws := newWorkspaceForSecurity(t)
	ws.Spec.Owner = v1.WorkspaceOwner{UserID: ownerUUID}
	ws.Labels = map[string]string{
		LabelOwnerUser: attackerUUID,
		LabelTenant:    attackerUUID,
		"user-id":      attackerUUID,
		"custom":       "x",
	}
	ws.Annotations = map[string]string{
		LabelOwnerUser: attackerUUID,
	}
	r := reconcilerFor(t)

	pod, err := r.buildPod(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, ownerUUID, pod.Labels[LabelOwnerUser], "CRD metadata must not reach the owner-user pod label")
	require.NotContains(t, pod.Labels, "custom", "CRD metadata labels are never copied to the pod")
	require.NotContains(t, pod.Labels, "user-id")
	require.NotContains(t, pod.Annotations, LabelOwnerUser, "CRD annotations are never copied to the pod")
	for k, v := range pod.Labels {
		require.NotEqual(t, attackerUUID, v, "no pod label (%s) may carry the injected value", k)
	}
}

func TestOwnerUserLabel_UUIDFitsLabelValueConstraints(t *testing.T) {
	// Label values: <= 63 chars, [A-Za-z0-9] at both ends, [-_.A-Za-z0-9]
	// between. A canonical UUID is 36 chars of hex + '-' — always valid,
	// stamped verbatim.
	require.Len(t, ownerUUID, 36)
	require.Empty(t, validation.IsValidLabelValue(ownerUUID))
	require.Equal(t, ownerUUID, ownerUserLabelValue(v1.WorkspaceOwner{UserID: ownerUUID}))
}

func TestOwnerUserLabel_InvalidOwnerIDIsOmittedNotSanitized(t *testing.T) {
	cases := map[string]string{
		"empty":           "",
		"colon":           "a:" + ownerUUID,
		"at-sign":         "x@" + ownerUUID,
		"slash":           "a/" + ownerUUID,
		"leading dash":    "-" + ownerUUID,
		"64 chars":        strings.Repeat("a", 64),
		"whitespace":      ownerUUID + " ",
		"suffix-collides": strings.Repeat("z", 30) + ownerUUID, // sanitizeLabelValue keeps the LAST 63 chars
	}
	for name, id := range cases {
		t.Run(name, func(t *testing.T) {
			ws := newWorkspaceForSecurity(t)
			ws.Spec.Owner = v1.WorkspaceOwner{UserID: id}
			r := reconcilerFor(t)

			pod, err := r.buildPod(context.Background(), ws)
			require.NoError(t, err)
			_, ok := pod.Labels[LabelOwnerUser]
			require.False(t, ok, "an owner ID that is not a valid label value must be omitted (got %q)", pod.Labels[LabelOwnerUser])
		})
	}
}

func TestOwnerUserLabel_BoundaryLength63IsStamped(t *testing.T) {
	id := strings.Repeat("a", 63)
	require.Equal(t, id, ownerUserLabelValue(v1.WorkspaceOwner{UserID: id}))
}

// --- Integration: the real reconcile path creates the pod with the label ---

func TestOwnerUserLabel_ReconcileCreatesPodWithLabel(t *testing.T) {
	ws := makeWorkspace("ws-owner-create", "default", v1.WorkspacePhaseCreating)
	ws.Spec.Owner = v1.WorkspaceOwner{UserID: ownerUUID, OrgID: "org-1"}
	ws.Labels = map[string]string{LabelOwnerUser: attackerUUID}
	ws.Status.PVCName = "workspace-ws-owner-create"
	pvc := makeBoundPVC("workspace-ws-owner-create", "default", ws.UID)
	pwSecret := makePasswordSecret("ws-owner-create", "default")
	rte := &v1.RuntimeEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "python-3.11"},
		Spec:       v1.RuntimeEnvironmentSpec{Image: "ghcr.io/test/python:3.11", Language: "python", Version: "3.11"},
	}
	r := reconcilerFor(t, ws, pvc, pwSecret, rte)

	_, err := r.Reconcile(context.Background(), reqFor(ws.Name, "default"))
	require.NoError(t, err)

	pod := &corev1.Pod{}
	require.NoError(t, r.Get(context.Background(), types.NamespacedName{Name: podName(ws.Name, string(ws.UID)), Namespace: "default"}, pod))
	require.Equal(t, ownerUUID, pod.Labels[LabelOwnerUser])
	require.Equal(t, "org-1", pod.Labels[LabelTenant])
}

// --- Rollout: existing pods are backfilled in place, no restart ---

func ownerLabelActiveFixture(t *testing.T, name, userID string, podLabels map[string]string) (*WorkspaceReconciler, *v1.Workspace, *corev1.Pod) {
	t.Helper()
	r := reconcilerFor(t)
	ws := makeWorkspace(name, "default", v1.WorkspacePhaseActive)
	ws.Spec.Owner = v1.WorkspaceOwner{UserID: userID}
	ws.Status.ObservedRestartGeneration = ws.Spec.RestartGeneration
	ws.Status.StartTime = &metav1.Time{}
	require.NoError(t, r.Create(context.Background(), ws))
	require.NoError(t, r.Create(context.Background(), makePasswordSecret(name, "default")))
	pod := makeRunningPod(podName(ws.Name, string(ws.UID)), "default", "10.0.0.9")
	pod.Labels = podLabels
	require.NoError(t, r.Create(context.Background(), pod))
	created := &corev1.Pod{}
	require.NoError(t, r.Get(context.Background(), types.NamespacedName{Name: pod.Name, Namespace: "default"}, created))
	return r, ws, created
}

func getPod(t *testing.T, r *WorkspaceReconciler, name string) *corev1.Pod {
	t.Helper()
	p := &corev1.Pod{}
	require.NoError(t, r.Get(context.Background(), types.NamespacedName{Name: name, Namespace: "default"}, p))
	return p
}

func TestOwnerUserLabel_ActiveBackfillsLegacyPodInPlace(t *testing.T) {
	// A pod built by a pre-label controller: tenant present, owner-user
	// absent. handleActive must add the label WITHOUT deleting the pod.
	r, ws, before := ownerLabelActiveFixture(t, "ws-backfill", ownerUUID, map[string]string{
		LabelApp: AppName, LabelComponent: ComponentWorkspace, LabelWorkspace: "ws-backfill", LabelTenant: ownerUUID,
	})

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	after := getPod(t, r, before.Name)
	require.Equal(t, ownerUUID, after.Labels[LabelOwnerUser], "legacy pod must be backfilled")
	require.Equal(t, before.UID, after.UID, "same pod object — no recreate")
	require.Nil(t, after.DeletionTimestamp, "backfill must not delete the pod")
	require.Equal(t, ownerUUID, after.Labels[LabelTenant], "other labels preserved")
	require.Equal(t, "ws-backfill", after.Labels[LabelWorkspace])
	require.Equal(t, v1.WorkspacePhaseActive, ws.Status.Phase, "the workspace stays Active")
}

func TestOwnerUserLabel_ActiveRestoresDriftedValue(t *testing.T) {
	// Anyone who managed to write a different value onto the pod (only
	// cluster principals with pods/patch can) is overwritten from spec.
	r, ws, before := ownerLabelActiveFixture(t, "ws-drift", ownerUUID, map[string]string{
		LabelWorkspace: "ws-drift", LabelOwnerUser: attackerUUID,
	})

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, ownerUUID, getPod(t, r, before.Name).Labels[LabelOwnerUser])
}

func TestOwnerUserLabel_ActiveRemovesLabelWhenOwnerInvalid(t *testing.T) {
	r, ws, before := ownerLabelActiveFixture(t, "ws-invalid-owner", "x@"+ownerUUID, map[string]string{
		LabelWorkspace: "ws-invalid-owner", LabelOwnerUser: ownerUUID,
	})

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	_, ok := getPod(t, r, before.Name).Labels[LabelOwnerUser]
	require.False(t, ok, "a label the spec cannot justify must be removed")
}

func TestOwnerUserLabel_ActiveNoopWhenAlreadyCorrect(t *testing.T) {
	r, ws, before := ownerLabelActiveFixture(t, "ws-noop", ownerUUID, map[string]string{
		LabelWorkspace: "ws-noop", LabelOwnerUser: ownerUUID,
	})

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	after := getPod(t, r, before.Name)
	require.Equal(t, before.ResourceVersion, after.ResourceVersion, "a correct label must not cost a pod write")
}

func TestOwnerUserLabel_ActivePatchFailureIsNonFatal(t *testing.T) {
	// The rollout contract: a failed label patch is logged and retried on
	// the next reconcile — it never fails handleActive (error-requeue
	// storm) and never recycles the pod (a transient API error must not
	// restart every workspace's agent). The grant stays closed meanwhile.
	r, ws, before := ownerLabelActiveFixture(t, "ws-patch-fail", ownerUUID, map[string]string{
		LabelWorkspace: "ws-patch-fail", LabelTenant: ownerUUID,
	})
	base, ok := r.Client.(client.WithWatch)
	require.True(t, ok, "fixture client must be a client.WithWatch")
	podPatches := 0
	r.Client = interceptor.NewClient(base, interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if _, isPod := obj.(*corev1.Pod); isPod {
				podPatches++
				return errors.New("injected: apiserver unavailable")
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
	})

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err, "a failed owner-user patch must not fail the reconcile")
	require.Equal(t, 1, podPatches, "the backfill patch must have been attempted")

	after := getPod(t, r, before.Name)
	require.Equal(t, before.UID, after.UID, "patch failure must not recreate the pod")
	require.Nil(t, after.DeletionTimestamp, "patch failure must not delete the pod")
	_, present := after.Labels[LabelOwnerUser]
	require.False(t, present, "label absent while the patch fails (grant stays closed)")
	require.Equal(t, v1.WorkspacePhaseActive, ws.Status.Phase, "the workspace stays Active")

	// Next reconcile, API healthy again: the label converges.
	r.Client = base
	_, err = r.handleActive(context.Background(), ws)
	require.NoError(t, err)
	healed := getPod(t, r, before.Name)
	require.Equal(t, ownerUUID, healed.Labels[LabelOwnerUser], "retried on the next reconcile")
	require.Equal(t, before.UID, healed.UID)
}
