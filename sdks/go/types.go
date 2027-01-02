// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package llmsafespaces

import (
	"encoding/json"
	"time"
)

type Workspace struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	UserID      string            `json:"userId"`
	Runtime     string            `json:"runtime"`
	StorageSize string            `json:"storageSize"`
	Phase       string            `json:"phase"`
	PVCName     string            `json:"pvcName,omitempty"`
	Labels      map[string]string `json:"labels,omitempty"`
	CreatedAt   time.Time         `json:"createdAt"`
	UpdatedAt   time.Time         `json:"updatedAt"`
	// PhraseID is the #1757 workspace phrase (2 words + 1 digit,
	// fleet-unique) — the display address; the UUID stays the key.
	PhraseID string `json:"phraseId,omitempty"`

	// Harness is the bound coding-agent harness (owner ruling
	// 2026-11-16: bind-once, immutable forever). nil = unbound (no
	// pod until the first-session bind or PUT /workspaces/{id}/harness).
	Harness *string `json:"harness,omitempty"`
	// HarnessOptions is the instance's enabled harness set (picker context).
	HarnessOptions []string `json:"harnessOptions,omitempty"`
}

type CreateWorkspaceRequest struct {
	Name        string `json:"name,omitempty"`
	Runtime     string `json:"runtime,omitempty"`
	StorageSize string `json:"storageSize,omitempty"`

	// Harness optionally binds the harness at create (owner ruling
	// 2026-11-16: bind-once; must be in the instance's enabled set).
	// DEFAULT CHANGE (2026-11-16): omitted no longer means opencode
	// implicitly - the workspace is created UNBOUND; bind it (first
	// session or WorkspacesService.BindHarness) before first use.
	// Existing workspaces were backfilled to explicit opencode.
	Harness string `json:"harness,omitempty"`
}

// FileUpload is the result of POST /workspaces/:id/uploads (Epic 68):
// the absolute path of the stored file on the workspace PVC, its
// sanitized name, and the stored byte count.
type FileUpload struct {
	Path string `json:"path"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

type WorkspaceListResult struct {
	Items      []WorkspaceListItem `json:"items"`
	Pagination *PaginationMetadata `json:"pagination,omitempty"`
}

type WorkspaceListItem struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	UserID      string    `json:"userId"`
	Runtime     string    `json:"runtime"`
	StorageSize string    `json:"storageSize"`
	Phase       string    `json:"phase,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
	// PhraseID is the #1757 workspace phrase — the display address
	// (surfaces in list responses as of #1757 r2; displays in #1792).
	PhraseID string `json:"phraseId,omitempty"`
}

type PaginationMetadata struct {
	Total  int `json:"total"`
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

type EnsureSessionResponse struct {
	WorkspaceID    string `json:"workspaceId"`
	WorkspacePhase string `json:"workspacePhase"`
	SessionID      string `json:"sessionId"`
	Resumed        bool   `json:"resumed"`

	// Harness echoes the bound harness (owner ruling 2026-11-16:
	// bind-once). On an unbound workspace the request's harness (or
	// the opencode default when omitted) binds atomically with the
	// session.
	Harness string `json:"harness,omitempty"`
}

// BindHarnessRequest is the PUT /workspaces/{id}/harness body.
type BindHarnessRequest struct {
	Harness string `json:"harness"`
}

// BindHarnessResult is the PUT /workspaces/{id}/harness response
// (owner ruling 2026-11-16: bind-once - same value is the idempotent
// 200 alreadyBound path; any other value on a bound workspace is a
// 409 harness_immutable; there is no switch or recreate path).
type BindHarnessResult struct {
	Harness        string   `json:"harness"`
	AlreadyBound   bool     `json:"alreadyBound,omitempty"`
	HarnessOptions []string `json:"harnessOptions,omitempty"`
}

// Message is one entry in a session transcript (pkg/session contract).
// Flat discriminated struct: Type selects which fields are meaningful.
type Message struct {
	ID        string     `json:"id"`
	SessionID string     `json:"sessionId,omitempty"`
	Type      string     `json:"type"`
	CreatedAt *time.Time `json:"createdAt,omitempty"`
	Parts     []Part     `json:"parts,omitempty"`
	Model     *ModelRef  `json:"model,omitempty"`
	Cost      *Cost      `json:"cost,omitempty"`
	Text      string     `json:"text,omitempty"`
	Command   string     `json:"command,omitempty"`
	ExitCode  *int       `json:"exitCode,omitempty"`
	FromAgent string     `json:"fromAgent,omitempty"`
	ToAgent   string     `json:"toAgent,omitempty"`
	FromModel *ModelRef  `json:"fromModel,omitempty"`
	ToModel   *ModelRef  `json:"toModel,omitempty"`
	Error     *MsgError  `json:"error,omitempty"`
}

// Part is one renderable part of a message — the closed 5-type union.
type Part struct {
	Type       string      `json:"type"`
	ID         string      `json:"id,omitempty"`
	Text       string      `json:"text,omitempty"`
	Reasoning  string      `json:"reasoning,omitempty"`
	Tool       *ToolPart   `json:"tool,omitempty"`
	FileChange *FileDiff   `json:"fileChange,omitempty"`
	Custom     *CustomPart `json:"custom,omitempty"`
}

// ToolPart discriminates tool calls by Name; input/output are raw JSON.
type ToolPart struct {
	CallID string          `json:"callId,omitempty"`
	Name   string          `json:"name"`
	Input  json.RawMessage `json:"input,omitempty"`
	Output json.RawMessage `json:"output,omitempty"`
	State  ToolState       `json:"state"`
}

// ToolState is the tool-call lifecycle.
type ToolState struct {
	Status      string     `json:"status"`
	Error       string     `json:"error,omitempty"`
	StartedAt   *time.Time `json:"startedAt,omitempty"`
	CompletedAt *time.Time `json:"completedAt,omitempty"`
}

// FileDiff carries authoritative unified-diff text for a file change.
type FileDiff struct {
	Path      string `json:"path"`
	OldPath   string `json:"oldPath,omitempty"`
	Status    string `json:"status"`
	Patch     string `json:"patch"`
	Additions int    `json:"additions,omitempty"`
	Deletions int    `json:"deletions,omitempty"`
}

// InputRequest is the unified pending-input shape ("the agent needs a
// human", design 0049 §4.5) carried on input.request/resolved events.
type InputRequest struct {
	ID            string         `json:"id"`
	SessionID     string         `json:"sessionId,omitempty"`
	RootSessionID string         `json:"rootSessionId,omitempty"`
	Kind          string         `json:"kind"`
	Question      string         `json:"question,omitempty"`
	Header        string         `json:"header,omitempty"`
	Options       []InputOption  `json:"options,omitempty"`
	Multiple      bool           `json:"multiple,omitempty"`
	Custom        bool           `json:"custom,omitempty"`
	Permission    string         `json:"permission,omitempty"`
	Patterns      []string       `json:"patterns,omitempty"`
	Always        []string       `json:"always,omitempty"`
	Metadata      map[string]any `json:"metadata,omitempty"`
	Tool          *ToolRef       `json:"tool,omitempty"`
}

// InputOption is one selectable choice within a question InputRequest.
type InputOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// ToolRef identifies the tool call that triggered an InputRequest.
type ToolRef struct {
	MessageID string `json:"messageId,omitempty"`
	CallID    string `json:"callId,omitempty"`
}

// InboxLateAnswerAccepted is the 202 body for a reply that landed as a
// late answer through the delivery outbox (#1313): the ask was no longer
// live, so the answer rides a Q&A user message instead of the live ask.
type InboxLateAnswerAccepted struct {
	Status          string `json:"status"`
	ClientMessageID string `json:"clientMessageID"`
	MessageID       string `json:"messageID"`
	Duplicate       bool   `json:"duplicate,omitempty"`
}

// CustomPart is the extension valve; Kind discriminates.
type CustomPart struct {
	Kind string          `json:"kind"`
	Data json.RawMessage `json:"data,omitempty"`
}

// MsgError is the error payload on a message.
type MsgError struct {
	Code    string `json:"code,omitempty"`
	Message string `json:"message"`
}

// ModelRef identifies a model.
type ModelRef struct {
	ID       string `json:"id"`
	Provider string `json:"provider,omitempty"`
}

// Cost is display-only token/cost data.
type Cost struct {
	InputTokens      int64   `json:"inputTokens,omitempty"`
	OutputTokens     int64   `json:"outputTokens,omitempty"`
	ReasoningTokens  int64   `json:"reasoningTokens,omitempty"`
	CacheReadTokens  int64   `json:"cacheReadTokens,omitempty"`
	CacheWriteTokens int64   `json:"cacheWriteTokens,omitempty"`
	TotalTokens      int64   `json:"totalTokens,omitempty"`
	CostUSD          float64 `json:"costUsd,omitempty"`
}

type TerminalTicket struct {
	Ticket    string `json:"ticket"`
	ExpiresAt string `json:"expiresAt"`
}

// SecretNamePattern is the regex for valid secret names.
// Keep in sync with pkg/validation/name.go.
const SecretNamePattern = "^[a-z0-9._-]+$"

type SecretResponse struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	Type          string    `json:"type"`
	GlobalDefault bool      `json:"globalDefault"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

// APIKey represents an API key record.
type APIKey struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Key       string     `json:"key,omitempty"` // only on creation
	Prefix    string     `json:"prefix"`
	Active    bool       `json:"active"`
	CreatedAt time.Time  `json:"createdAt"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
}

// WorkspaceStatus is the rich status response from GET /workspaces/:id/status.
type WorkspaceStatus struct {
	Phase           string               `json:"phase"`
	ActiveSessions  int                  `json:"activeSessions"`
	LastActivityAt  *time.Time           `json:"lastActivityAt,omitempty"`
	Message         string               `json:"message,omitempty"`
	Conditions      []WorkspaceCondition `json:"conditions,omitempty"`
	CredentialState CredentialState      `json:"credentialState"`
	// RelayCredentials (relay-only key delivery; nil when disabled):
	// Staged is the controller's CredentialsStaged (sealed and handed
	// off), Delivered the API's CredentialsDelivered (the pod's last
	// batch carried usable relay credentials) — Delivered predicts
	// whether AI calls work.
	RelayCredentials *RelayCredentials `json:"relayCredentials,omitempty"`
	AgentHealth      AgentHealth       `json:"agentHealth"`
	// Supervisor (#1760) carries the supervisor health-watchdog's agent
	// restart observations: lifetime restart count, the last restart's
	// attribution (reason/verdict/lastError/at), and the suppressed
	// restart count. Nil when no restart evidence is present for the
	// workspace (never restarted this boot, a runtime that does not
	// report it, or the state was cleared on an unreachable pod).
	Supervisor     *SupervisorStatus   `json:"supervisor,omitempty"`
	Sessions       []SessionStatusItem `json:"sessions,omitempty"`
	ImageTag       string              `json:"imageTag,omitempty"`
	DiskUsedBytes  int64               `json:"diskUsedBytes,omitempty"`
	DiskTotalBytes int64               `json:"diskTotalBytes,omitempty"`
	// DiskUsedAt (#2291): the successful-poll timestamp of the disk pair
	// above. Nil = never scraped; old + unchanged numbers = the
	// controller's statusz poll is failing and the mirror is frozen.
	DiskUsedAt       *time.Time `json:"diskUsedAt,omitempty"`
	MemoryUsedBytes  int64      `json:"memoryUsedBytes,omitempty"`
	MemoryTotalBytes int64      `json:"memoryTotalBytes,omitempty"`
	ContextUsed      int64      `json:"contextUsed"`
	ContextTotal     int64      `json:"contextTotal"`
}

// SupervisorStatus is the supervisor health-watchdog's restart slice of
// WorkspaceStatus (#1760). AgentRestarts is a lifetime count since the
// pod's supervisor boot — supervisor-watchdog restarts plus
// supervisor-attributed process-crash (crash/oom) restarts, in both
// container topologies — never a resetting crash-loop counter.
type SupervisorStatus struct {
	AgentRestarts         int                `json:"agentRestarts"`
	LastAgentRestart      *AgentRestartEvent `json:"lastAgentRestart,omitempty"`
	SuppressedRestarts    int                `json:"suppressedRestarts"`
	LastSuppressedVerdict string             `json:"lastSuppressedVerdict,omitempty"`
}

// AgentRestartEvent is one recorded agent restart by the supervisor
// (#1760; the mechanism rides Reason — health_watchdog/crash/oom).
// Verdict is the watchdog's classification
// (hung, starved, flat, respawn, unknown) — empty when the restart was
// not watchdog-initiated or was uncorroborated.
type AgentRestartEvent struct {
	Reason    string    `json:"reason"`
	Verdict   string    `json:"verdict,omitempty"`
	LastError string    `json:"lastError,omitempty"`
	At        time.Time `json:"at"`
}

type WorkspaceCondition struct {
	Type    string `json:"type"`
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"`
}

// RelayCredentials pairs the two relay-only credential conditions.
type RelayCredentials struct {
	Staged    *WorkspaceCondition `json:"staged,omitempty"`
	Delivered *WorkspaceCondition `json:"delivered,omitempty"`
}

type CredentialState struct {
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	Message   string `json:"message,omitempty"`
}

type AgentHealth struct {
	Status              string   `json:"status"`
	ProvidersConfigured int      `json:"providersConfigured"`
	AgentVersion        string   `json:"agentVersion,omitempty"`
	Connected           []string `json:"connected,omitempty"`
	Message             string   `json:"message,omitempty"`
	LastCheckedAt       string   `json:"lastCheckedAt,omitempty"`
}

type SessionStatusItem struct {
	ID          string `json:"id"`
	Title       string `json:"title,omitempty"`
	Status      string `json:"status"`
	ContextUsed int64  `json:"contextUsed"`
}

// ActivateWorkspaceResponse is returned by POST /workspaces/:id/activate.
type ActivateWorkspaceResponse struct {
	Resumed   string `json:"resumed"`
	Suspended string `json:"suspended,omitempty"`
}

// RefreshWorkspaceResult is returned by POST /workspaces/:id/refresh-compute.
type RefreshWorkspaceResult struct {
	RestartGeneration int64 `json:"restartGeneration"`
}

// SessionListItem is sidebar metadata for a session.
type SessionListItem struct {
	ID            string     `json:"id"`
	Title         string     `json:"title,omitempty"`
	ParentID      string     `json:"parentId,omitempty"`
	LastMessageAt *time.Time `json:"lastMessageAt,omitempty"`
	MessageCount  int        `json:"messageCount"`
	Status        string     `json:"status"`
	// Origin is the session's spawn provenance (#1966/ruling 6):
	// "worker" marks a board/engine fresh-worker spawn (the sidebar's
	// Workers group is populated from this); "routine" |
	// "workflow" | "api" mark the trigger classes; ABSENT means a
	// manual user session.
	Origin string `json:"origin,omitempty"`
	// Archived is present (true) only for archived sessions — ABSENT
	// means not archived (#1627). Archived sessions are read-only at
	// the proxy (sends 409 session_archived); history stays viewable.
	Archived bool `json:"archived,omitempty"`
}

// Session is the platform-owned view of one agent session (pkg/session
// contract, design 0049) — the getSession response shape.
type Session struct {
	ID           string        `json:"id"`
	WorkspaceID  string        `json:"workspaceId"`
	ParentID     string        `json:"parentId,omitempty"`
	Title        string        `json:"title,omitempty"`
	AgentID      string        `json:"agentId,omitempty"`
	Model        *ModelRef     `json:"model,omitempty"`
	Status       string        `json:"status"`
	Cost         *Cost         `json:"cost,omitempty"`
	ContextUsage *ContextUsage `json:"contextUsage,omitempty"`
	Time         *TimeRange    `json:"time,omitempty"`
	Summary      string        `json:"summary,omitempty"`
	Archived     bool          `json:"archived,omitempty"`
}

// ContextUsage is the session's live context occupancy (non-monotonic:
// compaction resets it).
type ContextUsage struct {
	Used   int64 `json:"used"`
	Window int64 `json:"window,omitempty"`
}

// TimeRange bounds a session or message. CompletedAt is nil while busy.
type TimeRange struct {
	StartedAt   time.Time  `json:"startedAt"`
	CompletedAt *time.Time `json:"completedAt,omitempty"`
}

// PromptAccepted is the delivery-outbox receipt for an async prompt:
// the 202 body of a fresh accept and the 200 body of a retried
// clientMessageID (which echoes the ORIGINAL accepted entry).
type PromptAccepted struct {
	MessageID       string `json:"messageID"`
	ClientMessageID string `json:"clientMessageID,omitempty"`
	Status          string `json:"status"`
}

// ActiveSessionsResponse is returned by GET /workspaces/:id/sessions/active.
type ActiveSessionsResponse struct {
	Active    []string `json:"active"`
	MaxActive int      `json:"maxActive"`
}

// BindingsResponse is returned by GET /workspaces/:id/bindings.
type BindingsResponse struct {
	Bindings []BindingItem `json:"bindings"`
}

// BindingItem is a single binding entry.
type BindingItem struct {
	ID   string `json:"secretId"`
	Name string `json:"name"`
	Type string `json:"type"`
}

// ReloadResult is returned by POST /workspaces/:id/reload-secrets.
// US-70.3: the notify → re-pull outcome as reported by the pod — no
// server-built reload count.
type ReloadResult struct {
	Status     string `json:"status"`     // applied | not_modified
	AppliedRev string `json:"appliedRev"` // "seq:manifestHash:contentHash"; empty when nothing applied yet
	Restarted  bool   `json:"restarted"`
}

// ModelListResponse is returned by GET /workspaces/:id/models.
type ModelListResponse struct {
	Models       []ModelItem `json:"models"`
	CurrentModel string      `json:"currentModel"`
}

// ModelItem is a single model in the catalog.
type ModelItem struct {
	ID         string `json:"id"`
	ProviderID string `json:"providerID"`
	Name       string `json:"name"`
	Enabled    bool   `json:"enabled"`
	Tier       string `json:"tier"`
	FreeTier   bool   `json:"freeTier"`
	Selected   bool   `json:"selected"`
}

// AuditEntry is a single secret audit log entry.
type AuditEntry struct {
	Action      string    `json:"action"`
	SecretID    string    `json:"secretId"`
	UserID      string    `json:"userId"`
	WorkspaceID string    `json:"workspaceId,omitempty"`
	Timestamp   time.Time `json:"timestamp"`
}

// UserSettings is the response from GET /users/me/settings.
type UserSettings struct {
	Settings      map[string]any `json:"settings"`
	SchemaVersion int            `json:"schemaVersion"`
}

// QueuedMessage is a message waiting in the session queue.
//
// Under the V2 session-queue model (Epic 63), this is a best-effort
// shadow derived from SSE events. RetryCount is vestigial (V2 has no
// retry — opencode handles durability internally).
type QueuedMessage struct {
	ID          string `json:"id"`
	Text        string `json:"text"`
	SessionID   string `json:"session_id"`
	WorkspaceID string `json:"workspace_id"`
	EnqueuedAt  string `json:"enqueued_at"`
	RetryCount  int    `json:"retry_count"`
}

// McpServer is an external MCP server registration (Epic 53). Secrets
// (env/headers) are write-only — the response carries HasSecret only.
type McpServer struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Transport string   `json:"transport"`
	URL       string   `json:"url,omitempty"`
	Command   string   `json:"command,omitempty"`
	Args      []string `json:"args,omitempty"`
	TimeoutMs *int     `json:"timeoutMs,omitempty"`
	HasSecret bool     `json:"hasSecret"`
	Enabled   bool     `json:"enabled"`
	CreatedAt string   `json:"createdAt,omitempty"`
	UpdatedAt string   `json:"updatedAt,omitempty"`
}

// CreateMcpServerRequest registers an MCP server. Exactly one of URL
// (http/sse transports) or Command (stdio) describes the endpoint.
type CreateMcpServerRequest struct {
	Name      string              `json:"name"`
	Transport string              `json:"transport"`
	URL       string              `json:"url,omitempty"`
	Command   string              `json:"command,omitempty"`
	Args      []string            `json:"args,omitempty"`
	TimeoutMs *int                `json:"timeoutMs,omitempty"`
	Enabled   *bool               `json:"enabled,omitempty"`
	Env       map[string]string   `json:"env,omitempty"`
	Headers   map[string]string   `json:"headers,omitempty"`
	AutoApply *McpAutoApplyTarget `json:"autoApply,omitempty"`
}

// UpdateMcpServerRequest is a partial update — nil fields keep existing
// values. Transport is immutable after create.
type UpdateMcpServerRequest struct {
	Name      *string           `json:"name,omitempty"`
	URL       *string           `json:"url,omitempty"`
	Command   *string           `json:"command,omitempty"`
	Args      []string          `json:"args,omitempty"`
	TimeoutMs *int              `json:"timeoutMs,omitempty"`
	Enabled   *bool             `json:"enabled,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
}

// McpAutoApplyTarget selects who receives the server automatically.
type McpAutoApplyTarget struct {
	TargetType string  `json:"targetType"`
	TargetID   *string `json:"targetId,omitempty"`
}

// McpAutoApplyRule is one persisted auto-apply rule.
type McpAutoApplyRule struct {
	TargetType string  `json:"targetType"`
	TargetID   *string `json:"targetId,omitempty"`
}

// UserPrompt is one saved prompt row (#1499).
type UserPrompt struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Content   string `json:"content"`
	CreatedAt string `json:"createdAt,omitempty"`
	UpdatedAt string `json:"updatedAt,omitempty"`
}

// CreateUserPromptRequest is the POST /me/prompts body.
type CreateUserPromptRequest struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

// UpdateUserPromptRequest is the partial PUT body — nil fields keep
// the stored value.
type UpdateUserPromptRequest struct {
	Name    *string `json:"name,omitempty"`
	Content *string `json:"content,omitempty"`
}
