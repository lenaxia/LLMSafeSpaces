// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// board_model_patch_test.go — the #2343 born-red pins (unit tier): the
// manager PATCH surface is the LIVE MCP delegation's binding — the
// agentd's update-epic/update-story dispatch forwards its REST body
// verbatim onto BoardUpdateEpic/BoardUpdateTask (the delegated-wire pin
// in cmd/workspace-agentd asserts that half), and THIS handler's
// binding is where the wire's keys become board.EpicInput/TaskInput.
//
// The live defect (v0.44.45 fleet, issue #2343): the manager PATCH
// binding structs carry NO model field — Go's JSON decode silently
// ignores the wire's {"model": ...} key, EpicInput.Model lands nil, the
// service's design-0077 §2.4 tri-state arm never fires, and the row's
// model never persists (the resolution keeps serving the project tier;
// the resolvedModel source stays "project"). The owner-surface binding
// (boardEpicRequest/boardTaskRequest) already carries the field — the
// gap is exactly the manager PATCH arm the agentd speaks.
//
// RED on main; GREEN with the binding correction. The resolution-flip
// and absent-field SURVIVAL arms ride the real engine at the
// integration tier (board_model_patch_integration_test.go — PG-backed).

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBoardAutomation_ModelPatchBindsToEngine — the delegation-shaped
// dispatch's binding half: a manager PATCH whose body is exactly the
// agentd's {model}-only wire shape must hand the engine a NON-nil model
// override, verbatim. The wire pin (agentd side) asserts the body
// carries the key; this pin asserts the key survives the binding.
func TestBoardAutomation_ModelPatchBindsToEngine(t *testing.T) {
	t.Run("epic model binds verbatim", func(t *testing.T) {
		mgr := newFakeBoardManager()
		r := newBoardAutomationRouterWithManager(t, newFakeBoardService(), mgr)
		w := doBoard(t, r, http.MethodPatch, "/internal/v1/automation/board/epics/epc-bbbb2222",
			`{"workspaceID":"ws-1","sessionId":"ses_author1","model":"thekaocloud/glm-5.3"}`)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.NotNil(t, mgr.lastEpicInput)
		require.NotNil(t, mgr.lastEpicInput.Model,
			"the manager PATCH binding must bind the wire's model key — a nil here is the #2343 live drop (the tri-state arm never fires, the resolution keeps the project tier)")
		assert.Equal(t, "thekaocloud/glm-5.3", *mgr.lastEpicInput.Model)
	})
	t.Run("story model binds verbatim", func(t *testing.T) {
		mgr := newFakeBoardManager()
		r := newBoardAutomationRouterWithManager(t, newFakeBoardService(), mgr)
		w := doBoard(t, r, http.MethodPatch, "/internal/v1/automation/board/tasks/tsk-cccc3333",
			`{"workspaceID":"ws-1","sessionId":"ses_author1","model":"thekaocloud/glm-5.3-flash"}`)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.NotNil(t, mgr.lastTaskInput)
		require.NotNil(t, mgr.lastTaskInput.Model,
			"the story PATCH binding must bind the wire's model key — the story-level override is the chain's first winner (design 0077 §3)")
		assert.Equal(t, "thekaocloud/glm-5.3-flash", *mgr.lastTaskInput.Model)
	})
	t.Run("create twins bind model verbatim", func(t *testing.T) {
		// Review round 0 (test-integrity): the create arms carried the
		// SAME local-struct gap as the PATCH arms — the schema admits
		// model on board_create_epic/board_create_story, so a
		// create-with-model must bind too, or the drop class survives on
		// the create verbs.
		mgr := newFakeBoardManager()
		r := newBoardAutomationRouterWithManager(t, newFakeBoardService(), mgr)
		w := doBoard(t, r, http.MethodPost, "/internal/v1/automation/board/projects/prj-aaaa1111/epics",
			`{"workspaceID":"ws-1","sessionId":"ses_author1","title":"E1","outcome":"o","model":"thekaocloud/glm-5.3"}`)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		require.NotNil(t, mgr.lastEpicInput)
		require.NotNil(t, mgr.lastEpicInput.Model, "the create-epic binding must bind the wire's model key (the same silent-drop class as the PATCH arm)")
		assert.Equal(t, "thekaocloud/glm-5.3", *mgr.lastEpicInput.Model)

		mgr2 := newFakeBoardManager()
		r2 := newBoardAutomationRouterWithManager(t, newFakeBoardService(), mgr2)
		w2 := doBoard(t, r2, http.MethodPost, "/internal/v1/automation/board/epics/epc-bbbb2222/tasks",
			`{"workspaceID":"ws-1","sessionId":"ses_author1","title":"S1","description":"d","model":"thekaocloud/glm-5.3-flash"}`)
		require.Equal(t, http.StatusCreated, w2.Code, w2.Body.String())
		require.NotNil(t, mgr2.lastTaskInput)
		require.NotNil(t, mgr2.lastTaskInput.Model, "the create-story binding must bind the wire's model key")
		assert.Equal(t, "thekaocloud/glm-5.3-flash", *mgr2.lastTaskInput.Model)
	})
	t.Run("model-only patch binds nothing else", func(t *testing.T) {
		// The {model}-only patch is the live repro shape: the binding
		// must NOT synthesize payload from absent keys (the SQL-side
		// keeps ride the empty binds — the #2343 outcome-clearing fix).
		mgr := newFakeBoardManager()
		r := newBoardAutomationRouterWithManager(t, newFakeBoardService(), mgr)
		w := doBoard(t, r, http.MethodPatch, "/internal/v1/automation/board/epics/epc-bbbb2222",
			`{"workspaceID":"ws-1","sessionId":"ses_author1","model":"thekaocloud/glm-5.3"}`)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.NotNil(t, mgr.lastEpicInput)
		assert.Empty(t, mgr.lastEpicInput.Outcome, "absent outcome binds empty — the engine's patch-safe keep rides it (never a synthesized replace)")
		assert.Nil(t, mgr.lastEpicInput.Tags, "absent tags bind nil — the engine's patch-safe keep rides them")
		assert.Empty(t, mgr.lastEpicInput.Title, "absent title binds empty — the engine's stored-value fallback rides it")
	})
}
