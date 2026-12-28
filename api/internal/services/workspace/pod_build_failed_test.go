// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apierrors "github.com/lenaxia/llmsafespaces/api/internal/errors"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// 2026-12-27 57d76dfa: the controller could never build the workspace's pod
// (a pi workspace on a sidecar-off controller) and every sessions/new
// answered a 500 workspace_timeout with no reason.
const piSidecarReason = `workspace harness "pi" requires the agentd sidecar topology (supervise-pi is a PID-1 supervisor; set helm agentdSidecar.enabled on this controller)`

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
	assert.Equal(t, "workspace_pod_build_failed", apiErr.Code)
	assert.Equal(t, http.StatusUnprocessableEntity, apiErr.StatusCode())
	assert.Contains(t, apiErr.Message, piSidecarReason, "the controller's words ride verbatim")
}
