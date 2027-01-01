// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// podtransport_test.go — the S4→S5 transport contract over the
// harness-port bridge (the review finding: zero tests referenced
// PodTransport). Pins: the resolver error surfaces (including the
// canonical no-running-pod verdict), basic-auth on every bridge call,
// the JSON-RPC error surface (404 → session-gone), SSE events with the
// injected sessionId, and the stream/RPC client timeout split (an SSE
// subscription must NEVER inherit the 120s RPC client timeout — that
// killed every stream mid-turn at exactly 120s).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// bridgeServer builds the transport against the given handler with the
// pod IP pointing at the handler's listener.

type staticPodResolver struct {
	ip  string
	err error
}

func (r staticPodResolver) GetWorkspacePodIP(context.Context, string, string) (string, error) {
	return r.ip, r.err
}

// bridgeServer builds the transport against the given handler with the
// pod IP pointing at the handler's listener.
func bridgeServer(t *testing.T, h http.Handler) (*PodTransport, *httptest.Server) {
	t.Helper()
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
	return tr, srv
}

// --- resolver error surfaces ---------------------------------------------------

func TestPodTransport_ResolveErrors(t *testing.T) {
	// Empty pod IP is the canonical no-running-pod verdict — the
	// opencode adapter's contract, mirrored.
	tr, _ := bridgeServer(t, http.NotFoundHandler())
	tr.ip = staticPodResolver{ip: ""}
	_, err := tr.Session(context.Background(), "u", "ws", "s1")
	require.ErrorIs(t, err, agent.ErrNoRunningPod)

	// Resolver errors surface with context, never swallowed.
	tr.ip = staticPodResolver{err: errors.New("apiserver down")}
	_, err = tr.Session(context.Background(), "u", "ws", "s1")
	require.ErrorContains(t, err, "apiserver down")

	// Fresh memo: sub-case 1 resolved and memoized ws's password, and
	// the memo is keyed by workspaceID — without the reset the swap
	// below would be masked by the memo hit (the resolver identity is
	// part of the transport's observable behavior under test).
	tr.pwMemo = newPwMemo()
	tr.pw = func(context.Context, string) (string, error) {
		return "", errors.New("secret gone")
	}
	_, err = tr.Session(context.Background(), "u", "ws", "s1")
	require.ErrorContains(t, err, "secret gone")
}

// --- RPC calls: auth + error surface --------------------------------------------

func TestPodTransport_SessionCall_AuthAndRoundTrip(t *testing.T) {
	var gotAuth, gotMethod, gotPath string
	var gotBody map[string]any
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotMethod = r.Method
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"type":"response","command":"get_state","success":true,"data":{"isStreaming":false}}`))
	})
	tr, _ := bridgeServer(t, h)

	sc, err := tr.Session(context.Background(), "u", "ws-x", "sess-1")
	require.NoError(t, err)
	out, err := sc.Call(context.Background(), map[string]any{"type": "get_state"})
	require.NoError(t, err)
	require.NotNil(t, out)

	// Basic auth rides the workspace password (agentd.AuthUsername).
	require.True(t, strings.HasPrefix(gotAuth, "Basic "),
		"every bridge call must carry basic auth")
	require.Equal(t, http.MethodPost, gotMethod)
	require.Equal(t, "/v1/pi/sessions/sess-1/rpc", gotPath)
	require.Equal(t, "get_state", gotBody["type"])
}

func TestPodTransport_SessionCall_ErrorSurfaces(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"session is busy"}`))
	})
	tr, _ := bridgeServer(t, h)
	sc, err := tr.Session(context.Background(), "u", "ws-x", "sess-1")
	require.NoError(t, err)
	_, err = sc.Call(context.Background(), map[string]any{"type": "prompt"})
	require.ErrorContains(t, err, "session is busy")

	// 404 maps to the session-gone sentinel (agent.ErrSessionNotFound).
	h404 := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no such session"}`))
	})
	tr2, _ := bridgeServer(t, h404)
	sc2, err := tr2.Session(context.Background(), "u", "ws-x", "sess-1")
	require.NoError(t, err)
	_, err = sc2.Call(context.Background(), map[string]any{"type": "prompt"})
	require.ErrorIs(t, err, errPiSessionGone)
}

// --- events: SSE + sessionID injection -------------------------------------------

func TestPodTransport_Events_SSEInjectsSessionID(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "text/event-stream", r.Header.Get("Accept"))
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, ": keepalive\n\n")
		_, _ = fmt.Fprintf(w, "data: {\"type\":\"message_update\",\"text\":\"hi\"}\n\n")
		_, _ = fmt.Fprintf(w, "data: {\"type\":\"agent_settled\"}\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done() // stream until the subscriber leaves
	})
	tr, _ := bridgeServer(t, h)
	sc, err := tr.Session(context.Background(), "u", "ws-x", "sess-9")
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel() // idempotent with the in-loop cancel; vet-safe on every path
	ch, err := sc.Events(ctx)
	require.NoError(t, err)

	var raws []json.RawMessage
	for rec := range ch {
		require.NoError(t, rec.Err)
		raws = append(raws, rec.Raw)
		if len(raws) == 2 {
			cancel()
		}
	}
	require.Len(t, raws, 2, "both data records deliver; the keepalive comment is skipped")

	// The injected sessionId rides every record (the S4 transport
	// contract — ContextUsageFromEvent's non-empty-sessionID guarantee).
	for _, raw := range raws {
		var m map[string]any
		require.NoError(t, json.Unmarshal(raw, &m))
		assert.Equal(t, "sess-9", m["sessionId"])
	}
}

func TestPodTransport_ControlClientHasNoEventStream(t *testing.T) {
	tr, _ := bridgeServer(t, http.NotFoundHandler())
	sc, err := tr.Control(context.Background(), "u", "ws-x")
	require.NoError(t, err)
	_, err = sc.Events(context.Background())
	require.ErrorContains(t, err, "no event stream")
}

// --- the timeout split (review finding #1 pin) ------------------------------------

func TestPodTransport_ClientTimeoutSplit(t *testing.T) {
	// The bridgeServer transport above had its port seam pointed at
	// the test listener; assert the split on a FRESH production
	// construction.
	prod := NewPodTransport(nil, nil, nil)
	require.Equal(t, 120*time.Second, prod.client.Timeout,
		"RPC calls keep the bounded client timeout")
	require.Zero(t, prod.streamClient.Timeout,
		"the SSE client MUST carry no client-wide Timeout — a live event stream is unbounded; the 120s client killed every stream mid-turn")
	require.Equal(t, agentd.AgentPort, prod.port,
		"production construction targets the harness port")
}

// --- the no-attach monitoring open (tsk-early-podium-feels) ---------------

// attachCountingBridge is the stub bridge whose events endpoint models
// the bridge's attaching default (pi_bridge.go's handleSessionEvents
// attaches the session's child unless the open carries `?attach=0`) —
// the child-start counter is the test-scale analog of the pod log's
// `pi rpc child started` lines.
type attachCountingBridge struct {
	mu          sync.Mutex
	childStarts int
	queries     []string // the RawQuery of every events open, in order
}

func (b *attachCountingBridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasSuffix(r.URL.Path, "/events") {
		http.NotFound(w, r)
		return
	}
	b.mu.Lock()
	b.queries = append(b.queries, r.URL.RawQuery)
	if r.URL.Query().Get("attach") != "0" {
		b.childStarts++ // the bridge's default attach (the leak driver)
	}
	b.mu.Unlock()
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = fmt.Fprintf(w, "data: {\"type\":\"message_update\",\"text\":\"hi\"}\n\n")
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	<-r.Context().Done() // stream until the subscriber leaves
}

func (b *attachCountingBridge) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.childStarts
}

// holdOneRecord opens one subscription generation of the given class
// and returns after the generation has streamed its first record and
// been released (the held-stream shape: open, deliver, cancel, join —
// the pump closes the channel on ctx.Done).
func holdOneRecord(t *testing.T, sc SessionClient, open func(context.Context) (<-chan EventRecord, error)) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ch, err := open(ctx)
	require.NoError(t, err)
	select {
	case rec, ok := <-ch:
		require.True(t, ok, "the open must deliver records")
		require.NoError(t, rec.Err)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatalf("the open delivered no record within 5s")
	}
	cancel()
	for range ch { //nolint:revive // the join drains until the pump's ctx.Done close
	}
}

// TestPodTransport_EventsNoAttach_WireCarriesAttachZero — the wire
// pin: the monitoring open carries `?attach=0` (#2165's no-attach
// opt-out) and the bridge spawns NO child for it — an API stream-open
// for a monitored session spawns no child (the born-red pin). The
// teeth ride the same stub: the attaching open's child-start IS
// counted, so an open-class collapse redds the pin.
func TestPodTransport_EventsNoAttach_WireCarriesAttachZero(t *testing.T) {
	b := &attachCountingBridge{}
	tr, _ := bridgeServer(t, b)
	sc, err := tr.Session(context.Background(), "u", "ws-x", "sess-9")
	require.NoError(t, err)

	// THE MONITORED OPEN: `?attach=0` on the wire, zero child starts.
	holdOneRecord(t, sc, sc.EventsNoAttach)
	b.mu.Lock()
	require.Equal(t, []string{"attach=0"}, b.queries,
		"the monitoring open must carry the bridge's ?attach=0 no-attach opt-out (#2165)")
	b.mu.Unlock()
	require.Zero(t, b.count(),
		"an API stream-open for a monitored session spawns NO child — the default-attach was the incident's inflow leak (tsk-early-podium-feels)")

	// THE TEETH: the attaching open (the prompted caller's contract)
	// rides the bare path and its attach IS counted.
	holdOneRecord(t, sc, sc.Events)
	b.mu.Lock()
	require.Equal(t, []string{"attach=0", ""}, b.queries,
		"the attaching open keeps the bare path (the bridge's default attach)")
	b.mu.Unlock()
	require.Equal(t, 1, b.count(),
		"the attaching open's attach is counted — the counter has teeth")
}

// TestPodTransport_ReconnectCycle_MonitoringOpensSpawnNoChildren — the
// 15-second reconnect signature, pinned at test scale: the incident's
// loop was batches of 3-4 default-attach opens every ~15s (one per
// monitored active session, per reconnect) — ~14 children/minute of
// inflow against the 5-minute never-prompted TTL, ~70 children
// steady-state. The healed shape: the SAME reconnect cadence over
// monitored opens holds ZERO children across the whole window — every
// generation still streams (records deliver; the no-attach open is the
// SAME subscription minus the attach), and the control leg's attaching
// open proves the counter would have caught the old behavior.
func TestPodTransport_ReconnectCycle_MonitoringOpensSpawnNoChildren(t *testing.T) {
	b := &attachCountingBridge{}
	tr, _ := bridgeServer(t, b)
	sc, err := tr.Session(context.Background(), "u", "ws-x", "sess-9")
	require.NoError(t, err)

	const (
		reconnectCycles = 3 // the 60-second log window's compressed analog
		batchSize       = 4 // the incident's per-reconnect batch ("3-4")
	)
	for cycle := 0; cycle < reconnectCycles; cycle++ {
		for i := 0; i < batchSize; i++ {
			// One reconnect generation: open, stream, release. Test
			// scale — no 15-second sleeps; the cadence is the caller's,
			// the per-open childlessness is the pin.
			holdOneRecord(t, sc, sc.EventsNoAttach)
		}
		require.Zero(t, b.count(),
			"cycle %d: a 60-second window of active API streams holds ZERO `pi rpc child started` batches — monitoring opens attach nothing", cycle+1)
	}

	b.mu.Lock()
	require.Len(t, b.queries, reconnectCycles*batchSize)
	for _, q := range b.queries {
		require.Equal(t, "attach=0", q)
	}
	b.mu.Unlock()

	// THE TEETH (one attaching open — the pre-fix signature's shape).
	holdOneRecord(t, sc, sc.Events)
	require.Equal(t, 1, b.count(),
		"the default-attach open IS counted — the pin sees the incident's inflow if the monitoring open regresses")
}
