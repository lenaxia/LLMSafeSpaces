// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	k8smocks "github.com/lenaxia/llmsafespaces/mocks/kubernetes"
	opencode "github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/session"

	"github.com/lenaxia/llmsafespaces/api/internal/services/wsstate"
)

// stubAgentStateChecker is a minimal AgentStateChecker (moved from the
// deleted proxy_chat_buffering_test.go, #828 final batch).
type stubAgentStateChecker struct {
	changedAt time.Time
	err       error
}

func (s stubAgentStateChecker) GetLastCredentialChangedAt(_ context.Context, _ string) (time.Time, error) {
	return s.changedAt, s.err
}

// US-65 e2e integration test: exercises the real handler stack with a
// real Adapter against a mock opencode backend. Verifies the full
// pipeline: gin router -> ProxyHandler -> Adapter -> HTTP -> translate
// -> contract JSON response.

func TestE2E_Adapter_GetHistory_FullPipeline(t *testing.T) {
	// Mock opencode 2.x backend returning the 2.x store shape.
	backend, _ := newV2StoreBackend(t, []string{
		v2UserRecord("msg_1", "hello", 1786400000000),
		`{"id":"msg_2","type":"assistant","model":{"id":"gpt-4o","providerID":"openai"},` +
			`"time":{"created":1786400001000,"completed":1786400002000},"finish":"stop",` +
			`"content":[{"type":"text","text":"hi there"},{"type":"step-start"},{"type":"step-finish"}]}`,
	})

	env := newE2EEnv(t, backend)
	w := env.do(http.MethodGet, "/api/v1/workspaces/ws-1/sessions/ses_1/message?limit=50", nil)

	require.Equal(t, http.StatusOK, w.Code, "handler must return 200")

	// Verify contract-shaped JSON (NOT opencode-shaped).
	var msgs []session.Message
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &msgs), "response must be valid contract JSON")
	require.Len(t, msgs, 2, "both messages must survive translation")

	// First message: user text.
	assert.Equal(t, "msg_1", msgs[0].ID)
	assert.Equal(t, session.MessageUser, msgs[0].Type)
	require.Len(t, msgs[0].Parts, 1, "user message has one text part")
	assert.Equal(t, "hello", msgs[0].Parts[0].Text)

	// Second message: assistant text, step-start/step-finish dropped.
	assert.Equal(t, "msg_2", msgs[1].ID)
	assert.Equal(t, session.MessageAssistant, msgs[1].Type)
	require.Len(t, msgs[1].Parts, 1, "step-start and step-finish must be dropped by translator")
	assert.Equal(t, "hi there", msgs[1].Parts[0].Text)
}

func TestE2E_Adapter_ListSessions_FullPipeline(t *testing.T) {
	// The 2.x session list: busy/idle rides the row's time stamps
	// (time.busy > time.idle = busy), confirmed live by the active
	// registry.
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/info":
			_, _ = w.Write([]byte(`{"version":"2.4.5"}`))
		case "/api/session":
			_, _ = w.Write([]byte(`{"data":[
				{"id":"ses_1","title":"First","time":{"created":1786400000000,"updated":1786400002000,"busy":1786400000000,"idle":1786400002000}},
				{"id":"ses_2","title":"Second","time":{"created":1786400000000,"updated":1786400003000,"busy":1786400003000,"idle":1786400001000}}
			],"cursor":{"next":null}}`))
		case "/api/session/active":
			_, _ = w.Write([]byte(`{"data":{"ses_2":{"type":"busy"}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(backend.Close)

	env := newE2EEnv(t, backend)
	w := env.do(http.MethodGet, "/api/v1/workspaces/ws-1/sessions", nil)

	require.Equal(t, http.StatusOK, w.Code)
	var sessions []session.Session
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &sessions))
	require.Len(t, sessions, 2)
	assert.Equal(t, "ses_1", sessions[0].ID)
	assert.Equal(t, "First", sessions[0].Title)
	assert.Equal(t, session.StatusIdle, sessions[0].Status)
	assert.Equal(t, session.StatusBusy, sessions[1].Status)
}

func TestE2E_Adapter_SendMessage_Error_IncludesCredentialHint(t *testing.T) {
	// When adapter.Send fails AND credentials are stale, the error
	// response must include the needsRefresh hint (same as legacy path).
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(backend.Close)

	env := newE2EEnv(t, backend)

	// Wire agentStateChecker that reports stale credentials.
	env.handler.agentStateChecker = stubAgentStateChecker{
		changedAt: time.Now().Add(-5 * time.Minute),
	}

	body := strings.NewReader(`{"parts":[{"type":"text","text":"hi"}]}`)
	w := env.do(http.MethodPost, "/api/v1/workspaces/ws-1/sessions/ses_1/message", body)

	require.Equal(t, http.StatusBadGateway, w.Code)

	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, true, resp["agentNeedsRefresh"],
		"enrichment must add agentNeedsRefresh when credentials are stale")
	assert.NotEmpty(t, resp["credentialsPendingSince"],
		"enrichment must include timestamp when credentials are stale")
}

func TestE2E_Adapter_GetHistory_Backend500_Returns502(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(backend.Close)

	env := newE2EEnv(t, backend)
	w := env.do(http.MethodGet, "/api/v1/workspaces/ws-1/sessions/ses_1/message?limit=50", nil)
	assert.Equal(t, http.StatusBadGateway, w.Code)
}

// TestE2E_Adapter_GetHistory_ToolPart_Returns200 pins the tool-part
// path through the handler (the #730 class: a tool part the translator
// mis-reads 502s the whole history): the 2.x store's tool content part
// (recorded shape: testdata/history_2_4_5_store_tool.json — state
// sibling to the part-level time anchor) must surface as a correct
// session.ToolPart in the JSON API response.
func TestE2E_Adapter_GetHistory_ToolPart_Returns200(t *testing.T) {
	backend, _ := newV2StoreBackend(t, []string{
		v2AssistantRecord("msg_tool", 1786374885000,
			`{"type":"tool","id":"call_e2e_1","name":"bash","state":{"status":"completed","input":{"command":"echo hi"},"content":[{"type":"text","text":"hi\n"}]},"time":{"created":1786374885930,"ran":1786374885931,"completed":1786374894033}}`),
	})

	env := newE2EEnv(t, backend)
	w := env.do(http.MethodGet, "/api/v1/workspaces/ws-1/sessions/ses_1/message?limit=50", nil)

	require.Equal(t, http.StatusOK, w.Code, "the tool part must NOT 502 the history (issue #730 class)")

	var msgs []session.Message
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &msgs))
	require.Len(t, msgs, 1)
	require.Len(t, msgs[0].Parts, 1)
	assert.Equal(t, session.PartTool, msgs[0].Parts[0].Type)
	require.NotNil(t, msgs[0].Parts[0].Tool)
	assert.Equal(t, "bash", msgs[0].Parts[0].Tool.Name)
	assert.Equal(t, "call_e2e_1", msgs[0].Parts[0].Tool.CallID)
	assert.Equal(t, session.ToolStatusCompleted, msgs[0].Parts[0].Tool.State.Status)
}

// TestE2E_Adapter_GetHistory_MalformedMessage_Returns200WithSystemNotice
// pins the Fix 2 decode-resilience path through the handler: one
// undecodable message downgrades to a system notice (200, not 502),
// while well-formed messages survive.
func TestE2E_Adapter_GetHistory_MalformedMessage_Returns200WithSystemNotice(t *testing.T) {
	t.Skip("KNOWN GAP (opencode 2.x-only): the 2.x history walk (pkg/agent/opencode historyFromV2Store) " +
		"decodes each store page whole into []V2Message, so ONE undecodable record 502s the entire history — " +
		"the per-message Fix 2 downgrade existed only on the removed 1.x path. Un-skip when the 2.x arm gains it.")
	backend, _ := newV2StoreBackend(t, []string{
		v2AssistantRecord("msg_good", 1786400000000, v2TextPart("before")),
		v2AssistantRecord("msg_bad", 1786400001000, `{"type":"tool","name":42}`),
		v2AssistantRecord("msg_good2", 1786400002000, v2TextPart("after")),
	})

	env := newE2EEnv(t, backend)
	w := env.do(http.MethodGet, "/api/v1/workspaces/ws-1/sessions/ses_1/message?limit=50", nil)

	require.Equal(t, http.StatusOK, w.Code, "one malformed message must NOT 502 the whole history (Fix 2)")

	var msgs []session.Message
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &msgs))
	require.Len(t, msgs, 3, "all three messages must be present (bad one downgraded)")

	// Good messages survive.
	assert.Equal(t, "msg_good", msgs[0].ID)
	assert.Equal(t, "msg_good2", msgs[2].ID)

	// Bad message downgraded to system notice.
	assert.Equal(t, session.MessageSystem, msgs[1].Type, "undecodable message must be downgraded")
	assert.NotEmpty(t, msgs[1].Text, "downgrade notice must carry explanatory text")
	assert.NotContains(t, msgs[1].Text, "42", "raw malformed bytes must not leak")
}

// TestE2E_Adapter_GetHistory_LargeBodyOver16MiB_No502 is the integration
// regression test for #737. The pre-fix code called readBody(resp, 16<<20)
// inside Adapter.GetHistory, which silently truncated any history body
// larger than 16 MiB — the subsequent json.Unmarshal hit "unexpected end
// of JSON input" and the handler returned 502.
//
// This test stands up a fake opencode 2.x store whose first page
// streams a ~17 MiB {data, cursor} body, then drives the FULL request
// path: gin router → ProxyHandler.GetHistory → adapter → real HTTP →
// the 2.x page read (64 MiB bound) → contract JSON response. It must
// return 200 with all messages intact.
//
// A regression to a 16 MiB body cap would truncate the page, the parse
// would fail, and the handler would return 502 — failing this test at
// the status-code assertion.
func TestE2E_Adapter_GetHistory_LargeBodyOver16MiB_No502(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/info":
			_, _ = w.Write([]byte(`{"version":"2.4.5"}`))
			return
		case "/api/session/ses_1/message":
		default:
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("cursor") != "" {
			// The terminal empty page.
			_, _ = w.Write([]byte(`{"data":[],"cursor":{"next":null}}`))
			return
		}
		// 10 messages, each ~1.7 MiB → ~17 MiB, newest first.
		const numMessages = 10
		const textLen = 1700000
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write([]byte(`{"data":[`))
		for i := numMessages - 1; i >= 0; i-- {
			if i < numMessages-1 {
				_, _ = w.Write([]byte(","))
			}
			_, _ = fmt.Fprintf(w, `{"id":"msg_%d","type":"assistant","finish":"stop","time":{"created":%d,"completed":%d},"content":[{"type":"text","text":"`,
				i, 1786400000000+int64(i)*1000, 1786400000500+int64(i)*1000)
			// Write textLen bytes of filler (no escaping needed — 'x' is literal).
			chunk := []byte(strings.Repeat("x", 4096))
			written := 0
			for written < textLen {
				n := textLen - written
				if n > len(chunk) {
					n = len(chunk)
				}
				_, _ = w.Write(chunk[:n])
				written += n
			}
			if flusher != nil {
				flusher.Flush()
			}
			_, _ = w.Write([]byte(`"}]}`))
		}
		_, _ = w.Write([]byte(`],"cursor":{"next":"c10"}}`))
	}))
	t.Cleanup(backend.Close)

	env := newE2EEnv(t, backend)
	w := env.do(http.MethodGet, "/api/v1/workspaces/ws-1/sessions/ses_1/message?limit=50", nil)

	require.Equal(t, http.StatusOK, w.Code,
		"large history body must NOT 502 — the page read must handle >16 MiB (issue #737)")

	var msgs []session.Message
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &msgs), "response must be valid contract JSON")
	require.Len(t, msgs, 10, "all 10 messages must survive the decode")
	assert.Equal(t, "msg_0", msgs[0].ID)
	assert.Equal(t, "msg_9", msgs[9].ID)
	require.Len(t, msgs[0].Parts, 1)
	assert.Equal(t, 1700000, len(msgs[0].Parts[0].Text),
		"first message text must be intact (not truncated at the 16 MiB readBody cap)")
}

// TestE2E_Adapter_GetHistory_EmptySession_ReturnsArrayNotNull is the
// integration regression test for the null-history crash. opencode
// answers an empty store page ({"data":[],"cursor":{"next":null}}) for
// a session with no messages; the adapter's history is then empty and
// paginateContractHistory(nil, ...) returns nil. Without the
// explicit nil→[] guard at proxy_handlers.go:366-368, the handler
// emits "null" — the frontend's .filter() crashes ("Cannot read
// properties of null").
//
// This test wires a REAL Adapter (so the adapter path is taken, not
// the legacy path), feeds the backend an empty store, and asserts the
// wire response is byte-identical to "[]", not "null".
//
// Note: TestGetHistory_EmptySession_ReturnsEmptyArrayNotNull (in
// proxy_history_pagination_test.go) rides the same newE2EEnv adapter
// harness since #828 batch 2 — both rows pin the same wire contract;
// this one additionally asserts the raw "[]" body shape.
func TestE2E_Adapter_GetHistory_EmptySession_ReturnsArrayNotNull(t *testing.T) {
	backend, _ := newV2StoreBackend(t, nil)

	env := newE2EEnv(t, backend)
	w := env.do(http.MethodGet, "/api/v1/workspaces/ws-1/sessions/ses_1/message?limit=50", nil)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "[]", w.Body.String(),
		"empty adapter history must serialize as JSON array '[]', not 'null' (frontend .filter crash)")
}

// --- E2E test environment ---

type e2eEnv struct {
	handler *ProxyHandler
	router  *gin.Engine
	// miniredis is the outbox store when newOutboxTestEnv wired one
	// (nil otherwise) — exposed for direct key manipulation in tests.
	miniredis *miniredis.Miniredis
}

func newE2EEnv(t *testing.T, backend *httptest.Server) *e2eEnv {
	t.Helper()
	backendHost, backendPortStr, ok := strings.Cut(strings.TrimPrefix(backend.URL, "http://"), ":")
	require.True(t, ok, "backend URL must contain a port: %s", backend.URL)

	k8sMock := k8smocks.NewMockKubernetesClient()
	llmMock := k8smocks.NewMockLLMSafespacesV1Interface()
	wsMock := k8smocks.NewMockWorkspaceInterface()
	wsCRD := &v1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: "ws-1", Namespace: "default"},
		Status:     v1.WorkspaceStatus{Phase: v1.WorkspacePhaseActive, PodIP: backendHost},
	}
	k8sMock.On("LlmsafespacesV1").Return(llmMock, nil)
	llmMock.On("Workspaces", "default").Return(wsMock)
	wsMock.On("Get", mock.Anything, "ws-1", metav1.GetOptions{}).Return(wsCRD, nil).Maybe()

	fakeClientset := k8sfake.NewSimpleClientset()
	k8sMock.On("Clientset").Return(fakeClientset)
	secret := makePasswordSecret("ws-1", "test-pw")
	_, err := fakeClientset.CoreV1().Secrets("default").Create(context.Background(), secret, metav1.CreateOptions{})
	require.NoError(t, err)

	handler, err := NewProxyHandler(k8sMock, &testLogger{}, "default", nil, newLenientMockAdapter())
	require.NoError(t, err)

	port := extractPort(t, backend.URL)
	_ = backendPortStr // used for assertion only
	adapter := opencode.NewAdapter(
		handler.AdapterPasswordResolver(),
		handler.AdapterPodIPResolver(),
		nil,
		opencode.WithAdapterHTTPClient(backend.Client()),
		opencode.WithAdapterPort(port),
	)
	handler.adapter = adapter
	require.NotNil(t, handler.adapter, "adapter must be wired")
	// The session writes ride agentd Act: the same stub backend serves
	// the ABI surface.
	handler.agentdEndpointOverride = func(context.Context, string) (string, string, error) {
		return backend.URL, "test-pw", nil
	}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	proxy := router.Group("/api/v1/workspaces/:id")
	{
		proxy.POST("/sessions", handler.CreateSession)
		proxy.GET("/sessions", handler.ListSessions)
		proxy.POST("/sessions/:sessionId/message", handler.SendMessage)
		proxy.POST("/sessions/:sessionId/prompt", handler.SendPromptAsync)
		proxy.GET("/sessions/:sessionId/message", handler.GetHistory)
		proxy.GET("/sessions/:sessionId", handler.GetSession)
		proxy.POST("/sessions/:sessionId/abort", handler.AbortSession)
		proxy.DELETE("/sessions/:sessionId", handler.DeleteSession)
	}

	return &e2eEnv{handler: handler, router: router}
}

func (e *e2eEnv) do(method, path string, body io.Reader) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, body)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	e.router.ServeHTTP(w, req)
	return w
}

func extractPort(t *testing.T, url string) int {
	t.Helper()
	// url is "http://127.0.0.1:PORT"
	idx := strings.LastIndex(url, ":")
	require.Greater(t, idx, 0, "URL must contain a port: %s", url)
	var port int
	_, err := fmt.Sscanf(url[idx+1:], "%d", &port)
	require.NoError(t, err)
	return port
}

// Ensure wsstate import stays alive (used in proxy_handler construction).
var _ = wsstate.NewInMemoryStore
