// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ssereconnect

// fakeharness.go — the scripted harness stream at the CONTRACT level.
//
// The fake harness is the harness SEAM at the interface, not a wire
// fake: it emits ABI contract events (proto-encoded abiv1.Event behind
// a one-byte envelope) into the REAL sessionstate.Authority through the
// REAL Ingest/parse path. The per-harness WIRE translation deliberately
// lives in the adapters (pkg/agent/{pi,opencode}) — a suite-local wire
// fake would duplicate it (tests/harness/README.md construction notes;
// the ONE-implementation rule's spirit). What the handle DOES vary here
// is the declared settle witness's shape (§1.3 witness.settle): pi's
// agent_settled arrives as its own async record BEFORE the idle
// declaration; opencode's synchronous response carries the settle
// itself. The assertions read both identically — idle truth only
// against the declared witness, never before it (the ONE busy
// vocabulary; design-0055).
//
// The scripted turn is the disconnect driver's script: a busy turn
// (message start → text deltas → a tool call RUNNING → completion →
// the settle witness → idle) whose slices the reconnect matrix can
// interleave with forced disconnects — the harness CONTINUES THROUGH
// the disconnect (the turn runs on while the consumer is gone), which
// is exactly the live system the reconnect must restore CURRENT truth
// from.

import (
	"fmt"
	"sync"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// Phase is the harness's ACTUAL scripted phase — the busy-truth oracle
// every surface's answer is compared against.
type Phase int

const (
	PhaseIdle        Phase = iota // no turn running; the last settle witness landed
	PhaseTurnStream               // a turn is streaming text deltas
	PhaseToolRunning              // a tool call is RUNNING mid-turn
)

func (p Phase) String() string {
	switch p {
	case PhaseIdle:
		return "idle"
	case PhaseTurnStream:
		return "turn-stream"
	case PhaseToolRunning:
		return "tool-running"
	}
	return fmt.Sprintf("phase(%d)", int(p))
}

// Busy reports whether the phase carries live-turn busy truth (the
// live-turn never-idle guard's oracle side).
func (p Phase) Busy() bool {
	return p != PhaseIdle
}

// envelopeMagic prefixes every claimed-projectable payload. Any payload
// WITHOUT the magic is nothing-projectable (the SSE comment/heartbeat
// class) — dropped + counted; a magic-prefixed payload that fails to
// decode CLAIMED projectability — wire drift, (nil, true, err): err
// governs, never ok (the #1291 r5 rule; the SIGSEGV class it closed).
const envelopeMagic = byte(0xE7)

// contractIdentityParser is the fake harness's translation: the scripted
// wire IS the contract vocabulary (the envelope + proto encoding), so
// the parse path and BOTH classification arms are exercised for real —
// the classification contract (nothing-projectable dropped+counted;
// claimed-projectable decode failure logged+counted, never fatal) is
// B6's torn-frame arm and is pinned end-to-end through Ingest.
type contractIdentityParser struct{}

func (contractIdentityParser) Parse(raw []byte) (evt *abiv1.Event, ok bool, err error) {
	if len(raw) == 0 || raw[0] != envelopeMagic {
		return nil, false, nil
	}
	var e abiv1.Event
	if uerr := proto.Unmarshal(raw[1:], &e); uerr != nil {
		return nil, true, fmt.Errorf("claimed-projectable envelope failed to decode: %w", uerr)
	}
	return &e, true, nil
}

// markDefect is the born-red A/B's scripted defect (contract rule 2: a
// suite whose assertions cannot fail pins nothing — this knob drives the
// DEFECT through the REAL pipeline, not merely at the comparator): WHICH
// state mark the scripted harness suppresses. The harness's actual phase
// (the busy-truth oracle) advances REGARDLESS — only the mark the
// platform carries goes missing, which is exactly the incident shapes'
// substrate: a harness whose truth the stream's consumers never learn.
type markDefect int

const (
	markDefectNone markDefect = iota
	// markDefectBusy suppresses the turn-open BUSY mark — the
	// 2026-12-14 owner-observed reconnect-staleness shape ("not properly
	// reconnect its sse stream to show busy status"): the harness IS
	// mid-turn, the status mark never reaches the stream, and the
	// reconnecting fold (the session-view surface) reads stale-idle
	// while the turn runs. The authority's busy-from-data arm (#1574)
	// independently covers its own surface — the fold's live path trusts
	// the harness-attested mark by contract, so the fold is where this
	// defect SURVIVES the pipeline; the suite's three-surface agreement
	// is what catches it.
	markDefectBusy
	// markDefectIdle suppresses the turn-end IDLE declaration — the
	// 2026-12-18 storm shape: the harness settled, every surface still
	// answers busy (phantom busy — the settle witness landed, the
	// declaration never did).
	markDefectIdle
)

// fakeHarness is one scripted harness world's stream source.
type fakeHarness struct {
	t      *testing.T
	h      Handle
	auth   *sessionstate.Authority
	ledger *foldLedger

	// defect is the born-red A/B's scripted state-mark suppression
	// (markDefectNone = the honest harness — every matrix cell runs it).
	defect markDefect

	mu       sync.Mutex
	phases   map[string]Phase
	turns    map[string]int
	tagSeq   int
	emittedN int
	lastSeq  uint64
}

func newFakeHarness(t *testing.T, h Handle, auth *sessionstate.Authority, ledger *foldLedger) *fakeHarness {
	return &fakeHarness{
		t:      t,
		h:      h,
		auth:   auth,
		ledger: ledger,
		// defect is the HONEST harness by default (markDefectNone — no
		// state mark suppressed): every matrix cell runs it; the born-red
		// world pin (TestWorldBornRed_StaleBusyAfterReconnectRedsTheSuite)
		// is the only driver that swaps it for a scripted defect.
		defect: markDefectNone,
		phases: map[string]Phase{},
		turns:  map[string]int{},
	}
}

// emit ingests one scripted event through the REAL parse path, stamps
// it with the payload-level identity tag, and books the emission into
// the fold ledger. The authority's seq assignment is asserted gapless
// per emission (the seq contract every replay rests on).
func (f *fakeHarness) emit(evt *abiv1.Event) {
	f.t.Helper()
	f.mu.Lock()
	f.tagSeq++
	tag := fmt.Sprintf("%s%d", tagPrefix, f.tagSeq)
	evt.MessageId = tag
	f.mu.Unlock()

	before := f.seqNow()
	raw, err := proto.Marshal(evt)
	if err != nil {
		f.t.Fatalf("scripted event does not marshal: %v", err)
	}
	f.auth.Ingest(append([]byte{envelopeMagic}, raw...))
	after := f.seqNow()
	if after != before+1 {
		f.t.Fatalf("the authority's seq assignment broke: seq %d → %d across one emission (the seq contract is gapless; every replay rests on it)", before, after)
	}
	f.ledger.recordEmitted(after, tag)
	f.mu.Lock()
	f.emittedN++
	f.lastSeq = after
	f.mu.Unlock()
}

func (f *fakeHarness) seqNow() uint64 {
	_, high := f.auth.ReplayWindow()
	return high
}

// phase reads the harness's actual phase for one session.
func (f *fakeHarness) phase(sid string) Phase {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.phases[sid]
}

func (f *fakeHarness) setPhase(sid string, p Phase) {
	f.mu.Lock()
	f.phases[sid] = p
	f.mu.Unlock()
}

// beginTurn opens turn k on sid: the busy mark (the ONE vocabulary's
// in-flight value — only idle declares a turn ended), the message
// start, and the streaming text part (busy-from-data: an in-flight
// model stream). Under markDefectBusy the busy mark is the suppressed
// defect: the phase oracle advances, the mark never emits.
func (f *fakeHarness) beginTurn(sid string) int {
	f.mu.Lock()
	f.turns[sid]++
	k := f.turns[sid]
	f.mu.Unlock()
	if f.defect != markDefectBusy {
		f.emit(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, SessionId: sid,
			Status: abiv1.SessionStatus_SESSION_STATUS_BUSY})
	}
	textPart := fmt.Sprintf("p%d.text", k)
	f.emit(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_MESSAGE_START, SessionId: sid,
		MessageId: fmt.Sprintf("m%d", k)})
	f.emit(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_PART_START, SessionId: sid,
		PartId: textPart,
		Part: &abiv1.Part{Id: textPart, Type: abiv1.PartType_PART_TYPE_TEXT,
			Payload: &abiv1.Part_Text{Text: ""}}})
	f.setPhase(sid, PhaseTurnStream)
	return k
}

// streamDeltas emits n text deltas (the turn-stream body).
func (f *fakeHarness) streamDeltas(sid string, n int) {
	f.mu.Lock()
	k := f.turns[sid]
	f.mu.Unlock()
	textPart := fmt.Sprintf("p%d.text", k)
	for i := 0; i < n; i++ {
		f.emit(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_PART_DELTA, SessionId: sid,
			PartId: textPart,
			Delta:  fmt.Sprintf("d%d.%d ", k, i)})
	}
}

// beginTool starts a tool call RUNNING (the mid-tool-call disconnect
// point; the busy-from-data truth: in_flight_parts > 0).
func (f *fakeHarness) beginTool(sid string) (partID, callID string) {
	k := f.turns[sid]
	partID, callID = fmt.Sprintf("p%d.tool", k), fmt.Sprintf("call_%d", k)
	f.emit(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_PART_START, SessionId: sid,
		PartId: partID,
		Part: &abiv1.Part{Id: partID, Type: abiv1.PartType_PART_TYPE_TOOL,
			Payload: &abiv1.Part_Tool{Tool: &abiv1.ToolPart{
				CallId: callID, Name: "bash", Input: []byte(`{"command":"echo mid-tool"}`),
				State: &abiv1.ToolState{Status: abiv1.ToolStatus_TOOL_STATUS_RUNNING},
			}}}})
	f.setPhase(sid, PhaseToolRunning)
	return partID, callID
}

// completeTool completes the tool call.
func (f *fakeHarness) completeTool(sid, partID, callID string) {
	f.emit(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_PART_END, SessionId: sid,
		PartId: partID,
		Part: &abiv1.Part{Id: partID, Type: abiv1.PartType_PART_TYPE_TOOL,
			Payload: &abiv1.Part_Tool{Tool: &abiv1.ToolPart{
				CallId: callID, Name: "bash", Input: []byte(`{"command":"echo mid-tool"}`),
				Output: []byte("mid-tool"),
				State:  &abiv1.ToolState{Status: abiv1.ToolStatus_TOOL_STATUS_COMPLETED},
			}}}})
	f.setPhase(sid, PhaseTurnStream)
}

// endTurn closes the turn per the handle's declared settle witness:
// pi's agent_settled arrives as its own async record BEFORE the idle
// declaration; opencode's synchronous response carries the settle
// itself (the idle rides it). Either way the idle is declared ONLY
// here — the settle contract the busy truth reads.
// endTurn closes the turn per the handle's declared settle witness:
// pi's agent_settled arrives as its own async record BEFORE the idle
// declaration; opencode's synchronous response carries the settle
// itself (the idle rides it). Either way the idle is declared ONLY
// here — the settle contract the busy truth reads. Under markDefectIdle
// the idle declaration is the suppressed defect: the witness (pi's)
// still lands, the phase oracle settles, the declaration never emits.
func (f *fakeHarness) endTurn(sid string) {
	f.mu.Lock()
	k := f.turns[sid]
	f.mu.Unlock()
	textPart := fmt.Sprintf("p%d.text", k)
	f.emit(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_PART_END, SessionId: sid,
		PartId: textPart,
		Part: &abiv1.Part{Id: textPart, Type: abiv1.PartType_PART_TYPE_TEXT,
			Payload: &abiv1.Part_Text{Text: fmt.Sprintf("turn %d complete", k)}}})
	f.emit(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_MESSAGE_END, SessionId: sid,
		MessageId: fmt.Sprintf("m%d", k)})
	if f.h.SettleWitnessPrecedesIdle {
		// The §1.3 witness.settle=agent_settled binding: pi's settle is
		// its own async record — the ONLY idle-transition proof lands
		// before the idle declaration.
		f.emit(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_SESSION_UPDATED, SessionId: sid})
	}
	if f.defect != markDefectIdle {
		f.emit(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, SessionId: sid,
			Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	}
	f.setPhase(sid, PhaseIdle)
}

// ---- the torn/malformed-frame arms (B6's classification contract) ----

// emitNothingProjectable ingests a payload with no projectable content
// (the heartbeat/comment class): dropped + counted, never fatal, no seq
// consumed.
func (f *fakeHarness) emitNothingProjectable() {
	f.t.Helper()
	before := f.seqNow()
	f.auth.Ingest([]byte{0x00, 0x01})
	if after := f.seqNow(); after != before {
		f.t.Fatalf("a nothing-projectable payload consumed a seq (%d → %d) — silence must not move the stream", before, after)
	}
}

// emitClaimedProjectableTorn ingests a magic-prefixed payload whose
// body fails to decode: the wire-drift class — (nil, true, err), err
// governs, logged + counted, never fatal, no seq consumed.
func (f *fakeHarness) emitClaimedProjectableTorn() {
	f.t.Helper()
	before := f.seqNow()
	f.auth.Ingest([]byte{envelopeMagic, 0xDE, 0xAD, 0xBE, 0xEF})
	if after := f.seqNow(); after != before {
		f.t.Fatalf("a torn claimed-projectable payload consumed a seq (%d → %d) — wire drift must not move the stream", before, after)
	}
}
