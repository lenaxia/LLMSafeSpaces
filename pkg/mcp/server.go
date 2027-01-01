// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/lenaxia/llmsafespaces/pkg/session/attachments"
)

// NewServer creates a configured MCP server with all LLMSafeSpaces tools registered.
// Tools are workspace-centric — the sandbox layer is hidden from callers.
func NewServer(client APIClient, defaultTimeout time.Duration) *server.MCPServer {
	h := &handlers{client: client, timeout: defaultTimeout}

	srv := server.NewMCPServer(
		"LLMSafeSpaces",
		"1.0.0",
		server.WithToolCapabilities(true),
	)

	srv.AddTools(
		server.ServerTool{Tool: workspaceCreateTool, Handler: h.workspaceCreate},
		server.ServerTool{Tool: workspaceActivateTool, Handler: h.workspaceActivate},
		server.ServerTool{Tool: workspaceStopTool, Handler: h.workspaceStop},
		server.ServerTool{Tool: workspaceStatusTool, Handler: h.workspaceStatus},
		server.ServerTool{Tool: workspaceRefreshComputeTool, Handler: h.workspaceRefreshCompute},
		server.ServerTool{Tool: sessionCreateTool, Handler: h.sessionCreate},
		server.ServerTool{Tool: sessionMessageTool, Handler: h.sessionMessage},
		server.ServerTool{Tool: sessionHistoryTool, Handler: h.sessionHistory},
		server.ServerTool{Tool: workspaceFileUploadTool, Handler: h.workspaceFileUpload},
		server.ServerTool{Tool: runResolveTool, Handler: h.runResolve},
		server.ServerTool{Tool: credentialCreateTool, Handler: h.credentialCreate},
		server.ServerTool{Tool: credentialListTool, Handler: h.credentialList},
		server.ServerTool{Tool: credentialDeleteTool, Handler: h.credentialDelete},
		server.ServerTool{Tool: bedrockStatusTool, Handler: h.bedrockStatus},
		server.ServerTool{Tool: orgBedrockModelsListTool, Handler: h.orgBedrockModelsList},
		server.ServerTool{Tool: orgBedrockModelsSetTool, Handler: h.orgBedrockModelsSet},
		server.ServerTool{Tool: harnessListTool, Handler: h.harnessList},
		server.ServerTool{Tool: harnessEnabledSetTool, Handler: h.harnessEnabledSet},
		server.ServerTool{Tool: modelListTool, Handler: h.modelList},
		server.ServerTool{Tool: modelSetTool, Handler: h.modelSet},
	)

	// Epic 64: workflow + trigger tools for external agents.
	AddWorkflowTools(srv, h)

	// Task Board (design 0067 §4.3b, #1700): external board_* tools for
	// the owning user — manager actions riding the owner's REST
	// projection; worker actions (heartbeat/throttle) stay agent-side.
	AddBoardTools(srv, h)

	return srv
}

type handlers struct {
	client  APIClient
	timeout time.Duration
}

// --- Tool definitions ---

var workspaceCreateTool = mcp.NewTool("workspace_create",
	mcp.WithDescription("Create a new workspace with a persistent development environment"),
	mcp.WithString("runtime", mcp.Required(), mcp.Description("Runtime (python:3.10, nodejs:18, go:1.21)")),
	// Required: the API's CreateWorkspace validation rejects empty names
	// (422 "workspace name is required") — the schema previously called
	// this optional, so omitting it produced a guaranteed 422 (#880).
	mcp.WithString("name", mcp.Required(), mcp.Description("Workspace name")),
)

var workspaceActivateTool = mcp.NewTool("workspace_activate",
	mcp.WithDescription("Activate a workspace (starts the agent). Required before creating sessions."),
	mcp.WithString("workspace_id", mcp.Required(), mcp.Description("Workspace ID")),
)

var workspaceStopTool = mcp.NewTool("workspace_stop",
	mcp.WithDescription("Stop a workspace (suspends the agent, preserves all files)"),
	mcp.WithString("workspace_id", mcp.Required(), mcp.Description("Workspace ID")),
)

var workspaceStatusTool = mcp.NewTool("workspace_status",
	mcp.WithDescription("Get a workspace's status: phase, conditions, agent health, and the supervisor restart history "+
		"(restart count, last restart reason/verdict/time, suppressed restart count). Useful after an interrupted task — "+
		"an agent restarted by the supervisor explains interrupted work. Under relay-only key delivery, relayCredentials "+
		"carries both credential conditions: delivered (CredentialsDelivered — the pod's last batch carried usable "+
		"credentials; False means AI calls fail) and staged (CredentialsStaged — the controller sealed and handed them off)."),
	mcp.WithString("workspace_id", mcp.Required(), mcp.Description("Workspace ID")),
)

var workspaceRefreshComputeTool = mcp.NewTool("workspace_refresh_compute",
	mcp.WithDescription("Refresh a workspace's compute: re-sync its resource defaults (CPU, memory, security level, storage class) with the platform's current configuration and rebuild the pod so it picks up the latest runtime image version. Use when the workspace is long-lived and its image version or resource requests have drifted from platform defaults."),
	mcp.WithString("workspace_id", mcp.Required(), mcp.Description("Workspace ID")),
)

var sessionCreateTool = mcp.NewTool("session_create",
	mcp.WithDescription("Create a conversation session in an active workspace"),
	mcp.WithString("workspace_id", mcp.Required(), mcp.Description("Workspace ID")),
)

var sessionMessageTool = mcp.NewTool("session_message",
	mcp.WithDescription("Send a message to an agent session and get a response. "+
		"This is a synchronous wrapper: it calls Send and waits for the assistant to complete. "+
		"For long-running tasks, use session_message to start the task, then poll session_history "+
		"to check for the completed response — the sync wait may time out on complex tasks. "+
		"If the agent asks a question or requests permission, the response will indicate a pending "+
		"input request; use run_resolve to answer it. "+
		"Optional files: attachment paths previously returned by workspace_file_upload (max 10); "+
		"they are appended to the message as a v1 manifest the agent reads with its own tools. "+
		"Raw prompts may also reference files directly with manifest lines of the form "+
		"[llmsafespaces:attachment path=\"/workspace/uploads/<uuid>-<name>\" name=\"<name>\"] — "+
		"any trailing block like this in the message is replaced, not duplicated."),
	mcp.WithString("workspace_id", mcp.Required(), mcp.Description("Workspace ID")),
	mcp.WithString("session_id", mcp.Required(), mcp.Description("Session ID — the session's 3-word phrase (preferred; case-insensitive), or (deprecated, one release) the full/hashed id")),
	mcp.WithString("message", mcp.Required(), mcp.Description("The message/prompt to send")),
	mcp.WithArray("files", mcp.WithStringItems(),
		mcp.Description("Optional attachment paths (/workspace/uploads/<uuid>-<name>, max 10, no duplicates); appended to the message as a v1 attachment manifest")),
)

var sessionHistoryTool = mcp.NewTool("session_history",
	mcp.WithDescription("Get the message history of a session"),
	mcp.WithString("workspace_id", mcp.Required(), mcp.Description("Workspace ID")),
	mcp.WithString("session_id", mcp.Required(), mcp.Description("Session ID — the session's 3-word phrase (preferred; case-insensitive), or (deprecated, one release) the full/hashed id")),
)

// --- Tool handlers ---

func (h *handlers) workspaceCreate(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	runtime, _ := args["runtime"].(string)
	if runtime == "" {
		return mcp.NewToolResultError("runtime is required"), nil
	}

	apiReq := CreateWorkspaceReq{
		Runtime: runtime,
		Name:    strArg(args, "name"),
	}

	resp, err := h.client.CreateWorkspace(ctx, apiReq)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to create workspace: %v", err)), nil
	}

	out, _ := json.Marshal(resp)
	return mcp.NewToolResultText(string(out)), nil
}

func (h *handlers) workspaceActivate(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	workspaceID, _ := args["workspace_id"].(string)
	if workspaceID == "" {
		return mcp.NewToolResultError("workspace_id is required"), nil
	}

	resp, err := h.client.ActivateWorkspace(ctx, workspaceID)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to activate workspace: %v", err)), nil
	}

	out, _ := json.Marshal(resp)
	return mcp.NewToolResultText(string(out)), nil
}

func (h *handlers) workspaceStop(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	workspaceID, _ := args["workspace_id"].(string)
	if workspaceID == "" {
		return mcp.NewToolResultError("workspace_id is required"), nil
	}

	if err := h.client.SuspendWorkspace(ctx, workspaceID); err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to stop workspace: %v", err)), nil
	}

	return mcp.NewToolResultText(fmt.Sprintf("Workspace %s stopped (files preserved)", workspaceID)), nil
}

// workspaceStatus (#1760): the supervisor restart history rides the
// same REST service layer as GET /workspaces/:id/status — no separate
// path. The raw DTO is re-serialized compact so new fields flow
// without a tool re-pin.
func (h *handlers) workspaceStatus(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	workspaceID, _ := args["workspace_id"].(string)
	if workspaceID == "" {
		return mcp.NewToolResultError("workspace_id is required"), nil
	}

	raw, err := h.client.GetWorkspaceStatus(ctx, workspaceID)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to get workspace status: %v", err)), nil
	}

	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to encode workspace status: %v", err)), nil
	}
	return mcp.NewToolResultText(buf.String()), nil
}

func (h *handlers) workspaceRefreshCompute(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	workspaceID, _ := args["workspace_id"].(string)
	if workspaceID == "" {
		return mcp.NewToolResultError("workspace_id is required"), nil
	}

	resp, err := h.client.RefreshWorkspace(ctx, workspaceID)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to refresh workspace compute: %v", err)), nil
	}

	return mcp.NewToolResultText(fmt.Sprintf(
		"Workspace %s compute refreshed; pod rebuilding with current defaults and latest image version (restartGeneration %d)",
		workspaceID, resp.RestartGeneration)), nil
}

func (h *handlers) sessionCreate(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	workspaceID, _ := args["workspace_id"].(string)
	if workspaceID == "" {
		return mcp.NewToolResultError("workspace_id is required"), nil
	}

	resp, err := h.client.CreateSession(ctx, workspaceID)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to create session: %v", err)), nil
	}

	out, _ := json.Marshal(resp)
	// #1816 degraded-window parity with agentd's create_session: the
	// API's registration-degraded fallback ships the harness id in
	// sessionId AND echoes it in deprecatedSessionId — the platform
	// MCP result FLAGs it (never silently raw) and carries the
	// address-by-phrase guidance as a second content block.
	if resp != nil && resp.DeprecatedSessionID != "" {
		flagged := sessionCreateResult{
			SessionID:           resp.ID,
			DeprecatedSessionID: resp.DeprecatedSessionID,
			SessionIDDeprecated: true,
		}
		out, _ = json.Marshal(flagged)
		return newToolResultTextWithNotice(string(out),
			"DEPRECATED: this session was registered without a phrase (platform seam unavailable); "+
				"the full id shown is a degraded fallback — address the session by its 3-word phrase "+
				"once the platform converges (re-list sessions)."), nil
	}
	return mcp.NewToolResultText(string(out)), nil
}

// sessionCreateResult is session_create's flagged degraded output: the
// harness id rides sessionId with the explicit deprecated marker set
// (#1816 — degraded rows surface flagged, never silently wrong).
type sessionCreateResult struct {
	SessionID           string `json:"sessionId"`
	DeprecatedSessionID string `json:"deprecatedSessionId,omitempty"`
	SessionIDDeprecated bool   `json:"session_id_deprecated"`
}

// newToolResultTextWithNotice appends the §2 deprecation notice as a
// SECOND text content block (#1816): the tool's payload shape stays
// byte-compatible for consumers reading the first block, while the
// notice stays model-visible — parity with the REST Deprecation/Sunset
// headers and agentd's envelope note. The error twin keeps isError
// set so clients still classify the result as a failure.
func newToolResultTextWithNotice(text, notice string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: contentWithNotice(text, notice),
	}
}

// newToolResultErrorWithNotice is the ERROR-path twin: the failure text
// first, the notice second ("" notice = a plain single-block error).
func newToolResultErrorWithNotice(text, notice string) *mcp.CallToolResult {
	res := &mcp.CallToolResult{
		IsError: true,
		Content: contentWithNotice(text, notice),
	}
	return res
}

func contentWithNotice(text, notice string) []mcp.Content {
	content := []mcp.Content{mcp.NewTextContent(text)}
	if notice != "" {
		content = append(content, mcp.NewTextContent(notice))
	}
	return content
}

func (h *handlers) sessionMessage(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	workspaceID, _ := args["workspace_id"].(string)
	sessionID, _ := args["session_id"].(string)
	message, _ := args["message"].(string)
	// r2 f3: the §2 notice rides EVERY error arm once a deprecated-form
	// session id is in hand — REST's Deprecation/Sunset pair attaches
	// in middleware BEFORE handler validation; early validation errors
	// must not be the exception.
	notice := sessionRefDeprecationNotice(sessionID)

	if workspaceID == "" {
		return newToolResultErrorWithNotice("workspace_id is required", notice), nil
	}
	if sessionID == "" {
		return mcp.NewToolResultError("session_id is required"), nil
	}
	if message == "" {
		return newToolResultErrorWithNotice("message is required", notice), nil
	}

	composed := message
	files := stringSliceArg(args, "files")
	if len(files) > 0 {
		var cerr error
		composed, cerr = attachments.Compose(message, files)
		if cerr != nil {
			return newToolResultErrorWithNotice(fmt.Sprintf("invalid files: %v", cerr), notice), nil
		}
	}
	if len(composed) > maxMessageSize {
		if len(files) > 0 {
			return newToolResultErrorWithNotice(fmt.Sprintf(
				"message too large (%d bytes including attachment manifest, max %d)", len(composed), maxMessageSize), notice), nil
		}
		return newToolResultErrorWithNotice(fmt.Sprintf("message too large (%d bytes, max %d)", len(composed), maxMessageSize), notice), nil
	}

	response, err := h.client.SendMessage(ctx, workspaceID, sessionID, composed, h.timeout)
	if err != nil {
		// #1816 §2 parity rides ERRORS too (REST's Deprecation/Sunset
		// pair rides error responses; agentd covers its error
		// envelope) — a deprecated-form ref that fails still tells
		// the caller the address form is going away.
		return newToolResultErrorWithNotice(fmt.Sprintf("failed to send message: %v", err), notice), nil
	}

	// #1816 §2 parity: a deprecated-form session ref (full/hashed id)
	// carries the one-release deprecation notice as a second content
	// block — the MCP twin of the REST Deprecation/Sunset headers.
	if note := notice; note != "" {
		return newToolResultTextWithNotice(response, note), nil
	}
	return mcp.NewToolResultText(response), nil
}

func (h *handlers) sessionHistory(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	workspaceID, _ := args["workspace_id"].(string)
	sessionID, _ := args["session_id"].(string)
	// r2 f3 (session_message's twin): every error arm carries the
	// notice once a deprecated-form session id is in hand.
	notice := sessionRefDeprecationNotice(sessionID)

	if workspaceID == "" {
		return newToolResultErrorWithNotice("workspace_id is required", notice), nil
	}
	if sessionID == "" {
		return mcp.NewToolResultError("session_id is required"), nil
	}

	msgs, err := h.client.GetHistory(ctx, workspaceID, sessionID)
	if err != nil {
		// #1816 §2 parity (session_message's twin): the notice rides
		// the error path here too.
		return newToolResultErrorWithNotice(fmt.Sprintf("failed to get history: %v", err), notice), nil
	}

	out, _ := json.Marshal(msgs)
	// #1816 §2 parity (session_message's twin): deprecated-form inputs
	// carry the notice; the payload shape stays byte-compatible.
	if note := sessionRefDeprecationNotice(sessionID); note != "" {
		return newToolResultTextWithNotice(string(out), note), nil
	}
	return mcp.NewToolResultText(string(out)), nil
}

func strArg(args map[string]any, key string) string {
	v, _ := args[key].(string)
	return v
}

func boolArg(args map[string]any, key string) (bool, bool) {
	v, ok := args[key].(bool)
	return v, ok
}

func stringSliceArg(args map[string]any, key string) []string {
	raw, _ := args[key].([]any)
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		s, _ := v.(string)
		out = append(out, s)
	}
	return out
}

// run_resolve (US-65.7): unified tool for resolving any pending input
// request (question or permission). Collapses session_question_reply,
// session_question_reject, and session_permission_reply into one tool
// that matches the Adapter's unified InputRequest contract.
var runResolveTool = mcp.NewTool("run_resolve",
	mcp.WithDescription("Resolve a pending input request (question or permission) from the agent. "+
		"Use this when the agent asks a question or requests permission during a session. "+
		"Request IDs conform to the generic contract [a-zA-Z0-9._-]{1,128}. Prefixed IDs dispatch by the agent's prefix; any conforming ID dispatches by the reply's shape (a NON-EMPTY JSON array of arrays answers a question; once/always/reject answers a permission; reject alone dismisses)."),
	mcp.WithString("workspace_id", mcp.Required(), mcp.Description("Workspace ID")),
	mcp.WithString("request_id", mcp.Required(), mcp.Description("Request ID (generic contract [a-zA-Z0-9._-]{1,128}; prefixed IDs dispatch by prefix, others by reply shape)")),
	mcp.WithString("reply", mcp.Required(), mcp.Description(
		"For questions: JSON array of answers, e.g. [[\"option1\"]]. "+
			"For permissions: 'once', 'always', or 'reject'.")),
	mcp.WithString("message", mcp.Description("Optional message to send with the reply")),
)

// requestIDValidMCP mirrors the client's generic-contract check.
func requestIDValidMCP(id string) bool { return requestIDValid(id) }

// runResolve (US-65.7): unified handler that routes to question or
// permission resolution. Prefixed ids dispatch by the agent's prefix
// convention; CONFORMING unprefixed ids dispatch by the reply's shape
// (a JSON array of arrays → question; the permission vocabulary →
// permission; "reject" → the question-reject dismiss default, matching
// the actor's probe order). IDs are validated against the platform's
// GENERIC request-ID contract (#1302 item 3) — the same one the REST
// handlers enforce.
func (h *handlers) runResolve(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	workspaceID := strArg(args, "workspace_id")
	requestID := strArg(args, "request_id")
	reply := strArg(args, "reply")

	if workspaceID == "" || requestID == "" || reply == "" {
		return mcp.NewToolResultError("workspace_id, request_id, and reply are required"), nil
	}
	// One generic-contract gate for every branch (the HTTP client
	// re-validates; this keeps the mocked-client surface honest too).
	if !requestIDValidMCP(requestID) {
		return mcp.NewToolResultError("invalid request ID (the generic contract: [a-zA-Z0-9._-]{1,128}, no '..')"), nil
	}

	msg := strArg(args, "message")

	switch {
	case strings.HasPrefix(requestID, "que_"):
		if reply == "reject" {
			if err := h.client.QuestionReject(ctx, workspaceID, requestID); err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("failed to reject question: %v", err)), nil
			}
			return mcp.NewToolResultText("Question rejected"), nil
		}
		var answers [][]string
		if err := json.Unmarshal([]byte(reply), &answers); err != nil || len(answers) == 0 {
			return mcp.NewToolResultError("for questions, reply must be a non-empty JSON array of string arrays (e.g. [[\"answer\"]]) or 'reject'"), nil
		}
		if err := h.client.QuestionReply(ctx, workspaceID, requestID, answers); err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("failed to reply to question: %v", err)), nil
		}
		return mcp.NewToolResultText("Question answered"), nil

	case strings.HasPrefix(requestID, "per_"):
		validReplies := map[string]bool{"once": true, "always": true, "reject": true}
		if !validReplies[reply] {
			return mcp.NewToolResultError("for permissions, reply must be 'once', 'always', or 'reject'"), nil
		}
		if err := h.client.PermissionReply(ctx, workspaceID, requestID, reply, msg); err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("failed to reply to permission request: %v", err)), nil
		}
		return mcp.NewToolResultText(fmt.Sprintf("Permission %s", reply)), nil

	default:
		// 4a-2 r3 (#1302): a conforming id with no known prefix is
		// agent-agnostic — dispatch by reply shape (the top-level gate
		// already validated the ID).
		if reply == "reject" {
			if err := h.client.QuestionReject(ctx, workspaceID, requestID); err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("failed to reject question: %v", err)), nil
			}
			return mcp.NewToolResultText("Question rejected"), nil
		}
		var answers [][]string
		if err := json.Unmarshal([]byte(reply), &answers); err == nil && len(answers) > 0 {
			if err := h.client.QuestionReply(ctx, workspaceID, requestID, answers); err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("failed to reply to question: %v", err)), nil
			}
			return mcp.NewToolResultText("Question answered"), nil
		}
		if reply == "once" || reply == "always" {
			if err := h.client.PermissionReply(ctx, workspaceID, requestID, reply, msg); err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("failed to reply to permission request: %v", err)), nil
			}
			return mcp.NewToolResultText(fmt.Sprintf("Permission %s", reply)), nil
		}
		return mcp.NewToolResultError("reply must be a non-empty JSON array of string arrays (questions), 'once'/'always'/'reject' (permissions), or 'reject' (dismiss)"), nil
	}
}

// validCredentialKinds is the set of SDK-class values advertised on the
// credential_create tool schema. It is a local mirror of
// pkg/secrets.ValidKinds: the MCP server binary deliberately does not depend
// on pkg/secrets, so the enum is duplicated here and pinned to the canonical
// list by TestValidCredentialKinds_MatchesSecretsValidKinds. Update both
// together when a new provider class is added.
var validCredentialKinds = []string{
	"openai",
	"anthropic",
	"google",
	"opencode",
	"bedrock",
	"azure_openai",
	"vertex",
	"cohere",
	"mistral",
	"perplexity",
	"groq",
	"xai",
	"openrouter",
	"together",
	"openai_compatible",
}

var credentialCreateTool = mcp.NewTool("credential_create",
	mcp.WithDescription("Create an LLM provider credential. Optionally bind to a workspace."),
	mcp.WithString("kind", mcp.Required(), mcp.Enum(validCredentialKinds...),
		mcp.Description("SDK class that selects the adapter the agent loads (openai, anthropic, google, openai_compatible, ...)")),
	mcp.WithString("slug", mcp.Required(),
		mcp.Description("Per-owner unique identity: lowercase alphanumeric and hyphens, 1-64 chars, no leading/trailing hyphen. Becomes the agent-config.json provider key")),
	mcp.WithString("api_key", mcp.Required(), mcp.Description("Provider API key")),
	mcp.WithString("name", mcp.Description("Optional credential display name (defaults to the slug)")),
	mcp.WithString("base_url", mcp.Description("Optional custom base URL for the provider")),
	mcp.WithString("default_model", mcp.Description("Optional default model ID (e.g. anthropic/claude-sonnet-4-5)")),
	mcp.WithString("workspace_id", mcp.Description("If set, auto-binds the credential to this workspace")),
)

var credentialListTool = mcp.NewTool("credential_list",
	mcp.WithDescription("List configured LLM provider credentials (names and IDs, never values)"),
)

var credentialDeleteTool = mcp.NewTool("credential_delete",
	mcp.WithDescription("Delete an LLM provider credential"),
	mcp.WithString("credential_id", mcp.Required(), mcp.Description("Credential ID to delete")),
)

var bedrockStatusTool = mcp.NewTool("bedrock_status",
	mcp.WithDescription("Report the platform's AWS Bedrock-via-IRSA configuration: whether it is enabled, whether the admin credential is currently seeded, the allowlisted model IDs, the AWS region, and the IRSA role ARN workspace pods assume. Admin-only — requires the caller's session to have the admin role; a non-admin caller gets the same 403 the underlying REST endpoint returns."),
)

var orgBedrockModelsListTool = mcp.NewTool("org_bedrock_models_list",
	mcp.WithDescription("List the Bedrock model IDs an org could allow (the platform's real, CDK/IAM-derived invokable set), and the org's current allowed-model subset if one is configured. Pair with org_bedrock_models_set to narrow the set for an org. Org-admin — requires the caller's session to be an admin of the given org."),
	mcp.WithString("org_id", mcp.Required(), mcp.Description("Org ID")),
)

var orgBedrockModelsSetTool = mcp.NewTool("org_bedrock_models_set",
	mcp.WithDescription("Set the org's Bedrock model subset: which of the platform's real, CDK/IAM-derived invokable Bedrock models this org's members may use. Can only narrow within that set, never widen beyond it — a model ID outside the set is rejected with an error naming it. Writes through the org's generic allowed_models policy (the same mechanism org_bedrock_models_list reads candidates for), so this also replaces any NON-Bedrock entries previously set there; pass the full desired list, not a delta. An empty list disables every model for the org (explicit, not the same as 'no restriction'). Org-admin on a Business+ plan."),
	mcp.WithString("org_id", mcp.Required(), mcp.Description("Org ID")),
	mcp.WithArray("model_ids", mcp.Required(), mcp.WithStringItems(),
		mcp.Description("Full desired list of allowed Bedrock model IDs (and any other allowed model IDs for the org, non-Bedrock included — this replaces the whole allowed_models policy value)")),
)

var modelListTool = mcp.NewTool("model_list",
	mcp.WithDescription("List available models for a workspace (requires workspace to be active)"),
	mcp.WithString("workspace_id", mcp.Required(), mcp.Description("Workspace ID")),
)

var modelSetTool = mcp.NewTool("model_set",
	mcp.WithDescription("Set the default model for a workspace"),
	mcp.WithString("workspace_id", mcp.Required(), mcp.Description("Workspace ID")),
	mcp.WithString("model", mcp.Required(), mcp.Description("Model ID (e.g. anthropic/claude-sonnet-4-5)")),
)

// --- Credential & Model handlers ---

func (h *handlers) credentialCreate(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	kind := strArg(args, "kind")
	slug := strArg(args, "slug")
	apiKey := strArg(args, "api_key")
	if kind == "" || slug == "" || apiKey == "" {
		return mcp.NewToolResultError("kind, slug, and api_key are required"), nil
	}

	resp, err := h.client.CreateCredential(ctx, CreateCredentialReq{
		Name:        strArg(args, "name"),
		Kind:        kind,
		Slug:        slug,
		APIKey:      apiKey,
		BaseURL:     strArg(args, "base_url"),
		Default:     strArg(args, "default_model"),
		WorkspaceID: strArg(args, "workspace_id"),
	})
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to create credential: %v", err)), nil
	}

	out, _ := json.Marshal(resp)
	return mcp.NewToolResultText(string(out)), nil
}

func (h *handlers) credentialList(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	creds, err := h.client.ListCredentials(ctx)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to list credentials: %v", err)), nil
	}
	out, _ := json.Marshal(creds)
	return mcp.NewToolResultText(string(out)), nil
}

func (h *handlers) credentialDelete(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	credID := strArg(args, "credential_id")
	if credID == "" {
		return mcp.NewToolResultError("credential_id is required"), nil
	}

	if err := h.client.DeleteCredential(ctx, credID); err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to delete credential: %v", err)), nil
	}
	return mcp.NewToolResultText(fmt.Sprintf("Credential %s deleted", credID)), nil
}

func (h *handlers) bedrockStatus(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	status, err := h.client.GetBedrockStatus(ctx)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to get bedrock status: %v", err)), nil
	}
	out, _ := json.Marshal(status)
	return mcp.NewToolResultText(string(out)), nil
}

func (h *handlers) orgBedrockModelsList(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	orgID := strArg(args, "org_id")
	if orgID == "" {
		return mcp.NewToolResultError("org_id is required"), nil
	}

	resp, err := h.client.GetBedrockCandidateModels(ctx, orgID)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to list bedrock candidate models: %v", err)), nil
	}
	out, _ := json.Marshal(resp)
	return mcp.NewToolResultText(string(out)), nil
}

func (h *handlers) orgBedrockModelsSet(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	orgID := strArg(args, "org_id")
	if orgID == "" {
		return mcp.NewToolResultError("org_id is required"), nil
	}
	rawModelIDs, ok := args["model_ids"].([]any)
	if !ok {
		return mcp.NewToolResultError("model_ids is required and must be an array of strings"), nil
	}
	modelIDs := make([]string, 0, len(rawModelIDs))
	for _, v := range rawModelIDs {
		s, ok := v.(string)
		if !ok {
			return mcp.NewToolResultError("model_ids must be an array of strings"), nil
		}
		modelIDs = append(modelIDs, s)
	}

	if err := h.client.SetOrgBedrockModels(ctx, orgID, modelIDs); err != nil {
		// Surfaces the server's 400 body verbatim (error, rejected,
		// invokableModels, detail — truncated at 512 bytes by
		// doJSONHeaders' error-sanitization) when the caller tried to
		// widen beyond the CDK-derived allowlist — this is the
		// expected, actionable error shape for that case, not a bug.
		// The richer fields (not just a bare "error" string) matter
		// here: this is a user-facing admin action, so the response
		// names the real invokable set directly rather than making the
		// caller guess or re-query org_bedrock_models_list.
		return mcp.NewToolResultError(fmt.Sprintf("failed to set org bedrock models: %v", err)), nil
	}
	out, _ := json.Marshal(map[string]any{"orgId": orgID, "allowedModels": modelIDs})
	return mcp.NewToolResultText(string(out)), nil
}

func (h *handlers) modelList(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	workspaceID := strArg(args, "workspace_id")
	if workspaceID == "" {
		return mcp.NewToolResultError("workspace_id is required"), nil
	}

	models, err := h.client.ListModels(ctx, workspaceID)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to list models: %v", err)), nil
	}
	return mcp.NewToolResultText(string(models)), nil
}

func (h *handlers) modelSet(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	workspaceID := strArg(args, "workspace_id")
	model := strArg(args, "model")
	if workspaceID == "" || model == "" {
		return mcp.NewToolResultError("workspace_id and model are required"), nil
	}

	if err := h.client.SetModel(ctx, workspaceID, model); err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to set model: %v", err)), nil
	}
	return mcp.NewToolResultText(fmt.Sprintf("Model set to %s", model)), nil
}
