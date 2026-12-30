// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	"github.com/lenaxia/llmsafespaces/api/internal/interfaces"
	apilogger "github.com/lenaxia/llmsafespaces/api/internal/logger"
	"github.com/lenaxia/llmsafespaces/api/internal/middleware"
	imocks "github.com/lenaxia/llmsafespaces/api/internal/mocks"
	"github.com/lenaxia/llmsafespaces/api/internal/services/workspace"
	kmocks "github.com/lenaxia/llmsafespaces/mocks/kubernetes"
	lmocks "github.com/lenaxia/llmsafespaces/mocks/logger"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
)

// Settings audit S5 (F9, F10) — the HTTP surface of storage-class policy,
// through the REAL router / handler and the REAL workspace + settings
// services (only the K8s client and DB are mocks; the pin rejection is
// decided before either is touched).

// realWorkspaceServices serves a REAL *workspace.Service behind the
// production NewRouter wiring.
type realWorkspaceServices struct {
	mockServices
	ws *workspace.Service
}

func (s *realWorkspaceServices) GetWorkspace() interfaces.WorkspaceService { return s.ws }

func newPinnedRouter(t *testing.T, pin string) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	log, err := apilogger.New(false, "error", "json")
	require.NoError(t, err)

	wlog := lmocks.NewMockLogger()
	for _, m := range []string{"Info", "Debug", "Warn"} {
		wlog.On(m, mock.Anything, mock.Anything).Maybe()
	}
	wlog.On("Error", mock.Anything, mock.Anything, mock.Anything).Maybe()
	wlog.On("With", mock.Anything).Return(wlog).Maybe()
	db := &imocks.MockDatabaseService{}
	wsSvc, err := workspace.New(wlog, kmocks.NewMockKubernetesClient(), db, nil, nil, &workspace.Config{Namespace: "default"})
	require.NoError(t, err)

	is := settings.NewInstanceService(&memSettingsStore{
		instance: map[string]json.RawMessage{},
		users:    map[string]map[string]json.RawMessage{},
	}, nil)
	is.SetHelmOverrides(map[string]any{"workspace.defaultStorageClass": pin})
	wsSvc.SetInstanceSettings(is)

	auth := &imocks.MockAuthMiddlewareService{}
	met := &imocks.MockMetricsService{}
	met.On("RecordRequest", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
	met.On("IncrementActiveConnections", mock.Anything, mock.Anything).Maybe()
	met.On("DecrementActiveConnections", mock.Anything, mock.Anything).Maybe()
	auth.On("AuthMiddleware").Return(gin.HandlerFunc(func(c *gin.Context) {
		c.Set("userID", "test-user")
		c.Next()
	}))
	auth.On("GetUserID", mock.Anything).Return("test-user")

	svc := &realWorkspaceServices{mockServices: mockServices{auth: auth, metrics: met, database: db}, ws: wsSvc}
	return NewRouter(svc, log, nil, RouterConfig{Debug: false})
}

func TestS5_PostWorkspaces_HelmPin_DifferentClass_422(t *testing.T) {
	r := newPinnedRouter(t, "longhorn-2r")
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces",
		strings.NewReader(`{"name":"x","storageSize":"1Gi","runtime":"base","storageClass":"longhorn"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer t")
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnprocessableEntity, w.Code, "body: %s", w.Body.String())
	assert.Contains(t, w.Body.String(), "longhorn-2r")
}

// --- PUT /admin/settings/workspace.defaultStorageClass save-time check ---

func newAdminSettingsRouter(t *testing.T, validator settings.ValueValidator) (*gin.Engine, *memSettingsStore) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	store := &memSettingsStore{
		instance: map[string]json.RawMessage{},
		users:    map[string]map[string]json.RawMessage{},
	}
	is := settings.NewInstanceService(store, nil)
	is.SetValueValidator("workspace.defaultStorageClass", validator)
	h := handlers.NewSettingsHandler(is, settings.NewUserService(store, nil))

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("userID", "admin-1")
		c.Set("userRole", "admin")
		c.Next()
	})
	admin := r.Group("/api/v1/admin/settings")
	admin.Use(middleware.AdminGuard())
	admin.PUT("/:key", h.SetAdminSetting)
	return r, store
}

func putSetting(r *gin.Engine, key, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings/"+key, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	return w
}

func TestS5_PutDefaultStorageClass_NotFound_422(t *testing.T) {
	r, store := newAdminSettingsRouter(t, func(_ context.Context, v any) error {
		return fmt.Errorf("%w: StorageClass %q not found", settings.ErrValueRejected, v)
	})
	w := putSetting(r, "workspace.defaultStorageClass", `{"value":"longhrn-2r"}`)
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code, "body: %s", w.Body.String())
	assert.Contains(t, w.Body.String(), "StorageClass")
	assert.Contains(t, w.Body.String(), "not found")
	_, persisted := store.instance["workspace.defaultStorageClass"]
	assert.False(t, persisted)
}

func TestS5_PutDefaultStorageClass_ValidatorUnavailable_503(t *testing.T) {
	r, store := newAdminSettingsRouter(t, func(context.Context, any) error {
		return fmt.Errorf("%w: apiserver unreachable", settings.ErrValidatorUnavailable)
	})
	w := putSetting(r, "workspace.defaultStorageClass", `{"value":"gp3"}`)
	assert.Equal(t, http.StatusServiceUnavailable, w.Code, "body: %s", w.Body.String())
	_, persisted := store.instance["workspace.defaultStorageClass"]
	assert.False(t, persisted)
}

func TestS5_PutDefaultStorageClass_Exists_200(t *testing.T) {
	r, store := newAdminSettingsRouter(t, func(context.Context, any) error { return nil })
	w := putSetting(r, "workspace.defaultStorageClass", `{"value":"gp3"}`)
	assert.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body.String())
	assert.JSONEq(t, `"gp3"`, string(store.instance["workspace.defaultStorageClass"]))
}
