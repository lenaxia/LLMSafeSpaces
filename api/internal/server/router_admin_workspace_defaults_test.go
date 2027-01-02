// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	k8sfake "k8s.io/client-go/kubernetes/fake"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	apilogger "github.com/lenaxia/llmsafespaces/api/internal/logger"
	imocks "github.com/lenaxia/llmsafespaces/api/internal/mocks"
	kmocks "github.com/lenaxia/llmsafespaces/mocks/kubernetes"
	lmocks "github.com/lenaxia/llmsafespaces/mocks/logger"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// router_admin_workspace_defaults_test.go — settings audit S2 / F3: the
// apply-defaults action is mounted through the REAL NewRouter behind
// AuthMiddleware + AdminGuard (a fleet-wide spec rewrite must never be
// reachable by a non-admin), and it coexists with the
// /admin/workspaces/:workspaceId/sessions/... routes.

type countingApplier struct{ calls int }

func (a *countingApplier) ApplyDefaultsToExistingWorkspaces(context.Context) (*types.ApplyWorkspaceDefaultsResult, error) {
	a.calls++
	return &types.ApplyWorkspaceDefaultsResult{Updated: 2, Failed: []types.ApplyWorkspaceDefaultsFailure{}}, nil
}

func newApplyDefaultsRouter(t *testing.T, role string) (*gin.Engine, *countingApplier, *handlers.ProxyHandler) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	log, err := apilogger.New(false, "error", "json")
	require.NoError(t, err)

	auth := &imocks.MockAuthMiddlewareService{}
	auth.On("AuthMiddleware").Return(gin.HandlerFunc(func(c *gin.Context) {
		c.Set("userID", "caller")
		c.Set("userRole", role)
		c.Next()
	})).Maybe()
	auth.On("GetUserID", mock.Anything).Return("caller")
	met := &imocks.MockMetricsService{}
	met.On("RecordRequest", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()

	hl := lmocks.NewMockLogger()
	hl.On("Info", mock.Anything, mock.Anything).Maybe()
	hl.On("Error", mock.Anything, mock.Anything, mock.Anything).Maybe()
	hl.On("Warn", mock.Anything, mock.Anything).Maybe()
	hl.On("Debug", mock.Anything, mock.Anything).Maybe()
	hl.On("With", mock.Anything).Return(hl).Maybe()

	// No workspace password Secret: agentd's forced stop is unreachable
	// (the marker-only fallback).
	k8s := kmocks.NewMockKubernetesClient()
	k8s.On("Clientset").Return(k8sfake.NewSimpleClientset()).Maybe()
	proxy, err := handlers.NewProxyHandler(k8s, lmocks.NewMockLogger(), "default", nil, nullTestAdapter{})
	require.NoError(t, err)
	applier := &countingApplier{}
	router := NewRouter(&adminSessionMockServices{auth: auth, met: met}, log, proxy, RouterConfig{
		AdminWorkspaceDefaultsHandler: handlers.NewAdminWorkspaceDefaultsHandler(applier, nil, hl),
		AdminSessionHandler:           handlers.NewAdminSessionHandler(proxy, nil, hl),
	})
	return router, applier, proxy
}

func TestApplyDefaultsRoute_AdminRunsIt(t *testing.T) {
	router, applier, _ := newApplyDefaultsRouter(t, "admin")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/admin/workspaces/apply-defaults", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 1, applier.calls)
	assert.Contains(t, w.Body.String(), `"updated":2`)
}

func TestApplyDefaultsRoute_NonAdminIs404AndNeverRuns(t *testing.T) {
	router, applier, _ := newApplyDefaultsRouter(t, "user")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/admin/workspaces/apply-defaults", nil))
	assert.Equal(t, http.StatusNotFound, w.Code, "AdminGuard must hide the route from non-admins")
	assert.Equal(t, 0, applier.calls, "a non-admin must never trigger the fleet rewrite")
}

func TestApplyDefaultsRoute_GetIsNotMounted(t *testing.T) {
	router, applier, _ := newApplyDefaultsRouter(t, "admin")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/admin/workspaces/apply-defaults", nil))
	assert.NotEqual(t, http.StatusOK, w.Code)
	assert.Equal(t, 0, applier.calls)
}

func TestApplyDefaultsRoute_CoexistsWithAdminSessionRoutes(t *testing.T) {
	router, _, proxy := newApplyDefaultsRouter(t, "admin")
	proxy.SetActiveSessionsForTest("ws-1", []string{"sess-stuck"})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost,
		"/api/v1/admin/workspaces/ws-1/sessions/sess-stuck/force-abort", nil))
	assert.Equal(t, http.StatusOK, w.Code, "the static apply-defaults segment must not shadow :workspaceId routes")
}
