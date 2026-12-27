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
// Acceptance — the EMPIRICALLY RESOLVED 2.x contract (the r1 review
// tap + the persistent-severance probe; the row originally assumed
// V1's finish-"unknown" shape — the real binary tells a different
// story, and the two rows below pin what the wire actually does):
//
//   - A mid-turn provider severance is classified BY THE BINARY as
//     session.step.failed with a provider-class error
//     (provider.invalid-output, "stream ended without finish_reason")
//     — NOT step.ended finish "unknown" — and opencode RETRIES the
//     step itself (internal exponential backoff: ~10 attempts over
//     ~85s, spike-probed).
//   - TRANSIENT cut (row 1): the binary's retry heals the turn
//     (finish "stop", execution.succeeded) and the supervisor fires
//     ZERO re-prompts — the non-interference guarantee (a re-prompt
//     alongside the retry would double-fire the turn). The #1732
//     guarantee (the severed turn is never silently dead) is delivered
//     by the BINARY's retry on 2.x.
//   - PERSISTENT cut (row 2 — the acceptance row for criterion 1):
//     the retries exhaust and the turn terminates
//     session.execution.failed {error} — the OUTCOME-TYPED infra loss
//     (the parity table's mapping of V1's assistant finish "unknown").
//     The supervisor fires ONE re-prompt through the 2.x inbox (POST
//     /api/session/:id/prompt, queue delivery, the msg_resume_-prefixed
//     idempotent id derived from the interrupted turn's last assistant
//     message), the healed provider completes the resumed turn, and
//     the tracker settles idle. Exactly one auto-resume (the budget +
//     the inbox idempotency underneath).
//
// The supervisor's step.ended finish-"unknown" arm remains for any
// provider shape that surfaces it (unit-pinned; unobserved on 2.4.5,
// where the finish-less stream fails the step instead).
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
//
// healOnResume is the persistent-severance row's mode: the cut stays
// armed through the whole internal retry storm, and the provider
// heals EXACTLY when the supervisor's re-prompt arrives (a request
// carrying the auto-resume audit text is served clean) — the roll
// ends the moment the platform's recovery fires, deterministically.
type cutProvider245 struct {
	cut          atomic.Bool
	healOnResume atomic.Bool
	cuts         atomic.Int64
	mu           sync.Mutex
	request      []string
}

func (p *cutProvider245) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 8<<20))
		p.mu.Lock()
		p.request = append(p.request, string(body))
		p.mu.Unlock()

		isResume := strings.Contains(string(body), "auto-resume")
		// QF1001 (De Morgan's): the cut fires unless the heal exception
		// holds — the explicit form reads as the rule it encodes.
		if p.cut.Load() && (!p.healOnResume.Load() || !isResume) {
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
		if isResume {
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

// autoResumeRequests counts the provider requests carrying the fixed
// resume audit text (the supervisor's re-prompt signature).
func (p *cutProvider245) autoResumeRequests() int {
	n := 0
	for _, b := range p.requests() {
		if strings.Contains(b, "auto-resume") {
			n++
		}
	}
	return n
}

// resumeRig245 is one row's full rig: the real 2.4.5 binary, the mock
// provider, the PRODUCTION supervisor wiring (tracker.subscribe →
// onTurnEvent → turnResumeSupervisor.Observe → OpenCodeClient.
// ResumeTurn with the construction-time 2.x pin — main.go's shape),
// the diagnostic tap, and the session/prompt helpers.
type resumeRig245 struct {
	base     string
	password string
	mock     *cutProvider245
	tracker  *sessionStatusTracker
	sessID   string
}

// startResumeRig245 boots the rig. healOnResume selects the persistent
// row's provider mode (see cutProvider245).
func startResumeRig245(t *testing.T, healOnResume bool) *resumeRig245 {
	t.Helper()
	mockLn, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	mock := &cutProvider245{}
	mock.healOnResume.Store(healOnResume)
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
	supervisor.credResolver = &fakeCredentialResolver{failUntil: 0} // always-ready fake (PR #2533 review round 1 finding)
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
		t.Logf("[tap] provider requests: %d, cuts: %d, auto-resumes: %d",
			len(mock.requests()), mock.cuts.Load(), mock.autoResumeRequests())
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

	return &resumeRig245{base: base, password: password, mock: mock, tracker: tracker, sessID: sessID}
}

// prompt posts one user prompt through the real 2.x inbox. The 2.x
// prompt is ADMIT-and-run-async (unlike V1's synchronous message
// POST): fire it detached and let the event stream carry the turn.
func (rg *resumeRig245) prompt(text string) string {
	body := fmt.Sprintf(`{"text":%q,"delivery":"queue"}`, text)
	preq, _ := http.NewRequest(http.MethodPost, rg.base+"/api/session/"+rg.sessID+"/prompt", strings.NewReader(body))
	preq.SetBasicAuth("opencode", rg.password)
	preq.Header.Set("Content-Type", "application/json")
	presp, perr := (&http.Client{Timeout: 0}).Do(preq)
	must(perr)
	var out struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	must(json.NewDecoder(presp.Body).Decode(&out))
	_ = presp.Body.Close()
	return out.Data.ID
}

// must is the rig's tiny fatal-error helper (test-scoped, keeps the
// prompt helper readable).
func must(err error) {
	if err != nil {
		panic(err)
	}
}

// lastAssistantFinish reads the session's message list through the
// real 2.x route and reports the most recent assistant message's
// finish value ("" when no assistant row exists yet). The order param
// is pinned EXPLICITLY: desc = newest first, so the page-1 scan finds
// the newest assistant row even in a long session (the route's
// default page order is newest-first too, but pinning beats assuming).
func (rg *resumeRig245) lastAssistantFinish() string {
	req, _ := http.NewRequest(http.MethodGet, rg.base+"/api/session/"+rg.sessID+"/message?order=desc", nil)
	req.SetBasicAuth("opencode", rg.password)
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Data []struct {
			ID     string `json:"id"`
			Type   string `json:"type"`
			Finish string `json:"finish"`
		} `json:"data"`
	}
	if json.NewDecoder(resp.Body).Decode(&out) != nil {
		return ""
	}
	for i := range out.Data {
		if out.Data[i].Type == "assistant" {
			return out.Data[i].Finish // desc order: the first row IS the newest
		}
	}
	return ""
}

// TestIntegrationV2_TransientSeverance_BinaryRetryNonInterference —
// row 1 (see the file doc): a transient provider cut is healed by the
// BINARY's own internal retry; the supervisor stays out of it.
func TestIntegrationV2_TransientSeverance_BinaryRetryNonInterference(t *testing.T) {
	if testing.Short() {
		t.Skip("integration row: boots the real opencode 2.4.5 binary")
	}
	rg := startResumeRig245(t, false)

	// THE ROLL: arm the cut, send a turn — the provider stream dies
	// mid-generation.
	rg.mock.cut.Store(true)
	rg.prompt("say something")

	// The roll completes: heal the provider the moment the FIRST cut is
	// served, so the BINARY's own retry lands on the healthy path (the
	// empirically resolved contract: opencode retries provider-class
	// step.failed itself — the supervisor stays out of it).
	requireEventually(t, func() bool { return rg.mock.cuts.Load() >= 1 },
		20*time.Second, 100*time.Millisecond, "the cut turn never reached the provider")
	rg.mock.cut.Store(false)

	// PIN 1 — the binary retried the severed step: a second provider
	// request landed (the tap at cleanup carries the step.failed
	// provider.invalid-output frame the binary classified the cut as).
	requireEventually(t, func() bool { return len(rg.mock.requests()) >= 2 },
		60*time.Second, 200*time.Millisecond, "PIN 1: the binary must retry the severed step — a second provider request lands")

	// PIN 2 — NON-INTERFERENCE: the supervisor fired ZERO auto-resumes.
	// The binary owns provider-class recovery on 2.x (its own retry);
	// a supervisor re-prompt alongside would double-fire the turn.
	requireEventually(t, func() bool { return rg.mock.autoResumeRequests() == 0 },
		5*time.Second, 200*time.Millisecond, "PIN 2: the supervisor must NOT re-prompt a provider-class step.failed — the binary's own retry owns the recovery (double-fire guard)")

	// PIN 3 — the turn completes: the healed provider answers the
	// binary's retry; the session's messages end with a completed
	// assistant turn (finish "stop").
	requireEventually(t, func() bool { return rg.lastAssistantFinish() == "stop" },
		60*time.Second, 500*time.Millisecond, "PIN 3: the recovered turn must complete — the last assistant message carries finish stop")

	// PIN 4 — the tracker settles idle (execution.succeeded — the 2.x
	// busy/idle pair closing the row: the session survived the roll
	// unwedged).
	requireEventually(t, func() bool { return rg.tracker.get(rg.sessID) == "idle" },
		30*time.Second, 100*time.Millisecond, "PIN 4: the session must settle idle after the recovered turn")

	if n := rg.mock.autoResumeRequests(); n != 0 {
		t.Errorf("PIN 2 final: zero auto-resumes, got %d", n)
	}
}

// resumePromptIDVisible reports whether any message row carries the
// resume prompt's idempotency id (the msg_resume_ prefix the
// supervisor derived from the interrupted turn's last assistant
// message — the inbox item's id IS the message row's id).
func (rg *resumeRig245) resumePromptIDVisible() bool {
	req, _ := http.NewRequest(http.MethodGet, rg.base+"/api/session/"+rg.sessID+"/message?order=desc", nil)
	req.SetBasicAuth("opencode", rg.password)
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Data []struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		} `json:"data"`
	}
	if json.NewDecoder(resp.Body).Decode(&out) != nil {
		return false
	}
	for _, m := range out.Data {
		if strings.HasPrefix(m.ID, "msg_resume_") {
			return true
		}
	}
	return false
}

// TestIntegrationV2_PersistentSeverance_AutoResumes — row 2, the
// acceptance row for criterion 1: the persistent cut exhausts the
// binary's retries, the turn terminates session.execution.failed (the
// outcome-typed infra loss), and the supervisor fires ONE re-prompt
// through the real 2.x inbox — the #1732 guarantee's 2.x shape.
func TestIntegrationV2_PersistentSeverance_AutoResumes(t *testing.T) {
	if testing.Short() {
		t.Skip("integration row: boots the real opencode 2.4.5 binary")
	}
	rg := startResumeRig245(t, true)

	// THE ROLL: arm the cut and NEVER heal it from the test side — the
	// provider heals exactly when the supervisor's re-prompt arrives
	// (healOnResume). The binary retries the severed step internally
	// (~10 attempts / ~85s of backoff, spike-probed) and then fails the
	// turn terminally.
	rg.mock.cut.Store(true)
	rg.prompt("say something")

	// PIN 1 — the auto-resume fired: a provider request carrying the
	// fixed resume text arrived (the supervisor's re-prompt through the
	// 2.x inbox, fired on the terminal session.execution.failed).
	requireEventually(t, func() bool { return rg.mock.autoResumeRequests() >= 1 },
		240*time.Second, 500*time.Millisecond,
		"PIN 1: the persistent cut's execution.failed never auto-resumed — the turn died terminally and nothing re-prompted")

	// PIN 2 — the resumed turn completes: the healed provider answers
	// the re-prompt; the session's messages end with a completed
	// assistant turn (finish "stop").
	requireEventually(t, func() bool { return rg.lastAssistantFinish() == "stop" },
		60*time.Second, 500*time.Millisecond, "PIN 2: the resumed turn must complete — the last assistant message carries finish stop")

	// PIN 2b — the idempotency id on the real wire: the re-prompt lands
	// as the user message row carrying the msg_resume_-prefixed id (the
	// inbox's dedupe key, derived from the interrupted turn's last
	// assistant message — the resume's durable one-per-turn guarantee).
	if !rg.resumePromptIDVisible() {
		t.Errorf("PIN 2b: no message row carries the msg_resume_-prefixed id — the idempotency key never surfaced on the wire")
	}

	// PIN 3 — the tracker settles idle (execution.succeeded after the
	// resumed turn — the 2.x busy/idle pair closing the row).
	requireEventually(t, func() bool { return rg.tracker.get(rg.sessID) == "idle" },
		30*time.Second, 100*time.Millisecond, "PIN 3: the session must settle idle after the resumed turn")

	// PIN 4 — bounded: exactly ONE auto-resume for this interruption
	// (the resume text appears in exactly one provider request; the
	// supervisor's budget above, the inbox's idempotent id underneath).
	if n := rg.mock.autoResumeRequests(); n != 1 {
		t.Errorf("PIN 4: exactly one bounded auto-resume per interruption, got %d", n)
	}
}

// requireEventually is testify's require.Eventually wrapped for the
// rig rows (single import site, readable rows).
func requireEventually(t *testing.T, cond func() bool, waitFor, tick time.Duration, msg string) {
	t.Helper()
	deadline := time.Now().Add(waitFor)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(tick)
	}
	if !cond() {
		t.Fatalf("condition never satisfied: %s", msg)
	}
}
