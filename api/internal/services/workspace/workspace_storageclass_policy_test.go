// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	apierrors "github.com/lenaxia/llmsafespaces/api/internal/errors"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// Settings audit S5 / F9: a Helm-pinned workspace.defaultStorageClass is
// POLICY, not just a default. Pre-S5 applyWorkspaceDefaults only filled
// an EMPTY class, so any authenticated user could
// `POST /workspaces {"storageClass":"longhorn"}` past the pin. The pin
// now rejects a differing request-body class with 422 before any CRD
// write; an admin-set (Tier 2, unpinned) default stays a default.

func newPinnedFixture(t *testing.T, pin string) *fixture {
	t.Helper()
	f := newFixture(t)
	is := newTestSettings(map[string]any{})
	is.SetHelmOverrides(map[string]any{"workspace.defaultStorageClass": pin})
	f.svc.SetInstanceSettings(is)
	return f
}

func TestCreateWorkspace_HelmPin_DifferentRequestClass_422(t *testing.T) {
	f := newPinnedFixture(t, "longhorn-2r")
	ctx := context.Background()

	req := types.CreateWorkspaceRequest{Name: "t", StorageSize: "1Gi", Runtime: "base", StorageClass: "longhorn"}
	_, err := f.svc.CreateWorkspace(ctx, "user1", req)
	require.Error(t, err)
	var apiErr *apierrors.APIError
	require.True(t, errors.As(err, &apiErr), "want a typed APIError, got %T: %v", err, err)
	assert.Equal(t, http.StatusUnprocessableEntity, apiErr.StatusCode())
	assert.Equal(t, "storageClass", apiErr.Details["field"])
	assert.Contains(t, apiErr.Message, "longhorn-2r", "the message names the pinned class")
	f.ws.AssertNotCalled(t, "Create", mock.Anything, mock.Anything)
	f.db.AssertNotCalled(t, "CreateWorkspace", mock.Anything, mock.Anything)
}

func TestCreateWorkspace_HelmPin_SameRequestClass_Allowed(t *testing.T) {
	f := newPinnedFixture(t, "longhorn-2r")
	ctx := context.Background()
	f.ws.On("Create", mock.Anything, mock.MatchedBy(func(ws *v1.Workspace) bool {
		return ws.Spec.Storage.StorageClassName == "longhorn-2r"
	})).Return(crdWorkspace("ws-1", "default", "user1", "1Gi"), nil)
	f.db.On("CreateWorkspace", ctx, mock.Anything).Return(nil)

	req := types.CreateWorkspaceRequest{Name: "t", StorageSize: "1Gi", Runtime: "base", StorageClass: "longhorn-2r"}
	_, err := f.svc.CreateWorkspace(ctx, "user1", req)
	assert.NoError(t, err)
	f.ws.AssertExpectations(t)
}

func TestCreateWorkspace_HelmPin_EmptyRequestClass_GetsPin(t *testing.T) {
	f := newPinnedFixture(t, "longhorn-2r")
	ctx := context.Background()
	f.ws.On("Create", mock.Anything, mock.MatchedBy(func(ws *v1.Workspace) bool {
		return ws.Spec.Storage.StorageClassName == "longhorn-2r"
	})).Return(crdWorkspace("ws-1", "default", "user1", "1Gi"), nil)
	f.db.On("CreateWorkspace", ctx, mock.Anything).Return(nil)

	req := types.CreateWorkspaceRequest{Name: "t", StorageSize: "1Gi", Runtime: "base"}
	_, err := f.svc.CreateWorkspace(ctx, "user1", req)
	assert.NoError(t, err)
	f.ws.AssertExpectations(t)
}

func TestCreateWorkspace_AdminDefaultNotPinned_RequestClassStillWins(t *testing.T) {
	// Boundary: only a HELM pin is policy. A Tier-2 admin default (no
	// pin) keeps its pre-S5 semantics; the webhook allow-list is the
	// cluster-level gate for that case.
	f := newDefaultsFixture(t, map[string]any{"workspace.defaultStorageClass": "fast-ssd"})
	ctx := context.Background()
	f.ws.On("Create", mock.Anything, mock.MatchedBy(func(ws *v1.Workspace) bool {
		return ws.Spec.Storage.StorageClassName == "slow-hdd"
	})).Return(crdWorkspace("ws-1", "default", "user1", "1Gi"), nil)
	f.db.On("CreateWorkspace", ctx, mock.Anything).Return(nil)

	req := types.CreateWorkspaceRequest{Name: "t", StorageSize: "1Gi", Runtime: "base", StorageClass: "slow-hdd"}
	_, err := f.svc.CreateWorkspace(ctx, "user1", req)
	assert.NoError(t, err)
}

func TestRefreshWorkspaceCompute_HelmPin_StorageClassUnchanged(t *testing.T) {
	// The pin must not be force-written onto an existing workspace whose
	// PVC was provisioned with another class (or the cluster default).
	for _, existing := range []string{"", "longhorn"} {
		t.Run("existing="+existing, func(t *testing.T) {
			f := newPinnedFixture(t, "longhorn-2r")
			ctx := context.Background()
			crd := crdWorkspace("ws-1", "default", "user1", "10Gi")
			crd.Status.Phase = v1.WorkspacePhaseActive
			crd.Spec.Storage.StorageClassName = existing
			f.db.On("GetWorkspace", ctx, "ws-1").Return(dbWorkspace("ws-1", "user1", "my-ws", "10Gi"), nil)
			f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)
			f.ws.On("Update", mock.Anything, mock.MatchedBy(func(ws *v1.Workspace) bool {
				return ws.Spec.Storage.StorageClassName == existing
			})).Return(crd, nil)

			_, err := f.svc.RefreshWorkspaceCompute(ctx, "user1", "ws-1")
			require.NoError(t, err)
			f.ws.AssertExpectations(t)
		})
	}
}

func TestCreateWorkspace_HelmPin_WrongTyped_FailsClosed(t *testing.T) {
	// A non-string pin must not read as "no pin" and let the request
	// class through (review finding helm-pinned-any-style).
	f := newFixture(t)
	is := newTestSettings(map[string]any{})
	is.SetHelmOverrides(map[string]any{"workspace.defaultStorageClass": 42})
	f.svc.SetInstanceSettings(is)

	req := types.CreateWorkspaceRequest{Name: "t", StorageSize: "1Gi", Runtime: "base", StorageClass: "longhorn"}
	_, err := f.svc.CreateWorkspace(context.Background(), "user1", req)
	require.Error(t, err)
	f.ws.AssertNotCalled(t, "Create", mock.Anything, mock.Anything)
	f.db.AssertNotCalled(t, "CreateWorkspace", mock.Anything, mock.Anything)
}
