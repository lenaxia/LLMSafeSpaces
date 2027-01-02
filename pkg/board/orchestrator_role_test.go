// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// orchestrator_role_test.go — the built-in `orchestrator` platform
// role's definition (the charter a workspace-assigned orchestrator
// session runs on, on BOTH harnesses — see orchestrator_role.go).
// Pins: the slug/name verbatim, the charter's required sections, the
// exact tool names it instructs (each cross-checked against the
// verified tool map of story tsk-able-varnish-blooms), its length
// budget, and the customer-neutral rule (no codebase-specific rules —
// the role ships to every workspace).

func TestOrchestratorRole_SlugAndNamePinned(t *testing.T) {
	assert.Equal(t, "orchestrator", OrchestratorRoleSlug, "the slug is pinned verbatim (the workspace-role / stagePersonas reference)")
	assert.Equal(t, "Orchestrator", OrchestratorRoleName, "the display name is pinned verbatim")
	assert.NotEmpty(t, OrchestratorRoleDescription)
	assert.NotEmpty(t, strings.TrimSpace(OrchestratorRoleSystemPrompt))
}

// TestOrchestratorRole_CharterCoversRequiredSections — every bullet of
// the story's charter spec has a section, and the worker-safety
// preamble comes first (the workspace role reaches EVERY session in the
// workspace, including spawned workers — toolmap TL;DR #2).
func TestOrchestratorRole_CharterCoversRequiredSections(t *testing.T) {
	p := OrchestratorRoleSystemPrompt
	sections := []string{
		"## 0. Read this first: are you the orchestrator?",
		"## 1. Identity",
		"## 2. Choosing how to delegate",
		"## 3. Never block your own thread",
		"## 4. Board discipline",
		"## 5. Resource discipline on the shared pod",
		"## 6. Communication",
		"## 7. Harness differences",
	}
	last := -1
	for _, s := range sections {
		i := strings.Index(p, s)
		require.GreaterOrEqual(t, i, 0, "charter section %q is present", s)
		assert.Greater(t, i, last, "section %q is in order", s)
		last = i
	}

	// Content anchors for each required bullet.
	for _, phrase := range []string{
		"claim token",         // worker-safety: a claimed worker ignores this charter
		"You plan, delegate,", // identity
		"do **not** do long implementation work yourself",
		"Use the **Sprint Board first.**", // delegation order
		"when the board is the wrong fit",
		"Short, bounded lookups", // subagents: bounded lookups only
		"**No sleep-polling.**",  // never block
		"**No long foreground commands.**",
		"directly in `/exchange`, no subdirectories", // payload → validate → dry-run → import
		"`dryRun:true`",
		"Workers never merge. You do.",
		"revert just the fix",           // revert-the-fix spot check
		"/sys/fs/cgroup/memory.current", // resource gate
		"Cap concurrent heavy lanes",
		"One git worktree per lane",
		"Ask the user only when you are genuinely blocked", // communication
		"Record decisions",
		"**Gaps on pi, and what to do instead:**", // per-harness section
	} {
		assert.Contains(t, p, phrase, "charter covers %q", phrase)
	}
}

// toolmapPlatformTools is the llmsafespaces MCP catalog the tool map
// verified as available on BOTH harnesses (tool map of story tsk-able-varnish-blooms, §2.2) — the
// subset this charter may name. Any snake_case tool-looking name the
// charter backticks must be one of these or a known config key, so an
// invented or misspelled tool name fails here.
var toolmapPlatformTools = map[string]bool{
	"board_list_projects": true, "board_list": true, "board_health": true, "board_read": true,
	"board_get_config": true, "board_set_config": true, "board_validate_file": true, "board_import_plan": true,
	"board_create_project": true, "board_update_project": true, "board_adopt_project": true,
	"board_create_epic": true, "board_update_epic": true, "board_delete_epic": true,
	"board_create_story": true, "board_update_story": true, "board_delete_story": true, "board_delete_stories": true,
	"board_add_dependency": true, "board_remove_dependency": true,
	"board_epic_activate": true, "board_epic_pause": true, "board_epic_archive": true, "board_epic_unarchive": true,
	"board_project_pause": true, "board_project_resume": true, "board_project_archive": true, "board_project_unarchive": true,
	"board_pause_story": true, "board_resume_story": true, "board_rearm_story": true, "board_depose_story": true,
	"board_move_stage": true, "board_move_stage_bulk": true, "board_ack_epic_wrapup": true,
	"board_heartbeat": true, "board_wait": true, "board_report_throttle": true,
	"board_record_verdict": true, "board_record_wrapup_verdict": true,
	"subscribe_board": true, "unsubscribe_board": true, "list_subscriptions": true,
	"create_session": true, "send_message": true, "subscribe_session": true, "unsubscribe_session": true,
	"session_list": true, "session_read": true, "session_metadata": true, "abort_session": true,
	"session_archive": true, "session_archive_bulk": true, "delete_session": true, "session_delete_bulk": true,
	"session_get_orchestrator": true, "session_set_orchestrator": true,
	"rename_session": true, "compact": true, "call_with_model": true, "list_models": true, "get_datetime": true,
	"trigger_create": true, "trigger_update": true, "trigger_delete": true, "trigger_list": true, "trigger_fires": true,
	"workflow_create": true, "workflow_update": true, "workflow_delete": true, "workflow_list": true,
	"workflow_run": true, "workflow_runs": true,
	"refresh_workspace": true, "secrets_resync": true, "feature_status": true, "rename_workspace": true,
	"dev_preview_url": true, "dev_preview_headers": true,
}

// TestOrchestratorRole_ToolNamesMatchToolmap — the charter names real
// tools, attributed to the harness the tool map says carries them.
func TestOrchestratorRole_ToolNamesMatchToolmap(t *testing.T) {
	p := OrchestratorRoleSystemPrompt

	// The platform tools the charter must instruct (all ✓ both).
	for _, tool := range []string{
		"board_validate_file", "board_import_plan", "board_epic_activate", "subscribe_board",
		"subscribe_session", "create_session", "session_read", "send_message", "board_read",
		"board_health", "board_update_story", "board_rearm_story", "board_depose_story",
		"board_record_verdict", "board_move_stage", "board_set_config", "board_add_dependency",
		"trigger_create", "board_wait", "list_subscriptions", "abort_session", "session_metadata",
		"refresh_workspace", "compact", "session_get_orchestrator", "session_set_orchestrator",
	} {
		require.True(t, toolmapPlatformTools[tool], "test list drift: %s is not in the tool map", tool)
		assert.Contains(t, p, "`"+tool, "charter instructs %s", tool)
	}

	// Every backticked snake_case name is a tool-map tool (or a known
	// non-tool token) — no invented tool names.
	nonTools := map[string]bool{
		"session_hung": true, "generation_unhealthy": true, // wake kinds
	}
	re := regexp.MustCompile("`([a-z]+(?:_[a-z]+)+)")
	for _, m := range re.FindAllStringSubmatch(p, -1) {
		// The opencode direct form carries the server prefix.
		name := strings.TrimPrefix(m[1], "llmsafespaces_")
		if nonTools[name] {
			continue
		}
		assert.True(t, toolmapPlatformTools[name], "charter names %q, which the tool map does not list", name)
	}

	// The per-harness call forms (toolmap §2.1, TL;DR #4).
	assert.Contains(t, p, "`llmsafespaces_<tool>`", "opencode direct call form")
	assert.Contains(t, p, "`tools.llmsafespaces.<tool>({...})`", "opencode Code Mode call form (execute)")
	assert.Contains(t, p, "`tools.mcp__llmsafespaces__<tool>({...})`", "pi codemode call form")
	assert.Contains(t, p, "`codemode`")
	assert.Contains(t, p, "`execute`")

	// opencode-native tools are attributed to opencode, with the pi
	// fallback stated (toolmap §2.3 / §3).
	assert.Contains(t, p, "opencode `subagent` only")
	assert.Contains(t, p, "opencode\n  `shell` with `background:true`")
	assert.Contains(t, p, "opencode `automation.create`")
	assert.Contains(t, p, "| `subagent` (short lookups) | none |")
	assert.Contains(t, p, "| `shell` with `background:true` | `bash` only blocks |")
	assert.Contains(t, p, "| `automation.create` timers | none |")
	assert.Contains(t, p, "| `compact` with a `model` override | refused |")
	assert.Contains(t, p, "use the task tool instead", "the pi override of opencode-only tool-description advice")
}

// TestOrchestratorRole_ReadableAndCustomerNeutral — the charter is a
// readable 150–300 lines, and carries no LLMSafeSpaces-codebase rules
// (it ships to every customer workspace).
func TestOrchestratorRole_ReadableAndCustomerNeutral(t *testing.T) {
	lines := strings.Count(OrchestratorRoleSystemPrompt, "\n") + 1
	assert.GreaterOrEqual(t, lines, 150, "charter is not a stub")
	assert.LessOrEqual(t, lines, 300, "charter is not a wall")
	for _, forbidden := range []string{
		"README-LLM", "lenaxia", "pkg/", "api/internal", "worklog", "repolint", "llmsafespaces/",
	} {
		assert.NotContains(t, OrchestratorRoleSystemPrompt, forbidden,
			"customer-neutral: no codebase-specific reference %q", forbidden)
	}
}
