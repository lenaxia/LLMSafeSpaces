// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// Owner scoping of the /me/runs/:runId routes (tsk-tinted-pamphlet-refrains,
// authz matrix finding from coverage S5). A run id is not a credential: a
// run is visible to — and mutable by — exactly the callers that may see
// its workflow (the user owner, or an admin of the owning org). Every
// other caller gets the same 404 a nonexistent run gets, and a refused
// cancel leaves the run untouched.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/types"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

type fakeRunOrgAdmins struct {
	admins map[string]map[string]bool // orgID → userID → admin
	err    error
}

func (f *fakeRunOrgAdmins) IsOrgAdmin(_ context.Context, orgID, userID string) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	return f.admins[orgID][userID], nil
}

// setupRunScopeRouter mounts the production /me/runs/:runId routes with
// the caller taken from the X-Test-User header (the AuthMiddleware's
// userID context key).
func setupRunScopeRouter(t *testing.T, store workflowStore, orgAdmins runOrgAdminChecker) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	h := NewUserWorkflowsHandler(store, &mockQuotaChecker{values: map[string]int{}})
	if orgAdmins != nil {
		h.SetOrgAdminChecker(orgAdmins)
	}
	r := gin.New()
	auth := func(c *gin.Context) { c.Set("userID", c.GetHeader("X-Test-User")); c.Next() }
	runs := r.Group("/api/v1/me/runs", auth)
	runs.GET("/:runId", h.GetRun)
	runs.GET("/:runId/nodes", h.GetRunNodes)
	runs.POST("/:runId/cancel", h.CancelRun)
	wfs := r.Group("/api/v1/me/workflows", auth)
	wfs.GET("/:id/runs", h.UserListRuns)
	return r
}

func runScopeRequest(t *testing.T, r *gin.Engine, method, path, user string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, path, nil)
	require.NoError(t, err)
	req.Header.Set("X-Test-User", user)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

// runScopeStore: alice owns wf-alice (run-alice); org-1 owns wf-org
// (run-org); run-orphan's workflow no longer exists. All runs are queued.
func runScopeStore() *mockWorkflowStore {
	m := newMockWorkflowStore()
	m.workflows["wf-alice"] = &wf.WorkflowRow{ID: "wf-alice", OwnerType: types.WorkflowOwnerUser, OwnerID: "alice"}
	m.workflows["wf-org"] = &wf.WorkflowRow{ID: "wf-org", OwnerType: types.WorkflowOwnerOrg, OwnerID: "org-1"}
	m.runs["run-alice"] = &wf.WorkflowRunRow{ID: "run-alice", WorkflowID: "wf-alice", Status: types.RunStatusRunning}
	m.runs["run-org"] = &wf.WorkflowRunRow{ID: "run-org", WorkflowID: "wf-org", Status: types.RunStatusQueued}
	m.runs["run-orphan"] = &wf.WorkflowRunRow{ID: "run-orphan", WorkflowID: "wf-gone", Status: types.RunStatusQueued}
	return m
}

func TestRunScope_CancelForeignRun_404AndUntouched(t *testing.T) {
	store := runScopeStore()
	r := setupRunScopeRouter(t, store, &fakeRunOrgAdmins{})

	code, foreignBody := runScopeRequest(t, r, "POST", "/api/v1/me/runs/run-alice/cancel", "mallory")
	assert.Equal(t, http.StatusNotFound, code, "a foreign run must answer 404")
	_, ok := store.statuses["run-alice"]
	assert.False(t, ok, "a refused cancel must not write the run's status")

	// Existence hiding: the foreign answer is byte-identical to the
	// answer for a run id that does not exist.
	store.getRunErr = wf.ErrNotFound
	code, missingBody := runScopeRequest(t, r, "POST", "/api/v1/me/runs/no-such-run/cancel", "mallory")
	assert.Equal(t, http.StatusNotFound, code)
	assert.Equal(t, missingBody, foreignBody, "foreign and nonexistent runs must be indistinguishable")
	store.getRunErr = nil

	code, body := runScopeRequest(t, r, "POST", "/api/v1/me/runs/run-alice/cancel", "alice")
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, types.RunStatusCanceled, store.statuses["run-alice"], "the owner's cancel lands")
}

func TestRunScope_ReadsOfForeignRun_404(t *testing.T) {
	store := runScopeStore()
	r := setupRunScopeRouter(t, store, &fakeRunOrgAdmins{})

	for _, path := range []string{"/api/v1/me/runs/run-alice", "/api/v1/me/runs/run-alice/nodes"} {
		code, body := runScopeRequest(t, r, "GET", path, "mallory")
		assert.Equal(t, http.StatusNotFound, code, "%s for a foreign caller: %s", path, body)
		assert.NotContains(t, body, "wf-alice", "a refused read must not leak the run")

		code, body = runScopeRequest(t, r, "GET", path, "alice")
		assert.Equal(t, http.StatusOK, code, "%s for the owner: %s", path, body)
	}

	// The per-workflow run list is owner-scoped the same way: naming a
	// foreign workflow id must not list its runs.
	code, body := runScopeRequest(t, r, "GET", "/api/v1/me/workflows/wf-alice/runs", "mallory")
	assert.Equal(t, http.StatusNotFound, code, body)
	code, body = runScopeRequest(t, r, "GET", "/api/v1/me/workflows/wf-alice/runs", "alice")
	assert.Equal(t, http.StatusOK, code, body)
}

func TestRunScope_OrgOwnedRun_AdminsOnly(t *testing.T) {
	admins := &fakeRunOrgAdmins{admins: map[string]map[string]bool{"org-1": {"olga": true, "mike": false}}}

	t.Run("non-admin and outsider: 404, run untouched", func(t *testing.T) {
		store := runScopeStore()
		r := setupRunScopeRouter(t, store, admins)
		for _, u := range []string{"mike", "mallory"} {
			code, body := runScopeRequest(t, r, "POST", "/api/v1/me/runs/run-org/cancel", u)
			assert.Equal(t, http.StatusNotFound, code, "%s: %s", u, body)
			code, _ = runScopeRequest(t, r, "GET", "/api/v1/me/runs/run-org", u)
			assert.Equal(t, http.StatusNotFound, code, u)
		}
		assert.Empty(t, store.statuses)
	})

	t.Run("org admin: allowed", func(t *testing.T) {
		store := runScopeStore()
		r := setupRunScopeRouter(t, store, admins)
		code, body := runScopeRequest(t, r, "POST", "/api/v1/me/runs/run-org/cancel", "olga")
		require.Equal(t, http.StatusOK, code, body)
		assert.Equal(t, types.RunStatusCanceled, store.statuses["run-org"])
	})

	t.Run("no org checker wired: fails closed", func(t *testing.T) {
		store := runScopeStore()
		r := setupRunScopeRouter(t, store, nil)
		code, _ := runScopeRequest(t, r, "POST", "/api/v1/me/runs/run-org/cancel", "olga")
		assert.Equal(t, http.StatusNotFound, code)
		assert.Empty(t, store.statuses)
	})

	t.Run("org check errors: 500, run untouched", func(t *testing.T) {
		store := runScopeStore()
		r := setupRunScopeRouter(t, store, &fakeRunOrgAdmins{err: errors.New("db down")})
		code, _ := runScopeRequest(t, r, "POST", "/api/v1/me/runs/run-org/cancel", "olga")
		assert.Equal(t, http.StatusInternalServerError, code)
		assert.Empty(t, store.statuses)
	})
}

func TestRunScope_OrphanRunAndAnonymous_404(t *testing.T) {
	store := runScopeStore()
	r := setupRunScopeRouter(t, store, &fakeRunOrgAdmins{})

	code, _ := runScopeRequest(t, r, "POST", "/api/v1/me/runs/run-orphan/cancel", "alice")
	assert.Equal(t, http.StatusNotFound, code, "a run whose workflow is gone has no owner to admit")
	code, _ = runScopeRequest(t, r, "POST", "/api/v1/me/runs/run-alice/cancel", "")
	assert.Equal(t, http.StatusNotFound, code, "no caller identity admits nothing")
	assert.Empty(t, store.statuses)
}
