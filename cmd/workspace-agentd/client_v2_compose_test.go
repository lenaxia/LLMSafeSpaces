// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// client_v2_compose_test.go — the statusz 3-way compose's 2.x legs
// (#2234 consumer 1/4, the 2.4.5 port). The tracker's statusz render
// composes THREE live-turn inputs — the SSE-tracked statuses, the
// harness live-turn registry, and the session list. The 2.x arm reads
// one GET /api/session page (50 rows, the listSessionsV2 precedent), so
// a workspace with more than 50 sessions renders only the first page's
// session facts. Deliberate (the statusz compose is a liveness view,
// not an inventory; the busy vocabulary lives on the SSE marks and the
// registry floor, both unbounded) — the fixtures stay under the page
// bound. The pins cover the session/provider legs the compose fetches
// (session list, connected providers, configured count, model context
// window, health) and the whole compose through the real handler.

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

// composeFactServer serves the 2.x compose wire (GET /api/info,
// /api/provider, /api/model, /api/session, /api/session/active) for
// one set of facts. hits records every path served.
type composeFactServer struct {
	srv  *httptest.Server
	hits map[string]int
}

// parityFacts is the set of facts the server serves.
type parityFacts struct {
	version    string // info version string
	connected  string // the one connected provider id
	modelID    string // the one model
	contextWin int64  // its context window
	sesBusy    string // the busy session id
	sesIdle    string // the idle session id (title-less in the list — the title-fallback leg)
	title      string // the idle session's real title (via the per-session GET)
	tokens     int64  // the step-usage occupancy the usage event carries (input+cache read/write)
}

func newComposeFactServer(t *testing.T, f parityFacts) *composeFactServer {
	t.Helper()
	s := &composeFactServer{hits: map[string]int{}}
	mux := http.NewServeMux()
	writeJSON := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, body)
	}
	record := func(path string) { s.hits[path]++ }

	sessionRows := fmt.Sprintf(
		`[{"id":%q,"title":%q,"tokens":{"input":42,"output":3,"reasoning":0,"cache":{"read":10,"write":5}},"model":{"id":%q}},{"id":%q,"tokens":{"input":1,"output":1,"reasoning":0,"cache":{"read":0,"write":0}}}]`,
		f.sesBusy, "busy lane", f.modelID, f.sesIdle)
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

// TestStatuszCompose_V2Render pins the whole compose: the facts served
// through the 2.x wire, the tracker fed the 2.x event dialect for one
// turn lifecycle, render through the REAL statusz handler — health,
// readiness, connected, configured count, the full session rows (list +
// title fallback + SSE busy mark + registry floor + per-session context
// occupancy + model), active count, sessions_ok, and the context window.
func TestStatuszCompose_V2Render(t *testing.T) {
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

	v2Srv := newComposeFactServer(t, f)
	v2Tracker := newSessionStatusTracker()
	v2Tracker.processEvent(`{"id":"evt_1","type":"session.execution.started","data":{"sessionID":"` + f.sesBusy + `"}}`)
	v2Tracker.processEvent(`{"id":"evt_2","type":"session.step.ended","data":{"sessionID":"` + f.sesBusy + `","assistantMessageID":"msg_a","finish":"stop","tokens":{"input":42,"output":3,"reasoning":0,"cache":{"read":10,"write":5}}}}`)
	v2 := renderStatusz(t, v2Srv, &OpenCodeClient{password: "pw", client: v2Srv.srv.Client()}, v2Tracker)

	assert.True(t, v2.Healthy)
	assert.Equal(t, f.version, v2.AgentVersion, "the version string rides the info route")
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
	require.NotNil(t, v2.SessionsOK)
	assert.True(t, *v2.SessionsOK, "the session-list authority signal")
	require.NotNil(t, v2.Context)
	assert.Equal(t, f.contextWin, v2.Context.TotalTokens)
	assert.Equal(t, 1, v2.SessionsActive)

	// The wire legs actually ran on the 2.x route set. /api/model is
	// hit TWICE per render — the configured-count leg and the
	// context-window leg each fetch their own copy (no shared cache).
	for _, p := range []string{"/api/info", "/api/provider", "/api/session", "/api/session/active", "/api/session/" + f.sesIdle} {
		assert.Equal(t, 1, v2Srv.hits[p], "the 2.x lane hit %s", p)
	}
	assert.Equal(t, 2, v2Srv.hits["/api/model"], "the count + window legs each fetched the catalog")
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

	client := &OpenCodeClient{password: "pw", client: srv.Client()}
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
	srv := newComposeFactServer(t, parityFacts{
		version: "2.4.5", connected: "prov_a", modelID: "model_x", contextWin: 128000,
		sesBusy: "ses_a", sesIdle: "ses_b", title: "b title",
	})
	pinAgentAddr(t, srv.srv)
	client := &OpenCodeClient{password: "pw", client: srv.srv.Client()}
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
