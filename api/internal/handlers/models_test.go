// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// newTestModelsHandler creates a ModelsHandler backed by a real
// WorkspaceClient that resolves to 127.0.0.1 with the given password.
// Used by tests that start a real listener on port 4096.
func newTestModelsHandler(password string) *ModelsHandler {
	ac := opencode.NewWorkspaceClient(
		mockPasswordGetter(password),
		&staticPodIPResolver{addr: "127.0.0.1"},
		zap.NewNop(),
	)
	return NewModelsHandler(ac)
}

// newTestModelsHandlerNoPod creates a ModelsHandler whose AgentClient
// will fail to resolve (empty pod IP). Tests error-handling paths.
func newTestModelsHandlerNoPod() *ModelsHandler {
	ac := opencode.NewWorkspaceClient(
		func(context.Context, string) (string, error) { return "", nil },
		&staticPodIPResolver{addr: ""},
		zap.NewNop(),
	)
	return NewModelsHandler(ac)
}

// --- Mocks ---

type mockWSUpdater struct {
	mu      sync.Mutex
	calls   []types.WorkspaceUpdates
	failErr error
	// WorkspaceOwnerChecker support
	ownerUserID string // if set, GetWorkspace returns a workspace owned by this user
	orgID       string // if set, GetWorkspace returns a workspace in this org (policy path)
}

func (m *mockWSUpdater) UpdateWorkspace(_ context.Context, _ string, updates types.WorkspaceUpdates) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, updates)
	return m.failErr
}

func (m *mockWSUpdater) GetWorkspace(_ context.Context, workspaceID string) (*types.WorkspaceMetadata, error) {
	meta := &types.WorkspaceMetadata{ID: workspaceID, UserID: "user-1"}
	if m.ownerUserID != "" {
		meta.UserID = m.ownerUserID
	}
	if m.orgID != "" {
		meta.OrgID = &m.orgID
	}
	return meta, nil
}

func (m *mockWSUpdater) GetDefaultModel(_ context.Context, _ string) (string, error) {
	return "", nil
}

// mockPasswordGetter returns a fixed password for any workspace.
func mockPasswordGetter(password string) func(context.Context, string) (string, error) {
	return func(_ context.Context, _ string) (string, error) {
		return password, nil
	}
}

// authEnforcingHandler returns an HTTP handler that rejects requests without valid Basic auth.
// This simulates real opencode 2.x behavior (Epic 27a A6): the authenticated
// generation probe (GET /api/info) answers as 2.x (v2ModelsPod); every other
// authenticated request reaches handler.
func authEnforcingHandler(expectedPassword string, handler http.HandlerFunc) http.HandlerFunc {
	pod := v2ModelsPod(handler)
	return func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "opencode" || pass != expectedPassword {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		pod(w, r)
	}
}

// --- ListModels Tests ---

func TestListModels_HappyPath(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	// Mock opencode 2.x catalog endpoint (GET /api/model) on port 4096 — enforces Basic auth.
	const testPassword = "test-pw-456"
	listener, err := net.Listen("tcp", "127.0.0.1:4096")
	if err != nil {
		t.Skip("port 4096 not available")
	}
	providerResp := `{"connected":["anthropic"],"all":[{"id":"anthropic","models":{"claude-sonnet-4-5":{"id":"claude-sonnet-4-5","name":"Claude Sonnet 4.5","cost":{"input":3,"output":15}}}}]}`
	srv := httptest.NewUnstartedServer(authEnforcingHandler(testPassword, func(w http.ResponseWriter, r *http.Request) {
		// The models flow resolves through the generation probe
		// (resolveWorkspaceClient: the ONE bounded /api/info body-read
		// before any verb — a 2.x pod answers 200 JSON {"version"}; 1.x
		// is refused), then reads the 2.x catalog on GET /api/model.
		switch r.URL.Path {
		case "/api/info":
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"version":"2.4.5"}`))
		case "/api/model":
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(v2ModelCatalog(t, providerResp)))
		default:
			t.Errorf("models flow dialed an unexpected route: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	srv.Listener = listener
	srv.Start()
	defer srv.Close()

	handler := newTestModelsHandler(testPassword)

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set("userID", "user-1")
		c.Next()
	})
	router.GET("/api/v1/workspaces/:id/models", handler.ListModels)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/models", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), "claude-sonnet-4-5")
	require.Contains(t, w.Body.String(), `"tier"`)
	require.Contains(t, w.Body.String(), `"models"`)
}

// TestListModels_FiltersNonInvokableBedrockEntries is the regression test
// for the real, live-reproduced bug (2026-12-23): the Bedrock catalog
// lists both a bare foundation-model ID ("anthropic.claude-opus-5-5")
// and its invokable region-prefixed inference-profile ID
// ("us.anthropic.claude-opus-5-5") as separate, equally-selectable
// entries, but the platform's IAM role only permits invoking the
// latter. Selecting the bare entry persists it verbatim (SetModel's
// fallback-to-flat path — the catalog has no qualified form to
// resolve to) and the workspace later shows "default model ...
// unavailable", because agentd's seeded credential never had that ID
// in its Models map. ListModels must drop the non-invokable entry
// before a user can select it, not merely refuse to persist it after
// the fact.
func TestListModels_FiltersNonInvokableBedrockEntries(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	const testPassword = "test-pw-bedrock-filter"
	listener, err := net.Listen("tcp", "127.0.0.1:4096")
	if err != nil {
		t.Skip("port 4096 not available")
	}
	providerResp := `{"connected":["amazon-bedrock"],"all":[{"id":"amazon-bedrock","models":{` +
		`"anthropic.claude-opus-5-5":{"id":"anthropic.claude-opus-5-5","name":"Claude Opus 5.5"},` +
		`"us.anthropic.claude-opus-5-5":{"id":"us.anthropic.claude-opus-5-5","name":"Claude Opus 5.5 (US)"},` +
		// OpenAI on Bedrock (2026-12-27): its model card says bare
		// in-Region invocation is NOT supported on bedrock-runtime, so
		// the bare openai.* foundation ID is the same trap.
		`"openai.gpt-6.2-sol":{"id":"openai.gpt-6.2-sol","name":"GPT-6.2 Sol"},` +
		`"global.openai.gpt-6.2-sol":{"id":"global.openai.gpt-6.2-sol","name":"GPT-6.2 Sol (Global)"}` +
		`}}]}`
	srv := httptest.NewUnstartedServer(authEnforcingHandler(testPassword, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/info":
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"version":"2.4.5"}`))
		case "/api/model":
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(v2ModelCatalog(t, providerResp)))
		default:
			t.Errorf("models flow dialed an unexpected route: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	srv.Listener = listener
	srv.Start()
	defer srv.Close()

	handler := newTestModelsHandler(testPassword)
	handler.SetBedrockModelSource(func() []string {
		return []string{"us.anthropic.claude-opus-5-5", "global.openai.gpt-6.2-sol"}
	})

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set("userID", "user-1")
		c.Next()
	})
	router.GET("/api/v1/workspaces/:id/models", handler.ListModels)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/models", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), "us.anthropic.claude-opus-5-5")
	require.NotContains(t, w.Body.String(), `"anthropic.claude-opus-5-5"`,
		"the bare, non-invokable foundation-model ID must not be offered as a selectable entry")
	require.Contains(t, w.Body.String(), "global.openai.gpt-6.2-sol",
		"an invokable OpenAI-on-Bedrock profile must be served")
	require.NotContains(t, w.Body.String(), `"openai.gpt-6.2-sol"`,
		"the bare openai.* foundation ID is not invocable in-Region and must be dropped")
}

// TestListModels_NoBedrockSourceWired_ServesCatalogUnfiltered confirms the
// fail-open convention: a handler built without SetBedrockModelSource
// (e.g. a deployment that hasn't picked up this wiring yet) must keep
// serving the catalog exactly as before this change, never fewer models.
func TestListModels_NoBedrockSourceWired_ServesCatalogUnfiltered(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	const testPassword = "test-pw-bedrock-nofilter"
	listener, err := net.Listen("tcp", "127.0.0.1:4096")
	if err != nil {
		t.Skip("port 4096 not available")
	}
	providerResp := `{"connected":["amazon-bedrock"],"all":[{"id":"amazon-bedrock","models":{` +
		`"anthropic.claude-opus-5-5":{"id":"anthropic.claude-opus-5-5","name":"Claude Opus 5.5"},` +
		`"us.anthropic.claude-opus-5-5":{"id":"us.anthropic.claude-opus-5-5","name":"Claude Opus 5.5 (US)"}` +
		`}}]}`
	srv := httptest.NewUnstartedServer(authEnforcingHandler(testPassword, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/info":
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"version":"2.4.5"}`))
		case "/api/model":
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(v2ModelCatalog(t, providerResp)))
		default:
			t.Errorf("models flow dialed an unexpected route: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	srv.Listener = listener
	srv.Start()
	defer srv.Close()

	handler := newTestModelsHandler(testPassword) // no SetBedrockModelSource call

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set("userID", "user-1")
		c.Next()
	})
	router.GET("/api/v1/workspaces/:id/models", handler.ListModels)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/models", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), "us.anthropic.claude-opus-5-5")
	require.Contains(t, w.Body.String(), `"anthropic.claude-opus-5-5"`,
		"with no Bedrock source wired, the catalog must be served exactly as before this change")
}

func TestListModels_NoPodRunning(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	handler := newTestModelsHandlerNoPod()

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set("userID", "user-1")
		c.Next()
	})
	router.GET("/api/v1/workspaces/:id/models", handler.ListModels)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/models", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusNotFound, w.Code)
	require.Contains(t, w.Body.String(), "pod not running")
}

func TestListModels_NoPodIPResolver(t *testing.T) {
	gin.SetMode(gin.TestMode)

	handler := NewModelsHandler(nil)
	// No resolver set

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set("userID", "user-1")
		c.Next()
	})
	router.GET("/api/v1/workspaces/:id/models", handler.ListModels)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/models", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func TestListModels_AgentUnreachable(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	// With nil AgentClient, ListModels returns 503 "model discovery unavailable".
	// (The old test tested the no-resolver path; with AgentClient, nil =
	// discovery unavailable.)
	handler := NewModelsHandler(nil)

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set("userID", "user-1")
		c.Next()
	})
	router.GET("/api/v1/workspaces/:id/models", handler.ListModels)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/models", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func TestListModels_Unauthenticated(t *testing.T) {
	gin.SetMode(gin.TestMode)

	handler := NewModelsHandler(nil)
	router := gin.New()
	// No userID in context
	router.GET("/api/v1/workspaces/:id/models", handler.ListModels)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/models", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusUnauthorized, w.Code)
}

// Ownership-denied coverage for ListModels / SetModel now lives at the
// router level (api/internal/server/router_workspace_access_test.go) — the
// WorkspaceAccessMiddleware gates both GET /:id/models and PUT /:id/model
// before the handler is reached, so a handler-level ownership test would
// either duplicate that coverage or assert behavior the handler no longer
// has. The handler trusts the middleware's decision per design 0041 D5.

// --- SetModel Tests ---

func TestSetModel_HappyPath(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	updater := &mockWSUpdater{}
	handler := newTestModelsHandlerNoPod() // no pod needed — SetModel persists only
	handler.SetModelStore(updater)

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set("userID", "user-1")
		c.Next()
	})
	router.PUT("/api/v1/workspaces/:id/model", handler.SetModel)

	body, _ := json.Marshal(map[string]string{"model": "anthropic/claude-sonnet-4-5"})
	req := httptest.NewRequest(http.MethodPut, "/api/v1/workspaces/ws-1/model", bytes.NewBuffer(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)

	var resp map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &resp)
	require.Equal(t, "anthropic/claude-sonnet-4-5", resp["model"])
	// applied is false because the AgentClient resolves to an empty pod IP
	// (no pod running), so the live PATCH to opencode fails.
	// The model IS persisted to workspace metadata (verified below).
	require.Equal(t, false, resp["applied"])

	// Verify workspace metadata was updated.
	updater.mu.Lock()
	require.Len(t, updater.calls, 1)
	require.Equal(t, "anthropic/claude-sonnet-4-5", *updater.calls[0].DefaultModel)
	updater.mu.Unlock()
}

func TestSetModel_MissingModelField(t *testing.T) {
	gin.SetMode(gin.TestMode)

	handler := NewModelsHandler(nil)
	handler.SetModelStore(&mockWSUpdater{})

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set("userID", "user-1")
		c.Next()
	})
	router.PUT("/api/v1/workspaces/:id/model", handler.SetModel)

	req := httptest.NewRequest(http.MethodPut, "/api/v1/workspaces/ws-1/model", bytes.NewBufferString(`{}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusBadRequest, w.Code)
}

func TestSetModel_NoUpdater(t *testing.T) {
	gin.SetMode(gin.TestMode)

	handler := NewModelsHandler(nil)
	// No updater set

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set("userID", "user-1")
		c.Next()
	})
	router.PUT("/api/v1/workspaces/:id/model", handler.SetModel)

	body, _ := json.Marshal(map[string]string{"model": "test/model"})
	req := httptest.NewRequest(http.MethodPut, "/api/v1/workspaces/ws-1/model", bytes.NewBuffer(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusServiceUnavailable, w.Code)
}

// TestSetModel_NilAgentClient_Returns503 is a regression test for the
// nil-agentClient panic found in review. When agentClient is nil (e.g.
// agentReloadHandler was nil so AgentClient was never wired), SetModel
// must return 503, not panic.
func TestSetModel_NilAgentClient_Returns503(t *testing.T) {
	gin.SetMode(gin.TestMode)

	handler := NewModelsHandler(nil)
	handler.SetModelStore(&mockWSUpdater{}) // updater is set, but agentClient is nil

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set("userID", "user-1")
		c.Next()
	})
	router.PUT("/api/v1/workspaces/:id/model", handler.SetModel)

	body, _ := json.Marshal(map[string]string{"model": "test/model"})
	req := httptest.NewRequest(http.MethodPut, "/api/v1/workspaces/ws-1/model", bytes.NewBuffer(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	require.Contains(t, w.Body.String(), "agent client")
}

func TestSetModel_NoPod_AppliedFalse(t *testing.T) {
	gin.SetMode(gin.TestMode)

	updater := &mockWSUpdater{}
	handler := newTestModelsHandlerNoPod() // no pod
	handler.SetModelStore(updater)

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set("userID", "user-1")
		c.Next()
	})
	router.PUT("/api/v1/workspaces/:id/model", handler.SetModel)

	body, _ := json.Marshal(map[string]string{"model": "openai/gpt-4o"})
	req := httptest.NewRequest(http.MethodPut, "/api/v1/workspaces/ws-1/model", bytes.NewBuffer(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	var resp map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &resp)
	require.Equal(t, "openai/gpt-4o", resp["model"])
	require.Equal(t, false, resp["applied"]) // saved but not applied to live pod

	// Workspace metadata still updated.
	updater.mu.Lock()
	require.Len(t, updater.calls, 1)
	updater.mu.Unlock()
}

// TestSetModel_LivePush_SendsBasicAuth verifies that when a pod is running,
// SetModel sends the workspace password as Basic auth to PATCH /api/experimental/config.
// Without Basic auth opencode returns 401 and applied stays false.
func TestSetModel_LivePush_SendsBasicAuth(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)
	const testPassword = "ws-live-push-pw"

	// Mock opencode: only accepts authenticated PATCH /api/experimental/config (paid model).
	// For the model list (GET /api/model) return a paid model so relay baseURL is
	// not pushed (keeps the test focused on patchAgentModel auth).
	listener, err := net.Listen("tcp", "127.0.0.1:4096")
	if err != nil {
		t.Skip("port 4096 not available")
	}
	srv := httptest.NewUnstartedServer(authEnforcingHandler(testPassword, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPatch && r.URL.Path == "/api/experimental/config":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/api/model":
			// Return a paid anthropic model so relay remap is not triggered
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(v2ModelCatalog(t, `{"connected":["anthropic"],"all":[{"id":"anthropic","models":{"claude-paid":{"id":"claude-paid","name":"Claude Paid","cost":{"input":3,"output":15}}}}]}`)))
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

	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("userID", "user-1"); c.Next() })
	router.PUT("/api/v1/workspaces/:id/model", handler.SetModel)

	body, _ := json.Marshal(map[string]string{"model": "claude-paid"})
	req := httptest.NewRequest(http.MethodPut, "/api/v1/workspaces/ws-1/model", bytes.NewBuffer(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Equal(t, "claude-paid", resp["model"])
	require.Equal(t, true, resp["applied"], "applied must be true when PATCH /api/experimental/config succeeds with Basic auth")
}

func TestSetModel_Unauthenticated(t *testing.T) {
	gin.SetMode(gin.TestMode)

	handler := NewModelsHandler(nil)
	handler.SetModelStore(&mockWSUpdater{})

	router := gin.New()
	// No userID
	router.PUT("/api/v1/workspaces/:id/model", handler.SetModel)

	body, _ := json.Marshal(map[string]string{"model": "test/m"})
	req := httptest.NewRequest(http.MethodPut, "/api/v1/workspaces/ws-1/model", bytes.NewBuffer(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusUnauthorized, w.Code)
}

func TestListModels_NoPasswordGetter_Returns503(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	// With nil AgentClient (no password resolution path configured),
	// ListModels returns 503 "model discovery unavailable".
	handler := NewModelsHandler(nil)

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set("userID", "user-1")
		c.Next()
	})
	router.GET("/api/v1/workspaces/:id/models", handler.ListModels)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/models", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	require.Contains(t, w.Body.String(), "model discovery unavailable")
}

func TestListModels_WrongPassword_Returns502(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	const correctPassword = "real-pw"
	listener, err := net.Listen("tcp", "127.0.0.1:4096")
	if err != nil {
		t.Skip("port 4096 not available")
	}
	// Mock opencode that enforces auth
	srv := httptest.NewUnstartedServer(authEnforcingHandler(correctPassword, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[]`))
	}))
	srv.Listener = listener
	srv.Start()
	defer srv.Close()

	handler := newTestModelsHandler("wrong-pw") // wrong password

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set("userID", "user-1")
		c.Next()
	})
	router.GET("/api/v1/workspaces/:id/models", handler.ListModels)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/models", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	// opencode returns 401 (wrong password) → handler returns 502 Bad Gateway
	require.Equal(t, http.StatusBadGateway, w.Code)
}

// Ensure unused import doesn't break compilation.

// --- Availability Classification Tests ---

func TestClassifyAvailability_OpencodeZeroCost(t *testing.T) {
	avail := classifyAvailability("opencode", ProviderModelCost{Input: 0, Output: 0})
	require.Equal(t, ModelFreeTier, avail)
}

func TestClassifyAvailability_OpencodeNoCostEntries(t *testing.T) {
	// zero-value providerCost = input:0, output:0 → free tier
	avail := classifyAvailability("opencode", ProviderModelCost{})
	require.Equal(t, ModelFreeTier, avail)
}

func TestClassifyAvailability_OpencodeNilCost(t *testing.T) {
	// zero-value is indistinguishable from "no cost data" → still free tier
	avail := classifyAvailability("opencode", ProviderModelCost{})
	require.Equal(t, ModelFreeTier, avail)
}

func TestClassifyAvailability_OpencodePaidCost(t *testing.T) {
	avail := classifyAvailability("opencode", ProviderModelCost{Input: 3.0, Output: 15.0})
	require.Equal(t, ModelAvailable, avail)
}

// TestClassifyAvailability_OpencodeRelayZeroCost verifies that models with
// providerID="opencode-relay" and zero cost are classified as ModelFreeTier.
func TestClassifyAvailability_OpencodeRelayZeroCost(t *testing.T) {
	avail := classifyAvailability("opencode-relay", ProviderModelCost{Input: 0, Output: 0})
	require.Equal(t, ModelFreeTier, avail)
}

func TestClassifyAvailability_OpencodeRelayNoCostEntries(t *testing.T) {
	avail := classifyAvailability("opencode-relay", ProviderModelCost{})
	require.Equal(t, ModelFreeTier, avail)
}

func TestClassifyAvailability_OpencodeRelayPaidCost(t *testing.T) {
	// opencode-relay models with non-zero cost should be Available, not Free.
	avail := classifyAvailability("opencode-relay", ProviderModelCost{Input: 1.0, Output: 2.0})
	require.Equal(t, ModelAvailable, avail)
}

func TestClassifyAvailability_NonOpencodeLoaded(t *testing.T) {
	avail := classifyAvailability("anthropic", ProviderModelCost{Input: 0, Output: 0})
	require.Equal(t, ModelAvailable, avail)
}

func TestAnnotateModels_RelayActive_OnlyRemapsOpencode(t *testing.T) {
	// When relayActive=true and the catalog already has providerID="opencode-relay"
	// (Phase 2: relay injected), annotateModels must NOT double-remap to "opencode-relay".
	raw := `{
		"connected": ["opencode-relay","opencode"],
		"all": [
			{"id":"opencode-relay","models":{"nemotron-free":{"id":"nemotron-free","name":"Nemotron Free","cost":{"input":0,"output":0}}}},
			{"id":"opencode","models":{"glm-5.1-free":{"id":"glm-5.1-free","name":"GLM 5.1 Free","cost":{"input":0,"output":0}}}}
		]
	}`

	cat, err := parseCatalogFixture([]byte(raw))
	require.NoError(t, err)
	result := annotateModels(cat, true, true)
	require.Len(t, result, 2)

	byID := make(map[string]annotatedModel)
	for _, m := range result {
		byID[m.ID] = m
	}
	// Phase 2 model: already opencode-relay, stays opencode-relay
	require.Equal(t, "opencode-relay", byID["nemotron-free"].ProviderID)
	require.Equal(t, ModelFreeTier, byID["nemotron-free"].Availability)
	// Phase 1 model: opencode remapped to opencode-relay when relayActive
	require.Equal(t, "opencode-relay", byID["glm-5.1-free"].ProviderID)
	require.Equal(t, ModelFreeTier, byID["glm-5.1-free"].Availability)
}

func TestAnnotateModels_FullResponse(t *testing.T) {
	raw := `{
		"connected": ["opencode","anthropic"],
		"all": [
			{"id":"opencode","models":{
				"free-model": {"id":"free-model","name":"Free Model","cost":{"input":0,"output":0}},
				"paid-model": {"id":"paid-model","name":"Paid OpenCode","cost":{"input":1,"output":2}}
			}},
			{"id":"anthropic","models":{
				"claude-sonnet-4-5": {"id":"claude-sonnet-4-5","name":"Claude Sonnet 4.5","cost":{"input":3,"output":15}}
			}}
		]
	}`

	cat, err := parseCatalogFixture([]byte(raw))
	require.NoError(t, err)
	result := annotateModels(cat, false, false)
	require.Len(t, result, 3)

	byID := make(map[string]annotatedModel)
	for _, m := range result {
		byID[m.ID] = m
	}

	require.Equal(t, "free", byID["free-model"].Tier)
	require.True(t, byID["free-model"].FreeTier)
	require.True(t, byID["free-model"].ProxyRequired, "free-tier model must have proxyRequired=true")

	require.Equal(t, "paid", byID["claude-sonnet-4-5"].Tier)
	require.False(t, byID["claude-sonnet-4-5"].FreeTier)
	require.False(t, byID["claude-sonnet-4-5"].ProxyRequired, "paid model must have proxyRequired=false")

	require.Equal(t, "paid", byID["paid-model"].Tier) // opencode provider but has cost > 0
	require.False(t, byID["paid-model"].ProxyRequired, "paid model must have proxyRequired=false")
}

// TestAnnotateModels_SupportsVisionThreadsThrough pins that the parsed
// tri-state vision capability reaches the API surface verbatim: known
// true/false serialize, unknown stays absent (issue #1307 — clients warn
// only on an explicit false; absent must never read as text-only).
func TestAnnotateModels_SupportsVisionThreadsThrough(t *testing.T) {
	raw := `{
		"connected": ["p"],
		"all": [{"id":"p","models":{
			"vision":  {"id":"vision","name":"Vision","attachment":true},
			"textonly":{"id":"textonly","name":"TextOnly","capabilities":{"input":{"image":false}}},
			"unknown":{"id":"unknown","name":"Unknown"}
		}}]
	}`
	result := parseAndAnnotate(t, raw, false, false)
	require.Len(t, result, 3)
	byID := make(map[string]annotatedModel)
	for _, m := range result {
		byID[m.ID] = m
	}
	require.NotNil(t, byID["vision"].SupportsVision)
	require.True(t, *byID["vision"].SupportsVision)
	require.NotNil(t, byID["textonly"].SupportsVision)
	require.False(t, *byID["textonly"].SupportsVision)
	require.Nil(t, byID["unknown"].SupportsVision, "absent capability metadata must surface as unknown, not false")

	// Wire form: unknown omits the field entirely.
	encoded, err := json.Marshal(byID["unknown"])
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "supportsVision")
	encodedTextOnly, err := json.Marshal(byID["textonly"])
	require.NoError(t, err)
	require.Contains(t, string(encodedTextOnly), `"supportsVision":false`)
}

func TestAnnotateModels_NilCatalog(t *testing.T) {
	// annotateModels on a nil catalog returns nil (defensive — the parser
	// returns &Catalog{} for empty input, but nil guards the path).
	result := annotateModels(nil, false, false)
	require.Nil(t, result)
}

// parseCatalogFixture decodes the tests' compact catalog fixture
// ({"connected":[...],"all":[{"id","models":{...}}]}) into the typed
// agent.ModelCatalog annotateModels consumes. Vision is tri-state: any
// present signal (top-level attachment, capabilities.attachment,
// capabilities.input.image) true ⇒ true, all present false ⇒ false,
// none present ⇒ nil (unknown). An empty body is an empty catalog.
func parseCatalogFixture(raw []byte) (*agent.ModelCatalog, error) {
	if len(raw) == 0 {
		return &agent.ModelCatalog{}, nil
	}
	var doc struct {
		Connected []string `json:"connected"`
		All       []struct {
			ID     string `json:"id"`
			Models map[string]struct {
				ID           string          `json:"id"`
				Name         string          `json:"name"`
				Cost         agent.ModelCost `json:"cost"`
				Attachment   *bool           `json:"attachment"`
				Capabilities *struct {
					Attachment *bool `json:"attachment"`
					Input      *struct {
						Image *bool `json:"image"`
					} `json:"input"`
				} `json:"capabilities"`
			} `json:"models"`
		} `json:"all"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("%w: %v", agent.ErrModelCatalogUnparseable, err)
	}
	cat := &agent.ModelCatalog{Connected: doc.Connected}
	for _, p := range doc.All {
		entry := agent.ModelProviderEntry{ID: p.ID, Models: make(map[string]agent.ModelEntry, len(p.Models))}
		for k, m := range p.Models {
			var present []bool
			if m.Attachment != nil {
				present = append(present, *m.Attachment)
			}
			if c := m.Capabilities; c != nil {
				if c.Attachment != nil {
					present = append(present, *c.Attachment)
				}
				if c.Input != nil && c.Input.Image != nil {
					present = append(present, *c.Input.Image)
				}
			}
			var vision *bool
			if len(present) > 0 {
				v := false
				for _, b := range present {
					v = v || b
				}
				vision = &v
			}
			entry.Models[k] = agent.ModelEntry{ID: m.ID, Name: m.Name, Cost: m.Cost, SupportsVision: vision}
		}
		cat.Providers = append(cat.Providers, entry)
	}
	return cat, nil
}

// parseAndAnnotate is a test helper that parses a catalog fixture then
// annotates. Replaces the old annotateModels([]byte, …) signature.
func parseAndAnnotate(t *testing.T, raw string, relayActive, relayInjected bool) []annotatedModel {
	t.Helper()
	cat, err := parseCatalogFixture([]byte(raw))
	require.NoError(t, err)
	return annotateModels(cat, relayActive, relayInjected)
}

func TestAnnotateModels_EmptyConnected(t *testing.T) {
	// connected=[] → no models accessible → empty result
	raw := `{"connected":[],"all":[{"id":"opencode","models":{"free":{"id":"free","cost":{"input":0,"output":0}}}}]}`
	result := parseAndAnnotate(t, raw, false, false)
	require.Len(t, result, 0)
}

func TestAnnotateModels_PreservesProviderID(t *testing.T) {
	raw := `{"connected":["anthropic"],"all":[{"id":"anthropic","models":{"claude":{"id":"claude","name":"Claude","cost":{"input":3,"output":15}}}}]}`
	result := parseAndAnnotate(t, raw, false, false)
	require.Len(t, result, 1)
	require.Equal(t, "anthropic", result[0].ProviderID)
	require.Equal(t, "claude", result[0].ID)
}

func TestListModels_ResponseAnnotated(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	const testPassword = "annotated-pw"
	listener, err := net.Listen("tcp", "127.0.0.1:4096")
	if err != nil {
		t.Skip("port 4096 not available")
	}
	models := `{"connected":["opencode"],"all":[{"id":"opencode","models":{"test":{"id":"test","name":"Test","cost":{"input":0,"output":0}}}}]}`
	srv := httptest.NewUnstartedServer(authEnforcingHandler(testPassword, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(v2ModelCatalog(t, models)))
	}))
	srv.Listener = listener
	srv.Start()
	defer srv.Close()

	handler := newTestModelsHandler(testPassword)

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set("userID", "user-1")
		c.Next()
	})
	router.GET("/api/v1/workspaces/:id/models", handler.ListModels)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/models", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)

	var resp struct {
		Models       []annotatedModel `json:"models"`
		CurrentModel string           `json:"currentModel"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Models, 1)
	require.Equal(t, "free", resp.Models[0].Tier)
	require.True(t, resp.Models[0].FreeTier)
	require.True(t, resp.Models[0].ProxyRequired, "free-tier models must have proxyRequired=true (Epic 26)")
	require.Equal(t, "test", resp.Models[0].ID)
	require.Equal(t, "", resp.CurrentModel) // no updater set = empty
}

// fakeCatalogClient is a ModelClient answering the canned catalog
// fixture as the typed agent.ModelCatalog the seam carries (#2222 gap 2)
// — lets the ListModels e2e run without binding the opencode port.
type fakeCatalogClient struct{ body string }

func (f fakeCatalogClient) ListModels(_ context.Context, _, _ string) (*agent.ModelCatalog, error) {
	return parseCatalogFixture([]byte(f.body))
}
func (f fakeCatalogClient) PatchConfig(_ context.Context, _, _ string, _ map[string]any) error {
	return nil
}

// TestListModels_SupportsVisionSurfaced is the e2e pin for issue #1307's
// catalog gap: a provider catalog carrying capability metadata must reach
// the API response (known true/false serialized, unknown absent) so model
// pickers can warn on text-only models.
func TestListModels_SupportsVisionSurfaced(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	models := `{"connected":["p"],"all":[{"id":"p","models":{
		"glm-5.3":{"id":"glm-5.3","name":"GLM 5.3","cost":{"input":0,"output":0},"capabilities":{"input":{"image":false}}},
		"claude":{"id":"claude","name":"Claude","cost":{"input":3,"output":15},"attachment":true},
		"custom":{"id":"custom","name":"Custom Gateway Model","cost":{"input":1,"output":2}}
	}}]}`

	handler := NewModelsHandler(fakeCatalogClient{body: models})

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set("userID", "user-1")
		c.Next()
	})
	router.GET("/api/v1/workspaces/:id/models", handler.ListModels)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-vision/models", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)

	var resp struct {
		Models []annotatedModel `json:"models"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Models, 3)
	byID := make(map[string]annotatedModel)
	for _, m := range resp.Models {
		byID[m.ID] = m
	}
	require.NotNil(t, byID["glm-5.3"].SupportsVision)
	require.False(t, *byID["glm-5.3"].SupportsVision, "text-only model must surface supportsVision=false")
	require.NotNil(t, byID["claude"].SupportsVision)
	require.True(t, *byID["claude"].SupportsVision)
	require.Nil(t, byID["custom"].SupportsVision, "no capability metadata must stay unknown")

	// Raw wire check: unknown omits the key entirely.
	require.Contains(t, w.Body.String(), `"supportsVision":false`)
}

// TestAnnotateModels_RelayActive_RemapsProviderID verifies that when the relay
// is active, free-tier opencode models have ProviderID remapped to
// "opencode-relay" so clients use the relay provider for inference.
func TestAnnotateModels_RelayActive_RemapsProviderID(t *testing.T) {
	raw := `{
		"connected": ["opencode","anthropic"],
		"all": [
			{"id":"opencode","models":{
				"free-model": {"id":"free-model","name":"Free","cost":{"input":0,"output":0}},
				"paid-model": {"id":"paid-model","name":"Paid","cost":{"input":1,"output":2}}
			}},
			{"id":"anthropic","models":{
				"claude": {"id":"claude","name":"Claude","cost":{"input":3,"output":15}}
			}}
		]
	}`

	result := parseAndAnnotate(t, raw, true, true)
	require.Len(t, result, 3)

	byID := make(map[string]annotatedModel)
	for _, m := range result {
		byID[m.ID] = m
	}

	// Free opencode model: ProviderID must be remapped to opencode-relay
	assert.Equal(t, "opencode-relay", byID["free-model"].ProviderID,
		"free-tier opencode model must use opencode-relay providerID when relay is active")
	assert.True(t, byID["free-model"].ProxyRequired)
	assert.True(t, byID["free-model"].FreeTier)

	// Paid opencode model: ProviderID stays "opencode"
	assert.Equal(t, "opencode", byID["paid-model"].ProviderID,
		"paid opencode model must keep opencode providerID")
	assert.False(t, byID["paid-model"].ProxyRequired)

	// Non-opencode model: unaffected
	assert.Equal(t, "anthropic", byID["claude"].ProviderID)
}

// TestAnnotateModels_RelayInactive_DoesNotRemap verifies that when the relay
// is not active, providerIDs are not remapped.
func TestAnnotateModels_RelayInactive_DoesNotRemap(t *testing.T) {
	raw := `{
		"connected": ["opencode"],
		"all": [{"id":"opencode","models":{"free-model":{"id":"free-model","name":"Free","cost":{"input":0,"output":0}}}}]
	}`

	result := parseAndAnnotate(t, raw, false, false)
	require.Len(t, result, 1)

	assert.Equal(t, "opencode", result[0].ProviderID,
		"providerID must not be remapped when relay is inactive")
}

// TestAnnotateModels_PersonalKey_NoRemap verifies that when a user has a
// personal opencode key (relay was skipped, relayInjected=false), free-tier
// opencode models keep their original providerID="opencode" rather than being
// remapped to "opencode-relay". This is Bug 3 — before the fix, relayActive
// was a static global that caused remapping regardless of whether the relay
// injector ran.
func TestAnnotateModels_PersonalKey_NoRemap(t *testing.T) {
	// Personal-key scenario: opencode is connected, opencode-relay is NOT.
	// relayGloballyEnabled=true (env var is set), but relayInjected=false
	// (the injector was skipped because shouldSkipRelay returned true).
	raw := `{
		"connected": ["opencode"],
		"all": [{"id":"opencode","models":{
			"free-model":{"id":"free-model","name":"Free","cost":{"input":0,"output":0}}
		}}]
	}`

	result := parseAndAnnotate(t, raw, true, false)
	require.Len(t, result, 1)

	assert.Equal(t, "opencode", result[0].ProviderID,
		"free-tier model must NOT be remapped to opencode-relay when relay injector was skipped (personal key)")
	assert.True(t, result[0].FreeTier)
}

// TestAnnotateModels_Phase1_Remap verifies that in Phase 1 (relay globally
// configured but injector not yet complete), free models are NOT remapped
// (relayInjected=false). This means during the ~7s window before injection,
// free models show providerID="opencode" and will fail at inference — acceptable
// trade-off vs permanently breaking personal-key users.
func TestAnnotateModels_Phase1_NotRemapped(t *testing.T) {
	raw := `{
		"connected": ["opencode"],
		"all": [{"id":"opencode","models":{
			"free-model":{"id":"free-model","name":"Free","cost":{"input":0,"output":0}}
		}}]
	}`

	result := parseAndAnnotate(t, raw, true, false)
	require.Len(t, result, 1)

	// Phase 1: relayInjected=false → no remap. providerID stays "opencode".
	// After T+7s the injector completes and relayInjected becomes true.
	assert.Equal(t, "opencode", result[0].ProviderID,
		"Phase 1: free model must keep providerID='opencode' until relay injection completes")
}

// mockModelReader implements WorkspaceDefaultModelReader for testing.
type mockModelReader struct {
	model string
}

func (m *mockModelReader) UpdateWorkspace(_ context.Context, _ string, _ types.WorkspaceUpdates) error {
	return nil
}

func (m *mockModelReader) GetDefaultModel(_ context.Context, _ string) (string, error) {
	return m.model, nil
}

func (m *mockModelReader) GetWorkspace(_ context.Context, workspaceID string) (*types.WorkspaceMetadata, error) {
	return &types.WorkspaceMetadata{ID: workspaceID, UserID: "user-1"}, nil
}

func TestListModels_IncludesCurrentModel(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	const testPassword = "currentmodel-pw"
	listener, err := net.Listen("tcp", "127.0.0.1:4096")
	if err != nil {
		t.Skip("port 4096 not available")
	}
	models := `{"connected":["anthropic"],"all":[{"id":"anthropic","models":{"claude-sonnet-4-5":{"id":"claude-sonnet-4-5","name":"Claude","cost":{"input":3,"output":15}}}}]}`
	srv := httptest.NewUnstartedServer(authEnforcingHandler(testPassword, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(v2ModelCatalog(t, models)))
	}))
	srv.Listener = listener
	srv.Start()
	defer srv.Close()

	handler := newTestModelsHandler(testPassword)
	handler.SetModelStore(&mockModelReader{model: "claude-sonnet-4-5"})

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set("userID", "user-1")
		c.Next()
	})
	router.GET("/api/v1/workspaces/:id/models", handler.ListModels)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/models", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)

	var resp struct {
		Models       []annotatedModel `json:"models"`
		CurrentModel string           `json:"currentModel"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Equal(t, "claude-sonnet-4-5", resp.CurrentModel)
	require.Len(t, resp.Models, 1)
	require.Equal(t, "paid", resp.Models[0].Tier)
}

func TestListModels_FiltersPaidOpencodeModels(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	const testPassword = "filter-pw"
	listener, err := net.Listen("tcp", "127.0.0.1:4096")
	if err != nil {
		t.Skip("port 4096 not available")
	}
	// Mix of connected providers: opencode (free+paid) and anthropic
	// openai is NOT in connected[] — should be excluded entirely
	models := `{
		"connected": ["opencode","anthropic"],
		"all": [
			{"id":"opencode","models":{
				"free-model": {"id":"free-model","name":"Free","cost":{"input":0,"output":0}},
				"paid-model": {"id":"paid-model","name":"Paid","cost":{"input":3,"output":15}}
			}},
			{"id":"anthropic","models":{
				"claude": {"id":"claude","name":"Claude","cost":{"input":3,"output":15}}
			}},
			{"id":"openai","models":{
				"gpt-5": {"id":"gpt-5","name":"GPT-5","cost":{"input":5,"output":15}}
			}}
		]
	}`
	srv := httptest.NewUnstartedServer(authEnforcingHandler(testPassword, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(v2ModelCatalog(t, models)))
	}))
	srv.Listener = listener
	srv.Start()
	defer srv.Close()

	handler := newTestModelsHandler(testPassword)
	handler.SetModelStore(&mockWSUpdater{})

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set("userID", "user-1")
		c.Next()
	})
	router.GET("/api/v1/workspaces/:id/models", handler.ListModels)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/models", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)

	var resp struct {
		Models []struct {
			ID       string `json:"id"`
			FreeTier bool   `json:"freeTier"`
		} `json:"models"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))

	// Should contain: free opencode + paid opencode + anthropic/claude
	// Should NOT contain: openai/gpt-5 (not in connected[])
	ids := make([]string, len(resp.Models))
	for i, m := range resp.Models {
		ids[i] = m.ID
	}
	require.Contains(t, ids, "free-model")
	require.Contains(t, ids, "paid-model")
	require.Contains(t, ids, "claude")
	require.NotContains(t, ids, "gpt-5")
	require.Len(t, resp.Models, 3)
}

// TestCatalog_ResolveModel_PrefixesProvider verifies that the model
// resolution method returns providerID/modelID format.
// Regression test for the opencode 1.15.x ProviderModelNotFoundError bug.
func TestCatalog_ResolveModel_PrefixesProvider(t *testing.T) {
	cat, err := parseCatalogFixture([]byte(`{
		"connected": ["openai","anthropic"],
		"all": [
			{"id":"openai","models":{"gpt-5.5":{"id":"gpt-5.5","name":"GPT-5.5","cost":{"input":5,"output":15}}}},
			{"id":"anthropic","models":{"claude-3":{"id":"claude-3","name":"Claude 3","cost":{"input":3,"output":15}}}}
		]
	}`))
	require.NoError(t, err)

	tests := []struct {
		catalogID string
		want      string
	}{
		{"gpt-5.5", "openai/gpt-5.5"},
		{"claude-3", "anthropic/claude-3"},
		{"unknown-model", "unknown-model"},
	}
	for _, tt := range tests {
		t.Run(tt.catalogID, func(t *testing.T) {
			got := resolveCatalogModel(cat, tt.catalogID, false, false)
			require.Equal(t, tt.want, got)
		})
	}
}

// TestSetModel_LivePush_ResolvesProviderPrefix verifies that SetModel sends
// "providerID/modelID" to opencode, not just the flat catalog ID.
func TestSetModel_LivePush_ResolvesProviderPrefix(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)
	const testPassword = "ws-resolve-pw"

	var receivedModel string
	listener, err := net.Listen("tcp", "127.0.0.1:4096")
	if err != nil {
		t.Skip("port 4096 not available")
	}
	srv := httptest.NewUnstartedServer(authEnforcingHandler(testPassword, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/model":
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(v2ModelCatalog(t, `{"connected":["openai"],"all":[{"id":"openai","models":{"gpt-5.5":{"id":"gpt-5.5","name":"GPT-5.5","cost":{"input":5,"output":15}}}}]}`)))
		case r.Method == http.MethodPatch && r.URL.Path == "/api/experimental/config":
			receivedModel = v2PatchedModel(r)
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

	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("userID", "user-1"); c.Next() })
	router.PUT("/api/v1/workspaces/:id/model", handler.SetModel)

	body, _ := json.Marshal(map[string]string{"model": "gpt-5.5"})
	req := httptest.NewRequest(http.MethodPut, "/api/v1/workspaces/ws-1/model", bytes.NewBuffer(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Equal(t, true, resp["applied"], "applied must be true")
	require.Equal(t, "openai/gpt-5.5", receivedModel,
		"patchAgentModel must send providerID/modelID, not flat catalog ID")
}

// TestListModels_CurrentModelProviderID verifies that the currentModelProviderID
// field is populated with the resolved providerID for the selected model.
func TestListModels_CurrentModelProviderID(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	const testPassword = "providerid-pw"
	listener, err := net.Listen("tcp", "127.0.0.1:4096")
	if err != nil {
		t.Skip("port 4096 not available")
	}
	models := `{"connected":["thekao"],"all":[{"id":"thekao","models":{
		"glm-5.1":{"id":"glm-5.1","name":"GLM 5.1","cost":{"input":1,"output":2}},
		"gpt-5.4":{"id":"gpt-5.4","name":"GPT 5.4","cost":{"input":1,"output":2}}
	}}]}`
	srv := httptest.NewUnstartedServer(authEnforcingHandler(testPassword, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(v2ModelCatalog(t, models)))
	}))
	srv.Listener = listener
	srv.Start()
	defer srv.Close()

	handler := newTestModelsHandler(testPassword)
	handler.SetModelStore(&mockModelReader{model: "glm-5.1"})

	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("userID", "user-1"); c.Next() })
	router.GET("/api/v1/workspaces/:id/models", handler.ListModels)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/models", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	var resp struct {
		Models                 []annotatedModel `json:"models"`
		CurrentModel           string           `json:"currentModel"`
		CurrentModelProviderID string           `json:"currentModelProviderID"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Equal(t, "glm-5.1", resp.CurrentModel)
	require.Equal(t, "thekao", resp.CurrentModelProviderID,
		"currentModelProviderID must be the provider that owns the selected model")
}

// TestListModels_CurrentModelProviderID_Collision verifies that when two
// connected providers expose the same model ID, currentModelProviderID is ""
// (signals ambiguity; client falls back to find()).
func TestListModels_CurrentModelProviderID_Collision(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	const testPassword = "collision-pw"
	listener, err := net.Listen("tcp", "127.0.0.1:4096")
	if err != nil {
		t.Skip("port 4096 not available")
	}
	// Two connected providers both expose model ID "shared-model".
	models := `{"connected":["provider-a","provider-b"],"all":[
		{"id":"provider-a","models":{"shared-model":{"id":"shared-model","name":"Shared A","cost":{"input":1,"output":2}}}},
		{"id":"provider-b","models":{"shared-model":{"id":"shared-model","name":"Shared B","cost":{"input":1,"output":2}}}}
	]}`
	srv := httptest.NewUnstartedServer(authEnforcingHandler(testPassword, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(v2ModelCatalog(t, models)))
	}))
	srv.Listener = listener
	srv.Start()
	defer srv.Close()

	handler := newTestModelsHandler(testPassword)
	handler.SetModelStore(&mockModelReader{model: "shared-model"})

	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("userID", "user-1"); c.Next() })
	router.GET("/api/v1/workspaces/:id/models", handler.ListModels)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/models", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	var resp struct {
		Models                 []annotatedModel `json:"models"`
		CurrentModel           string           `json:"currentModel"`
		CurrentModelProviderID string           `json:"currentModelProviderID"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Equal(t, "shared-model", resp.CurrentModel)
	require.Equal(t, "", resp.CurrentModelProviderID,
		"collision must produce empty currentModelProviderID")
}

// TestListModels_CurrentModelProviderID_RelayActive verifies that when
// relayActive=true AND the relay injector has run (relayInjected=true from
// statusz), a free-tier opencode model is correctly remapped to "opencode-relay"
// in currentModelProviderID. This catches regressions if the remap logic or
// the annotated-model iteration order changes.
func TestListModels_CurrentModelProviderID_RelayActive(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	const testPassword = "relay-providerid-pw"
	listener, err := net.Listen("tcp", "127.0.0.1:4096")
	if err != nil {
		t.Skip("port 4096 not available")
	}
	// Also mock agentd admin port (4098) to serve readyz with RelayInjected=true.
	adminListener, err := net.Listen("tcp", "127.0.0.1:4098")
	if err != nil {
		t.Skip("port 4098 not available")
	}

	// Free-tier opencode model: cost.input==0, providerID=="opencode" →
	// annotateModels remaps providerID to "opencode-relay" when relayActive=true
	// AND relayInjected=true (from readyz).
	models := `{"connected":["opencode"],"all":[{"id":"opencode","models":{
		"glm-5.1-free":{"id":"glm-5.1-free","name":"GLM 5.1 Free","cost":{"input":0,"output":0}}
	}}]}`

	// opencode server (port 4096) — serves GET /api/model
	srv := httptest.NewUnstartedServer(authEnforcingHandler(testPassword, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(v2ModelCatalog(t, models)))
	}))
	srv.Listener = listener
	srv.Start()
	defer srv.Close()

	// agentd admin server (port 4098) — serves /v1/readyz with RelayInjected=true
	statuszBody, _ := json.Marshal(agentd.ReadyzResponse{RelayInjected: true})
	adminSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(statuszBody)
	}))
	adminSrv.Listener = adminListener
	adminSrv.Start()
	defer adminSrv.Close()

	handler := newTestModelsHandler(testPassword)
	handler.SetModelStore(&mockModelReader{model: "glm-5.1-free"})
	handler.SetRelayActive(true)
	// Wire a relayChecker that hits the agentd admin server (port 4098)
	// started above. Without this, h.relayChecker is nil and the handler
	// skips the readyz check, leaving relayInjected=false (Bug: assertion
	// would see "opencode" instead of "opencode-relay").
	handler.SetRelayChecker(func(_ context.Context, _, _ string) bool {
		req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:4098/v1/readyz", nil)
		if err != nil {
			return false
		}
		req.Header.Set("Authorization", "Bearer "+testPassword)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return false
		}
		var rz struct {
			RelayInjected bool `json:"relay_injected"`
		}
		if json.NewDecoder(resp.Body).Decode(&rz) != nil {
			return false
		}
		return rz.RelayInjected
	})

	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("userID", "user-1"); c.Next() })
	router.GET("/api/v1/workspaces/:id/models", handler.ListModels)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/models", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	var resp struct {
		Models                 []annotatedModel `json:"models"`
		CurrentModel           string           `json:"currentModel"`
		CurrentModelProviderID string           `json:"currentModelProviderID"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Equal(t, "glm-5.1-free", resp.CurrentModel)
	require.Equal(t, "opencode-relay", resp.CurrentModelProviderID,
		"relay remap must be reflected in currentModelProviderID when relayInjected=true")
}

// TestListModels_RelayActive_PersonalKey_NoRemap verifies that when
// relayActive=true but the relay injector was skipped (RelayInjected=false in
// readyz — personal opencode key), free models are NOT remapped to
// opencode-relay. This is Bug 3.
func TestListModels_RelayActive_PersonalKey_NoRemap(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	const testPassword = "personal-key-pw"
	listener, err := net.Listen("tcp", "127.0.0.1:4096")
	if err != nil {
		t.Skip("port 4096 not available")
	}
	adminListener, err := net.Listen("tcp", "127.0.0.1:4098")
	if err != nil {
		t.Skip("port 4098 not available")
	}

	models := `{"connected":["opencode"],"all":[{"id":"opencode","models":{
		"free-model":{"id":"free-model","name":"Free","cost":{"input":0,"output":0}}
	}}]}`

	srv := httptest.NewUnstartedServer(authEnforcingHandler(testPassword, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(v2ModelCatalog(t, models)))
	}))
	srv.Listener = listener
	srv.Start()
	defer srv.Close()

	// readyz returns RelayInjected=false — relay was skipped (personal key)
	statuszBody, _ := json.Marshal(agentd.ReadyzResponse{RelayInjected: false})
	adminSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(statuszBody)
	}))
	adminSrv.Listener = adminListener
	adminSrv.Start()
	defer adminSrv.Close()

	handler := newTestModelsHandler(testPassword)
	handler.SetRelayActive(true)
	// Wire a relayChecker that hits the agentd admin server (port 4098)
	// started above. Without this, h.relayChecker is nil and the handler
	// skips the readyz check — the test would pass for the wrong reason
	// (nil checker → no remap, instead of readyz=false → no remap).
	handler.SetRelayChecker(func(_ context.Context, _, _ string) bool {
		req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:4098/v1/readyz", nil)
		if err != nil {
			return false
		}
		req.Header.Set("Authorization", "Bearer "+testPassword)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return false
		}
		var rz struct {
			RelayInjected bool `json:"relay_injected"`
		}
		if json.NewDecoder(resp.Body).Decode(&rz) != nil {
			return false
		}
		return rz.RelayInjected
	})

	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("userID", "user-1"); c.Next() })
	router.GET("/api/v1/workspaces/:id/models", handler.ListModels)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/models", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	var resp struct {
		Models []annotatedModel `json:"models"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Models, 1)
	require.Equal(t, "opencode", resp.Models[0].ProviderID,
		"free model must NOT be remapped to opencode-relay when relay injector was skipped (personal key)")
}

// TestListModels_CacheInvalidatedOnRelayInjectedTransition is a regression
// test for LLMSafeSpaces#467. The model cache stores a snapshot of annotated
// models keyed only by workspaceID. If the cache was populated while
// relayInjected=false (pre-injection state — free models providerID="opencode")
// and a subsequent request lands during the cache TTL (5s) after the relay
// injector has completed (relayInjected=true now), the cached pre-injection
// snapshot is served even though the workspace's free models are now resolved
// through the relay (providerID="opencode-relay") at every other layer
// (agent-config.json, opencode auth, etc.).
//
// Observed in production: a fresh workspace's first /models call landed
// during the ~20s post-injection cache window (5s API cache + 15s agentd
// providerCache), returned currentModelProviderID="opencode" alongside a
// fully pre-injection models[] array. The frontend faithfully forwarded
// providerID="opencode" in the next /prompt POST. opencode rejected the
// request because "opencode" is in disabled_providers post-injection and
// the requested free model lives under "opencode-relay". User sees silent
// send failure on every first-message-after-workspace-creation attempt.
//
// Fix: when serving from cache, re-check the current relayInjected state
// via relayChecker. If it differs from the cached payload's RelayInjected,
// evict the cache and re-fetch. The relayChecker call is cheap (hits
// agentd's own 15s cache in the steady state) compared to letting the
// stale window serve broken responses for ~20s.
//
// This test: pre-populates the cache with relayInjected=false payload,
// then issues a request with the live relayChecker returning true. The
// served response MUST reflect relayInjected=true (free model remapped
// to "opencode-relay"), proving the cache was invalidated and refreshed.
func TestListModels_CacheInvalidatedOnRelayInjectedTransition(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	const testPassword = "cache-invalidate-pw"
	listener, err := net.Listen("tcp", "127.0.0.1:4096")
	if err != nil {
		t.Skip("port 4096 not available")
	}
	adminListener, err := net.Listen("tcp", "127.0.0.1:4098")
	if err != nil {
		t.Skip("port 4098 not available")
	}

	// Free-tier opencode model — eligible for the relay remap when
	// relayInjected=true.
	models := `{"connected":["opencode"],"all":[{"id":"opencode","models":{
		"big-pickle":{"id":"big-pickle","name":"Big Pickle","cost":{"input":0,"output":0}}
	}}]}`

	srv := httptest.NewUnstartedServer(authEnforcingHandler(testPassword, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(v2ModelCatalog(t, models)))
	}))
	srv.Listener = listener
	srv.Start()
	defer srv.Close()

	// Live agentd readyz returns relayInjected=true — the injector has run.
	statuszBody, _ := json.Marshal(agentd.ReadyzResponse{RelayInjected: true})
	adminSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(statuszBody)
	}))
	adminSrv.Listener = adminListener
	adminSrv.Start()
	defer adminSrv.Close()

	handler := newTestModelsHandler(testPassword)
	handler.SetModelStore(&mockModelReader{model: "big-pickle"})
	handler.SetRelayActive(true)
	handler.SetRelayChecker(func(_ context.Context, _, _ string) bool {
		req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:4098/v1/readyz", nil)
		if err != nil {
			return false
		}
		req.Header.Set("Authorization", "Bearer "+testPassword)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}
		defer func() { _ = resp.Body.Close() }()
		var rz struct {
			RelayInjected bool `json:"relay_injected"`
		}
		if json.NewDecoder(resp.Body).Decode(&rz) != nil {
			return false
		}
		return rz.RelayInjected
	})

	// Pre-populate the cache with a pre-injection snapshot — RelayInjected:false,
	// big-pickle.providerID="opencode". Reproduces the moment the API server
	// cached a fetch made just before the injector completed.
	stalePayload := modelCachePayload{
		Models: []annotatedModel{{
			ID:            "big-pickle",
			ProviderID:    "opencode",
			Name:          "Big Pickle",
			Enabled:       true,
			Availability:  ModelFreeTier,
			Tier:          "free",
			FreeTier:      true,
			ProxyRequired: true,
		}},
		RelayInjected: false,
	}
	serialized, err := json.Marshal(stalePayload)
	require.NoError(t, err)
	cache := NewInMemoryModelCache()
	cache.Set("ws-1", serialized)
	handler.SetModelCache(cache)

	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("userID", "user-1"); c.Next() })
	router.GET("/api/v1/workspaces/:id/models", handler.ListModels)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/models", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	var resp struct {
		Models                 []annotatedModel `json:"models"`
		CurrentModel           string           `json:"currentModel"`
		CurrentModelProviderID string           `json:"currentModelProviderID"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))

	require.Equal(t, "big-pickle", resp.CurrentModel)
	require.Equal(t, "opencode-relay", resp.CurrentModelProviderID,
		"cache must be invalidated when relayInjected transitions false→true, "+
			"so the served response reflects the post-injection relay remap. "+
			"Issue #467.")

	require.Len(t, resp.Models, 1, "should still return the one model")
	require.Equal(t, "opencode-relay", resp.Models[0].ProviderID,
		"models[] entries must also reflect the post-injection remap (same "+
			"snapshot as currentModelProviderID — they come from the same "+
			"annotated slice). Issue #467.")
}

// TestListModels_CacheSteadyState_NoRefetchWhenInjectedMatches asserts the
// steady-state path through the new cache-invalidation guard: when the cache
// holds a payload with the SAME RelayInjected value as the live relayChecker
// reports, the handler MUST serve the cached snapshot WITHOUT calling
// agentClient.ListModels again. Without this assertion, an always-evict
// regression (e.g. flipping `!=` to `==`, or making the inner body
// unconditional) would pass every existing test while completely defeating
// the cache under the production relay-default. Issue #467 review feedback.
func TestListModels_CacheSteadyState_NoRefetchWhenInjectedMatches(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	const testPassword = "steady-state-pw"
	listener, err := net.Listen("tcp", "127.0.0.1:4096")
	if err != nil {
		t.Skip("port 4096 not available")
	}
	adminListener, err := net.Listen("tcp", "127.0.0.1:4098")
	if err != nil {
		t.Skip("port 4098 not available")
	}

	// Count agentClient.ListModels invocations by counting requests to the
	// real opencode test server.
	var listModelsCalls atomic.Int64
	models := `{"connected":["opencode"],"all":[{"id":"opencode","models":{
		"big-pickle":{"id":"big-pickle","name":"Big Pickle","cost":{"input":0,"output":0}}
	}}]}`
	srv := httptest.NewUnstartedServer(authEnforcingHandler(testPassword, func(w http.ResponseWriter, r *http.Request) {
		listModelsCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(v2ModelCatalog(t, models)))
	}))
	srv.Listener = listener
	srv.Start()
	defer srv.Close()

	// Live readyz: relayInjected=true — matches the cached payload below.
	statuszBody, _ := json.Marshal(agentd.ReadyzResponse{RelayInjected: true})
	adminSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(statuszBody)
	}))
	adminSrv.Listener = adminListener
	adminSrv.Start()
	defer adminSrv.Close()

	handler := newTestModelsHandler(testPassword)
	handler.SetModelStore(&mockModelReader{model: "big-pickle"})
	handler.SetRelayActive(true)
	handler.SetRelayChecker(func(_ context.Context, _, _ string) bool {
		req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:4098/v1/readyz", nil)
		if err != nil {
			return false
		}
		req.Header.Set("Authorization", "Bearer "+testPassword)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}
		defer func() { _ = resp.Body.Close() }()
		var rz struct {
			RelayInjected bool `json:"relay_injected"`
		}
		if json.NewDecoder(resp.Body).Decode(&rz) != nil {
			return false
		}
		return rz.RelayInjected
	})

	// Seed the cache with a post-injection (relayInjected=true) snapshot
	// matching what a fresh fetch would have produced. The steady-state
	// guard MUST recognize live==cached and serve this without refetching.
	cachedPayload := modelCachePayload{
		Models: []annotatedModel{{
			ID:            "big-pickle",
			ProviderID:    "opencode-relay",
			Name:          "Big Pickle",
			Enabled:       true,
			Availability:  ModelFreeTier,
			Tier:          "free",
			FreeTier:      true,
			ProxyRequired: true,
		}},
		RelayInjected: true,
	}
	serialized, err := json.Marshal(cachedPayload)
	require.NoError(t, err)
	cache := NewInMemoryModelCache()
	cache.Set("ws-1", serialized)
	handler.SetModelCache(cache)

	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("userID", "user-1"); c.Next() })
	router.GET("/api/v1/workspaces/:id/models", handler.ListModels)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/models", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	var resp struct {
		Models                 []annotatedModel `json:"models"`
		CurrentModel           string           `json:"currentModel"`
		CurrentModelProviderID string           `json:"currentModelProviderID"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))

	require.Equal(t, "opencode-relay", resp.CurrentModelProviderID,
		"cached relayInjected=true snapshot must be served when live state matches")
	require.Equal(t, int64(0), listModelsCalls.Load(),
		"agentClient.ListModels MUST NOT be called when the cached payload's "+
			"RelayInjected matches the live relayChecker result. This guards against "+
			"an always-evict regression that would defeat the cache entirely under "+
			"the production relay-default. Issue #467 review feedback.")
}

// TestListModels_CacheInvalidatedOnReverseTransition asserts the symmetric
// case: cache holds relayInjected=true (post-injection state), but the live
// relayChecker now returns false (e.g. admin disabled the relay, or the
// relay-router peers ConfigMap was cleared, causing agentd's readyz to flip
// back). The guard must evict and re-annotate as the non-relayed state.
// The PR body documents this direction is supported; this test pins it.
// Without this, a future directional rewrite (e.g. `live && !cached`) would
// silently break the reverse path. Issue #467 review feedback.
func TestListModels_CacheInvalidatedOnReverseTransition(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	const testPassword = "reverse-transition-pw"
	listener, err := net.Listen("tcp", "127.0.0.1:4096")
	if err != nil {
		t.Skip("port 4096 not available")
	}
	adminListener, err := net.Listen("tcp", "127.0.0.1:4098")
	if err != nil {
		t.Skip("port 4098 not available")
	}

	models := `{"connected":["opencode"],"all":[{"id":"opencode","models":{
		"big-pickle":{"id":"big-pickle","name":"Big Pickle","cost":{"input":0,"output":0}}
	}}]}`
	srv := httptest.NewUnstartedServer(authEnforcingHandler(testPassword, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(v2ModelCatalog(t, models)))
	}))
	srv.Listener = listener
	srv.Start()
	defer srv.Close()

	// Live readyz: relayInjected=false — relay is no longer injected
	// (admin disabled it, or the controller cleared the peers).
	statuszBody, _ := json.Marshal(agentd.ReadyzResponse{RelayInjected: false})
	adminSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(statuszBody)
	}))
	adminSrv.Listener = adminListener
	adminSrv.Start()
	defer adminSrv.Close()

	handler := newTestModelsHandler(testPassword)
	handler.SetModelStore(&mockModelReader{model: "big-pickle"})
	handler.SetRelayActive(true)
	handler.SetRelayChecker(func(_ context.Context, _, _ string) bool {
		req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:4098/v1/readyz", nil)
		if err != nil {
			return false
		}
		req.Header.Set("Authorization", "Bearer "+testPassword)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}
		defer func() { _ = resp.Body.Close() }()
		var rz struct {
			RelayInjected bool `json:"relay_injected"`
		}
		if json.NewDecoder(resp.Body).Decode(&rz) != nil {
			return false
		}
		return rz.RelayInjected
	})

	// Seed cache with a post-injection (relayInjected=true) snapshot —
	// the model was remapped to opencode-relay at that time. The live
	// state has since reverted to false; the guard MUST evict and
	// re-annotate as non-relayed (providerID="opencode").
	stalePayload := modelCachePayload{
		Models: []annotatedModel{{
			ID:            "big-pickle",
			ProviderID:    "opencode-relay",
			Name:          "Big Pickle",
			Enabled:       true,
			Availability:  ModelFreeTier,
			Tier:          "free",
			FreeTier:      true,
			ProxyRequired: true,
		}},
		RelayInjected: true,
	}
	serialized, err := json.Marshal(stalePayload)
	require.NoError(t, err)
	cache := NewInMemoryModelCache()
	cache.Set("ws-1", serialized)
	handler.SetModelCache(cache)

	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("userID", "user-1"); c.Next() })
	router.GET("/api/v1/workspaces/:id/models", handler.ListModels)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/models", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	var resp struct {
		Models                 []annotatedModel `json:"models"`
		CurrentModel           string           `json:"currentModel"`
		CurrentModelProviderID string           `json:"currentModelProviderID"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))

	require.Equal(t, "big-pickle", resp.CurrentModel)
	require.Equal(t, "opencode", resp.CurrentModelProviderID,
		"reverse transition true→false must evict the cache and re-annotate as "+
			"the non-relayed state. The PR body claims this direction is supported; "+
			"this test pins it. Issue #467 review feedback.")
	require.Len(t, resp.Models, 1)
	require.Equal(t, "opencode", resp.Models[0].ProviderID,
		"models[] entries must also reflect the post-eviction non-relayed state")
}

// (TestDoReload_EvictsModelCache removed in PR #494: doReload was
// deleted as part of the agentpush.Service extraction. The equivalent
// invariant — "successful push evicts the workspace's model cache" —
// is now covered by TestPush_SuccessEvictsModelCache in
// api/internal/services/agentpush/agentpush_test.go, at the level of
// the shared implementation both this handler and the workspace
// service consume.)

// --- SetModel qualified persistence + org-policy enforcement (2026-08-16 follow-up) ---

// mockPolicyChecker stubs OrgPolicyChecker for SetModel policy tests.
type mockPolicyChecker struct {
	policy *types.OrgPolicyValues
	err    error
}

func (m *mockPolicyChecker) GetEffectivePolicy(_ context.Context, _ string) (*types.OrgPolicyValues, error) {
	return m.policy, m.err
}

// newSetModelCatalogServer stands up the opencode mock (port 4096) serving a
// single-provider catalog and capturing PATCH /api/experimental/config bodies.
func newSetModelCatalogServer(t *testing.T, password string) (*httptest.Server, *string) {
	t.Helper()
	var receivedModel string
	listener, err := net.Listen("tcp", "127.0.0.1:4096")
	if err != nil {
		t.Skip("port 4096 not available")
	}
	srv := httptest.NewUnstartedServer(authEnforcingHandler(password, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/model":
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(v2ModelCatalog(t, `{"connected":["openai"],"all":[{"id":"openai","models":{"gpt-5.5":{"id":"gpt-5.5","name":"GPT-5.5","cost":{"input":5,"output":15}}}}]}`)))
		case r.Method == http.MethodPatch && r.URL.Path == "/api/experimental/config":
			receivedModel = v2PatchedModel(r)
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	srv.Listener = listener
	srv.Start()
	t.Cleanup(srv.Close)
	return srv, &receivedModel
}

func putModel(t *testing.T, handler *ModelsHandler, body string) *httptest.ResponseRecorder {
	t.Helper()
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("userID", "user-1"); c.Next() })
	router.PUT("/api/v1/workspaces/:id/model", handler.SetModel)
	req := httptest.NewRequest(http.MethodPut, "/api/v1/workspaces/ws-1/model", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

// TestSetModel_PersistsQualifiedForm pins the qualified-persistence fix: when
// the catalog resolves the selection, the DB must store "providerID/modelID"
// so boot-time resolution is deterministic (incident 2026-08-16 follow-up —
// flat persistence is what made boot re-resolution fragile).
func TestSetModel_PersistsQualifiedForm(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	_, received := newSetModelCatalogServer(t, "qual-pw")
	updater := &mockWSUpdater{ownerUserID: "user-1"}
	handler := newTestModelsHandler("qual-pw")
	handler.SetModelStore(updater)

	w := putModel(t, handler, `{"model":"gpt-5.5"}`)
	require.Equal(t, http.StatusOK, w.Code)

	require.Len(t, updater.calls, 1)
	require.NotNil(t, updater.calls[0].DefaultModel)
	assert.Equal(t, "openai/gpt-5.5", *updater.calls[0].DefaultModel,
		"catalog-resolvable selections must persist qualified")
	assert.Equal(t, "openai/gpt-5.5", *received, "live push unchanged")
}

// TestSetModel_AcceptsQualifiedRequest verifies round-trip compatibility once
// the DB stores qualified values: a client echoing a previously persisted
// "provider/model" selection must be accepted, validated, and re-resolved.
func TestSetModel_AcceptsQualifiedRequest(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	_, received := newSetModelCatalogServer(t, "qual-req-pw")
	updater := &mockWSUpdater{ownerUserID: "user-1"}
	handler := newTestModelsHandler("qual-req-pw")
	handler.SetModelStore(updater)

	w := putModel(t, handler, `{"model":"openai/gpt-5.5"}`)
	require.Equal(t, http.StatusOK, w.Code, "qualified request must be accepted")

	require.Len(t, updater.calls, 1)
	assert.Equal(t, "openai/gpt-5.5", *updater.calls[0].DefaultModel)
	assert.Equal(t, "openai/gpt-5.5", *received)
}

// TestSetModel_PersistsFlat_WhenCatalogUnavailable pins the degraded path:
// pod down (catalog nil) → optimistic flat persistence, exactly as before.
func TestSetModel_PersistsFlat_WhenCatalogUnavailable(t *testing.T) {
	gin.SetMode(gin.TestMode)

	updater := &mockWSUpdater{ownerUserID: "user-1"}
	handler := newTestModelsHandlerNoPod() // catalog fetch fails → nil
	handler.SetModelStore(updater)

	w := putModel(t, handler, `{"model":"glm-5.3"}`)
	require.Equal(t, http.StatusOK, w.Code)

	require.Len(t, updater.calls, 1)
	assert.Equal(t, "glm-5.3", *updater.calls[0].DefaultModel)
}

// TestSetModel_OrgPolicyDenied_Returns403 closes the enforcement gap: policy
// was checked only in ListModels (hide-by-filtering); SetModel accepted and
// persisted anything catalog-valid. Denied model → 403, nothing persisted.
func TestSetModel_OrgPolicyDenied_Returns403(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	newSetModelCatalogServer(t, "policy-pw")
	updater := &mockWSUpdater{ownerUserID: "user-1", orgID: "org-1"}
	handler := newTestModelsHandler("policy-pw")
	handler.SetModelStore(updater)
	handler.SetPolicyChecker(&mockPolicyChecker{policy: &types.OrgPolicyValues{
		AllowedModels: &[]string{"glm-5.3"},
	}})

	w := putModel(t, handler, `{"model":"gpt-5.5"}`)
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Empty(t, updater.calls, "denied selection must not be persisted")
}

// TestSetModel_OrgPolicyProviderDenied_Returns403 covers the provider axis.
func TestSetModel_OrgPolicyProviderDenied_Returns403(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	newSetModelCatalogServer(t, "policy-prov-pw")
	updater := &mockWSUpdater{ownerUserID: "user-1", orgID: "org-1"}
	handler := newTestModelsHandler("policy-prov-pw")
	handler.SetModelStore(updater)
	handler.SetPolicyChecker(&mockPolicyChecker{policy: &types.OrgPolicyValues{
		AllowedModels:    &[]string{"gpt-5.5"},
		AllowedProviders: &[]string{"anthropic"},
	}})

	w := putModel(t, handler, `{"model":"gpt-5.5"}`)
	assert.Equal(t, http.StatusForbidden, w.Code, "model allowed but provider openai is not")
	assert.Empty(t, updater.calls)
}

// TestSetModel_OrgPolicyAllowed_Proceeds covers the positive path.
func TestSetModel_OrgPolicyAllowed_Proceeds(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	newSetModelCatalogServer(t, "policy-ok-pw")
	updater := &mockWSUpdater{ownerUserID: "user-1", orgID: "org-1"}
	handler := newTestModelsHandler("policy-ok-pw")
	handler.SetModelStore(updater)
	handler.SetPolicyChecker(&mockPolicyChecker{policy: &types.OrgPolicyValues{
		AllowedModels:    &[]string{"gpt-5.5"},
		AllowedProviders: &[]string{"openai"},
	}})

	w := putModel(t, handler, `{"model":"gpt-5.5"}`)
	require.Equal(t, http.StatusOK, w.Code)
	require.Len(t, updater.calls, 1)
	assert.Equal(t, "openai/gpt-5.5", *updater.calls[0].DefaultModel)
}

// TestListModels_CurrentModelQualifiedInDB verifies backward compatibility of
// the read path once SetModel persists qualified: currentModel is still
// returned flat, the provider is resolved, and the row is marked Selected.
func TestListModels_CurrentModelQualifiedInDB(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	const testPassword = "qual-current-pw"
	listener, err := net.Listen("tcp", "127.0.0.1:4096")
	if err != nil {
		t.Skip("port 4096 not available")
	}
	models := `{"connected":["thekao"],"all":[{"id":"thekao","models":{
		"glm-5.1":{"id":"glm-5.1","name":"GLM 5.1","cost":{"input":1,"output":2}},
		"gpt-5.4":{"id":"gpt-5.4","name":"GPT 5.4","cost":{"input":1,"output":2}}
	}}]}`
	srv := httptest.NewUnstartedServer(authEnforcingHandler(testPassword, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(v2ModelCatalog(t, models)))
	}))
	srv.Listener = listener
	srv.Start()
	defer srv.Close()

	handler := newTestModelsHandler(testPassword)
	handler.SetModelStore(&mockModelReader{model: "thekao/glm-5.1"})

	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("userID", "user-1"); c.Next() })
	router.GET("/api/v1/workspaces/:id/models", handler.ListModels)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/models", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	var resp struct {
		Models                 []annotatedModel `json:"models"`
		CurrentModel           string           `json:"currentModel"`
		CurrentModelProviderID string           `json:"currentModelProviderID"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "glm-5.1", resp.CurrentModel,
		"response stays flat for client compatibility; qualified is a storage detail")
	assert.Equal(t, "thekao", resp.CurrentModelProviderID)
	selected := 0
	for _, m := range resp.Models {
		if m.Selected {
			selected++
			assert.Equal(t, "glm-5.1", m.ID)
		}
	}
	assert.Equal(t, 1, selected, "the DB-selected model must be marked Selected exactly once")
}

// --- #912 review round 2: enforcement-path coverage ---

// TestSetModel_PodDown_OrgPolicyStillEnforcesModelAxis pins finding 2: the
// policy check previously nested inside `if catalog != nil`, so a down pod
// (or a catalog parse failure) bypassed org policy entirely while still
// persisting the selection. The model axis does not depend on the catalog
// and must always be enforced.
func TestSetModel_PodDown_OrgPolicyStillEnforcesModelAxis(t *testing.T) {
	gin.SetMode(gin.TestMode)

	updater := &mockWSUpdater{ownerUserID: "user-1", orgID: "org-1"}
	handler := newTestModelsHandlerNoPod() // catalog fetch fails → nil
	handler.SetModelStore(updater)
	handler.SetPolicyChecker(&mockPolicyChecker{policy: &types.OrgPolicyValues{
		AllowedModels: &[]string{"glm-5.3"},
	}})

	w := putModel(t, handler, `{"model":"gpt-5.5"}`)
	assert.Equal(t, http.StatusForbidden, w.Code,
		"pod-down must not bypass the org allowed-models policy")
	assert.Empty(t, updater.calls)
}

// TestSetModel_PodDown_QualifiedRequest_ProviderAxisEnforced covers the
// degraded path's provider axis: a qualified request persists verbatim
// when the catalog is unavailable, so its prefix must be policy-checked.
func TestSetModel_PodDown_QualifiedRequest_ProviderAxisEnforced(t *testing.T) {
	gin.SetMode(gin.TestMode)

	updater := &mockWSUpdater{ownerUserID: "user-1", orgID: "org-1"}
	handler := newTestModelsHandlerNoPod()
	handler.SetModelStore(updater)
	handler.SetPolicyChecker(&mockPolicyChecker{policy: &types.OrgPolicyValues{
		AllowedModels:    &[]string{"gpt-5.5"},
		AllowedProviders: &[]string{"openai"},
	}})

	w := putModel(t, handler, `{"model":"evil/gpt-5.5"}`)
	assert.Equal(t, http.StatusForbidden, w.Code,
		"the degraded path persists the request prefix verbatim — it must be policy-checked")
	assert.Empty(t, updater.calls)
}

// TestSetModel_PodDown_QualifiedRequest_AllowedPrefix_Persists the
// positive degraded path: allowed model + allowed prefix persists verbatim.
func TestSetModel_PodDown_QualifiedRequest_AllowedPrefix_Persists(t *testing.T) {
	gin.SetMode(gin.TestMode)

	updater := &mockWSUpdater{ownerUserID: "user-1", orgID: "org-1"}
	handler := newTestModelsHandlerNoPod()
	handler.SetModelStore(updater)
	handler.SetPolicyChecker(&mockPolicyChecker{policy: &types.OrgPolicyValues{
		AllowedModels:    &[]string{"gpt-5.5"},
		AllowedProviders: &[]string{"openai"},
	}})

	w := putModel(t, handler, `{"model":"openai/gpt-5.5"}`)
	require.Equal(t, http.StatusOK, w.Code)
	require.Len(t, updater.calls, 1)
	assert.Equal(t, "openai/gpt-5.5", *updater.calls[0].DefaultModel)
}

// TestSetModel_RequestPrefixDiffersFromResolution pins finding 3: for a
// qualified request whose prefix differs from the catalog resolution, the
// persisted value must be the catalog-resolved form — the same provider
// the policy checked and the live push routes. Persisting the unchecked
// request prefix made pod-restart routing flip to a never-checked provider.
func TestSetModel_RequestPrefixDiffersFromResolution(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	_, received := newSetModelCatalogServer(t, "mismatch-pw")
	updater := &mockWSUpdater{ownerUserID: "user-1", orgID: "org-1"}
	handler := newTestModelsHandler("mismatch-pw")
	handler.SetModelStore(updater)
	// openai allowed (it's the resolved provider); "evil" not listed.
	handler.SetPolicyChecker(&mockPolicyChecker{policy: &types.OrgPolicyValues{
		AllowedModels:    &[]string{"gpt-5.5"},
		AllowedProviders: &[]string{"openai"},
	}})

	// Request carries a mismatched prefix ("evil") the org denies. On the
	// HEALTHY path this is ALLOWED (round 4, finding 3): the catalog
	// resolution ("openai/gpt-5.5") is both what routes and what persists,
	// so the "evil" prefix never reaches routing or the DB — denying here
	// would false-deny slashed catalog IDs whose first segment is a vendor
	// namespace. The degraded-path prefix check is pinned separately by
	// TestSetModel_PodDown_QualifiedRequest_ProviderAxisEnforced.
	w := putModel(t, handler, `{"model":"evil/gpt-5.5"}`)
	require.Equal(t, http.StatusOK, w.Code,
		"healthy path: the resolution routes and persists; the advisory prefix is never load-bearing")
	require.Len(t, updater.calls, 1)
	assert.Equal(t, "openai/gpt-5.5", *updater.calls[0].DefaultModel,
		"persistence must follow the catalog resolution, not the request prefix")
	assert.Equal(t, "openai/gpt-5.5", *received)
}

// TestSetModel_PolicyError_FailsOpen pins the fail-open semantics of the
// SetModel policy check on GetEffectivePolicy errors (governance filter,
// not an availability gate — matches ListModels).
func TestSetModel_PolicyError_FailsOpen(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	newSetModelCatalogServer(t, "failopen-pw")
	updater := &mockWSUpdater{ownerUserID: "user-1", orgID: "org-1"}
	handler := newTestModelsHandler("failopen-pw")
	handler.SetModelStore(updater)
	handler.SetPolicyChecker(&mockPolicyChecker{err: errPolicyUnavailable})

	w := putModel(t, handler, `{"model":"gpt-5.5"}`)
	require.Equal(t, http.StatusOK, w.Code, "policy-infra error must fail open")
	require.Len(t, updater.calls, 1)
}

var errPolicyUnavailable = errors.New("policy backend unavailable")

// TestSetModel_SlashedCatalogModelID_Selectable pins round-3 finding 2:
// OpenRouter-style catalogs advertise model IDs containing "/" (e.g.
// "anthropic/claude-sonnet-4.5" under provider "openrouter"). ListModels
// advertises the ID verbatim; SetModel must accept it (the flat-split
// regression 400'd on the API's own advertised ID).
func TestSetModel_SlashedCatalogModelID_Selectable(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	const testPassword = "slashed-pw"
	listener, err := net.Listen("tcp", "127.0.0.1:4096")
	if err != nil {
		t.Skip("port 4096 not available")
	}
	var receivedModel string
	srv := httptest.NewUnstartedServer(authEnforcingHandler(testPassword, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/model":
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(v2ModelCatalog(t, `{"connected":["openrouter"],"all":[{"id":"openrouter","models":{
				"anthropic/claude-sonnet-4.5":{"id":"anthropic/claude-sonnet-4.5","name":"Claude Sonnet 4.5","cost":{"input":3,"output":15}}
			}}]}`)))
		case r.Method == http.MethodPatch && r.URL.Path == "/api/experimental/config":
			receivedModel = v2PatchedModel(r)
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

	w := putModel(t, handler, `{"model":"anthropic/claude-sonnet-4.5"}`)
	require.Equal(t, http.StatusOK, w.Code,
		"a model ID the catalog advertises must be selectable")

	require.Len(t, updater.calls, 1)
	assert.Equal(t, "openrouter/anthropic/claude-sonnet-4.5", *updater.calls[0].DefaultModel,
		"persistence must carry the catalog resolution: provider + slashed model ID")
	assert.Equal(t, "openrouter/anthropic/claude-sonnet-4.5", receivedModel)
}

// TestSetModel_SlashedCatalogModelID_OrgPolicy provider axis for the
// slashed-catalog shape: the RESOLVED provider (first segment) is checked.
func TestSetModel_SlashedCatalogModelID_OrgPolicy(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	const testPassword = "slashed-pol-pw"
	listener, err := net.Listen("tcp", "127.0.0.1:4096")
	if err != nil {
		t.Skip("port 4096 not available")
	}
	srv := httptest.NewUnstartedServer(authEnforcingHandler(testPassword, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/model" {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(v2ModelCatalog(t, `{"connected":["openrouter"],"all":[{"id":"openrouter","models":{
				"anthropic/claude-sonnet-4.5":{"id":"anthropic/claude-sonnet-4.5","name":"x","cost":{"input":1,"output":1}}
			}}]}`)))
			return
		}
		http.NotFound(w, r)
	}))
	srv.Listener = listener
	srv.Start()
	defer srv.Close()

	updater := &mockWSUpdater{ownerUserID: "user-1", orgID: "org-1"}
	handler := newTestModelsHandler(testPassword)
	handler.SetModelStore(updater)
	handler.SetPolicyChecker(&mockPolicyChecker{policy: &types.OrgPolicyValues{
		AllowedModels:    &[]string{"anthropic/claude-sonnet-4.5"},
		AllowedProviders: &[]string{"openai"},
	}})

	w := putModel(t, handler, `{"model":"anthropic/claude-sonnet-4.5"}`)
	assert.Equal(t, http.StatusForbidden, w.Code,
		"model allowed by name but the resolution routes via openrouter, which the org denies")
	assert.Empty(t, updater.calls)
}

// TestListModels_TailAllowlist_ShowsSlashedCatalogModel pins the round-6
// alignment: an org allowlisting only the bare tail of a slashed catalog ID
// must see the model in ListModels — SetModel and the prompt path accept
// the tail, so hiding it here created a hidden-but-selectable ambiguity.
func TestListModels_TailAllowlist_ShowsSlashedCatalogModel(t *testing.T) {
	clearModelCache()
	gin.SetMode(gin.TestMode)

	const testPassword = "taillist-pw"
	listener, err := net.Listen("tcp", "127.0.0.1:4096")
	if err != nil {
		t.Skip("port 4096 not available")
	}
	models := `{"connected":["openrouter"],"all":[{"id":"openrouter","models":{
		"anthropic/claude-sonnet-4.5":{"id":"anthropic/claude-sonnet-4.5","name":"Claude","cost":{"input":3,"output":15}}
	}}]}`
	srv := httptest.NewUnstartedServer(authEnforcingHandler(testPassword, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(v2ModelCatalog(t, models)))
	}))
	srv.Listener = listener
	srv.Start()
	defer srv.Close()

	handler := newTestModelsHandler(testPassword)
	handler.SetModelStore(&mockWSUpdater{ownerUserID: "user-1", orgID: "org-1"})
	handler.SetPolicyChecker(&mockPolicyChecker{policy: &types.OrgPolicyValues{
		AllowedModels:    &[]string{"claude-sonnet-4.5"},
		AllowedProviders: &[]string{"openrouter"},
	}})

	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("userID", "user-1"); c.Next() })
	router.GET("/api/v1/workspaces/:id/models", handler.ListModels)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/models", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	var resp struct {
		Models []annotatedModel `json:"models"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Models, 1,
		"a tail-allowlisted slashed catalog model must be visible (aligned with SetModel/prompt acceptance)")
	assert.Equal(t, "anthropic/claude-sonnet-4.5", resp.Models[0].ID)
}
