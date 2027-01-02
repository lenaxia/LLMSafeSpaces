// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// TestSetModel_LivePush_UpdatesExistingSessionModel is the fix pin
// (found live 2026-12-23): a workspace-level SetModel call must push
// the SAME resolved model into an already-running, non-archived
// session — not just the agent-level default (PatchConfig), which an
// existing session's own pinned model overrides. Before this fix, a
// session stuck on a since-deprecated free model stayed stuck through
// every SetModel call forever, even though the workspace default and
// the "current model" the UI read both correctly showed the new
// selection.
func TestSetModel_LivePush_UpdatesExistingSessionModel(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)
	const testPassword = "session-push-pw"

	listener, err := net.Listen("tcp", "127.0.0.1:4096")
	if err != nil {
		t.Skip("port 4096 not available")
	}
	srv := httptest.NewUnstartedServer(authEnforcingHandler(testPassword, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/model":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(v2ModelCatalog(t, `{"connected":["amazon-bedrock"],"all":[{"id":"amazon-bedrock","models":{"global.anthropic.claude-opus-5-5":{"id":"global.anthropic.claude-opus-5-5","name":"Claude Opus 5.5"}}}]}`)))
		case r.Method == http.MethodPatch && r.URL.Path == "/api/experimental/config":
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	srv.Listener = listener
	srv.Start()
	defer srv.Close()

	updater := &mockWSUpdater{ownerUserID: "user-1"}
	handler := newTestModelsHandler(testPassword)
	handler.SetModelStore(updater)

	var mu sync.Mutex
	var pushedSessions []string
	var pushedRef *session.ModelRef
	mock := &mockAdapter{
		listSessionsFn: func(context.Context, string, string) ([]session.Session, error) {
			return []session.Session{
				// Stuck on the dead free model — must be pushed.
				{ID: "ses_stuck", Model: &session.ModelRef{ID: "subq-savant-1.4-free", Provider: "opencode"}},
				// Archived — must NOT be pushed.
				{ID: "ses_archived", Archived: true, Model: &session.ModelRef{ID: "subq-savant-1.4-free", Provider: "opencode"}},
				// Already on the target model — pushing is a harmless
				// no-op either way, but the real fix skips it.
				{ID: "ses_already_correct", Model: &session.ModelRef{ID: "global.anthropic.claude-opus-5-5", Provider: "amazon-bedrock"}},
			}, nil
		},
		setSessionModelFn: func(_ context.Context, _, _, sessionID string, m *session.ModelRef) error {
			mu.Lock()
			defer mu.Unlock()
			pushedSessions = append(pushedSessions, sessionID)
			pushedRef = m
			return nil
		},
	}
	handler.SetSessionModelPusher(mock)

	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("userID", "user-1"); c.Next() })
	router.PUT("/api/v1/workspaces/:id/model", handler.SetModel)

	body, _ := json.Marshal(map[string]string{"model": "global.anthropic.claude-opus-5-5"})
	req := httptest.NewRequest(http.MethodPut, "/api/v1/workspaces/ws-1/model", bytes.NewBuffer(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Equal(t, true, resp["applied"])

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []string{"ses_stuck"}, pushedSessions,
		"only the non-archived session whose model actually differs must be pushed")
	require.NotNil(t, pushedRef)
	require.Equal(t, "global.anthropic.claude-opus-5-5", pushedRef.ID)
	require.Equal(t, "amazon-bedrock", pushedRef.Provider)
}

// TestSetModel_LivePush_NilPusher_NoOp pins the nil-safe default: a
// ModelsHandler with no SessionModelPusher wired (the pre-fix
// behavior, and any test/wiring that doesn't need this seam) must
// behave exactly as before — no panic, no change to the existing
// workspace-default + agent-config behavior.
func TestSetModel_LivePush_NilPusher_NoOp(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)
	const testPassword = "nil-pusher-pw"

	listener, err := net.Listen("tcp", "127.0.0.1:4096")
	if err != nil {
		t.Skip("port 4096 not available")
	}
	srv := httptest.NewUnstartedServer(authEnforcingHandler(testPassword, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/model":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(v2ModelCatalog(t, `{"connected":["amazon-bedrock"],"all":[{"id":"amazon-bedrock","models":{"global.anthropic.claude-opus-5-5":{"id":"global.anthropic.claude-opus-5-5","name":"Claude Opus 5.5"}}}]}`)))
		case r.Method == http.MethodPatch && r.URL.Path == "/api/experimental/config":
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	srv.Listener = listener
	srv.Start()
	defer srv.Close()

	updater := &mockWSUpdater{ownerUserID: "user-1"}
	handler := newTestModelsHandler(testPassword)
	handler.SetModelStore(updater)
	// No SetSessionModelPusher call — sessionModelPush stays nil.

	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("userID", "user-1"); c.Next() })
	router.PUT("/api/v1/workspaces/:id/model", handler.SetModel)

	body, _ := json.Marshal(map[string]string{"model": "global.anthropic.claude-opus-5-5"})
	req := httptest.NewRequest(http.MethodPut, "/api/v1/workspaces/ws-1/model", bytes.NewBuffer(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req) // must not panic

	require.Equal(t, http.StatusOK, w.Code)
	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Equal(t, true, resp["applied"])
}

// TestSetModel_LivePush_ListSessionsError_StillSucceeds pins the
// best-effort contract: a session-listing failure must not fail the
// SetModel request — the workspace default and agent config are
// already durably persisted by the time the live-session push runs.
func TestSetModel_LivePush_ListSessionsError_StillSucceeds(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)
	const testPassword = "list-err-pw"

	listener, err := net.Listen("tcp", "127.0.0.1:4096")
	if err != nil {
		t.Skip("port 4096 not available")
	}
	srv := httptest.NewUnstartedServer(authEnforcingHandler(testPassword, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/model":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(v2ModelCatalog(t, `{"connected":["amazon-bedrock"],"all":[{"id":"amazon-bedrock","models":{"global.anthropic.claude-opus-5-5":{"id":"global.anthropic.claude-opus-5-5","name":"Claude Opus 5.5"}}}]}`)))
		case r.Method == http.MethodPatch && r.URL.Path == "/api/experimental/config":
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	srv.Listener = listener
	srv.Start()
	defer srv.Close()

	updater := &mockWSUpdater{ownerUserID: "user-1"}
	handler := newTestModelsHandler(testPassword)
	handler.SetModelStore(updater)

	setSessionModelCalled := false
	mock := &mockAdapter{
		listSessionsFn: func(context.Context, string, string) ([]session.Session, error) {
			return nil, context.DeadlineExceeded
		},
		setSessionModelFn: func(context.Context, string, string, string, *session.ModelRef) error {
			setSessionModelCalled = true
			return nil
		},
	}
	handler.SetSessionModelPusher(mock)

	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("userID", "user-1"); c.Next() })
	router.PUT("/api/v1/workspaces/:id/model", handler.SetModel)

	body, _ := json.Marshal(map[string]string{"model": "global.anthropic.claude-opus-5-5"})
	req := httptest.NewRequest(http.MethodPut, "/api/v1/workspaces/ws-1/model", bytes.NewBuffer(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code, "a session-listing failure must not fail the request")
	require.False(t, setSessionModelCalled, "no sessions were listed, so nothing should be pushed")

	updater.mu.Lock()
	require.Len(t, updater.calls, 1, "the workspace default must still be persisted")
	updater.mu.Unlock()
}

// TestSetModel_LivePush_SetSessionModelError_OtherSessionsStillPushed
// pins the per-session isolation: one session's push failure must not
// block the others.
func TestSetModel_LivePush_SetSessionModelError_OtherSessionsStillPushed(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)
	const testPassword = "partial-fail-pw"

	listener, err := net.Listen("tcp", "127.0.0.1:4096")
	if err != nil {
		t.Skip("port 4096 not available")
	}
	srv := httptest.NewUnstartedServer(authEnforcingHandler(testPassword, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/model":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(v2ModelCatalog(t, `{"connected":["amazon-bedrock"],"all":[{"id":"amazon-bedrock","models":{"global.anthropic.claude-opus-5-5":{"id":"global.anthropic.claude-opus-5-5","name":"Claude Opus 5.5"}}}]}`)))
		case r.Method == http.MethodPatch && r.URL.Path == "/api/experimental/config":
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	srv.Listener = listener
	srv.Start()
	defer srv.Close()

	updater := &mockWSUpdater{ownerUserID: "user-1"}
	handler := newTestModelsHandler(testPassword)
	handler.SetModelStore(updater)

	var mu sync.Mutex
	var pushedSessions []string
	mock := &mockAdapter{
		listSessionsFn: func(context.Context, string, string) ([]session.Session, error) {
			return []session.Session{
				{ID: "ses_fails", Model: &session.ModelRef{ID: "dead-1", Provider: "opencode"}},
				{ID: "ses_succeeds", Model: &session.ModelRef{ID: "dead-2", Provider: "opencode"}},
			}, nil
		},
		setSessionModelFn: func(_ context.Context, _, _, sessionID string, _ *session.ModelRef) error {
			mu.Lock()
			defer mu.Unlock()
			pushedSessions = append(pushedSessions, sessionID)
			if sessionID == "ses_fails" {
				return context.DeadlineExceeded
			}
			return nil
		},
	}
	handler.SetSessionModelPusher(mock)

	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("userID", "user-1"); c.Next() })
	router.PUT("/api/v1/workspaces/:id/model", handler.SetModel)

	body, _ := json.Marshal(map[string]string{"model": "global.anthropic.claude-opus-5-5"})
	req := httptest.NewRequest(http.MethodPut, "/api/v1/workspaces/ws-1/model", bytes.NewBuffer(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)

	mu.Lock()
	defer mu.Unlock()
	require.ElementsMatch(t, []string{"ses_fails", "ses_succeeds"}, pushedSessions,
		"ses_fails erroring must not stop ses_succeeds from being attempted")
}
