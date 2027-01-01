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
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/lenaxia/llmsafespaces/api/internal/middleware"
	imocks "github.com/lenaxia/llmsafespaces/api/internal/mocks"
	"github.com/lenaxia/llmsafespaces/api/internal/services/workspace"
	kmocks "github.com/lenaxia/llmsafespaces/mocks/kubernetes"
	lmocks "github.com/lenaxia/llmsafespaces/mocks/logger"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// PATCH /workspaces/:id {storageSize} — the online grow-only storage grow,
// driven through the REAL wiring: WorkspaceAccessMiddleware →
// registerWorkspaceResourceRoutes → the real *workspace.Service (platform
// cap from config, LimitRange lister) → the Workspace CRD client (mock)
// and the workspaces.storage_size column (mock DB) + audit writer.

type storageHarness struct {
	router *gin.Engine
	crdAPI *kmocks.MockWorkspaceInterface
	db     *imocks.MockDatabaseService
	audit  *resizeAudit
}

// pvcLimitRange is the ops-prod shape (limit-range.yaml): PVCs max 100Gi.
func pvcLimitRange(name, max string) corev1.LimitRange {
	return corev1.LimitRange{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: corev1.LimitRangeSpec{Limits: []corev1.LimitRangeItem{
			{Type: corev1.LimitTypeContainer, Max: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("512Gi")}},
			{Type: corev1.LimitTypePersistentVolumeClaim, Max: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(max)}},
		}},
	}
}

// newStorageHarness: ws-1 owned by "owner" at 30Gi, Active; the platform
// cap is the chart default (1024Gi); lister feeds the namespace LimitRanges.
func newStorageHarness(t *testing.T, actingUser string, lister workspace.LimitRangeLister) *storageHarness {
	t.Helper()
	return newStorageHarnessInPhase(t, actingUser, lister, v1.WorkspacePhaseActive)
}

func newStorageHarnessInPhase(t *testing.T, actingUser string, lister workspace.LimitRangeLister, phase v1.WorkspacePhase) *storageHarness {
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
		Return(&types.WorkspaceMetadata{ID: "ws-1", UserID: "owner", StorageSize: "30Gi"}, nil).Maybe()

	k8s := kmocks.NewMockKubernetesClient()
	v1i := kmocks.NewMockLLMSafespacesV1Interface()
	crdAPI := kmocks.NewMockWorkspaceInterface()
	k8s.On("LlmsafespacesV1").Return(v1i, nil)
	v1i.On("Workspaces", "default").Return(crdAPI)
	crd := &v1.Workspace{}
	crd.Name = "ws-1"
	crd.Status.Phase = phase
	crd.Spec.Storage = v1.WorkspaceStorageConfig{Size: "30Gi"}
	crdAPI.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd.DeepCopy(), nil).Maybe()

	met := &imocks.MockMetricsService{}
	met.On("RecordRequest", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()

	svc, err := workspace.New(log, k8s, db, nil, met, &workspace.Config{Namespace: "default", MaxStorageGi: 1024})
	require.NoError(t, err)
	svc.SetLimitRangeLister(lister)
	audit := &resizeAudit{}
	svc.SetAuditLogger(audit)

	auth := &imocks.MockAuthMiddlewareService{}
	auth.On("GetUserID", mock.Anything).Return(actingUser)

	router := gin.New()
	idGroup := router.Group("/api/v1/workspaces/:id")
	idGroup.Use(func(c *gin.Context) { c.Set("userID", actingUser); c.Next() })
	idGroup.Use(middleware.WorkspaceAccessMiddleware(svc))
	registerWorkspaceResourceRoutes(idGroup, svc, auth)
	return &storageHarness{router: router, crdAPI: crdAPI, db: db, audit: audit}
}

func opsProdLimitRanges(context.Context, string) ([]corev1.LimitRange, error) {
	return []corev1.LimitRange{pvcLimitRange("workspace-limits", "100Gi")}, nil
}

func (h *storageHarness) do(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "/api/v1/workspaces/ws-1"+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.router.ServeHTTP(w, req)
	return w
}

func TestStorageGrowRoute_Grow_UpdatesCRAndColumn_Audited(t *testing.T) {
	h := newStorageHarness(t, "owner", opsProdLimitRanges)
	var written *v1.Workspace
	h.crdAPI.On("Update", mock.Anything, mock.AnythingOfType("*v1.Workspace")).
		Run(func(args mock.Arguments) { written = args.Get(1).(*v1.Workspace).DeepCopy() }).
		Return(&v1.Workspace{}, nil).Once()
	size := "60Gi"
	h.db.On("UpdateWorkspace", mock.Anything, "ws-1", types.WorkspaceUpdates{StorageSize: &size}).Return(nil).Once()

	w := h.do(t, http.MethodPatch, "", `{"storageSize":"60Gi"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	require.NotNil(t, written)
	assert.Equal(t, "60Gi", written.Spec.Storage.Size, "the CR spec.storage.size is grown")
	assert.Zero(t, written.Spec.RestartGeneration, "an online grow never restarts the pod")
	h.db.AssertExpectations(t)

	var res types.WorkspaceStorageResult
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
	assert.Equal(t, types.WorkspaceStorageResult{
		StorageSize: "60Gi", PreviousStorageSize: "30Gi", MaxStorageGi: 100, MaxStorageSource: "limitRange", Online: true,
	}, res)
	require.Equal(t, []string{"admin|owner|workspace.storage.update|ws-1"}, h.audit.actions)
	assert.Equal(t, "30Gi", h.audit.meta[0]["before"])
	assert.Equal(t, "60Gi", h.audit.meta[0]["after"])
}

func TestStorageGrowRoute_GrowToExactlyTheLimitRangeMax(t *testing.T) {
	h := newStorageHarness(t, "owner", opsProdLimitRanges)
	h.crdAPI.On("Update", mock.Anything, mock.Anything).Return(&v1.Workspace{}, nil).Once()
	h.db.On("UpdateWorkspace", mock.Anything, "ws-1", mock.Anything).Return(nil).Once()
	w := h.do(t, http.MethodPatch, "", `{"storageSize":"102400Mi"}`)
	require.Equal(t, http.StatusOK, w.Code, "100Gi expressed in Mi equals the max: allowed")
}

// The same size is an idempotent no-op on the CR, but the column is still
// written so a value left stale by an out-of-band grow converges.
func TestStorageGrowRoute_SameSize_NoCRWrite_ColumnHealed(t *testing.T) {
	h := newStorageHarness(t, "owner", opsProdLimitRanges)
	size := "30Gi"
	h.db.On("UpdateWorkspace", mock.Anything, "ws-1", types.WorkspaceUpdates{StorageSize: &size}).Return(nil).Once()
	w := h.do(t, http.MethodPatch, "", `{"storageSize":"30Gi"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	h.crdAPI.AssertNotCalled(t, "Update", mock.Anything, mock.Anything)
	h.db.AssertExpectations(t)
	assert.Empty(t, h.audit.actions, "a no-op is not audited as an update")
}

func TestStorageGrowRoute_Refused(t *testing.T) {
	failingLister := func(context.Context, string) ([]corev1.LimitRange, error) {
		return nil, errors.New("limitranges is forbidden")
	}
	noLimitRanges := func(context.Context, string) ([]corev1.LimitRange, error) { return nil, nil }
	cases := []struct {
		name, user, body string
		lister           workspace.LimitRangeLister
		status           int
		contains         string
	}{
		{"shrink", "owner", `{"storageSize":"20Gi"}`, opsProdLimitRanges, http.StatusUnprocessableEntity, "storage_shrink_refused"},
		{"shrink expressed in Mi", "owner", `{"storageSize":"30719Mi"}`, opsProdLimitRanges, http.StatusUnprocessableEntity, "never shrinks"},
		{"over the LimitRange max", "owner", `{"storageSize":"150Gi"}`, opsProdLimitRanges, http.StatusUnprocessableEntity, `the namespace LimitRange "workspace-limits" max (100Gi)`},
		{"over the platform cap", "owner", `{"storageSize":"2048Gi"}`, noLimitRanges, http.StatusUnprocessableEntity, "the platform maximum (1024 Gi"},
		{"LimitRange unreadable fails closed", "owner", `{"storageSize":"60Gi"}`, failingLister, http.StatusServiceUnavailable, "storage_cap_unavailable"},
		{"malformed size", "owner", `{"storageSize":"60G"}`, opsProdLimitRanges, http.StatusUnprocessableEntity, "must match format"},
		{"missing storageSize", "owner", `{}`, opsProdLimitRanges, http.StatusUnprocessableEntity, "storageSize is required"},
		{"not JSON", "owner", `storageSize=60Gi`, opsProdLimitRanges, http.StatusBadRequest, "request body must be JSON"},
		{"not the owner", "stranger", `{"storageSize":"60Gi"}`, opsProdLimitRanges, http.StatusForbidden, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newStorageHarness(t, tc.user, tc.lister)
			w := h.do(t, http.MethodPatch, "", tc.body)
			assert.Equal(t, tc.status, w.Code, w.Body.String())
			if tc.contains != "" {
				var body struct{ Error string }
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
				assert.Contains(t, body.Error, tc.contains)
			}
			h.crdAPI.AssertNotCalled(t, "Update", mock.Anything, mock.Anything)
			h.db.AssertNotCalled(t, "UpdateWorkspace", mock.Anything, mock.Anything, mock.Anything)
			assert.Empty(t, h.audit.actions)
		})
	}
}

// A terminating workspace's storage cannot be grown: 409, no CR or column
// write (the PVC is about to be deleted with it).
func TestStorageGrowRoute_TerminatingWorkspace_Is409(t *testing.T) {
	for _, phase := range []v1.WorkspacePhase{v1.WorkspacePhaseTerminating, v1.WorkspacePhaseTerminated} {
		t.Run(string(phase), func(t *testing.T) {
			h := newStorageHarnessInPhase(t, "owner", opsProdLimitRanges, phase)
			w := h.do(t, http.MethodPatch, "", `{"storageSize":"60Gi"}`)
			require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
			assert.Contains(t, w.Body.String(), "conflict")
			assert.Contains(t, w.Body.String(), "cannot resize storage of a workspace in phase")
			h.crdAPI.AssertNotCalled(t, "Update", mock.Anything, mock.Anything)
			h.db.AssertNotCalled(t, "UpdateWorkspace", mock.Anything, mock.Anything, mock.Anything)
			assert.Empty(t, h.audit.actions)
		})
	}
}

func TestStorageGrowRoute_ColumnWriteFailure_Is500(t *testing.T) {
	h := newStorageHarness(t, "owner", opsProdLimitRanges)
	h.crdAPI.On("Update", mock.Anything, mock.Anything).Return(&v1.Workspace{}, nil).Once()
	h.db.On("UpdateWorkspace", mock.Anything, "ws-1", mock.Anything).Return(errors.New("db down")).Once()
	w := h.do(t, http.MethodPatch, "", `{"storageSize":"60Gi"}`)
	assert.Equal(t, http.StatusInternalServerError, w.Code, "a stale column must not be reported as success")
	assert.Contains(t, w.Body.String(), "workspace_storage_column_update_failed")
}

func TestStorageGrowRoute_ResourcesGetReportsSizeAndEffectiveCap(t *testing.T) {
	h := newStorageHarness(t, "owner", opsProdLimitRanges)
	w := h.do(t, http.MethodGet, "/resources", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var res types.WorkspaceResourcesResult
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
	assert.Equal(t, "30Gi", res.StorageSize)
	assert.Equal(t, int64(100), res.MaxStorageGi, "the LimitRange max binds below the 1024Gi platform cap")
}
