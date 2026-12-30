// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// turn_resume_pi_2222_test.go — #2222 gap 4 born-red pins: a pi turn
// interrupted by a mid-run death (the pod-restart shape — the durable
// session file is the only witness) AUTO-RESUMES, and the user sees
// the continuation on the authority's ordered stream, not an abort.
// The rig is the real one: the REAL bridge behind Basic auth over
// the scripted pi fixture binary (pi_fake_test.go), the production
// seam + authority + pump (wirePiSidecarAuthority), and the
// supervisor under test over exactly the surfaces a pi pod's sidecar
// boots.
//
// Born-red against the pre-#2222 pi pod: the interrupted durable tail
// sat forever — nothing scanned it, nothing re-prompted, and the
// session's last visible state was the busy-then-nothing wedge (the
// orphan sweep's honest abort). Every pin below redds in that world.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
)

// piTurnResumeRig is the post-restart sidecar over a shared fixture
// world: the REAL bridge (scripted fake children), the production
// authority + pump wiring, the served ABI mux, and the supervisor.
// scriptFor optionally plants a per-session script (the resumed
// turn's event lines).
func piTurnResumeRig(t *testing.T, sessionID, script string) (*piTurnResumeSupervisor, *sessionstate.Authority, string, string) {
	t.Helper()
	return piTurnResumeRigAt(t, t.TempDir(), sessionID, script)
}

// piTurnResumeRigAt is piTurnResumeRig over a caller-owned fixture (a
// test that plants a previous boot's platform/ state first).
func piTurnResumeRigAt(t *testing.T, fixture, sessionID, script string) (*piTurnResumeSupervisor, *sessionstate.Authority, string, string) {
	t.Helper()
	withTestLogger(t)
	cfg := piFakeBaseConfig(t, fixture)
	cfg.SessionDir = filepath.Join(fixture, "persist")

	if script != "" {
		piFakeWriteFile(filepath.Join(fixture, "script"), sessionID+".script", script)
	}

	agg := newPiStateAggregator()
	sup := &piSupervisor{
		log:       zap.NewNop(),
		policy:    newProcessPerSessionPolicy(cfg, zap.NewNop(), agg),
		agg:       agg,
		cfg:       cfg,
		pollEvery: time.Hour,
	}
	b := newPiBridge(sup, "pi-resume-pw")
	srv := httptest.NewServer(b.handler())
	t.Cleanup(srv.Close)

	t.Setenv("AGENTD_HARNESS", "pi")
	old := agentAddrAtomic.Load().(string)
	agentAddrAtomic.Store(srv.URL)
	t.Cleanup(func() { agentAddrAtomic.Store(old) })
	t.Setenv("LLMSAFESPACES_PLATFORM_DIR", filepath.Join(fixture, "platform"))

	poller := newHarnessStatusPoller("127.0.0.1:1", time.Hour) // no live control socket: the seam's busy fallback reads empty
	pumpCtx, pumpCancel := context.WithCancel(context.Background())
	var pumpWg sync.WaitGroup
	t.Cleanup(func() {
		pumpCancel()
		pumpWg.Wait()
	})
	wireDeps := serverDeps{}
	authority, seam := wirePiSidecarAuthority(pumpCtx, &pumpWg, &wireDeps, "pi-resume-pw", "pin-control-pw", poller)
	require.NotNil(t, authority, "the pi authority must construct (the production wiring)")
	require.NotNil(t, seam)

	resumer := newPiTurnResumeSupervisor(seam, "pi-resume-pw")
	resumer.credResolver = &fakeCredentialResolver{failUntil: 0} // always-ready fake (PR #2533 review round 1 finding)
	base := piAuthServe(t, authority, nil)
	return resumer, authority, base, fixture
}

// piTurnResumeCountText counts a text's occurrences in the session's
// persisted file (the durable truth — the fake appends the real
// session-format entry per prompt).
func piTurnResumeCountText(t *testing.T, fixture, sessionID, text string) int {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(fixture, "persist", "*_"+sessionID+".jsonl"))
	require.NoError(t, err)
	n := 0
	for _, m := range matches {
		raw, err := os.ReadFile(m) //nolint:gosec // test fixture path
		require.NoError(t, err)
		n += strings.Count(string(raw), text)
	}
	return n
}

// piTurnResumeKillMidTurn drives the pre-restart world: a REAL prompt
// against a bridge whose children die mid-turn (the fake's
// suicide-on-prompt: the user entry persists — both surfaces — and
// the child exits before any assistant response or settle). This is
// the honest pod-restart durable state, produced the way pi produces
// it, not planted.
func piTurnResumeKillMidTurn(t *testing.T, fixture, sessionID, text string) {
	t.Helper()
	withTestLogger(t)
	// A SECOND bridge over the SAME fixture dirs, its children armed
	// to die mid-turn: the main container's pre-restart world.
	cfg := piFakeBaseConfig(t, fixture, "PI_FAKE_SUICIDE_ON_PROMPT=1")
	cfg.SessionDir = filepath.Join(fixture, "persist")
	agg := newPiStateAggregator()
	sup := &piSupervisor{
		log:       zap.NewNop(),
		policy:    newProcessPerSessionPolicy(cfg, zap.NewNop(), agg),
		agg:       agg,
		cfg:       cfg,
		pollEvery: time.Hour,
	}
	b := newPiBridge(sup, "pi-resume-pw")
	srv := httptest.NewServer(b.handler())
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	tr := pi.NewLoopbackTransport(srv.URL, "pi-resume-pw")
	c, err := tr.Session(ctx, "", "", sessionID)
	require.NoError(t, err, "the pre-return prompt must attach the child")
	// The prompt lands (the response returns before the child's
	// mid-turn exit); the CallRaw error shape after the exit is not
	// the pin's subject — the DURABLE state is.
	_, _ = c.Call(ctx, map[string]any{"type": "prompt", "message": text})

	require.Eventually(t, func() bool {
		return piTurnResumeCountText(t, fixture, sessionID, text) >= 1
	}, 15*time.Second, 100*time.Millisecond,
		"the dying turn must persist the user entry (the durable interrupted tail)")
}

// piTurnResumePlantTail plants one persisted session file with the
// given entry body (the post-restart durable state, for the
// classification-driven gates).
func piTurnResumePlantTail(t *testing.T, fixture, sessionID, body string) {
	t.Helper()
	piFakeWriteFile(filepath.Join(fixture, "persist"), "20251207T190000_"+sessionID+".jsonl", body)
}

// TestPiTurnInterruptedByRestartAutoResumes is the born-red core: a
// turn killed mid-run (the pod restart's durable shape — prompt
// persisted, no assistant response, no settle) is detected from the
// durable session tail and re-driven: ONE bounded resume prompt, and
// the user sees the continuation (busy → the assistant message →
// idle) on the authority's ordered ABI stream — the surface the chat
// consumes. Pre-#2222: nothing scanned the tail; the turn was lost.
func TestPiTurnInterruptedByRestartAutoResumes(t *testing.T) {
	sid := "pinresume1"
	script := `{"type":"agent_start"}` + "\n" +
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"the continuation you owed me"}]}}` + "\n" +
		`{"type":"agent_settled"}` + "\n"

	resumer, _, base, fixture := piTurnResumeRig(t, sid, script)

	// THE INTERRUPTION: the pre-restart world's turn dies mid-run.
	piTurnResumeKillMidTurn(t, fixture, sid, "the original ask")

	// The user-visible stream, open before the scan (the chat's
	// posture: subscribed, waiting).
	client := piAuthEventsClient(t, base, "pi-resume-pw")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	stream, err := client.Events(ctx, connect.NewRequest(&abiv1.EventsRequest{}))
	require.NoError(t, err, "the Events op must mount (the user-visible surface)")
	defer func() { _ = stream.Close() }()
	require.True(t, stream.Receive(), "the snapshot frame must arrive: %v", stream.Err())

	// THE DETECTION + RE-DRIVE: one scan of the durable state.
	require.True(t, resumer.Scan(ctx), "the scan must reach the store (the bridge is up)")

	// PIN 1 — the resume fired exactly once: the fixed audit text
	// landed as a persisted user entry (the transcript stays the
	// audit surface, the #1732 amendment).
	require.Eventually(t, func() bool {
		return piTurnResumeCountText(t, fixture, sid, TurnResumeText) == 1
	}, 30*time.Second, 200*time.Millisecond,
		"#2222: the interrupted turn never auto-resumed — the durable user tail sat un-scanned and the turn was lost")

	// PIN 2 — the user sees the CONTINUATION: the resumed turn's
	// assistant message crosses the ordered ABI stream (busy → the
	// message → idle), not an abort.
	sawBusy, sawAssistant, sawIdle := false, false, false
	deadline := time.Now().Add(30 * time.Second)
	for (!sawBusy || !sawAssistant || !sawIdle) && time.Now().Before(deadline) {
		if !stream.Receive() {
			break
		}
		ev := stream.Msg().GetEvent().GetEvent()
		if ev == nil || ev.GetSessionId() != sid {
			continue
		}
		switch ev.GetType() {
		case abiv1.EventType_EVENT_TYPE_SESSION_STATUS:
			if ev.GetStatus() == abiv1.SessionStatus_SESSION_STATUS_BUSY {
				sawBusy = true
			}
			if ev.GetStatus() == abiv1.SessionStatus_SESSION_STATUS_IDLE {
				sawIdle = true
			}
		case abiv1.EventType_EVENT_TYPE_MESSAGE_END:
			if ev.GetMessage().GetType() == abiv1.MessageType_MESSAGE_TYPE_ASSISTANT {
				for _, p := range ev.GetMessage().GetParts() {
					if strings.Contains(p.GetText(), "the continuation you owed me") {
						sawAssistant = true
					}
				}
			}
		}
	}
	require.True(t, sawBusy, "the user must see the resumed turn go busy")
	require.True(t, sawAssistant, "the user must see the resumed turn's assistant message (the continuation, not an abort)")
	require.True(t, sawIdle, "the user must see the resumed turn settle")

	// PIN 3 — bounded: a second scan of the still-interrupted tail
	// (the fake's file surface grows only user entries) fires nothing
	// — the cooldown holds.
	require.True(t, resumer.Scan(ctx))
	require.Equal(t, 1, piTurnResumeCountText(t, fixture, sid, TurnResumeText),
		"exactly one bounded auto-resume per interruption window")
}

// TestPiTurnAbortedMarkerNeverAutoResumes pins the #1732 amendment's
// hard rule on its pi carrier: the durable abort marker (the
// assistant entry's stopReason "aborted") means the turn ended by
// USER action — a supervisor must never re-drive it.
func TestPiTurnAbortedMarkerNeverAutoResumes(t *testing.T) {
	sid := "pinabort1"
	resumer, _, _, fixture := piTurnResumeRig(t, sid, "")
	piTurnResumePlantTail(t, fixture, sid,
		`{"type":"session","id":"`+sid+`","timestamp":"2026-12-07T18:59:00Z"}`+"\n"+
			`{"type":"message","id":"u1","parentId":null,"timestamp":"2026-12-07T19:00:00Z","message":{"role":"user","content":[{"type":"text","text":"do the thing"}]}}`+"\n"+
			`{"type":"message","id":"a1","parentId":"u1","timestamp":"2026-12-07T19:00:05Z","message":{"role":"assistant","stopReason":"aborted","content":[{"type":"text","text":"partial"}]}}`+"\n")

	require.True(t, resumer.Scan(context.Background()))
	require.Zero(t, piTurnResumeCountText(t, fixture, sid, TurnResumeText),
		"a user-aborted turn must NEVER auto-resume (the amendment's hard rule)")
}

// TestPiTurnCleanTailNotResumed pins the settled-run shape: a terminal
// tool-less assistant message is a completed turn — no resume.
func TestPiTurnCleanTailNotResumed(t *testing.T) {
	sid := "pinclean1"
	resumer, _, _, fixture := piTurnResumeRig(t, sid, "")
	piTurnResumePlantTail(t, fixture, sid,
		`{"type":"session","id":"`+sid+`","timestamp":"2026-12-07T18:59:00Z"}`+"\n"+
			`{"type":"message","id":"u1","parentId":null,"timestamp":"2026-12-07T19:00:00Z","message":{"role":"user","content":[{"type":"text","text":"hello"}]}}`+"\n"+
			`{"type":"message","id":"a1","parentId":"u1","timestamp":"2026-12-07T19:00:05Z","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"hi back"}]}}`+"\n")

	require.True(t, resumer.Scan(context.Background()))
	require.Zero(t, piTurnResumeCountText(t, fixture, sid, TurnResumeText),
		"a completed turn's clean tail must not resume")
}

// TestPiTurnStaleTailNotResumed pins the freshness window: a turn the
// user left behind hours ago is not this restart's loss — the tail's
// own timestamp gates it.
func TestPiTurnStaleTailNotResumed(t *testing.T) {
	sid := "pinstale1"
	resumer, _, _, fixture := piTurnResumeRig(t, sid, "")
	piTurnResumePlantTail(t, fixture, sid,
		`{"type":"session","id":"`+sid+`","timestamp":"2026-12-01T00:00:00Z"}`+"\n"+
			`{"type":"message","id":"u1","parentId":null,"timestamp":"2026-12-01T00:00:01Z","message":{"role":"user","content":[{"type":"text","text":"old ask"}]}}`+"\n")

	require.True(t, resumer.Scan(context.Background()))
	require.Zero(t, piTurnResumeCountText(t, fixture, sid, TurnResumeText),
		"a stale interrupted tail (hours old) is not this restart's loss — no resume")
}

// TestPiTurnResumeBootLegScansWhenBridgeAnswers pins the boot leg
// (startPiTurnResumeSupervisor): with the bridge up, the FIRST scan
// runs without waiting a cadence — a restarted pod's interrupted
// turns resume within the boot, not 30s later.
func TestPiTurnResumeBootLegScansWhenBridgeAnswers(t *testing.T) {
	// startPiTurnResumeSupervisor constructs its OWN internal
	// piTurnResumeSupervisor (not the rig's resumer below, which this
	// test never uses for resume firing) -- there is no seam to inject
	// a fake credResolver into that internal instance from here, so the
	// real default resolver would retry the full
	// runtimeCredentialReadinessBudget (8s) with no AWS credentials in
	// this sandbox/CI. The gate's own documented kill-switch is the
	// right tool: this test is pinning the SCAN TIMING, not the
	// credential gate, so disabling the gate entirely is the correct
	// scope (PR #2533 review round 1 finding).
	t.Setenv("AGENTD_CREDENTIAL_READINESS_GATE", "0")
	sid := "pinboot1"
	script := `{"type":"agent_start"}` + "\n" + `{"type":"agent_settled"}` + "\n"
	// Hand-build the rig pieces the starter needs (the seam, not the
	// starter's own goroutine shape).
	resumer, _, _, fixture := piTurnResumeRig(t, sid, script)
	piTurnResumeKillMidTurn(t, fixture, sid, "the boot-leg ask")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	// The production starter over the SAME seam the rig's supervisor
	// holds: prove the boot leg fires on its own.
	started := startPiTurnResumeSupervisor(ctx, &wg, resumer.seam, "pi-resume-pw", nil)
	require.NotNil(t, started)
	t.Cleanup(func() {
		cancel()
		wg.Wait()
	})

	require.Eventually(t, func() bool {
		return piTurnResumeCountText(t, fixture, sid, TurnResumeText) == 1
	}, 30*time.Second, 200*time.Millisecond,
		"the boot leg must scan as soon as the bridge answers — the pod-restart case is the boot, not the cadence")
}

// TestPiTurnResumeWiringPinned is the source pin (the
// sidecar_generation_pin_test.go discipline — a deleted edge stays
// green under the rig tests because they drive the functions
// directly): sidecar_mode.go's pi branch must arm the pi turn-resume
// supervisor under the SAME kill-switch, and BOTH opencode legs must
// keep their #1732 wiring verbatim (the parity pin: opencode
// turn_resume behavior unchanged).
func TestPiTurnResumeWiringPinned(t *testing.T) {
	sidecarSrc, err := os.ReadFile("sidecar_mode.go")
	require.NoError(t, err)
	src := string(sidecarSrc)

	require.Contains(t, src, "startPiTurnResumeSupervisor(bgCtx, &bgWg, piSeam, password, turnCutJournalOf(sidecarAuthority))",
		"the sidecar's pi branch must arm the pi turn-resume supervisor (delete the edge and the pod-restart turn is lost with no red)")
	require.Contains(t, src, "sidecarAuthority, piSeam = wirePiSidecarAuthority(",
		"the pi branch must capture the seam the supervisor consumes")
	// The kill-switch gates the pi arm at the same call-site shape.
	require.Contains(t, src, `if os.Getenv("AGENTD_TURN_AUTO_RESUME") != "0" {
			startPiTurnResumeSupervisor(`,
		"the pi arm must sit under the shared AGENTD_TURN_AUTO_RESUME kill-switch")

	// The parity pin: BOTH opencode legs keep their #1732 supervisor
	// wiring byte-for-byte.
	require.Contains(t, src, "sup := newTurnResumeSupervisor(client)",
		"the opencode SIDECAR turn-resume supervisor is constructed at the same call site (parity: unchanged behavior)")
	require.Contains(t, src, "deps.sseTracker.onTurnEvent = sup.Observe",
		"the opencode SIDECAR turn-resume leg must stay wired (parity: unchanged behavior)")
	// TurnLifecycle.tla A1 (#2560 G1): both opencode legs skip a turn
	// awaiting the user's input (delete the edge and the turn is resumed twice).
	require.Contains(t, src, "sup.awaitingInput = sidecarAuthority.HasDurableAsk",
		"the SIDECAR leg must wire the awaiting-input skip (A1)")
	mainSrc, err := os.ReadFile("main.go")
	require.NoError(t, err)
	// #2420 item 6: the single-container leg's supervisor is HELD in a
	// variable so the boot-time sweep shares the SAME instance (one
	// budget ledger, one kill-switch) — the wiring is the same seam at
	// the same call-site shape, only the construction is hoisted.
	require.Contains(t, string(mainSrc), "turnResumeSup := newTurnResumeSupervisor(client)",
		"the opencode SINGLE-CONTAINER turn-resume supervisor is constructed at the same call site (parity: unchanged behavior)")
	require.Contains(t, string(mainSrc), "sseTracker.onTurnEvent = turnResumeSup.Observe",
		"the opencode SINGLE-CONTAINER turn-resume leg must stay wired (parity: unchanged behavior)")
	require.Contains(t, string(mainSrc), "turnResumeSup.awaitingInput = stateAuthority.HasDurableAsk",
		"the SINGLE-CONTAINER leg must wire the awaiting-input skip (A1)")
	// tsk-vanilla-brochure-reviews: every leg consumes the authority's
	// in-flight turn record (the authoritative cut set + the Stop latch).
	require.Contains(t, string(mainSrc), "turnResumeSup.turnCuts = stateAuthority",
		"the SINGLE-CONTAINER leg must wire the in-flight turn record")
	require.Contains(t, string(mainSrc), "setUserStopWitness(stateAuthority.NoteUserStop)",
		"the SINGLE-CONTAINER leg must latch MCP abort_session Stops")
	require.Contains(t, src, "sup.turnCuts = sidecarAuthority",
		"the opencode SIDECAR leg must wire the in-flight turn record")
	require.Contains(t, src, "setUserStopWitness(sidecarAuthority.NoteUserStop)",
		"the SIDECAR legs must latch MCP abort_session Stops")
}

// TestPiTurnResumeLiveTurnNeverDoublePrompts pins the live-busy gate:
// a session whose child is mid-turn (the bridge's live status says
// busy) is never re-prompted, even with an interrupted-shaped durable
// tail — the resume must never land on a running turn.
func TestPiTurnResumeLiveTurnNeverDoublePrompts(t *testing.T) {
	sid := "pinlive1"
	// A script that NEVER settles: agent_start only — the child stays
	// mid-turn (the aggregator holds busy) across the scan.
	script := `{"type":"agent_start"}` + "\n"
	resumer, _, _, fixture := piTurnResumeRig(t, sid, script)
	piTurnResumeKillMidTurn(t, fixture, sid, "the live-turn ask")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// Start the live turn: prompt the healthy rig's child (agent_start
	// emitted, no settle — busy holds).
	tr := pi.NewLoopbackTransport(getAgentAddr(), "pi-resume-pw")
	c, err := tr.Session(ctx, "", "", sid)
	require.NoError(t, err)
	_, err = c.Call(ctx, map[string]any{"type": "prompt", "message": "a fresh live turn"})
	require.NoError(t, err)

	// The aggregator must hold the session busy before the scan rules
	// on it (the live-status read the gate consults).
	require.Eventually(t, func() bool {
		st, err := pi.NewStatusClient(getAgentAddr(), "pi-resume-pw", log).GetSessionStatuses(ctx)
		return err == nil && sessionStatusSaysBusy(st[sid])
	}, 15*time.Second, 100*time.Millisecond, "the live turn must register busy at the bridge status")

	require.True(t, resumer.Scan(ctx))
	require.Zero(t, piTurnResumeCountText(t, fixture, sid, TurnResumeText),
		"a live turn must never be double-prompted (the busy gate)")
}

// --- r1 review pins: the failure arm, the dependency failures ----------------
//
// The r1 review's two major findings: the re-drive's FAILURE arm had
// no ledger (a persistently failing prompt would re-admit every 30s
// cadence pass for the whole staleness window — the hot loop), and
// every pin ran against a LIVE bridge (dependency-failure coverage
// was absent — Scan=false, the warn dedup, and the boot deadline
// redden nothing if regressed). The pins below ride a STUB bridge (no
// children, deterministic 502s) and a fake clock: the failure modes
// are injected, not hoped for.

// piTurnResumeStub is a deterministic bridge stand-in: the routes the
// scan and the re-prompt consume (list / file / status / rpc), each
// individually failable, every rpc hit counted.
type piTurnResumeStub struct {
	mu        sync.Mutex
	failList  bool
	failRPC   bool
	rpcHits   int
	sessionID string
	fileBody  string
}

func (s *piTurnResumeStub) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch {
		case path == "/v1/pi/sessions" && r.Method == http.MethodGet:
			s.mu.Lock()
			fail := s.failList
			s.mu.Unlock()
			if fail {
				http.Error(w, `{"error":"stub outage"}`, http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w,
				`{"sessions":[{"id":%q,"name":"stub.jsonl","modifiedAt":%q,"sizeBytes":1024}]}`,
				s.sessionID, time.Now().UTC().Format(time.RFC3339Nano))
		case strings.HasSuffix(path, "/file") && r.Method == http.MethodGet:
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = w.Write([]byte(s.fileBody))
		case path == "/v1/pi/status" && r.Method == http.MethodGet:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"harness":"pi","sessions":{}}`))
		case strings.HasSuffix(path, "/rpc") && r.Method == http.MethodPost:
			s.mu.Lock()
			s.rpcHits++
			fail := s.failRPC
			s.mu.Unlock()
			if fail {
				http.Error(w, `{"error":"stub prompt outage"}`, http.StatusBadGateway)
				return
			}
			// The response envelope the loopback transport decodes:
			// prompt answers started; get_entries answers the (empty)
			// transcript (SendAsync's correlation read).
			body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			cmd := "prompt"
			var probe struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(body, &probe) == nil && probe.Type != "" {
				cmd = probe.Type
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w,
				`{"type":"response","id":"stub","command":%q,"success":true,"data":{"disposition":"started","entries":[],"leafId":null}}`,
				cmd)
		default:
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
		}
	}
}

func (s *piTurnResumeStub) hits() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rpcHits
}

func (s *piTurnResumeStub) setFailList(fail bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failList = fail
}

// piTurnResumeStubRig wires the seam + supervisor over one stub
// bridge (the agent addr pinned to it) with a fake clock pinned to
// clockStart — the stamp the file body's tail carries must be FRESH
// against THAT clock or the 30m staleness gate eats the pin.
func piTurnResumeStubRig(t *testing.T, stub *piTurnResumeStub, clockStart time.Time) (*piTurnResumeSupervisor, *fakeTurnClock) {
	t.Helper()
	srv := httptest.NewServer(stub.handler())
	t.Cleanup(srv.Close)
	old := agentAddrAtomic.Load().(string)
	agentAddrAtomic.Store(srv.URL)
	t.Cleanup(func() { agentAddrAtomic.Store(old) })
	seam := newPiAuthoritySeam("pi-resume-pw", nil, platformDirFromEnv())
	clock := &fakeTurnClock{t: clockStart}
	sup := newPiTurnResumeSupervisor(seam, "pi-resume-pw")
	sup.credResolver = &fakeCredentialResolver{failUntil: 0} // always-ready fake (PR #2533 review round 1 finding)
	sup.now = clock.Now
	return sup, clock
}

// fakeTurnClock is the supervisor's deterministic clock (the
// piAdmitterTimeoutBudget injectability discipline).
type fakeTurnClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeTurnClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeTurnClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// TestPiTurnResumePromptFailureDoesNotHotLoop pins the r1 failure-arm
// finding: a deterministically failing prompt (the stub's rpc route
// 502s) must be BOUNDED — one attempt per ResumeCooldown backoff, the
// shared hourly attempt cap as the give-up, and the give-up escalates
// to ERROR with wedge_suspect (the #2045 R4 mirror). Pre-fix (no
// failure ledger): the 30s cadence re-admitted every pass — ~60
// attach-and-fail attempts over the 30m staleness window.
func TestPiTurnResumePromptFailureDoesNotHotLoop(t *testing.T) {
	logs := withObservedGlobalLog(t)
	sid := "pinhotloop1"
	stub := &piTurnResumeStub{
		sessionID: sid,
		failRPC:   true,
		fileBody: `{"type":"session","id":"` + sid + `","timestamp":"2026-12-07T19:00:00Z"}` + "\n" +
			`{"type":"message","id":"u1","parentId":null,"timestamp":"2026-12-07T19:00:01Z","message":{"role":"user","content":[{"type":"text","text":"the ask"}]}}` + "\n",
	}
	base := time.Date(2026, 12, 7, 19, 0, 31, 0, time.UTC)
	sup, clock := piTurnResumeStubRig(t, stub, base)
	ctx := context.Background()

	// The first scan fires attempt 1 (the failure stamps the backoff).
	require.True(t, sup.Scan(ctx))
	require.Equal(t, 1, stub.hits(), "the first scan fires exactly one prompt attempt")

	// Six cadence passes INSIDE the ResumeCooldown backoff: nothing.
	for i := 0; i < 6; i++ {
		clock.Advance(30 * time.Second)
		require.True(t, sup.Scan(ctx))
	}
	require.Equal(t, 1, stub.hits(),
		"a failed prompt must back off a full ResumeCooldown — the 30s cadence must not hot-loop a wedged prompt path")

	// Past the backoff: attempt 2; past the next: attempt 3 — the
	// hourly cap, all failed, is the give-up.
	clock.Advance(ResumeCooldown + time.Second)
	require.True(t, sup.Scan(ctx))
	require.Equal(t, 2, stub.hits())
	clock.Advance(ResumeCooldown + time.Second)
	require.True(t, sup.Scan(ctx))
	require.Equal(t, 3, stub.hits(), "three attempts land across three cooldown windows")

	// The give-up escalated: ERROR with wedge_suspect.
	require.Len(t, logs.FilterLevelExact(zapcore.ErrorLevel).
		FilterMessage("pi turn auto-resume gave up — the prompt path is failing repeatedly (attempts at the hourly cap, all failed — session wedge-suspect)").
		All(), 1, "the give-up must escalate to ERROR with the wedge-suspect verdict (the #2045 R4 mirror)")

	// Further scans (even past the backoff) are held by the shared
	// hourly attempt cap: no fourth attempt.
	for i := 0; i < 4; i++ {
		clock.Advance(ResumeCooldown + time.Second)
		require.True(t, sup.Scan(ctx))
	}
	require.Equal(t, 3, stub.hits(),
		"the shared hourly attempt cap is the give-up bound — no open-ended retry against a persistently failing bridge")
}

// TestPiTurnResumeScanStoreFailureDedupsWarn pins the dependency
// failure the live-bridge rigs never exercised: a dead bridge fails
// the scan (false), and the outage warn fires exactly ONCE per outage
// (noteStoreFailure's dedup), not once per failed pass.
func TestPiTurnResumeScanStoreFailureDedupsWarn(t *testing.T) {
	logs := withObservedGlobalLog(t)
	// One stub bridge whose LIST route fails on demand — the seam's
	// transport binds the URL at construction, so the outage/recovery
	// cycle rides the SAME server (the honest per-outage shape).
	sid := "pinrecover1"
	stub := &piTurnResumeStub{sessionID: sid, failList: true}
	sup, _ := piTurnResumeStubRig(t, stub, time.Now())
	ctx := context.Background()

	require.False(t, sup.Scan(ctx), "a failing store read must fail the scan (Scan=false)")
	require.False(t, sup.Scan(ctx), "the retry must fail again — the boot leg's signal")
	require.Len(t, logs.FilterLevelExact(zapcore.WarnLevel).
		FilterMessage("pi turn auto-resume: session store read failed — scans paused until the bridge answers").
		All(), 1,
		"the outage warn must dedup to exactly one per outage (a failing store must not warn per pass)")

	// Recovery resets the dedup: a live scan marks the store OK and a
	// LATER outage warns again (the once-per-OUTAGE contract).
	stub.setFailList(false)
	require.True(t, sup.Scan(ctx), "the recovered store must scan clean (the empty tail classifies not-interrupted)")
	stub.setFailList(true)
	require.False(t, sup.Scan(ctx))
	require.Len(t, logs.FilterLevelExact(zapcore.WarnLevel).
		FilterMessage("pi turn auto-resume: session store read failed — scans paused until the bridge answers").
		All(), 2,
		"a SECOND outage after a recovery must warn again (the dedup is per-outage, not per-process)")
}

// TestPiTurnResumeBootDeadlineHandsOffToCadence pins the boot leg's
// deadline arm (r1's coverage finding): a bridge that stays dead past
// the (injected, tiny) boot wait produces ONE deadline warn and the
// leg hands off to the cadence pass — which then picks the store up
// the moment it comes back. The pre-pin risk: the deadline arm
// redden nothing if the hand-off regressed into a stuck boot loop.
func TestPiTurnResumeBootDeadlineHandsOffToCadence(t *testing.T) {
	// Same seam gap as TestPiTurnResumeBootLegScansWhenBridgeAnswers:
	// startPiTurnResumeSupervisor's internal supervisor has no
	// resolver-injection seam reachable from here, and this test pins
	// the boot-deadline/cadence hand-off timing, not the credential
	// gate (PR #2533 review round 1 finding).
	t.Setenv("AGENTD_CREDENTIAL_READINESS_GATE", "0")
	logs := withObservedGlobalLog(t)
	sid := "pinbootdl1"
	now := time.Now().UTC().Format(time.RFC3339Nano)
	stub := &piTurnResumeStub{
		sessionID: sid,
		failList:  true,
		fileBody: `{"type":"session","id":"` + sid + `","timestamp":"` + now + `"}` + "\n" +
			`{"type":"message","id":"u1","parentId":null,"timestamp":"` + now + `","message":{"role":"user","content":[{"type":"text","text":"the boot ask"}]}}` + "\n",
	}
	srv := httptest.NewServer(stub.handler())
	t.Cleanup(srv.Close)

	// The injected timing seams (the piAdmitterTimeoutBudget
	// discipline): a tiny boot wait so the deadline arm runs in the
	// test's timescale, a fast tick, a fast cadence.
	piTurnResumeBootWait = 120 * time.Millisecond
	piTurnResumeBootTick = 20 * time.Millisecond
	piTurnResumeScanInterval = 40 * time.Millisecond
	t.Cleanup(func() {
		piTurnResumeBootWait = 5 * time.Minute
		piTurnResumeBootTick = 2 * time.Second
		piTurnResumeScanInterval = 30 * time.Second
	})

	old := agentAddrAtomic.Load().(string)
	agentAddrAtomic.Store(srv.URL)
	t.Cleanup(func() { agentAddrAtomic.Store(old) })
	seam := newPiAuthoritySeam("pi-resume-pw", nil, platformDirFromEnv())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	started := startPiTurnResumeSupervisor(ctx, &wg, seam, "pi-resume-pw", nil)
	require.NotNil(t, started)
	t.Cleanup(func() {
		cancel()
		wg.Wait()
	})

	// The boot deadline expires against the dead store: ONE warn.
	require.Eventually(t, func() bool {
		return len(logs.FilterLevelExact(zapcore.WarnLevel).
			FilterMessage("pi turn auto-resume: the bridge never answered within the boot wait — the boot scan is skipped; the cadence pass owns later windows").
			All()) == 1
	}, 10*time.Second, 50*time.Millisecond, "the expired boot wait must warn exactly once (the deadline arm)")

	// The cadence leg takes over: the store recovers, the scan runs,
	// the resume fires — the hand-off, not a stuck boot loop.
	stub.setFailList(false)
	require.Eventually(t, func() bool {
		return stub.hits() >= 1
	}, 15*time.Second, 100*time.Millisecond,
		"the cadence pass must own the window after the boot deadline — the store's recovery must fire the resume")
}
