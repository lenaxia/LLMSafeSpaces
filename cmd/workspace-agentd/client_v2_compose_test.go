// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// client_v2_compose_test.go — the statusz 3-way compose's V2 legs
// (#2234 consumer 1/4, the 2.4.5 port). The tracker's statusz render
// composes THREE live-turn inputs — the SSE-tracked statuses, the
// harness live-turn registry, and the session list — and the parity
// claim (#2238 review: the docs-truth advisory) is FIRST-PAGE-BOUND:
// a 2.x-pinned client fed the SAME FACTS through the 2.x wire shapes
// renders the SAME statusz output the V1 wire renders FOR THE FIRST
// PAGE — the 2.x arm reads one GET /api/session page (50 rows, the
// listSessionsV2 precedent; V1 silently capped at 100), so a
// workspace with more than 50 sessions renders FEWER session facts
// on 2.x than V1 would. Deliberate (the statusz compose is a liveness
// view, not an inventory; the busy vocabulary lives on the SSE marks
// and the registry floor, both unbounded) — the parity pin's fixtures
// stay under the page bound. The row also pins the session/provider
// legs the compose fetches (session list, connected providers,
// configured count, model context window, health) — and criterion 1
// pins the whole compose: same facts, both dialects, the same statusz
// render (LEG 3's dual-stack parity, the seam's freeze legs' sibling
// pin). The V1 legs' byte-identity is pinned by the route recorder:
// an unpinned client touches exactly the pre-port route set, never
// an /api/* route.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// composeFactServer serves one generation's compose wire: the V1 route
// set (GET /global/health, /provider, /config/providers, /session,
// /session/status) or the 2.x set (GET /api/info, /api/provider,
// /api/model, /api/session, /api/session/active) — both carrying the
// SAME FACTS (the parity pin's premise: same harness truth, two wire
// dialects). hits records every path served, in order.
type composeFactServer struct {
	srv  *httptest.Server
	hits map[string]int
	v2   bool
}

// parityFacts is the one set of facts both dialects serve.
type parityFacts struct {
	version    string // health/info version string
	connected  string // the one connected provider id
	modelID    string // the one model
	contextWin int64  // its context window
	sesBusy    string // the busy session id
	sesIdle    string // the idle session id (title-less in the list — the title-fallback leg)
	title      string // the idle session's real title (via the per-session GET)
	tokens     int64  // the step-usage occupancy both usage events carry (input+cache read/write)
}

func newComposeFactServer(t *testing.T, v2 bool, f parityFacts) *composeFactServer {
	t.Helper()
	s := &composeFactServer{hits: map[string]int{}, v2: v2}
	mux := http.NewServeMux()
	writeJSON := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, body)
	}
	record := func(path string) { s.hits[path]++ }

	// The session rows both lists carry (identical fields; only the
	// envelope differs — V1 bare array, 2.x {data, cursor}).
	sessionRows := fmt.Sprintf(
		`[{"id":%q,"title":%q,"tokens":{"input":42,"output":3,"reasoning":0,"cache":{"read":10,"write":5}},"model":{"id":%q}},{"id":%q,"tokens":{"input":1,"output":1,"reasoning":0,"cache":{"read":0,"write":0}}}]`,
		f.sesBusy, "busy lane", f.modelID, f.sesIdle)
	if !v2 {
		mux.HandleFunc("/global/health", func(w http.ResponseWriter, r *http.Request) {
			record("/global/health")
			writeJSON(w, fmt.Sprintf(`{"healthy":true,"version":%q}`, f.version))
		})
		mux.HandleFunc("/provider", func(w http.ResponseWriter, r *http.Request) {
			record("/provider")
			writeJSON(w, fmt.Sprintf(`{"connected":[%q]}`, f.connected))
		})
		mux.HandleFunc("/config/providers", func(w http.ResponseWriter, r *http.Request) {
			record("/config/providers")
			writeJSON(w, fmt.Sprintf(`{"providers":[{"id":%q,"models":{%q:{"id":%q,"limit":{"context":%d}}}}]}`,
				f.connected, f.modelID, f.modelID, f.contextWin))
		})
		mux.HandleFunc("/session", func(w http.ResponseWriter, r *http.Request) {
			record("/session")
			writeJSON(w, sessionRows)
		})
		mux.HandleFunc("/session/"+f.sesIdle, func(w http.ResponseWriter, r *http.Request) {
			record("/session/" + f.sesIdle)
			writeJSON(w, fmt.Sprintf(`{"title":%q}`, f.title))
		})
		mux.HandleFunc("/session/status", func(w http.ResponseWriter, r *http.Request) {
			record("/session/status")
			writeJSON(w, fmt.Sprintf(`{%q:{"type":"busy"}}`, f.sesBusy))
		})
	} else {
		mux.HandleFunc("/api/info", func(w http.ResponseWriter, r *http.Request) {
			record("/api/info")
			writeJSON(w, fmt.Sprintf(`{"version":%q,"pid":1}`, f.version))
		})
		mux.HandleFunc("/api/provider", func(w http.ResponseWriter, r *http.Request) {
			record("/api/provider")
			writeJSON(w, fmt.Sprintf(`{"location":{"directory":"/w"},"data":[{"id":%q}]}`, f.connected))
		})
		mux.HandleFunc("/api/model", func(w http.ResponseWriter, r *http.Request) {
			record("/api/model")
			writeJSON(w, fmt.Sprintf(`{"location":{"directory":"/w"},"data":[{"id":%q,"modelID":%q,"providerID":%q,"limit":{"context":%d,"output":4096}}]}`,
				f.connected+"/"+f.modelID, f.modelID, f.connected, f.contextWin))
		})
		mux.HandleFunc("/api/session", func(w http.ResponseWriter, r *http.Request) {
			record("/api/session")
			writeJSON(w, `{"data":`+sessionRows+`,"cursor":{"previous":null,"next":null}}`)
		})
		mux.HandleFunc("/api/session/"+f.sesIdle, func(w http.ResponseWriter, r *http.Request) {
			record("/api/session/" + f.sesIdle)
			writeJSON(w, fmt.Sprintf(`{"data":{"id":%q,"title":%q}}`, f.sesIdle, f.title))
		})
		mux.HandleFunc("/api/session/active", func(w http.ResponseWriter, r *http.Request) {
			record("/api/session/active")
			writeJSON(w, fmt.Sprintf(`{"data":{%q:{"type":"running"}}}`, f.sesBusy))
		})
	}
	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

// renderStatusz drives the REAL statusz handler (buildStatuszHandler —
// the production compose path, never a re-implementation) once against
// the pinned server + client + tracker, and decodes the typed
// response. busyTruth stays nil (no authority: the bare tracker
// compose — the authority leg is the #1574 fold's, generation-neutral
// by construction).
func renderStatusz(t *testing.T, s *composeFactServer, client *OpenCodeClient, tracker *sessionStatusTracker) agentd.StatuszResponse {
	t.Helper()
	pinAgentAddr(t, s.srv)
	cache := &providerCache{}
	handler := buildStatuszHandler(client, cache, tracker, nil, newMemoryPressureMonitor(),
		time.Now(), "", sysMetricsSource{}, nil, nil, nil, nil, nil, nil)
	req := httptest.NewRequest("GET", "/v1/statusz", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, "statusz always renders (the D10 failure mode is one layer above)")
	var resp agentd.StatuszResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	return resp
}

// TestStatuszCompose_V2ParityPin is criterion 1's pin: the SAME facts
// served through the V1 wire and through the 2.x wire, the tracker fed
// each generation's event dialect for the same turn lifecycle, render
// through the REAL statusz handler — and the compose-owned output must
// be IDENTICAL: health, readiness, connected, configured count, the
// full session rows (list + title fallback + SSE busy mark + registry
// floor + per-session context occupancy + model), active count,
// sessions_ok, and the context window.
func TestStatuszCompose_V2ParityPin(t *testing.T) {
	f := parityFacts{
		version:    "2.4.5",
		connected:  "anthropic",
		modelID:    "glm-4.6",
		contextWin: 200000,
		sesBusy:    "ses_parity_busy",
		sesIdle:    "ses_parity_idle",
		title:      "the idle lane's real title",
		tokens:     57,
	}

	// --- V1 lane: the pre-port wire end to end ---
	v1Srv := newComposeFactServer(t, false, f)
	v1Tracker := newSessionStatusTracker()
	v1Tracker.processEvent(`{"type":"session.status","properties":{"sessionID":"` + f.sesBusy + `","status":{"type":"busy"}}}`)
	v1Tracker.processEvent(`{"type":"message.part.updated","properties":{"sessionID":"` + f.sesBusy + `","part":{"type":"step-finish","tokens":{"input":42,"cache":{"read":10,"write":5}}}}}`)
	v1 := renderStatusz(t, v1Srv, &OpenCodeClient{password: "pw", client: v1Srv.srv.Client()}, v1Tracker)

	// --- 2.x lane: the same facts, the 2.x wire + event dialect ---
	v2Srv := newComposeFactServer(t, true, f)
	v2Tracker := newSessionStatusTracker()
	v2Tracker.processEvent(`{"id":"evt_1","type":"session.execution.started","data":{"sessionID":"` + f.sesBusy + `"}}`)
	v2Tracker.processEvent(`{"id":"evt_2","type":"session.step.ended","data":{"sessionID":"` + f.sesBusy + `","assistantMessageID":"msg_a","finish":"stop","tokens":{"input":42,"output":3,"reasoning":0,"cache":{"read":10,"write":5}}}}`)
	v2 := renderStatusz(t, v2Srv, (&OpenCodeClient{password: "pw", client: v2Srv.srv.Client()}).withServerGeneration(true), v2Tracker)

	// The compose-owned fields — identical.
	assert.Equal(t, v1.Healthy, v2.Healthy, "health verdict: the info route answers what /global/health answered")
	assert.Equal(t, v1.AgentVersion, v2.AgentVersion, "the version string survives the route change")
	assert.Equal(t, v1.Ready, v2.Ready, "ready = healthy && connected>0")
	assert.Equal(t, v1.Connected, v2.Connected, "the connected provider set")
	assert.Equal(t, v1.ProvidersConfigured, v2.ProvidersConfigured, "the configured-provider count")
	assert.Equal(t, v1.Sessions, v2.Sessions, "the FULL session rows: list, title fallback, SSE busy mark, registry floor, context occupancy, model")
	assert.Equal(t, v1.SessionsActive, v2.SessionsActive, "the busy count")
	require.NotNil(t, v1.SessionsOK)
	require.NotNil(t, v2.SessionsOK)
	assert.Equal(t, *v1.SessionsOK, *v2.SessionsOK, "the session-list authority signal")
	require.NotNil(t, v1.Context)
	require.NotNil(t, v2.Context)
	assert.Equal(t, v1.Context.TotalTokens, v2.Context.TotalTokens, "the model context window")

	// And the non-trivial values are actually non-zero — the pin must
	// not pass vacuously (an all-zero compose would trivially equal).
	assert.True(t, v2.Healthy)
	assert.True(t, v2.Ready)
	assert.Equal(t, []string{f.connected}, v2.Connected)
	assert.Equal(t, 1, v2.ProvidersConfigured)
	require.Len(t, v2.Sessions, 2)
	assert.Equal(t, f.sesBusy, v2.Sessions[0].ID)
	assert.Equal(t, "busy", v2.Sessions[0].Status, "SSE mark + registry floor compose to busy")
	assert.Equal(t, f.tokens, v2.Sessions[0].ContextUsed, "the step-usage occupancy stamped through session.step.ended")
	assert.Equal(t, "busy lane", v2.Sessions[0].Title)
	assert.Equal(t, f.modelID, v2.Sessions[0].Model)
	assert.Equal(t, f.title, v2.Sessions[1].Title, "the title-less 2.x list row resolved via GET /api/session/{id}")
	assert.Equal(t, "idle", v2.Sessions[1].Status)
	assert.Equal(t, f.contextWin, v2.Context.TotalTokens)
	assert.Equal(t, 1, v2.SessionsActive)

	// The wire legs actually ran on each generation's OWN route set.
	// /config/providers and /api/model are hit TWICE per render — the
	// configured-count leg and the context-window leg each fetch their
	// own copy (the pre-port V1 posture, unchanged: no shared cache was
	// introduced by the port).
	for _, p := range []string{"/global/health", "/provider", "/session", "/session/status", "/session/" + f.sesIdle} {
		assert.Equal(t, 1, v1Srv.hits[p], "the V1 lane hit %s", p)
	}
	assert.Equal(t, 2, v1Srv.hits["/config/providers"], "the V1 count + window legs each fetched the catalog")
	for _, p := range []string{"/api/info", "/api/provider", "/api/session", "/api/session/active", "/api/session/" + f.sesIdle} {
		assert.Equal(t, 1, v2Srv.hits[p], "the 2.x lane hit %s", p)
	}
	assert.Equal(t, 2, v2Srv.hits["/api/model"], "the 2.x count + window legs each fetched the catalog (the V1 fetch posture)")
}

// TestStatuszCompose_V1RouteSetUnchanged is criterion 3's pin on the
// compose legs: the V1 (unpinned) client renders the SAME statusz
// through the V1 route set — and NEVER touches an /api/* route (LEG 3:
// the V1 wire path stays byte-identical, zero 2.x probe traffic; the
// strict single-wire-call discipline the seam's loopback pins hold on
// the agentd side too).
func TestStatuszCompose_V1RouteSetUnchanged(t *testing.T) {
	f := parityFacts{
		version:    "1.18.35",
		connected:  "anthropic",
		modelID:    "glm-4.6",
		contextWin: 200000,
		sesBusy:    "ses_v1_busy",
		sesIdle:    "ses_v1_idle",
		title:      "idle title",
	}
	srv := newComposeFactServer(t, false, f)
	tracker := newSessionStatusTracker()
	tracker.processEvent(`{"type":"session.status","properties":{"sessionID":"` + f.sesBusy + `","status":{"type":"busy"}}}`)

	resp := renderStatusz(t, srv, &OpenCodeClient{password: "pw", client: srv.srv.Client()}, tracker)
	assert.True(t, resp.Healthy)
	assert.True(t, resp.Ready)
	assert.Equal(t, []string{f.connected}, resp.Connected)
	assert.Equal(t, 1, resp.ProvidersConfigured)
	require.Len(t, resp.Sessions, 2)
	assert.Equal(t, "busy", resp.Sessions[0].Status)
	assert.Equal(t, f.title, resp.Sessions[1].Title)
	assert.Equal(t, f.contextWin, resp.Context.TotalTokens)
	// The unpinned client never touched a 2.x route: the server's 2.x
	// handlers were never even REGISTERED on this mux, and every V1 leg
	// hit exactly once (the catalog twice — count + window, the
	// pre-port fetch posture).
	for _, p := range []string{"/global/health", "/provider", "/session", "/session/status", "/session/" + f.sesIdle} {
		assert.Equal(t, 1, srv.hits[p], "the V1 lane hit %s exactly once", p)
	}
	assert.Equal(t, 2, srv.hits["/config/providers"])
}

// TestOpenCodeClient_ComposeLegs_HTMLShellIsLoud pins the port's
// silent-200 trap on every compose V2 leg (spike §1: dead routes answer
// the web-app HTML shell with 200): a non-JSON 200 body is a LOUD
// error on every fetching leg — never a decodable-empty success (the
// #1848 discipline: a swallowed shell would render an authoritative
// not-ready/no-sessions/zero-window statusz).
func TestOpenCodeClient_ComposeLegs_HTMLShellIsLoud(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, "<!doctype html><html><body>shell</body></html>")
	}))
	defer srv.Close()
	pinAgentAddr(t, srv)

	client := (&OpenCodeClient{password: "pw", client: srv.Client()}).withServerGeneration(true)
	ctx := context.Background()

	_, _, err := client.IsHealthy(ctx)
	assert.Error(t, err, "the info shell must decode-fail loudly — the watchdog restarts on error, not on a false healthy")

	_, err = client.ConnectedProviders(ctx)
	assert.Error(t, err, "the provider shell must error — never a decodable-empty catalog (would render every pod not-ready)")

	_, err = client.ConfiguredProviderCount(ctx)
	assert.Error(t, err, "the model-catalog shell must error — never a decodable-zero count")

	_, err = client.ListSessions(ctx)
	assert.Error(t, err, "the session-list shell must error — sessions_ok must fall, never launder an empty list")

	assert.Zero(t, client.ModelContextLimit(ctx, "any", ""), "the display-value leg fail-opens to 0 by contract (V1 posture unchanged)")
}

// TestOpenCodeClient_ComposeLegs_V2Decodings pins each V2 arm's
// decoding against the 2.4.5 wire shapes (the spec + spike fixtures):
// the {data} envelopes, the verbatim field names, the presence-only
// semantics. The parity pin above covers the composed output; this
// pins the arms individually so a failure names its leg.
func TestOpenCodeClient_ComposeLegs_V2Decodings(t *testing.T) {
	srv := newComposeFactServer(t, true, parityFacts{
		version: "2.4.5", connected: "prov_a", modelID: "model_x", contextWin: 128000,
		sesBusy: "ses_a", sesIdle: "ses_b", title: "b title",
	})
	pinAgentAddr(t, srv.srv)
	client := (&OpenCodeClient{password: "pw", client: srv.srv.Client()}).withServerGeneration(true)
	ctx := context.Background()

	healthy, version, err := client.IsHealthy(ctx)
	require.NoError(t, err)
	assert.True(t, healthy)
	assert.Equal(t, "2.4.5", version)

	connected, err := client.ConnectedProviders(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"prov_a"}, connected)

	configured, err := client.ConfiguredProviderCount(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, configured, "distinct providerIDs in the catalog")

	sessions, err := client.ListSessions(ctx)
	require.NoError(t, err)
	require.Len(t, sessions, 2)
	assert.Equal(t, "ses_a", sessions[0].ID)
	assert.Equal(t, "busy lane", sessions[0].Title)
	assert.Equal(t, "model_x", sessions[0].Model)
	require.NotNil(t, sessions[0].Tokens)
	assert.Equal(t, int64(42), sessions[0].Tokens.Input)
	assert.Equal(t, int64(10), sessions[0].Tokens.CacheRead)
	assert.Equal(t, "b title", sessions[1].Title, "the title-fallback leg resolved through the {data} envelope")

	assert.Equal(t, int64(128000), client.ModelContextLimit(ctx, "model_x", ""))
	assert.Equal(t, int64(128000), client.ModelContextLimit(ctx, "model_x", "prov_a"), "the providerID filter narrows to the right row")
	assert.Zero(t, client.ModelContextLimit(ctx, "model_missing", ""), "an absent model fail-opens 0 (display contract)")
}
