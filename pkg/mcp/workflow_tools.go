// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package mcp

// Epic 64: Workflow & trigger MCP tools for external agents.
//
// Adds workflow_list, workflow_get, workflow_create, workflow_update,
// workflow_run, workflow_status, workflow_cancel, trigger_list,
// trigger_create, trigger_update, trigger_delete to the platform MCP server.

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// --- Tool definitions ---

var workflowListTool = mcp.NewTool("workflow_list",
	mcp.WithDescription("List workflows owned by the authenticated user"),
)

var workflowGetTool = mcp.NewTool("workflow_get",
	mcp.WithDescription("Get a workflow definition by ID"),
	mcp.WithString("workflow_id", mcp.Required(), mcp.Description("Workflow ID")),
)

var workflowCreateTool = mcp.NewTool("workflow_create",
	mcp.WithDescription("Create a new workflow definition. Worked DAG patterns (canonical DAGs across all "+
		"four node types and every trigger wiring, the {{.path}} placeholder rules, inputSchema gotchas) "+
		"live at /sandbox-runtime/docs/workflow-patterns/ — grep '^Description:' there for the catalog."),
	mcp.WithString("name", mcp.Required(), mcp.Description("Workflow name")),
	mcp.WithString("spec_yaml", mcp.Required(), mcp.Description("Workflow DAG spec — a JSON document string or YAML text (single document); stored VERBATIM (validated, never normalized — YAML is not converted)")),
	mcp.WithString("status", mcp.Description("Workflow status: draft (default), active, archived")),
)

var workflowUpdateTool = mcp.NewTool("workflow_update",
	mcp.WithDescription("Update a workflow definition (partial update)"),
	mcp.WithString("workflow_id", mcp.Required(), mcp.Description("Workflow ID")),
	mcp.WithString("name", mcp.Description("New name")),
	mcp.WithString("status", mcp.Description("New status")),
	mcp.WithString("spec_yaml", mcp.Description("New spec — a JSON document string or YAML text (single document)")),
)

var workflowRunTool = mcp.NewTool("workflow_run",
	mcp.WithDescription("Start a workflow run with the given input"),
	mcp.WithString("workflow_id", mcp.Required(), mcp.Description("Workflow ID")),
	mcp.WithObject("input", mcp.Description("Input object for the workflow (must satisfy the workflow's inputSchema)")),
	mcp.WithString("workspace_id", mcp.Description("Override target workspace")),
)

var workflowStatusTool = mcp.NewTool("workflow_status",
	mcp.WithDescription("Get the status of a workflow run"),
	mcp.WithString("run_id", mcp.Required(), mcp.Description("Run ID")),
)

var workflowCancelTool = mcp.NewTool("workflow_cancel",
	mcp.WithDescription("Cancel a running workflow"),
	mcp.WithString("run_id", mcp.Required(), mcp.Description("Run ID")),
)

var triggerListTool = mcp.NewTool("trigger_list",
	mcp.WithDescription("List triggers owned by the authenticated user. Entries may carry "+
		"workflowDeleted: true — a workflow-mode trigger whose target workflow was deleted "+
		"(the workflowId reference was cleared by the delete, so the entry shows no target "+
		"and no routine payload). It looks like a normal trigger, but every fire fails — "+
		"a webhook delivery answers 410 Gone, a cron/schedule fire mints a failed "+
		"trigger_has_no_target fire row (see the fire audit) — detect the flag and delete "+
		"or retarget the trigger (trigger_update with workflowId, or trigger_delete). The "+
		"flag is absent on healthy entries and on payload-bearing targetless entries "+
		"(that ambiguous class is not workflow-deleted). A trigger the platform disabled "+
		"carries disabledReason: destination_not_found / workspace_not_found (a gate "+
		"script's send destination is permanently gone) or consecutive_failures (the "+
		"auto-disable breaker); re-enabling clears it."),
)

var triggerCreateTool = mcp.NewTool("trigger_create",
	mcp.WithDescription("Create a new trigger. For routine mode (no workflow_id), provide workspace_id + prompt. For workflow mode, provide workflow_id. input (object) is the static run input for workflow-mode triggers, validated against the workflow's inputSchema when input_from is \"mapped\"; input_from selects what a fired run's input is: \"envelope\" (default — the system envelope {source, received_at, headers, body}), \"body\" (webhook only — the posted payload becomes the run input), or \"mapped\" (the static input document). Wiring an envelope-mode trigger to a workflow whose schema requires non-envelope fields is rejected with 400 — set input, use input_from \"body\", or relax the schema. script (routine mode only) is an INLINE GATE SCRIPT — a JSON object string {\"language\": \"python\"|\"node\", \"handler\": <source defining handler(input) -> {\"proceed\": <bool>, \"vars\": {<str>: <str>}}>}, NOT a path. It runs in the routine's workspace before every LLM call: proceed=false exits the fire with NO LLM call (cheap deterministic gating — poll checks, thresholds, state diffs); proceed=false plus send {\"to\": <session id | short name in the trigger's workspace | \"role:orchestrator\">, \"message\": <str>} delivers the message straight into that session (send_message semantics, still no LLM call); proceed=true fires the prompt with vars substituted jinja-style ({{key}}) and ALL vars appended as trailing metadata; any script failure or schema-violating return fails CLOSED (failed fire, named error in the audit, no LLM call). Unhandled exceptions count toward auto-disable; a handler wanting a different failure posture on error — quiet (proceed=false) or fail-open (proceed=true) — must catch its own exceptions and return that verdict itself. A script trigger with NO prompt never calls the LLM (gate + side effects). Worked gate-script patterns (external polling, conditional requests, state dedup across fires, failure postures, self-contained action prompts) live at /sandbox-runtime/docs/gate-script-patterns.md. Rejected (400) with workflow_id — a DAG carries its own script nodes."),
	mcp.WithString("name", mcp.Required(), mcp.Description("Trigger name")),
	mcp.WithString("source_type", mcp.Required(), mcp.Description("Source type: cron or webhook")),
	mcp.WithString("source_config", mcp.Required(), mcp.Description("Source config (JSON: {expr,tz} for cron, {} for webhook)")),
	mcp.WithString("workspace_id", mcp.Description("Target workspace (routine mode)")),
	mcp.WithString("workflow_id", mcp.Description("Target workflow (workflow mode)")),
	mcp.WithString("prompt", mcp.Description("Agent prompt template (routine mode). {{key}} tokens substitute from the gate script's vars; {{.input}}/{{.prevResult}}/{{.scriptResult}} stay platform tokens")),
	mcp.WithString("script", mcp.Description("Inline gate script (routine mode only) — a JSON object string {language: \"python\"|\"node\", handler: <inline source defining handler(input) -> {\"proceed\": bool, \"vars\": {str: str}}>}. NOT a path. proceed=false exits with no LLM call; true substitutes vars jinja-style; failures fail closed — unhandled exceptions count toward auto-disable; a handler wanting a different failure posture on error (proceed=false quiet / proceed=true fail-open) must catch its own exceptions and return that verdict itself")),
	mcp.WithString("memory_mode", mcp.Description("Memory mode: none or last_result")),
	mcp.WithString("capture_mode", mcp.Description("Capture mode: errors_only or full")),
	mcp.WithString("preserve_session", mcp.Description("Session preservation: never, always, on_failure")),
	mcp.WithString("input_from", mcp.Description("What a fired run's input is: envelope (default), body (webhook only), or mapped (the static input document)")),
	mcp.WithString("input", mcp.Description("Static run input (workflow mode; a JSON object serialized as a string, ≤ 64 KiB)")),
)

var triggerUpdateTool = mcp.NewTool("trigger_update",
	mcp.WithDescription("Update a trigger (partial update). input_from and input are patchable: an empty input_from keeps the stored mode; an empty input keeps the stored document while the JSON literal null (\"null\") clears it back to no static input. script (the inline gate script) follows the same convention: empty keeps the stored script, \"null\" clears it, and a JSON object string {language, handler} replaces it."),
	mcp.WithString("trigger_id", mcp.Required(), mcp.Description("Trigger ID")),
	mcp.WithBoolean("enabled", mcp.Description("Enable/disable")),
	mcp.WithString("input_from", mcp.Description("Patch the input source: envelope, body (webhook only), or mapped")),
	mcp.WithString("input", mcp.Description("Patch the static run input (a JSON document serialized as a string; \"null\" clears it)")),
	mcp.WithString("script", mcp.Description("Patch the inline gate script (a JSON object string {language, handler}; \"null\" clears it; empty keeps the stored script)")),
)

var triggerDeleteTool = mcp.NewTool("trigger_delete",
	mcp.WithDescription("Delete a trigger"),
	mcp.WithString("trigger_id", mcp.Required(), mcp.Description("Trigger ID")),
)

// --- Tool handlers ---

func (h *handlers) workflowList(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	resp, err := h.client.ListWorkflows(ctx)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to list workflows: %v", err)), nil
	}
	out, _ := json.Marshal(resp)
	return mcp.NewToolResultText(string(out)), nil
}

func (h *handlers) workflowGet(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	workflowID, _ := args["workflow_id"].(string)
	if workflowID == "" {
		return mcp.NewToolResultError("workflow_id is required"), nil
	}
	resp, err := h.client.GetWorkflow(ctx, workflowID)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to get workflow: %v", err)), nil
	}
	out, _ := json.Marshal(resp)
	return mcp.NewToolResultText(string(out)), nil
}

func (h *handlers) workflowCreate(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	name, _ := args["name"].(string)
	specYAML, _ := args["spec_yaml"].(string)
	status, _ := args["status"].(string)
	if name == "" || specYAML == "" {
		return mcp.NewToolResultError("name and spec_yaml are required"), nil
	}
	resp, err := h.client.CreateWorkflow(ctx, name, specYAML, status)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to create workflow: %v", err)), nil
	}
	out, _ := json.Marshal(resp)
	return mcp.NewToolResultText(string(out)), nil
}

func (h *handlers) workflowUpdate(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	workflowID, _ := args["workflow_id"].(string)
	if workflowID == "" {
		return mcp.NewToolResultError("workflow_id is required"), nil
	}
	// Partial-update semantics (#1036): only args the caller supplied
	// are forwarded; omitted args stay nil (keep existing). The API
	// binds pointer fields, so a present-but-empty string is an explicit
	// (invalid) value and a missing arg must not become one.
	var name, status, specYAML *string
	if v, ok := args["name"].(string); ok {
		name = &v
	}
	if v, ok := args["status"].(string); ok {
		status = &v
	}
	if v, ok := args["spec_yaml"].(string); ok {
		specYAML = &v
	}
	resp, err := h.client.UpdateWorkflow(ctx, workflowID, name, status, specYAML)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to update workflow: %v", err)), nil
	}
	out, _ := json.Marshal(resp)
	return mcp.NewToolResultText(string(out)), nil
}

func (h *handlers) workflowRun(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	workflowID, _ := args["workflow_id"].(string)
	if workflowID == "" {
		return mcp.NewToolResultError("workflow_id is required"), nil
	}
	// #1421 r3: the input is an OBJECT (double-encoded strings fail
	// inputSchema enforcement); marshal the map so the client embeds a
	// raw JSON object on the wire.
	input := json.RawMessage("{}")
	if raw, present := args["input"]; present && raw != nil {
		m, ok := raw.(map[string]any)
		if !ok {
			return mcp.NewToolResultError(fmt.Sprintf("input must be an object (got %T) — the run is validated against the workflow's inputSchema", raw)), nil
		}
		if len(m) > 0 {
			b, err := json.Marshal(m)
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("invalid input object: %v", err)), nil
			}
			input = b
		}
	}
	workspaceID, _ := args["workspace_id"].(string)
	resp, err := h.client.RunWorkflow(ctx, workflowID, input, workspaceID)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to start workflow run: %v", err)), nil
	}
	out, _ := json.Marshal(resp)
	return mcp.NewToolResultText(string(out)), nil
}

func (h *handlers) workflowStatus(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	runID, _ := args["run_id"].(string)
	if runID == "" {
		return mcp.NewToolResultError("run_id is required"), nil
	}
	resp, err := h.client.GetWorkflowRunStatus(ctx, runID)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to get run status: %v", err)), nil
	}
	out, _ := json.Marshal(resp)
	return mcp.NewToolResultText(string(out)), nil
}

func (h *handlers) workflowCancel(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	runID, _ := args["run_id"].(string)
	if runID == "" {
		return mcp.NewToolResultError("run_id is required"), nil
	}
	if err := h.client.CancelWorkflowRun(ctx, runID); err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to cancel run: %v", err)), nil
	}
	return mcp.NewToolResultText(`{"canceled":true}`), nil
}

func (h *handlers) triggerList(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	resp, err := h.client.ListTriggers(ctx)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to list triggers: %v", err)), nil
	}
	out, _ := json.Marshal(resp)
	return mcp.NewToolResultText(string(out)), nil
}

func (h *handlers) triggerCreate(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	name, _ := args["name"].(string)
	sourceType, _ := args["source_type"].(string)
	sourceConfig, _ := args["source_config"].(string)
	if name == "" || sourceType == "" {
		return mcp.NewToolResultError("name and source_type are required"), nil
	}
	workspaceID, _ := args["workspace_id"].(string)
	workflowID, _ := args["workflow_id"].(string)
	prompt, _ := args["prompt"].(string)
	memoryMode, _ := args["memory_mode"].(string)
	captureMode, _ := args["capture_mode"].(string)
	preserveSession, _ := args["preserve_session"].(string)
	inputFrom, _ := args["input_from"].(string)
	input, _ := args["input"].(string)
	if input != "" && !json.Valid([]byte(input)) {
		return mcp.NewToolResultError("input must be a valid JSON document"), nil
	}
	script, _ := args["script"].(string)
	if script != "" && !json.Valid([]byte(script)) {
		return mcp.NewToolResultError("script must be a valid JSON object ({\"language\": \"python\"|\"node\", \"handler\": <inline source>})"), nil
	}
	resp, err := h.client.CreateTrigger(ctx, name, sourceType, sourceConfig, workspaceID, workflowID, prompt, memoryMode, captureMode, preserveSession, inputFrom, input, script)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to create trigger: %v", err)), nil
	}
	out, _ := json.Marshal(resp)
	return mcp.NewToolResultText(string(out)), nil
}

func (h *handlers) triggerUpdate(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	triggerID, _ := args["trigger_id"].(string)
	if triggerID == "" {
		return mcp.NewToolResultError("trigger_id is required"), nil
	}
	// enabled is boolean on the wire (#1035): the API binds
	// UpdateTriggerRequest.Enabled *bool. Absent → nil (keep existing).
	var enabled *bool
	if v, ok := args["enabled"].(bool); ok {
		enabled = &v
	}
	// input_from/input: empty string = key absent (keep existing); a
	// non-empty input must be a JSON document ("null" clears the stored
	// static input — the API's key-presence discrimination).
	inputFrom, _ := args["input_from"].(string)
	input, _ := args["input"].(string)
	if input != "" && !json.Valid([]byte(input)) {
		return mcp.NewToolResultError("input must be a valid JSON document"), nil
	}
	script, _ := args["script"].(string)
	if script != "" && !json.Valid([]byte(script)) {
		return mcp.NewToolResultError("script must be a valid JSON object (\"null\" clears the stored script)"), nil
	}
	resp, err := h.client.UpdateTrigger(ctx, triggerID, enabled, inputFrom, input, script)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to update trigger: %v", err)), nil
	}
	out, _ := json.Marshal(resp)
	return mcp.NewToolResultText(string(out)), nil
}

func (h *handlers) triggerDelete(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	triggerID, _ := args["trigger_id"].(string)
	if triggerID == "" {
		return mcp.NewToolResultError("trigger_id is required"), nil
	}
	if err := h.client.DeleteTrigger(ctx, triggerID); err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to delete trigger: %v", err)), nil
	}
	return mcp.NewToolResultText(`{"deleted":true}`), nil
}

// AddWorkflowTools registers the Epic 64 workflow/trigger MCP tools on an
// existing MCPServer. Called by NewServer after registering the base tools.
func AddWorkflowTools(srv *server.MCPServer, h *handlers) {
	srv.AddTools(
		server.ServerTool{Tool: workflowListTool, Handler: h.workflowList},
		server.ServerTool{Tool: workflowGetTool, Handler: h.workflowGet},
		server.ServerTool{Tool: workflowCreateTool, Handler: h.workflowCreate},
		server.ServerTool{Tool: workflowUpdateTool, Handler: h.workflowUpdate},
		server.ServerTool{Tool: workflowRunTool, Handler: h.workflowRun},
		server.ServerTool{Tool: workflowStatusTool, Handler: h.workflowStatus},
		server.ServerTool{Tool: workflowCancelTool, Handler: h.workflowCancel},
		server.ServerTool{Tool: triggerListTool, Handler: h.triggerList},
		server.ServerTool{Tool: triggerCreateTool, Handler: h.triggerCreate},
		server.ServerTool{Tool: triggerUpdateTool, Handler: h.triggerUpdate},
		server.ServerTool{Tool: triggerDeleteTool, Handler: h.triggerDelete},
	)
}
