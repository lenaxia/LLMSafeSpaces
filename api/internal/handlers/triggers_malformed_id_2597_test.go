// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// #2597: a malformed trigger id is a client error, never a 500.
//
// triggers.id and webhooks.trigger_id are uuid columns. A path id that
// is not a UUID ("null", "abc") can never name a row, but PostgreSQL
// fails the statement with SQLSTATE 22P02 (invalid_text_representation)
// — a deterministic store error that is not ErrNotFound, so every
// trigger verb answered 500 "failed to fetch trigger" and the public
// hook receiver answered 500 "failed to fetch webhook". The nightly's
// #1452 row hit exactly this (it read a wrapped webhook-create
// response's `.id` as "null" and POSTed /me/triggers/null/rotate-secret):
// the 500 looked like a server fault and hid the harness bug. These
// pins assert the 22P02 arm answers 404 like an unknown id, without a
// logged 5xx, and that other deterministic faults still 500.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/types"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

// errMalformedUUID is the exact error PostgreSQL returns for
// `WHERE id = $1` with $1 = "null" against a uuid column.
var errMalformedUUID = &pgconn.PgError{
	Code:    "22P02",
	Message: `invalid input syntax for type uuid: "null"`,
}

func TestTriggerVerbs_MalformedID_404Not500_2597(t *testing.T) {
	cases := []struct {
		name   string
		method string
		path   string
		body   map[string]any
		arm    func(s *flakyTriggerStore)
	}{
		{"rotate-secret", "POST", "/api/v1/me/triggers/null/rotate-secret", nil,
			func(s *flakyTriggerStore) { s.getErrs = []error{errMalformedUUID} }},
		{"get", "GET", "/api/v1/me/triggers/null", nil,
			func(s *flakyTriggerStore) { s.getErrs = []error{errMalformedUUID} }},
		{"fires", "GET", "/api/v1/me/triggers/null/fires", nil,
			func(s *flakyTriggerStore) { s.getErrs = []error{errMalformedUUID} }},
		{"update", "PUT", "/api/v1/me/triggers/null", map[string]any{"enabled": false},
			func(s *flakyTriggerStore) { s.getErrs = []error{errMalformedUUID} }},
		{"delete", "DELETE", "/api/v1/me/triggers/null", nil,
			func(s *flakyTriggerStore) { s.deleteErrs = []error{errMalformedUUID} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newFlakyTriggerStore()
			tc.arm(store)
			logger := &triggerFaultLogger{}
			r := setupTransientTriggerRouter(t, store, logger)

			w := doTriggerRequest(t, r, tc.method, tc.path, tc.body)
			assert.Equal(t, http.StatusNotFound, w.Code, "body: %s", w.Body.String())
			assert.NotContains(t, w.Body.String(), "failed to", "a malformed id must read as not-found, not a store fault")
			assert.Equal(t, 0, logger.errorCount(), "a client error must not log a 5xx fault")
			// 22P02 is deterministic: never retried.
			assert.LessOrEqual(t, store.getCalls+store.deleteCalls, 1)
		})
	}
}

// The mapping is exactly 22P02 — other deterministic faults keep the
// honest, logged 500 (the #1995 diagnosability contract).
func TestTriggerVerbs_OtherDeterministicFault_Still500_2597(t *testing.T) {
	store := newFlakyTriggerStore()
	store.getErrs = []error{&pgconn.PgError{Code: "42P01", Message: `relation "triggers" does not exist`}}
	logger := &triggerFaultLogger{}
	r := setupTransientTriggerRouter(t, store, logger)

	w := doTriggerRequest(t, r, "POST", "/api/v1/me/triggers/00000000-0000-4000-8000-000000000001/rotate-secret", nil)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, 1, logger.errorCount())
}

// malformedHookStore answers the receiver's first lookup with 22P02.
type malformedHookStore struct {
	*mockWebhookReceiverStore
}

func (m *malformedHookStore) GetWebhookByTriggerID(_ context.Context, _ string) (*wf.WebhookRow, error) {
	return nil, errMalformedUUID
}

func TestWebhookReceiver_MalformedID_404Not500_2597(t *testing.T) {
	store := &malformedHookStore{newMockWebhookReceiverStore()}
	r := setupWebhookRouter(t, store, &mockDecryptor{secret: "s"})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/hooks/not-a-uuid", strings.NewReader(`{"x":1}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusNotFound, w.Code, "body: %s", w.Body.String())
	assert.Contains(t, w.Body.String(), "webhook not found")
}

// Review r0 (#2674): the same 22P02 class through BODY ids — a malformed
// workflowId reaches GetWorkflow (the create/update existence arm and
// the 0059 mapping fetch) and a malformed workspaceId reaches the
// existencer; both must answer the contract 400 like an unknown id,
// with no logged 5xx.
type malformedWSExistencer struct{}

func (malformedWSExistencer) WorkspaceExistsByID(_ context.Context, _ string) (bool, error) {
	return false, errMalformedUUID
}

func TestTriggerCreate_MalformedBodyIDs_400Not500_2597(t *testing.T) {
	cases := []struct {
		name, wantErr string
		body          map[string]any
	}{
		{"workflowId", "target workflow not found", map[string]any{
			"name": "m-wf", "sourceType": "cron",
			"sourceConfig": map[string]any{"expr": "0 3 * * *", "tz": "UTC"},
			"workflowId":   "null"}},
		{"workspaceId", "target workspace not found", map[string]any{
			"name": "m-ws", "sourceType": "cron",
			"sourceConfig": map[string]any{"expr": "0 3 * * *", "tz": "UTC"},
			"workspaceId":  "null", "prompt": "p"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newFlakyTriggerStore()
			store.getWorkflowErrs = []error{errMalformedUUID, errMalformedUUID, errMalformedUUID}
			logger := &triggerFaultLogger{}
			gin.SetMode(gin.TestMode)
			r := gin.New()
			h := NewUserTriggersHandler(store, &mockQuotaChecker{values: map[string]int{}}, &mockEncryptor{})
			h.SetLogger(logger)
			h.SetWorkspaceExistencer(malformedWSExistencer{})
			g := r.Group("/api/v1/me/triggers")
			g.Use(func(c *gin.Context) { c.Set("userID", "test-user"); c.Next() })
			g.POST("", h.UserCreate)

			w := doTriggerRequest(t, r, "POST", "/api/v1/me/triggers", tc.body)
			assert.Equal(t, http.StatusBadRequest, w.Code, "body: %s", w.Body.String())
			assert.Contains(t, w.Body.String(), tc.wantErr)
			assert.Equal(t, 0, logger.errorCount(), "a malformed body id must not log a 5xx fault")
		})
	}
}

// The production create path (ownership seam wired, PR #2644): a
// malformed workspaceId whose 22P02 surfaces through ResolveWorkspace
// answers the target 404, never a logged 5xx.
type malformedOwnership struct{}

func (malformedOwnership) ResolveWorkspace(_ context.Context, _ string) (*types.WorkspaceMetadata, error) {
	return nil, fmt.Errorf("resolve: %w", errMalformedUUID)
}

func (malformedOwnership) CheckOwnership(_ context.Context, _ string, _ *types.WorkspaceMetadata) error {
	return nil
}

func TestTriggerCreate_MalformedWorkspaceID_OwnershipSeam_404Not500_2597(t *testing.T) {
	store := newFlakyTriggerStore()
	logger := &triggerFaultLogger{}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := NewUserTriggersHandler(store, &mockQuotaChecker{values: map[string]int{}}, &mockEncryptor{})
	h.SetLogger(logger)
	h.SetWorkspaceOwnershipAuthorizer(malformedOwnership{})
	g := r.Group("/api/v1/me/triggers")
	g.Use(func(c *gin.Context) { c.Set("userID", "test-user"); c.Next() })
	g.POST("", h.UserCreate)

	w := doTriggerRequest(t, r, "POST", "/api/v1/me/triggers", map[string]any{
		"name": "m-own", "sourceType": "cron",
		"sourceConfig": map[string]any{"expr": "0 3 * * *", "tz": "UTC"},
		"workspaceId":  "null", "prompt": "p"})
	assert.Equal(t, http.StatusNotFound, w.Code, "body: %s", w.Body.String())
	assert.Contains(t, w.Body.String(), "target workspace not found")
	assert.Equal(t, 0, logger.errorCount())
}
