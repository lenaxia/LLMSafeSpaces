// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pod_automation_activity_test.go — tsk-visioned-toybox-restricts: the
// pod's authenticated tool calls refresh the workspace idle clock, the
// periodic agentd telemetry routes do not, and an unauthenticated or
// foreign caller never does.

type recordingActivity struct{ ids []string }

func (r *recordingActivity) RecordActivity(workspaceID string) { r.ids = append(r.ids, workspaceID) }

func newActivityAutomationRouter(t *testing.T, reviewer *fakeTokenReviewer) (*gin.Engine, *recordingActivity) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := &recordingActivity{}
	h := &PodAutomationHandler{
		tokenReviewer:     reviewer,
		lookup:            automationLookup(),
		triggers:          NewUserTriggersHandler(newMockTriggerStore(), nil, &mockEncryptor{}),
		workflows:         NewUserWorkflowsHandler(newMockWorkflowStore(), nil),
		expectedNamespace: testRenameNamespace,
	}
	h.SetActivityRecorder(rec)
	r := gin.New()
	r.GET("/internal/v1/automation/triggers", h.TriggerList)
	// The telemetry routes' real paths, mounted on a resolve-only probe so
	// the exclusion is pinned on the FullPath the router reports.
	probe := func(c *gin.Context) {
		if _, _, _, ok := h.resolve(c); ok {
			c.Status(http.StatusOK)
		}
	}
	b := r.Group("/internal/v1/automation/board")
	b.POST("/presence", probe)
	b.POST("/resource-pressure", probe)
	b.POST("/generation-health", probe)
	b.GET("/health", probe)
	return r, rec
}

func TestPodAutomationToolCallRecordsWorkspaceActivity(t *testing.T) {
	r, rec := newActivityAutomationRouter(t, automationReviewer())

	w := doAutomation(t, r, "GET", "/internal/v1/automation/triggers?workspaceID=ws-1", "tok", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = doAutomation(t, r, "GET", "/internal/v1/automation/board/health?workspaceID=ws-1", "tok", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	assert.Equal(t, []string{"ws-1", "ws-1"}, rec.ids,
		"an orchestrator working only through MCP tools must refresh the idle clock")
}

func TestPodAutomationTelemetryDoesNotRecordActivity(t *testing.T) {
	r, rec := newActivityAutomationRouter(t, automationReviewer())

	for _, path := range []string{"presence", "resource-pressure", "generation-health"} {
		w := doAutomation(t, r, "POST", "/internal/v1/automation/board/"+path+"?workspaceID=ws-1", "tok", "{}")
		require.Equal(t, http.StatusOK, w.Code, "%s: %s", path, w.Body.String())
	}
	assert.Empty(t, rec.ids,
		"agentd's periodic beats run on every live pod: counting them would keep an abandoned workspace up forever")
}

func TestPodAutomationRejectedCallDoesNotRecordActivity(t *testing.T) {
	foreign := &fakeTokenReviewer{username: "system:serviceaccount:" + testRenameNamespace + ":workspace-ws-OTHER"}
	r, rec := newActivityAutomationRouter(t, foreign)

	w := doAutomation(t, r, "GET", "/internal/v1/automation/triggers?workspaceID=ws-1", "tok", "")
	require.Equal(t, http.StatusForbidden, w.Code)
	w = doAutomation(t, r, "GET", "/internal/v1/automation/triggers?workspaceID=ws-1", "", "")
	require.Equal(t, http.StatusUnauthorized, w.Code)

	assert.Empty(t, rec.ids, "only an authenticated call against the pod's own workspace counts")
}
