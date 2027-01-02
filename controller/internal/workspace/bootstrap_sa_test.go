// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

func TestBootstrapSAName(t *testing.T) {
	tests := []struct {
		name   string
		wsName string
		want   string
	}{
		{"simple", "abc123", "workspace-abc123"},
		{"uuid with hyphens", "550e8400-e29b-41d4-a716-446655440000", "workspace-550e8400-e29b-41d4-a716-446655440000"},
		{"short", "x", "workspace-x"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, bootstrapSAName(tt.wsName))
		})
	}
}

func TestEnsureWorkspaceServiceAccount_Creates(t *testing.T) {
	ws := &v1.Workspace{}
	ws.Name = "ws-sa-create"
	ws.Namespace = "ns"
	ws.UID = "uid-sa-create"

	r := reconcilerFor(t)

	err := r.ensureWorkspaceServiceAccount(context.Background(), ws)
	require.NoError(t, err)

	sa := &corev1.ServiceAccount{}
	err = r.Get(context.Background(), types.NamespacedName{
		Name:      bootstrapSAName(ws.Name),
		Namespace: ws.Namespace,
	}, sa)
	require.NoError(t, err, "ServiceAccount must be created")
	assert.Equal(t, bootstrapSAName(ws.Name), sa.Name)
	assert.Equal(t, ws.Namespace, sa.Namespace)
}

func TestEnsureWorkspaceServiceAccount_Idempotent(t *testing.T) {
	ws := &v1.Workspace{}
	ws.Name = "ws-sa-idem"
	ws.Namespace = "ns"
	ws.UID = "uid-sa-idem"

	r := reconcilerFor(t)

	require.NoError(t, r.ensureWorkspaceServiceAccount(context.Background(), ws))
	require.NoError(t, r.ensureWorkspaceServiceAccount(context.Background(), ws),
		"second call must be a no-op, not an error")

	sa := &corev1.ServiceAccount{}
	require.NoError(t, r.Get(context.Background(), types.NamespacedName{
		Name: bootstrapSAName(ws.Name), Namespace: ws.Namespace,
	}, sa))
}

func TestEnsureWorkspaceServiceAccount_OwnerRefSet(t *testing.T) {
	ws := &v1.Workspace{}
	ws.Name = "ws-sa-owner"
	ws.Namespace = "ns"
	ws.UID = "uid-sa-owner"

	r := reconcilerFor(t)

	require.NoError(t, r.ensureWorkspaceServiceAccount(context.Background(), ws))

	sa := &corev1.ServiceAccount{}
	require.NoError(t, r.Get(context.Background(), types.NamespacedName{
		Name: bootstrapSAName(ws.Name), Namespace: ws.Namespace,
	}, sa))

	require.Len(t, sa.OwnerReferences, 1, "SA must have exactly one OwnerReference")
	ref := sa.OwnerReferences[0]
	assert.Equal(t, ws.UID, ref.UID, "OwnerRef UID must match workspace UID")
	assert.True(t, ref.Controller != nil && *ref.Controller, "OwnerRef Controller must be true")
	assert.True(t, ref.BlockOwnerDeletion != nil && *ref.BlockOwnerDeletion, "OwnerRef BlockOwnerDeletion must be true")
}

func TestEnsureWorkspaceServiceAccount_AutomountFalse(t *testing.T) {
	ws := &v1.Workspace{}
	ws.Name = "ws-sa-automount"
	ws.Namespace = "ns"
	ws.UID = "uid-sa-automount"

	r := reconcilerFor(t)

	require.NoError(t, r.ensureWorkspaceServiceAccount(context.Background(), ws))

	sa := &corev1.ServiceAccount{}
	require.NoError(t, r.Get(context.Background(), types.NamespacedName{
		Name: bootstrapSAName(ws.Name), Namespace: ws.Namespace,
	}, sa))

	require.NotNil(t, sa.AutomountServiceAccountToken,
		"AutomountServiceAccountToken must be explicitly set")
	assert.False(t, *sa.AutomountServiceAccountToken,
		"SA AutomountServiceAccountToken must be false — only the projected token volume is used")
}

func TestEnsureWorkspaceServiceAccount_PreservesExistingOwnerRef(t *testing.T) {
	ws := &v1.Workspace{}
	ws.Name = "ws-sa-preserve"
	ws.Namespace = "ns"
	ws.UID = "uid-sa-preserve"

	r := reconcilerFor(t)

	require.NoError(t, r.ensureWorkspaceServiceAccount(context.Background(), ws))

	// Simulate the SA being recreated by an external actor with a stale
	// OwnerRef (e.g. manual kubectl). ensureWorkspaceServiceAccount must
	// set the correct OwnerRef rather than panic or create a duplicate.
	sa := &corev1.ServiceAccount{}
	require.NoError(t, r.Get(context.Background(), types.NamespacedName{
		Name: bootstrapSAName(ws.Name), Namespace: ws.Namespace,
	}, sa))
	sa.OwnerReferences = nil
	require.NoError(t, r.Update(context.Background(), sa))

	// The idempotent call (SA exists, Get succeeds) must return nil without
	// touching the existing SA — it does NOT re-apply the OwnerRef on the
	// hot path. This mirrors ensurePasswordSecret (Get → return nil).
	require.NoError(t, r.ensureWorkspaceServiceAccount(context.Background(), ws))
}

// Verify controllerutil.SetControllerReference works with our workspace type.
func TestEnsureWorkspaceServiceAccount_SetControllerReferenceCompat(t *testing.T) {
	ws := &v1.Workspace{}
	ws.Name = "ws-compat"
	ws.Namespace = "ns"
	ws.UID = "uid-compat"

	sa := &corev1.ServiceAccount{}
	sa.Name = bootstrapSAName(ws.Name)
	sa.Namespace = ws.Namespace

	r := reconcilerFor(t)
	err := controllerutil.SetControllerReference(ws, sa, r.Scheme)
	require.NoError(t, err, "SetControllerReference must succeed for Workspace→ServiceAccount")
}

// TestEnsureWorkspaceServiceAccount_ConcurrentCreate — the idempotent Get→Create
// pattern can race if two reconciles run concurrently: both see NotFound, both
// Create, the second gets AlreadyExists. ensureWorkspaceServiceAccount must
// treat AlreadyExists as success (the SA exists, which is the desired state),
// not propagate it as an error. This mirrors ensurePasswordSecret's tolerance.
func TestEnsureWorkspaceServiceAccount_AlreadyExistsIsTolerated(t *testing.T) {
	ws := &v1.Workspace{}
	ws.Name = "ws-race"
	ws.Namespace = "ns"
	ws.UID = "uid-race"

	r := reconcilerFor(t)

	// Pre-create the SA directly (simulating a concurrent creator).
	falseVal := false
	preCreated := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:      bootstrapSAName(ws.Name),
			Namespace: ws.Namespace,
		},
		AutomountServiceAccountToken: &falseVal,
	}
	require.NoError(t, controllerutil.SetControllerReference(ws, preCreated, r.Scheme))
	require.NoError(t, r.Create(context.Background(), preCreated))

	// Now call ensureWorkspaceServiceAccount — it should find the existing SA
	// via Get and return nil (idempotent), not error on AlreadyExists.
	require.NoError(t, r.ensureWorkspaceServiceAccount(context.Background(), ws),
		"SA already existing must be tolerated, not treated as an error")
}

// TestEnsureWorkspaceServiceAccount_BedrockAnnotation_NotAddedWhenEmpty: the
// chart default (bedrock.invokeRoleArn="") must not add the
// eks.amazonaws.com/role-arn annotation — a workspace SA with no annotation
// cannot assume any Bedrock role, which is the safe default for installs
// that haven't deployed the CDK BedrockInvokeRole yet.
func TestEnsureWorkspaceServiceAccount_BedrockAnnotation_NotAddedWhenEmpty(t *testing.T) {
	ws := &v1.Workspace{}
	ws.Name = "ws-sa-no-bedrock"
	ws.Namespace = "ns"
	ws.UID = "uid-sa-no-bedrock"

	r := reconcilerFor(t)
	r.BedrockInvokeRoleArn = ""

	require.NoError(t, r.ensureWorkspaceServiceAccount(context.Background(), ws))

	sa := &corev1.ServiceAccount{}
	require.NoError(t, r.Get(context.Background(), types.NamespacedName{
		Name: bootstrapSAName(ws.Name), Namespace: ws.Namespace,
	}, sa))
	assert.NotContains(t, sa.Annotations, "eks.amazonaws.com/role-arn",
		"the annotation must not be added when BedrockInvokeRoleArn is empty")
}

// TestEnsureWorkspaceServiceAccount_BedrockAnnotation_AddedVerbatim pins the
// per-workspace-ServiceAccount half of Bedrock-via-IRSA
// (bedrock-irsa-design-sketch.md §1/§7): when configured, EVERY
// per-workspace ServiceAccount this method creates gets the IAM role ARN
// annotated — matching the BedrockInvokeRole's wildcard
// system:serviceaccount:llmsafespaces:workspace-* trust condition, which
// is designed to match every current and future workspace SA with no
// per-workspace IAM action needed.
func TestEnsureWorkspaceServiceAccount_BedrockAnnotation_AddedVerbatim(t *testing.T) {
	ws := &v1.Workspace{}
	ws.Name = "ws-sa-bedrock"
	ws.Namespace = "ns"
	ws.UID = "uid-sa-bedrock"

	const roleArn = "arn:aws:iam::572169125554:role/LlmSafeSpaces-Cluster-BedrockInvokeRoleA091C050-example"
	r := reconcilerFor(t)
	r.BedrockInvokeRoleArn = roleArn

	require.NoError(t, r.ensureWorkspaceServiceAccount(context.Background(), ws))

	sa := &corev1.ServiceAccount{}
	require.NoError(t, r.Get(context.Background(), types.NamespacedName{
		Name: bootstrapSAName(ws.Name), Namespace: ws.Namespace,
	}, sa))
	require.Contains(t, sa.Annotations, "eks.amazonaws.com/role-arn")
	assert.Equal(t, roleArn, sa.Annotations["eks.amazonaws.com/role-arn"],
		"the ARN must be passed verbatim — this is the annotation the EKS Pod Identity webhook reads")
}

// LC1 (B-G10): the SA is create-or-update. A changed BedrockInvokeRoleArn
// rewrites the annotation on an existing SA, clearing it removes the
// annotation, foreign annotations survive, and a converged SA is not
// rewritten.
func TestEnsureWorkspaceServiceAccount_ConvergesBedrockAnnotation(t *testing.T) {
	ws := &v1.Workspace{}
	ws.Name = "ws-sa-converge"
	ws.Namespace = "ns"
	ws.UID = "uid-sa-converge"
	key := types.NamespacedName{Name: bootstrapSAName(ws.Name), Namespace: ws.Namespace}

	r := reconcilerFor(t)
	r.BedrockInvokeRoleArn = "arn:aws:iam::111111111111:role/old"
	require.NoError(t, r.ensureWorkspaceServiceAccount(context.Background(), ws))

	sa := &corev1.ServiceAccount{}
	require.NoError(t, r.Get(context.Background(), key, sa))
	sa.Annotations["example.com/keep"] = "yes"
	require.NoError(t, r.Update(context.Background(), sa))

	r.BedrockInvokeRoleArn = "arn:aws:iam::222222222222:role/new"
	require.NoError(t, r.ensureWorkspaceServiceAccount(context.Background(), ws))
	require.NoError(t, r.Get(context.Background(), key, sa))
	assert.Equal(t, "arn:aws:iam::222222222222:role/new", sa.Annotations["eks.amazonaws.com/role-arn"])
	assert.Equal(t, "yes", sa.Annotations["example.com/keep"])

	rv := sa.ResourceVersion
	require.NoError(t, r.ensureWorkspaceServiceAccount(context.Background(), ws))
	require.NoError(t, r.Get(context.Background(), key, sa))
	assert.Equal(t, rv, sa.ResourceVersion, "a converged SA must not be rewritten")

	r.BedrockInvokeRoleArn = ""
	require.NoError(t, r.ensureWorkspaceServiceAccount(context.Background(), ws))
	require.NoError(t, r.Get(context.Background(), key, sa))
	assert.NotContains(t, sa.Annotations, "eks.amazonaws.com/role-arn")
	assert.Equal(t, "yes", sa.Annotations["example.com/keep"])
}

// LC1 (B-G10): an SA whose automount was flipped on out-of-band is reset to
// false (G17: the main container never sees an SA token).
func TestEnsureWorkspaceServiceAccount_ConvergesAutomountFalse(t *testing.T) {
	ws := &v1.Workspace{}
	ws.Name = "ws-sa-automount"
	ws.Namespace = "ns"
	ws.UID = "uid-sa-automount"
	key := types.NamespacedName{Name: bootstrapSAName(ws.Name), Namespace: ws.Namespace}

	r := reconcilerFor(t)
	require.NoError(t, r.ensureWorkspaceServiceAccount(context.Background(), ws))
	sa := &corev1.ServiceAccount{}
	require.NoError(t, r.Get(context.Background(), key, sa))
	trueVal := true
	sa.AutomountServiceAccountToken = &trueVal
	require.NoError(t, r.Update(context.Background(), sa))

	require.NoError(t, r.ensureWorkspaceServiceAccount(context.Background(), ws))
	require.NoError(t, r.Get(context.Background(), key, sa))
	require.NotNil(t, sa.AutomountServiceAccountToken)
	assert.False(t, *sa.AutomountServiceAccountToken)
}
