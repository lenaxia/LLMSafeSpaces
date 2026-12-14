// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// board_adopt_rest_test.go — the adoption surfaces' seam pins (design
// 0078 §4, issue #2309): the owner surface (POST /api/v1/me/projects/
// :id/adopt — the destination rides the wire, no ambient workspace) and
// the pod seam (POST /internal/v1/automation/board/projects/:id/adopt —
// the destination STAMPED from the resolved pod identity, never
// client-supplied). Guard outcomes render through the shared
// renderBoardError; the parity matrix sees identical classes.

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// TestBoardAdopt_RESTOwnerSurface: the /me route passes the destination
// from the body (both spellings), 400s a missing destination, and
// renders the guard classes through renderBoardError.
func TestBoardAdopt_RESTOwnerSurface(t *testing.T) {
	svc := newFakeBoardManager()
	r := newBoardRESTRouter(t, svc)

	// Happy path — the camelCase spelling the /me family speaks.
	w := doBoardREST(t, r, http.MethodPost, "/api/v1/me/projects/prj-aaaa1111/adopt",
		`{"targetWorkspaceId":"ws-dest-1","requestId":"req-1"}`)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 1, svc.calls["adopt_project"])
	assert.Equal(t, "ws-dest-1", svc.lastAdoptDest, "the destination rides the body on the owner surface")
	assert.Equal(t, "req-1", svc.lastRequestID)
	assert.Equal(t, "prj-aaaa1111", svc.lastAdoptProjectID)
	assert.Equal(t, board.SurfaceREST, svc.lastActor.Surface)
	assert.Equal(t, "user-1", svc.lastActor.UserID, "the JWT subject is the actor (never a wire argument)")

	// The design's snake_case spelling (design 0078 §4) — accepted alias.
	svc2 := newFakeBoardManager()
	r2 := newBoardRESTRouter(t, svc2)
	w = doBoardREST(t, r2, http.MethodPost, "/api/v1/me/projects/prj-aaaa1111/adopt",
		`{"target_workspace_id":"ws-dest-2","request_id":"req-2"}`)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "ws-dest-2", svc2.lastAdoptDest)
	assert.Equal(t, "req-2", svc2.lastRequestID)

	// Missing destination: 400 (required — the owner surface has no
	// ambient workspace to stamp).
	svc3 := newFakeBoardManager()
	r3 := newBoardRESTRouter(t, svc3)
	w = doBoardREST(t, r3, http.MethodPost, "/api/v1/me/projects/prj-aaaa1111/adopt", `{}`)
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Equal(t, 0, svc3.calls["adopt_project"])

	// Empty body: the same required-destination 400.
	w = doBoardREST(t, r3, http.MethodPost, "/api/v1/me/projects/prj-aaaa1111/adopt", ``)
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// Malformed JSON: 400 (the StartTask r1-4 discipline — only
	// malformed JSON is a 400 among body failures).
	w = doBoardREST(t, r3, http.MethodPost, "/api/v1/me/projects/prj-aaaa1111/adopt", `{"targetWorkspaceId":`)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// Live-source refusal (GuardWorkspaceBinding): 403, code carried.
	svc4 := newFakeBoardManager()
	svc4.errFor["adopt_project"] = &board.GuardError{Code: board.GuardWorkspaceBinding,
		Detail: "the source workspace still exists — live projects are not adoptable; adoption is for orphans whose source workspace is deleted (ruling #1747 amended 2026-12-13, issue #2309)"}
	r4 := newBoardRESTRouter(t, svc4)
	w = doBoardREST(t, r4, http.MethodPost, "/api/v1/me/projects/prj-aaaa1111/adopt",
		`{"targetWorkspaceId":"ws-dest-1"}`)
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "workspace_binding")
	assert.Contains(t, w.Body.String(), "ruling #1747 amended 2026-12-13")

	// A live claim refuses: 409 (GuardClaimLive, the default class).
	svc5 := newFakeBoardManager()
	svc5.errFor["adopt_project"] = &board.GuardError{Code: board.GuardClaimLive, Detail: "claims in flight on the project: tsk-aaaa1111"}
	r5 := newBoardRESTRouter(t, svc5)
	w = doBoardREST(t, r5, http.MethodPost, "/api/v1/me/projects/prj-aaaa1111/adopt",
		`{"targetWorkspaceId":"ws-dest-1"}`)
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "claim_live")

	// Foreign project: the plain 404 (the resolve perimeter), no
	// suggestions across the boundary.
	svc6 := newFakeBoardManager()
	svc6.errFor["adopt_project"] = &board.NotFoundError{Item: "project", Identifier: "prj-zzzz9999"}
	r6 := newBoardRESTRouter(t, svc6)
	w = doBoardREST(t, r6, http.MethodPost, "/api/v1/me/projects/prj-zzzz9999/adopt",
		`{"targetWorkspaceId":"ws-dest-1"}`)
	assert.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	// Replayed request_id: 200-with-original (the DuplicateError class).
	svc7 := newFakeBoardManager()
	svc7.errFor["adopt_project"] = &board.DuplicateError{EventID: "req-1", Action: "adopt_project",
		Result: map[string]any{"id": "p1", "from_workspace_id": "ws-old", "to_workspace_id": "ws-dest-1", "cleared_claims": float64(0)}}
	r7 := newBoardRESTRouter(t, svc7)
	w = doBoardREST(t, r7, http.MethodPost, "/api/v1/me/projects/prj-aaaa1111/adopt",
		`{"targetWorkspaceId":"ws-dest-1","requestId":"req-1"}`)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "from_workspace_id", "the original outcome renders, never an error")
}

// TestBoardAdopt_AutomationStampsDestination: the pod seam stamps the
// destination from the resolved pod identity — a caller-supplied
// destination in the body is IGNORED (the BoardCreateProject stamping
// discipline); the actor is the manager-grade SurfaceAgentManager actor
// bound to the pod's workspace.
func TestBoardAdopt_AutomationStampsDestination(t *testing.T) {
	svc := newFakeBoardService()
	mgr := newFakeBoardManager()
	r := newBoardAutomationRouterWithManager(t, svc, mgr)

	// The pod identity resolves to ws-1/owner user-7 (the fixture's SA
	// shape — see the BoardCreateProject pins).
	w := doBoard(t, r, http.MethodPost, "/internal/v1/automation/board/projects/prj-bbbb2222/adopt",
		`{"workspaceID":"ws-1","targetWorkspaceId":"SOMETHING-ELSE","workspaceId2":"ws-9","requestId":"req-pod-1"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 1, mgr.calls["adopt_project"])
	assert.Equal(t, "ws-1", mgr.lastAdoptDest,
		"the destination is STAMPED from the pod identity — the body's spelling is ignored")
	assert.Equal(t, "req-pod-1", mgr.lastRequestID, "the requestId rides verbatim")
	assert.Equal(t, "prj-bbbb2222", mgr.lastAdoptProjectID)
	assert.Equal(t, board.SurfaceAgentManager, mgr.lastActor.Surface)
	assert.Equal(t, "ws-1", mgr.lastActor.WorkspaceID)
	assert.Equal(t, "user-7", mgr.lastActor.UserID, "the SA-resolved owner is the actor")

	// The empty body proceeds (the requestId is optional; no destination
	// exists on this surface to omit).
	mgr2 := newFakeBoardManager()
	r2 := newBoardAutomationRouterWithManager(t, svc, mgr2)
	w = doBoard(t, r2, http.MethodPost, "/internal/v1/automation/board/projects/prj-bbbb2222/adopt", `{"workspaceID":"ws-1"}`)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "ws-1", mgr2.lastAdoptDest)

	// The refusal classes render identically on the pod seam (the
	// parity matrix's one-render promise).
	mgr3 := newFakeBoardManager()
	mgr3.errFor["adopt_project"] = &board.GuardError{Code: board.GuardWorkspaceBinding,
		Detail: "destination must be a live workspace you own"}
	r3 := newBoardAutomationRouterWithManager(t, svc, mgr3)
	w = doBoard(t, r3, http.MethodPost, "/internal/v1/automation/board/projects/prj-bbbb2222/adopt", `{"workspaceID":"ws-1"}`)
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "workspace_binding")
}
