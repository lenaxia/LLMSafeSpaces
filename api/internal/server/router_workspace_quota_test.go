// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	apilogger "github.com/lenaxia/llmsafespaces/api/internal/logger"
	imocks "github.com/lenaxia/llmsafespaces/api/internal/mocks"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// S8 (settings audit F22): the per-user total-workspace quota is the
// instance setting workspace.maxWorkspacesPerUser, read per request —
// the LLMSAFESPACES_MAX_WORKSPACES_PER_USER env read is gone.

type wsQuotaFixture struct {
	router   *gin.Engine
	ws       *imocks.MockWorkspaceService
	db       *imocks.MockDatabaseService
	settings *settings.InstanceService
}

func newWorkspaceQuotaFixture(t *testing.T, seed map[string]any, withSettings bool) *wsQuotaFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	log, err := apilogger.New(false, "error", "json")
	require.NoError(t, err)

	auth := &imocks.MockAuthMiddlewareService{}
	met := &imocks.MockMetricsService{}
	ws := &imocks.MockWorkspaceService{}
	db := &imocks.MockDatabaseService{}
	met.On("RecordRequest", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
	auth.On("AuthMiddleware").Return(gin.HandlerFunc(func(c *gin.Context) {
		c.Set("userID", "test-user")
		c.Next()
	}))
	auth.On("GetUserID", mock.Anything).Return("test-user")

	var inst *settings.InstanceService
	if withSettings {
		data := map[string]json.RawMessage{}
		for k, v := range seed {
			raw, mErr := json.Marshal(v)
			require.NoError(t, mErr)
			data[k] = raw
		}
		inst = settings.NewInstanceService(&settingsStore{data: data}, nil)
		require.NoError(t, inst.Start())
	}

	svc := &mockServices{auth: auth, metrics: met, workspace: ws, database: db}
	router := NewRouter(svc, log, nil, RouterConfig{InstanceSettings: inst})
	return &wsQuotaFixture{router: router, ws: ws, db: db, settings: inst}
}

func (f *wsQuotaFixture) create(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces", strings.NewReader(`{"name":"q","runtime":"python"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer x")
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	return w
}

func (f *wsQuotaFixture) userOwns(n int) {
	f.db.On("ListWorkspaces", mock.Anything, "test-user", 1, 0).
		Return([]*types.WorkspaceMetadata{}, &types.PaginationMetadata{Total: n}, nil)
}

func (f *wsQuotaFixture) createSucceeds() {
	f.ws.On("CreateWorkspace", mock.Anything, "test-user", mock.Anything).
		Return(&types.Workspace{ID: "ws-new"}, nil)
}

func TestCreateWorkspace_QuotaSetting_AtCapRejects429(t *testing.T) {
	f := newWorkspaceQuotaFixture(t, map[string]any{settings.KeyWorkspaceMaxWorkspacesPerUser.Name(): 3}, true)
	f.userOwns(3)

	w := f.create(t)

	require.Equal(t, http.StatusTooManyRequests, w.Code, w.Body.String())
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, "workspace quota exceeded", body["error"])
	assert.EqualValues(t, 3, body["limit"])
	f.ws.AssertNotCalled(t, "CreateWorkspace", mock.Anything, mock.Anything, mock.Anything)
}

func TestCreateWorkspace_QuotaSetting_BelowCapCreates(t *testing.T) {
	f := newWorkspaceQuotaFixture(t, map[string]any{settings.KeyWorkspaceMaxWorkspacesPerUser.Name(): 3}, true)
	f.userOwns(2)
	f.createSucceeds()

	w := f.create(t)

	assert.Equal(t, http.StatusCreated, w.Code, w.Body.String())
}

// The default (0 = unlimited) never consults the workspace count.
func TestCreateWorkspace_QuotaSetting_DefaultUnlimited(t *testing.T) {
	f := newWorkspaceQuotaFixture(t, nil, true)
	f.createSucceeds()

	w := f.create(t)

	assert.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	f.db.AssertNotCalled(t, "ListWorkspaces", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
}

// The AC pin: an admin change applies to the NEXT request — no restart,
// no re-wiring. Unlimited → cap 2 rejects; raising it to 5 admits.
func TestCreateWorkspace_QuotaSetting_ChangeAppliesWithoutRestart(t *testing.T) {
	f := newWorkspaceQuotaFixture(t, nil, true)
	f.userOwns(2)
	f.createSucceeds()
	key := settings.KeyWorkspaceMaxWorkspacesPerUser.Name()

	require.Equal(t, http.StatusCreated, f.create(t).Code, "unlimited by default")

	require.NoError(t, f.settings.Set(context.Background(), key, 2))
	require.Equal(t, http.StatusTooManyRequests, f.create(t).Code, "the lowered cap must bind on the next request")

	require.NoError(t, f.settings.Set(context.Background(), key, 5))
	require.Equal(t, http.StatusCreated, f.create(t).Code, "the raised cap must bind on the next request")
}

// The removed env knob is inert: setting it changes nothing.
func TestCreateWorkspace_QuotaEnvIsIgnored(t *testing.T) {
	t.Setenv("LLMSAFESPACES_MAX_WORKSPACES_PER_USER", "1")
	f := newWorkspaceQuotaFixture(t, nil, true)
	f.userOwns(5)
	f.createSucceeds()

	assert.Equal(t, http.StatusCreated, f.create(t).Code)
}

// A count failure keeps the pre-existing fail-open posture (the quota
// is a policy cap, not a security boundary; the DB error surfaces in
// the create path itself).
func TestCreateWorkspace_QuotaSetting_CountErrorFailsOpen(t *testing.T) {
	f := newWorkspaceQuotaFixture(t, map[string]any{settings.KeyWorkspaceMaxWorkspacesPerUser.Name(): 1}, true)
	f.db.On("ListWorkspaces", mock.Anything, "test-user", 1, 0).Return(nil, nil, errors.New("db down"))
	f.createSucceeds()

	assert.Equal(t, http.StatusCreated, f.create(t).Code)
}

// No instance settings wired (unit/dev harness) = no quota.
func TestCreateWorkspace_QuotaSetting_NilSettingsUnlimited(t *testing.T) {
	f := newWorkspaceQuotaFixture(t, nil, false)
	f.createSucceeds()

	assert.Equal(t, http.StatusCreated, f.create(t).Code)
}
