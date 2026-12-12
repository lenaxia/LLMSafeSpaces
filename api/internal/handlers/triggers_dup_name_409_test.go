// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// tsk-mossy-toolbar-recants — duplicate-name trigger create answers a
// descriptive 409 (workflow-side parity) instead of the opaque
// 500 {"error":"failed to create trigger"}.
//
// Born-red contract (2026-12-12 live exercise, REPORT.md §Bugs 2 /
// ERROR-MESSAGES.md item 1):
//   - every create shape (cron/webhook × routine/workflow-target) that
//     collides on the owner-scoped trigger name answers 409 with the
//     workflow handler's duplicate vocabulary;
//   - the collision is classified FROM the store error (the Postgres
//     unique-violation code, SQLSTATE 23505 on triggers_owner_name_uniq)
//     — no pre-check read is added;
//   - the case-sensitivity of the collision is pinned as documented
//     behavior (NOT changed): two names differing only in case both
//     create;
//   - the workflow-side 409 is pinned green (no regression) and the
//     fresh-name happy path stays green.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

// collisionStore wraps the shared trigger mock and emulates the ONE
// constraint the real Postgres store enforces on trigger inserts:
// triggers_owner_name_uniq UNIQUE (owner_type, owner_id, name)
// (migration 000016). A byte-equal name within the owner scope answers
// the SQLSTATE-23505 PgError exactly as pgx surfaces it from the real
// pool — so the handler-level tests exercise the classification the
// production store produces, not a hand-picked error shape. The shared
// mockTriggerStore stays untouched: existing tests keep their insert-
// anything shape; this wrapper adds only the constraint model.
type collisionStore struct {
	*mockTriggerStore
	seen map[string]bool
}

func newCollisionStore() *collisionStore {
	return &collisionStore{mockTriggerStore: newMockTriggerStore(), seen: map[string]bool{}}
}

func (s *collisionStore) CreateTrigger(ctx context.Context, row *wf.TriggerRow) error {
	key := row.OwnerType + "\x00" + row.OwnerID + "\x00" + row.Name
	if s.seen[key] {
		return &pgconn.PgError{
			Code:           "23505",
			ConstraintName: "triggers_owner_name_uniq",
			Message:        `duplicate key value violates unique constraint "triggers_owner_name_uniq"`,
		}
	}
	s.seen[key] = true
	return s.mockTriggerStore.CreateTrigger(ctx, row)
}

// TestTriggerCreate_DuplicateName409_AllShapes is the class-level
// regression pin: every create shape the live exercise reproduced the
// opaque 500 on — source (cron|webhook) × target (routine|workflow) —
// answers the descriptive 409. Each row also pins the fresh-name create
// succeeding first (the happy path is unaffected by the fix).
func TestTriggerCreate_DuplicateName409_AllShapes(t *testing.T) {
	tests := []struct {
		name   string
		source string
		target map[string]any
	}{
		{"cron routine", "cron", map[string]any{"workspaceId": "ws-1", "prompt": "summarize the day"}},
		{"webhook routine", "webhook", map[string]any{"workspaceId": "ws-1", "prompt": "summarize the day"}},
		{"cron workflow target", "cron", map[string]any{"workflowId": "wf_123"}},
		{"webhook workflow target", "webhook", map[string]any{"workflowId": "wf_123"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newCollisionStore()
			// The workflow-target shapes resolve their target at create
			// (the 35597973572 contract ruling) — seed the row.
			store.workflows["wf_123"] = &wf.WorkflowRow{ID: "wf_123", OwnerType: "user", OwnerID: "test-user"}
			r := setupTriggerRouter(t, store, quota0(), &mockEncryptor{})

			body := map[string]any{
				"name":       "dup-name-check",
				"sourceType": tt.source,
			}
			if tt.source == "cron" {
				body["sourceConfig"] = map[string]any{"expr": "0 2 * * *", "tz": "UTC"}
			} else {
				body["sourceConfig"] = map[string]any{}
			}
			for k, v := range tt.target {
				body[k] = v
			}

			// Fresh-name create still succeeds (AC: happy path untouched).
			w := doTriggerRequest(t, r, "POST", "/api/v1/me/triggers", body)
			require.Equal(t, http.StatusCreated, w.Code, "fresh-name create: %s", w.Body.String())

			// The byte-equal name again — the store answers the
			// triggers_owner_name_uniq violation; the handler must
			// surface the workflow-side 409 vocabulary, not the opaque
			// 500 "failed to create trigger".
			w = doTriggerRequest(t, r, "POST", "/api/v1/me/triggers", body)
			require.Equal(t, http.StatusConflict, w.Code, "duplicate-name create must be 409, body: %s", w.Body.String())
			var resp map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
			assert.Equal(t, "a trigger with this name or slug already exists", resp["error"])
		})
	}
}

// TestTriggerCreate_NameCollision_CaseVariantSucceeds pins the
// case-SENSITIVE collision semantics as documented behavior (not
// changed by this story): the name check allows uppercase and the
// unique index compares byte-equal, so "Case-Check" and "case-check"
// are two distinct creatable names — while the byte-equal repeat still
// conflicts.
func TestTriggerCreate_NameCollision_CaseVariantSucceeds(t *testing.T) {
	store := newCollisionStore()
	r := setupTriggerRouter(t, store, quota0(), &mockEncryptor{})

	mk := func(name string) map[string]any {
		return map[string]any{
			"name":         name,
			"sourceType":   "cron",
			"sourceConfig": map[string]any{"expr": "0 2 * * *", "tz": "UTC"},
			"workspaceId":  "ws-1",
			"prompt":       "p",
		}
	}

	w := doTriggerRequest(t, r, "POST", "/api/v1/me/triggers", mk("Case-Check"))
	require.Equal(t, http.StatusCreated, w.Code, "first case variant creates: %s", w.Body.String())

	// Differing only in case: BOTH creatable (case-sensitive collision,
	// documented not changed).
	w = doTriggerRequest(t, r, "POST", "/api/v1/me/triggers", mk("case-check"))
	require.Equal(t, http.StatusCreated, w.Code, "case-variant name creates: %s", w.Body.String())

	// The byte-equal repeat is the collision the 409 answers.
	w = doTriggerRequest(t, r, "POST", "/api/v1/me/triggers", mk("case-check"))
	require.Equal(t, http.StatusConflict, w.Code, "byte-equal repeat conflicts: %s", w.Body.String())
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "a trigger with this name or slug already exists", resp["error"])
}

// TestIsTriggerNameCollision unit-tests the classification with
// synthetic constraint-violation errors: the verdict must come from
// the store error's SQLSTATE (23505 unique violation), reachable
// through wraps and the legacy driver shape — never from a pre-check
// read (none exists).
func TestIsTriggerNameCollision(t *testing.T) {
	pg := func(code string) error {
		return &pgconn.PgError{Code: code, Message: "synthetic pg error"}
	}
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"unique violation 23505", pg("23505"), true},
		{"unique violation wrapped by a store seam", fmt.Errorf("insert trigger: %w", pg("23505")), true},
		{"legacy driver shape exposing SQLState", &fakeSQLStateError{code: "23505"}, true},
		{"foreign-key violation 23503", pg("23503"), false},
		{"check violation 23514", pg("23514"), false},
		{"syntax error 42601", pg("42601"), false},
		{"generic error", errors.New("something"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, isTriggerNameCollision(tt.err))
		})
	}
}

// fakeSQLStateError models the non-*pgconn.PgError shape the classifier
// also accepts (any error exposing SQLState() — the same legacy-driver
// tolerance the imagefactory's isUniqueViolation documents).
type fakeSQLStateError struct{ code string }

func (e *fakeSQLStateError) SQLState() string { return e.code }

func (e *fakeSQLStateError) Error() string { return "synthetic legacy-driver error " + e.code }

// TestWorkflowCreate_DuplicateName409_Unchanged pins the workflow-side
// 409 (previously unpinned) so the trigger side adopting the same
// vocabulary cannot regress it: the handler's EXISTING classification
// answers the workflow duplicate with the message the trigger side now
// mirrors. Green before and after this change.
func TestWorkflowCreate_DuplicateName409_Unchanged(t *testing.T) {
	store := newMockWorkflowStore()
	r := setupWorkflowRouter(t, store, &mockQuotaChecker{values: map[string]int{}})

	// The real store surfaces the owner-scoped name/slug unique
	// constraint (SQLSTATE 23505, message carrying "duplicate ...
	// unique"); the mock surfaces the same error verbatim.
	store.createErr = &pgconn.PgError{
		Code:    "23505",
		Message: `duplicate key value violates unique constraint "workflows_owner_name_uniq"`,
	}

	validSpec := `{"nodes":[{"id":"start","type":"script","data":{"language":"python","handler":"def handler(i): return {}"}}],"edges":[]}`
	w := doWFRequest(t, r, "POST", "/api/v1/me/workflows", map[string]any{
		"name":     "dup-workflow",
		"specYaml": validSpec,
	})
	require.Equal(t, http.StatusConflict, w.Code, "workflow duplicate-name 409: %s", w.Body.String())
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "a workflow with this name or slug already exists", resp["error"])
}

// TestPodAutomation_TriggerCreateDuplicateName409 pins the surface the
// live exercise reproduced the opaque 500 on: the pod automation
// delegation (the MCP trigger_create path) must carry the 409 and its
// message through unchanged.
func TestPodAutomation_TriggerCreateDuplicateName409(t *testing.T) {
	r, trigStore, _ := newAutomationRouter(t, automationReviewer(), automationLookup())

	// First create lands (the resolved owner's fresh name).
	w := doAutomation(t, r, "POST", "/internal/v1/automation/triggers", "tok", `{
		"workspaceID":"ws-1",
		"name":"nightly-report",
		"sourceType":"cron",
		"sourceConfig":{"expr":"5 * * * *"},
		"prompt":"summarize the day"
	}`)
	require.Equal(t, http.StatusCreated, w.Code, "body: %s", w.Body.String())

	// The same name again: the real store answers the
	// triggers_owner_name_uniq violation; the mock surfaces it verbatim
	// (createErr models exactly the constraint the second insert hits).
	trigStore.createErr = &pgconn.PgError{
		Code:           "23505",
		ConstraintName: "triggers_owner_name_uniq",
		Message:        `duplicate key value violates unique constraint "triggers_owner_name_uniq"`,
	}
	w = doAutomation(t, r, "POST", "/internal/v1/automation/triggers", "tok", `{
		"workspaceID":"ws-1",
		"name":"nightly-report",
		"sourceType":"cron",
		"sourceConfig":{"expr":"5 * * * *"},
		"prompt":"summarize the day"
	}`)
	require.Equal(t, http.StatusConflict, w.Code, "automation-surface duplicate create: %s", w.Body.String())
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "a trigger with this name or slug already exists", resp["error"])
}

// quota0 is the empty-quota checker the surrounding tests use
// (GetInt → 0 → unlimited).
func quota0() *mockQuotaChecker {
	return &mockQuotaChecker{values: map[string]int{}}
}
