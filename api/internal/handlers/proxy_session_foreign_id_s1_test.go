// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// Session anti-entropy S1 (01-root-cause.md §5): the 55 class-A ghost
// rows — 32-hex pi-format ids a 2.x opencode pod can never hold — get a
// definitive verdict. The PRODUCTION reconcile pass and hard-delete flow
// run through the REAL opencode.Adapter against an httptest server that
// replays the wire recorded live from opencode 2.5.1: 400
// InvalidRequestError (kind Params, at ["sessionID"]) for non-ses ids,
// the tagged 404 for unknown ses_ ids.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	promtestutil "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/api/internal/services/sessionindex"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
)

const recorded251ForeignIDBody = `{"_tag":"InvalidRequestError","message":"Expected a string starting with \"ses\"\n  at [\"sessionID\"]","kind":"Params"}`

// wire251 replays the 2.5.1 session routes for a fixed live set. fail,
// when set, answers every by-ID route with that status (the
// indeterminate pins).
type wire251 struct {
	mu        sync.Mutex
	live      map[string]bool
	fail      int
	foreignID map[string]int // "METHOD id" → count of Params-400 answers
}

func (s *wire251) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/api/info" {
		_, _ = w.Write([]byte(`{"version":"2.5.1","pid":1,"urls":["x"],"paths":{"tmp":"t"},"capabilities":{"persistentPty":true}}`))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.URL.Path == "/api/session" && r.Method == http.MethodGet {
		var b strings.Builder
		b.WriteString(`{"data":[`)
		first := true
		for id := range s.live {
			if !first {
				b.WriteString(",")
			}
			first = false
			fmt.Fprintf(&b, `{"id":%q,"projectID":"p","title":"x","cost":0,"time":{"created":1,"updated":1}}`, id)
		}
		b.WriteString(`],"cursor":{"previous":null,"next":null}}`)
		_, _ = w.Write([]byte(b.String()))
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/api/session/")
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"_tag":"RouteNotFound"}`))
		return
	}
	id, sub, _ := strings.Cut(rest, "/")
	if s.fail != 0 {
		w.WriteHeader(s.fail)
		_, _ = w.Write([]byte(`{"_tag":"UnknownError","message":"upstream"}`))
		return
	}
	if !strings.HasPrefix(id, "ses") {
		s.foreignID[r.Method+" "+id]++
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(recorded251ForeignIDBody))
		return
	}
	if !s.live[id] {
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprintf(w, `{"_tag":"SessionNotFoundError","sessionID":%q,"message":"Session not found: %s"}`, id, id)
		return
	}
	switch {
	case r.Method == http.MethodDelete && sub == "":
		delete(s.live, id)
		w.WriteHeader(http.StatusNoContent)
	case sub == "message":
		_, _ = w.Write([]byte(`{"data":[],"cursor":{"previous":null,"next":null}}`))
	case sub == "":
		_, _ = fmt.Fprintf(w, `{"data":{"id":%q,"projectID":"p","title":"x","cost":0,"time":{"created":1,"updated":1}}}`, id)
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"_tag":"RouteNotFound"}`))
	}
}

// s1Handler wires a ProxyHandler whose adapter is the REAL opencode
// adapter pointed at the replayed 2.5.1 wire.
func s1Handler(t *testing.T, wire *wire251) (*ProxyHandler, *mockSessionIndex) {
	t.Helper()
	srv := httptest.NewServer(wire)
	t.Cleanup(srv.Close)
	host, portStr, ok := strings.Cut(strings.TrimPrefix(srv.URL, "http://"), ":")
	require.True(t, ok)
	port, err := strconv.Atoi(portStr)
	require.NoError(t, err)

	h := newProxyHandlerForAdapterTest(t)
	idx := newMockSessionIndex()
	idx.dropOnDelete = true
	h.sessionIndex = idx
	h.adapter = opencode.NewAdapter(
		func(context.Context, string) (string, error) { return "pw", nil },
		&staticPodIPForPodSession{ip: host},
		zap.NewNop(),
		opencode.WithAdapterHTTPClient(srv.Client()),
		opencode.WithAdapterPort(port),
	)
	return h, idx
}

func newWire251(live ...string) *wire251 {
	w := &wire251{live: map[string]bool{}, foreignID: map[string]int{}}
	for _, id := range live {
		w.live[id] = true
	}
	return w
}

func hexRows(idx *mockSessionIndex, workspaceID string) int {
	rows, _ := idx.ListByWorkspace(context.Background(), workspaceID)
	n := 0
	for _, r := range rows {
		if !strings.HasPrefix(r.InternalID, "ses") {
			n++
		}
	}
	return n
}

// Criterion 1: the 74/75 snapshot (8 live, 55 hex count-zero rows, 11
// history-bearing ses_ rows the harness reports gone) converges to 0 hex
// rows within 2 passes once the spawn-window grace lapses. Inside the
// grace no hex row is touched.
func TestS1_HexGhostSnapshot_ConvergesWithinTwoPassesPlusGrace(t *testing.T) {
	live := make([]string, 8)
	for i := range live {
		live[i] = fmt.Sprintf("ses_live%02d", i)
	}
	wire := newWire251(live...)
	h, idx := s1Handler(t, wire)
	for _, id := range live {
		idx.seedRowCounted("ws-1", id, 5)
	}
	fresh := time.Now()
	for i := 0; i < 55; i++ {
		idx.seedRow("ws-1", fmt.Sprintf("%032x", i+1))
	}
	idx.mu.Lock()
	for i := range idx.rows["ws-1"] {
		idx.rows["ws-1"][i].CreatedAt = &fresh
	}
	idx.mu.Unlock()
	for i := 0; i < 11; i++ {
		idx.seedRowCounted("ws-1", fmt.Sprintf("ses_dec26sub%02d", i), 40)
	}

	// Inside the grace: two passes, nothing reaped.
	runReconcile(t, h, "ws-1")
	runReconcile(t, h, "ws-1")
	require.Equal(t, 55, hexRows(idx, "ws-1"), "the spawn-window grace shelters fresh rows")

	// The grace lapses.
	lapsed := time.Now().Add(-16 * time.Minute)
	idx.mu.Lock()
	for i := range idx.rows["ws-1"] {
		if idx.rows["ws-1"][i].CreatedAt != nil {
			idx.rows["ws-1"][i].CreatedAt = &lapsed
		}
	}
	idx.mu.Unlock()

	reaped0 := promtestutil.ToFloat64(sessionindex.ReconcileOutcomeForTest("reaped"))
	deferred0 := promtestutil.ToFloat64(sessionindex.ReconcileOutcomeForTest("reap_deferred_probe"))
	passes := 0
	for passes < 2 && hexRows(idx, "ws-1") > 0 {
		runReconcile(t, h, "ws-1")
		passes++
	}
	assert.Equal(t, 0, hexRows(idx, "ws-1"), "every hex ghost reaped within 2 post-grace passes (took %d)", passes)
	assert.Equal(t, float64(55), promtestutil.ToFloat64(sessionindex.ReconcileOutcomeForTest("reaped"))-reaped0)
	assert.Equal(t, float64(0), promtestutil.ToFloat64(sessionindex.ReconcileOutcomeForTest("reap_deferred_probe"))-deferred0,
		"no hex row defers: the probe's verdict is definitive")

	wire.mu.Lock()
	probed := 0
	for k := range wire.foreignID {
		if strings.HasPrefix(k, "GET ") {
			probed++
		}
	}
	wire.mu.Unlock()
	assert.Equal(t, 55, probed, "every reap was confirmed by a by-ID probe on the recorded wire")

	rows, _ := idx.ListByWorkspace(context.Background(), "ws-1")
	assert.Len(t, rows, 8+11, "live rows and the history rows (S5's scope) are untouched")
	for _, id := range live {
		assert.False(t, idx.deletedTree["ws-1/"+id], "a live session is never reaped: %s", id)
	}
}

// Criterion 2: DELETE /sessions/<hex> answers 204 and tombstones the row.
func TestS1_DeleteHexSession_204AndTombstones(t *testing.T) {
	const hex = "272e82a95f974050bf88ba3a04fed702"
	wire := newWire251("ses_live00")
	h, idx := s1Handler(t, wire)
	idx.seedRow("ws-1", hex)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.DELETE("/api/v1/workspaces/:id/sessions/:sessionId", h.DeleteSession)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/api/v1/workspaces/ws-1/sessions/"+hex, nil))

	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	assert.Equal(t, 1, wire.foreignID["DELETE "+hex], "the delete reached the harness and got the recorded 400")
	assert.True(t, h.state().IsSessionDeleted(context.Background(), "ws-1", hex), "the wsstate tombstone is written")
	assert.True(t, idx.markedDeleted["ws-1/"+hex], "the durable death mark is written")
	assert.True(t, idx.deletedTree["ws-1/"+hex], "the index row is removed")
	assert.Equal(t, 0, hexRows(idx, "ws-1"))
}

// Criterion 3 (pin): a 5xx or a transport failure stays indeterminate —
// the reconcile pass defers (never reaps) and the REST delete is a 502
// with no tombstone.
func TestS1_TransportAnd5xx_StayIndeterminate(t *testing.T) {
	const hex = "272e82a95f974050bf88ba3a04fed702"
	for _, tc := range []struct {
		name string
		fail int
		dead bool
	}{
		{name: "500", fail: http.StatusInternalServerError},
		{name: "503", fail: http.StatusServiceUnavailable},
		{name: "transport", dead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := newWire251("ses_live00")
			wire.fail = tc.fail
			srv := httptest.NewServer(wire)
			host, portStr, _ := strings.Cut(strings.TrimPrefix(srv.URL, "http://"), ":")
			port, _ := strconv.Atoi(portStr)
			hc := srv.Client()
			if tc.dead {
				// The pod answers its generation probe and the list,
				// then every by-ID route fails at the transport.
				hc = &http.Client{Transport: deadSessionRoutes{inner: hc.Transport}}
			}
			defer srv.Close()

			h := newProxyHandlerForAdapterTest(t)
			idx := newMockSessionIndex()
			idx.dropOnDelete = true
			h.sessionIndex = idx
			h.adapter = opencode.NewAdapter(
				func(context.Context, string) (string, error) { return "pw", nil },
				&staticPodIPForPodSession{ip: host},
				zap.NewNop(),
				opencode.WithAdapterHTTPClient(hc),
				opencode.WithAdapterPort(port),
			)
			idx.seedRow("ws-1", "ses_live00")
			idx.seedRow("ws-1", hex)

			{
				reaped0 := promtestutil.ToFloat64(sessionindex.ReconcileOutcomeForTest("reaped"))
				deferred0 := promtestutil.ToFloat64(sessionindex.ReconcileOutcomeForTest("reap_deferred_probe"))
				for i := 0; i < 4; i++ {
					runReconcile(t, h, "ws-1")
				}
				assert.Equal(t, 1, hexRows(idx, "ws-1"), "an indeterminate probe never reaps")
				assert.Equal(t, float64(0), promtestutil.ToFloat64(sessionindex.ReconcileOutcomeForTest("reaped"))-reaped0)
				assert.Positive(t, promtestutil.ToFloat64(sessionindex.ReconcileOutcomeForTest("reap_deferred_probe"))-deferred0,
					"the pass defers the row")
			}

			err := h.HardDeleteSession(context.Background(), "ws-1", hex)
			require.Error(t, err, "the delete reports the failure")
			assert.False(t, sessionDeleteAbsent(err), "an indeterminate failure is never the absence class")
			assert.False(t, h.state().IsSessionDeleted(context.Background(), "ws-1", hex), "no tombstone")
			assert.False(t, idx.deletedTree["ws-1/"+hex], "the row stays")
		})
	}
}

// deadSessionRoutes fails every by-ID /api/session/<id> request at the
// transport and passes the rest (the generation probe, the list)
// through.
type deadSessionRoutes struct{ inner http.RoundTripper }

func (d deadSessionRoutes) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasPrefix(r.URL.Path, "/api/session/") {
		return nil, fmt.Errorf("dial tcp %s: connect: connection refused", r.URL.Host)
	}
	return d.inner.RoundTrip(r)
}
