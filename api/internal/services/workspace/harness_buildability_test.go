// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	apierrors "github.com/lenaxia/llmsafespaces/api/internal/errors"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// 2026-12-27 57d76dfa: the API offered pi (harness.enabled) while the
// controller ran with agentdSidecar.enabled=false and could never build a
// pi pod. The controller now publishes its verdicts; the API must never
// offer, enable, create with, or bind a harness it cannot build.

const piSidecarReason = `workspace harness "pi" requires the agentd sidecar topology (supervise-pi is a PID-1 supervisor; set helm agentdSidecar.enabled on this controller)`

func piUnbuildable(context.Context, string) (map[string]types.HarnessBuildability, error) {
	return map[string]types.HarnessBuildability{
		"opencode": {Buildable: true},
		"pi":       {Buildable: false, Reason: piSidecarReason},
	}, nil
}

func requireUnbuildable422(t *testing.T, err error) {
	t.Helper()
	var apiErr *apierrors.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusUnprocessableEntity, apiErr.StatusCode())
	assert.Equal(t, "workspace_harness_unbuildable", apiErr.Code)
	assert.Contains(t, apiErr.Message, "agentdSidecar.enabled", "the message names the missing prerequisite")
}

func TestCreateWorkspace_UnbuildableHarness_Refused422(t *testing.T) {
	f := newHarnessFixture(t, true)
	f.svc.SetHarnessBuildabilityReader(piUnbuildable)
	_, err := f.svc.CreateWorkspace(context.Background(), "user-1", types.CreateWorkspaceRequest{
		Name: "ws", Runtime: "python:3.11", StorageSize: "5Gi", Harness: "pi",
	})
	requireUnbuildable422(t, err)
	// The CRD-create mock has NO expectations: reaching it fails the test.
	f.ws.AssertNotCalled(t, "Create", mock.Anything, mock.Anything, mock.Anything)
}

func TestBindWorkspaceHarness_UnbuildableHarness_Refused422(t *testing.T) {
	f := newHarnessFixture(t, true)
	f.svc.SetHarnessBuildabilityReader(piUnbuildable)
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(bornUnboundCRD(), nil)
	_, err := f.svc.BindWorkspaceHarness(context.Background(), "user-1", "ws-1", "pi")
	requireUnbuildable422(t, err)
	f.ws.AssertNotCalled(t, "Update", mock.Anything, mock.Anything, mock.Anything)
}

// The first-session bind (sessions/new {harness: pi}) is the third bind
// entrance; it shares validateHarnessForBind.
func TestEnsureSession_UnbuildableHarnessBind_Refused422(t *testing.T) {
	f := newHarnessFixture(t, true)
	f.svc.SetHarnessBuildabilityReader(piUnbuildable)
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(bornUnboundCRD(), nil)
	_, err := f.svc.EnsureSession(context.Background(), "user-1", "ws-1", "pi")
	requireUnbuildable422(t, err)
	f.ws.AssertNotCalled(t, "Update", mock.Anything, mock.Anything, mock.Anything)
}

func TestHarnessCatalog_MarksAndHidesUnbuildable(t *testing.T) {
	f := newHarnessFixture(t, true) // harness.enabled = [opencode pi]
	f.svc.SetHarnessBuildabilityReader(piUnbuildable)
	ctx := context.Background()

	assert.Equal(t, []string{"opencode"}, f.svc.EnabledHarnesses(ctx), "pi is never offered while unbuildable")
	cat := f.svc.HarnessCatalog(ctx)
	assert.Equal(t, []string{"opencode"}, cat.Enabled)
	byID := map[string]types.HarnessCatalogEntry{}
	for _, h := range cat.Harnesses {
		byID[h.ID] = h
	}
	assert.True(t, byID["opencode"].Buildable)
	assert.Empty(t, byID["opencode"].UnbuildableReason)
	assert.False(t, byID["pi"].Buildable)
	assert.False(t, byID["pi"].Enabled)
	assert.Equal(t, piSidecarReason, byID["pi"].UnbuildableReason)
	assert.True(t, byID["pi"].Withheld, "listed in harness.enabled but dropped: the picker names it with the reason")
	assert.False(t, byID["opencode"].Withheld)
}

// tsk-crimson-tanker-endures: Withheld is only for a harness the setting
// LISTS. An operator who stored [opencode] does not get a picker note
// about an unbuildable pi they never asked for.
func TestHarnessCatalog_UnlistedUnbuildableNotWithheld(t *testing.T) {
	f := newHarnessFixture(t, false) // harness.enabled = [opencode]
	f.svc.SetHarnessBuildabilityReader(piUnbuildable)
	for _, h := range f.svc.HarnessCatalog(context.Background()).Harnesses {
		assert.False(t, h.Withheld, h.ID)
		if h.ID == "pi" {
			assert.False(t, h.Buildable)
			assert.False(t, h.Enabled)
		}
	}
}

// FAIL-OPEN: a verdict read failure (RBAC not rolled, apiserver hiccup)
// must not withdraw pi — the controller's PodBuildFailed condition still
// surfaces a real refusal.
func TestHarnessBuildability_ReadErrorFailsOpen(t *testing.T) {
	f := newHarnessFixture(t, true)
	f.svc.SetHarnessBuildabilityReader(func(context.Context, string) (map[string]types.HarnessBuildability, error) {
		return nil, errors.New("configmaps is forbidden")
	})
	ctx := context.Background()
	before := testutil.ToFloat64(harnessBuildabilityReadFallbackTotal)
	assert.Equal(t, []string{"opencode", "pi"}, f.svc.EnabledHarnesses(ctx))
	assert.Greater(t, testutil.ToFloat64(harnessBuildabilityReadFallbackTotal), before,
		"the fail-open degrade must be observable (the counter the alert rides), never log-only")
	for _, h := range f.svc.HarnessCatalog(ctx).Harnesses {
		assert.True(t, h.Buildable, h.ID)
	}
	require.NoError(t, f.svc.validateHarnessForBind(ctx, "pi"))
	require.NoError(t, f.svc.HarnessEnabledValidator()(ctx, []string{"opencode", "pi"}))
}

// Writing harness.enabled (the settings PUT and the harness_enabled_set
// path both go through InstanceService.Set) refuses enabling an
// unbuildable harness, naming the prerequisite; the handlers map
// ErrValueRejected to 422.
func TestHarnessEnabledSet_UnbuildableRejected(t *testing.T) {
	f := newHarnessFixture(t, false)
	f.svc.SetHarnessBuildabilityReader(piUnbuildable)
	ctx := context.Background()

	err := f.svc.HarnessEnabledValidator()(ctx, []string{"opencode", "pi"})
	require.ErrorIs(t, err, settings.ErrValueRejected)
	assert.Contains(t, err.Error(), "agentdSidecar.enabled")
	require.NoError(t, f.svc.HarnessEnabledValidator()(ctx, []string{"opencode"}), "disabling it stays allowed")

	isvc := settings.NewInstanceService(stubSettingsStore{}, f.svc.logger)
	isvc.SetValueValidator(settings.KeyHarnessEnabled.Name(), f.svc.HarnessEnabledValidator())
	err = isvc.Set(ctx, settings.KeyHarnessEnabled.Name(), []any{"opencode", "pi"})
	require.ErrorIs(t, err, settings.ErrValueRejected, "the write path runs the validator")
	assert.Contains(t, err.Error(), "agentdSidecar.enabled")
}

func TestClientsetHarnessBuildabilityReader(t *testing.T) {
	ctx := context.Background()
	cs := k8sfake.NewSimpleClientset()
	read := ClientsetHarnessBuildabilityReader(cs)

	v, err := read(ctx, "ws-ns")
	require.NoError(t, err)
	assert.Nil(t, v, "no ConfigMap (an older controller) → no verdicts, everything buildable")

	_, err = cs.CoreV1().ConfigMaps("ws-ns").Create(ctx, &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: types.HarnessBuildabilityConfigMapName, Namespace: "ws-ns"},
		Data:       map[string]string{types.HarnessBuildabilityConfigMapKey: `{"opencode":{"buildable":true},"pi":{"buildable":false,"reason":"needs the sidecar"}}`},
	}, metav1.CreateOptions{})
	require.NoError(t, err)
	v, err = read(ctx, "ws-ns")
	require.NoError(t, err)
	assert.Equal(t, map[string]types.HarnessBuildability{
		"opencode": {Buildable: true},
		"pi":       {Buildable: false, Reason: "needs the sidecar"},
	}, v)
}

// Part 2: the controller recorded PodBuildFailed (it cannot build this
// workspace's pod). sessions/new must return that cause at once as a 422,
// never a workspace_timeout after the 60s wait.
func TestEnsureSession_PodBuildFailed_Returns422Immediately(t *testing.T) {
	f := newEnsureFixture(t)
	crd := &v1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: "ws-1", Namespace: "default"},
		Spec:       v1.WorkspaceSpec{Runtime: "python:3.11", Owner: v1.WorkspaceOwner{UserID: "user-1"}, Harness: v1.HarnessPi},
		Status: v1.WorkspaceStatus{Phase: v1.WorkspacePhaseCreating, Conditions: []v1.WorkspaceCondition{{
			Type: v1.WorkspaceConditionPodBuildFailed, Status: "True", Reason: v1.ReasonPodBuildConfigurationError,
			Message: piSidecarReason,
		}}},
	}
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)
	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{UserID: "user-1"}, nil)

	start := time.Now()
	_, err := f.svc.EnsureSession(context.Background(), "user-1", "ws-1", "")
	require.Error(t, err)
	assert.Less(t, time.Since(start), 10*time.Second, "a build failure returns at once, not after the 60s wait")
	var apiErr *apierrors.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, "workspace_harness_unbuildable", apiErr.Code)
	assert.Equal(t, http.StatusUnprocessableEntity, apiErr.StatusCode())
	assert.Contains(t, apiErr.Message, piSidecarReason, "the controller's words ride verbatim")
}
