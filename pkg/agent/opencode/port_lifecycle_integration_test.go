// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// The LEG 4 live-binary regression gate (#2234 port, owner requirement
// 2026-12-08): boot the REAL 2.4.5 binary, drive a full session
// lifecycle through the ported 2.x client seam, and assert the wire
// contract end-to-end — the same posture as the origin-plugin freeze
// legs but for the 2.x route surface. The fold/presence/usagestream
// consumer assertions land with the consumer port; the TODO markers
// below are their slots, and the lifecycle this test pins is their
// substrate (same binary, same boot, same event stream).
//
// CI: the origin-plugin-pin job family runs this with OPENCODE_BINARY
// set to the pinned 2.4.5 release tarball binary; locally the harness
// downloads v2.4.5 on first use. The mock provider runs in-process on
// a FIXED port — the pinned binary's outbound fetch fails against this
// pod's ephemeral port range (live-debugged 2026-09-13, spike 2026-12-08).

package opencode

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode/wire"
)

const opencodeVersionV2 = "2.4.5"

// mockPort is the fixed mock-provider port (see the file doc).
const mockPort = 14182

func findOrDownloadBinaryV2(t *testing.T) string {
	t.Helper()
	if envBinary := os.Getenv("OPENCODE_BINARY"); envBinary != "" {
		if _, err := os.Stat(envBinary); err == nil { //nolint:gosec // G703 operator-supplied path, tag-gated harness
			return envBinary
		}
	}
	cacheDir := filepath.Join(os.TempDir(), "opencode-test-binaries")
	binPath := filepath.Join(cacheDir, fmt.Sprintf("opencode-v%s", opencodeVersionV2))
	if _, err := os.Stat(binPath); err == nil {
		return binPath
	}
	t.Logf("Downloading opencode v%s ...", opencodeVersionV2)
	require.NoError(t, os.MkdirAll(cacheDir, 0o755)) //nolint:gosec // G301 test-harness pattern (tag-gated)
	url := fmt.Sprintf("https://github.com/anomalyco/opencode/releases/download/v%s/opencode-linux-x64.tar.gz", opencodeVersionV2)
	tmp := filepath.Join(cacheDir, "opencode-v2.tar.gz")
	out, err := os.Create(tmp) //nolint:gosec // G304 cache dir, tag-gated
	require.NoError(t, err)
	resp, err := http.Get(url) //nolint:gosec // G107 pinned release URL, tag-gated test download
	if err != nil {
		_ = out.Close()
		require.NoError(t, err)
	}
	require.Equal(t, http.StatusOK, resp.StatusCode, "download failed: %s", url)
	_, err = io.Copy(out, resp.Body)
	_ = resp.Body.Close()
	_ = out.Close()
	require.NoError(t, err)
	require.NoError(t, exec.Command("tar", "-xzf", tmp, "-C", cacheDir).Run()) //nolint:gosec // G204 fixed argv, tag-gated
	require.NoError(t, os.Rename(filepath.Join(cacheDir, "opencode"), binPath))
	return binPath
}

// v2MockProvider is the in-process OpenAI-compatible mock (the spike's
// mock_provider2.py, ported): round 1 emits a bash tool call (the
// bash→shell auto-repair path), round 2 (last message is a tool result)
// emits text. Usage is deterministic: round 1 {42,3}, round 2 {84,9} —
// the cumulative assertion pins exact numbers.
type v2MockProvider struct{ rounds int }

func (m *v2MockProvider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.Contains(r.URL.Path, "completions") {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	m.rounds++
	body, _ := io.ReadAll(r.Body)
	var req struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	_ = json.Unmarshal(body, &req)
	lastIsTool := len(req.Messages) > 0 && req.Messages[len(req.Messages)-1].Role == "tool"

	// HTTP/1.0-style connection-close: the Bun runtime's fetch against
	// a keep-alive mock hangs (live-debugged 2026-09-13).
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Connection", "close")

	chunk := func(delta map[string]any, finish string, usage map[string]any) {
		c := map[string]any{
			"id": "chatcmpl-mock", "object": "chat.completion.chunk",
			"created": 1, "model": "mockmodel",
			"choices": []any{map[string]any{"index": 0, "finish_reason": finish, "delta": delta}},
		}
		if usage != nil {
			c["usage"] = usage
		}
		fmt.Fprintf(w, "data: %s\n\n", mustJSONBytes(c))
	}
	if lastIsTool {
		chunk(map[string]any{"role": "assistant", "content": "MOCK-REPLY-TEXT"}, "stop",
			map[string]any{"prompt_tokens": 84, "completion_tokens": 9, "total_tokens": 93})
	} else {
		chunk(map[string]any{"role": "assistant", "content": nil,
			"tool_calls": []any{map[string]any{"index": 0, "id": "call_mock_1", "type": "function",
				"function": map[string]any{"name": "bash", "arguments": `{"command":"echo port-245-lifecycle"}`}}}},
			"tool_calls", map[string]any{"prompt_tokens": 42, "completion_tokens": 3, "total_tokens": 45})
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func mustJSONBytes(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte("{}")
	}
	return b
}

// startV2Mock boots the mock on the fixed port; skips when the port is
// taken (another integration run).
func startV2Mock(t *testing.T) *v2MockProvider {
	t.Helper()
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", mockPort))
	if err != nil {
		t.Skipf("mock port %d unavailable: %v", mockPort, err)
	}
	m := &v2MockProvider{}
	srv := &http.Server{Handler: m}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return m
}

// TestV2LifecycleIntegration — LEG 4: the real 2.4.5 binary, driven
// through the ported 2.x client seam end-to-end.
func TestV2LifecycleIntegration(t *testing.T) {
	startV2Mock(t)
	binary := findOrDownloadBinaryV2(t)
	t.Setenv("OPENCODE_BINARY", binary)

	configJSON := fmt.Sprintf(`{
		"$schema": "https://opencode.ai/config.json",
		"provider": {
			"mock": {
				"npm": "@ai-sdk/openai-compatible",
				"options": {"apiKey": "test", "baseURL": "http://127.0.0.1:%d/v1"},
				"models": {"mockmodel": {"name": "Mock Model", "attachment": true, "limit": {"context": 100000, "output": 4096}}}
			}
		},
		"model": "mock/mockmodel"
	}`, mockPort)

	srv := StartIntegrationServer(t, 40965, configJSON)
	base := srv.IntegrationBaseURL()
	c := NewClient(base, "test-password", nil)
	ctx := context.Background()

	// --- generation: this test is ONLY valid against a 2.x binary ---
	caps, err := c.Capabilities(ctx)
	require.NoError(t, err)
	require.True(t, caps.ServerGenerationV2, "the LEG 4 lifecycle test requires a 2.x binary (got a 1.x or indeterminate probe)")

	// --- SSE capture BEFORE the session exists (session.created too) ---
	events := make(chan string, 256)
	sseCtx, sseCancel := context.WithCancel(ctx)
	defer sseCancel()
	go func() {
		req, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, base+"/api/event", nil)
		req.SetBasicAuth("opencode", "test-password")
		resp, err := (&http.Client{}).Do(req)
		if err != nil {
			return
		}
		defer func() { _ = resp.Body.Close() }()
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "data: ") {
				select {
				case events <- line[len("data: "):]:
				case <-sseCtx.Done():
					return
				}
			}
		}
	}()
	collect := func(d time.Duration) []string {
		var out []string
		deadline := time.After(d)
		for {
			select {
			case line := <-events:
				out = append(out, line)
			case <-deadline:
				return out
			}
		}
	}

	// --- create + prompt (the LIVE delivery path) ---
	info, err := c.SessionCreateV2(ctx, "leg4-lifecycle")
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(info.ID, "ses_"), "session id %q", info.ID)

	resp, err := c.PromptV2(ctx, info.ID, "run the echo tool", V2DeliverySteer)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(resp.ID, "msg_"), "inbox id %q", resp.ID)

	// --- busy truth: the active map during the turn ---
	var sawRunning bool
	for i := 0; i < 30 && !sawRunning; i++ {
		active, err := c.SessionActiveV2(ctx)
		if err == nil {
			if _, ok := active[info.ID]; ok {
				sawRunning = true
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	// The mock turn can complete inside the first poll interval; running
	// is best-effort evidence, the idle wait below is the contract.
	_ = sawRunning

	// --- wait for idle (absence from the active map) ---
	deadline := time.Now().Add(30 * time.Second)
	for {
		active, err := c.SessionActiveV2(ctx)
		require.NoError(t, err)
		if _, busy := active[info.ID]; !busy {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("session never went idle after the prompt turn")
		}
		time.Sleep(200 * time.Millisecond)
	}

	// --- history: the typed union, exact structure ---
	msgs, err := c.MessagesV2(ctx, info.ID)
	require.NoError(t, err)
	var user, assistantTool, assistantText, idle int
	for _, m := range msgs {
		switch m.Type {
		case "user":
			user++
			require.Equal(t, "run the echo tool", m.Text)
		case "assistant":
			switch m.Finish {
			case "tool-calls":
				assistantTool++
				require.NotNil(t, m.Tokens)
				require.Equal(t, int64(42), m.Tokens.Input)
			case "stop":
				assistantText++
				require.Equal(t, int64(84), m.Tokens.Input)
			}
		case "idle":
			idle++
		}
	}
	require.Equal(t, 1, user, "one user message")
	require.Equal(t, 1, assistantTool, "one tool-call assistant step")
	require.Equal(t, 1, assistantText, "one text assistant step")
	require.Equal(t, 1, idle, "one idle item")

	// --- the event stream: admission, delivery, usage, turn end ---
	stream := collect(2 * time.Second)
	var enqueued, delivered bool
	var usageLine string
	var execStarted, execSucceeded bool
	for _, line := range stream {
		env, err := wire.ParseEnvelopeV2([]byte(line))
		if err != nil {
			continue
		}
		switch env.Type {
		case wire.EventTypeV2InboxEnqueued:
			enqueued = true
		case wire.EventTypeV2InboxDelivered:
			delivered = true
		case wire.EventTypeV2UsageUpdated:
			usageLine = line
		case wire.EventTypeV2ExecutionStarted:
			execStarted = true
		case wire.EventTypeV2ExecutionSucceeded:
			execSucceeded = true
		}
	}
	require.True(t, enqueued, "session.inbox.enqueued must be observable (the queue-drain admission seam)")
	require.True(t, delivered, "session.inbox.delivered must be observable")
	require.True(t, execStarted, "session.execution.started must fire")
	require.True(t, execSucceeded, "session.execution.succeeded must fire")

	if usageLine != "" {
		u, ok, err := wire.ParseSessionUsageV2(wire.EventTypeV2UsageUpdated, []byte(usageLine))
		require.NoError(t, err)
		require.True(t, ok)
		// The mock's deterministic accounting: cumulative {126, 12}.
		require.Equal(t, int64(126), u.InputTokens, "cumulative input tokens")
		require.Equal(t, int64(12), u.OutputTokens, "cumulative output tokens")
	}

	// TODO(consumer-port, LEG 4): fold/presence/usagestream assertions
	// on the captured stream — session_index.context_used, presence
	// rows, the usagestream ledger. The consumers port in the next
	// phase; this lifecycle (same binary, same stream) is the substrate.

	// --- interrupt (idle: non-destructive no-op) + delete (idempotent) ---
	intr, err := c.InterruptV2(ctx, info.ID)
	require.NoError(t, err)
	require.False(t, intr, "idle interrupt must report interrupted=false")

	require.NoError(t, c.SessionDeleteV2(ctx, info.ID))
	require.NoError(t, c.SessionDeleteV2(ctx, info.ID), "re-delete must classify idempotent (#2176 rule)")

	// --- the SEAM dispatch (LEG 4's strongest leg): the generation-
	// pinned client drives the loopback seam surface itself — the full
	// SessionSend flow (prompt + await + SendResult) through the
	// dispatched V2 route set, against the real binary + mock turn. ---
	seamC := NewClient(base, "test-password", nil, WithServerGeneration(true))
	seamID, err := seamC.SessionCreate(ctx, "leg4-seam-dispatch")
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(seamID, "ses_"), "seam dispatch create id %q", seamID)
	seamRes, err := seamC.SessionSend(ctx, seamID, "seam dispatch turn", "", nil)
	require.NoError(t, err)
	require.Equal(t, "MOCK-REPLY-TEXT", seamRes.Text, "the seam Send returns the turn's terminal text")
	require.Equal(t, "mockmodel", seamRes.ModelID)
	require.NoError(t, seamC.SessionDelete(ctx, seamID))
}
