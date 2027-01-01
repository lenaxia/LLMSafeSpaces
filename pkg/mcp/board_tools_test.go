// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package mcp

// board_tools_test.go — the external board.* tool pins (design 0067
// §4.3b, issue #1700). Red-first: landed before the handler
// implementation (the stub handlers fail every allow arm).
//
// Pin families:
//   - REGISTRATION: the exact tool set (18 tools), the declared
//     asymmetries (no heartbeat/throttle/claim tool), and the claim-token
//     refusal (design §4.3b: external actors hold NO claim tokens — no
//     board_* tool schema carries one, and no tool exposes
//     user/org-scope params: R7 user-level, the API key IS the owner).
//   - ALLOW ARMS: each tool's happy path against the mocked client,
//     asserting the exact client call + arguments (route parity with the
//     REST column, whose handlers the client hits).
//   - GUARD PASS-THROUGH: the API's guard rendering (the same REST
//     handlers) surfaces verbatim in the tool error — status class,
//     engine code, suggestions — never re-interpreted.
//   - NON-DISCLOSURE: a foreign row's plain 404 body passes through
//     exactly; the tool adds nothing (no owner identity, no suggestions).
//   - KIND ROUTING: the unified tools (board_get/board_update_item/
//     board_delete) dispatch on the prj-/epc-/tsk- prefix; a bare UUID
//     is refused with the prefix rule; board_update_item rejects fields
//     foreign to the addressed kind (no silent drops).
//   - OR4 ANCHOR: tags ride verbatim — a well-formed pr:N anchor and a
//     MALFORMED one (pr:0, pr:abc) both pass; the tool never parses,
//     validates, or invents anchors (the engine's extraction is
//     conservative; a projection owning validation would violate §4.2).
//   - REQUEST-ID THREADING: the clientMessageID discipline — one
//     request_id per logical operation rides to the REST tier.

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	mcpgoclient "github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// boardToolNames is the exact external surface (design §4.3b + #1832
// item 5's verdict pair + the item-4 timeline read + #1836's bulk
// claim/complete pair): 29 tools.
var boardToolNames = []string{
	"board_list_projects", "board_get", "board_read", "board_health",
	"board_story_events",
	"board_record_verdict", "board_story_verdicts",
	"board_create_project", "board_create_epic", "board_create_story",
	"board_adopt_project", // #1747 amended (design 0078 §4): the one legal retarget path
	"board_update_item", "board_move_stage", "board_start_story",
	"board_start_stories", "board_move_stage_bulk", "board_delete_stories",
	"board_epic_activate", "board_epic_pause", "board_epic_archive", "board_epic_unarchive",
	"board_project_archive", "board_project_unarchive",
	"board_project_pause", "board_project_resume",
	"board_pause_story", "board_resume_story",
	"board_delete", "board_import_plan",
	"board_add_dependency", "board_remove_dependency",
}

// TestBoardTools_Registration: NewServer registers exactly the design's
// external tool set — and NOTHING from the worker column: no
// board_heartbeat, no board_report_throttle, no claim tool of any name
// (claim_next is engine-internal, R9; worker actions live on the agent
// registry only, §4.3c).
func TestBoardTools_Registration(t *testing.T) {
	srv := NewServer(&MockAPIClient{}, 30*time.Second)
	registered := map[string]bool{}
	for name := range srv.ListTools() {
		registered[name] = true
	}
	for _, name := range boardToolNames {
		assert.True(t, registered[name], "tool %s must be registered", name)
	}
	assert.NotContains(t, registered, "board_heartbeat", "worker-only action (§4.3c) — external surface refuses it")
	assert.NotContains(t, registered, "board_report_throttle", "worker-only action (§4.3c) — external surface refuses it")
	for name := range registered {
		if len(name) > 6 && name[:6] == "board_" {
			assert.NotContains(t, name, "claim", "claim_next is engine-internal (R9) — no board_* claim tool exists")
		}
	}
}

// TestBoardTools_PatternDocPointerPins: the 2026-10-30 owner ruling's
// worked story patterns live at the pod-side doc directory materialized
// by the agentd image; the create/plan tool descriptions point at it.
// Drift-pinned (the #1415/0059 class — description text has been lost
// silently before).
func TestBoardTools_PatternDocPointerPins(t *testing.T) {
	for _, d := range []string{boardCreateStoryTool.Description, boardImportPlanTool.Description} {
		assert.Contains(t, d, "/sandbox-runtime/docs/sprint-board-patterns/", "the worked-story-patterns doc pointer must stay")
		assert.Contains(t, d, "grep '^Description:'", "the catalog is grepped, never hand-maintained")
	}
}

// TestBoardTools_ListProjectsScopeAndProvenanceDrift — #2309's EXTERNAL
// surface drift pin (design 0078 §8). The agentd strict-args/dispatch
// tests pin the agent seam's closed scope enum
// (cmd/workspace-agentd's TestBoardListProjects_CatalogShape); this pin
// asserts the EXTERNAL tool's schema from the owner side:
//   - no `scope` property may appear — R7 keeps this surface
//     user-scoped by construction (the API key IS the owner; the closed
//     workspace|user enum is the agent seam's vocabulary, and the
//     generic forbidden-key pin above carries the same refusal for
//     every tool);
//   - the description carries the read-edge provenance contract
//     (target_workspace_name + target_workspace_orphaned) whose loss
//     would strand the orphan state the #2309 flag exists to surface,
//     and the no-leak guarantee;
//   - board_adopt_project's description keeps the #1747 amendment
//     reference (amended 2026-12-13, issue #2309) — the ruling text is
//     the surface's guard vocabulary, not decoration — and its schema
//     stays destination-required (the owner surface has no ambient
//     workspace; contrast the agent seam's stamped destination).
func TestBoardTools_ListProjectsScopeAndProvenanceDrift(t *testing.T) {
	assert.NotContains(t, boardListProjectsTool.Description, "scope=",
		"the external tool documents no scope switcher — R7 user-level (the enum vocabulary is the agent seam's)")
	props, err := json.Marshal(boardListProjectsTool.InputSchema.Properties)
	require.NoError(t, err)
	assert.NotContains(t, string(props), `"scope"`,
		"the external board_list_projects schema must not carry a scope property — the owner surface is user-scoped by construction")
	assert.Contains(t, boardListProjectsTool.Description, "target_workspace_name",
		"the provenance column must stay documented on the owner surface (the orphan state is only recoverable if visible)")
	assert.Contains(t, boardListProjectsTool.Description, "target_workspace_orphaned",
		"the orphan marker must stay documented on the owner surface")
	assert.Contains(t, boardListProjectsTool.Description, "R7",
		"the user-scoped (no-leak) ruling reference must stay")

	assert.Contains(t, boardAdoptProjectTool.Description, "amended 2026-12-13",
		"the #1747 amendment date must stay in the adopt tool's description (design 0078 §11)")
	assert.Contains(t, boardAdoptProjectTool.Description, "issue #2309",
		"the amendment's issue reference must stay in the adopt tool's description")
	assert.Contains(t, boardAdoptProjectTool.Description, "board_update_project refuses workspace retargeting",
		"the retarget closure (the amendment's C1 leg) must stay stated on the adopt tool")
	adoptRequired, err := json.Marshal(boardAdoptProjectTool.InputSchema.Required)
	require.NoError(t, err)
	assert.Contains(t, string(adoptRequired), "target_workspace_id",
		"the destination is REQUIRED on the owner surface — it has no ambient workspace (contrast the agent seam's stamped destination)")
	assert.Contains(t, string(adoptRequired), "project_id",
		"the adopted project is REQUIRED on the owner surface")
}

// TestBoardTools_NoClaimTokenParams: the design withholds claim tokens
// from external actors (§4.3b — "no claim/heartbeat here"; §4.7: "no
// owner surface delivers these"). No board_* tool schema may carry a
// claim-token parameter, and none may carry user/org scoping params
// (R7: the API key IS the owner; no scope switcher exists).
func TestBoardTools_NoClaimTokenParams(t *testing.T) {
	forbidden := []string{"claim_token", "claimToken", "claim_id", "user_id", "userId", "org_id", "owner_id", "scope"}
	srv := NewServer(&MockAPIClient{}, 30*time.Second)
	for name, tool := range srv.ListTools() {
		if len(name) < 6 || name[:6] != "board_" {
			continue
		}
		b, err := json.Marshal(tool.Tool.InputSchema.Properties)
		require.NoError(t, err)
		for _, f := range forbidden {
			assert.NotContains(t, string(b), f, "tool %s schema must not carry %q (external actors hold no claim tokens; R7 user-level)", name, f)
		}
	}
}

// boardToolCase is one allow arm: name is the subtest label, tool the
// dispatch name.
type boardToolCase struct {
	name string
	tool string
	args map[string]any
	mock func(m *MockAPIClient)
}

// boardAllowCases: one allow arm per tool — the exact client call with
// the exact arguments (route parity: these client methods hit the REST
// routes the parity matrix's REST column pins).
func boardAllowCases() []boardToolCase {
	return []boardToolCase{
		{
			name: "board_list_projects", tool: "board_list_projects",
			args: map[string]any{},
			mock: func(m *MockAPIClient) {
				m.On("BoardListProjects", mock.Anything).Return(`{"projects":[]}`, nil)
			},
		},
		{
			name: "board_get_project", tool: "board_get", args: map[string]any{"item_id": "prj-aaaa1111"},
			mock: func(m *MockAPIClient) {
				m.On("BoardGetProject", mock.Anything, "prj-aaaa1111").Return(`{"short_id":"prj-aaaa1111"}`, nil)
			},
		},
		{
			name: "board_get_epic", tool: "board_get", args: map[string]any{"item_id": "epc-bbbb2222"},
			mock: func(m *MockAPIClient) {
				m.On("BoardGetEpic", mock.Anything, "epc-bbbb2222").Return(`{"short_id":"epc-bbbb2222"}`, nil)
			},
		},
		{
			name: "board_get_task", tool: "board_get", args: map[string]any{"item_id": "tsk-cccc3333"},
			mock: func(m *MockAPIClient) {
				m.On("BoardGetStory", mock.Anything, "tsk-cccc3333").Return(`{"short_id":"tsk-cccc3333"}`, nil)
			},
		},
		{
			name: "board_story_events", tool: "board_story_events", args: map[string]any{"task_id": "tsk-cccc3333", "limit": 10},
			mock: func(m *MockAPIClient) {
				m.On("BoardStoryEvents", mock.Anything, "tsk-cccc3333", 10).Return(`{"events":[]}`, nil)
			},
		},
		{
			name: "board_read", tool: "board_read", args: map[string]any{"project_id": "prj-aaaa1111", "stage": "backlog"},
			mock: func(m *MockAPIClient) {
				m.On("BoardListTasks", mock.Anything, "prj-aaaa1111", "backlog", "").Return(`{"tasks":[]}`, nil)
			},
		},
		{
			name: "board_record_verdict", tool: "board_record_verdict",
			args: map[string]any{"task_id": "tsk-cccc3333", "verdict": "fail", "reviewer": "rev",
				"findings": []map[string]any{{"severity": "blocker", "pointer": "c1"}}},
			mock: func(m *MockAPIClient) {
				m.On("BoardRecordVerdict", mock.Anything, "tsk-cccc3333",
					BoardVerdictBody{Verdict: "fail", Reviewer: "rev",
						Findings:  []BoardVerdictFinding{{Severity: "blocker", Pointer: "c1"}},
						RequestID: ""}).Return(`{"verdict":{"applied":true}}`, nil)
			},
		},
		{
			name: "board_record_wrapup_verdict_pass", tool: "board_record_wrapup_verdict",
			args: map[string]any{"story_id": "tsk-cccc3333", "verdict": "pass",
				"report_url": "https://ev.test/wrapup", "reviewer": "wrapup-reviewer",
				"request_id": "rq-wrap-1"},
			mock: func(m *MockAPIClient) {
				m.On("BoardRecordWrapUpVerdict", mock.Anything, "tsk-cccc3333",
					BoardWrapUpVerdictBody{Verdict: "pass", ReportURL: "https://ev.test/wrapup",
						Reviewer: "wrapup-reviewer", RequestID: "rq-wrap-1"}).
					Return(`{"task":{"stage":"done"},"epic":{"status":"completed"}}`, nil)
			},
		},
		{
			name: "board_record_wrapup_verdict_gaps", tool: "board_record_wrapup_verdict",
			args: map[string]any{"story_id": "tsk-cccc3333", "verdict": "gaps",
				"report_url": "https://ev.test/wrapup", "reviewer": "wrapup-reviewer",
				"gap_refs": toAnySlice([]string{"tsk-gaaa4444", "tsk-gbbb5555"}), "notes": "two seams"},
			mock: func(m *MockAPIClient) {
				m.On("BoardRecordWrapUpVerdict", mock.Anything, "tsk-cccc3333",
					BoardWrapUpVerdictBody{Verdict: "gaps", ReportURL: "https://ev.test/wrapup",
						GapRefs: []string{"tsk-gaaa4444", "tsk-gbbb5555"}, Notes: "two seams",
						Reviewer: "wrapup-reviewer"}).
					Return(`{"task":{"stage":"done"},"epic":{"status":"active"}}`, nil)
			},
		},
		{
			name: "board_ack_epic_wrapup", tool: "board_ack_epic_wrapup",
			args: map[string]any{"epic_id": "epc-bbbb2222", "request_id": "rq-ack-1"},
			mock: func(m *MockAPIClient) {
				m.On("BoardAckEpicWrapUp", mock.Anything, "epc-bbbb2222", "rq-ack-1").
					Return(`{"epic":{"status":"active"}}`, nil)
			},
		},
		{
			name: "board_story_verdicts", tool: "board_story_verdicts", args: map[string]any{"task_id": "tsk-cccc3333"},
			mock: func(m *MockAPIClient) {
				m.On("BoardStoryVerdicts", mock.Anything, "tsk-cccc3333").Return(`{"verdicts":[]}`, nil)
			},
		},
		{
			name: "board_create_project", tool: "board_create_project",
			args: map[string]any{"name": "Board", "target_workspace_id": "ws-1", "worker_slots": 3,
				"tags": []any{"alpha"}, "request_id": "req-p1"},
			mock: func(m *MockAPIClient) {
				m.On("BoardCreateProject", mock.Anything, BoardProjectBody{
					Name: "Board", TargetWorkspaceID: "ws-1", WorkerSlots: 3, Tags: []string{"alpha"}, RequestID: "req-p1",
				}).Return(`{"short_id":"prj-aaaa1111"}`, nil)
			},
		},
		{
			name: "board_create_epic", tool: "board_create_epic",
			args: map[string]any{"project_id": "prj-aaaa1111", "title": "E1", "outcome": "ship",
				"tags": []any{"beta"}, "request_id": "req-e1"},
			mock: func(m *MockAPIClient) {
				m.On("BoardCreateEpic", mock.Anything, "prj-aaaa1111", BoardEpicBody{
					Title: "E1", Outcome: "ship", Tags: strPtr([]string{"beta"}), RequestID: "req-e1",
				}).Return(`{"short_id":"epc-bbbb2222"}`, nil)
			},
		},
		{
			name: "board_create_story", tool: "board_create_story",
			args: map[string]any{"epic_id": "epc-bbbb2222", "title": "T1", "description": "do it",
				"tags": []any{"pr:123"}, "request_id": "req-t1"},
			mock: func(m *MockAPIClient) {
				m.On("BoardCreateStory", mock.Anything, "epc-bbbb2222", BoardStoryBody{
					Title: "T1", Description: "do it", Tags: strPtr([]string{"pr:123"}), RequestID: "req-t1",
				}).Return(`{"short_id":"tsk-cccc3333"}`, nil)
			},
		},
		{
			name: "board_update_project", tool: "board_update_item",
			args: map[string]any{"item_id": "prj-aaaa1111", "name": "Renamed", "worker_slots": 4},
			mock: func(m *MockAPIClient) {
				m.On("BoardUpdateProject", mock.Anything, "prj-aaaa1111", BoardProjectBody{
					Name: "Renamed", WorkerSlots: 4,
				}).Return(`{"short_id":"prj-aaaa1111"}`, nil)
			},
		},
		{
			name: "board_update_epic", tool: "board_update_item",
			args: map[string]any{"item_id": "epc-bbbb2222", "outcome": "steer"},
			mock: func(m *MockAPIClient) {
				m.On("BoardUpdateEpic", mock.Anything, "epc-bbbb2222", BoardEpicBody{Outcome: "steer"}).
					Return(`{"short_id":"epc-bbbb2222"}`, nil)
			},
		},
		{
			name: "board_update_story", tool: "board_update_item",
			args: map[string]any{"item_id": "tsk-cccc3333", "set_criteria_met": 0},
			mock: func(m *MockAPIClient) {
				m.On("BoardUpdateStory", mock.Anything, "tsk-cccc3333", BoardStoryBody{SetCriteriaMet: &board.CriteriaCheck{Index: 0, Met: true}}).
					Return(`{"short_id":"tsk-cccc3333"}`, nil)
			},
		},
		{
			name: "board_move_stage", tool: "board_move_stage",
			args: map[string]any{"task_id": "tsk-cccc3333", "to_stage": "done", "evidence_url": "https://pr/123", "request_id": "req-m1"},
			mock: func(m *MockAPIClient) {
				m.On("BoardMoveStage", mock.Anything, "tsk-cccc3333", "done", "https://pr/123", "req-m1").
					Return(`{"short_id":"tsk-cccc3333","stage":"done"}`, nil)
			},
		},
		{
			// The manual close (backlog or paused → done outside review):
			// reason + pr_ref ride to the REST body.
			name: "board_move_stage manual close", tool: "board_move_stage",
			args: map[string]any{"task_id": "tsk-cccc3333", "to_stage": "done", "reason": "merged outside the board", "pr_ref": "#2731"},
			mock: func(m *MockAPIClient) {
				m.On("BoardMoveStage", mock.Anything, "tsk-cccc3333", "done", "", "",
					BoardManualClose{Reason: "merged outside the board", PRRef: "#2731"}).
					Return(`{"short_id":"tsk-cccc3333","stage":"done"}`, nil)
			},
		},
		{
			name: "board_start_story", tool: "board_start_story",
			args: map[string]any{"task_id": "tsk-cccc3333", "request_id": "req-s1"},
			mock: func(m *MockAPIClient) {
				m.On("BoardStartStory", mock.Anything, "tsk-cccc3333", "req-s1").
					Return(`{"short_id":"tsk-cccc3333","escalated":false}`, nil)
			},
		},
		{
			name: "board_epic_activate", tool: "board_epic_activate", args: map[string]any{"epic_id": "epc-bbbb2222"},
			mock: func(m *MockAPIClient) {
				m.On("BoardEpicActivate", mock.Anything, "epc-bbbb2222", mock.Anything, mock.Anything).Return(`{"status":"active"}`, nil)
			},
		},
		{
			name: "board_epic_pause", tool: "board_epic_pause", args: map[string]any{"epic_id": "epc-bbbb2222"},
			mock: func(m *MockAPIClient) {
				m.On("BoardEpicPause", mock.Anything, "epc-bbbb2222", mock.Anything).Return(`{"status":"paused"}`, nil)
			},
		},
		{
			name: "board_epic_archive", tool: "board_epic_archive", args: map[string]any{"epic_id": "epc-bbbb2222"},
			mock: func(m *MockAPIClient) {
				m.On("BoardEpicArchive", mock.Anything, "epc-bbbb2222", mock.Anything).Return(`{"status":"archived"}`, nil)
			},
		},
		{
			name: "board_epic_unarchive", tool: "board_epic_unarchive", args: map[string]any{"epic_id": "epc-bbbb2222"},
			mock: func(m *MockAPIClient) {
				m.On("BoardEpicUnarchive", mock.Anything, "epc-bbbb2222", mock.Anything).Return(`{"status":"active"}`, nil)
			},
		},
		{
			name: "board_project_archive", tool: "board_project_archive", args: map[string]any{"project_id": "prj-aaaa1111"},
			mock: func(m *MockAPIClient) {
				m.On("BoardArchiveProject", mock.Anything, "prj-aaaa1111", mock.Anything).Return(`{"status":"archived"}`, nil)
			},
		},
		{
			name: "board_project_unarchive", tool: "board_project_unarchive", args: map[string]any{"project_id": "prj-aaaa1111"},
			mock: func(m *MockAPIClient) {
				m.On("BoardUnarchiveProject", mock.Anything, "prj-aaaa1111", mock.Anything).Return(`{"status":"active"}`, nil)
			},
		},
		{
			name: "board_delete_story", tool: "board_delete",
			args: map[string]any{"item_id": "tsk-cccc3333", "reconnect": true},
			mock: func(m *MockAPIClient) {
				m.On("BoardDeleteStory", mock.Anything, "tsk-cccc3333", true).
					Return(`{"item_kind":"task","short_id":"tsk-cccc3333","reconnected":["tsk-eeee5555→tsk-aaaa1111"]}`, nil)
			},
		},
		{
			name: "board_delete_epic", tool: "board_delete",
			args: map[string]any{"item_id": "epc-bbbb2222", "force": true},
			mock: func(m *MockAPIClient) {
				m.On("BoardDeleteEpic", mock.Anything, "epc-bbbb2222", true).
					Return(`{"item_kind":"epic","short_id":"epc-bbbb2222"}`, nil)
			},
		},
		{
			name: "board_pause_story", tool: "board_pause_story",
			args: map[string]any{"task_id": "tsk-cccc3333", "request_id": "req-p1"},
			mock: func(m *MockAPIClient) {
				m.On("BoardPauseStory", mock.Anything, "tsk-cccc3333", "req-p1").
					Return(`{"paused":true}`, nil)
			},
		},
		{
			name: "board_resume_story", tool: "board_resume_story",
			args: map[string]any{"task_id": "tsk-cccc3333"},
			mock: func(m *MockAPIClient) {
				m.On("BoardResumeStory", mock.Anything, "tsk-cccc3333", "").
					Return(`{"paused":false}`, nil)
			},
		},
		{
			name: "board_project_pause", tool: "board_project_pause",
			args: map[string]any{"project_id": "prj-aaaa1111"},
			mock: func(m *MockAPIClient) {
				m.On("BoardProjectPause", mock.Anything, "prj-aaaa1111", mock.Anything).Return(`{"paused":true}`, nil)
			},
		},
		{
			name: "board_adopt_project", tool: "board_adopt_project",
			args: map[string]any{"project_id": "prj-aaaa1111", "target_workspace_id": "ws-dest-1", "request_id": "req-adopt-1"},
			mock: func(m *MockAPIClient) {
				m.On("BoardAdoptProject", mock.Anything, "prj-aaaa1111", "ws-dest-1", "req-adopt-1").
					Return(`{"id":"prj-aaaa1111","target_workspace_id":"ws-dest-1"}`, nil)
			},
		},
		{
			name: "board_project_resume", tool: "board_project_resume",
			args: map[string]any{"project_id": "prj-aaaa1111"},
			mock: func(m *MockAPIClient) {
				m.On("BoardProjectResume", mock.Anything, "prj-aaaa1111", mock.Anything).Return(`{"paused":false}`, nil)
			},
		},
		{
			name: "board_import_plan", tool: "board_import_plan",
			args: map[string]any{"project_id": "prj-aaaa1111", "epic_title": "E", "dry_run": true,
				"tasks": []any{map[string]any{"key": "a", "title": "A", "description": "seeded charter", "acceptance_criteria": []any{map[string]any{"text": "c", "met": false}}}}},
			mock: func(m *MockAPIClient) {
				m.On("BoardImportPlan", mock.Anything, "prj-aaaa1111", BoardPlanBody{
					EpicTitle: "E", DryRun: true,
					Tasks: []BoardPlanStoryBody{{Key: "a", Title: "A", Description: "seeded charter", AcceptanceCriteria: []BoardCriterion{{Text: "c", Met: false}}}},
				}).Return(`{"dry_run":true}`, nil)
			},
		},
		{
			name: "board_add_dependency", tool: "board_add_dependency",
			args: map[string]any{"task_id": "tsk-cccc3333", "depends_on": "tsk-dddd4444", "request_id": "req-d1"},
			mock: func(m *MockAPIClient) {
				m.On("BoardAddDependency", mock.Anything, "tsk-cccc3333", "tsk-dddd4444", "req-d1").
					Return(`{"task":{}}`, nil)
			},
		},
		{
			name: "board_remove_dependency", tool: "board_remove_dependency",
			args: map[string]any{"task_id": "tsk-cccc3333", "depends_on": "tsk-dddd4444"},
			mock: func(m *MockAPIClient) {
				m.On("BoardRemoveDependency", mock.Anything, "tsk-cccc3333", "tsk-dddd4444", "").Return(nil)
			},
		},
	}
}

// TestBoardTools_AllowArms: every tool's happy path — the exact client
// call asserted by the mock (wrong route, wrong args, or a dropped
// field reddens here).
func TestBoardTools_AllowArms(t *testing.T) {
	for _, tc := range boardAllowCases() {
		t.Run(tc.name, func(t *testing.T) {
			m := &MockAPIClient{}
			tc.mock(m)
			h := &handlers{client: m, timeout: 30 * time.Second}
			res, err := callBoardTool(t, h, tc.tool, tc.args)
			require.NoError(t, err)
			require.NotNil(t, res)
			assert.False(t, res.IsError, "allow arm %s: %s", tc.name, boardResultText(res))
			m.AssertExpectations(t)
		})
	}
}

// TestBoardTools_RequiredArgs: the adapter-owned validation — required
// ids/names absent answer a tool error BEFORE any client call.
func TestBoardTools_RequiredArgs(t *testing.T) {
	cases := []struct {
		name string
		tool string
		args map[string]any
	}{
		{"board_get_no_id", "board_get", map[string]any{}},
		{"board_get_bare_uuid", "board_get", map[string]any{"item_id": "3fa85f64-5717-4562-b3fc-2c963f66afa6"}},
		{"board_read_no_project", "board_read", map[string]any{}},
		{"board_create_project_no_name", "board_create_project", map[string]any{"target_workspace_id": "ws-1"}},
		{"board_create_project_no_workspace", "board_create_project", map[string]any{"name": "B"}},
		{"board_create_epic_no_title", "board_create_epic", map[string]any{"project_id": "prj-aaaa1111"}},
		{"board_create_task_no_title", "board_create_story", map[string]any{"epic_id": "epc-bbbb2222"}},
		{"board_update_item_no_id", "board_update_item", map[string]any{"name": "x"}},
		{"board_update_item_bare_uuid", "board_update_item", map[string]any{"item_id": "3fa85f64"}},
		{"board_move_stage_no_stage", "board_move_stage", map[string]any{"task_id": "tsk-cccc3333"}},
		{"board_delete_no_id", "board_delete", map[string]any{}},
		{"board_add_dependency_no_depends", "board_add_dependency", map[string]any{"task_id": "tsk-cccc3333"}},
		{"board_remove_dependency_no_depends", "board_remove_dependency", map[string]any{"task_id": "tsk-cccc3333"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := &MockAPIClient{} // no expectations: any call is a failure
			h := &handlers{client: m, timeout: 30 * time.Second}
			res, err := callBoardTool(t, h, tc.tool, tc.args)
			require.NoError(t, err)
			require.NotNil(t, res)
			assert.True(t, res.IsError, "%s: absent required argument must answer a tool error", tc.name)
			m.AssertNotCalled(t, "BoardListProjects", mock.Anything)
		})
	}
}

// TestBoardTools_GuardPassThrough: the API's rendering surfaces verbatim
// — the guard's HTTP class (409/403/404) and the engine's code and
// suggestions ride inside the tool error, never re-interpreted (the
// clientMessageID of guard parity: same handlers, same outcomes).
func TestBoardTools_GuardPassThrough(t *testing.T) {
	cases := []struct {
		name     string
		tool     string
		args     map[string]any
		mockFn   func(m *MockAPIClient)
		contains []string
	}{
		{
			name: "done_guard_409",
			tool: "board_move_stage",
			args: map[string]any{"task_id": "tsk-cccc3333", "to_stage": "done"},
			mockFn: func(m *MockAPIClient) {
				m.On("BoardMoveStage", mock.Anything, "tsk-cccc3333", "done", "", "").
					Return("", fmt__error("API error 409: {\"error\":\"board: guard done_guard: criteria unmet\",\"code\":\"done_guard\"}"))
			},
			contains: []string{"409", "done_guard"},
		},
		{
			name: "claim_token_guard_409",
			tool: "board_move_stage",
			args: map[string]any{"task_id": "tsk-cccc3333", "to_stage": "in_review"},
			mockFn: func(m *MockAPIClient) {
				m.On("BoardMoveStage", mock.Anything, "tsk-cccc3333", "in_review", "", "").
					Return("", fmt__error("API error 409: {\"error\":\"board: guard claim_token: stage writes on a claimed task require its live claim token\",\"code\":\"claim_token\"}"))
			},
			contains: []string{"409", "claim_token"},
		},
		{
			name: "authz_403",
			tool: "board_epic_activate",
			args: map[string]any{"epic_id": "epc-bbbb2222"},
			mockFn: func(m *MockAPIClient) {
				m.On("BoardEpicActivate", mock.Anything, "epc-bbbb2222", mock.Anything, mock.Anything).
					Return("", fmt__error("API error 403: {\"error\":\"board: guard authz: board actions belong to the owning user (ruling R7)\",\"code\":\"authz\"}"))
			},
			contains: []string{"403", "authz"},
		},
		{
			name: "cycle_409_with_suggestions",
			tool: "board_add_dependency",
			args: map[string]any{"task_id": "tsk-cccc3333", "depends_on": "tsk-dddd4444"},
			mockFn: func(m *MockAPIClient) {
				m.On("BoardAddDependency", mock.Anything, "tsk-cccc3333", "tsk-dddd4444", "").
					Return("", fmt__error("API error 409: {\"error\":\"board: dependency cycle: would create a cycle\",\"code\":\"cycle\",\"suggestions\":[\"tsk-eeee5555\"]}"))
			},
			contains: []string{"409", "cycle", "tsk-eeee5555"},
		},
		{
			name: "notfound_404_with_suggestions",
			tool: "board_get",
			args: map[string]any{"item_id": "tsk-nope0000"},
			mockFn: func(m *MockAPIClient) {
				m.On("BoardGetStory", mock.Anything, "tsk-nope0000").
					Return("", fmt__error("API error 404: {\"error\":\"board: task \\\"tsk-nope0000\\\" not found\",\"suggestions\":[\"tsk-cccc3333\"]}"))
			},
			contains: []string{"404", "tsk-cccc3333"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := &MockAPIClient{}
			tc.mockFn(m)
			h := &handlers{client: m, timeout: 30 * time.Second}
			res, err := callBoardTool(t, h, tc.tool, tc.args)
			require.NoError(t, err)
			require.NotNil(t, res)
			assert.True(t, res.IsError, "%s: a guard denial is a tool error result", tc.name)
			text := boardResultText(res)
			for _, want := range tc.contains {
				assert.Contains(t, text, want, "%s", tc.name)
			}
			m.AssertExpectations(t)
		})
	}
}

// TestBoardTools_ForeignRowNotDisclosed: the read perimeter's plain 404
// for a foreign row passes through EXACTLY — the tool error carries the
// API's body (no owner identity, no suggestions) and is byte-identical
// to what a missing row renders at this tier. The perimeter itself is
// pinned live by the parity harness (real REST router); this pin holds
// the projection's fidelity: add nothing, interpret nothing.
func TestBoardTools_ForeignRowNotDisclosed(t *testing.T) {
	foreign := `{"error":"board: project \"prj-aaaa1111\" not found","suggestions":[]}` // the unscoped-miss body (PR #2644: foreign == miss)
	m := &MockAPIClient{}
	m.On("BoardGetProject", mock.Anything, "prj-aaaa1111").Return("", fmt__error("API error 404: "+foreign))
	h := &handlers{client: m, timeout: 30 * time.Second}
	res, err := callBoardTool(t, h, "board_get", map[string]any{"item_id": "prj-aaaa1111"})
	require.NoError(t, err)
	require.True(t, res.IsError)
	text := boardResultText(res)
	assert.Contains(t, text, "API error 404")
	assert.Contains(t, text, foreign, "the API's plain-404 body rides verbatim")
	assert.NotContains(t, text, `"suggestions":["`, "foreign rows never carry did-you-mean suggestions (0066 §4.7 scoping)")
	assert.NotContains(t, text, "someone-else", "the foreign owner's identity is never disclosed")
	m.AssertExpectations(t)
}

// TestBoardTools_UpdateItemKindFields: board_update_item accepts only
// the fields applying to the addressed kind — a field for another kind
// is an explicit error, never a silent drop (the caller believes the
// write happened otherwise).
func TestBoardTools_UpdateItemKindFields(t *testing.T) {
	cases := []struct {
		name    string
		args    map[string]any
		wantErr bool
	}{
		{"project_name_ok", map[string]any{"item_id": "prj-aaaa1111", "name": "N"}, false},
		{"project_outcome_rejected", map[string]any{"item_id": "prj-aaaa1111", "outcome": "x"}, true},
		{"project_description_rejected", map[string]any{"item_id": "prj-aaaa1111", "description": "x"}, true},
		{"epic_outcome_ok", map[string]any{"item_id": "epc-bbbb2222", "outcome": "o"}, false},
		{"epic_name_rejected", map[string]any{"item_id": "epc-bbbb2222", "name": "n"}, true},
		{"epic_set_criteria_rejected", map[string]any{"item_id": "epc-bbbb2222", "set_criteria_met": 0}, true},
		{"task_description_ok", map[string]any{"item_id": "tsk-cccc3333", "description": "d"}, false},
		{"task_outcome_rejected", map[string]any{"item_id": "tsk-cccc3333", "outcome": "o"}, true},
		{"task_worker_slots_rejected", map[string]any{"item_id": "tsk-cccc3333", "worker_slots": 5}, true},
		{"tags_ok_all_kinds", map[string]any{"item_id": "prj-aaaa1111", "tags": []any{"t"}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := &MockAPIClient{}
			m.On("BoardUpdateProject", mock.Anything, "prj-aaaa1111", mock.Anything).
				Return(`{"short_id":"prj-aaaa1111"}`, nil)
			m.On("BoardUpdateEpic", mock.Anything, "epc-bbbb2222", mock.Anything).
				Return(`{"short_id":"epc-bbbb2222"}`, nil)
			m.On("BoardUpdateStory", mock.Anything, "tsk-cccc3333", mock.Anything).
				Return(`{"short_id":"tsk-cccc3333"}`, nil)
			h := &handlers{client: m, timeout: 30 * time.Second}
			res, err := callBoardTool(t, h, "board_update_item", tc.args)
			require.NoError(t, err)
			require.NotNil(t, res)
			assert.Equal(t, tc.wantErr, res.IsError, "%s: %s", tc.name, boardResultText(res))
		})
	}
}

// TestBoardTools_OR4AnchorPassthrough: tags ride verbatim — a well-formed
// pr:N anchor AND malformed ones (pr:0, pr:abc, pr:) all pass through
// unmodified; the tool neither parses nor validates anchors (the
// engine's extraction is conservative by design — a malformed anchor is
// an inert tag, and a projection adding validation the engine lacks
// would own business rules, violating §4.2).
func TestBoardTools_OR4AnchorPassthrough(t *testing.T) {
	for _, tags := range [][]string{
		{"pr:123", "work"},
		{"pr:0"},
		{"pr:abc"},
		{"pr:"},
		{"plain"},
	} {
		m := &MockAPIClient{}
		m.On("BoardCreateStory", mock.Anything, "epc-bbbb2222", BoardStoryBody{Title: "T", Tags: &tags}).
			Return(`{"short_id":"tsk-cccc3333","tags":[]}`, nil).Once()
		h := &handlers{client: m, timeout: 30 * time.Second}
		args := map[string]any{"epic_id": "epc-bbbb2222", "title": "T", "tags": toAnySlice(tags)}
		res, err := callBoardTool(t, h, "board_create_story", args)
		require.NoError(t, err)
		require.NotNil(t, res)
		assert.False(t, res.IsError, "tags %v must ride verbatim (OR4: extraction is the engine's, conservative): %s",
			tags, boardResultText(res))
		m.AssertExpectations(t)
	}
}

// TestBoardTools_ModelPassthrough: the design 0077 §2.4 wire discipline
// on the external MCP column — the story/epic `model` arg rides the
// body verbatim with the TRI-STATE shape (present "" = the clear
// spelling, absent = nil/untouched), and the kind-scoped update gate
// admits `model` for epic and task rows (a project `model` arg is the
// kind-mismatch error, never a silent drop).
func TestBoardTools_ModelPassthrough(t *testing.T) {
	set := "thekaocloud/glm-5.3"
	t.Run("story create rides a qualified ref", func(t *testing.T) {
		m := &MockAPIClient{}
		m.On("BoardCreateStory", mock.Anything, "epc-bbbb2222", BoardStoryBody{Title: "T", Model: &set}).
			Return(`{"short_id":"tsk-cccc3333"}`, nil).Once()
		h := &handlers{client: m, timeout: 30 * time.Second}
		res, err := callBoardTool(t, h, "board_create_story",
			map[string]any{"epic_id": "epc-bbbb2222", "title": "T", "model": set})
		require.NoError(t, err)
		assert.False(t, res.IsError, boardResultText(res))
		m.AssertExpectations(t)
	})
	t.Run("story update clear spelling is a present empty pointer", func(t *testing.T) {
		empty := ""
		m := &MockAPIClient{}
		m.On("BoardUpdateStory", mock.Anything, "tsk-cccc3333", BoardStoryBody{Model: &empty}).
			Return(`{"short_id":"tsk-cccc3333"}`, nil).Once()
		h := &handlers{client: m, timeout: 30 * time.Second}
		res, err := callBoardTool(t, h, "board_update_item",
			map[string]any{"item_id": "tsk-cccc3333", "model": ""})
		require.NoError(t, err)
		assert.False(t, res.IsError, boardResultText(res))
		m.AssertExpectations(t)
	})
	t.Run("epic update rides the pointer", func(t *testing.T) {
		m := &MockAPIClient{}
		m.On("BoardUpdateEpic", mock.Anything, "epc-bbbb2222", BoardEpicBody{Model: &set}).
			Return(`{"short_id":"epc-bbbb2222"}`, nil).Once()
		h := &handlers{client: m, timeout: 30 * time.Second}
		res, err := callBoardTool(t, h, "board_update_item",
			map[string]any{"item_id": "epc-bbbb2222", "model": set})
		require.NoError(t, err)
		assert.False(t, res.IsError, boardResultText(res))
		m.AssertExpectations(t)
	})
	t.Run("absent stays nil (untouched)", func(t *testing.T) {
		m := &MockAPIClient{}
		m.On("BoardCreateEpic", mock.Anything, "prj-aaaa1111", BoardEpicBody{Title: "E"}).
			Return(`{"short_id":"epc-bbbb2222"}`, nil).Once()
		h := &handlers{client: m, timeout: 30 * time.Second}
		res, err := callBoardTool(t, h, "board_create_epic",
			map[string]any{"project_id": "prj-aaaa1111", "title": "E"})
		require.NoError(t, err)
		assert.False(t, res.IsError, boardResultText(res))
		m.AssertExpectations(t)
	})
	t.Run("project update refuses the model arg (kind mismatch)", func(t *testing.T) {
		m := &MockAPIClient{}
		h := &handlers{client: m, timeout: 30 * time.Second}
		res, err := callBoardTool(t, h, "board_update_item",
			map[string]any{"item_id": "prj-aaaa1111", "model": set})
		require.NoError(t, err)
		require.NotNil(t, res)
		assert.True(t, res.IsError, "a project carries no model override field — the arg is a kind mismatch")
		m.AssertNotCalled(t, "BoardUpdateProject", mock.Anything, mock.Anything, mock.Anything)
	})
}

// TestBoardTools_RequestIDThreads: the clientMessageID discipline — the
// request_id the caller supplies is the one delivered to the REST tier
// (one per logical operation, reused on retry; the replay outcome
// itself is rendered by the same REST handlers the harness pins).
func TestBoardTools_RequestIDThreads(t *testing.T) {
	const key = "11111111-2222-3333-4444-555555555555"
	m := &MockAPIClient{}
	m.On("BoardMoveStage", mock.Anything, "tsk-cccc3333", "in_review", "", key).
		Return(`{"short_id":"tsk-cccc3333"}`, nil).Once()
	h := &handlers{client: m, timeout: 30 * time.Second}
	res, err := callBoardTool(t, h, "board_move_stage",
		map[string]any{"task_id": "tsk-cccc3333", "to_stage": "in_review", "request_id": key})
	require.NoError(t, err)
	assert.False(t, res.IsError, boardResultText(res))
	m.AssertExpectations(t)
}

// TestBoardTools_WrapUpVerdictGuards: the close verb's adapter-owned
// pre-checks (the engine-owned closed schema's FIRST render — a bad
// envelope answers a tool error BEFORE any client call): verdict enum,
// report_url on both verdicts, gap_refs required non-empty iff gaps, the
// gap_refs string-array decode, and the client-error passthrough.
func TestBoardTools_WrapUpVerdictGuards(t *testing.T) {
	cases := []struct {
		name     string
		tool     string
		args     map[string]any
		wantText string
	}{
		{"bad_enum", "board_record_wrapup_verdict",
			map[string]any{"story_id": "tsk-cccc3333", "verdict": "approve",
				"report_url": "https://ev.test/w", "reviewer": "rev"},
			"verdict must be pass or gaps"},
		{"missing_report_url", "board_record_wrapup_verdict",
			map[string]any{"story_id": "tsk-cccc3333", "verdict": "pass", "reviewer": "rev"},
			"report_url is required on both verdicts"},
		{"gaps_without_refs", "board_record_wrapup_verdict",
			map[string]any{"story_id": "tsk-cccc3333", "verdict": "gaps",
				"report_url": "https://ev.test/w", "reviewer": "rev"},
			"a gaps verdict requires at least one gap_ref"},
		{"pass_with_refs", "board_record_wrapup_verdict",
			map[string]any{"story_id": "tsk-cccc3333", "verdict": "pass",
				"report_url": "https://ev.test/w", "reviewer": "rev",
				"gap_refs": toAnySlice([]string{"tsk-gaaa4444"})},
			"a pass verdict files no gaps"},
		{"non_string_gap_ref", "board_record_wrapup_verdict",
			map[string]any{"story_id": "tsk-cccc3333", "verdict": "gaps",
				"report_url": "https://ev.test/w", "reviewer": "rev",
				"gap_refs": []any{"tsk-gaaa4444", 7}},
			"gap_refs[1] must be a string"},
		{"gap_refs_not_array", "board_record_wrapup_verdict",
			map[string]any{"story_id": "tsk-cccc3333", "verdict": "gaps",
				"report_url": "https://ev.test/w", "reviewer": "rev",
				"gap_refs": "tsk-gaaa4444"},
			"gap_refs must be an array of strings"},
		{"missing_reviewer", "board_record_wrapup_verdict",
			map[string]any{"story_id": "tsk-cccc3333", "verdict": "pass",
				"report_url": "https://ev.test/w"},
			"story_id, verdict, and reviewer are required"},
		{"missing_story_id", "board_record_wrapup_verdict",
			map[string]any{"verdict": "pass", "report_url": "https://ev.test/w", "reviewer": "rev"},
			"story_id, verdict, and reviewer are required"},
		{"ack_missing_epic_id", "board_ack_epic_wrapup",
			map[string]any{},
			"epic_id is required"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := &MockAPIClient{} // no expectations: any client call is a failure
			h := &handlers{client: m, timeout: 30 * time.Second}
			res, err := callBoardTool(t, h, tc.tool, tc.args)
			require.NoError(t, err)
			require.NotNil(t, res)
			assert.True(t, res.IsError, "%s: the closed-schema pre-check must answer a tool error", tc.name)
			assert.Contains(t, boardResultText(res), tc.wantText)
			m.AssertNotCalled(t, "BoardRecordWrapUpVerdict", mock.Anything, mock.Anything, mock.Anything)
			m.AssertNotCalled(t, "BoardAckEpicWrapUp", mock.Anything, mock.Anything, mock.Anything)
		})
	}

	// The client-error passthrough: the REST tier's failure renders as a
	// tool error, never a handler panic.
	t.Run("client_error_passthrough", func(t *testing.T) {
		m := &MockAPIClient{}
		m.On("BoardRecordWrapUpVerdict", mock.Anything, "tsk-cccc3333", mock.Anything).
			Return(``, fmt__error("409: a wrap-up verdict requires the row's live claim token")).Once()
		h := &handlers{client: m, timeout: 30 * time.Second}
		res, err := callBoardTool(t, h, "board_record_wrapup_verdict",
			map[string]any{"story_id": "tsk-cccc3333", "verdict": "pass",
				"report_url": "https://ev.test/w", "reviewer": "rev"})
		require.NoError(t, err)
		require.NotNil(t, res)
		assert.True(t, res.IsError)
		assert.Contains(t, boardResultText(res), "live claim token")
		m.AssertExpectations(t)
	})
}

// TestBoardTools_WrapUpExternalSchemaPins: §4.3b asserted BY NAME for
// the wrap-up surfaces — the external registry's close verb carries NO
// claim-token parameter (external actors hold no claims; the engine's
// unconditional token guard renders the loud refusal instead) and the
// schema is exactly the closed set (mirrors the engine-owned wire
// schema; no freeform extras).
func TestBoardTools_WrapUpExternalSchemaPins(t *testing.T) {
	srv := NewServer(&MockAPIClient{}, 30*time.Second)
	want := map[string]map[string]bool{
		"board_record_wrapup_verdict": {
			"story_id": true, "verdict": true, "report_url": true, "reviewer": true,
			"gap_refs": true, "notes": true, "request_id": true,
		},
		"board_ack_epic_wrapup": {
			"epic_id": true, "request_id": true,
		},
	}
	for name, tool := range srv.ListTools() {
		props, ok := want[name]
		if !ok {
			continue
		}
		delete(want, name)
		got := map[string]bool{}
		for key := range tool.Tool.InputSchema.Properties {
			got[key] = true
		}
		assert.Equal(t, props, got,
			"%s: the external schema is the closed set — no claim-token property, no extras (§4.3b)", name)
	}
	assert.Empty(t, want, "both wrap-up tools must be registered on the external server")
}

// --- helpers ---

// callBoardTool dispatches to the (unexported) handler by tool name —
// the same entry AddBoardTools registers.
func callBoardTool(t *testing.T, h *handlers, name string, args map[string]any) (*mcp.CallToolResult, error) {
	t.Helper()
	ctx := context.Background()
	switch name {
	case "board_list_projects":
		return h.boardListProjects(ctx, makeReq(name, args))
	case "board_get":
		return h.boardGet(ctx, makeReq(name, args))
	case "board_read":
		return h.boardRead(ctx, makeReq(name, args))
	case "board_story_events":
		return h.boardStoryEvents(ctx, makeReq(name, args))
	case "board_record_verdict":
		return h.boardRecordVerdict(ctx, makeReq(name, args))
	case "board_record_wrapup_verdict":
		return h.boardRecordWrapUpVerdict(ctx, makeReq(name, args))
	case "board_ack_epic_wrapup":
		return h.boardAckEpicWrapUp(ctx, makeReq(name, args))
	case "board_story_verdicts":
		return h.boardStoryVerdicts(ctx, makeReq(name, args))
	case "board_health":
		return h.boardHealth(ctx, makeReq(name, args))
	case "board_create_project":
		return h.boardCreateProject(ctx, makeReq(name, args))
	case "board_create_epic":
		return h.boardCreateEpic(ctx, makeReq(name, args))
	case "board_create_story":
		return h.boardCreateStory(ctx, makeReq(name, args))
	case "board_update_item":
		return h.boardUpdateItem(ctx, makeReq(name, args))
	case "board_move_stage":
		return h.boardMoveStage(ctx, makeReq(name, args))
	case "board_start_story":
		return h.boardStartStory(ctx, makeReq(name, args))
	case "board_start_stories":
		return h.boardStartStories(ctx, makeReq(name, args))
	case "board_delete_stories":
		return h.boardDeleteStories(ctx, makeReq(name, args))
	case "board_move_stage_bulk":
		return h.boardMoveStageBulk(ctx, makeReq(name, args))
	case "board_epic_activate":
		return h.boardEpicActivate(ctx, makeReq(name, args))
	case "board_epic_pause":
		return h.boardEpicPause(ctx, makeReq(name, args))
	case "board_epic_archive":
		return h.boardEpicArchive(ctx, makeReq(name, args))
	case "board_epic_unarchive":
		return h.boardEpicUnarchive(ctx, makeReq(name, args))
	case "board_adopt_project":
		return h.boardAdoptProject(ctx, makeReq(name, args))
	case "board_project_archive":
		return h.boardProjectArchive(ctx, makeReq(name, args))
	case "board_project_unarchive":
		return h.boardProjectUnarchive(ctx, makeReq(name, args))
	case "board_delete":
		return h.boardDelete(ctx, makeReq(name, args))
	case "board_pause_story":
		return h.boardPauseStory(ctx, makeReq(name, args))
	case "board_resume_story":
		return h.boardResumeStory(ctx, makeReq(name, args))
	case "board_project_pause":
		return h.boardProjectPause(ctx, makeReq(name, args))
	case "board_project_resume":
		return h.boardProjectResume(ctx, makeReq(name, args))
	case "board_import_plan":
		return h.boardImportPlan(ctx, makeReq(name, args))
	case "board_add_dependency":
		return h.boardAddDependency(ctx, makeReq(name, args))
	case "board_remove_dependency":
		return h.boardRemoveDependency(ctx, makeReq(name, args))
	default:
		t.Fatalf("unknown board tool %q", name)
		return nil, nil
	}
}

func boardResultText(res *mcp.CallToolResult) string {
	if res == nil || len(res.Content) == 0 {
		return ""
	}
	if tc, ok := res.Content[0].(mcp.TextContent); ok {
		return tc.Text
	}
	return ""
}

func toAnySlice(in []string) []any {
	out := make([]any, len(in))
	for i, v := range in {
		out[i] = v
	}
	return out
}

func strPtr(s []string) *[]string { return &s }

// fmt__error is a tiny alias so the table cases stay one-lined.
func fmt__error(s string) error { return &simpleError{s} }

type simpleError struct{ msg string }

func (e *simpleError) Error() string { return e.msg }

// TestBoardTools_TaskTagsClear (r2): the tags-clear fidelity pin — an
// explicit empty tags array on a TASK update must reach the client as
// a PRESENT empty slice (wire "tags":[] → the engine clears), while an
// OMITTED tags key reaches it as nil (keep). This is the exact
// distinction the REST binding carries and the r1 projection lost.
func TestBoardTools_TaskTagsClear(t *testing.T) {
	empty := []string{}
	m := &MockAPIClient{}
	m.On("BoardUpdateStory", mock.Anything, "tsk-cccc3333", BoardStoryBody{Tags: &empty}).
		Return(`{"short_id":"tsk-cccc3333","tags":[]}`, nil).Once()
	h := &handlers{client: m, timeout: 30 * time.Second}
	res, err := callBoardTool(t, h, "board_update_item",
		map[string]any{"item_id": "tsk-cccc3333", "tags": []any{}})
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.False(t, res.IsError, "explicit [] must ride to the wire: %s", boardResultText(res))
	m.AssertExpectations(t)

	m2 := &MockAPIClient{}
	m2.On("BoardUpdateStory", mock.Anything, "tsk-cccc3333", BoardStoryBody{Title: "x"}).
		Return(`{"short_id":"tsk-cccc3333"}`, nil).Once()
	h2 := &handlers{client: m2, timeout: 30 * time.Second}
	res2, err := callBoardTool(t, h2, "board_update_item",
		map[string]any{"item_id": "tsk-cccc3333", "title": "x"})
	require.NoError(t, err)
	require.NotNil(t, res2)
	assert.False(t, res2.IsError, boardResultText(res2))
	m2.AssertExpectations(t) // no Tags pointer: omission keeps
}

// TestBoardTools_TaskTagsClearWire: the wire carries the distinction —
// a present-empty tags pointer serializes "tags":[]; nil omits the key.
func TestBoardTools_TaskTagsClearWire(t *testing.T) {
	empty := []string{}
	b, err := json.Marshal(BoardStoryBody{Tags: &empty})
	require.NoError(t, err)
	assert.Contains(t, string(b), `"tags":[]`)
	b, err = json.Marshal(BoardStoryBody{Title: "x"})
	require.NoError(t, err)
	assert.NotContains(t, string(b), `"tags"`)
}

// TestBoardTools_EpicTagsClearArm (#2343 round-3): the epic twin of
// TaskTagsClear. Service.UpdateEpic is patch-safe now (absence keeps),
// so the MCP tier is the ONLY remaining surface that must still deliver
// the explicit clear, and the shipped board_update_item description +
// docs row promise "tsk-/epc-: omitted keeps, [] clears". An explicit
// empty tags array on an EPIC update must reach the client as a PRESENT
// empty slice (wire "tags":[] → the engine's clear arm), while an
// OMITTED tags key reaches it as nil (keep) — mirroring the story arm's
// presence-aware pointer. Pre-fix (a plain []string behind
// stringSliceArg) the []-spelling collapsed to nil and the keep arm
// silently fired — the silent-no-op class #2343 fixes, one tier over.
func TestBoardTools_EpicTagsClearArm(t *testing.T) {
	empty := []string{}
	m := &MockAPIClient{}
	m.On("BoardUpdateEpic", mock.Anything, "epc-bbbb2222", BoardEpicBody{Tags: &empty}).
		Return(`{"short_id":"epc-bbbb2222","tags":[]}`, nil).Once()
	h := &handlers{client: m, timeout: 30 * time.Second}
	res, err := callBoardTool(t, h, "board_update_item",
		map[string]any{"item_id": "epc-bbbb2222", "tags": []any{}})
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.False(t, res.IsError, "explicit [] must ride to the wire: %s", boardResultText(res))
	m.AssertExpectations(t)

	m2 := &MockAPIClient{}
	m2.On("BoardUpdateEpic", mock.Anything, "epc-bbbb2222", BoardEpicBody{Title: "x"}).
		Return(`{"short_id":"epc-bbbb2222"}`, nil).Once()
	h2 := &handlers{client: m2, timeout: 30 * time.Second}
	res2, err := callBoardTool(t, h2, "board_update_item",
		map[string]any{"item_id": "epc-bbbb2222", "title": "x"})
	require.NoError(t, err)
	require.NotNil(t, res2)
	assert.False(t, res2.IsError, boardResultText(res2))
	m2.AssertExpectations(t) // no Tags pointer: omission keeps
}

// TestBoardTools_EpicTagsClearWire: the wire carries the distinction —
// a present-empty epic tags pointer serializes "tags":[]; nil omits
// the key.
func TestBoardTools_EpicTagsClearWire(t *testing.T) {
	empty := []string{}
	b, err := json.Marshal(BoardEpicBody{Tags: &empty})
	require.NoError(t, err)
	assert.Contains(t, string(b), `"tags":[]`)
	b, err = json.Marshal(BoardEpicBody{Title: "x"})
	require.NoError(t, err)
	assert.NotContains(t, string(b), `"tags"`)
}

// rejectedStageLiteral is the eliminated cancel stage's historical UK
// spelling — DATA callers may still send. The \u escape keeps the
// US-locale misspell fixer (pre-commit-fix rewrites bare occurrences
// in .go source) from corrupting the value; the compiled string is
// the real word, and no concatenation is involved.
const rejectedStageLiteral = "cancel\u006ced"

// TestBoardTools_AdapterStageValidation (r2, r5): the adapter-owned
// stage branches — board_read's filter takes the FIVE-stage vocabulary
// (the eliminated stage's literal is not a stage: cancel is
// eliminated, delete replaces it — the filter rejects it like any
// misspelling); board_move_stage's target takes the LEGAL manager
// move-target set.
func TestBoardTools_AdapterStageValidation(t *testing.T) {
	readOK := &MockAPIClient{}
	readOK.On("BoardListTasks", mock.Anything, "prj-aaaa1111", "backlog", "").Return(`{"tasks":[]}`, nil).Once()
	h := &handlers{client: readOK, timeout: 30 * time.Second}
	res, _ := callBoardTool(t, h, "board_read", map[string]any{"project_id": "prj-aaaa1111", "stage": "backlog"})
	assert.False(t, res.IsError)
	m := &MockAPIClient{} // no expectations: validation must precede any call
	h2 := &handlers{client: m, timeout: 30 * time.Second}
	res2, _ := callBoardTool(t, h2, "board_read", map[string]any{"project_id": "prj-aaaa1111", "stage": "wip"})
	assert.True(t, res2.IsError, "unknown read filter rejected at the tool tier")

	mv := &MockAPIClient{}
	mv.On("BoardMoveStage", mock.Anything, "tsk-cccc3333", "in_review", "", "").Return(`{}`, nil).Once()
	h3 := &handlers{client: mv, timeout: 30 * time.Second}
	res3, _ := callBoardTool(t, h3, "board_move_stage", map[string]any{"task_id": "tsk-cccc3333", "to_stage": "in_review"})
	assert.False(t, res3.IsError)
	m2 := &MockAPIClient{}
	h4 := &handlers{client: m2, timeout: 30 * time.Second}
	for _, bad := range []string{rejectedStageLiteral, "not_a_stage"} {
		res4, _ := callBoardTool(t, h4, "board_move_stage", map[string]any{"task_id": "tsk-cccc3333", "to_stage": bad})
		assert.True(t, res4.IsError, "to_stage=%s must be rejected (the eliminated stage is not a move target — delete replaced cancel)", bad)
	}
	// The read tier collapses with it: the eliminated stage's literal
	// is an invalid FILTER too (the r5 concatenation-dodge fix — six
	// became five).
	m5 := &MockAPIClient{} // no expectations: validation must precede any call
	h5 := &handlers{client: m5, timeout: 30 * time.Second}
	res5, _ := callBoardTool(t, h5, "board_read", map[string]any{"project_id": "prj-aaaa1111", "stage": rejectedStageLiteral})
	assert.True(t, res5.IsError, "stage=%s must be rejected at the tool tier (wire stage vocabulary)", rejectedStageLiteral)
	assert.Contains(t, boardResultText(res5), "pending_input", "the error advertises the flag-op alias")
	assert.Contains(t, boardResultText(res5), "failed", "the error advertises the failure terminus")
	assert.NotContains(t, boardResultText(res5), rejectedStageLiteral, "the error must not advertise the eliminated stage")
}

// TestBoardTools_BoardReadFailedFilter (#1813): the failed-state
// overlay filter threads board_read → the client verbatim (true only;
// absent/false means no filter — tri-state discipline server-side).
func TestBoardTools_BoardReadFailedFilter(t *testing.T) {
	m := &MockAPIClient{}
	m.On("BoardListTasks", mock.Anything, "prj-aaaa1111", "", "true").Return(`{"tasks":[]}`, nil).Once()
	h := &handlers{client: m, timeout: 30 * time.Second}
	res, _ := callBoardTool(t, h, "board_read", map[string]any{"project_id": "prj-aaaa1111", "failed": true})
	assert.False(t, res.IsError)

	m2 := &MockAPIClient{}
	m2.On("BoardListTasks", mock.Anything, "prj-aaaa1111", "", "").Return(`{"tasks":[]}`, nil).Once()
	h2 := &handlers{client: m2, timeout: 30 * time.Second}
	res2, _ := callBoardTool(t, h2, "board_read", map[string]any{"project_id": "prj-aaaa1111"})
	assert.False(t, res2.IsError, "absent failed arg means no filter")

	// r6 (review): explicit false THREADS — "false only clean rows" per
	// the tool description, never a silent no-filter.
	m3 := &MockAPIClient{}
	m3.On("BoardListTasks", mock.Anything, "prj-aaaa1111", "", "false").Return(`{"tasks":[]}`, nil).Once()
	h3 := &handlers{client: m3, timeout: 30 * time.Second}
	res3, _ := callBoardTool(t, h3, "board_read", map[string]any{"project_id": "prj-aaaa1111", "failed": false})
	assert.False(t, res3.IsError, "explicit false filters clean rows")
}

// TestBoardTools_DeleteProjectRefused (r2): board_delete on a prj- id
// explains the archive path — projects have no terminal-stage value (ruling
// R2's epic/project vocabulary).
func TestBoardTools_DeleteProjectRefused(t *testing.T) {
	m := &MockAPIClient{} // no expectations: no client call may fire
	h := &handlers{client: m, timeout: 30 * time.Second}
	res, _ := callBoardTool(t, h, "board_delete", map[string]any{"item_id": "prj-aaaa1111"})
	assert.True(t, res.IsError)
	text := boardResultText(res)
	assert.Contains(t, text, "archive", "the refusal points at the archive path")
}

// TestBoardImportPlan_RefusesSeedlessNode pins the #1849 node-guard's
// refusal path (#1904 round 7): a seedless plan node is a LOUD tool
// error BEFORE any client call (no expectations on the mock — any call
// is a failure).
func TestBoardImportPlan_RefusesSeedlessNode(t *testing.T) {
	m := &MockAPIClient{}
	h := &handlers{client: m, timeout: 30 * time.Second}
	res, err := callBoardTool(t, h, "board_import_plan", map[string]any{
		"project_id": "prj-aaaa1111", "epic_title": "E", "dry_run": true,
		"tasks": []any{
			map[string]any{"key": "a", "title": "A"}, // no charter, no criteria
		},
	})
	require.NoError(t, err)
	require.NotNil(t, res)
	require.True(t, res.IsError)
	assert.Contains(t, boardResultText(res), "worker's charter")
	m.AssertNotCalled(t, "BoardImportPlan", mock.Anything, mock.Anything, mock.Anything,
		"a refused plan never reaches the client — the dry-run never blesses a seedless node")
}

// TestCriteriaCheckArg_Branches: the map-walking decoder's full matrix
// (#1864 review round 1 — only the legacy-integer arm was pinned).
func TestCriteriaCheckArg_Branches(t *testing.T) {
	t.Run("object form met false", func(t *testing.T) {
		c, err := criteriaCheckArg(map[string]any{"k": map[string]any{"index": float64(2), "met": false}}, "k")
		require.NoError(t, err)
		require.Equal(t, &board.CriteriaCheck{Index: 2, Met: false}, c)
	})
	t.Run("object form met default true", func(t *testing.T) {
		c, err := criteriaCheckArg(map[string]any{"k": map[string]any{"index": float64(0)}}, "k")
		require.NoError(t, err)
		require.True(t, c.Met)
	})
	t.Run("missing index", func(t *testing.T) {
		_, err := criteriaCheckArg(map[string]any{"k": map[string]any{"met": true}}, "k")
		require.ErrorContains(t, err, "requires index")
	})
	t.Run("met non-bool", func(t *testing.T) {
		_, err := criteriaCheckArg(map[string]any{"k": map[string]any{"index": float64(0), "met": "yes"}}, "k")
		require.ErrorContains(t, err, "met must be a boolean")
	})
	t.Run("non-integer float index", func(t *testing.T) {
		_, err := criteriaCheckArg(map[string]any{"k": map[string]any{"index": 1.5}}, "k")
		require.ErrorContains(t, err, "integer")
	})
	t.Run("non-integer legacy float", func(t *testing.T) {
		_, err := criteriaCheckArg(map[string]any{"k": 1.5}, "k")
		require.ErrorContains(t, err, "integer")
	})
	t.Run("garbage", func(t *testing.T) {
		_, err := criteriaCheckArg(map[string]any{"k": "x"}, "k")
		require.ErrorContains(t, err, "expected {index, met}")
	})
	t.Run("absent nil", func(t *testing.T) {
		c, err := criteriaCheckArg(map[string]any{}, "k")
		require.NoError(t, err)
		require.Nil(t, c)
	})
}

// TestBoardUpdateItem_SchemaRequiredList pins the ADVERTISED schema
// (#1864 review round 2): set_criteria_met is OPTIONAL at the tool
// level (a required marking would break every prj-/epc- update and
// force criterion mutations on task patches); item_id stays required.
func TestBoardUpdateItem_SchemaRequiredList(t *testing.T) {
	schema := boardUpdateItemTool.InputSchema
	require.NotNil(t, schema.Properties["set_criteria_met"], "the object form is advertised")
	require.Contains(t, schema.Required, "item_id", "item_id stays required unconditionally")
	for _, name := range schema.Required {
		assert.NotEqual(t, "set_criteria_met", name,
			"set_criteria_met must NOT be tool-level required (index-required rides the object form)")
	}
}

// TestBoardCreateTask_RefusesSetCriteriaMet pins the external-MCP arm
// of the uniform create refusal (#1864 review round 3, blocking): the
// field is refused loudly AND the client is never called (no task can
// be created — the silent-drop class guard).
func TestBoardCreateTask_RefusesSetCriteriaMet(t *testing.T) {
	m := &MockAPIClient{}
	m.On("BoardCreateStory", mock.Anything, "epc-bbbb2222", mock.Anything).
		Return("", fmt.Errorf("must not be called")).Maybe()
	h := &handlers{client: m, timeout: 30 * time.Second}

	res, err := callBoardTool(t, h, "board_create_story", map[string]any{
		"epic_id": "epc-bbbb2222", "title": "T",
		"set_criteria_met": map[string]any{"index": 0, "met": true},
	})
	require.NoError(t, err)
	require.NotNil(t, res)
	require.True(t, res.IsError, "the refusal is a tool error")
	assert.Contains(t, boardResultText(res), "UPDATES only")
	m.AssertNotCalled(t, "BoardCreateStory", mock.Anything, "epc-bbbb2222", mock.Anything,
		"a refused create never reaches the client — nothing can store")
}

// TestBoardStoryRenameAliases_AliasPathE2E — the story rename's
// compatibility contract (owner ruling 2026-10-30 phase 2), proven
// end-to-end through the real mcp-go server (registration + middleware
// + handler): calling a PRE-RENAME tool name behaves exactly as its
// canonical twin — the story operation lands against the canonical
// client method — and the answer carries the deprecation notice as a
// second content block. The legacy INPUT-KEY spelling (task_id) rides
// the same one-release window under the CANONICAL name, notice and
// all; the canonical spelling carries none.
func TestBoardStoryRenameAliases_AliasPathE2E(t *testing.T) {
	m := &MockAPIClient{}
	m.On("BoardCreateStory", mock.Anything, "epc-bbbb2222", BoardStoryBody{
		Title: "T1", Description: "d", RequestID: "req-1",
	}).Return(`{"short_id":"tsk-cccc3333","title":"T1"}`, nil)
	m.On("BoardPauseStory", mock.Anything, "tsk-cccc3333", "req-2").
		Return(`{"short_id":"tsk-cccc3333","paused":true}`, nil)
	m.On("BoardResumeStory", mock.Anything, "tsk-cccc3333", "").
		Return(`{"short_id":"tsk-cccc3333","paused":false}`, nil)

	srv := NewServer(m, 30*time.Second)
	cl, err := mcpgoclient.NewInProcessClient(srv)
	require.NoError(t, err)
	defer func() { _ = cl.Close() }()
	ctx := context.Background()
	require.NoError(t, cl.Start(ctx))
	initReq := mcp.InitializeRequest{}
	initReq.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	initReq.Params.ClientInfo = mcp.Implementation{Name: "alias-e2e", Version: "1.0"}
	_, err = cl.Initialize(ctx, initReq)
	require.NoError(t, err)

	call := func(name string, args map[string]any) *mcp.CallToolResult {
		t.Helper()
		req := mcp.CallToolRequest{}
		req.Params.Name = name
		req.Params.Arguments = args
		res, err := cl.CallTool(ctx, req)
		require.NoError(t, err)
		return res
	}
	noticeOf := func(res *mcp.CallToolResult) string {
		t.Helper()
		require.NotEmpty(t, res.Content, "result carries content")
		texts := []string{}
		for _, c := range res.Content {
			if tc, ok := c.(mcp.TextContent); ok {
				texts = append(texts, tc.Text)
			}
		}
		require.NotEmpty(t, texts)
		if len(texts) < 2 {
			return ""
		}
		return texts[1]
	}

	// The ALIAS tool name: the create lands on the canonical client
	// method (the story IS created) and the notice names both names.
	res := call("board_create_task", map[string]any{
		"epic_id": "epc-bbbb2222", "title": "T1", "description": "d", "request_id": "req-1",
	})
	assert.False(t, res.IsError)
	assert.Contains(t, res.Content[0].(mcp.TextContent).Text, "tsk-cccc3333",
		"the alias path creates the story")
	notice := noticeOf(res)
	assert.Contains(t, notice, "DEPRECATED", "alias call carries the deprecation notice")
	assert.Contains(t, notice, "board_create_story", "notice names the canonical tool")
	assert.Contains(t, notice, "v0.46.0", "notice names the removal release")

	// The legacy INPUT KEY under the CANONICAL name: same behavior,
	// same notice discipline.
	res = call("board_pause_story", map[string]any{"task_id": "tsk-cccc3333", "request_id": "req-2"})
	assert.False(t, res.IsError)
	assert.Contains(t, res.Content[0].(mcp.TextContent).Text, "tsk-cccc3333",
		"the legacy key resolves — the pause lands")
	assert.Contains(t, noticeOf(res), "DEPRECATED", "legacy input key carries the deprecation notice")

	// The canonical spelling: no notice anywhere.
	res = call("board_resume_story", map[string]any{"story_id": "tsk-cccc3333"})
	assert.False(t, res.IsError)
	assert.Empty(t, noticeOf(res), "canonical name + canonical key carry no deprecation notice")

	m.AssertExpectations(t)
}

// TestBoardStoryRenameAliases_NoticeRidesErrors — the review round 1
// unhappy tier for the external surface: an alias call whose platform
// leg FAILS still carries the deprecation notice as the second
// content block (IsError set — a deprecated spelling that fails still
// says it is going away).
func TestBoardStoryRenameAliases_NoticeRidesErrors(t *testing.T) {
	m := &MockAPIClient{}
	m.On("BoardPauseStory", mock.Anything, "tsk-missing-1", "").
		Return("", fmt.Errorf("API error 404: not found"))

	srv := NewServer(m, 30*time.Second)
	cl, err := mcpgoclient.NewInProcessClient(srv)
	require.NoError(t, err)
	defer func() { _ = cl.Close() }()
	ctx := context.Background()
	require.NoError(t, cl.Start(ctx))
	initReq := mcp.InitializeRequest{}
	initReq.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	initReq.Params.ClientInfo = mcp.Implementation{Name: "alias-err", Version: "1.0"}
	_, err = cl.Initialize(ctx, initReq)
	require.NoError(t, err)

	req := mcp.CallToolRequest{}
	req.Params.Name = "board_pause_task"
	req.Params.Arguments = map[string]any{"story_id": "tsk-missing-1"}
	res, err := cl.CallTool(ctx, req)
	require.NoError(t, err)
	assert.True(t, res.IsError, "the platform 404 renders an error result")
	require.GreaterOrEqual(t, len(res.Content), 2, "the alias notice rides the error envelope")
	texts := []string{}
	for _, c := range res.Content {
		if tc, ok := c.(mcp.TextContent); ok {
			texts = append(texts, tc.Text)
		}
	}
	assert.Contains(t, texts[0], "API error 404")
	assert.Contains(t, texts[1], "DEPRECATED")
	assert.Contains(t, texts[1], "board_pause_story")
	m.AssertExpectations(t)
}

// TestBoardStoryRenameAliases_LegacyKeyNoticeRidesErrors (review
// round 2's remaining unhappy tier, external side): the CANONICAL
// tool name with the LEGACY input key on a FAILING call still carries
// the key notice (the middleware appends to IsError results — pinned,
// not assumed).
func TestBoardStoryRenameAliases_LegacyKeyNoticeRidesErrors(t *testing.T) {
	m := &MockAPIClient{}
	m.On("BoardMoveStage", mock.Anything, "tsk-paused-1", "done", "", "").
		Return("", fmt.Errorf("API error 409: task_paused"))

	srv := NewServer(m, 30*time.Second)
	cl, err := mcpgoclient.NewInProcessClient(srv)
	require.NoError(t, err)
	defer func() { _ = cl.Close() }()
	ctx := context.Background()
	require.NoError(t, cl.Start(ctx))
	initReq := mcp.InitializeRequest{}
	initReq.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	initReq.Params.ClientInfo = mcp.Implementation{Name: "legacy-err", Version: "1.0"}
	_, err = cl.Initialize(ctx, initReq)
	require.NoError(t, err)

	req := mcp.CallToolRequest{}
	req.Params.Name = "board_move_stage"
	req.Params.Arguments = map[string]any{"task_id": "tsk-paused-1", "to_stage": "done"}
	res, err := cl.CallTool(ctx, req)
	require.NoError(t, err)
	assert.True(t, res.IsError, "the platform guard renders an error result")
	require.GreaterOrEqual(t, len(res.Content), 2, "the legacy-key notice rides the error envelope")
	texts := []string{}
	for _, c := range res.Content {
		if tc, ok := c.(mcp.TextContent); ok {
			texts = append(texts, tc.Text)
		}
	}
	assert.Contains(t, texts[0], "API error 409")
	assert.Contains(t, texts[1], "DEPRECATED")
	assert.Contains(t, texts[1], "story_id")
	m.AssertExpectations(t)
}
