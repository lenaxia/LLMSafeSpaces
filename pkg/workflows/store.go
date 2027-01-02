// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package workflows contains the storage layer for Epic 64 (triggers & workflows).
//
// Pure data-access on the seven Epic 64 tables. Crypto (encrypt/decrypt of
// webhook HMAC secrets) is NOT done here — handlers encrypt before calling
// CreateWebhook; the webhook receiver decrypts after calling
// GetWebhookByTriggerID (the public hook URL carries the trigger id).
// This mirrors the pkg/secrets/mcp_store.go split exactly.
package workflows

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// ErrNotFound is returned by Get/Update/Delete when the row does not exist
// (or the caller's owner scope does not match). Handlers map this to 404.
var ErrNotFound = errors.New("workflow: not found")

// ErrRunTerminal is returned by UpdateWorkflowRunStatus when the run already
// carries a terminal status (succeeded/failed/canceled/timed_out). Terminal
// statuses are absorbing: the first terminal write wins, and a later writer
// (the reconciler finishing a node after a cancel, or a cancel that read
// "running" before the reconciler committed) is refused instead of
// overwriting it. Handlers map this to 409.
var ErrRunTerminal = errors.New("workflow: run is already in a terminal state")

// ErrConcurrentRun is returned by CreateWorkflowRun when the single-in-flight
// partial unique index (uq_workflow_run_single_inflight) rejects the insert
// because another queued/running run exists for the same workflow_id.
// Handlers map this to 409 "already running".
var ErrConcurrentRun = errors.New("workflow: a run is already in flight for this workflow")

// ConcurrentRunError is ErrConcurrentRun with the in-flight run's id
// attached (ledger item 5, the 2026-12-12 error-message sweep): the 409 a
// concurrent workflow_run gets names the ACTIVE run so a caller can poll
// it directly instead of guessing. Minted best-effort — a store that
// cannot resolve the active run returns the bare sentinel and handlers
// keep the terse shape. errors.Is(err, ErrConcurrentRun) keeps working
// through Unwrap.
type ConcurrentRunError struct{ ActiveRunID string }

func (e *ConcurrentRunError) Error() string { return ErrConcurrentRun.Error() }

func (e *ConcurrentRunError) Unwrap() error { return ErrConcurrentRun }

// ErrDedupConflict is returned by RecordWebhookDelivery when the
// (webhook_id, dedup_key) UNIQUE constraint rejects a duplicate delivery.
// Handlers map this to 200 "duplicate" (idempotent re-delivery).
var ErrDedupConflict = errors.New("workflow: duplicate webhook delivery")

// Store is the Postgres-backed data-access layer for Epic 64. Construct once
// at app boot via NewStore; share across handlers. Methods are safe for
// concurrent use (pgxpool serializes connections internally).
type Store struct {
	pool *pgxpool.Pool
}

// NewStore constructs a Store backed by the given pgxpool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// --- DB row shapes ----------------------------------------------------------

// WorkflowRow is the DB row shape for workflows.
type WorkflowRow struct {
	ID                 string
	OwnerType          string
	OwnerID            string
	Name               string
	Slug               string
	Description        string
	SpecYAML           string
	SpecJSON           json.RawMessage
	InputSchema        json.RawMessage
	TargetWorkspaceID  *string
	OnMissingWorkspace string
	Status             string
	Defaults           json.RawMessage
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

// TriggerRow is the DB row shape for triggers.
type TriggerRow struct {
	ID           string
	OwnerType    string
	OwnerID      string
	Name         string
	Description  string
	Enabled      bool
	SourceType   string
	SourceConfig json.RawMessage
	WorkspaceID  *string
	WorkflowID   *string
	InputFrom    string // 0059: envelope (legacy default) | body | mapped
	Input        json.RawMessage
	Prompt       string
	Agent        string
	ScriptPath   string
	ScriptArgs   []string
	ScriptEnv    json.RawMessage
	// ScriptLanguage/ScriptHandler carry the #1812 inline gate script
	// (workflow-script-node parity). Empty = no script (legacy shape).
	ScriptLanguage      string
	ScriptHandler       string
	MemoryMode          string
	MemoryMaxRuns       int
	CaptureMode         string
	PreserveSession     string
	ConsecutiveFailures int
	AutoDisableAfter    int
	LastFiredAt         *time.Time
	NextFireAt          *time.Time
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

// WebhookRow is the DB row shape for webhooks. SecretCipher is the encrypted
// HMAC secret (crypto envelope); callers must decrypt before verifying signatures.
type WebhookRow struct {
	ID                string
	TriggerID         string
	SecretCipher      []byte
	KeyVersion        int
	AllowedIPs        []string
	IdempotencyMode   string
	IdempotencyHeader string
	CreatedAt         time.Time
}

// WorkflowRunRow is the DB row shape for workflow_runs.
type WorkflowRunRow struct {
	ID            string
	WorkflowID    string
	SpecSnapshot  json.RawMessage
	Input         json.RawMessage
	Output        json.RawMessage
	Status        string
	ErrorCode     *string
	Error         json.RawMessage
	TriggerID     *string
	TriggerFireID *string
	WorkspaceID   string
	StartedAt     *time.Time
	FinishedAt    *time.Time
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// WorkflowNodeRunRow is the DB row shape for workflow_node_runs.
type WorkflowNodeRunRow struct {
	ID            string
	WorkflowRunID string
	NodeID        string
	NodeType      string
	Status        string
	Attempt       int
	Input         json.RawMessage
	Output        json.RawMessage
	Branch        *string
	ErrorCode     *string
	Error         json.RawMessage
	StartedAt     time.Time
	FinishedAt    *time.Time
}

// TriggerFireRow is the DB row shape for trigger_fires.
type TriggerFireRow struct {
	ID            string
	TriggerID     string
	SourceType    string
	InputEnvelope json.RawMessage
	ActionType    string
	ActionResult  json.RawMessage
	Status        string
	FiredAt       time.Time
	CompletedAt   *time.Time
	// Result is the routine execution outcome (UpdateTriggerFireResult):
	// the captured agent output on success (captureMode full) or the
	// failure cause on error. Distinct from ActionResult (the
	// receiver/engine's pre-execution action payload). Exposing it closes
	// the routine-failure observability gap (#1441): failure causes were
	// written to a column no read path selected.
	Result json.RawMessage
}

// WorkflowUpdate carries only the fields a partial update may change. Pointer
// fields: nil means "keep existing". This mirrors the API DTO pattern
// (UpdateWorkflowRequest) so the handler can pass fields through directly.
// The zero-value WorkflowUpdate preserves every field (no changes).
type WorkflowUpdate struct {
	Name               *string
	Slug               *string
	Description        *string
	SpecYAML           *string
	SpecJSON           json.RawMessage
	InputSchema        json.RawMessage
	TargetWorkspaceID  *string
	OnMissingWorkspace *string
	Status             *string
	Defaults           json.RawMessage
}

// TriggerUpdate carries only the fields a partial update may change. Pointer
// fields: nil means "keep existing". source_type is NOT in this struct — it's
// immutable after create (the source defines the trigger's identity).
type TriggerUpdate struct {
	Name         *string
	Description  *string
	Enabled      *bool
	SourceConfig json.RawMessage
	WorkspaceID  *string
	WorkflowID   *string
	// InputFrom (0059): nil keeps the stored mode. Input follows the
	// jsonb CASE shape — a non-nil RawMessage (including the JSON
	// literal null, which lands as jsonb null = "no static input")
	// replaces the stored document; nil keeps it.
	InputFrom  *string
	Input      json.RawMessage
	Prompt     *string
	Agent      *string
	ScriptPath *string
	ScriptArgs []string
	ScriptEnv  json.RawMessage
	// Script (#1812): nil keeps the stored inline gate script; a
	// non-nil value replaces it (the zero value clears back to
	// no-script). The handler resolves API key-presence semantics
	// (absent/null/object) into this plain replace-or-keep shape.
	Script           *TriggerScript
	MemoryMode       *string
	MemoryMaxRuns    *int
	CaptureMode      *string
	PreserveSession  *string
	AutoDisableAfter *int
	// NextFireAt is set by the handler when a schedule change must take
	// effect immediately (#1410) — nil keeps the stored slot.
	NextFireAt *time.Time
}

// --- Workflow CRUD ----------------------------------------------------------

// CreateWorkflow inserts a row into workflows. The caller supplies a
// pre-generated UUID. spec_json must already be parsed + validated (US-64.4).
func (s *Store) CreateWorkflow(ctx context.Context, row *WorkflowRow) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO workflows (id, owner_type, owner_id, name, slug, description, spec_yaml, spec_json, input_schema, target_workspace_id, on_missing_workspace, status, defaults, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, COALESCE($6, ''), $7, $8, $9, $10, COALESCE(NULLIF($11, ''), 'abort'), COALESCE(NULLIF($12, ''), 'draft'), COALESCE($13, '{}'::jsonb), $14, $15)
	`, row.ID, row.OwnerType, row.OwnerID, row.Name, row.Slug, row.Description,
		row.SpecYAML, row.SpecJSON, nullableJSON(row.InputSchema), nullableStrPtr(row.TargetWorkspaceID),
		row.OnMissingWorkspace, row.Status, nullableJSON(row.Defaults), row.CreatedAt, row.UpdatedAt)
	return err
}

// GetWorkflow returns a single workflow by ID scoped to (ownerType, ownerID),
// or ErrNotFound if not found / wrong scope.
func (s *Store) GetWorkflow(ctx context.Context, ownerType, ownerID, workflowID string) (*WorkflowRow, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT id, owner_type, owner_id, name, slug, description, spec_yaml, spec_json, input_schema, target_workspace_id, on_missing_workspace, status, defaults, created_at, updated_at
		FROM workflows WHERE id = $1 AND owner_type = $2 AND owner_id = $3
	`, workflowID, ownerType, ownerID)
	r, err := scanWorkflowRow(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

// WorkspaceExistsByID reports whether a workspace row with the id exists,
// UNSCOPED — the existence semantics of the workspaces(id) foreign keys
// (triggers.workspace_id, workflows.target_workspace_id). The handler
// parent-id contract checks ride this; ownership policy is NOT judged
// here (cross-owner targets remain the fire-time loud class, #1440).
// Same pool as the workflows tables — workspaces lives in the same
// database.
func (s *Store) WorkspaceExistsByID(ctx context.Context, workspaceID string) (bool, error) {
	var count int
	err := s.pool.QueryRow(ctx,
		"SELECT COUNT(*) FROM workspaces WHERE id = $1", workspaceID).Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// ListWorkflows returns all workflows owned by (ownerType, ownerID), ordered
// by created_at ASC. Never decrypts — display fields only.
func (s *Store) ListWorkflows(ctx context.Context, ownerType, ownerID string) ([]*WorkflowRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, owner_type, owner_id, name, slug, description, spec_yaml, spec_json, input_schema, target_workspace_id, on_missing_workspace, status, defaults, created_at, updated_at
		FROM workflows WHERE owner_type = $1 AND owner_id = $2
		ORDER BY created_at ASC
	`, ownerType, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanWorkflowRows(rows)
}

// UpdateWorkflow updates an existing workflow scoped to (ownerType, ownerID).
// Partial update via WorkflowUpdate pointer fields: nil preserves existing
// values. Returns the updated row or ErrNotFound.
func (s *Store) UpdateWorkflow(ctx context.Context, ownerType, ownerID, workflowID string, upd *WorkflowUpdate) (*WorkflowRow, error) {
	row := &WorkflowRow{}
	err := s.pool.QueryRow(ctx, `
		UPDATE workflows
		SET name = COALESCE($4, name),
		    slug = COALESCE($5, slug),
		    description = COALESCE($6, description),
		    spec_yaml = COALESCE($7, spec_yaml),
		    spec_json = CASE WHEN $8::jsonb IS NOT NULL THEN $8 ELSE spec_json END,
		    input_schema = CASE WHEN $9::jsonb IS NOT NULL THEN $9 ELSE input_schema END,
		    target_workspace_id = CASE WHEN $10::boolean IS NULL THEN target_workspace_id
		                               WHEN $10::boolean = false THEN NULL
		                               ELSE $11::uuid END,
		    on_missing_workspace = COALESCE($12, on_missing_workspace),
		    status = COALESCE($13, status),
		    defaults = CASE WHEN $14::jsonb IS NOT NULL THEN $14 ELSE defaults END
		WHERE id = $1 AND owner_type = $2 AND owner_id = $3
		RETURNING id, owner_type, owner_id, name, slug, description, spec_yaml, spec_json, input_schema, target_workspace_id, on_missing_workspace, status, defaults, created_at, updated_at
	`,
		workflowID, ownerType, ownerID,
		upd.Name, upd.Slug, upd.Description, upd.SpecYAML,
		nullableJSON(upd.SpecJSON), nullableJSON(upd.InputSchema),
		targetWorkspaceUpdateFlag(upd.TargetWorkspaceID),
		targetWorkspaceUpdateValue(upd.TargetWorkspaceID),
		upd.OnMissingWorkspace,
		upd.Status,
		nullableJSON(upd.Defaults),
	).Scan(
		&row.ID, &row.OwnerType, &row.OwnerID, &row.Name, &row.Slug, &row.Description,
		&row.SpecYAML, &row.SpecJSON, &row.InputSchema, &row.TargetWorkspaceID,
		&row.OnMissingWorkspace, &row.Status, &row.Defaults, &row.CreatedAt, &row.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return row, err
}

// targetWorkspaceUpdateFlag returns the boolean flag for the CASE: NULL=keep,
// false=clear, true=set. Mirrors the three-state intent of *string.
func targetWorkspaceUpdateFlag(s *string) any {
	if s == nil {
		return nil // keep
	}
	if *s == "" {
		return false // clear
	}
	return true // set
}

// targetWorkspaceUpdateValue returns the uuid value (or nil) for the SET case.
func targetWorkspaceUpdateValue(s *string) any {
	if s == nil || *s == "" {
		return nil
	}
	return *s
}

// DeleteWorkflow deletes a workflow by ID scoped to (ownerType, ownerID). FK
// cascades handle workflow_runs (ON DELETE CASCADE). Returns ErrNotFound if
// the workflow doesn't exist or the caller's scope doesn't match.
func (s *Store) DeleteWorkflow(ctx context.Context, ownerType, ownerID, workflowID string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM workflows WHERE id = $1 AND owner_type = $2 AND owner_id = $3`, workflowID, ownerType, ownerID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// CountWorkflowsByOwner returns the number of workflows owned by (ownerType, ownerID).
// Used for quota enforcement (workflows.maxPerUser / workflows.maxPerOrg).
func (s *Store) CountWorkflowsByOwner(ctx context.Context, ownerType, ownerID string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM workflows WHERE owner_type = $1 AND owner_id = $2`, ownerType, ownerID).Scan(&n)
	return n, err
}

// --- Trigger CRUD -----------------------------------------------------------

// CreateTrigger inserts a row into triggers. The caller supplies a pre-generated
// UUID. For webhook triggers, an accompanying webhooks row is created via
// CreateWebhook in the same transaction by the handler (US-64.5).
const triggerSelectColumns = `id, owner_type, owner_id, name, description, enabled, source_type, source_config,
	workspace_id, workflow_id, input, input_from, prompt, agent, script_path, script_args, script_env,
	script_language, script_handler,
	memory_mode, memory_max_runs, capture_mode, preserve_session,
	consecutive_failures, auto_disable_after, last_fired_at, next_fire_at, created_at, updated_at`

func (s *Store) CreateTrigger(ctx context.Context, row *TriggerRow) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO triggers (id, owner_type, owner_id, name, description, enabled, source_type, source_config,
			workspace_id, workflow_id, input, input_from, prompt, agent, script_path, script_args, script_env,
			script_language, script_handler,
			memory_mode, memory_max_runs, capture_mode, preserve_session,
			consecutive_failures, auto_disable_after, last_fired_at, next_fire_at, created_at, updated_at)
		VALUES ($1, $2, $3, $4, COALESCE($5, ''), COALESCE($6, true), $7, COALESCE($8, '{}'::jsonb),
			$9, $10, $11, COALESCE(NULLIF($12, ''), 'envelope'), COALESCE($13, ''), COALESCE($14, ''), COALESCE($15, ''), COALESCE($16, ARRAY[]::text[]), COALESCE($17, '{}'::jsonb),
			COALESCE(NULLIF($18, ''), ''), COALESCE(NULLIF($19, ''), ''),
			COALESCE(NULLIF($20, ''), 'none'), COALESCE(NULLIF($21, 0), 1), COALESCE(NULLIF($22, ''), 'errors_only'), COALESCE(NULLIF($23, ''), 'never'),
			COALESCE($24, 0), COALESCE($25, 10), $26, $27, $28, $29)
	`, row.ID, row.OwnerType, row.OwnerID, row.Name, row.Description, row.Enabled,
		row.SourceType, nullableJSON(row.SourceConfig),
		nullableStrPtr(row.WorkspaceID), nullableStrPtr(row.WorkflowID),
		nullableJSON(row.Input), row.InputFrom,
		row.Prompt, row.Agent, row.ScriptPath, toNullableStringArray(row.ScriptArgs), nullableJSON(row.ScriptEnv),
		row.ScriptLanguage, row.ScriptHandler,
		row.MemoryMode, row.MemoryMaxRuns, row.CaptureMode, row.PreserveSession,
		row.ConsecutiveFailures, row.AutoDisableAfter, row.LastFiredAt, row.NextFireAt,
		row.CreatedAt, row.UpdatedAt)
	return err
}

// GetTrigger returns a single trigger by ID scoped to (ownerType, ownerID),
// or ErrNotFound.
func (s *Store) GetTrigger(ctx context.Context, ownerType, ownerID, triggerID string) (*TriggerRow, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT `+triggerSelectColumns+`
		FROM triggers WHERE id = $1 AND owner_type = $2 AND owner_id = $3
	`, triggerID, ownerType, ownerID)
	r, err := scanTriggerRow(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

func (s *Store) GetTriggerByID(ctx context.Context, triggerID string) (*TriggerRow, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT `+triggerSelectColumns+`
		FROM triggers WHERE id = $1
	`, triggerID)
	r, err := scanTriggerRow(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

func (s *Store) ListTriggers(ctx context.Context, ownerType, ownerID string) ([]*TriggerRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+triggerSelectColumns+`
		FROM triggers WHERE owner_type = $1 AND owner_id = $2
		ORDER BY created_at ASC
	`, ownerType, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTriggerRows(rows)
}

// UpdateTrigger updates an existing trigger scoped to (ownerType, ownerID).
// source_type is NOT mutable (not in TriggerUpdate). Partial update via pointer
// fields: nil preserves existing values. Returns the updated row or ErrNotFound.
func (s *Store) UpdateTrigger(ctx context.Context, ownerType, ownerID, triggerID string, upd *TriggerUpdate) (*TriggerRow, error) {
	row := &TriggerRow{}
	err := s.pool.QueryRow(ctx, `
		UPDATE triggers
		SET name = COALESCE($4, name),
		    description = COALESCE($5, description),
		    enabled = COALESCE($6, enabled),
		    consecutive_failures = CASE
		        WHEN COALESCE($6, enabled) = true AND enabled = false THEN 0
		        ELSE consecutive_failures
		    END,
		    source_config = CASE WHEN $7::jsonb IS NOT NULL THEN $7 ELSE source_config END,
		    workspace_id = CASE WHEN $8::text IS NULL THEN workspace_id ELSE NULLIF($8, '')::uuid END,
		    workflow_id = CASE WHEN $9::text IS NULL THEN workflow_id ELSE NULLIF($9, '')::uuid END,
		    input = CASE WHEN $10::jsonb IS NOT NULL THEN $10 ELSE input END,
		    input_from = CASE WHEN $11::text IS NULL THEN input_from ELSE $11 END,
		    prompt = COALESCE($12, prompt),
		    agent = COALESCE($13, agent),
		    script_path = COALESCE($14, script_path),
		    script_args = CASE WHEN $15::text[] IS NULL THEN script_args ELSE $15 END,
		    script_env = CASE WHEN $16::jsonb IS NOT NULL THEN $16 ELSE script_env END,
		    script_language = CASE WHEN $23::text IS NULL THEN script_language ELSE $23 END,
		    script_handler = CASE WHEN $24::text IS NULL THEN script_handler ELSE $24 END,
		    memory_mode = COALESCE($17, memory_mode),
		    memory_max_runs = COALESCE($18, memory_max_runs),
		    capture_mode = COALESCE($19, capture_mode),
		    preserve_session = COALESCE($20, preserve_session),
		    auto_disable_after = COALESCE($21, auto_disable_after),
		    next_fire_at = COALESCE($22, next_fire_at)
		WHERE id = $1 AND owner_type = $2 AND owner_id = $3
		RETURNING `+triggerSelectColumns+`
	`,
		triggerID, ownerType, ownerID,
		upd.Name, upd.Description, upd.Enabled,
		nullableJSON(upd.SourceConfig),
		nullableStrPtr(upd.WorkspaceID), nullableStrPtr(upd.WorkflowID),
		nullableJSON(upd.Input), nullableStrPtr(upd.InputFrom),
		upd.Prompt, upd.Agent, upd.ScriptPath,
		toNullableStringArray(upd.ScriptArgs), nullableJSON(upd.ScriptEnv),
		upd.MemoryMode, upd.MemoryMaxRuns, upd.CaptureMode, upd.PreserveSession,
		upd.AutoDisableAfter,
		nullableTimePtr(upd.NextFireAt),
		nullableStrPtr(scriptUpdateLanguage(upd)), nullableStrPtr(scriptUpdateHandler(upd)),
	).Scan(
		&row.ID, &row.OwnerType, &row.OwnerID, &row.Name, &row.Description, &row.Enabled,
		&row.SourceType, &row.SourceConfig,
		&row.WorkspaceID, &row.WorkflowID, &row.Input, &row.InputFrom, &row.Prompt, &row.Agent,
		&row.ScriptPath, &row.ScriptArgs, &row.ScriptEnv,
		&row.ScriptLanguage, &row.ScriptHandler,
		&row.MemoryMode, &row.MemoryMaxRuns, &row.CaptureMode, &row.PreserveSession,
		&row.ConsecutiveFailures, &row.AutoDisableAfter, &row.LastFiredAt, &row.NextFireAt,
		&row.CreatedAt, &row.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return row, err
}

// DeleteTrigger deletes a trigger by ID scoped to (ownerType, ownerID). FK
// cascades handle webhooks + trigger_fires. Returns ErrNotFound.
func (s *Store) DeleteTrigger(ctx context.Context, ownerType, ownerID, triggerID string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM triggers WHERE id = $1 AND owner_type = $2 AND owner_id = $3`, triggerID, ownerType, ownerID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// CountTriggersByOwner returns the number of triggers owned by (ownerType, ownerID).
func (s *Store) CountTriggersByOwner(ctx context.Context, ownerType, ownerID string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM triggers WHERE owner_type = $1 AND owner_id = $2`, ownerType, ownerID).Scan(&n)
	return n, err
}

// --- Webhook (one row per webhook trigger) ----------------------------------

// CreateWebhook inserts a row into webhooks. The caller supplies a pre-encrypted
// SecretCipher (KEK for org scope, session-DEK for user scope — exact mcp_servers
// crypto envelope pattern). trigger_id has a 1:1 UNIQUE constraint.
func (s *Store) CreateWebhook(ctx context.Context, row *WebhookRow) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO webhooks (id, trigger_id, secret_cipher, key_version, allowed_ips, idempotency_mode, idempotency_header, created_at)
		VALUES ($1, $2, $3, COALESCE($4, 1), COALESCE($5, ARRAY[]::text[]), COALESCE($6, 'header'), COALESCE($7, 'X-Request-ID'), $8)
	`, row.ID, row.TriggerID, row.SecretCipher, row.KeyVersion,
		toNullableStringArray(row.AllowedIPs), row.IdempotencyMode, row.IdempotencyHeader, row.CreatedAt)
	return err
}

// UpdateWebhookSecret replaces the encrypted HMAC secret + key version for a webhook.
// Used by the rotate-secret endpoint.
func (s *Store) UpdateWebhookSecret(ctx context.Context, triggerID string, secretCipher []byte, keyVersion int) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE webhooks SET secret_cipher = $2, key_version = $3 WHERE trigger_id = $1
	`, triggerID, secretCipher, keyVersion)
	return err
}

// GetWebhookByTriggerID returns the webhook config for a trigger, or ErrNotFound.
// Used by the webhook receiver to fetch the HMAC secret + IP allowlist.
func (s *Store) GetWebhookByTriggerID(ctx context.Context, triggerID string) (*WebhookRow, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT id, trigger_id, secret_cipher, key_version, allowed_ips, idempotency_mode, idempotency_header, created_at
		FROM webhooks WHERE trigger_id = $1
	`, triggerID)
	r, err := scanWebhookRow(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

// --- Webhook deliveries (idempotency) ---------------------------------------

// RecordWebhookDelivery inserts a dedup row. Returns ErrDedupConflict if a row
// with the same (webhook_id, dedup_key) already exists — the caller returns
// 200 "duplicate" in that case. The unique constraint name is
// webhook_deliveries_webhook_dedup_uniq.
func (s *Store) RecordWebhookDelivery(ctx context.Context, webhookID, dedupKey string) error {
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO webhook_deliveries (id, webhook_id, dedup_key, delivered_at)
		VALUES (gen_random_uuid(), $1, $2, now())
		ON CONFLICT (webhook_id, dedup_key) DO NOTHING
	`, webhookID, dedupKey)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrDedupConflict
	}
	return nil
}

// --- Workflow runs (execution state machine) -------------------------------

// CreateWorkflowRun inserts a new run row. The single-in-flight partial unique
// index (uq_workflow_run_single_inflight) may reject the insert with a unique
// violation — mapped to ErrConcurrentRun so the handler can return 409 +
// Retry-After. Callers should use CreateWorkflowRunTx (with the fire row) for
// webhook-triggered runs; this method is for manual runs.
func (s *Store) CreateWorkflowRun(ctx context.Context, row *WorkflowRunRow) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO workflow_runs (id, workflow_id, spec_snapshot, input, output, status, error_code, error, trigger_id, trigger_fire_id, workspace_id, started_at, finished_at, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
	`, row.ID, row.WorkflowID, row.SpecSnapshot, nullableJSON(row.Input), nullableJSON(row.Output),
		row.Status, nullableStrPtr(row.ErrorCode), nullableJSON(row.Error),
		nullableStrPtr(row.TriggerID), nullableStrPtr(row.TriggerFireID), row.WorkspaceID,
		row.StartedAt, row.FinishedAt, row.CreatedAt, row.UpdatedAt)
	if isUniqueViolation(err) {
		// Ledger item 5 (2026-12-12 sweep): attach the in-flight run's
		// id so the handler's 409 can name the run to poll. Best-effort —
		// a lookup failure degrades to the bare sentinel (the 409's
		// error code contract is older than this enrichment).
		if id, lerr := s.InFlightRunID(ctx, row.WorkflowID); lerr == nil && id != "" {
			return &ConcurrentRunError{ActiveRunID: id}
		}
		return ErrConcurrentRun
	}
	return err
}

// CreateWorkflowRunWithFire atomically inserts a trigger_fires row AND a
// workflow_runs row in a single transaction. If the run insert hits the
// single-in-flight unique violation, the whole tx rolls back (no orphan
// fire row claiming "fired" with no run). The caller then commits a separate
// trigger_fires row with status='skipped' + reason='already_running' and
// returns 409 + Retry-After.
//
// This is the v1 correctness pattern for webhook fire-row + run-create atomicity
// (design Edge Case 4 / Webhook Security atomicity bullet).
func (s *Store) CreateWorkflowRunWithFire(ctx context.Context, fire *TriggerFireRow, run *WorkflowRunRow) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	_, err = tx.Exec(ctx, `
		INSERT INTO trigger_fires (id, trigger_id, source_type, input_envelope, action_type, action_result, status, fired_at, completed_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
	`, fire.ID, fire.TriggerID, fire.SourceType, nullableJSON(fire.InputEnvelope),
		fire.ActionType, nullableJSON(fire.ActionResult), fire.Status, fire.FiredAt, fire.CompletedAt)
	if err != nil {
		return fmt.Errorf("insert trigger_fire: %w", err)
	}

	run.TriggerFireID = &fire.ID
	_, err = tx.Exec(ctx, `
		INSERT INTO workflow_runs (id, workflow_id, spec_snapshot, input, output, status, error_code, error, trigger_id, trigger_fire_id, workspace_id, started_at, finished_at, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
	`, run.ID, run.WorkflowID, run.SpecSnapshot, nullableJSON(run.Input), nullableJSON(run.Output),
		run.Status, nullableStrPtr(run.ErrorCode), nullableJSON(run.Error),
		nullableStrPtr(run.TriggerID), nullableStrPtr(run.TriggerFireID), run.WorkspaceID,
		run.StartedAt, run.FinishedAt, run.CreatedAt, run.UpdatedAt)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrConcurrentRun
		}
		return fmt.Errorf("insert workflow_run: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

// InFlightRunID resolves the workflow's current queued-or-running run —
// the single-in-flight constraint guarantees at most one. Empty when
// none exists; the error is the caller's to degrade on (never masks the
// concurrent-run 409).
func (s *Store) InFlightRunID(ctx context.Context, workflowID string) (string, error) {
	var id string
	err := s.pool.QueryRow(ctx, `
		SELECT id FROM workflow_runs
		WHERE workflow_id = $1 AND status IN ('queued','running')
		ORDER BY created_at DESC LIMIT 1`, workflowID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("in-flight run lookup: %w", err)
	}
	return id, nil
}

// ClaimQueuedRuns selects up to limit queued runs and atomically marks them
// running, returning the claimed rows. Uses FOR UPDATE SKIP LOCKED so multiple
// API replicas (or multiple goroutines) can claim concurrently without
// contention. The reconciler polls this on each tick.
func (s *Store) ClaimQueuedRuns(ctx context.Context, limit int) ([]*WorkflowRunRow, error) {
	rows, err := s.pool.Query(ctx, `
		UPDATE workflow_runs
		SET status = 'running', started_at = COALESCE(started_at, now()), updated_at = now()
		WHERE id IN (
			SELECT id FROM workflow_runs
			WHERE status = 'queued'
			ORDER BY created_at ASC
			LIMIT $1
			FOR UPDATE SKIP LOCKED
		)
		RETURNING id, workflow_id, spec_snapshot, input, output, status, error_code, error, trigger_id, trigger_fire_id, workspace_id, started_at, finished_at, created_at, updated_at
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanWorkflowRunRows(rows)
}

// GetWorkflowRun returns a single run by ID, or ErrNotFound. Not scoped:
// callers serving a user request MUST authorize the run's workflow owner
// before returning or mutating it (handlers.WorkflowsHandler.authorizeRun
// for /me/runs/:runId). A run id is not a credential.
func (s *Store) GetWorkflowRun(ctx context.Context, runID string) (*WorkflowRunRow, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT id, workflow_id, spec_snapshot, input, output, status, error_code, error, trigger_id, trigger_fire_id, workspace_id, started_at, finished_at, created_at, updated_at
		FROM workflow_runs WHERE id = $1
	`, runID)
	r, err := scanWorkflowRunRow(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

// ListWorkflowRuns returns runs for a workflow, paginated by created_at DESC.
// limit must be > 0; offset is the number of rows to skip.
func (s *Store) ListWorkflowRuns(ctx context.Context, workflowID string, limit, offset int) ([]*WorkflowRunRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, workflow_id, spec_snapshot, input, output, status, error_code, error, trigger_id, trigger_fire_id, workspace_id, started_at, finished_at, created_at, updated_at
		FROM workflow_runs WHERE workflow_id = $1
		ORDER BY created_at DESC
		LIMIT $2 OFFSET $3
	`, workflowID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanWorkflowRunRows(rows)
}

// ListWorkflowRunsByWorkspace returns non-terminal runs for a workspace.
func (s *Store) ListWorkflowRunsByWorkspace(ctx context.Context, workspaceID string) ([]*WorkflowRunRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, workflow_id, spec_snapshot, input, output, status, error_code, error, trigger_id, trigger_fire_id, workspace_id, started_at, finished_at, created_at, updated_at
		FROM workflow_runs WHERE workspace_id = $1 AND status IN ('queued','running')
		ORDER BY created_at DESC
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanWorkflowRunRows(rows)
}

// UpdateWorkflowRunStatus sets status + terminal fields. On a terminal
// transition (succeeded/failed/canceled/timed_out), finished_at is set.
// error_code + error are nullable (null on success).
//
// The UPDATE is guarded on the current status being non-terminal, so
// terminal statuses are absorbing (audit L1): a run the cancel API marked
// canceled cannot be flipped to succeeded by the reconciler finishing its
// last node, and a cancel that read "running" cannot overwrite a success
// that committed after the read. The guard is evaluated under the row lock,
// so concurrent writers serialize and exactly one terminal write lands.
// Returns ErrRunTerminal when the run is already terminal, ErrNotFound when
// it does not exist.
func (s *Store) UpdateWorkflowRunStatus(ctx context.Context, runID, status string, errorCode *string, errMsg json.RawMessage, output json.RawMessage) error {
	err := s.pool.QueryRow(ctx, `
		UPDATE workflow_runs
		SET status = $2,
		    error_code = $3,
		    error = $4,
		    output = CASE WHEN $5::jsonb IS NOT NULL THEN $5 ELSE output END,
		    finished_at = CASE WHEN $2 IN ('succeeded','failed','canceled','timed_out') THEN COALESCE(finished_at, now()) ELSE finished_at END,
		    updated_at = now()
		WHERE id = $1
		  AND status NOT IN ('succeeded','failed','canceled','timed_out')
		RETURNING id
	`, runID, status, nullableStrPtr(errorCode), nullableJSON(errMsg), nullableJSON(output)).Scan(new(string))
	if errors.Is(err, pgx.ErrNoRows) {
		var exists bool
		if xerr := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM workflow_runs WHERE id = $1)`, runID).Scan(&exists); xerr != nil {
			return fmt.Errorf("run status guard lookup: %w", xerr)
		}
		if exists {
			return ErrRunTerminal
		}
		return ErrNotFound
	}
	return err
}

// HasInFlightRun reports whether a non-terminal run exists for the workflow.
// Used for fast-path rejection at the API layer (the partial unique index is
// the authoritative gate; this is an early-reject optimization).
func (s *Store) HasInFlightRun(ctx context.Context, workflowID string) (bool, error) {
	var exists bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM workflow_runs WHERE workflow_id = $1 AND status IN ('queued','running'))
	`, workflowID).Scan(&exists)
	return exists, err
}

// HeartbeatWorkflowRun refreshes a running run's updated_at — the liveness
// lease the executing replica holds (audit L4). Returns false when the run
// is no longer running (canceled via the API, or recovered as orphaned by
// FailStaleRunningRuns): the executor should stop driving it.
func (s *Store) HeartbeatWorkflowRun(ctx context.Context, runID string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE workflow_runs SET updated_at = now() WHERE id = $1 AND status = 'running'
	`, runID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// FailStaleRunningRuns is the orphaned-run recovery sweep (audit L4): runs
// are driven in-process by the replica that claimed them, and a replica
// that dies mid-run (OOM, rollout) leaves its rows `running` forever —
// blocking the workflow behind the single-in-flight index. Every running
// row whose heartbeat (updated_at) is older than staleAfter is failed with
// error_code api_restart (design epic-64 edge case 11) and returned so the
// caller can mirror the outcome onto each run's fire. The status guard
// makes the sweep safe against a run that finishes concurrently.
func (s *Store) FailStaleRunningRuns(ctx context.Context, staleAfter time.Duration, errMsg json.RawMessage) ([]*WorkflowRunRow, error) {
	rows, err := s.pool.Query(ctx, `
		UPDATE workflow_runs
		SET status = 'failed', error_code = 'api_restart', error = $2,
		    finished_at = COALESCE(finished_at, now()), updated_at = now()
		WHERE status = 'running' AND updated_at < now() - make_interval(secs => $1)
		RETURNING id, workflow_id, spec_snapshot, input, output, status, error_code, error, trigger_id, trigger_fire_id, workspace_id, started_at, finished_at, created_at, updated_at
	`, staleAfter.Seconds(), nullableJSON(errMsg))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanWorkflowRunRows(rows)
}

// GetWorkflowPolicy returns the on_missing_workspace policy + owner for a workflow.
// Used by the engine to decide whether to create a workspace on missing (Epic 64).
func (s *Store) GetWorkflowPolicy(ctx context.Context, workflowID string) (onMissing, ownerType, ownerID string, err error) {
	err = s.pool.QueryRow(ctx, `
		SELECT COALESCE(on_missing_workspace, 'abort'), owner_type, owner_id
		FROM workflows WHERE id = $1
	`, workflowID).Scan(&onMissing, &ownerType, &ownerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", "", ErrNotFound
	}
	return
}

// UpdateRunWorkspace updates the workspace_id on a workflow run.
func (s *Store) UpdateRunWorkspace(ctx context.Context, runID, workspaceID string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE workflow_runs SET workspace_id = $2, updated_at = now() WHERE id = $1
	`, runID, workspaceID)
	return err
}

// UpdateTriggerFireResult sets the result + final status on a trigger fire
// row. Used by the routine executor after agent execution completes, and by
// the reconciler's run-outcome mirror for workflow-target fires (failed on
// run failure, delivered on run success — tsk-suave-corridor-loses).
//
// The terminal transition is EXACTLY-ONCE: the WHERE clause skips rows
// already carrying a terminal status (the set TerminalTriggerFireStatus
// enumerates; the only non-terminal status is "fired"), so node retries,
// run re-drives, or a replica race can neither write the terminal
// transition twice nor clobber a fire that already went terminal. The
// no-op is silent by design: the first terminal outcome stands.
func (s *Store) UpdateTriggerFireResult(ctx context.Context, fireID string, result json.RawMessage, status string) error {
	hasResult := result != nil
	_, err := s.pool.Exec(ctx, `
		UPDATE trigger_fires
		SET status = $2,
		    result = CASE WHEN $3::boolean THEN $4 ELSE result END,
		    result_captured_at = CASE WHEN $3::boolean THEN now() ELSE result_captured_at END,
		    completed_at = COALESCE(completed_at, now())
		WHERE id = $1
		  AND status NOT IN ('delivered', 'failed', 'validation_error', 'rate_limited', 'skipped', 'auto_disabled')
	`, fireID, status, hasResult, nullableJSON(result))
	return err
}

// UpdateTriggerFireAction writes the pre-execution action payload on a
// trigger fire row (#1812): the gate outcome — {gate:{proceed, vars}} or
// the fail-closed error — lands in action_result BEFORE the agent leg,
// so every script-gated fire is self-explaining in the audit regardless
// of what the leg then does to result/status. The reconciler's
// run-failure mirror writes the typed run error the same way
// (tsk-suave-corridor-loses).
//
// The same terminal-sticky guard as UpdateTriggerFireResult applies: a
// row already carrying a terminal status refuses the write — the fire's
// action payload is part of its terminal state, so a re-driven run
// cannot rewrite the recorded error.
func (s *Store) UpdateTriggerFireAction(ctx context.Context, fireID string, actionResult json.RawMessage) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE trigger_fires
		SET action_result = $2
		WHERE id = $1
		  AND status NOT IN ('delivered', 'failed', 'validation_error', 'rate_limited', 'skipped', 'auto_disabled')
	`, fireID, nullableJSON(actionResult))
	return err
}

// GetLastRoutineResult returns the result from the most recent successful
// routine fire for a trigger. Used for memory_mode: last_result.
func (s *Store) GetLastRoutineResult(ctx context.Context, triggerID string) (json.RawMessage, error) {
	var result json.RawMessage
	err := s.pool.QueryRow(ctx, `
		SELECT result FROM trigger_fires
		WHERE trigger_id = $1 AND status = 'delivered' AND result IS NOT NULL
		ORDER BY fired_at DESC LIMIT 1
	`, triggerID).Scan(&result)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return result, err
}

// GetRecentRoutineResults returns the N most recent successful routine results.
// Used for memory_max_runs > 1.
func (s *Store) GetRecentRoutineResults(ctx context.Context, triggerID string, limit int) ([]json.RawMessage, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT result FROM trigger_fires
		WHERE trigger_id = $1 AND status = 'delivered' AND result IS NOT NULL
		ORDER BY fired_at DESC LIMIT $2
	`, triggerID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []json.RawMessage
	for rows.Next() {
		var r json.RawMessage
		if err := rows.Scan(&r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// --- Workflow node runs (per-node state) ------------------------------------

// CreateNodeRun inserts a workflow_node_runs row.
func (s *Store) CreateNodeRun(ctx context.Context, row *WorkflowNodeRunRow) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO workflow_node_runs (id, workflow_run_id, node_id, node_type, status, attempt, input, output, branch, error_code, error, started_at, finished_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
	`, row.ID, row.WorkflowRunID, row.NodeID, row.NodeType, row.Status, row.Attempt,
		nullableJSON(row.Input), nullableJSON(row.Output), nullableStrPtr(row.Branch),
		nullableStrPtr(row.ErrorCode), nullableJSON(row.Error), row.StartedAt, row.FinishedAt)
	return err
}

// UpdateNodeRunStatus sets status + terminal fields. On a terminal transition,
// finished_at is set. branch is set only on condition nodes (matched edge handle).
func (s *Store) UpdateNodeRunStatus(ctx context.Context, nodeRunID, status string, output json.RawMessage, branch *string, errorCode *string, errMsg json.RawMessage) error {
	err := s.pool.QueryRow(ctx, `
		UPDATE workflow_node_runs
		SET status = $2,
		    output = CASE WHEN $3::jsonb IS NOT NULL THEN $3 ELSE output END,
		    branch = CASE WHEN $4::text IS NOT NULL THEN $4 ELSE branch END,
		    error_code = $5,
		    error = $6,
		    finished_at = CASE WHEN $2 IN ('succeeded','failed','skipped') THEN COALESCE(finished_at, now()) ELSE finished_at END
		WHERE id = $1
		RETURNING id
	`, nodeRunID, status, nullableJSON(output), nullableStrPtr(branch),
		nullableStrPtr(errorCode), nullableJSON(errMsg)).Scan(&nodeRunID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// ListNodeRuns returns all node runs for a workflow run, ordered by started_at ASC.
func (s *Store) ListNodeRuns(ctx context.Context, workflowRunID string) ([]*WorkflowNodeRunRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, workflow_run_id, node_id, node_type, status, attempt, input, output, branch, error_code, error, started_at, finished_at
		FROM workflow_node_runs WHERE workflow_run_id = $1
		ORDER BY started_at ASC
	`, workflowRunID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodeRunRows(rows)
}

// --- Trigger fires (audit log) ----------------------------------------------

// CreateTriggerFire inserts a trigger_fires row.
func (s *Store) CreateTriggerFire(ctx context.Context, row *TriggerFireRow) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO trigger_fires (id, trigger_id, source_type, input_envelope, action_type, action_result, status, fired_at, completed_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
	`, row.ID, row.TriggerID, row.SourceType, nullableJSON(row.InputEnvelope),
		row.ActionType, nullableJSON(row.ActionResult), row.Status, row.FiredAt, row.CompletedAt)
	return err
}

// ListTriggerFires returns recent fires for a trigger, paginated by fired_at DESC.
func (s *Store) ListTriggerFires(ctx context.Context, triggerID string, limit, offset int) ([]*TriggerFireRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, trigger_id, source_type, input_envelope, action_type, action_result, status, fired_at, completed_at, result
		FROM trigger_fires WHERE trigger_id = $1
		ORDER BY fired_at DESC
		LIMIT $2 OFFSET $3
	`, triggerID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTriggerFireRows(rows)
}

// IncrementTriggerFailures increments consecutive_failures and returns the new
// value. If the new value crosses auto_disable_after, the caller sets enabled=false.
func (s *Store) IncrementTriggerFailures(ctx context.Context, triggerID string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `
		UPDATE triggers SET consecutive_failures = consecutive_failures + 1, updated_at = now()
		WHERE id = $1 RETURNING consecutive_failures
	`, triggerID).Scan(&n)
	return n, err
}

// ResetTriggerFailures resets consecutive_failures to 0 (called on first success).
func (s *Store) ResetTriggerFailures(ctx context.Context, triggerID string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE triggers SET consecutive_failures = 0, updated_at = now() WHERE id = $1
	`, triggerID)
	return err
}

// DisableTrigger sets enabled=false (called when the circuit breaker trips).
func (s *Store) DisableTrigger(ctx context.Context, triggerID string) error {
	_, err := s.pool.Exec(ctx, `UPDATE triggers SET enabled = false, updated_at = now() WHERE id = $1`, triggerID)
	return err
}

// tickNotFiredResult is the action_result of the skipped row
// ClaimDueCronTriggers writes for a previous tick that was claimed but never
// recorded a fire (audit L3).
var tickNotFiredResult = json.RawMessage(`{"reason":"tick_not_fired","hint":"the scheduler claimed this tick but recorded no fire (the replica stopped or a store call failed before the fire was written); the tick was not run"}`)

// ClaimDueCronTriggers atomically claims due cron triggers and advances each
// trigger's last_fired_at and next_fire_at within the same transaction. This
// prevents sibling API replicas from claiming the same trigger concurrently:
// FOR UPDATE SKIP LOCKED ensures that if replica A locks a row, replica B's
// SELECT skips it rather than blocking.
//
// nextFireFn computes the next fire time for each claimed trigger from its
// cron expression (cron parsing lives in the engine layer, not the store).
// The returned triggers are in their pre-advance state so the caller can use
// the original next_fire_at for the missed-tick skip check.
func (s *Store) ClaimDueCronTriggers(ctx context.Context, now time.Time, limit int, nextFireFn func(*TriggerRow) time.Time) ([]*TriggerRow, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	rows, err := tx.Query(ctx, `
		SELECT `+triggerSelectColumns+`
		FROM triggers
		WHERE source_type = 'cron' AND enabled = true AND next_fire_at IS NOT NULL AND next_fire_at <= $1
		ORDER BY next_fire_at ASC
		LIMIT $2
		FOR UPDATE SKIP LOCKED
	`, now, limit)
	if err != nil {
		return nil, err
	}
	triggers, err := scanTriggerRows(rows)
	rows.Close()
	if err != nil {
		return nil, err
	}

	// Account for the PREVIOUS tick before advancing past it (audit L3).
	// The advance commits here, but the scheduler records the tick's fire
	// row afterwards, in separate statements — a replica that stops in
	// between, or a fire path that returns without a row (a transient
	// GetWorkflow error), leaves a claimed tick with no trace. Every
	// scheduler fire row for a tick has fired_at = its claim time
	// (last_fired_at), or — a missed-tick skip — fired_at = its scheduled
	// time (computed after the prior claim) with completed_at = the claim
	// time, so the trigger's newest row by fired_at always covers a fired
	// tick. A previous tick whose newest row ends before last_fired_at
	// was never recorded: log it as skipped (the epic-64 edge case 12
	// policy for ticks the platform did not fire), in this transaction.
	if len(triggers) > 0 {
		ids := make([]string, len(triggers))
		for i, t := range triggers {
			ids[i] = t.ID
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO trigger_fires (trigger_id, source_type, action_type, action_result, status, fired_at, completed_at)
			SELECT t.id, 'cron',
			       CASE WHEN t.workflow_id IS NOT NULL THEN 'run_workflow' ELSE 'routine' END,
			       $2::jsonb, 'skipped', t.last_fired_at, $3
			FROM triggers t
			WHERE t.id = ANY($1::uuid[])
			  AND t.last_fired_at IS NOT NULL
			  AND NOT EXISTS (
			      SELECT 1 FROM (
			          SELECT f.fired_at, f.completed_at FROM trigger_fires f
			          WHERE f.trigger_id = t.id ORDER BY f.fired_at DESC LIMIT 1
			      ) latest
			      WHERE COALESCE(latest.completed_at, latest.fired_at) >= t.last_fired_at)
		`, ids, tickNotFiredResult, now); err != nil {
			return nil, fmt.Errorf("account unfired cron ticks: %w", err)
		}
	}

	for _, t := range triggers {
		next := nextFireFn(t)
		if _, err := tx.Exec(ctx, `
			UPDATE triggers SET last_fired_at = $2, next_fire_at = $3, updated_at = now() WHERE id = $1
		`, t.ID, now, next); err != nil {
			return nil, fmt.Errorf("advance trigger %s: %w", t.ID, err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit tx: %w", err)
	}
	return triggers, nil
}

// ListPendingRoutineFires returns fire rows with action_type='routine' and
// status='fired' that have not yet been processed (no result). Used by the
// scheduler to pick up webhook-triggered routines on its next tick.
func (s *Store) ListPendingRoutineFires(ctx context.Context, limit int) ([]*TriggerFireRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, trigger_id, source_type, input_envelope, action_type, action_result, status, fired_at, completed_at, result
		FROM trigger_fires
		WHERE action_type = 'routine' AND status = 'fired' AND result IS NULL
		ORDER BY fired_at ASC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTriggerFireRows(rows)
}

// --- Scanner helpers --------------------------------------------------------

func scanWorkflowRow(row pgx.Row) (*WorkflowRow, error) {
	var r WorkflowRow
	err := row.Scan(
		&r.ID, &r.OwnerType, &r.OwnerID, &r.Name, &r.Slug, &r.Description,
		&r.SpecYAML, &r.SpecJSON, &r.InputSchema, &r.TargetWorkspaceID,
		&r.OnMissingWorkspace, &r.Status, &r.Defaults, &r.CreatedAt, &r.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func scanWorkflowRows(rows pgx.Rows) ([]*WorkflowRow, error) {
	var out []*WorkflowRow
	for rows.Next() {
		r, err := scanWorkflowRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func scanTriggerRow(row pgx.Row) (*TriggerRow, error) {
	var r TriggerRow
	err := row.Scan(
		&r.ID, &r.OwnerType, &r.OwnerID, &r.Name, &r.Description, &r.Enabled,
		&r.SourceType, &r.SourceConfig,
		&r.WorkspaceID, &r.WorkflowID, &r.Input, &r.InputFrom, &r.Prompt, &r.Agent,
		&r.ScriptPath, &r.ScriptArgs, &r.ScriptEnv,
		&r.ScriptLanguage, &r.ScriptHandler,
		&r.MemoryMode, &r.MemoryMaxRuns, &r.CaptureMode, &r.PreserveSession,
		&r.ConsecutiveFailures, &r.AutoDisableAfter, &r.LastFiredAt, &r.NextFireAt,
		&r.CreatedAt, &r.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// scriptUpdateLanguage/handler project the #1812 TriggerUpdate.Script
// pointer into the store's keep-or-replace shape: nil keeps (NULL arg),
// non-nil replaces (the zero value clearing back to no-script).
func scriptUpdateLanguage(upd *TriggerUpdate) *string {
	if upd.Script == nil {
		return nil
	}
	return &upd.Script.Language
}

func scriptUpdateHandler(upd *TriggerUpdate) *string {
	if upd.Script == nil {
		return nil
	}
	return &upd.Script.Handler
}

func scanTriggerRows(rows pgx.Rows) ([]*TriggerRow, error) {
	var out []*TriggerRow
	for rows.Next() {
		r, err := scanTriggerRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func scanWebhookRow(row pgx.Row) (*WebhookRow, error) {
	var r WebhookRow
	err := row.Scan(
		&r.ID, &r.TriggerID, &r.SecretCipher, &r.KeyVersion,
		&r.AllowedIPs, &r.IdempotencyMode, &r.IdempotencyHeader, &r.CreatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func scanWorkflowRunRow(row pgx.Row) (*WorkflowRunRow, error) {
	var r WorkflowRunRow
	err := row.Scan(
		&r.ID, &r.WorkflowID, &r.SpecSnapshot, &r.Input, &r.Output,
		&r.Status, &r.ErrorCode, &r.Error, &r.TriggerID, &r.TriggerFireID,
		&r.WorkspaceID, &r.StartedAt, &r.FinishedAt, &r.CreatedAt, &r.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func scanWorkflowRunRows(rows pgx.Rows) ([]*WorkflowRunRow, error) {
	var out []*WorkflowRunRow
	for rows.Next() {
		r, err := scanWorkflowRunRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func scanNodeRunRow(row pgx.Row) (*WorkflowNodeRunRow, error) {
	var r WorkflowNodeRunRow
	err := row.Scan(
		&r.ID, &r.WorkflowRunID, &r.NodeID, &r.NodeType, &r.Status, &r.Attempt,
		&r.Input, &r.Output, &r.Branch, &r.ErrorCode, &r.Error,
		&r.StartedAt, &r.FinishedAt,
	)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func scanNodeRunRows(rows pgx.Rows) ([]*WorkflowNodeRunRow, error) {
	var out []*WorkflowNodeRunRow
	for rows.Next() {
		r, err := scanNodeRunRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func scanTriggerFireRow(row pgx.Row) (*TriggerFireRow, error) {
	var r TriggerFireRow
	err := row.Scan(
		&r.ID, &r.TriggerID, &r.SourceType, &r.InputEnvelope,
		&r.ActionType, &r.ActionResult, &r.Status, &r.FiredAt, &r.CompletedAt,
		&r.Result,
	)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func scanTriggerFireRows(rows pgx.Rows) ([]*TriggerFireRow, error) {
	var out []*TriggerFireRow
	for rows.Next() {
		r, err := scanTriggerFireRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// --- PG helpers -------------------------------------------------------------

// nullableJSON returns nil for empty RawMessage so pgx sends SQL NULL; otherwise
// the raw bytes (which are valid JSON by construction).
func nullableJSON(b json.RawMessage) any {
	if len(b) == 0 {
		return nil
	}
	return []byte(b)
}

// nullableStrPtr dereferences a *string for SQL, returning nil for nil.
func nullableStrPtr(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

// nullableTimePtr dereferences a *time.Time for SQL, returning nil for nil.
func nullableTimePtr(t *time.Time) any {
	if t == nil {
		return nil
	}
	return *t
}

// toNullableStringArray converts a []string to a pgx-compatible value for text[]
// columns. Empty slice → nil (SQL NULL). pgx v5 handles []string natively for both
// encode and decode of text[] columns.
func toNullableStringArray(s []string) any {
	if len(s) == 0 {
		return nil
	}
	return s
}

// isUniqueViolation reports whether err is a Postgres unique_violation (SQLSTATE 23505).
// Used by CreateWorkflowRun to map the single-in-flight index violation to ErrConcurrentRun.
func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	var pgErr interface{ SQLState() string }
	if errors.As(err, &pgErr) {
		return pgErr.SQLState() == "23505"
	}
	return false
}

// --- Session origins ---

type SessionOriginRow struct {
	SessionID   string
	WorkspaceID string
	Origin      string
	// Kind is the #1901 reap discriminator: "carrier" (platform-deleted
	// ephemeral — reap-admissible) vs "session" (survived its fire —
	// keeps the operator-review guard). Zero value "" reads as the
	// fail-safe "session" verdict at every consumer.
	Kind      string
	TriggerID *string
	FireID    *string
	Title     string
	CreatedAt time.Time
}

// normalizedKind coerces an origin row's kind to a verdict value
// (#1901): an unset Kind ("" — legacy callers, zero-value structs)
// reads as the fail-safe 'session' (never reap-admitted), matching the
// column DEFAULT's backfill semantics.
func normalizedKind(k string) string {
	if k == "" {
		return types.SessionOriginKindSession
	}
	return k
}

func (s *Store) RecordSessionOrigin(ctx context.Context, row *SessionOriginRow) error {
	kind := normalizedKind(row.Kind)
	_, err := s.pool.Exec(ctx, `
		INSERT INTO session_origins (session_id, workspace_id, origin, kind, trigger_id, fire_id, title, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (session_id) DO UPDATE SET origin = $3, kind = $4, trigger_id = $5, fire_id = $6, title = $7
	`, row.SessionID, row.WorkspaceID, row.Origin, kind,
		nullableStrPtr(row.TriggerID), nullableStrPtr(row.FireID),
		row.Title, row.CreatedAt)
	return err
}

func (s *Store) ListSessionOrigins(ctx context.Context, workspaceID string) ([]*SessionOriginRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT session_id, workspace_id, origin, kind, trigger_id, fire_id, title, created_at
		FROM session_origins WHERE workspace_id = $1
		ORDER BY created_at DESC
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*SessionOriginRow
	for rows.Next() {
		var r SessionOriginRow
		if err := rows.Scan(&r.SessionID, &r.WorkspaceID, &r.Origin, &r.Kind, &r.TriggerID, &r.FireID, &r.Title, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, &r)
	}
	return out, rows.Err()
}

// --- #1966 worker retention ---

// WorkerSessionRow is the #1966 retention projection: one live session
// of the workspace carrying the RAW worker signals (not a precomputed
// verdict) so the retainer re-applies the worker predicate itself — a
// misclassified user session in the listing can be refused at the
// deleter. OriginWorker: the platform-stamped origin-class worker mark
// (the board spawner's). Parented: a Task-tool subagent / one-shot
// lane (session_index.parent_session_id set).
type WorkerSessionRow struct {
	SessionID    string
	OriginWorker bool
	Parented     bool
	// Archived mirrors session_index.archived — the retainer refuses
	// archived rows (review r2: the user's deliberate retirement
	// outranks retention; archived workers neither count toward the
	// cap nor evict).
	Archived bool
	// LastActivity drives oldest-first eviction order.
	LastActivity time.Time
	// UpdatedAt drives the grace floor (never delete rows updated
	// recently — mid-lease workers).
	UpdatedAt time.Time
	// ClaimReferenced: a board task row that is not terminal (stage
	// neither done nor failed) names this session as its
	// assignee_session or implementer_session, in either identity form
	// (the raw harness id or the #1756 phrase). The retainer never
	// deletes such a session, whatever its age (design 0082 §12 Q8
	// condition 2): a worker idling on a declared event-wait past the
	// grace floor still owns its claim, and deleting its session drops
	// the session_index row the reapers key on. The row still counts
	// toward the cap.
	ClaimReferenced bool
}

// workerClaimReferencedSQL is the claim-reference predicate over
// session_index alias si, shared by the listing and the single-row
// re-verification. Cross-table read: tasks/projects are the board's
// tables in the same database. A raw-id match is workspace-agnostic (the
// conservative side: a match keeps the session); the phrase form is
// scoped to the project's target workspace (phrases are unique per
// workspace only).
const workerClaimReferencedSQL = `EXISTS (
			SELECT 1 FROM tasks t
			JOIN projects p ON p.id = t.project_id
			WHERE t.stage NOT IN ('done','failed')
			  AND (t.assignee_session = si.session_id
			       OR t.implementer_session = si.session_id
			       OR (COALESCE(si.short_id, '') <> ''
			           AND p.target_workspace_id::text = si.workspace_id
			           AND (lower(t.assignee_session) = lower(si.short_id)
			                OR lower(t.implementer_session) = lower(si.short_id)))))`

// workerSessionPredicate is the SQL worker classifier shared by the
// listing and the single-row re-verification — deliberately inline in
// both queries (not a Go constant interpolated) so the EXPLAIN-visible
// predicate and the schema stay reviewable together.
//
// Cross-table read note: session_index belongs to the proxy/session
// domain and session_origins to the workflows domain; both live in the
// same database this store's pool serves. The join is read-only.

// ListWorkerSessions returns the workspace's LIVE worker-signaled
// sessions (#1966 retention projection) — origin-class workers and
// parented subagents, oldest-activity first. Death-marked and ARCHIVED
// rows are excluded: archived workers are the user's deliberate
// retirement (review r2) and neither count toward the cap nor evict.
func (s *Store) ListWorkerSessions(ctx context.Context, workspaceID string) ([]WorkerSessionRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT si.session_id,
		       COALESCE(so.origin, '') = 'worker' AS origin_worker,
		       COALESCE(si.parent_session_id, '') <> '' AS parented,
		       si.archived,
		       COALESCE(si.last_message_at, si.created_at) AS last_activity,
		       si.updated_at,
		       `+workerClaimReferencedSQL+` AS claim_referenced
		FROM session_index si
		LEFT JOIN session_origins so
		       ON so.session_id = si.session_id AND so.workspace_id::text = si.workspace_id
		WHERE si.workspace_id = $1
		  AND si.deleted_at IS NULL
		  AND si.archived = false
		  AND (COALESCE(so.origin, '') = 'worker' OR COALESCE(si.parent_session_id, '') <> '')
		ORDER BY COALESCE(si.last_message_at, si.created_at) ASC
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WorkerSessionRow
	for rows.Next() {
		var r WorkerSessionRow
		if err := rows.Scan(&r.SessionID, &r.OriginWorker, &r.Parented, &r.Archived, &r.LastActivity, &r.UpdatedAt, &r.ClaimReferenced); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// IsWorkerSession is the deleter's independent verification leg (#1966
// ruling: "the classifier must be proven before the deleter trusts
// it"): a fresh single-row read of the same predicate, taken
// immediately before a hard delete, so a classification that flipped
// or vanished between the listing and the delete refuses the eviction.
// Archived rows refuse alongside the dead — the archived shield and
// the re-verification leg agree. A session a live claim row references
// refuses too (design 0082 §12 Q8 condition 2): a claim minted between
// the listing and the delete still shields its session.
func (s *Store) IsWorkerSession(ctx context.Context, workspaceID, sessionID string) (bool, error) {
	var isWorker bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM session_index si
			LEFT JOIN session_origins so
			       ON so.session_id = si.session_id AND so.workspace_id::text = si.workspace_id
			WHERE si.workspace_id = $1
			  AND si.session_id = $2
			  AND si.deleted_at IS NULL
			  AND si.archived = false
			  AND (COALESCE(so.origin, '') = 'worker' OR COALESCE(si.parent_session_id, '') <> '')
			  AND NOT `+workerClaimReferencedSQL+`
		)
	`, workspaceID, sessionID).Scan(&isWorker)
	return isWorker, err
}

// RoutineSessionRow is one candidate of the preserved-routine retention
// projection (root-cause S8 / inventory-A G2): a routine fire's session
// that SURVIVED its fire (origin='routine', kind='session' — the
// #1901 preserved fate). Carries the raw signals so the retainer can
// re-apply the predicate itself (the #1966 misclassification guard).
type RoutineSessionRow struct {
	SessionID string
	// OriginRoutine: the mark reads origin='routine' AND kind='session'.
	OriginRoutine bool
	// Parented: a parent link — a child is never a routine's own
	// session (the children ride the worker retention); refused.
	Parented bool
	Archived bool
	// TriggerID is the mark's trigger (nil when the trigger was deleted
	// — ON DELETE SET NULL). Informational: the cap is per workspace.
	TriggerID *string
	// LastActivity drives oldest-first eviction order.
	LastActivity time.Time
	// UpdatedAt drives the grace floor.
	UpdatedAt time.Time
}

// routineSessionPredicate is the ONE SQL definition of "a preserved
// routine session" the listing, the re-verification and the quota count
// share (the display matches the enforcement).
const routineSessionPredicate = `si.deleted_at IS NULL
		  AND si.archived = false
		  AND so.origin = 'routine'
		  AND so.kind = 'session'
		  AND COALESCE(si.parent_session_id, '') = ''`

// ListRoutineSessions returns the workspace's LIVE preserved routine
// sessions, oldest activity first (S8 retention projection). Archived
// rows are excluded (the user's deliberate retirement — the #1966 r2
// rule the worker retention follows).
func (s *Store) ListRoutineSessions(ctx context.Context, workspaceID string) ([]RoutineSessionRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT si.session_id,
		       (so.origin = 'routine' AND so.kind = 'session') AS origin_routine,
		       COALESCE(si.parent_session_id, '') <> '' AS parented,
		       si.archived,
		       so.trigger_id::text,
		       COALESCE(si.last_message_at, si.created_at) AS last_activity,
		       si.updated_at
		FROM session_index si
		JOIN session_origins so
		       ON so.session_id = si.session_id AND so.workspace_id::text = si.workspace_id
		WHERE si.workspace_id = $1
		  AND `+routineSessionPredicate+`
		ORDER BY COALESCE(si.last_message_at, si.created_at) ASC, si.session_id ASC
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RoutineSessionRow
	for rows.Next() {
		var r RoutineSessionRow
		if err := rows.Scan(&r.SessionID, &r.OriginRoutine, &r.Parented, &r.Archived, &r.TriggerID, &r.LastActivity, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// IsRoutineSession is the routine retainer's independent verification
// leg: a fresh single-row read of the same predicate, taken immediately
// before the hard delete (a mark that flipped or vanished, an archive,
// or a parent link refuses the eviction).
func (s *Store) IsRoutineSession(ctx context.Context, workspaceID, sessionID string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM session_index si
			JOIN session_origins so
			       ON so.session_id = si.session_id AND so.workspace_id::text = si.workspace_id
			WHERE si.workspace_id = $1
			  AND si.session_id = $2
			  AND `+routineSessionPredicate+`
		)
	`, workspaceID, sessionID).Scan(&ok)
	return ok, err
}

// ListRoutineSessionWorkspaces returns every workspace holding at least
// one preserved routine session — the routine retention sweep's
// population (routines run in workspaces with no board claim, so the
// worker sweep's claim-active listing would miss them).
func (s *Store) ListRoutineSessionWorkspaces(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT si.workspace_id
		FROM session_index si
		JOIN session_origins so
		       ON so.session_id = si.session_id AND so.workspace_id::text = si.workspace_id
		WHERE `+routineSessionPredicate+`
		ORDER BY si.workspace_id
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var ws string
		if err := rows.Scan(&ws); err != nil {
			return nil, err
		}
		out = append(out, ws)
	}
	return out, rows.Err()
}

// SessionClassCounts is the quota surface's per-class census (S8,
// criterion 3: the strip shows each cap's count). Each count uses the
// SAME predicate as the cap that bounds it.
type SessionClassCounts struct {
	// RetainedWorkers: the #1966 worker-retention projection
	// (ListWorkerSessions' predicate) — bounded by WorkerSessionCap.
	RetainedWorkers int
	// PreservedRoutines: the routine-retention projection
	// (ListRoutineSessions' predicate) — bounded by RoutineSessionCap.
	PreservedRoutines int
}

// CountSessionClasses returns the workspace's per-class session counts
// for the quota surface.
func (s *Store) CountSessionClasses(ctx context.Context, workspaceID string) (SessionClassCounts, error) {
	var c SessionClassCounts
	err := s.pool.QueryRow(ctx, `
		SELECT
		  count(*) FILTER (WHERE si.archived = false
		                     AND (COALESCE(so.origin, '') = 'worker' OR COALESCE(si.parent_session_id, '') <> '')),
		  count(*) FILTER (WHERE COALESCE(so.origin, '') = 'routine' AND COALESCE(so.kind, '') = 'session'
		                     AND si.archived = false AND COALESCE(si.parent_session_id, '') = '')
		FROM session_index si
		LEFT JOIN session_origins so
		       ON so.session_id = si.session_id AND so.workspace_id::text = si.workspace_id
		WHERE si.workspace_id = $1
		  AND si.deleted_at IS NULL
	`, workspaceID).Scan(&c.RetainedWorkers, &c.PreservedRoutines)
	return c, err
}

// ListCarrierOriginMarks returns the workspace's CARRIER-class origin
// marks (#1901 item a): the session ids the platform itself deleted
// (kind='carrier') — the ONLY class the reap bypass admits. Preserved
// sessions' marks (kind='session') are invisible here BY CONTRACT, so
// the blanket-bypass defect (a harness store reset reaping a preserved
// session's history row) is unreachable through this seam. A pre-000046
// row backfilled to the DEFAULT 'session' also reads unmarked — the
// fail-safe direction.
func (s *Store) ListCarrierOriginMarks(ctx context.Context, workspaceID string) (map[string]bool, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT session_id FROM session_origins
		WHERE workspace_id = $1 AND kind = 'carrier'
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	marks := make(map[string]bool)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		marks[id] = true
	}
	return marks, rows.Err()
}

// DeleteSessionOrigin removes a session's origin row (#1882): the
// ephemeral carrier's mark is written before the delete effects run
// and cleaned after — origin rows must not accumulate per fire. Also
// the honest end-state for any deleted session's mark.
func (s *Store) DeleteSessionOrigin(ctx context.Context, sessionID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM session_origins WHERE session_id = $1`, sessionID)
	return err
}
