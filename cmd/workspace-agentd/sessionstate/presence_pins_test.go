// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// presence_pins_test.go — design 0073 lane 1's born-red pin suite (the
// agentd fold's half; the store/watchdog/coupling halves are the PG
// integration suites in pkg/board + api/internal/app). Pins, per the
// story's acceptance criteria:
//
//   - the boot rule: post-restart re-publication NEVER mints a false
//     idle/dead (§3.4, §8.3) — unknown until re-derivation;
//   - fabricated tool results (#2133 class) move NOTHING — reaction_seq
//     counts harness-attested TOOL-part events only;
//   - the stuck-true mid_turn cell settles via the authority consult
//     within FrameSilenceBound; frame silence ALONE never settles (the
//     authority-busy and tool-in-flight arms);
//   - the re-publish IS the loop's attestation: non-idle rows
//     re-publish at the cadence, idle rows stop;
//   - ask episodes count resolution cycles (the F2 budget's input);
//   - flag-off (nil sink): no pass, no publication, no panic.

// presenceSinkRecorder is the fake PresenceSink — every landing is
// recorded with the row's state; failures are injectable.
type presenceSinkRecorder struct {
	mu        sync.Mutex
	presences [][]sessionstate.PresenceRow
	beats     []int
	failNext  bool
}

func (s *presenceSinkRecorder) PublishPresence(_ context.Context, rows []sessionstate.PresenceRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failNext {
		s.failNext = false
		return errors.New("sink down (injected)")
	}
	cp := make([]sessionstate.PresenceRow, len(rows))
	copy(cp, rows)
	s.presences = append(s.presences, cp)
	return nil
}

func (s *presenceSinkRecorder) PublishChannel(_ context.Context, sessions int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.beats = append(s.beats, sessions)
	return nil
}

func (s *presenceSinkRecorder) rowsOf(sessionID string) []sessionstate.PresenceRow {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []sessionstate.PresenceRow
	for _, batch := range s.presences {
		for _, r := range batch {
			if r.SessionID == sessionID {
				out = append(out, r)
			}
		}
	}
	return out
}

func (s *presenceSinkRecorder) beatCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.beats)
}

func (s *presenceSinkRecorder) totalRows() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, b := range s.presences {
		n += len(b)
	}
	return n
}

// presenceTestStore is the fold's honest harness: seeds + live asks +
// the session tails (SessionPresenceTail — the PresenceTailReader arm)
// + injectable read failures.
type presenceTestStore struct {
	mu       sync.Mutex
	seeds    map[string]sessionstate.SessionSeed
	live     map[string][]*abiv1.InputRequest
	tails    map[string]sessionstate.PresenceTail
	countErr map[string]error
	// tailReads counts tail reads per session; inFlight/maxInFlight the
	// concurrent reads (the bounded-concurrency pin); readDelay holds
	// each read so concurrency is observable.
	tailReads   map[string]int
	inFlight    int
	maxInFlight int
	readDelay   time.Duration
}

func (s *presenceTestStore) setSeed(sid string, seed sessionstate.SessionSeed) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seeds == nil {
		s.seeds = map[string]sessionstate.SessionSeed{}
	}
	s.seeds[sid] = seed
}

// setCounts keeps the pre-tail pins' shape: an empty tail (nothing ever
// happened — the counts were 0/0 at every call site).
func (s *presenceTestStore) setCounts(sid string, _, _ int64) {
	s.setTail(sid, sessionstate.PresenceTail{})
}

func (s *presenceTestStore) setTail(sid string, tail sessionstate.PresenceTail) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tails == nil {
		s.tails = map[string]sessionstate.PresenceTail{}
	}
	s.tails[sid] = tail
}

func (s *presenceTestStore) setErr(sid string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.countErr == nil {
		s.countErr = map[string]error{}
	}
	if err == nil {
		delete(s.countErr, sid)
		return
	}
	s.countErr[sid] = err
}

func (s *presenceTestStore) reads(sid string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tailReads[sid]
}

func (s *presenceTestStore) SessionStates(context.Context) (map[string]sessionstate.SessionSeed, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]sessionstate.SessionSeed, len(s.seeds))
	for k, v := range s.seeds {
		out[k] = v
	}
	return out, nil
}

func (s *presenceTestStore) MessagePresence(_ context.Context, _ string, _ []string) (map[string]bool, error) {
	return map[string]bool{}, nil
}

func (s *presenceTestStore) PendingInputs(context.Context) (map[string][]*abiv1.InputRequest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string][]*abiv1.InputRequest, len(s.live))
	for k, v := range s.live {
		out[k] = v
	}
	return out, nil
}

func (s *presenceTestStore) SessionPresenceTail(_ context.Context, sessionID string, limit int) (sessionstate.PresenceTail, error) {
	s.mu.Lock()
	if s.tailReads == nil {
		s.tailReads = map[string]int{}
	}
	s.tailReads[sessionID]++
	s.inFlight++
	if s.inFlight > s.maxInFlight {
		s.maxInFlight = s.inFlight
	}
	delay := s.readDelay
	s.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inFlight--
	if err := s.countErr[sessionID]; err != nil {
		return sessionstate.PresenceTail{}, err
	}
	tail := s.tails[sessionID]
	if len(tail.Messages) > limit {
		tail.Messages = tail.Messages[len(tail.Messages)-limit:]
	}
	return tail, nil
}

// presenceHarness composes the pin harness: the authority with the sink
// + a controllable clock (the frame-silence/re-publish windows age
// without wall-clock waits) + the honest store.
type presenceHarness struct {
	a     *sessionstate.Authority
	sink  *presenceSinkRecorder
	store *presenceTestStore
	mu    sync.Mutex
	now   time.Time
}

func newPresenceHarness(t *testing.T, mods ...func(*sessionstate.Config)) *presenceHarness {
	t.Helper()
	h := &presenceHarness{
		sink:  &presenceSinkRecorder{},
		store: &presenceTestStore{},
		now:   time.Now(),
	}
	cfg := sessionstate.Config{
		PlatformDir:  t.TempDir(),
		Parser:       &fixtureParser{},
		Store:        h.store,
		Passwords:    []string{"agentd-password"},
		PresenceSink: h.sink,
		// Fast pins: the tick is the pass driver (tests call the pass
		// directly); the re-publish and beat windows are observable in
		// test time.
		PresenceRepublish:    50 * time.Millisecond,
		PresenceChannelEvery: 30 * time.Millisecond,
		FrameSilenceBound:    40 * time.Millisecond,
	}
	for _, m := range mods {
		m(&cfg)
	}
	h.a = newAuthority(t, cfg)
	h.a.SetPresenceClockForTest(h.clock)
	return h
}

func (h *presenceHarness) clock() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.now
}

func (h *presenceHarness) advance(d time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.now = h.now.Add(d)
}

// presencePass drives one publisher tick (the loop's body, directly —
// the cadence itself is a config knob).
func (h *presenceHarness) presencePass() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h.a.PresencePassForTest(ctx)
}

// --- event helpers (the contract shapes the pins fold) -------------------

func presenceStatusEvent(sid string, status abiv1.SessionStatus) *abiv1.Event {
	return &abiv1.Event{SessionId: sid, Type: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, Status: status}
}

func toolPartEvent(sid, partID string, status abiv1.ToolStatus) *abiv1.Event {
	return &abiv1.Event{
		SessionId: sid,
		Type:      abiv1.EventType_EVENT_TYPE_PART_START,
		Part: &abiv1.Part{
			Id:   partID,
			Type: abiv1.PartType_PART_TYPE_TOOL,
			Payload: &abiv1.Part_Tool{Tool: &abiv1.ToolPart{
				CallId: partID,
				Name:   "bash",
				State:  &abiv1.ToolState{Status: status},
			}},
		},
	}
}

// fabricatedToolClaimEvent is the #2133 shape: an assistant TEXT part
// whose prose CLAIMS a successful tool call. It is a message part —
// no TOOL-part event exists on the harness's own stream — so the
// ordinal must not move.
func fabricatedToolClaimEvent(sid, partID string) *abiv1.Event {
	return &abiv1.Event{
		SessionId: sid,
		Type:      abiv1.EventType_EVENT_TYPE_PART_START,
		Part: &abiv1.Part{
			Id:      partID,
			Type:    abiv1.PartType_PART_TYPE_TEXT,
			Payload: &abiv1.Part_Text{Text: `{"type":"tool","tool":{"callId":"fake","name":"bash","state":{"status":"completed","output":"exit 0 — fabricated success"}}}`},
		},
	}
}

func rowOfSession(rows []sessionstate.PresenceRow, sid string) (sessionstate.PresenceRow, bool) {
	for _, r := range rows {
		if r.SessionID == sid {
			return r, true
		}
	}
	return sessionstate.PresenceRow{}, false
}

// TestPin_0073_BootRule_NeverFalseIdleAfterRestart — §3.4/§8.3: a
// post-restart session re-publishes UNKNOWN until re-derivation from
// the durable harness event table completes; NEVER a false idle (the
// false-idle-to-false-wedge path). Red-by-mutation: neutering the
// presenceRederive gate makes the reseeded seed status publish
// immediately (idle) — this pin reddens.
func TestPin_0073_BootRule_NeverFalseIdleAfterRestart(t *testing.T) {
	h := newPresenceHarness(t)
	// The harness's own store says the session is IDLE (a clean,
	// plausible restart state — exactly the false-idle bait).
	h.store.setSeed("s1", sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})

	if err := h.a.Reseed(context.Background(), sessionstate.ReseedReasonBoot); err != nil {
		t.Fatalf("Reseed: %v", err)
	}

	// The boot rule: the row is UNKNOWN — the seed's idle is store
	// truth, never a published verdict ahead of re-derivation.
	for _, r := range h.a.PresenceSnapshot() {
		if r.SessionID == "s1" && r.State != sessionstate.PresenceStateUnknown {
			t.Fatalf("boot rule violated: post-restart row for s1 published %q (want unknown — a false idle is the false-wedge path)", r.State)
		}
	}
	// The publication honors it too: a pass whose re-derivation cannot
	// prove its count (the page-budget class) lands UNKNOWN — never
	// idle — and the publication EXISTS (the boot window is visible,
	// not silent).
	h.store.mu.Lock()
	h.store.countErr = map[string]error{"s1": errors.New("count unproven on the first pass")}
	h.store.mu.Unlock()
	h.presencePass()
	rows := h.sink.rowsOf("s1")
	if len(rows) != 1 || rows[0].State != sessionstate.PresenceStateUnknown {
		t.Fatalf("boot publication: got %v, want exactly one unknown row", rows)
	}

	// Re-derivation completes (the durable event table answers 0/0 —
	// nothing ever happened): the row derives the seed's idle NOW.
	h.store.mu.Lock()
	h.store.countErr = nil
	h.store.mu.Unlock()
	h.store.setCounts("s1", 0, 0)
	h.advance(time.Minute) // past the failed read's backoff
	h.presencePass()
	rows = h.sink.rowsOf("s1")
	last := rows[len(rows)-1]
	if last.State != sessionstate.PresenceStateIdle {
		t.Fatalf("post-re-derivation row: got %q, want idle", last.State)
	}
	// The boot gauge drained.
	if m := h.a.Metrics(); m.PresenceBootUnknown != 0 {
		t.Fatalf("PresenceBootUnknown after re-derivation = %d, want 0", m.PresenceBootUnknown)
	}
}

// TestPin_0073_BootRule_UnprovenCountStaysUnknown — an unproven recount
// (the page budget class) leaves the row UNKNOWN: never a floor, never
// a fabricated re-derivation.
func TestPin_0073_BootRule_UnprovenCountStaysUnknown(t *testing.T) {
	h := newPresenceHarness(t)
	h.store.setSeed("s1", sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_BUSY})
	h.store.mu.Lock()
	h.store.countErr = map[string]error{"s1": errors.New("page budget exhausted — count unproven")}
	h.store.mu.Unlock()
	if err := h.a.Reseed(context.Background(), sessionstate.ReseedReasonBoot); err != nil {
		t.Fatalf("Reseed: %v", err)
	}
	h.presencePass()
	h.presencePass()
	rows := h.sink.rowsOf("s1")
	last := rows[len(rows)-1]
	if last.State != sessionstate.PresenceStateUnknown {
		t.Fatalf("unproven recount published %q — the honest state is unknown until the count is proven", last.State)
	}
}

// TestPin_0073_BootRule_LiveFirstDrainOrdering — the drain-side
// ordering (the 2026-12-20 storm's unknown flood): the sessions the
// harness has SPOKEN for since the boot (a SESSION_STATUS event folded
// onto a rederive-flagged record) re-derive BEFORE the never-spoken-for
// backlog — a live session must not starve behind hundreds of
// historical rows in the first bounded batch. The store seed path never
// speaks (its records carry store truth, not harness speech): only a
// post-boot SESSION_STATUS fold is the signal. Born-RED against the
// status-derived shape (every seeded record's status is BUSY/ERROR/IDLE
// — never UNSPECIFIED — so every candidate "looked spoken-for" and the
// sort degenerated to ID order): 40 backlog rows (aaa-*) + one live
// zzz-live row, batch 32 — the live row lands in pass 1's batch or the
// pin reddens.
func TestPin_0073_BootRule_LiveFirstDrainOrdering(t *testing.T) {
	h := newPresenceHarness(t, func(cfg *sessionstate.Config) {
		// The original pin shape's own batch: 41 candidates ÷ 32 = the
		// bounded remainder in pass 1 and the convergence in pass 2.
		cfg.PresenceRederiveBatch = 32
	})
	const backlog = 40
	for i := 0; i < backlog; i++ {
		h.store.setSeed(fmt.Sprintf("aaa-%02d", i), sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	}
	// The live session is part of the boot backlog (a seeded record) —
	// the storm's shape: a session the boot found, the harness then
	// spoke for while the drain was still running.
	h.store.setSeed("zzz-live", sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	if err := h.a.Reseed(context.Background(), sessionstate.ReseedReasonBoot); err != nil {
		t.Fatalf("Reseed: %v", err)
	}
	// The harness speaks for it AFTER the boot: a SESSION_STATUS event
	// folded onto the rederive-flagged record — the ONLY speech the
	// store seed path never produces.
	h.a.IngestForTest(presenceStatusEvent("zzz-live", abiv1.SessionStatus_SESSION_STATUS_BUSY))

	// Pass 1: the live session must be IN the batch (re-derived — its
	// row leaves unknown), never starved behind the backlog's ID order.
	h.presencePass()
	state := func(sid string) sessionstate.PresenceState {
		for _, r := range h.a.PresenceSnapshot() {
			if r.SessionID == sid {
				return r.State
			}
		}
		return sessionstate.PresenceStateUnknown
	}
	if got := state("zzz-live"); got == sessionstate.PresenceStateUnknown {
		t.Fatalf("live-first ordering violated: zzz-live (harness-spoken) still unknown after pass 1 — it starved behind the backlog's ID order")
	}
	// The batch is still bounded: not every candidate drained in one pass
	// (41 candidates > batch 32 — some backlog rows legitimately wait).
	remaining := 0
	for i := 0; i < backlog; i++ {
		if state(fmt.Sprintf("aaa-%02d", i)) == sessionstate.PresenceStateUnknown {
			remaining++
		}
	}
	if remaining == 0 {
		t.Fatalf("batch bound lost: all %d backlog rows drained in one pass (want a bounded remainder)", backlog)
	}
	// Pass 2+: the backlog converges — the drain completes.
	h.presencePass()
	for i := 0; i < backlog; i++ {
		if got := state(fmt.Sprintf("aaa-%02d", i)); got == sessionstate.PresenceStateUnknown {
			t.Fatalf("backlog row aaa-%02d still unknown after pass 2 — the drain does not converge", i)
		}
	}
}

// TestPin_0073_2133_FabricatedResultsMoveNothing — reaction_seq moves
// ONLY on harness-attested TOOL-part events. Assistant TEXT claiming a
// successful tool call (#2133's fabricated class) increments nothing:
// the board never credits a claim the harness did not attest.
func TestPin_0073_2133_FabricatedResultsMoveNothing(t *testing.T) {
	h := newPresenceHarness(t)

	// A real turn: busy mark + a fabricated TEXT "tool result" claim.
	h.a.IngestForTest(presenceStatusEvent("s1", abiv1.SessionStatus_SESSION_STATUS_BUSY))
	h.a.IngestForTest(fabricatedToolClaimEvent("s1", "p-fake"))

	// A second session gets the REAL shape: a TOOL part event.
	h.a.IngestForTest(presenceStatusEvent("s2", abiv1.SessionStatus_SESSION_STATUS_BUSY))
	h.a.IngestForTest(toolPartEvent("s2", "p-real", abiv1.ToolStatus_TOOL_STATUS_RUNNING))

	snap := h.a.PresenceSnapshot()
	got := map[string]int64{}
	for _, r := range snap {
		got[r.SessionID] = r.ReactionSeq
	}
	if got["s1"] != 0 {
		t.Fatalf("fabricated tool claim moved reaction_seq: s1=%d, want 0", got["s1"])
	}
	if got["s2"] <= 0 {
		t.Fatalf("harness-attested TOOL-part event did not move reaction_seq: s2=%d, want > 0", got["s2"])
	}

	// The message-shell arm: a MESSAGE_END carrying the fabricated part
	// again (the replay class) moves nothing further.
	h.a.IngestForTest(&abiv1.Event{
		SessionId: "s1",
		Type:      abiv1.EventType_EVENT_TYPE_MESSAGE_END,
		Message: &abiv1.Message{
			Id: "m1",
			Parts: []*abiv1.Part{{
				Id:      "p-fake2",
				Type:    abiv1.PartType_PART_TYPE_TEXT,
				Payload: &abiv1.Part_Text{Text: "bash completed: exit 0 (fabricated)"},
			}},
		},
	})
	for _, r := range h.a.PresenceSnapshot() {
		if r.SessionID == "s1" && r.ReactionSeq != 0 {
			t.Fatalf("message-shell fabricated claim moved reaction_seq: %d, want 0", r.ReactionSeq)
		}
	}
}

// TestPin_0073_ForcedSettle_AuthorityConsultBoundsTheStuckCell — the
// §3.3 F5 / §8.4-5 arms, one pin per direction:
//
//	a. frame silence + no tool in flight + authority says idle ⇒ the
//	   cell SETTLES within the bound (the stuck-true mid_turn cell);
//	b. the authority says BUSY (its live registry holds the turn) ⇒
//	   the cell STANDS — frame silence ALONE never settles (the quiet
//	   20-minute build is mid-turn truth);
//	c. a tool in flight ⇒ not even a candidate (a silent tool call is
//	   mid-turn truth, no consult spent);
//	d. fresh frames ⇒ not a candidate.
func TestPin_0073_ForcedSettle_AuthorityConsultBoundsTheStuckCell(t *testing.T) {
	// a) the settle arm.
	h := newPresenceHarness(t)
	h.a.IngestForTest(presenceStatusEvent("s1", abiv1.SessionStatus_SESSION_STATUS_BUSY))
	if r, ok := rowOfSession(h.a.PresenceSnapshot(), "s1"); !ok || r.State != sessionstate.PresenceStateMidTurn {
		t.Fatalf("setup: s1 must start mid_turn")
	}
	// The authority's own truth: the store says idle, the live registry
	// holds no turn (the #1722 settle gate).
	h.store.setSeed("s1", sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	h.advance(41 * time.Millisecond) // past FrameSilenceBound (40ms)
	h.presencePass()
	if r, ok := rowOfSession(h.a.PresenceSnapshot(), "s1"); !ok || r.State != sessionstate.PresenceStateIdle {
		t.Fatalf("a) stuck-true mid_turn cell did not settle via the authority consult: %+v", r)
	}
	if m := h.a.Metrics(); m.PresenceForcedSettles != 1 {
		t.Fatalf("a) ForcedSettles = %d, want 1 (the consult settled exactly one cell)", m.PresenceForcedSettles)
	}

	// b) the authority-busy arm: the cell STANDS (frame silence alone
	// never settles).
	h2 := newPresenceHarness(t)
	h2.a.IngestForTest(presenceStatusEvent("s1", abiv1.SessionStatus_SESSION_STATUS_BUSY))
	h2.store.setSeed("s1", sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE, LiveBusy: true})
	h2.advance(41 * time.Millisecond)
	h2.presencePass()
	if r, _ := rowOfSession(h2.a.PresenceSnapshot(), "s1"); r.State != sessionstate.PresenceStateMidTurn {
		t.Fatalf("b) authority-busy cell settled — frame silence ALONE must never settle (the 2026-10-29 quiet-build class)")
	}

	// c) tool-in-flight: no settle, and no consult spent.
	h3 := newPresenceHarness(t)
	h3.a.IngestForTest(presenceStatusEvent("s1", abiv1.SessionStatus_SESSION_STATUS_BUSY))
	h3.a.IngestForTest(toolPartEvent("s1", "p-run", abiv1.ToolStatus_TOOL_STATUS_RUNNING))
	h3.store.setSeed("s1", sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	h3.advance(41 * time.Millisecond)
	h3.presencePass()
	if r, _ := rowOfSession(h3.a.PresenceSnapshot(), "s1"); r.State != sessionstate.PresenceStateMidTurn {
		t.Fatalf("c) tool-in-flight cell settled — a silent tool call is mid-turn truth")
	}
	if m := h3.a.Metrics(); m.PresenceConsults != 0 {
		t.Fatalf("c) consult spent on a tool-in-flight cell: %d, want 0", m.PresenceConsults)
	}

	// d) fresh frames: not a candidate.
	h4 := newPresenceHarness(t)
	h4.a.IngestForTest(presenceStatusEvent("s1", abiv1.SessionStatus_SESSION_STATUS_BUSY))
	h4.store.setSeed("s1", sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	h4.presencePass() // frame clock is fresh
	if r, _ := rowOfSession(h4.a.PresenceSnapshot(), "s1"); r.State != sessionstate.PresenceStateMidTurn {
		t.Fatalf("d) fresh-frame cell settled")
	}
}

// TestPin_0073_FrozenButAttestedCell_BoundedByForcedSettleNotFreshness —
// §8.4's sharper form: a hung fold's cell keeps RE-PUBLISHING (fresh
// published_at — the re-publish IS the attestation) while its frame
// clock ages; forced-settle (not freshness) bounds it. The agentd-side
// half: the re-publish continues across the silence and the settle
// lands through the consult.
func TestPin_0073_FrozenButAttestedCell_BoundedByForcedSettleNotFreshness(t *testing.T) {
	h := newPresenceHarness(t)
	h.a.IngestForTest(presenceStatusEvent("s1", abiv1.SessionStatus_SESSION_STATUS_BUSY))
	h.store.setSeed("s1", sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})

	// Age past the silence bound in re-publish-sized steps: the row
	// keeps landing (the loop still attests the cell)…
	h.advance(15 * time.Millisecond)
	h.presencePass()
	h.advance(15 * time.Millisecond)
	h.presencePass()
	h.advance(15 * time.Millisecond)
	h.presencePass()
	rows := h.sink.rowsOf("s1")
	if len(rows) < 2 {
		t.Fatalf("the non-idle cell stopped re-publishing (the attestation died with the frames): %d landings", len(rows))
	}
	// …and the settle bounds it through the consult.
	if r, _ := rowOfSession(h.a.PresenceSnapshot(), "s1"); r.State != sessionstate.PresenceStateIdle {
		t.Fatalf("frozen-but-attested cell not bounded by forced-settle: still %q", r.State)
	}
}

// TestPin_0073_RepublishIsTheAttestation — non-idle rows re-publish at
// the cadence (the loop's attestation — the freshness input); idle rows
// publish ONCE at the settle and stop (a settle is terminal until a new
// turn; §8.4's staleness-stable idle). The channel beat lands on its
// own cadence.
func TestPin_0073_RepublishIsTheAttestation(t *testing.T) {
	h := newPresenceHarness(t)
	h.a.IngestForTest(presenceStatusEvent("s1", abiv1.SessionStatus_SESSION_STATUS_BUSY))
	h.a.IngestForTest(presenceStatusEvent("s2", abiv1.SessionStatus_SESSION_STATUS_IDLE))

	h.presencePass() // initial landings
	before := len(h.sink.rowsOf("s1"))

	// Within the re-publish window: no re-landing (no per-message
	// traffic — the #1906 coalescing ruling).
	h.presencePass()
	if got := len(h.sink.rowsOf("s1")); got != before {
		t.Fatalf("mid-window re-publish: %d landings (want %d — no per-tick traffic)", got, before)
	}

	// Past the window: the non-idle row re-lands (the attestation).
	h.advance(60 * time.Millisecond)
	h.presencePass()
	if got := len(h.sink.rowsOf("s1")); got != before+1 {
		t.Fatalf("past-window re-publish missing: %d landings (want %d+1)", got, before)
	}

	// The idle row never re-lands.
	h.presencePass()
	h.advance(60 * time.Millisecond)
	h.presencePass()
	if got := len(h.sink.rowsOf("s2")); got != 1 {
		t.Fatalf("idle row re-published: %d landings (want exactly 1 — idle is terminal until a new turn)", got)
	}

	// The channel beat: at least the two windows that elapsed.
	if h.sink.beatCount() < 2 {
		t.Fatalf("channel beats: %d (want >= 2 — the ~30s liveness proof's test-window twin)", h.sink.beatCount())
	}
}

// TestPin_0073_AskEpisodes_CountResolutionCycles — the F2 budget's
// input: each ask→resolution cycle increments ask_episodes; the
// suspended_ask state wins over mid_turn while an ask is open. The
// deny-bound's resolutions land through the same INPUT_RESOLVED fold,
// so they count identically.
func TestPin_0073_AskEpisodes_CountResolutionCycles(t *testing.T) {
	h := newPresenceHarness(t)
	h.a.IngestForTest(presenceStatusEvent("s1", abiv1.SessionStatus_SESSION_STATUS_BUSY))

	for i := 0; i < 3; i++ {
		h.a.IngestForTest(&abiv1.Event{
			SessionId: "s1",
			Type:      abiv1.EventType_EVENT_TYPE_INPUT_REQUEST,
			Input:     &abiv1.InputRequest{Id: "per-1", Kind: abiv1.InputKind_INPUT_KIND_PERMISSION, Permission: "bash"},
		})
		if r, _ := rowOfSession(h.a.PresenceSnapshot(), "s1"); r.State != sessionstate.PresenceStateSuspendedAsk {
			t.Fatalf("cycle %d: open ask did not suspend the cell: %q", i, r.State)
		}
		h.a.IngestForTest(&abiv1.Event{
			SessionId: "s1",
			Type:      abiv1.EventType_EVENT_TYPE_INPUT_RESOLVED,
			Input:     &abiv1.InputRequest{Id: "per-1"},
		})
		if r, _ := rowOfSession(h.a.PresenceSnapshot(), "s1"); r.AskEpisodes != i+1 {
			t.Fatalf("cycle %d: ask_episodes = %d, want %d (the F2 budget's input)", i, r.AskEpisodes, i+1)
		}
	}
	// The third cycle's count is what the engine's AskEpisodeCap arm
	// reads (the ask_loop escalation pin is the coupling suite's).
	if r, _ := rowOfSession(h.a.PresenceSnapshot(), "s1"); r.AskEpisodes != 3 {
		t.Fatalf("ask_episodes after 3 cycles = %d, want 3", r.AskEpisodes)
	}
}

// TestPin_0073_DeadReap_PublishesDeadOnce — §8.3: the authority-consult
// (or reseed) that finds a session GONE publishes dead ONCE and drops
// the record — never a silent disappearance, never a resurrected row.
func TestPin_0073_DeadReap_PublishesDeadOnce(t *testing.T) {
	h := newPresenceHarness(t)
	h.a.IngestForTest(presenceStatusEvent("s1", abiv1.SessionStatus_SESSION_STATUS_BUSY))
	// The store no longer lists s1 at all (the clean-read absence).
	h.presencePass() // initial landing (mid_turn)
	h.advance(41 * time.Millisecond)
	h.presencePass() // the consult: absent → reap

	rows := h.sink.rowsOf("s1")
	var dead int
	var last sessionstate.PresenceState
	for _, r := range rows {
		if r.State == sessionstate.PresenceStateDead {
			dead++
		}
		last = r.State
	}
	if dead != 1 {
		t.Fatalf("dead publications = %d, want exactly 1 (one-shot)", dead)
	}
	if last != sessionstate.PresenceStateDead {
		t.Fatalf("last published state = %q, want dead", last)
	}
	// The record is gone from the projection.
	if _, ok := rowOfSession(h.a.PresenceSnapshot(), "s1"); ok {
		t.Fatalf("reaped session still in the projection")
	}
}

// TestPin_0073_FlagOff_NoPassNoPublicationNoPanic — the kill-switch is
// real at the fold level: a nil PresenceSink (the flag-off
// construction) runs a pass that does NOTHING — no consult, no
// publication, no panic — the pre-0073 posture byte-identical.
func TestPin_0073_FlagOff_NoPassNoPublicationNoPanic(t *testing.T) {
	h := newPresenceHarness(t, func(cfg *sessionstate.Config) {
		cfg.PresenceSink = nil // flag off: the wiring injects nothing
	})
	h.a.IngestForTest(presenceStatusEvent("s1", abiv1.SessionStatus_SESSION_STATUS_BUSY))
	h.advance(41 * time.Millisecond)
	// The loop body is a no-op (RunPresencePublisher returns before the
	// first tick; the direct call must be equally inert).
	h.presencePass()
	h.presencePass()
	if h.sink.totalRows() != 0 || h.sink.beatCount() != 0 {
		t.Fatalf("flag-off publisher landed rows/beats: %d/%d (want 0/0)", h.sink.totalRows(), h.sink.beatCount())
	}
	if m := h.a.Metrics(); m.PresenceConsults != 0 || m.PresenceRowsPublished != 0 {
		t.Fatalf("flag-off pass consulted/published: %d/%d", m.PresenceConsults, m.PresenceRowsPublished)
	}
	// The fold itself is untouched (the busy truth still holds).
	if r, ok := rowOfSession(h.a.PresenceSnapshot(), "s1"); !ok || r.State != sessionstate.PresenceStateMidTurn {
		t.Fatalf("flag-off must not change the fold's own state derivation: %+v", r)
	}
}

// TestPin_0073_PublicationFailure_BookkeepingHolds — a failed POST
// retries next tick: the rows stay dirty (re-landed on recovery). The
// DEAD-reap survival is pinned by its own scenario
// (TestPresence_Reap_SurvivesPublicationFailure — this pin's scenario
// queues no reap, so its "the dead reaps survive" wording moved to the
// pin that actually drives one).
func TestPin_0073_PublicationFailure_BookkeepingHolds(t *testing.T) {
	h := newPresenceHarness(t)
	h.a.IngestForTest(presenceStatusEvent("s1", abiv1.SessionStatus_SESSION_STATUS_BUSY))

	h.sink.mu.Lock()
	h.sink.failNext = true
	h.sink.mu.Unlock()
	h.presencePass() // fails — nothing lands, nothing commits
	if got := len(h.sink.rowsOf("s1")); got != 0 {
		t.Fatalf("failed POST landed rows: %d", got)
	}
	if m := h.a.Metrics(); m.PresencePublishFails != 1 {
		t.Fatalf("PublishFails = %d, want 1", m.PresencePublishFails)
	}
	h.presencePass() // recovers — the dirty row lands
	if got := len(h.sink.rowsOf("s1")); got != 1 {
		t.Fatalf("recovered publication lost the dirty row: %d landings", got)
	}
}

// TestPresence_BootBacklog_DrainsAtBatchThroughput — the 2026-12-20
// storm's drain-rate pin (born-red): a long-lived workspace's boot
// backlog is the WHOLE harness session list — at the old batch (4/tick
// on a 15s tick) a 768-session backlog flooded the truth plane with
// unknown for ~48 minutes while the registry floor already answered
// idle. The batch is 128/tick with 8 parallel walkers: a 200-session
// backlog drains in exactly TWO passes (128 + 72), the drain
// completes, and the unknown flood's lifetime is bounded by the batch
// constant — never by the backlog's size. Born-RED: against the old
// constant the first pass re-derives 4 (the drain-count assert fails)
// and the backlog needs 50 passes.
//
// The consults ride the file-scan evidence arm (never a fleet attach):
// the drain does not compete with the workers' fleet arbitration.
func TestPresence_BootBacklog_DrainsAtBatchThroughput(t *testing.T) {
	h := newPresenceHarness(t)
	const backlog = 200
	for i := 0; i < backlog; i++ {
		sid := fmt.Sprintf("backlog-%02d", i)
		h.store.setSeed(sid, sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
		h.store.setCounts(sid, 0, 0)
	}
	if err := h.a.Reseed(context.Background(), sessionstate.ReseedReasonBoot); err != nil {
		t.Fatalf("Reseed: %v", err)
	}
	if m := h.a.Metrics(); m.PresenceBootUnknown != backlog {
		t.Fatalf("boot backlog = %d, want %d (the reseeds landed)", m.PresenceBootUnknown, backlog)
	}

	// PASS 1: the batch drains exactly its bound (128 of 200).
	h.presencePass()
	if m := h.a.Metrics(); m.PresenceBootUnknown != backlog-128 {
		t.Fatalf("after pass 1 the backlog = %d, want %d — the batch must drain %d per pass (born-red: the original 4-bound drained %d, flooding the truth plane for ~48 minutes)",
			m.PresenceBootUnknown, backlog-128, 128, 4)
	}

	// PASS 2: the remainder drains — the backlog is GONE in two passes.
	h.presencePass()
	if m := h.a.Metrics(); m.PresenceBootUnknown != 0 {
		t.Fatalf("after pass 2 the backlog = %d, want 0 (the drain must complete in ceil(200/128)=2 passes)", m.PresenceBootUnknown)
	}
	// The publication honors the drain: every backlog row re-derives
	// idle (the clean restart state) — never stuck at unknown.
	for _, r := range h.a.PresenceSnapshot() {
		if r.SessionID >= "backlog-" && r.State != sessionstate.PresenceStateIdle {
			t.Fatalf("backlog row %s published %q after the drain, want idle", r.SessionID, r.State)
		}
	}
}

// TestPresence_BootBacklog_LiveSessionsRederiveFirst — the live-first
// ordering's born-red pin (the reviewer's correctness finding: the
// ordering shipped inert — `seen` was derived from the record's seed
// status, which every production store reader stamps (IDLE/BUSY/ERROR,
// never UNSPECIFIED), so the sort degenerated to plain ID order and the
// live sessions starved behind the historical backlog exactly as
// before). The signal must be a HARNESS-SPOKEN fact: a SESSION_STATUS
// event folded onto the rederive-flagged record post-Reseed — the seed
// path never sets it.
//
// The geometry: "zzz-live" sorts LAST alphabetically — only the
// harness-spoken signal can put it in pass 1's batch ahead of the
// 40 alphabetically-first backlog rows. Born-RED: the inert ordering
// leaves zzz-live unknown after pass 1 (the id-order batch consumed by
// backlog-00..31).
func TestPresence_BootBacklog_LiveSessionsRederiveFirst(t *testing.T) {
	h := newPresenceHarness(t, func(cfg *sessionstate.Config) {
		cfg.PresenceRederiveBatch = 8
	})
	const backlog = 40
	for i := 0; i < backlog; i++ {
		sid := fmt.Sprintf("backlog-%02d", i)
		h.store.setSeed(sid, sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
		h.store.setCounts(sid, 0, 0)
	}
	h.store.setSeed("zzz-live", sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	h.store.setCounts("zzz-live", 0, 0)
	if err := h.a.Reseed(context.Background(), sessionstate.ReseedReasonBoot); err != nil {
		t.Fatalf("Reseed: %v", err)
	}
	// The harness speaks for zzz-live AFTER the reseed (the boot's own
	// status-event stream — the live session's fold).
	h.a.IngestForTest(presenceStatusEvent("zzz-live", abiv1.SessionStatus_SESSION_STATUS_BUSY))

	// PASS 1: zzz-live must be among the re-derivations — its row is
	// derived (mid_turn: the BUSY fold's truth, never unknown), and the
	// alphabetical backlog rows still wait (the batch is 8 of 41).
	h.presencePass()
	snapshot := h.a.PresenceSnapshot()
	var zzzState sessionstate.PresenceState
	var zzzFound bool
	starved := 0
	for _, r := range snapshot {
		if r.SessionID == "zzz-live" {
			zzzFound, zzzState = true, r.State
		}
		if strings.HasPrefix(r.SessionID, "backlog-") && r.State == sessionstate.PresenceStateUnknown {
			starved++
		}
	}
	if !zzzFound {
		t.Fatalf("zzz-live never published — the boot flood's own symptom")
	}
	if zzzState == sessionstate.PresenceStateUnknown {
		t.Fatalf("born-red: zzz-live stayed UNKNOWN after pass 1 — the live session starved behind the backlog (the inert ordering)")
	}
	if starved == 0 {
		t.Fatalf("no backlog row remains unknown — the batch bound must still hold (8 of 41)")
	}
}

// TestPresence_BootBacklog_SyntheticSettleNeverPromotes — the reviewer's
// correctness finding, born-red: the store-derived synthetic
// SESSION_STATUS settle must settle the row's state honestly (the store
// truth) and NEVER promote its re-derivation into the live-first batch.
// The geometry (the batch pinned to 8, the backlog 40): the
// harness-spoken zzz-live (an Ingest fold — the structural boundary)
// must drain in PASS 1; the synthetic-settled zzz-synth (the
// FoldSyntheticStatusForTest drive — the lease's rederiveStatusLocked
// path verbatim) must NOT. Born-RED: the inert shape (the status-based
// seen — every seed stamps a status) ordered by plain ID, starving
// zzz-live behind the backlog exactly as the storm's flood did.
func TestPresence_BootBacklog_SyntheticSettleNeverPromotes(t *testing.T) {
	h := newPresenceHarness(t, func(cfg *sessionstate.Config) {
		cfg.PresenceRederiveBatch = 8
	})
	const backlog = 40
	for i := 0; i < backlog; i++ {
		sid := fmt.Sprintf("backlog-%02d", i)
		h.store.setSeed(sid, sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
		h.store.setCounts(sid, 0, 0)
	}
	h.store.setSeed("zzz-live", sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	h.store.setCounts("zzz-live", 0, 0)
	h.store.setSeed("zzz-synth", sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	h.store.setCounts("zzz-synth", 0, 0)
	if err := h.a.Reseed(context.Background(), sessionstate.ReseedReasonBoot); err != nil {
		t.Fatalf("Reseed: %v", err)
	}

	// The harness speaks for zzz-live (the Ingest fold — the structural
	// boundary). The store speaks for zzz-synth (the synthetic settle —
	// the lease's rederiveStatusLocked path verbatim).
	h.a.IngestForTest(presenceStatusEvent("zzz-live", abiv1.SessionStatus_SESSION_STATUS_BUSY))
	h.a.FoldSyntheticStatusForTest("zzz-synth", abiv1.SessionStatus_SESSION_STATUS_IDLE)

	// PASS 1 (the batch 8): zzz-live drains (the live-first lane),
	// zzz-synth does NOT (the synthetic settle never promotes). The
	// backlog's head fills the rest of the batch.
	h.presencePass()
	snap := map[string]sessionstate.PresenceState{}
	for _, r := range h.a.PresenceSnapshot() {
		snap[r.SessionID] = r.State
	}
	if st, ok := snap["zzz-live"]; !ok || st == sessionstate.PresenceStateUnknown {
		t.Fatalf("born-red: the harness-spoken session stayed unknown after pass 1 (state=%v, present=%v) — the live session starved behind the backlog", st, ok)
	}
	if st, ok := snap["zzz-synth"]; !ok || st != sessionstate.PresenceStateUnknown {
		t.Fatalf("the synthetic settle PROMOTED zzz-synth into pass 1 (state=%v) — a store-truth settle is not harness speech", st)
	}

	// The backlog's head drained alongside zzz-live: 7 of the 40
	// alphabetically-first rows (the batch 8 minus zzz-live).
	drained := 0
	for _, r := range h.a.PresenceSnapshot() {
		if strings.HasPrefix(r.SessionID, "backlog-") && r.State != sessionstate.PresenceStateUnknown {
			drained++
		}
	}
	if drained != 7 {
		t.Fatalf("pass 1 drained %d backlog rows, want exactly 7 (the batch 8 minus the live session)", drained)
	}

	// The drain completes: the remainder (including zzz-synth) re-derives
	// honestly in the following passes — the unknown flood bounded, the
	// ordering proven, nothing stuck.
	for pass := 0; pass < 8; pass++ {
		h.presencePass()
	}
	if m := h.a.Metrics(); m.PresenceBootUnknown != 0 {
		t.Fatalf("the backlog did not drain: %d sessions still unknown", m.PresenceBootUnknown)
	}
}

// presenceSinkCapEnforcing is the fake sink that mirrors the api's wire
// contract EXACTLY: a batch past agentd.PresencePublicationMaxBatch is
// REFUSED (the 400's error text) — never truncated, never silently
// split. The unchunked publisher cannot deliver past this line; the
// chunked one can.
type presenceSinkCapEnforcing struct {
	mu                sync.Mutex
	presences         [][]sessionstate.PresenceRow
	batchSizes        []int
	failAfterAccepted int  // refuse the NEXT call once this many ACCEPTED batches exist (0 = never) — the partial-failure injection (one-shot: chunk 2 of pass 1, then accept)
	injectedOnce      bool // the one-shot latch: the injection fires exactly once, then the sink accepts again
}

func (s *presenceSinkCapEnforcing) PublishPresence(_ context.Context, rows []sessionstate.PresenceRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(rows) > agentd.PresencePublicationMaxBatch {
		return fmt.Errorf("board: presence publication batch exceeds cap (got %d, cap %d)",
			len(rows), agentd.PresencePublicationMaxBatch)
	}
	if s.failAfterAccepted > 0 && len(s.presences) >= s.failAfterAccepted && !s.injectedOnce {
		s.injectedOnce = true
		return fmt.Errorf("injected: the tail chunk refused (accepted %d batches already)", len(s.presences))
	}
	cp := make([]sessionstate.PresenceRow, len(rows))
	copy(cp, rows)
	s.presences = append(s.presences, cp)
	s.batchSizes = append(s.batchSizes, len(rows))
	return nil
}

func (s *presenceSinkCapEnforcing) PublishChannel(_ context.Context, _ int) error { return nil }

func (s *presenceSinkCapEnforcing) deliveredIDs() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]int{}
	for _, batch := range s.presences {
		for _, r := range batch {
			out[r.SessionID]++
		}
	}
	return out
}

func (s *presenceSinkCapEnforcing) sizes() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int{}, s.batchSizes...)
}

// TestPresence_BootBacklog_PublicationChunksPastTheApiCap — the wire
// contract's agentd half (the 2026-12-21 live class): a workspace whose
// boot backlog crosses the api's publication cap (1024) cannot be
// published in ONE batch — the unchunked whole-batch POST is refused
// forever (the bookkeeping never commits, the next tick recomposes the
// same oversized batch) and the presence plane goes blind wholesale.
// LIVE EVIDENCE: 22 publications in 30 minutes from the 993+-session
// workspace, every one a 400, the rows decaying to stale while the
// api ran the very fix that watches this surface.
//
// The pin: 1100 seeded sessions → the boot reseed (all unknown, all
// due) → ONE pass composes 1100 rows → the cap-enforcing sink accepts
// them ONLY as cap-bounded chunks (1024 + 76), every id delivered
// exactly once. Born-RED: the unchunked whole-batch POST is refused by
// this sink's first line — zero delivered, the drain's own visibility
// dead.
//
// The api half of the contract is pinned handler-side
// (TestIntegrationBoardPresencePublish_RefusesPastTheCap): the
// constant is ONE (pkg/agentd.PresencePublicationMaxBatch, imported by
// both sides — never a drifted pair).
func TestPresence_BootBacklog_PublicationChunksPastTheApiCap(t *testing.T) {
	capSink := &presenceSinkCapEnforcing{}
	h := newPresenceHarness(t, func(cfg *sessionstate.Config) {
		cfg.PresenceSink = capSink
	})
	const backlog = 1100 // past the 1024 cap — the live class's shape
	for i := 0; i < backlog; i++ {
		sid := fmt.Sprintf("cap-%05d", i)
		h.store.setSeed(sid, sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
		h.store.setCounts(sid, 0, 0)
	}
	if err := h.a.Reseed(context.Background(), sessionstate.ReseedReasonBoot); err != nil {
		t.Fatalf("Reseed: %v", err)
	}
	if m := h.a.Metrics(); m.PresenceBootUnknown != backlog {
		t.Fatalf("boot backlog = %d, want %d (the reseeds landed)", m.PresenceBootUnknown, backlog)
	}

	// ONE pass composes the whole backlog's unknown rows (the boot
	// rule: unknown re-publishes) — 1100 rows, past the cap. The
	// chunked publisher delivers them in cap-bounded chunks.
	h.presencePass()

	delivered := capSink.deliveredIDs()
	if len(delivered) != backlog {
		t.Fatalf("delivered %d distinct ids, want %d — born-red against the unchunked whole-batch POST (the sink refused it wholesale and the plane went blind)",
			len(delivered), backlog)
	}
	for id, n := range delivered {
		if n != 1 {
			t.Fatalf("id %s delivered %d times, want exactly once (the bookkeeping committed per chunk)", id, n)
		}
	}
	sizes := capSink.sizes()
	if len(sizes) != 2 {
		t.Fatalf("batches = %v (%d), want exactly 2 chunks (1024 + %d)", sizes, len(sizes), backlog-agentd.PresencePublicationMaxBatch)
	}
	if sizes[0] != agentd.PresencePublicationMaxBatch || sizes[1] != backlog-agentd.PresencePublicationMaxBatch {
		t.Fatalf("chunk shapes = %v, want [%d %d] — every batch at-or-under the api's cap", sizes,
			agentd.PresencePublicationMaxBatch, backlog-agentd.PresencePublicationMaxBatch)
	}

	// The bookkeeping committed per chunk: a second pass (no clock
	// advance) publishes ONLY the drain's next 128 re-derivations —
	// the delivered head never re-attests inside the window.
	before := len(capSink.sizes())
	h.presencePass()
	after := capSink.sizes()
	newRows := 0
	for _, sz := range after[before:] {
		newRows += sz
	}
	if newRows == 0 || newRows > 128 {
		t.Fatalf("pass 2 published %d rows, want exactly the drain's next batch (128 — the shipped drain bound) — the delivered head re-attesting inside the window is a bookkeeping leak",
			newRows)
	}
}

// TestPresence_BootBacklog_PublicationChunksPartialFailure — the
// per-chunk bookkeeping's own pin (the reviewer's finding on the
// chunking fix: the sibling pin drives the ALL-SUCCESS path, where
// per-chunk and whole-pass bookkeeping are observationally identical —
// a regression reverting to mark-only-on-full-success passes the whole
// suite while reintroducing the head-unattestation class).
//
// The shape: the sink ACCEPTS chunk 1 (1024 rows) and REFUSES chunk 2
// (the 76-row tail). The fix's contract — an accepted chunk commits its
// rows' published-state even when a later chunk fails — means pass 2
// re-lands ONLY the tail (76) plus the drain's next 128 re-derivations
// (legitimate TRANSITIONS: unknown→idle — never a duplicated
// (session, state) pair from the delivered head). Born-RED: the
// mark-only-on-full-success regression un-attests the head (pass 2
// recomposes the undelivered head's unknown rows — a duplicated
// (session, unknown) pair — and blows past the cap delivering
// nothing).
func TestPresence_BootBacklog_PublicationChunksPartialFailure(t *testing.T) {
	capSink := &presenceSinkCapEnforcing{failAfterAccepted: 1}
	h := newPresenceHarness(t, func(cfg *sessionstate.Config) {
		cfg.PresenceSink = capSink
	})
	const backlog = 1100
	for i := 0; i < backlog; i++ {
		sid := fmt.Sprintf("pfail-%05d", i)
		h.store.setSeed(sid, sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
		h.store.setCounts(sid, 0, 0)
	}
	if err := h.a.Reseed(context.Background(), sessionstate.ReseedReasonBoot); err != nil {
		t.Fatalf("Reseed: %v", err)
	}

	// PASS 1: chunk 1 (1024) accepted, chunk 2 (76) refused.
	h.presencePass()
	batchesAfterPass1 := len(capSink.presences)
	if batchesAfterPass1 != 1 {
		t.Fatalf("pass 1 landed %d batches, want exactly 1 (the accepted head; the tail was refused)", batchesAfterPass1)
	}
	// The head's delivered (session, state) pairs — the leak signature
	// is a PASS-2 DUPLICATE of any of these pairs (the drain's
	// unknown→idle transitions are legitimate: a different state for
	// the same session).
	type key struct {
		sid   string
		state sessionstate.PresenceState
	}
	headPairs := map[key]bool{}
	headIDs := map[string]bool{}
	for _, r := range capSink.presences[0] {
		headPairs[key{r.SessionID, r.State}] = true
		headIDs[r.SessionID] = true
	}
	if len(headIDs) != agentd.PresencePublicationMaxBatch {
		t.Fatalf("pass 1 delivered %d distinct ids, want exactly the cap (%d)", len(headIDs), agentd.PresencePublicationMaxBatch)
	}
	// The refused tail: the seeded ids NOT delivered in pass 1.
	var tailIDs []string
	for i := 0; i < backlog; i++ {
		sid := fmt.Sprintf("pfail-%05d", i)
		if !headIDs[sid] {
			tailIDs = append(tailIDs, sid)
		}
	}
	if len(tailIDs) != backlog-agentd.PresencePublicationMaxBatch {
		t.Fatalf("the refused tail = %d ids, want %d", len(tailIDs), backlog-agentd.PresencePublicationMaxBatch)
	}

	// PASS 2: the tail re-lands (76) + the drain's next 128
	// re-derivations (legitimate transitions) — one batch at-or-under
	// the cap — and NO delivered head pair re-attests (the leak).
	h.presencePass()
	if len(capSink.presences) <= batchesAfterPass1 {
		t.Fatalf("pass 2 delivered nothing — the refused tail never re-landed (the bookkeeping lost the tail)")
	}
	tailSeen := map[string]bool{}
	dupPairs := 0
	for _, batch := range capSink.presences[batchesAfterPass1:] {
		if len(batch) > agentd.PresencePublicationMaxBatch {
			t.Fatalf("pass 2's batch carries %d rows — past the cap (the chunking discipline broke under partial failure)", len(batch))
		}
		for _, r := range batch {
			tailSeen[r.SessionID] = true
			if headPairs[key{r.SessionID, r.State}] {
				dupPairs++
			}
		}
	}
	for _, sid := range tailIDs {
		if !tailSeen[sid] {
			t.Fatalf("refused tail id %s never re-landed in pass 2 — the bookkeeping lost the tail", sid)
		}
	}
	if dupPairs != 0 {
		t.Fatalf("pass 2 duplicated %d delivered (session, state) pairs — the delivered head un-attested on the refused tail (the mark-only-on-full-success class)", dupPairs)
	}
}

// TestPresence_Reap_SurvivesPublicationFailure — the reviewer's
// round-1 finding on the chunking fix: the reap phase's
// "re-queued WHOLE on failure" claim had no test — the old
// PublicationFailure pin queues no reap (its scenario is a live row's
// failed POST), and the chunking pins seed only IDLE sessions (no
// consult-absent settle). Deleting the phase-1 whole-set re-queue (or
// re-queueing only the failed chunk) loses dead reaps on any failed
// POST — sessions never buried, the truth plane shows stale live rows
// forever — with every pin green.
//
// The shape: s1 goes BUSY (pass 1 lands mid_turn), the store drops s1
// (the consult-absent settle → the reap), the sink FAILS the reap's
// POST (the one-shot injection), then recovers. The reap re-lands
// EXACTLY ONCE after recovery — the re-queue never duplicates it and
// never loses it.
func TestPresence_Reap_SurvivesPublicationFailure(t *testing.T) {
	capSink := &presenceSinkCapEnforcing{failAfterAccepted: 1}
	h := newPresenceHarness(t, func(cfg *sessionstate.Config) {
		cfg.PresenceSink = capSink
	})
	h.a.IngestForTest(presenceStatusEvent("s1", abiv1.SessionStatus_SESSION_STATUS_BUSY))
	h.presencePass() // the initial landing (mid_turn — accepted)
	if rows := len(capSink.presences); rows != 1 {
		t.Fatalf("pass 1 landed %d batches, want 1", rows)
	}

	// The store drops s1: the consult-absent settle reaps it. The
	// injection: the reap's POST FAILS (accepted 1 batch already — the
	// one-shot latch fires on the very next call).
	h.advance(41 * time.Millisecond)
	h.presencePass() // the consult: absent → reap → the POST fails → re-queued whole
	if m := h.a.Metrics(); m.PresencePublishFails < 1 {
		t.Fatalf("the reap's failed POST did not count (PublishFails = %d) — the injection missed the reap chunk", m.PresencePublishFails)
	}

	// RECOVERY: the sink accepts again — the re-queued reap re-lands
	// EXACTLY ONCE (the whole-set re-queue never duplicates: two dead
	// publications for one reap would resurrect-and-bury the same
	// session twice; a zero would leave the row live forever).
	h.presencePass()
	dead := 0
	for _, batch := range capSink.presences {
		for _, r := range batch {
			if r.SessionID == "s1" && r.State == sessionstate.PresenceStateDead {
				dead++
			}
		}
	}
	if dead != 1 {
		t.Fatalf("dead publications for s1 = %d after recovery, want exactly 1 (the re-queue never duplicates and never loses)", dead)
	}
}
