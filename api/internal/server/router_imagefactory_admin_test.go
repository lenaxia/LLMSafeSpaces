// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	imocks "github.com/lenaxia/llmsafespaces/api/internal/mocks"
)

// ifBuildViewStore satisfies the admin handler's build-view store.
type ifBuildViewStore struct{ builds []imagefactory.Build }

func (s *ifBuildViewStore) CountInFlightBuilds(context.Context) (int, error) { return 2, nil }
func (s *ifBuildViewStore) ListRecentBuilds(context.Context, int) ([]imagefactory.Build, error) {
	return s.builds, nil
}

const ifTestLogsURL = "https://console.aws.amazon.com/cloudwatch/home#logEvent:stream=123456789012"

// newImageFactoryAdminRouteRouter wires the REAL registerImageFactoryAdminRoutes
// (AuthMiddleware + AdminGuard) with a stub auth that sets role.
func newImageFactoryAdminRouteRouter(t *testing.T, role string) *gin.Engine {
	t.Helper()
	auth := &imocks.MockAuthMiddlewareService{}
	auth.On("AuthMiddleware").Return(gin.HandlerFunc(func(c *gin.Context) {
		c.Set("userID", "u-1")
		c.Set("userRole", role)
		c.Next()
	})).Maybe()
	auth.On("GetUserID", mock.Anything).Return("u-1").Maybe()

	h := handlers.NewImageFactoryAdminHandler(nil) // catalog CRUD is not exercised
	h.SetHealth(handlers.NewImageFactoryHealth(nil, false, nil), &ifBuildViewStore{builds: []imagefactory.Build{{
		ID: "b-1", Status: imagefactory.BuildFailed, StartedAt: time.Now(),
		Provider: "codebuild-ecr", LogsURL: ifTestLogsURL, FailureClass: "infra",
	}}})
	r := gin.New()
	registerImageFactoryAdminRoutes(r, &adminSessionMockServices{auth: auth}, h)
	return r
}

func ifGet(r http.Handler, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	return w
}

// Criterion: logs_url / failure_class reach admins only. Through the real
// route registration a non-admin gets AdminGuard's 404 with none of the
// admin-only data; an admin gets both fields and the health shape.
func TestImageFactoryAdminRoutes_HealthAndBuilds_AdminOnly(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"user", ""} {
		r := newImageFactoryAdminRouteRouter(t, role)
		for _, p := range []string{"/api/v1/admin/image-factory/health", "/api/v1/admin/image-factory/builds"} {
			w := ifGet(r, p)
			assert.Equal(t, http.StatusNotFound, w.Code, "role=%q %s", role, p)
			assert.NotContains(t, w.Body.String(), ifTestLogsURL)
			assert.NotContains(t, w.Body.String(), "failureClass")
			assert.NotContains(t, w.Body.String(), "logsUrl")
		}
	}

	r := newImageFactoryAdminRouteRouter(t, "admin")
	w := ifGet(r, "/api/v1/admin/image-factory/builds")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var resp struct {
		Builds []map[string]any `json:"builds"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Builds, 1)
	assert.Equal(t, ifTestLogsURL, resp.Builds[0]["logsUrl"])
	assert.Equal(t, "infra", resp.Builds[0]["failureClass"])

	w = ifGet(r, "/api/v1/admin/image-factory/health")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var health map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &health))
	assert.Equal(t, "", health["provider"])
	assert.EqualValues(t, 2, health["inFlight"])
	probe, ok := health["probe"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, false, probe["ok"])
	assert.Contains(t, probe, "error")
}

// The spec's health schemas match the serialized structs (deletion and
// addition drift both fail; the schemaParity pattern).
func TestOpenAPISchemaParity_ImageFactoryHealth(t *testing.T) {
	for schema, v := range map[string]any{
		"ImageFactoryHealth":      &handlers.ImageFactoryHealthResponse{},
		"ImageFactoryProbeStatus": &handlers.ImageFactoryProbeStatus{},
	} {
		spec, wire := specProperties(t, schema), wireFields(v)
		assert.Equal(t, wire, spec, schema)
	}
}

// ImageFactoryAdminBuild = imagefactory.Build's public JSON plus the
// AdminBuildView's admin-only fields (wireFields does not walk the
// embedded struct, so the two halves are unioned here).
func TestOpenAPISchemaParity_ImageFactoryAdminBuild(t *testing.T) {
	wire := wireFields(&imagefactory.Build{})
	for k := range wireFields(&handlers.AdminBuildView{}) {
		if k != "Build" { // the embedded struct
			wire[k] = true
		}
	}
	assert.Equal(t, wire, specProperties(t, "ImageFactoryAdminBuild"))
}
