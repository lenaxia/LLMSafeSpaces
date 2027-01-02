// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package main

// livestream_real_binary_pi_2480_test.go — #2480 AUDITOR-B F2: the pi
// REAL-BINARY livestream pin — the opencode pin's mirror
// (livestream_real_binary_2469_test.go). Until this pin, every
// real-binary reach in the repo was opencode-only: localspawn spawned
// the opencode binary, and the pi seam's tests rode the scripted fixture
// binary — captured REAL shapes (events_stream.jsonl from the pinned
// 1.10.0, the REFRESH.md procedure keeps them fresh) but never the live
// binary's stream. The #2469 iteration-1 lesson governs: the fake never
// exercises the real stream's shape, and a pinned-binary bump that
// changes the live emission (the 1.10.0 details → structuredContent
// rename is the precedent) must be caught by a LIVE pin, not only by
// the fixtures' next re-capture.
//
// THE PRODUCTION CHAIN, every seam the pod runs:
//
//	the REAL pinned pi binary (localspawn's PI_BINARY/PATH/pinned-cache
//	  resolution — the supervisor's own spawn contract, piChildCmd's
//	  fixed `pi --mode rpc --session-dir … --session-id …` argv)
//	  spawned by the per-session policy, its stdout JSONL records
//	  → the supervisor's aggregator (ApplyEvent — the busy/settle truth)
//	  → the event tap → the bridge's per-session SSE hub
//	  (pi_bridge.go's /v1/pi/sessions/{id}/events — the pod's harness
//	  port surface, Basic-auth'd)
//	  → the PRODUCTION pump (piEventPump — the SOLE Ingest feeder on a
//	  pi pod; the session id injected per record, the documented
//	  transport annotation)
//	  → Authority.Ingest with the production parser seam (newPiEventParser)
//	  → the projection → Authority.Events → the mounted ABI surface
//	  → the generated connect client over Basic auth (the
//	  contractstream.ConnectStream op verbatim — the /contract-events
//	  upstream) → the TS fold's part arms mirrored → MID-TURN asserted.
//
// The turn enters through the PRODUCTION admission path exactly as the
// opencode pin drives it: Authority.Deliver → the delivery ledger → the
// piAdmitter (the settle-gated adapter Send — prompt over the bridge →
// waitForSettle → the authoritative get_entries read). The provider IS
// the stub relay (the OpenAI-compatible wire pi's openai-completions
// provider speaks; the credential rides models.json/settings.json in the
// agent dir — the capture harness's proven shapes): LLM_* credentials
// are never set, never consulted. The ONLY environmental prerequisite
// is the real pi binary itself (localspawn.PiBinaryAvailable), and an
// absent binary skips LOUDLY naming the gate, never fakes the wire.
//
// BORN-RED per #2416: the pin reddens when the pi forwarding drops at
// any seam — the pump muted, the session-id annotation dropped (the
// parser's attribution read keys on it: every record falls out as
// unattributed), the tap filtered, the SSE hub starved. The mutation
// A/B is recorded in the lane worklog; the mid-turn verdict is the
// #2469 symptom's exact shape (the render empty while the turn ran).

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	abiconnect "github.com/lenaxia/llmsafespaces/pkg/abi/v1/abiconnect"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/tests/harness/localspawn"
	"github.com/lenaxia/llmsafespaces/tests/harness/stubrelay"
)

// piLivestreamObserver wraps the fold's apply with the pi-distinct
// vocabulary recorder: the keyed part identity (the deterministic
// pi-msg-N:cN content-index family — pi's wire carries no ids, the
// translator mints them) and the MESSAGE_START/END pair riding every
// turn (pi's message envelope, the shape the frontend fold's message
// arms key on). The part/fold semantics themselves are livestreamFold's
// (harness-agnostic at the ABI plane — the matrix's own ruling).
type piLivestreamObserver struct {
	fold *livestreamFold

	mu           sync.Mutex
	partIDs      map[string]bool
	messageStart int
	messageEnd   int
}

func newPiLivestreamObserver() *piLivestreamObserver {
	return &piLivestreamObserver{
		fold:    newLivestreamFold(),
		partIDs: map[string]bool{},
	}
}

func (o *piLivestreamObserver) apply(frame *abiv1.StreamFrame) {
	evt := frame.GetEvent().GetEvent()
	if evt != nil {
		o.mu.Lock()
		switch evt.GetType() {
		case abiv1.EventType_EVENT_TYPE_PART_START, abiv1.EventType_EVENT_TYPE_PART_END:
			if p := evt.GetPart(); p != nil && p.GetId() != "" {
				o.partIDs[p.GetId()] = true
			}
		case abiv1.EventType_EVENT_TYPE_PART_DELTA:
			if evt.GetPartId() != "" {
				o.partIDs[evt.GetPartId()] = true
			}
		case abiv1.EventType_EVENT_TYPE_MESSAGE_START:
			o.messageStart++
		case abiv1.EventType_EVENT_TYPE_MESSAGE_END:
			o.messageEnd++
		}
		o.mu.Unlock()
	}
	o.fold.apply(frame)
}

// piKeyedPartID is the deterministic content-index identity the pi
// translator mints (client_events.go: pi-msg-N:c<contentIndex>) — the
// key the deltas accumulate under, the frontend fold's render key.
var piKeyedPartID = regexp.MustCompile(`^pi-msg-\d+:c\d+$`)

// TestPin_2480_PiRealBinaryLivestreamRendersMidTurn drives a REAL pi
// turn (the production admission path: Authority.Deliver → the delivery
// ledger → the piAdmitter's settle-gated Send against the REAL pinned
// binary) and asserts the render happened WHILE the turn ran: the
// visible text accumulated across ≥2 deltas before the idle marker —
// the streaming shape, not the boundary flush — under the keyed
// pi-msg-N:cN part identity, with the MESSAGE_START/END pair riding the
// turn. The mirror of TestPin_2469_RealBinaryLivestreamRendersMidTurn,
// one harness over.
func TestPin_2480_PiRealBinaryLivestreamRendersMidTurn(t *testing.T) {
	if !localspawn.PiBinaryAvailable() {
		t.Skip("the pi real-binary livestream pin needs the real pinned pi binary (PI_BINARY, PATH, or the pinned-cache tree — the " + localspawn.PiVersionPin() + " release tree; there is no one-file download lane: pi's artifact is a directory tree) — the arm's provider IS the stub relay; LLM_* credentials are never consulted (governance rule 5: the skip names the gate, never fakes the wire)")
	}

	// The scripted provider: a paced slow stream — the turn is genuinely
	// mid-flight for seconds (the stub IS the provider; the credential
	// rides pi's agent-dir config, the capture harness's proven shape).
	stub := stubrelay.Start(t, stubrelay.Script{SlowDeltas: 8, DeltaDelay: 300 * time.Millisecond})
	baseURL, apiKey, model := stub.Credentials()

	piBin := localspawn.PiBinary(t)

	// pi's provider config: models.json's custom-endpoint provider
	// entry (baseUrl + api "openai-completions" + apiKey + models[]) and
	// settings.json's defaultProvider/defaultModel — the exact shapes
	// the capture harness drove the pinned binary with
	// (pkg/agent/pi/testdata/harness/agent-dir provenance) and the
	// ConfigWriter renders. The model is deliberately NOT
	// reasoning-capable: the stub's stream is a plain text family, so
	// the turn's content-index key is deterministic (c0 = the text part
	// — no thinking family re-indexing it).
	agentDir := t.TempDir()
	modelsBlob, err := json.Marshal(map[string]any{
		"providers": map[string]any{
			model: map[string]any{
				"baseUrl": baseURL,
				"api":     "openai-completions",
				"apiKey":  apiKey,
				"models": []map[string]any{{
					"id":            model,
					"name":          model,
					"contextWindow": 200000,
					"maxTokens":     4096,
				}},
			},
		},
	})
	if err != nil {
		t.Fatalf("models.json marshal: %v", err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "models.json"), modelsBlob, 0o640); err != nil {
		t.Fatalf("models.json write: %v", err)
	}
	settingsBlob, err := json.Marshal(map[string]any{
		"defaultProvider": model,
		"defaultModel":    model,
	})
	if err != nil {
		t.Fatalf("settings.json marshal: %v", err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "settings.json"), settingsBlob, 0o640); err != nil {
		t.Fatalf("settings.json write: %v", err)
	}

	// The production supervisor machinery, constructed directly (the pin
	// families' shape — newPiSupervisorFromEnv's env wiring is the boot
	// path's, and the spawn contract must stay the supervisor's own):
	// the per-session policy spawns the REAL binary with piChildCmd's
	// fixed RPC-mode argv, the bridge serves the harness-port surface.
	sessionDir := t.TempDir()
	if err := os.MkdirAll(sessionDir, 0o750); err != nil {
		t.Fatalf("session dir: %v", err)
	}
	agg := newPiStateAggregator()
	cfg := piSpawnConfig{
		Binary:     piBin,
		AgentDir:   agentDir,
		SessionDir: sessionDir,
		Offline:    true,
	}
	policy := newProcessPerSessionPolicy(cfg, zap.NewNop(), agg)
	sup := &piSupervisor{log: zap.NewNop(), agg: agg, cfg: cfg, policy: policy}
	bridgePassword := "pin-pi-2480-bridge-pw"
	bridge := newPiBridge(sup, bridgePassword)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("the bridge's bind: %v", err)
	}
	bridgeURL := "http://" + ln.Addr().String()
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = bridge.serve(ln)
	}()
	t.Cleanup(func() {
		bridge.close()
	})
	t.Logf("[diag] the production bridge mounted at %s (harness-port surface)", bridgeURL)

	// The production pi authority: the seam the pod's wiring constructs
	// (newPiAuthoritySeam's shape over the bridge transport), the
	// production parser seam, the piAdmitter (the settle-gated Send —
	// the delivery's Admit), the durable machinery sessionstate.New
	// owns. No LLM_* env anywhere: the provider is the stub, the
	// credential rides the agent-dir config above.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	transport := pi.NewLoopbackTransport(bridgeURL, bridgePassword)
	seam := &piAuthoritySeam{
		transport:  transport,
		adapter:    pi.NewAdapter(transport, zap.NewNop()),
		log:        zap.NewNop(),
		deliveries: pi.NewDeliveryLedger(t.TempDir()),
	}
	authority, err := sessionstate.New(sessionstate.Config{
		PlatformDir: t.TempDir(),
		Parser:      newPiEventParser(),
		Admitter:    piAdmitter{seam: seam},
		Passwords:   []string{bridgePassword},
		Logger:      zap.NewNop(),
	})
	if err != nil {
		t.Fatalf("sessionstate.New: %v", err)
	}
	t.Cleanup(func() {
		_ = authority.Close()
		_ = policy.Shutdown(context.Background())
	})

	// The pump — the SOLE Ingest feeder on a pi pod: one SSE
	// subscription per session over the bridge, the session id injected
	// per record, Ingest into the authority. Started before anything
	// attaches; the gated join covers the cleanup ordering.
	pump := newPiEventPump(bridgeURL, bridgePassword, zap.NewNop())
	var pumpWG sync.WaitGroup
	pump.start(ctx, &pumpWG, authority)
	t.Cleanup(func() {
		pumpWG.Wait()
	})

	// The authority's real ABI surface (the authenticated connect
	// handler), the same mount the opencode pin drives.
	mountPath, handler := authority.Handler()
	mux := http.NewServeMux()
	mux.Handle(mountPath, handler)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	t.Logf("[diag] the ABI surface mounted at %q on %s", mountPath, srv.URL)

	// The wire client the /contract-events upstream itself drives, and
	// the fold (the TS fold's part arms mirrored — livestreamFold) with
	// the pi-vocabulary observer.
	svc := abiconnect.NewHarnessABIServiceClient(
		&http.Client{Transport: &livestreamBasicAuth{password: bridgePassword}},
		srv.URL,
	)
	stream, err := svc.Events(ctx, connect.NewRequest(&abiv1.EventsRequest{}))
	if err != nil {
		t.Fatalf("the ABI Events stream failed to open: %v", err)
	}
	obs := newPiLivestreamObserver()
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
			obs.apply(stream.Msg())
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
		obs.apply(f)
		t.Logf("[diag] the snapshot arrived (atSeq=%d)", f.GetSnapshot().GetAtSeq())
	case <-time.After(5 * time.Second):
		t.Fatal("the ABI Events stream never delivered the snapshot — the handler stalled")
	}

	// The turn through the PRODUCTION admission (the API's
	// outbox-terminus entry: Authority.Deliver → the ledger → the
	// piAdmitter → the settle-gated Send over the bridge → the REAL
	// binary's stdin prompt). The feed is armed BEFORE the prompt (the
	// bootstrap leg — pi writes the session file AT the prompt, so the
	// pump's dir-scan cadence cannot win that race for a new session;
	// production arms it in the admitter's bootstrap, the pin arms it
	// at the same seam). The ack is the M3.1 LEDGERED acceptance — the
	// admission drives asynchronously under single-flight — so the
	// turn's settle is observed through the fold's own idle marker
	// below, never through the ack.
	const sessID = "pin-2480-pi-livestream"
	deliverCtx, deliverCancel := context.WithTimeout(ctx, 150*time.Second)
	defer deliverCancel()
	if !pump.ensureSubscribed(ctx, sessID) {
		t.Fatal("the pump never armed the session's SSE feed before the prompt — the first-turn bootstrap leg is broken")
	}
	t0 := time.Now()
	ack, err := authority.Deliver(deliverCtx, connect.NewRequest(&abiv1.DeliveryRequest{
		SessionId: sessID,
		EntryId:   "pin-2480-pi-livestream",
		Attempt:   1,
		Parts: []*abiv1.DeliveryPart{{
			Part: &abiv1.DeliveryPart_Text{Text: "count from one to ten slowly"},
		}},
	}))
	if err != nil {
		t.Fatalf("the production admission failed: %v", err)
	}
	if ack.Msg.GetEntryId() != "pin-2480-pi-livestream" {
		t.Fatalf("unexpected ack: %+v", ack.Msg)
	}
	t.Logf("[diag] the delivery accepted in %0.2fs (the ledger row created; the admission drives asynchronously — M3.1's 202 posture; the turn's settle is observed through the fold's idle marker below)", time.Since(t0).Seconds())

	// Bounded wait for the turn's idle marker in the fold.
	deadline := time.Now().Add(60 * time.Second)
	for {
		obs.fold.mu.Lock()
		idle := obs.fold.idle[sessID]
		obs.fold.mu.Unlock()
		if idle {
			break
		}
		if time.Now().After(deadline) {
			obs.fold.mu.Lock()
			t.Logf("[diag] fold samples: %d (idle seen: %t)", len(obs.fold.samples), obs.fold.idle[sessID])
			for _, s := range obs.fold.samples {
				t.Logf("[diag] t=+%0.1fs sid=%s busy=%t text=%q", time.Since(t0).Seconds(), s.session, s.busy, s.text)
			}
			obs.fold.mu.Unlock()
			m := authority.Metrics()
			st := authority.State()
			t.Logf("[diag] authority state: seq=%d sessions=%d dropped=%d parserFailures=%d inFlight=%d", st.Seq, len(st.Sessions), m.DroppedEvents, m.ParserFailures, authority.InFlightDeliveries())
			select {
			case msg := <-consumerDone:
				t.Logf("[diag] the ABI Events stream: %s", msg)
			default:
				t.Logf("[diag] the ABI Events stream: still open at the deadline")
			}
			t.Fatalf("the turn never settled within the bound (no idle marker in the fold) — the pi livestream chain is broken, not slow")
		}
		time.Sleep(100 * time.Millisecond)
	}

	// THE PIN'S VERDICTS — the #2469 pattern, one harness over.
	obs.fold.mu.Lock()
	busy := obs.fold.busySeen[sessID]
	obs.fold.mu.Unlock()
	if !busy {
		t.Fatal("the fold never saw the busy marker — the real binary's agent_start did not reach the fold")
	}
	obs.mu.Lock()
	keyedIDs := 0
	for id := range obs.partIDs {
		if piKeyedPartID.MatchString(id) {
			keyedIDs++
		}
	}
	msgStart, msgEnd := obs.messageStart, obs.messageEnd
	obs.mu.Unlock()
	if keyedIDs == 0 {
		t.Fatalf("no keyed pi-msg-N:cN part identity crossed the fold — the real binary's part ids are not the translator's minted family (ids seen: %v)", obs.partIDs)
	}
	if msgStart == 0 || msgEnd == 0 {
		t.Fatalf("the MESSAGE_START/END pair pi's translation carries rode nowhere (starts=%d ends=%d) — the message envelope never crossed the fold", msgStart, msgEnd)
	}
	// 1. The render accumulated across deltas WHILE BUSY (≥2 samples with
	//    growing text taken before the idle clear) — the streaming shape.
	obs.fold.mu.Lock()
	defer obs.fold.mu.Unlock()
	midTurn := 0
	last := ""
	grew := 0
	for _, s := range obs.fold.samples {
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
		t.Fatalf("the fold rendered %d distinct text states MID-TURN (want ≥2) — the deltas did not accumulate live; the #2469 symptom is the empty render (samples: %d)", midTurn, len(obs.fold.samples))
	}
	if grew < 1 {
		t.Fatalf("the mid-turn render never GREW across deltas — a boundary flush, not a stream (states: %d, midTurn: %d)", len(obs.fold.samples), midTurn)
	}
	// 2. The final render carries the stub's completion text verbatim.
	want := "the stub relay acknowledges the turn"
	if last != want {
		t.Fatalf("the mid-turn render ended at %q, want the stub's completion text %q", last, want)
	}
	t.Logf("pi real-binary livestream: %d samples, %d mid-turn text states, %d keyed part ids, message pair starts=%d ends=%d, final render %q — streaming verified over the pinned %s wire", len(obs.fold.samples), midTurn, keyedIDs, msgStart, msgEnd, last, localspawn.PiVersionPin())
}
