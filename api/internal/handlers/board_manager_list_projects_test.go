// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// board_manager_list_projects_test.go — #2309's pod-automation seam pins
// (design 0078 §2, story tsk-gilded-yacht-hauls): the board_list_projects
// GET twin — GET /internal/v1/automation/board/projects?scope=<scope>.
//
// Red-first per Rule 0: written BEFORE the route/handler land — the pins
// go RED against the seam router (404s until the route exists), then
// green after. Coverage map (charter pins → tests):
//   - the default (workspace) arm rides when scope is ABSENT, the row
//     set renders (incl. the provenance fields the shared DTO carries):
//     TestBoardManagerListProjects_DefaultScopeWorkspace
//   - scope=user rides the SA-resolved OWNER as the actor (never a
//     client-supplied user id — the #2258-adjacent seam discipline):
//     TestBoardManagerListProjects_UserScope_SAOwnerActor
//   - scope is a closed enum — anything else 400s with the engine's
//     GuardInput refusal (the BoardManagerListTasks stage/failed
//     validation pattern, board_automation_manager.go:710-748):
//     TestBoardManagerListProjects_ScopeValidation400

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

func TestBoardManagerListProjects_DefaultScopeWorkspace(t *testing.T) {
	mgr := newFakeBoardManager()
	mgr.scopeProjects = []board.Project{
		{ID: "p1", ShortID: "prj-aaaa1111", UserID: "user-7", Name: "alpha",
			TargetWorkspaceID: "ws-1", WorkerSlots: 2, Tags: []string{},
			TargetWorkspaceName: "ws-alpha", Status: board.ProjectActive},
		{ID: "p2", ShortID: "prj-bbbb2222", UserID: "user-7", Name: "beta",
			TargetWorkspaceID: "ws-1", WorkerSlots: 1, Tags: []string{},
			TargetWorkspaceName: "ws-alpha", TargetWorkspaceOrphaned: true, Status: board.ProjectActive},
	}
	r := newBoardAutomationRouterWithManager(t, newFakeBoardService(), mgr)

	// No scope param: the DEFAULT arm (workspace) serves.
	w := doBoard(t, r, http.MethodGet, "/internal/v1/automation/board/projects?workspaceID=ws-1&sessionId=ses-1", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var resp struct {
		Projects []board.Project `json:"projects"`
		Count    int             `json:"count"`
		Scope    string          `json:"scope"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Projects, 2)
	assert.Equal(t, 2, resp.Count)
	assert.Equal(t, "workspace", resp.Scope, "an absent scope rides the default (workspace) arm")
	assert.Equal(t, "workspace", mgr.lastScopeScope, "the default arm is the engine's workspace arm")

	// The shared DTO's provenance fields render on the wire: the name on
	// every row, the orphan marker only when true (omitempty).
	raw, err := json.Marshal(resp.Projects)
	require.NoError(t, err)
	var keys []map[string]any
	require.NoError(t, json.Unmarshal(raw, &keys))
	for _, row := range keys {
		assert.Contains(t, row, "target_workspace_name", "the provenance name renders on the agent seam")
	}
	assert.Equal(t, true, keys[1]["target_workspace_orphaned"], "the orphan marker renders when true")
	assert.NotContains(t, keys[0], "target_workspace_orphaned", "a false orphan marker stays omitted")
}

func TestBoardManagerListProjects_UserScope_SAOwnerActor(t *testing.T) {
	mgr := newFakeBoardManager()
	mgr.scopeProjects = []board.Project{
		{ID: "p1", ShortID: "prj-aaaa1111", UserID: "user-7", Name: "alpha",
			TargetWorkspaceID: "ws-1", WorkerSlots: 2, Tags: []string{},
			TargetWorkspaceName: "ws-alpha", Status: board.ProjectActive},
	}
	r := newBoardAutomationRouterWithManager(t, newFakeBoardService(), mgr)

	w := doBoard(t, r, http.MethodGet, "/internal/v1/automation/board/projects?workspaceID=ws-1&sessionId=ses-1&scope=user", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var resp struct {
		Scope string `json:"scope"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "user", resp.Scope)
	assert.Equal(t, "user", mgr.lastScopeScope)

	// The actor is the SA-RESOLVED owner (TokenReview → workspace row →
	// owner: ws-1 → user-7 in the fixture) — never a client-supplied
	// argument (the no-cross-user-leak seam, PIN 3's wire half).
	assert.Equal(t, "user-7", mgr.lastScopeActor.UserID, "the actor's user id is the SA-resolved owner")
	assert.Equal(t, "ws-1", mgr.lastScopeActor.WorkspaceID, "the actor carries the pod's resolved workspace")
	assert.Equal(t, board.SurfaceAgentManager, mgr.lastScopeActor.Surface, "the manager surface stamps the actor")
}

func TestBoardManagerListProjects_ScopeValidation400(t *testing.T) {
	r := newBoardAutomationRouterWithManager(t, newFakeBoardService(), newFakeBoardManager())

	// A foreign scope value refuses loudly (400 + GuardInput) — the
	// BoardManagerListTasks stage/failed validation pattern.
	w := doBoard(t, r, http.MethodGet, "/internal/v1/automation/board/projects?workspaceID=ws-1&scope=bogus", "")
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	var resp struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, board.GuardInput, resp.Code)
	assert.Contains(t, resp.Error, "scope must be workspace or user")
}
