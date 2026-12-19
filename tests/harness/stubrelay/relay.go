// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package stubrelay is the REV-2 real-failure lane's SCRIPTED STUB
// RELAY: a local OpenAI-compatible chat-completions/SSE server whose
// behavior is scripted per scenario, injected at the PROVIDER boundary
// of a REAL harness (the tests/harness/localspawn spawn points the
// spawned harness's provider config at it via the LLM_* credential
// pattern — the stub IS the provider).
//
// Why this exists (the lane's charter): the tier-2/3 unhappy arms were
// scripted-injector-driven over the FAKE harness; the real-LLM legs ran
// only happy arms against the real relay. The recorded harness failure
// classes (docs/harness-behavior-contract.md §4 IC-1..IC-5) deserve REAL
// reproduction: a real harness binary whose provider answers with the
// recorded failure shapes — a 429 burst with the verbatim error body
// (IC-1, the 2026-12-13 zero-part turns), a 200 with a zero-part
// completion (IC-1b, the sendsettle born-red), a stream that opens and
// hangs (IC-2 mid-turn stall), a connection torn mid-stream (IC-3
// adjacent), a stream held open forever (IC-4 wedged busy). The stub is
// deterministic (no real LLM — the failure arms need no credentials:
// the stub's own availability is the gate, never LLM_*) and reusable —
// one implementation, every arm scripts its scenario here.
//
// The wire: opencode's @ai-sdk/openai-compatible provider POSTs
// {baseURL}/chat/completions (stream:true for turns). The stub serves
// the OpenAI wire shapes on any /chat/completions path (with or without
// the /v1 prefix) plus a minimal /models catalog so a provider-config
// probe never 404s. Success answers carry a scripted completion text;
// failure scenarios answer with the RECORDED provider shapes verbatim —
// the gateway's own words are the diagnosis AND the wire (B2).
package stubrelay

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// The recorded verbatim provider texts (the incident anchors — byte-
// identical anchors the in-tree pins already use: the 2026-12-13 zero-
// part turns' sidecar lines, worklog 1396).
const (
	// Verbatim429Capacity is the incident's flagship: capacity exhaustion
	// with an instructed retry interval ("Try again in 300 seconds" —
	// the policy honors the interval verbatim).
	Verbatim429Capacity = `429 "No deployments available for selected model, Try again in 300 seconds. Passed model=%s"`
	// Verbatim429Bare is the burst shape the exhaustion arms script: the
	// capacity text WITHOUT a parseable interval — the bounded-backoff
	// class (the policy's exponential steps cap the arm's wall time while
	// the 429 signature stays verbatim).
	Verbatim429Bare = `429 "No deployments available for selected model. Passed model=%s"`
	// Verbatim429FreeLimit is the relay's free-tier exhaustion text (the
	// incident's earlier shape — the fail-fast quota class).
	Verbatim429FreeLimit = `429 FreeUsageLimitError: free-tier quota exhausted`
)

// openAIErrorBody renders the verbatim text in the provider's error
// shape (the OpenAI error envelope the gateway returns — the message
// member carries the gateway's own words verbatim).
func openAIErrorBody(verbatim string) string {
	blob, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": verbatim,
			"type":    "rate_limit_error",
			"code":    "429",
		},
	})
	return string(blob)
}

// Script is one scenario's behavior. Zero-value = every chat call
// succeeds with CompletionText.
type Script struct {
	// Gate scopes the scripted FAILURE to chat calls whose prompt text
	// contains it (per-delivery determinism: two deliveries against one
	// server take different scenarios — the empty gate means every call).
	Gate string

	// CompletionText is the success completion's assistant text
	// ("" → the default ack line).
	CompletionText string

	// FailureCalls: the first N gated chat calls answer FailureStatus
	// with FailureBody (the verbatim provider shape), then succeed.
	// 0 = no failure burst.
	FailureCalls  int
	FailureStatus int
	FailureBody   string

	// EmptyCompletion: a success answers 200 with an assistant message
	// whose content carries ZERO parts (the completed-empty shape —
	// IC-1b: the sendsettle born-red's real failure).
	EmptyCompletion bool

	// SlowDeltas: a SUCCESS stream that paces its content: the start
	// chunk lands, then one delta every DeltaDelay for SlowDeltas
	// deltas, then the clean finish — a genuinely MID-TURN turn the
	// IC-3 tear arm can kill the harness against (a stream still in
	// flight, never an already-settled one).
	SlowDeltas int
	// DeltaDelay paces SlowDeltas (default 300ms when unset).
	DeltaDelay time.Duration
	// StreamShape: the mid-stream behaviors (streaming requests only).
	// HangAfterStart: emit the role chunk then hang forever (no deltas,
	// no done — the stream is open and dead: IC-2 mid-turn stall).
	HangAfterStart bool
	// HoldOpen: hold the stream open with SSE keepalives forever —
	// alive but never settles (IC-4 wedged busy).
	HoldOpen bool
	// ResetAfterDeltas > 0: emit the role chunk + N content deltas, then
	// tear the connection mid-stream (no [DONE] — IC-3 adjacent).
	ResetAfterDeltas int
}

// SuccessScript returns a script where every call succeeds with text
// (the happy arm / the post-failure recovery leg).
func SuccessScript(text string) Script { return Script{CompletionText: text} }

// Burst429 scripts the IC-1 provider-429 burst: the first failures gated
// calls answer status with the verbatim body, then the provider recovers.
// gate scopes the burst to one delivery's prompt.
func Burst429(gate string, failures int, status int, verbatim string) Script {
	return Script{
		Gate:          gate,
		FailureCalls:  failures,
		FailureStatus: status,
		FailureBody:   openAIErrorBody(verbatim),
	}
}

// EmptyCompletion scripts IC-1b: a 200 success whose assistant message
// carries zero content parts (the completed-empty shape).
func EmptyCompletion(gate string) Script {
	return Script{Gate: gate, EmptyCompletion: true}
}

// HangMidStream scripts IC-2: the stream opens, the turn starts, then
// the provider hangs — no deltas, no done, no close.
func HangMidStream(gate string) Script {
	return Script{Gate: gate, HangAfterStart: true}
}

// HoldOpen scripts IC-4: the stream stays open with keepalives forever —
// busy, never settles (the wedged-busy shape).
func HoldOpen(gate string) Script {
	return Script{Gate: gate, HoldOpen: true}
}

// ResetMidStream scripts IC-3-adjacent: the stream opens, N deltas land,
// then the connection tears mid-stream (no [DONE], no clean close).
func ResetMidStream(gate string, deltas int) Script {
	return Script{Gate: gate, ResetAfterDeltas: deltas}
}

// SlowStream scripts the mid-turn shape the IC-3 arm tears against: a
// success stream paced one delta per delay (the turn is genuinely in
// flight when the harness process dies).
func SlowStream(gate string, deltas int, delay time.Duration) Script {
	return Script{Gate: gate, SlowDeltas: deltas, DeltaDelay: delay}
}

// ChatCall is one chat-completions request the relay received (the
// observability the arms assert against: the harness's own provider
// call pattern — retries visible as call counts).
type ChatCall struct {
	// Model is the requested model string verbatim.
	Model string
	// Stream is the request's stream flag.
	Stream bool
	// GateHit reports whether the request's prompt matched a script
	// gate (the arm's delivery marker).
	GateHit string
	// Outcome: "failed" (a scripted failure answered) | "success" |
	// "hang" | "hold" | "reset" — the scripted disposition.
	Outcome string
	// At is the arrival time.
	At time.Time
}

// Server is one scripted stub relay on a claimed loopback port.
type Server struct {
	URL  string
	Port int

	ln  net.Listener
	srv *http.Server

	mu     sync.Mutex
	script Script
	calls  []ChatCall
	failed map[string]int // per-gate failure counter
}

// Start boots the stub relay serving script (bind 127.0.0.1:0 — the
// port-ownership discipline: a claimed free port, never a fixed one)
// and registers the teardown. The server serves until the test ends.
func Start(t *testing.T, script Script) *Server {
	t.Helper()
	s := &Server{failed: map[string]int{}}
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("stubrelay: the stub relay's port claim failed — the failure arms run against a REAL provider boundary and cannot fabricate one: %v", err)
	}
	s.ln = ln
	s.Port = ln.Addr().(*net.TCPAddr).Port
	s.URL = fmt.Sprintf("http://127.0.0.1:%d", s.Port)
	s.script = script
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handle)
	s.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	s.srv.RegisterOnShutdown(func() {})
	go func() { _ = s.srv.Serve(ln) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = s.srv.Shutdown(ctx)
	})
	t.Logf("stubrelay: scripted provider at %s (gate=%q failures=%d empty=%v hang=%v hold=%v reset=%d)",
		s.URL, script.Gate, script.FailureCalls, script.EmptyCompletion, script.HangAfterStart, script.HoldOpen, script.ResetAfterDeltas)
	return s
}

// SetScript swaps the scenario (between postures of one arm). Calls in
// flight keep their old script's disposition — the swap is for the NEXT
// call.
func (s *Server) SetScript(script Script) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.script = script
}

// Calls returns a copy of the call log (the arms' retry-count evidence).
func (s *Server) Calls() []ChatCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ChatCall, len(s.calls))
	copy(out, s.calls)
	return out
}

// CallsFor counts the gated calls (the harness's provider-call pattern
// for ONE delivery: 1 = no retry, >1 = the harness or its policy
// re-issued — the bounded-retry evidence B1c's retried rows name).
func (s *Server) CallsFor(gate string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.calls {
		if c.GateHit == gate {
			n++
		}
	}
	return n
}

// FailuresFor counts the scripted failures answered for a gate.
func (s *Server) FailuresFor(gate string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failed[gate]
}

// Credentials renders the local/test.sh credential pattern the spawned
// harness's provider config is written from: the stub IS the provider —
// any key, any model ref (the config writer needs the provider/id
// shape), the stub's URL as the base.
func (s *Server) Credentials() (baseURL, apiKey, model string) {
	return s.URL + "/v1", "stub-relay-key", "stubrelay/stub-model"
}

// --- the wire handlers ------------------------------------------------------

// handle routes every path: chat-completions calls (any /chat/completions
// suffix — the openai-compatible provider's baseURL may or may not carry
// /v1), a minimal models catalog, everything else a quiet 200 (a
// provider-config probe must never 404 the boot).
func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/chat/completions") && r.Method == http.MethodPost {
		s.chat(w, r)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/models") && r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, map[string]any{
			"object": "list",
			"data": []map[string]any{{
				"id":       "stub-model",
				"object":   "model",
				"owned_by": "stubrelay",
			}},
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// chatCall is the parsed request the scenarios read.
type chatCallReq struct {
	Model    string        `json:"model"`
	Stream   bool          `json:"stream"`
	Messages []chatMessage `json:"messages"`
}

type chatMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

// textOf extracts a message's text (string content or the array-of-parts
// shape the providers send).
func (m chatMessage) textOf() string {
	var s string
	if err := json.Unmarshal(m.Content, &s); err == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(m.Content, &parts); err == nil {
		texts := make([]string, 0, len(parts))
		for _, p := range parts {
			texts = append(texts, p.Text)
		}
		return strings.Join(texts, " ")
	}
	return ""
}

// lastUserText returns the last user message's text (the gate matcher's
// input).
func lastUserText(req *chatCallReq) string {
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == "user" {
			return req.Messages[i].textOf()
		}
	}
	return ""
}

// chat is the scripted chat-completions handler.
func (s *Server) chat(w http.ResponseWriter, r *http.Request) {
	var req chatCallReq
	body, _ := readAll(r)
	_ = json.Unmarshal(body, &req)

	s.mu.Lock()
	script := s.script
	s.mu.Unlock()
	gate := ""
	if script.Gate != "" && strings.Contains(lastUserText(&req), script.Gate) {
		gate = script.Gate
	}

	call := ChatCall{
		Model:   req.Model,
		Stream:  req.Stream,
		GateHit: gate,
		At:      time.Now().UTC(),
	}

	// The failure burst: the first FailureCalls gated calls answer the
	// verbatim provider shape.
	s.mu.Lock()
	if gate != "" && script.FailureCalls > 0 && s.failed[gate] < script.FailureCalls {
		s.failed[gate]++
		s.calls = append(s.calls, call)
		s.mu.Unlock()
		call.Outcome = "failed"
		status := script.FailureStatus
		if status == 0 {
			status = http.StatusTooManyRequests
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(script.FailureBody))
		return
	}
	s.mu.Unlock()

	switch {
	case gate == "" && (script.HangAfterStart || script.HoldOpen || script.ResetAfterDeltas > 0 || script.SlowDeltas > 0):
		// A mid-stream shape with no gate applies to every call (the
		// single-delivery arms' posture).
		gate = "*"
		s.mu.Lock()
		s.calls = append(s.calls, call)
		s.mu.Unlock()
		s.streamShape(w, r, script, gate)
		return
	case gate != "" && (script.HangAfterStart || script.HoldOpen || script.ResetAfterDeltas > 0 || script.SlowDeltas > 0):
		s.mu.Lock()
		s.calls = append(s.calls, call)
		s.mu.Unlock()
		s.streamShape(w, r, script, gate)
		return
	}

	// The success arm: stream or not, the scripted completion text (or
	// the zero-part completion — IC-1b, gated like every scripted shape).
	call.Outcome = "success"
	s.mu.Lock()
	s.calls = append(s.calls, call)
	s.mu.Unlock()

	text := script.CompletionText
	if text == "" {
		text = "the stub relay acknowledges the turn"
	}
	empty := script.EmptyCompletion && (script.Gate == "" || gate != "")
	if req.Stream {
		s.streamSuccess(w, req.Model, text, empty)
		return
	}
	if empty {
		writeJSON(w, http.StatusOK, completionEnvelope(req.Model, "", "stop"))
		return
	}
	writeJSON(w, http.StatusOK, completionEnvelope(req.Model, text, "stop"))
}

// completionEnvelope is the non-streaming OpenAI completion shape.
func completionEnvelope(model, text, finish string) map[string]any {
	msg := map[string]any{"role": "assistant"}
	if text != "" {
		msg["content"] = text
	}
	return map[string]any{
		"id":      "chatcmpl-stub-" + fmt.Sprintf("%d", time.Now().UnixNano()),
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   model,
		"choices": []map[string]any{{
			"index":         0,
			"message":       msg,
			"finish_reason": finish,
		}},
		"usage": map[string]any{
			"prompt_tokens": 12, "completion_tokens": 8, "total_tokens": 20,
		},
	}
}

// chunk is one OpenAI SSE chunk envelope.
func chunk(model, deltaContent, finish string, includeUsage bool) string {
	delta := map[string]any{}
	if deltaContent != "" {
		delta["content"] = deltaContent
	}
	if deltaContent == "" && finish == "" {
		delta["role"] = "assistant" // the turn-start chunk
	}
	c := map[string]any{
		"id":      "chatcmpl-stub-" + fmt.Sprintf("%d", time.Now().UnixNano()),
		"object":  "chat.completion.chunk",
		"created": time.Now().Unix(),
		"model":   model,
		"choices": []map[string]any{{
			"index":         0,
			"delta":         delta,
			"finish_reason": nilIfEmpty(finish),
		}},
	}
	if includeUsage {
		c["usage"] = map[string]any{
			"prompt_tokens": 12, "completion_tokens": 8, "total_tokens": 20,
		}
	}
	blob, _ := json.Marshal(c)
	return "data: " + string(blob) + "\n\n"
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// streamSuccess writes the happy SSE stream: start → the text in one
// delta → the finish chunk → the usage chunk → [DONE]. The empty-
// completion posture emits the start chunk then goes STRAIGHT to
// finish:"stop" with no delta — the zero-part turn on the real wire.
func (s *Server) streamSuccess(w http.ResponseWriter, model, text string, empty bool) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	write := func(sse string) {
		_, _ = fmt.Fprint(w, sse)
		if flusher != nil {
			flusher.Flush()
		}
	}
	write(chunk(model, "", "", false)) // the turn-start chunk (role)
	if !empty {
		write(chunk(model, text, "", false))
	}
	write(chunk(model, "", "stop", false)) // finish_reason: stop — a CLEAN stop reason (the incident's shape)
	write(chunk(model, "", "", true))      // the usage chunk (empty choices)
	write("data: [DONE]\n\n")
}

// streamShape writes the mid-stream failure shapes (IC-2 hang, IC-4
// hold-open, IC-3 reset) — each opens the stream (the turn starts on
// the harness) and then takes its scripted disposition.
func (s *Server) streamShape(w http.ResponseWriter, r *http.Request, script Script, gate string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	model := "stub-model"
	write := func(sse string) {
		_, _ = fmt.Fprint(w, sse)
		if flusher != nil {
			flusher.Flush()
		}
	}
	write(chunk(model, "", "", false)) // the turn-start chunk: the stream is OPEN, the turn started

	switch {
	case script.HangAfterStart:
		// IC-2: open, started, then DEAD AIR — no deltas, no done, no
		// close. The request context is the only exit (the server's
		// teardown cancels it).
		<-r.Context().Done()
	case script.HoldOpen:
		// IC-4: the stream stays ALIVE with keepalives forever — busy,
		// never settles. Same exit.
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-ticker.C:
				write(": keepalive\n\n")
			}
		}
	case script.ResetAfterDeltas > 0:
		// IC-3-adjacent: partial content lands, then the connection
		// TEARS mid-stream — no [DONE], no clean close. ErrAbortHandler
		// aborts the response and closes the connection (net/http's
		// documented abort — the server logs nothing).
		for i := 0; i < script.ResetAfterDeltas; i++ {
			write(chunk(model, fmt.Sprintf("partial %d ", i+1), "", false))
		}
		panic(http.ErrAbortHandler)
	case script.SlowDeltas > 0:
		// The paced success stream: the turn is genuinely mid-flight —
		// one delta every delay, then the clean finish. The tear arm
		// kills the harness while deltas are still pending. The loop
		// watches the request context: a consumer that died (the torn
		// harness) ends the stream — never a zombie writer.
		delay := script.DeltaDelay
		if delay <= 0 {
			delay = 300 * time.Millisecond
		}
		text := script.CompletionText
		if text == "" {
			text = "the stub relay acknowledges the turn"
		}
		per := (len(text) + script.SlowDeltas - 1) / script.SlowDeltas
		if per < 1 {
			per = 1
		}
		for i := 0; i < script.SlowDeltas && i*per < len(text); i++ {
			timer := time.NewTimer(delay)
			select {
			case <-r.Context().Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			end := (i + 1) * per
			if end > len(text) {
				end = len(text)
			}
			write(chunk(model, text[i*per:end], "", false))
		}
		write(chunk(model, "", "stop", false))
		write(chunk(model, "", "", true))
		write("data: [DONE]\n\n")
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func readAll(r *http.Request) ([]byte, error) {
	defer func() { _ = r.Body.Close() }()
	return io.ReadAll(io.LimitReader(r.Body, 8<<20))
}
