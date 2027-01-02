// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

func errorsAs(err error, target any) bool { return errors.As(err, target) }

// v245TestServer is a mux-based stand-in for the opencode 2.4.5 server:
// /api/info answers the generation probe (JSON version on 2.x, the HTML
// catch-all on 1.18.x — both shapes are live-observed); the capability
// probes answer their 400s; per-test handlers cover the route under
// test. Response bodies are verbatim from the spike captures
// (docs/migration/opencode-2.4.5-port-spike.md).
type v245TestServer struct {
	tb       testing.TB
	pw       string
	gen2x    bool // /api/info answers JSON (true) or the HTML shell (false)
	handlers map[string]func(w http.ResponseWriter, r *http.Request)
	lastBody []byte
	lastPath string
	server   *httptest.Server
	// mu serializes the handler's capture writes: a client may run two
	// requests at once (the compact path's SSE failure watch beside its
	// POSTs, #2515), and unguarded writes race under -race.
	mu sync.Mutex
}

func new245TestServer(tb testing.TB, pw string, gen2x bool) *v245TestServer {
	ts := &v245TestServer{tb: tb, pw: pw, gen2x: gen2x, handlers: map[string]func(w http.ResponseWriter, r *http.Request){}}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "opencode" || pass != ts.pw {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		// Only body-bearing methods update lastBody — the GET polls
		// (message walks, active checks) carry empty bodies and would
		// clobber the POST-body capture the tests assert against.
		ts.mu.Lock()
		if r.Method != http.MethodGet {
			ts.lastBody = body
		}
		ts.lastPath = r.URL.Path
		ts.mu.Unlock()
		// Capability probes (read-only / cannot-be-accepted payloads).
		if r.URL.Path == "/api/info" {
			if ts.gen2x {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"version":"2.4.5","pid":1,"urls":["x"],"paths":{"tmp":"t"},"capabilities":{"persistentPty":true}}`))
			} else {
				// 1.18.x: the web-app HTML catch-all, 200 text/html —
				// the silent-200 trap (spike §1, live-probed on the
				// pod's own 1.18.35 harness).
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte("<!doctype html><html lang=\"en\"><title>OpenCode</title></html>"))
			}
			return
		}
		if strings.HasSuffix(r.URL.Path, "/prompt") && r.Method == http.MethodPost && isEmptyJSON(body) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"_tag":"InvalidRequestError","message":"Missing key\n  at [\"text\"]","kind":"Payload"}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/model") && r.Method == http.MethodPost && strings.Contains(string(body), `"model":{}`) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"_tag":"InvalidRequestError","message":"Missing key\n  at [\"model\"][\"id\"]","kind":"Payload"}`))
			return
		}
		if h, ok := ts.handlers[r.Method+" "+r.URL.Path]; ok {
			h(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"_tag":"RouteNotFound"}`))
	})
	ts.server = httptest.NewServer(mux)
	tb.Cleanup(ts.server.Close)
	return ts
}

func isEmptyJSON(b []byte) bool {
	return strings.TrimSpace(string(b)) == "{}"
}

// --- generation probe (LEG 3: the discriminator must read the body, never the status) ---

func TestCapabilities_ServerGenerationV2_JSONInfo(t *testing.T) {
	ts := new245TestServer(t, "pw", true)
	c := NewClient(ts.server.URL, "pw", nil)
	caps, err := c.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("Capabilities: %v", err)
	}
	if !caps.ServerGenerationV2 {
		t.Fatalf("ServerGenerationV2 = false, want true (JSON /api/info)")
	}
	if !caps.V2PromptRoute {
		t.Fatalf("V2PromptRoute = false, want true (400 InvalidRequestError probe)")
	}
	if !caps.ModelRefIDKey {
		t.Fatalf("ModelRefIDKey = false, want true (400 names [\"model\"][\"id\"])")
	}
}

func TestCapabilities_ServerGeneration_HTMLShellMeans1x(t *testing.T) {
	ts := new245TestServer(t, "pw", false)
	c := NewClient(ts.server.URL, "pw", nil)
	caps, err := c.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("Capabilities: %v", err)
	}
	if caps.ServerGenerationV2 {
		t.Fatalf("ServerGenerationV2 = true against the HTML catch-all — the silent-200 trap")
	}
}

// --- prompt body generation (the flat 2.x body; the model override is a loud error) ---

func TestPromptV2_FlatBodyOn2x(t *testing.T) {
	ts := new245TestServer(t, "pw", true)
	ts.handlers["POST /api/session/ses_245/prompt"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// Verbatim inbox-item shape from the spike (prompt_response.json).
		_, _ = w.Write([]byte(`{"data":{"id":"msg_245","sessionID":"ses_245","time":{"created":1796691643859},"type":"user","payload":{"text":"hi"},"delivery":"steer"}}`))
	}
	c := NewClient(ts.server.URL, "pw", nil)
	resp, err := c.PromptV2(context.Background(), "ses_245", "hi", V2DeliverySteer)
	if err != nil {
		t.Fatalf("PromptV2 on 2.x: %v", err)
	}
	if resp.ID != "msg_245" || resp.SessionID != "ses_245" {
		t.Fatalf("resp = %+v", resp)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(ts.lastBody, &body); err != nil {
		t.Fatalf("body decode: %v", err)
	}
	if txt := strings.Trim(string(body["text"]), `"`); txt != "hi" {
		t.Fatalf("2.x body must be FLAT: text = %s (body %s)", txt, ts.lastBody)
	}
	if d := strings.Trim(string(body["delivery"]), `"`); d != "steer" {
		t.Fatalf("delivery = %s", d)
	}
	if _, nested := body["prompt"]; nested {
		t.Fatalf("2.x body must not nest {prompt:{...}}: %s", ts.lastBody)
	}
}

func TestPromptV2_ModelOverrideRejectedOn2x(t *testing.T) {
	ts := new245TestServer(t, "pw", true)
	c := NewClient(ts.server.URL, "pw", nil)
	_, err := c.PromptV2WithModel(context.Background(), "ses_245", "hi", V2DeliverySteer, &V2ModelRef{ModelID: "m", ProviderID: "p"})
	if err == nil {
		t.Fatalf("model override against 2.x must fail loudly (the #1119 silent-drop class)")
	}
	if !strings.Contains(err.Error(), "session model") {
		t.Fatalf("error should point at the session-model route: %v", err)
	}
}

func TestPromptV2_NestedBodyStillUsedOn118x(t *testing.T) {
	ts := new245TestServer(t, "pw", false)
	ts.handlers["POST /api/session/ses_118/prompt"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"admittedSeq":3,"id":"msg_118","sessionID":"ses_118"}}`))
	}
	c := NewClient(ts.server.URL, "pw", nil)
	resp, err := c.PromptV2(context.Background(), "ses_118", "hi", V2DeliveryQueue)
	if err != nil {
		t.Fatalf("PromptV2 on 1.18.x: %v", err)
	}
	if resp.ID != "msg_118" {
		t.Fatalf("resp = %+v", resp)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(ts.lastBody, &body); err != nil {
		t.Fatalf("body decode: %v", err)
	}
	if _, flat := body["text"]; flat {
		t.Fatalf("1.18.x body must stay NESTED (LEG 3: V1 behavior byte-identical): %s", ts.lastBody)
	}
	if _, nested := body["prompt"]; !nested {
		t.Fatalf("1.18.x body must carry {prompt:{...}}: %s", ts.lastBody)
	}
}

// --- InterruptV2: the 2.x body decodes; 1.18.x's 204 reads as no-signal ---

func TestInterruptV2_Decodes2xBody(t *testing.T) {
	for _, tt := range []struct {
		name     string
		gen2x    bool
		status   int
		body     string
		wantIntr bool
	}{
		{"2x idle false", true, 200, `{"interrupted":false}`, false},
		{"2x mid-turn true", true, 200, `{"interrupted":true}`, true},
		{"1.18x 204 no body", false, 204, "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ts := new245TestServer(t, "pw", tt.gen2x)
			ts.handlers["POST /api/session/ses_i/interrupt"] = func(w http.ResponseWriter, r *http.Request) {
				if tt.status == 204 {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tt.body))
			}
			c := NewClient(ts.server.URL, "pw", nil)
			intr, err := c.InterruptV2(context.Background(), "ses_i")
			if err != nil {
				t.Fatalf("InterruptV2: %v", err)
			}
			if intr != tt.wantIntr {
				t.Fatalf("interrupted = %v, want %v", intr, tt.wantIntr)
			}
		})
	}
}

// --- session lifecycle routes (verbatim spike shapes) ---

func TestSessionLifecycleV2(t *testing.T) {
	ts := new245TestServer(t, "pw", true)
	c := NewClient(ts.server.URL, "pw", nil)
	ctx := context.Background()

	ts.handlers["POST /api/session"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// Verbatim from capture/session_create.json (title set).
		_, _ = w.Write([]byte(`{"data":{"id":"ses_dacd5367fffemwmosfDiKxyjGz","projectID":"564d","cost":0,"tokens":{"input":0,"output":0,"reasoning":0,"cache":{"read":0,"write":0}},"time":{"created":1796691642755,"updated":1796691642755},"title":"port-245-spike","location":{"directory":"/tmp/opencode/port-245-spike"}}}`))
	}
	info, err := c.SessionCreateV2(ctx, "port-245-spike")
	if err != nil {
		t.Fatalf("SessionCreateV2: %v", err)
	}
	if info.ID != "ses_dacd5367fffemwmosfDiKxyjGz" || info.Title != "port-245-spike" {
		t.Fatalf("info = %+v", info)
	}

	ts.handlers["GET /api/session/ses_dacd5367fffemwmosfDiKxyjGz"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// Verbatim from capture/session_get.json (post-turn: outcome + busy/idle).
		_, _ = w.Write([]byte(`{"data":{"id":"ses_dacd5367fffemwmosfDiKxyjGz","projectID":"564d","cost":0,"tokens":{"input":126,"output":12,"reasoning":0,"cache":{"read":0,"write":0}},"outcome":"succeeded","time":{"created":1796691642755,"updated":1796691644489,"busy":1796691643862,"idle":1796691644493},"title":"port-245-spike","location":{"directory":"/tmp/opencode/port-245-spike"}}}`))
	}
	got, err := c.SessionGetV2(ctx, info.ID)
	if err != nil {
		t.Fatalf("SessionGetV2: %v", err)
	}
	if got.Outcome != "succeeded" || got.Time.Idle != 1796691644493 {
		t.Fatalf("get = %+v", got)
	}

	// Missing session: typed 404 (spike: prompt_404.body shape).
	ts.handlers["GET /api/session/ses_missing0"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"_tag":"SessionNotFoundError","sessionID":"ses_missing0","message":"Session not found: ses_missing0"}`))
	}
	if _, err := c.SessionGetV2(ctx, "ses_missing0"); err == nil {
		t.Fatalf("missing session must error")
	}

	// Active map (spike: active_during.json — presence-only busy truth).
	ts.handlers["GET /api/session/active"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"ses_dacd5367fffemwmosfDiKxyjGz":{"type":"running"}}}`))
	}
	active, err := c.SessionActiveV2(ctx)
	if err != nil {
		t.Fatalf("SessionActiveV2: %v", err)
	}
	if a, ok := active["ses_dacd5367fffemwmosfDiKxyjGz"]; !ok || a.Type != "running" {
		t.Fatalf("active = %+v", active)
	}

	// Rename → 204.
	ts.handlers["PATCH /api/session/ses_dacd5367fffemwmosfDiKxyjGz"] = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}
	if err := c.SessionRenameV2(ctx, info.ID, "renamed"); err != nil {
		t.Fatalf("SessionRenameV2: %v", err)
	}
	if !strings.Contains(string(ts.lastBody), "renamed") {
		t.Fatalf("rename body: %s", ts.lastBody)
	}

	// Compact → the inbox compaction item (spike: compact.body shape).
	ts.handlers["POST /api/session/ses_dacd5367fffemwmosfDiKxyjGz/compact"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"id":"msg_compact245","sessionID":"ses_dacd5367fffemwmosfDiKxyjGz","time":{"created":1796691900000},"type":"compaction","payload":{},"delivery":"steer"}}`))
	}
	item, err := c.CompactV2(ctx, info.ID)
	if err != nil {
		t.Fatalf("CompactV2: %v", err)
	}
	if item.Type != "compaction" || item.ID != "msg_compact245" {
		t.Fatalf("item = %+v", item)
	}

	// Delete: hit 204, miss 404 typed → idempotent nil.
	ts.handlers["DELETE /api/session/ses_dacd5367fffemwmosfDiKxyjGz"] = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}
	if err := c.SessionDeleteV2(ctx, info.ID); err != nil {
		t.Fatalf("SessionDeleteV2 hit: %v", err)
	}
	ts.handlers["DELETE /api/session/ses_dacd5367fffemwmosfDiKxyjGz"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"_tag":"SessionNotFoundError","sessionID":"ses_dacd5367fffemwmosfDiKxyjGz","message":"Session not found"}`))
	}
	if err := c.SessionDeleteV2(ctx, info.ID); err != nil {
		t.Fatalf("SessionDeleteV2 miss must be idempotent (#2176 rule): %v", err)
	}
}

func TestSessionListV2_CursorPagination(t *testing.T) {
	ts := new245TestServer(t, "pw", true)
	ts.handlers["GET /api/session"] = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("cursor") != "" {
			// Second page: exhausted (empty next).
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[],"cursor":{"previous":"eyJwIj","next":null}}`))
			return
		}
		// First page: verbatim cursor shape from capture/session_list.json.
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"ses_dacd5367fffemwmosfDiKxyjGz","projectID":"564d","cost":0,"tokens":{"input":126,"output":12,"reasoning":0,"cache":{"read":0,"write":0}},"outcome":"succeeded","time":{"created":1796691642755,"updated":1796691644489,"busy":1796691643862,"idle":1796691644493},"title":"port-245-spike","location":{"directory":"/tmp/opencode/port-245-spike"}}],"cursor":{"previous":"eyJhIj","next":"eyJuIj"}}`))
	}
	c := NewClient(ts.server.URL, "pw", nil)
	page, err := c.SessionListV2(context.Background(), "")
	if err != nil {
		t.Fatalf("SessionListV2: %v", err)
	}
	if len(page.Sessions) != 1 || page.Cursor.Next != "eyJuIj" {
		t.Fatalf("page = %+v", page)
	}
	page2, err := c.SessionListV2(context.Background(), page.Cursor.Next)
	if err != nil {
		t.Fatalf("SessionListV2 page 2: %v", err)
	}
	if len(page2.Sessions) != 0 || page2.Cursor.Next != "" {
		t.Fatalf("page2 = %+v (exhaustion must be observable)", page2)
	}
}

func TestV2ErrorClassification_TagDiscriminant(t *testing.T) {
	err := classifyV2Error("GET /api/session/x", 404, []byte(`{"_tag":"SessionNotFoundError","message":"Session not found"}`))
	if err == nil {
		t.Fatalf("must error")
	}
	var snf *agent.SessionNotFoundError
	if !errorsAs(err, &snf) {
		t.Fatalf("404 SessionNotFoundError body must classify to the shared typed verdict, got: %v", err)
	}
	// Non-404 / other tags stay plain errors (readable, with the tag in text).
	err = classifyV2Error("POST /api/session/x/prompt", 409, []byte(`{"_tag":"ConflictError","resource":"msg_1","message":"id reuse"}`))
	if !strings.Contains(err.Error(), "ConflictError") {
		t.Fatalf("error should carry the tag for diagnosability: %v", err)
	}
}
