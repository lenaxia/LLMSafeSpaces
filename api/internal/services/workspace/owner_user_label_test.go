// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// Owner-user label (llmsafespaces.dev/owner-user) — API side.
//
// The CRD metadata label mirrors the controller's pod label so workspace
// and pod selectors stay consistent. Both are derived from the
// AUTHENTICATED caller's userID (the router's authSvc.GetUserID), never
// from the request body: CreateWorkspaceRequest has no owner field, and
// user-supplied labels are merged first and then overwritten by the
// system labels.

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

const ownerUserLabelKey = "llmsafespaces.dev/owner-user"

func TestOwnerUserLabel_BuildCRD_PersonalWorkspace(t *testing.T) {
	crd := buildWorkspaceCRD("ws-1", "user-abc", types.CreateWorkspaceRequest{Name: "w"}, "default")
	require.Equal(t, "user-abc", crd.Labels[ownerUserLabelKey])
	require.Equal(t, "user-abc", crd.Spec.Owner.UserID)
}

func TestOwnerUserLabel_BuildCRD_OrgWorkspace_IsUserNotOrg(t *testing.T) {
	org := "org-xyz"
	crd := buildWorkspaceCRD("ws-1", "user-abc", types.CreateWorkspaceRequest{Name: "w", OrgID: &org}, "default")
	require.Equal(t, "user-abc", crd.Labels[ownerUserLabelKey], "owner-user is the human, not the org")
	require.Equal(t, "org-xyz", crd.Labels["llmsafespaces.dev/tenant"])
}

func TestOwnerUserLabel_BuildCRD_UserLabelsCannotSpoof(t *testing.T) {
	req := types.CreateWorkspaceRequest{
		Name: "w",
		Labels: map[string]string{
			ownerUserLabelKey: "victim-user",
			"env":             "dev",
		},
	}
	crd := buildWorkspaceCRD("ws-1", "user-abc", req, "default")
	require.Equal(t, "user-abc", crd.Labels[ownerUserLabelKey], "system owner-user label must win over user-supplied labels")
	require.Equal(t, "dev", crd.Labels["env"], "unrelated user labels preserved")
}

// TestOwnerUserLabel_CreateWorkspace_BodyCannotSetOwner drives the real
// CreateWorkspace path with a hostile JSON body (decoded exactly as the
// router's ShouldBindJSON does) and asserts the Workspace the API submits
// to Kubernetes carries the authenticated caller as owner — on spec.owner
// AND on the owner-user label.
func TestOwnerUserLabel_CreateWorkspace_BodyCannotSetOwner(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	body := `{
		"name": "w", "runtime": "python", "storageSize": "1Gi",
		"owner": {"userID": "victim-user"},
		"spec": {"owner": {"userID": "victim-user"}},
		"userId": "victim-user",
		"labels": {"llmsafespaces.dev/owner-user": "victim-user", "llmsafespaces.dev/tenant": "victim-user", "user-id": "victim-user"}
	}`
	var req types.CreateWorkspaceRequest
	require.NoError(t, json.Unmarshal([]byte(body), &req))

	var submitted *v1.Workspace
	f.ws.On("Create", mock.Anything, mock.MatchedBy(func(w *v1.Workspace) bool {
		submitted = w
		return true
	})).Return(crdWorkspace("ws-1", "default", "user-1", "1Gi"), nil)
	f.db.On("CreateWorkspace", mock.Anything, mock.Anything).Return(nil)

	_, err := f.svc.CreateWorkspace(ctx, "user-1", req)
	require.NoError(t, err)
	require.NotNil(t, submitted, "the Workspace CRD must have been submitted")

	require.Equal(t, v1.WorkspaceOwner{UserID: "user-1"}, submitted.Spec.Owner, "spec.owner comes from the authenticated caller only")
	require.Equal(t, "user-1", submitted.Labels[ownerUserLabelKey])
	require.Equal(t, "user-1", submitted.Labels["llmsafespaces.dev/tenant"])
	require.Equal(t, "user-1", submitted.Labels["user-id"])
}
