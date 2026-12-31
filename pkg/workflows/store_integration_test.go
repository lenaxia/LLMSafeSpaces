// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Integration tests for the workflows store. Skips gracefully when
// TEST_DATABASE_URL is unreachable, so it's safe to run in normal CI
// (the test compiles — catching SQL drift — but skips without a live PG).
// Set TEST_DATABASE_URL to a real PG to run the full suite.

package workflows

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// StoreIntegrationSuite exercises the workflows store against a real PostgreSQL.
// Gated by the "integration" build tag; skipped when TEST_DATABASE_URL is unreachable.
type StoreIntegrationSuite struct {
	suite.Suite
	pool  *pgxpool.Pool
	store *Store
}

func TestStoreIntegrationSuite(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres:testpass@localhost:5433/llmsafespaces_test?sslmode=disable"
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	suite.Run(t, &StoreIntegrationSuite{pool: pool, store: NewStore(pool)})
}

func (s *StoreIntegrationSuite) SetupTest() {
	ctx := context.Background()
	_, err := s.pool.Exec(ctx, `
		TRUNCATE TABLE session_origins, trigger_fires, workflow_node_runs, workflow_runs, webhook_deliveries, webhooks, triggers, workflows
		CASCADE
	`)
	s.Require().NoError(err)
	// Ensure a test user exists (workspaces.user_id FKs to users.id).
	// Schema (migration 000001): id, username, email, password_hash, active,
	// role, created_at, updated_at, plan_id, status, email_verified.
	_, err = s.pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ('test-user', 'test-user', 'test@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING
	`)
	s.Require().NoError(err)
}

// assertJSONEqual compares two JSON byte slices structurally (PG re-serializes
// jsonb with whitespace differences, so byte-equality fails round-trips).
func assertJSONEqual(t *testing.T, expected string, actual json.RawMessage) {
	t.Helper()
	var exp, got any
	require.NoError(t, json.Unmarshal([]byte(expected), &exp))
	require.NoError(t, json.Unmarshal(actual, &got))
	assert.Equal(t, exp, got)
}

func (s *StoreIntegrationSuite) newWorkspaceID() string {
	// Schema (migration 000001): id, name, user_id, namespace, runtime,
	// security_level, storage_size, created_at, updated_at, deleted_at,
	// image_tag, agent_version, default_model, org_id. No 'image' or 'phase'
	// column (those are on the K8s CRD, not the DB row). user_id FKs to users.id.
	id := uuid.New().String()
	_, err := s.pool.Exec(context.Background(),
		`INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		 VALUES ($1, 'test-user', 'test-ws', 'default', now(), now())
		 ON CONFLICT (id) DO NOTHING`, id)
	s.Require().NoError(err)
	return id
}

// --- Workspace existence (the parent-id contract primitive) ----------------

func (s *StoreIntegrationSuite) TestWorkspaceExistsByID() {
	ctx := context.Background()
	id := s.newWorkspaceID()

	exists, err := s.store.WorkspaceExistsByID(ctx, id)
	s.Require().NoError(err)
	s.True(exists, "a seeded workspace row must exist (unscoped — the FK's semantics)")

	exists, err = s.store.WorkspaceExistsByID(ctx, uuid.New().String())
	s.Require().NoError(err)
	s.False(exists, "a random id must not exist")

	// Soft-deleted rows still exist to the FK — pin the deliberate
	// unscoped semantics (a future AND deleted_at IS NULL refactor would
	// 400 targets the FK accepts; nothing else would catch it).
	softID := s.newWorkspaceID()
	_, err = s.pool.Exec(ctx, "UPDATE workspaces SET deleted_at = now() WHERE id = $1", softID)
	s.Require().NoError(err)
	exists, err = s.store.WorkspaceExistsByID(ctx, softID)
	s.Require().NoError(err)
	s.True(exists, "a soft-deleted row still exists to the FK (the primitive matches FK semantics, not lifecycle)")
}

// --- Workflow CRUD ---------------------------------------------------------

func (s *StoreIntegrationSuite) TestWorkflowCRUD() {
	ctx := context.Background()
	id := uuid.New().String()
	now := time.Now()

	created := &WorkflowRow{
		ID: id, OwnerType: "user", OwnerID: "u1",
		Name: "my-workflow", Slug: "my-workflow",
		Description: "test wf", SpecYAML: "name: test\n",
		SpecJSON:  json.RawMessage(`{"name":"test"}`),
		Status:    "draft",
		CreatedAt: now, UpdatedAt: now,
	}
	require.NoError(s.T(), s.store.CreateWorkflow(ctx, created))

	got, err := s.store.GetWorkflow(ctx, "user", "u1", id)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "my-workflow", got.Name)
	assert.Equal(s.T(), "test wf", got.Description)
	// Compare JSON structurally — PG re-serializes jsonb with a space after ':'.
	assertJSONEqual(s.T(), `{"name":"test"}`, got.SpecJSON)
	assert.Equal(s.T(), "draft", got.Status)
	// OnMissingWorkspace was not set (zero value "") — COALESCE(NULLIF(...))
	// must apply the DB default 'abort'.
	assert.Equal(s.T(), "abort", got.OnMissingWorkspace, "empty OnMissingWorkspace must default to 'abort'")

	// Partial update: only status changes. All other fields nil → preserved.
	statusActive := "active"
	updated, err := s.store.UpdateWorkflow(ctx, "user", "u1", id, &WorkflowUpdate{Status: &statusActive})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "active", updated.Status)
	assert.Equal(s.T(), "my-workflow", updated.Name, "name should be preserved (nil in update)")
	assert.Equal(s.T(), "test wf", updated.Description, "description should be preserved (nil in update)")

	// Partial update: set description to empty string (clear it).
	emptyDesc := ""
	updated2, err := s.store.UpdateWorkflow(ctx, "user", "u1", id, &WorkflowUpdate{Description: &emptyDesc})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "", updated2.Description, "description should be cleared")
	assert.Equal(s.T(), "active", updated2.Status, "status preserved")

	// List.
	list, err := s.store.ListWorkflows(ctx, "user", "u1")
	require.NoError(s.T(), err)
	assert.Len(s.T(), list, 1)

	// Cross-scope isolation: org cannot read user workflow.
	_, err = s.store.GetWorkflow(ctx, "org", "o1", id)
	assert.ErrorIs(s.T(), err, ErrNotFound)

	// Count.
	n, err := s.store.CountWorkflowsByOwner(ctx, "user", "u1")
	require.NoError(s.T(), err)
	assert.Equal(s.T(), 1, n)

	// Delete.
	require.NoError(s.T(), s.store.DeleteWorkflow(ctx, "user", "u1", id))
	_, err = s.store.GetWorkflow(ctx, "user", "u1", id)
	assert.ErrorIs(s.T(), err, ErrNotFound)

	// Delete again → ErrNotFound.
	err = s.store.DeleteWorkflow(ctx, "user", "u1", id)
	assert.ErrorIs(s.T(), err, ErrNotFound)
}

// --- Trigger CRUD ----------------------------------------------------------

func (s *StoreIntegrationSuite) TestTriggerCRUD() {
	ctx := context.Background()
	id := uuid.New().String()
	now := time.Now()

	created := &TriggerRow{
		ID: id, OwnerType: "user", OwnerID: "u1",
		Name: "nightly-backup", Enabled: true,
		SourceType:       "cron",
		SourceConfig:     json.RawMessage(`{"expr":"0 2 * * *","tz":"UTC"}`),
		WorkflowID:       nil,
		AutoDisableAfter: 10,
		NextFireAt:       &now,
		CreatedAt:        now, UpdatedAt: now,
	}
	require.NoError(s.T(), s.store.CreateTrigger(ctx, created))

	got, err := s.store.GetTrigger(ctx, "user", "u1", id)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "nightly-backup", got.Name)
	assert.Equal(s.T(), "cron", got.SourceType)
	assert.True(s.T(), got.Enabled)
	assert.Equal(s.T(), 10, got.AutoDisableAfter)
	// MemoryMode/CaptureMode/PreserveSession were not set (zero value "") —
	// COALESCE(NULLIF(...)) must apply the DB defaults.
	assert.Equal(s.T(), "none", got.MemoryMode, "empty MemoryMode must default to 'none'")
	assert.Equal(s.T(), "errors_only", got.CaptureMode, "empty CaptureMode must default to 'errors_only'")
	assert.Equal(s.T(), "never", got.PreserveSession, "empty PreserveSession must default to 'never'")
	assert.Equal(s.T(), 1, got.MemoryMaxRuns, "zero MemoryMaxRuns must default to 1")

	// Update enabled + auto_disable_after via pointer fields (nil = preserve).
	enabledFalse := false
	autoDisable5 := 5
	updated, err := s.store.UpdateTrigger(ctx, "user", "u1", id, &TriggerUpdate{
		Enabled:          &enabledFalse,
		AutoDisableAfter: &autoDisable5,
	})
	require.NoError(s.T(), err)
	assert.False(s.T(), updated.Enabled)
	assert.Equal(s.T(), 5, updated.AutoDisableAfter)

	// source_type is NOT mutable — verify it stayed 'cron'.
	assert.Equal(s.T(), "cron", updated.SourceType)

	// Partial update preserving auto_disable_after (nil pointer): must NOT
	// trigger the CHECK(>=1) violation that the int-0 path would have.
	descNew := "updated description"
	updated2, err := s.store.UpdateTrigger(ctx, "user", "u1", id, &TriggerUpdate{Description: &descNew})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "updated description", updated2.Description)
	assert.Equal(s.T(), 5, updated2.AutoDisableAfter, "auto_disable_after preserved (nil pointer)")
}

// TestTriggerInputMappingRoundtrip pins the 0059 columns: create/read
// with input + input_from, the DB default 'envelope' on unset input_from,
// and the update keep-vs-replace discrimination (absent key keeps the
// stored document; an explicit JSON null replaces it with jsonb null —
// "no static input").
func (s *StoreIntegrationSuite) TestTriggerInputMappingRoundtrip() {
	ctx := context.Background()
	id := uuid.New().String()
	wfID := uuid.New().String()
	now := time.Now()

	require.NoError(s.T(), s.store.CreateWorkflow(ctx, &WorkflowRow{
		ID: wfID, OwnerType: "user", OwnerID: "u1",
		Name: "wf-input", Slug: "wf-input", SpecYAML: "name: test\n",
		SpecJSON: json.RawMessage(`{}`), Status: "draft",
		CreatedAt: now, UpdatedAt: now,
	}))
	wfPtr := wfID

	created := &TriggerRow{
		ID: id, OwnerType: "user", OwnerID: "u1",
		Name: "mapped-trigger", Enabled: true,
		SourceType: "cron", SourceConfig: json.RawMessage(`{"expr":"0 2 * * *","tz":"UTC"}`),
		WorkflowID: &wfPtr, AutoDisableAfter: 10,
		InputFrom: "mapped", Input: json.RawMessage(`{"topic":"nightly","n":1}`),
		CreatedAt: now, UpdatedAt: now,
	}
	require.NoError(s.T(), s.store.CreateTrigger(ctx, created))

	got, err := s.store.GetTrigger(ctx, "user", "u1", id)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "mapped", got.InputFrom)
	assertJSONEqual(s.T(), `{"topic":"nightly","n":1}`, got.Input)

	// Absent input key in the update keeps the stored document;
	// input_from nil keeps the stored mode.
	renamed := "renamed"
	updated, err := s.store.UpdateTrigger(ctx, "user", "u1", id, &TriggerUpdate{Name: &renamed})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "mapped", updated.InputFrom, "nil InputFrom keeps the stored mode")
	assertJSONEqual(s.T(), `{"topic":"nightly","n":1}`, updated.Input)

	// Explicit JSON null replaces the column with jsonb null — which
	// reads back as the JSON null literal ("no static input").
	updated, err = s.store.UpdateTrigger(ctx, "user", "u1", id, &TriggerUpdate{Input: json.RawMessage(`null`)})
	require.NoError(s.T(), err)
	if assert.NotNil(s.T(), updated.Input, "jsonb null reads back as the JSON literal, not SQL NULL indistinguishable-from-absent at the API") {
		assert.JSONEq(s.T(), "null", string(updated.Input))
	}

	// Replace with a real document + switch the mode.
	body := "body"
	updated, err = s.store.UpdateTrigger(ctx, "user", "u1", id, &TriggerUpdate{
		InputFrom: &body, Input: json.RawMessage(`{"topic":"replaced"}`),
	})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "body", updated.InputFrom)
	assertJSONEqual(s.T(), `{"topic":"replaced"}`, updated.Input)

	// The DB default: a row written without input_from reads as envelope.
	defaultID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: defaultID, OwnerType: "user", OwnerID: "u1",
		Name: "legacy-trigger", Enabled: true,
		SourceType: "cron", SourceConfig: json.RawMessage(`{"expr":"0 2 * * *"}`),
		WorkflowID: &wfPtr, AutoDisableAfter: 10, CreatedAt: now, UpdatedAt: now,
	}))
	legacy, err := s.store.GetTrigger(ctx, "user", "u1", defaultID)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "envelope", legacy.InputFrom, "unset input_from must default to envelope (migration 000031 backfill)")
	assert.Nil(s.T(), legacy.Input)

	// The CHECK constraint rejects out-of-set modes.
	_, err = s.store.pool.Exec(ctx, `UPDATE triggers SET input_from = 'template' WHERE id = $1`, id)
	require.Error(s.T(), err, "triggers_input_from_check must reject unknown modes")
}

// TestTriggerScriptGateRoundtrip pins the #1812 columns: create/read
// with script_language + script_handler, the DB defaults (” = no
// script) on legacy rows, and the update keep-vs-replace-vs-clear
// discrimination (nil pointer keeps; non-nil replaces; empty strings
// clear back to the no-script state).
func (s *StoreIntegrationSuite) TestTriggerScriptGateRoundtrip() {
	ctx := context.Background()
	id := uuid.New().String()
	now := time.Now()

	created := &TriggerRow{
		ID: id, OwnerType: "user", OwnerID: "u1",
		Name: "gated-routine", Enabled: true,
		SourceType: "cron", SourceConfig: json.RawMessage(`{"expr":"0 2 * * *","tz":"UTC"}`),
		ScriptLanguage:   "python",
		ScriptHandler:    "def handler(input):\n    return {\"proceed\": True, \"vars\": {}}\n",
		AutoDisableAfter: 10, CreatedAt: now, UpdatedAt: now,
	}
	require.NoError(s.T(), s.store.CreateTrigger(ctx, created))

	got, err := s.store.GetTrigger(ctx, "user", "u1", id)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "python", got.ScriptLanguage)
	assert.Equal(s.T(), created.ScriptHandler, got.ScriptHandler)

	// Nil pointers keep the stored script.
	renamed := "renamed"
	updated, err := s.store.UpdateTrigger(ctx, "user", "u1", id, &TriggerUpdate{Name: &renamed})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "python", updated.ScriptLanguage, "nil Script keeps the stored language")
	assert.Equal(s.T(), created.ScriptHandler, updated.ScriptHandler)

	// Replace.
	repl := TriggerScript{Language: "node", Handler: "exports.handler = (input) => ({proceed: true, vars: {}});"}
	updated, err = s.store.UpdateTrigger(ctx, "user", "u1", id, &TriggerUpdate{Script: &repl})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "node", updated.ScriptLanguage)
	assert.Equal(s.T(), repl.Handler, updated.ScriptHandler)

	// Clear (empty strings = the no-script state).
	clear := TriggerScript{}
	updated, err = s.store.UpdateTrigger(ctx, "user", "u1", id, &TriggerUpdate{Script: &clear})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "", updated.ScriptLanguage)
	assert.Equal(s.T(), "", updated.ScriptHandler)

	// Legacy rows written without the columns read as no-script.
	legacyID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: legacyID, OwnerType: "user", OwnerID: "u1",
		Name: "legacy-prompt-only", Enabled: true,
		SourceType: "cron", SourceConfig: json.RawMessage(`{"expr":"0 3 * * *"}`),
		AutoDisableAfter: 10, CreatedAt: now, UpdatedAt: now,
	}))
	legacy, err := s.store.GetTrigger(ctx, "user", "u1", legacyID)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "", legacy.ScriptLanguage)
	assert.Equal(s.T(), "", legacy.ScriptHandler)
}

// TestUpdateTriggerFireAction pins the #1812 gate-audit column write:
// action_result on a routine fire row is updatable independently of
// result/status (the gate outcome lands before the agent leg).
func (s *StoreIntegrationSuite) TestUpdateTriggerFireAction() {
	ctx := context.Background()
	triggerID := uuid.New().String()
	fireID := uuid.New().String()
	now := time.Now()

	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: triggerID, OwnerType: "user", OwnerID: "u1",
		Name: "gate-audit", Enabled: true,
		SourceType: "cron", SourceConfig: json.RawMessage(`{"expr":"0 2 * * *"}`),
		AutoDisableAfter: 10, CreatedAt: now, UpdatedAt: now,
	}))
	require.NoError(s.T(), s.store.CreateTriggerFire(ctx, &TriggerFireRow{
		ID: fireID, TriggerID: triggerID, SourceType: "cron",
		ActionType: "routine", Status: "fired", FiredAt: now,
	}))

	require.NoError(s.T(), s.store.UpdateTriggerFireAction(ctx, fireID,
		json.RawMessage(`{"gate":{"proceed":true,"vars":{"topic":"nightly"}}}`)))
	require.NoError(s.T(), s.store.UpdateTriggerFireResult(ctx, fireID, nil, "delivered"))

	fires, err := s.store.ListTriggerFires(ctx, triggerID, 10, 0)
	require.NoError(s.T(), err)
	require.Len(s.T(), fires, 1)
	assert.JSONEq(s.T(), `{"gate":{"proceed":true,"vars":{"topic":"nightly"}}}`, string(fires[0].ActionResult))
	assert.Equal(s.T(), "delivered", fires[0].Status)
}

// --- Webhook ---------------------------------------------------------------

func (s *StoreIntegrationSuite) TestWebhookCreateAndGet() {
	ctx := context.Background()
	triggerID := uuid.New().String()
	now := time.Now()

	// Create the trigger first (webhooks FK to it).
	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: triggerID, OwnerType: "user", OwnerID: "u1",
		Name: "github-hook", Enabled: true,
		SourceType: "webhook", SourceConfig: json.RawMessage(`{}`),
		WorkflowID:       nil,
		AutoDisableAfter: 10, CreatedAt: now, UpdatedAt: now,
	}))

	hookID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateWebhook(ctx, &WebhookRow{
		ID: hookID, TriggerID: triggerID,
		SecretCipher: []byte("encrypted-secret-blob"), KeyVersion: 1,
		AllowedIPs:      []string{"192.168.1.0/24", "10.0.0.0/8"},
		IdempotencyMode: "header", IdempotencyHeader: "X-GitHub-Delivery",
		CreatedAt: now,
	}))

	// Get by trigger ID.
	got, err := s.store.GetWebhookByTriggerID(ctx, triggerID)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), hookID, got.ID)
	assert.Equal(s.T(), []byte("encrypted-secret-blob"), got.SecretCipher)
	assert.Equal(s.T(), []string{"192.168.1.0/24", "10.0.0.0/8"}, []string(got.AllowedIPs))

	// Not found: an unknown trigger id resolves nothing (the public path
	// POST /hooks/:webhookId carries the TRIGGER id).
	_, err = s.store.GetWebhookByTriggerID(ctx, uuid.New().String())
	assert.ErrorIs(s.T(), err, ErrNotFound)
}

// --- Webhook delivery dedup ------------------------------------------------

func (s *StoreIntegrationSuite) TestWebhookDeliveryDedup() {
	ctx := context.Background()
	now := time.Now()

	// webhooks FK requires a parent trigger; webhook_deliveries FK requires a parent webhook.
	triggerID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: triggerID, OwnerType: "user", OwnerID: "u1",
		Name: "wh-for-dedup", Enabled: true, SourceType: "webhook",
		SourceConfig: json.RawMessage(`{}`), WorkflowID: nil, AutoDisableAfter: 10,
		CreatedAt: now, UpdatedAt: now,
	}))
	hookID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateWebhook(ctx, &WebhookRow{
		ID: hookID, TriggerID: triggerID,
		SecretCipher: []byte("x"), KeyVersion: 1,
		IdempotencyMode: "header", IdempotencyHeader: "X-Request-ID",
		CreatedAt: now,
	}))

	// First delivery succeeds.
	err := s.store.RecordWebhookDelivery(ctx, hookID, "delivery-1")
	require.NoError(s.T(), err)

	// Second delivery with same dedup key → ErrDedupConflict.
	err = s.store.RecordWebhookDelivery(ctx, hookID, "delivery-1")
	assert.ErrorIs(s.T(), err, ErrDedupConflict)

	// Different dedup key succeeds.
	err = s.store.RecordWebhookDelivery(ctx, hookID, "delivery-2")
	require.NoError(s.T(), err)
}

// --- Workflow run single-in-flight -----------------------------------------

func (s *StoreIntegrationSuite) TestWorkflowRunSingleInFlight() {
	ctx := context.Background()
	wfID := uuid.New().String()
	wsID := s.newWorkspaceID()
	now := time.Now()

	// Create the workflow first (runs FK to it).
	require.NoError(s.T(), s.store.CreateWorkflow(ctx, &WorkflowRow{
		ID: wfID, OwnerType: "user", OwnerID: "u1",
		Name: "wf", Slug: "wf", SpecYAML: "x", SpecJSON: json.RawMessage(`{}`),
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}))

	// First queued run succeeds.
	run1 := &WorkflowRunRow{
		ID: uuid.New().String(), WorkflowID: wfID, WorkspaceID: wsID,
		SpecSnapshot: json.RawMessage(`{}`), Status: "queued",
		CreatedAt: now, UpdatedAt: now,
	}
	require.NoError(s.T(), s.store.CreateWorkflowRun(ctx, run1))

	// Second queued run for same workflow → ErrConcurrentRun (partial unique index).
	run2 := &WorkflowRunRow{
		ID: uuid.New().String(), WorkflowID: wfID, WorkspaceID: wsID,
		SpecSnapshot: json.RawMessage(`{}`), Status: "queued",
		CreatedAt: now, UpdatedAt: now,
	}
	err := s.store.CreateWorkflowRun(ctx, run2)
	assert.ErrorIs(s.T(), err, ErrConcurrentRun)

	// After run1 reaches terminal state, a new run succeeds.
	require.NoError(s.T(), s.store.UpdateWorkflowRunStatus(ctx, run1.ID, "succeeded", nil, nil, json.RawMessage(`{"result":"done"}`)))

	// HasInFlightRun should now be false.
	inFlight, err := s.store.HasInFlightRun(ctx, wfID)
	require.NoError(s.T(), err)
	assert.False(s.T(), inFlight)

	run3 := &WorkflowRunRow{
		ID: uuid.New().String(), WorkflowID: wfID, WorkspaceID: wsID,
		SpecSnapshot: json.RawMessage(`{}`), Status: "queued",
		CreatedAt: now, UpdatedAt: now,
	}
	require.NoError(s.T(), s.store.CreateWorkflowRun(ctx, run3))
}

// --- ClaimQueuedRuns (FOR UPDATE SKIP LOCKED) ------------------------------

func (s *StoreIntegrationSuite) TestClaimQueuedRuns() {
	ctx := context.Background()
	wsID := s.newWorkspaceID()
	now := time.Now()

	for i := 0; i < 3; i++ {
		wfID := uuid.New().String()
		require.NoError(s.T(), s.store.CreateWorkflow(ctx, &WorkflowRow{
			ID: wfID, OwnerType: "user", OwnerID: "u1",
			Name: "wf-" + wfID[:8], Slug: "wf-" + wfID[:8],
			SpecYAML: "x", SpecJSON: json.RawMessage(`{}`), Status: "active",
			CreatedAt: now, UpdatedAt: now,
		}))
		require.NoError(s.T(), s.store.CreateWorkflowRun(ctx, &WorkflowRunRow{
			ID: uuid.New().String(), WorkflowID: wfID, WorkspaceID: wsID,
			SpecSnapshot: json.RawMessage(`{}`), Status: "queued",
			CreatedAt: now.Add(time.Duration(i) * time.Second), UpdatedAt: now,
		}))
	}

	// Claim 2 — should get the 2 oldest.
	claimed, err := s.store.ClaimQueuedRuns(ctx, 2)
	require.NoError(s.T(), err)
	assert.Len(s.T(), claimed, 2)
	for _, r := range claimed {
		assert.Equal(s.T(), "running", r.Status)
		assert.NotNil(s.T(), r.StartedAt)
	}

	// Claim 2 again — should get only the 1 remaining.
	claimed2, err := s.store.ClaimQueuedRuns(ctx, 2)
	require.NoError(s.T(), err)
	assert.Len(s.T(), claimed2, 1)

	// Third claim returns empty.
	claimed3, err := s.store.ClaimQueuedRuns(ctx, 2)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), claimed3)
}

// --- Node runs -------------------------------------------------------------

func (s *StoreIntegrationSuite) TestNodeRunCreateAndUpdate() {
	ctx := context.Background()
	wfID := uuid.New().String()
	wsID := s.newWorkspaceID()
	now := time.Now()

	require.NoError(s.T(), s.store.CreateWorkflow(ctx, &WorkflowRow{
		ID: wfID, OwnerType: "user", OwnerID: "u1",
		Name: "wf", Slug: "wf", SpecYAML: "x", SpecJSON: json.RawMessage(`{}`),
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}))
	runID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateWorkflowRun(ctx, &WorkflowRunRow{
		ID: runID, WorkflowID: wfID, WorkspaceID: wsID,
		SpecSnapshot: json.RawMessage(`{}`), Status: "queued",
		CreatedAt: now, UpdatedAt: now,
	}))

	nodeRunID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateNodeRun(ctx, &WorkflowNodeRunRow{
		ID: nodeRunID, WorkflowRunID: runID, NodeID: "start",
		NodeType: "script", Status: "running", Attempt: 0,
		Input: json.RawMessage(`{"x":1}`), StartedAt: now,
	}))

	// Update to succeeded with output.
	err := s.store.UpdateNodeRunStatus(ctx, nodeRunID, "succeeded",
		json.RawMessage(`{"y":2}`), nil, nil, nil)
	require.NoError(s.T(), err)

	// List and verify.
	nodes, err := s.store.ListNodeRuns(ctx, runID)
	require.NoError(s.T(), err)
	require.Len(s.T(), nodes, 1)
	assert.Equal(s.T(), "succeeded", nodes[0].Status)
	assertJSONEqual(s.T(), `{"y":2}`, nodes[0].Output)
	assert.NotNil(s.T(), nodes[0].FinishedAt)
}

// --- Circuit breaker helpers -----------------------------------------------

func (s *StoreIntegrationSuite) TestTriggerCircuitBreaker() {
	ctx := context.Background()
	triggerID := uuid.New().String()
	now := time.Now()

	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: triggerID, OwnerType: "user", OwnerID: "u1",
		Name: "cron-trigger", Enabled: true, SourceType: "cron",
		SourceConfig: json.RawMessage(`{}`), WorkflowID: nil, AutoDisableAfter: 3,
		CreatedAt: now, UpdatedAt: now,
	}))

	// Simulate 3 failures.
	for i := 0; i < 3; i++ {
		n, err := s.store.IncrementTriggerFailures(ctx, triggerID)
		require.NoError(s.T(), err)
		assert.Equal(s.T(), i+1, n)
	}

	// Verify consecutive_failures.
	got, err := s.store.GetTrigger(ctx, "user", "u1", triggerID)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), 3, got.ConsecutiveFailures)

	// Disable (circuit breaker trips).
	require.NoError(s.T(), s.store.DisableTrigger(ctx, triggerID))

	// Reset on success.
	require.NoError(s.T(), s.store.ResetTriggerFailures(ctx, triggerID))
	got, err = s.store.GetTrigger(ctx, "user", "u1", triggerID)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), 0, got.ConsecutiveFailures)
}

// TestUpdateTrigger_ReEnableResetsFailures verifies that re-enabling a
// disabled trigger resets consecutive_failures to 0. Without this, a trigger
// disabled at 15 failures would immediately re-disable on the first failed
// fire after re-enable (15 >= auto_disable_after). The CASE clause in
// UpdateTrigger detects enabled=false→true and resets.
func (s *StoreIntegrationSuite) TestUpdateTrigger_ReEnableResetsFailures() {
	ctx := context.Background()
	triggerID := uuid.New().String()
	now := time.Now()

	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: triggerID, OwnerType: "user", OwnerID: "u1",
		Name: "disabled-trigger", Enabled: true, SourceType: "cron",
		SourceConfig: json.RawMessage(`{}`), WorkflowID: nil, AutoDisableAfter: 10,
		CreatedAt: now, UpdatedAt: now,
	}))

	// Accumulate failures and disable.
	for i := 0; i < 15; i++ {
		_, err := s.store.IncrementTriggerFailures(ctx, triggerID)
		require.NoError(s.T(), err)
	}
	require.NoError(s.T(), s.store.DisableTrigger(ctx, triggerID))

	got, err := s.store.GetTrigger(ctx, "user", "u1", triggerID)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), 15, got.ConsecutiveFailures)
	assert.False(s.T(), got.Enabled)

	// Re-enable — must reset consecutive_failures to 0.
	enabledTrue := true
	updated, err := s.store.UpdateTrigger(ctx, "user", "u1", triggerID, &TriggerUpdate{
		Enabled: &enabledTrue,
	})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), 0, updated.ConsecutiveFailures,
		"re-enabling must reset consecutive_failures")
	assert.True(s.T(), updated.Enabled)

	// Verify persisted.
	got2, err := s.store.GetTrigger(ctx, "user", "u1", triggerID)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), 0, got2.ConsecutiveFailures)
	assert.True(s.T(), got2.Enabled)
}

// TestTriggerDisabledReason_PersistsAndClearsOnReEnable pins migration
// 000078: a platform disable records its reason, the breaker records
// consecutive_failures, and re-enabling clears it.
func (s *StoreIntegrationSuite) TestTriggerDisabledReason_PersistsAndClearsOnReEnable() {
	ctx := context.Background()
	triggerID := uuid.New().String()
	now := time.Now()
	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: triggerID, OwnerType: "user", OwnerID: "u1",
		Name: "reason-trigger", Enabled: true, SourceType: "cron",
		SourceConfig: json.RawMessage(`{}`), AutoDisableAfter: 10,
		CreatedAt: now, UpdatedAt: now,
	}))
	got, err := s.store.GetTrigger(ctx, "user", "u1", triggerID)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "", got.DisabledReason)

	require.NoError(s.T(), s.store.DisableTriggerWithReason(ctx, triggerID, DisabledReasonDestinationNotFound))
	got, err = s.store.GetTriggerByID(ctx, triggerID)
	require.NoError(s.T(), err)
	assert.False(s.T(), got.Enabled)
	assert.Equal(s.T(), DisabledReasonDestinationNotFound, got.DisabledReason)

	enabledTrue := true
	updated, err := s.store.UpdateTrigger(ctx, "user", "u1", triggerID, &TriggerUpdate{Enabled: &enabledTrue})
	require.NoError(s.T(), err)
	assert.True(s.T(), updated.Enabled)
	assert.Equal(s.T(), "", updated.DisabledReason, "re-enabling must clear disabled_reason")

	require.NoError(s.T(), s.store.DisableTrigger(ctx, triggerID))
	got, err = s.store.GetTrigger(ctx, "user", "u1", triggerID)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), DisabledReasonConsecutiveFailures, got.DisabledReason)
}

// TestUpdateTrigger_EnableStaysTrue_DoesNotReset verifies that updating an
// already-enabled trigger does NOT reset the failure counter. The CASE clause
// only fires on the enabled=false→true transition.
func (s *StoreIntegrationSuite) TestUpdateTrigger_EnableStaysTrue_DoesNotReset() {
	ctx := context.Background()
	triggerID := uuid.New().String()
	now := time.Now()

	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: triggerID, OwnerType: "user", OwnerID: "u1",
		Name: "active-trigger", Enabled: true, SourceType: "cron",
		SourceConfig: json.RawMessage(`{}`), WorkflowID: nil, AutoDisableAfter: 10,
		CreatedAt: now, UpdatedAt: now,
	}))

	// Accumulate some failures (but don't disable).
	for i := 0; i < 5; i++ {
		_, err := s.store.IncrementTriggerFailures(ctx, triggerID)
		require.NoError(s.T(), err)
	}

	// Update an unrelated field while enabled stays true.
	newName := "renamed"
	updated, err := s.store.UpdateTrigger(ctx, "user", "u1", triggerID, &TriggerUpdate{
		Name: &newName,
	})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), 5, updated.ConsecutiveFailures,
		"failures must NOT reset when enabled stays true")
}

// TestUpdateTrigger_DisableViaUpdate_PreservesFailures verifies that explicitly
// disabling via UpdateTrigger (Enabled=&false) does NOT reset the counter.
// The CASE clause only resets on the false->true transition, never on true->false.
func (s *StoreIntegrationSuite) TestUpdateTrigger_DisableViaUpdate_PreservesFailures() {
	ctx := context.Background()
	triggerID := uuid.New().String()
	now := time.Now()

	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: triggerID, OwnerType: "user", OwnerID: "u1",
		Name: "disable-via-update", Enabled: true, SourceType: "cron",
		SourceConfig: json.RawMessage(`{}`), WorkflowID: nil, AutoDisableAfter: 10,
		CreatedAt: now, UpdatedAt: now,
	}))

	for i := 0; i < 7; i++ {
		_, err := s.store.IncrementTriggerFailures(ctx, triggerID)
		require.NoError(s.T(), err)
	}

	disabledFalse := false
	updated, err := s.store.UpdateTrigger(ctx, "user", "u1", triggerID, &TriggerUpdate{
		Enabled: &disabledFalse,
	})
	require.NoError(s.T(), err)
	assert.False(s.T(), updated.Enabled)
	assert.Equal(s.T(), 7, updated.ConsecutiveFailures,
		"failures must NOT reset on explicit disable via UpdateTrigger")
}

// --- Due cron triggers -----------------------------------------------------

func (s *StoreIntegrationSuite) TestClaimDueCronTriggers() {
	ctx := context.Background()
	now := time.Now()
	past := now.Add(-5 * time.Minute)
	future := now.Add(1 * time.Hour)

	// Due trigger (next_fire_at in the past).
	dueID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: dueID, OwnerType: "user", OwnerID: "u1",
		Name: "due", Enabled: true, SourceType: "cron",
		SourceConfig: json.RawMessage(`{}`), WorkflowID: nil, AutoDisableAfter: 10,
		NextFireAt: &past, CreatedAt: now, UpdatedAt: now,
	}))

	// Not-due trigger (next_fire_at in the future).
	notDueID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: notDueID, OwnerType: "user", OwnerID: "u1",
		Name: "not-due", Enabled: true, SourceType: "cron",
		SourceConfig: json.RawMessage(`{}`), WorkflowID: nil, AutoDisableAfter: 10,
		NextFireAt: &future, CreatedAt: now, UpdatedAt: now,
	}))

	// Disabled trigger (even if due).
	disabledID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: disabledID, OwnerType: "user", OwnerID: "u1",
		Name: "disabled", Enabled: false, SourceType: "cron",
		SourceConfig: json.RawMessage(`{}`), WorkflowID: nil, AutoDisableAfter: 10,
		NextFireAt: &past, CreatedAt: now, UpdatedAt: now,
	}))

	claimedNextFire := now.Add(15 * time.Minute)
	due, err := s.store.ClaimDueCronTriggers(ctx, now, 10, func(t *TriggerRow) time.Time {
		return claimedNextFire
	})
	require.NoError(s.T(), err)
	require.Len(s.T(), due, 1, "only the enabled due trigger should be claimed")
	assert.Equal(s.T(), dueID, due[0].ID)

	// Claim must have advanced last_fired_at + next_fire_at atomically.
	got, err := s.store.GetTrigger(ctx, "user", "u1", dueID)
	require.NoError(s.T(), err)
	require.NotNil(s.T(), got.LastFiredAt)
	require.NotNil(s.T(), got.NextFireAt)
	assert.WithinDuration(s.T(), now, *got.LastFiredAt, time.Second,
		"last_fired_at should be ~now")
	assert.WithinDuration(s.T(), claimedNextFire, *got.NextFireAt, time.Second,
		"next_fire_at should be advanced to the claimed value")

	// Second claim should return nothing — the trigger is no longer due.
	due2, err := s.store.ClaimDueCronTriggers(ctx, now, 10, func(t *TriggerRow) time.Time {
		return claimedNextFire
	})
	require.NoError(s.T(), err)
	assert.Empty(s.T(), due2, "trigger should not be re-claimed after advance")
}

// TestClaimDueCronTriggers_SkipLocked verifies that concurrent transactions
// do not claim the same trigger row. This is the regression test for the
// 15/10 circuit-breaker overshoot: with N API replicas, each scheduler tick
// SELECTed the same due trigger and fired concurrently, inflating the failure
// counter past auto_disable_after before any replica observed the disable.
func (s *StoreIntegrationSuite) TestClaimDueCronTriggers_SkipLocked() {
	ctx := context.Background()
	now := time.Now()
	past := now.Add(-5 * time.Minute)

	triggerID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: triggerID, OwnerType: "user", OwnerID: "u1",
		Name: "concurrent", Enabled: true, SourceType: "cron",
		SourceConfig: json.RawMessage(`{}`), WorkflowID: nil, AutoDisableAfter: 10,
		NextFireAt: &past, CreatedAt: now, UpdatedAt: now,
	}))

	// Open two transactions concurrently (simulating two API replicas).
	tx1, err := s.pool.Begin(ctx)
	require.NoError(s.T(), err)
	defer func() { _ = tx1.Rollback(ctx) }()

	// tx1 claims the trigger.
	row := tx1.QueryRow(ctx, `
		SELECT `+triggerSelectColumns+`
		FROM triggers
		WHERE source_type = 'cron' AND enabled = true AND next_fire_at <= $1
		FOR UPDATE SKIP LOCKED
		LIMIT 1
	`, now)
	claimed, err := scanTriggerRow(row)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), triggerID, claimed.ID)

	// tx2 should get zero rows — the row is locked by tx1.
	tx2, err := s.pool.Begin(ctx)
	require.NoError(s.T(), err)
	defer func() { _ = tx2.Rollback(ctx) }()

	rows, err := tx2.Query(ctx, `
		SELECT id FROM triggers
		WHERE source_type = 'cron' AND enabled = true AND next_fire_at <= $1
		FOR UPDATE SKIP LOCKED
		LIMIT 1
	`, now)
	require.NoError(s.T(), err)
	count := 0
	for rows.Next() {
		count++
	}
	rows.Close()
	assert.Equal(s.T(), 0, count, "concurrent tx must not claim the locked trigger")
}

// TestClaimDueCronTriggers_ConcurrentMethodCalls verifies that two concurrent
// calls to the actual ClaimDueCronTriggers method return disjoint results.
// Unlike the SkipLocked test (which uses raw SQL to validate the FOR UPDATE
// SKIP LOCKED invariant), this test guards the implementation directly: if
// someone removed FOR UPDATE SKIP LOCKED from ClaimDueCronTriggers, this test
// would fail because both goroutines would claim all triggers.
func (s *StoreIntegrationSuite) TestClaimDueCronTriggers_ConcurrentMethodCalls() {
	ctx := context.Background()
	now := time.Now()
	past := now.Add(-5 * time.Minute)

	// Create multiple due triggers so there's contention.
	triggerIDs := make([]string, 4)
	for i := range triggerIDs {
		triggerIDs[i] = uuid.New().String()
		require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
			ID: triggerIDs[i], OwnerType: "user", OwnerID: "u1",
			Name: fmt.Sprintf("concurrent-method-%d", i), Enabled: true, SourceType: "cron",
			SourceConfig: json.RawMessage(`{}`), WorkflowID: nil, AutoDisableAfter: 10,
			NextFireAt: &past, CreatedAt: now, UpdatedAt: now,
		}))
	}

	type claimResult struct {
		ids []string
		err error
	}
	resultCh := make(chan claimResult, 2)

	// Two goroutines claiming concurrently (simulating two API replicas).
	for i := 0; i < 2; i++ {
		go func() {
			claimed, err := s.store.ClaimDueCronTriggers(ctx, now, 10, func(t *TriggerRow) time.Time {
				return now.Add(15 * time.Minute)
			})
			ids := make([]string, len(claimed))
			for j, t := range claimed {
				ids[j] = t.ID
			}
			resultCh <- claimResult{ids: ids, err: err}
		}()
	}

	results := make([]claimResult, 2)
	for i := range results {
		results[i] = <-resultCh
		require.NoError(s.T(), results[i].err)
	}

	// Every trigger must be claimed exactly once across both goroutines.
	allClaimed := append(results[0].ids, results[1].ids...)
	assert.Len(s.T(), allClaimed, 4, "all 4 triggers should be claimed across both goroutines")

	seen := make(map[string]int)
	for _, id := range allClaimed {
		seen[id]++
	}
	for id, count := range seen {
		assert.Equal(s.T(), 1, count, "trigger %s claimed %d times (must be exactly 1)", id, count)
	}
}

// --- Atomic fire-row + run-create ------------------------------------------

func (s *StoreIntegrationSuite) TestCreateWorkflowRunWithFire() {
	ctx := context.Background()
	wfID := uuid.New().String()
	wsID := s.newWorkspaceID()
	triggerID := uuid.New().String()
	now := time.Now()

	require.NoError(s.T(), s.store.CreateWorkflow(ctx, &WorkflowRow{
		ID: wfID, OwnerType: "user", OwnerID: "u1",
		Name: "wf", Slug: "wf", SpecYAML: "x", SpecJSON: json.RawMessage(`{}`),
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}))
	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: triggerID, OwnerType: "user", OwnerID: "u1",
		Name: "wh", Enabled: true, SourceType: "webhook",
		SourceConfig: json.RawMessage(`{}`), WorkflowID: strPtr(wfID), AutoDisableAfter: 10,
		CreatedAt: now, UpdatedAt: now,
	}))

	fireID := uuid.New().String()
	runID := uuid.New().String()
	err := s.store.CreateWorkflowRunWithFire(ctx,
		&TriggerFireRow{
			ID: fireID, TriggerID: triggerID, SourceType: "webhook",
			InputEnvelope: json.RawMessage(`{"body":{"x":1}}`),
			ActionType:    "run_workflow", Status: "fired", FiredAt: now,
		},
		&WorkflowRunRow{
			ID: runID, WorkflowID: wfID, WorkspaceID: wsID,
			SpecSnapshot: json.RawMessage(`{}`), Status: "queued",
			TriggerID: &triggerID, CreatedAt: now, UpdatedAt: now,
		},
	)
	require.NoError(s.T(), err)

	// Run should have trigger_fire_id set.
	got, err := s.store.GetWorkflowRun(ctx, runID)
	require.NoError(s.T(), err)
	assert.NotNil(s.T(), got.TriggerFireID)
	assert.Equal(s.T(), fireID, *got.TriggerFireID)

	// Second fire for the same workflow → ErrConcurrentRun (single-in-flight).
	fireID2 := uuid.New().String()
	runID2 := uuid.New().String()
	err = s.store.CreateWorkflowRunWithFire(ctx,
		&TriggerFireRow{
			ID: fireID2, TriggerID: triggerID, SourceType: "webhook",
			ActionType: "run_workflow", Status: "fired", FiredAt: now,
		},
		&WorkflowRunRow{
			ID: runID2, WorkflowID: wfID, WorkspaceID: wsID,
			SpecSnapshot: json.RawMessage(`{}`), Status: "queued",
			TriggerID: &triggerID, CreatedAt: now, UpdatedAt: now,
		},
	)
	assert.ErrorIs(s.T(), err, ErrConcurrentRun)

	// Verify NO orphan fire row was written (atomic rollback).
	fires, err := s.store.ListTriggerFires(ctx, triggerID, 10, 0)
	require.NoError(s.T(), err)
	assert.Len(s.T(), fires, 1, "rejected fire should NOT have written an orphan row")
	assert.Equal(s.T(), fireID, fires[0].ID)
}

// TestCreateWorkflowRun_ConcurrentRunErrorAttach pins ledger item 5's
// store-side enrichment (the 2026-12-12 error-message sweep) against the
// real single-in-flight index: the manual-run insert path attaches the
// in-flight run's id to the concurrent-run error (the 409's runId), and
// InFlightRunID resolves exactly the queued/running shape. Without this
// pin the SQL is a string literal — a drift would compile clean and
// silently degrade every concurrent-run 409 to the bare
// {"error":"already_running"} shape.
func (s *StoreIntegrationSuite) TestCreateWorkflowRun_ConcurrentRunErrorAttach() {
	ctx := context.Background()
	wfID := uuid.New().String()
	wsID := s.newWorkspaceID()
	now := time.Now()
	require.NoError(s.T(), s.store.CreateWorkflow(ctx, &WorkflowRow{
		ID: wfID, OwnerType: "user", OwnerID: "u1",
		Name: "wf-ledger5", Slug: "wf-ledger5", SpecYAML: "x", SpecJSON: json.RawMessage(`{}`),
		Status: "active", TargetWorkspaceID: &wsID, CreatedAt: now, UpdatedAt: now,
	}))

	// No runs at all: the lookup answers empty and a create succeeds.
	id, err := s.store.InFlightRunID(ctx, wfID)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), id, "no runs → no in-flight run")

	run1 := &WorkflowRunRow{
		ID: uuid.New().String(), WorkflowID: wfID, WorkspaceID: wsID,
		SpecSnapshot: json.RawMessage(`{}`), Status: "queued",
		CreatedAt: now, UpdatedAt: now,
	}
	require.NoError(s.T(), s.store.CreateWorkflowRun(ctx, run1))

	// In-flight resolution: the queued run is the active run.
	id, err = s.store.InFlightRunID(ctx, wfID)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), run1.ID, id, "the queued run is the in-flight run")

	// A second manual run hits the single-in-flight index: the typed
	// error carries the ACTIVE run's id, and errors.Is keeps the bare
	// sentinel contract (the 409's error code).
	run2 := &WorkflowRunRow{
		ID: uuid.New().String(), WorkflowID: wfID, WorkspaceID: wsID,
		SpecSnapshot: json.RawMessage(`{}`), Status: "queued",
		CreatedAt: now, UpdatedAt: now,
	}
	err = s.store.CreateWorkflowRun(ctx, run2)
	require.Error(s.T(), err)
	assert.ErrorIs(s.T(), err, ErrConcurrentRun, "the compatibility contract predates the enrichment")
	var cre *ConcurrentRunError
	require.True(s.T(), errors.As(err, &cre), "the unique violation must attach the typed error (ledger item 5)")
	assert.Equal(s.T(), run1.ID, cre.ActiveRunID, "the 409 must name the in-flight run, not the rejected one")

	// Terminal rows are not in-flight: the lookup answers empty and a
	// fresh create goes through (the run that blocked is gone).
	require.NoError(s.T(), s.store.UpdateWorkflowRunStatus(ctx, run1.ID, "succeeded", nil, nil, nil))
	id, err = s.store.InFlightRunID(ctx, wfID)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), id, "a succeeded run is not in-flight")
	require.NoError(s.T(), s.store.CreateWorkflowRun(ctx, run2))
}

// TestInFlightRunID_StatusSet is the status-vocabulary table for the
// in-flight lookup: queued and running resolve; every terminal status
// does not. Each arm seeds its row on a FRESH workflow — the
// single-in-flight index would reject a second queued/running row on
// the same workflow (which is exactly the constraint under test).
func (s *StoreIntegrationSuite) TestInFlightRunID_StatusSet() {
	ctx := context.Background()
	now := time.Now()
	wsID := s.newWorkspaceID()
	for _, tc := range []struct {
		status   string
		inflight bool
	}{
		{status: "queued", inflight: true},
		{status: "running", inflight: true},
		{status: "succeeded"},
		{status: "failed"},
		{status: "canceled"},
	} {
		wfID := uuid.New().String()
		require.NoError(s.T(), s.store.CreateWorkflow(ctx, &WorkflowRow{
			ID: wfID, OwnerType: "user", OwnerID: "u1",
			Name: "wf-l5-" + tc.status, Slug: "wf-l5-" + tc.status,
			SpecYAML: "x", SpecJSON: json.RawMessage(`{}`),
			Status: "active", CreatedAt: now, UpdatedAt: now,
		}))
		runID := uuid.New().String()
		// Seed via SQL: the store's CreateWorkflowRun only inserts queued
		// rows (and the single-in-flight index blocks a second one), so
		// each arm seeds its row directly with the status under test.
		_, err := s.pool.Exec(ctx, `
			INSERT INTO workflow_runs (id, workflow_id, workspace_id, spec_snapshot, status, created_at, updated_at)
			VALUES ($1, $2, $3, '{}'::jsonb, $4, $5, $6)`, runID, wfID, wsID, tc.status, now, now)
		s.Require().NoError(err)

		got, err := s.store.InFlightRunID(ctx, wfID)
		s.Require().NoError(err)
		if tc.inflight {
			s.Assert().Equal(runID, got, "a %s run is the in-flight run", tc.status)
		} else {
			s.Assert().Empty(got, "a %s run must not resolve as in-flight", tc.status)
		}
	}
}

func (s *StoreIntegrationSuite) TestGetLastRoutineResult() {
	ctx := context.Background()
	triggerID := uuid.New().String()

	now := time.Now().UTC()
	_, err := s.pool.Exec(ctx, `
		INSERT INTO triggers (id, owner_type, owner_id, name, enabled, source_type, source_config, memory_mode, capture_mode, preserve_session, auto_disable_after, created_at, updated_at)
		VALUES ($1, 'user', 'test-user', 'test-routine', true, 'cron', '{}'::jsonb, 'last_result', 'full', 'never', 10, $2, $3)
	`, triggerID, now, now)
	s.Require().NoError(err)

	_, err = s.pool.Exec(ctx, `
		INSERT INTO trigger_fires (id, trigger_id, source_type, action_type, status, fired_at, result)
		VALUES ($1, $2, 'cron', 'routine', 'delivered', $3, '{"summary":"previous run result"}'::jsonb)
	`, uuid.New().String(), triggerID, now.Add(-1*time.Hour))
	s.Require().NoError(err)

	result, err := s.store.GetLastRoutineResult(ctx, triggerID)
	s.Require().NoError(err)
	s.Require().NotNil(result)
	s.Contains(string(result), "previous run result")
}

func (s *StoreIntegrationSuite) TestGetLastRoutineResult_EmptyOnNoDelivered() {
	ctx := context.Background()
	triggerID := uuid.New().String()
	now := time.Now().UTC()
	_, err := s.pool.Exec(ctx, `
		INSERT INTO triggers (id, owner_type, owner_id, name, enabled, source_type, source_config, memory_mode, capture_mode, preserve_session, auto_disable_after, created_at, updated_at)
		VALUES ($1, 'user', 'test-user', 'test-routine2', true, 'cron', '{}'::jsonb, 'last_result', 'full', 'never', 10, $2, $3)
	`, triggerID, now, now)
	s.Require().NoError(err)

	_, err = s.pool.Exec(ctx, `
		INSERT INTO trigger_fires (id, trigger_id, source_type, action_type, status, fired_at)
		VALUES ($1, $2, 'cron', 'routine', 'fired', $3)
	`, uuid.New().String(), triggerID, now)
	s.Require().NoError(err)

	result, err := s.store.GetLastRoutineResult(ctx, triggerID)
	s.Require().NoError(err)
	s.Nil(result, "should return nil for non-delivered fires")
}

func (s *StoreIntegrationSuite) TestListPendingRoutineFires() {
	ctx := context.Background()
	triggerID := uuid.New().String()
	wsID := s.newWorkspaceID()
	now := time.Now().UTC()

	_, err := s.pool.Exec(ctx, `
		INSERT INTO triggers (id, owner_type, owner_id, name, enabled, source_type, source_config,
			workspace_id, prompt, memory_mode, capture_mode, preserve_session, auto_disable_after, created_at, updated_at)
		VALUES ($1, 'user', 'test-user', 'test-pending', true, 'cron', '{}'::jsonb,
			$4, 'test prompt', 'none', 'full', 'never', 10, $2, $3)
	`, triggerID, now, now, wsID)
	s.Require().NoError(err)

	fireID := uuid.New().String()
	_, err = s.pool.Exec(ctx, `
		INSERT INTO trigger_fires (id, trigger_id, source_type, action_type, status, fired_at)
		VALUES ($1, $2, 'cron', 'routine', 'fired', $3)
	`, fireID, triggerID, now)
	s.Require().NoError(err)

	fires, err := s.store.ListPendingRoutineFires(ctx, 10)
	s.Require().NoError(err)
	s.Require().Len(fires, 1)
	s.Equal(fireID, fires[0].ID)

	_, err = s.pool.Exec(ctx, `
		UPDATE trigger_fires SET status = 'delivered', result = '{"ok":true}'::jsonb WHERE id = $1
	`, fireID)
	s.Require().NoError(err)

	fires, err = s.store.ListPendingRoutineFires(ctx, 10)
	s.Require().NoError(err)
	s.Empty(fires, "delivered fire should not be pending")
}

// TestTriggerFiresUUIDColumn_RejectsNonUUIDIDs is the integration regression
// for the "Test1we" production bug: the cron scheduler previously generated
// fire IDs as fmt.Sprintf("fire-%s-%d", triggerID, unix), which Postgres
// rejected with SQLSTATE 22P02 because trigger_fires.id is `uuid NOT NULL`
// (migration 000016:327). Every cron tick silently dropped the fire row, the
// trigger looked fired (last_fired_at advanced) but no agent invocation ran.
//
// This test pins the schema-side invariant: the column rejects the old shape
// and accepts a real UUID. The unit tests in api/internal/workflows
// (TestScheduler_FireAndRunIDs_AreUUIDs, TestReconciler_NodeRunID_IsUUID)
// cover the engine side.
func (s *StoreIntegrationSuite) TestTriggerFiresUUIDColumn_RejectsNonUUIDIDs() {
	ctx := context.Background()
	triggerID := uuid.New().String()
	now := time.Now().UTC()

	_, err := s.pool.Exec(ctx, `
		INSERT INTO triggers (id, owner_type, owner_id, name, enabled, source_type, source_config,
			memory_mode, capture_mode, preserve_session, auto_disable_after, created_at, updated_at)
		VALUES ($1, 'user', 'test-user', 'test-uuid-regress', true, 'cron', '{}'::jsonb,
			'none', 'full', 'never', 10, $2, $3)
	`, triggerID, now, now)
	s.Require().NoError(err)

	// Old buggy shape — what the scheduler used to produce.
	_, err = s.pool.Exec(ctx, `
		INSERT INTO trigger_fires (id, trigger_id, source_type, action_type, status, fired_at)
		VALUES ($1, $2, 'cron', 'routine', 'fired', $3)
	`, "fire-"+triggerID+"-1786260973", triggerID, now)
	s.Require().Error(err, "non-UUID id must be rejected by trigger_fires.id uuid column")

	pgErr, ok := err.(interface{ SQLState() string })
	s.Require().True(ok, "error should be a PG error with SQLState")
	s.Equal("22P02", pgErr.SQLState(), "expected invalid_text_representation (22P02)")

	// New correct shape — what the scheduler produces after the fix.
	fireID := uuid.New().String()
	_, err = s.pool.Exec(ctx, `
		INSERT INTO trigger_fires (id, trigger_id, source_type, action_type, status, fired_at)
		VALUES ($1, $2, 'cron', 'routine', 'fired', $3)
	`, fireID, triggerID, now)
	s.Require().NoError(err, "UUID id must be accepted")

	fires, err := s.store.ListTriggerFires(ctx, triggerID, 10, 0)
	s.Require().NoError(err)
	s.Len(fires, 1)
	s.Equal(fireID, fires[0].ID)
}

// --- Session origins --------------------------------------------------------

// TestRecordSessionOrigin_Insert verifies the basic insert path: a session
// origin row is created with the correct linkage to trigger + fire + workspace.
func (s *StoreIntegrationSuite) TestRecordSessionOrigin_Insert() {
	ctx := context.Background()
	now := time.Now().UTC()

	wsID := s.newWorkspaceID()

	triggerID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: triggerID, OwnerType: "user", OwnerID: "u1",
		Name: "Routine Bot", Enabled: true, SourceType: "cron",
		SourceConfig: json.RawMessage(`{}`), AutoDisableAfter: 10,
		CreatedAt: now, UpdatedAt: now,
	}))
	fireID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateTriggerFire(ctx, &TriggerFireRow{
		ID: fireID, TriggerID: triggerID, SourceType: "cron",
		ActionType: "routine", Status: "fired", FiredAt: now,
	}))

	err := s.store.RecordSessionOrigin(ctx, &SessionOriginRow{
		SessionID:   "ses_test_001",
		WorkspaceID: wsID,
		Origin:      "routine",
		TriggerID:   &triggerID,
		FireID:      &fireID,
		Title:       "Routine Bot",
		CreatedAt:   now,
	})
	require.NoError(s.T(), err)

	origins, err := s.store.ListSessionOrigins(ctx, wsID)
	require.NoError(s.T(), err)
	require.Len(s.T(), origins, 1)
	assert.Equal(s.T(), "ses_test_001", origins[0].SessionID)
	assert.Equal(s.T(), "routine", origins[0].Origin)
	assert.Equal(s.T(), triggerID, *origins[0].TriggerID)
	assert.Equal(s.T(), fireID, *origins[0].FireID)
	assert.Equal(s.T(), "Routine Bot", origins[0].Title)
}

// TestRecordSessionOrigin_Upsert verifies that re-recording the same
// session_id updates the row (ON CONFLICT DO UPDATE) rather than failing.
// This matters because a session could be touched by multiple fires
// (e.g. PreserveAlways with a resumption scenario).
func (s *StoreIntegrationSuite) TestRecordSessionOrigin_Upsert() {
	ctx := context.Background()
	now := time.Now().UTC()

	wsID := s.newWorkspaceID()

	triggerID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: triggerID, OwnerType: "user", OwnerID: "u1",
		Name: "Bot v1", Enabled: true, SourceType: "cron",
		SourceConfig: json.RawMessage(`{}`), AutoDisableAfter: 10,
		CreatedAt: now, UpdatedAt: now,
	}))

	// First insert
	err := s.store.RecordSessionOrigin(ctx, &SessionOriginRow{
		SessionID: "ses_upsert_001", WorkspaceID: wsID, Origin: "routine",
		TriggerID: &triggerID, Title: "First", CreatedAt: now,
	})
	require.NoError(s.T(), err)

	// Upsert — same session_id, different title + trigger
	triggerID2 := uuid.New().String()
	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: triggerID2, OwnerType: "user", OwnerID: "u1",
		Name: "Bot v2", Enabled: true, SourceType: "cron",
		SourceConfig: json.RawMessage(`{}`), AutoDisableAfter: 10,
		CreatedAt: now, UpdatedAt: now,
	}))
	err = s.store.RecordSessionOrigin(ctx, &SessionOriginRow{
		SessionID: "ses_upsert_001", WorkspaceID: wsID, Origin: "routine",
		TriggerID: &triggerID2, Title: "Second", CreatedAt: now,
	})
	require.NoError(s.T(), err, "upsert must not fail on duplicate session_id")

	origins, err := s.store.ListSessionOrigins(ctx, wsID)
	require.NoError(s.T(), err)
	require.Len(s.T(), origins, 1, "upsert must produce one row, not two")
	assert.Equal(s.T(), "Second", origins[0].Title, "title must be updated")
	assert.Equal(s.T(), triggerID2, *origins[0].TriggerID, "trigger_id must be updated")
}

// TestRecordSessionOrigin_WorkspaceFK verifies that recording an origin
// for a non-existent workspace_id fails via FK constraint.
func (s *StoreIntegrationSuite) TestRecordSessionOrigin_WorkspaceFK() {
	ctx := context.Background()
	fakeWSID := uuid.New().String() // never inserted
	err := s.store.RecordSessionOrigin(ctx, &SessionOriginRow{
		SessionID: "ses_fk_test", WorkspaceID: fakeWSID,
		Origin: "routine", CreatedAt: time.Now().UTC(),
	})
	require.Error(s.T(), err, "FK constraint must reject non-existent workspace_id")
}

// TestRecordSessionOrigin_TriggerFK verifies that trigger_id references
// the triggers table (SET NULL on delete per migration 022).
func (s *StoreIntegrationSuite) TestRecordSessionOrigin_TriggerFK() {
	ctx := context.Background()
	now := time.Now().UTC()

	wsID := s.newWorkspaceID()
	triggerID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: triggerID, OwnerType: "user", OwnerID: "u1",
		Name: "Doomed Trigger", Enabled: true, SourceType: "cron",
		SourceConfig: json.RawMessage(`{}`), AutoDisableAfter: 10,
		CreatedAt: now, UpdatedAt: now,
	}))

	err := s.store.RecordSessionOrigin(ctx, &SessionOriginRow{
		SessionID: "ses_trigger_fk", WorkspaceID: wsID, Origin: "routine",
		TriggerID: &triggerID, CreatedAt: now,
	})
	require.NoError(s.T(), err)

	// Deleting the trigger should SET NULL on the origin row, not cascade.
	_, err = s.pool.Exec(ctx, "DELETE FROM triggers WHERE id = $1", triggerID)
	require.NoError(s.T(), err)

	origins, err := s.store.ListSessionOrigins(ctx, wsID)
	require.NoError(s.T(), err)
	require.Len(s.T(), origins, 1)
	require.Nil(s.T(), origins[0].TriggerID, "trigger_id must be SET NULL after trigger deleted")
}

// TestUpdateTrigger_NextFireAt_PersistsAndNilPreserves verifies the real-SQL
// behavior of the next_fire_at SET clause added for #1410: an explicit
// NextFireAt writes through (and reads back), nil preserves the stored slot
// for unrelated updates, and the RETURNING row reflects the change.
func (s *StoreIntegrationSuite) TestUpdateTrigger_NextFireAt_PersistsAndNilPreserves() {
	ctx := context.Background()
	triggerID := uuid.New().String()
	now := time.Now()

	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: triggerID, OwnerType: "user", OwnerID: "u1",
		Name: "slot-trigger", Enabled: true, SourceType: "cron",
		SourceConfig:     json.RawMessage(`{"expr":"0 3 1 * *","tz":"UTC"}`),
		AutoDisableAfter: 10,
		CreatedAt:        now, UpdatedAt: now,
	}))

	// Baseline: no slot stored yet.
	got, err := s.store.GetTrigger(ctx, "user", "u1", triggerID)
	require.NoError(s.T(), err)
	require.Nil(s.T(), got.NextFireAt)

	// Unrelated update with nil NextFireAt: must not materialize a slot.
	newName := "slot-trigger-2"
	_, err = s.store.UpdateTrigger(ctx, "user", "u1", triggerID, &TriggerUpdate{Name: &newName})
	require.NoError(s.T(), err)
	got, err = s.store.GetTrigger(ctx, "user", "u1", triggerID)
	require.NoError(s.T(), err)
	assert.Nil(s.T(), got.NextFireAt, "nil NextFireAt must preserve (not write) the slot")

	// Explicit slot writes through the SQL and reads back.
	want := time.Date(2026, 10, 1, 4, 0, 0, 0, time.UTC)
	updated, err := s.store.UpdateTrigger(ctx, "user", "u1", triggerID, &TriggerUpdate{NextFireAt: &want})
	require.NoError(s.T(), err)
	require.NotNil(s.T(), updated.NextFireAt)
	assert.True(s.T(), updated.NextFireAt.Equal(want), "RETURNING row carries the new slot")

	got, err = s.store.GetTrigger(ctx, "user", "u1", triggerID)
	require.NoError(s.T(), err)
	require.NotNil(s.T(), got.NextFireAt)
	assert.True(s.T(), got.NextFireAt.Equal(want), "slot persists across reads")

	// A later nil update keeps the explicit slot.
	newName2 := "slot-trigger-3"
	_, err = s.store.UpdateTrigger(ctx, "user", "u1", triggerID, &TriggerUpdate{Name: &newName2})
	require.NoError(s.T(), err)
	got, err = s.store.GetTrigger(ctx, "user", "u1", triggerID)
	require.NoError(s.T(), err)
	require.NotNil(s.T(), got.NextFireAt)
	assert.True(s.T(), got.NextFireAt.Equal(want), "nil update after explicit slot preserves it")
}

// #1440: deleting a workflow SET NULLs the referencing trigger's
// workflow_id (migration 000020) — the exact row shape the scheduler's
// targetless-trigger fix handles. Pins the FK semantics the engine
// relies on: never CASCADE (the trigger must survive as a loud zombie),
// never RESTRICT (the delete must succeed).
func (s *StoreIntegrationSuite) TestWorkflowDeleteNullsTriggerTarget() {
	ctx := context.Background()
	now := time.Now()

	wfID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateWorkflow(ctx, &WorkflowRow{
		ID: wfID, OwnerType: "user", OwnerID: "u1",
		Name: "fk-probe", Slug: "fk-probe", Status: "draft",
		SpecJSON:  json.RawMessage("{}"),
		CreatedAt: now, UpdatedAt: now,
	}))

	trigID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: trigID, OwnerType: "user", OwnerID: "u1",
		Name: "fk-probe-trigger", Enabled: true, SourceType: "cron",
		SourceConfig: json.RawMessage(`{"expr":"0 2 * * *","tz":"UTC"}`),
		WorkflowID:   &wfID, AutoDisableAfter: 5, NextFireAt: &now,
		CreatedAt: now, UpdatedAt: now,
	}))

	// The delete succeeds despite the referencing trigger...
	require.NoError(s.T(), s.store.DeleteWorkflow(ctx, "user", "u1", wfID))

	// ...and the trigger SURVIVES with a NULLed target (not cascaded).
	got, err := s.store.GetTrigger(ctx, "user", "u1", trigID)
	require.NoError(s.T(), err)
	require.NotNil(s.T(), got, "trigger survives the workflow delete (SET NULL, not CASCADE)")
	assert.Nil(s.T(), got.WorkflowID, "workflow_id is SET NULL — the targetless row the scheduler must fail loudly on")
}

// tsk-suave-corridor-loses (REPORT.md §C bug 4): the fire's terminal
// transition is exactly-once at the STORE level — a row that already
// carries a terminal status refuses further UpdateTriggerFireResult AND
// UpdateTriggerFireAction writes, so node retries, run re-drives, or a
// replica race can neither duplicate the transition nor clobber the
// first terminal outcome (a re-driven run that succeeds must not flip a
// failed fire to delivered, and must not rewrite its recorded error).
func (s *StoreIntegrationSuite) TestTriggerFireTerminalSticky() {
	ctx := context.Background()
	now := time.Now()

	trigID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: trigID, OwnerType: "user", OwnerID: "u1",
		Name: "terminal-sticky", Enabled: true, SourceType: "cron",
		SourceConfig:     json.RawMessage(`{"expr":"0 2 * * *","tz":"UTC"}`),
		AutoDisableAfter: 10, NextFireAt: &now,
		CreatedAt: now, UpdatedAt: now,
	}))
	fireID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateTriggerFire(ctx, &TriggerFireRow{
		ID: fireID, TriggerID: trigID, SourceType: "cron",
		ActionType: "run_workflow", Status: "fired", FiredAt: now,
	}))

	// The first terminal transition: the run-failure mirror's shape —
	// the typed error in action_result, failed status, no result.
	firstErr := json.RawMessage(`{"code":"node_failed","error":"node start failed: script boom"}`)
	require.NoError(s.T(), s.store.UpdateTriggerFireAction(ctx, fireID, firstErr))
	require.NoError(s.T(), s.store.UpdateTriggerFireResult(ctx, fireID, nil, "failed"))

	// The re-drive's writes: a DIFFERENT outcome (delivered) and a
	// rewritten action payload — both must no-op silently.
	require.NoError(s.T(), s.store.UpdateTriggerFireResult(ctx, fireID,
		json.RawMessage(`{"ok":true}`), "delivered"))
	require.NoError(s.T(), s.store.UpdateTriggerFireAction(ctx, fireID,
		json.RawMessage(`{"code":"workspace_unavailable","error":"late re-drive"}`)))

	fires, err := s.store.ListTriggerFires(ctx, trigID, 10, 0)
	require.NoError(s.T(), err)
	require.Len(s.T(), fires, 1)
	assert.Equal(s.T(), "failed", fires[0].Status, "the first terminal outcome stands")
	assert.JSONEq(s.T(), string(firstErr), string(fires[0].ActionResult), "the recorded typed error must not be rewritten")
	assert.Nil(s.T(), fires[0].Result, "the re-drive's delivered result must not land")
	require.NotNil(s.T(), fires[0].CompletedAt, "the terminal write stamps completed_at")
}

// #1441/#1446: the result column round-trips — a failure cause written
// by UpdateTriggerFireResult is selected back non-NULL by ListTriggerFires.
func (s *StoreIntegrationSuite) TestTriggerFireResultRoundTrip() {
	ctx := context.Background()
	now := time.Now()

	trigID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: trigID, OwnerType: "user", OwnerID: "u1",
		Name: "result-roundtrip", Enabled: true, SourceType: "cron",
		SourceConfig:     json.RawMessage(`{"expr":"0 2 * * *","tz":"UTC"}`),
		AutoDisableAfter: 10, NextFireAt: &now,
		CreatedAt: now, UpdatedAt: now,
	}))
	fireID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateTriggerFire(ctx, &TriggerFireRow{
		ID: fireID, TriggerID: trigID, SourceType: "cron",
		ActionType: "routine", Status: "fired", FiredAt: now,
	}))
	require.NoError(s.T(), s.store.UpdateTriggerFireResult(ctx, fireID,
		json.RawMessage(`{"error":"agent call failed: deadline exceeded"}`), "failed"))

	fires, err := s.store.ListTriggerFires(ctx, trigID, 10, 0)
	require.NoError(s.T(), err)
	require.Len(s.T(), fires, 1)
	assert.Equal(s.T(), "failed", fires[0].Status)
	require.NotNil(s.T(), fires[0].Result, "result selected non-NULL")
	assert.Contains(s.T(), string(fires[0].Result), "deadline exceeded")
}

// TestTriggerDelete_WithFireHistory_CascadeRoundTrip pins the
// 2026-10-30 live-fire question at the schema level: trigger 7df2f7d4
// (cron */3 + inline gate script, every fire skipped) refused DELETE
// and UPDATE with 500s while LIST read it fine. This proves fire
// history can never be the blocker — trigger_fires.trigger_id is ON
// DELETE CASCADE, so delete-with-history is a plain round-trip: the
// fires go with the row, and a subsequent fire listing reads empty,
// not a dangling-FK error.
func (s *StoreIntegrationSuite) TestTriggerDelete_WithFireHistory_CascadeRoundTrip() {
	ctx := context.Background()
	now := time.Now()

	trigID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: trigID, OwnerType: "user", OwnerID: "u1",
		Name: "release-watch-repro", Enabled: true, SourceType: "cron",
		SourceConfig: json.RawMessage(`{"expr":"*/3 * * * *","tz":"UTC"}`),
		// The repro shape: an inline gate script whose handler never
		// proceeds — every fire lands status=skipped.
		ScriptLanguage:   "python",
		ScriptHandler:    "def handler(input):\n    return {'proceed': False, 'vars': {}}",
		AutoDisableAfter: 10, NextFireAt: &now,
		CreatedAt: now, UpdatedAt: now,
	}))
	for i := 0; i < 3; i++ {
		fired := now.Add(-time.Duration(i+1) * 3 * time.Minute)
		completed := fired.Add(500 * time.Millisecond)
		require.NoError(s.T(), s.store.CreateTriggerFire(ctx, &TriggerFireRow{
			ID: uuid.New().String(), TriggerID: trigID, SourceType: "cron",
			ActionType:   "routine",
			ActionResult: json.RawMessage(`{"gate":{"proceed":false}}`),
			Status:       "skipped", FiredAt: fired, CompletedAt: &completed,
		}))
	}

	// History is visible pre-delete.
	fires, err := s.store.ListTriggerFires(ctx, trigID, 50, 0)
	require.NoError(s.T(), err)
	require.Len(s.T(), fires, 3)

	// Disable (the verb that 500ed live): plain success.
	enabledFalse := false
	_, err = s.store.UpdateTrigger(ctx, "user", "u1", trigID, &TriggerUpdate{Enabled: &enabledFalse})
	require.NoError(s.T(), err)

	// Delete (the other verb that 500ed live): plain success — the
	// fires cascade, no FK violation surfaces.
	require.NoError(s.T(), s.store.DeleteTrigger(ctx, "user", "u1", trigID))

	_, err = s.store.GetTrigger(ctx, "user", "u1", trigID)
	assert.ErrorIs(s.T(), err, ErrNotFound)

	// The cascade removed the audit rows with the trigger.
	fires, err = s.store.ListTriggerFires(ctx, trigID, 50, 0)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), fires)
}

// TestUpdateTrigger_WorkflowFK_NonexistentTargetRejected pins the real-DB
// face of issue #1519 half (a): UpdateTrigger targeting a nonexistent
// workflow UUID fails at the triggers.workflow_id FK, and the violation
// surfaces as a generic store error (not ErrNotFound) — the exact source
// of the opaque 500 the handler-level pre-flight (#1519) now converts
// into the named 400 "target workflow not found".
func (s *StoreIntegrationSuite) TestUpdateTrigger_WorkflowFK_NonexistentTargetRejected() {
	ctx := context.Background()
	triggerID := uuid.New().String()
	now := time.Now()

	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: triggerID, OwnerType: "user", OwnerID: "u1",
		Name: "fk-ghost-target", Enabled: true, SourceType: "cron",
		SourceConfig: json.RawMessage(`{}`), WorkflowID: nil, AutoDisableAfter: 10,
		CreatedAt: now, UpdatedAt: now,
	}))

	ghost := "00000000-0000-4000-8000-00000000dead"
	_, err := s.store.UpdateTrigger(ctx, "user", "u1", triggerID, &TriggerUpdate{
		WorkflowID: &ghost,
	})
	require.Error(s.T(), err,
		"the FK must reject a nonexistent workflow target at the store layer")
	assert.NotErrorIs(s.T(), err, ErrNotFound,
		"FK violations must not masquerade as ErrNotFound; the generic error is the opaque 500's source")

	// Nothing persisted: the row still has no target.
	got, err := s.store.GetTrigger(ctx, "user", "u1", triggerID)
	require.NoError(s.T(), err)
	assert.Nil(s.T(), got.WorkflowID, "the rejected retarget must not persist")
}

// TestUpdateTrigger_WorkflowFK_ForeignTargetSucceedsAtStore pins the
// real-DB face of issue #1519 half (b): the triggers.workflow_id FK is
// existence-scoped, NOT ownership-scoped — the store happily persists a
// cross-owner target (u1's trigger → u2's workflow). This is why the
// ownership check must live at the handler (#1519): no store-level
// constraint will ever catch a cross-owner retarget.
func (s *StoreIntegrationSuite) TestUpdateTrigger_WorkflowFK_ForeignTargetSucceedsAtStore() {
	ctx := context.Background()
	now := time.Now()

	// A workflow owned by a DIFFERENT user (u2).
	foreignID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateWorkflow(ctx, &WorkflowRow{
		ID: foreignID, OwnerType: "user", OwnerID: "u2",
		Name: "u2-workflow", Slug: "u2-workflow",
		SpecYAML: "name: test\n", SpecJSON: json.RawMessage(`{"name":"test"}`),
		Status: "draft", CreatedAt: now, UpdatedAt: now,
	}))

	// A routine trigger owned by u1.
	triggerID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: triggerID, OwnerType: "user", OwnerID: "u1",
		Name: "fk-foreign-target", Enabled: true, SourceType: "cron",
		SourceConfig: json.RawMessage(`{}`), WorkflowID: nil,
		Prompt: "p", CaptureMode: "full", AutoDisableAfter: 10,
		CreatedAt: now, UpdatedAt: now,
	}))

	// The store ACCEPTS the cross-owner wiring — the documented weakness.
	updated, err := s.store.UpdateTrigger(ctx, "user", "u1", triggerID, &TriggerUpdate{
		WorkflowID: &foreignID,
	})
	require.NoError(s.T(), err,
		"the FK is existence-scoped; a foreign-owner target persists at the store layer")
	require.NotNil(s.T(), updated.WorkflowID)
	assert.Equal(s.T(), foreignID, *updated.WorkflowID)

	// Verified persisted: a fresh read still carries the foreign target.
	got, err := s.store.GetTrigger(ctx, "user", "u1", triggerID)
	require.NoError(s.T(), err)
	require.NotNil(s.T(), got.WorkflowID)
	assert.Equal(s.T(), foreignID, *got.WorkflowID,
		"cross-owner wiring persists silently — the handler-level owner-scoped check (#1519) is the only guard")
}

// TestSessionOrigins_KindDiscriminatesCarrierMarks (#1901 item a):
// kind round-trips through RecordSessionOrigin (write + upsert), and
// ListCarrierOriginMarks returns ONLY carrier-class ids — the
// preserved session's mark (kind='session') is invisible to the reap
// bypass at the SQL layer, and a zero-value Kind (legacy caller)
// normalizes to 'session' (fail-safe: never reap-admitted).
func (s *StoreIntegrationSuite) TestSessionOrigins_KindDiscriminatesCarrierMarks() {
	ctx := context.Background()
	now := time.Now().UTC()
	wsID := s.newWorkspaceID()

	record := func(sessionID, kind string) {
		s.T().Helper()
		require.NoError(s.T(), s.store.RecordSessionOrigin(ctx, &SessionOriginRow{
			SessionID:   sessionID,
			WorkspaceID: wsID,
			Origin:      "routine",
			Kind:        kind,
			Title:       "t",
			CreatedAt:   now,
		}))
	}

	record("ses_int_carrier", "carrier")
	record("ses_int_preserved", "session")
	record("ses_int_legacy", "") // zero value → normalized 'session'

	// Kind round-trips through the listing.
	origins, err := s.store.ListSessionOrigins(ctx, wsID)
	require.NoError(s.T(), err)
	kinds := map[string]string{}
	for _, o := range origins {
		kinds[o.SessionID] = o.Kind
	}
	assert.Equal(s.T(), "carrier", kinds["ses_int_carrier"])
	assert.Equal(s.T(), "session", kinds["ses_int_preserved"])
	assert.Equal(s.T(), "session", kinds["ses_int_legacy"],
		"a zero-value Kind must normalize to the fail-safe 'session' verdict")

	// The carrier-marks lookup admits ONLY the carrier.
	marks, err := s.store.ListCarrierOriginMarks(ctx, wsID)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), map[string]bool{"ses_int_carrier": true}, marks,
		"preserved/legacy marks must be invisible to the reap bypass (#1901 b)")

	// The upsert leg re-classifies an existing row's kind (a re-driven
	// fire re-marking its session cannot leave a stale verdict).
	record("ses_int_carrier", "session")
	marks, err = s.store.ListCarrierOriginMarks(ctx, wsID)
	require.NoError(s.T(), err)
	assert.NotContains(s.T(), marks, "ses_int_carrier",
		"the conflict leg must update kind — a stale carrier verdict must not survive a re-mark")
}

// TestListWorkerSessions_IsWorkerSession (#1966): the retention
// projection lists ONLY worker-signaled sessions (origin-class worker
// or parented) with the raw signals + activity timestamps, and the
// single-row re-verification agrees row-by-row. A user session
// (neither signal) is invisible to both — the deleter's refusal floor.
func (s *StoreIntegrationSuite) TestListWorkerSessions_IsWorkerSession() {
	ctx := context.Background()
	wsID := s.newWorkspaceID()
	now := time.Now().UTC()

	seed := func(id, parent string, lastMsg *time.Time) {
		_, err := s.pool.Exec(ctx, `
			INSERT INTO session_index (workspace_id, session_id, parent_session_id, last_message_at, created_at, updated_at)
			VALUES ($1, $2, NULLIF($3, ''), $4, now(), now())`,
			wsID, id, parent, lastMsg)
		s.Require().NoError(err)
	}
	old := now.Add(-48 * time.Hour)
	seed("ses_ret_worker", "", &old)
	seed("ses_ret_sub", "ses_ret_parent", &old)
	seed("ses_ret_user", "", &old)
	seed("ses_ret_dead", "", &old)     // death-marked: invisible even if signaled
	seed("ses_ret_archived", "", &old) // user-archived worker: shielded (review r2)
	_, err := s.pool.Exec(ctx, `UPDATE session_index SET deleted_at = now() WHERE workspace_id = $1 AND session_id = 'ses_ret_dead'`, wsID)
	s.Require().NoError(err)
	_, err = s.pool.Exec(ctx, `UPDATE session_index SET archived = true WHERE workspace_id = $1 AND session_id = 'ses_ret_archived'`, wsID)
	s.Require().NoError(err)

	s.Require().NoError(s.store.RecordSessionOrigin(ctx, &SessionOriginRow{
		SessionID: "ses_ret_worker", WorkspaceID: wsID,
		Origin: "worker", Kind: "session", Title: "tsk-x", CreatedAt: now,
	}))
	s.Require().NoError(s.store.RecordSessionOrigin(ctx, &SessionOriginRow{
		SessionID: "ses_ret_dead", WorkspaceID: wsID,
		Origin: "worker", Kind: "session", Title: "tsk-dead", CreatedAt: now,
	}))
	s.Require().NoError(s.store.RecordSessionOrigin(ctx, &SessionOriginRow{
		SessionID: "ses_ret_archived", WorkspaceID: wsID,
		Origin: "worker", Kind: "session", Title: "tsk-arch", CreatedAt: now,
	}))

	rows, err := s.store.ListWorkerSessions(ctx, wsID)
	require.NoError(s.T(), err)
	got := map[string]WorkerSessionRow{}
	for _, r := range rows {
		got[r.SessionID] = r
	}
	assert.Len(s.T(), rows, 2,
		"only the origin-marked worker and the parented subagent list; the user, death-marked, and ARCHIVED rows are invisible")
	for _, r := range rows {
		assert.False(s.T(), r.Archived)
	}
	assert.True(s.T(), got["ses_ret_worker"].OriginWorker)
	assert.False(s.T(), got["ses_ret_worker"].Parented)
	assert.True(s.T(), got["ses_ret_sub"].Parented)
	assert.False(s.T(), got["ses_ret_sub"].OriginWorker)
	assert.False(s.T(), got["ses_ret_worker"].LastActivity.IsZero(),
		"activity timestamp must project for eviction ordering")

	for _, id := range []string{"ses_ret_worker", "ses_ret_sub"} {
		ok, err := s.store.IsWorkerSession(ctx, wsID, id)
		require.NoError(s.T(), err)
		assert.True(s.T(), ok, "re-verification must agree for %s", id)
	}
	for _, id := range []string{"ses_ret_user", "ses_ret_dead", "ses_ret_archived", "ses_ret_absent"} {
		ok, err := s.store.IsWorkerSession(ctx, wsID, id)
		require.NoError(s.T(), err)
		assert.False(s.T(), ok, "re-verification must refuse %s", id)
	}
}

// TestListRoutineSessions_IsRoutineSession_CountSessionClasses (S8,
// inventory-A G2): the preserved-routine retention projection lists
// ONLY origin='routine' kind='session' rows (live, unarchived,
// parent-less); the re-verification agrees row-by-row; and the quota
// surface's class census counts each class with the SAME predicate its
// retainer enforces.
func (s *StoreIntegrationSuite) TestListRoutineSessions_IsRoutineSession_CountSessionClasses() {
	ctx := context.Background()
	wsID := s.newWorkspaceID()
	now := time.Now().UTC()
	old := now.Add(-48 * time.Hour)
	older := now.Add(-72 * time.Hour)

	seed := func(id, parent string, lastMsg *time.Time) {
		_, err := s.pool.Exec(ctx, `
			INSERT INTO session_index (workspace_id, session_id, parent_session_id, last_message_at, created_at, updated_at)
			VALUES ($1, $2, NULLIF($3, ''), $4, now(), now())`,
			wsID, id, parent, lastMsg)
		s.Require().NoError(err)
	}
	mark := func(id, origin, kind string) {
		s.Require().NoError(s.store.RecordSessionOrigin(ctx, &SessionOriginRow{
			SessionID: id, WorkspaceID: wsID, Origin: origin, Kind: kind, Title: "r", CreatedAt: now,
		}))
	}
	seed("ses_rt_new", "", &old)
	mark("ses_rt_new", "routine", "session")
	seed("ses_rt_old", "", &older)
	mark("ses_rt_old", "routine", "session")
	seed("ses_rt_carrier", "", &old) // a delete in flight — not preserved
	mark("ses_rt_carrier", "routine", "carrier")
	seed("ses_rt_archived", "", &old)
	mark("ses_rt_archived", "routine", "session")
	seed("ses_rt_dead", "", &old)
	mark("ses_rt_dead", "routine", "session")
	seed("ses_rt_worker", "", &old)
	mark("ses_rt_worker", "worker", "session")
	seed("ses_rt_sub", "ses_rt_new", &old) // a subagent of a routine session
	seed("ses_rt_user", "", &old)
	_, err := s.pool.Exec(ctx, `UPDATE session_index SET archived = true WHERE workspace_id = $1 AND session_id = 'ses_rt_archived'`, wsID)
	s.Require().NoError(err)
	_, err = s.pool.Exec(ctx, `UPDATE session_index SET deleted_at = now() WHERE workspace_id = $1 AND session_id = 'ses_rt_dead'`, wsID)
	s.Require().NoError(err)

	rows, err := s.store.ListRoutineSessions(ctx, wsID)
	s.Require().NoError(err)
	s.Require().Len(rows, 2, "only the two live, unarchived, preserved routine sessions list")
	s.Equal("ses_rt_old", rows[0].SessionID, "oldest activity first")
	s.Equal("ses_rt_new", rows[1].SessionID)
	for _, r := range rows {
		s.True(r.OriginRoutine)
		s.False(r.Parented)
		s.False(r.Archived)
		s.False(r.LastActivity.IsZero())
		s.False(r.UpdatedAt.IsZero())
	}

	for _, id := range []string{"ses_rt_new", "ses_rt_old"} {
		ok, err := s.store.IsRoutineSession(ctx, wsID, id)
		s.Require().NoError(err)
		s.True(ok, "re-verification must agree for %s", id)
	}
	for _, id := range []string{"ses_rt_carrier", "ses_rt_archived", "ses_rt_dead", "ses_rt_worker", "ses_rt_sub", "ses_rt_user", "ses_rt_absent"} {
		ok, err := s.store.IsRoutineSession(ctx, wsID, id)
		s.Require().NoError(err)
		s.False(ok, "re-verification must refuse %s", id)
	}

	wss, err := s.store.ListRoutineSessionWorkspaces(ctx)
	s.Require().NoError(err)
	s.Contains(wss, wsID)

	c, err := s.store.CountSessionClasses(ctx, wsID)
	s.Require().NoError(err)
	s.Equal(2, c.PreservedRoutines, "the routine count matches the routine retention projection")
	workers, err := s.store.ListWorkerSessions(ctx, wsID)
	s.Require().NoError(err)
	s.Equal(len(workers), c.RetainedWorkers, "the worker count matches the worker retention projection")
	s.Equal(2, c.RetainedWorkers, "the origin worker and the parented subagent")
}

// TestTriggerStatementCacheRotation_Class26IsOneShot pins the physical
// root cause of the 2026-10-30 22:00-22:40 v0.44.11 live-fire (trigger
// 5da42f34, "v04411-release-watch", created post-#1995): per-id fetch /
// update / delete 500ed ("failed to fetch trigger" / "failed to delete
// trigger") through the rollout window while LIST read the same row
// fine, and everything healed first-try once the rollout settled.
//
// Mechanism, recreated on real PG with the exact live row shape: pgx
// prepares and caches per-id statements server-side; when a rollout
// rotates those statements away behind the client's back (statement-
// pooler recycle / failover-side DEALLOCATE), the next execution of the
// cached statement fails ONCE with SQLSTATE 26000 "prepared statement
// \"stmtcache_…\" does not exist" — a deterministic-LOOKING code the
// #1995 classifier let through un-retried (08/53/57/58 + net.Error
// only), turning a per-(connection, statement) one-shot blip into the
// hard 500s. The immediate re-run re-prepares and succeeds — which is
// precisely why the handler-level single retry is the correct fix, and
// why LIST (whose statement had been revalidated on the connections it
// landed on) kept working. The row's creation time was a red herring:
// the failure is condition-dependent, not row-shape-dependent.
func (s *StoreIntegrationSuite) TestTriggerStatementCacheRotation_Class26IsOneShot() {
	ctx := context.Background()
	now := time.Now()

	// The exact live row shape: cron */5 with NO tz key, the inline
	// marker-file gate script, autoDisableAfter 12.
	trigID := uuid.New().String()
	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: trigID, OwnerType: "user", OwnerID: "u1",
		Name: "v04411-release-watch", Enabled: true, SourceType: "cron",
		SourceConfig:     json.RawMessage(`{"expr":"*/5 * * * *"}`),
		ScriptLanguage:   "python",
		ScriptHandler:    "import json, subprocess, os\nMARKER = '/tmp/opencode/v04411-deploy-fired.marker'\nRUN_ID = '41131334216'\n\ndef handler(input):\n    return {'proceed': False, 'vars': {}}",
		AutoDisableAfter: 12, NextFireAt: &now,
		CreatedAt: now, UpdatedAt: now,
	}))

	// Pin ONE dedicated session so the cached statement and the
	// server-side rotation share it — and so the poisoned client-side
	// cache never returns to the suite's shared pool (DEALLOCATE is
	// session-scoped; the conn is closed, not released).
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres:testpass@localhost:5433/llmsafespaces_test?sslmode=disable"
	}
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(s.T(), err)
	defer conn.Close(ctx)
	getStmt := func() error {
		rows, err := conn.Query(ctx, `SELECT `+triggerSelectColumns+`
			FROM triggers WHERE id = $1 AND owner_type = $2 AND owner_id = $3`,
			trigID, "user", "u1")
		if err != nil {
			return err
		}
		defer rows.Close()
		_, scanErr := scanTriggerRows(rows)
		return scanErr
	}
	for i := 0; i < 3; i++ {
		require.NoError(s.T(), getStmt(), "warm the cached per-id statement")
	}

	// Server-side statement rotation, behind pgx's cache: what a pooler
	// recycle or a failover-side session reset does during a rollout.
	_, err = conn.Exec(ctx, "DEALLOCATE ALL")
	require.NoError(s.T(), err)

	// The incident error, verbatim class: SQLSTATE 26000.
	err = getStmt()
	require.Error(s.T(), err, "the rotated cached statement must fail on next use")
	var pgErr *pgconn.PgError
	require.ErrorAs(s.T(), err, &pgErr)
	s.Equal("26000", pgErr.Code)
	s.Contains(pgErr.Message, "prepared statement")

	// ONE-SHOT: the immediate re-run re-prepares and succeeds — the
	// empirical basis for retrying class 26 at the handler layer.
	require.NoError(s.T(), getStmt(), "the very next execution must heal (re-prepare)")

	// And the pool-level per-id read is unaffected end-to-end.
	got, err := s.store.GetTrigger(ctx, "user", "u1", trigID)
	require.NoError(s.T(), err)
	s.Equal(trigID, got.ID)
}

// --- GetWorkflowPolicy (the run-id routes' owner resolution) ---------------

// TestGetWorkflowPolicy_OwnerRoundTrip pins the real SQL behind
// WorkflowsHandler.authorizeRun (tsk-tinted-pamphlet-refrains, #2649):
// the /me/runs/:runId routes resolve a run's owner with this verb and
// compare owner_type against types.WorkflowOwnerUser / WorkflowOwnerOrg.
// A column swap, a scan-order drift or an owner_type spelling change
// here is a silent 404 for every owner (or a wrong-owner admit); the
// handler tests run against a mock of this verb, so only this suite can
// see it.
func (s *StoreIntegrationSuite) TestGetWorkflowPolicy_OwnerRoundTrip() {
	ctx := context.Background()
	now := time.Now()

	userWF := uuid.New().String()
	require.NoError(s.T(), s.store.CreateWorkflow(ctx, &WorkflowRow{
		ID: userWF, OwnerType: types.WorkflowOwnerUser, OwnerID: "policy-user",
		Name: "policy-user-wf", Slug: "policy-user-wf", SpecYAML: "x", SpecJSON: json.RawMessage(`{}`),
		Status: "active", OnMissingWorkspace: "create", CreatedAt: now, UpdatedAt: now,
	}))
	orgWF := uuid.New().String()
	require.NoError(s.T(), s.store.CreateWorkflow(ctx, &WorkflowRow{
		ID: orgWF, OwnerType: types.WorkflowOwnerOrg, OwnerID: "policy-org",
		Name: "policy-org-wf", Slug: "policy-org-wf", SpecYAML: "x", SpecJSON: json.RawMessage(`{}`),
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}))

	onMissing, ownerType, ownerID, err := s.store.GetWorkflowPolicy(ctx, userWF)
	require.NoError(s.T(), err)
	s.Equal(types.WorkflowOwnerUser, ownerType, "user-owned workflow: owner_type must be the constant authorizeRun switches on")
	s.Equal("policy-user", ownerID, "user-owned workflow: owner_id round-trips")
	s.Equal("create", onMissing, "on_missing_workspace round-trips (not swapped with an owner column)")

	onMissing, ownerType, ownerID, err = s.store.GetWorkflowPolicy(ctx, orgWF)
	require.NoError(s.T(), err)
	s.Equal(types.WorkflowOwnerOrg, ownerType, "org-owned workflow: owner_type must be the constant authorizeRun switches on")
	s.Equal("policy-org", ownerID, "org-owned workflow: owner_id is the org id IsOrgAdmin is asked about")
	s.Equal("abort", onMissing, "unset on_missing_workspace defaults to abort")
}

// TestGetWorkflowPolicy_MissingRow_ErrNotFound pins the sentinel
// authorizeRun maps to 404: a missing workflow must be ErrNotFound (a
// raw pgx.ErrNoRows would surface as 500 on the run routes).
func (s *StoreIntegrationSuite) TestGetWorkflowPolicy_MissingRow_ErrNotFound() {
	_, _, _, err := s.store.GetWorkflowPolicy(context.Background(), uuid.New().String())
	s.Require().ErrorIs(err, ErrNotFound)
}
