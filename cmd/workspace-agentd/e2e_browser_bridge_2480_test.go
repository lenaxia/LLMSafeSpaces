// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package main

// The #2480 audit's D4 fix — the e2e tier's real-browser × real-binary
// BRIDGE: the long-running backend process the Playwright spec
// (frontend/tests/e2e/contract-real-binary-browser-2480.spec.ts) launches.
// It is the origin-pin's Go test (livestream_real_binary_2469_test.go)
// wearing a serving hat: the SAME production chain — the stub-relay
// provider, the REAL pinned binary (localspawn), the tracker's SSE
// subscription → Authority.Ingest with the production translator wiring →
// Authority.Events — plus the browser-facing legs the origin-pin's charter
// never needed (its fold was in-process):
//
//   - the /contract-events SSE leg: the exact upstream the API's
//     ProxyHandler wires — the generated connect client's Events op over
//     Basic auth (contractstream.ConnectStream's op verbatim; the Manager
//     is the refcount/fanout wrapper around it and its forwarding is
//     pinned by its own suite) — marshaling the authority's frames to
//     protojson `data:` lines exactly as handlers.ProxyHandler.ContractEvents
//     serves them (UseProtoNames:false, the 25s heartbeat, the clean-end
//     semantics);
//   - the emission surface's PHRASE translation (the production
//     IDTranslator + the short-id REPLICA's registration — the
//     create_session register round trip's shape), so the browser's alias
//     map learns the pair and joins the live frames (the #2469 lesson:
//     without it the frames leave harness-keyed and the browser renders
//     nothing — the documented drop);
//   - RegisterDeliverySession (F3): the delivery-addressed session is
//     admitted in the projection — the exact production seam for a
//     bridge-minted session (late-bound, the wiring's own posture);
//   - the REST surface the chat page talks to, with history served by the
//     PRODUCTION history read (the opencode Adapter's GetHistoryPage over
//     the real binary) and the prompt admitted through the PRODUCTION
//     admission op (Authority.Deliver → the delivery ledger → the
//     opencodeAdmitter's 2.x arm against the real binary).
//
// The auth plane (the API's middleware/cookie ceremony) and the API's
// outbox durability are NOT the seam under test — the browser surface
// answers unauthenticated on loopback, and the prompt leg drives the ABI
// Deliver op directly (the outbox terminus's own upstream). The Store
// reader (the standing-state/ask seeding) and the board-plane singletons
// stay out per the origin-pin's charter note — this cell's charter is the
// livestream render chain.
//
// The bridge is a TEST so it stays in package main and wires the
// production machinery UNEXPORTED-verbatim — a separate package would
// re-implement the chain and the composition under test would no longer be
// the production one. Not-serve invocations (every normal `go test` run,
// CI's Go lanes) skip before anything boots; serving starts ONLY under the
// Playwright spec's explicit launch (E2E_BRIDGE_SERVE=1).
//
// Environmental posture is the stub-relay arms' own (the origin-pin's):
// the provider IS the stub relay — LLM_* credentials are minted from the
// stub, never consulted — so the ONLY environmental prerequisite is the
// real harness binary itself (localspawn.BinaryAvailable). An absent
// binary prints the BRIDGE-SKIP marker naming the gate: the spec skips
// LOUDLY, never fakes the wire (governance rule 5).

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"connectrpc.com/connect"
	"go.uber.org/zap"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	abiconnect "github.com/lenaxia/llmsafespaces/pkg/abi/v1/abiconnect"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/shortid"
	"github.com/lenaxia/llmsafespaces/tests/harness/localspawn"
	"github.com/lenaxia/llmsafespaces/tests/harness/stubrelay"
)

// The bridge's switches and handshake constants (shared with the spec).
const (
	envE2EBridgeServe = "E2E_BRIDGE_SERVE" // "1" = serving mode (the spec's launch)
	envE2EBridgePort  = "E2E_BRIDGE_PORT"  // optional fixed port; unset claims a free one

	// bridgeReadyPrefix is the readiness handshake line the spec parses:
	// `BRIDGE READY port=<p> workspace=<w> session=<phrase> harness=<id> binary=<ver>`.
	bridgeReadyPrefix = "BRIDGE READY"
	// bridgeSkipPrefix names the gate on an absent binary (the loud skip's
	// payload — the spec surfaces it verbatim in its own skip message).
	bridgeSkipPrefix = "BRIDGE-SKIP:"
	// bridgeServeTimeout bounds the whole serving lifetime; the spec kills
	// the process at suite teardown, and a leaked bridge dies here anyway.
	bridgeServeTimeout = 30 * time.Minute
)

// TestE2EBridge2480RealBrowserServe is the D4 cell's backend process. It
// boots the real-binary production chain and serves the chat page's REST
// + contract-stream surface until signaled. See the file header for the
// charter; the Playwright spec owns the browser's assertions.
func TestE2EBridge2480RealBrowserServe(t *testing.T) {
	if os.Getenv(envE2EBridgeServe) != "1" {
		t.Skip("the D4 bridge serves only under the Playwright spec's launch (E2E_BRIDGE_SERVE=1) — a plain go test run must never boot the real-binary chain")
	}

	if !localspawn.BinaryAvailable() {
		fmt.Println(bridgeSkipPrefix + " the real-browser × real-binary cell needs the real opencode binary (OPENCODE_BINARY, PATH, or the pinned cache) — the arm's provider IS the stub relay; LLM_* credentials are never consulted (governance rule 5: the skip names the gate, never fakes the wire)")
		t.Skip("the real opencode binary is not resolvable — the cell skips loudly naming the gate, never fakes the wire")
	}

	// Serving lifetime: the spec tears the bridge down at suite end; a
	// leaked process dies here anyway. The signal context is the graceful
	// ladder — SIGTERM/SIGINT return the test so the cleanup chain below
	// runs (the spawn's stop, the stub's shutdown).
	serveCtx, serveCancel := context.WithTimeout(context.Background(), bridgeServeTimeout)
	defer serveCancel()
	serveCtx, stopSignals := signal.NotifyContext(serveCtx, os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	// The scripted provider: a paced slow stream — the turn is genuinely
	// mid-flight for seconds (the stub IS the provider; the pace is what
	// makes the browser's MID-TURN render assertion measurable: twelve
	// 700ms deltas span ≈8.4s of genuine turn, so a partial visible inside
	// the spec's 5s window can only be the live stream — the earliest
	// possible boundary flush is after the LAST delta).
	stub := stubrelay.Start(t, stubrelay.Script{SlowDeltas: 12, DeltaDelay: 700 * time.Millisecond})
	baseURL, apiKey, model := stub.Credentials()
	t.Setenv("LLM_BASE_URL", baseURL)
	t.Setenv("LLM_API_KEY", apiKey)
	t.Setenv("LLM_MODEL", model)

	spawn := localspawn.OpenCode(t)
	t.Logf("real binary: version=%s base=%s (localspawn)", spawn.Version, spawn.BaseURL)
	setAgentAddr(spawn.BaseURL)
	client := &OpenCodeClient{password: spawn.Password, client: &http.Client{Timeout: 10 * time.Second}}
	client = client.withServerGeneration(true)

	harnessID := livestreamSession(t, spawn)

	// The emission seam's registration (the create_session register round
	// trip's shape): the phrase is minted by the platform-side mint and
	// the agentd-side REPLICA learns it — exactly the production replica's
	// receive-only contract, with this bridge standing in as the
	// registration seam for its one session. Without it the frames leave
	// harness-keyed (wireEvent's unresolved passthrough) and the browser's
	// alias map can never join them — the #2469 defect shape.
	phrase, err := shortid.MintPhrase()
	if err != nil {
		t.Fatalf("mint the session phrase: %v", err)
	}
	currentSessionShortIDs().put(phrase, harnessID)
	workspacePhrase := shortid.MintWorkspacePhrase()

	// The production livestream chain under test — the origin-pin's wiring
	// plus the two seams the BROWSER leg needs (the emission translation
	// and the F3 delivery registration, both late-bound in the wiring's
	// own posture). The Store reader and the board-plane singletons stay
	// out per the origin-pin's charter note.
	var authority *sessionstate.Authority
	askGen := newOCAskGeneration(client)
	authority, err = sessionstate.New(sessionstate.Config{
		PlatformDir: t.TempDir(),
		Parser:      &opencode.ABITranslator{},
		Admitter:    opencodeAdmitter{password: spawn.Password, client: client, gen: askGen},
		Passwords:   []string{spawn.Password},
		Logger:      zap.NewNop(),
		// The EMISSION-surface id translation (#1817/#1821 piece 1, the
		// wiring's own seam): harness id → the platform PHRASE, the
		// harness id preserved additively as internal_session_id — the
		// pair the browser's alias map learns. The replica was registered
		// above, so emissionIDTranslator resolves.
		IDTranslator: func(harnessID string) string {
			return emissionIDTranslator(harnessID)
		},
		// F3 (the wiring's own seam): the Deliver path registers the
		// delivery-addressed session in the projection's set — the
		// snapshot answers from the delivery ack onward.
		RegisterDeliverySession: func(sessionID string) {
			if authority == nil {
				return
			}
			authority.RegisterDeliverySession(sessionID)
		},
	})
	if err != nil {
		t.Fatalf("sessionstate.New: %v", err)
	}
	tracker := newSessionStatusTracker()
	tracker.onRawEvent = authority.Ingest
	go tracker.subscribe(serveCtx, client)

	// The bridge's own listener: the authority's ABI surface mounted
	// beside the browser-facing REST surface on ONE loopback port (the
	// /contract-events leg dials the ABI surface over the SAME wire shape
	// the ProxyHandler's Manager dials the pod with — connect + Basic
	// auth).
	ln, err := newE2EBridgeListener()
	if err != nil {
		t.Fatalf("claim the bridge port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	abiBase := fmt.Sprintf("http://127.0.0.1:%d", port)

	b := &e2eBridge{
		workspace: workspacePhrase,
		phrase:    phrase,
		harnessID: harnessID,
		password:  spawn.Password,
		version:   spawn.Version,
		abiBase:   abiBase,
		authority: authority,
		history: opencode.NewAdapter(
			func(context.Context, string) (string, error) { return spawn.Password, nil },
			e2eBridgeIPResolver{},
			zap.NewNop(),
			opencode.WithAdapterPort(spawn.Port),
		),
	}

	mux := http.NewServeMux()
	mountPath, handler := authority.Handler()
	mux.Handle(mountPath, handler)
	b.mount(mux)

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()

	fmt.Printf("%s port=%d workspace=%s session=%s harness=%s binary=%s mount=%s provider=%s\n",
		bridgeReadyPrefix, port, workspacePhrase, phrase, harnessID, spawn.Version, mountPath, baseURL)

	select {
	case <-serveCtx.Done():
		// The spec signaled teardown (or the lifetime bound closed): the
		// graceful ladder is the t.Cleanup chain below (the spawn's stop,
		// the stub's shutdown) — the test returns normally so cleanup runs.
	case err := <-serveErr:
		if err != nil && serveCtx.Err() == nil {
			t.Fatalf("the bridge HTTP server died: %v", err)
		}
	}
	_ = srv.Close()
	fmt.Println("BRIDGE DONE")
}

// e2eBridgeIPResolver is the bridge's PodIPResolver: the spawned binary IS
// the pod, on loopback.
type e2eBridgeIPResolver struct{}

func (e2eBridgeIPResolver) GetWorkspacePodIP(context.Context, string, string) (string, error) {
	return "127.0.0.1", nil
}

// e2eBridge carries the one session's identity and mounts the chat page's
// surface. The REST surface mirrors the route set the landed e2e specs
// prove the chat page needs (the contract-stream-live-render specs'
// harness shape), with REAL data behind every leg that touches the stream
// chain.
type e2eBridge struct {
	workspace string // the workspace phrase (the URL's :workspaceId)
	phrase    string // the session phrase (the URL's :sessionId)
	harnessID string // the real binary's session id
	password  string
	version   string
	abiBase   string
	authority *sessionstate.Authority
	history   *opencode.Adapter
}

func (b *e2eBridge) mount(mux *http.ServeMux) {
	writeJSON := func(w http.ResponseWriter, status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	prefix := "/api/v1/workspaces/" + b.workspace

	mux.HandleFunc("GET /api/v1/auth/me", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"id": "e2e-bridge-user", "username": "e2e-bridge", "email": "bridge@e2e.local",
			"role": "user", "active": true,
		})
	})
	mux.HandleFunc("GET /api/v1/auth/config", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"registrationEnabled": false, "oidcEnabled": false})
	})
	mux.HandleFunc("GET /api/v1/workspaces", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"items": []any{map[string]any{
				"id": b.workspace, "name": "Real-Binary Browser WS", "userId": "e2e-bridge-user",
				"runtime": "base", "storageSize": "1Gi", "phase": "Active",
			}},
			"pagination": map[string]any{"limit": 50, "offset": 0, "total": 1},
		})
	})
	mux.HandleFunc("GET "+prefix+"/status", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"phase":           "Active",
			"credentialState": map[string]any{"available": true},
			"agentHealth":     map[string]any{"status": "healthy", "agentVersion": b.version},
			"sessions":        []any{},
		})
	})
	mux.HandleFunc("GET "+prefix+"/sessions", func(w http.ResponseWriter, _ *http.Request) {
		// The bare array (getSessionsWithTruthState's SessionListItem[] —
		// the truth-state extra rides the response HEADERS, absent here).
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]any{map[string]any{
			"id": b.phrase, "title": "the real-binary render cell",
			"messageCount": 1, "status": "idle", "hasUnread": false,
		}})
	})
	mux.HandleFunc(prefix+"/sessions/{sid}/ensure", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"id": b.phrase})
	})
	mux.HandleFunc("GET "+prefix+"/sessions/{sid}/message", func(w http.ResponseWriter, r *http.Request) {
		harnessID, ok := b.resolveSession(r.PathValue("sid"))
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]string{"code": "unknown_session", "detail": r.PathValue("sid")}})
			return
		}
		limit := 50
		if raw := r.URL.Query().Get("limit"); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 200 {
				limit = n
			}
		}
		// The PRODUCTION history read: the opencode Adapter's
		// GetHistoryPage over the real binary — pkg/session.Message's
		// contract shape, exactly the wire the API's /message leg serves.
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		msgs, err := b.history.GetHistoryPage(ctx, "", b.workspace, harnessID, limit)
		if err != nil {
			fmt.Printf("BRIDGE history failed: %v\n", err)
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": map[string]string{"code": "history_failed", "detail": err.Error()}})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(msgs)
	})
	mux.HandleFunc("GET "+prefix+"/models", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"models": []any{}, "currentModel": ""})
	})
	mux.HandleFunc(prefix+"/sessions/{sid}/seen", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST "+prefix+"/sessions/{sid}/prompt", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Parts []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"parts"`
			ClientMessageID string `json:"clientMessageID"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "bad_request", "detail": err.Error()}})
			return
		}
		var textB strings.Builder
		for _, p := range req.Parts {
			if p.Type == "text" && p.Text != "" {
				if textB.Len() > 0 {
					textB.WriteString("\n\n")
				}
				textB.WriteString(p.Text)
			}
		}
		if textB.Len() == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "bad_request", "detail": "at least one non-empty text part is required"}})
			return
		}
		harnessID, ok := b.resolveSession(r.PathValue("sid"))
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]string{"code": "unknown_session", "detail": r.PathValue("sid")}})
			return
		}
		// The PRODUCTION admission: Authority.Deliver → the delivery
		// ledger → the opencodeAdmitter's 2.x arm against the real binary
		// (the API outbox terminus's own upstream; the outbox's durability
		// is the API plane, not the stream chain under test).
		entryID := req.ClientMessageID
		if entryID == "" {
			entryID = "bridge-" + b.harnessID
		}
		ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
		defer cancel()
		ack, err := b.authority.Deliver(ctx, connect.NewRequest(&abiv1.DeliveryRequest{
			SessionId: harnessID,
			EntryId:   entryID,
			Attempt:   1,
			Parts:     []*abiv1.DeliveryPart{{Part: &abiv1.DeliveryPart_Text{Text: textB.String()}}},
		}))
		if err != nil {
			fmt.Printf("BRIDGE admission failed: %v\n", err)
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": map[string]string{"code": "admission_failed", "detail": err.Error()}})
			return
		}
		fmt.Printf("BRIDGE admitted entry=%s\n", ack.Msg.GetEntryId())
		writeJSON(w, http.StatusOK, map[string]any{"status": "accepted", "entryId": ack.Msg.GetEntryId()})
	})
	mux.HandleFunc("GET "+prefix+"/session-events", func(w http.ResponseWriter, r *http.Request) {
		// The platform event stream (useEventStream): the board/agent
		// lifecycle plane, not the chat's contract stream. The bridge
		// serves the heartbeat-only shape — the chat render path never
		// reads a board event for the streaming turn.
		bridgeSSEHeaders(w)
		flush := http.NewResponseController(w)
		_ = flush.Flush()
		hb := time.NewTicker(5 * time.Second)
		defer hb.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-hb.C:
				if _, err := fmt.Fprint(w, ":\n\n"); err != nil {
					return
				}
				_ = flush.Flush()
			}
		}
	})
	mux.HandleFunc("GET "+prefix+"/contract-events", b.contractEvents)
	// The catch-all: every unmounted /api path answers a JSON 404 (the
	// chat page tolerates the extras the mocked specs never mock), and the
	// path is LOGGED — a surface surprise surfaces in the bridge's output
	// instead of vanishing.
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Printf("BRIDGE unmounted api path: %s %s\n", r.Method, r.URL.Path)
		writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]string{"code": "not_mounted", "detail": r.URL.Path}})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
}

// resolveSession maps the URL's session id (the phrase the frontend
// addresses, or the harness id directly) to the real binary's session id.
func (b *e2eBridge) resolveSession(sid string) (string, bool) {
	if sid == b.phrase || sid == b.harnessID {
		return b.harnessID, true
	}
	if resolved, ok := currentSessionShortIDs().resolveShortID(sid); ok && resolved == b.harnessID {
		return resolved, true
	}
	return "", false
}

// contractEvents serves the /contract-events SSE leg — the exact upstream
// the API's ProxyHandler wires: the generated connect client's Events op
// over Basic auth (contractstream.ConnectStream's op), the frames
// re-marshaled to protojson data: lines exactly as
// handlers.ProxyHandler.ContractEvents serves them (UseProtoNames:false),
// the 25s heartbeat, and the same clean-end semantics (the response ends;
// the browser's reconnect fetches a fresh stamped snapshot).
func (b *e2eBridge) contractEvents(w http.ResponseWriter, r *http.Request) {
	svc := abiconnect.NewHarnessABIServiceClient(
		&http.Client{
			Transport: &e2eBridgeBasicAuth{password: b.password},
			Timeout:   0, // streams: no overall timeout; reads are ctx-bounded
		},
		b.abiBase,
	)
	ctx := r.Context()
	stream, err := svc.Events(ctx, connect.NewRequest(&abiv1.EventsRequest{}))
	if err != nil {
		writeE2EBridgeJSON(w, http.StatusBadGateway, map[string]any{"error": map[string]string{"code": "upstream_failed", "detail": err.Error()}})
		return
	}

	bridgeSSEHeaders(w)
	flush := http.NewResponseController(w)
	_ = flush.Flush()

	// The frame pump — contractstream's connectSource shape: the blocking
	// Receive loop runs in a goroutine, the handler selects frames against
	// the heartbeat and the client's context.
	frames := make(chan *abiv1.StreamFrame, 64)
	go func() {
		defer close(frames)
		for {
			if !stream.Receive() {
				if serr := stream.Err(); serr != nil {
					fmt.Printf("BRIDGE contract-events upstream error: %v\n", serr)
				}
				return
			}
			msg := stream.Msg()
			if msg == nil {
				return // clean server end
			}
			select {
			case frames <- msg:
			case <-ctx.Done():
				return
			}
		}
	}()

	marshal := protojson.MarshalOptions{UseProtoNames: false}
	heartbeat := time.NewTicker(25 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-heartbeat.C:
			if _, werr := fmt.Fprint(w, ":\n\n"); werr != nil {
				return
			}
			_ = flush.Flush()
		case msg, open := <-frames:
			if !open {
				return // the upstream ended — the response ends (the client rule reconnects)
			}
			data, merr := marshal.Marshal(msg)
			if merr != nil {
				continue // one undecodable frame never kills the stream
			}
			if _, werr := fmt.Fprintf(w, "data: %s\n\n", data); werr != nil {
				return
			}
			_ = flush.Flush()
		}
	}
}

// e2eBridgeBasicAuth injects the §D1 Basic credential on every request —
// contractstream's basicAuthTransport shape, mirrored for the bridge (the
// api-internal type cannot be imported across modules).
type e2eBridgeBasicAuth struct{ password string }

func (t *e2eBridgeBasicAuth) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.SetBasicAuth(agentd.AuthUsername, t.password)
	return http.DefaultTransport.RoundTrip(r)
}

func bridgeSSEHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
}

func writeE2EBridgeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// newE2EBridgeListener claims the bridge's loopback port:
// E2E_BRIDGE_PORT pins a fixed one (busy = loud — the port-ownership
// discipline), unset claims a free one.
func newE2EBridgeListener() (net.Listener, error) {
	if raw := strings.TrimSpace(os.Getenv(envE2EBridgePort)); raw != "" {
		port, err := strconv.Atoi(raw)
		if err != nil || port <= 0 || port > 65535 {
			return nil, fmt.Errorf("E2E_BRIDGE_PORT=%q is not a port", raw)
		}
		addr := fmt.Sprintf("127.0.0.1:%d", port)
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			return nil, fmt.Errorf("the pinned bridge port %s is held (a foreign server or a stale bridge — never a steal): %w", addr, err)
		}
		return ln, nil
	}
	return net.Listen("tcp", "127.0.0.1:0")
}
