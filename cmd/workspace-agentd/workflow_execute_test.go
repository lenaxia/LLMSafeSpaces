package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentdsecrets "github.com/lenaxia/llmsafespaces/pkg/agentd/secrets"
)

// authedReq builds a request carrying the agentd Basic-auth header, the
// credential every user-mux endpoint requires at entry.
func authedReq(method, target, password string, body io.Reader) *http.Request {
	req := httptest.NewRequest(method, target, body)
	req.Header.Set("Authorization", "Basic "+basicAuth(password))
	return req
}

const testAuthPassword = "test-pass"

func TestWorkflowExecute_RequiresAuth(t *testing.T) {
	body := `{"nodeId":"c1","nodeType":"condition","spec":{"conditions":[]},"input":{}}`
	req := httptest.NewRequest(http.MethodPost, "/v1/workflow/node/execute", strings.NewReader(body))
	w := httptest.NewRecorder()
	workflowExecuteHandler(testAuthPassword)(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 without Authorization, got %d", w.Code)
	}
	if got := w.Header().Get("WWW-Authenticate"); got != `Basic realm="agentd"` {
		t.Errorf("expected WWW-Authenticate challenge, got %q", got)
	}
}

func TestWorkflowExecute_WrongPassword(t *testing.T) {
	body := `{"nodeId":"c1","nodeType":"condition","spec":{"conditions":[]},"input":{}}`
	req := authedReq(http.MethodPost, "/v1/workflow/node/execute", "wrong-pass", strings.NewReader(body))
	w := httptest.NewRecorder()
	workflowExecuteHandler(testAuthPassword)(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 with wrong password, got %d", w.Code)
	}
}

func TestWorkflowExecute_ValidAuth(t *testing.T) {
	body := `{"nodeId":"c1","nodeType":"condition","spec":{"conditions":[]},"input":{}}`
	req := authedReq(http.MethodPost, "/v1/workflow/node/execute", testAuthPassword, strings.NewReader(body))
	w := httptest.NewRecorder()
	workflowExecuteHandler(testAuthPassword)(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid credentials, got %d: %s", w.Code, w.Body.String())
	}
}

func TestWorkflowCancel_RequiresAuth(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/workflow/node/cancel?nodeId=test-node", nil)
	w := httptest.NewRecorder()
	workflowCancelHandler(testAuthPassword)(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 without Authorization, got %d", w.Code)
	}
}

func TestWorkflowCancel_WrongPassword(t *testing.T) {
	req := authedReq(http.MethodPost, "/v1/workflow/node/cancel?nodeId=test-node", "wrong-pass", nil)
	w := httptest.NewRecorder()
	workflowCancelHandler(testAuthPassword)(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 with wrong password, got %d", w.Code)
	}
}

func TestWorkflowDeleteSession_RequiresAuth(t *testing.T) {
	req := httptest.NewRequest(http.MethodDelete, "/v1/workflow/session/delete?sessionId=ses_1", nil)
	w := httptest.NewRecorder()
	workflowDeleteSessionHandler(testAuthPassword)(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 without Authorization, got %d", w.Code)
	}
}

func TestWorkflowDeleteSession_WrongPassword(t *testing.T) {
	req := authedReq(http.MethodDelete, "/v1/workflow/session/delete?sessionId=ses_1", "wrong-pass", nil)
	w := httptest.NewRecorder()
	workflowDeleteSessionHandler(testAuthPassword)(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 with wrong password, got %d", w.Code)
	}
}

func TestWorkflowExecute_InvalidJSON(t *testing.T) {
	req := authedReq(http.MethodPost, "/v1/workflow/node/execute", testAuthPassword, strings.NewReader("invalid json"))
	w := httptest.NewRecorder()
	h := workflowExecuteHandler(testAuthPassword)
	h(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", w.Code)
	}
}

func TestWorkflowExecute_InvalidNodeType(t *testing.T) {
	body := `{"nodeId":"n1","nodeType":"unknown","spec":{},"input":{}}`
	req := authedReq(http.MethodPost, "/v1/workflow/node/execute", testAuthPassword, strings.NewReader(body))
	w := httptest.NewRecorder()
	h := workflowExecuteHandler(testAuthPassword)
	h(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", w.Code)
	}
	var resp workflowExecuteError
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.ErrorCode != "invalid_node_type" {
		t.Errorf("expected invalid_node_type, got %s", resp.ErrorCode)
	}
}

func TestWorkflowExecute_Condition(t *testing.T) {
	body := `{"nodeId":"c1","nodeType":"condition","spec":{"conditions":[{"id":"skip","expression":"input.skipped == true"}]},"input":{"skipped":true}}`
	req := authedReq(http.MethodPost, "/v1/workflow/node/execute", testAuthPassword, strings.NewReader(body))
	w := httptest.NewRecorder()
	h := workflowExecuteHandler(testAuthPassword)
	h(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp workflowExecuteResponse
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Branch != "skip" {
		t.Errorf("expected branch 'skip', got %q", resp.Branch)
	}
}

func TestWorkflowExecute_ConditionOtherwise(t *testing.T) {
	body := `{"nodeId":"c1","nodeType":"condition","spec":{"conditions":[{"id":"skip","expression":"input.skipped == true"}]},"input":{"skipped":false}}`
	req := authedReq(http.MethodPost, "/v1/workflow/node/execute", testAuthPassword, strings.NewReader(body))
	w := httptest.NewRecorder()
	h := workflowExecuteHandler(testAuthPassword)
	h(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	var resp workflowExecuteResponse
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Branch != "otherwise" {
		t.Errorf("expected branch 'otherwise', got %q", resp.Branch)
	}
}

func TestWorkflowExecute_ScriptSuccess(t *testing.T) {
	// The script node executes via python3 — a workspace-runtime-image
	// dependency. Dev hosts without python3 on PATH skip rather than
	// report a false failure of the handler contract.
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not on PATH; script-node runtime is a workspace-image dependency")
	}
	body := `{"nodeId":"s1","nodeType":"script","spec":{"language":"python","handler":"def handler(input):\n    return {\"result\": input.get(\"x\", 0) + 1}"},"input":{"x":41}}`
	req := authedReq(http.MethodPost, "/v1/workflow/node/execute", testAuthPassword, strings.NewReader(body))
	w := httptest.NewRecorder()
	h := workflowExecuteHandler(testAuthPassword)
	h(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp workflowExecuteResponse
	json.Unmarshal(w.Body.Bytes(), &resp)
	var output map[string]any
	json.Unmarshal(resp.Output, &output)
	if output["result"] != float64(42) {
		t.Errorf("expected result=42, got %v", output["result"])
	}
}

func TestWorkflowExecute_ScriptFailure(t *testing.T) {
	body := `{"nodeId":"s1","nodeType":"script","spec":{"language":"python","handler":"def handler(input):\n    raise ValueError('boom')"},"input":{}}`
	req := authedReq(http.MethodPost, "/v1/workflow/node/execute", testAuthPassword, strings.NewReader(body))
	w := httptest.NewRecorder()
	h := workflowExecuteHandler(testAuthPassword)
	h(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 (error in body), got %d", w.Code)
	}
	var resp workflowExecuteError
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.ErrorCode != "script_failed" {
		t.Errorf("expected script_failed, got %s", resp.ErrorCode)
	}
}

func TestWorkflowCancel(t *testing.T) {
	req := authedReq(http.MethodPost, "/v1/workflow/node/cancel?nodeId=test-node", testAuthPassword, nil)
	w := httptest.NewRecorder()
	h := workflowCancelHandler(testAuthPassword)
	h(w, req)
	if w.Code != http.StatusNoContent {
		t.Errorf("expected 204, got %d", w.Code)
	}
}

func TestWorkflowCancel_MissingNodeID(t *testing.T) {
	req := authedReq(http.MethodPost, "/v1/workflow/node/cancel", testAuthPassword, nil)
	w := httptest.NewRecorder()
	h := workflowCancelHandler(testAuthPassword)
	h(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", w.Code)
	}
}

func TestResolveSecretRef(t *testing.T) {
	secrets := map[string]string{"GH_TOKEN": "ghp_abc", "API_KEY_foo": "key123"}
	result := resolveSecretRef("Bearer {{secrets.GH_TOKEN}}", secrets)
	if result != "Bearer ghp_abc" {
		t.Errorf("expected 'Bearer ghp_abc', got %q", result)
	}
	result = resolveSecretRef("no-secret-here", secrets)
	if result != "no-secret-here" {
		t.Errorf("expected passthrough, got %q", result)
	}
}

func TestLoadSecretsEnv(t *testing.T) {
	// In a workspace, /sandbox-runtime/secrets-env may or may not exist.
	// If it exists, verify we can parse it; if not, verify empty map + error.
	m, err := loadSecretsEnv()
	if err != nil {
		// File doesn't exist — expected in some environments.
		return
	}
	// File exists — verify it parsed to a map (no panic, valid KV format).
	if m == nil {
		t.Error("expected non-nil map")
	}
}

func TestNodeExecRegistry(t *testing.T) {
	r := newNodeExecRegistry()
	called := false
	ctx, cancel := context.WithCancel(context.Background())
	r.start("node1", cancel)
	r.cancelNode("node1")
	select {
	case <-ctx.Done():
		called = true
	default:
	}
	if !called {
		t.Error("cancel was not called")
	}
	r.stop("node1")
}

// --- #1414: script failure detail must survive ---

// An unsupported language is a pre-execution failure (scriptwrap sentinel
// exit -1, empty stderr): the real error ("unsupported language") must
// reach the caller — not "exit -1: ".
func TestWorkflowExecute_ScriptUnsupportedLanguageKeepsDetail(t *testing.T) {
	body := `{"nodeId":"s1","nodeType":"script","spec":{"language":"bash","handler":"echo hi"},"input":{}}`
	req := authedReq(http.MethodPost, "/v1/workflow/node/execute", testAuthPassword, strings.NewReader(body))
	w := httptest.NewRecorder()
	workflowExecuteHandler(testAuthPassword)(w, req)
	require.Equal(t, http.StatusOK, w.Code, "script failures report on the 200 error envelope")

	var resp workflowExecuteError
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "script_failed", resp.ErrorCode)
	assert.Contains(t, resp.Detail, "unsupported language: bash", "the pre-execution error must not be swallowed")
	assert.NotContains(t, resp.Detail, "exit -1", "the sentinel exit code with empty stderr is not a usable message")
}

// A real process failure (python that runs and exits non-zero) keeps the
// exit code + stderr shape.
func TestWorkflowExecute_ScriptProcessFailureKeepsExitCode(t *testing.T) {
	// Same runtime-image dependency skip as TestWorkflowExecute_ScriptSuccess.
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not on PATH; script-node runtime is a workspace-image dependency")
	}
	handler := "def handler(input):\n    raise RuntimeError('boom')"
	bodyJSON, err := json.Marshal(map[string]any{
		"nodeId": "s2", "nodeType": "script",
		"spec":  map[string]any{"language": "python", "handler": handler},
		"input": map[string]any{},
	})
	require.NoError(t, err)
	req := authedReq(http.MethodPost, "/v1/workflow/node/execute", testAuthPassword, strings.NewReader(string(bodyJSON)))
	w := httptest.NewRecorder()
	workflowExecuteHandler(testAuthPassword)(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var resp workflowExecuteError
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "script_failed", resp.ErrorCode)
	assert.Contains(t, resp.Detail, "exit 1", "real process exits keep the exit N: stderr shape")
	assert.Contains(t, resp.Detail, "boom", "handler traceback surfaces in stderr")
}

// #1417: dotted-path template refs walk nested maps — webhook-driven
// runs hand the envelope whose payload lives under body.
func TestRenderTemplateRefs_NestedPaths(t *testing.T) {
	input := map[string]any{
		"body": map[string]any{
			"topic":   "ship-it",
			"urgency": "high",
			"meta":    map[string]any{"n": 1.0},
		},
		"received_at": "2026-09-17T00:00:00Z",
	}
	out := renderTemplateRefs("{{.body.topic}} / {{.body.urgency}} / {{.received_at}}", input)
	if out != "ship-it / high / 2026-09-17T00:00:00Z" {
		t.Fatalf("nested scalars must render: %q", out)
	}
	// Composites render as compact JSON.
	if got := renderTemplateRefs("{{.body.meta}}", input); got != `{"n":1}` {
		t.Fatalf("composite renders as JSON: %q", got)
	}
	// Unresolvable refs stay literal — never empty, never dropped.
	if got := renderTemplateRefs("keep {{.body.missing}} and {{.not.a.map}}", input); got != "keep {{.body.missing}} and {{.not.a.map}}" {
		t.Fatalf("unresolvable refs stay literal: %q", got)
	}
	// Top-level behavior unchanged (back-compat with schema-shaped runs).
	if got := renderTemplateRefs("{{.topic}}", map[string]any{"topic": "x"}); got != "x" {
		t.Fatalf("top-level refs still render: %q", got)
	}
}

// #1417: hyphenated path segments (e.g. {{.headers.content-type}}) resolve.
func TestRenderTemplateRefs_HyphenatedKeys(t *testing.T) {
	input := map[string]any{"headers": map[string]any{"content-type": "application/json"}}
	if got := renderTemplateRefs("type={{.headers.content-type}}", input); got != "type=application/json" {
		t.Fatalf("hyphenated keys must resolve: %q", got)
	}
}

// #1417 handler-level integration: an agent node through the REAL
// handler + wire against a stub harness — the RENDERED prompt must
// carry nested-path values, proving renderTemplateRefs is wired (unit
// tests alone can't).
func TestWorkflowExecuteHandler_AgentNodeRendersNestedRefs(t *testing.T) {
	promptMu := sync.Mutex{}
	var gotPrompt string
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/message"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			promptMu.Lock()
			if parts, ok := body["parts"].([]any); ok && len(parts) > 0 {
				if p, ok := parts[0].(map[string]any); ok {
					gotPrompt, _ = p["text"].(string)
				}
			}
			promptMu.Unlock()
			_, _ = w.Write([]byte(`{"info":{"role":"assistant","id":"m1","time":{"created":1786400000000}},"parts":[{"type":"text","text":"ok"}]}`))
		default:
			_, _ = w.Write([]byte(`{"id":"ses_stub1"}`))
		}
	}))
	defer stub.Close()
	orig := agentAddrAtomic.Load()
	defer agentAddrAtomic.Store(orig)
	agentAddrAtomic.Store(stub.URL)

	body := `{"nodeId":"a1","nodeType":"agent","spec":{"prompt":"topic={{.body.topic}} at {{.body.when}} raw={{.body}}"},"input":{"body":{"topic":"ship-it","when":"2026-09-17"},"source":{"type":"webhook"}}}`
	req := httptest.NewRequest("POST", "/v1/workflow/node/execute", strings.NewReader(body))
	req.SetBasicAuth("opencode", mcpTestPassword)
	w := httptest.NewRecorder()
	workflowExecuteHandler(mcpTestPassword)(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("handler status %d: %s", w.Code, w.Body.String())
	}
	promptMu.Lock()
	defer promptMu.Unlock()
	for _, want := range []string{"topic=ship-it", "at 2026-09-17", `"topic":"ship-it"`} {
		if !strings.Contains(gotPrompt, want) {
			t.Fatalf("rendered prompt missing %q: %q", want, gotPrompt)
		}
	}
}

// #1417 unhappy leg through the REAL handler: unresolvable refs stay
// literal in the rendered prompt (inspectable, never silently empty).
func TestWorkflowExecuteHandler_AgentNodeUnresolvedRefsStayLiteral(t *testing.T) {
	promptMu := sync.Mutex{}
	var gotPrompt string
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/message") {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			promptMu.Lock()
			if parts, ok := body["parts"].([]any); ok && len(parts) > 0 {
				if p, ok := parts[0].(map[string]any); ok {
					gotPrompt, _ = p["text"].(string)
				}
			}
			promptMu.Unlock()
			_, _ = w.Write([]byte(`{"info":{"role":"assistant","id":"m1","time":{"created":1786400000000}},"parts":[{"type":"text","text":"ok"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"ses_stub2"}`))
	}))
	defer stub.Close()
	orig := agentAddrAtomic.Load()
	defer agentAddrAtomic.Store(orig)
	agentAddrAtomic.Store(stub.URL)

	body := `{"nodeId":"a1","nodeType":"agent","spec":{"prompt":"keep {{.body.nope}} and {{.not.a.map}} ok={{.body.topic}}"},"input":{"body":{"topic":"x"}}}`
	req := httptest.NewRequest("POST", "/v1/workflow/node/execute", strings.NewReader(body))
	req.SetBasicAuth("opencode", mcpTestPassword)
	w := httptest.NewRecorder()
	workflowExecuteHandler(mcpTestPassword)(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("handler status %d: %s", w.Code, w.Body.String())
	}
	promptMu.Lock()
	defer promptMu.Unlock()
	for _, want := range []string{"{{.body.nope}}", "{{.not.a.map}}", "ok=x"} {
		if !strings.Contains(gotPrompt, want) {
			t.Fatalf("rendered prompt missing %q: %q", want, gotPrompt)
		}
	}
}

// Back-compat: arbitrary-charset TOP-LEVEL keys still render (the
// pre-#1417 behavior), and a flat key literally named "body.topic"
// wins over path walking.
func TestRenderTemplateRefs_TopLevelAnyCharsetAndFlatDotted(t *testing.T) {
	input := map[string]any{
		"my key":     "spaced",
		"a/b":        "slashed",
		"über":       "unicode",
		"body.topic": "flat-wins",
		"body":       map[string]any{"topic": "nested"},
	}
	out := renderTemplateRefs("{{.my key}} {{.a/b}} {{.über}} {{.body.topic}}", input)
	if out != "spaced slashed unicode flat-wins" {
		t.Fatalf("top-level any-charset + flat-dotted precedence: %q", out)
	}
}

// Double-render pin: a VALUE shaped like a ref is never re-expanded —
// externally-supplied payloads cannot smuggle other fields in.
func TestRenderTemplateRefs_NoDoubleRender(t *testing.T) {
	input := map[string]any{
		"x": "{{.y}}",
		"y": "PWNED",
	}
	if got := renderTemplateRefs("{{.x}}", input); got != "{{.y}}" {
		t.Fatalf("value-shaped refs must stay literal after substitution, got %q", got)
	}
	// Nested walk too: a body value containing a ref shape stays inert.
	input = map[string]any{"body": map[string]any{"a": "{{.body.b}}", "b": "SECRET"}}
	if got := renderTemplateRefs("{{.body.a}}", input); got != "{{.body.b}}" {
		t.Fatalf("walked values must not re-expand, got %q", got)
	}
}

// Sentinel-collision variant: values containing token/control shapes
// stay inert (single-pass builder — no restoration phase to collide).
func TestRenderTemplateRefs_InertControlShapedValues(t *testing.T) {
	input := map[string]any{
		"a": "prefix",
		"b": "real",
		"x": "\x00\x31\x00", // shaped like a hypothetical restore token
	}
	if got := renderTemplateRefs("[{{.x}}] {{.a}}-{{.b}}", input); got != "[\x00\x31\x00] prefix-real" {
		t.Fatalf("control-shaped value must pass through verbatim, got %q", got)
	}
}

// DOTALL regression pin: an unclosed {{.x before a newline must not
// swallow the NEXT valid ref — it renders independently.
func TestRenderTemplateRefs_UnclosedRefDoesNotSwallow(t *testing.T) {
	prompt := "x {{.a\nblah {{.b}} y"
	got := renderTemplateRefs(prompt, map[string]any{"b": "RENDERED"})
	if !strings.Contains(got, "RENDERED") {
		t.Fatalf("the valid ref after an unclosed one must render, got %q", got)
	}
}

// Same-line swallow pin: an unclosed ref before a valid one on the
// SAME line must not consume it.
func TestRenderTemplateRefs_UnclosedSameLineDoesNotSwallow(t *testing.T) {
	got := renderTemplateRefs("{{.typo oops {{.y}}", map[string]any{"y": "RENDERED"})
	if !strings.Contains(got, "RENDERED") {
		t.Fatalf("same-line valid ref must render, got %q", got)
	}
}

// #1457: createOpencodeSession collapsed EVERY failure mode — opencode
// 5xx (transient provider blips), transport errors, unparseable bodies
// — into "", which execAgentNode reported as errorCode
// "session_not_found". The engine's transient-retry classifier never
// matches that code, so a transient blip on the session-create leg
// failed the fire one leg earlier than #1441's class. These pins hold
// the SPLIT: create failures surface "session_create_failed" carrying
// the distinguishing detail; only a genuinely missing session (404 on
// the message leg) stays "session_not_found".

// Helper: swap agentAddrAtomic to the stub for the test's lifetime.
func withStubAgentAddr(t *testing.T, stubURL string) {
	t.Helper()
	orig := agentAddrAtomic.Load()
	t.Cleanup(func() { agentAddrAtomic.Store(orig) })
	agentAddrAtomic.Store(stubURL)
}

// Handler wiring: an opencode 5xx on POST /session must surface
// errorCode session_create_failed (HTTP 200) with the status-carrying
// detail — NOT session_not_found. Red on the pre-#1457 collapse
// (verified: fails with errorCode "session_not_found").
func TestWorkflowExecuteHandler_AgentNodeSessionCreate5xx(t *testing.T) {
	for _, status := range []int{500, 502, 503} {
		t.Run(fmt.Sprintf("opencode%d", status), func(t *testing.T) {
			stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"error":"blip"}`))
			}))
			defer stub.Close()
			withStubAgentAddr(t, stub.URL)

			body := `{"nodeId":"a1","nodeType":"agent","spec":{"prompt":"hi"}}`
			req := httptest.NewRequest(http.MethodPost, "/v1/workflow/node/execute", strings.NewReader(body))
			req.SetBasicAuth("opencode", mcpTestPassword)
			w := httptest.NewRecorder()
			workflowExecuteHandler(mcpTestPassword)(w, req)

			if w.Code != http.StatusOK {
				t.Fatalf("agentd surfaces error codes as HTTP 200, got %d: %s", w.Code, w.Body.String())
			}
			var resp struct {
				ErrorCode string `json:"errorCode"`
				Detail    string `json:"detail"`
			}
			if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if resp.ErrorCode != "session_create_failed" {
				t.Fatalf("opencode %d on session create must surface session_create_failed, got %q (%q)", status, resp.ErrorCode, resp.Detail)
			}
			want := fmt.Sprintf("opencode returned %d", status)
			if resp.Detail != want {
				t.Fatalf("detail must carry the status (%q), got %q", want, resp.Detail)
			}
		})
	}
}

// Handler wiring: a transport error reaching opencode on session
// create (opencode restarting/crashed) surfaces session_create_failed
// with the transport detail — never the bare session_not_found
// collapse. Not in the engine's retry class (consistent with the
// message leg, where opencode transport errors are not retried).
func TestWorkflowExecuteHandler_AgentNodeSessionCreateTransportError(t *testing.T) {
	stub := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	stubURL := stub.URL
	stub.Close() // dead port: every dial fails
	withStubAgentAddr(t, stubURL)

	body := `{"nodeId":"a1","nodeType":"agent","spec":{"prompt":"hi"}}`
	req := httptest.NewRequest(http.MethodPost, "/v1/workflow/node/execute", strings.NewReader(body))
	req.SetBasicAuth("opencode", mcpTestPassword)
	w := httptest.NewRecorder()
	workflowExecuteHandler(mcpTestPassword)(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("agentd surfaces error codes as HTTP 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		ErrorCode string `json:"errorCode"`
		Detail    string `json:"detail"`
	}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.ErrorCode != "session_create_failed" {
		t.Fatalf("transport error on session create must surface session_create_failed, got %q (%q)", resp.ErrorCode, resp.Detail)
	}
	if !strings.Contains(resp.Detail, "opencode session create:") {
		t.Fatalf("detail must carry the transport error, got %q", resp.Detail)
	}
}

// Unit pins on createOpencodeSession itself: every failure mode
// returns a non-empty (code, detail) pair — the "" collapse is the
// bug. Success returns the parsed ID with empty code/detail.
func TestCreateOpencodeSession_FailureModesCarryCode(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		wantDetail string
	}{
		{"opencode 500", 500, `{"error":"blip"}`, "opencode returned 500"},
		{"opencode 502", 502, `{"error":"blip"}`, "opencode returned 502"},
		{"opencode 503", 503, `{"error":"blip"}`, "opencode returned 503"},
		{"opencode 400 deterministic", 400, `{"error":"bad"}`, "opencode returned 400"},
		{"unparseable 200 body", 200, `not-json`, "cannot parse created session:"},
		// r1 Finding 1: a 200 whose body carries no usable ID must be a
		// CREATE FAILURE, not a phantom success — the empty (code,
		// detail) collapse read as ErrorCode=="" delivers the fire.
		{"empty 200 object", 200, `{}`, "cannot parse created session:"},
		{"empty id string", 200, `{"id":""}`, "cannot parse created session:"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer stub.Close()
			withStubAgentAddr(t, stub.URL)

			id, code, detail := createOpencodeSession(context.Background(), mcpTestPassword, "")
			if id != "" {
				t.Fatalf("failed create must return no session ID, got %q", id)
			}
			if code != "session_create_failed" {
				t.Fatalf("failure must carry session_create_failed, got %q (detail %q)", code, detail)
			}
			if !strings.Contains(detail, tc.wantDetail) {
				t.Fatalf("detail %q must carry %q", detail, tc.wantDetail)
			}
		})
	}
}

func TestCreateOpencodeSession_SuccessReturnsID(t *testing.T) {
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"id":"ses_created_1"}`))
	}))
	defer stub.Close()
	withStubAgentAddr(t, stub.URL)

	id, code, detail := createOpencodeSession(context.Background(), mcpTestPassword, "")
	if id != "ses_created_1" {
		t.Fatalf("expected parsed session ID, got %q", id)
	}
	if code != "" || detail != "" {
		t.Fatalf("success must carry no failure code, got (%q, %q)", code, detail)
	}
}

// Handler wiring (r1 Finding 1): a 200 create response with an
// empty/absent id must surface session_create_failed — never an empty
// errorCode, which the engine reads as success (phantom "delivered"
// fire with the failure counter reset). Red on the unguarded split
// (verified: handler emits {"errorCode":"","detail":""}).
func TestWorkflowExecuteHandler_AgentNodeSessionCreateEmptyIDIsFailure(t *testing.T) {
	for name, body := range map[string]string{
		"empty object": `{}`,
		"empty id":     `{"id":""}`,
	} {
		t.Run(name, func(t *testing.T) {
			stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(body))
			}))
			defer stub.Close()
			withStubAgentAddr(t, stub.URL)

			req := httptest.NewRequest(http.MethodPost, "/v1/workflow/node/execute",
				strings.NewReader(`{"nodeId":"a1","nodeType":"agent","spec":{"prompt":"hi"}}`))
			req.SetBasicAuth("opencode", mcpTestPassword)
			w := httptest.NewRecorder()
			workflowExecuteHandler(mcpTestPassword)(w, req)

			if w.Code != http.StatusOK {
				t.Fatalf("agentd surfaces error codes as HTTP 200, got %d: %s", w.Code, w.Body.String())
			}
			var resp struct {
				ErrorCode string `json:"errorCode"`
				Detail    string `json:"detail"`
			}
			if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if resp.ErrorCode != "session_create_failed" {
				t.Fatalf("empty-ID 200 create must surface session_create_failed, got %q (%q)", resp.ErrorCode, resp.Detail)
			}
			if !strings.Contains(resp.Detail, "cannot parse created session:") {
				t.Fatalf("detail must name the parse failure, got %q", resp.Detail)
			}
		})
	}
}

// Genuine missing-session stays its own code: a 404 on the MESSAGE
// leg (the session existed at create, vanished before/during the
// turn) reports session_not_found — never retried by the engine.
// Guards the #1457 split from collapsing in the OTHER direction.
func TestWorkflowExecuteHandler_AgentNodeMessageLeg404StaysSessionNotFound(t *testing.T) {
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/message") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no session"}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"ses_gone"}`))
	}))
	defer stub.Close()
	withStubAgentAddr(t, stub.URL)

	body := `{"nodeId":"a1","nodeType":"agent","spec":{"prompt":"hi"}}`
	req := httptest.NewRequest(http.MethodPost, "/v1/workflow/node/execute", strings.NewReader(body))
	req.SetBasicAuth("opencode", mcpTestPassword)
	w := httptest.NewRecorder()
	workflowExecuteHandler(mcpTestPassword)(w, req)

	var resp struct {
		ErrorCode string `json:"errorCode"`
		Detail    string `json:"detail"`
	}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.ErrorCode != "session_not_found" {
		t.Fatalf("message-leg 404 must stay session_not_found, got %q (%q)", resp.ErrorCode, resp.Detail)
	}
}

// --- #1455: script-node environment contract + http-node secrets path ---

// #1455: in sidecar mode the secrets-env file lives at the US-4b
// relocated coordinate; loadSecretsEnv must honor the same env
// override every other consumer shares (secretsEnvPathFromEnv) — the
// hardcoded /sandbox-runtime default silently starved http-node
// {{secrets.*}} refs in sidecar mode.
func TestLoadSecretsEnv_HonorsOverridePath(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/secrets-env"
	// The REAL on-disk format: the file's only writer is
	// secrets.FormatEnvLine (`export NAME='value'`). The pre-#2597 form
	// of this test wrote bare NAME=value lines no producer emits, so it
	// stayed green while every real file parsed to "export NAME" keys.
	content := agentdsecrets.FormatEnvLine("TOKEN", "sekret-1455") +
		agentdsecrets.FormatEnvLine("EMPTY", "") +
		agentdsecrets.FormatEnvLine("PAIR", "a=b")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write secrets file: %v", err)
	}
	t.Setenv("LLMSAFESPACES_SECRETS_ENV_PATH", path)

	m, err := loadSecretsEnv()
	if err != nil {
		t.Fatalf("loadSecretsEnv with override: %v", err)
	}
	if m["TOKEN"] != "sekret-1455" {
		t.Errorf("TOKEN must parse from the override path, got %q", m["TOKEN"])
	}
	if m["PAIR"] != "a=b" {
		t.Errorf("value may contain '=', got %q", m["PAIR"])
	}
	if v, ok := m["EMPTY"]; !ok || v != "" {
		t.Errorf("an empty value is an entry, got %q (present=%v)", v, ok)
	}
}

// #2597: an http node's {{secrets.NAME}} header resolves from the
// FormatEnvLine-written file end to end — quote/newline-bearing values
// included (the single-quote escape and a multi-line PEM-like value).
func TestHTTPNodeSecretRef_ResolvesFromFormatEnvLineFile_2597(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/secrets-env"
	content := agentdsecrets.FormatEnvLine("WT1455_PROBE_TOKEN", "sekret-1455-e2e") +
		agentdsecrets.FormatEnvLine("QUOTED", "it's") +
		agentdsecrets.FormatEnvLine("MULTI", "line1\nline2")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LLMSAFESPACES_SECRETS_ENV_PATH", path)

	m, err := loadSecretsEnv()
	if err != nil {
		t.Fatalf("loadSecretsEnv: %v", err)
	}
	if got := resolveSecretRef("Bearer {{secrets.WT1455_PROBE_TOKEN}}", m); got != "Bearer sekret-1455-e2e" {
		t.Errorf("header must resolve, got %q", got)
	}
	if got := resolveSecretRef("{{secrets.QUOTED}}", m); got != "it's" {
		t.Errorf("single-quote escape must round-trip, got %q", got)
	}
	if got := resolveSecretRef("{{secrets.MULTI}}", m); got != "line1\nline2" {
		t.Errorf("multi-line value must round-trip, got %q", got)
	}
	if got := resolveSecretRef("{{secrets.ABSENT}}", m); got != "{{secrets.ABSENT}}" {
		t.Errorf("an unbound ref stays literal, got %q", got)
	}
}

// Handler-level pin of the same fix: an http node's {{secrets.*}} header
// refs must resolve from the OVERRIDDEN secrets-env coordinate. (The
// pre-fix code reads the single-container default path; the probe key
// is chosen to be absent from any real pod's secrets-env so the test
// is deterministic — stated assumption, see worklog.)
func TestWorkflowExecute_HTTPNodeSecretsResolveFromOverridePath(t *testing.T) {
	var gotAuth string
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer stub.Close()

	dir := t.TempDir()
	path := dir + "/secrets-env"
	// The real writer's format (secrets.FormatEnvLine) — the bare
	// NAME=value fixture this used pre-#2597 is a format no producer
	// emits, which is how the never-resolving parser stayed green.
	if err := os.WriteFile(path, []byte(agentdsecrets.FormatEnvLine("WT1455_PROBE_TOKEN_ZQX", "sekret-1455")), 0o600); err != nil {
		t.Fatalf("write secrets file: %v", err)
	}
	t.Setenv("LLMSAFESPACES_SECRETS_ENV_PATH", path)

	body := fmt.Sprintf(`{"nodeId":"h1","nodeType":"http","spec":{"method":"GET","url":%q,"headers":{"Authorization":"Bearer {{secrets.WT1455_PROBE_TOKEN_ZQX}}"}}}`, stub.URL)
	req := httptest.NewRequest(http.MethodPost, "/v1/workflow/node/execute", strings.NewReader(body))
	req.SetBasicAuth("opencode", mcpTestPassword)
	w := httptest.NewRecorder()
	workflowExecuteHandler(mcpTestPassword)(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("handler status %d: %s", w.Code, w.Body.String())
	}
	if gotAuth != "Bearer sekret-1455" {
		t.Fatalf("secret ref must resolve from the override path, got Authorization %q", gotAuth)
	}
}

// #1455 loud failure: a script node with NO writable temp dir (the
// scratch-sidecar shape — os.MkdirTemp honors TMPDIR) must fail fast
// with the DISTINGUISHING script_env_unavailable code naming the known
// cause, not an incidental script_failed "stat" error. Red on main
// (verified: main returns script_failed "create temp dir: stat ...").
func TestWorkflowExecute_ScriptEnvUnavailableLoudFailure(t *testing.T) {
	t.Setenv("TMPDIR", "/nonexistent-scriptwrap-sidecar-tmp")
	body := `{"nodeId":"s1","nodeType":"script","spec":{"language":"python","handler":"def handler(input):\n    return {}\n"},"input":{}}`
	req := httptest.NewRequest(http.MethodPost, "/v1/workflow/node/execute", strings.NewReader(body))
	req.SetBasicAuth("opencode", mcpTestPassword)
	w := httptest.NewRecorder()
	workflowExecuteHandler(mcpTestPassword)(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("agentd surfaces error codes as HTTP 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		ErrorCode string `json:"errorCode"`
		Detail    string `json:"detail"`
	}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.ErrorCode != "script_env_unavailable" {
		t.Fatalf("missing temp dir must surface script_env_unavailable, got %q (%q)", resp.ErrorCode, resp.Detail)
	}
	if !strings.Contains(resp.Detail, "temp dir") || !strings.Contains(resp.Detail, "sidecar") {
		t.Fatalf("detail must name the missing prerequisite and the known cause, got %q", resp.Detail)
	}
}

// Same loud failure for the other prerequisite: no interpreter on PATH
// (the scratch sidecar ships no toolchains). Red on main (verified:
// main surfaces script_failed "fork/exec python3: ...").
func TestWorkflowExecute_ScriptInterpreterMissingLoudFailure(t *testing.T) {
	t.Setenv("PATH", "/nonexistent-scriptwrap-sidecar-bin")
	body := `{"nodeId":"s2","nodeType":"script","spec":{"language":"python","handler":"def handler(input):\n    return {}\n"},"input":{}}`
	req := httptest.NewRequest(http.MethodPost, "/v1/workflow/node/execute", strings.NewReader(body))
	req.SetBasicAuth("opencode", mcpTestPassword)
	w := httptest.NewRecorder()
	workflowExecuteHandler(mcpTestPassword)(w, req)

	var resp struct {
		ErrorCode string `json:"errorCode"`
		Detail    string `json:"detail"`
	}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.ErrorCode != "script_env_unavailable" {
		t.Fatalf("missing interpreter must surface script_env_unavailable, got %q (%q)", resp.ErrorCode, resp.Detail)
	}
	if !strings.Contains(resp.Detail, "python3") || !strings.Contains(resp.Detail, "sidecar") {
		t.Fatalf("detail must name the interpreter and the known cause, got %q", resp.Detail)
	}
}

// --- #1565: the /v1/workflow/node/execute parse boundary is strict ---
// (the #1561/#1564 convention, applied per the tracking issue: exactly
// one JSON document, loud diagnostics, bounded reads. The wire's one
// legit client is this repo's own HTTPAgentExecutor, which POSTs a
// single json.Marshal document.)

// Trailing data after the first JSON value was silently skipped
// (Decode's one-value semantics) — a corrupted dispatch executed its
// first half without the boundary ever noticing. One JSON document per
// request; trailing bytes are malformed transport.
func TestWorkflowExecute_TrailingDataRejected(t *testing.T) {
	body := `{"nodeId":"c1","nodeType":"condition","spec":{"conditions":[]},"input":{}}` + ` {"junk":true}`
	req := authedReq(http.MethodPost, "/v1/workflow/node/execute", testAuthPassword, strings.NewReader(body))
	w := httptest.NewRecorder()
	workflowExecuteHandler(testAuthPassword)(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for trailing data, got %d: %s", w.Code, w.Body.String())
	}
	var resp workflowExecuteError
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.ErrorCode != "invalid_request" {
		t.Errorf("expected invalid_request, got %s", resp.ErrorCode)
	}
	if !strings.Contains(resp.Detail, "trailing data after offset 74") {
		t.Errorf("the diagnostic must say what and where, got %q", resp.Detail)
	}
}

// The accepted side of the boundary, pinned: a whitespace-only
// remainder stays accepted (every curl caller appends a newline).
func TestWorkflowExecute_TrailingNewlineAccepted(t *testing.T) {
	body := "{\"nodeId\":\"c1\",\"nodeType\":\"condition\",\"spec\":{\"conditions\":[]},\"input\":{}}\n"
	req := authedReq(http.MethodPost, "/v1/workflow/node/execute", testAuthPassword, strings.NewReader(body))
	w := httptest.NewRecorder()
	workflowExecuteHandler(testAuthPassword)(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for a trailing newline, got %d: %s", w.Code, w.Body.String())
	}
}

// Oversize rides 413 with the cap named (#1564's classification).
// Pre-#1565 the bound was an io.LimitReader — an over-cap body was
// silently TRUNCATED and surfaced as a confusing parse-error 400.
func TestWorkflowExecute_BodyCap413(t *testing.T) {
	big := strings.Repeat("x", maxWorkflowExecBodyBytes+16)
	body := `{"nodeId":"n1","nodeType":"condition","spec":{"conditions":[{"id":"a","expression":"true"}]},"input":{"pad":"` + big + `"}}`
	req := authedReq(http.MethodPost, "/v1/workflow/node/execute", testAuthPassword, strings.NewReader(body))
	w := httptest.NewRecorder()
	workflowExecuteHandler(testAuthPassword)(w, req)

	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 over the cap, got %d: %s", w.Code, w.Body.String())
	}
	var resp workflowExecuteError
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !strings.Contains(resp.Detail, "byte cap") {
		t.Errorf("the cap must be named, got %q", resp.Detail)
	}
}

// Additive request-object keys stay tolerated, pinned as a decision:
// the wire's client is same-repo but version-skewed (pods rotate on
// their own schedule — the request struct's own comments document
// older-API-server windows), so additive keys are forward-compat
// surface, not misplacement (the #1564 request-object ruling).
func TestWorkflowExecute_RequestAdditiveKeysTolerated(t *testing.T) {
	body := `{"nodeId":"c1","nodeType":"condition","spec":{"conditions":[]},"input":{},"future_rev_key":{"a":1}}`
	req := authedReq(http.MethodPost, "/v1/workflow/node/execute", testAuthPassword, strings.NewReader(body))
	w := httptest.NewRecorder()
	workflowExecuteHandler(testAuthPassword)(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 with an additive key, got %d: %s", w.Code, w.Body.String())
	}
}

// --- #1878: script children run in the SESSION environment ---

// #1878 owner ruling: "the script should be executed in the same
// environment that the sessions run". Sessions' tool children inherit
// the opencode spawn env — the secrets-env-sourced construction
// (buildEnvFrom + redact PATH prepend), which is where GH_TOKEN and the
// credential belt live. A script node's child must see the SAME env:
// this pin asserts a secrets-env-sourced marker (LLMSAFESPACES_SECRETS_
// ENV_PATH override — the #1455 US-4b coordinate seam) is visible to
// the handler, exactly as it would be to a session bash child.
func TestWorkflowExecute_ScriptNodeChildSeesSessionEnv(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/secrets-env"
	if err := os.WriteFile(path, []byte("WT1878_SESSION_ENV_PROBE=marker-1878\n"), 0o600); err != nil {
		t.Fatalf("write secrets file: %v", err)
	}
	t.Setenv("LLMSAFESPACES_SECRETS_ENV_PATH", path)

	body := `{"nodeId":"s1","nodeType":"script","spec":{"language":"python","handler":"def handler(input):\n    import os\n    return {\"probe\": os.environ.get(\"WT1878_SESSION_ENV_PROBE\")}"},"input":{}}`
	req := httptest.NewRequest(http.MethodPost, "/v1/workflow/node/execute", strings.NewReader(body))
	req.SetBasicAuth("opencode", mcpTestPassword)
	w := httptest.NewRecorder()
	workflowExecuteHandler(mcpTestPassword)(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("handler status %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Output    json.RawMessage `json:"output"`
		ErrorCode string          `json:"errorCode"`
		Detail    string          `json:"detail"`
	}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.ErrorCode != "" {
		t.Fatalf("script node failed: %s: %s", resp.ErrorCode, resp.Detail)
	}
	if !strings.Contains(string(resp.Output), "marker-1878") {
		t.Fatalf("script child must see the secrets-env-sourced session env (the #1878 ruling); output: %s", string(resp.Output))
	}
}
