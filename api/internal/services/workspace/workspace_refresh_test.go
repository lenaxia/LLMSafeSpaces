// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	apierrors "github.com/lenaxia/llmsafespaces/api/internal/errors"
	imocks "github.com/lenaxia/llmsafespaces/api/internal/mocks"
	kmocks "github.com/lenaxia/llmsafespaces/mocks/kubernetes"
	lmocks "github.com/lenaxia/llmsafespaces/mocks/logger"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// RefreshWorkspaceCompute re-syncs a workspace CRD with the platform's current
// defaults (resources and max active sessions — NOT the security level (S6 / F16) or the storage
// class, settings audit S5 / F9: the PVC class is immutable) and
// bumps spec.restartGeneration so the controller rebuilds the pod — picking up
// the latest image version (resolved from the RuntimeEnvironment CR at build
// time) and the refreshed resource requests.
//
// Tests cover: happy path (defaults applied + generation bumped), suspended
// workspace (allowed), no settings configured (generation bumped, spec
// unchanged), wrong owner (forbidden), terminal phases (rejected), and K8s
// get/update failures.

func TestRefreshWorkspaceCompute_Active_OverwritesResourcesAndBumpsGeneration(t *testing.T) {
	f := newDefaultsFixture(t, map[string]any{
		"workspace.defaultResources.cpu":     "1000m",
		"workspace.defaultResources.memory":  "2Gi",
		"workspace.defaultSecurityLevel":     "high",
		"workspace.defaultStorageClass":      "fast-ssd",
		"workspace.defaultMaxActiveSessions": 8,
	})
	ctx := context.Background()

	crd := crdWorkspace("ws-1", "default", "user1", "10Gi")
	crd.Status.Phase = v1.WorkspacePhaseActive
	crd.Spec.RestartGeneration = 4
	crd.Spec.Resources = &v1.ResourceRequirements{CPU: "500m", Memory: "512Mi"}
	crd.Spec.SecurityLevel = "standard"
	crd.Spec.MaxActiveSessions = 5
	crd.Spec.Storage.StorageClassName = "slow-hdd"
	f.db.On("GetWorkspace", ctx, "ws-1").Return(dbWorkspace("ws-1", "user1", "my-ws", "10Gi"), nil)
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)
	f.ws.On("Update", mock.Anything, mock.MatchedBy(func(ws *v1.Workspace) bool {
		return ws.Spec.RestartGeneration == 5 &&
			ws.Spec.Resources != nil &&
			ws.Spec.Resources.CPU == "1000m" &&
			ws.Spec.Resources.Memory == "2Gi" &&
			ws.Spec.SecurityLevel == "standard" && // F16: no longer re-stamped from a setting
			// Settings audit S5 / F9: the PVC's class is immutable, so
			// refresh must NOT rewrite the CRD's class (drift).
			ws.Spec.Storage.StorageClassName == "slow-hdd" &&
			ws.Spec.MaxActiveSessions == 8
	})).Return(crd, nil)

	res, err := f.svc.RefreshWorkspaceCompute(ctx, "user1", "ws-1")
	assert.NoError(t, err)
	assert.Equal(t, int64(5), res.RestartGeneration)
	f.ws.AssertExpectations(t)
	f.ws.AssertNotCalled(t, "UpdateStatus")
}

func TestRefreshWorkspaceCompute_NilResources_InitializedFromDefaults(t *testing.T) {
	f := newDefaultsFixture(t, map[string]any{
		"workspace.defaultResources.cpu":    "1000m",
		"workspace.defaultResources.memory": "2Gi",
	})
	ctx := context.Background()

	crd := crdWorkspace("ws-1", "default", "user1", "10Gi")
	crd.Status.Phase = v1.WorkspacePhaseActive
	crd.Spec.Resources = nil
	f.db.On("GetWorkspace", ctx, "ws-1").Return(dbWorkspace("ws-1", "user1", "my-ws", "10Gi"), nil)
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)
	f.ws.On("Update", mock.Anything, mock.MatchedBy(func(ws *v1.Workspace) bool {
		return ws.Spec.Resources != nil &&
			ws.Spec.Resources.CPU == "1000m" &&
			ws.Spec.Resources.Memory == "2Gi"
	})).Return(crd, nil)

	res, err := f.svc.RefreshWorkspaceCompute(ctx, "user1", "ws-1")
	assert.NoError(t, err)
	assert.Equal(t, int64(1), res.RestartGeneration)
}

func TestRefreshWorkspaceCompute_NoSettings_BumpsGenerationOnly(t *testing.T) {
	// No instance settings configured: refresh degrades to a pure pod rebuild
	// (restartGeneration bump). Existing user-set resources are preserved.
	f := newFixture(t)
	ctx := context.Background()

	crd := crdWorkspace("ws-1", "default", "user1", "10Gi")
	crd.Status.Phase = v1.WorkspacePhaseActive
	crd.Spec.Resources = &v1.ResourceRequirements{CPU: "2000m", Memory: "4Gi"}
	f.db.On("GetWorkspace", ctx, "ws-1").Return(dbWorkspace("ws-1", "user1", "my-ws", "10Gi"), nil)
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)
	f.ws.On("Update", mock.Anything, mock.MatchedBy(func(ws *v1.Workspace) bool {
		return ws.Spec.RestartGeneration == 1 &&
			ws.Spec.Resources.CPU == "2000m" &&
			ws.Spec.Resources.Memory == "4Gi"
	})).Return(crd, nil)

	res, err := f.svc.RefreshWorkspaceCompute(ctx, "user1", "ws-1")
	assert.NoError(t, err)
	assert.Equal(t, int64(1), res.RestartGeneration)
}

func TestRefreshWorkspaceCompute_Suspended_AppliesDefaultsAndResumes(t *testing.T) {
	// A suspended workspace has no pod. handleSuspended does NOT observe
	// restartGeneration (only spec.suspend), so a generation bump alone is a
	// no-op. Refresh must therefore ALSO request a resume (spec.suspend=false)
	// so the controller builds a fresh pod carrying the refreshed spec.
	f := newDefaultsFixture(t, map[string]any{
		"workspace.defaultResources.memory": "2Gi",
	})
	ctx := context.Background()

	suspendedCrd := crdWorkspace("ws-1", "default", "user1", "10Gi")
	suspendedCrd.Status.Phase = v1.WorkspacePhaseSuspended

	// ActivateWorkspace (the resume path) re-Gets and re-Updates, so Get is
	// called more than once. Returning the suspended CRD each time mirrors
	// the apiserver reading a not-yet-resumed object.
	f.db.On("GetWorkspace", ctx, "ws-1").Return(dbWorkspace("ws-1", "user1", "my-ws", "10Gi"), nil)
	f.db.On("ListWorkspaces", mock.Anything, "user1", mock.Anything, mock.Anything).
		Return([]*types.WorkspaceMetadata{}, &types.PaginationMetadata{}, nil)
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(suspendedCrd, nil)
	// enforceMaxActiveWorkspaces (called by ActivateWorkspace) lists workspaces.
	f.ws.On("List", mock.Anything, mock.Anything).Return(&v1.WorkspaceList{}, nil)

	// Capture every Update so we can assert both the refresh write and the
	// resume write happened. The returned CRD must carry spec.suspend=false
	// to satisfy ActivateWorkspace's post-write persistence check.
	resumeCrd := suspendedCrd.DeepCopy()
	suspendFalse := false
	resumeCrd.Spec.Suspend = &suspendFalse
	var updates []*v1.Workspace
	f.ws.On("Update", mock.Anything, mock.AnythingOfType("*v1.Workspace")).
		Run(func(args mock.Arguments) { updates = append(updates, args.Get(1).(*v1.Workspace)) }).
		Return(resumeCrd, nil)

	res, err := f.svc.RefreshWorkspaceCompute(ctx, "user1", "ws-1")
	assert.NoError(t, err)
	assert.Equal(t, int64(1), res.RestartGeneration)

	// One update reapplied the defaults + bumped the generation...
	sawRefresh := false
	// ...and one wrote the resume request (spec.suspend=false).
	sawResume := false
	for _, u := range updates {
		if u.Spec.RestartGeneration == 1 && u.Spec.Resources != nil && u.Spec.Resources.Memory == "2Gi" {
			sawRefresh = true
		}
		if u.Spec.Suspend != nil && !*u.Spec.Suspend {
			sawResume = true
		}
	}
	assert.True(t, sawRefresh, "refresh must write re-applied defaults + bumped generation")
	assert.True(t, sawResume, "refresh must request a resume (spec.suspend=false) when suspended")
}

func TestRefreshWorkspaceCompute_Suspended_ActivateFails_ReturnsError(t *testing.T) {
	// If the resume step fails (e.g. the active-workspace cap check can't read
	// the user's workspaces), the error surfaces. The spec refresh has already
	// persisted, which is the correct partial state — the next manual activate
	// picks up the new config.
	f := newDefaultsFixture(t, map[string]any{
		"workspace.defaultResources.cpu": "1000m",
	})
	ctx := context.Background()

	suspendedCrd := crdWorkspace("ws-1", "default", "user1", "10Gi")
	suspendedCrd.Status.Phase = v1.WorkspacePhaseSuspended
	f.db.On("GetWorkspace", ctx, "ws-1").Return(dbWorkspace("ws-1", "user1", "my-ws", "10Gi"), nil)
	// enforceMaxActiveWorkspaces → dbService.ListWorkspaces fails.
	f.db.On("ListWorkspaces", mock.Anything, "user1", mock.Anything, mock.Anything).
		Return([]*types.WorkspaceMetadata(nil), (*types.PaginationMetadata)(nil), errors.New("db unavailable"))
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(suspendedCrd, nil)
	// The refresh spec write still succeeds (happens before the resume).
	f.ws.On("Update", mock.Anything, mock.AnythingOfType("*v1.Workspace")).Return(suspendedCrd, nil)

	_, err := f.svc.RefreshWorkspaceCompute(ctx, "user1", "ws-1")
	assert.Error(t, err)
}

func TestRefreshWorkspaceCompute_WrongOwner_ReturnsForbidden(t *testing.T) {
	f := newDefaultsFixture(t, map[string]any{
		"workspace.defaultResources.cpu": "1000m",
	})
	ctx := context.Background()

	f.db.On("GetWorkspace", ctx, "ws-1").Return(dbWorkspace("ws-1", "other-user", "my-ws", "10Gi"), nil)

	_, err := f.svc.RefreshWorkspaceCompute(ctx, "user1", "ws-1")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "forbidden")
	f.ws.AssertNotCalled(t, "Update")
}

func TestRefreshWorkspaceCompute_TerminalPhases_Rejected(t *testing.T) {
	for _, phase := range []v1.WorkspacePhase{v1.WorkspacePhaseTerminating, v1.WorkspacePhaseTerminated} {
		t.Run(string(phase), func(t *testing.T) {
			f := newDefaultsFixture(t, map[string]any{
				"workspace.defaultResources.cpu": "1000m",
			})
			ctx := context.Background()

			crd := crdWorkspace("ws-1", "default", "user1", "10Gi")
			crd.Status.Phase = phase
			f.db.On("GetWorkspace", ctx, "ws-1").Return(dbWorkspace("ws-1", "user1", "my-ws", "10Gi"), nil)
			f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)

			_, err := f.svc.RefreshWorkspaceCompute(ctx, "user1", "ws-1")
			assert.Error(t, err)
			f.ws.AssertNotCalled(t, "Update")
		})
	}
}

func TestRefreshWorkspaceCompute_K8sGetFails(t *testing.T) {
	f := newDefaultsFixture(t, map[string]any{
		"workspace.defaultResources.cpu": "1000m",
	})
	ctx := context.Background()

	f.db.On("GetWorkspace", ctx, "ws-1").Return(dbWorkspace("ws-1", "user1", "my-ws", "10Gi"), nil)
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return((*v1.Workspace)(nil), errors.New("boom"))

	_, err := f.svc.RefreshWorkspaceCompute(ctx, "user1", "ws-1")
	assert.Error(t, err)
	f.ws.AssertNotCalled(t, "Update")
}

func TestRefreshWorkspaceCompute_K8sUpdateFails(t *testing.T) {
	f := newDefaultsFixture(t, map[string]any{
		"workspace.defaultResources.cpu": "1000m",
	})
	ctx := context.Background()

	crd := crdWorkspace("ws-1", "default", "user1", "10Gi")
	crd.Status.Phase = v1.WorkspacePhaseActive
	f.db.On("GetWorkspace", ctx, "ws-1").Return(dbWorkspace("ws-1", "user1", "my-ws", "10Gi"), nil)
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)
	f.ws.On("Update", mock.Anything, mock.AnythingOfType("*v1.Workspace")).Return((*v1.Workspace)(nil), errors.New("etcd unavailable"))

	_, err := f.svc.RefreshWorkspaceCompute(ctx, "user1", "ws-1")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "workspace_refresh_failed")
}

// === Partial-settings coverage: exercises the conditional logic in ===
// reapplyComputeDefaults where only one of CPU/memory is explicitly configured.
// The settings service returns schema defaults for unconfigured keys (CPU
// default "500m"/"4.0", memory default "2Gi"/"16Gi" — from schema.go), so
// refresh converges ALL FOUR values (guaranteed + maximum) to the platform
// default: the configured one from the admin override, the rest from the
// schema defaults.

func TestRefreshWorkspaceCompute_OnlyCPUConfigured_MemoryGetsSchemaDefault(t *testing.T) {
	f := newDefaultsFixture(t, map[string]any{
		"workspace.defaultResources.cpu": "1000m",
		// memory default intentionally absent → settings returns schema default "2Gi"
	})
	ctx := context.Background()

	crd := crdWorkspace("ws-1", "default", "user1", "10Gi")
	crd.Status.Phase = v1.WorkspacePhaseActive
	crd.Spec.Resources = &v1.ResourceRequirements{CPU: "250m", Memory: "1Gi"}
	f.db.On("GetWorkspace", ctx, "ws-1").Return(dbWorkspace("ws-1", "user1", "my-ws", "10Gi"), nil)
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)
	f.ws.On("Update", mock.Anything, mock.MatchedBy(func(ws *v1.Workspace) bool {
		r := ws.Spec.Resources
		return r.CPU == "1000m" && r.CPULimit == "4.0" && r.Memory == "2Gi" && r.MemoryLimit == "16Gi"
	})).Return(crd, nil)

	_, err := f.svc.RefreshWorkspaceCompute(ctx, "user1", "ws-1")
	assert.NoError(t, err)
	f.ws.AssertExpectations(t)
}

func TestRefreshWorkspaceCompute_OnlyMemoryConfigured_CPUGetsSchemaDefault(t *testing.T) {
	f := newDefaultsFixture(t, map[string]any{
		// cpu default intentionally absent → settings returns schema default "500m"
		"workspace.defaultResources.memory": "2Gi",
	})
	ctx := context.Background()

	crd := crdWorkspace("ws-1", "default", "user1", "10Gi")
	crd.Status.Phase = v1.WorkspacePhaseActive
	crd.Spec.Resources = &v1.ResourceRequirements{CPU: "250m", Memory: "512Mi"}
	f.db.On("GetWorkspace", ctx, "ws-1").Return(dbWorkspace("ws-1", "user1", "my-ws", "10Gi"), nil)
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)
	f.ws.On("Update", mock.Anything, mock.MatchedBy(func(ws *v1.Workspace) bool {
		return ws.Spec.Resources.CPU == "500m" && ws.Spec.Resources.Memory == "2Gi"
	})).Return(crd, nil)

	_, err := f.svc.RefreshWorkspaceCompute(ctx, "user1", "ws-1")
	assert.NoError(t, err)
	f.ws.AssertExpectations(t)
}

// === Non-terminal phase coverage: only Terminating/Terminated are rejected;
// every other phase is allowed (refresh updates spec for the next pod build).
// Active and Suspended are covered above; this covers the remaining phases.

func TestRefreshWorkspaceCompute_NonTerminalPhases_AllowedAndBumpsGeneration(t *testing.T) {
	for _, phase := range []v1.WorkspacePhase{
		v1.WorkspacePhasePending,
		v1.WorkspacePhaseCreating,
		v1.WorkspacePhaseResuming,
		v1.WorkspacePhaseFailed,
		v1.WorkspacePhaseSuspending,
	} {
		t.Run(string(phase), func(t *testing.T) {
			f := newDefaultsFixture(t, map[string]any{
				"workspace.defaultResources.cpu": "1000m",
			})
			ctx := context.Background()

			crd := crdWorkspace("ws-1", "default", "user1", "10Gi")
			crd.Status.Phase = phase
			f.db.On("GetWorkspace", ctx, "ws-1").Return(dbWorkspace("ws-1", "user1", "my-ws", "10Gi"), nil)
			f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)
			f.ws.On("Update", mock.Anything, mock.MatchedBy(func(ws *v1.Workspace) bool {
				return ws.Spec.RestartGeneration == 1 &&
					ws.Spec.Resources != nil && ws.Spec.Resources.CPU == "1000m"
			})).Return(crd, nil)

			res, err := f.svc.RefreshWorkspaceCompute(ctx, "user1", "ws-1")
			assert.NoError(t, err)
			assert.Equal(t, int64(1), res.RestartGeneration)
		})
	}
}

// #1505: refresh-compute stamps the user-consent force marker keyed to
// the generation it just bumped — the controller's generation recycle
// bypasses the #761 session drain for exactly that generation.
func TestRefreshWorkspaceCompute_StampsForceMarkerKeyedToGeneration(t *testing.T) {
	f := newDefaultsFixture(t, nil)
	ctx := context.Background()

	crd := crdWorkspace("ws-1", "default", "user1", "10Gi")
	crd.Status.Phase = v1.WorkspacePhaseActive
	crd.Spec.RestartGeneration = 4
	f.db.On("GetWorkspace", ctx, "ws-1").Return(dbWorkspace("ws-1", "user1", "my-ws", "10Gi"), nil)
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)
	f.ws.On("Update", mock.Anything, mock.MatchedBy(func(ws *v1.Workspace) bool {
		return ws.Spec.RestartGeneration == 5 &&
			ws.Annotations[v1.AnnotationForceRecycle] == "5"
	})).Return(crd, nil)

	_, err := f.svc.RefreshWorkspaceCompute(ctx, "user1", "ws-1")
	assert.NoError(t, err)
	f.ws.AssertExpectations(t)
}

// #1505 rework: the suspend-force variant is GONE (post-#1510 every
// suspend shares the single bounded SuspendWorkspace path). This pin
// guards the invariant that survived: suspend NEVER stamps the force
// marker — only RefreshWorkspaceCompute does.
func TestSuspendWorkspace_NeverStampsForceMarker(t *testing.T) {
	f := newDefaultsFixture(t, nil)
	ctx := context.Background()

	crd := crdWorkspace("ws-1", "default", "user1", "10Gi")
	crd.Status.Phase = v1.WorkspacePhaseActive
	f.db.On("GetWorkspace", ctx, "ws-1").Return(dbWorkspace("ws-1", "user1", "my-ws", "10Gi"), nil)
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)
	f.ws.On("Update", mock.Anything, mock.MatchedBy(func(ws *v1.Workspace) bool {
		return ws.Spec.Suspend != nil && *ws.Spec.Suspend &&
			ws.Annotations[v1.AnnotationForceRecycle] == ""
	})).Return(crd, nil)

	err := f.svc.SuspendWorkspace(ctx, "user1", "ws-1")
	assert.NoError(t, err)
	f.ws.AssertExpectations(t)
}

// TestRefreshWorkspaceCompute_ConflictRetries (CRD-skew companion, owner
// report 2026-11-16): the refresh write is a GET-mutate-UPDATE on a live
// object; a concurrent writer (the controller's legacy harness-backfill
// stamp among them) can bump resourceVersion between the read and the
// write. A lost race must retry from a fresh read — the pre-fix shape
// returned the conflict straight through as workspace_refresh_failed
// (a silent dead click in the UX: the mutation has no error surface).
func TestRefreshWorkspaceCompute_ConflictRetries(t *testing.T) {
	f := newDefaultsFixture(t, nil)
	ctx := context.Background()

	crd := crdWorkspace("ws-1", "default", "user1", "10Gi")
	crd.Status.Phase = v1.WorkspacePhaseActive
	crd.Spec.RestartGeneration = 4

	f.db.On("GetWorkspace", ctx, "ws-1").Return(dbWorkspace("ws-1", "user1", "my-ws", "10Gi"), nil)
	// Every Get hands back a FRESH copy (the ordinal does not matter —
	// each attempt re-derives generation+marker from its own read).
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).
		Run(func(args mock.Arguments) {}).
		Return(crd, nil)
	// First Update loses a resourceVersion race; the retry's Update lands.
	conflict := k8serrors.NewConflict(
		schema.GroupResource{Group: "llmsafespaces.dev", Resource: "workspaces"},
		"ws-1", errors.New("the object has been modified; please apply your changes to the latest version and try again"))
	updates := 0
	f.ws.On("Update", mock.Anything, mock.Anything).
		Run(func(args mock.Arguments) { updates++ }).
		Return(nil, conflict).Once()
	f.ws.On("Update", mock.Anything, mock.Anything).
		Run(func(args mock.Arguments) { updates++ }).
		Return(crd, nil).Once()

	res, err := f.svc.RefreshWorkspaceCompute(ctx, "user1", "ws-1")
	assert.NoError(t, err, "a single lost resourceVersion race must retry, not 500 the refresh")
	assert.NotNil(t, res)
	assert.Equal(t, 2, updates, "exactly the conflicted write and its retry")
}

// freshGetWorkspaceClient serves a FRESH COPY per Get (the seam-fidelity
// fixture review r1 asked for: the suite's same-pointer mocks masked the
// stale pre-loop generation read-back). Updates and every other method
// forward to the embedded mock untouched.
type freshGetWorkspaceClient struct {
	*kmocks.MockWorkspaceInterface
	snapshot *v1.Workspace
}

func (m *freshGetWorkspaceClient) Get(_ context.Context, _ string, _ metav1.GetOptions) (*v1.Workspace, error) {
	return m.snapshot.DeepCopy(), nil
}

// newFreshGetFixture builds the standard service fixture but wires the
// workspace client through freshGetWorkspaceClient from the START (the
// v1iface mock serves exactly one Workspaces registration — re-pointing
// an existing fixture's registration trips testify's duplicate-On
// matching, so the fresh-copy view is wired at construction).
func newFreshGetFixture(t *testing.T, snapshot *v1.Workspace) *fixture {
	t.Helper()

	log := lmocks.NewMockLogger()
	log.On("Info", mock.Anything, mock.Anything).Maybe()
	log.On("Debug", mock.Anything, mock.Anything).Maybe()
	log.On("Warn", mock.Anything, mock.Anything).Maybe()
	log.On("Error", mock.Anything, mock.Anything, mock.Anything).Maybe()
	log.On("With", mock.Anything).Return(log).Maybe()
	log.On("Sync").Return(nil).Maybe()

	k8s := kmocks.NewMockKubernetesClient()
	v1i := kmocks.NewMockLLMSafespacesV1Interface()
	db := &imocks.MockDatabaseService{}
	db.On("EnsureWorkspacePhraseRegistered", mock.Anything, mock.Anything).Return("amber-river-7", nil).Maybe()
	cache := &imocks.MockCacheService{}
	met := &imocks.MockMetricsService{}
	met.On("RecordRequest", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()

	ws := kmocks.NewMockWorkspaceInterface()
	fresh := &freshGetWorkspaceClient{MockWorkspaceInterface: ws, snapshot: snapshot}
	k8s.On("LlmsafespacesV1").Return(v1i, nil)
	v1i.On("Workspaces", "default").Return(fresh)

	svc, err := New(log, k8s, db, cache, met, &Config{Namespace: "default"})
	require.NoError(t, err)
	return &fixture{svc: svc, k8s: k8s, v1iface: v1i, ws: ws, db: db, cache: cache, metrics: met, log: log}
}

// TestRefreshWorkspaceCompute_ReturnsBumpedGeneration (review r1,
// correctness): the response contract is the generation that triggers
// the rebuild (openapi: "The bumped restart generation"). With
// fresh-copy-per-Get reads, the pre-refactor shape returned and logged
// the PRE-bump snapshot (4, want 5) — masked in the suite by same-pointer
// mocks; this pin is the unmasked probe.
func TestRefreshWorkspaceCompute_ReturnsBumpedGeneration(t *testing.T) {
	crd := crdWorkspace("ws-1", "default", "user1", "10Gi")
	crd.Status.Phase = v1.WorkspacePhaseActive
	crd.Spec.RestartGeneration = 4

	f := newFreshGetFixture(t, crd)
	ctx := context.Background()
	f.db.On("GetWorkspace", ctx, "ws-1").Return(dbWorkspace("ws-1", "user1", "my-ws", "10Gi"), nil)
	f.ws.On("Update", mock.Anything, mock.Anything).Return(crd, nil).Once()

	res, err := f.svc.RefreshWorkspaceCompute(ctx, "user1", "ws-1")
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, int64(5), res.RestartGeneration,
		"the endpoint returns the generation the final attempt WROTE (4+1), not the pre-loop snapshot")
}

// TestRefreshWorkspaceCompute_ConflictRetries_ReturnsFinalGeneration:
// the conflict pin's value half — under a lost race the response still
// carries the retried attempt's written generation (fresh copies: every
// attempt reads 4 and writes 5).
func TestRefreshWorkspaceCompute_ConflictRetries_ReturnsFinalGeneration(t *testing.T) {
	crd := crdWorkspace("ws-1", "default", "user1", "10Gi")
	crd.Status.Phase = v1.WorkspacePhaseActive
	crd.Spec.RestartGeneration = 4

	f := newFreshGetFixture(t, crd)
	ctx := context.Background()
	f.db.On("GetWorkspace", ctx, "ws-1").Return(dbWorkspace("ws-1", "user1", "my-ws", "10Gi"), nil)
	conflict := k8serrors.NewConflict(
		schema.GroupResource{Group: "llmsafespaces.dev", Resource: "workspaces"},
		"ws-1", errors.New("the object has been modified; please apply your changes to the latest version and try again"))
	f.ws.On("Update", mock.Anything, mock.Anything).Return(nil, conflict).Once()
	f.ws.On("Update", mock.Anything, mock.Anything).Return(crd, nil).Once()

	res, err := f.svc.RefreshWorkspaceCompute(ctx, "user1", "ws-1")
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, int64(5), res.RestartGeneration,
		"each attempt re-derives from its own fresh read (4→5); the response is the generation that landed")
}

// 2026-12-27 e845e1d1: a refresh that would converge the workspace to a
// default the namespace LimitRange refuses (a 4-CPU maximum vs a 2-CPU
// max) is refused with a 422 before any write — never a rebuilt pod the
// apiserver then refuses invisibly.
func TestRefreshWorkspaceCompute_ExceedsNamespaceLimitRange_Refused422(t *testing.T) {
	f := newDefaultsFixture(t, map[string]any{"workspace.defaultResources.cpu": "1.0", "workspace.defaultResources.cpuLimit": "4.0"})
	f.svc.SetLimitRangeLister(func(context.Context, string) ([]corev1.LimitRange, error) {
		return []corev1.LimitRange{{
			ObjectMeta: metav1.ObjectMeta{Name: "workspace-defaults"},
			Spec: corev1.LimitRangeSpec{Limits: []corev1.LimitRangeItem{{
				Type: corev1.LimitTypeContainer,
				Max:  corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")},
			}}},
		}}, nil
	})
	ctx := context.Background()
	crd := crdWorkspace("ws-1", "default", "user1", "10Gi")
	crd.Status.Phase = v1.WorkspacePhaseActive
	f.db.On("GetWorkspace", ctx, "ws-1").Return(dbWorkspace("ws-1", "user1", "my-ws", "10Gi"), nil)
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)

	_, err := f.svc.RefreshWorkspaceCompute(ctx, "user1", "ws-1")
	var apiErr *apierrors.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, 422, apiErr.StatusCode())
	assert.Equal(t, "workspace_resources_exceed_limits", apiErr.Code)
	f.ws.AssertNotCalled(t, "Update", mock.Anything, mock.Anything, mock.Anything)
}

// === tsk-level-keystone-wiggles: refresh never shrinks a workspace ===
//
// Found restarting aacdc929: a workspace sized 8 CPU / 16Gi without the
// custom-resources marker (sized before the marker existed) would have
// dropped to the 4 CPU / 4Gi defaults on refresh. A refresh is a restart;
// a workspace sized above the defaults keeps its spec and gets the marker
// backfilled. Workspaces at or below the defaults keep converging.

var keystoneDefaults = map[string]any{
	"workspace.defaultResources.cpu":         "4.0",
	"workspace.defaultResources.cpuLimit":    "4.0",
	"workspace.defaultResources.memory":      "4Gi",
	"workspace.defaultResources.memoryLimit": "4Gi",
}

func refreshCapturingUpdate(t *testing.T, f *fixture, crd *v1.Workspace) func() *v1.Workspace {
	t.Helper()
	ctx := context.Background()
	f.db.On("GetWorkspace", ctx, crd.Name).Return(dbWorkspace(crd.Name, "user1", "my-ws", "10Gi"), nil)
	f.ws.On("Get", mock.Anything, crd.Name, mock.Anything).Return(crd, nil)
	var written *v1.Workspace
	f.ws.On("Update", mock.Anything, mock.Anything).
		Run(func(args mock.Arguments) { written = args.Get(1).(*v1.Workspace).DeepCopy() }).
		Return(crd, nil)
	return func() *v1.Workspace {
		require.NotNil(t, written, "refresh must write the CR")
		return written
	}
}

func TestRefreshWorkspaceCompute_SizedAboveDefaultsNoMarker_KeepsResourcesAndBackfillsMarker(t *testing.T) {
	f := newDefaultsFixture(t, keystoneDefaults)
	crd := crdWorkspace("aacdc929", "default", "user1", "10Gi")
	crd.Status.Phase = v1.WorkspacePhaseActive
	crd.Spec.RestartGeneration = 2
	crd.Spec.Resources = &v1.ResourceRequirements{CPU: "8", CPULimit: "8", Memory: "16Gi", MemoryLimit: "16Gi", CPUPinning: true}
	written := refreshCapturingUpdate(t, f, crd)

	res, err := f.svc.RefreshWorkspaceCompute(context.Background(), "user1", "aacdc929")
	require.NoError(t, err)
	assert.Equal(t, int64(3), res.RestartGeneration, "the rebuild still fires")

	got := written()
	assert.Equal(t, v1.ResourceRequirements{CPU: "8", CPULimit: "8", Memory: "16Gi", MemoryLimit: "16Gi", CPUPinning: true},
		*got.Spec.Resources, "a workspace sized above the defaults keeps its size across refresh")
	assert.Equal(t, "true", got.Annotations[v1.AnnotationCustomResources],
		"the custom-resources marker is backfilled so the size is recognized as custom from now on")
	assert.Equal(t, "3", got.Annotations[v1.AnnotationForceRecycle])
}

// A single value above the defaults makes the whole spec custom: refresh
// never splices defaults into a deliberate size.
func TestRefreshWorkspaceCompute_OneValueAboveDefaults_WholeSpecKept(t *testing.T) {
	f := newDefaultsFixture(t, keystoneDefaults)
	crd := crdWorkspace("ws-1", "default", "user1", "10Gi")
	crd.Status.Phase = v1.WorkspacePhaseActive
	crd.Spec.Resources = &v1.ResourceRequirements{CPU: "500m", CPULimit: "2", Memory: "1Gi", MemoryLimit: "8Gi"}
	written := refreshCapturingUpdate(t, f, crd)

	_, err := f.svc.RefreshWorkspaceCompute(context.Background(), "user1", "ws-1")
	require.NoError(t, err)
	got := written()
	assert.Equal(t, v1.ResourceRequirements{CPU: "500m", CPULimit: "2", Memory: "1Gi", MemoryLimit: "8Gi"}, *got.Spec.Resources)
	assert.Equal(t, "true", got.Annotations[v1.AnnotationCustomResources])
}

// Quantities compare by value, not spelling: "4000m" equals the "4.0"
// default and "4096Mi" equals "4Gi" — a default-sized workspace.
func TestRefreshWorkspaceCompute_DefaultSizedWorkspace_UnchangedBehaviour(t *testing.T) {
	f := newDefaultsFixture(t, keystoneDefaults)
	crd := crdWorkspace("ws-1", "default", "user1", "10Gi")
	crd.Status.Phase = v1.WorkspacePhaseActive
	crd.Spec.Resources = &v1.ResourceRequirements{CPU: "4000m", CPULimit: "4", Memory: "4096Mi", MemoryLimit: "4Gi"}
	written := refreshCapturingUpdate(t, f, crd)

	_, err := f.svc.RefreshWorkspaceCompute(context.Background(), "user1", "ws-1")
	require.NoError(t, err)
	got := written()
	assert.Equal(t, v1.ResourceRequirements{CPU: "4.0", CPULimit: "4.0", Memory: "4Gi", MemoryLimit: "4Gi"}, *got.Spec.Resources,
		"a default workspace is re-stamped with the defaults, as before")
	_, marked := got.Annotations[v1.AnnotationCustomResources]
	assert.False(t, marked, "a default workspace is never marked custom")
}

// The use case refresh exists for: defaults were raised, a workspace on
// the old (smaller) defaults adopts them and stays unmarked.
func TestRefreshWorkspaceCompute_BelowDefaults_AdoptsRaisedDefaults(t *testing.T) {
	f := newDefaultsFixture(t, keystoneDefaults)
	crd := crdWorkspace("ws-1", "default", "user1", "10Gi")
	crd.Status.Phase = v1.WorkspacePhaseActive
	crd.Spec.Resources = &v1.ResourceRequirements{CPU: "500m", CPULimit: "2000m", Memory: "2Gi"}
	written := refreshCapturingUpdate(t, f, crd)

	_, err := f.svc.RefreshWorkspaceCompute(context.Background(), "user1", "ws-1")
	require.NoError(t, err)
	got := written()
	assert.Equal(t, v1.ResourceRequirements{CPU: "4.0", CPULimit: "4.0", Memory: "4Gi", MemoryLimit: "4Gi"}, *got.Spec.Resources)
	_, marked := got.Annotations[v1.AnnotationCustomResources]
	assert.False(t, marked)
}

func TestSizedAboveDefaults(t *testing.T) {
	d := settings.WorkspaceResources{CPU: "500m", CPULimit: "4.0", Memory: "4Gi", MemoryLimit: "16Gi"}
	for _, tc := range []struct {
		name string
		cur  *v1.ResourceRequirements
		want bool
	}{
		{"nil", nil, false},
		{"empty", &v1.ResourceRequirements{}, false},
		{"equal", &v1.ResourceRequirements{CPU: "500m", CPULimit: "4.0", Memory: "4Gi", MemoryLimit: "16Gi"}, false},
		{"equal other spelling", &v1.ResourceRequirements{CPU: "0.5", CPULimit: "4000m", Memory: "4096Mi", MemoryLimit: "16384Mi"}, false},
		{"below", &v1.ResourceRequirements{CPU: "250m", CPULimit: "2", Memory: "1Gi", MemoryLimit: "8Gi"}, false},
		{"cpu above", &v1.ResourceRequirements{CPU: "1"}, true},
		{"cpuLimit above", &v1.ResourceRequirements{CPULimit: "8"}, true},
		{"memory above", &v1.ResourceRequirements{Memory: "5Gi"}, true},
		{"memoryLimit above", &v1.ResourceRequirements{MemoryLimit: "32Gi"}, true},
		{"unparseable kept", &v1.ResourceRequirements{Memory: "lots"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, sizedAboveDefaults(tc.cur, d))
		})
	}
}
