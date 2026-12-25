// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// podtransport_noattach_test.go — tsk-early-podium-feels's born-red
// pins at the wire seam: the API's stream client.
//
//   Pin 1 (criterion 1): the API's stream-open for a MONITORED (not
//   prompted) session carries `?attach=0` — EventsNoAttach (the open
//   Adapter.Stream rides) and it spawns no child; the attaching
//   default remains the PROMPTED caller's contract (Send's
//   subscribe-before-prompt settle gate). Both directions pinned: a
//   monitoring open that regressed to attach AND a prompted open that
//   lost its attach both fail.
//
//   Pin 2 (criterion 2's wire half): the monitoring open is the SAME
//   subscription minus the attach — records flow, the sessionId
//   injection holds, the channel closes on ctx (the #2165 no-attach
//   pattern extended to the API's stream client).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// captureBridge records every events-open query string (per session)
// while answering a minimal live stream; rpc calls get the "handled"
// disposition so Send returns without a settle wait.
type captureBridge struct {
	mu      sync.Mutex
	queries map[string][]string // path → captured raw queries
}

func newCaptureBridge() *captureBridge {
	return &captureBridge{queries: map[string][]string{}}
}

func (c *captureBridge) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/events") && r.Method == http.MethodGet {
			c.mu.Lock()
			c.queries[r.URL.Path] = append(c.queries[r.URL.Path], r.URL.RawQuery)
			c.mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprintf(w, ": subscribed\n\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
			return
		}
		// Any rpc: the handled disposition — the prompt is consumed, no
		// run starts, Send returns immediately (the settle gate never
		// waits on this fake).
		if strings.HasSuffix(r.URL.Path, "/rpc") {
			require.True(t, strings.HasPrefix(r.Header.Get("Authorization"), "Basic "),
				"every bridge call must carry basic auth")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"type":"response","command":"prompt","success":true,"data":{"disposition":"handled"}}`))
			return
		}
		http.NotFound(w, r)
	})
}

func (c *captureBridge) queriesFor(t *testing.T, path string) []string {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.queries[path]
}

func newCaptureTransport(t *testing.T, h http.Handler) *PodTransport {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	tr := NewPodTransport(
		func(context.Context, string) (string, error) { return "test-bridge-password", nil },
		staticPodResolver{ip: "127.0.0.1"},
		nil,
	)
	var port int
	_, err := fmt.Sscanf(srv.URL[strings.LastIndex(srv.URL, ":")+1:], "%d", &port)
	require.NoError(t, err)
	tr.port = port
	return tr
}

// TestPodTransport_EventsNoAttach_CarriesAttachZero pins the monitoring
// open's wire shape: the events GET carries ?attach=0 — the bridge
// spawns no child for it.
func TestPodTransport_EventsNoAttach_CarriesAttachZero(t *testing.T) {
	cb := newCaptureBridge()
	tr := newCaptureTransport(t, cb.handler(t))
	sc, err := tr.Session(context.Background(), "u", "ws-x", "sess-mon")
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	ch, err := sc.EventsNoAttach(ctx)
	require.NoError(t, err)
	cancel()
	for range ch { // drain until the ctx close
	}

	qs := cb.queriesFor(t, "/v1/pi/sessions/sess-mon/events")
	require.Len(t, qs, 1, "exactly one events open")
	require.Equal(t, "attach=0", qs[0],
		"the monitoring open must carry ?attach=0 — a default-attach here is the reconnect-cycle leak (tsk-early-podium-feels)")
}

// TestPodTransport_Events_KeepsAttachingDefault pins the other
// direction: the default open (the prompted caller's contract) does NOT
// carry the opt-out — the harness settle gate wants the live child.
func TestPodTransport_Events_KeepsAttachingDefault(t *testing.T) {
	cb := newCaptureBridge()
	tr := newCaptureTransport(t, cb.handler(t))
	sc, err := tr.Session(context.Background(), "u", "ws-x", "sess-prompt")
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	ch, err := sc.Events(ctx)
	require.NoError(t, err)
	cancel()
	for range ch {
	}

	qs := cb.queriesFor(t, "/v1/pi/sessions/sess-prompt/events")
	require.Len(t, qs, 1, "exactly one events open")
	require.NotEqual(t, "attach=0", qs[0],
		"the prompted open keeps the attaching default — the settle gate's live child")
}

// TestAdapterStream_MonitoringOpenNeverAttaches pins the monitoring
// consumer end-to-end through the adapter: Adapter.Stream's events open
// carries ?attach=0 and spawns no child. This is the API's SSE
// machinery surface for session events — the born-red pin's subject.
func TestAdapterStream_MonitoringOpenNeverAttaches(t *testing.T) {
	cb := newCaptureBridge()
	tr := newCaptureTransport(t, cb.handler(t))
	a := NewAdapter(tr, nil)

	ctx, cancel := context.WithCancel(context.Background())
	events, err := a.Stream(ctx, "u", "ws-x", "sess-stream")
	require.NoError(t, err)
	cancel()
	for range events { // drain until the ctx close
	}

	qs := cb.queriesFor(t, "/v1/pi/sessions/sess-stream/events")
	require.Len(t, qs, 1, "exactly one events open")
	require.Equal(t, "attach=0", qs[0],
		"Adapter.Stream is the MONITORING open — it must never attach a child (the reconnect cycle re-opens it forever)")
}

// TestAdapterSend_SettleGateKeepsAttachingDefault pins the prompted
// consumer: Adapter.Send's subscribe-before-prompt open keeps the
// attaching default (the harness caller's contract unchanged).
func TestAdapterSend_SettleGateKeepsAttachingDefault(t *testing.T) {
	cb := newCaptureBridge()
	tr := newCaptureTransport(t, cb.handler(t))
	a := NewAdapter(tr, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	msg, err := a.Send(ctx, "u", "ws-x", "sess-send", "hello", session.SendOpts{})
	require.NoError(t, err)
	require.NotNil(t, msg, "the handled prompt answers with the handled message")

	qs := cb.queriesFor(t, "/v1/pi/sessions/sess-send/events")
	require.Len(t, qs, 1, "exactly one events open (the settle gate's subscribe-before-prompt)")
	require.NotEqual(t, "attach=0", qs[0],
		"Send is a PROMPTED caller — its settle-gate open keeps the attaching default")
}

// TestEventsNoAttach_SameSubscriptionMinusAttach pins pin 2: the
// monitoring open delivers the same records with the same sessionId
// injection — the attach is the ONLY divergence.
func TestEventsNoAttach_SameSubscriptionMinusAttach(t *testing.T) {
	var opens int
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		opens++
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, ": keepalive\n\n")
		_, _ = fmt.Fprintf(w, "data: {\"type\":\"message_update\",\"text\":\"hi\"}\n\n")
		_, _ = fmt.Fprintf(w, "data: {\"type\":\"agent_settled\"}\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	})
	tr := newCaptureTransport(t, h)
	sc, err := tr.Session(context.Background(), "u", "ws-x", "sess-9")
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := sc.EventsNoAttach(ctx)
	require.NoError(t, err)

	var raws []json.RawMessage
	for rec := range ch {
		require.NoError(t, rec.Err)
		raws = append(raws, rec.Raw)
		if len(raws) == 2 {
			cancel()
		}
	}
	require.Len(t, raws, 2, "both data records deliver through the monitoring open")
	require.Equal(t, 1, opens, "exactly one open")

	for _, raw := range raws {
		var m map[string]any
		require.NoError(t, json.Unmarshal(raw, &m))
		assert.Equal(t, "sess-9", m["sessionId"],
			"the sessionId injection holds on the monitoring open (the S4 contract)")
	}
}
