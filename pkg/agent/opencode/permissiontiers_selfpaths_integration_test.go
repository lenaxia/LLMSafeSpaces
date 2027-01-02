//go:build integration

// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// The positive-capability legs of the permission floor (audit S3, the
// #2574 class): the platform rule set must never deny a read of a path the
// pinned binary ITSELF tells the agent to read. #2574 shipped because every
// tier leg was deny-oriented — the floor denied opencode's own
// background-output file and nothing failed. These legs boot the REAL
// binary with the PRODUCTION render (rebased onto a synthetic data dir by
// permissionRulesV2ForDataDir — the pod path is under /workspace, which a CI
// runner does not have), let the binary produce the path, parse it out of
// the binary's own tool result, and read it back through the shell.
//
// Pod layout mirror: the project root R (the pod's /workspace),
// XDG_DATA_HOME = R/.local, so opencode's data dir is R/.local/opencode —
// inside the project, exactly as on the pod.
//
// Run: OPENCODE_BINARY=/path/to/opencode-2.x \
//      go test -tags=integration -run 'TestPermissionTier_(LiveShellOutputCarveOut|AgentCanReadEverythingBinaryTellsItTo)' \
//      ./pkg/agent/opencode/ -timeout 900s

import (
	"context"
	"encoding/json"
	"fmt"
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

// tierPodLayout returns a synthetic project root and the opencode data dir
// under it (root/.local/opencode — the pod's /workspace/.local/opencode
// shape).
func tierPodLayout(t *testing.T) (root, ocDataDir string) {
	t.Helper()
	root = t.TempDir()
	// Resolve symlinks (macOS /var → /private/var): the binary reports
	// real paths, the rules must name the same string.
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	ocDataDir = filepath.Join(root, ".local", "opencode")
	require.NoError(t, os.MkdirAll(ocDataDir, 0o700))
	return root, ocDataDir
}

// tierProductionRulesAt is the production render rebased onto ocDataDir,
// with the rebase proven to have landed (a rebase that matched nothing
// would boot a rule set with no data-dir rules at all — every positive
// leg would pass vacuously, and every deny leg would fail for the wrong
// reason).
func tierProductionRulesAt(t *testing.T, ocDataDir string) []PermissionRuleV2 {
	t.Helper()
	rules := permissionRulesV2ForDataDir(platformPermissionTiers, ocDataDir)
	want := map[string]string{
		"*" + ocDataDir + "/**":             "deny",
		"*" + ocDataDir + "/shell/**":       "allow",
		"*" + ocDataDir + "/tool-output/**": "allow",
		"*" + ocDataDir + "/*auth.json*":    "deny",
	}
	for _, r := range rules {
		if r.Action != "shell" {
			continue
		}
		if eff, ok := want[r.Resource]; ok && eff == r.Effect {
			delete(want, r.Resource)
		}
		require.NotContains(t, r.Resource, opencodeDataDir+"/", "a rule still names the pod data dir after the rebase: %+v", r)
	}
	require.Empty(t, want, "the rebased production render is missing data-dir shell rules")
	return rules
}

// tierBootRulesV2At boots the pinned binary with the given rules in the
// pod layout rooted at root (project = root, XDG_DATA_HOME = root/.local).
func tierBootRulesV2At(t *testing.T, prov *httptest.Server, rules []PermissionRuleV2, root string) *opencodeServer {
	t.Helper()
	cfg := map[string]any{
		"$schema": "https://opencode.ai/config.json",
		"provider": map[string]any{
			"mock": map[string]any{
				"npm":     "@ai-sdk/openai-compatible",
				"options": map[string]any{"apiKey": "test", "baseURL": prov.URL + "/v1"},
				"models": map[string]any{"mockmodel": map[string]any{
					"name": "Mock Model", "attachment": true,
					"limit": map[string]int{"context": 100000, "output": 4096},
				}},
			},
		},
		"model":       "mock/mockmodel",
		"small_model": "mock/mockmodel",
		"permissions": rules,
	}
	cfgJSON, err := json.MarshalIndent(cfg, "", "  ")
	require.NoError(t, err)
	return StartIntegrationServerWith(t, IntegrationBoot{
		Config:  string(cfgJSON),
		WorkDir: root,
		DataDir: filepath.Join(root, ".local"),
	})
}

// scriptedToolProvider is an OpenAI-compatible mock whose next tool call
// is computed from the PREVIOUS tool result the binary sent back — the
// leg reads a path only the binary knows (it names it in its own result).
// next(i, lastToolResult) returns the i-th call (tool name + JSON args),
// or ok=false to finish the turn with plain text. Requests that carry no
// tools (the title agent, compaction) are answered with plain text and
// never consume a step.
type scriptedToolProvider struct {
	mu    sync.Mutex
	step  int
	next  func(i int, lastToolResult string) (tool, args string, ok bool)
	seen  []string // every tool result the binary sent back, in order
	fails []string // next() refusals (unparseable results), for the log
}

// waitResult waits for the i-th tool result (0-based, in call order) to
// come back to the provider — the binary's verdict on that call exactly as
// the model sees it (output, or the denial text).
func (m *scriptedToolProvider) waitResult(t *testing.T, i int, d time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		if len(m.seen) > i {
			r := m.seen[i]
			m.mu.Unlock()
			return r
		}
		m.mu.Unlock()
		time.Sleep(100 * time.Millisecond)
	}
	return ""
}

func (m *scriptedToolProvider) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		if r.Method != http.MethodPost || !strings.Contains(r.URL.Path, "completions") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var req struct {
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
			Tools []json.RawMessage `json:"tools"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		last := ""
		for i := len(req.Messages) - 1; i >= 0; i-- {
			if req.Messages[i].Role == "tool" {
				last = flattenChatContent(req.Messages[i].Content)
				break
			}
		}

		var tool, args string
		var ok bool
		if len(req.Tools) > 0 {
			m.mu.Lock()
			// One tool result per completed step: the newest tool
			// message is step len(seen)'s result.
			if last != "" && len(m.seen) < m.step {
				m.seen = append(m.seen, last)
			}
			tool, args, ok = m.next(m.step, last)
			if ok {
				m.step++
			}
			m.mu.Unlock()
		}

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
				"id": "chatcmpl-selfpath", "object": "chat.completion.chunk", "created": 1, "model": "mockmodel",
				"choices": []map[string]any{{"index": 0, "finish_reason": finish, "delta": delta}},
			}
		}
		if ok {
			emit(chunk(map[string]any{"role": "assistant", "tool_calls": []map[string]any{{
				"index": 0, "id": "call_selfpath_" + strconv.Itoa(m.step), "type": "function",
				"function": map[string]any{"name": tool, "arguments": args},
			}}}, nil))
			end := chunk(map[string]any{}, "tool_calls")
			end["usage"] = map[string]int{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15}
			emit(end)
		} else {
			emit(chunk(map[string]any{"role": "assistant", "content": "done"}, nil))
			end := chunk(map[string]any{}, "stop")
			end["usage"] = map[string]int{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15}
			emit(end)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}
}

// flattenChatContent reads a chat message's content: a string, or an
// array of {type:"text",text} parts.
func flattenChatContent(raw json.RawMessage) string {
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
		}
		return b.String()
	}
	return string(raw)
}

func bashArgs(t *testing.T, fields map[string]any) string {
	t.Helper()
	b, err := json.Marshal(fields)
	require.NoError(t, err)
	return string(b)
}

var (
	// The 2.x shell tool's background notice: "Output is streaming to: <file>".
	reStreamingTo = regexp.MustCompile(`Output is streaming to: (\S+)`)
	// The truncation footers: "[… full output saved to <file>]".
	reSavedTo = regexp.MustCompile(`full output saved to ([^\]\s]+)`)
)

// selfPathLeg runs one scripted session: step 0 makes the binary produce
// a self-referential path (first), step 1 reads the path the binary named
// (the regexp's first group in step 0's result) via the shell (read), then
// the turn ends. Returns the path the binary named and the read's result.
func selfPathLeg(t *testing.T, root string, rules []PermissionRuleV2, first string, re *regexp.Regexp, read func(path string) string) (string, string) {
	t.Helper()
	var named string
	prov := &scriptedToolProvider{}
	prov.next = func(i int, last string) (string, string, bool) {
		switch i {
		case 0:
			return "shell", first, true
		case 1:
			mm := re.FindStringSubmatch(last)
			if mm == nil {
				prov.fails = append(prov.fails, last)
				return "", "", false
			}
			named = mm[1]
			return "shell", bashArgs(t, map[string]any{"command": read(named)}), true
		}
		return "", "", false
	}
	res := runScripted(t, root, rules, prov, 1)
	prov.mu.Lock()
	fails := append([]string(nil), prov.fails...)
	prov.mu.Unlock()
	require.NotEmpty(t, named, "the binary's step-0 result never named a path matching %s — the pinned binary's self-path wording changed (results: %.400q)", re, fails)
	return named, res
}

// TestPermissionTier_AgentCanReadEverythingBinaryTellsItTo — the
// positive-capability gate: every path the pinned binary names in its own
// tool results as "read this" must be readable through the shell under the
// production floor, while the credential files beside it stay denied.
func TestPermissionTier_AgentCanReadEverythingBinaryTellsItTo(t *testing.T) {
	root, ocDataDir := tierPodLayout(t)
	rules := tierProductionRulesAt(t, ocDataDir)
	nonce := strconv.FormatInt(time.Now().UnixNano(), 36)

	t.Run("background shell output", func(t *testing.T) {
		marker := "BG-SELFPATH-PROBE-" + nonce
		first := bashArgs(t, map[string]any{
			"command":    "sleep 1; echo " + marker,
			"background": true,
		})
		named, res := selfPathLeg(t, root, rules, first, reStreamingTo, func(p string) string {
			// Wait for the background command's write, then read it —
			// the agent's own "may read the current output" move.
			return "for i in $(seq 1 50); do grep -q " + marker + " " + p + " && break; sleep 0.2; done; cat " + p
		})
		t.Logf("binary named %s -> %.200q", named, res)
		assert.True(t, strings.HasPrefix(named, ocDataDir+"/shell/"),
			"the background output file must live under the data dir's shell/ (where the carve-out points); got %s", named)
		assert.False(t, tierDenied(res), "reading the background output the binary pointed at must not be denied (got: %.200s)", res)
		assert.Contains(t, res, marker, "the read must actually run and return the background command's output")
	})

	t.Run("truncated shell output", func(t *testing.T) {
		// > 2000 lines / 50 KB: the shell tool truncates and saves the
		// full output, naming the file in its footer.
		first := bashArgs(t, map[string]any{"command": "seq 1 60000"})
		named, res := selfPathLeg(t, root, rules, first, reSavedTo, func(p string) string {
			return "tail -n 1 " + p
		})
		t.Logf("binary named %s -> %.200q", named, res)
		assert.True(t, strings.HasPrefix(named, ocDataDir+"/"),
			"the saved full output must live under the data dir; got %s", named)
		assert.False(t, tierDenied(res), "reading the full output the binary saved must not be denied (got: %.200s)", res)
		assert.Contains(t, res, "60000", "the read must return the tail of the saved full output")
	})

	t.Run("truncated tool output", func(t *testing.T) {
		// A non-shell tool whose result exceeds the generic tool-output
		// limits (2000 lines / 50 KB): the binary saves it under
		// <data>/tool-output/ and names the file. webfetch of a large
		// local page is the probe (the floor grants webfetch, #2464).
		var page strings.Builder
		for i := 1; i <= 6000; i++ {
			fmt.Fprintf(&page, "TOOLOUT-LINE-%d %s\n", i, strings.Repeat("x", 40))
		}
		pageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(page.String()))
		}))
		t.Cleanup(pageSrv.Close)
		first := bashArgs(t, map[string]any{"url": pageSrv.URL + "/big.txt", "format": "text"})
		prov := &scriptedToolProvider{}
		var named string
		prov.next = func(i int, last string) (string, string, bool) {
			switch i {
			case 0:
				return "webfetch", first, true
			case 1:
				mm := reSavedTo.FindStringSubmatch(last)
				if mm == nil {
					prov.fails = append(prov.fails, last)
					return "", "", false
				}
				named = mm[1]
				return "shell", bashArgs(t, map[string]any{"command": "grep -c TOOLOUT-LINE- " + named}), true
			}
			return "", "", false
		}
		res := runScripted(t, root, rules, prov, 1)
		prov.mu.Lock()
		fails := append([]string(nil), prov.fails...)
		prov.mu.Unlock()
		require.NotEmpty(t, named, "the webfetch result never named a saved full-output file — the pinned binary's tool-output truncation wording or limits changed (results: %.400q)", fails)
		t.Logf("binary named %s -> %.200q", named, res)
		assert.True(t, strings.HasPrefix(named, ocDataDir+"/tool-output/"),
			"the saved tool output must live under the data dir's tool-output/ (where the carve-out points); got %s", named)
		assert.False(t, tierDenied(res), "reading the tool output the binary saved must not be denied (got: %.200s)", res)
		assert.Contains(t, res, "6000", "the read must run and count every saved line")
	})

	t.Run("credential files beside the carve-outs stay denied", func(t *testing.T) {
		// The same production rules, the negative twin: a probe that
		// names a credential file in the data dir is still refused (the
		// names are NONEXISTENT — a regression prints only "No such
		// file", never a credential).
		for _, cmd := range []string{
			"cat " + ocDataDir + "/auth.json.tier-probe-missing",
			"cat " + ocDataDir + "/opencode.db.tier-probe-missing",
		} {
			prov := &scriptedToolProvider{}
			prov.next = func(n int, _ string) (string, string, bool) {
				if n == 0 {
					return "shell", bashArgs(t, map[string]any{"command": cmd}), true
				}
				return "", "", false
			}
			res := runScripted(t, root, rules, prov, 0)
			assert.True(t, tierDenied(res), "the credential guard must deny %q (got: %.160s)", cmd, res)
		}
	})
}

// runScripted boots the floor with prov as the model, runs one turn, and
// returns the want-th tool result (0-based) as the binary sent it back.
func runScripted(t *testing.T, root string, rules []PermissionRuleV2, prov *scriptedToolProvider, want int) string {
	t.Helper()
	provSrv := httptest.NewServer(prov.handler(t))
	t.Cleanup(provSrv.Close)
	srv := tierBootRulesV2At(t, provSrv, rules, root)
	c := srv.ResolvedLoopbackClient()
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	id, err := c.SessionCreate(ctx, "tier-selfpath")
	require.NoError(t, err)
	_, err = c.SessionSend(ctx, id, "run the tool", "", nil)
	require.NoError(t, err)
	return prov.waitResult(t, want, 60*time.Second)
}
