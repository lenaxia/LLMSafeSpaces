package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const mcpTestPassword = "test-password"

// mcpAuthedRequest builds a /v1/mcp request carrying the agentd Basic-auth
// credential required at handler entry.
func mcpAuthedRequest(body []byte) *http.Request {
	r := httptest.NewRequest("POST", "/v1/mcp", newBodyReader(body))
	r.Header.Set("Authorization", "Basic "+basicAuth(mcpTestPassword))
	return r
}

func TestMCPHandler_RequiresAuth(t *testing.T) {
	req := mcpRequest{JSONRPC: "2.0", ID: 99, Method: "tools/list"}
	body, _ := json.Marshal(req)

	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/v1/mcp", newBodyReader(body))
	mcpHandler(mcpTestPassword)(w, r)

	assert.Equal(t, http.StatusUnauthorized, w.Code, "unauthenticated JSON-RPC must be rejected")
	assert.Equal(t, `Basic realm="agentd"`, w.Header().Get("WWW-Authenticate"))
}

func TestMCPHandler_WrongPassword(t *testing.T) {
	req := mcpRequest{JSONRPC: "2.0", ID: 99, Method: "initialize"}
	body, _ := json.Marshal(req)

	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/v1/mcp", newBodyReader(body))
	r.Header.Set("Authorization", "Basic "+basicAuth("wrong"))
	mcpHandler(mcpTestPassword)(w, r)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

func TestMCPHandler_Initialize(t *testing.T) {
	req := mcpRequest{JSONRPC: "2.0", ID: 1, Method: "initialize"}
	body, _ := json.Marshal(req)

	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)

	assert.Equal(t, 200, w.Code)
	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	result := resp.Result.(map[string]any)
	assert.Equal(t, "llmsafespaces-workspace", result["serverInfo"].(map[string]any)["name"])
}

func TestMCPHandler_ToolsList(t *testing.T) {
	req := mcpRequest{JSONRPC: "2.0", ID: 2, Method: "tools/list"}
	body, _ := json.Marshal(req)

	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)

	assert.Equal(t, 200, w.Code)
	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	result := resp.Result.(map[string]any)
	tools := result["tools"].([]any)
	assert.GreaterOrEqual(t, len(tools), 2)
}

func TestMCPHandler_UnknownMethod(t *testing.T) {
	req := mcpRequest{JSONRPC: "2.0", ID: 3, Method: "unknown/method"}
	body, _ := json.Marshal(req)

	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)

	assert.Equal(t, 200, w.Code)
	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.NotNil(t, resp.Error)
	assert.Equal(t, -32601, resp.Error.Code)
}

func TestMCPHandler_ToolsCall_UnknownTool(t *testing.T) {
	params, _ := json.Marshal(map[string]any{
		"name":      "nonexistent_tool",
		"arguments": map[string]any{},
	})
	req := mcpRequest{JSONRPC: "2.0", ID: 4, Method: "tools/call", Params: params}
	body, _ := json.Marshal(req)

	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)

	assert.Equal(t, 200, w.Code)
	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	result := resp.Result.(map[string]any)
	assert.True(t, result["isError"].(bool))
}

func TestMCPHandler_ToolsCall_SessionRead_MissingSessionID(t *testing.T) {
	params, _ := json.Marshal(map[string]any{
		"name":      "session_read",
		"arguments": map[string]any{},
	})
	req := mcpRequest{JSONRPC: "2.0", ID: 5, Method: "tools/call", Params: params}
	body, _ := json.Marshal(req)

	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)

	assert.Equal(t, 200, w.Code)
	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	result := resp.Result.(map[string]any)
	assert.True(t, result["isError"].(bool))
}

// TestMCPHandler_ToolsCall_ListModels_RoundTrip pins the FULL HTTP path
// for list_models — the tools/call dispatch case string AND the handler —
// against a typo in either (review r2 missing-test-2: a dispatch typo
// would 32601 at the wire while the unit tests still pass).
func TestMCPHandler_ToolsCall_ListModels_RoundTrip(t *testing.T) {
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))

	params, _ := json.Marshal(map[string]any{
		"name":      "list_models",
		"arguments": map[string]any{},
	})
	req := mcpRequest{JSONRPC: "2.0", ID: 7, Method: "tools/call", Params: params}
	body, _ := json.Marshal(req)

	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)

	assert.Equal(t, 200, w.Code)
	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	result := resp.Result.(map[string]any)
	assert.Nil(t, result["isError"])
	content := result["content"].([]any)[0].(map[string]any)
	assert.Equal(t, "text", content["type"])

	var payload struct {
		Count int `json:"count"`
	}
	require.NoError(t, json.Unmarshal([]byte(content["text"].(string)), &payload))
	// 4 = the shared fakeAgent catalog (vision, text, declared, nocaps —
	// nocaps carries no /config/providers entry, the vision-unknown join
	// case). TestMCPListModels pins the per-entry vision tri-state.
	assert.Equal(t, 4, payload.Count)
}

// The plugin half of the platform config injection (#1465): the
// origin-injection plugin rides agent-config.json, preserving
// user-staged plugins and never duplicating itself across rebuilds.
// Since the 2.4.5 pin (#2255) the platform entry rides the 2.x-native
// `plugins` key and names the plugin DIRECTORY (2.x loads directory
// entries only; the user's 1.x-singular `plugin` entries stay under
// their own key — 2.x normalizes that key for user-staged plugins).
func TestInjectPlatformPlugin_AppendsAndPreserves(t *testing.T) {
	cfg := map[string]json.RawMessage{
		"plugin": json.RawMessage(`["./user-plugin.ts"]`),
	}
	injectPlatformAgentConfig(mcpTestPassword)(cfg)

	var plugins []string
	require.NoError(t, json.Unmarshal(cfg["plugins"], &plugins))
	assert.Equal(t, []string{"file:///opencode/plugins/llmsafespaces-origin"}, plugins,
		"the platform entry is stamped under the 2.x-native plural key")

	var userPlugins []string
	require.NoError(t, json.Unmarshal(cfg["plugin"], &userPlugins))
	assert.Equal(t, []string{"./user-plugin.ts"}, userPlugins,
		"user plugins stay under their own key, preserved verbatim")
}

func TestInjectPlatformPlugin_DedupsAcrossRebuilds(t *testing.T) {
	cfg := map[string]json.RawMessage{
		"plugins": json.RawMessage(`["file:///opencode/plugins/llmsafespaces-origin"]`),
	}
	injectPlatformAgentConfig(mcpTestPassword)(cfg)

	var plugins []string
	require.NoError(t, json.Unmarshal(cfg["plugins"], &plugins))
	assert.Equal(t, []string{"file:///opencode/plugins/llmsafespaces-origin"}, plugins,
		"a rebuild must not duplicate the platform entry")
}

func TestInjectPlatformPlugin_EmptyConfigCreatesArray(t *testing.T) {
	cfg := map[string]json.RawMessage{}
	injectPlatformAgentConfig(mcpTestPassword)(cfg)

	var plugins []string
	require.NoError(t, json.Unmarshal(cfg["plugins"], &plugins))
	assert.Equal(t, []string{"file:///opencode/plugins/llmsafespaces-origin"}, plugins)
}

func TestInjectAgentdMCPServer_EmptyConfig(t *testing.T) {
	cfg := map[string]json.RawMessage{}
	injectPlatformAgentConfig(mcpTestPassword)(cfg)

	mcpRaw, ok := cfg["mcp"]
	require.True(t, ok, "mcp section should be present")

	var mcpMap map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(mcpRaw, &mcpMap))

	entryRaw, ok := mcpMap["llmsafespaces"]
	require.True(t, ok, "llmsafespaces entry should be present")

	var entry map[string]any
	require.NoError(t, json.Unmarshal(entryRaw, &entry))
	assert.Equal(t, true, entry["enabled"])
	assert.Equal(t, "remote", entry["type"])
	assert.Contains(t, entry["url"].(string), "/v1/mcp")
	assert.Contains(t, entry["url"].(string), ":4097", "MCP server must be injected on the user mux port (4097), not admin (4098)")
	headers := entry["headers"].(map[string]any)
	assert.Equal(t, "Basic "+basicAuth(mcpTestPassword), headers["Authorization"],
		"entry must carry the Basic credential — /v1/mcp rejects unauthenticated JSON-RPC (#847)")
	// The long-verb ceiling, opencode arm (int-ms; the default is
	// 5000 — 5 SECONDS): compact runs the #2282 10m budget
	// server-side and call_with_model drives real LLM turns — a 5s
	// caller ceiling times out every healthy long verb. The render
	// must carry 660_000 ms.
	assert.Equal(t, float64(660_000), entry["timeout"],
		"the opencode entry carries the 660s long-verb ceiling (int-ms) — compact/call_with_model no longer die at the 5s default")
}

func TestInjectAgentdMCPServer_ExistingMCP(t *testing.T) {
	existing := map[string]json.RawMessage{
		"github": json.RawMessage(`{"type":"local","command":["npx"]}`),
	}
	existingJSON, _ := json.Marshal(existing)
	cfg := map[string]json.RawMessage{
		"mcp": existingJSON,
	}

	injectPlatformAgentConfig(mcpTestPassword)(cfg)

	var mcpMap map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(cfg["mcp"], &mcpMap))
	_, hasGithub := mcpMap["github"]
	assert.True(t, hasGithub, "existing github entry should be preserved")
	_, hasBuiltin := mcpMap["llmsafespaces"]
	assert.True(t, hasBuiltin, "llmsafespaces entry should be added")
}

func TestCallMCPTool_UnknownTool(t *testing.T) {
	_, err := callMCPTool(context.Background(), "password", "unknown", map[string]any{})
	assert.Error(t, err)
}

func TestCallMCPTool_SessionRead_MissingID(t *testing.T) {
	_, err := callMCPTool(context.Background(), "password", "session_read", map[string]any{})
	assert.Error(t, err)
}

func TestCallMCPTool_DevPreviewURL_HappyPath(t *testing.T) {
	t.Setenv("PREVIEW_ORIGIN_BASE_DOMAIN", "") // pin path mode — real pods carry the env (#977)
	t.Setenv("WORKSPACE_ID", "ws-abc-123")
	t.Setenv("LLMSAFESPACE_API_PUBLIC_URL", "") // hermetic: outranks API_URL (branch 1); in-platform runs inherit the real agentd env
	t.Setenv("LLMSAFESPACE_API_URL", "https://platform.example.com")

	result, err := callMCPTool(context.Background(), "password", "dev_preview_url", map[string]any{
		"port": float64(5173),
	})
	require.NoError(t, err)
	assert.Contains(t, result, "https://platform.example.com/api/v1/workspaces/ws-abc-123/dev-preview/5173/")
	assert.Regexp(t, `^LSP_DEV_PREVIEW_V1 port=5173 mode=path$`, strings.SplitN(result, "\n", 2)[0])
	assert.Contains(t, result, "Requires dev preview enabled")
	assert.Contains(t, result, "Workspace Settings")
}

func TestCallMCPTool_DevPreviewURL_WithPath(t *testing.T) {
	t.Setenv("PREVIEW_ORIGIN_BASE_DOMAIN", "") // pin path mode — real pods carry the env (#977)
	t.Setenv("WORKSPACE_ID", "ws-abc-123")
	t.Setenv("LLMSAFESPACE_API_PUBLIC_URL", "") // hermetic: outranks API_URL (branch 1); in-platform runs inherit the real agentd env
	t.Setenv("LLMSAFESPACE_API_URL", "https://platform.example.com")

	result, err := callMCPTool(context.Background(), "password", "dev_preview_url", map[string]any{
		"port": float64(3000),
		"path": "/dashboard",
	})
	require.NoError(t, err)
	assert.Contains(t, result, "/dev-preview/3000/dashboard")
	assert.Contains(t, result, "Requires dev preview enabled")
}

func TestCallMCPTool_DevPreviewURL_PathWithoutSlash(t *testing.T) {
	t.Setenv("PREVIEW_ORIGIN_BASE_DOMAIN", "") // pin path mode — real pods carry the env (#977)
	t.Setenv("WORKSPACE_ID", "ws-abc-123")
	t.Setenv("LLMSAFESPACE_API_PUBLIC_URL", "") // hermetic: outranks API_URL (branch 1); in-platform runs inherit the real agentd env
	t.Setenv("LLMSAFESPACE_API_URL", "https://platform.example.com")

	result, err := callMCPTool(context.Background(), "password", "dev_preview_url", map[string]any{
		"port": float64(5173),
		"path": "about",
	})
	require.NoError(t, err)
	assert.Contains(t, result, "/dev-preview/5173/about")
}

func TestCallMCPTool_DevPreviewURL_PortOmitted(t *testing.T) {
	t.Setenv("PREVIEW_ORIGIN_BASE_DOMAIN", "") // pin path mode — real pods carry the env (#977)
	// Port is optional now (UX round 2): omitted → default 5173, no error.
	t.Setenv("WORKSPACE_ID", "ws-abc-123")
	t.Setenv("LLMSAFESPACE_API_URL", "https://platform.example.com")
	t.Setenv("LLMSAFESPACE_API_PUBLIC_URL", "") // hermetic: outranks API_URL (branch 1); in-platform runs inherit the real agentd env
	result, err := callMCPTool(context.Background(), "password", "dev_preview_url", map[string]any{})
	require.NoError(t, err)
	assert.Contains(t, result, "/dev-preview/5173/")
}

func TestCallMCPTool_DevPreviewURL_PortOutOfRange(t *testing.T) {
	for _, port := range []float64{0, -1, 65536} {
		_, err := callMCPTool(context.Background(), "password", "dev_preview_url", map[string]any{
			"port": port,
		})
		assert.Error(t, err, "port %v should be rejected", port)
	}
}

func TestMCPHandler_ToolsList_IncludesDevPreviewURL(t2 *testing.T) {
	req := mcpRequest{JSONRPC: "2.0", ID: 2, Method: "tools/list"}
	body, _ := json.Marshal(req)

	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)

	var resp mcpResponse
	require.NoError(t2, json.Unmarshal(w.Body.Bytes(), &resp))
	result := resp.Result.(map[string]any)
	tools := result["tools"].([]any)

	var found bool
	for _, tool := range tools {
		t := tool.(map[string]any)
		if t["name"] == "dev_preview_url" {
			found = true
			props := t["inputSchema"].(map[string]any)["properties"].(map[string]any)
			_, hasPort := props["port"]
			assert.True(t2, hasPort, "dev_preview_url should have a port parameter")
		}
	}
	assert.True(t2, found, "dev_preview_url tool should be in the tools list")
}

func newBodyReader(b []byte) *bytes.Reader {
	return bytes.NewReader(b)
}

// --- #749 regression tests ---

// TestMCPSessionList_RejectsNon200 verifies that mcpSessionList returns
// an error when opencode returns a non-200 status (#749).
func TestMCPSessionList_RejectsNon200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error":"internal"}`))
	}))
	defer srv.Close()

	old := agentAddrAtomic.Load().(string)
	agentAddrAtomic.Store(srv.URL)
	defer agentAddrAtomic.Store(old)

	_, err := mcpSessionList(context.Background(), "test-pw", false)
	assert.Error(t, err, "non-200 status must return error")
}

// TestMCPSessionRead_RejectsNon200 verifies that mcpSessionRead returns
// an error when opencode returns a non-200 status (#749).
func TestMCPSessionRead_RejectsNon200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	old := agentAddrAtomic.Load().(string)
	agentAddrAtomic.Store(srv.URL)
	defer agentAddrAtomic.Store(old)

	withPhrases(t, "ses_1")
	_, err := mcpSessionRead(context.Background(), "test-pw", testPhrase("ses_1"), 50)
	assert.Error(t, err, "non-200 status must return error")
	assert.NotContains(t, err.Error(), "session_id_format_retired", "the phrase-addressed read reached the seam")
}

// TestMCPSessionList_HappyPath verifies a 200 response returns the body.
func TestMCPSessionList_HappyPath(t *testing.T) {
	// Review r2 observation: reset the archived-set cache — this test
	// rides the DEFAULT (filtered) path, and a leftover seed from an
	// alphabetically-earlier filter test would make it order-dependent.
	archivedSetCacheMu.Lock()
	archivedSetCacheVal, archivedSetCacheAt, archivedSetCacheFetchedAt = nil, time.Time{}, time.Time{}
	archivedSetCacheMu.Unlock()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`[{"id":"ses_1"}]`))
	}))
	defer srv.Close()

	old := agentAddrAtomic.Load().(string)
	agentAddrAtomic.Store(srv.URL)
	defer agentAddrAtomic.Store(old)

	withPhrases(t, "ses_1")
	body, err := mcpSessionList(context.Background(), "test-pw", false)
	assert.NoError(t, err)
	assert.Contains(t, body, `"id":"`+testPhrase("ses_1")+`"`, "the row's id is the session's phrase")
	assert.NotContains(t, body, "ses_1", "the harness id never reaches the listing")
}

// TestMCPSessionRead_HappyPath verifies a 200 response returns the body.
func TestMCPSessionRead_HappyPath(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`[{"id":"msg_1"}]`))
	}))
	defer srv.Close()

	old := agentAddrAtomic.Load().(string)
	agentAddrAtomic.Store(srv.URL)
	defer agentAddrAtomic.Store(old)

	withPhrases(t, "ses_1")
	body, err := mcpSessionRead(context.Background(), "test-pw", testPhrase("ses_1"), 50)
	assert.NoError(t, err)
	assert.Contains(t, body, "msg_1")
}

// TestMCPSessionRead_StripsImageDataURLs pins the #1307 r1-finding-3
// regression: the agent-facing session_read surface must never re-serve
// raw image bytes — data URLs strip to metadata + omission markers.
func TestMCPSessionRead_StripsImageDataURLs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`[{"info":{"id":"m1","role":"user"},"parts":[
			{"type":"file","mime":"image/png","filename":"shot.png","url":"data:image/png;base64,aVBORw0KGgo="}
		]}]`))
	}))
	defer srv.Close()

	old := agentAddrAtomic.Load().(string)
	agentAddrAtomic.Store(srv.URL)
	defer agentAddrAtomic.Store(old)

	withPhrases(t, "ses_1")
	body, err := mcpSessionRead(context.Background(), "test-pw", testPhrase("ses_1"), 50)
	assert.NoError(t, err)
	assert.NotContains(t, body, "base64")
	assert.NotContains(t, body, "data:image")
	assert.Contains(t, body, "shot.png")
	assert.Contains(t, body, "imageOmitted")
}

// TestMCPSessionRead_MalformedSessionID_NoPanic pins the URL-build error
// branch: a sessionID containing a control character makes the URL
// unparseable. Must return a build error through the seam, not panic.
func TestMCPSessionRead_MalformedSessionID_NoPanic(t *testing.T) {
	// The phrase resolves to a harness id carrying a control character
	// (a malformed replica entry): the URL build must fail cleanly.
	store := withShortIDStore(t)
	store.put("amber-falcon-glides", "ses_\x7f")
	var got error
	assert.NotPanics(t, func() {
		_, got = mcpSessionRead(context.Background(), "test-pw", "amber-falcon-glides", 50)
	})
	assert.Error(t, got, "malformed sessionID must return an error")
	assert.Contains(t, got.Error(), "failed to read session")

	// The raw full-id form itself is a retired input.
	assert.NotPanics(t, func() {
		_, got = mcpSessionRead(context.Background(), "test-pw", "ses_\x7f", 50)
	})
	require.Error(t, got)
	assert.Contains(t, got.Error(), "session_id_format_retired")
}

// TestMCPSessionList_MalformedAgentAddr_NoPanic pins the list-path build
// error branch: an agent addr that yields an unparseable URL must return
// an error through the seam, not panic.
func TestMCPSessionList_MalformedAgentAddr_NoPanic(t *testing.T) {
	old := agentAddrAtomic.Load().(string)
	agentAddrAtomic.Store("http://127.0.0.1:1:2") // double port — unparseable
	defer agentAddrAtomic.Store(old)

	var got error
	assert.NotPanics(t, func() {
		_, got = mcpSessionList(context.Background(), "test-pw", false)
	})
	assert.Error(t, got, "malformed agent addr must return an error")
	assert.Contains(t, got.Error(), "failed to list sessions")
}

// TestInjectAgentdMCPServer_EmptyPassword_Disabled pins the empty-password
// branch: no credential is stamped and the entry is DISABLED — an enabled
// entry without headers would 401 on every JSON-RPC call against the
// gated /v1/mcp, so opencode would pointlessly retry an unusable server.
func TestInjectAgentdMCPServer_EmptyPassword_Disabled(t *testing.T) {
	cfg := map[string]json.RawMessage{}
	injectPlatformAgentConfig("")(cfg)

	var mcpMap map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(cfg["mcp"], &mcpMap))
	var entry map[string]any
	require.NoError(t, json.Unmarshal(mcpMap["llmsafespaces"], &entry))
	assert.Equal(t, false, entry["enabled"], "empty password must disable the entry, not stamp an unusable enabled one")
	assert.NotContains(t, entry, "headers", "no credential exists to stamp")
}

// TestInjectAgentdMCPServer_CredentialAcceptedByGate is the coupling test
// between the two sides of the credential: the header the hook stamps on
// the opencode entry must be exactly what mcpHandler's gate accepts. Each
// side is tested against the shared basicAuth helper in isolation; without
// this round-trip, a divergent change to one side (header format, username)
// would pass its own test while breaking the live agent.
func TestInjectAgentdMCPServer_CredentialAcceptedByGate(t *testing.T) {
	const pw = "coupling-test-pw"
	cfg := map[string]json.RawMessage{}
	injectPlatformAgentConfig(pw)(cfg)

	var mcpMap map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(cfg["mcp"], &mcpMap))
	var entry struct {
		Headers map[string]string `json:"headers"`
	}
	require.NoError(t, json.Unmarshal(mcpMap["llmsafespaces"], &entry))
	require.Contains(t, entry.Headers, "Authorization")

	// Drive the stamped credential through the actual handler gate with a
	// minimal JSON-RPC request — 200, not 401.
	body, _ := json.Marshal(mcpRequest{JSONRPC: "2.0", ID: 1, Method: "tools/list"})
	req := httptest.NewRequest(http.MethodPost, "/v1/mcp", newBodyReader(body))
	req.Header.Set("Authorization", entry.Headers["Authorization"])
	w := httptest.NewRecorder()
	mcpHandler(pw)(w, req)
	require.Equal(t, http.StatusOK, w.Code,
		"the credential stamped on the opencode entry must pass the /v1/mcp gate")
}

func TestCallMCPTool_DevPreviewURL_RefusesPrivilegedAndReservedPorts(t *testing.T) {
	t.Setenv("PREVIEW_ORIGIN_BASE_DOMAIN", "") // pin path mode — real pods carry the env (#977)
	// #1332: a public origin is pinned so URL resolution cannot mask the
	// port-policy assertions below (absent origins now error by design).
	t.Setenv("LLMSAFESPACE_API_URL", "https://platform.example.com")
	t.Setenv("LLMSAFESPACE_API_PUBLIC_URL", "")
	// Tool-layer port policy (THREAT-MODEL T3): refused BEFORE any URL is
	// minted; generic message — no service names leaked at this boundary.
	for _, port := range []float64{80, 443, 1023, 4096, 4097, 4098} {
		_, err := callMCPTool(context.Background(), "password", "dev_preview_url", map[string]any{
			"port": port,
		})
		require.Error(t, err, "port %v must be refused by the tool", port)
		if strings.Contains(err.Error(), "agentd") || strings.Contains(err.Error(), "opencode") || strings.Contains(err.Error(), "mux") {
			t.Errorf("port %v refusal leaks topology: %v", port, err)
		}
	}
	// Boundary sanity: first usable port passes validation.
	_, err := callMCPTool(context.Background(), "password", "dev_preview_url", map[string]any{
		"port": float64(1024),
	})
	require.NoError(t, err)
}

func TestCallMCPTool_DevPreviewURL_OriginMode(t *testing.T) {
	// Epic 66 Phase 1: with PREVIEW_ORIGIN_BASE_DOMAIN set, the tool returns
	// the bootstrap URL; ownership is verified by the API middleware chain
	// and the browser is redirected to the per-workspace origin.
	t.Setenv("WORKSPACE_ID", "0d2a9a1b-c3d4-4e5f-8a9b-0c1d2e3f4a5b")
	t.Setenv("LLMSAFESPACE_API_URL", "https://platform.example.com")
	t.Setenv("LLMSAFESPACE_API_PUBLIC_URL", "") // hermetic: outranks API_URL (branch 1); in-platform runs inherit the real agentd env
	t.Setenv("PREVIEW_ORIGIN_BASE_DOMAIN", "safespaces.dev")

	result, err := callMCPTool(context.Background(), "password", "dev_preview_url", map[string]any{
		"port": float64(5173),
	})
	require.NoError(t, err)
	assert.Contains(t, result, "https://platform.example.com/api/v1/workspaces/0d2a9a1b-c3d4-4e5f-8a9b-0c1d2e3f4a5b/dev-preview-bootstrap/5173")
	assert.Contains(t, result, "0d2a9a1b-c3d4-4e5f-8a9b-0c1d2e3f4a5b")
	assert.NotContains(t, result, "/dev-preview/5173/", "origin mode must not return the path-based URL")
}

func TestCallMCPTool_DevPreviewURL_PathModeUnchangedWithoutEnv(t *testing.T) {
	t.Setenv("WORKSPACE_ID", "ws-abc-123")
	t.Setenv("LLMSAFESPACE_API_URL", "https://platform.example.com")
	t.Setenv("LLMSAFESPACE_API_PUBLIC_URL", "") // hermetic: outranks API_URL (branch 1); in-platform runs inherit the real agentd env
	t.Setenv("PREVIEW_ORIGIN_BASE_DOMAIN", "")  // unset → path mode

	result, err := callMCPTool(context.Background(), "password", "dev_preview_url", map[string]any{
		"port": float64(5173),
	})
	require.NoError(t, err)
	assert.Contains(t, result, "/dev-preview/5173/")
	assert.NotContains(t, result, "dev-preview-bootstrap")
}

func TestCallMCPTool_DevPreviewURL_DefaultPort(t *testing.T) {
	t.Setenv("PREVIEW_ORIGIN_BASE_DOMAIN", "") // pin path mode — real pods carry the env (#977)
	// Port omitted → 5173 (Vite default, matches the landing form).
	t.Setenv("WORKSPACE_ID", "ws-abc-123")
	t.Setenv("LLMSAFESPACE_API_URL", "https://platform.example.com")
	t.Setenv("LLMSAFESPACE_API_PUBLIC_URL", "") // hermetic: outranks API_URL (branch 1); in-platform runs inherit the real agentd env

	result, err := callMCPTool(context.Background(), "password", "dev_preview_url", map[string]any{})
	require.NoError(t, err)
	assert.Contains(t, result, "LSP_DEV_PREVIEW_V1 port=5173 ")
	assert.Contains(t, result, "/dev-preview/5173/")
	assert.Contains(t, result, "[Open dev preview :5173]")
}

func TestCallMCPTool_DevPreviewURL_ButtonMarkerShape(t *testing.T) {
	// The chat UI keys on the marker line + markdown link; pin the shape.
	t.Setenv("WORKSPACE_ID", "0d2a9a1b-c3d4-4e5f-8a9b-0c1d2e3f4a5b")
	t.Setenv("LLMSAFESPACE_API_URL", "https://platform.example.com")
	t.Setenv("LLMSAFESPACE_API_PUBLIC_URL", "") // hermetic: outranks API_URL (branch 1); in-platform runs inherit the real agentd env
	t.Setenv("PREVIEW_ORIGIN_BASE_DOMAIN", "safespaces.dev")

	result, err := callMCPTool(context.Background(), "password", "dev_preview_url", map[string]any{
		"port": float64(3000),
	})
	require.NoError(t, err)
	lines := strings.SplitN(result, "\n", 3)
	assert.Regexp(t, `^LSP_DEV_PREVIEW_V1 port=3000 origin=safespaces\.dev$`, lines[0])
	assert.Regexp(t, `^\[Open dev preview :3000\]\(https://platform\.example\.com/api/v1/workspaces/0d2a9a1b-c3d4-4e5f-8a9b-0c1d2e3f4a5b/dev-preview-bootstrap/3000\)$`, lines[1])
	assert.NotEmpty(t, lines[2], "explanation must be present")
}

func TestCallMCPTool_DevPreviewURL_OriginModeDerivesAPIOrigin(t *testing.T) {
	// Regression (2026-08-21): workspace pods don't always carry
	// LLMSAFESPACE_API_URL; the tool then emitted a RELATIVE bootstrap
	// link, which the chat button's parser rejects (needs absolute).
	// In origin mode the API origin is derivable: https://api.<baseDomain>.
	t.Setenv("WORKSPACE_ID", "0d2a9a1b-c3d4-4e5f-8a9b-0c1d2e3f4a5b")
	t.Setenv("LLMSAFESPACE_API_URL", "")
	t.Setenv("LLMSAFESPACE_API_PUBLIC_URL", "") // hermetic: outranks API_URL (branch 1); in-platform runs inherit the real agentd env
	t.Setenv("PREVIEW_ORIGIN_BASE_DOMAIN", "safespaces.dev")

	result, err := callMCPTool(context.Background(), "password", "dev_preview_url", map[string]any{})
	require.NoError(t, err)
	assert.Contains(t, result, "(https://api.safespaces.dev/api/v1/workspaces/0d2a9a1b-c3d4-4e5f-8a9b-0c1d2e3f4a5b/dev-preview-bootstrap/5173)")
	assert.NotContains(t, result, "(/api/v1/", "link must be absolute")
}

// #1332: LLMSAFESPACE_API_PUBLIC_URL is the dedicated public-origin env —
// the sidecar's LLMSAFESPACE_API_URL stays the in-cluster svc coordinate
// (load-bearing for its boot phase), so the tool must resolve the public
// FQDN from the override, never from the in-cluster value.
func TestCallMCPTool_DevPreviewURL_PublicURLOverride(t *testing.T) {
	t.Setenv("WORKSPACE_ID", "1f4e68af-8558-48e6-acb6-8781dfc1224c")
	t.Setenv("LLMSAFESPACE_API_URL", "http://llmsafespaces-api.llmsafespaces.svc:8080")
	t.Setenv("LLMSAFESPACE_API_PUBLIC_URL", "https://api.safespaces.dev")
	t.Setenv("PREVIEW_ORIGIN_BASE_DOMAIN", "")

	result, err := callMCPTool(context.Background(), "password", "dev_preview_url", map[string]any{
		"port": float64(3000),
	})
	require.NoError(t, err)
	assert.Contains(t, result, "(https://api.safespaces.dev/api/v1/workspaces/1f4e68af-8558-48e6-acb6-8781dfc1224c/dev-preview/3000/)")
	assert.NotContains(t, result, ".svc", "the in-cluster svc origin must never reach a user-facing link")
}

// The order-distinguishing topology (review finding 1): PUBLIC unset ×
// INTERNAL API_URL × base domain set — the legitimate sidecar shape
// under controller/agentd version skew. The internal API_URL is skipped
// and the derivation wins instead of erroring.
func TestCallMCPTool_DevPreviewURL_InternalAPIURLFallsThroughToDerivation(t *testing.T) {
	t.Setenv("WORKSPACE_ID", "1f4e68af-8558-48e6-acb6-8781dfc1224c")
	t.Setenv("LLMSAFESPACE_API_URL", "http://llmsafespaces-api.llmsafespaces.svc:8080")
	t.Setenv("LLMSAFESPACE_API_PUBLIC_URL", "")
	t.Setenv("PREVIEW_ORIGIN_BASE_DOMAIN", "safespaces.dev")

	result, err := callMCPTool(context.Background(), "password", "dev_preview_url", map[string]any{
		"port": float64(3000),
	})
	require.NoError(t, err)
	assert.Contains(t, result, "(https://api.safespaces.dev/api/v1/workspaces/1f4e68af-8558-48e6-acb6-8781dfc1224c/dev-preview-bootstrap/3000)",
		"origin mode must engage: the base domain is set")
	assert.NotContains(t, result, ".svc")
}

// An unparseable API_URL is skipped like an internal one — never a hard
// error when the derivation can still produce a public origin.
func TestCallMCPTool_DevPreviewURL_UnparseableAPIURLFallsThroughToDerivation(t *testing.T) {
	t.Setenv("WORKSPACE_ID", "ws-abc-123")
	t.Setenv("LLMSAFESPACE_API_URL", "http://[::1:bad")
	t.Setenv("LLMSAFESPACE_API_PUBLIC_URL", "")
	t.Setenv("PREVIEW_ORIGIN_BASE_DOMAIN", "safespaces.dev")

	result, err := callMCPTool(context.Background(), "password", "dev_preview_url", map[string]any{
		"port": float64(3000),
	})
	require.NoError(t, err)
	assert.Contains(t, result, "https://api.safespaces.dev/")
}

func TestCallMCPTool_DevPreviewURL_PublicURLOverrideWinsInOriginMode(t *testing.T) {
	t.Setenv("WORKSPACE_ID", "1f4e68af-8558-48e6-acb6-8781dfc1224c")
	t.Setenv("LLMSAFESPACE_API_URL", "http://llmsafespaces-api.llmsafespaces.svc:8080")
	t.Setenv("LLMSAFESPACE_API_PUBLIC_URL", "https://api.example.org")
	t.Setenv("PREVIEW_ORIGIN_BASE_DOMAIN", "example.org")

	result, err := callMCPTool(context.Background(), "password", "dev_preview_url", map[string]any{
		"port": float64(3000),
	})
	require.NoError(t, err)
	assert.Contains(t, result, "(https://api.example.org/api/v1/workspaces/1f4e68af-8558-48e6-acb6-8781dfc1224c/dev-preview-bootstrap/3000)")
	assert.NotContains(t, result, ".svc")
}

// #1332: the tool's contract is a browser-usable URL. A cluster-internal
// origin is a misconfiguration to REFUSE, not to relay — the 2026-09-10
// incident had the tool hand the user an .svc URL the browser could never
// reach, which the user then hand-rewrote (losing the trailing slash and
// breaking relative assets). Every cluster-internal shape is covered: svc
// suffixes, localhost names, and RFC1918/loopback IPs.
func TestCallMCPTool_DevPreviewURL_RefusesClusterInternalOrigin(t *testing.T) {
	internal := []string{
		"http://llmsafespaces-api.llmsafespaces.svc:8080",
		"http://llmsafespaces-api.llmsafespaces.svc.cluster.local:8080",
		"http://llmsafespaces-api.cluster.local:8080",
		// Dotless same-namespace service form — a single DNS label is
		// never publicly resolvable (review finding: this shape passed
		// the suffix checks and would have been relayed).
		"http://llmsafespaces-api:8080",
		// RFC 6761 *.localhost — browsers resolve the whole special-use
		// domain to loopback; as internal as localhost itself (round-2
		// review finding).
		"http://api.localhost:8080",
		// Trailing-DNS-dot forms of internal names — the FQDN terminus
		// must not bypass the suffix checks.
		"http://llmsafespaces-api.llmsafespaces.svc.cluster.local.:8080",
		"http://localhost.:8080",
		"http://localhost:8080",
		// Uppercase forms: DNS is case-insensitive (RFC 4343) — the
		// env vars are operator-written and an uppercase internal origin
		// is as browser-unreachable as its lowercase form (round-3
		// review finding).
		"https://LLMSAFESPACES-API.LLMSAFESPACES.SVC:8080",
		"https://API.LOCALHOST:8080",
		"http://127.0.0.1:8080",
		"http://10.69.2.225:8080",
		"http://192.168.1.10:8080",
		"http://172.16.0.5:8080",
		// IPv6 shapes: loopback, link-local (bracketed hosts —
		// url.Hostname strips the brackets for net.ParseIP).
		"http://[::1]:8080",
		"http://[fe80::1]:8080",
	}
	t.Setenv("WORKSPACE_ID", "ws-abc-123")
	t.Setenv("PREVIEW_ORIGIN_BASE_DOMAIN", "")
	for _, apiURL := range internal {
		t.Setenv("LLMSAFESPACE_API_URL", apiURL)
		t.Setenv("LLMSAFESPACE_API_PUBLIC_URL", "") // hermetic: outranks API_URL (branch 1); in-platform runs inherit the real agentd env
		result, err := callMCPTool(context.Background(), "password", "dev_preview_url", map[string]any{
			"port": float64(3000),
		})
		require.Error(t, err, "origin %s must be refused", apiURL)
		assert.Empty(t, result)
		assert.Contains(t, err.Error(), "LLMSAFESPACE_API_PUBLIC_URL", "error must name the fix, got: %s", err.Error())
	}

	// The override itself is validated the same way — a misconfigured
	// public var cannot smuggle an internal origin back in (an explicitly
	// set-but-wrong dedicated knob fails loud; no silent fall-through).
	t.Setenv("LLMSAFESPACE_API_URL", "https://real.example.com")
	t.Setenv("LLMSAFESPACE_API_PUBLIC_URL", "http://llmsafespaces-api.llmsafespaces.svc:8080")
	_, err := callMCPTool(context.Background(), "password", "dev_preview_url", map[string]any{
		"port": float64(3000),
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "LLMSAFESPACE_API_PUBLIC_URL")
}

// The remediation hint names the REAL Helm value (controller.apiPublicURL
// — review finding 2: the first iteration's error text said api.publicUrl,
// a key that matches nothing in the chart).
func TestCallMCPTool_DevPreviewURL_ErrorNamesCorrectHelmValue(t *testing.T) {
	t.Setenv("WORKSPACE_ID", "ws-abc-123")
	t.Setenv("LLMSAFESPACE_API_URL", "http://llmsafespaces-api.llmsafespaces.svc:8080")
	t.Setenv("LLMSAFESPACE_API_PUBLIC_URL", "")
	t.Setenv("PREVIEW_ORIGIN_BASE_DOMAIN", "")

	_, err := callMCPTool(context.Background(), "password", "dev_preview_url", map[string]any{
		"port": float64(3000),
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "controller.apiPublicURL")
	assert.NotContains(t, err.Error(), "api.publicUrl", "the old nonexistent value must be gone")
}

func TestCallMCPTool_DevPreviewURL_NoOriginConfigured(t *testing.T) {
	t.Setenv("WORKSPACE_ID", "ws-abc-123")
	t.Setenv("LLMSAFESPACE_API_URL", "")
	t.Setenv("LLMSAFESPACE_API_PUBLIC_URL", "")
	t.Setenv("PREVIEW_ORIGIN_BASE_DOMAIN", "")

	_, err := callMCPTool(context.Background(), "password", "dev_preview_url", map[string]any{
		"port": float64(3000),
	})
	require.Error(t, err, "no origin at all must be an error, never a relative link")
	assert.Contains(t, err.Error(), "LLMSAFESPACE_API_PUBLIC_URL")
}

// TestMCPHandler_ToolDescriptionGuidance pins the guidance contract of the
// tools/list descriptions. The descriptions are the ONLY documentation an
// agent ever sees for these tools (the MCP client surfaces them verbatim
// to the model), so the load-bearing elements — when to use, when not to
// use, and the user-actionable failure paths — are contract, not prose.
// If you change a description, change this test in the same commit.
func TestMCPHandler_ToolDescriptionGuidance(t *testing.T) {
	t.Parallel()

	req, _ := json.Marshal(mcpRequest{
		JSONRPC: "2.0", ID: 1, Method: "tools/list",
	})
	w := httptest.NewRecorder()
	r := mcpAuthedRequest(req)
	mcpHandler(mcpTestPassword)(w, r)

	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	tools := resp.Result.(map[string]any)["tools"].([]any)

	descs := map[string]string{}
	schemaDescs := map[string]string{} // "tool/property" -> property description
	for _, tool := range tools {
		tt := tool.(map[string]any)
		descs[tt["name"].(string)] = tt["description"].(string)
		if schema, ok := tt["inputSchema"].(map[string]any); ok {
			if props, ok := schema["properties"].(map[string]any); ok {
				for prop, raw := range props {
					if pm, ok := raw.(map[string]any); ok {
						if pd, ok := pm["description"].(string); ok {
							schemaDescs[tt["name"].(string)+"/"+prop] = pd
						}
					}
				}
			}
		}
	}

	t.Run("dev_preview_url guidance", func(t *testing.T) {
		d, ok := descs["dev_preview_url"]
		require.True(t, ok, "dev_preview_url in tools/list")
		for _, want := range []string{
			"Offer it when",                               // capability framing, not imperative
			"working on frontend/UI changes",              // frontend-work trigger: offer unprompted
			"offer to spin up the dev preview unprompted", //   → start server + share link before being asked
			"you have started or verified a web server",   // already-running trigger
			"nothing is listening on that port",           // when NOT to use
			"it is deterministic",                         // no repeat calls
			"Workspace Settings → Dev Preview",            // user-actionable failure path
			"4096-4098",                                   // reserved ports named
		} {
			assert.Contains(t, d, want)
		}
		assert.NotContains(t, d, "USE PROACTIVELY", "guidance should offer, not command")
	})

	t.Run("session_list guidance", func(t *testing.T) {
		d, ok := descs["session_list"]
		require.True(t, ok, "session_list in tools/list")
		for _, want := range []string{
			"starting a task in a workspace you did not create", // acclimation trigger
			"the user references earlier work",                  // user-reference trigger
			"about to rebuild something that may already exist", // redo-avoidance trigger
			"resuming after a suspend/resume",                   // continuity trigger
			"Not for: the current conversation",                 // negative scope
			"session_read",                                      // pairing pointer
		} {
			assert.Contains(t, d, want)
		}
	})

	// #1627: the owner's clear-instructions ruling — the archive and
	// delete tools' descriptions are contract; every load-bearing
	// element (what it does, what it does NOT do, direction of the
	// boolean, destructiveness, undo-ability) is pinned.
	t.Run("session_archive guidance", func(t *testing.T) {
		d, ok := descs["session_archive"]
		require.True(t, ok, "session_archive in tools/list")
		for _, want := range []string{
			"reversible, never destructive",          // the safety contrast with delete
			"READ-ONLY for the user",                 // what archiving means
			"history stays fully viewable",           // read-only ≠ hidden
			"NOT blocked",                            // in-pod peer traffic keeps flowing
			"delete_session is the destructive tool", // the decision rule
			"restores chat instantly",                // unarchive semantics
			"NOT for deleting",                       // negative scope
		} {
			assert.Contains(t, d, want)
		}
		sd, ok := schemaDescs["session_archive/archived"]
		require.True(t, ok, "session_archive/archived schema description present")
		assert.Contains(t, sd, "REQUIRED DIRECTION", "the boolean's effect must be unmissable (owner ruling)")
		assert.Contains(t, sd, "true = ARCHIVE")
		assert.Contains(t, sd, "false = UNARCHIVE")
	})

	t.Run("delete_session guidance", func(t *testing.T) {
		d, ok := descs["delete_session"]
		require.True(t, ok, "delete_session in tools/list")
		for _, want := range []string{
			"HARD DELETE, no undo",      // destructiveness named up front
			"BOTH",                      // both sides die (platform + agent store)
			"not archive",               // the archive/delete distinction
			"deletion cannot be undone", // the decision rule
			"Refuses to delete YOUR OWN current session", // self-delete guard stated
		} {
			assert.Contains(t, d, want)
		}
	})

	// #1836 session bulk siblings: same clear-instructions ruling —
	// the batch forms' load-bearing elements (per-item array, the
	// shared direction, the destructive retry rendering, the
	// per-item self guard, the cap) are contract.
	t.Run("session_archive_bulk guidance", func(t *testing.T) {
		d, ok := descs["session_archive_bulk"]
		require.True(t, ok, "session_archive_bulk in tools/list")
		for _, want := range []string{
			"per-item result array",                    // contract 1: partial failures per item
			"never all-or-nothing",                     // contract 1's negative
			"one malformed id sinks only its own item", // contract 3
			"NOT a conflict",                           // contract 2: already-done renders done
			"archived_visibility",                      // #1879 semantics per item
			"do NOT re-archive on unverified",          // the #1879 incident's lesson
			"NOT for deleting",                         // the archive/delete decision rule
		} {
			assert.Contains(t, d, want)
		}
		sd, ok := schemaDescs["session_archive_bulk/archived"]
		require.True(t, ok, "session_archive_bulk/archived schema description present")
		assert.Contains(t, sd, "REQUIRED DIRECTION")
		assert.Contains(t, sd, "no default")
	})

	t.Run("session_delete_bulk guidance", func(t *testing.T) {
		d, ok := descs["session_delete_bulk"]
		require.True(t, ok, "session_delete_bulk in tools/list")
		for _, want := range []string{
			"HARD DELETE, no undo",        // destructiveness named up front
			"per-item result array",       // contract 1
			"never all-or-nothing",        // contract 1's negative
			"refused per item",            // the self guard is item-isolated
			"self_delete_refused",         // the item's code is named
			"SAME not_found item",         // contract 2's destructive rendering
			"absence is the done state",   // the ruling's substance
			"prefer session_archive_bulk", // the decision rule
		} {
			assert.Contains(t, d, want)
		}
	})

	t.Run("session_metadata scope-change guidance", func(t *testing.T) {
		d, ok := descs["session_metadata"]
		require.True(t, ok, "session_metadata in tools/list")
		for _, want := range []string{
			"breaking change",                          // the default flip is named as such
			"YOUR CURRENT SESSION ONLY",                // the new default
			"allSessions:true",                         // the old behavior's explicit path
			"archived:true are read-only for the user", // archive-status semantics in listings
		} {
			assert.Contains(t, d, want)
		}
	})

	// #1879: the archived-set degradation disclosure is contract — the
	// incident's orchestrator re-archived already-archived sessions
	// because the degraded surfaces looked authoritative. Every marker
	// the fix emits must be named in the description the model sees.
	t.Run("archive degradation disclosure (#1879)", func(t *testing.T) {
		d, ok := descs["session_list"]
		require.True(t, ok, "session_list in tools/list")
		assert.Contains(t, d, "NON-ARCHIVED sessions by default")
		sd, ok := schemaDescs["session_list/includeArchived"]
		require.True(t, ok, "session_list/includeArchived schema description present")
		for _, want := range []string{
			"archived_set_stale:true", // the per-row stale marker is named
			"known-unfiltered",        // the degrade's meaning is stated
			"never a silent gap",      // the disclosure guarantee
		} {
			assert.Contains(t, sd, want)
		}

		md, ok := descs["session_metadata"]
		require.True(t, ok, "session_metadata in tools/list")
		assert.Contains(t, md, "archived_set_stale:true", "the top-level stale marker is named")
		assert.Contains(t, md, "possibly stale", "stale archive flags are called out as such")

		ad, ok := descs["session_archive"]
		require.True(t, ok, "session_archive in tools/list")
		for _, want := range []string{
			"archived_visibility",             // the verification verdict is named
			"verified",                        // both verdicts and their meaning
			"unverified",                      //
			"do NOT re-archive on unverified", // the incident's failure mode is preempted
		} {
			assert.Contains(t, ad, want)
		}
	})

	t.Run("session_read guidance", func(t *testing.T) {
		d, ok := descs["session_read"]
		require.True(t, ok, "session_read in tools/list")
		for _, want := range []string{
			"from session_list",                          // ID provenance
			"approaches tried and abandoned",             // what prior sessions hold
			"summarize for yourself rather than dumping", // no history-dump replies
			"not a running log",                          // negative scope
		} {
			assert.Contains(t, d, want)
		}
	})

	t.Run("rename_session guidance", func(t *testing.T) {
		d, ok := descs["rename_session"]
		require.True(t, ok, "rename_session in tools/list")
		for _, want := range []string{
			"your own current conversation", // self-rename is the primary case
			"session_list",                  // ID provenance for other sessions
			"auto-generated title",          // the trigger: title no longer fits
			"Not for:",                      // negative scope
		} {
			assert.Contains(t, d, want)
		}
	})

	t.Run("rename_workspace guidance", func(t *testing.T) {
		d, ok := descs["rename_workspace"]
		require.True(t, ok, "rename_workspace in tools/list")
		for _, want := range []string{
			"workspace list",          // what the name actually is
			"not the session",         // disambiguation from rename_session
			"only ever rename itself", // pod-identity scoping
		} {
			assert.Contains(t, d, want)
		}
	})

	t.Run("refresh_workspace guidance", func(t *testing.T) {
		d, ok := descs["refresh_workspace"]
		require.True(t, ok, "refresh_workspace in tools/list")
		for _, want := range []string{
			"TERMINATES YOUR PROCESS",              // loud self-termination semantics — the story's mandate
			"~45s grace",                           // the bounded grace before the fire
			"same PVC",                             // files survive the pod recreation
			"~15-20s",                              // the rebuild duration the receipt promises
			"boot-time resume-replay",              // #2420: the cut turn is re-driven once at the next boot (the receipt-truth amendment — the old "#2222 turn-resume" promise named a classifier that cannot fire for a refresh cut)
			"at least 16 characters",               // the reason floor
			"NO workspace/session/target argument", // structural self-scope
			"only ever refresh itself",             // pod-identity scoping
			"returns the original receipt",         // idempotence-in-grace
		} {
			assert.Contains(t, d, want)
		}
	})

	t.Run("call_with_model guidance", func(t *testing.T) {
		d, ok := descs["call_with_model"]
		require.True(t, ok, "call_with_model in tools/list")
		for _, want := range []string{
			"ONE single-shot LLM call",           // scope: one call, not a conversation
			"does not inherit your conversation", // scope: no carried context — prompt must be self-contained
			"VISION",                             // the canonical capability use case
			"switching the whole session",        // the alternative and when to prefer it
		} {
			assert.Contains(t, d, want)
		}
		// The model InputSchema description carries the catalog
		// pointer (schema text is agent-visible contract).
		require.Contains(t, schemaDescs, "call_with_model/model")
		assert.Contains(t, schemaDescs["call_with_model/model"], "list_models")
	})

	t.Run("no hardcoded provider examples (#1598)", func(t *testing.T) {
		// Schema text is agent-visible guidance. A concrete provider
		// example (the shipped "anthropic/claude-sonnet-4-5") steers
		// agents in workspaces where that provider is not configured
		// straight into the unknown-provider refusal — the issue's own
		// reproduction. Illustrate the FORM; list_models carries the
		// workspace's real names.
		for key, d := range schemaDescs {
			if !strings.HasPrefix(key, "call_with_model/") && !strings.HasPrefix(key, "list_models") {
				continue
			}
			for _, banned := range []string{"anthropic/", "openai/", "claude", "gpt-", "thekaocloud/"} {
				assert.NotContains(t, d, banned, "%s must not name concrete providers", key)
			}
		}
		d, ok := descs["list_models"]
		require.True(t, ok)
		assert.NotContains(t, d, "anthropic/", "tool description must not name concrete providers")
	})

	t.Run("list_models guidance", func(t *testing.T) {
		d, ok := descs["list_models"]
		require.True(t, ok, "list_models in tools/list")
		for _, want := range []string{
			"provider/model references ready for call_with_model", // what the output IS
			"bare model names",                  // the canonical misuse
			"BEFORE call_with_model",            // preflight trigger
			"AFTER any call_with_model failure", // failure-recovery trigger
			"no LLM call is made",               // cost framing — this is a catalog read
			"Not for:",                          // negative scope
		} {
			assert.Contains(t, d, want)
		}
	})

	t.Run("create_session guidance", func(t *testing.T) {
		d, ok := descs["create_session"]
		require.True(t, ok, "create_session in tools/list")
		for _, want := range []string{
			"fire-and-forget",                // delivery semantics
			"in the background",              // returns before the turn completes
			"does NOT come back to you",      // the result never returns to the caller
			"will NOT depend on its result",  // use-case gate 1: independence
			"require HUMAN input",            // use-case gate 2: human-in-the-loop sessions
			"intended for human consumption", // ...or sessions a person will consume/steer
			"use the task tool",              // the blocking alternative for outcome-needed work
			"blocks and returns the result",  // what the task tool offers instead
			"session_list / session_read",    // follow-up path
			"not retried",                    // loss semantics on restart
			"self-contained",                 // prompt must carry its own context
		} {
			assert.Contains(t, d, want)
		}
		// The prompt InputSchema description carries the no-return
		// contract too (PR #1379 review finding 3 — schema text is
		// agent-visible contract and must not regress silently).
		require.Contains(t, schemaDescs, "create_session/prompt")
		assert.Contains(t, schemaDescs["create_session/prompt"], "will NOT return to you")
	})

	t.Run("send_message guidance", func(t *testing.T) {
		d, ok := descs["send_message"]
		require.True(t, ok, "send_message in tools/list")
		for _, want := range []string{
			"fire-and-forget",                    // delivery semantics
			"stays in THAT session",              // reply never returns to the caller
			"session_read",                       // follow-up path for the response
			"delivering_after_current_turn",      // busy-target queueing named
			"the moment their current turn ends", // run-at-boundary semantics
			"your OWN current session",           // self-send = scheduled next turn
			"use the task tool",                  // blocking alternative for answers needed here
			"create_session",                     // pointer: new sessions go there
			"self-contained",                     // target inherits no context
			"Delivery is not retried",            // loss semantics disclosed (finding 2)
			// #1814 placeholder-guard hardening: the three phrases the
			// acceptance block requires — never silently droppable.
			"complete intended content",       // send the whole drafted message
			"do NOT send — re-compose",        // the corruption counter-instruction
			"Placeholder/TODO-class payloads", // the auto-reject is advertised
		} {
			assert.Contains(t, d, want)
		}
	})

	t.Run("abort_session guidance", func(t *testing.T) {
		d, ok := descs["abort_session"]
		require.True(t, ok, "abort_session in tools/list")
		for _, want := range []string{
			"Stop a session's current turn",      // the verb and scope
			"history and recorded work are kept", // non-destructive to history
			"runaway",                            // trigger: runaway session
			"queued for the target",              // abort x queued-message interaction named
			"may be dropped",                     // destructive-to-queue disclosed
			"re-send anything that mattered",     // the remediation path
			"idle session is a harmless no-op",   // idempotence
			"cannot abort your way out",          // own-session exclusion
			"create_session / send_message",      // management family pointers
		} {
			assert.Contains(t, d, want)
		}
	})

	t.Run("get_datetime guidance", func(t *testing.T) {
		d, ok := descs["get_datetime"]
		require.True(t, ok, "get_datetime in tools/list")
		for _, want := range []string{
			"UTC",                 // always reported
			"the USER's timezone", // user-local, not pod-local, is the contract
			"source: browser",     // the live path is named
			"source: argument",    // the explicit override is named
			"source: pod",         // the fallback is named
			"America/Los_Angeles", // the IANA-name arg form is exemplified
			"Do not assume",       // do not assume the user's zone matches the pod
			"pass it explicitly",  // the remediation when source != browser
		} {
			assert.Contains(t, d, want)
		}
	})

	t.Run("trigger_list guidance", func(t *testing.T) {
		d, ok := descs["trigger_list"]
		require.True(t, ok, "trigger_list in tools/list")
		for _, want := range []string{
			"resolved from this pod's identity", // ownership is pod-identity derived, not an argument
			"Start here before create/update",   // learn-shapes-first loop
			"exact body shapes",                 // schema discovery from live entries
			"consecutiveFailures",               // the auto-disable signal is named
			"Pair with trigger_fires",           // the debugging read is pointed to
		} {
			assert.Contains(t, d, want)
		}
	})

	t.Run("trigger_create guidance", func(t *testing.T) {
		d, ok := descs["trigger_create"]
		require.True(t, ok, "trigger_create in tools/list")
		for _, want := range []string{
			"cron or webhook",                    // source vocabulary
			"the platform forces this workspace", // default scoping invariant surfaced to the agent
			// #1729 — the owner-scoped cross-workspace exception: the
			// param, its rights check (403/404), where the routine
			// runs, and the create-only rule.
			"targetWorkspaceId (camelCase)",
			"owns the target or administers its org",
			"403 without them, 404 if the target does not exist",
			"runs IN the target workspace with that workspace's identity",
			"create-only",
			"autoDisableAfter", // failure-policy field named
			"trigger_fires",    // where failures show up
			// #1415 drift pins — the description once invented a
			// snake_case field and omitted validation semantics.
			"workflowId (camelCase!)",   // DTO spelling (snake_case is silently dropped)
			"does NOT fire immediately", // first-occurrence scheduling semantics
			"both are validated",        // create-path validation surfaced
			// 0059 drift pins — the input-mapping contract: the three
			// inputFrom spellings, the static-input document, and the
			// envelope-wiring 400 with its three remedies.
			"static run input", // `input` is the static run input document
			"validated against the workflow's inputSchema when `inputFrom` is `mapped`", // mapped-mode create-time validation
			"`envelope` (default",                                         // spelling 1 + the default
			"{source, received_at, headers, body}",                        // the envelope shape named
			"`body` (webhook only",                                        // spelling 2 + its source constraint
			"posted payload becomes the run input",                        // body-mode semantics (#1419's fix)
			"`mapped` (the static `input` document)",                      // spelling 3
			"rejected with 400 — set `input`",                             // the envelope-wiring guard (#1425), uniquely pinned
			"set `input`, use `inputFrom: \"body\"`, or relax the schema", // the three remedies
			// #1812 drift pins — the inline gate script contract: inline
			// source (not a pointer), the {proceed, vars} schema, the
			// no-LLM-call semantics, substitution, fail-closed, and the
			// workflow-target exclusion.
			"INLINE SOURCE", // the script is source, never a path
			"handler(input) -> {\"proceed\": <bool>, \"vars\": {<str>: <str>}}", // the return schema, verbatim
			"EXITS the fire with NO LLM call",                                   // proceed=false semantics
			"{{key}}",                                                           // jinja-style substitution form
			"[trigger script vars]",                                             // the trailing metadata block
			"fails CLOSED",                                                      // failure posture
			"Unhandled exceptions count toward auto-disable",                    // the platform invariant, stated
			"must catch its own exceptions",                                     // the author rule: posture is a choice, self-caught
			"rejected (400) alongside workflowId",                               // routine-only rule surfaced
			"never calls the LLM at all",                                        // script-only triggers have no LLM leg
			// 2026-10-29 owner ruling — the worked patterns (external polling,
			// conditional requests, state dedup, failure postures, self-
			// contained prompts) moved OUT of the description (prompt bloat)
			// into the pod-side doc materialized by init-fs; this pointer
			// REPLACED the trivial worked example, net-smaller.
			"/sandbox-runtime/docs/gate-script-patterns.md", // the doc pointer — worked patterns live there
		} {
			assert.Contains(t, d, want)
		}
		// The in-description worked example is gone for good (the
		// pointer carries the depth; the example was pure context cost).
		assert.NotContains(t, d, "count_open_items")
		// The trigger-body schema blurb carries the same doc pointer —
		// schema text is agent-visible contract (PR #1379 class) and
		// must not regress silently.
		require.Contains(t, schemaDescs, "trigger_create/trigger")
		assert.Contains(t, schemaDescs["trigger_create/trigger"], "/sandbox-runtime/docs/gate-script-patterns.md")
		// The input-mapping fields keep the camelCase DTO spelling —
		// snake_case is silently dropped (the workflowId lesson).
		assert.NotContains(t, d, "input_from")
	})

	t.Run("trigger_update guidance", func(t *testing.T) {
		d, ok := descs["trigger_update"]
		require.True(t, ok, "trigger_update in tools/list")
		assert.Contains(t, d, "omitted = keep existing") // patch semantics
		assert.Contains(t, d, "immutable after create")  // sourceType rule
		// 0059 — the input-mapping fields are patchable here too.
		assert.Contains(t, d, "`inputFrom` and `input`")
		assert.Contains(t, d, "are patchable here too")
		// #1812 — the gate script patch semantics are surfaced here too.
		assert.Contains(t, d, "so is `script`")
		assert.Contains(t, d, "JSON null clears it")
	})

	t.Run("trigger_delete guidance", func(t *testing.T) {
		d, ok := descs["trigger_delete"]
		require.True(t, ok, "trigger_delete in tools/list")
		assert.Contains(t, d, "trigger_update {enabled:false}") // disarm-first alternative
	})

	t.Run("trigger_fires guidance", func(t *testing.T) {
		d, ok := descs["trigger_fires"]
		require.True(t, ok, "trigger_fires in tools/list")
		for _, want := range []string{
			"fire audit",     // what it is
			"input envelope", // what the trigger saw
			"error payloads", // why it failed
			"is not working", // the user-symptom it answers
			// 0059 — the schema-mismatch trail is diagnosable here.
			"`validation_error`",                   // the failed-fire status for input mismatches
			"actionResult",                         // where the typed violations live
			"schema_mismatch",                      // the actionResult code
			"locations only, never payload values", // the §3.5 sanitization contract
			// tsk-suave-corridor-loses — a workflow-target fire tracks its
			// run to a terminal status (REPORT.md §C bug 4: pre-fix the
			// fire row stayed "fired" forever, the failure visible only in
			// workflow_runs).
			"run_workflow",                   // the workflow-target shape the guidance names
			"tracks it to a terminal status", // the run-outcome mirror
			"code + message",                 // the typed run error actionResult carries
			"`delivered`",                    // a succeeded run's fire status (routine parity)
			"exactly once",                   // the no-double-write contract
			"first terminal outcome stands",  // re-drives never clobber
			// #1812 — the gate outcome is diagnosable here.
			"`skipped` fire",                 // closed-gate status vocabulary
			"{gate: {proceed: false, vars}}", // closed-gate payload shape
			"{gate: {proceed: true, vars}}",  // open-gate payload shape
			"gate.error",                     // fail-closed error location
			"fail-closed, no LLM call",       // the failure posture restated where it is consumed
		} {
			assert.Contains(t, d, want)
		}
	})

	t.Run("workflow_create guidance", func(t *testing.T) {
		d, ok := descs["workflow_create"]
		require.True(t, ok, "workflow_create in tools/list")
		// Ledger item 7d (2026-12-12 sweep): the description states verbatim
		// storage — the old "converts YAML to the canonical JSON spec" claim
		// was false (the platform stores YAML verbatim).
		assert.Contains(t, d, "stored VERBATIM - validated but never normalized")
		assert.NotContains(t, d, "converts YAML")
		assert.Contains(t, d, "or YAML text", "#1418: both dialects taught") // schema-decoupled contract
		assert.Contains(t, d, "workflow_list")                               // where shapes are learned
		// #1415 drift pins — the description once invented a node
		// vocabulary the validator rejects and never stated the
		// script-node contract.
		assert.Contains(t, d, "script, agent, http, condition") // the validated vocabulary, exactly
		assert.NotContains(t, d, "transform")                   // no invented types may return
		assert.NotContains(t, d, "mcp_call")
		assert.Contains(t, d, "handler(input) -> dict") // script handler is source, not a shell command
		assert.Contains(t, d, "targetWorkspaceId")      // runs are rejected without it
		assert.Contains(t, d, "{{.body.topic}}",        // #1417: the supported templating form is documented
			"the tool-facing surface must teach dotted-path placeholders")
		assert.Contains(t, d, "unresolvable refs stay literal") // render semantics documented
		// 0059 — the enforcement-claim correction: schema validation
		// covers manual runs and mapped fired runs, not every run input.
		assert.Contains(t, d, "enforced on manual runs and on fired runs that carry input mapping")
		assert.NotContains(t, d, "enforced on every workflow_run input", "the #1419-disproved misconception may not return")
		// 2026-10-30 owner ruling — the worked DAG patterns moved into the
		// pod-side doc directory materialized by init-fs; this pointer is
		// drift-pinned so it cannot regress silently (#1415/0059 class).
		assert.Contains(t, d, "/sandbox-runtime/docs/workflow-patterns/", "the worked-DAG-patterns doc pointer must stay")
		assert.Contains(t, d, "grep '^Description:'", "the catalog is grepped, never hand-maintained")
	})

	// 2026-10-30 owner ruling — the worked Sprint Board story patterns
	// live at the pod-side doc directory materialized by init-fs; the
	// create/plan descriptions point at it. Drift-pinned (the
	// #1415/0059 class — this surface has lost description text
	// silently before).
	t.Run("board pattern-doc pointers", func(t *testing.T) {
		d, ok := descs["board_create_story"]
		require.True(t, ok, "board_create_story in tools/list")
		assert.Contains(t, d, "/sandbox-runtime/docs/sprint-board-patterns/", "board_create_story must point at the worked story patterns")
		p, ok := descs["board_import_plan"]
		require.True(t, ok, "board_import_plan in tools/list")
		assert.Contains(t, p, "/sandbox-runtime/docs/sprint-board-patterns/", "board_import_plan must point at the worked story patterns")
		for _, desc := range []string{d, p} {
			assert.Contains(t, desc, "grep '^Description:'", "the catalog is grepped, never hand-maintained")
		}
	})

	t.Run("workflow_update guidance", func(t *testing.T) {
		d, ok := descs["workflow_update"]
		require.True(t, ok, "workflow_update in tools/list")
		for _, want := range []string{
			"UpdateWorkflowRequest",       // the patch shape is named
			"STRINGIFIED spec",            // specYaml is a string, not a nested object
			"inputSchema",                 // compile-checked + enforced on runs
			"targetWorkspaceId",           // runs are rejected without it
			"script/agent/http/condition", // re-validation vocabulary
		} {
			assert.Contains(t, d, want)
		}
	})

	t.Run("workflow_run guidance", func(t *testing.T) {
		d, ok := descs["workflow_run"]
		require.True(t, ok, "workflow_run in tools/list")
		assert.Contains(t, d, "inputSchema")   // input is validated against the spec
		assert.Contains(t, d, "workflow_runs") // the poll read is named
	})

	t.Run("workflow_runs guidance", func(t *testing.T) {
		d, ok := descs["workflow_runs"]
		require.True(t, ok, "workflow_runs in tools/list")
		assert.Contains(t, d, "error codes")             // failures are diagnosable
		assert.Contains(t, d, "pair with trigger_fires") // trigger-fired runs cross-read
	})

	// #1701 (design 0067 §4.3c): the board worker tools' descriptions
	// are contract — the claim-token discipline, the nudge-response
	// heartbeat (item 6: RESPOND when nudged; no periodic discipline),
	// the manager-surface refusals, and the recovery path
	// (a 409 claim_token means STOP, not retry) are load-bearing for a
	// fresh worker that knows nothing but its charter envelope.
	t.Run("board_heartbeat guidance", func(t *testing.T) {
		d, ok := descs["board_heartbeat"]
		require.True(t, ok, "board_heartbeat in tools/list")
		for _, want := range []string{
			"claim token from your charter envelope", // the in-flight guard's provenance
			"lease-nudge RESPONSE channel",           // item 6: the tool's sole extending shape
			"NO periodic heartbeat discipline",       // the standing discipline is dead
			"does NOT extend",                        // the no-nudge outcome is named
			"BOARD LEASE NUDGE",                      // the trigger the worker is told to watch for
			"observedProgressAt",                     // the response's stamp field
			"claim_token",                            // the 409 code that means the claim is gone
			"re-read it with board_read",             // the recovery path (story vocabulary, ruling 2026-10-30)
		} {
			assert.Contains(t, d, want)
		}
		assert.NotContains(t, d, "periodic heartbeat every", "no standing cadence is ever suggested")
	})

	t.Run("board_report_throttle guidance", func(t *testing.T) {
		d, ok := descs["board_report_throttle"]
		require.True(t, ok, "board_report_throttle in tools/list")
		for _, want := range []string{
			"429",                     // the provider-throttle trigger
			"without attempt penalty", // the no-penalty invariant
			"claim token",             // required — a throttle concerns a live claim
			"backlog",                 // the task requeues; the worker is released
			"NOT a self-exit",         // pending_input rows cannot throttle out
		} {
			assert.Contains(t, d, want)
		}
	})

	t.Run("board_move_stage guidance", func(t *testing.T) {
		d, ok := descs["board_move_stage"]
		require.True(t, ok, "board_move_stage in tools/list")
		for _, want := range []string{
			"claim token",                    // required on every in-flight worker write
			"in_review",                      // the worker's forward move (work done)
			"evidenceUrl",                    // the artifact link per transition
			"pending_input",                  // the exits are named
			"any in-workspace session",       // the manager route is open post-repeal (ruling 2026-10-27, tsk-copper-refectory-generates)
			"spawned workers included",       // workers reach the manager dispatch too
			"manager-grant gate is repealed", // the #1747 §5 identity gate is gone
			"acceptance criteria",            // Done guard named (criteria + evidence)
		} {
			assert.Contains(t, d, want)
		}
	})

	t.Run("board_read guidance", func(t *testing.T) {
		d, ok := descs["board_read"]
		require.True(t, ok, "board_read in tools/list")
		for _, want := range []string{
			"shortId",        // the tsk-… addressing from the charter
			"storyId",        // the UUID alternative (story rename phase 2; taskId rides the alias window)
			"No claim token", // a read is not an in-flight write
			"did-you-mean",   // 404 suggestions surface
			"lease",          // the worker's own claim state is visible
			// Design 0077 §7.1/§1.5 (R5): the model hierarchy is
			// rendered on the worker read — which level drives the
			// model is visible BEFORE claiming.
			"resolvedModel",                    // the effective model render is named
			"story | epic | project | creator", // the source vocabulary is exact
			"model_stale",                      // the read-edge stale stamp is named
			"BEFORE you claim",                 // the R5 consumer framing
		} {
			assert.Contains(t, d, want)
		}
	})

	// Design 0077 §2.2/§7.3: the config tools' model vocabulary is
	// contract — the project tier carries it, the user tier refuses it
	// (the defaultWorkerSlots asymmetry mirrored), and the get_config
	// view renders the creator_snapshot source for it.
	t.Run("board config tools model vocabulary", func(t *testing.T) {
		setD, ok := descs["board_set_config"]
		require.True(t, ok, "board_set_config in tools/list")
		for _, want := range []string{
			"`model` REFUSES here", // the user-tier refusal is stated
			"PROJECT-level key",    // the tier scoping is named
			"story.model → epic.model → project.model → creator-snapshot", // the chain the user tier cannot feed
			"unresolvable ref refuses with did-you-mean",                  // the write-time validation posture
		} {
			assert.Contains(t, setD, want)
		}
		sd, ok := schemaDescs["board_set_config/configFile"]
		require.True(t, ok, "board_set_config/configFile schema description present")
		assert.Contains(t, sd, "model?", "the config-file payload key list names model")
		assert.Contains(t, sd, "PROJECT-tier only", "the key's tier scoping rides the schema description")

		getD, ok := descs["board_get_config"]
		require.True(t, ok, "board_get_config in tools/list")
		assert.Contains(t, getD, "creator_snapshot", "the §7.3 model-key source vocabulary is named")
		assert.Contains(t, getD, "project_override", "the sibling source vocabulary stays named")
	})
}

// --- #1561: the parse boundary is strict (silent salvage ended) ---

func TestMCPHandler_ToolsCall_MisplacedParamsKeyRejected(t *testing.T) {
	// The #1561 repro VERBATIM: the #1530 probe's injected fragment
	// (`"lsp_injected_session":"ses_Y"}`) legally closed `arguments`
	// early, demoting `message` to a tools/call params-level key. The
	// body is VALID JSON — the defect was Unmarshal silently dropping
	// the unknown key, degrading malformed transport into a schema-level
	// "message is required" that masked the misplacement.
	body := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"send_message","arguments":{"session_id":"ses_X","lsp_injected_session":"ses_Y"},"message":"probe"}}`)
	w := httptest.NewRecorder()
	mcpHandler(mcpTestPassword)(w, mcpAuthedRequest(body))

	assert.Equal(t, 200, w.Code, "application-level JSON-RPC errors ride 200; only the parse class rides 400/413")
	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotNil(t, resp.Error, "the misplacement must be rejected, not salvaged")
	assert.Equal(t, -32602, resp.Error.Code)
	assert.Contains(t, resp.Error.Message, `"message"`, "the diagnostic must name the misplaced key")
}

func TestMCPHandler_TrailingDataRejected(t *testing.T) {
	// Decode reads ONE JSON value and never looks again — a second
	// document or garbage after a complete body was silently ignored.
	// One JSON document per request; trailing bytes are malformed
	// transport (#1561).
	req := mcpRequest{JSONRPC: "2.0", ID: 7, Method: "tools/list"}
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	mcpHandler(mcpTestPassword)(w, mcpAuthedRequest(append(body, []byte(` {"junk":true}`)...)))

	assert.Equal(t, 400, w.Code, "the parse class rides HTTP 400 (the issue's twice-stated criterion)")
	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotNil(t, resp.Error, "trailing data must be rejected, not skipped")
	assert.Equal(t, -32700, resp.Error.Code)
	assert.Contains(t, resp.Error.Message, "trailing", "the diagnostic must say what and where")
}

func TestMCPHandler_MidStringGarbageStillParseErrors(t *testing.T) {
	// Characterization pin (#1561 triage): syntactically invalid JSON
	// — true mid-string garbage — ALREADY failed loud at the boundary;
	// the salvage defect was unknown-key/trailing-data tolerance, not
	// prefix salvage of invalid documents. This pins the existing
	// -32700 so the hardening cannot loosen it.
	w := httptest.NewRecorder()
	mcpHandler(mcpTestPassword)(w, mcpAuthedRequest([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"x","arguments":{"k":"v\\"bad}}`)))

	assert.Equal(t, 400, w.Code, "the parse class rides HTTP 400")
	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotNil(t, resp.Error)
	assert.Equal(t, -32700, resp.Error.Code)
	assert.Contains(t, resp.Error.Message, "invalid character",
		"the diagnostics carry the decoder's detail, not the bare 'Parse error' that masked #1561")
}

func TestMCPHandler_LiteralIssue1561Repro(t *testing.T) {
	// The issue's repro POSTED VERBATIM — 164 chars, the trailing `}`
	// unbalanced (r1: the balanced 163-char variant only covers the
	// params path by inference). The literal body takes the
	// trailing-data path: first Decode succeeds on the 163-char value,
	// the trailing `}` is non-EOF → HTTP 400 + -32700 + the offset —
	// exactly the issue's "expect: 400 invalid JSON".
	body := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"send_message","arguments":{"session_id":"ses_X","lsp_injected_session":"ses_Y"},"message":"probe"}}` + `}`)
	assert.Len(t, body, 164, "the literal repro body, unedited")
	w := httptest.NewRecorder()
	mcpHandler(mcpTestPassword)(w, mcpAuthedRequest(body))

	assert.Equal(t, 400, w.Code)
	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotNil(t, resp.Error)
	assert.Equal(t, -32700, resp.Error.Code)
	assert.Contains(t, resp.Error.Message, "trailing data after offset 163")
}

func TestMCPHandler_TrailingNewlineAccepted(t *testing.T) {
	// The accepted side of the hardened boundary, pinned (r1): every
	// in-repo caller is curl, which appends a trailing newline. A
	// whitespace-only remainder must stay accepted — if the check is
	// ever reworked (dec.More(), offset math), this fails before any
	// curl-based caller silently breaks.
	req := mcpRequest{JSONRPC: "2.0", ID: 11, Method: "tools/list"}
	body, _ := json.Marshal(req)
	body = append(body, '\n')

	w := httptest.NewRecorder()
	mcpHandler(mcpTestPassword)(w, mcpAuthedRequest(body))
	assert.Equal(t, 200, w.Code)
	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Nil(t, resp.Error)
}

func TestMCPHandler_BodyCap413(t *testing.T) {
	// #1561's socialized size bound (r1: absent from the first cut).
	// The cap fires in the FIRST decode when a single token (here a
	// >1MiB string inside params) runs past it; the trailing scan is
	// separately bounded (it stops at the first non-whitespace byte).
	// Oversize → 413 with the cap named.
	big := strings.Repeat("x", 1<<20)
	over := []byte(`{"jsonrpc":"2.0","id":12,"method":"tools/list","params":{"pad":"` + big + `"}}`)

	w := httptest.NewRecorder()
	mcpHandler(mcpTestPassword)(w, mcpAuthedRequest(over))
	assert.Equal(t, 413, w.Code)
	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotNil(t, resp.Error)
	assert.Contains(t, resp.Error.Message, "exceeds the 1048576-byte cap")
}

func TestMCPHandler_BodyCapExactDocPlusTrailingByte413(t *testing.T) {
	// r2 finding 1's classification pin: a document that fits EXACTLY
	// in the cap plus a trailing byte must classify 413 (the cap
	// trips in the trailing scan — the %w wrap carries the
	// MaxBytesError through decodeOneDocument's trailing error), not
	// 400-trailing.
	head := `{"jsonrpc":"2.0","id":13,"method":"tools/list","params":{"pad":"`
	tail := `"}}`
	padLen := int(maxMCPBodyBytes) - len(head) - len(tail) - 1 // body = cap-1, room for the byte
	body := append([]byte(head), []byte(strings.Repeat("x", padLen)+tail+"\n")...)

	w := httptest.NewRecorder()
	mcpHandler(mcpTestPassword)(w, mcpAuthedRequest(append(body, 'x')))
	assert.Equal(t, 413, w.Code, "cap trip in the trailing scan classifies 413, not 400")
	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotNil(t, resp.Error)
	assert.Contains(t, resp.Error.Message, "byte cap")
}

func TestMCPHandler_ToolsCall_MetaKeyAllowed(t *testing.T) {
	// r2 finding 2: the MCP spec's forward-compat mechanism for
	// tools/call lives INSIDE params (`_meta`, e.g. progressToken) —
	// allowlisted, tolerated uninterpreted, matching the envelope's
	// additive pole. A tool that succeeds on empty arguments proves
	// dispatch proceeded past the params gate.
	params, _ := json.Marshal(map[string]any{
		"name":      "get_datetime",
		"arguments": map[string]any{},
		"_meta":     map[string]any{"progressToken": "pt-1"},
	})
	req := mcpRequest{JSONRPC: "2.0", ID: 14, Method: "tools/call", Params: params}
	body, _ := json.Marshal(req)

	w := httptest.NewRecorder()
	mcpHandler(mcpTestPassword)(w, mcpAuthedRequest(body))
	assert.Equal(t, 200, w.Code)
	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Nil(t, resp.Error, "the spec's own additive key must not trip the strict wire")
}

func TestMCPHandler_RequestBodyAdditiveTolerancePinned(t *testing.T) {
	// The deliberate pole (#1561 triage): request-OBJECT keys beyond
	// jsonrpc/id/method/params stay TOLERATED — unlike the tools/call
	// params wire (this repo's fixed client), the request object is
	// protocol-revision surface (MCP revs add request-level keys, e.g.
	// _meta; pkg/session/agentmessage's additive-only contract is the
	// in-repo precedent). Pinned so the strictness boundary is a
	// documented decision, not an accident.
	req := mcpRequest{JSONRPC: "2.0", ID: 8, Method: "tools/list"}
	body, _ := json.Marshal(req)
	body = append(body[:len(body)-1], []byte(`,"future_rev_key":{"a":1}}`)...)

	w := httptest.NewRecorder()
	mcpHandler(mcpTestPassword)(w, mcpAuthedRequest(body))
	assert.Equal(t, 200, w.Code)
	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Nil(t, resp.Error, "additive request-object keys are forward-compat surface")
}

// --- #1580: the dev-preview tool fails loud when the space disabled it ---

func TestMCPHandler_DevPreview_DisabledFailsLoud(t *testing.T) {
	t.Setenv("LLMSAFESPACE_API_URL", "https://platform.example.com")
	t.Setenv("WORKSPACE_DEV_PREVIEW_ENABLED", "false")
	req := mcpRequest{JSONRPC: "2.0", ID: 21, Method: "tools/call", Params: mcpMustMarshal(t, map[string]any{
		"name": "dev_preview_url", "arguments": map[string]any{"port": 5173},
	})}
	body, _ := json.Marshal(req)

	w := httptest.NewRecorder()
	mcpHandler(mcpTestPassword)(w, mcpAuthedRequest(body))
	assert.Equal(t, 200, w.Code)

	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	result := resp.Result.(map[string]any)
	assert.True(t, result["isError"].(bool), "disabled must be a LOUD tool error, not a minted URL")
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	assert.Contains(t, strings.ToLower(text), "disabled", "the reason must say disabled")
	assert.Contains(t, text, "Workspace Settings", "the recovery hint must point at the toggle")
	assert.NotContains(t, text, "LSP_DEV_PREVIEW_V1", "no URL is minted when the space disabled the feature")
}

func TestMCPHandler_DevPreview_EnabledMintsURL(t *testing.T) {
	t.Setenv("LLMSAFESPACE_API_URL", "https://platform.example.com")
	t.Setenv("WORKSPACE_DEV_PREVIEW_ENABLED", "true")
	req := mcpRequest{JSONRPC: "2.0", ID: 22, Method: "tools/call", Params: mcpMustMarshal(t, map[string]any{
		"name": "dev_preview_url", "arguments": map[string]any{"port": 5173},
	})}
	body, _ := json.Marshal(req)

	w := httptest.NewRecorder()
	mcpHandler(mcpTestPassword)(w, mcpAuthedRequest(body))
	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	result := resp.Result.(map[string]any)
	isErr, _ := result["isError"].(bool)
	assert.False(t, isErr)
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	assert.Contains(t, text, "LSP_DEV_PREVIEW_V1")
}

func TestMCPHandler_DevPreview_ControllerSkewStillMints(t *testing.T) {
	t.Setenv("LLMSAFESPACE_API_URL", "https://platform.example.com")
	// An older controller does not project WORKSPACE_DEV_PREVIEW_ENABLED
	// (one pod-generation of skew during upgrade): the tool keeps
	// minting — with an explicit note that the state is unreported, so
	// the caller can tell skew from silence. Never hard-fail a skew.
	t.Setenv("WORKSPACE_DEV_PREVIEW_ENABLED", "")
	req := mcpRequest{JSONRPC: "2.0", ID: 23, Method: "tools/call", Params: mcpMustMarshal(t, map[string]any{
		"name": "dev_preview_url", "arguments": map[string]any{"port": 5173},
	})}
	body, _ := json.Marshal(req)

	w := httptest.NewRecorder()
	mcpHandler(mcpTestPassword)(w, mcpAuthedRequest(body))
	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	result := resp.Result.(map[string]any)
	isErr, _ := result["isError"].(bool)
	assert.False(t, isErr)
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	assert.Contains(t, text, "LSP_DEV_PREVIEW_V1")
	assert.Contains(t, text, "controller did not report", "the skew is explicit, never silent")
}

// --- #1580: the feature_status read tool ---

func TestMCPHandler_FeatureStatus_ListedAndShaped(t *testing.T) {
	// Listed with an empty-args schema (read tool, first-class).
	req := mcpRequest{JSONRPC: "2.0", ID: 24, Method: "tools/list"}
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	mcpHandler(mcpTestPassword)(w, mcpAuthedRequest(body))
	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	tools := resp.Result.(map[string]any)["tools"].([]any)
	var found bool
	for _, tI := range tools {
		tt := tI.(map[string]any)
		if tt["name"] == "feature_status" {
			found = true
		}
	}
	assert.True(t, found, "feature_status must be listed")

	// Called: machine-readable JSON with name/active/source per entry.
	t.Setenv("WORKSPACE_DEV_PREVIEW_ENABLED", "false")
	call := mcpRequest{JSONRPC: "2.0", ID: 25, Method: "tools/call", Params: mcpMustMarshal(t, map[string]any{
		"name": "feature_status", "arguments": map[string]any{},
	})}
	cbody, _ := json.Marshal(call)
	w2 := httptest.NewRecorder()
	mcpHandler(mcpTestPassword)(w2, mcpAuthedRequest(cbody))
	var resp2 mcpResponse
	require.NoError(t, json.Unmarshal(w2.Body.Bytes(), &resp2))
	result := resp2.Result.(map[string]any)
	isErr2, _ := result["isError"].(bool)
	assert.False(t, isErr2)
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	var statuses []map[string]any
	require.NoError(t, json.Unmarshal([]byte(text), &statuses), "the tool emits machine-readable JSON")
	require.NotEmpty(t, statuses)
	var devPreview map[string]any
	for _, st := range statuses {
		if st["feature"] == "dev_preview" {
			devPreview = st
		}
	}
	require.NotNil(t, devPreview, "dev_preview must be reported")
	assert.Equal(t, false, devPreview["active"])
	assert.Equal(t, "space", devPreview["source"], "devPreview is the one space-set flag")
	assert.Contains(t, devPreview["source_detail"], "networkAccess.devPreview")
	assert.Equal(t, false, devPreview["controllable"], "the controllable set is empty today — reported, not assumed")

	// The full inventory is pinned (r1: a silently dropped entry would
	// have passed) — with the space flag false and every operator env
	// absent, exactly these six features (0062 §5 added
	// dev_preview_headers as the one tool-sourced, controllable entry),
	// all inactive, agent_sidecar NOT keyed on any phantom env.
	names := make([]string, 0, len(statuses))
	for _, st := range statuses {
		names = append(names, st["feature"].(string))
		if st["feature"] == "dev_preview_headers" {
			assert.Equal(t, "tool", st["source"], "dev_preview_headers is tool-sourced local state (0062 §5)")
			assert.Equal(t, true, st["controllable"], "dev_preview_headers is the one controllable entry today")
		} else {
			assert.Equal(t, false, st["controllable"], "no other entry is controllable today — reported, not assumed")
			if st["feature"] != "dev_preview" {
				assert.Equal(t, "operator", st["source"], "every other flag is operator-set")
			}
		}
	}
	assert.ElementsMatch(t, []string{"dev_preview", "dev_preview_per_workspace_origin", "inference_relay_plane", "upload_staging", "agent_sidecar", "dev_preview_headers"}, names)
}

func TestMCPHandler_FeatureStatus_ActiveArmsAndSkew(t *testing.T) {
	// r1: every operator entry's ACTIVE arm + the dev_preview skew
	// detail — table-driven, one call per env combination.
	for _, tc := range []struct {
		name     string
		env      map[string]string
		feature  string
		wantAct  bool
		wantTail string
	}{
		{"per-workspace-origin active", map[string]string{"PREVIEW_ORIGIN_BASE_DOMAIN": "safespaces.dev"}, "dev_preview_per_workspace_origin", true, ""},
		{"relay plane active", map[string]string{"INFERENCE_RELAY_BASEURL": "http://relay"}, "inference_relay_plane", true, ""},
		{"upload staging active", map[string]string{"AGENTD_SIDECAR_PASSWORD": "pw"}, "upload_staging", true, ""},
		{"agent sidecar active", map[string]string{"AGENTD_SIDECAR_PASSWORD": "pw"}, "agent_sidecar", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			call := mcpRequest{JSONRPC: "2.0", ID: 30, Method: "tools/call", Params: mcpMustMarshal(t, map[string]any{
				"name": "feature_status", "arguments": map[string]any{},
			})}
			body, _ := json.Marshal(call)
			w := httptest.NewRecorder()
			mcpHandler(mcpTestPassword)(w, mcpAuthedRequest(body))
			var resp mcpResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
			result := resp.Result.(map[string]any)
			text := result["content"].([]any)[0].(map[string]any)["text"].(string)
			var statuses []map[string]any
			require.NoError(t, json.Unmarshal([]byte(text), &statuses))
			for _, st := range statuses {
				if st["feature"] == tc.feature {
					assert.Equal(t, tc.wantAct, st["active"])
					return
				}
			}
			t.Fatalf("feature %s missing from the inventory", tc.feature)
		})
	}

	t.Run("dev_preview unreported skew detail", func(t *testing.T) {
		// Pin the absent-env arm: the ambient environment can carry a
		// real projection (this test suite also runs inside workspace
		// pods, where WORKSPACE_DEV_PREVIEW_ENABLED is set by the
		// controller) — the skew arm must be exercised deterministically.
		t.Setenv("WORKSPACE_DEV_PREVIEW_ENABLED", "")
		call := mcpRequest{JSONRPC: "2.0", ID: 31, Method: "tools/call", Params: mcpMustMarshal(t, map[string]any{
			"name": "feature_status", "arguments": map[string]any{},
		})}
		body, _ := json.Marshal(call)
		w := httptest.NewRecorder()
		mcpHandler(mcpTestPassword)(w, mcpAuthedRequest(body))
		var resp mcpResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		text := resp.Result.(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
		var statuses []map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &statuses))
		for _, st := range statuses {
			if st["feature"] == "dev_preview" {
				assert.Equal(t, false, st["active"], "unreported is never guessed enabled")
				assert.Contains(t, st["source_detail"], "UNREPORTED", "the skew detail is explicit")
			}
		}
	})
}

func mcpMustMarshal(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return b
}

// TestMCPSessionRead_WarmReplicaRewritesSessionIDs pins the #1756 §1
// raw-body rewrite's WARM path (post-union review finding 2): every
// prior SessionRead test ran with an empty replica, so
// emitShortOnlyRawBody short-circuited and the rewrite itself had zero
// coverage. Warm store: sessionID fields (all three spellings, nested)
// come back as the PHRASE; an id with no phrase (and no platform to
// register it) is OMITTED — a harness id never rides the output.
func TestMCPSessionRead_WarmReplicaRewritesSessionIDs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`[
			{"info":{"id":"m1","role":"user"},"sessionID":"ses_warm"},
			{"info":{"id":"m2"},"nested":{"session_id":"ses_warm"}},
			{"info":{"id":"m3"},"meta":{"sessionId":"ses_warm"}},
			{"info":{"id":"m4"},"other":{"sessionID":"ses_cold"}}
		]`))
	}))
	defer srv.Close()

	old := agentAddrAtomic.Load().(string)
	agentAddrAtomic.Store(srv.URL)
	defer agentAddrAtomic.Store(old)

	store := withShortIDStore(t)
	store.put("amber-falcon-glides", "ses_warm")

	body, err := mcpSessionRead(context.Background(), "test-pw", "amber-falcon-glides", 50)
	assert.NoError(t, err)
	assert.Contains(t, body, "amber-falcon-glides", "the warm replica's phrase must replace the harness id")
	assert.NotContains(t, body, "ses_warm", "no harness id survives the rewrite when the phrase is known")
	assert.NotContains(t, body, "ses_cold", "an id with no phrase is omitted, never passed through")
	assert.Contains(t, body, `"m4"`, "the row whose session id was omitted still ships")
}

// r3 missing-test 3: the malformed-JSON leg of the raw-body rewrite —
// an unparseable body never fails the tool; only the text-level ses_
// scrub applies (every other byte is preserved).
func TestEmitShortOnlyRawBody_MalformedJSONPassesThrough(t *testing.T) {
	store := withShortIDStore(t)
	store.put("amber-falcon-naps", "ses_x")
	raw := []byte(`[{"id":"ses_x","title":"Broken …"`) // truncated JSON
	got := emitShortOnlyRawBody(context.Background(), raw)
	assert.Equal(t, `[{"id":"amber-falcon-naps","title":"Broken …"`, got,
		"malformed bodies get the text scrub only — the harness id renders as the phrase")
}
