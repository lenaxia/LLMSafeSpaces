// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package types

import (
	"encoding/json"
	"regexp"
	"time"
)

// --- Epic 64: Triggers & Workflows (user|org scope) ---

// WorkflowStatus is the lifecycle state of a workflow definition (draft → active → archived).
const (
	WorkflowStatusDraft   = "draft"
	WorkflowStatusActive  = "active"
	WorkflowStatusArchive = "archived"
)

// Owner scopes (mirrors provider_credentials.owner_type — minus admin, deferred to v2 per D7).
const (
	WorkflowOwnerUser = "user"
	WorkflowOwnerOrg  = "org"
)

// TriggerSourceType enumerates trigger sources.
const (
	TriggerSourceCron    = "cron"
	TriggerSourceWebhook = "webhook"
)

// TriggerInputFrom selects what a fired run's input is (design 0059):
// envelope (the system envelope — the pre-0059 default), body (webhook
// only — the posted payload becomes the run input), mapped (the static
// input document IS the run input).
const (
	TriggerInputFromEnvelope = "envelope"
	TriggerInputFromBody     = "body"
	TriggerInputFromMapped   = "mapped"
)

// MaxTriggerStaticInputBytes caps the static input document a trigger may
// carry: authored config, not transport (webhook bodies are separately
// capped at 1 MiB).
const MaxTriggerStaticInputBytes = 64 << 10

// OnMissingWorkspace controls behavior when a workflow's target workspace
// is gone or never existed at run time.
const (
	OnMissingAbort  = "abort"
	OnMissingCreate = "create"
)

// MemoryMode controls cross-run state injection for routine triggers.
const (
	MemoryNone       = "none"        // every run independent
	MemoryLastResult = "last_result" // inject previous successful result as {{.prevResult}}
)

// CaptureMode controls what gets stored in trigger_fires.result after a routine run.
const (
	CaptureErrorsOnly = "errors_only" // only store on failure
	CaptureFull       = "full"        // always store the result
)

// PreserveSession controls whether the opencode session survives after a routine run.
const (
	PreserveNever     = "never"      // delete session after capturing result
	PreserveAlways    = "always"     // keep session (shows in sidebar with origin)
	PreserveOnFailure = "on_failure" // delete on success (via DELETE /v1/workflow/session/delete), keep on failure
)

// SessionOrigin indicates what created a session (for sidebar display).
const (
	SessionOriginManual   = "manual"
	SessionOriginRoutine  = "routine"
	SessionOriginWorkflow = "workflow"
	SessionOriginAPI      = "api"
	// SessionOriginWorker (#1966): the session is a board/engine
	// fresh-worker spawn (task implementers, reviewer personas, bounce
	// replacements) — recorded by the board spawner as a persistent
	// kind='session' origin mark so the sidebar's Workers folder can
	// classify it. Presentation-only signal: nothing about the
	// session's behavior changes.
	SessionOriginWorker = "worker"
)

// SessionOriginKind discriminates a routine origin row's FATE (#1901
// item a): the reap-side carrier bypass must admit ONLY rows the
// platform itself deleted — a preserved session's mark (kind=session)
// keeps the operator-review guard, because a harness store reset is
// exactly the kept_for_operator scenario for it.
const (
	// SessionOriginKindCarrier: the session was an ephemeral carrier
	// the platform deleted by policy (propagateCarrierDelete's
	// transient mark). Its absence from the harness is platform policy,
	// not a harness-store reset — reap-admissible past the history
	// exception.
	SessionOriginKindCarrier = "carrier"
	// SessionOriginKindSession: the session SURVIVED its fire
	// (recordRoutineSessionArtifacts' persistent mark — PreserveAlways,
	// PreserveOnFailure-failed). NEVER reap-admitted past the guard.
	SessionOriginKindSession = "session"
)

// NodeType enumerates the four v1 node types (design Node Type Specifications).
const (
	NodeTypeScript    = "script"
	NodeTypeAgent     = "agent"
	NodeTypeHTTP      = "http"
	NodeTypeCondition = "condition"
)

// RunStatus is the six-state workflow run state machine (no library, design D8).
const (
	RunStatusQueued    = "queued"
	RunStatusRunning   = "running"
	RunStatusSucceeded = "succeeded"
	RunStatusFailed    = "failed"
	RunStatusCanceled  = "canceled"
	RunStatusTimedOut  = "timed_out"
)

// IsTerminalRunStatus reports whether s is a terminal run state.
func IsTerminalRunStatus(s string) bool {
	switch s {
	case RunStatusSucceeded, RunStatusFailed, RunStatusCanceled, RunStatusTimedOut:
		return true
	}
	return false
}

// NodeRunStatus is the per-node state.
const (
	NodeRunStatusPending   = "pending"
	NodeRunStatusRunning   = "running"
	NodeRunStatusSucceeded = "succeeded"
	NodeRunStatusFailed    = "failed"
	NodeRunStatusSkipped   = "skipped"
)

// TriggerFireStatus records what happened when a trigger fired.
const (
	TriggerFireFired           = "fired"
	TriggerFireDelivered       = "delivered"
	TriggerFireFailed          = "failed"
	TriggerFireValidationError = "validation_error"
	TriggerFireRateLimited     = "rate_limited"
	TriggerFireSkipped         = "skipped"
	TriggerFireAutoDisabled    = "auto_disabled"
)

// WebhookIdempotencyMode controls how duplicate deliveries are detected.
const (
	WebhookIdempotencyHeader   = "header"
	WebhookIdempotencyHash     = "hash"
	WebhookIdempotencyDisabled = "disabled"
)

// RunErrorCode is the machine-readable failure categorization on workflow_runs
// (and workflow_node_runs.error_code). Bounded by the migration's CHECK constraint.
// (RunErrorCodeOutputOversize was REMOVED — ledger item 7b, the 2026-12-12
// sweep: no emitting path; node outputs are uncapped by design.
// RunErrorCodeTimedOut, removed by the same sweep, is back with an emitting
// path: settings audit S6 wired workflows.maxRunDurationSec, and a run that
// outlives it ends status timed_out / code timed_out. Node timeouts still
// surface as node_failed with agentd's per-node timeout detail. The DB CHECK
// constraint has always allowed both values.)
const (
	RunErrorCodeNodeFailed           = "node_failed"
	RunErrorCodeWorkspaceUnavailable = "workspace_unavailable"
	RunErrorCodeCanceled             = "canceled"
	RunErrorCodeValidationError      = "validation_error"
	RunErrorCodeSchemaMismatch       = "schema_mismatch"
	RunErrorCodeAgentNotFound        = "agent_not_found"
	RunErrorCodeSessionNotFound      = "session_not_found"
	RunErrorCodeSecretNotFound       = "secret_not_found"
	RunErrorCodeScriptFailed         = "script_failed"
	RunErrorCodeScriptOutputInvalid  = "script_output_invalid"
	RunErrorCodeAPIRestart           = "api_restart"
	RunErrorCodeTimedOut             = "timed_out"
)

// workflowNameRe bounds workflow/trigger names — readable, no shell-special chars.
var workflowNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9 _-]{0,127}$`)

// workflowSlugRe bounds workflow slugs — URL-safe lowercase.
var workflowSlugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,127}$`)

// ValidWorkflowName reports whether name is an acceptable workflow/trigger name.
func ValidWorkflowName(name string) bool { return workflowNameRe.MatchString(name) }

// ValidWorkflowSlug reports whether slug is an acceptable workflow slug.
func ValidWorkflowSlug(slug string) bool { return workflowSlugRe.MatchString(slug) }

// ValidWorkflowStatus reports whether s is a valid workflow definition status.
func ValidWorkflowStatus(s string) bool {
	switch s {
	case WorkflowStatusDraft, WorkflowStatusActive, WorkflowStatusArchive:
		return true
	}
	return false
}

// ValidWorkflowOwnerType reports whether t is a supported owner_type (v1: user|org).
func ValidWorkflowOwnerType(t string) bool {
	switch t {
	case WorkflowOwnerUser, WorkflowOwnerOrg:
		return true
	}
	return false
}

// ValidTriggerSourceType reports whether t is a supported trigger source type.
func ValidTriggerSourceType(t string) bool {
	switch t {
	case TriggerSourceCron, TriggerSourceWebhook:
		return true
	}
	return false
}

// TriggerScript is a trigger's inline gate script (#1812): workflow
// script-node parity — a language plus INLINE handler source defining
// handler(input) -> {"proceed": bool, "vars": {str: str}} — never a
// path/pointer to an external script (that is the legacy scriptPath
// pre-script). proceed=false exits the fire with NO LLM call; true
// fires the prompt with jinja-style {{key}} substitution from vars and
// a trailing all-vars metadata block. Zero value = no script.
type TriggerScript struct {
	// Language is the runtime: "python" or "node" (the two workflow
	// script-node runtimes).
	Language string `json:"language"`
	// Handler is the inline source. It runs in the routine's target
	// workspace (same sandbox as workflow script nodes), receives the
	// fire envelope as input, and returns the gate decision.
	Handler string `json:"handler"`
}

// Present reports whether the script names any script at all (either
// field set). The zero value is the no-script state.
func (s *TriggerScript) Present() bool {
	return s != nil && (s.Language != "" || s.Handler != "")
}

// ValidTriggerInputFrom reports whether f is a supported trigger input
// source (design 0059 D1).
func ValidTriggerInputFrom(f string) bool {
	switch f {
	case TriggerInputFromEnvelope, TriggerInputFromBody, TriggerInputFromMapped:
		return true
	}
	return false
}

// ValidOnMissingWorkspace reports whether m is a supported on-missing-workspace policy.
func ValidOnMissingWorkspace(m string) bool {
	switch m {
	case OnMissingAbort, OnMissingCreate:
		return true
	}
	return false
}

// ValidMemoryMode reports whether m is a supported routine memory mode.
func ValidMemoryMode(m string) bool {
	switch m {
	case MemoryNone, MemoryLastResult:
		return true
	}
	return false
}

// ValidCaptureMode reports whether c is a supported routine capture mode.
func ValidCaptureMode(c string) bool {
	switch c {
	case CaptureErrorsOnly, CaptureFull:
		return true
	}
	return false
}

// ValidPreserveSession reports whether p is a supported session preservation policy.
func ValidPreserveSession(p string) bool {
	switch p {
	case PreserveNever, PreserveAlways, PreserveOnFailure:
		return true
	}
	return false
}

// ValidNodeType reports whether t is a supported node type (v1: 4 types).
func ValidNodeType(t string) bool {
	switch t {
	case NodeTypeScript, NodeTypeAgent, NodeTypeHTTP, NodeTypeCondition:
		return true
	}
	return false
}

// ValidRunStatus reports whether s is a valid workflow run status.
func ValidRunStatus(s string) bool {
	switch s {
	case RunStatusQueued, RunStatusRunning, RunStatusSucceeded, RunStatusFailed, RunStatusCanceled, RunStatusTimedOut:
		return true
	}
	return false
}

// ValidNodeRunStatus reports whether s is a valid per-node run status.
func ValidNodeRunStatus(s string) bool {
	switch s {
	case NodeRunStatusPending, NodeRunStatusRunning, NodeRunStatusSucceeded, NodeRunStatusFailed, NodeRunStatusSkipped:
		return true
	}
	return false
}

// ValidWebhookIdempotencyMode reports whether m is a supported idempotency mode.
func ValidWebhookIdempotencyMode(m string) bool {
	switch m {
	case WebhookIdempotencyHeader, WebhookIdempotencyHash, WebhookIdempotencyDisabled:
		return true
	}
	return false
}

// ValidTriggerFireStatus reports whether s is a valid trigger-fire audit status.
func ValidTriggerFireStatus(s string) bool {
	switch s {
	case TriggerFireFired, TriggerFireDelivered, TriggerFireFailed,
		TriggerFireValidationError, TriggerFireRateLimited, TriggerFireSkipped,
		TriggerFireAutoDisabled:
		return true
	}
	return false
}

// TerminalTriggerFireStatus reports whether s is a TERMINAL trigger-fire
// status — one a fire row must never leave once it carries it. The only
// non-terminal status is TriggerFireFired (a fire minted, awaiting its
// outcome). The store's fire-mirror verbs (UpdateTriggerFireResult /
// UpdateTriggerFireAction) skip rows already carrying a terminal status —
// the exactly-once guard behind the workflow-target fire terminal
// transition (tsk-suave-corridor-loses, REPORT.md §C bug 4): node retries,
// run re-drives, or a replica race can neither write the terminal
// transition twice nor clobber the first terminal outcome, and the
// no-op is silent by design (the first terminal stands).
func TerminalTriggerFireStatus(s string) bool {
	switch s {
	case TriggerFireDelivered, TriggerFireFailed, TriggerFireValidationError,
		TriggerFireRateLimited, TriggerFireSkipped, TriggerFireAutoDisabled:
		return true
	}
	return false
}

// ValidRunErrorCode reports whether c is a member of the platform's minting
// vocabulary for workflow_runs.error_code. The DB CHECK constraint (migration
// 000016) is a historical superset — output_oversize remains storable but is
// never minted (ledger 7b: no emitting path).
func ValidRunErrorCode(c string) bool {
	switch c {
	case RunErrorCodeNodeFailed, RunErrorCodeWorkspaceUnavailable, RunErrorCodeCanceled,
		RunErrorCodeValidationError, RunErrorCodeSchemaMismatch,
		RunErrorCodeAgentNotFound, RunErrorCodeSessionNotFound,
		RunErrorCodeSecretNotFound, RunErrorCodeScriptFailed, RunErrorCodeScriptOutputInvalid,
		RunErrorCodeAPIRestart, RunErrorCodeTimedOut:
		return true
	}
	return false
}

// --- Transfer objects (API request/response shapes) -------------------------

// WorkflowResponse is the API response shape for a workflow definition.
// spec_yaml is the author's input; spec_json is the parsed DAG (denormalized for execution).
// target_workspace_id is nullable (null = caller picks at run time).
type WorkflowResponse struct {
	ID                 string          `json:"id"`
	OwnerType          string          `json:"ownerType"`
	OwnerID            string          `json:"ownerId,omitempty"`
	Name               string          `json:"name"`
	Slug               string          `json:"slug"`
	Description        string          `json:"description,omitempty"`
	SpecYAML           string          `json:"specYaml"`
	InputSchema        json.RawMessage `json:"inputSchema,omitempty"`
	TargetWorkspaceID  string          `json:"targetWorkspaceId,omitempty"`
	OnMissingWorkspace string          `json:"onMissingWorkspace,omitempty"`
	Status             string          `json:"status"`
	Defaults           json.RawMessage `json:"defaults,omitempty"`
	CreatedAt          time.Time       `json:"createdAt"`
	UpdatedAt          time.Time       `json:"updatedAt"`
}

// CreateWorkflowRequest is the body for POST .../workflows.
// The server computes slug from name if not provided; spec_yaml is validated + parsed
// into spec_json by the DAG validator (US-64.4).
type CreateWorkflowRequest struct {
	Name               string          `json:"name" binding:"required"`
	Slug               string          `json:"slug,omitempty"`
	Description        string          `json:"description,omitempty"`
	SpecYAML           string          `json:"specYaml" binding:"required"`
	InputSchema        json.RawMessage `json:"inputSchema,omitempty"`
	TargetWorkspaceID  string          `json:"targetWorkspaceId,omitempty"`
	OnMissingWorkspace string          `json:"onMissingWorkspace,omitempty"`
	Status             string          `json:"status,omitempty"`
	Defaults           json.RawMessage `json:"defaults,omitempty"`
}

// UpdateWorkflowRequest supports partial update. Pointer fields: nil = "keep existing".
// A non-nil value replaces it. status transitions (draft→active→archived) are validated
// in the service layer. Updating spec_yaml creates a new spec_snapshot baseline; in-flight
// runs are pinned to the snapshot at their start (D6).
type UpdateWorkflowRequest struct {
	Name               *string         `json:"name,omitempty"`
	Slug               *string         `json:"slug,omitempty"`
	Description        *string         `json:"description,omitempty"`
	SpecYAML           *string         `json:"specYaml,omitempty"`
	InputSchema        json.RawMessage `json:"inputSchema,omitempty"`
	TargetWorkspaceID  *string         `json:"targetWorkspaceId,omitempty"`
	OnMissingWorkspace *string         `json:"onMissingWorkspace,omitempty"`
	Status             *string         `json:"status,omitempty"`
	Defaults           json.RawMessage `json:"defaults,omitempty"`
}

// TriggerResponse is the API response shape for a trigger.
type TriggerResponse struct {
	ID           string          `json:"id"`
	OwnerType    string          `json:"ownerType"`
	OwnerID      string          `json:"ownerId,omitempty"`
	Name         string          `json:"name"`
	Description  string          `json:"description,omitempty"`
	Enabled      bool            `json:"enabled"`
	SourceType   string          `json:"sourceType"`
	SourceConfig json.RawMessage `json:"sourceConfig"`
	WorkspaceID  string          `json:"workspaceId,omitempty"`
	WorkflowID   string          `json:"workflowId,omitempty"`
	Prompt       string          `json:"prompt,omitempty"`
	Agent        string          `json:"agent,omitempty"`
	ScriptPath   string          `json:"scriptPath,omitempty"`
	ScriptArgs   []string        `json:"scriptArgs,omitempty"`
	ScriptEnv    json.RawMessage `json:"scriptEnv,omitempty"`
	// Script is the #1812 inline gate script (nil/absent = none). It is
	// INLINE SOURCE — language + handler defining handler(input) ->
	// {"proceed": bool, "vars": {str: str}} — never a path pointer (that
	// is the separate, legacy scriptPath pre-script).
	Script              *TriggerScript `json:"script,omitempty"`
	MemoryMode          string         `json:"memoryMode,omitempty"`
	MemoryMaxRuns       int            `json:"memoryMaxRuns,omitempty"`
	CaptureMode         string         `json:"captureMode,omitempty"`
	PreserveSession     string         `json:"preserveSession,omitempty"`
	ConsecutiveFailures int            `json:"consecutiveFailures"`
	AutoDisableAfter    int            `json:"autoDisableAfter"`
	LastFiredAt         *time.Time     `json:"lastFiredAt,omitempty"`
	NextFireAt          *time.Time     `json:"nextFireAt,omitempty"`
	CreatedAt           time.Time      `json:"createdAt"`
	UpdatedAt           time.Time      `json:"updatedAt"`
	// InputFrom selects the fired run's input source (0059); always set in
	// responses — legacy rows read as "envelope" via the column default.
	InputFrom string          `json:"inputFrom"`
	Input     json.RawMessage `json:"input,omitempty"`
	// WorkflowDeleted flags the PR #2295 dangling class: a workflow-mode
	// trigger whose target workflow was deleted (the FK ON DELETE SET
	// NULL cleared workflow_id, so the row is targetless with no routine
	// payload — the sound classification). Computed at READ time from the
	// row shape, never stored; absent (not false) on every healthy row and
	// on the payload-bearing targetless union arm, which cannot
	// self-classify and is never flagged.
	WorkflowDeleted bool `json:"workflowDeleted,omitempty"`
	// DisabledReason says why the PLATFORM disabled the trigger:
	// destination_not_found / workspace_not_found (a gate send's
	// permanent destination failure) or consecutive_failures (the
	// auto-disable breaker). Absent when enabled or owner-disabled;
	// re-enabling clears it.
	DisabledReason string `json:"disabledReason,omitempty"`
}

// CreateTriggerRequest is the body for POST .../triggers.
// For webhook sources, an accompanying webhooks row (with secret_cipher) is created.
// If workflow_id is set → fires a DAG. Otherwise → routine (agent turn in workspace).
type CreateTriggerRequest struct {
	// Ledger item 1 (2026-12-12 sweep): no binding tags — the handler
	// validates name/sourceType/sourceConfig itself so the responses are
	// platform messages ("trigger name is required"), never gin
	// validator internals (`Key: 'CreateTriggerRequest.Name' ...`).
	Name         string          `json:"name"`
	Description  string          `json:"description,omitempty"`
	Enabled      *bool           `json:"enabled,omitempty"`
	SourceType   string          `json:"sourceType"`
	SourceConfig json.RawMessage `json:"sourceConfig"`
	WorkspaceID  string          `json:"workspaceId,omitempty"`
	WorkflowID   string          `json:"workflowId,omitempty"`
	// TargetWorkspaceId (#1729) names ANOTHER workspace the routine
	// should run in, with that workspace's tool surface and pod
	// identity. Authorized against the trigger OWNER's rights on the
	// target (workspace creator or org admin — the CheckOwnership
	// semantics): 404 for a target that does not exist, 403 without
	// rights. Mutually exclusive with workflowId and workspaceId.
	// Omitted → the automation surface keeps force-stamping the creating
	// pod's workspace (#1412), byte-identical.
	TargetWorkspaceID string          `json:"targetWorkspaceId,omitempty"`
	Prompt            string          `json:"prompt,omitempty"`
	Agent             string          `json:"agent,omitempty"`
	ScriptPath        string          `json:"scriptPath,omitempty"`
	ScriptArgs        []string        `json:"scriptArgs,omitempty"`
	ScriptEnv         json.RawMessage `json:"scriptEnv,omitempty"`
	// Script is the #1812 inline gate script (absent = none): language
	// + handler source defining handler(input) -> {"proceed": bool,
	// "vars": {str: str}}. proceed=false exits the fire with NO LLM
	// call; true fires the prompt with jinja-style {{key}} substitution
	// from vars plus a trailing all-vars metadata block. Failures are
	// fail-closed. Routine targets only.
	Script           *TriggerScript `json:"script,omitempty"`
	MemoryMode       string         `json:"memoryMode,omitempty"`
	MemoryMaxRuns    *int           `json:"memoryMaxRuns,omitempty"`
	CaptureMode      string         `json:"captureMode,omitempty"`
	PreserveSession  string         `json:"preserveSession,omitempty"`
	AutoDisableAfter *int           `json:"autoDisableAfter,omitempty"`
	// Input mapping (0059): InputFrom selects what a fired run's input is
	// (envelope default | body | mapped); Input is the optional static
	// input document (DAG-mode only — V1). The JSON literal null means
	// "no static input", same as an absent key, at create time.
	InputFrom string          `json:"inputFrom,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	// Webhook-specific (required when sourceType == 'webhook'):
	WebhookAllowedIPs        []string `json:"webhookAllowedIps,omitempty"`
	WebhookIdempotencyMode   string   `json:"webhookIdempotencyMode,omitempty"`
	WebhookIdempotencyHeader string   `json:"webhookIdempotencyHeader,omitempty"`
}

// UpdateTriggerRequest supports partial update. Pointer fields: nil = keep existing.
// source_type is NOT mutable after create (defines the trigger's identity).
type UpdateTriggerRequest struct {
	Name         *string         `json:"name,omitempty"`
	Description  *string         `json:"description,omitempty"`
	Enabled      *bool           `json:"enabled,omitempty"`
	SourceConfig json.RawMessage `json:"sourceConfig,omitempty"`
	WorkspaceID  *string         `json:"workspaceId,omitempty"`
	WorkflowID   *string         `json:"workflowId,omitempty"`
	Prompt       *string         `json:"prompt,omitempty"`
	Agent        *string         `json:"agent,omitempty"`
	ScriptPath   *string         `json:"scriptPath,omitempty"`
	ScriptArgs   []string        `json:"scriptArgs,omitempty"`
	ScriptEnv    json.RawMessage `json:"scriptEnv,omitempty"`
	// Script (#1812) is key-presence discriminated: an ABSENT key keeps
	// the stored inline gate script; the JSON literal null CLEARS it
	// back to no-script; an object {language, handler} REPLACES it.
	Script           json.RawMessage `json:"script,omitempty"`
	MemoryMode       *string         `json:"memoryMode,omitempty"`
	MemoryMaxRuns    *int            `json:"memoryMaxRuns,omitempty"`
	CaptureMode      *string         `json:"captureMode,omitempty"`
	PreserveSession  *string         `json:"preserveSession,omitempty"`
	AutoDisableAfter *int            `json:"autoDisableAfter,omitempty"`
	// Input mapping (0059, V7): InputFrom nil = keep. Input is
	// key-presence discriminated — absent keeps the stored document, a
	// present value (including the JSON literal null, which clears the
	// column back to "no static input") replaces it.
	InputFrom *string         `json:"inputFrom,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
}

// WorkflowRunResponse is the API response shape for a workflow run.
// spec_snapshot is the immutable DAG pinned at run start. error_code is null on success.
type WorkflowRunResponse struct {
	ID            string          `json:"id"`
	WorkflowID    string          `json:"workflowId"`
	SpecSnapshot  json.RawMessage `json:"specSnapshot"`
	Input         json.RawMessage `json:"input,omitempty"`
	Output        json.RawMessage `json:"output,omitempty"`
	Status        string          `json:"status"`
	ErrorCode     string          `json:"errorCode,omitempty"`
	Error         json.RawMessage `json:"error,omitempty"`
	TriggerID     string          `json:"triggerId,omitempty"`
	TriggerFireID string          `json:"triggerFireId,omitempty"`
	WorkspaceID   string          `json:"workspaceId"`
	StartedAt     *time.Time      `json:"startedAt,omitempty"`
	FinishedAt    *time.Time      `json:"finishedAt,omitempty"`
	CreatedAt     time.Time       `json:"createdAt"`
	UpdatedAt     time.Time       `json:"updatedAt"`
}

// CreateWorkflowRunRequest is the body for POST .../workflows/:id/runs (manual run).
// workspace_id overrides the workflow's target_workspace_id if set. input must
// satisfy the workflow's inputSchema (strict validation for manual runs per D12).
type CreateWorkflowRunRequest struct {
	Input       json.RawMessage `json:"input,omitempty"`
	WorkspaceID string          `json:"workspaceId,omitempty"`
}

// WorkflowNodeRunResponse is the per-node state within a run.
// node_id matches spec_snapshot.nodes[].id (NOT the current spec — pinned).
type WorkflowNodeRunResponse struct {
	ID            string          `json:"id"`
	WorkflowRunID string          `json:"workflowRunId"`
	NodeID        string          `json:"nodeId"`
	NodeType      string          `json:"nodeType"`
	Status        string          `json:"status"`
	Attempt       int             `json:"attempt"`
	Input         json.RawMessage `json:"input,omitempty"`
	Output        json.RawMessage `json:"output,omitempty"`
	Branch        string          `json:"branch,omitempty"`
	ErrorCode     string          `json:"errorCode,omitempty"`
	Error         json.RawMessage `json:"error,omitempty"`
	StartedAt     time.Time       `json:"startedAt"`
	FinishedAt    *time.Time      `json:"finishedAt,omitempty"`
}

// TriggerFireResponse is the API response shape for a trigger fire audit row.
// input_envelope is the raw source payload (webhook body + headers; cron template render).
type TriggerFireResponse struct {
	ID            string          `json:"id"`
	TriggerID     string          `json:"triggerId"`
	SourceType    string          `json:"sourceType"`
	InputEnvelope json.RawMessage `json:"inputEnvelope,omitempty"`
	ActionType    string          `json:"actionType"`
	ActionResult  json.RawMessage `json:"actionResult,omitempty"`
	Result        json.RawMessage `json:"result,omitempty"`
	Status        string          `json:"status"`
	FiredAt       time.Time       `json:"firedAt"`
	CompletedAt   *time.Time      `json:"completedAt,omitempty"`
}

// CronSourceConfig is the typed shape of triggers.source_config for cron sources.
type CronSourceConfig struct {
	Expr string `json:"expr"`
	TZ   string `json:"tz,omitempty"`
}
