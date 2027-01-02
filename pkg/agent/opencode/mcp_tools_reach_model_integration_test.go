//go:build integration

// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// The us-70 AC-1e root-cause pin (nightly probe 52152397089): "MCP tools
// never reach the model even though the MCP server shows connected".
//
// Finding (live-probed on the Dockerfile pin, 2.5.1): the tools DO reach
// the model — opencode 2.x exposes MCP servers through CODE MODE by
// default (opencode.ai/docs/mcp-servers: `codemode` "Defaults to true").
// The provider request's native `tools` array carries the built-ins plus
// `execute`, and the MCP server's tools are listed in the system
// prompt's "## Code Mode tools (call only inside `execute`)" catalog as
// "- llmsafespaces (N tools, none shown)"; the model discovers them with
// search(...) and calls them as tools.llmsafespaces.<tool>(...) inside
// execute. The nightly's AC-1e asserted the 1.x shape (native
// llmsafespaces_* function definitions), so it was red by construction
// against every 2.x pin — a TEST bug, not a product bug.
//
// These legs pin the contract against the REAL pinned binary so a harness
// bump that genuinely drops MCP tools (or the AC-1e mock's echo
// heuristics drifting from the real catalog format) fails here:
//
//   - CodeMode: the production config shape (no codemode key) → the
//     catalog lists the server with its tool count, search(...) inside
//     execute returns every advertised tool, and a call made from
//     execute reaches the MCP server WITH the origin plugin's
//     lsp_injected_session (the platform identity contract survives the
//     Code Mode path).
//   - Native: codemode:false on the server → the tools are native
//     function definitions named llmsafespaces_<tool> (the 1.x shape, the
//     escape hatch if a server's tools must stay on the native list).
//   - NoServer: the negative control — without the MCP entry neither
//     surface mentions llmsafespaces, so the assertions above
//     discriminate.
//
// Run: OPENCODE_BINARY=/path/to/opencode go test -tags=integration \
//      -run TestMCPToolsReachModel ./pkg/agent/opencode/ -timeout 600s

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// reachStubTools is the advertised tool set: two platform tools, so the
// catalog count and the search result are checked against a set, not a
// lucky singleton.
func reachStubTools() []map[string]any {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"session_id": map[string]any{"type": "string"},
			"message":    map[string]any{"type": "string"},
		},
	}
	return []map[string]any{
		{"name": "send_message", "description": "stub: send a message", "inputSchema": schema},
		{"name": "session_list", "description": "stub: list sessions", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}},
	}
}

// scriptedProvider records every completion request body and answers the
// N-th request with script[N] (an execute tool call carrying that code),
// or plain text once the script is exhausted.
type scriptedProvider struct {
	mu     sync.Mutex
	bodies [][]byte
	script []string
}

func (p *scriptedProvider) requests() [][]byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([][]byte(nil), p.bodies...)
}

func (p *scriptedProvider) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		if r.Method != http.MethodPost || !strings.Contains(r.URL.Path, "completions") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body, _ := io.ReadAll(r.Body)
		p.mu.Lock()
		p.bodies = append(p.bodies, body)
		n := len(p.bodies)
		code := ""
		if n <= len(p.script) {
			code = p.script[n-1]
		}
		p.mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		emit := func(v any) {
			b, _ := json.Marshal(v)
			fmt.Fprintf(w, "data: %s\n\n", b)
			if flusher != nil {
				flusher.Flush()
			}
		}
		chunk := func(delta map[string]any, finish any) map[string]any {
			return map[string]any{
				"id": "chatcmpl-reach", "object": "chat.completion.chunk", "created": 1, "model": "mockmodel",
				"choices": []map[string]any{{"index": 0, "delta": delta, "finish_reason": finish}},
			}
		}
		if code != "" {
			args, _ := json.Marshal(map[string]string{"code": code})
			emit(chunk(map[string]any{"role": "assistant", "tool_calls": []map[string]any{{
				"index": 0, "id": fmt.Sprintf("call_reach_%d", n), "type": "function",
				"function": map[string]any{"name": "execute", "arguments": string(args)},
			}}}, nil))
			emit(chunk(map[string]any{}, "tool_calls"))
		} else {
			emit(chunk(map[string]any{"role": "assistant", "content": "REACH-DONE"}, nil))
			emit(chunk(map[string]any{}, "stop"))
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}
}

// modelToolView is what the MODEL is given in one completion request:
// the native function names and the Code Mode catalog namespaces (name →
// advertised tool count) parsed from the system prompt.
type modelToolView struct {
	native   []string
	codemode map[string]int
	toolMsgs []string // role=tool message contents (execute results)
}

// codemodeCatalogLine matches one namespace row of the 2.x Code Mode
// catalog: "- llmsafespaces (80 tools, none shown)". The AC-1e nightly
// mock (local/us-70-secret-delivery-e2e.sh serve.py) parses the same
// row shape — this regexp is its real-binary truth source.
var codemodeCatalogLine = regexp.MustCompile(`(?m)^- ([A-Za-z0-9_-]+) \((\d+) tools?\b`)

func parseModelToolView(t *testing.T, body []byte) modelToolView {
	t.Helper()
	var req struct {
		Tools []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	require.NoError(t, json.Unmarshal(body, &req), "provider request must be JSON")
	v := modelToolView{codemode: map[string]int{}}
	for _, tl := range req.Tools {
		v.native = append(v.native, tl.Function.Name)
	}
	for _, m := range req.Messages {
		text := messageText(m.Content)
		switch m.Role {
		case "system":
			for _, sm := range codemodeCatalogLine.FindAllStringSubmatch(text, -1) {
				n, _ := strconv.Atoi(sm[2])
				v.codemode[sm[1]] = n
			}
		case "tool":
			v.toolMsgs = append(v.toolMsgs, text)
		}
	}
	return v
}

// messageText flattens an OpenAI-compatible content field (string or
// array of {type:"text", text}) to text.
func messageText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var b strings.Builder
		for _, p := range parts {
			b.WriteString(p.Text)
			b.WriteString("\n")
		}
		return b.String()
	}
	return string(raw)
}

func (v modelToolView) hasNative(name string) bool {
	for _, n := range v.native {
		if n == name {
			return true
		}
	}
	return false
}

func (v modelToolView) nativeWithPrefix(prefix string) []string {
	var out []string
	for _, n := range v.native {
		if strings.HasPrefix(n, prefix) {
			out = append(out, n)
		}
	}
	return out
}

// reachConfig is originPluginConfig (the production MCP entry shape:
// injectAgentdMCPServer's V1-compatible mcp.<name> object) with the
// per-server mutations a leg needs.
func reachConfig(t *testing.T, providerURL, mcpURL string, withPlugin, withServer bool, serverExtra map[string]any) string {
	t.Helper()
	pluginDir := ""
	if withPlugin {
		p, err := filepath.Abs(filepath.Join("..", "..", "..", "runtimes", "opencode", "plugins", "llmsafespaces-origin"))
		require.NoError(t, err)
		_, statErr := os.Stat(filepath.Join(p, "index.js"))
		require.NoError(t, statErr, "origin plugin must exist at %s", p)
		pluginDir = p
	}
	var cfg map[string]any
	require.NoError(t, json.Unmarshal([]byte(originPluginConfig(providerURL, mcpURL, pluginDir)), &cfg))
	if !withServer {
		delete(cfg, "mcp")
	} else if len(serverExtra) > 0 {
		entry := cfg["mcp"].(map[string]any)["llmsafespaces"].(map[string]any)
		for k, val := range serverExtra {
			entry[k] = val
		}
	}
	out, err := json.MarshalIndent(cfg, "", "  ")
	require.NoError(t, err)
	return string(out)
}

// bootReach boots the real binary against the scripted provider and the
// stub MCP server, sends one prompt, and waits until the provider has
// seen len(script)+1 completions (every scripted execute turn plus the
// final text turn).
func bootReach(t *testing.T, provider *scriptedProvider, stub *stubAgentdMCP, withPlugin, withServer bool, serverExtra map[string]any) string {
	t.Helper()
	mcpSrv := httptest.NewServer(stub.handler(t))
	t.Cleanup(mcpSrv.Close)
	provSrv := httptest.NewServer(provider.handler())
	t.Cleanup(provSrv.Close)

	configJSON := reachConfig(t, provSrv.URL+"/v1", mcpSrv.URL, withPlugin, withServer, serverExtra)
	srv := startOpencodeServerWithConfig(t, 0, configJSON)
	sessionID, err := wedgeRetryCreate(t,
		func() (string, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
			defer cancel()
			return srv.ResolvedLoopbackClient().SessionCreate(ctx, "mcp-reach")
		},
		func() {
			srv.cancel()
			srv = startOpencodeServerWithConfig(t, 0, configJSON)
		})
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	_, err = srv.ResolvedLoopbackClient().SessionSend(ctx, sessionID, "enumerate and use the platform tools", "", nil)
	require.NoError(t, err)

	want := len(provider.script) + 1
	require.Eventually(t, func() bool { return len(provider.requests()) >= want },
		60*time.Second, 250*time.Millisecond, "the agentic loop must reach %d provider requests", want)
	return sessionID
}

// TestMCPToolsReachModel_CodeMode — the production shape. The MCP tools
// reach the model through Code Mode: catalog row with the full count,
// search(...) returns every tool, and an execute-side call lands on the
// MCP server carrying the plugin's injected origin.
func TestMCPToolsReachModel_CodeMode(t *testing.T) {
	stub := &stubAgentdMCP{tools: reachStubTools()}
	provider := &scriptedProvider{script: []string{
		`const r = await search({ namespace: "llmsafespaces", limit: 100 }); return r.items.map(i => i.path).sort()`,
		`return await tools.llmsafespaces.send_message({ session_id: "ses_target", message: "reach hello" })`,
	}}
	sessionID := bootReach(t, provider, stub, true, true, nil)
	reqs := provider.requests()

	first := parseModelToolView(t, reqs[0])
	t.Logf("request 1 native tools: %v; codemode catalog: %v", first.native, first.codemode)
	assert.True(t, first.hasNative("execute"),
		"Code Mode's execute tool must be on the native list — it is the model's only door to the MCP tools")
	assert.Equal(t, len(reachStubTools()), first.codemode["llmsafespaces"],
		"the Code Mode catalog must list the llmsafespaces server with EVERY advertised tool — this is the model-visible proof the MCP tools reached it (us-70 AC-1e)")
	assert.Empty(t, first.nativeWithPrefix("llmsafespaces_"),
		"default (Code Mode) servers are NOT native function definitions on 2.x — if this flips, the harness moved them back and AC-1e's native leg covers it")

	// search(...) result fed back to the model on request 2.
	second := parseModelToolView(t, reqs[1])
	require.NotEmpty(t, second.toolMsgs, "request 2 must carry the execute result")
	searchOut := second.toolMsgs[len(second.toolMsgs)-1]
	for _, tl := range reachStubTools() {
		assert.Contains(t, searchOut, "tools.llmsafespaces."+tl["name"].(string),
			"search(...) inside execute must return every MCP tool")
	}

	// The execute-side call reaches the MCP server, with the origin plugin's
	// stamp (the platform identity contract holds on the Code Mode path).
	require.Eventually(t, func() bool { return len(stub.sendCalls()) == 1 },
		30*time.Second, 250*time.Millisecond, "tools.llmsafespaces.send_message inside execute must reach the MCP server exactly once")
	args, ok := stub.sendCalls()[0]["arguments"].(map[string]any)
	require.True(t, ok, "arguments must be an object")
	assert.Equal(t, "reach hello", args["message"])
	assert.Equal(t, sessionID, args["lsp_injected_session"],
		"the origin plugin's execute.before hook must stamp the calling session on Code Mode MCP calls too")
}

// TestMCPToolsReachModel_Native — codemode:false keeps the server's tools
// on the provider's native list under their <server>_<tool> names.
func TestMCPToolsReachModel_Native(t *testing.T) {
	stub := &stubAgentdMCP{tools: reachStubTools()}
	provider := &scriptedProvider{}
	bootReach(t, provider, stub, false, true, map[string]any{"codemode": false})

	first := parseModelToolView(t, provider.requests()[0])
	t.Logf("request 1 native tools: %v; codemode catalog: %v", first.native, first.codemode)
	for _, tl := range reachStubTools() {
		assert.True(t, first.hasNative("llmsafespaces_"+tl["name"].(string)),
			"codemode:false must expose %s as a native function definition", tl["name"])
	}
	_, inCatalog := first.codemode["llmsafespaces"]
	assert.False(t, inCatalog, "a codemode:false server must not also appear in the Code Mode catalog")
}

// TestMCPToolsReachModel_NoServer — the negative control: without the MCP
// entry neither surface mentions llmsafespaces, so the positive legs'
// assertions discriminate (they are not satisfied by built-ins).
func TestMCPToolsReachModel_NoServer(t *testing.T) {
	stub := &stubAgentdMCP{tools: reachStubTools()}
	provider := &scriptedProvider{}
	bootReach(t, provider, stub, false, false, nil)

	first := parseModelToolView(t, provider.requests()[0])
	t.Logf("request 1 native tools: %v; codemode catalog: %v", first.native, first.codemode)
	assert.Empty(t, first.nativeWithPrefix("llmsafespaces_"))
	_, inCatalog := first.codemode["llmsafespaces"]
	assert.False(t, inCatalog, "no MCP entry → no llmsafespaces catalog row")
	assert.NotEmpty(t, first.codemode,
		"the catalog parser must still see the built-in Code Mode namespaces — an empty map means the catalog format drifted and the positive leg's parser is blind")
}
