// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	apilogger "github.com/lenaxia/llmsafespaces/api/internal/logger"
	imocks "github.com/lenaxia/llmsafespaces/api/internal/mocks"
	"github.com/lenaxia/llmsafespaces/api/internal/services/workspace"
	kmocks "github.com/lenaxia/llmsafespaces/mocks/kubernetes"
	lmocks "github.com/lenaxia/llmsafespaces/mocks/logger"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// harnesses_integration_test.go — tsk-torrid-sapling-kicks, the real
// wiring: NewRouter → the generic admin PUT (SettingsHandler) and the
// catalog read (HarnessesHandler) → the REAL workspace.Service catalog
// computation (the picker offer's) → the REAL InstanceService over an
// in-memory store. The admin UI and the platform MCP tool both ride
// exactly this path.

type memInstanceStore struct {
	mu   sync.Mutex
	data map[string]json.RawMessage
}

func (m *memInstanceStore) GetAllInstanceSettings(context.Context) (map[string]json.RawMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make(map[string]json.RawMessage, len(m.data))
	for k, v := range m.data {
		cp[k] = v
	}
	return cp, nil
}

func (m *memInstanceStore) SetInstanceSetting(_ context.Context, key string, v json.RawMessage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[key] = v
	return nil
}

func (m *memInstanceStore) GetAllUserSettings(context.Context, string) (map[string]json.RawMessage, error) {
	return map[string]json.RawMessage{}, nil
}

func (m *memInstanceStore) SetUserSetting(context.Context, string, string, json.RawMessage) error {
	return nil
}

// newHarnessIntegrationRouter: an instance whose operator withdrew pi
// (stored ["opencode"]) — the schema default is [opencode, pi] since
// tsk-crimson-tanker-endures (see TestHarnessesIntegration_DefaultOffersPi).
func newHarnessIntegrationRouter(t *testing.T) (*gin.Engine, *workspace.Service) {
	t.Helper()
	return newHarnessIntegrationRouterWith(t, map[string]json.RawMessage{
		settings.KeyHarnessEnabled.Name(): json.RawMessage(`["opencode"]`),
	}, nil)
}

func newHarnessIntegrationRouterWith(t *testing.T, stored map[string]json.RawMessage, undeliverable map[string]string) (*gin.Engine, *workspace.Service) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	log, err := apilogger.New(false, "error", "json")
	require.NoError(t, err)

	mlog := lmocks.NewMockLogger()
	mlog.On("Info", mock.Anything, mock.Anything).Maybe()
	mlog.On("Debug", mock.Anything, mock.Anything).Maybe()
	mlog.On("Warn", mock.Anything, mock.Anything).Maybe()
	mlog.On("Error", mock.Anything, mock.Anything, mock.Anything).Maybe()
	mlog.On("With", mock.Anything).Return(mlog).Maybe()
	wsSvc, err := workspace.New(mlog, kmocks.NewMockKubernetesClient(), &imocks.MockDatabaseService{}, nil, nil,
		&workspace.Config{Namespace: "default", UndeliverableHarnesses: undeliverable})
	require.NoError(t, err)

	store := &memInstanceStore{data: stored}
	isvc := settings.NewInstanceService(store, mlog)
	wsSvc.SetInstanceSettings(isvc)

	auth := &imocks.MockAuthMiddlewareService{}
	met := &imocks.MockMetricsService{}
	met.On("RecordRequest", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
	// The test's auth stand-in: X-Test-Role carries the caller's role.
	auth.On("AuthMiddleware").Return(gin.HandlerFunc(func(c *gin.Context) {
		c.Set("userID", "u-1")
		c.Set("userRole", c.GetHeader("X-Test-Role"))
		c.Next()
	}))
	auth.On("GetUserID", mock.Anything).Return("u-1")
	svc := &contractMockServices{auth: auth, met: met}

	cfg := RouterConfig{
		SettingsHandler:  handlers.NewSettingsHandler(isvc, settings.NewUserService(store, mlog)),
		HarnessesHandler: handlers.NewHarnessesHandler(wsSvc, isvc),
	}
	return NewRouter(svc, log, &handlers.ProxyHandler{}, cfg), wsSvc
}

func harnessReq(t *testing.T, r *gin.Engine, method, path, role, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Test-Role", role)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestHarnessesIntegration_AdminPutRoundTripThroughThePickerOffer(t *testing.T) {
	r, wsSvc := newHarnessIntegrationRouter(t)

	// Withdrawn: opencode only, pi listed but not enabled.
	w := harnessReq(t, r, http.MethodGet, "/api/v1/harnesses", "user", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var cat types.HarnessCatalog
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &cat))
	assert.Equal(t, []string{"opencode"}, cat.Enabled)
	require.Len(t, cat.Harnesses, 2)

	// Admin enables pi through the generic PUT (opencode omitted — kept).
	w = harnessReq(t, r, http.MethodPut, "/api/v1/admin/settings/harness.enabled", "admin", `{"value":["pi"]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// The catalog AND the picker offer see it.
	w = harnessReq(t, r, http.MethodGet, "/api/v1/harnesses", "user", "")
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &cat))
	assert.Equal(t, []string{"opencode", "pi"}, cat.Enabled)
	assert.Equal(t, []string{"opencode", "pi"}, wsSvc.EnabledHarnesses(context.Background()))
}

func TestHarnessesIntegration_UnknownIDIs400AndChangesNothing(t *testing.T) {
	r, wsSvc := newHarnessIntegrationRouter(t)
	w := harnessReq(t, r, http.MethodPut, "/api/v1/admin/settings/harness.enabled", "admin", `{"value":["opencode","pii"]}`)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `\"pii\"`)
	assert.Contains(t, w.Body.String(), "valid values: opencode, pi")
	assert.Equal(t, []string{"opencode"}, wsSvc.EnabledHarnesses(context.Background()))
}

func TestHarnessesIntegration_NonAdminCannotWrite(t *testing.T) {
	r, wsSvc := newHarnessIntegrationRouter(t)
	w := harnessReq(t, r, http.MethodPut, "/api/v1/admin/settings/harness.enabled", "user", `{"value":["opencode","pi"]}`)
	// AdminGuard hides the admin surface from non-admins (404, not 403 —
	// the platform MCP client translates this to its forbidden error).
	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Equal(t, []string{"opencode"}, wsSvc.EnabledHarnesses(context.Background()))
}

// tsk-crimson-tanker-endures: nothing stored → the [opencode, pi]
// default reaches the catalog and the picker offer over HTTP.
func TestHarnessesIntegration_DefaultOffersPi(t *testing.T) {
	r, wsSvc := newHarnessIntegrationRouterWith(t, map[string]json.RawMessage{}, nil)
	w := harnessReq(t, r, http.MethodGet, "/api/v1/harnesses", "user", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var cat types.HarnessCatalog
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &cat))
	assert.Equal(t, []string{"opencode", "pi"}, cat.Enabled)
	assert.Equal(t, []string{"opencode", "pi"}, wsSvc.EnabledHarnesses(context.Background()))
}

// An enabled pi this controller cannot deliver is withheld from the
// offer and served with its reason over HTTP.
func TestHarnessesIntegration_UndeliverableWithheldWithReason(t *testing.T) {
	const reason = "pi requires the agentd sidecar topology, which this controller does not run (helm controller.agentdSidecar.enabled=false)"
	r, _ := newHarnessIntegrationRouterWith(t, map[string]json.RawMessage{}, map[string]string{"pi": reason})
	w := harnessReq(t, r, http.MethodGet, "/api/v1/harnesses", "user", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var cat types.HarnessCatalog
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &cat))
	assert.Equal(t, []string{"opencode"}, cat.Enabled)
	require.Len(t, cat.Harnesses, 2)
	assert.True(t, cat.Harnesses[1].Enabled)
	assert.False(t, cat.Harnesses[1].Deliverable)
	assert.Equal(t, reason, cat.Harnesses[1].UnavailableReason)
	assert.Contains(t, w.Body.String(), `"deliverable":false`)
}
