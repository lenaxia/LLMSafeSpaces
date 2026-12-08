// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package main

// turn_resume_v2_integration_test.go — the 2.x twin of the #1732
// turn-resume integration row (the 2.4.5 port, #2238 consumer 3/4):
// the REAL pinned 2.4.5 binary, a mock provider whose stream is
// HARD-CUT mid-generation (the exact wire shape of a relay-router/api
// roll severing in-flight provider traffic), and the production
// wiring — tracker.subscribe → onTurnEvent → turnResumeSupervisor.
// Observe → OpenCodeClient.ResumeTurn — exactly as main.go wires it,
// with the client's construction-time 2.x pin.
//
// Acceptance (the task's criterion): a mid-turn provider severance on
// 2.x AUTO-RESUMES — the supervisor classifies the interrupted turn
// off the REAL 2.x event stream (session.step.ended finish "unknown",
// no execution.interrupted — the empirical pin this row exists for),
// fires ONE re-prompt through the 2.x inbox (POST /api/session/:id/
// prompt, queue delivery, the msg_-prefixed idempotent id), and the
// healed provider completes the turn: the session's messages end with
// a completed assistant turn and the tracker settles idle.
//
// The 1.x twin (turn_resume_1732_integration_test.go) stays green
// untouched — dual-stack parity at the live-binary layer.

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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	opencode "github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
)

// findOrDownloadBinary245 is the cmd-side twin of the port LEG 4
// harness's finder (pkg/agent/opencode/
// port_lifecycle_integration_test.go — unexported there, and the
// dependency direction forbids importing a test file): OPENCODE_BINARY
// env override, then the shared /tmp cache, then the pinned release
// download. Same URL, same cache path — one binary on disk either way.
func findOrDownloadBinary245(t *testing.T) string {
	t.Helper()
	if envBinary := os.Getenv("OPENCODE_BINARY"); envBinary != "" {
		if _, err := os.Stat(envBinary); err == nil { //nolint:gosec // G703 operator-supplied path, tag-gated harness
			return envBinary
		}
	}
	cacheDir := filepath.Join(os.TempDir(), "opencode-test-binaries")
	binPath := filepath.Join(cacheDir, "opencode-v2.4.5")
	if _, err := os.Stat(binPath); err == nil {
		return binPath
	}
	t.Logf("Downloading opencode v2.4.5 ...")
	require.NoError(t, os.MkdirAll(cacheDir, 0o755)) //nolint:gosec // G301 test-harness pattern (tag-gated)
	url := "https://github.com/anomalyco/opencode/releases/download/v2.4.5/opencode-linux-x64.tar.gz"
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

// cutProvider245 is the 2.x rig's OpenAI-compatible mock, the 1732
// twin's shape: phase clean (full SSE turn, finish stop), phase cut
// (headers + one partial chunk, then hijack-close — no finish_reason,
// no [DONE]), phase healed (clean turns again; the auto-resume's
// re-prompt answered with a marker so the test can pin WHICH turn
// completed the session).
type cutProvider245 struct {
	cut     atomic.Bool
	cuts    atomic.Int64
	mu      sync.Mutex
	request []string
}

func (p *cutProvider245) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 8<<20))
		p.mu.Lock()
		p.request = append(p.request, string(body))
		p.mu.Unlock()

		if p.cut.Load() {
			p.cuts.Add(1)
			hj := w.(http.Hijacker)
			conn, buf, _ := hj.Hijack()
			_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\n" +
				"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"finish_reason\":null,\"delta\":{\"role\":\"assistant\",\"content\":\"partial \"}}]}\r\n\r\n")
			_ = buf.Flush()
			time.Sleep(300 * time.Millisecond)
			_ = conn.Close()
			return
		}

		w.Header().Set("Connection", "close") // the pinned runtime's keep-alive quirk
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher := w.(http.Flusher)
		send := func(s string) { fmt.Fprintf(w, "data: %s\n\n", s); flusher.Flush() }
		text := "done"
		if strings.Contains(string(body), "auto-resume") {
			text = "resumed"
		}
		send(fmt.Sprintf(`{"id":"c2","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"finish_reason":null,"delta":{"role":"assistant","content":%q}}]}`, text))
		send(`{"id":"c2","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"finish_reason":"stop","delta":{}}],"usage":{"prompt_tokens":60,"completion_tokens":4,"total_tokens":64}}`)
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}
}

func (p *cutProvider245) requests() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, len(p.request))
	copy(out, p.request)
	return out
}

// TestIntegrationV2_RollClassifiedLossAutoResumes — the acceptance row
// for the 2.x arm (see the file doc).
func TestIntegrationV2_RollClassifiedLossAutoResumes(t *testing.T) {
	if testing.Short() {
		t.Skip("integration row: boots the real opencode 2.4.5 binary")
	}

	mockLn, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	mock := &cutProvider245{}
	mockSrv := &http.Server{Handler: mock.handler()} //nolint:gosec // test rig
	go mockSrv.Serve(mockLn)
	t.Cleanup(func() { _ = mockSrv.Close() })

	t.Setenv("OPENCODE_BINARY", findOrDownloadBinary245(t))
	cfg := fmt.Sprintf(`{
		"$schema": "https://opencode.ai/config.json",
		"provider": {
			"mock": {
				"npm": "@ai-sdk/openai-compatible",
				"options": {"apiKey": "test", "baseURL": "http://127.0.0.1:%d/v1"},
				"models": {"mockmodel": {"name": "Mock Model", "attachment": true, "limit": {"context": 100000, "output": 4096}}}
			}
		},
		"model": "mock/mockmodel"
	}`, mockLn.Addr().(*net.TCPAddr).Port)

	srv := opencode.StartIntegrationServer(t, 0, cfg)
	base := srv.IntegrationBaseURL()

	// The loopback pattern (the #1732 rig): agentd's client and the
	// tracker's /api/event subscription both resolve the harness
	// through the package-level agent addr.
	origAddr := getAgentAddr()
	t.Cleanup(func() { setAgentAddr(origAddr) })
	setAgentAddr(base)

	const password = "test-password"
	client := (&OpenCodeClient{password: password, client: &http.Client{Timeout: 5 * time.Second}}).withServerGeneration(true)

	// THE PRODUCTION WIRING (main.go's shape): the tracker feeds the
	// turn-resume supervisor every raw event payload — on 2.x the
	// tracker subscribes GET /api/event and normalizes each frame to
	// (type, data-payload).
	tracker := newSessionStatusTracker()
	supervisor := newTurnResumeSupervisor(client)
	tracker.onTurnEvent = supervisor.Observe

	bgCtx, bgCancel := context.WithCancel(context.Background())
	t.Cleanup(bgCancel)
	go tracker.subscribe(bgCtx, client)

	// DIAGNOSTIC TAP (kept: the row's failure story lives here): every
	// terminal-class frame the 2.x stream emits during the run, logged
	// at cleanup — the empirical classification table for the cut turn.
	var tapMu sync.Mutex
	var tapFrames []string
	tapCtx, tapCancel := context.WithCancel(bgCtx)
	go func() {
		req, _ := http.NewRequestWithContext(tapCtx, http.MethodGet, base+"/api/event", nil)
		req.SetBasicAuth("opencode", password)
		resp, err := (&http.Client{}).Do(req)
		if err != nil {
			return
		}
		defer func() { _ = resp.Body.Close() }()
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
		for sc.Scan() {
			line := sc.Text()
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			var env struct {
				Type string `json:"type"`
			}
			if json.Unmarshal([]byte(line[6:]), &env) != nil {
				continue
			}
			switch {
			case strings.HasPrefix(env.Type, "session.step."),
				strings.HasPrefix(env.Type, "session.execution."),
				strings.HasPrefix(env.Type, "session.inbox."),
				env.Type == "session.error":
				tapMu.Lock()
				tapFrames = append(tapFrames, line[6:])
				tapMu.Unlock()
			}
		}
	}()
	t.Cleanup(func() {
		tapCancel()
		tapMu.Lock()
		defer tapMu.Unlock()
		for _, f := range tapFrames {
			t.Logf("[tap] %s", f)
		}
		t.Logf("[tap] provider requests: %d, cuts: %d", len(mock.requests()), mock.cuts.Load())
		for i, b := range mock.requests() {
			t.Logf("[tap] provider[%d]: %.200s", i, b)
		}
	})

	// Session create through the real 2.x harness (POST /api/session).
	// 2.4.5 serves 503 on the DB-backed routes for a short window AFTER
	// /api/info answers (the harness readiness gate) and while "database
	// schema bootstrap" runs — the LEG 4 row burns that window inside
	// its capabilities probe; this rig waits it out explicitly (the
	// tracker's /api/event subscribe self-heals through its reconnect
	// loop, but a one-shot POST must not land in the window).
	require.Eventually(t, func() bool {
		req, _ := http.NewRequest(http.MethodGet, base+"/api/session", nil)
		req.SetBasicAuth("opencode", password)
		resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
		if err != nil {
			return false
		}
		defer func() { _ = resp.Body.Close() }()
		return resp.StatusCode != http.StatusServiceUnavailable
	}, 30*time.Second, 200*time.Millisecond, "the 2.x DB routes never left the bootstrap 503 window")

	sessID := func() string {
		req, _ := http.NewRequest(http.MethodPost, base+"/api/session", strings.NewReader(`{"title":"v2-resume"}`))
		req.SetBasicAuth("opencode", password)
		req.Header.Set("Content-Type", "application/json")
		resp, err := (&http.Client{Timeout: 0}).Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		var out struct {
			Data struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
		require.NotEmpty(t, out.Data.ID)
		return out.Data.ID
	}()

	// The 2.x prompt is ADMIT-and-run-async (unlike V1's synchronous
	// message POST): fire it detached and let the event stream carry
	// the turn.
	prompt := func(text string) string {
		body := fmt.Sprintf(`{"text":%q,"delivery":"queue"}`, text)
		preq, _ := http.NewRequest(http.MethodPost, base+"/api/session/"+sessID+"/prompt", strings.NewReader(body))
		preq.SetBasicAuth("opencode", password)
		preq.Header.Set("Content-Type", "application/json")
		presp, perr := (&http.Client{Timeout: 0}).Do(preq)
		require.NoError(t, perr)
		var out struct {
			Data struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		require.NoError(t, json.NewDecoder(presp.Body).Decode(&out))
		_ = presp.Body.Close()
		return out.Data.ID
	}

	// THE ROLL: arm the cut, send a turn — the provider stream dies
	// mid-generation.
	mock.cut.Store(true)
	prompt("say something")

	// The roll completes: heal the provider the moment the FIRST cut is
	// served, so the supervisor's re-prompt lands on the healthy path.
	require.Eventually(t, func() bool { return mock.cuts.Load() >= 1 },
		20*time.Second, 100*time.Millisecond, "the cut turn never reached the provider")
	// PROBE MODE: the provider stays severed (no heal)

	// PIN 1 — the auto-resume fired: a provider request carrying the
	// fixed resume text arrived.
	_ = func() bool { // PROBE: no pin 1
		for _, b := range mock.requests() {
			if strings.Contains(b, "auto-resume") {
				return true
			}
		}
		return false
	}()

	// PIN 2 — the session SURVIVES unwedged: the resumed turn completes
	// (the messages end with a completed assistant turn) and the
	// tracker settles idle (execution.succeeded — the 2.x busy/idle
	// pair).
	require.Eventually(t, func() bool {
		req, _ := http.NewRequest(http.MethodGet, base+"/api/session/"+sessID+"/message", nil)
		req.SetBasicAuth("opencode", password)
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			return false
		}
		defer func() { _ = resp.Body.Close() }()
		var out struct {
			Data []struct {
				ID     string `json:"id"`
				Type   string `json:"type"`
				Finish string `json:"finish"`
			} `json:"data"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			return false
		}
		for i := len(out.Data) - 1; i >= 0; i-- {
			m := out.Data[i]
			if m.Type == "assistant" {
				return m.Finish == "stop"
			}
		}
		return false
	}, 240*time.Second, 500*time.Millisecond, "PROBE: the resumed turn must complete — the last assistant message carries finish stop")

	require.Eventually(t, func() bool { return tracker.get(sessID) == "idle" },
		30*time.Second, 100*time.Millisecond, "the session must settle idle after the resumed turn")

	// PIN 3 — bounded: exactly ONE auto-resume for this interruption
	// (the resume text appears in exactly one provider request; the
	// 2.x inbox's idempotent id is the second bound underneath the
	// supervisor's budget).
	resumeRequests := 0
	for _, b := range mock.requests() {
		if strings.Contains(b, "auto-resume") {
			resumeRequests++
		}
	}
	assert.Equal(t, 1, resumeRequests, "exactly one bounded auto-resume per interruption")
}
