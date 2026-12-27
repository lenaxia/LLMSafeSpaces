// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package webhooks

// spec.owner immutability (owner-user pod label, the k8s MCP selector).
//
// The controller derives llmsafespaces.dev/owner-user (and
// llmsafespaces.dev/tenant) from spec.owner, so a writable spec.owner would
// be a writable authorization selector. spec.owner is set exactly once, by
// the API at create, from the authenticated caller (buildWorkspaceCRD); no
// API path writes it afterwards. The validating webhook makes that an
// enforced invariant: any UPDATE that changes spec.owner is denied, for
// every principal that can reach the workspaces endpoint.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

func ownerTestValidator(t *testing.T) *WorkspaceValidator {
	t.Helper()
	return &WorkspaceValidator{Decoder: admission.NewDecoder(newScheme(t)), MaxStorageGi: 1024}
}

func TestOwnerImmutable_DeniesUserIDChange(t *testing.T) {
	v := ownerTestValidator(t)
	oldWs := minimalValidWorkspace()
	oldWs.Spec.Owner = v1.WorkspaceOwner{UserID: "owner-uuid"}
	newWs := oldWs.DeepCopy()
	newWs.Spec.Owner.UserID = "attacker-uuid"

	resp := v.Handle(context.Background(), newWorkspaceUpdateRequest(t, oldWs, newWs))
	require.False(t, resp.Allowed, "changing spec.owner.userID must be denied")
	assert.Contains(t, resp.Result.Message, "spec.owner is immutable")
}

func TestOwnerImmutable_DeniesOrgIDChange(t *testing.T) {
	v := ownerTestValidator(t)
	oldWs := minimalValidWorkspace()
	oldWs.Spec.Owner = v1.WorkspaceOwner{UserID: "owner-uuid", OrgID: "org-a"}

	for name, org := range map[string]string{"switch org": "org-b", "drop org": ""} {
		t.Run(name, func(t *testing.T) {
			newWs := oldWs.DeepCopy()
			newWs.Spec.Owner.OrgID = org
			resp := v.Handle(context.Background(), newWorkspaceUpdateRequest(t, oldWs, newWs))
			require.False(t, resp.Allowed, "changing spec.owner.orgID must be denied")
		})
	}
}

func TestOwnerImmutable_DeniesClearingOwner(t *testing.T) {
	v := ownerTestValidator(t)
	oldWs := minimalValidWorkspace()
	newWs := oldWs.DeepCopy()
	newWs.Spec.Owner = v1.WorkspaceOwner{}

	resp := v.Handle(context.Background(), newWorkspaceUpdateRequest(t, oldWs, newWs))
	require.False(t, resp.Allowed, "clearing spec.owner must be denied")
}

func TestOwnerImmutable_DeniesClaimingAnOwnerlessWorkspace(t *testing.T) {
	// An empty owner (operator-created via kubectl) must not be claimable
	// later — that would hand a user the selector on an existing pod.
	v := ownerTestValidator(t)
	oldWs := minimalValidWorkspace()
	oldWs.Spec.Owner = v1.WorkspaceOwner{}
	newWs := oldWs.DeepCopy()
	newWs.Spec.Owner.UserID = "attacker-uuid"

	resp := v.Handle(context.Background(), newWorkspaceUpdateRequest(t, oldWs, newWs))
	require.False(t, resp.Allowed)
}

func TestOwnerImmutable_AllowsUnchangedOwnerWithOtherSpecChanges(t *testing.T) {
	// Every legitimate API write (suspend, restartGeneration, devPreview,
	// harness bind, annotations) round-trips spec.owner unchanged.
	v := ownerTestValidator(t)
	oldWs := minimalValidWorkspace()
	oldWs.Spec.Owner = v1.WorkspaceOwner{UserID: "owner-uuid", OrgID: "org-a"}
	newWs := oldWs.DeepCopy()
	suspend := true
	newWs.Spec.Suspend = &suspend
	newWs.Spec.RestartGeneration++
	newWs.Labels = map[string]string{"llmsafespaces.dev/owner-user": "attacker-uuid"}

	resp := v.Handle(context.Background(), newWorkspaceUpdateRequest(t, oldWs, newWs))
	require.True(t, resp.Allowed, "an UPDATE that leaves spec.owner alone must pass: %v", resp.Result)
}

func TestOwnerImmutable_CreateAllowsAnyOwner(t *testing.T) {
	// CREATE has no prior value; the API sets owner from the
	// authenticated caller (pinned on the API side).
	v := ownerTestValidator(t)
	ws := minimalValidWorkspace()
	ws.Spec.Owner = v1.WorkspaceOwner{UserID: "owner-uuid", OrgID: "org-a"}

	resp := v.Handle(context.Background(), newWorkspaceCreateRequest(t, ws))
	require.True(t, resp.Allowed, "%v", resp.Result)
}
