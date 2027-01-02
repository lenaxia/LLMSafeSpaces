// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	apierrors "github.com/lenaxia/llmsafespaces/api/internal/errors"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// apply_defaults_test.go — settings audit S2 / F3 (tsk-gusty-shanty-upholds):
// the auto-suspend, TTL and CPU/memory defaults were stamped into a
// workspace's CR at create and never again, so a settings change did
// nothing for the existing fleet. ApplyDefaultsToExistingWorkspaces is the
// admin's explicit "apply current defaults to existing workspaces".

func applyDefaultsSettings() map[string]any {
	return map[string]any{
		"workspace.autoSuspend.enabled":            false,
		"workspace.autoSuspend.idleTimeoutMinutes": 120,
		"workspace.ttlDaysAfterSuspended":          0,
		"workspace.defaultResources.cpu":           "1.0",
		"workspace.defaultResources.cpuLimit":      "4.0",
		"workspace.defaultResources.memory":        "2Gi",
		"workspace.defaultResources.memoryLimit":   "16Gi",
	}
}

func fleetWorkspace(name string, phase v1.WorkspacePhase) *v1.Workspace {
	ws := crdWorkspace(name, "default", "user1", "5Gi")
	ws.Status.Phase = phase
	ws.Spec.AutoSuspend = &v1.WorkspaceAutoSuspend{Enabled: true, IdleTimeoutSeconds: 3600}
	ws.Spec.TTLSecondsAfterSuspended = 7 * 86400
	// A pre-#2548 shape: the explicit-limits backfill wrote the legacy 4x
	// maximum next to the old guarantee.
	ws.Spec.Resources = &v1.ResourceRequirements{CPU: "500m", CPULimit: "2.0", Memory: "1Gi", MemoryLimit: "4Gi"}
	ws.Spec.Storage.StorageClassName = "longhorn"
	ws.Spec.SecurityLevel = "standard"
	ws.Spec.MaxActiveSessions = 3
	ws.Spec.RestartGeneration = 4
	return ws
}

func expectList(f *fixture, items ...*v1.Workspace) {
	list := &v1.WorkspaceList{}
	for _, it := range items {
		list.Items = append(list.Items, *it.DeepCopy())
	}
	f.ws.On("List", mock.Anything, mock.Anything).Return(list, nil).Once()
}

func expectGet(f *fixture, ws *v1.Workspace) {
	f.ws.On("Get", mock.Anything, ws.Name, metav1.GetOptions{}).Return(ws.DeepCopy(), nil).Once()
}

// updatesByName collects every Update the mock received.
func updatesByName(f *fixture) map[string]*v1.Workspace {
	out := map[string]*v1.Workspace{}
	for _, c := range f.ws.Calls {
		if c.Method == "Update" {
			ws := c.Arguments.Get(1).(*v1.Workspace)
			out[ws.Name] = ws
		}
	}
	return out
}

func TestApplyDefaults_RestampsEveryNonTerminalWorkspace(t *testing.T) {
	f := newDefaultsFixture(t, applyDefaultsSettings())
	active := fleetWorkspace("ws-active", v1.WorkspacePhaseActive)
	suspended := fleetWorkspace("ws-suspended", v1.WorkspacePhaseSuspended)
	terminating := fleetWorkspace("ws-terminating", v1.WorkspacePhaseTerminating)
	terminated := fleetWorkspace("ws-terminated", v1.WorkspacePhaseTerminated)
	deleting := fleetWorkspace("ws-deleting", v1.WorkspacePhaseActive)
	now := metav1.NewTime(time.Now())
	deleting.DeletionTimestamp = &now

	expectList(f, active, suspended, terminating, terminated, deleting)
	expectGet(f, active)
	expectGet(f, suspended)
	f.ws.On("Update", mock.Anything, mock.Anything).Return(&v1.Workspace{}, nil)

	res, err := f.svc.ApplyDefaultsToExistingWorkspaces(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 2, res.Updated)
	assert.Equal(t, 3, res.Skipped, "Terminating, Terminated and deletion-marked workspaces are never touched")
	assert.Equal(t, 0, res.Unchanged)
	assert.Empty(t, res.Failed)
	assert.Equal(t, false, res.Applied.AutoSuspendEnabled)
	assert.Equal(t, int64(7200), res.Applied.IdleTimeoutSeconds)
	assert.Equal(t, int64(0), res.Applied.TTLSecondsAfterSuspended)
	assert.Equal(t, "1.0", res.Applied.CPU)
	assert.Equal(t, "4.0", res.Applied.CPULimit)
	assert.Equal(t, "2Gi", res.Applied.Memory)
	assert.Equal(t, "16Gi", res.Applied.MemoryLimit)
	assert.Equal(t, 0, res.ResourcesKept)

	ups := updatesByName(f)
	require.Len(t, ups, 2)
	for _, name := range []string{"ws-active", "ws-suspended"} {
		got := ups[name]
		require.NotNil(t, got, name)
		require.NotNil(t, got.Spec.AutoSuspend)
		assert.False(t, got.Spec.AutoSuspend.Enabled, name)
		assert.Equal(t, int64(7200), got.Spec.AutoSuspend.IdleTimeoutSeconds, name)
		assert.Equal(t, int64(0), got.Spec.TTLSecondsAfterSuspended, "TTL 0 must CLEAR an already-stamped TTL (%s)", name)
		// Explicit limits (#2548): guaranteed AND maximum are stamped
		// together, never a guarantee next to a stale maximum.
		assert.Equal(t, "1.0", got.Spec.Resources.CPU, name)
		assert.Equal(t, "4.0", got.Spec.Resources.CPULimit, name)
		assert.Equal(t, "2Gi", got.Spec.Resources.Memory, name)
		assert.Equal(t, "16Gi", got.Spec.Resources.MemoryLimit, name)
		// Untouched fields: no storage-class rewrite (immutable PVC class,
		// F9), no recycle (no restart-generation bump), no other knobs.
		assert.Equal(t, "longhorn", got.Spec.Storage.StorageClassName, name)
		assert.Equal(t, int64(4), got.Spec.RestartGeneration, "apply-defaults must not recycle pods (%s)", name)
		assert.Equal(t, int32(3), got.Spec.MaxActiveSessions, name)
		assert.Equal(t, "standard", got.Spec.SecurityLevel, name)
	}
	assert.NotContains(t, ups, "ws-terminating")
	assert.NotContains(t, ups, "ws-terminated")
	assert.NotContains(t, ups, "ws-deleting")
}

func TestApplyDefaults_TimeoutChangePropagates(t *testing.T) {
	// The AC shape: created at timeout 60 min, the admin moves the default to
	// 120 min, apply-defaults → the workspace enforces 120 min.
	f := newDefaultsFixture(t, map[string]any{"workspace.autoSuspend.idleTimeoutMinutes": 120})
	ws := fleetWorkspace("ws-60", v1.WorkspacePhaseActive)
	expectList(f, ws)
	expectGet(f, ws)
	f.ws.On("Update", mock.Anything, mock.Anything).Return(&v1.Workspace{}, nil)

	res, err := f.svc.ApplyDefaultsToExistingWorkspaces(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, res.Updated)
	got := updatesByName(f)["ws-60"]
	require.NotNil(t, got)
	assert.Equal(t, int64(7200), got.Spec.AutoSuspend.IdleTimeoutSeconds)
	assert.True(t, got.Spec.AutoSuspend.Enabled, "schema default enabled=true is stamped explicitly")
}

func TestApplyDefaults_NilAutoSuspendAndResourcesAreFilled(t *testing.T) {
	f := newDefaultsFixture(t, applyDefaultsSettings())
	ws := crdWorkspace("ws-bare", "default", "user1", "5Gi")
	ws.Status.Phase = v1.WorkspacePhaseActive
	expectList(f, ws)
	expectGet(f, ws)
	f.ws.On("Update", mock.Anything, mock.Anything).Return(&v1.Workspace{}, nil)

	_, err := f.svc.ApplyDefaultsToExistingWorkspaces(context.Background())
	require.NoError(t, err)
	got := updatesByName(f)["ws-bare"]
	require.NotNil(t, got)
	require.NotNil(t, got.Spec.AutoSuspend)
	assert.False(t, got.Spec.AutoSuspend.Enabled)
	require.NotNil(t, got.Spec.Resources)
	assert.Equal(t, "2Gi", got.Spec.Resources.Memory)
	assert.Equal(t, "16Gi", got.Spec.Resources.MemoryLimit)
	assert.Equal(t, "4.0", got.Spec.Resources.CPULimit)
}

func TestApplyDefaults_AlreadyCurrentIsNotWritten(t *testing.T) {
	f := newDefaultsFixture(t, applyDefaultsSettings())
	ws := fleetWorkspace("ws-current", v1.WorkspacePhaseActive)
	ws.Spec.AutoSuspend = &v1.WorkspaceAutoSuspend{Enabled: false, IdleTimeoutSeconds: 7200}
	ws.Spec.TTLSecondsAfterSuspended = 0
	ws.Spec.Resources = &v1.ResourceRequirements{CPU: "1.0", CPULimit: "4.0", Memory: "2Gi", MemoryLimit: "16Gi"}
	expectList(f, ws)
	expectGet(f, ws)

	res, err := f.svc.ApplyDefaultsToExistingWorkspaces(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, res.Updated)
	assert.Equal(t, 1, res.Unchanged)
	f.ws.AssertNotCalled(t, "Update", mock.Anything, mock.Anything)
}

func TestApplyDefaults_ConflictIsRetriedFromFreshRead(t *testing.T) {
	f := newDefaultsFixture(t, applyDefaultsSettings())
	ws := fleetWorkspace("ws-raced", v1.WorkspacePhaseActive)
	expectList(f, ws)
	expectGet(f, ws)
	expectGet(f, ws)
	conflict := k8serrors.NewConflict(schema.GroupResource{Group: "llmsafespaces.dev", Resource: "workspaces"}, ws.Name, errors.New("rv changed"))
	f.ws.On("Update", mock.Anything, mock.Anything).Return(nil, conflict).Once()
	f.ws.On("Update", mock.Anything, mock.Anything).Return(&v1.Workspace{}, nil).Once()

	res, err := f.svc.ApplyDefaultsToExistingWorkspaces(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, res.Updated)
	assert.Empty(t, res.Failed)
	f.ws.AssertNumberOfCalls(t, "Get", 2)
}

func TestApplyDefaults_PerWorkspaceFailureDoesNotAbortTheFleet(t *testing.T) {
	f := newDefaultsFixture(t, applyDefaultsSettings())
	bad := fleetWorkspace("ws-bad", v1.WorkspacePhaseActive)
	good := fleetWorkspace("ws-good", v1.WorkspacePhaseActive)
	expectList(f, bad, good)
	expectGet(f, bad)
	expectGet(f, good)
	f.ws.On("Update", mock.Anything, mock.MatchedBy(func(w *v1.Workspace) bool { return w.Name == "ws-bad" })).
		Return(nil, errors.New("admission webhook denied")).Once()
	f.ws.On("Update", mock.Anything, mock.MatchedBy(func(w *v1.Workspace) bool { return w.Name == "ws-good" })).
		Return(&v1.Workspace{}, nil).Once()

	res, err := f.svc.ApplyDefaultsToExistingWorkspaces(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, res.Updated)
	require.Len(t, res.Failed, 1)
	assert.Equal(t, "ws-bad", res.Failed[0].WorkspaceID)
	assert.Contains(t, res.Failed[0].Error, "admission webhook denied")
}

func TestApplyDefaults_WorkspaceTurnedTerminalMidRunIsSkipped(t *testing.T) {
	f := newDefaultsFixture(t, applyDefaultsSettings())
	listed := fleetWorkspace("ws-late", v1.WorkspacePhaseSuspended)
	expectList(f, listed)
	fresh := listed.DeepCopy()
	fresh.Status.Phase = v1.WorkspacePhaseTerminating
	expectGet(f, fresh)

	res, err := f.svc.ApplyDefaultsToExistingWorkspaces(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, res.Skipped)
	assert.Equal(t, 0, res.Updated)
	f.ws.AssertNotCalled(t, "Update", mock.Anything, mock.Anything)
}

func TestApplyDefaults_VanishedWorkspaceIsSkipped(t *testing.T) {
	f := newDefaultsFixture(t, applyDefaultsSettings())
	ws := fleetWorkspace("ws-gone", v1.WorkspacePhaseSuspended)
	expectList(f, ws)
	f.ws.On("Get", mock.Anything, "ws-gone", metav1.GetOptions{}).
		Return(nil, k8serrors.NewNotFound(schema.GroupResource{Resource: "workspaces"}, "ws-gone")).Once()

	res, err := f.svc.ApplyDefaultsToExistingWorkspaces(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, res.Skipped)
	assert.Empty(t, res.Failed)
}

func TestApplyDefaults_NoSettingsServiceIsUnavailable(t *testing.T) {
	f := newDefaultsFixture(t, nil)
	_, err := f.svc.ApplyDefaultsToExistingWorkspaces(context.Background())
	require.Error(t, err)
	var apiErr *apierrors.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusServiceUnavailable, apiErr.StatusCode())
	f.ws.AssertNotCalled(t, "List", mock.Anything, mock.Anything)
}

func TestApplyDefaults_UnreadableSettingFailsBeforeAnyWrite(t *testing.T) {
	// A stored value of the wrong type makes GetBool error — the run must
	// refuse up front rather than stamp a fallback onto the whole fleet.
	f := newDefaultsFixture(t, map[string]any{"workspace.autoSuspend.enabled": "yes-please"})
	_, err := f.svc.ApplyDefaultsToExistingWorkspaces(context.Background())
	require.Error(t, err)
	var apiErr *apierrors.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusInternalServerError, apiErr.StatusCode())
	f.ws.AssertNotCalled(t, "List", mock.Anything, mock.Anything)
	f.ws.AssertNotCalled(t, "Update", mock.Anything, mock.Anything)
}

func TestApplyDefaults_ListFailureIsInternalError(t *testing.T) {
	f := newDefaultsFixture(t, applyDefaultsSettings())
	f.ws.On("List", mock.Anything, mock.Anything).Return(nil, errors.New("apiserver down")).Once()
	_, err := f.svc.ApplyDefaultsToExistingWorkspaces(context.Background())
	require.Error(t, err)
	var apiErr *apierrors.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusInternalServerError, apiErr.StatusCode())
}

// === Explicit limits (#2548) interplay ===

func TestApplyDefaults_StaleMaximumAloneIsRestamped(t *testing.T) {
	// Guarantees already current but the maximum is the legacy backfilled
	// 4x value: the workspace is NOT current — the maximum is a default too.
	f := newDefaultsFixture(t, applyDefaultsSettings())
	ws := fleetWorkspace("ws-stale-max", v1.WorkspacePhaseActive)
	ws.Spec.AutoSuspend = &v1.WorkspaceAutoSuspend{Enabled: false, IdleTimeoutSeconds: 7200}
	ws.Spec.TTLSecondsAfterSuspended = 0
	ws.Spec.Resources = &v1.ResourceRequirements{CPU: "1.0", CPULimit: "4.0", Memory: "2Gi", MemoryLimit: "8Gi"}
	expectList(f, ws)
	expectGet(f, ws)
	f.ws.On("Update", mock.Anything, mock.Anything).Return(&v1.Workspace{}, nil)

	res, err := f.svc.ApplyDefaultsToExistingWorkspaces(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, res.Updated)
	got := updatesByName(f)["ws-stale-max"]
	require.NotNil(t, got)
	assert.Equal(t, "16Gi", got.Spec.Resources.MemoryLimit)
}

func TestApplyDefaults_CustomResourcesAreKept(t *testing.T) {
	// An owner/admin resize (PATCH /workspaces/:id/resources) marks the CR;
	// apply-defaults keeps those resources exactly as Refresh compute does,
	// while still re-stamping auto-suspend and TTL.
	f := newDefaultsFixture(t, applyDefaultsSettings())
	ws := fleetWorkspace("ws-resized", v1.WorkspacePhaseActive)
	if ws.Annotations == nil {
		ws.Annotations = map[string]string{}
	}
	ws.Annotations[v1.AnnotationCustomResources] = "true"
	ws.Spec.Resources = &v1.ResourceRequirements{CPU: "2.0", CPULimit: "8.0", Memory: "8Gi", MemoryLimit: "32Gi"}
	expectList(f, ws)
	expectGet(f, ws)
	f.ws.On("Update", mock.Anything, mock.Anything).Return(&v1.Workspace{}, nil)

	res, err := f.svc.ApplyDefaultsToExistingWorkspaces(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, res.Updated, "auto-suspend/TTL still change")
	assert.Equal(t, 1, res.ResourcesKept)
	got := updatesByName(f)["ws-resized"]
	require.NotNil(t, got)
	assert.Equal(t, v1.ResourceRequirements{CPU: "2.0", CPULimit: "8.0", Memory: "8Gi", MemoryLimit: "32Gi"}, *got.Spec.Resources,
		"a deliberate per-workspace resize must survive apply-defaults")
	assert.False(t, got.Spec.AutoSuspend.Enabled)
	assert.Equal(t, int64(7200), got.Spec.AutoSuspend.IdleTimeoutSeconds)
	assert.Equal(t, "true", got.Annotations[v1.AnnotationCustomResources])
}

func TestApplyDefaults_CustomResourcesOnlyIsUnchanged(t *testing.T) {
	f := newDefaultsFixture(t, applyDefaultsSettings())
	ws := fleetWorkspace("ws-resized-current", v1.WorkspacePhaseActive)
	ws.Annotations = map[string]string{v1.AnnotationCustomResources: "true"}
	ws.Spec.AutoSuspend = &v1.WorkspaceAutoSuspend{Enabled: false, IdleTimeoutSeconds: 7200}
	ws.Spec.TTLSecondsAfterSuspended = 0
	expectList(f, ws)
	expectGet(f, ws)

	res, err := f.svc.ApplyDefaultsToExistingWorkspaces(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, res.Unchanged)
	assert.Equal(t, 1, res.ResourcesKept)
	f.ws.AssertNotCalled(t, "Update", mock.Anything, mock.Anything)
}

func TestApplyDefaults_CPUPinningIsPreserved(t *testing.T) {
	f := newDefaultsFixture(t, applyDefaultsSettings())
	ws := fleetWorkspace("ws-pinned", v1.WorkspacePhaseActive)
	ws.Spec.Resources.CPUPinning = true
	expectList(f, ws)
	expectGet(f, ws)
	f.ws.On("Update", mock.Anything, mock.Anything).Return(&v1.Workspace{}, nil)

	_, err := f.svc.ApplyDefaultsToExistingWorkspaces(context.Background())
	require.NoError(t, err)
	got := updatesByName(f)["ws-pinned"]
	require.NotNil(t, got)
	assert.True(t, got.Spec.Resources.CPUPinning)
	assert.Equal(t, "1.0", got.Spec.Resources.CPU)
}

func TestApplyDefaults_InvalidResourceDefaultsRefuseBeforeAnyWrite(t *testing.T) {
	// Maximum below guarantee: the explicit-limits model rejects the set,
	// and the run refuses with a 422 instead of stamping limit < request
	// onto the fleet.
	settingsData := applyDefaultsSettings()
	settingsData["workspace.defaultResources.memoryLimit"] = "1Gi"
	f := newDefaultsFixture(t, settingsData)

	_, err := f.svc.ApplyDefaultsToExistingWorkspaces(context.Background())
	require.Error(t, err)
	var apiErr *apierrors.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusUnprocessableEntity, apiErr.StatusCode())
	f.ws.AssertNotCalled(t, "List", mock.Anything, mock.Anything)
	f.ws.AssertNotCalled(t, "Update", mock.Anything, mock.Anything)
}
