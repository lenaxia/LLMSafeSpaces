// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package main

// The #2469 iteration-2 REAL-BINARY livestream pin — the coverage the
// defect class demands: the pinned opencode binary's OWN event stream
// driven through the PRODUCTION chain (the tracker's SSE subscription →
// Authority.Ingest with the production translator wiring → Authority.Events
// → the contractstream Manager/ConnectStream — the exact /contract-events
// upstream the ProxyHandler wires) while the turn runs, the render asserted
// MID-TURN.
//
// Why this pin exists (the #2469 iteration-2 finding, first-hand): the
// iteration-1 pins ran over a FAKE opencode SSE whose text deltas carried
// part ids — a wire shape the real binaries NEVER emit (captured verbatim
// on 2.4.5 AND 2.5.1: the flat session.text.* family addresses events by
// assistantMessageID + ordinal with no part id). CI was green while the
// fleet's live path rendered nothing — the fake masked the defect at the
// exact seam the defect lives on. This pin's provider IS the stub relay
// (no LLM_* credentials — the stub-relay arms' posture); the ONLY
// environmental prerequisite is the real harness binary itself
// (localspawn.BinaryAvailable), and an absent binary skips LOUDLY naming
// the gate, never fakes the wire.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	abiconnect "github.com/lenaxia/llmsafespaces/pkg/abi/v1/abiconnect"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/tests/harness/localspawn"
	"github.com/lenaxia/llmsafespaces/tests/harness/stubrelay"
)

// livestreamFold is the TS fold's part arms mirrored for the pin (the
// announce/keyed-append/keyed-replace/idle-clear semantics of
// frontend/src/session/fold.ts — the equivalence with the Go reference is
// what the client_discard_rule property tests pin). Parts are kept in
// first-appearance order like the real fold. It records, per applied
// event, the moment and the rendered text so the pin can assert the
// render happened MID-TURN (while busy), not at the boundary.
type livestreamFold struct {
	mu sync.Mutex

	parts    map[string][]livestreamPart // session → the in-flight parts (first-appearance order)
	idle     map[string]bool
	busySeen map[string]bool

	samples []livestreamSample
}

type livestreamPart struct {
	id   string
	text string
}

type livestreamSample struct {
	at      time.Time
	session string
	busy    bool
	text    string
}

func newLivestreamFold() *livestreamFold {
	return &livestreamFold{
		parts:    map[string][]livestreamPart{},
		idle:     map[string]bool{},
		busySeen: map[string]bool{},
	}
}

func (f *livestreamFold) apply(frame *abiv1.StreamFrame) {
	f.mu.Lock()
	defer f.mu.Unlock()
	evt := frame.GetEvent().GetEvent()
	if evt == nil {
		return
	}
	sid := evt.GetSessionId()
	switch evt.GetType() {
	case abiv1.EventType_EVENT_TYPE_SESSION_STATUS:
		if evt.GetStatus() == abiv1.SessionStatus_SESSION_STATUS_IDLE {
			f.idle[sid] = true
			delete(f.parts, sid) // the idle clear (fold.ts's own arm)
		} else if evt.GetStatus() == abiv1.SessionStatus_SESSION_STATUS_BUSY {
			f.busySeen[sid] = true
		}
	case abiv1.EventType_EVENT_TYPE_PART_START, abiv1.EventType_EVENT_TYPE_PART_END:
		if p := evt.GetPart(); p != nil {
			f.upsert(sid, p.GetId(), p.GetText())
		}
	case abiv1.EventType_EVENT_TYPE_PART_DELTA:
		if pid := evt.GetPartId(); pid != "" {
			if _, ok := f.parts[sid]; !ok {
				f.parts[sid] = nil // the projection's self-heal (projection.go's keyed-delta arm)
			}
			found := false
			for i, part := range f.parts[sid] {
				if part.id == pid {
					f.parts[sid][i].text += evt.GetDelta()
					found = true
					break
				}
			}
			if !found {
				f.upsert(sid, pid, evt.GetDelta())
			}
		}
	default:
		return
	}
	f.samples = append(f.samples, livestreamSample{
		at:      time.Now(),
		session: sid,
		busy:    f.busySeen[sid] && !f.idle[sid],
		text:    f.visible(sid),
	})
}

func (f *livestreamFold) upsert(sid, id, text string) {
	for i, part := range f.parts[sid] {
		if part.id == id {
			f.parts[sid][i].text = text
			return
		}
	}
	f.parts[sid] = append(f.parts[sid], livestreamPart{id: id, text: text})
}

func (f *livestreamFold) visible(sid string) string {
	var b strings.Builder
	for _, part := range f.parts[sid] {
		b.WriteString(part.text)
	}
	return b.String()
}

// TestPin_2469_RealBinaryLivestreamRendersMidTurn drives a REAL turn
// (the production admission path: Authority.Deliver → the delivery ledger
// → the opencodeAdmitter's 2.x arm against the real binary) and asserts
// the render happened WHILE the turn ran: the visible text accumulated
// across ≥2 deltas before the idle marker — the streaming shape, not the
// boundary flush. BORN-RED first-hand on origin/main b3545795a: the real
// wire's unkeyed deltas rendered NOTHING mid-turn (visible "" for the
// whole turn; the text appeared only via the boundary's MESSAGE_END).
func TestPin_2469_RealBinaryLivestreamRendersMidTurn(t *testing.T) {
	if !localspawn.BinaryAvailable() {
		t.Skip("the real-binary livestream pin needs the real opencode binary (OPENCODE_BINARY, PATH, or the pinned cache) — the arm's provider IS the stub relay; LLM_* credentials are never consulted (governance rule 5: the skip names the gate, never fakes the wire)")
	}

	// The scripted provider: a paced slow stream — the turn is genuinely
	// mid-flight for seconds (the stub IS the provider).
	stub := stubrelay.Start(t, stubrelay.Script{SlowDeltas: 8, DeltaDelay: 300 * time.Millisecond})
	baseURL, apiKey, model := stub.Credentials()
	t.Setenv("LLM_BASE_URL", baseURL)
	t.Setenv("LLM_API_KEY", apiKey)
	t.Setenv("LLM_MODEL", model)

	spawn := localspawn.OpenCode(t)
	t.Logf("real binary: version=%s base=%s (localspawn)", spawn.Version, spawn.BaseURL)
	setAgentAddr(spawn.BaseURL)
	client := &OpenCodeClient{password: spawn.Password, client: &http.Client{Timeout: 10 * time.Second}}
	client = client.withServerGeneration(true)

	sessID := livestreamSession(t, spawn)

	// The production livestream chain under test: the tracker's SSE
	// subscription → Authority.Ingest (the PRODUCTION translator) →
	// Authority.Events → the fold. The authority is sessionstate.New with
	// the production parser and the REAL opencode admitter (the 2.x
	// prompt wire) — the delivery ledger, the seq cursor, and the
	// emission surface are the production machinery. The board-plane
	// seams newStateAuthority additionally wires (the board turn-end
	// probe, the presence publisher, the generation breaker) are the
	// BOARD plane's singletons — main.go's boot owns their wiring; this
	// pin's charter is the livestream chain, and a half-wired board
	// singleton in a test binary is out of its scope (their own suites
	// pin them).
	askGen := newOCAskGeneration(client)
	authority, err := sessionstate.New(sessionstate.Config{
		PlatformDir: t.TempDir(),
		Parser:      &opencode.ABITranslator{},
		Admitter:    opencodeAdmitter{password: spawn.Password, client: client, gen: askGen},
		Passwords:   []string{spawn.Password},
		Logger:      zap.NewNop(),
	})
	if err != nil {
		t.Fatalf("sessionstate.New: %v", err)
	}
	tracker := newSessionStatusTracker()
	tracker.onRawEvent = authority.Ingest
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go tracker.subscribe(ctx, client)

	// The authority's real ABI surface (the authenticated connect handler).
	mountPath, handler := authority.Handler()
	mux := http.NewServeMux()
	mux.Handle(mountPath, handler)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	t.Logf("[diag] the ABI surface mounted at %q on %s", mountPath, srv.URL)

	// The wire client the /contract-events upstream itself drives: the
	// generated connect client over Basic auth — contractstream's
	// ConnectStream frames exactly this op (the Manager is the refcount/
	// fanout wrapper around it; its forwarding is pinned by its own suite
	// and the iteration-2 trace proved the real-binary frames arrive
	// frame-identical through both). EventsRequest carries no since:
	// snapshot-first, the browser client rule's own posture.
	svc := abiconnect.NewHarnessABIServiceClient(
		&http.Client{Transport: &livestreamBasicAuth{password: spawn.Password}},
		srv.URL,
	)
	stream, err := svc.Events(ctx, connect.NewRequest(&abiv1.EventsRequest{}))
	if err != nil {
		t.Fatalf("the ABI Events stream failed to open: %v", err)
	}
	fold := newLivestreamFold()
	// The single consumer: bounded-wait for the snapshot (the stall
	// probe), then the apply loop for the rest of the turn.
	firstFrame := make(chan *abiv1.StreamFrame, 1)
	consumerDone := make(chan string, 1)
	go func() {
		if !stream.Receive() {
			if err := stream.Err(); err != nil {
				consumerDone <- fmt.Sprintf("error before the snapshot: %v", err)
			} else {
				consumerDone <- "clean end before the snapshot (the server closed the stream)"
			}
			return
		}
		firstFrame <- stream.Msg()
		for stream.Receive() {
			fold.apply(stream.Msg())
		}
		if err := stream.Err(); err != nil {
			consumerDone <- fmt.Sprintf("error mid-stream: %v", err)
		} else {
			consumerDone <- "clean end mid-stream (the server closed the stream)"
		}
	}()
	select {
	case msg := <-consumerDone:
		t.Fatalf("the ABI Events stream never delivered the snapshot: %s", msg)
	case f := <-firstFrame:
		fold.apply(f)
		t.Logf("[diag] the snapshot arrived (atSeq=%d)", f.GetSnapshot().GetAtSeq())
	case <-time.After(5 * time.Second):
		// The raw probe: what does the procedure answer, unadorned?
		probeReq, _ := http.NewRequest(http.MethodPost, srv.URL+mountPath+"Events", strings.NewReader(`{"payload":{}}`))
		probeReq.SetBasicAuth(agentd.AuthUsername, spawn.Password)
		probeReq.Header.Set("Content-Type", "application/json")
		probeReq.Header.Set("Connect-Protocol-Version", "1")
		probeResp, perr := http.DefaultClient.Do(probeReq)
		if perr != nil {
			t.Fatalf("no snapshot in 5s and the raw probe failed: %v", perr)
		}
		probeBody, _ := io.ReadAll(io.LimitReader(probeResp.Body, 512))
		_ = probeResp.Body.Close()
		t.Logf("[diag] no snapshot in 5s; the raw probe answered %d: %s", probeResp.StatusCode, string(probeBody))
		t.Fatal("the ABI Events stream never delivered the snapshot — the handler stalled")
	}

	// The turn through the PRODUCTION admission (the API's
	// outbox-terminus entry: Authority.Deliver → the ledger → the
	// admitter's 2.x arm — the held-POST seam included).
	t0 := time.Now()
	deliverCtx, deliverCancel := context.WithTimeout(ctx, 90*time.Second)
	defer deliverCancel()
	ack, err := authority.Deliver(deliverCtx, connect.NewRequest(&abiv1.DeliveryRequest{
		SessionId: sessID,
		EntryId:   "pin-2469-livestream",
		Attempt:   1,
		Parts: []*abiv1.DeliveryPart{{
			Part: &abiv1.DeliveryPart_Text{Text: "count from one to ten slowly"},
		}},
	}))
	if err != nil {
		t.Fatalf("the production admission failed: %v", err)
	}
	if ack.Msg.GetEntryId() != "pin-2469-livestream" {
		t.Fatalf("unexpected ack: %+v", ack.Msg)
	}

	// Bounded wait for the turn's idle marker in the fold.
	deadline := time.Now().Add(60 * time.Second)
	for {
		fold.mu.Lock()
		idle := fold.idle[sessID]
		fold.mu.Unlock()
		if idle {
			break
		}
		if time.Now().After(deadline) {
			fold.mu.Lock()
			t.Logf("[diag] fold samples: %d (idle seen: %t)", len(fold.samples), fold.idle[sessID])
			for _, s := range fold.samples {
				t.Logf("[diag] t=+%0.1fs sid=%s busy=%t text=%q", time.Since(t0).Seconds(), s.session, s.busy, s.text)
			}
			fold.mu.Unlock()
			m := authority.Metrics()
			st := authority.State()
			t.Logf("[diag] authority state: seq=%d sessions=%d dropped=%d parserFailures=%d inFlight=%d", st.Seq, len(st.Sessions), m.DroppedEvents, m.ParserFailures, authority.InFlightDeliveries())
			calls := stub.Calls()
			t.Logf("[diag] the provider saw %d chat call(s): %+v", len(calls), calls)
			t.Logf("[diag] ledger depths: %+v", m.LedgerDepths)
			select {
			case msg := <-consumerDone:
				t.Logf("[diag] the ABI Events stream: %s", msg)
			default:
				t.Logf("[diag] the ABI Events stream: still open at the deadline")
			}
			t.Fatalf("the turn never settled within the bound (no idle marker in the fold) — the livestream chain is broken, not slow")
		}
		time.Sleep(100 * time.Millisecond)
	}

	// THE PIN'S VERDICTS.
	fold.mu.Lock()
	defer fold.mu.Unlock()
	busy := fold.busySeen[sessID]
	if !busy {
		t.Fatal("the fold never saw the busy marker — the turn's own status frames did not reach the fold")
	}
	// 1. The render accumulated across deltas WHILE BUSY (≥2 samples with
	//    growing text taken before the idle clear) — the streaming shape.
	midTurn := 0
	last := ""
	grew := 0
	for _, s := range fold.samples {
		if s.session != sessID || !s.busy {
			continue
		}
		if s.text != "" && s.text != last {
			midTurn++
			if len(s.text) > len(last) {
				grew++
			}
			last = s.text
		}
	}
	if midTurn < 2 {
		t.Fatalf("the fold rendered %d distinct text states MID-TURN (want ≥2) — the deltas did not accumulate live; the #2469 symptom is the empty render (samples: %d)", midTurn, len(fold.samples))
	}
	if grew < 1 {
		t.Fatalf("the mid-turn render never GREW across deltas — a boundary flush, not a stream (states: %d, midTurn: %d)", len(fold.samples), midTurn)
	}
	// 2. The final render carries the stub's completion text verbatim.
	want := "the stub relay acknowledges the turn"
	if last != want {
		t.Fatalf("the mid-turn render ended at %q, want the stub's completion text %q", last, want)
	}
	t.Logf("real-binary livestream: %d samples, %d mid-turn text states, final render %q — streaming verified over the %s wire", len(fold.samples), midTurn, last, spawn.Version)
}

type livestreamBasicAuth struct{ password string }

func (b *livestreamBasicAuth) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.SetBasicAuth(agentd.AuthUsername, b.password)
	return http.DefaultTransport.RoundTrip(r)
}

// livestreamSession creates one session on the real binary (the 2.x
// create route; the 2.5.x data envelope and the bare record both handled —
// captured shapes on the two pinned binaries).
func livestreamSession(t *testing.T, spawn *localspawn.Server) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, spawn.BaseURL+("/api/session"), strings.NewReader(`{"title":"pin-2469-livestream"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth(agentd.AuthUsername, spawn.Password)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		t.Fatalf("create session: %d %s", resp.StatusCode, string(raw))
	}
	var rec struct {
		ID   string `json:"id"`
		Data *struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatalf("create session decode: %v (%s)", err, string(raw))
	}
	if rec.Data != nil && rec.Data.ID != "" {
		return rec.Data.ID // the 2.5.x data envelope
	}
	if rec.ID == "" {
		t.Fatalf("create session: no id in %s", string(raw))
	}
	return rec.ID
}
