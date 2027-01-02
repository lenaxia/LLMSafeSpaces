// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	"github.com/lenaxia/llmsafespaces/api/internal/services/policy"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// These tests wire the REAL policy.Service (decode + intersect) into
// CreateWorkspace, so a policy the stub checker would inject directly but the
// real decoder drops (allowed_image_configs) or misreads (a stored 0) is caught.

type rowPolicyStore struct{ rows []*types.OrgPolicy }

func (s *rowPolicyStore) GetOrgPolicies(_ context.Context, _ string) ([]*types.OrgPolicy, error) {
	return s.rows, nil
}

func policyRow(t *testing.T, key types.OrgPolicyKey, v any) *types.OrgPolicy {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return &types.OrgPolicy{Key: key, Value: b}
}

func orgFixture(t *testing.T, orgID string, rows ...*types.OrgPolicy) *fixture {
	t.Helper()
	f := newFixture(t)
	org := newStubOrgChecker()
	org.members[orgID+":user-1"] = true
	org.userOrgID["user-1"] = orgID
	f.svc.SetOrgStore(org)
	f.svc.SetPolicyChecker(policy.New(&rowPolicyStore{rows: rows}, nil))
	return f
}

func TestCreateWorkspace_RealPolicy_StoredZeroLimits_AllowCreate(t *testing.T) {
	ctx := context.Background()
	orgID := "org-1"
	f := orgFixture(t, orgID,
		policyRow(t, types.PolicyMaxWorkspacesPerMember, 0),
		policyRow(t, types.PolicyMaxActiveWorkspacesPerMem, 0),
	)
	f.ws.On("Create", mock.Anything, mock.Anything).Return(crdWorkspace("ws-1", "default", "user-1", "1Gi"), nil)
	f.db.On("CreateWorkspace", ctx, mock.Anything).Return(nil)
	f.db.On("CountWorkspacesByUserAndOrg", mock.Anything, "user-1", orgID).Return(7, nil)
	f.db.On("CountActiveWorkspacesByUserAndOrg", mock.Anything, "user-1", orgID).Return(4, nil)

	_, err := f.svc.CreateWorkspace(ctx, "user-1", types.CreateWorkspaceRequest{
		Name: "ws", OrgID: &orgID, Runtime: "python", StorageSize: "1Gi",
	})
	require.NoError(t, err, "a stored 0 is labeled 'unlimited' and must not block creates")
}

func TestCreateWorkspace_RealPolicy_PositiveLimit_StillEnforced(t *testing.T) {
	ctx := context.Background()
	orgID := "org-1"
	f := orgFixture(t, orgID, policyRow(t, types.PolicyMaxWorkspacesPerMember, 2))
	f.db.On("CountWorkspacesByUserAndOrg", mock.Anything, "user-1", orgID).Return(2, nil)
	f.db.On("CountActiveWorkspacesByUserAndOrg", mock.Anything, "user-1", orgID).Return(0, nil)

	_, err := f.svc.CreateWorkspace(ctx, "user-1", types.CreateWorkspaceRequest{
		Name: "ws", OrgID: &orgID, Runtime: "python", StorageSize: "1Gi",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "workspace quota exceeded")
}

func orgImageStore(hash string) *fakeImageFactoryStore {
	return &fakeImageFactoryStore{
		results: map[imagefactory.ConfigScope]struct {
			cfg      imagefactory.Config
			imageRef string
			err      error
		}{
			imagefactory.ScopeOrg: {
				cfg:      imagefactory.Config{ID: "cfg-org", Hash: hash, Status: imagefactory.StatusReady},
				imageRef: "ghcr.io/lenaxia/ws:" + hash,
			},
		},
	}
}

func TestCreateWorkspace_RealPolicy_AllowedImageConfigs_BlocksUnlisted(t *testing.T) {
	ctx := context.Background()
	orgID := "org-1"
	f := orgFixture(t, orgID, policyRow(t, types.PolicyAllowedImageConfigs, []string{"s-allowed"}))
	f.db.On("CountWorkspacesByUserAndOrg", mock.Anything, "user-1", orgID).Return(0, nil)
	f.db.On("CountActiveWorkspacesByUserAndOrg", mock.Anything, "user-1", orgID).Return(0, nil)
	f.svc.SetImageFactoryStore(orgImageStore("s-blocked"))

	_, err := f.svc.CreateWorkspace(ctx, "user-1", types.CreateWorkspaceRequest{
		Name: "ws", OrgID: &orgID, StorageSize: "1Gi", ImageConfigHash: "s-blocked",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not in your organization's allowed image list")
	f.ws.AssertNotCalled(t, "Create", mock.Anything, mock.Anything)
}

func TestCreateWorkspace_RealPolicy_AllowedImageConfigs_AllowsListed(t *testing.T) {
	ctx := context.Background()
	orgID := "org-1"
	f := orgFixture(t, orgID, policyRow(t, types.PolicyAllowedImageConfigs, []string{"s-allowed"}))
	f.ws.On("Create", mock.Anything, mock.Anything).Return(crdWorkspace("ws-1", "default", "user-1", "1Gi"), nil)
	f.db.On("CreateWorkspace", ctx, mock.Anything).Return(nil)
	f.db.On("CountWorkspacesByUserAndOrg", mock.Anything, "user-1", orgID).Return(0, nil)
	f.db.On("CountActiveWorkspacesByUserAndOrg", mock.Anything, "user-1", orgID).Return(0, nil)
	f.svc.SetImageFactoryStore(orgImageStore("s-allowed"))

	_, err := f.svc.CreateWorkspace(ctx, "user-1", types.CreateWorkspaceRequest{
		Name: "ws", OrgID: &orgID, StorageSize: "1Gi", ImageConfigHash: "s-allowed",
	})
	require.NoError(t, err)
}

func TestCreateWorkspace_RealPolicy_EmptyAllowedImageConfigs_Unrestricted(t *testing.T) {
	ctx := context.Background()
	orgID := "org-1"
	f := orgFixture(t, orgID, policyRow(t, types.PolicyAllowedImageConfigs, []string{}))
	f.ws.On("Create", mock.Anything, mock.Anything).Return(crdWorkspace("ws-1", "default", "user-1", "1Gi"), nil)
	f.db.On("CreateWorkspace", ctx, mock.Anything).Return(nil)
	f.db.On("CountWorkspacesByUserAndOrg", mock.Anything, "user-1", orgID).Return(0, nil)
	f.db.On("CountActiveWorkspacesByUserAndOrg", mock.Anything, "user-1", orgID).Return(0, nil)
	f.svc.SetImageFactoryStore(orgImageStore("s-any"))

	_, err := f.svc.CreateWorkspace(ctx, "user-1", types.CreateWorkspaceRequest{
		Name: "ws", OrgID: &orgID, StorageSize: "1Gi", ImageConfigHash: "s-any",
	})
	require.NoError(t, err, "an empty list is the 'restriction off' value")
}
