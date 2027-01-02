// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	apierrors "github.com/lenaxia/llmsafespaces/api/internal/errors"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// Explicit workspace limits (design 0083_2026-12-27_explicit-workspace-limits):
// the create path writes all four values, caps/limit>=request are 422s,
// per-workspace resize is bounded, applied on restart, and audit-logged.

const (
	contractFixture   = "../../../../pkg/apis/llmsafespaces/v1/testdata/contracts/api-default-create-resources.json"
	ownerDB4GiFixture = "../../../../pkg/apis/llmsafespaces/v1/testdata/contracts/api-owner-db-4gi-create-resources.json"
)

type auditCall struct {
	domain, actor, action, target string
	orgID                         *string
	meta                          map[string]any
}

type recordingAudit struct {
	mu    sync.Mutex
	calls []auditCall
	err   error
}

func (a *recordingAudit) LogAuditEvent(_ context.Context, domain, actorID, action, targetID string, orgID *string, metadata map[string]any) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, auditCall{domain, actorID, action, targetID, orgID, metadata})
	return a.err
}

func newCappedFixture(t *testing.T, vals map[string]any) *fixture {
	t.Helper()
	f := newDefaultsFixture(t, vals)
	f.svc.config.MaxCPUMillicores = 16000
	f.svc.config.MaxMemoryMi = 65536
	return f
}

func captureCreate(t *testing.T, f *fixture) **v1.Workspace {
	t.Helper()
	var got *v1.Workspace
	f.ws.On("Create", mock.Anything, mock.MatchedBy(func(ws *v1.Workspace) bool { got = ws; return true })).
		Return(crdWorkspace("ws-1", "default", "user1", "1Gi"), nil)
	f.db.On("CreateWorkspace", mock.Anything, mock.Anything).Return(nil)
	return &got
}

// Acceptance criterion 1 (API leg): with schema defaults, the CR the API
// writes carries exactly the contract fixture's resources — the
// controller leg (TestE2E_Reconcile_APIDefaultCreateFixture_RendersOwnerDefaults)
// reconciles the same fixture into a pod with 2Gi/16Gi + 500m/4.
func TestCreateWorkspace_DefaultsMatchControllerContractFixture(t *testing.T) {
	f := newCappedFixture(t, map[string]any{})
	got := captureCreate(t, f)

	_, err := f.svc.CreateWorkspace(context.Background(), "user1",
		types.CreateWorkspaceRequest{Name: "t", StorageSize: "1Gi", Runtime: "base"})
	require.NoError(t, err)
	require.NotNil(t, *got)

	raw, err := os.ReadFile(filepath.Clean(contractFixture))
	require.NoError(t, err)
	var want v1.ResourceRequirements
	require.NoError(t, json.Unmarshal(raw, &want))
	assert.Equal(t, want, *(*got).Spec.Resources, "API create output drifted from the controller contract fixture")
	assert.Equal(t, v1.ResourceRequirements{CPU: "500m", CPULimit: "4.0", Memory: "2Gi", MemoryLimit: "16Gi"}, want)
}

// Orchestrator note 2026-12-27: the owner saved memory=4Gi in the DB and no
// memoryLimit — new workspaces must be 4Gi guaranteed / 16Gi maximum.
func TestCreateWorkspace_OwnerDBMemory4Gi_NoSavedLimit(t *testing.T) {
	f := newCappedFixture(t, map[string]any{"workspace.defaultResources.memory": "4Gi"})
	got := captureCreate(t, f)
	_, err := f.svc.CreateWorkspace(context.Background(), "user1",
		types.CreateWorkspaceRequest{Name: "t", StorageSize: "1Gi", Runtime: "base"})
	require.NoError(t, err)
	assert.Equal(t, v1.ResourceRequirements{CPU: "500m", CPULimit: "4.0", Memory: "4Gi", MemoryLimit: "16Gi"}, *(*got).Spec.Resources)
	// Contract leg: the controller reconciles this exact fixture into a pod
	// (TestE2E_Reconcile_APIOwnerDB4GiFixture_Renders4GiOver16Gi).
	raw, err := os.ReadFile(filepath.Clean(ownerDB4GiFixture))
	require.NoError(t, err)
	var want v1.ResourceRequirements
	require.NoError(t, json.Unmarshal(raw, &want))
	assert.Equal(t, want, *(*got).Spec.Resources, "API create output drifted from the controller contract fixture")
}

func TestCreateWorkspace_SavedLimitsAreWrittenVerbatim(t *testing.T) {
	f := newCappedFixture(t, map[string]any{
		"workspace.defaultResources.cpu": "1000m", "workspace.defaultResources.cpuLimit": "2.0",
		"workspace.defaultResources.memory": "4Gi", "workspace.defaultResources.memoryLimit": "4Gi",
	})
	got := captureCreate(t, f)
	_, err := f.svc.CreateWorkspace(context.Background(), "user1",
		types.CreateWorkspaceRequest{Name: "t", StorageSize: "1Gi", Runtime: "base"})
	require.NoError(t, err)
	assert.Equal(t, v1.ResourceRequirements{CPU: "1000m", CPULimit: "2.0", Memory: "4Gi", MemoryLimit: "4Gi"}, *(*got).Spec.Resources)
}

func assertValidation422(t *testing.T, err error, field, frag string) {
	t.Helper()
	require.Error(t, err)
	var apiErr *apierrors.APIError
	require.True(t, errors.As(err, &apiErr), "want *APIError, got %T: %v", err, err)
	assert.Equal(t, http.StatusUnprocessableEntity, apiErr.StatusCode(), "want a clear 422, got %d (%v)", apiErr.StatusCode(), err)
	assert.Equal(t, field, apiErr.Details["field"])
	assert.Contains(t, err.Error(), frag)
}

// Caps in the API: a saved default above the cluster cap (e.g. saved before
// the cap was lowered) is a 422 at create — never the webhook's opaque 500.
func TestCreateWorkspace_DefaultAboveCap_422_NoCRDWrite(t *testing.T) {
	f := newDefaultsFixture(t, map[string]any{"workspace.defaultResources.memoryLimit": "64Gi"})
	f.svc.config.MaxMemoryMi = 32768
	_, err := f.svc.CreateWorkspace(context.Background(), "user1",
		types.CreateWorkspaceRequest{Name: "t", StorageSize: "1Gi", Runtime: "base"})
	assertValidation422(t, err, "memoryLimit", "exceeds the cluster maximum 32768Mi")
	f.ws.AssertNotCalled(t, "Create", mock.Anything, mock.Anything)
}

func TestCreateWorkspace_SavedRequestAboveDefaultLimit_422(t *testing.T) {
	// A legacy DB value (memory 32Gi, saved when it meant "request with a
	// hidden 4x") now exceeds the 16Gi default maximum: a clear 422 naming
	// the setting family, not a webhook denial.
	f := newCappedFixture(t, map[string]any{"workspace.defaultResources.memory": "32Gi"})
	_, err := f.svc.CreateWorkspace(context.Background(), "user1",
		types.CreateWorkspaceRequest{Name: "t", StorageSize: "1Gi", Runtime: "base"})
	assertValidation422(t, err, "memoryLimit", "workspace.defaultResources")
	f.ws.AssertNotCalled(t, "Create", mock.Anything, mock.Anything)
}

// --- Refresh compute ---

func TestRefreshWorkspaceCompute_WritesExplicitLimits(t *testing.T) {
	f := newCappedFixture(t, map[string]any{"workspace.defaultResources.memory": "4Gi"})
	ctx := context.Background()
	crd := crdWorkspace("ws-1", "default", "user1", "10Gi")
	crd.Status.Phase = v1.WorkspacePhaseActive
	crd.Spec.Resources = &v1.ResourceRequirements{CPU: "500m", Memory: "1Gi", CPUPinning: true}
	f.db.On("GetWorkspace", ctx, "ws-1").Return(dbWorkspace("ws-1", "user1", "my-ws", "10Gi"), nil)
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)
	f.ws.On("Update", mock.Anything, mock.MatchedBy(func(ws *v1.Workspace) bool {
		r := ws.Spec.Resources
		return r.CPU == "500m" && r.CPULimit == "4.0" && r.Memory == "4Gi" && r.MemoryLimit == "16Gi" && r.CPUPinning
	})).Return(crd, nil)
	_, err := f.svc.RefreshWorkspaceCompute(ctx, "user1", "ws-1")
	require.NoError(t, err)
	f.ws.AssertExpectations(t)
}

func TestRefreshWorkspaceCompute_KeepsPerWorkspaceResize(t *testing.T) {
	f := newCappedFixture(t, map[string]any{})
	ctx := context.Background()
	crd := crdWorkspace("ws-1", "default", "user1", "10Gi")
	crd.Status.Phase = v1.WorkspacePhaseActive
	crd.Annotations = map[string]string{v1.AnnotationCustomResources: "true"}
	crd.Spec.Resources = &v1.ResourceRequirements{CPU: "2.0", CPULimit: "8.0", Memory: "8Gi", MemoryLimit: "32Gi"}
	f.db.On("GetWorkspace", ctx, "ws-1").Return(dbWorkspace("ws-1", "user1", "my-ws", "10Gi"), nil)
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)
	f.ws.On("Update", mock.Anything, mock.MatchedBy(func(ws *v1.Workspace) bool {
		r := ws.Spec.Resources
		return r.CPU == "2.0" && r.CPULimit == "8.0" && r.Memory == "8Gi" && r.MemoryLimit == "32Gi"
	})).Return(crd, nil)
	_, err := f.svc.RefreshWorkspaceCompute(ctx, "user1", "ws-1")
	require.NoError(t, err)
	f.ws.AssertExpectations(t)
}

func TestRefreshWorkspaceCompute_InvalidDefaults_422_NoWrite(t *testing.T) {
	f := newDefaultsFixture(t, map[string]any{"workspace.defaultResources.cpuLimit": "32.0"})
	f.svc.config.MaxCPUMillicores = 16000
	ctx := context.Background()
	crd := crdWorkspace("ws-1", "default", "user1", "10Gi")
	crd.Status.Phase = v1.WorkspacePhaseActive
	f.db.On("GetWorkspace", ctx, "ws-1").Return(dbWorkspace("ws-1", "user1", "my-ws", "10Gi"), nil)
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)
	_, err := f.svc.RefreshWorkspaceCompute(ctx, "user1", "ws-1")
	assertValidation422(t, err, "cpuLimit", "exceeds the cluster maximum 16000m")
	f.ws.AssertNotCalled(t, "Update", mock.Anything, mock.Anything)
}

// --- Per-workspace resize ---

func resizeFixture(t *testing.T, owner string, res *v1.ResourceRequirements) (*fixture, *v1.Workspace, *recordingAudit) {
	t.Helper()
	f := newCappedFixture(t, map[string]any{})
	audit := &recordingAudit{}
	f.svc.SetAuditLogger(audit)
	crd := crdWorkspace("ws-1", "default", owner, "10Gi")
	crd.Status.Phase = v1.WorkspacePhaseActive
	crd.Spec.Resources = res
	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(dbWorkspace("ws-1", owner, "my-ws", "10Gi"), nil)
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)
	return f, crd, audit
}

func strp(s string) *string { return &s }

func TestUpdateWorkspaceResources_HappyPath_PartialUpdateAuditedNoRestart(t *testing.T) {
	f, crd, audit := resizeFixture(t, "user1", &v1.ResourceRequirements{CPU: "500m", CPULimit: "4.0", Memory: "2Gi", MemoryLimit: "16Gi"})
	f.ws.On("Update", mock.Anything, mock.MatchedBy(func(ws *v1.Workspace) bool {
		r := ws.Spec.Resources
		return r.Memory == "8Gi" && r.MemoryLimit == "32Gi" && r.CPU == "500m" && r.CPULimit == "4.0" &&
			ws.Annotations[v1.AnnotationCustomResources] == "true" &&
			ws.Spec.RestartGeneration == 0 // applied on NEXT restart: no generation bump
	})).Return(crd, nil)

	res, err := f.svc.UpdateWorkspaceResources(context.Background(), "user1", "ws-1",
		types.UpdateWorkspaceResourcesRequest{Memory: strp("8Gi"), MemoryLimit: strp("32Gi")})
	require.NoError(t, err)
	assert.True(t, res.Custom)
	assert.True(t, res.AppliesOnRestart)
	assert.Equal(t, int64(65536), res.MaxMemoryMi)
	assert.Equal(t, int64(16000), res.MaxCPUMillicores)
	assert.Equal(t, "32Gi", res.Resources.MemoryLimit)
	assert.Equal(t, "16Gi", res.Defaults.MemoryLimit)

	require.Len(t, audit.calls, 1)
	c := audit.calls[0]
	assert.Equal(t, "workspace.resources.update", c.action)
	assert.Equal(t, "user1", c.actor)
	assert.Equal(t, "ws-1", c.target)
	assert.Equal(t, "admin", c.domain, "personal workspace → platform-admin audit log")
	assert.Equal(t, settings.WorkspaceResources{CPU: "500m", CPULimit: "4.0", Memory: "2Gi", MemoryLimit: "16Gi"}, c.meta["before"])
	assert.Equal(t, settings.WorkspaceResources{CPU: "500m", CPULimit: "4.0", Memory: "8Gi", MemoryLimit: "32Gi"}, c.meta["after"])
	f.ws.AssertNotCalled(t, "UpdateStatus", mock.Anything, mock.Anything)
}

func TestUpdateWorkspaceResources_GuaranteedQoS(t *testing.T) {
	f, crd, _ := resizeFixture(t, "user1", &v1.ResourceRequirements{CPU: "500m", CPULimit: "4.0", Memory: "2Gi", MemoryLimit: "16Gi"})
	f.ws.On("Update", mock.Anything, mock.MatchedBy(func(ws *v1.Workspace) bool {
		r := ws.Spec.Resources
		return r.CPU == "2000m" && r.CPULimit == "2000m" && r.Memory == "4Gi" && r.MemoryLimit == "4Gi"
	})).Return(crd, nil)
	_, err := f.svc.UpdateWorkspaceResources(context.Background(), "user1", "ws-1", types.UpdateWorkspaceResourcesRequest{
		CPU: strp("2000m"), CPULimit: strp("2000m"), Memory: strp("4Gi"), MemoryLimit: strp("4Gi")})
	require.NoError(t, err)
}

func TestUpdateWorkspaceResources_ResetToDefaults_ClearsMarker(t *testing.T) {
	f, crd, audit := resizeFixture(t, "user1", &v1.ResourceRequirements{CPU: "2.0", CPULimit: "8.0", Memory: "8Gi", MemoryLimit: "32Gi"})
	crd.Annotations = map[string]string{v1.AnnotationCustomResources: "true"}
	f.ws.On("Update", mock.Anything, mock.MatchedBy(func(ws *v1.Workspace) bool {
		r := ws.Spec.Resources
		_, marked := ws.Annotations[v1.AnnotationCustomResources]
		return r.CPU == "500m" && r.CPULimit == "4.0" && r.Memory == "2Gi" && r.MemoryLimit == "16Gi" && !marked
	})).Return(crd, nil)
	res, err := f.svc.UpdateWorkspaceResources(context.Background(), "user1", "ws-1", types.UpdateWorkspaceResourcesRequest{ResetToDefaults: true})
	require.NoError(t, err)
	assert.False(t, res.Custom)
	require.Len(t, audit.calls, 1)
	assert.Equal(t, true, audit.calls[0].meta["resetToDefaults"])
}

func TestUpdateWorkspaceResources_LegacyCRGapsFilledFromDefaults(t *testing.T) {
	f, crd, _ := resizeFixture(t, "user1", nil)
	f.ws.On("Update", mock.Anything, mock.MatchedBy(func(ws *v1.Workspace) bool {
		r := ws.Spec.Resources
		return r.CPU == "500m" && r.CPULimit == "4.0" && r.Memory == "2Gi" && r.MemoryLimit == "8Gi"
	})).Return(crd, nil)
	_, err := f.svc.UpdateWorkspaceResources(context.Background(), "user1", "ws-1", types.UpdateWorkspaceResourcesRequest{MemoryLimit: strp("8Gi")})
	require.NoError(t, err)
}

func TestUpdateWorkspaceResources_Unhappy(t *testing.T) {
	cur := func() *v1.ResourceRequirements {
		return &v1.ResourceRequirements{CPU: "500m", CPULimit: "4.0", Memory: "2Gi", MemoryLimit: "16Gi"}
	}
	cases := []struct {
		name  string
		req   types.UpdateWorkspaceResourcesRequest
		field string
		frag  string
	}{
		{"memory limit above cap", types.UpdateWorkspaceResourcesRequest{MemoryLimit: strp("128Gi")}, "memoryLimit", "exceeds the cluster maximum 65536Mi"},
		{"cpu limit above cap", types.UpdateWorkspaceResourcesRequest{CPULimit: strp("32.0")}, "cpuLimit", "exceeds the cluster maximum 16000m"},
		{"request above current limit", types.UpdateWorkspaceResourcesRequest{Memory: strp("32Gi")}, "memoryLimit", "must be >= guaranteed memory"},
		{"cpu limit below request", types.UpdateWorkspaceResourcesRequest{CPU: strp("2.0"), CPULimit: strp("1.0")}, "cpuLimit", "must be >= guaranteed CPU"},
		{"malformed memory", types.UpdateWorkspaceResourcesRequest{Memory: strp("2GB")}, "memory", "invalid"},
		{"plain integer cpu", types.UpdateWorkspaceResourcesRequest{CPULimit: strp("4")}, "cpuLimit", "invalid"},
		{"empty string clears a value", types.UpdateWorkspaceResourcesRequest{MemoryLimit: strp("")}, "memoryLimit", "required"},
		{"empty body", types.UpdateWorkspaceResourcesRequest{}, "body", "at least one of"},
		{"reset combined with values", types.UpdateWorkspaceResourcesRequest{ResetToDefaults: true, Memory: strp("4Gi")}, "resetToDefaults", "cannot be combined"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, _, audit := resizeFixture(t, "user1", cur())
			_, err := f.svc.UpdateWorkspaceResources(context.Background(), "user1", "ws-1", tc.req)
			assertValidation422(t, err, tc.field, tc.frag)
			f.ws.AssertNotCalled(t, "Update", mock.Anything, mock.Anything)
			assert.Empty(t, audit.calls, "rejected resizes are not audited as changes")
		})
	}
}

func TestUpdateWorkspaceResources_NotOwner_Forbidden(t *testing.T) {
	f, _, audit := resizeFixture(t, "someone-else", &v1.ResourceRequirements{CPU: "500m", CPULimit: "4.0", Memory: "2Gi", MemoryLimit: "16Gi"})
	_, err := f.svc.UpdateWorkspaceResources(context.Background(), "user1", "ws-1", types.UpdateWorkspaceResourcesRequest{Memory: strp("4Gi")})
	var apiErr *apierrors.APIError
	require.True(t, errors.As(err, &apiErr))
	assert.Equal(t, http.StatusForbidden, apiErr.StatusCode())
	f.ws.AssertNotCalled(t, "Update", mock.Anything, mock.Anything)
	assert.Empty(t, audit.calls)
}

func TestUpdateWorkspaceResources_Terminating_Conflict(t *testing.T) {
	f, crd, _ := resizeFixture(t, "user1", &v1.ResourceRequirements{CPU: "500m", CPULimit: "4.0", Memory: "2Gi", MemoryLimit: "16Gi"})
	crd.Status.Phase = v1.WorkspacePhaseTerminating
	_, err := f.svc.UpdateWorkspaceResources(context.Background(), "user1", "ws-1", types.UpdateWorkspaceResourcesRequest{Memory: strp("4Gi")})
	var apiErr *apierrors.APIError
	require.True(t, errors.As(err, &apiErr))
	assert.Equal(t, http.StatusConflict, apiErr.StatusCode())
}

func TestUpdateWorkspaceResources_AuditFailureDoesNotFailResize(t *testing.T) {
	f, crd, audit := resizeFixture(t, "user1", &v1.ResourceRequirements{CPU: "500m", CPULimit: "4.0", Memory: "2Gi", MemoryLimit: "16Gi"})
	audit.err = errors.New("audit_log down")
	f.ws.On("Update", mock.Anything, mock.Anything).Return(crd, nil)
	_, err := f.svc.UpdateWorkspaceResources(context.Background(), "user1", "ws-1", types.UpdateWorkspaceResourcesRequest{Memory: strp("4Gi")})
	require.NoError(t, err)
	assert.Len(t, audit.calls, 1)
}

func TestGetWorkspaceResources(t *testing.T) {
	f, _, _ := resizeFixture(t, "user1", &v1.ResourceRequirements{CPU: "500m", CPULimit: "2000m", Memory: "4Gi", MemoryLimit: "16Gi"})
	res, err := f.svc.GetWorkspaceResources(context.Background(), "user1", "ws-1")
	require.NoError(t, err)
	assert.Equal(t, types.WorkspaceResourceValues{CPU: "500m", CPULimit: "2000m", Memory: "4Gi", MemoryLimit: "16Gi"}, res.Resources)
	assert.Equal(t, types.WorkspaceResourceValues{CPU: "500m", CPULimit: "4.0", Memory: "2Gi", MemoryLimit: "16Gi"}, res.Defaults)
	assert.False(t, res.Custom)
	assert.True(t, res.AppliesOnRestart)
}

// A webhook denial of the CR write (e.g. the API's caps lag a Helm change
// during a rollout) must surface as a 422 carrying the admission message,
// never as an opaque 500.
func TestUpdateWorkspaceResources_AdmissionDenial_Is422(t *testing.T) {
	f, _, audit := resizeFixture(t, "user1", &v1.ResourceRequirements{CPU: "500m", CPULimit: "4.0", Memory: "2Gi", MemoryLimit: "16Gi"})
	denial := k8serrors.NewForbidden(schema.GroupResource{Group: "llmsafespaces.dev", Resource: "workspaces"}, "ws-1",
		errors.New(`admission webhook "vworkspace.llmsafespaces.dev" denied the request: spec.resources.memoryLimit "32Gi" (32768 Mi) exceeds the maximum 16384 Mi`))
	f.ws.On("Update", mock.Anything, mock.Anything).Return((*v1.Workspace)(nil), denial)
	_, err := f.svc.UpdateWorkspaceResources(context.Background(), "user1", "ws-1", types.UpdateWorkspaceResourcesRequest{MemoryLimit: strp("32Gi")})
	var apiErr *apierrors.APIError
	require.True(t, errors.As(err, &apiErr), "got %v", err)
	assert.Equal(t, http.StatusUnprocessableEntity, apiErr.StatusCode())
	assert.Contains(t, apiErr.Error(), "exceeds the maximum 16384 Mi")
	assert.Empty(t, audit.calls)
}

// A non-admission failure (etcd down) stays a 500.
func TestUpdateWorkspaceResources_StoreFailure_Is500(t *testing.T) {
	f, _, _ := resizeFixture(t, "user1", &v1.ResourceRequirements{CPU: "500m", CPULimit: "4.0", Memory: "2Gi", MemoryLimit: "16Gi"})
	f.ws.On("Update", mock.Anything, mock.Anything).Return((*v1.Workspace)(nil), errors.New("etcd unavailable"))
	_, err := f.svc.UpdateWorkspaceResources(context.Background(), "user1", "ws-1", types.UpdateWorkspaceResourcesRequest{MemoryLimit: strp("32Gi")})
	var apiErr *apierrors.APIError
	require.True(t, errors.As(err, &apiErr))
	assert.Equal(t, http.StatusInternalServerError, apiErr.StatusCode())
}

// --- Admission refusals on create / refresh (review finding
// webhook-denial-500-create-refresh) ---

func webhookDenial(name string) error {
	return k8serrors.NewForbidden(schema.GroupResource{Group: "llmsafespaces.dev", Resource: "workspaces"}, name,
		errors.New(`admission webhook "vworkspace.llmsafespaces.dev" denied the request: spec.resources.memoryLimit "16Gi" (16384 Mi) exceeds the maximum 8192 Mi`))
}

func rbacForbidden(verb, name string) error {
	return k8serrors.NewForbidden(schema.GroupResource{Group: "llmsafespaces.dev", Resource: "workspaces"}, name,
		errors.New(`User "system:serviceaccount:llmsafespaces:api" cannot `+verb+` resource "workspaces"`))
}

func requireStatus(t *testing.T, err error, want int) *apierrors.APIError {
	t.Helper()
	var apiErr *apierrors.APIError
	require.True(t, errors.As(err, &apiErr), "want *APIError, got %T: %v", err, err)
	assert.Equal(t, want, apiErr.StatusCode(), "got %v", err)
	return apiErr
}

func createReq() types.CreateWorkspaceRequest {
	return types.CreateWorkspaceRequest{Name: "t", StorageSize: "1Gi", Runtime: "base"}
}

// The webhook's caps were lowered ahead of the API's copy (Helm rollout):
// the create is refused by admission → a 422 naming the refusal, not the
// opaque workspace_creation_failed 500. Nothing is recorded in the DB.
func TestCreateWorkspace_WebhookDenial_Is422(t *testing.T) {
	f := newCappedFixture(t, map[string]any{})
	f.ws.On("Create", mock.Anything, mock.Anything).Return((*v1.Workspace)(nil), webhookDenial("ws-new"))
	_, err := f.svc.CreateWorkspace(context.Background(), "user1", createReq())
	apiErr := requireStatus(t, err, http.StatusUnprocessableEntity)
	assert.Contains(t, apiErr.Error(), "exceeds the maximum 8192 Mi")
	f.db.AssertNotCalled(t, "CreateWorkspace", mock.Anything, mock.Anything)
}

// A schema-validation refusal (Invalid) is the same client-side verdict.
func TestCreateWorkspace_SchemaInvalid_Is422(t *testing.T) {
	f := newCappedFixture(t, map[string]any{})
	invalid := k8serrors.NewInvalid(schema.GroupKind{Group: "llmsafespaces.dev", Kind: "Workspace"}, "ws-new", nil)
	f.ws.On("Create", mock.Anything, mock.Anything).Return((*v1.Workspace)(nil), invalid)
	_, err := f.svc.CreateWorkspace(context.Background(), "user1", createReq())
	requireStatus(t, err, http.StatusUnprocessableEntity)
}

// An RBAC Forbidden (the API's ServiceAccount lacks a verb) is a server
// fault, not the caller's: it stays a 500.
func TestCreateWorkspace_RBACForbidden_Is500(t *testing.T) {
	f := newCappedFixture(t, map[string]any{})
	f.ws.On("Create", mock.Anything, mock.Anything).Return((*v1.Workspace)(nil), rbacForbidden("create", "ws-new"))
	_, err := f.svc.CreateWorkspace(context.Background(), "user1", createReq())
	requireStatus(t, err, http.StatusInternalServerError)
}

func refreshFixture(t *testing.T, updateErr error) *fixture {
	t.Helper()
	f := newCappedFixture(t, map[string]any{})
	crd := crdWorkspace("ws-1", "default", "user1", "10Gi")
	crd.Status.Phase = v1.WorkspacePhaseActive
	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(dbWorkspace("ws-1", "user1", "my-ws", "10Gi"), nil)
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)
	f.ws.On("Update", mock.Anything, mock.Anything).Return((*v1.Workspace)(nil), updateErr)
	return f
}

func TestRefreshWorkspaceCompute_WebhookDenial_Is422(t *testing.T) {
	f := refreshFixture(t, webhookDenial("ws-1"))
	_, err := f.svc.RefreshWorkspaceCompute(context.Background(), "user1", "ws-1")
	apiErr := requireStatus(t, err, http.StatusUnprocessableEntity)
	assert.Contains(t, apiErr.Error(), "exceeds the maximum 8192 Mi")
}

func TestRefreshWorkspaceCompute_RBACForbidden_Is500(t *testing.T) {
	f := refreshFixture(t, rbacForbidden("update", "ws-1"))
	_, err := f.svc.RefreshWorkspaceCompute(context.Background(), "user1", "ws-1")
	requireStatus(t, err, http.StatusInternalServerError)
}

func TestUpdateWorkspaceResources_RBACForbidden_Is500(t *testing.T) {
	f, _, audit := resizeFixture(t, "user1", &v1.ResourceRequirements{CPU: "500m", CPULimit: "4.0", Memory: "2Gi", MemoryLimit: "16Gi"})
	f.ws.On("Update", mock.Anything, mock.Anything).Return((*v1.Workspace)(nil), rbacForbidden("update", "ws-1"))
	_, err := f.svc.UpdateWorkspaceResources(context.Background(), "user1", "ws-1", types.UpdateWorkspaceResourcesRequest{MemoryLimit: strp("8Gi")})
	requireStatus(t, err, http.StatusInternalServerError)
	assert.Empty(t, audit.calls)
}
