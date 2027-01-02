// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/middleware"
	imocks "github.com/lenaxia/llmsafespaces/api/internal/mocks"
	"github.com/lenaxia/llmsafespaces/api/internal/services/workspace"
	kmocks "github.com/lenaxia/llmsafespaces/mocks/kubernetes"
	lmocks "github.com/lenaxia/llmsafespaces/mocks/logger"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// Explicit workspace limits (design 0083_2026-12-27_explicit-workspace-limits):
// GET/PATCH /workspaces/:id/resources driven through the REAL wiring —
// WorkspaceAccessMiddleware → registerWorkspaceResourceRoutes → the real
// *workspace.Service (real instance settings, real caps from config) → the
// Workspace CRD client (mock) and the audit writer.

type resizeSettingsStore struct{ data map[string]json.RawMessage }

func (s *resizeSettingsStore) GetAllInstanceSettings(context.Context) (map[string]json.RawMessage, error) {
	return s.data, nil
}

func (s *resizeSettingsStore) SetInstanceSetting(_ context.Context, k string, v json.RawMessage) error {
	s.data[k] = v
	return nil
}

type resizeAudit struct {
	mu      sync.Mutex
	actions []string
	meta    []map[string]any
}

func (a *resizeAudit) LogAuditEvent(_ context.Context, domain, actorID, action, targetID string, _ *string, md map[string]any) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.actions = append(a.actions, domain+"|"+actorID+"|"+action+"|"+targetID)
	a.meta = append(a.meta, md)
	return nil
}

type resizeHarness struct {
	router *gin.Engine
	crdAPI *kmocks.MockWorkspaceInterface
	audit  *resizeAudit
}

// newResizeHarness: workspace ws-1 owned by "owner", currently at the
// owner's live shape (4Gi/16Gi, 500m/4.0); caps are the chart defaults.
func newResizeHarness(t *testing.T, actingUser string) *resizeHarness {
	t.Helper()
	gin.SetMode(gin.TestMode)

	log := lmocks.NewMockLogger()
	for _, m := range []string{"Info", "Debug", "Warn"} {
		log.On(m, mock.Anything, mock.Anything).Maybe()
	}
	log.On("Error", mock.Anything, mock.Anything, mock.Anything).Maybe()
	log.On("With", mock.Anything).Return(log).Maybe()

	db := &imocks.MockDatabaseService{}
	db.On("GetWorkspace", mock.Anything, "ws-1").
		Return(&types.WorkspaceMetadata{ID: "ws-1", UserID: "owner"}, nil).Maybe()

	k8s := kmocks.NewMockKubernetesClient()
	v1i := kmocks.NewMockLLMSafespacesV1Interface()
	crdAPI := kmocks.NewMockWorkspaceInterface()
	k8s.On("LlmsafespacesV1").Return(v1i, nil)
	v1i.On("Workspaces", "default").Return(crdAPI)
	crd := &v1.Workspace{}
	crd.Name = "ws-1"
	crd.Status.Phase = v1.WorkspacePhaseActive
	crd.Spec.Resources = &v1.ResourceRequirements{CPU: "500m", CPULimit: "4.0", Memory: "4Gi", MemoryLimit: "16Gi"}
	crdAPI.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd.DeepCopy(), nil).Maybe()

	met := &imocks.MockMetricsService{}
	met.On("RecordRequest", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()

	svc, err := workspace.New(log, k8s, db, nil, met, &workspace.Config{
		Namespace: "default", MaxCPUMillicores: 16000, MaxMemoryMi: 65536,
	})
	require.NoError(t, err)
	inst := settings.NewInstanceService(&resizeSettingsStore{data: map[string]json.RawMessage{
		"workspace.defaultResources.memory": json.RawMessage(`"4Gi"`),
	}}, log)
	inst.Start()
	svc.SetInstanceSettings(inst)
	audit := &resizeAudit{}
	svc.SetAuditLogger(audit)

	auth := &imocks.MockAuthMiddlewareService{}
	auth.On("GetUserID", mock.Anything).Return(actingUser)

	router := gin.New()
	idGroup := router.Group("/api/v1/workspaces/:id")
	idGroup.Use(func(c *gin.Context) { c.Set("userID", actingUser); c.Next() })
	idGroup.Use(middleware.WorkspaceAccessMiddleware(svc))
	registerWorkspaceResourceRoutes(idGroup, svc, auth)
	return &resizeHarness{router: router, crdAPI: crdAPI, audit: audit}
}

func (h *resizeHarness) do(t *testing.T, method, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "/api/v1/workspaces/ws-1/resources", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.router.ServeHTTP(w, req)
	return w
}

func TestResizeRoute_Owner_Patch_WritesCR_NoRestart_Audited(t *testing.T) {
	h := newResizeHarness(t, "owner")
	var written *v1.Workspace
	updated := &v1.Workspace{}
	updated.Annotations = map[string]string{v1.AnnotationCustomResources: "true"}
	updated.Spec.Resources = &v1.ResourceRequirements{CPU: "500m", CPULimit: "6.0", Memory: "4Gi", MemoryLimit: "24Gi"}
	h.crdAPI.On("Update", mock.Anything, mock.AnythingOfType("*v1.Workspace")).
		Run(func(args mock.Arguments) { written = args.Get(1).(*v1.Workspace).DeepCopy() }).
		Return(updated, nil).Once()

	w := h.do(t, http.MethodPatch, `{"memoryLimit":"24Gi","cpuLimit":"6.0"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	require.NotNil(t, written)
	assert.Equal(t, v1.ResourceRequirements{CPU: "500m", CPULimit: "6.0", Memory: "4Gi", MemoryLimit: "24Gi"}, *written.Spec.Resources)
	assert.Equal(t, "true", written.Annotations[v1.AnnotationCustomResources])
	assert.Zero(t, written.Spec.RestartGeneration, "a resize must not restart the pod — it applies on the next restart")

	var res types.WorkspaceResourcesResult
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
	assert.True(t, res.AppliesOnRestart)
	assert.True(t, res.Custom)
	assert.Equal(t, "24Gi", res.Resources.MemoryLimit)
	assert.Equal(t, int64(65536), res.MaxMemoryMi)

	require.Equal(t, []string{"admin|owner|workspace.resources.update|ws-1"}, h.audit.actions)
	assert.Equal(t, settings.WorkspaceResources{CPU: "500m", CPULimit: "4.0", Memory: "4Gi", MemoryLimit: "16Gi"}, h.audit.meta[0]["before"])
	assert.Equal(t, settings.WorkspaceResources{CPU: "500m", CPULimit: "6.0", Memory: "4Gi", MemoryLimit: "24Gi"}, h.audit.meta[0]["after"])
}

func TestResizeRoute_Unhappy(t *testing.T) {
	cases := []struct {
		name, user, body string
		status           int
		contains         string
	}{
		{"above memory cap", "owner", `{"memoryLimit":"128Gi"}`, http.StatusUnprocessableEntity, "exceeds the cluster maximum 65536Mi"},
		{"above cpu cap", "owner", `{"cpuLimit":"32.0"}`, http.StatusUnprocessableEntity, "exceeds the cluster maximum 16000m"},
		{"limit below request", "owner", `{"memoryLimit":"2Gi"}`, http.StatusUnprocessableEntity, "must be >= guaranteed memory"},
		{"malformed quantity", "owner", `{"cpu":"4"}`, http.StatusUnprocessableEntity, `cpu "4" is invalid`},
		{"empty body object", "owner", `{}`, http.StatusUnprocessableEntity, "at least one of"},
		{"reset combined with values", "owner", `{"resetToDefaults":true,"memory":"8Gi"}`, http.StatusUnprocessableEntity, "cannot be combined"},
		{"not JSON", "owner", `memory=8Gi`, http.StatusBadRequest, "request body must be JSON"},
		{"not the owner", "stranger", `{"memoryLimit":"24Gi"}`, http.StatusForbidden, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newResizeHarness(t, tc.user)
			w := h.do(t, http.MethodPatch, tc.body)
			assert.Equal(t, tc.status, w.Code, w.Body.String())
			if tc.contains != "" {
				var body struct{ Error string }
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
				assert.Contains(t, body.Error, tc.contains)
			}
			h.crdAPI.AssertNotCalled(t, "Update", mock.Anything, mock.Anything)
			assert.Empty(t, h.audit.actions, "a refused resize must not be audited as an update")
		})
	}
}

func TestResizeRoute_Get_ReportsCurrentDefaultsAndCaps(t *testing.T) {
	h := newResizeHarness(t, "owner")
	w := h.do(t, http.MethodGet, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var res types.WorkspaceResourcesResult
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
	want := types.WorkspaceResourceValues{CPU: "500m", CPULimit: "4.0", Memory: "4Gi", MemoryLimit: "16Gi"}
	assert.Equal(t, want, res.Resources)
	assert.Equal(t, want, res.Defaults, "DB memory=4Gi + schema memoryLimit 16Gi")
	assert.Equal(t, int64(16000), res.MaxCPUMillicores)
	assert.Equal(t, int64(65536), res.MaxMemoryMi)
	assert.False(t, res.Custom)

	stranger := newResizeHarness(t, "stranger")
	assert.Equal(t, http.StatusForbidden, stranger.do(t, http.MethodGet, "").Code)
}
