// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// tsk-fallow-pamphlet-pearls item 1b (scope addition from the
// dup-create-409 predecessor, /exchange/handoff-dup-create-409.md): the
// trigger UPDATE path — a rename onto a colliding name — answers the
// opaque 500 {"error":"failed to update trigger"} because
// UpdateTrigger's store error flows to respondStoreFault untouched,
// while the create path (tsk-mossy-toolbar-recants, PR #2294) and the
// workflow handler's UPDATE arm (workflows.go isWorkflowUniqueViolation)
// classify the same owner-scoped unique violation into a descriptive
// 409. This pins the trigger update arm to that vocabulary.
//
// Born-red contract (2026-12-12):
//   - every update shape (cron/webhook × routine/workflow-target) that
//     renames one trigger onto another's owner-scoped name answers 409
//     with the create path's duplicate vocabulary;
//   - the collision is classified FROM the update store error (the
//     SQLSTATE-23505 PgError surfaces through updateTriggerRow's
//     transient-retry wrapper verbatim — the retry never fires on a
//     constraint violation), no pre-check read is added;
//   - a fresh-name rename still answers 200 with the renamed row, a
//     rename onto the row's OWN current name stays a legal no-op
//     (Postgres never conflicts a row with itself), and case-variant
//     names stay distinct (the case-sensitive collision semantics the
//     create path pins as documented, not changed);
//   - the pod-automation delegation (PUT /internal/v1/automation/
//     triggers/:id → UserUpdate) carries the 409 and its message
//     through unchanged.

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

// updateCollisionStore models the ONE constraint the real Postgres
// store enforces on trigger INSERTs and UPDATEs —
// triggers_owner_name_uniq UNIQUE (owner_type, owner_id, name),
// migration 000016 — on BOTH write verbs, with Postgres's update
// semantics: the unique index never conflicts a row with itself, so a
// rename collides only with a DIFFERENT row in the same owner scope.
// The shared mockTriggerStore stays untouched (existing tests keep
// their insert-anything shape); this wrapper adds only the constraint
// model, surfacing the violation exactly as pgx does from the real
// pool.
type updateCollisionStore struct {
	*mockTriggerStore
}

func newUpdateCollisionStore() *updateCollisionStore {
	return &updateCollisionStore{mockTriggerStore: newMockTriggerStore()}
}

// nameTaken reports whether another row (any row except exceptID) in
// the same owner scope already holds the name.
func (s *updateCollisionStore) nameTaken(ownerType, ownerID, name, exceptID string) bool {
	for _, r := range s.triggers {
		if r.ID != exceptID && r.OwnerType == ownerType && r.OwnerID == ownerID && r.Name == name {
			return true
		}
	}
	return false
}

func (s *updateCollisionStore) CreateTrigger(ctx context.Context, row *wf.TriggerRow) error {
	if s.nameTaken(row.OwnerType, row.OwnerID, row.Name, "") {
		return &pgconn.PgError{
			Code:           "23505",
			ConstraintName: "triggers_owner_name_uniq",
			Message:        `duplicate key value violates unique constraint "triggers_owner_name_uniq"`,
		}
	}
	return s.mockTriggerStore.CreateTrigger(ctx, row)
}

func (s *updateCollisionStore) UpdateTrigger(ctx context.Context, ownerType, ownerID, triggerID string, upd *wf.TriggerUpdate) (*wf.TriggerRow, error) {
	if upd.Name != nil && s.nameTaken(ownerType, ownerID, *upd.Name, triggerID) {
		return nil, &pgconn.PgError{
			Code:           "23505",
			ConstraintName: "triggers_owner_name_uniq",
			Message:        `duplicate key value violates unique constraint "triggers_owner_name_uniq"`,
		}
	}
	return s.mockTriggerStore.UpdateTrigger(ctx, ownerType, ownerID, triggerID, upd)
}

// TestTriggerUpdate_DuplicateName409_AllShapes is the class-level
// regression pin for the update arm: every shape the create-side story
// covered (source cron|webhook × target routine|workflow) answers the
// descriptive 409 when a rename lands on another trigger's
// owner-scoped name. Each row's two creates are the happy path (both
// fresh names must land first, unaffected by the fix).
func TestTriggerUpdate_DuplicateName409_AllShapes(t *testing.T) {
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
			store := newUpdateCollisionStore()
			// The workflow-target shapes resolve their target at create
			// (the 35597973572 contract ruling) — seed the row.
			store.workflows["wf_123"] = &wf.WorkflowRow{ID: "wf_123", OwnerType: "user", OwnerID: "test-user"}
			r := setupTriggerRouter(t, store, quota0(), &mockEncryptor{})

			mk := func(name string) map[string]any {
				body := map[string]any{
					"name":       name,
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
				return body
			}

			createID := func(name string) string {
				w := doTriggerRequest(t, r, "POST", "/api/v1/me/triggers", mk(name))
				require.Equal(t, http.StatusCreated, w.Code, "fresh-name create %q: %s", name, w.Body.String())
				var resp map[string]any
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
				// Webhook creates wrap the trigger (webhookUrl envelope);
				// cron creates return the bare trigger.
				trig, ok := resp["trigger"].(map[string]any)
				if !ok {
					trig = resp
				}
				id, _ := trig["id"].(string)
				require.NotEmpty(t, id, "create response carries the trigger id: %s", w.Body.String())
				return id
			}

			// Two fresh names land first (the happy path).
			createID("blocked-name")
			renamedID := createID("renamed-trigger")

			// Rename onto the blocker's name: the real store answers the
			// triggers_owner_name_uniq violation; the handler must
			// surface the create path's 409 vocabulary, not the opaque
			// 500 "failed to update trigger".
			w := doTriggerRequest(t, r, "PUT", "/api/v1/me/triggers/"+renamedID, map[string]any{"name": "blocked-name"})
			require.Equal(t, http.StatusConflict, w.Code, "rename onto a colliding name must be 409, body: %s", w.Body.String())
			var resp map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
			assert.Equal(t, "a trigger with this name or slug already exists", resp["error"])
		})
	}
}

// TestTriggerUpdate_NameCollision_NonCollidingRenames pins the update
// arms the 409 must NOT swallow: a fresh-name rename answers 200 with
// the renamed row; a rename onto the row's OWN current name is a legal
// no-op (the unique index never conflicts a row with itself); and the
// collision stays case-SENSITIVE (byte-equal unique index) — a
// case-variant of a held name renames cleanly while the byte-equal
// repeat conflicts. Documented semantics, not changed here (the
// create-side case pin is TestTriggerCreate_NameCollision_CaseVariantSucceeds).
func TestTriggerUpdate_NameCollision_NonCollidingRenames(t *testing.T) {
	store := newUpdateCollisionStore()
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
	createID := func(name string) string {
		w := doTriggerRequest(t, r, "POST", "/api/v1/me/triggers", mk(name))
		require.Equal(t, http.StatusCreated, w.Code, "create %q: %s", name, w.Body.String())
		var resp map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		id, _ := resp["id"].(string)
		require.NotEmpty(t, id)
		return id
	}

	_ = createID("Case-Check") // the held name
	id := createID("plain-name")

	rename := func(name string) map[string]any {
		w := doTriggerRequest(t, r, "PUT", "/api/v1/me/triggers/"+id, map[string]any{"name": name})
		require.Equal(t, http.StatusOK, w.Code, "rename to %q: %s", name, w.Body.String())
		var resp map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		return resp
	}

	// Fresh name: 200, the row answers renamed.
	assert.Equal(t, "fresh-name", rename("fresh-name")["name"])

	// The row's OWN current name: a legal no-op (Postgres never
	// conflicts a row with itself), still 200.
	assert.Equal(t, "fresh-name", rename("fresh-name")["name"])

	// Case variant of the held name: byte-distinct, renames cleanly.
	assert.Equal(t, "case-check", rename("case-check")["name"])

	// The byte-equal repeat of the held name is the collision the 409
	// answers.
	w := doTriggerRequest(t, r, "PUT", "/api/v1/me/triggers/"+id, map[string]any{"name": "Case-Check"})
	require.Equal(t, http.StatusConflict, w.Code, "byte-equal rename conflicts: %s", w.Body.String())
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "a trigger with this name or slug already exists", resp["error"])
}

// TestPodAutomation_TriggerUpdateDuplicateName409 pins the surface the
// live exercise's sibling finding names: the pod automation delegation
// (the MCP trigger_update path, PUT /internal/v1/automation/triggers/:id
// → UserUpdate) must carry the 409 and its message through unchanged.
func TestPodAutomation_TriggerUpdateDuplicateName409(t *testing.T) {
	r, trigStore, _ := newAutomationRouter(t, automationReviewer(), automationLookup())

	createID := func(name string) string {
		w := doAutomation(t, r, "POST", "/internal/v1/automation/triggers", "tok", `{
			"workspaceID":"ws-1",
			"name":"`+name+`",
			"sourceType":"cron",
			"sourceConfig":{"expr":"5 * * * *"},
			"prompt":"summarize the day"
		}`)
		require.Equal(t, http.StatusCreated, w.Code, "automation create %q: %s", name, w.Body.String())
		var resp map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		id, _ := resp["id"].(string)
		require.NotEmpty(t, id, "automation create response carries the trigger id: %s", w.Body.String())
		return id
	}

	_ = createID("nightly-report") // the held name
	id := createID("morning-report")

	// The rename onto the held name: the real store answers the
	// triggers_owner_name_uniq violation; the mock surfaces it verbatim
	// (updateErr models exactly the constraint the rename hits).
	trigStore.updateErr = &pgconn.PgError{
		Code:           "23505",
		ConstraintName: "triggers_owner_name_uniq",
		Message:        `duplicate key value violates unique constraint "triggers_owner_name_uniq"`,
	}
	w := doAutomation(t, r, "PUT", "/internal/v1/automation/triggers/"+id, "tok", `{"name":"nightly-report","workspaceID":"ws-1"}`)
	require.Equal(t, http.StatusConflict, w.Code, "automation-surface duplicate rename: %s", w.Body.String())
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "a trigger with this name or slug already exists", resp["error"])
}
