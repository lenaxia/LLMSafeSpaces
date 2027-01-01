// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package llmsafespaces

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// WorkspacesService handles workspace operations.
type WorkspacesService struct{ c *Client }

func (s *WorkspacesService) List(ctx context.Context, limit, offset int) (*WorkspaceListResult, error) {
	var result WorkspaceListResult
	err := s.c.do(ctx, "GET", fmt.Sprintf("/workspaces?limit=%d&offset=%d", limit, offset), nil, &result)
	return &result, err
}

func (s *WorkspacesService) Create(ctx context.Context, req CreateWorkspaceRequest) (*Workspace, error) {
	var ws Workspace
	err := s.c.do(ctx, "POST", "/workspaces", req, &ws)
	return &ws, err
}

func (s *WorkspacesService) Get(ctx context.Context, id string) (*Workspace, error) {
	var ws Workspace
	err := s.c.do(ctx, "GET", "/workspaces/"+id, nil, &ws)
	return &ws, err
}

func (s *WorkspacesService) Delete(ctx context.Context, id string) error {
	return s.c.do(ctx, "DELETE", "/workspaces/"+id, nil, nil)
}

func (s *WorkspacesService) Suspend(ctx context.Context, id string) error {
	return s.c.do(ctx, "POST", "/workspaces/"+id+"/suspend", nil, nil)
}

func (s *WorkspacesService) Restart(ctx context.Context, id string) error {
	return s.c.do(ctx, "POST", "/workspaces/"+id+"/restart", nil, nil)
}

// RefreshCompute re-syncs the workspace's resource defaults with the platform's
// current configuration and rebuilds the pod so it picks up the latest runtime
// image version. Returns the bumped restart generation.
func (s *WorkspacesService) RefreshCompute(ctx context.Context, id string) (*RefreshWorkspaceResult, error) {
	var resp RefreshWorkspaceResult
	err := s.c.do(ctx, "POST", "/workspaces/"+id+"/refresh-compute", nil, &resp)
	return &resp, err
}

func (s *WorkspacesService) Rename(ctx context.Context, id, name string) error {
	return s.c.do(ctx, "PUT", "/workspaces/"+id, map[string]string{"name": name}, nil)
}

func (s *WorkspacesService) Activate(ctx context.Context, id string) (*ActivateWorkspaceResponse, error) {
	var resp ActivateWorkspaceResponse
	err := s.c.do(ctx, "POST", "/workspaces/"+id+"/activate", nil, &resp)
	return &resp, err
}

func (s *WorkspacesService) GetStatus(ctx context.Context, id string) (*WorkspaceStatus, error) {
	var st WorkspaceStatus
	err := s.c.do(ctx, "GET", "/workspaces/"+id+"/status", nil, &st)
	return &st, err
}

func (s *WorkspacesService) SetBindings(ctx context.Context, id string, secretIDs []string) error {
	body := map[string][]string{"secretIds": secretIDs}
	return s.c.do(ctx, "PUT", "/workspaces/"+id+"/bindings", body, nil)
}

func (s *WorkspacesService) GetBindings(ctx context.Context, id string) (*BindingsResponse, error) {
	var resp BindingsResponse
	err := s.c.do(ctx, "GET", "/workspaces/"+id+"/bindings", nil, &resp)
	return &resp, err
}

func (s *WorkspacesService) ReloadSecrets(ctx context.Context, id string) (*ReloadResult, error) {
	var result ReloadResult
	err := s.c.do(ctx, "POST", "/workspaces/"+id+"/reload-secrets", nil, &result)
	return &result, err
}

func (s *WorkspacesService) SetEnv(ctx context.Context, id string, vars map[string]string) error {
	body := map[string]any{"vars": vars}
	return s.c.do(ctx, "PUT", "/workspaces/"+id+"/env", body, nil)
}

func (s *WorkspacesService) GetEnv(ctx context.Context, id string) (map[string]any, error) {
	var result map[string]any
	err := s.c.do(ctx, "GET", "/workspaces/"+id+"/env", nil, &result)
	return result, err
}

func (s *WorkspacesService) DeleteEnv(ctx context.Context, id, varName string) error {
	return s.c.do(ctx, "DELETE", "/workspaces/"+id+"/env/"+varName, nil, nil)
}

// SetDevPreview toggles the authenticated dev-preview tunnel (Epic 66).
func (s *WorkspacesService) SetDevPreview(ctx context.Context, id string, enabled bool) error {
	return s.c.do(ctx, "PUT", "/workspaces/"+id+"/dev-preview", map[string]bool{"enabled": enabled}, nil)
}

// DevPreviewURL returns the URL to open the dev-preview proxy in a browser.
// The URL is authenticated via session cookie; no token in the URL.
// The dev server must be running on `port` inside the workspace.
func (s *WorkspacesService) DevPreviewURL(id string, port int, path string) string {
	if path == "" {
		path = "/"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return s.c.baseURL + "/api/v1/workspaces/" + id + "/dev-preview/" + strconv.Itoa(port) + path
}

func (s *WorkspacesService) GetModels(ctx context.Context, id string) (*ModelListResponse, error) {
	var resp ModelListResponse
	err := s.c.do(ctx, "GET", "/workspaces/"+id+"/models", nil, &resp)
	return &resp, err
}

func (s *WorkspacesService) SetModel(ctx context.Context, id, model string) error {
	return s.c.do(ctx, "PUT", "/workspaces/"+id+"/model", map[string]string{"model": model}, nil)
}

func (s *WorkspacesService) ReloadAgent(ctx context.Context, id string) error {
	return s.c.do(ctx, "POST", "/workspaces/"+id+"/agent/reload", nil, nil)
}

// BindHarness binds an UNBOUND workspace's harness exactly once (PUT
// /workspaces/{id}/harness; owner ruling 2026-11-16: workspaces do NOT
// switch harnesses). Binding the same value on an already-bound
// workspace is the idempotent already-bound path; any other value on a
// bound workspace is a 409 harness_immutable. There is no switch or
// recreate path.
func (s *WorkspacesService) BindHarness(ctx context.Context, id, harness string) (*BindHarnessResult, error) {
	var result BindHarnessResult
	err := s.c.do(ctx, "PUT", "/workspaces/"+id+"/harness", BindHarnessRequest{Harness: harness}, &result)
	return &result, err
}

// SessionsService handles session operations.
type SessionsService struct{ c *Client }

// Ensure creates a session, activating the workspace if needed. The
// workspace's BOUND harness serves the create; on an unbound workspace
// this binds opencode, the non-interactive default (owner ruling
// 2026-11-16: bind-once).
func (s *SessionsService) Ensure(ctx context.Context, workspaceID string) (*EnsureSessionResponse, error) {
	var resp EnsureSessionResponse
	err := s.c.do(ctx, "POST", "/workspaces/"+workspaceID+"/sessions/new", nil, &resp)
	return &resp, err
}

// EnsureWithHarness is Ensure with an explicit harness choice — the
// frontend picker's submit on an UNBOUND workspace: the harness binds
// atomically with the session (owner ruling 2026-11-16: bind-once). On
// a bound workspace the harness must match or be empty (mismatch: 409
// harness_immutable).
func (s *SessionsService) EnsureWithHarness(ctx context.Context, workspaceID, harness string) (*EnsureSessionResponse, error) {
	body := map[string]string{"harness": harness}
	var resp EnsureSessionResponse
	err := s.c.do(ctx, "POST", "/workspaces/"+workspaceID+"/sessions/new", body, &resp)
	return &resp, err
}

// SendMessage delivers a user message synchronously and returns the
// completed assistant Message in contract shape (pkg/session).
func (s *SessionsService) SendMessage(ctx context.Context, workspaceID, sessionID, content string) (*Message, error) {
	body := map[string]any{
		"content": content,
		"parts":   []map[string]string{{"type": "text", "text": content}},
	}
	var msg Message
	err := s.c.do(ctx, "POST", fmt.Sprintf("/workspaces/%s/sessions/%s/message", workspaceID, sessionID), body, &msg)
	return &msg, err
}

// GetHistory returns the session transcript in contract shape.
func (s *SessionsService) GetHistory(ctx context.Context, workspaceID, sessionID string) ([]Message, error) {
	var result []Message
	err := s.c.do(ctx, "GET", fmt.Sprintf("/workspaces/%s/sessions/%s/message", workspaceID, sessionID), nil, &result)
	return result, err
}

// HistoryPage is one page of session history plus the cursor for the next
// (older) page. NextCursor is empty when the beginning of the session was
// reached (no X-Next-Cursor response header).
type HistoryPage struct {
	Messages   []Message
	NextCursor string
}

// GetHistoryPage fetches one page of session history. limit <= 0 and an
// empty before are omitted from the query (server defaults: limit 50,
// newest page).
func (s *SessionsService) GetHistoryPage(ctx context.Context, workspaceID, sessionID string, limit int, before string) (*HistoryPage, error) {
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if before != "" {
		q.Set("before", before)
	}
	path := fmt.Sprintf("/workspaces/%s/sessions/%s/message", workspaceID, sessionID)
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var msgs []Message
	header, err := s.c.doWithHeader(ctx, "GET", path, nil, &msgs)
	if err != nil {
		return nil, err
	}
	return &HistoryPage{Messages: msgs, NextCursor: header.Get("X-Next-Cursor")}, nil
}

func (s *SessionsService) Abort(ctx context.Context, workspaceID, sessionID string) error {
	return s.c.do(ctx, "POST", fmt.Sprintf("/workspaces/%s/sessions/%s/abort", workspaceID, sessionID), nil, nil)
}

// List returns the workspace's sessions. #1735: archived sessions are
// opt-in — excluded by default; pass includeArchived=true to include
// them.
func (s *SessionsService) List(ctx context.Context, workspaceID string, includeArchived ...bool) ([]SessionListItem, error) {
	path := "/workspaces/" + workspaceID + "/sessions"
	if len(includeArchived) > 0 && includeArchived[0] {
		path += "?include_archived=true"
	}
	var result []SessionListItem
	err := s.c.do(ctx, "GET", path, nil, &result)
	return result, err
}

func (s *SessionsService) GetActive(ctx context.Context, workspaceID string) (*ActiveSessionsResponse, error) {
	var resp ActiveSessionsResponse
	err := s.c.do(ctx, "GET", "/workspaces/"+workspaceID+"/sessions/active", nil, &resp)
	return &resp, err
}

func (s *SessionsService) Rename(ctx context.Context, workspaceID, sessionID, title string) error {
	return s.c.do(ctx, "PUT",
		fmt.Sprintf("/workspaces/%s/sessions/%s/title", workspaceID, sessionID),
		map[string]string{"title": title}, nil)
}

// Get returns one session in contract shape (pkg/session Session).
func (s *SessionsService) Get(ctx context.Context, workspaceID, sessionID string) (*Session, error) {
	var result Session
	err := s.c.do(ctx, "GET", fmt.Sprintf("/workspaces/%s/sessions/%s", workspaceID, sessionID), nil, &result)
	return &result, err
}

// SendPromptAsync delivers a prompt asynchronously into the delivery
// outbox (202) and returns the accepted-entry receipt; the agent's reply
// arrives on the workspace SSE stream. A retried clientMessageID answers
// 200 with the ORIGINAL accepted entry (status "duplicate"). The body
// carries the parts shape the API extracts text from. Optional files are
// upload-namespace paths returned by WorkspacesService.UploadFile
// (Epic 68): the API composes the v1 attachment manifest into the
// dispatched text.
func (s *SessionsService) SendPromptAsync(ctx context.Context, workspaceID, sessionID, message string, files ...string) (*PromptAccepted, error) {
	body := map[string]any{
		"parts": []map[string]string{{"type": "text", "text": message}},
	}
	if len(files) > 0 {
		body["files"] = files
	}
	var rcpt PromptAccepted
	err := s.c.do(ctx, "POST", fmt.Sprintf("/workspaces/%s/sessions/%s/prompt", workspaceID, sessionID), body, &rcpt)
	return &rcpt, err
}

func (s *SessionsService) Delete(ctx context.Context, workspaceID, sessionID string) error {
	return s.c.do(ctx, "DELETE", fmt.Sprintf("/workspaces/%s/sessions/%s", workspaceID, sessionID), nil, nil)
}

// Enqueue queues a message for a busy session and returns the queue
// message ID. Optional files are upload-namespace paths (Epic 68) —
// same manifest composition as the prompt route.
func (s *SessionsService) Enqueue(ctx context.Context, workspaceID, sessionID, text string, files ...string) (string, error) {
	var resp struct {
		MessageID string `json:"messageID"`
	}
	body := map[string]any{"text": text}
	if len(files) > 0 {
		body["files"] = files
	}
	err := s.c.do(ctx, "POST", fmt.Sprintf("/workspaces/%s/sessions/%s/queue", workspaceID, sessionID), body, &resp)
	return resp.MessageID, err
}

// ListQueue returns messages currently queued for the session.
//
// Deprecated: Under the V2 session-queue model (Epic 63), the queue is
// inboard in opencode and this endpoint returns a best-effort shadow
// derived from SSE events. Fields like RetryCount are vestigial. SDK
// consumers who need queue visibility should subscribe to the workspace
// SSE stream and track queue.update events. This method will be removed
// in the next major version.
func (s *SessionsService) ListQueue(ctx context.Context, workspaceID, sessionID string) ([]QueuedMessage, error) {
	var resp struct {
		Messages []QueuedMessage `json:"messages"`
	}
	err := s.c.do(ctx, "GET", fmt.Sprintf("/workspaces/%s/sessions/%s/queue", workspaceID, sessionID), nil, &resp)
	return resp.Messages, err
}

// DismissQueued removes a queued message.
//
// Deprecated: Under the V2 session-queue model (Epic 63), abort is
// non-destructive and queued messages survive. Dismiss removes the
// message from the best-effort shadow only; it does not revoke the
// durable input in opencode. This method will be removed in the next
// major version.
func (s *SessionsService) DismissQueued(ctx context.Context, workspaceID, sessionID, messageID string) error {
	return s.c.do(ctx, "DELETE", fmt.Sprintf("/workspaces/%s/sessions/%s/queue/%s", workspaceID, sessionID, messageID), nil, nil)
}

func (s *SessionsService) MarkSeen(ctx context.Context, workspaceID, sessionID string) error {
	return s.c.do(ctx, "PUT", fmt.Sprintf("/workspaces/%s/sessions/%s/seen", workspaceID, sessionID), nil, nil)
}

// SetArchived archives (true) or unarchives (false) a session (#1627).
// Archived sessions are read-only: chat sends are rejected with 409
// session_archived, history stays viewable, and unarchiving restores
// chat instantly. The agent-side session is untouched.
func (s *SessionsService) SetArchived(ctx context.Context, workspaceID, sessionID string, archived bool) error {
	return s.c.do(ctx, "PUT", fmt.Sprintf("/workspaces/%s/sessions/%s/archived", workspaceID, sessionID),
		map[string]bool{"archived": archived}, nil)
}

// AuthService handles authentication operations.
type AuthService struct{ c *Client }

func (s *AuthService) Me(ctx context.Context) (map[string]any, error) {
	var result map[string]any
	err := s.c.do(ctx, "GET", "/auth/me", nil, &result)
	return result, err
}

func (s *AuthService) CreateAPIKey(ctx context.Context, name string) (*APIKey, error) {
	var key APIKey
	err := s.c.do(ctx, "POST", "/auth/api-keys", map[string]string{"name": name}, &key)
	return &key, err
}

func (s *AuthService) ListAPIKeys(ctx context.Context) ([]APIKey, error) {
	var keys []APIKey
	err := s.c.do(ctx, "GET", "/auth/api-keys", nil, &keys)
	return keys, err
}

func (s *AuthService) DeleteAPIKey(ctx context.Context, id string) error {
	return s.c.do(ctx, "DELETE", "/auth/api-keys/"+id, nil, nil)
}

// SecretsService handles secret operations.
type SecretsService struct{ c *Client }

func (s *SecretsService) Create(ctx context.Context, name, secretType, value string) (*SecretResponse, error) {
	return s.CreateWithMetadata(ctx, name, secretType, value, nil)
}

// CreateWithMetadata creates a secret with optional metadata (e.g.
// {"var_name":"DB_URL"} for env-secrets, {"key_type":"ed25519"} for ssh-keys).
func (s *SecretsService) CreateWithMetadata(ctx context.Context, name, secretType, value string, metadata map[string]string) (*SecretResponse, error) {
	body := map[string]any{"name": name, "type": secretType, "value": value}
	if metadata != nil {
		body["metadata"] = metadata
	}
	var resp SecretResponse
	err := s.c.do(ctx, "POST", "/secrets", body, &resp)
	return &resp, err
}

func (s *SecretsService) List(ctx context.Context) ([]SecretResponse, error) {
	// The API returns {"secrets": [...]}. Decode once; no second HTTP request.
	var wrapper struct {
		Secrets []SecretResponse `json:"secrets"`
	}
	err := s.c.do(ctx, "GET", "/secrets", nil, &wrapper)
	if err != nil {
		return nil, err
	}
	return wrapper.Secrets, nil
}

func (s *SecretsService) Get(ctx context.Context, id string) (*SecretResponse, error) {
	var resp SecretResponse
	err := s.c.do(ctx, "GET", "/secrets/"+id, nil, &resp)
	return &resp, err
}

func (s *SecretsService) Update(ctx context.Context, id, value string) error {
	return s.c.do(ctx, "PUT", "/secrets/"+id, map[string]string{"value": value}, nil)
}

func (s *SecretsService) Delete(ctx context.Context, id string) error {
	return s.c.do(ctx, "DELETE", "/secrets/"+id, nil, nil)
}

func (s *SecretsService) Reveal(ctx context.Context, id, password string) (string, error) {
	var resp struct {
		Value string `json:"value"`
	}
	err := s.c.do(ctx, "POST", "/secrets/"+id+"/reveal", map[string]string{"password": password}, &resp)
	return resp.Value, err
}

func (s *SecretsService) GetAuditLog(ctx context.Context) ([]AuditEntry, error) {
	var wrapper struct {
		Entries []AuditEntry `json:"entries"`
	}
	err := s.c.do(ctx, "GET", "/secrets/audit", nil, &wrapper)
	return wrapper.Entries, err
}

func (s *SecretsService) GetBindingsForSecret(ctx context.Context, id string) ([]string, error) {
	var wrapper struct {
		Workspaces []string `json:"workspaces"`
	}
	err := s.c.do(ctx, "GET", "/secrets/"+id+"/bindings", nil, &wrapper)
	return wrapper.Workspaces, err
}

// TerminalService handles terminal operations.
type TerminalService struct{ c *Client }

func (s *TerminalService) GetTicket(ctx context.Context, workspaceID string) (*TerminalTicket, error) {
	var ticket TerminalTicket
	err := s.c.do(ctx, "POST", "/workspaces/"+workspaceID+"/terminal/ticket", nil, &ticket)
	return &ticket, err
}

// TextContent returns the concatenated text of a Message's text parts —
// the convenience view for callers that don't render parts.
func (m *Message) TextContent() string {
	if m == nil {
		return ""
	}
	if m.Text != "" {
		return m.Text
	}
	var sb strings.Builder
	for _, p := range m.Parts {
		if p.Type == "text" {
			sb.WriteString(p.Text)
		}
	}
	return sb.String()
}

// UserSettingsService handles user settings.
type UserSettingsService struct{ c *Client }

func (s *UserSettingsService) Get(ctx context.Context) (*UserSettings, error) {
	var result UserSettings
	err := s.c.do(ctx, "GET", "/users/me/settings", nil, &result)
	return &result, err
}

func (s *UserSettingsService) GetSchema(ctx context.Context) (map[string]any, error) {
	var result map[string]any
	err := s.c.do(ctx, "GET", "/users/me/settings/schema", nil, &result)
	return result, err
}

func (s *UserSettingsService) Set(ctx context.Context, key string, value any) (map[string]any, error) {
	var result map[string]any
	err := s.c.do(ctx, "PUT", "/users/me/settings/"+key, map[string]any{"value": value}, &result)
	return result, err
}

// AccountService handles account key management.
type AccountService struct{ c *Client }

// --- Provider Credentials (Epic 30) ---

// ProviderCredentialResponse is the API response for a provider credential.
//
// Epic 55 identity model:
//   - Kind: SDK-class enum (openai, anthropic, openai_compatible, ...).
//     Determines which adapter opencode loads.
//   - Slug: per-owner unique identity AND the literal key in
//     agent-config.json's provider map. opencode persists this as
//     `providerID` on session records.
//   - Name: free-form UX display label.
//
// ModelContextLimits and ModelOutputLimits map model IDs to per-model token
// limits. Both maps MUST be populated together for a given model id for the
// limit to take effect in the running workspace: opencode's config JSON Schema
// requires both `limit.context` and `limit.output` to be set whenever the
// `limit` block is present. If only one is set, the server stores the value
// but agent-config.json omits the entire limit block for that model and
// opencode falls back to built-in defaults.
type ProviderCredentialResponse struct {
	ID                 string         `json:"id"`
	Name               string         `json:"name"`
	Kind               string         `json:"kind"`
	Slug               string         `json:"slug"`
	BaseURL            string         `json:"baseURL,omitempty"`
	ModelAllowlist     []string       `json:"modelAllowlist"`
	ModelContextLimits map[string]int `json:"modelContextLimits"`
	ModelOutputLimits  map[string]int `json:"modelOutputLimits"`
	CreatedAt          string         `json:"createdAt"`
	UpdatedAt          string         `json:"updatedAt"`
}

// ProviderCredentialsService handles user provider credential operations.
type ProviderCredentialsService struct{ c *Client }

// Create posts a new user-scoped provider credential. Kind selects the SDK
// class (e.g. "openai", "anthropic", "openai_compatible"); slug is a
// slug-safe per-owner identity that becomes the agent-config.json provider
// key. Slug must match ^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?$.
func (s *ProviderCredentialsService) Create(ctx context.Context, name, kind, slug, apiKey, baseURL string) (*ProviderCredentialResponse, error) {
	body := map[string]string{"name": name, "kind": kind, "slug": slug, "apiKey": apiKey}
	if baseURL != "" {
		body["baseURL"] = baseURL
	}
	var raw json.RawMessage
	err := s.c.do(ctx, "POST", "/provider-credentials", body, &raw)
	if err != nil {
		return nil, err
	}
	var result ProviderCredentialResponse
	var wrapper struct {
		Credential  ProviderCredentialResponse `json:"credential"`
		BindWarning string                     `json:"bindWarning"`
	}
	if json.Unmarshal(raw, &wrapper) == nil && wrapper.Credential.ID != "" {
		result = wrapper.Credential
	} else {
		if jErr := json.Unmarshal(raw, &result); jErr != nil {
			return nil, fmt.Errorf("decode provider credential: %w", jErr)
		}
	}
	return &result, nil
}

func (s *ProviderCredentialsService) List(ctx context.Context) ([]ProviderCredentialResponse, error) {
	var result []ProviderCredentialResponse
	err := s.c.do(ctx, "GET", "/provider-credentials", nil, &result)
	return result, err
}

func (s *ProviderCredentialsService) Get(ctx context.Context, id string) (*ProviderCredentialResponse, error) {
	var result ProviderCredentialResponse
	err := s.c.do(ctx, "GET", "/provider-credentials/"+id, nil, &result)
	return &result, err
}

func (s *ProviderCredentialsService) Delete(ctx context.Context, id string) error {
	return s.c.do(ctx, "DELETE", "/provider-credentials/"+id, nil, nil)
}

func (s *ProviderCredentialsService) Bind(ctx context.Context, credID, workspaceID string) error {
	var result map[string]any
	return s.c.do(ctx, "POST", "/provider-credentials/"+credID+"/bind/"+workspaceID, nil, &result)
}

func (s *ProviderCredentialsService) Unbind(ctx context.Context, credID, workspaceID string) error {
	return s.c.do(ctx, "DELETE", "/provider-credentials/"+credID+"/bind/"+workspaceID, nil, nil)
}

// AdminProviderCredentialsService handles admin provider credential operations.
type AdminProviderCredentialsService struct{ c *Client }

func (s *AdminProviderCredentialsService) List(ctx context.Context) ([]ProviderCredentialResponse, error) {
	var result []ProviderCredentialResponse
	err := s.c.do(ctx, "GET", "/admin/provider-credentials", nil, &result)
	return result, err
}

// BedrockStatusResponse mirrors the API's dedicated Bedrock-via-IRSA
// status contract (follow-up to #2444 — "configurable via
// UX/API/MCP/SDK"; see api/internal/handlers/bedrock_status.go in the
// LLMSafeSpaces repo for the full design). Region and RoleARN are
// best-effort (see the API type's doc comment); CredentialSeeded can
// legitimately disagree with Enabled for one restart cycle — poll it
// rather than inferring it from Enabled.
type BedrockStatusResponse struct {
	Enabled          bool     `json:"enabled"`
	CredentialSeeded bool     `json:"credentialSeeded"`
	Region           string   `json:"region,omitempty"`
	RoleARN          string   `json:"roleARN"`
	ModelAllowlist   []string `json:"modelAllowlist"`
	Slug             string   `json:"slug,omitempty"`
}

// BedrockStatus reports the platform's Bedrock-via-IRSA configuration.
// Admin-only: GET /admin/bedrock/status. Read-only — Bedrock is
// enabled/disabled via the generic admin settings endpoint
// (PUT /admin/settings/credentials.bedrockEnabled; not yet wrapped by
// this SDK), not through this service; this method exists because that
// generic passthrough cannot report CredentialSeeded, Region, RoleARN
// or ModelAllowlist without the caller re-deriving them itself.
func (s *AdminProviderCredentialsService) BedrockStatus(ctx context.Context) (*BedrockStatusResponse, error) {
	var result BedrockStatusResponse
	err := s.c.do(ctx, "GET", "/admin/bedrock/status", nil, &result)
	return &result, err
}

// BedrockCandidateModelsResponse mirrors the API's org-scoped Bedrock
// candidate-model-list contract (this task, 2026-12-23 — the write
// half of "configurable via UX/API/MCP/SDK"). AllowedSubset is nil when
// the org has no allowed_models policy set (unrestricted); a non-nil,
// possibly-empty slice means the org has an explicit subset (empty =
// every model explicitly disabled).
type BedrockCandidateModelsResponse struct {
	Candidates    []string  `json:"candidates"`
	AllowedSubset *[]string `json:"allowedSubset,omitempty"`
	Restricted    bool      `json:"restricted"`
}

// BedrockCandidateModels lists the org-scoped Bedrock candidate models
// and the org's current allowed_models subset. Org-admin:
// GET /orgs/{orgID}/policies/bedrock-models. Read-only companion to
// SetOrgBedrockModels below.
func (s *AdminProviderCredentialsService) BedrockCandidateModels(ctx context.Context, orgID string) (*BedrockCandidateModelsResponse, error) {
	var result BedrockCandidateModelsResponse
	err := s.c.do(ctx, "GET", "/orgs/"+orgID+"/policies/bedrock-models", nil, &result)
	return &result, err
}

// SetOrgBedrockModels writes the org's Bedrock model subset through the
// existing, generic org-policy PUT (allowed_models) — NOT a new write
// mechanism; this is a thin, Bedrock-flavored convenience over that
// endpoint so the two can never drift from each other by construction.
// modelIDs is the FULL desired allowed_models value (Bedrock IDs and
// any other provider's model IDs the org allows) — it replaces the
// existing value, it does not merge with it. A Bedrock-shaped ID
// outside the platform's real, CDK/IAM-derived invokable set is
// rejected server-side; that rejection surfaces as this call's error.
// Org-admin, Business+ plan: PUT /orgs/{orgID}/policies/allowed_models.
func (s *AdminProviderCredentialsService) SetOrgBedrockModels(ctx context.Context, orgID string, modelIDs []string) error {
	if modelIDs == nil {
		modelIDs = []string{}
	}
	return s.c.do(ctx, "PUT", "/orgs/"+orgID+"/policies/allowed_models", modelIDs, nil)
}

// UsageService handles usage and quota queries.
type UsageService struct{ c *Client }

func (s *UsageService) Get(ctx context.Context) (map[string]any, error) {
	var result map[string]any
	err := s.c.do(ctx, "GET", "/usage", nil, &result)
	return result, err
}

func (s *UsageService) GetWorkspace(ctx context.Context, workspaceID string) (map[string]any, error) {
	var result map[string]any
	err := s.c.do(ctx, "GET", "/usage/workspaces/"+workspaceID, nil, &result)
	return result, err
}

func (s *UsageService) GetQuota(ctx context.Context) (map[string]any, error) {
	var result map[string]any
	err := s.c.do(ctx, "GET", "/usage/quota", nil, &result)
	return result, err
}

// InputRequestsService handles agent question and permission requests.
// The whole surface speaks the platform contract shape (InputRequest,
// #1302): typed list returns, the late-answer 202 body on replies, and
// the inbox dismiss exit (#1313).
type InputRequestsService struct{ c *Client }

// ListQuestions returns the pending questions as contract InputRequest
// values (kind=question). A failed pending-set fetch is a 503 error —
// never an authoritative empty list.
func (s *InputRequestsService) ListQuestions(ctx context.Context, workspaceID string) ([]InputRequest, error) {
	var result []InputRequest
	err := s.c.do(ctx, "GET", "/workspaces/"+workspaceID+"/question", nil, &result)
	return result, err
}

// ReplyQuestion answers a live question. When the ask is no longer live
// but its unanswered-question inbox record is pending (#1313), the
// server accepts the answer as a late answer through the delivery outbox
// (202) and the returned body carries the outbox entry; a live answer
// (200) returns nil. A duplicate reply to an already-answered ask
// returns the body with Status ReplyStatusAlreadyAnswered (200, nothing
// queued).
func (s *InputRequestsService) ReplyQuestion(ctx context.Context, workspaceID, requestID string, answers [][]string) (*InboxLateAnswerAccepted, error) {
	return s.replyOutcome(ctx, http.MethodPost,
		fmt.Sprintf("/workspaces/%s/question/%s/reply", workspaceID, requestID),
		map[string]any{"answers": answers})
}

// RejectQuestion rejects (dismisses) a pending question.
func (s *InputRequestsService) RejectQuestion(ctx context.Context, workspaceID, requestID string) error {
	return s.c.do(ctx, "POST", fmt.Sprintf("/workspaces/%s/question/%s/reject", workspaceID, requestID), nil, nil)
}

// ListPermissions returns the pending permissions as contract
// InputRequest values (kind=permission).
func (s *InputRequestsService) ListPermissions(ctx context.Context, workspaceID string) ([]InputRequest, error) {
	var result []InputRequest
	err := s.c.do(ctx, "GET", "/workspaces/"+workspaceID+"/permission", nil, &result)
	return result, err
}

// ReplyPermission answers a live permission request with the reply
// vocabulary ("once" | "always" | "reject") and an optional message.
// A late decision (ask no longer live, inbox record pending) returns
// the 202 outbox entry; a live answer (200) returns nil; a duplicate
// returns Status ReplyStatusAlreadyAnswered.
func (s *InputRequestsService) ReplyPermission(ctx context.Context, workspaceID, requestID, reply, message string) (*InboxLateAnswerAccepted, error) {
	body := map[string]any{"reply": reply}
	if message != "" {
		body["message"] = message
	}
	return s.replyOutcome(ctx, http.MethodPost,
		fmt.Sprintf("/workspaces/%s/permission/%s/reply", workspaceID, requestID), body)
}

// DismissInboxRecord terminalizes an unanswered-question inbox record
// (#1313): the record becomes dismissed; a still-live ask is rejected
// first server-side.
func (s *InputRequestsService) DismissInboxRecord(ctx context.Context, workspaceID, sessionID, requestID string) error {
	return s.c.do(ctx, "DELETE",
		fmt.Sprintf("/workspaces/%s/sessions/%s/inbox/%s", workspaceID, sessionID, requestID), nil, nil)
}

// RequestInputSnapshot triggers an input-snapshot flight (202): the
// pending-input events arrive on the workspace/user event streams.
func (s *InputRequestsService) RequestInputSnapshot(ctx context.Context, workspaceID string) error {
	return s.c.do(ctx, "POST", "/workspaces/"+workspaceID+"/input-snapshot", nil, nil)
}

// replyOutcome performs a reply POST and decodes the 202 late-answer
// body; a live answer (200, empty body) yields nil, and a 200 duplicate
// (status already_answered) yields its body.
func (s *InputRequestsService) replyOutcome(ctx context.Context, method, path string, body any) (*InboxLateAnswerAccepted, error) {
	resp, err := s.c.send(ctx, method, path, body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		var dup InboxLateAnswerAccepted
		if json.Unmarshal(raw, &dup) == nil && dup.Status == ReplyStatusAlreadyAnswered {
			return &dup, nil
		}
		return nil, nil
	}
	var late InboxLateAnswerAccepted
	if err := s.c.decode(resp, &late); err != nil {
		return nil, err
	}
	return &late, nil
}

// AuthService additions: auth lifecycle methods.
func (s *AuthService) Register(ctx context.Context, username, email, password string) (map[string]any, error) {
	body := map[string]string{"username": username, "email": email, "password": password}
	var result map[string]any
	err := s.c.do(ctx, "POST", "/auth/register", body, &result)
	return result, err
}

func (s *AuthService) Logout(ctx context.Context) error {
	return s.c.do(ctx, "POST", "/auth/logout", nil, nil)
}

func (s *AuthService) RequestPasswordReset(ctx context.Context, email string) error {
	return s.c.do(ctx, "POST", "/auth/password-reset/request", map[string]string{"email": email}, nil)
}

func (s *AuthService) ConfirmPasswordReset(ctx context.Context, token, newPassword string) error {
	return s.c.do(ctx, "POST", "/auth/password-reset/confirm", map[string]string{"token": token, "newPassword": newPassword}, nil)
}

func (s *AuthService) VerifyEmail(ctx context.Context, token string) error {
	return s.c.do(ctx, "POST", "/auth/verify-email", map[string]string{"token": token}, nil)
}

func (s *AuthService) ResendVerification(ctx context.Context, email string) error {
	return s.c.do(ctx, "POST", "/auth/verify-email/resend", map[string]string{"email": email}, nil)
}

func (s *AuthService) Lookup(ctx context.Context, email string) (string, error) {
	var result struct {
		RedirectURL string `json:"redirectUrl"`
	}
	err := s.c.do(ctx, "POST", "/auth/lookup", map[string]string{"email": email}, &result)
	return result.RedirectURL, err
}

func (s *AuthService) UnlockDek(ctx context.Context, password string) error {
	return s.c.do(ctx, "POST", "/auth/unlock-dek", map[string]string{"password": password}, nil)
}

// ProbeService handles anonymous credential model probing.
type ProbeService struct{ c *Client }

func (s *ProbeService) ProbeModels(ctx context.Context, apiKey, baseURL string) (map[string]any, error) {
	var result map[string]any
	err := s.c.do(ctx, "POST", "/probe-models", map[string]string{"apiKey": apiKey, "baseURL": baseURL}, &result)
	return result, err
}
