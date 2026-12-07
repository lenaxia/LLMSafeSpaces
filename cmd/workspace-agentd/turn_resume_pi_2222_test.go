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
	withTestLogger(t)
	fixture := t.TempDir()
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
	for !(sawBusy && sawAssistant && sawIdle) && time.Now().Before(deadline) {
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
	started := startPiTurnResumeSupervisor(ctx, &wg, resumer.seam, "pi-resume-pw")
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

	require.Contains(t, src, "startPiTurnResumeSupervisor(bgCtx, &bgWg, piSeam, password)",
		"the sidecar's pi branch must arm the pi turn-resume supervisor (delete the edge and the pod-restart turn is lost with no red)")
	require.Contains(t, src, "sidecarAuthority, piSeam = wirePiSidecarAuthority(",
		"the pi branch must capture the seam the supervisor consumes")
	// The kill-switch gates the pi arm at the same call-site shape.
	require.Contains(t, src, `if os.Getenv("AGENTD_TURN_AUTO_RESUME") != "0" {
			startPiTurnResumeSupervisor(`,
		"the pi arm must sit under the shared AGENTD_TURN_AUTO_RESUME kill-switch")

	// The parity pin: BOTH opencode legs keep their #1732 supervisor
	// wiring byte-for-byte.
	require.Contains(t, src, "deps.sseTracker.onTurnEvent = newTurnResumeSupervisor(client).Observe",
		"the opencode SIDECAR turn-resume leg must stay wired (parity: unchanged behavior)")
	mainSrc, err := os.ReadFile("main.go")
	require.NoError(t, err)
	require.Contains(t, string(mainSrc), "sseTracker.onTurnEvent = newTurnResumeSupervisor(client).Observe",
		"the opencode SINGLE-CONTAINER turn-resume leg must stay wired (parity: unchanged behavior)")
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
