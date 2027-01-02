// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// Authz matrix finding (coverage S5, PR #2644): the automation bodies
// that name a workspace — trigger workspaceId (create + update),
// workflow targetWorkspaceId (create + update) and the manual run's
// workspaceId override — were checked for EXISTENCE only, and nothing
// on the fire path refused a foreign target, so a stored row executed in
// someone else's pod. The write surfaces now run the shared predicate
// (apiwf.AuthorizeWorkspaceTarget, the same function the scheduler and
// reconciler run before executing) and answer a foreign target with
// the byte-identical 404 a missing one gets.

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/types"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

const routineBody = `"sourceType":"cron","sourceConfig":{"expr":"5 * * * *"},"prompt":"p"`

func TestTriggerCreate_WorkspaceIDForeignTarget_404(t *testing.T) {
	r, store := newRESTTriggerRouter(t, crossWSAuthorizer()) // userID = user-7

	w := doREST(t, r, "POST", "/api/v1/me/triggers", `{"name":"ghost",`+routineBody+`,"workspaceId":"ws-ghost"}`)
	require.Equal(t, http.StatusNotFound, w.Code, "body: %s", w.Body.String())
	ghost := w.Body.String()

	w = doREST(t, r, "POST", "/api/v1/me/triggers", `{"name":"evil",`+routineBody+`,"workspaceId":"ws-evil"}`)
	require.Equal(t, http.StatusNotFound, w.Code, "foreign workspaceId must be refused at create: %s", w.Body.String())
	assert.Equal(t, ghost, w.Body.String(), "foreign and missing targets must be indistinguishable")
	assert.Empty(t, store.triggers, "refusals persist nothing")

	w = doREST(t, r, "POST", "/api/v1/me/triggers", `{"name":"own",`+routineBody+`,"workspaceId":"ws-2"}`)
	require.Equal(t, http.StatusCreated, w.Code, "owned workspaceId still creates: %s", w.Body.String())
	assert.Len(t, store.triggers, 1)
}

func TestTriggerUpdate_WorkspaceIDForeignTarget_404(t *testing.T) {
	r, store := newRESTTriggerRouter(t, crossWSAuthorizer())

	w := doREST(t, r, "POST", "/api/v1/me/triggers", `{"name":"own",`+routineBody+`,"workspaceId":"ws-1"}`)
	require.Equal(t, http.StatusCreated, w.Code, "body: %s", w.Body.String())
	var created struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	require.NotEmpty(t, created.ID)

	w = doREST(t, r, "PUT", "/api/v1/me/triggers/"+created.ID, `{"workspaceId":"ws-evil"}`)
	require.Equal(t, http.StatusNotFound, w.Code, "foreign workspaceId patch must be refused: %s", w.Body.String())
	assert.Contains(t, w.Body.String(), "target workspace not found")
	require.NotNil(t, store.triggers[created.ID].WorkspaceID)
	assert.Equal(t, "ws-1", *store.triggers[created.ID].WorkspaceID, "the stored target is untouched")

	w = doREST(t, r, "PUT", "/api/v1/me/triggers/"+created.ID, `{"workspaceId":"ws-2"}`)
	require.Equal(t, http.StatusOK, w.Code, "owned retarget still updates: %s", w.Body.String())
	assert.Equal(t, "ws-2", *store.triggers[created.ID].WorkspaceID)
}

// Org-owned automations run in their org's workspaces: a target outside
// the owning org is refused even when the acting user owns it (the
// fire-time backstop would refuse it anyway — write and fire agree).
func TestTriggerOrg_WorkspaceIDOutsideOrg_404(t *testing.T) {
	r, store := newOrgTriggerRouter(t, crossWSAuthorizer()) // acting user-7, org-42

	w := doREST(t, r, "POST", "/api/v1/orgs/org-42/triggers", `{"name":"personal",`+routineBody+`,"workspaceId":"ws-2"}`)
	assert.Equal(t, http.StatusNotFound, w.Code, "personal workspace is outside the org: %s", w.Body.String())
	w = doREST(t, r, "POST", "/api/v1/orgs/org-42/triggers", `{"name":"org-ws",`+routineBody+`,"workspaceId":"ws-orgown"}`)
	assert.Equal(t, http.StatusCreated, w.Code, "org-attributed workspace passes: %s", w.Body.String())
	assert.Len(t, store.triggers, 1)
}

func newTargetAuthzWorkflowRouter(t *testing.T, store *mockWorkflowStore) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	h := NewUserWorkflowsHandler(store, &mockQuotaChecker{values: map[string]int{}})
	h.SetWorkspaceOwnershipAuthorizer(crossWSAuthorizer())
	r := gin.New()
	g := r.Group("/api/v1/me/workflows")
	g.Use(func(c *gin.Context) { c.Set("userID", "user-7"); c.Next() })
	g.POST("", h.UserCreate)
	g.PUT("/:id", h.UserUpdate)
	g.POST("/:id/runs", h.UserRunWorkflow)
	return r
}

const wfSpecYAML = `{"nodes":[{"id":"n","type":"script","data":{"language":"python","handler":"def handler(input): return {}"}}],"edges":[]}`

func TestWorkflowCreate_TargetWorkspaceForeign_404(t *testing.T) {
	store := newMockWorkflowStore()
	r := newTargetAuthzWorkflowRouter(t, store)

	w := doWFRequest(t, r, "POST", "/api/v1/me/workflows", map[string]any{"name": "ghost", "specYaml": wfSpecYAML, "targetWorkspaceId": "ws-ghost"})
	require.Equal(t, http.StatusNotFound, w.Code, "body: %s", w.Body.String())
	ghost := w.Body.String()

	w = doWFRequest(t, r, "POST", "/api/v1/me/workflows", map[string]any{"name": "evil", "specYaml": wfSpecYAML, "targetWorkspaceId": "ws-evil"})
	require.Equal(t, http.StatusNotFound, w.Code, "foreign targetWorkspaceId must be refused at create: %s", w.Body.String())
	assert.Equal(t, ghost, w.Body.String(), "foreign and missing targets must be indistinguishable")
	assert.Nil(t, store.lastCreated, "refusals persist nothing")

	w = doWFRequest(t, r, "POST", "/api/v1/me/workflows", map[string]any{"name": "own", "specYaml": wfSpecYAML, "targetWorkspaceId": "ws-2"})
	require.Equal(t, http.StatusCreated, w.Code, "owned target still creates: %s", w.Body.String())
}

func TestWorkflowUpdate_TargetWorkspaceForeign_404(t *testing.T) {
	store := newMockWorkflowStore()
	own := "ws-1"
	store.workflows["wf-1"] = &wf.WorkflowRow{ID: "wf-1", OwnerType: types.WorkflowOwnerUser, OwnerID: "user-7", Name: "w", TargetWorkspaceID: &own}
	r := newTargetAuthzWorkflowRouter(t, store)

	w := doWFRequest(t, r, "PUT", "/api/v1/me/workflows/wf-1", map[string]any{"targetWorkspaceId": "ws-evil"})
	require.Equal(t, http.StatusNotFound, w.Code, "foreign targetWorkspaceId patch must be refused: %s", w.Body.String())
	assert.Contains(t, w.Body.String(), "target workspace not found")
	assert.Equal(t, "ws-1", *store.workflows["wf-1"].TargetWorkspaceID, "stored target untouched")
}

func TestWorkflowRun_WorkspaceOverrideForeign_404(t *testing.T) {
	store := newMockWorkflowStore()
	own := "ws-1"
	store.workflows["wf-1"] = &wf.WorkflowRow{ID: "wf-1", OwnerType: types.WorkflowOwnerUser, OwnerID: "user-7", Name: "w", TargetWorkspaceID: &own}
	r := newTargetAuthzWorkflowRouter(t, store)

	w := doWFRequest(t, r, "POST", "/api/v1/me/workflows/wf-1/runs", map[string]any{"input": map[string]any{}, "workspaceId": "ws-evil"})
	require.Equal(t, http.StatusNotFound, w.Code, "a foreign run override must be refused: %s", w.Body.String())
	assert.Contains(t, w.Body.String(), "target workspace not found")
	assert.Nil(t, store.lastRun, "no run is queued into the foreign workspace")

	w = doWFRequest(t, r, "POST", "/api/v1/me/workflows/wf-1/runs", map[string]any{"input": map[string]any{}, "workspaceId": "ws-2"})
	require.Equal(t, http.StatusAccepted, w.Code, "owned override still runs: %s", w.Body.String())
	require.NotNil(t, store.lastRun)
	assert.Equal(t, "ws-2", store.lastRun.WorkspaceID)
}
