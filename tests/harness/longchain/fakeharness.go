// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package longchain

// fakeharness.go — the tier-1 scripted harness at the ABSTRACT
// interface (the contract §6 tier-1 cell's "deterministic script, the
// handle drives both harnesses" double; the #2387 posted decision's
// tier-1 mocked endurance lane: "200+ turns rides tier-1's mocked
// endurance lane instead").
//
// DOMAIN BOUNDARY (tests/harness/README.md construction notes): this
// double implements EnduranceHarness DIRECTLY — it duplicates NO
// harness wire shape and NO adapter translation (no pi RPC envelopes,
// no opencode HTTP/SSE shapes), so it is not a suite-local per-harness
// fake in the README's sense; the per-harness TRANSLATION doubles remain
// the adapters' domain and are not imported here. It models the two
// §1.3 process.model witness shapes the suite drives (selected by
// SetProcessModel from the handle's DECLARED binding — never a harness
// guess):
//
//   - child_per_session: a released session's next Send re-spawns the
//     child (attach-on-demand — Respawns++), the transcript surviving
//     untouched (the pi recycle/release bounded edge).
//   - multi_session_server: Release is a no-op success (the Adapter
//     contract: the opencode class has nothing to stop — sessions are
//     records that survive the process); the "server" is one instance
//     for the whole chain, with a bounded event ring (memory bounded)
//     and a starvation watchdog that must NOT fire while turns progress
//     (no event-loop starvation false-fires — the corroborated-watchdog
//     rule's mock-level shape).
//
// Injectors (each one incident shape, born-red leg):
//   - StallTurn: that turn's Send blocks until its context is done —
//     the mid-chain stall (IC-2) the no-progress window must catch.
//   - LatchBusyAfterTurn: after that turn settles, the session's
//     status latches busy forever — the wedged-busy class (IC-4) the
//     status-truth window must catch.
//   - LossTurn: that turn settles normally but its transcript pair is
//     dropped — the silent-loss shape (IC-0) the end-condition's
//     transcript reconciliation must catch.
//   - FailTurns: that turn fails typed with the given verbatim
//     provider reason — the B2-at-chain-depth arm.
//   - ToolsPerTurn: the scripted tool-call density (default 1/turn —
//     200 turns ≥ the 100-call bound; override to 0 to pin the
//     density shortfall arm).

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// fakeEventRingCap bounds the mock's event ring (the memory-bounded
// witness: the ring never grows with the chain).
const fakeEventRingCap = 256

// FakeHarness is the scripted interface-level harness. All methods
// honor their context (the production adapters' contract) so the
// driver's no-progress window can actually fire.
type FakeHarness struct {
	mu sync.Mutex

	processModel string
	sessions     map[string]*session.Session
	transcripts  map[string][]session.Message
	toolSeq      int
	turnCount    int

	// Script knobs.
	ToolsPerTurn func(turn int) int // nil → 1 per turn
	TurnLatency  time.Duration      // 0 → instant turns

	// Injectors.
	StallTurn          int
	LatchBusyAfterTurn int
	LossTurn           int
	FailTurns          map[int]string

	// Witness counters (the suite reads these via the accessors; the
	// DRIVER never does — the framework stays harness-blind).
	respawns             int
	releases             int
	starvationFalseFires int
	released             map[string]bool
	eventRing            int
}

// NewFakeHarness constructs the mock; processModel is the handle's
// DECLARED §1.3 binding (SetProcessModel from DeclaredFlags — never a
// harness guess).
func NewFakeHarness(processModel string) *FakeHarness {
	return &FakeHarness{
		processModel: processModel,
		sessions:     map[string]*session.Session{},
		transcripts:  map[string][]session.Message{},
		released:     map[string]bool{},
	}
}

// SetProcessModel rebinds the witness shape (the suite drives both
// handles over ONE implementation).
func (f *FakeHarness) SetProcessModel(model string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.processModel = model
}

// StarvationFalseFires returns the mock's starvation-watchdog count
// (the multi_session_server witness: zero false-fires while the chain
// progresses).
func (f *FakeHarness) StarvationFalseFires() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.starvationFalseFires
}

// Respawns is the child re-attach count (the child_per_session
// witness: exactly the release edges the driver performed).
func (f *FakeHarness) Respawns() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.respawns
}

// Releases is the Release-call count (the multi_session_server
// witness: the driver performs none; the mock answers no-op success).
func (f *FakeHarness) Releases() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.releases
}

// EventRingLen is the mock's event-ring length (memory bounded: ≤
// fakeEventRingCap regardless of the chain's depth).
func (f *FakeHarness) EventRingLen() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.eventRing
}

// CreateSession mints the session record (idle — the spawn truth).
func (f *FakeHarness) CreateSession(_ context.Context, userID, workspaceID, title string) (*session.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := fmt.Sprintf("fake-ses-%d", len(f.sessions)+1)
	s := &session.Session{
		ID:          id,
		WorkspaceID: workspaceID,
		Title:       title,
		Status:      session.StatusIdle,
	}
	_ = userID // the mock resolves ownership like the record-shaped harnesses: none
	f.sessions[id] = s
	f.transcripts[id] = nil
	return s, nil
}

// GetSession returns the record's CURRENT state (the status-truth
// surface the chain samples).
func (f *FakeHarness) GetSession(_ context.Context, _, _, sessionID string) (*session.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[sessionID]
	if !ok {
		return nil, fmt.Errorf("fake harness: session %q not found", sessionID)
	}
	cp := *s
	return &cp, nil
}

// Send drives one scripted turn: busy on entry, the ctx-honoring
// latency/stall, then the assistant message (text + the scripted tool
// parts, the deterministic Cost) and idle. Injectors fire in order:
// stall (blocks until ctx done) → typed failure → loss (settled, pair
// dropped) → latched busy (after the settle).
func (f *FakeHarness) Send(ctx context.Context, _, _, sessionID, text string, _ session.SendOpts) (*session.Message, error) {
	f.mu.Lock()
	s, ok := f.sessions[sessionID]
	if !ok {
		f.mu.Unlock()
		return nil, fmt.Errorf("fake harness: session %q not found", sessionID)
	}
	// The child_per_session attach-on-demand arm: a released
	// session's next Send re-spawns the child; the transcript
	// survives untouched.
	if f.processModel == ProcessModelChildPerSession && f.released[sessionID] {
		f.respawns++
		f.released[sessionID] = false
	}
	if f.TurnLatency > 0 {
		// The slow-but-progressing turn: the no-progress window must
		// NOT read progress as a stall (the design-0050 false-fire
		// class). The starvation counter is the multi_session_server
		// witness's own (its watchdog must not fire while turns
		// progress); the child_per_session shape models the same
		// pacing without the watchdog.
		f.mu.Unlock()
		select {
		case <-ctx.Done():
			f.mu.Lock()
			if f.processModel == ProcessModelMultiSessionServer {
				f.starvationFalseFires++
			}
			f.mu.Unlock()
			return nil, ctx.Err()
		case <-time.After(f.TurnLatency):
		}
		f.mu.Lock()
	} else {
		select {
		case <-ctx.Done():
			f.mu.Unlock()
			return nil, ctx.Err()
		default:
		}
	}

	msg, err := f.sendLocked(ctx, s, sessionID, text)
	f.mu.Unlock()
	return msg, err
}

// sendLocked runs the scripted turn WITH the mock's lock held (the
// driver drives it synchronously, so the bounded stall below blocks no
// concurrent reader in these legs).
func (f *FakeHarness) sendLocked(ctx context.Context, s *session.Session, sessionID, text string) (*session.Message, error) {
	// The stall injector: this turn's Send blocks until its context
	// is done (the mid-chain halt — busy with zero progress, the
	// IC-2 shape the no-progress window must catch).
	turn := f.turnCount + 1
	if f.StallTurn > 0 && turn == f.StallTurn {
		s.Status = session.StatusBusy
		f.transcripts[sessionID] = append(f.transcripts[sessionID], session.Message{ID: fmt.Sprintf("fake-u%d", turn), Type: session.MessageUser, Text: text})
		<-ctx.Done()
		return nil, ctx.Err()
	}

	f.turnCount = turn
	s.Status = session.StatusBusy
	userMsg := session.Message{ID: fmt.Sprintf("fake-u%d", turn), Type: session.MessageUser, Text: text}
	f.transcripts[sessionID] = append(f.transcripts[sessionID], userMsg)

	if reason, inject := f.FailTurns[turn]; inject {
		assistant := session.Message{
			ID:    fmt.Sprintf("fake-a%d", turn),
			Type:  session.MessageAssistant,
			Error: &session.Error{Code: session.ErrCodeProviderError, Message: reason},
		}
		f.transcripts[sessionID] = append(f.transcripts[sessionID], assistant)
		s.Status = session.StatusIdle
		f.noteEvent()
		return &assistant, fmt.Errorf("%s", reason)
	}

	tools := 1
	if f.ToolsPerTurn != nil {
		tools = f.ToolsPerTurn(turn)
	}
	assistant := session.Message{
		ID:   fmt.Sprintf("fake-a%d", turn),
		Type: session.MessageAssistant,
		Cost: &session.Cost{InputTokens: 100, OutputTokens: 20},
	}
	for i := 0; i < tools; i++ {
		f.toolSeq++
		assistant.Parts = append(assistant.Parts, session.Part{
			Type: session.PartTool,
			Text: fmt.Sprintf("scripted tool call %d (turn %d)", f.toolSeq, turn),
			Tool: &session.ToolPart{
				CallID: fmt.Sprintf("fake-call-%d", f.toolSeq),
				Name:   "scripted_edit",
				State:  session.ToolState{Status: session.ToolStatusCompleted},
			},
		})
	}
	if f.LossTurn > 0 && turn == f.LossTurn {
		// The silent-loss shape: the turn SETTLES (the message
		// returns) but the transcript pair is dropped — the ledger
		// and the transcript diverge, and the end-condition must
		// catch it LOUD.
		s.Status = session.StatusIdle
		f.noteEvent()
		return &assistant, nil
	}
	f.transcripts[sessionID] = append(f.transcripts[sessionID], assistant)
	s.Status = session.StatusIdle
	if f.LatchBusyAfterTurn > 0 && turn == f.LatchBusyAfterTurn {
		// The wedged-busy injector: the turn settled but the
		// status latches busy forever (IC-4 at chain depth).
		s.Status = session.StatusBusy
	}
	f.noteEvent()
	return &assistant, nil
}

// CountMessages is the transcript's ground-truth count (the #1481/#754
// count oracle; the loss injector diverges it from the ledger).
func (f *FakeHarness) CountMessages(_ context.Context, _, _, sessionID string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.transcripts[sessionID]), nil
}

// GetHistory walks the FULL transcript (B8's rule — the mock serves the
// whole walk, never a page).
func (f *FakeHarness) GetHistory(_ context.Context, _, _, sessionID string) ([]session.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]session.Message, len(f.transcripts[sessionID]))
	copy(out, f.transcripts[sessionID])
	return out, nil
}

// Release models the process.model shapes: child_per_session marks the
// child stopped (the next Send re-attaches); multi_session_server is a
// no-op success (the Adapter contract: the opencode class has nothing
// to stop — sessions are records).
func (f *FakeHarness) Release(_ context.Context, _, _, sessionID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.releases++
	switch f.processModel {
	case ProcessModelChildPerSession:
		f.released[sessionID] = true
		return nil
	case ProcessModelMultiSessionServer:
		return nil
	default:
		return fmt.Errorf("fake harness: no process.model binding (got %q) — a difference not in the registry is a defect", f.processModel)
	}
}

// noteEvent advances the bounded ring (memory bounded — the ring length
// is asserted ≤ its cap after the 200-turn chain). Called with the lock
// held.
func (f *FakeHarness) noteEvent() {
	f.eventRing++
	if f.eventRing > fakeEventRingCap {
		f.eventRing = fakeEventRingCap
	}
}
