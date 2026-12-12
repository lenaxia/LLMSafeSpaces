// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// pod_automation_workspace_refresh_test.go — pins for the pod-side
// refresh trigger (POST /internal/v1/automation/workspace/refresh):
//
//   - delegation-as-owner: the SA principal resolves to the
//     workspace's owner and the EXISTING user-path service method runs
//     under that owner (all #1505 semantics flow through unchanged);
//   - structural self-scope, server side: a workspaceID that does not
//     match the SA principal is 403 — a pod can only refresh itself;
//   - the reason rides the wire as advisory audit attribution, bounded;
//   - the APIError family passes through with its status (409 on
//     Terminating, the service's own verdict).

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apierrors "github.com/lenaxia/llmsafespaces/api/internal/errors"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

type fakeWorkspaceRefresher struct {
	called  bool
	userID  string
	wsID    string
	res     *types.RefreshWorkspaceResult
	err     error
	calls   int
	reasons []string
}

func (f *fakeWorkspaceRefresher) RefreshWorkspaceCompute(_ context.Context, userID, workspaceID string) (*types.RefreshWorkspaceResult, error) {
	f.called = true
	f.calls++
	f.userID = userID
	f.wsID = workspaceID
	return f.res, f.err
}

const testRefreshNamespace = "llmsafespace"

func newTestRefreshRouter(t *testing.T, reviewer TokenReviewer, lookup bootstrapWorkspaceLookup, refresher podWorkspaceRefresher) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := &PodAutomationHandler{
		tokenReviewer:     reviewer,
		lookup:            lookup,
		expectedNamespace: testRefreshNamespace,
	}
	if refresher != nil {
		h.SetWorkspaceRefresher(refresher)
	}
	r.POST(refreshTestRoute, h.WorkspaceRefresh)
	return r
}

const refreshTestRoute = "/internal/v1/automation/workspace/refresh"

func doRefresh(t *testing.T, router *gin.Engine, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, refreshTestRoute, bytes.NewBufferString(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func refreshHappyPathDeps() (*fakeTokenReviewer, *fakeBootstrapLookup, *fakeWorkspaceRefresher) {
	return &fakeTokenReviewer{username: "system:serviceaccount:" + testRefreshNamespace + ":workspace-ws-1"},
		&fakeBootstrapLookup{ws: &types.WorkspaceMetadata{ID: "ws-1", UserID: "user-7"}},
		&fakeWorkspaceRefresher{res: &types.RefreshWorkspaceResult{RestartGeneration: 8}}
}

// The delegation posture: no user identity exists on the wire — the SA
// principal resolves the workspace, the workspace resolves the owner,
// and the refresh runs under THAT owner (byte-identical to the REST
// path's verifyOwner outcome).
func TestPodAutomationWorkspaceRefresh_HappyPath(t *testing.T) {
	reviewer, lookup, refresher := refreshHappyPathDeps()
	r := newTestRefreshRouter(t, reviewer, lookup, refresher)

	w := doRefresh(t, r, "tok", `{"workspaceID":"ws-1","reason":"pod wedged after OOM; clean rebuild requested by the resident agent"}`)
	require.Equal(t, http.StatusAccepted, w.Code)
	require.True(t, refresher.called)
	assert.Equal(t, "user-7", refresher.userID, "the refresh runs as the pod's resolved owner")
	assert.Equal(t, "ws-1", refresher.wsID, "the refresh targets exactly the SA principal's workspace")
	assert.Contains(t, w.Body.String(), `"restartGeneration":8`)
}

// Structural self-scope, server side: the body's workspaceID must be
// the SA principal's own — any other spelling is 403 before the
// service is ever consulted.
func TestPodAutomationWorkspaceRefresh_IdentityMismatchForbidden(t *testing.T) {
	reviewer, lookup, refresher := refreshHappyPathDeps()
	r := newTestRefreshRouter(t, reviewer, lookup, refresher)

	w := doRefresh(t, r, "tok", `{"workspaceID":"ws-someone-else","reason":"definitely not my pod"}`)
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Contains(t, w.Body.String(), "workspace identity mismatch")
	assert.False(t, refresher.called, "a mismatch never reaches the service")
}

func TestPodAutomationWorkspaceRefresh_MissingToken(t *testing.T) {
	_, lookup, refresher := refreshHappyPathDeps()
	r := newTestRefreshRouter(t, &fakeTokenReviewer{}, lookup, refresher)

	w := doRefresh(t, r, "", `{"workspaceID":"ws-1"}`)
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.False(t, refresher.called)
}

func TestPodAutomationWorkspaceRefresh_TokenNotAuthenticated(t *testing.T) {
	_, lookup, refresher := refreshHappyPathDeps()
	r := newTestRefreshRouter(t, &fakeTokenReviewer{err: errTokenNotAuthenticated}, lookup, refresher)

	w := doRefresh(t, r, "tok", `{"workspaceID":"ws-1"}`)
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.False(t, refresher.called)
}

func TestPodAutomationWorkspaceRefresh_MissingWorkspaceID(t *testing.T) {
	reviewer, lookup, refresher := refreshHappyPathDeps()
	r := newTestRefreshRouter(t, reviewer, lookup, refresher)

	w := doRefresh(t, r, "tok", `{}`)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "workspaceID required")
	assert.False(t, refresher.called)
}

// Unwired refresher: the route answers 503 loudly (the boardSubs
// posture) — never a silent no-op.
func TestPodAutomationWorkspaceRefresh_Unwired(t *testing.T) {
	reviewer, lookup, _ := refreshHappyPathDeps()
	r := newTestRefreshRouter(t, reviewer, lookup, nil)

	w := doRefresh(t, r, "tok", `{"workspaceID":"ws-1"}`)
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
}

// The fail-closed fallback wiring: a broken service graph produces a
// loud 500, not a silent success.
func TestPodAutomationWorkspaceRefresh_FailClosedRefresher(t *testing.T) {
	reviewer, lookup, _ := refreshHappyPathDeps()
	r := newTestRefreshRouter(t, reviewer, lookup, FailClosedRefresher{})

	w := doRefresh(t, r, "tok", `{"workspaceID":"ws-1"}`)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "service wiring failed")
}

// The reason is advisory audit attribution: absent is fine (the
// agentd tool always sends it; the marker is the durable home), but
// an oversized copy is refused without touching the service.
func TestPodAutomationWorkspaceRefresh_ReasonBounded(t *testing.T) {
	reviewer, lookup, refresher := refreshHappyPathDeps()
	r := newTestRefreshRouter(t, reviewer, lookup, refresher)

	w := doRefresh(t, r, "tok", `{"workspaceID":"ws-1"}`)
	assert.Equal(t, http.StatusAccepted, w.Code, "reason is optional on the wire")

	w = doRefresh(t, r, "tok", `{"workspaceID":"ws-1","reason":"`+strings.Repeat("x", 513)+`"}`)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "reason exceeds maximum length")
	assert.Equal(t, 1, refresher.calls)
}

// The APIError family passes through with its own status — a
// Terminating/Terminated workspace gets the service's 409 verdict,
// byte-identical to the REST path's.
func TestPodAutomationWorkspaceRefresh_ConflictPassesThrough(t *testing.T) {
	reviewer, lookup, refresher := refreshHappyPathDeps()
	refresher.err = apierrors.NewConflictError("workspace", "ws-1", errors.New("cannot refresh compute for workspace in phase \"Terminating\""))
	r := newTestRefreshRouter(t, reviewer, lookup, refresher)

	w := doRefresh(t, r, "tok", `{"workspaceID":"ws-1"}`)
	assert.Equal(t, http.StatusConflict, w.Code)
}

// The body must be a JSON object (resolve()'s capture-then-decode
// discipline; a non-object body is the resolver's own refusal shape).
func TestPodAutomationWorkspaceRefresh_NonObjectBody(t *testing.T) {
	reviewer, lookup, refresher := refreshHappyPathDeps()
	r := newTestRefreshRouter(t, reviewer, lookup, refresher)

	w := doRefresh(t, r, "tok", `"just a string"`)
	// resolve() finds no workspaceID in a non-object body → its 400.
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.False(t, refresher.called)
}
