// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package stubrelay

// relay_test.go — the stub relay's own wire pins: the scripted provider
// shapes pinned WITHOUT any harness binary and WITHOUT credentials
// (these pins are the stub's own availability gate — the arms that ride
// the stub gate on THIS wire being correct, never on LLM_* credentials:
// the stub IS the provider). Every shape here is what the arms assert
// against, so a drift in the stub reddens here first, cheaply.

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// chatPost issues one chat-completions call the way the
// openai-compatible provider does.
func chatPost(t *testing.T, url, model, prompt string, stream bool) *http.Response {
	t.Helper()
	body := fmt.Sprintf(`{"model":%q,"stream":%t,"messages":[{"role":"user","content":%q}]}`,
		model, stream, prompt)
	resp, err := http.Post(url+"/v1/chat/completions", "application/json", strings.NewReader(body))
	require.NoError(t, err)
	return resp
}

// TestStubRelay_SuccessShape pins the happy wire: a non-streaming call
// answers 200 with the scripted completion text riding choices[0].
func TestStubRelay_SuccessShape(t *testing.T) {
	s := Start(t, SuccessScript("the scripted answer"))
	resp := chatPost(t, s.URL, "stubrelay/stub-model", "plain prompt", false)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Contains(t, string(raw), "the scripted answer")
	assert.Contains(t, string(raw), `"finish_reason":"stop"`)
	assert.Equal(t, 1, s.CallsFor(""), "the ungated call is counted")
}

// TestStubRelay_429BurstVerbatimShape pins the IC-1 failure shape: the
// first N gated calls answer the recorded 429 with the verbatim text in
// the provider's error envelope, then the provider recovers.
func TestStubRelay_429BurstVerbatimShape(t *testing.T) {
	verbatim := fmt.Sprintf(Verbatim429Bare, "stubrelay/stub-model")
	s := Start(t, Burst429("burst-gate", 2, http.StatusTooManyRequests, verbatim))

	// Call 1 and 2: the burst. The body carries the verbatim verbatim.
	for i := 1; i <= 2; i++ {
		resp := chatPost(t, s.URL, "m", "the burst-gate prompt", false)
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusTooManyRequests, resp.StatusCode, "burst call %d", i)
		assert.Contains(t, string(raw), "No deployments available for selected model",
			"burst call %d: the verbatim provider text rides the error body", i)
	}
	// Call 3: recovered.
	resp := chatPost(t, s.URL, "m", "the burst-gate prompt", false)
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode, "the burst recovers after N failures")
	assert.Contains(t, string(raw), "the stub relay acknowledges the turn")
	assert.Equal(t, 3, s.CallsFor("burst-gate"), "every provider call is counted (the retry evidence)")
	assert.Equal(t, 2, s.FailuresFor("burst-gate"))

	// Ungated calls never saw the burst (per-delivery determinism).
	other := chatPost(t, s.URL, "m", "another delivery entirely", false)
	_ = other.Body.Close()
	require.Equal(t, http.StatusOK, other.StatusCode)
}

// TestStubRelay_EmptyCompletionShape pins the IC-1b shape: a 200 SUCCESS
// whose assistant content is EMPTY (zero parts) with a clean stop
// reason — the completed-empty turn's provider-side shape.
func TestStubRelay_EmptyCompletionShape(t *testing.T) {
	s := Start(t, EmptyCompletion("empty-gate"))
	resp := chatPost(t, s.URL, "m", "the empty-gate prompt", true)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))

	sse := readSSE(t, resp)
	// The stream must carry a CLEAN stop with NO content delta anywhere.
	assert.Contains(t, sse, `"finish_reason":"stop"`, "the completed-empty shape carries a clean stop reason (the incident's shape)")
	assert.NotContains(t, sse, `"content":"`, "no content delta ever lands (zero parts)")
	assert.Contains(t, sse, "data: [DONE]")
}

// TestStubRelay_HangShape pins the IC-2 shape: the stream opens (status
// 200, event-stream), the start chunk lands, then the connection stays
// open with NO further bytes and no close.
func TestStubRelay_HangShape(t *testing.T) {
	s := Start(t, HangMidStream("hang-gate"))
	resp := chatPost(t, s.URL, "m", "the hang-gate prompt", true)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))

	// The start chunk arrives; then silence. A bounded read must time
	// out, not EOF: the connection is open and dead. Drain the start
	// chunk AND its SSE terminator (the blank line) first — the hang
	// begins after the turn-start frame is complete.
	reader := bufio.NewReader(resp.Body)
	sawData, sawBlank := false, false
	for !sawData || !sawBlank {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("the hang scenario closed before the start frame completed (err=%v)", err)
		}
		if strings.HasPrefix(line, "data:") {
			assert.Contains(t, line, "chat.completion.chunk", "the turn-start chunk lands first")
			sawData = true
		}
		if strings.TrimSpace(line) == "" {
			sawBlank = true
		}
	}
	// The next byte never comes (the hang). A short read proves
	// open-but-silent: the response body is still readable (not closed)
	// yet delivers nothing. An EOF would be a reset shape, not a hang.
	silence := make(chan error, 1)
	go func() {
		_, err := reader.ReadString('\n')
		silence <- err
	}()
	select {
	case err := <-silence:
		t.Fatalf("the hang scenario closed or answered mid-hang (err=%v) — a hang is open-and-silent, never a close", err)
	case <-time.After(1500 * time.Millisecond):
		// silent and open — the shape holds
	}
}

// TestStubRelay_ResetShape pins the IC-3-adjacent shape: partial deltas
// land, then the connection TEARS mid-stream (EOF without [DONE]).
func TestStubRelay_ResetShape(t *testing.T) {
	s := Start(t, ResetMidStream("reset-gate", 3))
	resp := chatPost(t, s.URL, "m", "the reset-gate prompt", true)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	sse := readSSE(t, resp)
	assert.Contains(t, sse, "partial 1 ")
	assert.Contains(t, sse, "partial 3 ")
	assert.NotContains(t, sse, "[DONE]", "a torn stream never reaches the clean end marker")
	assert.NotContains(t, sse, `"finish_reason":"stop"`, "a torn stream never carries a clean stop")
}

// TestStubRelay_HoldOpenShape pins the IC-4 shape: the stream stays
// open with keepalives — alive but never settling.
func TestStubRelay_HoldOpenShape(t *testing.T) {
	s := Start(t, HoldOpen("hold-gate"))
	resp := chatPost(t, s.URL, "m", "the hold-gate prompt", true)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	reader := bufio.NewReader(resp.Body)
	start, _ := reader.ReadString('\n')
	assert.Contains(t, start, "chat.completion.chunk", "the turn-start chunk lands (the turn genuinely started)")
	// Keepalives arrive; no delta, no done.
	reader.ReadString('\n') // the blank SSE line after the first data line
	deadline := time.Now().Add(3 * time.Second)
	keepalive := false
	for time.Now().Before(deadline) {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("the hold-open stream closed early (err=%v) — a wedge holds the stream open, never a close", err)
		}
		if strings.Contains(line, "keepalive") {
			keepalive = true
			break
		}
	}
	assert.True(t, keepalive, "the hold-open stream serves keepalives (alive, never settling)")
}

// TestStubRelay_CredentialsShape pins the credential-glue contract: the
// stub renders the local/test.sh pattern the localspawn config writer
// consumes (the model ref carries the provider/id shape the writer
// requires).
func TestStubRelay_CredentialsShape(t *testing.T) {
	s := Start(t, SuccessScript(""))
	baseURL, key, model := s.Credentials()
	assert.Equal(t, s.URL+"/v1", baseURL)
	assert.NotEmpty(t, key)
	assert.Contains(t, model, "/", "the model ref must be provider/id (the config writer's requirement)")
}

// readSSE drains one SSE response to its TERMINATION — a torn stream
// ends in a read error (the tear), a clean stream ends at EOF — and
// returns the raw stream text. The error is the caller's to interpret
// (a reset scenario's unexpected EOF IS the shape).
func readSSE(t *testing.T, resp *http.Response) string {
	t.Helper()
	raw, _ := io.ReadAll(resp.Body)
	return string(raw)
}
