// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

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

// TestSessionStatusTracker_TreatsAllNonIdleAsBusy verifies that the
// agentd session tracker maps retry/error/compacting to "busy" (#753).
// The old code only stored "busy" and "idle", causing the secrets
// rotation restart decision to fire mid-turn for sessions in retry/
// error/compacting states.
func TestSessionStatusTracker_TreatsAllNonIdleAsBusy(t *testing.T) {
	tracker := newSessionStatusTracker()

	cases := []struct {
		status string
		want   string
	}{
		{"busy", "busy"},
		{"retry", "busy"},
		{"error", "busy"},
		{"compacting", "busy"},
		{"idle", "idle"},
	}

	for _, tc := range cases {
		props := json.RawMessage(`{"sessionID":"ses_1","status":{"type":"` + tc.status + `"}}`)
		tracker.handleSessionStatus(props)

		got, ok := tracker.statuses["ses_1"]
		assert.True(t, ok && got == tc.want,
			"status %q should map to %q, got %q (ok=%v)", tc.status, tc.want, got, ok)
		delete(tracker.statuses, "ses_1")
	}
}

// TestSessionStatusTracker_V2ExecutionLifecycleMarks pins the 2.x
// busy/idle vocabulary (#2238): V1's session.status pair becomes the
// session.execution.* family — started marks busy, every terminal
// outcome (succeeded/failed/interrupted) marks idle — through the wire
// seam's V2 lifecycle decoder over the 2.x data-payload envelope.
func TestSessionStatusTracker_V2ExecutionLifecycleMarks(t *testing.T) {
	tracker := newSessionStatusTracker()

	tracker.processEvent(`{"id":"evt_1","type":"session.execution.started","data":{"sessionID":"ses_v2"}}`)
	assert.Equal(t, "busy", tracker.get("ses_v2"), "execution.started is the 2.x turn START")

	for _, terminal := range []string{"succeeded", "failed", "interrupted"} {
		sid := "ses_" + terminal
		before := time.Now()
		tracker.processEvent(`{"id":"evt_t","type":"session.execution.` + terminal + `","data":{"sessionID":"` + sid + `"}}`)
		assert.Equal(t, "idle", tracker.get(sid),
			"execution.%s ends the live turn — every terminal outcome is idle", terminal)
		// The idle mark is OBSERVED idle (#1672 r2): the evidence clock
		// stamps, so a stale registry floor cannot re-busy it later.
		assert.True(t, tracker.observedIdleAfter(sid, before),
			"the %s idle mark must stamp idleObservedAt", terminal)
	}
}

// TestSessionStatusTracker_EnvelopeNormalization pins the dual-stack
// envelope: the SAME event delivered with its payload in `properties`
// (V1) or `data` (2.x) produces the SAME marks — the normalization the
// ABI translator's Parse performs, applied at the tracker's own parse
// so every properties-based decoder stays generation-neutral.
func TestSessionStatusTracker_EnvelopeNormalization(t *testing.T) {
	v1 := newSessionStatusTracker()
	v1.processEvent(`{"type":"session.status","properties":{"sessionID":"ses_n","status":{"type":"busy"}}}`)
	assert.Equal(t, "busy", v1.get("ses_n"), "V1 properties payload — unchanged pre-port behavior")

	v2 := newSessionStatusTracker()
	v2.processEvent(`{"id":"evt_n","type":"session.status","data":{"sessionID":"ses_n","status":{"type":"busy"}}}`)
	assert.Equal(t, "busy", v2.get("ses_n"), "2.x data payload — same event, same mark")

	v2Idle := newSessionStatusTracker()
	v2Idle.processEvent(`{"id":"evt_i","type":"session.execution.succeeded","data":{"sessionID":"ses_n"}}`)
	assert.Equal(t, "idle", v2Idle.get("ses_n"), "2.x lifecycle events decode from the data envelope")
}

// TestSessionStatusTracker_V2StepEndedUsage pins the 2.x per-step usage
// arm: session.step.ended carries the step's tokens directly in the
// data payload — prompt occupancy (input + cache read/write) and the
// #1342 activity stamp, mirroring the V1 step-finish-part path.
func TestSessionStatusTracker_V2StepEndedUsage(t *testing.T) {
	tracker := newSessionStatusTracker()
	tracker.set("ses_v2", "busy")

	tracker.processEvent(`{"id":"evt_s","type":"session.step.ended","data":{"sessionID":"ses_v2","assistantMessageID":"msg_a","finish":"stop","tokens":{"input":42,"output":3,"reasoning":0,"cache":{"read":10,"write":5}}}}`)

	assert.Equal(t, int64(57), tracker.getPromptTokens("ses_v2"),
		"input + cache.read + cache.write — the V1 accounting convention, unchanged on 2.x")
	prog, stalled := tracker.busyPartitions(30 * time.Second)
	assert.Contains(t, prog, "ses_v2")
	assert.Empty(t, stalled, "the usage-bearing step end is activity evidence")
}

// trackerWireRecorder captures the subscribe request's wire facts.
type trackerWireRecorder struct {
	path, method, accept, cache, authUser string
}

// serveSSE serves one SSE response carrying the given RAW framed
// blocks (each already a complete "data: …\n\n" or comment block — the
// caller frames), recording the request. The response ends after the
// blocks (scanner EOF ends connectAndRead cleanly).
func serveSSE(t *testing.T, rec *trackerWireRecorder, blocks ...string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.path = r.URL.Path
		rec.method = r.Method
		rec.accept = r.Header.Get("Accept")
		rec.cache = r.Header.Get("Cache-Control")
		rec.authUser, _, _ = r.BasicAuth()
		w.Header().Set("Content-Type", "text/event-stream")
		for _, b := range blocks {
			fmt.Fprint(w, b)
		}
	}))
}

// pinAgentAddr points the client seam at srv for the test's lifetime.
func pinAgentAddr(t *testing.T, srv *httptest.Server) {
	t.Helper()
	orig := getAgentAddr()
	t.Cleanup(func() { setAgentAddr(orig) })
	setAgentAddr(srv.URL)
}

// TestTrackerSubscribe_V1WireStaysByteIdentical is criterion 2's V1
// parity pin on the SUBSCRIPTION: an unpinned (V1) client's connectAndRead
// hits the pre-port route GET /event with the pre-port wire — method,
// Accept, Cache-Control, basic-auth username — and classifies a V1
// frame exactly as before (LEG 3: byte-identical V1 path).
func TestTrackerSubscribe_V1WireStaysByteIdentical(t *testing.T) {
	var rec trackerWireRecorder
	srv := serveSSE(t, &rec,
		"data: {\"type\":\"session.status\",\"properties\":{\"sessionID\":\"ses_v1\",\"status\":{\"type\":\"busy\"}}}\n\n")
	defer srv.Close()
	pinAgentAddr(t, srv)

	client := &OpenCodeClient{password: "pw", client: srv.Client()}
	tracker := newSessionStatusTracker()
	require.NoError(t, tracker.connectAndRead(context.Background(), client))

	assert.Equal(t, "/event", rec.path, "the V1 pin subscribes the pre-port route")
	assert.Equal(t, "GET", rec.method)
	assert.Equal(t, "text/event-stream", rec.accept)
	assert.Equal(t, "no-cache", rec.cache)
	assert.Equal(t, agentd.AuthUsername, rec.authUser)
	assert.Equal(t, "busy", tracker.get("ses_v1"), "the V1 frame classifies as pre-port")
}

// TestTrackerSubscribe_V2RouteAndFrames pins the V2 arm: a
// construction-pinned 2.x client subscribes GET /api/event and the
// tracker consumes 2.x frames — data-payload envelopes, heartbeat
// comments (skipped by the unchanged data:-only scanner), the
// execution lifecycle, and per-step usage.
func TestTrackerSubscribe_V2RouteAndFrames(t *testing.T) {
	var rec trackerWireRecorder
	srv := serveSSE(t, &rec,
		": heartbeat\n\n",
		"data: {\"id\":\"evt_1\",\"type\":\"server.connected\",\"data\":{\"stream\":\"uuid-1\"}}\n\n",
		"data: {\"id\":\"evt_2\",\"type\":\"session.execution.started\",\"data\":{\"sessionID\":\"ses_v2\"}}\n\n",
		"data: {\"id\":\"evt_3\",\"type\":\"session.step.ended\",\"data\":{\"sessionID\":\"ses_v2\",\"assistantMessageID\":\"msg_a\",\"finish\":\"stop\",\"tokens\":{\"input\":42,\"output\":3,\"reasoning\":0,\"cache\":{\"read\":10,\"write\":5}}}}\n\n",
		"data: {\"id\":\"evt_4\",\"type\":\"session.execution.succeeded\",\"data\":{\"sessionID\":\"ses_v2\"}}\n\n")
	defer srv.Close()
	pinAgentAddr(t, srv)

	client := (&OpenCodeClient{password: "pw", client: srv.Client()}).withServerGeneration(true)
	tracker := newSessionStatusTracker()
	require.NoError(t, tracker.connectAndRead(context.Background(), client))

	assert.Equal(t, "/api/event", rec.path, "the 2.x pin subscribes the V2 event route (spike §2)")
	assert.Equal(t, "text/event-stream", rec.accept)
	assert.Equal(t, agentd.AuthUsername, rec.authUser)
	assert.Equal(t, "idle", tracker.get("ses_v2"),
		"the execution lifecycle marked busy then idle across the 2.x frames")
	assert.Equal(t, int64(57), tracker.getPromptTokens("ses_v2"), "the 2.x step usage stamped occupancy")
}

// TestFetchLiveTurnRegistry_GenerationDispatch pins the status bridge
// (criterion 1's second half): the fetch dispatches on the client's
// construction-time generation pin — V1 wire GET /session/status
// byte-identically; the 2.x pin GET /api/session/active, presence
// rendered as the lane-6 live-turn word so sessionStatusSaysBusy (the
// #1672 floor's judge) keeps one vocabulary, and ABSENCE stays absence
// (idle sessions are simply not in the registry).
func TestFetchLiveTurnRegistry_GenerationDispatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/session/status":
			_ = json.NewEncoder(w).Encode(map[string]struct {
				Type string `json:"type"`
			}{"ses_a": {Type: "busy"}, "ses_b": {Type: "idle"}})
		case "/api/session/active":
			_, _ = fmt.Fprint(w, `{"data":{"ses_a":{"type":"running"}}}`)
		default:
			http.Error(w, "unexpected route "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer srv.Close()
	pinAgentAddr(t, srv)

	// V1 arm: the five-value registry, byte-identical.
	v1 := &OpenCodeClient{password: "pw", client: srv.Client()}
	reg, err := fetchLiveTurnRegistry(context.Background(), v1)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"ses_a": "busy", "ses_b": "idle"}, reg)

	// V2 arm: the active map — presence → "busy", absence = not in the map.
	v2 := (&OpenCodeClient{password: "pw", client: srv.Client()}).withServerGeneration(true)
	reg, err = fetchLiveTurnRegistry(context.Background(), v2)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"ses_a": "busy"}, reg,
		"the active map renders presence as the lane-6 live-turn word; ses_b (idle) is absent")
	assert.True(t, sessionStatusSaysBusy(reg["ses_a"]),
		"the rendered word must floor through the lane-6 table — an unknown word would read as NOT busy and kill the #1672 floor")
}

// TestOpenCodeClient_GetSessionActiveMap_HTMLShellIsAnError pins the
// port's silent-200 trap on the V2 twin (spike §1: dead routes answer
// the web-app HTML shell with 200): a non-JSON body is a LOUD decode
// error, never an empty-registry success (the #1848 sessions_ok
// discipline — a swallowed error would render as authoritative
// "nothing busy").
func TestOpenCodeClient_GetSessionActiveMap_HTMLShellIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, "<!doctype html><html><body>shell</body></html>")
	}))
	defer srv.Close()
	pinAgentAddr(t, srv)

	client := (&OpenCodeClient{password: "pw", client: srv.Client()}).withServerGeneration(true)
	_, err := client.GetSessionActiveMap(context.Background())
	require.Error(t, err, "the HTML shell must decode-fail loudly, not silently empty")
}
