// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package mcp implements the LLMSafeSpaces MCP server.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/shortid"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

const (
	// maxResponseBody limits API response reads to 10MB to prevent OOM.
	maxResponseBody = 10 * 1024 * 1024
	// maxSSELineSize limits individual SSE event lines to 1MB.
	maxSSELineSize = 1 * 1024 * 1024
	// maxSSETotal limits total accumulated SSE content to 50MB.
	maxSSETotal = 50 * 1024 * 1024
	// requestTimeout is the default per-request timeout for non-SSE API calls.
	requestTimeout = 30 * time.Second
	// maxMessageSize limits the message body sent to session_message.
	maxMessageSize = 1 * 1024 * 1024 // 1MB
)

// validID matches safe identifiers (alphanumeric, hyphens, dots, underscores, max 253 chars).
// Underscores are required for opencode IDs (ses_abc, que_xyz, per_123).
var validID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._\-]{0,252}$`)

// validateID checks that an ID is safe to embed in a URL path.
func validateID(id, fieldName string) error {
	if id == "" {
		return fmt.Errorf("%s is required", fieldName)
	}
	if !validID.MatchString(id) {
		return fmt.Errorf("%s contains invalid characters", fieldName)
	}
	return nil
}

// APIClient defines the interface for calling the LLMSafeSpaces REST API.
// All operations are workspace-centric — the sandbox layer is internal.
type APIClient interface {
	CreateWorkspace(ctx context.Context, req CreateWorkspaceReq) (*WorkspaceResp, error)
	ActivateWorkspace(ctx context.Context, workspaceID string) (*ActivateResp, error)
	SuspendWorkspace(ctx context.Context, workspaceID string) error
	RefreshWorkspace(ctx context.Context, workspaceID string) (*RefreshWorkspaceResp, error)
	// GetWorkspaceStatus (#1760) fetches the workspace status DTO from
	// the same REST layer the API serves (GET /workspaces/:id/status) —
	// phase, conditions, agent health, and the supervisor restart slice.
	GetWorkspaceStatus(ctx context.Context, workspaceID string) (json.RawMessage, error)
	CreateSession(ctx context.Context, workspaceID string) (*SessionResp, error)
	GetHistory(ctx context.Context, workspaceID, sessionID string) ([]Message, error)
	SendMessage(ctx context.Context, workspaceID, sessionID, message string, timeout time.Duration) (string, error)
	UploadFile(ctx context.Context, workspaceID, filename string, content []byte) (*UploadResp, error)

	// Agent input — question & permission replies (Epic 16 US-16.6)
	QuestionReply(ctx context.Context, workspaceID, requestID string, answers [][]string) error
	QuestionReject(ctx context.Context, workspaceID, requestID string) error
	PermissionReply(ctx context.Context, workspaceID, requestID, reply, message string) error

	// Credential management
	CreateCredential(ctx context.Context, req CreateCredentialReq) (*CredentialResp, error)
	ListCredentials(ctx context.Context) ([]CredentialResp, error)
	DeleteCredential(ctx context.Context, credentialID string) error
	BindCredential(ctx context.Context, workspaceID string, credentialIDs []string) error

	// GetBedrockStatus reports the platform's Bedrock-via-IRSA
	// configuration (follow-up to #2444 — "configurable via
	// UX/API/MCP/SDK"). Admin-only: backed by
	// GET /api/v1/admin/bedrock/status (api/internal/handlers/bedrock_status.go).
	// A non-admin caller gets the same 403 the REST route itself would
	// return — this tool does not loosen that guard, it proxies it.
	GetBedrockStatus(ctx context.Context) (*BedrockStatusResp, error)

	// GetBedrockCandidateModels and SetOrgBedrockModels are the write
	// half of Bedrock configurability (this task, 2026-12-23): an org
	// admin can narrow — never widen beyond — the platform's real,
	// CDK/IAM-derived Bedrock model set for their org. Backed by
	// GET /api/v1/orgs/:id/policies/bedrock-models and the existing
	// PUT /api/v1/orgs/:id/policies/allowed_models (which now validates
	// any Bedrock-shaped entry against that same candidate list — see
	// api/internal/handlers/policies.go's rejectedBedrockModelIDs).
	// SetOrgBedrockModels does NOT invent a second write mechanism: it
	// is a thin, Bedrock-flavored convenience over the generic org
	// policy PUT, so the two can never drift from each other by
	// construction.
	GetBedrockCandidateModels(ctx context.Context, orgID string) (*BedrockCandidateModelsResp, error)
	SetOrgBedrockModels(ctx context.Context, orgID string, modelIDs []string) error

	// ListHarnesses and SetEnabledHarnesses back the harness_list /
	// harness_enabled_set tools (tsk-torrid-sapling-kicks).
	// ListHarnesses reads GET /api/v1/harnesses (any authenticated
	// caller): every registry harness with enabled/locked flags and the
	// read-failure fallback flag. SetEnabledHarnesses writes the FULL
	// enabled list through the existing generic admin settings PUT
	// (PUT /api/v1/admin/settings/harness.enabled — no second write
	// path; the server's schema validation rejects unknown ids with a
	// 400 naming the valid ones). The admin settings surface answers a
	// non-admin with 404 (AdminGuard hides it); that is reported as
	// ErrPlatformAdminRequired (a 403-class error), never as "not found".
	ListHarnesses(ctx context.Context) (*HarnessCatalogResp, error)
	SetEnabledHarnesses(ctx context.Context, enabled []string) error

	// Model management
	ListModels(ctx context.Context, workspaceID string) (json.RawMessage, error)
	SetModel(ctx context.Context, workspaceID, model string) error

	// Workflow management (Epic 64)
	ListWorkflows(ctx context.Context) (json.RawMessage, error)
	GetWorkflow(ctx context.Context, workflowID string) (json.RawMessage, error)
	CreateWorkflow(ctx context.Context, name, specYAML, status string) (json.RawMessage, error)
	UpdateWorkflow(ctx context.Context, workflowID string, name, status, specYAML *string) (json.RawMessage, error)
	RunWorkflow(ctx context.Context, workflowID string, input json.RawMessage, workspaceID string) (json.RawMessage, error)
	GetWorkflowRunStatus(ctx context.Context, runID string) (json.RawMessage, error)
	CancelWorkflowRun(ctx context.Context, runID string) error

	// Trigger management (Epic 64)
	ListTriggers(ctx context.Context) (json.RawMessage, error)
	CreateTrigger(ctx context.Context, name, sourceType, sourceConfig, workspaceID, workflowID, prompt, memoryMode, captureMode, preserveSession, inputFrom, input, script string) (json.RawMessage, error)
	UpdateTrigger(ctx context.Context, triggerID string, enabled *bool, inputFrom, input, script string) (json.RawMessage, error)
	DeleteTrigger(ctx context.Context, triggerID string) error

	// Task Board (design 0067 §4.3b, #1700): the external board_* tools
	// ride the owner's REST projection (/api/v1/me/*, ruling R7) — the
	// same handlers the REST column pins, so guard outcomes are
	// identical by construction. No heartbeat/throttle/claim here:
	// worker actions live on the agent registry only (§4.3c).
	BoardListProjects(ctx context.Context) (json.RawMessage, error)
	BoardGetProject(ctx context.Context, projectID string) (json.RawMessage, error)
	BoardCreateProject(ctx context.Context, body BoardProjectBody) (json.RawMessage, error)
	BoardUpdateProject(ctx context.Context, projectID string, body BoardProjectBody) (json.RawMessage, error)
	// BoardAdoptProject is the #1747 amendment's ONE legal retarget
	// path (design 0078 §4): orphan-only rebind into a live workspace
	// the caller owns; the destination rides the body on the owner
	// surface (no ambient workspace here).
	BoardAdoptProject(ctx context.Context, projectID, destWorkspaceID, requestID string) (json.RawMessage, error)
	BoardArchiveProject(ctx context.Context, projectID, requestID string) (json.RawMessage, error)
	BoardUnarchiveProject(ctx context.Context, projectID, requestID string) (json.RawMessage, error)
	BoardProjectPause(ctx context.Context, projectID, requestID string) (json.RawMessage, error)
	BoardProjectResume(ctx context.Context, projectID, requestID string) (json.RawMessage, error)
	BoardListTasks(ctx context.Context, projectID, stage, failed string) (json.RawMessage, error)
	BoardListEpics(ctx context.Context, projectID string) (json.RawMessage, error)
	BoardSearch(ctx context.Context, query BoardSearchQuery) (json.RawMessage, error)
	BoardHealth(ctx context.Context) (json.RawMessage, error)
	BoardCreateEpic(ctx context.Context, projectID string, body BoardEpicBody) (json.RawMessage, error)
	BoardGetEpic(ctx context.Context, epicID string) (json.RawMessage, error)
	BoardUpdateEpic(ctx context.Context, epicID string, body BoardEpicBody) (json.RawMessage, error)
	BoardEpicActivate(ctx context.Context, epicID string, ackInactiveDeps bool, requestID string) (json.RawMessage, error)
	BoardEpicPause(ctx context.Context, epicID, requestID string) (json.RawMessage, error)
	BoardEpicArchive(ctx context.Context, epicID, requestID string) (json.RawMessage, error)
	BoardEpicUnarchive(ctx context.Context, epicID, requestID string) (json.RawMessage, error)
	BoardDeleteEpic(ctx context.Context, epicID string, force bool) (json.RawMessage, error)
	BoardCreateStory(ctx context.Context, epicID string, body BoardStoryBody) (json.RawMessage, error)
	BoardGetStory(ctx context.Context, taskID string) (json.RawMessage, error)
	BoardStoryEvents(ctx context.Context, taskID string, limit int) (json.RawMessage, error)
	BoardUpdateStory(ctx context.Context, taskID string, body BoardStoryBody) (json.RawMessage, error)
	// BoardMoveStage's optional close carries the manual close's reason
	// and PR reference (backlog or paused → done outside review).
	BoardMoveStage(ctx context.Context, taskID, toStage, evidenceURL, requestID string, close ...BoardManualClose) (json.RawMessage, error)
	BoardRecordVerdict(ctx context.Context, taskID string, body BoardVerdictBody) (json.RawMessage, error)
	// BoardRecordWrapUpVerdict closes an epic's wrap-up review (the
	// engine-owned schema: pass|gaps; the live claim token rides the body).
	BoardRecordWrapUpVerdict(ctx context.Context, taskID string, body BoardWrapUpVerdictBody) (json.RawMessage, error)
	// BoardAckEpicWrapUp is the wrap-up recursion cap's human exit.
	BoardAckEpicWrapUp(ctx context.Context, epicID, requestID string) (json.RawMessage, error)
	BoardStoryVerdicts(ctx context.Context, taskID string) (json.RawMessage, error)
	BoardStartStory(ctx context.Context, taskID, requestID string) (json.RawMessage, error)
	// #1836: the bulk claim/complete batches (per-item result arrays).
	BoardStartStories(ctx context.Context, taskIDs []string, requestID string) (json.RawMessage, error)
	BoardMoveStageBulk(ctx context.Context, taskIDs []string, toStage, evidenceURL, requestID string) (json.RawMessage, error)
	BoardDeleteStoriesBulk(ctx context.Context, taskIDs []string, reconnect bool, requestID string) (json.RawMessage, error)
	BoardRearmStory(ctx context.Context, taskID, requestID string) (json.RawMessage, error)
	BoardDeposeStory(ctx context.Context, taskID string, ptr board.SalvagePointer, requestID string) (json.RawMessage, error)
	BoardPauseStory(ctx context.Context, taskID, requestID string) (json.RawMessage, error)
	BoardResumeStory(ctx context.Context, taskID, requestID string) (json.RawMessage, error)
	BoardDeleteStory(ctx context.Context, taskID string, reconnect bool) (json.RawMessage, error)
	BoardImportPlan(ctx context.Context, projectID string, body BoardPlanBody) (json.RawMessage, error)
	BoardAddDependency(ctx context.Context, taskID, dependsOn, requestID string) (json.RawMessage, error)
	BoardRemoveDependency(ctx context.Context, taskID, dependsOn, requestID string) error
}

// CreateWorkspaceReq is the request body for workspace creation.
type CreateWorkspaceReq struct {
	Name    string `json:"name,omitempty"`
	Runtime string `json:"runtime"`
}

// WorkspaceResp is the response from workspace creation.
type WorkspaceResp struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Runtime string `json:"runtime"`
	Phase   string `json:"phase"`
}

// ActivateResp is the response from workspace activation.
type ActivateResp struct {
	Resumed   string `json:"resumed"`
	Suspended string `json:"suspended,omitempty"`
}

// RefreshWorkspaceResp is the response from workspace compute refresh.
type RefreshWorkspaceResp struct {
	RestartGeneration int64 `json:"restartGeneration"`
}

// SessionResp is the response from session creation. The production
// route POST /workspaces/:id/sessions/new returns
// types.EnsureSessionResponse, whose session identifier is serialized
// as "sessionId" (#1033) and IS the minted phrase (#1756 §1). In the
// registration-degraded window the API falls back to the harness id
// in sessionId AND echoes it in deprecatedSessionId — captured here so
// the tool layer can flag the degraded id instead of shipping it
// silently (#1816 parity with agentd's create_session).
type SessionResp struct {
	ID                  string `json:"sessionId"`
	DeprecatedSessionID string `json:"deprecatedSessionId,omitempty"`
}

// Message is one entry of session history, in the platform session
// contract shape (design 0049): every message is id/type/parts, and
// prose lives in text parts — the legacy {role, content} decode never
// matched the API response and always decoded empty (#1034 cluster).
type Message struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	Parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"parts"`
}

// TextContent returns the concatenated text parts of the message.
func (m Message) TextContent() string {
	var sb strings.Builder
	for _, p := range m.Parts {
		if p.Type == "text" {
			sb.WriteString(p.Text)
		}
	}
	return sb.String()
}

// CreateCredentialReq is the request for creating an LLM provider credential.
//
// Epic 55 identity model: Kind is the SDK-class enum (openai, anthropic,
// openai_compatible, ...) that selects the adapter the agent loads; Slug is
// the per-owner unique identity that becomes the agent-config.json provider
// key. Both are required — the API's llm-provider value validator rejects a
// credential missing either.
type CreateCredentialReq struct {
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Slug        string `json:"slug"`
	APIKey      string `json:"apiKey"`
	BaseURL     string `json:"baseURL,omitempty"`
	Default     string `json:"default,omitempty"`
	WorkspaceID string `json:"workspaceID,omitempty"` // if set, auto-binds after creation
}

// CredentialResp is the response from credential operations.
type CredentialResp struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

// BedrockStatusResp mirrors api/internal/handlers.BedrockStatusResponse —
// the dedicated Bedrock-via-IRSA status contract. Duplicated here rather
// than imported because the MCP server binary deliberately does not
// depend on api/internal/handlers (same separation this file already
// keeps for every other response type); kept in sync by
// TestBedrockStatusTool_RespShapeMatchesHandler
// (pkg/mcp/bedrock_status_tool_test.go).
type BedrockStatusResp struct {
	Enabled          bool     `json:"enabled"`
	CredentialSeeded bool     `json:"credentialSeeded"`
	Region           string   `json:"region,omitempty"`
	RoleARN          string   `json:"roleARN"`
	ModelAllowlist   []string `json:"modelAllowlist"`
	Slug             string   `json:"slug,omitempty"`
}

// HarnessCatalogResp is the harness catalog GET /api/v1/harnesses
// answers — the API's own pkg/types shape (no mirror to drift).
type HarnessCatalogResp = types.HarnessCatalog

// ErrPlatformAdminRequired is returned when an admin-only write is
// refused because the caller is not a platform admin.
var ErrPlatformAdminRequired = errors.New("API error 403: forbidden — this action requires the platform admin role")

// BedrockCandidateModelsResp mirrors
// api/internal/handlers.BedrockCandidateModelsResponse — same
// duplication rationale as BedrockStatusResp above. AllowedSubset is a
// pointer so nil (no allowed_models policy set — unrestricted) is
// distinguishable from an empty-but-present slice (org explicitly
// disabled every model).
type BedrockCandidateModelsResp struct {
	Candidates    []string  `json:"candidates"`
	AllowedSubset *[]string `json:"allowedSubset,omitempty"`
	Restricted    bool      `json:"restricted"`
}

// --- Request/response body types (US-46.9: typed request structs) ---

// questionEventResult is the structured result returned when a question event
// is detected during SSE streaming.
type questionEventResult struct {
	Type    string          `json:"type"`
	Request json.RawMessage `json:"request"`
}

// rewriteQuestionSessionID replaces the marshaled InputRequest's
// sessionId value with the caller-facing ref (#1816 §1). Post-#1824,
// refreshed pods carry the PHRASE in the frame's session_id (harness
// additive as internal_session_id) and legacy/heal-window frames carry
// the harness id — either space's id must not leak into tool output on
// the phrase path; the caller sees the form it typed. Best-effort
// shape guard: only rewrites when the field is present as a string.
func rewriteQuestionSessionID(raw []byte, callerRef string) ([]byte, error) {
	if callerRef == "" {
		return raw, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return raw, err
	}
	if _, ok := doc["sessionId"].(string); ok {
		doc["sessionId"] = callerRef
	}
	return json.Marshal(doc)
}

// questionReplyRequest is the body for POST /question/:id/reply.
type questionReplyRequest struct {
	Answers [][]string `json:"answers"`
}

// permissionReplyRequest is the body for POST /permission/:id/reply.
type permissionReplyRequest struct {
	Reply   string `json:"reply"`
	Message string `json:"message,omitempty"`
}

// llmProviderValue is the JSON-encoded "value" field of an llm-provider
// secret. It mirrors the wire shape of secrets.LLMProviderData (Epic 55):
// kind + slug carry the credential identity; apiKey/baseURL/default configure
// it. The API server unmarshals this into LLMProviderData and validates that
// kind, slug, and apiKey are all present.
type llmProviderValue struct {
	Kind    string `json:"kind"`
	Slug    string `json:"slug"`
	APIKey  string `json:"apiKey"`
	BaseURL string `json:"baseURL,omitempty"`
	Default string `json:"default,omitempty"`
}

// createSecretRequest is the body for POST /api/v1/secrets.
type createSecretRequest struct {
	Name     string            `json:"name"`
	Type     string            `json:"type"`
	Value    string            `json:"value"`
	Metadata map[string]string `json:"metadata"`
}

// HTTPClient implements APIClient using HTTP calls to the LLMSafeSpaces API.
// It resolves workspace → sandbox internally for session/message operations.
type HTTPClient struct {
	BaseURL    string
	HTTPClient *http.Client
	APIKey     string
}

func (c *HTTPClient) doJSON(ctx context.Context, method, path string, body any, result any) error {
	_, err := c.doJSONHeaders(ctx, method, path, body, result)
	return err
}

// doJSONHeaders is doJSON returning the response headers — the #1816
// resolved-id bridge reads X-Session-Ref-Resolved off the prompt
// response (and the §2 Deprecation/Sunset pair is caller-visible for
// notice parity).
func (c *HTTPClient) doJSONHeaders(ctx context.Context, method, path string, body any, result any) (http.Header, error) {
	// Apply per-request timeout if context has no deadline
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, requestTimeout)
		defer cancel()
	}

	var reqBody io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("marshal request: %w", err)
		}
		reqBody = bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, reqBody)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	// Limit response body reads to prevent OOM
	limited := io.LimitReader(resp.Body, maxResponseBody)

	if resp.StatusCode >= 400 {
		respBody, _ := io.ReadAll(limited)
		// Sanitize: truncate long error bodies to avoid leaking internal details
		errMsg := string(respBody)
		if len(errMsg) > 512 {
			errMsg = errMsg[:512] + "...(truncated)"
		}
		return resp.Header, fmt.Errorf("API error %d: %s", resp.StatusCode, errMsg)
	}

	if result != nil {
		if err := json.NewDecoder(limited).Decode(result); err != nil {
			return resp.Header, fmt.Errorf("decode response: %w", err)
		}
	}
	return resp.Header, nil
}

// doRequestRaw executes an HTTP request and returns the status code + raw JSON body.
func (c *HTTPClient) doRequestRaw(ctx context.Context, method, path string, body any) (int, json.RawMessage, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, requestTimeout)
		defer cancel()
	}

	var reqBody io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, fmt.Errorf("marshal request: %w", err)
		}
		reqBody = bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, reqBody)
	if err != nil {
		return 0, nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	limited := io.LimitReader(resp.Body, maxResponseBody)
	raw, err := io.ReadAll(limited)
	if err != nil {
		return resp.StatusCode, nil, fmt.Errorf("read response: %w", err)
	}

	if resp.StatusCode >= 400 {
		errMsg := string(raw)
		if len(errMsg) > 512 {
			errMsg = errMsg[:512] + "...(truncated)"
		}
		return resp.StatusCode, raw, fmt.Errorf("API error %d: %s", resp.StatusCode, errMsg)
	}

	return resp.StatusCode, json.RawMessage(raw), nil
}

func (c *HTTPClient) CreateWorkspace(ctx context.Context, req CreateWorkspaceReq) (*WorkspaceResp, error) {
	var resp WorkspaceResp
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/workspaces", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *HTTPClient) ActivateWorkspace(ctx context.Context, workspaceID string) (*ActivateResp, error) {
	if err := validateID(workspaceID, "workspace_id"); err != nil {
		return nil, err
	}
	var resp ActivateResp
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/workspaces/"+workspaceID+"/activate", nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *HTTPClient) SuspendWorkspace(ctx context.Context, workspaceID string) error {
	if err := validateID(workspaceID, "workspace_id"); err != nil {
		return err
	}
	return c.doJSON(ctx, http.MethodPost, "/api/v1/workspaces/"+workspaceID+"/suspend", nil, nil)
}

// GetWorkspaceStatus fetches the workspace status DTO (#1760) — the
// same REST service layer the API's own handlers serve. Raw JSON so
// the tool forwards new fields without a client round-trip re-pin.
func (c *HTTPClient) GetWorkspaceStatus(ctx context.Context, workspaceID string) (json.RawMessage, error) {
	if err := validateID(workspaceID, "workspace_id"); err != nil {
		return nil, err
	}
	return c.doRaw(ctx, http.MethodGet, "/api/v1/workspaces/"+workspaceID+"/status", nil)
}

func (c *HTTPClient) RefreshWorkspace(ctx context.Context, workspaceID string) (*RefreshWorkspaceResp, error) {
	if err := validateID(workspaceID, "workspace_id"); err != nil {
		return nil, err
	}
	var resp RefreshWorkspaceResp
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/workspaces/"+workspaceID+"/refresh-compute", nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// CreateSession creates a session via POST /workspaces/:id/sessions/new
// (design 0041). The response is types.EnsureSessionResponse; the
// session identifier arrives in the sessionId field.
func (c *HTTPClient) CreateSession(ctx context.Context, workspaceID string) (*SessionResp, error) {
	if err := validateID(workspaceID, "workspace_id"); err != nil {
		return nil, err
	}
	var resp SessionResp
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/workspaces/"+workspaceID+"/sessions/new", nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *HTTPClient) GetHistory(ctx context.Context, workspaceID, sessionID string) ([]Message, error) {
	if err := validateID(sessionID, "session_id"); err != nil {
		return nil, err
	}
	var msgs []Message
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/workspaces/"+workspaceID+"/sessions/"+sessionID+"/message", nil, &msgs); err != nil {
		return nil, err
	}
	return msgs, nil
}

// SendMessage sends a prompt via prompt_async, then subscribes to the
// ABI contract stream (GET /workspaces/:id/contract-events — protojson
// StreamFrames, US-69.11) until the target session goes IDLE or the
// agent asks for input.
//
// #1816 phrase addressing, post-#1824: the session ref may be the
// 3-word phrase (or, in the one-release deprecation window, the
// full/hashed id — the REST edge resolves every form). Contract frames
// are keyed by the PHRASE on refreshed pods (#1824's emission
// translation, harness id additive as internal_session_id) and by the
// HARNESS id on heal-window/legacy pods — so the wait admits a frame
// keyed by EITHER space (sessionMatchKeys), with the resolved
// canonical id learned from the prompt response's
// HeaderSessionRefResolved when the edge rewrote the ref.
func (c *HTTPClient) SendMessage(ctx context.Context, workspaceID, sessionID, message string, timeout time.Duration) (string, error) {
	if err := validateID(sessionID, "session_id"); err != nil {
		return "", err
	}
	if len(message) > maxMessageSize {
		return "", fmt.Errorf("message too large (%d bytes, max %d)", len(message), maxMessageSize)
	}

	// 1. Fire prompt_async. The /prompt handler accepts the parts-based
	// body shape ({parts:[{type:text,...}]}) — a bare {"message": ...}
	// key extracts no text and is rejected (#1034). The response's
	// HeaderSessionRefResolved (pkg/types — ONE definition shared with
	// the middleware; set when the edge REWROTE the ref — phrase/alias
	// inputs) carries the canonical harness id (#1816 bridge; the
	// continuity test joins both sides).
	origRef := sessionID
	body := map[string]any{
		"parts": []map[string]string{{"type": "text", "text": message}},
	}
	path := fmt.Sprintf("/api/v1/workspaces/%s/sessions/%s/prompt", workspaceID, sessionID)
	promptHeaders, err := c.doJSONHeaders(ctx, http.MethodPost, path, body, nil)
	if err != nil {
		return "", err
	}
	if resolved := strings.TrimSpace(promptHeaders.Get(types.HeaderSessionRefResolved)); resolved != "" {
		sessionID = resolved
	}

	// 2. Consume the contract stream until the turn completes. The
	// sseCtx bounds the whole wait (including reconnects); the parent
	// ctx stays alive for the history fallback and the async
	// permission auto-approve.
	//
	// Frame matching is DUAL-KEY post-#1824: refreshed pods key frames
	// by the PHRASE (session_id = phrase, harness additive as
	// internal_session_id — the #1817 emission translation), while
	// heal-window/legacy pods still key by the harness id. The wait
	// accepts a frame keyed by EITHER the caller-facing ref or the
	// bridge-resolved canonical id — matching only one space would
	// burn the whole budget on the other pod regime.
	sseCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	text, question, _ := c.awaitTurnCompletion(sseCtx, ctx, workspaceID, sessionID, origRef)
	if question != nil {
		out, merr := json.Marshal(question)
		if merr == nil {
			return string(out), nil
		}
	}
	if text != "" {
		// Live text wins — including partial text when the wait budget
		// expired mid-turn (the history fallback would answer with a
		// stale prior message).
		return text, nil
	}

	// Fallback: poll history (using parent context, not the timed-out SSE context)
	return c.fallbackHistory(ctx, workspaceID, sessionID)
}

// sessionRefDeprecationNotice is the #1756 §2 one-release notice the
// tool layer attaches when the caller addressed a session by a
// deprecated form (full/hashed id) — parity with the REST
// Deprecation/Sunset headers and agentd's envelope note (#1816).
// Empty for canonical phrase inputs.
func sessionRefDeprecationNotice(ref string) string {
	if !shortid.IsDeprecatedInputForm(ref) {
		return ""
	}
	return "DEPRECATED: you addressed this session by its full/hashed id; " +
		"use the 3-word phrase (see the workspace session list). " +
		"Full-id session inputs are accepted through one release, then rejected."
}

// errContractUnseeded marks a stream that ended before delivering its
// snapshot frame — a broken endpoint (or a pre-snapshot cut). Retrying
// cannot help within a call; the history fallback answers instead.
var errContractUnseeded = fmt.Errorf("contract stream ended without a snapshot frame")

// contractReconnectPause spaces reconnect attempts so a wedged endpoint
// cannot be hot-looped for the whole wait budget.
const contractReconnectPause = 200 * time.Millisecond

// awaitTurnCompletion drives the contract-stream client rules (snapshot
// first, seq discard, resync → reconnect) against the three outcomes
// SendMessage cares about: the target session going IDLE (done), an
// input request (question result / headless permission auto-approve),
// and PART_DELTA accumulation for live text. replyCtx outlives the
// stream context and backs the async permission replies. callerRef is
// the caller-facing session id (the phrase when addressed by phrase) —
// frames match on EITHER key (post-#1824 refreshed pods key frames by
// the phrase; legacy/heal-window pods by the harness id), and the
// question result reports the caller-facing form, never the other
// space's id (#1816 §1).
func (c *HTTPClient) awaitTurnCompletion(ctx, replyCtx context.Context, workspaceID, sessionID, callerRef string) (string, *questionEventResult, error) {
	matchKeys := newSessionMatchKeys(sessionID, callerRef)
	var response strings.Builder
	var lastSeq uint64

	for {
		if ctx.Err() != nil {
			return response.String(), nil, ctx.Err()
		}

		url := fmt.Sprintf("%s/api/v1/workspaces/%s/contract-events", c.BaseURL, workspaceID)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return response.String(), nil, fmt.Errorf("create stream request: %w", err)
		}
		req.Header.Set("Accept", "text/event-stream")
		if c.APIKey != "" {
			req.Header.Set("Authorization", "Bearer "+c.APIKey)
		}

		resp, err := c.HTTPClient.Do(req)
		if err != nil {
			// Stream failed or timed out — surface partial text; the
			// caller falls back to history otherwise.
			return response.String(), nil, err
		}

		read := c.readContractStream(resp.Body, workspaceID, matchKeys, callerRef, &lastSeq, &response, replyCtx)
		_ = resp.Body.Close()

		if read.question != nil || read.idle {
			return response.String(), read.question, nil
		}
		if read.reconnect {
			// Explicit resync/reseed notice, or a non-snapshot first
			// frame (protocol violation — possibly before seeding):
			// reconnect for a fresh stamped snapshot.
			select {
			case <-ctx.Done():
				return response.String(), nil, ctx.Err()
			case <-time.After(contractReconnectPause):
			}
			continue
		}
		if !read.seeded {
			return response.String(), nil, errContractUnseeded
		}

		// Seeded but the stream ended (cut mid-wait): reconnect — a
		// fresh connection delivers a fresh stamped snapshot and the
		// seq discard rule dedups replayed events.
		select {
		case <-ctx.Done():
			return response.String(), nil, ctx.Err()
		case <-time.After(contractReconnectPause):
		}
	}
}

// contractStreamRead is one connection's outcome.
type contractStreamRead struct {
	seeded    bool
	idle      bool
	question  *questionEventResult
	reconnect bool
}

// sessionMatchKeys is the DUAL-KEY + ADDITIVE-ID frame filter (#1816
// post-#1824): a frame belongs to this wait when its session_id
// matches the resolved canonical id (harness-keyed frames — legacy/
// heal-window pods and the internal id space) OR the caller-facing ref
// (phrase-keyed frames — refreshed pods, the #1817 emission
// translation) OR its ADDITIVE internal_session_id matches either key
// (the #1824 pairing — lets a full-id deprecated-window input adopt
// the phrase-keyed frames of refreshed pods). Empty ids never match.
// Case discipline: the CANONICAL key stays byte-exact (legacy ses_
// ids are case-sensitive — raw byte-equal, never folded, the #1691
// rule); the CALLER-typed phrase-form key folds case-insensitively
// (phrases are case-insensitive by ruling — r4 F1: a title-cased
// phrase must match lowercase phrase-keyed frames in the header-less
// mixed-fleet regime).
type sessionMatchKeys struct {
	a          string
	b          string
	phraseFold bool
}

func newSessionMatchKeys(canonical, callerRef string) sessionMatchKeys {
	return sessionMatchKeys{
		a:          strings.TrimSpace(canonical),
		b:          strings.TrimSpace(callerRef),
		phraseFold: shortid.IsShortIDForm(strings.TrimSpace(callerRef)),
	}
}

func (k sessionMatchKeys) matchWithInternal(sid, internalID string) bool {
	for _, id := range [...]string{sid, internalID} {
		if id == "" {
			continue
		}
		if id == k.a || id == k.b {
			return true
		}
		if k.phraseFold && strings.EqualFold(id, k.b) {
			return true
		}
	}
	return false
}

// readContractStream parses the SSE body (data/event/comment lines,
// per the SSE framing) and folds ABI StreamFrames until the target
// session goes IDLE, an input request arrives, or the body ends.
// Parse errors on individual frames are tolerated (skipped) — one bad
// frame never kills the wait. keys is the dual-key filter (either id
// space); callerRef rewrites the question result's session id to the
// caller-facing form (#1816 §1: the other space's id never leaks into
// tool output on the phrase path).
func (c *HTTPClient) readContractStream(body io.Reader, workspaceID string, keys sessionMatchKeys, callerRef string, lastSeq *uint64, response *strings.Builder, replyCtx context.Context) contractStreamRead {
	var read contractStreamRead
	unmarshal := protojson.UnmarshalOptions{DiscardUnknown: true}

	handle := func(eventName, data string) {
		// The slow-consumer sentinel: drop everything and reconnect for
		// a fresh stamped snapshot.
		if eventName == "resync" {
			read.reconnect = true
			return
		}
		var frame abiv1.StreamFrame
		if err := unmarshal.Unmarshal([]byte(data), &frame); err != nil {
			return // tolerated
		}
		switch f := frame.GetFrame().(type) {
		case *abiv1.StreamFrame_Snapshot:
			snap := f.Snapshot
			read.seeded = true
			if snap.GetAtSeq() > *lastSeq {
				*lastSeq = snap.GetAtSeq()
			}
			// A snapshot whose target session is already IDLE completes
			// the wait immediately (checked before any event).
			for _, s := range snap.GetSnapshot().GetSessions() {
				if keys.matchWithInternal(s.GetSessionId(), s.GetInternalSessionId()) &&
					s.GetStatus() == abiv1.SessionStatus_SESSION_STATUS_IDLE {
					read.idle = true
					return
				}
			}
		case *abiv1.StreamFrame_Event:
			if !read.seeded {
				// Non-snapshot first frame violates the protocol —
				// reconnect (the Go reference client's rule).
				read.reconnect = true
				return
			}
			seqed := f.Event
			if seqed.GetSeq() <= *lastSeq {
				return // discard rule: seq ≤ snapshot stamp / already applied
			}
			*lastSeq = seqed.GetSeq()
			evt := seqed.GetEvent()
			if evt == nil {
				return
			}
			sid := evt.GetSessionId()
			if sid == "" && evt.GetInput() != nil {
				sid = evt.GetInput().GetSessionId()
			}
			if !keys.matchWithInternal(sid, evt.GetInternalSessionId()) {
				return // other sessions on the pod-wide stream never bleed in
			}
			switch evt.GetType() {
			case abiv1.EventType_EVENT_TYPE_SESSION_STATUS:
				if evt.GetStatus() == abiv1.SessionStatus_SESSION_STATUS_IDLE {
					read.idle = true
				}
			case abiv1.EventType_EVENT_TYPE_INPUT_REQUEST:
				if in := evt.GetInput(); in != nil {
					if in.GetKind() == abiv1.InputKind_INPUT_KIND_PERMISSION {
						// Headless auto-approve (unchanged flow): the
						// reply POST rides replyCtx, not the stream ctx.
						inID := in.GetId()
						go func() { _ = c.PermissionReply(replyCtx, workspaceID, inID, "always", "") }()
						return
					}
					// QUESTION (or unspecified — surface it rather than
					// hang the turn): structured result for the caller.
					// The session id is rewritten to the CALLER-FACING ref
					// (#1816 §1): on the phrase path the harness id the
					// ABI frame carries must not leak into tool output.
					if raw, merr := protojson.Marshal(in); merr == nil {
						if rewritten, rerr := rewriteQuestionSessionID(raw, callerRef); rerr == nil {
							raw = rewritten
						}
						read.question = &questionEventResult{Type: "question", Request: raw}
					}
				}
			case abiv1.EventType_EVENT_TYPE_PART_DELTA:
				response.WriteString(evt.GetDelta())
			}
		case *abiv1.StreamFrame_Reseeded:
			// Mandatory re-snapshot (I3): reconnect for a fresh snapshot.
			read.reconnect = true
		}
	}

	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), maxSSELineSize)

	var eventName string
	var data strings.Builder
	dispatch := func() {
		if data.Len() > 0 || eventName != "" {
			handle(eventName, data.String())
		}
		eventName = ""
		data.Reset()
	}
	for scanner.Scan() {
		// Guard against unbounded accumulation
		if response.Len() > maxSSETotal {
			return read
		}
		line := scanner.Text()
		switch {
		case line == "":
			dispatch()
			if read.idle || read.question != nil || read.reconnect {
				return read
			}
		case strings.HasPrefix(line, ":"):
			// comment / heartbeat
		case strings.HasPrefix(line, "event:"):
			eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			d := strings.TrimPrefix(line, "data:")
			d = strings.TrimPrefix(d, " ")
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(d)
		default:
			// retry: and unknown fields are ignored
		}
	}
	dispatch()
	return read
}

func (c *HTTPClient) fallbackHistory(ctx context.Context, workspaceID, sessionID string) (string, error) {
	var msgs []Message
	histPath := fmt.Sprintf("/api/v1/workspaces/%s/sessions/%s/message", workspaceID, sessionID)
	if err := c.doJSON(ctx, http.MethodGet, histPath, nil, &msgs); err != nil {
		return "", fmt.Errorf("fallback history fetch: %w", err)
	}
	if len(msgs) > 0 {
		return msgs[len(msgs)-1].TextContent(), nil
	}
	return "", nil
}

// validRequestID is the platform's GENERIC request-ID contract
// (#1302 item 3 — the same one the REST handlers enforce): charset
// [a-zA-Z0-9._-], length ≤128, no path traversal. The agent's
// que_/per_ prefixes are routing knowledge behind the dialect seam,
// not validation requirements.
var validRequestID = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,128}$`)

func requestIDValid(id string) bool {
	return validRequestID.MatchString(id) && !strings.Contains(id, "..")
}

func (c *HTTPClient) QuestionReply(ctx context.Context, workspaceID, requestID string, answers [][]string) error {
	if !requestIDValid(requestID) {
		return fmt.Errorf("invalid question request ID: %s", requestID)
	}
	body := questionReplyRequest{Answers: answers}
	path := fmt.Sprintf("/api/v1/workspaces/%s/question/%s/reply", workspaceID, requestID)
	return c.doJSON(ctx, http.MethodPost, path, body, nil)
}

func (c *HTTPClient) QuestionReject(ctx context.Context, workspaceID, requestID string) error {
	if !requestIDValid(requestID) {
		return fmt.Errorf("invalid question request ID: %s", requestID)
	}
	path := fmt.Sprintf("/api/v1/workspaces/%s/question/%s/reject", workspaceID, requestID)
	return c.doJSON(ctx, http.MethodPost, path, nil, nil)
}

func (c *HTTPClient) PermissionReply(ctx context.Context, workspaceID, requestID, reply, message string) error {
	if !requestIDValid(requestID) {
		return fmt.Errorf("invalid permission request ID: %s", requestID)
	}
	validReplies := map[string]bool{"once": true, "always": true, "reject": true}
	if !validReplies[reply] {
		return fmt.Errorf("reply must be 'once', 'always', or 'reject'")
	}
	body := permissionReplyRequest{Reply: reply, Message: message}
	path := fmt.Sprintf("/api/v1/workspaces/%s/permission/%s/reply", workspaceID, requestID)
	return c.doJSON(ctx, http.MethodPost, path, body, nil)
}

// --- Credential management ---

func (c *HTTPClient) CreateCredential(ctx context.Context, req CreateCredentialReq) (*CredentialResp, error) {
	value := llmProviderValue{
		Kind:    req.Kind,
		Slug:    req.Slug,
		APIKey:  req.APIKey,
		BaseURL: req.BaseURL,
		Default: req.Default,
	}
	valueJSON, _ := json.Marshal(value)

	name := req.Name
	if name == "" {
		name = req.Slug
	}

	body := createSecretRequest{
		Name:     name,
		Type:     "llm-provider",
		Value:    string(valueJSON),
		Metadata: map[string]string{},
	}

	var resp CredentialResp
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/secrets", body, &resp); err != nil {
		return nil, err
	}

	// Auto-bind if workspace specified.
	if req.WorkspaceID != "" {
		if err := c.BindCredential(ctx, req.WorkspaceID, []string{resp.ID}); err != nil {
			return &resp, fmt.Errorf("created credential %s but bind failed: %w", resp.ID, err)
		}
	}

	return &resp, nil
}

func (c *HTTPClient) ListCredentials(ctx context.Context) ([]CredentialResp, error) {
	// The API wraps the list: {"secrets": [...]} (SecretsHandler.
	// ListSecrets). Decoding a bare array failed on every call once the
	// wrapper landed — surfaced by the MCP canary (#880).
	var resp struct {
		Secrets []CredentialResp `json:"secrets"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/secrets", nil, &resp); err != nil {
		return nil, err
	}
	all := resp.Secrets
	// Filter to llm-provider type.
	var filtered []CredentialResp
	for _, cr := range all {
		if cr.Type == "llm-provider" {
			filtered = append(filtered, cr)
		}
	}
	return filtered, nil
}

func (c *HTTPClient) DeleteCredential(ctx context.Context, credentialID string) error {
	if err := validateID(credentialID, "credential_id"); err != nil {
		return err
	}
	return c.doJSON(ctx, http.MethodDelete, "/api/v1/secrets/"+credentialID, nil, nil)
}

func (c *HTTPClient) BindCredential(ctx context.Context, workspaceID string, credentialIDs []string) error {
	if err := validateID(workspaceID, "workspace_id"); err != nil {
		return err
	}
	body := map[string][]string{"secretIds": credentialIDs}
	return c.doJSON(ctx, http.MethodPut, "/api/v1/workspaces/"+workspaceID+"/bindings", body, nil)
}

// GetBedrockStatus calls the dedicated, admin-only Bedrock-via-IRSA
// status endpoint. See the APIClient interface doc comment above.
func (c *HTTPClient) GetBedrockStatus(ctx context.Context) (*BedrockStatusResp, error) {
	var resp BedrockStatusResp
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/admin/bedrock/status", nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetBedrockCandidateModels calls the org-scoped Bedrock candidate-list
// endpoint (this task, 2026-12-23). See the APIClient interface doc
// comment above.
func (c *HTTPClient) GetBedrockCandidateModels(ctx context.Context, orgID string) (*BedrockCandidateModelsResp, error) {
	if err := validateID(orgID, "org_id"); err != nil {
		return nil, err
	}
	var resp BedrockCandidateModelsResp
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/orgs/"+orgID+"/policies/bedrock-models", nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// SetOrgBedrockModels writes the org's Bedrock model subset via the
// existing, generic org-policy PUT (allowed_models) — see the
// interface doc comment above for why this does not invent a second
// write mechanism. The real validation (reject a model ID outside the
// CDK-derived allowlist) lives server-side in
// api/internal/handlers/policies.go; a 400 from that validation
// surfaces here as this call's error, carrying the server's
// {"error", "rejected"} body text.
func (c *HTTPClient) SetOrgBedrockModels(ctx context.Context, orgID string, modelIDs []string) error {
	if err := validateID(orgID, "org_id"); err != nil {
		return err
	}
	if modelIDs == nil {
		modelIDs = []string{}
	}
	return c.doJSON(ctx, http.MethodPut, "/api/v1/orgs/"+orgID+"/policies/allowed_models", modelIDs, nil)
}

// ListHarnesses reads the harness catalog (any authenticated caller).
func (c *HTTPClient) ListHarnesses(ctx context.Context) (*HarnessCatalogResp, error) {
	var resp HarnessCatalogResp
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/harnesses", nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// SetEnabledHarnesses writes the full enabled list via the generic
// admin settings PUT. See the APIClient doc comment for the 404 → 403
// mapping (AdminGuard's hidden-route posture).
func (c *HTTPClient) SetEnabledHarnesses(ctx context.Context, enabled []string) error {
	if enabled == nil {
		enabled = []string{}
	}
	status, _, err := c.doRequestRaw(ctx, http.MethodPut, "/api/v1/admin/settings/harness.enabled",
		map[string]any{"value": enabled})
	if err != nil {
		if status == http.StatusNotFound || status == http.StatusForbidden {
			return ErrPlatformAdminRequired
		}
		return err
	}
	return nil
}

// --- Model management ---

func (c *HTTPClient) ListModels(ctx context.Context, workspaceID string) (json.RawMessage, error) {
	if err := validateID(workspaceID, "workspace_id"); err != nil {
		return nil, err
	}
	var raw json.RawMessage
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/workspaces/"+workspaceID+"/models", nil, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

func (c *HTTPClient) SetModel(ctx context.Context, workspaceID, model string) error {
	if err := validateID(workspaceID, "workspace_id"); err != nil {
		return err
	}
	body := map[string]string{"model": model}
	return c.doJSON(ctx, http.MethodPut, "/api/v1/workspaces/"+workspaceID+"/model", body, nil)
}

// --- Epic 64: Workflow & trigger API methods ---

func (c *HTTPClient) ListWorkflows(ctx context.Context) (json.RawMessage, error) {
	return c.doRaw(ctx, http.MethodGet, "/api/v1/me/workflows", nil)
}

func (c *HTTPClient) GetWorkflow(ctx context.Context, workflowID string) (json.RawMessage, error) {
	if err := validateID(workflowID, "workflow_id"); err != nil {
		return nil, err
	}
	return c.doRaw(ctx, http.MethodGet, "/api/v1/me/workflows/"+workflowID, nil)
}

func (c *HTTPClient) CreateWorkflow(ctx context.Context, name, specYAML, status string) (json.RawMessage, error) {
	body := map[string]string{"name": name, "specYaml": specYAML, "status": status}
	return c.doRaw(ctx, http.MethodPost, "/api/v1/me/workflows", body)
}

// UpdateWorkflow issues a partial update via PUT /me/workflows/:id. The
// API binds types.UpdateWorkflowRequest (pointer fields; nil = keep
// existing), so only the provided arguments are sent — omitted fields
// must not appear in the body at all, or their empty-string values fail
// validation server-side (#1036).
func (c *HTTPClient) UpdateWorkflow(ctx context.Context, workflowID string, name, status, specYAML *string) (json.RawMessage, error) {
	if err := validateID(workflowID, "workflow_id"); err != nil {
		return nil, err
	}
	body := map[string]any{}
	if name != nil {
		body["name"] = *name
	}
	if status != nil {
		body["status"] = *status
	}
	if specYAML != nil {
		body["specYaml"] = *specYAML
	}
	return c.doRaw(ctx, http.MethodPut, "/api/v1/me/workflows/"+workflowID, body)
}

func (c *HTTPClient) RunWorkflow(ctx context.Context, workflowID string, input json.RawMessage, workspaceID string) (json.RawMessage, error) {
	if err := validateID(workflowID, "workflow_id"); err != nil {
		return nil, err
	}
	if len(input) == 0 {
		input = json.RawMessage("{}")
	}
	// input rides as a RAW OBJECT (#1421 r3): wrapping it in
	// map[string]string double-encoded it as a JSON string on the wire,
	// which inputSchema enforcement correctly rejects.
	body := map[string]any{"input": &input, "workspaceId": workspaceID}
	return c.doRaw(ctx, http.MethodPost, "/api/v1/me/workflows/"+workflowID+"/runs", body)
}

func (c *HTTPClient) GetWorkflowRunStatus(ctx context.Context, runID string) (json.RawMessage, error) {
	if err := validateID(runID, "run_id"); err != nil {
		return nil, err
	}
	return c.doRaw(ctx, http.MethodGet, "/api/v1/me/runs/"+runID, nil)
}

func (c *HTTPClient) CancelWorkflowRun(ctx context.Context, runID string) error {
	if err := validateID(runID, "run_id"); err != nil {
		return err
	}
	return c.doJSON(ctx, http.MethodPost, "/api/v1/me/runs/"+runID+"/cancel", nil, nil)
}

func (c *HTTPClient) ListTriggers(ctx context.Context) (json.RawMessage, error) {
	return c.doRaw(ctx, http.MethodGet, "/api/v1/me/triggers", nil)
}

func (c *HTTPClient) CreateTrigger(ctx context.Context, name, sourceType, sourceConfig, workspaceID, workflowID, prompt, memoryMode, captureMode, preserveSession, inputFrom, input, script string) (json.RawMessage, error) {
	body := map[string]any{
		"name": name, "sourceType": sourceType, "sourceConfig": json.RawMessage(sourceConfig),
	}
	if workspaceID != "" {
		body["workspaceId"] = workspaceID
	}
	if workflowID != "" {
		body["workflowId"] = workflowID
	}
	if prompt != "" {
		body["prompt"] = prompt
	}
	if memoryMode != "" {
		body["memoryMode"] = memoryMode
	}
	if captureMode != "" {
		body["captureMode"] = captureMode
	}
	if preserveSession != "" {
		body["preserveSession"] = preserveSession
	}
	if inputFrom != "" {
		body["inputFrom"] = inputFrom
	}
	if input != "" {
		body["input"] = json.RawMessage(input)
	}
	// #1812: script is the inline gate script as a JSON object string
	// ({language, handler}) — same serialization convention as input.
	if script != "" {
		body["script"] = json.RawMessage(script)
	}
	return c.doRaw(ctx, http.MethodPost, "/api/v1/me/triggers", body)
}

// UpdateTrigger issues a partial update via PUT /me/triggers/:id. The
// API binds types.UpdateTriggerRequest.Enabled *bool — a nil enabled
// sends no key (keep existing); a present value must be a JSON boolean
// (#1035). inputFrom/input follow the same empty-string-means-omitted
// convention; a non-empty input is a JSON document ("null" clears the
// stored static input). script (#1812) follows suit: omitted keeps the
// stored gate script, the JSON literal "null" clears it, and an object
// string {language, handler} replaces it.
func (c *HTTPClient) UpdateTrigger(ctx context.Context, triggerID string, enabled *bool, inputFrom, input, script string) (json.RawMessage, error) {
	if err := validateID(triggerID, "trigger_id"); err != nil {
		return nil, err
	}
	body := map[string]any{}
	if enabled != nil {
		body["enabled"] = *enabled
	}
	if inputFrom != "" {
		body["inputFrom"] = inputFrom
	}
	if input != "" {
		body["input"] = json.RawMessage(input)
	}
	if script != "" {
		body["script"] = json.RawMessage(script)
	}
	return c.doRaw(ctx, http.MethodPut, "/api/v1/me/triggers/"+triggerID, body)
}

func (c *HTTPClient) DeleteTrigger(ctx context.Context, triggerID string) error {
	if err := validateID(triggerID, "trigger_id"); err != nil {
		return err
	}
	return c.doJSON(ctx, http.MethodDelete, "/api/v1/me/triggers/"+triggerID, nil, nil)
}

// doRaw executes an HTTP request and returns the raw JSON response body.
func (c *HTTPClient) doRaw(ctx context.Context, method, path string, body any) (json.RawMessage, error) {
	_, raw, err := c.doRequestRaw(ctx, method, path, body)
	return raw, err
}

// --- Task Board API methods (design 0067 §4.3b, #1700) ---
//
// The bodies mirror the REST projection's request DTOs verbatim
// (camelCase keys, empty-means-keep on update, tags/criteria replace
// when present) so the tools are wire-identical to the REST column.

// BoardCriterion is one acceptance criterion (ruling R2: checkable,
// LLM-verifiable; Done = ALL met + evidence).
type BoardCriterion struct {
	Text string `json:"text"`
	Met  bool   `json:"met"`
}

// BoardProjectBody mirrors the REST boardProjectRequest.
type BoardProjectBody struct {
	Name              string   `json:"name,omitempty"`
	TargetWorkspaceID string   `json:"targetWorkspaceId,omitempty"`
	WorkerSlots       int      `json:"workerSlots,omitempty"`
	Tags              []string `json:"tags,omitempty"`
	RequestID         string   `json:"requestId,omitempty"`
}

// BoardEpicBody mirrors the REST boardEpicRequest. Tags is
// presence-aware (#2343): the engine's epic PATCH keeps on the NULL
// bind (absence never clears), so the MCP tier must carry the
// distinction — nil omits the key (keep), a pointer to an empty slice
// is the explicit `[]` CLEARS spelling. (Only projects differ: their
// tags are written unconditionally there, so absence clears — send the
// full set to keep it.)
type BoardEpicBody struct {
	Title   string    `json:"title,omitempty"`
	Outcome string    `json:"outcome,omitempty"`
	Tags    *[]string `json:"tags,omitempty"`
	// Model is the epic's OWN model override (design 0077 §2.4): the
	// pointer carries presence — nil omits the key (untouched), "" is
	// the CLEAR spelling (the clear semantics ride TaskInput/EpicInput
	// on the platform side), a value sets it.
	Model     *string `json:"model,omitempty"`
	RequestID string  `json:"requestId,omitempty"`
}

// BoardStoryBody mirrors the REST boardTaskRequest. Tags is
// presence-aware (r2): the REST binding turns `"tags":[]` into a
// non-nil empty slice the engine reads as replace-with-clear, so the
// MCP tier must carry the distinction too — nil keeps existing tags,
// a pointer to an empty slice clears them. (Projects differ: the
// engine writes tags unconditionally there, so absence clears — send
// the full set to keep it. Epics ride this same presence-aware
// discipline since #2343: absence keeps, `[]` clears.) DependsOn
// (create only, #1747) adds prerequisite edges in the same write.
type BoardStoryBody struct {
	Title              string           `json:"title,omitempty"`
	Description        string           `json:"description,omitempty"`
	Tags               *[]string        `json:"tags,omitempty"`
	AcceptanceCriteria []BoardCriterion `json:"acceptanceCriteria,omitempty"`
	// Model is the story's OWN model override (design 0077 §2.4): the
	// pointer carries presence — nil omits the key (untouched), "" is
	// the CLEAR spelling (the clear semantics ride TaskInput/EpicInput
	// on the platform side), a value sets it.
	Model          *string              `json:"model,omitempty"`
	SetCriteriaMet *board.CriteriaCheck `json:"setCriteriaMet,omitempty"`
	DependsOn      []string             `json:"dependsOn,omitempty"`
	RequestID      string               `json:"requestId,omitempty"`
}

// BoardPlanBody mirrors the REST boardPlanRequest (#1747 import_plan).
type BoardPlanBody struct {
	EpicTitle string               `json:"epicTitle,omitempty"`
	Outcome   string               `json:"outcome,omitempty"`
	DryRun    bool                 `json:"dryRun,omitempty"`
	Tasks     []BoardPlanStoryBody `json:"tasks"`
	RequestID string               `json:"requestId,omitempty"`
}

// BoardPlanStoryBody is one plan node.
type BoardPlanStoryBody struct {
	Key                string           `json:"key"`
	Title              string           `json:"title"`
	Description        string           `json:"description,omitempty"`
	Tags               []string         `json:"tags,omitempty"`
	AcceptanceCriteria []BoardCriterion `json:"acceptanceCriteria,omitempty"`
	DependsOn          []string         `json:"dependsOn,omitempty"`
}

// boardMoveStageBody mirrors the REST boardMoveStageRequest.
type boardMoveStageBody struct {
	ToStage     string `json:"toStage"`
	EvidenceURL string `json:"evidenceUrl,omitempty"`
	RequestID   string `json:"requestId,omitempty"`
	Reason      string `json:"reason,omitempty"`
	PRRef       string `json:"prRef,omitempty"`
}

// BoardManualClose is the manual close's input on board_move_stage: the
// required reason and the optional PR reference.
type BoardManualClose struct {
	Reason string
	PRRef  string
}

// boardRequestIDBody is the optional replay key on otherwise-empty
// lifecycle bodies.
type boardRequestIDBody struct {
	RequestID string `json:"requestId,omitempty"`
}

// boardAdoptProjectBody is the adoption request (design 0078 §4): the
// destination + idempotency key. The camelCase spelling is the /me
// family's vocabulary; the API additionally accepts the design's
// snake_case alias.
type boardAdoptProjectBody struct {
	TargetWorkspaceID string `json:"targetWorkspaceId"`
	RequestID         string `json:"requestId,omitempty"`
}

// boardDependencyBody mirrors the REST boardDependencyRequest.
type boardDependencyBody struct {
	DependsOn string `json:"dependsOn"`
	RequestID string `json:"requestId,omitempty"`
}

func (c *HTTPClient) BoardListProjects(ctx context.Context) (json.RawMessage, error) {
	return c.doRaw(ctx, http.MethodGet, "/api/v1/me/projects", nil)
}

func (c *HTTPClient) BoardGetProject(ctx context.Context, projectID string) (json.RawMessage, error) {
	if err := validateID(projectID, "project_id"); err != nil {
		return nil, err
	}
	return c.doRaw(ctx, http.MethodGet, "/api/v1/me/projects/"+projectID, nil)
}

func (c *HTTPClient) BoardCreateProject(ctx context.Context, body BoardProjectBody) (json.RawMessage, error) {
	return c.doRaw(ctx, http.MethodPost, "/api/v1/me/projects", body)
}

func (c *HTTPClient) BoardUpdateProject(ctx context.Context, projectID string, body BoardProjectBody) (json.RawMessage, error) {
	if err := validateID(projectID, "project_id"); err != nil {
		return nil, err
	}
	return c.doRaw(ctx, http.MethodPatch, "/api/v1/me/projects/"+projectID, body)
}

func (c *HTTPClient) boardProjectLifecycle(ctx context.Context, projectID, verb, requestID string) (json.RawMessage, error) {
	if err := validateID(projectID, "project_id"); err != nil {
		return nil, err
	}
	return c.doRaw(ctx, http.MethodPost, "/api/v1/me/projects/"+projectID+"/"+verb, boardRequestIDBody{RequestID: requestID})
}

func (c *HTTPClient) BoardAdoptProject(ctx context.Context, projectID, destWorkspaceID, requestID string) (json.RawMessage, error) {
	if err := validateID(projectID, "project_id"); err != nil {
		return nil, err
	}
	if destWorkspaceID == "" {
		return nil, fmt.Errorf("target_workspace_id is required — the destination workspace to adopt the project into")
	}
	return c.doRaw(ctx, http.MethodPost, "/api/v1/me/projects/"+projectID+"/adopt", boardAdoptProjectBody{
		TargetWorkspaceID: destWorkspaceID,
		RequestID:         requestID,
	})
}

func (c *HTTPClient) BoardArchiveProject(ctx context.Context, projectID, requestID string) (json.RawMessage, error) {
	return c.boardProjectLifecycle(ctx, projectID, "archive", requestID)
}

func (c *HTTPClient) BoardUnarchiveProject(ctx context.Context, projectID, requestID string) (json.RawMessage, error) {
	return c.boardProjectLifecycle(ctx, projectID, "unarchive", requestID)
}

func (c *HTTPClient) BoardProjectPause(ctx context.Context, projectID, requestID string) (json.RawMessage, error) {
	return c.boardProjectLifecycle(ctx, projectID, "pause", requestID)
}

func (c *HTTPClient) BoardProjectResume(ctx context.Context, projectID, requestID string) (json.RawMessage, error) {
	return c.boardProjectLifecycle(ctx, projectID, "resume", requestID)
}

func (c *HTTPClient) BoardListTasks(ctx context.Context, projectID, stage, failed string) (json.RawMessage, error) {
	if err := validateID(projectID, "project_id"); err != nil {
		return nil, err
	}
	path := "/api/v1/me/projects/" + projectID + "/tasks"
	query := url.Values{}
	if stage != "" {
		query.Set("stage", stage)
	}
	if failed == "true" || failed == "false" {
		query.Set("failed", failed)
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	return c.doRaw(ctx, http.MethodGet, path, nil)
}

// BoardSearchQuery is the board search projection's filter set (§4.8's
// search box): all fields except Q optional.
type BoardSearchQuery struct {
	Q       string
	Project string
	Epic    string
	Stage   string
	Tags    []string
}

func (c *HTTPClient) BoardListEpics(ctx context.Context, projectID string) (json.RawMessage, error) {
	if err := validateID(projectID, "project_id"); err != nil {
		return nil, err
	}
	return c.doRaw(ctx, http.MethodGet, "/api/v1/me/projects/"+projectID+"/epics", nil)
}

func (c *HTTPClient) BoardSearch(ctx context.Context, query BoardSearchQuery) (json.RawMessage, error) {
	params := url.Values{}
	params.Set("q", query.Q)
	if query.Project != "" {
		params.Set("project", query.Project)
	}
	if query.Epic != "" {
		params.Set("epic", query.Epic)
	}
	if query.Stage != "" {
		params.Set("stage", query.Stage)
	}
	for _, tag := range query.Tags {
		params.Add("tag", tag)
	}
	return c.doRaw(ctx, http.MethodGet, "/api/v1/me/board/search?"+params.Encode(), nil)
}

func (c *HTTPClient) BoardHealth(ctx context.Context) (json.RawMessage, error) {
	return c.doRaw(ctx, http.MethodGet, "/api/v1/me/board/health", nil)
}

func (c *HTTPClient) BoardCreateEpic(ctx context.Context, projectID string, body BoardEpicBody) (json.RawMessage, error) {
	if err := validateID(projectID, "project_id"); err != nil {
		return nil, err
	}
	return c.doRaw(ctx, http.MethodPost, "/api/v1/me/projects/"+projectID+"/epics", body)
}

func (c *HTTPClient) BoardGetEpic(ctx context.Context, epicID string) (json.RawMessage, error) {
	if err := validateID(epicID, "epic_id"); err != nil {
		return nil, err
	}
	return c.doRaw(ctx, http.MethodGet, "/api/v1/me/epics/"+epicID, nil)
}

func (c *HTTPClient) BoardUpdateEpic(ctx context.Context, epicID string, body BoardEpicBody) (json.RawMessage, error) {
	if err := validateID(epicID, "epic_id"); err != nil {
		return nil, err
	}
	return c.doRaw(ctx, http.MethodPatch, "/api/v1/me/epics/"+epicID, body)
}

func (c *HTTPClient) boardEpicLifecycle(ctx context.Context, epicID, verb, requestID string) (json.RawMessage, error) {
	if err := validateID(epicID, "epic_id"); err != nil {
		return nil, err
	}
	return c.doRaw(ctx, http.MethodPost, "/api/v1/me/epics/"+epicID+"/"+verb, boardRequestIDBody{RequestID: requestID})
}

func (c *HTTPClient) BoardEpicActivate(ctx context.Context, epicID string, ackInactiveDeps bool, requestID string) (json.RawMessage, error) {
	if err := validateID(epicID, "epic_id"); err != nil {
		return nil, err
	}
	return c.doRaw(ctx, http.MethodPost, "/api/v1/me/epics/"+epicID+"/activate",
		boardActivateBody{AcknowledgeInactiveDeps: ackInactiveDeps, RequestID: requestID})
}

func (c *HTTPClient) BoardEpicPause(ctx context.Context, epicID, requestID string) (json.RawMessage, error) {
	return c.boardEpicLifecycle(ctx, epicID, "pause", requestID)
}

func (c *HTTPClient) BoardEpicArchive(ctx context.Context, epicID, requestID string) (json.RawMessage, error) {
	return c.boardEpicLifecycle(ctx, epicID, "archive", requestID)
}

func (c *HTTPClient) BoardEpicUnarchive(ctx context.Context, epicID, requestID string) (json.RawMessage, error) {
	return c.boardEpicLifecycle(ctx, epicID, "unarchive", requestID)
}

// boardLifecycleBody mirrors the REST boardLifecycleRequest.
type boardLifecycleBody struct {
	RequestID string `json:"requestId,omitempty"`
}

// boardActivateBody mirrors the REST boardActivateRequest.
type boardActivateBody struct {
	AcknowledgeInactiveDeps bool   `json:"acknowledgeInactiveDeps"`
	RequestID               string `json:"requestId,omitempty"`
}

func (c *HTTPClient) BoardDeleteEpic(ctx context.Context, epicID string, force bool) (json.RawMessage, error) {
	if err := validateID(epicID, "epic_id"); err != nil {
		return nil, err
	}
	return c.doRaw(ctx, http.MethodDelete, "/api/v1/me/epics/"+epicID+forceQuery(force), nil)
}

func (c *HTTPClient) BoardDeleteStory(ctx context.Context, taskID string, reconnect bool) (json.RawMessage, error) {
	if err := validateID(taskID, "task_id"); err != nil {
		return nil, err
	}
	return c.doRaw(ctx, http.MethodDelete, "/api/v1/me/tasks/"+taskID+boolQuery("reconnect", reconnect), nil)
}

func (c *HTTPClient) BoardPauseStory(ctx context.Context, taskID, requestID string) (json.RawMessage, error) {
	if err := validateID(taskID, "task_id"); err != nil {
		return nil, err
	}
	return c.doRaw(ctx, http.MethodPost, "/api/v1/me/tasks/"+taskID+"/pause", boardLifecycleBody{RequestID: requestID})
}

func (c *HTTPClient) BoardResumeStory(ctx context.Context, taskID, requestID string) (json.RawMessage, error) {
	if err := validateID(taskID, "task_id"); err != nil {
		return nil, err
	}
	return c.doRaw(ctx, http.MethodPost, "/api/v1/me/tasks/"+taskID+"/resume", boardLifecycleBody{RequestID: requestID})
}

func (c *HTTPClient) BoardImportPlan(ctx context.Context, projectID string, body BoardPlanBody) (json.RawMessage, error) {
	if err := validateID(projectID, "project_id"); err != nil {
		return nil, err
	}
	return c.doRaw(ctx, http.MethodPost, "/api/v1/me/projects/"+projectID+"/import-plan", body)
}

// forceQuery renders the epic-delete force flag ("" or "?force=true").
func forceQuery(force bool) string { return boolQuery("force", force) }

// boolQuery renders "" or "?<key>=true".
func boolQuery(key string, v bool) string {
	if v {
		return "?" + key + "=true"
	}
	return ""
}

func (c *HTTPClient) BoardCreateStory(ctx context.Context, epicID string, body BoardStoryBody) (json.RawMessage, error) {
	if err := validateID(epicID, "epic_id"); err != nil {
		return nil, err
	}
	return c.doRaw(ctx, http.MethodPost, "/api/v1/me/epics/"+epicID+"/tasks", body)
}

func (c *HTTPClient) BoardGetStory(ctx context.Context, taskID string) (json.RawMessage, error) {
	if err := validateID(taskID, "task_id"); err != nil {
		return nil, err
	}
	return c.doRaw(ctx, http.MethodGet, "/api/v1/me/tasks/"+taskID, nil)
}

func (c *HTTPClient) BoardStoryEvents(ctx context.Context, taskID string, limit int) (json.RawMessage, error) {
	if err := validateID(taskID, "task_id"); err != nil {
		return nil, err
	}
	path := "/api/v1/me/tasks/" + taskID + "/events"
	if limit > 0 {
		path = fmt.Sprintf("%s?limit=%d", path, limit)
	}
	return c.doRaw(ctx, http.MethodGet, path, nil)
}

func (c *HTTPClient) BoardUpdateStory(ctx context.Context, taskID string, body BoardStoryBody) (json.RawMessage, error) {
	if err := validateID(taskID, "task_id"); err != nil {
		return nil, err
	}
	return c.doRaw(ctx, http.MethodPatch, "/api/v1/me/tasks/"+taskID, body)
}

func (c *HTTPClient) BoardMoveStage(ctx context.Context, taskID, toStage, evidenceURL, requestID string, close ...BoardManualClose) (json.RawMessage, error) {
	if err := validateID(taskID, "task_id"); err != nil {
		return nil, err
	}
	body := boardMoveStageBody{ToStage: toStage, EvidenceURL: evidenceURL, RequestID: requestID}
	if len(close) > 0 {
		body.Reason, body.PRRef = close[0].Reason, close[0].PRRef
	}
	return c.doRaw(ctx, http.MethodPost, "/api/v1/me/tasks/"+taskID+"/move-stage", body)
}

// BoardVerdictFinding is one localized defect in a verdict payload
// (#1832 item 5 — mirrors board.VerdictFinding).
type BoardVerdictFinding struct {
	Severity       string `json:"severity"`
	Pointer        string `json:"pointer"`
	CriterionIndex *int   `json:"criterionIndex,omitempty"`
}

// BoardVerdictBody is the POST /me/tasks/:id/verdict payload.
type BoardVerdictBody struct {
	Verdict     string                `json:"verdict"`
	Findings    []BoardVerdictFinding `json:"findings,omitempty"`
	Reviewer    string                `json:"reviewer"`
	EvidenceURL string                `json:"evidenceUrl,omitempty"`
	RequestID   string                `json:"requestId,omitempty"`
}

func (c *HTTPClient) BoardRecordVerdict(ctx context.Context, taskID string, body BoardVerdictBody) (json.RawMessage, error) {
	if err := validateID(taskID, "task_id"); err != nil {
		return nil, err
	}
	return c.doRaw(ctx, http.MethodPost, "/api/v1/me/tasks/"+taskID+"/verdict", body)
}

// BoardWrapUpVerdictBody is the POST /me/tasks/:id/wrapup-verdict payload
// (the epic wrap-up review's engine-owned close schema).
type BoardWrapUpVerdictBody struct {
	Verdict    string   `json:"verdict"`
	ReportURL  string   `json:"reportUrl"`
	GapRefs    []string `json:"gapRefs,omitempty"`
	Notes      string   `json:"notes,omitempty"`
	Reviewer   string   `json:"reviewer"`
	ClaimToken string   `json:"claimToken,omitempty"`
	RequestID  string   `json:"requestId,omitempty"`
}

func (c *HTTPClient) BoardRecordWrapUpVerdict(ctx context.Context, taskID string, body BoardWrapUpVerdictBody) (json.RawMessage, error) {
	if err := validateID(taskID, "task_id"); err != nil {
		return nil, err
	}
	return c.doRaw(ctx, http.MethodPost, "/api/v1/me/tasks/"+taskID+"/wrapup-verdict", body)
}

func (c *HTTPClient) BoardAckEpicWrapUp(ctx context.Context, epicID, requestID string) (json.RawMessage, error) {
	if err := validateID(epicID, "epic_id"); err != nil {
		return nil, err
	}
	var body any
	if requestID != "" {
		body = boardAckBody{RequestID: requestID}
	}
	return c.doRaw(ctx, http.MethodPost, "/api/v1/me/epics/"+epicID+"/ack-wrapup", body)
}

// boardAckBody is the POST /me/epics/:id/ack-wrapup payload (the
// idempotency key alone — the verb takes no content).
type boardAckBody struct {
	RequestID string `json:"requestId,omitempty"`
}

func (c *HTTPClient) BoardStoryVerdicts(ctx context.Context, taskID string) (json.RawMessage, error) {
	if err := validateID(taskID, "task_id"); err != nil {
		return nil, err
	}
	return c.doRaw(ctx, http.MethodGet, "/api/v1/me/tasks/"+taskID+"/verdicts", nil)
}

// boardStartBody is the optional body for POST /me/tasks/:id/start —
// its own type (r1: not boardCancelBody's) so the two DTOs cannot
// silently diverge when one grows a field.
type boardStartBody struct {
	RequestID string `json:"requestId,omitempty"`
}

func (c *HTTPClient) BoardStartStory(ctx context.Context, taskID, requestID string) (json.RawMessage, error) {
	if err := validateID(taskID, "task_id"); err != nil {
		return nil, err
	}
	var body any
	if requestID != "" {
		body = boardStartBody{RequestID: requestID}
	}
	return c.doRaw(ctx, http.MethodPost, "/api/v1/me/tasks/"+taskID+"/start", body)
}

// boardBulkStartBody is the POST /me/tasks/bulk-start payload (#1836).
type boardBulkStartBody struct {
	TaskIDs   []string `json:"taskIds"`
	RequestID string   `json:"requestId,omitempty"`
}

// boardBulkMoveStageBody is the POST /me/tasks/bulk-move-stage payload
// (#1836) — its own type so the DTOs cannot silently diverge.
type boardBulkMoveStageBody struct {
	TaskIDs     []string `json:"taskIds"`
	ToStage     string   `json:"toStage"`
	EvidenceURL string   `json:"evidenceUrl,omitempty"`
	RequestID   string   `json:"requestId,omitempty"`
}

// boardBulkDeleteBody is the POST /me/tasks/bulk-delete payload
// (#1836 sibling — ONE shared reconnect flag across the batch).
type boardBulkDeleteBody struct {
	TaskIDs   []string `json:"taskIds"`
	Reconnect bool     `json:"reconnect"`
	RequestID string   `json:"requestId,omitempty"`
}

// BoardStartStories is the bulk claim (#1836): N manual dispatches, one
// call, per-item result array.
func (c *HTTPClient) BoardStartStories(ctx context.Context, taskIDs []string, requestID string) (json.RawMessage, error) {
	if len(taskIDs) == 0 || len(taskIDs) > board.BulkMaxItems {
		return nil, fmt.Errorf("task_ids must carry 1 to %d tasks (got %d)", board.BulkMaxItems, len(taskIDs))
	}
	return c.doRaw(ctx, http.MethodPost, "/api/v1/me/tasks/bulk-start",
		boardBulkStartBody{TaskIDs: taskIDs, RequestID: requestID})
}

// BoardMoveStageBulk is the bulk complete (#1836): one shared target
// stage + evidence across a batch, per-item result array.
func (c *HTTPClient) BoardMoveStageBulk(ctx context.Context, taskIDs []string, toStage, evidenceURL, requestID string) (json.RawMessage, error) {
	if len(taskIDs) == 0 || len(taskIDs) > board.BulkMaxItems {
		return nil, fmt.Errorf("task_ids must carry 1 to %d tasks (got %d)", board.BulkMaxItems, len(taskIDs))
	}
	return c.doRaw(ctx, http.MethodPost, "/api/v1/me/tasks/bulk-move-stage",
		boardBulkMoveStageBody{TaskIDs: taskIDs, ToStage: toStage, EvidenceURL: evidenceURL, RequestID: requestID})
}

// BoardDeleteStoriesBulk is the bulk delete (#1836 sibling): the
// delete_task(s) batch, one shared reconnect flag, per-item result
// array.
func (c *HTTPClient) BoardDeleteStoriesBulk(ctx context.Context, taskIDs []string, reconnect bool, requestID string) (json.RawMessage, error) {
	if len(taskIDs) == 0 || len(taskIDs) > board.BulkMaxItems {
		return nil, fmt.Errorf("task_ids must carry 1 to %d tasks (got %d)", board.BulkMaxItems, len(taskIDs))
	}
	return c.doRaw(ctx, http.MethodPost, "/api/v1/me/tasks/bulk-delete",
		boardBulkDeleteBody{TaskIDs: taskIDs, Reconnect: reconnect, RequestID: requestID})
}

// BoardRearmStory is board_rearm_story (#1832 WS3): re-pool an
// attempts-exhausted row (000050: stage=failed, origin=escalated).
func (c *HTTPClient) BoardRearmStory(ctx context.Context, taskID, requestID string) (json.RawMessage, error) {
	if err := validateID(taskID, "task_id"); err != nil {
		return nil, err
	}
	var body any
	if requestID != "" {
		body = boardStartBody{RequestID: requestID}
	}
	return c.doRaw(ctx, http.MethodPost, "/api/v1/me/tasks/"+taskID+"/rearm", body)
}

// boardDeposeBody is the DEPOSED directive's payload (S5): the salvage
// pointer the row records.
type boardDeposeBody struct {
	Branch    string `json:"branch,omitempty"`
	PR        string `json:"pr,omitempty"`
	Head      string `json:"head,omitempty"`
	State     string `json:"state,omitempty"`
	Note      string `json:"note,omitempty"`
	RequestID string `json:"requestId,omitempty"`
}

// BoardDeposeStory is board_depose_story (S5; the REST wire term is
// 'task'): depose a LAPSED claim, recording the salvage pointer
// (branch/PR/last known state) on the row — the next claim's charter
// embeds it (inherit, don't restart).
func (c *HTTPClient) BoardDeposeStory(ctx context.Context, taskID string, ptr board.SalvagePointer, requestID string) (json.RawMessage, error) {
	if err := validateID(taskID, "task_id"); err != nil {
		return nil, err
	}
	body := boardDeposeBody{
		Branch: ptr.Branch, PR: ptr.PR, Head: ptr.Head, State: ptr.State, Note: ptr.Note,
		RequestID: requestID,
	}
	return c.doRaw(ctx, http.MethodPost, "/api/v1/me/tasks/"+taskID+"/depose", body)
}

func (c *HTTPClient) BoardAddDependency(ctx context.Context, taskID, dependsOn, requestID string) (json.RawMessage, error) {
	if err := validateID(taskID, "task_id"); err != nil {
		return nil, err
	}
	return c.doRaw(ctx, http.MethodPost, "/api/v1/me/tasks/"+taskID+"/dependencies",
		boardDependencyBody{DependsOn: dependsOn, RequestID: requestID})
}

func (c *HTTPClient) BoardRemoveDependency(ctx context.Context, taskID, dependsOn, requestID string) error {
	if err := validateID(taskID, "task_id"); err != nil {
		return err
	}
	// r1: dependsOn is path-interpolated too — the same per-ID gate every
	// sibling applies (a malformed id must answer the clean validation
	// error, never a mangled request or a foreign-route 404).
	if err := validateID(dependsOn, "depends_on"); err != nil {
		return err
	}
	path := "/api/v1/me/tasks/" + taskID + "/dependencies/" + dependsOn
	if requestID != "" {
		path += "?requestId=" + url.QueryEscape(requestID)
	}
	return c.doJSON(ctx, http.MethodDelete, path, nil, nil)
}
