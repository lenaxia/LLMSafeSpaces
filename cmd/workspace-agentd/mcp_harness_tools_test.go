package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	platformmcp "github.com/lenaxia/llmsafespaces/pkg/mcp"
)

// mcp_harness_tools_test.go — tsk-torrid-sapling-kicks: the agentd
// twins of the platform MCP harness tools, against a fake API that
// reproduces the internal routes' contract (owner role gates the PUT,
// unknown ids 400 naming the valid ones, opencode kept).

type fakeHarnessInternalAPI struct {
	mu        sync.Mutex
	ownerRole string
	enabled   []string
	fallback  bool
	// piUndeliverable: the controller's reason pi cannot be delivered.
	piUndeliverable string
	gotAuth         string
	gotPaths        []string
	gotBodies       []map[string]any
}

func (f *fakeHarnessInternalAPI) catalog() map[string]any {
	on := map[string]bool{"opencode": true}
	for _, e := range f.enabled {
		on[e] = true
	}
	if f.fallback {
		on = map[string]bool{"opencode": true}
	}
	var entries []map[string]any
	var enabled []string
	for _, id := range []string{"opencode", "pi"} {
		reason := ""
		if id == "pi" {
			reason = f.piUndeliverable
		}
		entries = append(entries, map[string]any{"id": id, "description": id, "enabled": on[id], "locked": id == "opencode",
			"deliverable": reason == "", "unavailableReason": reason})
		if on[id] && reason == "" {
			enabled = append(enabled, id)
		}
	}
	out := map[string]any{"harnesses": entries, "enabled": enabled}
	if f.fallback {
		out["fallback"] = true
		out["fallbackReason"] = "db down"
	}
	return out
}

func (f *fakeHarnessInternalAPI) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.gotAuth = r.Header.Get("Authorization")
		f.gotPaths = append(f.gotPaths, r.Method+" "+r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/internal/v1/harnesses":
			if r.URL.Query().Get("workspaceID") != "ws-1" {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":"workspace identity mismatch"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(f.catalog())
		case r.Method == http.MethodPut && r.URL.Path == "/internal/v1/harnesses/enabled":
			raw, _ := io.ReadAll(r.Body)
			var body map[string]any
			require.NoError(t, json.Unmarshal(raw, &body))
			f.gotBodies = append(f.gotBodies, body)
			if f.ownerRole != "admin" {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":"harness_enabled_set requires the platform admin role: this workspace's owner is not a platform admin (harness_list stays available to every user)"}`))
				return
			}
			list, _ := body["enabled"].([]any)
			var next []string
			for _, v := range list {
				s := v.(string)
				if s != "opencode" && s != "pi" {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":"key \"harness.enabled\": unknown value(s) \"` + s + `\"; valid values: opencode, pi (opencode always included)","validHarnesses":["opencode","pi"]}`))
					return
				}
				next = append(next, s)
			}
			f.enabled = next
			_ = json.NewEncoder(w).Encode(f.catalog())
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	setupRenameWorkspaceEnv(t, srv)
	return srv
}

func decodeAgentdCatalog(t *testing.T, s string) harnessCatalogWire {
	t.Helper()
	var c harnessCatalogWire
	require.NoError(t, json.Unmarshal([]byte(s), &c), s)
	return c
}

func TestMCPHarnessList_HappyPath(t *testing.T) {
	api := &fakeHarnessInternalAPI{ownerRole: "user"}
	api.server(t)
	out, err := mcpHarnessList(context.Background())
	require.NoError(t, err)
	c := decodeAgentdCatalog(t, out)
	require.Len(t, c.Harnesses, 2)
	assert.True(t, c.Harnesses[0].Locked)
	assert.False(t, c.Harnesses[1].Enabled)
	assert.Equal(t, []string{"opencode"}, c.Enabled)
	assert.Empty(t, c.Note)
	assert.Equal(t, "Bearer sa-token", api.gotAuth, "pod SA token, never a user credential")
	assert.Equal(t, []string{"GET /internal/v1/harnesses?workspaceID=ws-1"}, api.gotPaths, "workspace identity from pod env")
}

func TestMCPHarnessList_FallbackNoted(t *testing.T) {
	api := &fakeHarnessInternalAPI{ownerRole: "user", enabled: []string{"pi"}, fallback: true}
	api.server(t)
	out, err := mcpHarnessList(context.Background())
	require.NoError(t, err)
	c := decodeAgentdCatalog(t, out)
	assert.True(t, c.Fallback)
	assert.Contains(t, c.Note, "FALLBACK")
	assert.Contains(t, c.Note, "db down")
}

func TestMCPHarnessEnabledSet_AdminRoundTrip(t *testing.T) {
	api := &fakeHarnessInternalAPI{ownerRole: "admin"}
	api.server(t)
	out, err := mcpHarnessEnabledSet(context.Background(), map[string]any{"harnesses": []any{"opencode", "pi"}})
	require.NoError(t, err)
	c := decodeAgentdCatalog(t, out)
	assert.Equal(t, []string{"opencode", "pi"}, c.Enabled)
	assert.Contains(t, c.Note, "already bound keep their harness")
	require.Len(t, api.gotBodies, 1)
	assert.Equal(t, "ws-1", api.gotBodies[0]["workspaceID"])
	assert.Equal(t, []any{"opencode", "pi"}, api.gotBodies[0]["enabled"])

	out, err = mcpHarnessList(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"opencode", "pi"}, decodeAgentdCatalog(t, out).Enabled)
}

func TestMCPHarnessEnabledSet_OpencodeKept(t *testing.T) {
	api := &fakeHarnessInternalAPI{ownerRole: "admin"}
	api.server(t)
	out, err := mcpHarnessEnabledSet(context.Background(), map[string]any{"harnesses": []any{"pi"}})
	require.NoError(t, err)
	c := decodeAgentdCatalog(t, out)
	assert.Equal(t, []string{"opencode", "pi"}, c.Enabled)
	assert.Contains(t, c.Note, "opencode kept (locked")
}

func TestMCPHarnessEnabledSet_NonAdmin403PassedThrough(t *testing.T) {
	api := &fakeHarnessInternalAPI{ownerRole: "user"}
	api.server(t)
	_, err := mcpHarnessEnabledSet(context.Background(), map[string]any{"harnesses": []any{"opencode", "pi"}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "403")
	assert.Contains(t, err.Error(), "platform admin role")
	assert.Nil(t, api.enabled)
}

func TestMCPHarnessEnabledSet_UnknownIDRejected(t *testing.T) {
	api := &fakeHarnessInternalAPI{ownerRole: "admin"}
	api.server(t)
	_, err := mcpHarnessEnabledSet(context.Background(), map[string]any{"harnesses": []any{"opencode", "pii"}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "400")
	assert.Contains(t, err.Error(), `"pii"`)
	assert.Contains(t, err.Error(), "valid values: opencode, pi")
}

func TestMCPHarnessEnabledSet_BadArgs(t *testing.T) {
	api := &fakeHarnessInternalAPI{ownerRole: "admin"}
	api.server(t)
	_, err := mcpHarnessEnabledSet(context.Background(), map[string]any{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "FULL desired list")
	_, err = mcpHarnessEnabledSet(context.Background(), map[string]any{"harnesses": []any{"pi", 3}})
	require.Error(t, err)
	assert.Empty(t, api.gotBodies, "bad args never reach the platform")
}

func TestMCPHarnessTools_MissingPodEnv(t *testing.T) {
	t.Setenv("WORKSPACE_ID", "")
	_, err := mcpHarnessList(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "WORKSPACE_ID")
	_, err = mcpHarnessEnabledSet(context.Background(), map[string]any{"harnesses": []any{"pi"}})
	require.Error(t, err)
}

// The JSON-RPC path end to end: tools/list carries both, tools/call
// dispatches, the Basic gate covers them.
func TestMCPHandler_HarnessToolsFullStack(t *testing.T) {
	api := &fakeHarnessInternalAPI{ownerRole: "admin"}
	api.server(t)

	listReq, _ := json.Marshal(mcpRequest{JSONRPC: "2.0", ID: 1, Method: "tools/list"})
	w := httptest.NewRecorder()
	mcpHandler(mcpTestPassword)(w, mcpAuthedRequest(listReq))
	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	names := map[string]bool{}
	for _, tool := range resp.Result.(map[string]any)["tools"].([]any) {
		names[tool.(map[string]any)["name"].(string)] = true
	}
	assert.True(t, names["harness_list"])
	assert.True(t, names["harness_enabled_set"])

	params, _ := json.Marshal(map[string]any{"name": "harness_enabled_set", "arguments": map[string]any{"harnesses": []string{"pi"}}})
	callReq, _ := json.Marshal(mcpRequest{JSONRPC: "2.0", ID: 2, Method: "tools/call", Params: params})
	w = httptest.NewRecorder()
	mcpHandler(mcpTestPassword)(w, mcpAuthedRequest(callReq))
	resp = mcpResponse{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	result := resp.Result.(map[string]any)
	assert.Nil(t, result["isError"], "%v", result)
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	assert.Equal(t, []string{"opencode", "pi"}, decodeAgentdCatalog(t, text).Enabled)

	for _, tool := range []string{"harness_list", "harness_enabled_set"} {
		p, _ := json.Marshal(map[string]any{"name": tool, "arguments": map[string]any{}})
		b, _ := json.Marshal(mcpRequest{JSONRPC: "2.0", ID: 3, Method: "tools/call", Params: p})
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/v1/mcp", newBodyReader(b))
		r.Header.Set("Authorization", "Basic "+basicAuth("wrong"))
		mcpHandler(mcpTestPassword)(w, r)
		assert.Equal(t, http.StatusUnauthorized, w.Code, "%s must sit behind the gate", tool)
	}
}

// One contract, two surfaces: the agentd descriptions are the platform
// MCP server's, verbatim.
func TestHarnessTools_DescriptionsMatchPlatformMCP(t *testing.T) {
	assert.Equal(t, platformmcp.HarnessListDescription, harnessListToolDescription)
	assert.Equal(t, platformmcp.HarnessEnabledSetDescription, harnessEnabledSetToolDescription)
}

// tsk-crimson-tanker-endures: the agentd twins name an enabled harness
// the controller cannot deliver, so "saved" never reads as "offered".
func TestMCPHarnessTools_UndeliverableIsNoted(t *testing.T) {
	const reason = "pi requires the agentd sidecar topology"
	api := &fakeHarnessInternalAPI{ownerRole: "admin", enabled: []string{"opencode", "pi"}, piUndeliverable: reason}
	api.server(t)
	out, err := mcpHarnessList(context.Background())
	require.NoError(t, err)
	c := decodeAgentdCatalog(t, out)
	assert.Equal(t, []string{"opencode"}, c.Enabled)
	assert.False(t, c.Harnesses[1].Deliverable)
	assert.Contains(t, c.Note, "pi is enabled but NOT offered: "+reason)

	out, err = mcpHarnessEnabledSet(context.Background(), map[string]any{"harnesses": []any{"opencode", "pi"}})
	require.NoError(t, err)
	assert.Contains(t, decodeAgentdCatalog(t, out).Note, "pi is enabled but NOT offered: "+reason)
}
