// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// projection_fixture_pi_2480_test.go — #2480 AUDITOR-B F3: the standing
// projection suite's pi fixture leg. The opencode twin
// (sessionstate/projection_fixture_integration_test.go) replays
// production-captured opencode streams through the authority's REAL
// Ingest seam → State(); until this cell its standing drift-net replayed
// opencode testdata ONLY — pi's authority-level fold coverage was the
// parity matrix's single synthetic text turn, and the wiring suite's
// fold pins were status-arm only. The drift-net's point is the RICH
// captured stream (tool turns, malformed frames, multi-part families)
// the matrix's one turn does not model — so this cell replays pi's OWN
// full-lifecycle capture (pkg/agent/pi/testdata/events_stream.jsonl, the
// pinned 1.10.0 binary's real RPC stream per REFRESH.md): the text
// family, the thinking family, the toolcall + tool-execution lifecycle
// with the #2287 input-memo class, the toolResult message pair,
// extension_error, and the 529 auto-retry turn — through the PRODUCTION
// parser seam (newPiEventParser, the exact constructor the pod's wiring
// evaluates) and the production pump's ingest shape (the session id
// injected into every record — pi.InjectSessionID, the documented
// transport annotation pumpSession performs).
//
// PLACEMENT RULING: the cell lives beside the matrix (package main), not
// inside the sessionstate package's file — the pi production parser seam
// is the wiring layer's own (newPiEventParser/contractEventToABI),
// invisible to the sessionstate package without an import cycle, and a
// test-local re-implementation would re-test the test (the matrix's own
// stated rule). The seam, the ingest shape, and the assertion class are
// the production machinery, freshly minted per run.
//
// BORN-RED per #2416: the cell reddens when the pi fold's part pipeline
// breaks on the REAL captured family — the mutation A/B is recorded in
// the lane worklog (the text_delta arm muted → the mid-turn keyed-sum
// assertion reds; the tool-input memo muted → the completed-tool input
// assertion reds).

import (
	"bufio"
	"os"
	"strings"
	"testing"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
)

func TestAuthorityProjection_PiFixtureReplayIntegration(t *testing.T) {
	const fixture = "../../pkg/agent/pi/testdata/events_stream.jsonl"
	f, err := os.Open(fixture)
	if err != nil {
		t.Fatalf("committed fixture must exist: %v", err)
	}
	defer func() { _ = f.Close() }()

	// The production pi authority: the parser seam the pod's wiring
	// constructs (newPiEventParser — the per-session EventTranslator +
	// contractEventToABI mapping), the real Ingest seam, the real
	// projection. The opencode twin's construction shape, pi's seam.
	auth, err := sessionstate.New(sessionstate.Config{
		PlatformDir: t.TempDir(),
		Parser:      newPiEventParser(),
		Passwords:   []string{"pw"},
		Logger:      zap.NewNop(),
	})
	if err != nil {
		t.Fatalf("authority construction: %v", err)
	}
	t.Cleanup(func() { _ = auth.Close() })

	const sid = "ses-pi-fixture-2480"
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)

	var (
		maxParts        int
		toolComplete    bool
		busySeen        bool
		textKeyedID     string
		textPartial     string
		textSumSeen     string
		thinkingKeyed   bool
		toolOutputParts int
	)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		// The production pump's ingest shape: the session id injected
		// into the raw record (the transport annotation the parser's
		// attribution read keys on) — never a pre-translated event.
		auth.Ingest(pi.InjectSessionID([]byte(line), sid))

		// Sample DURING the turn: the fold's in-flight parts exist only
		// until the terminal settle (IDLE clears them by design — idle
		// means reconcile-from-history; the projection's idle arm).
		state := auth.State()
		for id, sess := range state.Sessions {
			if id != sid {
				continue
			}
			if len(sess.InFlightParts) > maxParts {
				maxParts = len(sess.InFlightParts)
			}
			if sess.Busy {
				busySeen = true
			}
			for _, part := range sess.InFlightParts {
				if part.GetId() == "" {
					t.Error("snapshot part with empty ID — the fold cannot key it")
				}
				switch p := part.GetPayload().(type) {
				case *abiv1.Part_Text:
					// The capture's FIRST turn is the plain text family:
					// the deltas "persisted " + "reply" keyed at the
					// content-index identity. The partial proves the
					// deltas ACCUMULATED keyed mid-turn (the #2469
					// symptom class); the sum is the streamed end state.
					// (The capture's later turns carry their own c0
					// families — the compaction leg's wide context — so
					// the partial/sum pair is the discriminator, not
					// "longest text seen".)
					if strings.HasSuffix(part.GetId(), ":c0") {
						textKeyedID = part.GetId()
						if p.Text == "persisted " {
							textPartial = p.Text
						}
						if p.Text == "persisted reply" {
							textSumSeen = p.Text
						}
					}
				case *abiv1.Part_Reasoning:
					thinkingKeyed = true
				case *abiv1.Part_Tool:
					toolOutputParts++
					if st := p.Tool.GetState().GetStatus(); st == abiv1.ToolStatus_TOOL_STATUS_COMPLETED {
						// The r1 wipe class: the completed part must not
						// have lost the call's identity or its stream —
						// input is only guaranteed once the call is
						// complete (the toolcall_end memo, #2287).
						if p.Tool.GetName() == "" {
							t.Errorf("projected tool part %s lost its name (the wipe bug)", part.GetId())
						}
						if len(p.Tool.GetInput()) == 0 {
							t.Errorf("projected tool part %s completed without input (the #2287 memo bug)", part.GetId())
						}
						if len(p.Tool.GetOutput()) == 0 {
							t.Errorf("projected tool part %s completed with no output", part.GetId())
						}
						toolComplete = true
					}
				}
			}
		}
	}

	// The captured turn's richness reached the fold.
	if maxParts == 0 {
		t.Fatal("no parts reached the projected snapshot during the turn — pi's captured family never crossed the fold")
	}
	if !busySeen {
		t.Fatal("the captured turn never showed BUSY — the fixture is not exercising the busy→idle cycle")
	}
	if textKeyedID == "" {
		t.Fatal("the captured text family never keyed into the fold — the pi-msg-N:cN content-index identity is the render's key")
	}
	if textPartial == "" {
		t.Errorf("the keyed text part never showed the first delta's partial %q mid-turn — the deltas did not accumulate keyed (the #2469 symptom class)", "persisted ")
	}
	if textSumSeen != "persisted reply" {
		t.Errorf("the keyed text part's streamed sum = %q, want the captured deltas' exact sum %q", textSumSeen, "persisted reply")
	}
	if !thinkingKeyed {
		t.Fatal("the captured thinking family never reached the fold — the multi-part turn (text c0 + thinking c1 + tool c2) is the richness the matrix's one text turn does not model")
	}
	if !toolComplete {
		t.Fatal("tool fixture: the completed tool part was never observed in the fold")
	}
	if toolOutputParts == 0 {
		t.Fatal("no tool part ever reached the fold")
	}

	// #1292a: the terminal shape — the captured turn ENDED (the single
	// final agent_settled), so the session must be IDLE with an empty
	// fold (busy-stuck is the user-facing bug this pins).
	final := auth.State()
	sess, ok := final.Sessions[sid]
	if !ok {
		t.Fatal("the replayed session vanished from the projection")
	}
	if sess.Busy {
		t.Error("session stuck BUSY after the captured turn ended — the #1292a bug")
	}
	if len(sess.InFlightParts) != 0 {
		t.Errorf("idle fold still carries %d in-flight parts", len(sess.InFlightParts))
	}
}
