// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	imocks "github.com/lenaxia/llmsafespaces/api/internal/mocks"
	"github.com/lenaxia/llmsafespaces/api/internal/services/workspace"
	kmocks "github.com/lenaxia/llmsafespaces/mocks/kubernetes"
	lmocks "github.com/lenaxia/llmsafespaces/mocks/logger"
	crdv1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// tsk-level-keystone-wiggles: the agent's own refresh_workspace MCP tool
// fires POST /internal/v1/automation/workspace/refresh, which re-creates
// the pod through the REAL RefreshWorkspaceCompute. An agent refreshing
// its own workspace must never shrink it: handler → real
// *workspace.Service → mocked WorkspaceInterface, with instance defaults
// smaller than the workspace and no custom-resources marker.
func newRefreshResourcesRouter(t *testing.T, crd *crdv1.Workspace, defaults map[string]string) func() *crdv1.Workspace {
	t.Helper()
	log := lmocks.NewMockLogger()
	log.On("Info", mock.Anything, mock.Anything).Maybe()
	log.On("Debug", mock.Anything, mock.Anything).Maybe()
	log.On("Warn", mock.Anything, mock.Anything).Maybe()
	log.On("Error", mock.Anything, mock.Anything, mock.Anything).Maybe()
	log.On("With", mock.Anything).Return(log).Maybe()

	k8s := kmocks.NewMockKubernetesClient()
	v1i := kmocks.NewMockLLMSafespacesV1Interface()
	wsIface := kmocks.NewMockWorkspaceInterface()
	k8s.On("LlmsafespacesV1").Return(v1i, nil)
	v1i.On("Workspaces", "default").Return(wsIface)
	db := &imocks.MockDatabaseService{}
	db.On("GetWorkspace", mock.Anything, crd.Name).
		Return(&types.WorkspaceMetadata{ID: crd.Name, UserID: "user-7"}, nil)
	met := &imocks.MockMetricsService{}
	met.On("RecordRequest", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
	wsSvc, err := workspace.New(log, k8s, db, &imocks.MockCacheService{}, met,
		&workspace.Config{Namespace: "default"})
	require.NoError(t, err)

	store := newMockSettingsStore()
	for k, v := range defaults {
		raw, _ := json.Marshal(v)
		store.instanceData[k] = raw
	}
	is := settings.NewInstanceService(store, &mockSettingsLogger{})
	is.Start()
	wsSvc.SetInstanceSettings(is)

	wsIface.On("Get", mock.Anything, crd.Name, mock.Anything).Return(crd, nil)
	var written *crdv1.Workspace
	wsIface.On("Update", mock.Anything, mock.Anything).
		Run(func(args mock.Arguments) { written = args.Get(1).(*crdv1.Workspace).DeepCopy() }).
		Return(crd, nil)

	reviewer := &fakeTokenReviewer{username: "system:serviceaccount:" + testRefreshNamespace + ":workspace-" + crd.Name}
	lookup := &fakeBootstrapLookup{ws: &types.WorkspaceMetadata{ID: crd.Name, UserID: "user-7"}}
	r := newTestRefreshRouter(t, reviewer, lookup, wsSvc)

	w := doRefresh(t, r, "tok", `{"workspaceID":"`+crd.Name+`","reason":"agent self-refresh"}`)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	return func() *crdv1.Workspace {
		require.NotNil(t, written, "the refresh must write the CR through the real service")
		return written
	}
}

var smallDefaults = map[string]string{
	"workspace.defaultResources.cpu":         "4.0",
	"workspace.defaultResources.cpuLimit":    "4.0",
	"workspace.defaultResources.memory":      "4Gi",
	"workspace.defaultResources.memoryLimit": "4Gi",
}

func refreshResourcesCRD(name string, res *crdv1.ResourceRequirements) *crdv1.Workspace {
	return &crdv1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec: crdv1.WorkspaceSpec{
			Owner:             crdv1.WorkspaceOwner{UserID: "user-7"},
			Resources:         res,
			RestartGeneration: 1,
		},
		Status: crdv1.WorkspaceStatus{Phase: crdv1.WorkspacePhaseActive},
	}
}

func TestPodAutomationWorkspaceRefresh_RealService_NeverShrinksWorkspace(t *testing.T) {
	crd := refreshResourcesCRD("aacdc929", &crdv1.ResourceRequirements{CPU: "8", CPULimit: "8", Memory: "16Gi", MemoryLimit: "16Gi"})
	got := newRefreshResourcesRouter(t, crd, smallDefaults)()

	assert.Equal(t, crdv1.ResourceRequirements{CPU: "8", CPULimit: "8", Memory: "16Gi", MemoryLimit: "16Gi"}, *got.Spec.Resources,
		"an agent refreshing its own workspace keeps the workspace's size")
	assert.Equal(t, "true", got.Annotations[crdv1.AnnotationCustomResources])
	assert.Equal(t, int64(2), got.Spec.RestartGeneration, "the pod rebuild still fires")
}

func TestPodAutomationWorkspaceRefresh_RealService_DefaultWorkspaceUnchanged(t *testing.T) {
	crd := refreshResourcesCRD("ws-default", &crdv1.ResourceRequirements{CPU: "4.0", CPULimit: "4.0", Memory: "4Gi", MemoryLimit: "4Gi"})
	got := newRefreshResourcesRouter(t, crd, smallDefaults)()

	assert.Equal(t, crdv1.ResourceRequirements{CPU: "4.0", CPULimit: "4.0", Memory: "4Gi", MemoryLimit: "4Gi"}, *got.Spec.Resources)
	_, marked := got.Annotations[crdv1.AnnotationCustomResources]
	assert.False(t, marked, "a default workspace stays on the defaults")
	assert.Equal(t, int64(2), got.Spec.RestartGeneration)
}
