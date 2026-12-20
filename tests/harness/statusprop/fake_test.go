// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package statusprop

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// fake.go — the tier-1 fake harness: the scripted, harness-blind
// harness handle the fake legs run the FULL edge matrix over, without
// credentials (the per-PR CI lane exercises the scaffolding here —
// `go test -short`).
//
// Harness-blindness is the design point: the fake speaks the
// contract's ABI plane DIRECTLY (the authority's input plane — the
// same fold the production adapters' parsers deliver per harness; the
// wiring precedent is cmd/workspace-agentd's session_notifier_wiring_
// e2e_test.go: real authority + synthetic scripts across the real
// fold). NO harness wire shape is duplicated here — the per-harness
// translation lives in pkg/agent/{pi,opencode} (the adapters' job, the
// ONE-implementation rule's spirit). What the fake scripts is the
// ABSTRACT harness lifecycle: spawn → turn activity → settle/failure,
// release, process death, generation change — and everything it feeds
// crosses the REAL sessionstate machinery (the fold, the reseed, the
// orphan sweep, the reconcile evidence pass).
//
// The scripted store is the fake's harness-store truth (the
// StoreReader seam — the reseed/reconcile evidence source). Its
// LiveBusy field is the harness's live turn-registry verdict — the
// record-vs-alive distinction's own seam (opencode's session records
// survive the turn: the LIST status is idle-biased, and the live
// registry is what separates "turn observably finished" from "silent
// long turn").

// fakeTurnLatency is the scripted turn's completion latency window:
// the fake "LLM" answers inside it (deterministic enough for CI, real
// enough that the windows measure propagation, not the script).
const (
	fakeBusyLatency = 40 * time.Millisecond  // the busy mark's scripted propagation delay
	fakeTurnLatency = 100 * time.Millisecond // the turn's completion delay (from the drive)
)

// scriptedStore is the fake's harness-store truth (sessionstate.
// StoreReader over a mutable map — the seedStore fixture shape).
type scriptedStore struct {
	mu     sync.Mutex
	seeds  map[string]sessionstate.SessionSeed
	prompt []string // the presence-query log (the MessagePresence contract)
}

func (s *scriptedStore) SessionStates(ctx context.Context) (map[string]sessionstate.SessionSeed, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]sessionstate.SessionSeed, len(s.seeds))
	for k, v := range s.seeds {
		out[k] = v
	}
	return out, nil
}

func (s *scriptedStore) MessagePresence(ctx context.Context, sessionID string, messageIDs []string) (map[string]bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prompt = append(s.prompt, sessionID)
	out := make(map[string]bool, len(messageIDs))
	for _, id := range messageIDs {
		out[id] = true // the fake's store holds every admitted message
	}
	return out, nil
}

func (s *scriptedStore) PendingInputs(ctx context.Context) (map[string][]*abiv1.InputRequest, error) {
	return map[string][]*abiv1.InputRequest{}, nil // the fake asks nothing
}

// setSeed rewrites one session's store truth (the edge scripts').
func (s *scriptedStore) setSeed(id string, seed sessionstate.SessionSeed) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seeds[id] = seed
}

// fakeHarness is the scripted harness handle.
type fakeHarness struct {
	t     *testing.T
	flags FlagSet
	auth  *sessionstate.Authority
	store *scriptedStore

	mu         sync.Mutex
	nextID     int
	prompts    map[string][]string            // sessionID → the transcript's user entries (exact text)
	turnSeq    map[string]int                 // sessionID → busy→idle edges (the chain ledger)
	lastTerm   map[string]abiv1.SessionStatus // sessionID → the last terminal mark (IDLE or ERROR)
	failNext   map[string]string              // sessionID → the next turn's typed failure (code)
	released   map[string]bool
	dead       bool
	generation int
	// spawned is the per-leg janitor's WORKING ledger: every session
	// Spawn minted since the last ReleaseLegSessions pass (F1's fix —
	// the driver contract's fake-side bookkeeping). allSpawned is the
	// cumulative list (the pin's read side — the working ledger clears
	// per pass by design).
	spawned    []string
	allSpawned []string
	// epoch is the harness generation epoch: every scripted turn
	// captures the epoch at arm time and lands ONLY if it still
	// matches — a process death or generation boundary folds the
	// pre-edge turns honestly dead (their settle marks can never
	// resurrect truth across the edge — the same rule the authority's
	// reseed enforces on the projection).
	epoch uint64
}

// newFakeHarness builds one fake handle for the named registry id:
// REAL authority (the production fold) + the scripted store wired as
// its StoreReader. Flags resolve THROUGH the registry (an unknown id
// fails loud — the resolution IS the third-harness compliance gate).
func newFakeHarness(t *testing.T, id agent.AgentType) *fakeHarness {
	t.Helper()
	flags, err := flagsFor(id)
	if err != nil {
		t.Fatalf("fake harness flags: %v", err)
	}
	store := &scriptedStore{seeds: map[string]sessionstate.SessionSeed{}}
	auth, err := sessionstate.New(sessionstate.Config{
		PlatformDir: t.TempDir(),
		Parser:      fakeParser{}, // unused: IngestForTest feeds the fold directly
		Store:       store,
		Passwords:   []string{"pw"},
	})
	if err != nil {
		t.Fatalf("sessionstate.New: %v", err)
	}
	t.Cleanup(func() { _ = auth.Close() })
	return &fakeHarness{
		t:        t,
		flags:    flags,
		auth:     auth,
		store:    store,
		prompts:  map[string][]string{},
		turnSeq:  map[string]int{},
		lastTerm: map[string]abiv1.SessionStatus{},
		failNext: map[string]string{},
		released: map[string]bool{},
	}
}

// fakeParser satisfies the Config's required seam without participating
// (the fake feeds IngestForTest — the parser is structurally required,
// never driven).
type fakeParser struct{}

func (fakeParser) Parse(raw []byte) (*abiv1.Event, bool, error) {
	return nil, false, fmt.Errorf("fake parser: not driven")
}

// --- the ABI script primitives -----------------------------------------

// ingest feeds one contract event through the REAL fold (IngestForTest
// — the harness contract entry for tests, same harness provenance as
// Ingest).
func (f *fakeHarness) ingest(evt *abiv1.Event) {
	f.t.Helper()
	f.auth.IngestForTest(evt)
}

// --- HarnessHandle -------------------------------------------------------

func (f *fakeHarness) ID() agent.AgentType { return f.flags.Harness }
func (f *fakeHarness) Flags() FlagSet      { return f.flags }

func (f *fakeHarness) Spawn(ctx context.Context) (SessionRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	id := fmt.Sprintf("ses_fakesp_%s_%d", f.flags.Harness, f.nextID)
	// The spawned session's store truth: idle, no live turn (the
	// record-vs-alive baseline — a record that is not a turn).
	f.store.setSeed(id, sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	// The per-leg janitor's ledger (F1's fix): the driver's deferred
	// ReleaseLegSessions walks exactly this list.
	f.spawned = append(f.spawned, id)
	f.allSpawned = append(f.allSpawned, id)
	return SessionRef{ID: id}, nil
}

// ReleaseLegSessions is the driver's per-leg janitor (legFleetJanitor,
// F1's fix): the fake has no fleet to saturate, but the tier-1 matrix
// exercises the DRIVER contract — every leg's spawned session releases
// at leg end through the same Release verb the cells use, so the
// release ledger records it (the born-red pin counts it).
func (f *fakeHarness) ReleaseLegSessions(ctx context.Context) error {
	f.mu.Lock()
	ids := append([]string(nil), f.spawned...)
	f.spawned = nil
	f.mu.Unlock()
	for _, id := range ids {
		if err := f.Release(ctx, SessionRef{ID: id}); err != nil {
			return err
		}
	}
	return nil
}

// spawnedIDs snapshots the CUMULATIVE spawn ledger (the pin's read
// side — the working ledger clears per janitor pass by design).
func (f *fakeHarness) spawnedIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.allSpawned...)
}

// fakeLeaseBound is the re-claim legs' shortened busy-lease clock (the
// authority's OWN test seam — the bound's semantics stay the real
// machinery's; only the wall clock shrinks so CI exercises the
// guard's both arms deterministically). 400ms keeps the young-mark
// arm's margin comfortable (the mark lands ~40ms after the hold; the
// immediate re-read must land well inside the bound even under CI
// scheduler jitter).
const fakeLeaseBound = 400 * time.Millisecond

func (f *fakeHarness) Drive(ctx context.Context, s SessionRef, prompt string) error {
	// The normal turn: admitted, busy on the scripted clock, and
	// completed on the scripted clock (the harness's own LLM latency
	// stand-in).
	if err := f.HoldTurn(ctx, s, prompt); err != nil {
		return err
	}
	f.mu.Lock()
	ep := f.epoch
	code, armed := f.failNext[s.ID]
	if armed {
		delete(f.failNext, s.ID)
	}
	f.mu.Unlock()
	if armed {
		go f.scriptFailure(s, code, ep)
	} else {
		go f.scriptSettle(s, ep)
	}
	return nil
}

// HoldTurn admits a turn that STAYS in flight: the prompt lands
// exactly once, the busy marks feed the REAL fold on the scripted
// clock, and nothing completes it until FinishHeldTurn (the mid-chain
// busy premise).
func (f *fakeHarness) HoldTurn(ctx context.Context, s SessionRef, prompt string) error {
	f.mu.Lock()
	if f.dead {
		harness := f.flags.Harness
		f.mu.Unlock()
		return fmt.Errorf("fake harness %s: the process is dead — restore first (the death edge's own shape)", harness)
	}
	// The admitted prompt is durable AT admission (at-least-once
	// delivery's durable half; the exactly-once oracle counts it).
	f.prompts[s.ID] = append(f.prompts[s.ID], prompt)
	ep := f.epoch
	f.mu.Unlock()
	// The turn begins on the scripted clock: the harness marks the
	// turn live (busy) — the ABI BUSY status event, the harness's own
	// live-activity mapping — and the live registry sees the turn (the
	// store's LiveBusy — the reconcile evidence's live half).
	go func() {
		time.Sleep(fakeBusyLatency)
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.dead || f.epoch != ep {
			return // the edge landed first: the pre-edge turn folds honestly dead
		}
		f.ingest(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, SessionId: s.ID,
			Status: abiv1.SessionStatus_SESSION_STATUS_BUSY})
		f.store.setSeed(s.ID, sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_BUSY, LiveBusy: true})
	}()
	return nil
}

// FinishHeldTurn resolves the held turn honestly (the settle script).
func (f *fakeHarness) FinishHeldTurn(ctx context.Context, s SessionRef) error {
	f.mu.Lock()
	ep := f.epoch
	f.mu.Unlock()
	go f.scriptSettle(s, ep)
	return nil
}

// scriptSettle completes the turn: the assistant message lands (the
// projectable response), the harness declares the turn ended (IDLE —
// the ONLY settle declaration), the ledger advances. Lands ONLY if
// the harness generation epoch still matches (a death or boundary
// folds the pre-edge turn honestly dead).
func (f *fakeHarness) scriptSettle(s SessionRef, ep uint64) {
	time.Sleep(fakeTurnLatency)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dead || f.epoch != ep {
		return // the process died / the generation changed mid-turn: no settle ever lands
	}
	f.ingest(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_MESSAGE_END, SessionId: s.ID,
		Message: &abiv1.Message{Id: "msg_settle", Parts: []*abiv1.Part{{
			Id: "prt_reply", Type: abiv1.PartType_PART_TYPE_TEXT,
			Payload: &abiv1.Part_Text{Text: "settled"},
		}}}})
	f.ingest(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, SessionId: s.ID,
		Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	f.turnSeq[s.ID]++
	f.lastTerm[s.ID] = abiv1.SessionStatus_SESSION_STATUS_IDLE
	f.store.setSeed(s.ID, sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
}

// scriptFailure fails the turn TYPED (the B2 enum at the fake's plane:
// the ERROR event clears busy and leaves the typed mark — the
// pre-idle posture's terminal; the failure is never silence, never a
// completed-empty turn).
func (f *fakeHarness) scriptFailure(s SessionRef, code string, ep uint64) {
	time.Sleep(fakeTurnLatency)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dead || f.epoch != ep {
		return
	}
	f.ingest(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_ERROR, SessionId: s.ID,
		Error: &abiv1.Error{Code: code, Message: "provider gateway: " + code + " (verbatim)"}})
	f.lastTerm[s.ID] = abiv1.SessionStatus_SESSION_STATUS_ERROR
	f.store.setSeed(s.ID, sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_ERROR})
}

func (f *fakeHarness) AwaitSettle(ctx context.Context, s SessionRef, w Window) (SettleOutcome, error) {
	// The settle witness per the DECLARED binding: the fake's settle is
	// the harness's own idle declaration (the ABI IDLE status event —
	// both bindings' common contract plane at the authority). The await
	// polls the truth until the turn is over AND the response is
	// projectable.
	out := SettleOutcome{TurnCount: -1}
	view, err := AwaitTruth(ctx, w, EdgeScript, PhaseSettled, string(f.flags.Harness),
		func() (TruthView, error) { return f.Truth(ctx, s) },
		func(v TruthView) bool { return v.NotBusy() })
	if err != nil {
		return out, err
	}
	out.TurnCount = view.TurnCount
	out.AssistantText = "settled"
	return out, nil
}

func (f *fakeHarness) AwaitFailure(ctx context.Context, s SessionRef, w Window) (FailureOutcome, error) {
	if _, err := AwaitTruth(ctx, w, EdgeScript, PhaseFailed, string(f.flags.Harness),
		func() (TruthView, error) { return f.Truth(ctx, s) },
		func(v TruthView) bool {
			return v.NotBusy() && v.Status == abiStatusName(abiv1.SessionStatus_SESSION_STATUS_ERROR)
		}); err != nil {
		return FailureOutcome{}, err
	}
	return FailureOutcome{Code: "provider_error", Verbatim: "provider gateway: provider_error (verbatim)"}, nil
}

func (f *fakeHarness) Abort(ctx context.Context, s SessionRef) error {
	// The fake's abort: the user-abort class — the turn tears down with
	// the typed abort marker (never overwritten by any repair).
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ingest(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_ERROR, SessionId: s.ID,
		Error: &abiv1.Error{Code: "aborted", Message: "aborted by the driver"}})
	f.lastTerm[s.ID] = abiv1.SessionStatus_SESSION_STATUS_ERROR
	f.store.setSeed(s.ID, sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_ERROR})
	return nil
}

func (f *fakeHarness) Release(ctx context.Context, s SessionRef) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.flags.FleetRelease.DrainsRuntime {
		// The supervisor-drain witness: the runtime footprint releases
		// (the graceful ladder — never mid-turn destructive; the fake's
		// released sessions simply stop carrying live truth). The
		// transcript (prompts) and the store record survive (#1627).
		f.released[s.ID] = true
		// The store keeps the session record (re-attach on demand) with
		// the last declared status; the live registry is empty.
		seed := sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE, LiveBusy: false}
		if term, ok := f.lastTerm[s.ID]; ok {
			seed.Status = term
		}
		f.store.setSeed(s.ID, seed)
	}
	// no_runtime_footprint: the documented no-op — nothing to release
	// (sessions are records, not processes). The truth is untouched.
	return nil
}

func (f *fakeHarness) Restart(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	// The harness process dies mid-turn: no settle ever lands for an
	// in-flight turn (the epoch bump folds the pre-death scripts); the
	// live registry died WITH the process (the record-vs-alive rule's
	// own edge — the LIST status is idle-biased and the registry that
	// said busy is gone).
	f.dead = true
	f.epoch++
	for id := range f.store.seeds {
		seed := sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE, LiveBusy: false}
		if term, ok := f.lastTerm[id]; ok && term == abiv1.SessionStatus_SESSION_STATUS_ERROR {
			// A typed-failed turn's mark survives the death (the store's
			// honest record; the recovery never re-presents it completed).
			seed.Status = term
		}
		f.store.setSeed(id, seed)
	}
	// The documented boot recovery: the authority reseeds AT BOOT from
	// the store reader (no store → fail LOUD, never trust stale memory).
	if err := f.auth.Reseed(ctx, sessionstate.ReseedReasonBoot); err != nil {
		return fmt.Errorf("fake harness %s: boot reseed: %w", f.flags.Harness, err)
	}
	f.dead = false // the platform re-adopts: restore re-attaches on demand
	return nil
}

func (f *fakeHarness) Upgrade(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	// The generation boundary: the previous harness generation died
	// (the epoch bump folds the pre-generation turns honestly dead and
	// orders the new generation's events after the flush — Reseed's
	// quiesce→buffer→swap→flush procedure is the ordering machinery).
	f.generation++
	f.epoch++
	for id := range f.store.seeds {
		seed := sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE, LiveBusy: false}
		if term, ok := f.lastTerm[id]; ok && term == abiv1.SessionStatus_SESSION_STATUS_ERROR {
			seed.Status = term
		}
		f.store.setSeed(id, seed)
	}
	// The generation-change reseed: the busy registry resets (the old
	// marks are exactly as fictional as the dead process), in-flight
	// tool parts fold honestly aborted, new events order after the
	// flush.
	return f.auth.Reseed(ctx, sessionstate.ReseedReasonGenerationChange)
}

func (f *fakeHarness) Restore(ctx context.Context, s SessionRef) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	// Attach-on-demand (#1627): the record survives; the next drive
	// re-attaches. The restore itself manufactures NO busy truth.
	f.released[s.ID] = false
	return nil
}

func (f *fakeHarness) Truth(ctx context.Context, s SessionRef) (TruthView, error) {
	snap := f.auth.State()
	rec, ok := snap.Sessions[s.ID]
	if !ok {
		// Absent from the projection: idle-or-ABSENT truth (the fold's
		// not-busy target — never busy).
		return TruthView{SessionID: s.ID, Absent: true, TurnCount: -1}, nil
	}
	comp := rec.BusyComponents
	v := TruthView{
		SessionID: s.ID,
		Status:    abiStatusName(rec.Status),
		Busy:      rec.Busy,
		TurnCount: -1,
		Detail:    fmt.Sprintf("busy_age=%s", rec.BusyAge.Truncate(time.Millisecond)),
	}
	if comp != nil {
		v.Streaming = comp.GetStreaming()
		v.InFlightParts = int(comp.GetInFlightParts())
		v.QueueDepth = int(comp.GetQueueDepth())
	}
	f.mu.Lock()
	v.TurnCount = f.turnSeq[s.ID]
	f.mu.Unlock()
	return v, nil
}

func (f *fakeHarness) TranscriptEntries(ctx context.Context, s SessionRef, text string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, p := range f.prompts[s.ID] {
		if p == text {
			n++
		}
	}
	return n, nil
}

// --- the fake's leg-script arms (the driver's edge scripts use these) ---

// DriveTurn is the phase-setup script: the turn goes busy on the
// scripted clock, then — per the phase — stays IN FLIGHT (busy: the
// mid-turn premise; nothing completes it until FinishHeldTurn),
// settles (settled), or fails typed (failed).
func (f *fakeHarness) DriveTurn(ctx context.Context, s SessionRef, phase Phase, prompt string) error {
	switch phase {
	case PhaseFailed:
		f.mu.Lock()
		f.failNext[s.ID] = "provider_error"
		f.mu.Unlock()
	}
	// The busy marks propagate on the scripted clock (the await below
	// measures them — never a pre-fed mark).
	if err := f.HoldTurn(ctx, s, prompt); err != nil {
		return err
	}
	w := WindowBusyPropagate
	if _, err := AwaitTruth(ctx, w, EdgeScript, PhaseBusy, string(f.flags.Harness),
		func() (TruthView, error) { return f.Truth(ctx, s) },
		func(v TruthView) bool { return v.Busy }); err != nil {
		return fmt.Errorf("drive-to-busy: %w", err)
	}
	switch phase {
	case PhaseBusy:
		return nil // the turn stays in flight — the mid-turn premise
	case PhaseSettled:
		if err := f.FinishHeldTurn(ctx, s); err != nil {
			return fmt.Errorf("drive-to-settled: %w", err)
		}
		if _, err := f.AwaitSettle(ctx, s, WindowSettlePropagate); err != nil {
			return fmt.Errorf("drive-to-settled: %w", err)
		}
		return nil
	case PhaseFailed:
		// The armed failure completes the held turn typed.
		f.mu.Lock()
		code := f.failNext[s.ID]
		ep := f.epoch
		f.mu.Unlock()
		go f.scriptFailure(s, code, ep)
		if _, err := f.AwaitFailure(ctx, s, WindowFailureTyped); err != nil {
			return fmt.Errorf("drive-to-failed: %w", err)
		}
		return nil
	default:
		return fmt.Errorf("unknown phase %q", phase)
	}
}

// FeedRunningToolPart scripts the orphan shape: one RUNNING tool part
// in flight (the #1342 class — the part a harness restart kills
// mid-flight, no terminal state, no future PART_END).
func (f *fakeHarness) FeedRunningToolPart(s SessionRef, partID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ingest(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_MESSAGE_START, SessionId: s.ID,
		Message: &abiv1.Message{Id: "msg_tool_" + partID, Parts: []*abiv1.Part{{
			Id: partID, Type: abiv1.PartType_PART_TYPE_TOOL,
			Payload: &abiv1.Part_Tool{Tool: &abiv1.ToolPart{
				CallId: "call_" + partID, Name: "bash",
				Input: []byte(`{"command":"the incident's own shape"}`),
				State: &abiv1.ToolState{Status: abiv1.ToolStatus_TOOL_STATUS_RUNNING},
			}},
		}}}})
}

// ToolPartState reads one tool part's folded state from the truth
// surface (the orphan-fold assertions).
func (f *fakeHarness) ToolPartState(s SessionRef, partID string) (status abiv1.ToolStatus, reason string, found bool) {
	snap := f.auth.State()
	rec, ok := snap.Sessions[s.ID]
	if !ok {
		return 0, "", false
	}
	for _, p := range rec.InFlightParts {
		if p.GetId() != partID {
			continue
		}
		if tool := p.GetTool(); tool != nil {
			return tool.GetState().GetStatus(), tool.GetState().GetError(), true
		}
	}
	return 0, "", false
}

// ReconcileEvidence drives the authority's REAL evidence pass (the
// re-claim edge's machinery — the claim-token guard's "the claim
// lapsed — re-read").
func (f *fakeHarness) ReconcileEvidence(ctx context.Context) sessionstate.ReconcileStats {
	return f.auth.Reconcile(ctx)
}

// SetLeaseBound shortens the busy-lease expiry bound for the re-claim
// legs (the authority's own test seam — the bound's SEMANTICS stay the
// real machinery's; only the wall clock shrinks for CI).
func (f *fakeHarness) SetLeaseBound(d time.Duration) {
	f.auth.SetLeaseBoundForTest(d)
}

// LapseClaim marks the claim lapsed: the store evidence the next
// re-read sees flips to the idle-biased record with the live registry
// EMPTY (the claim's TTL expired — the registry that held the claim's
// turn is gone), and the busy-lease clock shortens to the fake's CI
// bound (the authority's own test seam — the guard's SEMANTICS stay
// the real machinery's; the cell scripts when the re-read happens
// relative to the mark).
func (f *fakeHarness) LapseClaim(ctx context.Context, s SessionRef) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.store.setSeed(s.ID, sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE, LiveBusy: false})
	f.auth.SetLeaseBoundForTest(fakeLeaseBound)
	return nil
}

// HoldLiveBusy arms the live-registry veto: the store's LIVE turn
// registry still sees the turn while the LIST record reads idle — and
// the lease clock shrinks past the mark's age so ONLY the live
// registry's veto explains the busy surviving (the record-vs-alive
// rule's converse arm).
func (f *fakeHarness) HoldLiveBusy(ctx context.Context, s SessionRef) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.store.setSeed(s.ID, sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE, LiveBusy: true})
	f.auth.SetLeaseBoundForTest(5 * time.Millisecond)
	return nil
}

// ReclaimEvidence runs the claim re-drive's re-read: the authority's
// REAL evidence pass (the claim-token guard's "the claim lapsed —
// re-read"), then restores the lease clock (the shortening is the
// arms' CI clock, never a lingering override).
func (f *fakeHarness) ReclaimEvidence(ctx context.Context, s SessionRef) (bool, error) {
	stats := f.auth.Reconcile(ctx)
	f.auth.SetLeaseBoundForTest(0)
	return stats.BusyCleared > 0, nil
}

// ResetForGeneration clears the fake's per-generation bookkeeping (the
// upgrade cells' post-boundary drives).
func (f *fakeHarness) ResetForGeneration() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failNext = map[string]string{}
}

// String renders the fake's identity (reports).
func (f *fakeHarness) String() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var sb strings.Builder
	fmt.Fprintf(&sb, "fakeHarness[%s] generation=%d sessions=%d", f.flags.Harness, f.generation, len(f.prompts))
	return sb.String()
}
