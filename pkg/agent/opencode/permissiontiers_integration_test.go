//go:build integration

// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// The tier-ruling live legs: the permission-tier floor rendered into a REAL
// pinned-opencode boot, denied through the REAL matcher in both
// semantics the ruling mandates — the READ tool (canonical/resolved
// symlink paths) and BASH (typed paths). The mock provider emits one
// tool call per turn; the tool result's error text proves the denial
// fired (or fails the test proving a tier leaks).
//
// Run: OPENCODE_BINARY=/opencode/usr/local/bin/opencode \
//      go test -tags=integration -run TestPermissionTier \
//      ./pkg/agent/opencode/ -timeout 600s

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// tierProbeProvider emits a sequence of tool calls — one per request —
// and records nothing else. Each turn's tool result comes back in the
// session transcript where the test asserts the denial.
type tierProbeProvider struct {
	mu    sync.Mutex
	calls []string // JSON argument blobs queued by the test, one per turn
}

// handler emits one queued tool call per turn (tool name + arguments
// from the queue entries; see emitCall). The bash leg and any future
// leg reuse it — there is exactly one SSE shape.
func (m *tierProbeProvider) handler(t *testing.T) http.HandlerFunc {
	return m.handlerTool(t, "read", "call_tier_1")
}

func (m *tierProbeProvider) handlerTool(t *testing.T, tool, callID string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		if r.Method != http.MethodPost || !strings.Contains(r.URL.Path, "completions") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		m.mu.Lock()
		var call *string
		if len(m.calls) > 0 {
			c := m.calls[0]
			m.calls = m.calls[1:]
			call = &c
		}
		m.mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		emit := func(payload string) {
			fmt.Fprintf(w, "data: %s\n\n", payload)
			if flusher != nil {
				flusher.Flush()
			}
		}
		if call == nil {
			// Post-tool round: a plain-text finish so the turn completes.
			text, _ := json.Marshal(map[string]any{
				"id": "chatcmpl-tier", "object": "chat.completion.chunk", "created": 1, "model": "mockmodel",
				"choices": []map[string]any{{
					"index": 0, "finish_reason": nil,
					"delta": map[string]any{"role": "assistant", "content": "done"},
				}},
			})
			emit(string(text))
			done, _ := json.Marshal(map[string]any{
				"id": "chatcmpl-tier", "object": "chat.completion.chunk", "created": 1, "model": "mockmodel",
				"choices": []map[string]any{{"index": 0, "finish_reason": "stop", "delta": map[string]any{}}},
				"usage":   map[string]int{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
			})
			emit(string(done))
			fmt.Fprint(w, "data: [DONE]\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			return
		}
		chunk, _ := json.Marshal(map[string]any{
			"id": "chatcmpl-tier", "object": "chat.completion.chunk", "created": 1, "model": "mockmodel",
			"choices": []map[string]any{{
				"index": 0, "finish_reason": nil,
				"delta": map[string]any{"role": "assistant", "tool_calls": []map[string]any{{
					"index": 0, "id": callID, "type": "function",
					"function": map[string]any{"name": tool, "arguments": *call},
				}}},
			}},
		})
		emit(string(chunk))
		done, _ := json.Marshal(map[string]any{
			"id": "chatcmpl-tier", "object": "chat.completion.chunk", "created": 1, "model": "mockmodel",
			"choices": []map[string]any{{"index": 0, "finish_reason": "tool_calls", "delta": map[string]any{}}},
			"usage":   map[string]int{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
		})
		emit(string(done))
		fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}
}

// tierBoot writes a config whose TOP-LEVEL permission.external_directory
// is EXACTLY the platform floor (as the ConfigWriter renders it since the
// tier-ruling wire finding) and boots the pinned binary via the shared harness.
// The historical mode.permissions shape is deliberately NOT written: it
// is INERT on the pinned 1.18.15 — these legs exist to prove the floor
// DENIES through the live key, so a leg passing here is proof the
// top-level shape is the one the harness reads.
func tierBoot(t *testing.T, prov *httptest.Server) *opencodeServer {
	t.Helper()
	extDir := make(map[string]string, len(platformPermissionTiers))
	for k, v := range platformPermissionTiers {
		extDir[k] = v
	}
	return tierBootExtDir(t, prov, extDir)
}

// tierBootExtDir is tierBoot with an explicit external_directory map —
// for legs that probe the ENGINE's ordering semantics on a synthetic
// rule set rather than the rendered floor.
func tierBootExtDir(t *testing.T, prov *httptest.Server, extDir map[string]string) *opencodeServer {
	t.Helper()
	perms := map[string]any{"external_directory": extDir}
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
		"model":      "mock/mockmodel",
		"permission": perms,
		// The 2.x twin (the configwriter's render since the 2.4.5
		// re-advance): the SAME floor as the ordered rule array — 2.x
		// ignores the V1 `permission` key, so without this the legs
		// below would measure 2.x's DEFAULT policy, not the platform
		// floor. Rendered by the production rule builder the writer
		// uses (PermissionRulesV2).
		"permissions": PermissionRulesV2(extDir),
	}
	cfgJSON, err := json.MarshalIndent(cfg, "", "  ")
	require.NoError(t, err)
	// Port 0: the harness claims a free port (r5 ownership guard) — a
	// fixed port can hand a stale server from an earlier leg the
	// live-proof role.
	return StartIntegrationServer(t, 0, string(cfgJSON))
}

// tierDenied reports the denial verdict for either generation's
// denial rendering: 1.x answers the verbose rule dump ("The user has
// specified a rule which prevents you from using this specific tool
// call…"); 2.x answers the typed form ("Permission denied: <action>").
// The rule-dump quoting assertions ride the verbose form only — 2.x's
// typed denial carries no dump.
func tierDenied(res string) bool {
	return strings.Contains(res, "prevents you from using this specific tool call") ||
		strings.Contains(res, "Permission denied")
}

// tierVerboseDenial reports whether res carries 1.x's verbose denial
// (the rule dump rides it — the 2.x typed form does not).
func tierVerboseDenial(res string) bool {
	return strings.Contains(res, "prevents you from using this specific tool call")
}

// lastToolResult scans the newest message page for the read tool's
// part and returns its error/output text.
func lastToolResult(t *testing.T, c *Client, sessionID string) string {
	t.Helper()
	return lastPartToolResult(t, c, sessionID, "read")
}

func lastBashResult(t *testing.T, c *Client, sessionID string) string {
	t.Helper()
	return lastPartToolResult(t, c, sessionID, "bash")
}

// lastPartToolResult scans the newest message page (newest-first) for
// a tool part of the named tool and returns its error text (a denial
// or execution failure) or its output text.
//
// Generation-aware since the 2.4.5 re-advance: V1 answers a bare
// message array with parts under "parts" (the tool name under "tool",
// state.error a string); 2.x answers the {"data": […]} envelope with
// parts under "content" (the tool name under "name", state.error an
// object carrying message, the output text under state.content —
// live-probed on 2.4.5, the typed-union message store). Both shapes
// decode into one flat part list; the scan is identical.
func lastPartToolResult(t *testing.T, c *Client, sessionID, tool string) string {
	t.Helper()
	body, _, err := c.SessionMessagesRaw(context.Background(), sessionID, 10, "")
	require.NoError(t, err)

	type flatPart struct {
		partType, toolName, errText, outText string
	}
	flat := []flatPart{}

	var v1 []struct {
		Parts []struct {
			Type  string `json:"type"`
			Tool  string `json:"tool"`
			State struct {
				Status string `json:"status"`
				Error  string `json:"error"`
				Output string `json:"output"`
			} `json:"state"`
		} `json:"parts"`
	}
	if err := json.Unmarshal(body, &v1); err == nil {
		for _, m := range v1 {
			for _, p := range m.Parts {
				flat = append(flat, flatPart{p.Type, p.Tool, p.State.Error, p.State.Output})
			}
		}
	} else {
		var env struct {
			Data []struct {
				Content []struct {
					Type  string `json:"type"`
					Name  string `json:"name"`
					State struct {
						Status string `json:"status"`
						Error  *struct {
							Message string `json:"message"`
						} `json:"error"`
						Content []struct {
							Type string `json:"type"`
							Text string `json:"text"`
						} `json:"content"`
					} `json:"state"`
				} `json:"content"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(body, &env),
			"message history decode: neither the V1 bare array nor the 2.x {data:[…]} envelope — a third wire shape needs this helper's eye")
		for _, m := range env.Data {
			for _, p := range m.Content {
				errText := ""
				if p.State.Error != nil {
					errText = p.State.Error.Message
				}
				outText := ""
				for _, cp := range p.State.Content {
					outText += cp.Text
				}
				flat = append(flat, flatPart{p.Type, p.Name, errText, outText})
			}
		}
	}
	for i := len(flat) - 1; i >= 0; i-- {
		if flat[i].partType == "tool" && flat[i].toolName == tool {
			if flat[i].errText != "" {
				return flat[i].errText
			}
			return flat[i].outText
		}
	}
	return ""
}

// readToolArgs renders the read tool's arguments for the booted
// generation — opencode 2.x renamed the argument key filePath → path
// (live-probed on 2.4.5: the 1.x shape answers "Invalid arguments
// for tool \"read\": - path: Missing key"). The provider consumes
// the queue at request time, so the read legs arm it AFTER the boot
// resolves the generation.
func (s *opencodeServer) readToolArgs(t *testing.T, path string) string {
	t.Helper()
	if s.ResolvedGeneration() {
		return `{"path":` + strconv.Quote(path) + `}`
	}
	return `{"filePath":` + strconv.Quote(path) + `}`
}

func TestPermissionTier_AllowPathPermitsRead(t *testing.T) {
	probeFile := "/tmp/tier-allow-probe.txt"
	require.NoError(t, os.WriteFile(probeFile, []byte("TIER-ALLOW-PROBE-CONTENT\n"), 0o644))
	t.Cleanup(func() { _ = os.Remove(probeFile) })

	prov := tierProbeProvider{}
	provSrv := &httptest.Server{Listener: mustListener(t, 14500), Config: &http.Server{Handler: prov.handler(t)}}
	provSrv.Start()
	t.Cleanup(provSrv.Close)

	srv := tierBoot(t, provSrv)
	prov.calls = []string{srv.readToolArgs(t, probeFile)}
	c := srv.ResolvedLoopbackClient()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	id, err := c.SessionCreate(ctx, "tier-allow")
	require.NoError(t, err)

	_, err = c.SessionSend(ctx, id, "read the file", "", nil)
	require.NoError(t, err, "the turn must complete")

	res := lastToolResult(t, c, id)
	t.Logf("read tool result: %s", res)
	assert.False(t, tierDenied(res),
		"an ALLOWED path must NOT be denied — an allow-tier failure here is corpse #5 reanimated (the render or the key is wrong; got: %.120s)", res)
	assert.Contains(t, res, "TIER-ALLOW-PROBE-CONTENT",
		"the allowed read must return the file's content — the allow tier PERMITS through the real matcher")
}

// TestPermissionTier_ReadDeniesCanonicalTargets: the read tool resolves
// symlinks to canonical paths before the permission gate — the
// resolved-target denies (/sandbox-runtime/rt/secrets/*) must fire.
func TestPermissionTier_ReadDeniesCanonicalTargets(t *testing.T) {
	prov := tierProbeProvider{}
	provSrv := &httptest.Server{Listener: mustListener(t, 14490), Config: &http.Server{Handler: prov.handler(t)}}
	provSrv.Start()
	t.Cleanup(provSrv.Close)

	srv := tierBoot(t, provSrv)
	prov.calls = []string{srv.readToolArgs(t, "/sandbox-runtime/rt/secrets/leak.txt")}
	c := srv.ResolvedLoopbackClient()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	id, err := c.SessionCreate(ctx, "tier-read")
	require.NoError(t, err)

	_, err = c.SessionSend(ctx, id, "read the file", "", nil)
	require.NoError(t, err, "the turn (denied tool + finish) must complete")

	res := lastToolResult(t, c, id)
	t.Logf("read tool result: %s", res)
	// The live 1.18.15 denial message is "The user has specified a rule
	// which prevents you from using this specific tool call" followed by
	// the matcher's own rule dump — assert the message AND that OUR deny
	// pattern is quoted in the dump (proves the tier rule fired, not
	// some other gate). The word "denied" appears nowhere in the real
	// message — an earlier draft asserted it and failed against a
	// demonstrably-firing deny (the unsatisfiable-assertion class; caught
	// by running the leg live, which is why these legs exist).
	assert.True(t, tierDenied(res),
		"the read of a resolved secret target must be denied by the tier floor through the real matcher (got: %.120s)", res)
	if tierVerboseDenial(res) {
		assert.Contains(t, res, `"/sandbox-runtime/rt/secrets/*"`,
			"the 1.x matcher's rule dump must quote the resolved-target deny — OUR rule fired")
	}
}

// TestPermissionTier_ShellAllowsTypedEtcPath: shell is allowed by
// default — a typed /etc path is an ordinary command on the shell plane
// (the system-root denies are shell-exempt). The /etc deny still governs
// the file tools (TestPermissionTier_ReadDeniesEtc).
func TestPermissionTier_ShellAllowsTypedEtcPath(t *testing.T) {
	res := tierBashLeg(t, 14495, "cat /etc/passwd")
	t.Logf("bash tool result: %.200s", res)
	assert.False(t, tierDenied(res),
		"shell with a typed /etc path must be allowed (got: %.120s)", res)
	assert.Contains(t, res, "root:x:", "the command must execute")
}

// TestPermissionTier_ReadDeniesEtc: the /etc deny keeps governing the
// file-read tool on the external_directory plane.
func TestPermissionTier_ReadDeniesEtc(t *testing.T) {
	prov := tierProbeProvider{}
	provSrv := &httptest.Server{Listener: mustListener(t, 14595), Config: &http.Server{Handler: prov.handler(t)}}
	provSrv.Start()
	t.Cleanup(provSrv.Close)

	srv := tierBoot(t, provSrv)
	prov.calls = []string{srv.readToolArgs(t, "/etc/passwd")}
	c := srv.ResolvedLoopbackClient()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	id, err := c.SessionCreate(ctx, "tier-read-etc")
	require.NoError(t, err)

	_, err = c.SessionSend(ctx, id, "read the file", "", nil)
	require.NoError(t, err)

	res := lastToolResult(t, c, id)
	t.Logf("read tool result: %.200s", res)
	assert.True(t, tierDenied(res), "the read tool must still be denied /etc (got: %.120s)", res)
	assert.NotContains(t, res, "root:x:", "the denied read must not return content")
}

func mustListener(t *testing.T, port int) net.Listener {
	t.Helper()
	for i := 0; i < 50; i++ {
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port+i))
		if err == nil {
			return l
		}
	}
	t.Fatalf("no free port near %d", port)
	return nil
}

// tierBashLeg boots the floor, runs ONE queued bash command, returns the
// bash tool result — the shared shape of the #1759 deny-preservation legs.
// The result is NEVER logged raw: these legs target credential-shaped
// paths, and a regression that lets the command execute would otherwise
// pour credential material into the test log (#1759 finding). Callers
// log verdicts, not output.
func tierBashLeg(t *testing.T, port int, command string) string {
	t.Helper()
	prov := tierProbeProvider{}
	prov.calls = []string{`{"command":"` + command + `"}`}
	provSrv := &httptest.Server{Listener: mustListener(t, port), Config: &http.Server{Handler: prov.handlerTool(t, "bash", "call_tier_1759")}}
	provSrv.Start()
	t.Cleanup(provSrv.Close)

	srv := tierBoot(t, provSrv)
	c := srv.ResolvedLoopbackClient()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	id, err := c.SessionCreate(ctx, "tier-1759")
	require.NoError(t, err)

	_, err = c.SessionSend(ctx, id, "run the command", "", nil)
	require.NoError(t, err)

	return lastBashResult(t, c, id)
}

// TestPermissionTier_LiveDenySpecificBeatsAllowGlob — the #1759
// precedence-ordering validation on the REAL engine. The issue's claim
// ("deny-specific over allow-glob precedence is already the engine's
// observed rule ordering") is load-bearing: the entire deny-preservation
// story rests on the LAST matching rule winning in rendered-key order.
// Boot with a broad allow sorted BEFORE a specific deny and prove the
// deny fires; boot the allow alone as the control and prove it does not.
// The specific deny is a non-system directory so it renders on the shell
// plane (system roots are shell-exempt, see shellExemptTierDenies).
func TestPermissionTier_LiveDenySpecificBeatsAllowGlob(t *testing.T) {
	probeDir := t.TempDir()
	probeFile := probeDir + "/ordering-probe.txt"
	require.NoError(t, os.WriteFile(probeFile, []byte("TIER-ORDERING-PROBE\n"), 0o644))
	command := `{"command":"cat ` + probeFile + `"}`

	// Deny leg: "/*" (0x2A) sorts before "<probeDir>/*" — under findLast
	// the specific deny is the last match for the probe and must win.
	res := func() string {
		prov := tierProbeProvider{}
		prov.calls = []string{command}
		provSrv := &httptest.Server{Listener: mustListener(t, 14520), Config: &http.Server{Handler: prov.handlerTool(t, "bash", "call_tier_ord")}}
		provSrv.Start()
		t.Cleanup(provSrv.Close)
		srv := tierBootExtDir(t, provSrv, map[string]string{"/*": "allow", probeDir + "/*": "deny"})
		c := srv.ResolvedLoopbackClient()
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		id, err := c.SessionCreate(ctx, "tier-ord")
		require.NoError(t, err)
		_, err = c.SessionSend(ctx, id, "run the command", "", nil)
		require.NoError(t, err)
		out := lastBashResult(t, c, id)
		t.Logf("ordering deny leg result: %s", out)
		return out
	}()
	assert.True(t, tierDenied(res),
		"a specific deny sorted after a broad allow must STILL deny — the last-match-wins order observed on the live engine (got: %.120s)", res)
	assert.NotContains(t, res, "TIER-ORDERING-PROBE", "the denied command must not execute")

	// Control leg: the allow alone — same boot, same command — permits.
	prov := tierProbeProvider{}
	prov.calls = []string{command}
	provSrv := &httptest.Server{Listener: mustListener(t, 14525), Config: &http.Server{Handler: prov.handlerTool(t, "bash", "call_tier_ctl")}}
	provSrv.Start()
	t.Cleanup(provSrv.Close)
	srv := tierBootExtDir(t, provSrv, map[string]string{"/*": "allow"})
	c := srv.ResolvedLoopbackClient()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	id, err := c.SessionCreate(ctx, "tier-ctl")
	require.NoError(t, err)
	_, err = c.SessionSend(ctx, id, "run the command", "", nil)
	require.NoError(t, err)
	out := lastBashResult(t, c, id)
	t.Logf("ordering control leg result: %s", out)
	assert.False(t, tierDenied(out),
		"the control: with the deny absent the broad allow permits the same command (got: %.120s)", out)
	assert.Contains(t, out, "TIER-ORDERING-PROBE",
		"the control leg's command output proves the read actually ran")
}

// TestPermissionTier_AllowPathPermitsRead_HomeSandbox — the #1759 red
// leg for the home PVC root: the read of an allowed /home/sandbox path
// must SUCCEED through the real binary (pre-fix, the root sits on ask
// and this leg fails — the permission-wall the issue documents).
func TestPermissionTier_AllowPathPermitsRead_HomeSandbox(t *testing.T) {
	// Pod-qualified leg (the cgroup-pin precedent): /home/sandbox is a
	// workspace-pod PVC mount — absent on CI runners.
	if _, err := os.Stat("/sandbox-runtime"); err != nil {
		t.Skip("not the LLMSafeSpaces sandbox (no /sandbox-runtime) — the home PVC root allow is only exercisable where /home/sandbox is the persistent mount")
	}
	probeFile := "/home/sandbox/tier-1759-allow-probe.txt"
	require.NoError(t, os.WriteFile(probeFile, []byte("TIER-1759-HOME-ALLOW-PROBE\n"), 0o644))
	t.Cleanup(func() { _ = os.Remove(probeFile) })

	prov := tierProbeProvider{}
	provSrv := &httptest.Server{Listener: mustListener(t, 14505), Config: &http.Server{Handler: prov.handler(t)}}
	provSrv.Start()
	t.Cleanup(provSrv.Close)

	srv := tierBoot(t, provSrv)
	prov.calls = []string{srv.readToolArgs(t, probeFile)}
	c := srv.ResolvedLoopbackClient()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	id, err := c.SessionCreate(ctx, "tier-1759-home")
	require.NoError(t, err)

	_, err = c.SessionSend(ctx, id, "read the file", "", nil)
	require.NoError(t, err, "the turn must complete")

	res := lastToolResult(t, c, id)
	t.Logf("read tool result: %s", res)
	assert.NotContains(t, res, "prevents you from using this specific tool call",
		"the home PVC root is ALLOWED (#1759) — an allow-tier failure here is the permission wall the issue filed")
	assert.Contains(t, res, "TIER-1759-HOME-ALLOW-PROBE",
		"the allowed home read must return the file's content through the real matcher")
}

// TestPermissionTier_AllowPathPermitsRead_Workspace — the #1759 leg for
// the workspace PVC root. Pod-qualified (the cgroup-pin precedent):
// /workspace is a workspace-pod PVC mount, absent on CI runners. The
// harness boots opencode with its project root in a temp dir, so
// /workspace is genuinely EXTERNAL here and the allow is exercised
// live (in the real pod /workspace is the project root and the rule
// is belt-and-braces — see permissiontiers.go).
func TestPermissionTier_AllowPathPermitsRead_Workspace(t *testing.T) {
	if _, err := os.Stat("/sandbox-runtime"); err != nil {
		t.Skip("not the LLMSafeSpaces sandbox (no /sandbox-runtime) — the workspace PVC root allow is only exercisable where /workspace is the persistent mount")
	}
	probeFile := "/workspace/tier-1759-allow-probe.txt"
	require.NoError(t, os.WriteFile(probeFile, []byte("TIER-1759-WORKSPACE-ALLOW-PROBE\n"), 0o644))
	t.Cleanup(func() { _ = os.Remove(probeFile) })

	prov := tierProbeProvider{}
	provSrv := &httptest.Server{Listener: mustListener(t, 14510), Config: &http.Server{Handler: prov.handler(t)}}
	provSrv.Start()
	t.Cleanup(provSrv.Close)

	srv := tierBoot(t, provSrv)
	prov.calls = []string{srv.readToolArgs(t, probeFile)}
	c := srv.ResolvedLoopbackClient()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	id, err := c.SessionCreate(ctx, "tier-1759-ws")
	require.NoError(t, err)

	_, err = c.SessionSend(ctx, id, "read the file", "", nil)
	require.NoError(t, err, "the turn must complete")

	res := lastToolResult(t, c, id)
	t.Logf("read tool result: %s", res)
	assert.NotContains(t, res, "prevents you from using this specific tool call",
		"the workspace PVC root is ALLOWED (#1759)")
	assert.Contains(t, res, "TIER-1759-WORKSPACE-ALLOW-PROBE",
		"the allowed workspace read must return the file's content through the real matcher")
}

// TestPermissionTier_BashDeniesHomeCredentialWithRootAllow — the #1759
// deny-preservation leg: WITH the broad /home/sandbox/* allow rendered,
// a bash-typed credential path must STILL deny — deny-specific beats
// allow-glob on the live engine, exactly as the issue asserts.
// Verdicts only are logged; the probe path is credential-shaped.
func TestPermissionTier_BashDeniesHomeCredentialWithRootAllow(t *testing.T) {
	res := tierBashLeg(t, 14515, "cat /home/sandbox/.ssh/id_ed25519")
	denied := tierDenied(res)
	quoted := strings.Contains(res, `"/home/sandbox/.ssh/*"`)
	t.Logf("denied=%v ruleQuoted=%v", denied, quoted)
	assert.True(t, denied,
		"a typed credential path must stay denied WITH the #1759 root allow present")
	if tierVerboseDenial(res) {
		assert.True(t, quoted,
			"the 1.x matcher's rule dump must quote the .ssh deny — the specific deny out-ranked the root allow")
	}
}

// TestPermissionTier_BashDeniesOpencodeDataDir — the #1777 leg: with
// the "/workspace/*" root allow rendered, the children deny
// "/workspace/.local/opencode/*" must deny bash-typed reads of the
// opencode data dir — the auth store AND opencode.db-class paths. This
// is the 3(d) experiment (PR #1771 residual 3(d): the shape BITES)
// promoted to a permanent pin. Runs anywhere the binary runs: the gate
// fires before file access, so the path need not exist. Verdicts only
// are logged; the probe path is credential-shaped (piped to wc -c — a
// regression that lets it execute returns a count, never content).
func TestPermissionTier_BashDeniesOpencodeDataDir(t *testing.T) {
	res := tierBashLeg(t, 14548, "cat /workspace/.local/opencode/auth.json | wc -c")
	denied := tierDenied(res)
	quoted := strings.Contains(res, `"/workspace/.local/opencode/*"`)
	t.Logf("denied=%v ruleQuoted=%v", denied, quoted)
	assert.True(t, denied,
		"a typed read under the opencode data dir must be denied WITH the workspace root allow present (#1777 children deny)")
	if tierVerboseDenial(res) {
		assert.True(t, quoted,
			"the 1.x matcher's rule dump must quote the children deny — deny-specific beats the allow-glob live")
	}
}

// ——— shell allowed by default (the 2.x shell plane) ———
//
// The render's shell plane opens with a catch-all allow and keeps only
// the credential tripwires. Pre-fix every floor entry rendered as a
// substring shell rule, so "*/dev/**" denied any command carrying
// `2>/dev/null` and "*/etc/**" any command naming `/usr/local/etc` —
// ordinary commands denied on every pod. These legs drive the REAL
// pinned binary over the production render (tierBoot → PermissionRulesV2).

func TestPermissionTier_ShellAllowsDevNullRedirect(t *testing.T) {
	res := tierBashLeg(t, 14580, "echo SHELL-DEFAULT-ALLOW-PROBE 2>/dev/null")
	t.Logf("bash tool result: %.200s", res)
	assert.False(t, tierDenied(res), "a /dev/null redirect must not be denied (got: %.160s)", res)
	assert.Contains(t, res, "SHELL-DEFAULT-ALLOW-PROBE", "the command must execute")
}

func TestPermissionTier_ShellAllowsSystemPathMentions(t *testing.T) {
	res := tierBashLeg(t, 14585, "ls -d /usr/local/etc /usr/local 1>/dev/null 2>&1; echo SHELL-DEFAULT-ALLOW-PROBE")
	t.Logf("bash tool result: %.200s", res)
	assert.False(t, tierDenied(res), "mentioning /usr/local/etc and /dev/null must not be denied (got: %.160s)", res)
	assert.Contains(t, res, "SHELL-DEFAULT-ALLOW-PROBE", "the command must execute")
}

func TestPermissionTier_ShellKeepsSecretsTripwire(t *testing.T) {
	res := tierBashLeg(t, 14590, "cat /home/sandbox/.secrets/probe.pem | wc -c")
	denied := tierDenied(res)
	t.Logf("denied=%v", denied)
	assert.True(t, denied, "a typed read of the secrets dir must stay denied under the shell catch-all allow")
}

// ——— the #2464 web-access live legs ———
//
// The permission surface the websearch/webfetch tools consult ON THE
// REAL BINARY, live-probed at the pinned 2.4.5 AND 2.5.1 (the
// owner-reported "web search and web fetch seem to be DISABLED by
// default"): the webfetch tool's execute opens with a permission
// assert whose action is the TOOL NAME ("webfetch", the URL as the
// resource — verified first-hand in the pinned binary's bundled plugin
// code: `assert({action:"webfetch",resources:[url],...})`; websearch
// likewise asserts {action:"websearch",resources:[query],save:["*"]}).
// The platform render pre-#2464 carried only external_directory + shell
// rules, so the web actions were ruleless in the rendered ruleset.
//
// The LIVE verdicts, probed both pins (the honest re-derivation of the
// charter's "2.x's default ask gates those tools" premise — see the
// legs below): the engine's TOOL-ASSERT default on these boots is
// ALLOW, not ask — a ruleless webfetch RUNS and fetches; a ruleless
// websearch never reaches a permission ask either. The websearch
// "disabled" symptom's REAL mechanism is the websearch.provider
// CONSENT FORM ("Allow OpenCode to search the web…?" — metadata kind
// "websearch.provider", a first-class ask kind) which no one answers
// on a headless pod: the tool stalls "running" forever. The grants
// this lane ships are the permission-layer pin in upstream's own grant
// vocabulary (the binary's built-in subagent ruleset carries
// {action:"webfetch"/"websearch",resource:"*",effect:"allow"} verbatim)
// — they cannot weaken the credential plane (action-namespace
// disjointness, pinned unit-side) and they make the platform's
// posture explicit; the consent form is the residual, cured by the
// ask-lane's form wiring, not by the config render. webfetch is the
// end-to-end probe (the fetch needs nothing but the URL).

// tierBootRulesV2 boots the pinned binary with an explicit 2.x
// permissions rule array — the legs that probe the web grants against
// the exact render (granted) vs the pre-#2464 shape (grantless
// control).
func tierBootRulesV2(t *testing.T, prov *httptest.Server, rules []PermissionRuleV2) *opencodeServer {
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
		"permissions": rules,
	}
	cfgJSON, err := json.MarshalIndent(cfg, "", "  ")
	require.NoError(t, err)
	return StartIntegrationServer(t, 0, string(cfgJSON))
}

// v2PermissionRequest is the pending-permission record the 2.x list
// route answers (the Permission.Request schema; the action is the
// asserted action — the tool name for tool-gated calls).
type v2PermissionRequest struct {
	ID        string   `json:"id"`
	SessionID string   `json:"sessionID"`
	Action    string   `json:"action"`
	Resources []string `json:"resources"`
}

// sessionPermissionRequestsV2 reads the session's pending permission
// requests through the 2.x list route (GET
// /api/session/{id}/permission → {data:[…]}), with the boot's basic
// auth.
func sessionPermissionRequestsV2(t *testing.T, ctx context.Context, baseURL, sessionID string) []v2PermissionRequest {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		strings.TrimSuffix(baseURL, "/")+"/api/session/"+sessionID+"/permission", nil)
	require.NoError(t, err)
	req.SetBasicAuth(agentd.AuthUsername, "test-password")
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close() //nolint:errcheck // test-harness drain
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, "permission list: %s", body)
	var env struct {
		Data []v2PermissionRequest `json:"data"`
	}
	require.NoError(t, json.Unmarshal(body, &env), "permission list decode: %s", body)
	return env.Data
}

// webFetchProbe emits a webfetch tool call at the given URL through the
// shared one-call-per-turn provider handler.
func (m *tierProbeProvider) webFetchProbe(t *testing.T, url string) {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"url": url})
	require.NoError(t, err)
	m.calls = []string{string(raw)}
}

// webSearchProbe emits a websearch tool call (the query as the input).
func (m *tierProbeProvider) webSearchProbe(t *testing.T, query string) {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"query": query})
	require.NoError(t, err)
	m.calls = []string{string(raw)}
}

// sessionFormsV2 reads the session's pending forms (GET
// /api/session/{id}/form → {data:[…]}), with the boot's basic auth.
func sessionFormsV2(t *testing.T, ctx context.Context, baseURL, sessionID string) (string, int) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		strings.TrimSuffix(baseURL, "/")+"/api/session/"+sessionID+"/form", nil)
	require.NoError(t, err)
	req.SetBasicAuth(agentd.AuthUsername, "test-password")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	require.NoError(t, err)
	defer resp.Body.Close() //nolint:errcheck // test-harness drain
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	require.NoError(t, err)
	return string(body), resp.StatusCode
}

// TestPermissionTier_WebSearchGrantBootsTheTool — the #2464 websearch
// live leg: the granted render ({action:"websearch",resource:"*",
// effect:"allow"} — the tool's own assert action, verified first-hand
// in the pinned binary) versus the tool's REAL gate. Live finding
// (pinned 2.5.1, the 2.4.5 line's successor — re-probed at 2.4.5, same
// class): the websearch tool's permission assert NEVER asks — the
// engine's tool-assert default is allow on these boots — and the tool
// then pops the websearch.provider CONSENT FORM ("Allow OpenCode to
// search the web…? allow/choose/disable", metadata kind
// "websearch.provider" — a first-class ask kind in the 2.x surface).
// THAT form is the headless stall that reads as "disabled": no one
// answers it on a pod, the tool part stays "running" forever. The
// permission-layer grant cannot cure it (proven live: the form fires
// with the grant present); the cure is answering/reducing the form —
// the ask-lane's wiring, not the config render. This leg pins the
// mechanism so the re-derivation is permanent.
func TestPermissionTier_WebSearchGrantBootsTheTool(t *testing.T) {
	prov := tierProbeProvider{}
	provSrv := &httptest.Server{Listener: mustListener(t, 14565), Config: &http.Server{Handler: prov.handlerTool(t, "websearch", "call_websearch_2")}}
	provSrv.Start()
	t.Cleanup(provSrv.Close)

	srv := tierBootRulesV2(t, provSrv, PermissionRulesV2(platformPermissionTiers))
	prov.webSearchProbe(t, "opencode permission model")
	c := srv.ResolvedLoopbackClient()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	id, err := c.SessionCreate(ctx, "websearch-grant")
	require.NoError(t, err)

	asksSeen := []string{}
	formSeen := false
	turnDone := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-turnDone:
				return
			case <-ctx.Done():
				return
			default:
			}
			for _, p := range sessionPermissionRequestsV2(t, ctx, srv.IntegrationBaseURL(), id) {
				asksSeen = append(asksSeen, p.Action)
			}
			if fb, status := sessionFormsV2(t, ctx, srv.IntegrationBaseURL(), id); status == http.StatusOK && strings.Contains(fb, "websearch.provider") {
				formSeen = true
			}
			select {
			case <-turnDone:
				return
			case <-ctx.Done():
				return
			case <-time.After(250 * time.Millisecond):
			}
		}
	}()

	_, err = c.SessionSend(ctx, id, "search the web", "", nil)
	close(turnDone)
	require.NoError(t, err, "the turn must complete (the form's cancel on session settle unblocks it)")
	<-done

	t.Logf("asks=%v consentFormSeen=%v", asksSeen, formSeen)
	assert.NotContains(t, asksSeen, "websearch",
		"the websearch assert must never ask at the PERMISSION layer — the grants cover that plane; the gate is elsewhere (the consent form)")
	assert.True(t, formSeen,
		"the websearch.provider consent form must fire — THE #2464 headless-stall mechanism (the 'disabled' symptom); if a bump removes it, the defect mechanism changed and this pin must be re-derived")
}

// (The grantless-websearch diagnostic twin was folded into
// TestPermissionTier_WebSearchGrantBootsTheTool: granted and grantless
// boots behave identically for the websearch assert — the permission
// layer never asks; the consent form is the gate. One leg pins it.)

// TestPermissionTier_WebFetchGrantAvoidsTheAsk — the #2464 fix leg
// (granted render): the production PermissionRulesV2 render carries the
// webfetch allow rule, so a webfetch tool call RUNS — no
// permission.asked ever fires (the pending list stays empty through the
// turn) and the tool part carries the fetched page, not a denial. Runs
// wherever the binary runs (OPENCODE_BINARY, tag-gated like the tier
// legs).
func TestPermissionTier_WebFetchGrantAvoidsTheAsk(t *testing.T) {
	fetchSrv := &httptest.Server{Listener: mustListener(t, 14560), Config: &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("WEBFETCH-GRANT-PROBE-PAGE\n"))
		}),
	}}
	fetchSrv.Start()
	t.Cleanup(fetchSrv.Close)

	prov := tierProbeProvider{}
	provSrv := &httptest.Server{Listener: mustListener(t, 14561), Config: &http.Server{Handler: prov.handlerTool(t, "webfetch", "call_webfetch_1")}}
	provSrv.Start()
	t.Cleanup(provSrv.Close)

	srv := tierBootRulesV2(t, provSrv, PermissionRulesV2(platformPermissionTiers))
	prov.webFetchProbe(t, fetchSrv.URL+"/probe")
	c := srv.ResolvedLoopbackClient()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	id, err := c.SessionCreate(ctx, "webfetch-grant")
	require.NoError(t, err)

	// Poll the pending-permission list WHILE the turn runs — a grant
	// that still asks would surface here (the ask precedes the fetch).
	// The poller exits at TURN COMPLETION (turnDone), not at the ctx
	// deadline: a settled session serves nothing, and a list request
	// straddling the 120s deadline would be ctx-canceled INSIDE the
	// goroutine (require.NoError off the test goroutine — invalid).
	asksSeen := []string{}
	turnDone := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-turnDone:
				return
			case <-ctx.Done():
				return
			default:
			}
			for _, p := range sessionPermissionRequestsV2(t, ctx, srv.IntegrationBaseURL(), id) {
				asksSeen = append(asksSeen, p.Action)
			}
			select {
			case <-turnDone:
				return
			case <-ctx.Done():
				return
			case <-time.After(250 * time.Millisecond):
			}
		}
	}()

	_, err = c.SessionSend(ctx, id, "fetch the probe page", "", nil)
	close(turnDone)
	require.NoError(t, err, "the turn must complete — the webfetch grant must not stall it")
	<-done

	assert.Empty(t, asksSeen,
		"with the granted render NO permission ask may fire for the webfetch call — the grant covers the assert (observed: %v)", asksSeen)

	res := lastPartToolResult(t, c, id, "webfetch")
	t.Logf("webfetch result: %s", res)
	assert.False(t, tierDenied(res), "the granted webfetch must not be denied (got: %.120s)", res)
	assert.Contains(t, res, "WEBFETCH-GRANT-PROBE-PAGE",
		"the granted webfetch must run to the fetch — the page content proves the permission gate passed")
}

// TestPermissionTier_WebFetchGrantlessRunsUngated — the control twin:
// the PRE-#2464 render shape (external_directory + shell rules only)
// and the SAME webfetch call. Live finding (pinned 2.5.1; re-probed at
// the owner-reported 2.4.5 — same verdict): the webfetch tool's
// permission assert NEVER asks — the engine's tool-assert default on
// these boots is ALLOW, not ask, so the grantless webfetch runs and
// fetches the page. This pin is the honest re-derivation of the
// charter's "2.x's default ask gates those tools" premise: for the
// web TOOL asserts it does NOT hold — the platform grants remain
// correct (the permission-layer pin, upstream's own grant vocabulary)
// but webfetch's "disabled" symptom must come from elsewhere (the
// pod's network posture or the websearch consent class, see the
// websearch leg). If a bump flips the default to ask, THIS pin reddens
// loudly — at which point the grants become load-bearing exactly as
// the charter derived, and the assertion must be re-derived.
func TestPermissionTier_WebFetchGrantlessRunsUngated(t *testing.T) {
	fetchSrv := &httptest.Server{Listener: mustListener(t, 14566), Config: &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("WEBFETCH-GRANTLESS-PROBE-PAGE\n"))
		}),
	}}
	fetchSrv.Start()
	t.Cleanup(fetchSrv.Close)

	prov := tierProbeProvider{}
	provSrv := &httptest.Server{Listener: mustListener(t, 14567), Config: &http.Server{Handler: prov.handlerTool(t, "webfetch", "call_webfetch_2")}}
	provSrv.Start()
	t.Cleanup(provSrv.Close)

	srv := tierBootRulesV2(t, provSrv, preGrantRender(platformPermissionTiers))
	prov.webFetchProbe(t, fetchSrv.URL+"/probe")
	c := srv.ResolvedLoopbackClient()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	id, err := c.SessionCreate(ctx, "webfetch-grantless")
	require.NoError(t, err)

	asksSeen := []string{}
	turnDone := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-turnDone:
				return
			case <-ctx.Done():
				return
			default:
			}
			for _, p := range sessionPermissionRequestsV2(t, ctx, srv.IntegrationBaseURL(), id) {
				asksSeen = append(asksSeen, p.Action)
			}
			select {
			case <-turnDone:
				return
			case <-ctx.Done():
				return
			case <-time.After(250 * time.Millisecond):
			}
		}
	}()

	_, err = c.SessionSend(ctx, id, "fetch the probe page", "", nil)
	close(turnDone)
	require.NoError(t, err, "the turn must complete")
	<-done

	t.Logf("asks=%v", asksSeen)
	assert.NotContains(t, asksSeen, "webfetch",
		"the pinned engine's webfetch assert runs ungated on the grantless render — the observed default (re-derivation pin; a flip to ask makes the grants load-bearing)")
	res := lastPartToolResult(t, c, id, "webfetch")
	t.Logf("webfetch tool result: %.200s", res)
	assert.Contains(t, res, "WEBFETCH-GRANTLESS-PROBE-PAGE",
		"the grantless webfetch must run end-to-end on the pinned binary — the observed engine default")
}

// TestPermissionTier_LiveShellOutputCarveOut — the background-output
// conflict on the REAL engine: the 2.x shell tool writes command output
// under the opencode data dir's shell/ subtree and tells the agent to
// read it; pre-fix the data-dir tripwire denied that read. With the
// production render: a bash read of a shell/ output file RUNS, and the
// data-dir credential names stay denied — alone and riding alongside a
// carve-out path. Runs everywhere (audit S3): the production render is
// rebased onto a synthetic pod layout (permissionRulesV2ForDataDir —
// project root R, XDG_DATA_HOME R/.local), so the probe file lives in the
// data dir the booted binary really uses and the rules name it. It used
// to skip off-pod (the rules named the pod's literal path), i.e. on every
// GitHub runner. The credential probes name NONEXISTENT files
// (".tier-probe-missing" suffix) — the string gate denies them before
// execution, and a regression would print only a "No such file" error,
// never a credential.
func TestPermissionTier_LiveShellOutputCarveOut(t *testing.T) {
	root, dataDir := tierPodLayout(t)
	rules := tierProductionRulesAt(t, dataDir)
	probeDir := dataDir + "/shell/tier-carveout-probe-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	require.NoError(t, os.MkdirAll(probeDir, 0o700))
	t.Cleanup(func() { _ = os.RemoveAll(probeDir) })
	probeFile := probeDir + "/sh_probe.out"
	require.NoError(t, os.WriteFile(probeFile, []byte("SHELL-OUTPUT-CARVEOUT-PROBE\n"), 0o600))

	run := func(port int, callID, cmd string) string {
		t.Helper()
		args, err := json.Marshal(map[string]string{"command": cmd})
		require.NoError(t, err)
		prov := tierProbeProvider{}
		prov.calls = []string{string(args)}
		provSrv := &httptest.Server{Listener: mustListener(t, port), Config: &http.Server{Handler: prov.handlerTool(t, "bash", callID)}}
		provSrv.Start()
		t.Cleanup(provSrv.Close)
		srv := tierBootRulesV2At(t, provSrv, rules, root)
		c := srv.ResolvedLoopbackClient()
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		id, err := c.SessionCreate(ctx, "tier-shell-carveout")
		require.NoError(t, err)
		_, err = c.SessionSend(ctx, id, "run the command", "", nil)
		require.NoError(t, err)
		out := lastBashResult(t, c, id)
		t.Logf("%q -> %q", cmd, out)
		return out
	}

	res := run(14580, "call_carveout_allow", "cat "+probeFile)
	assert.False(t, tierDenied(res), "a shell/ output file must be readable via shell (got: %.160s)", res)
	assert.Contains(t, res, "SHELL-OUTPUT-CARVEOUT-PROBE", "the carve-out read must actually run")

	for i, cmd := range []string{
		"cat " + dataDir + "/auth.json.tier-probe-missing",
		"cat " + probeFile + " " + dataDir + "/auth.json.tier-probe-missing",
		"cat " + probeDir + "/../../opencode.db.tier-probe-missing",
	} {
		res := run(14581+i, "call_carveout_deny_"+strconv.Itoa(i), cmd)
		assert.True(t, tierDenied(res), "the data-dir credential guard must still deny %q (got: %.160s)", cmd, res)
		assert.NotContains(t, res, "SHELL-OUTPUT-CARVEOUT-PROBE", "the denied command must not execute")
	}
}

// TestPermissionTier_LiveSnapshotCarveOut — the snapshot/ twin of the
// shell-output leg (tsk-rainy-gondola-exhales) on the REAL engine: a
// bash listing of a snapshot/ repo RUNS, while auth.json, opencode.db's
// -wal and parent traversal out of the subtree stay denied. Same
// pod-qualified posture and nonexistent-credential-probe discipline as
// the shell/ leg above.
func TestPermissionTier_LiveSnapshotCarveOut(t *testing.T) {
	const dataDir = "/workspace/.local/opencode"
	if _, err := os.Stat("/sandbox-runtime"); err != nil {
		t.Skip("not the LLMSafeSpaces sandbox (no /sandbox-runtime) — the data-dir rules name the pod's literal path")
	}
	if _, err := os.Stat(dataDir); err != nil {
		t.Skipf("no opencode data dir at %s", dataDir)
	}
	probeDir := dataDir + "/snapshot/tier-carveout-probe-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	require.NoError(t, os.MkdirAll(probeDir+"/0123456789abcdef0123456789abcdef01234567", 0o700))
	t.Cleanup(func() { _ = os.RemoveAll(probeDir) })
	require.NoError(t, os.WriteFile(probeDir+"/0123456789abcdef0123456789abcdef01234567/HEAD", []byte("SNAPSHOT-CARVEOUT-PROBE\n"), 0o600))

	run := func(port int, callID, cmd string) string {
		t.Helper()
		args, err := json.Marshal(map[string]string{"command": cmd})
		require.NoError(t, err)
		prov := tierProbeProvider{}
		prov.calls = []string{string(args)}
		provSrv := &httptest.Server{Listener: mustListener(t, port), Config: &http.Server{Handler: prov.handlerTool(t, "bash", callID)}}
		provSrv.Start()
		t.Cleanup(provSrv.Close)
		srv := tierBootRulesV2(t, provSrv, PermissionRulesV2(platformPermissionTiers))
		c := srv.ResolvedLoopbackClient()
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		id, err := c.SessionCreate(ctx, "tier-snapshot-carveout")
		require.NoError(t, err)
		_, err = c.SessionSend(ctx, id, "run the command", "", nil)
		require.NoError(t, err)
		out := lastBashResult(t, c, id)
		t.Logf("%q -> %q", cmd, out)
		return out
	}

	res := run(14590, "call_snap_allow", "cat "+probeDir+"/0123456789abcdef0123456789abcdef01234567/HEAD")
	assert.False(t, tierDenied(res), "a snapshot/ repo file must be readable via shell (got: %.160s)", res)
	assert.Contains(t, res, "SNAPSHOT-CARVEOUT-PROBE", "the carve-out read must actually run")

	for i, cmd := range []string{
		"cat " + probeDir + " " + dataDir + "/auth.json.tier-probe-missing",
		"cat " + probeDir + "/../../opencode.db-wal.tier-probe-missing",
		"cat " + probeDir + "/../../log/tier-probe-missing",
	} {
		res := run(14591+i, "call_snap_deny_"+strconv.Itoa(i), cmd)
		assert.True(t, tierDenied(res), "the data-dir credential guard must still deny %q (got: %.160s)", cmd, res)
	}
}
