// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate

import (
	"encoding/json"
	"time"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"google.golang.org/protobuf/proto"
)

// SessionSeed is the store-truth seed for one session at reseed time
// (I3/I4): the authoritative status plus the pending inputs the store
// still holds. Busy/streaming and in-flight parts are NEVER seeded — they
// are live-turn state, rebuilt by events after the reseed.
type SessionSeed struct {
	Status abiv1.SessionStatus
	// Title is the store read's session title (#2495 — the title-less
	// record shape's fix): the harness's own title, read by BOTH legs'
	// store lists (opencode's GET /session | /api/session rows and pi's
	// file scan — the pi's ListSessions title assignment mirrored) and
	// assigned onto the projection record at the seed so a reseeded
	// record is never title-less while the harness knows the title.
	// Empty (honest absence) leaves the record's title to the live
	// title-bearing events (session.updated / session.renamed).
	Title         string
	PendingInputs []*abiv1.InputRequest
	// LiveBusy is the harness's LIVE turn-registry verdict for the
	// session (#1722's settle gate): true while the registry itself
	// reports a turn running. The LIST status the reconcile reads is
	// idle-biased (opencode's session records survive the turn), so the
	// evidence busy-clear needs the live view to distinguish "turn
	// observably finished" from "silent long turn". Filled by the wiring
	// layer's store reader; zero (false) when the source has no live
	// registry.
	LiveBusy bool
}

// SessionView is one session's projected state (I12: a snapshot of these
// fields alone renders the session).
type SessionView struct {
	Status abiv1.SessionStatus
	// Busy is the DERIVED #1574 busy truth (streaming || in-flight
	// parts || queue depth) — not the raw streaming flag. Components
	// carry the why.
	Busy           bool
	BusyComponents *abiv1.BusyComponents
	// BusyAge is design 0064 S1's derived age: now − the LAST busy
	// transition (markBusy re-stamps on every busy event). Derived at
	// view time — never an accumulated local clock (I3: the retired
	// tracker's first-mark-wins stamp resurrected multi-hour ages
	// across evidence clears, the d8bed486 signature). Zero when not
	// busy, whatever the history.
	BusyAge       time.Duration
	InFlightParts []*abiv1.Part
	PendingInputs []*abiv1.InputRequest
}

// sessionView is the internal mutable projection record. lastBusySeq is
// the seq of the event that last marked the session busy — the freshness
// gate for #1311's evidence-driven busy-clear (a busy-mark newer than the
// evidence read survives the pass).
type sessionRecord struct {
	status abiv1.SessionStatus
	busy   bool
	// busySince stamps the busy-mark's wall clock — the lease-window gate
	// for #1310 slice B's harness-side status re-derivation (a fresh
	// busy-mark holds; past the bound, harness truth wins).
	busySince time.Time
	title     string
	inFly     []*abiv1.Part
	pending   map[string]*abiv1.InputRequest
	// pendingSince/resolvedSeq carry each ask's last fold seq — the
	// lease diff's staleness gate: a gather's truth is only applied to
	// entries whose fold predates the gather (r5 findings 2-3).
	pendingSince map[string]uint64
	resolvedSeq  map[string]uint64
	// pendingFirstSeen (#2127) stamps each ask's FIRST-fold wall clock —
	// the deny bound's age anchor (a PERMISSION ask older than
	// Config.PermissionAskBound on a board-worker session resolves
	// DENIED so the suspended turn proceeds). Stamped idempotently
	// (only when absent: a lease-diff re-appearance of the same id
	// keeps the original stamp), cleared with the ask, and seeded
	// (seedLocked) for asks that survive a restart — the seed stamp is
	// the conservative floor, never a boot-time denial.
	pendingFirstSeen map[string]time.Time
	lastBusySeq      uint64
	// toolDeadlines carries each tool part's DECLARED deadline (#1576
	// layer 2): partID → startedAt + input timeout ms. Only parts with
	// a declared timeout appear here; entries clear at terminal folds.
	toolDeadlines map[string]time.Time
	// foldedDead marks a session the declared-timeout fold terminated
	// (its LAST active part died past the model's own contract —
	// #1576 layer 2): the store's stale BUSY must not re-latch the
	// projection (the dead harness's table never writes IDLE). Cleared
	// by any REAL harness event for the session (the harness speaking
	// again is the definitive alive signal; a new turn re-marks busy
	// through status events).
	foldedDead bool
	// --- Design 0073 lane 1: the presence fold's per-session state ----
	// (presence.go owns the semantics; these are the projections.)
	//
	// PresenceState/PresenceStateSince track the DERIVED published state
	// (mid_turn | suspended_ask | idle | dead | unknown) and when it
	// began — the transition detector (accountPresenceLocked) updates
	// both on every applied event.
	PresenceState      PresenceState
	PresenceStateSince time.Time
	// presenceBusyLast/presenceAskOpenLast are the transition detector's
	// memory: the busy and ask-open booleans as the last accounting pass
	// saw them (turn boundaries and ask-resolution cycles derive from
	// their edges).
	presenceBusyLast    bool
	presenceAskOpenLast bool
	// presenceRederive is the boot rule's flag (§3.4): the row publishes
	// unknown until the ordinals re-derive from the durable harness
	// event table (the publisher pass clears it).
	// --- The empty-turn breaker's per-turn accounting (2026-12-13) ----
	// turnParts counts the harness-attested PART_START events of the
	// CURRENT busy episode (any part type — a tool-call turn is NOT a
	// zero-part turn); turnLastError carries the last EVENT_TYPE_ERROR
	// message verbatim. Reset at the busy false→true edge
	// (accountPresenceLocked), reported at the busy true→false edge
	// (applyHarnessEventLocked → the breaker hook). The fold's own
	// events only (synthetic/store-derived never count — the #2133
	// emission-site rule's class).
	turnParts        int
	turnLastError    string
	presenceRederive bool
	// harnessSpoken is the live-first drain's signal (the 2026-12-20
	// storm): the HARNESS has spoken for this session since the boot's
	// projection build — a SESSION_STATUS event folded onto the record.
	// The store seed path NEVER sets it (the seed's status is store
	// truth, not harness speech — the status field cannot distinguish
	// "the boot found it" from "the harness is acting": every seed is
	// BUSY/ERROR/IDLE, so a status-derived check is always true and the
	// drain's ordering degenerates to ID order). Set ONLY at the event
	// fold; read by rederiveCandidates to order the live sessions ahead
	// of the never-spoken-for backlog.
	harnessSpoken bool
	// reactionSeq is the per-session monotonic ordinal over TOOL-part
	// events (#2130's reaction class) — stepped ONLY at the
	// harness-event boundary (applyHarnessEventLocked) by the Lamport
	// rule new = max(prev+1, event_ts_ms) (presence_ordinal.go), lifted
	// at reseed from the store tail's tool timestamps and the durable
	// high-water mark. Timestamp-based, never a count.
	reactionSeq int64
	// turnSeq is the per-session monotonic ordinal over turn ends
	// (busy-to-idle edges observed by the fold) — the same Lamport rule.
	turnSeq int64
	// presenceRederiveFails / presenceRederiveNextAt are the boot
	// re-derivation's failed-read accounting (corner case 15): the
	// backoff gate and the degrade bound (presenceRederiveMaxFails).
	presenceRederiveFails  int
	presenceRederiveNextAt time.Time
	// seedLiveBusy is the reseed's live-registry verdict (SessionSeed.
	// LiveBusy) — the boot re-derivation's "a live process still owns
	// the turn" input alongside the seed status.
	seedLiveBusy bool
	// storeTurnStart is the boot re-derivation's store-attested start of
	// the session's OPEN turn (the tail's newest user prompt — the
	// interrupted turn's own clock), kept for the presence row's
	// turnStartedAt when the fold itself never saw the turn start (a
	// reseeded ask has no busy-mark, so busySince is zero). Cleared when
	// the presence settles idle/dead.
	storeTurnStart time.Time
	// turnID is the per-session TURN IDENTITY (TurnLifecycle.tla W2,
	// #2572): bumped at every turn ADMISSION the fold observes — a user
	// message starting, or busy rising — never at idle. opencode 2.x
	// drains a queued prompt at a step boundary with NO idle edge between
	// the two turns (17 of 117 turns in a live 2.5.1 store), so an
	// idle-counted ordinal (turnSeq) cannot tell them apart and a stale
	// stop would kill the next turn. Published as SessionSnapshot.turn_seq
	// and Event.session_turn_seq; InterruptAction.if_turn_seq checks it.
	turnID int64
	// revision is the authority seq of the LAST event folded onto this
	// session (design 0081 §3A) — the interrupt precondition's staleness
	// check and SessionSnapshot.revision.
	revision uint64
	// lastFrameAt is the fold's own activity clock (advisory — the
	// #2047 context + the FrameSilenceBound input): the last
	// worker-activity event (message/part) fold time.
	lastFrameAt time.Time
	// askEpisodes counts COMPLETED ask-resolution cycles (§3.3 F2 — the
	// ask-episode budget's input; askSince anchors the current episode).
	askEpisodes int
	askSince    time.Time
	// recovered marks pending asks re-surfaced from the durable store
	// after the harness lost them (design 0081 §3C): the lease diff never
	// absence-resolves them, and answering one resumes the session.
	recovered map[string]bool
}

func newSessionRecord(status abiv1.SessionStatus) *sessionRecord {
	return &sessionRecord{
		status:        status,
		pending:       map[string]*abiv1.InputRequest{},
		toolDeadlines: map[string]time.Time{},
	}
}

// markBusy stamps the busy flag with the marking event's seq (the
// evidence-freshness gate for the reconcile busy-clear).
func (r *sessionRecord) markBusy(seq uint64) {
	if !r.busy {
		r.turnID++ // W2: a turn starts on busy rising
	}
	r.busy = true
	r.busySince = time.Now()
	r.lastBusySeq = seq
}

// view returns a PRIVATE copy: views (and the snapshots built from them)
// are serialized outside the lock — sharing projection pointers would race
// live mutations against in-flight sends. BusyAge derives HERE (the age is
// a function of read time; a copied stamp would drift with the copy's
// lifetime, so the view carries the already-derived duration).
func (r *sessionRecord) view() *SessionView {
	v := &SessionView{Status: r.status, Busy: r.busy, InFlightParts: make([]*abiv1.Part, len(r.inFly))}
	if r.busy && !r.busySince.IsZero() {
		if age := time.Since(r.busySince); age > 0 {
			v.BusyAge = age
		}
	}
	for i, p := range r.inFly {
		v.InFlightParts[i] = proto.Clone(p).(*abiv1.Part)
	}
	v.PendingInputs = make([]*abiv1.InputRequest, 0, len(r.pending))
	for _, in := range r.pending {
		v.PendingInputs = append(v.PendingInputs, proto.Clone(in).(*abiv1.InputRequest))
	}
	return v
}

func (r *sessionRecord) partIndex(id string) int {
	for i, p := range r.inFly {
		if p.GetId() == id {
			return i
		}
	}
	return -1
}

// applyContractLocked is the contract-state state machine: every dialect
// detail has already been translated away; this fold is the sole place
// projection state changes (I1: under the authority lock).
func (a *Authority) applyContractLocked(evt *abiv1.Event) {
	if evt.SessionId == "" && evt.GetSession() == nil {
		return
	}
	sid := evt.SessionId
	if sid == "" {
		sid = evt.GetSession().GetId()
	}
	if sid == "" {
		return
	}
	rec := a.sessions[sid]
	if rec == nil {
		rec = newSessionRecord(abiv1.SessionStatus_SESSION_STATUS_UNKNOWN)
		a.sessions[sid] = rec
	}
	// NOTE: the #1576 fold-dead hold is NOT cleared here (r2's
	// provenance fix) — applyContractLocked sees store-derived
	// lease-diff events and platform-local action events too; the hold
	// lifts only at the HARNESS-event boundary (Ingest), where
	// provenance is structural.

	switch evt.Type {
	case abiv1.EventType_EVENT_TYPE_SESSION_STATUS:
		rec.status = evt.Status
		// NOTE: harnessSpoken is NOT set here — applyContractLocked is
		// NOT a harness-provenance boundary: the store-derived synthetic
		// SESSION_STATUS events (the lease's rederiveStatusLocked, the
		// reconcile's clearBusyFromEvidence, the presence loop's forced
		// settle) flow through this same fold, and a store-truth settle
		// promoting a never-harness-spoken backlog row into the
		// live-first lane is the exact starvation this signal exists to
		// prevent. The flag sets ONLY at applyHarnessEventLocked (the
		// structural boundary) — see board_turn_end.go.
		switch evt.Status {
		// BUSY and COMPACTING both mark busy (#1602): compaction is
		// autonomous progress — the owner's rule and the harness's own
		// live-activity mapping (busy/retry/compacting) agree. Event
		// path only; the reseed seed path deliberately does NOT mark
		// (a store-seeded BUSY re-latch is the #1584 fold-dead wedge).
		case abiv1.SessionStatus_SESSION_STATUS_BUSY, abiv1.SessionStatus_SESSION_STATUS_COMPACTING:
			rec.markBusy(a.seq)
		case abiv1.SessionStatus_SESSION_STATUS_IDLE, abiv1.SessionStatus_SESSION_STATUS_ERROR:
			// ERROR ends the turn exactly as IDLE does (the ERROR event
			// case below already cleared busy; the status arrival must
			// too, or the snapshot's busy override keeps reporting BUSY
			// forever — r5 finding 1).
			rec.busy = false
			rec.inFly = nil
			rec.toolDeadlines = map[string]time.Time{} // B2: no dangling deadlines on the surviving record (same class as the N1 crash)
		}
	case abiv1.EventType_EVENT_TYPE_SESSION_UPDATED:
		if s := evt.GetSession(); s != nil {
			if s.GetId() != "" {
				sid = s.GetId()
				if sid != evt.SessionId {
					if target := a.sessions[sid]; target != nil {
						rec = target
					} else {
						rec = newSessionRecord(abiv1.SessionStatus_SESSION_STATUS_UNKNOWN)
						a.sessions[sid] = rec
					}
				}
			}
			// #2495 (the stale-title shape's survival rule): a session
			// update WITHOUT a title never wipes the record's known one —
			// the session-record family legitimately fires for
			// status/cost/time-only updates (the usage family on 2.x, the
			// info-bearing updates on V1), and an unconditional assignment
			// would blank the title on every such frame. The API-side
			// bridge already guards the same way (SessionTitle fires only
			// for a non-empty title).
			if t := s.GetTitle(); t != "" {
				rec.title = t
			}
			// Session cost presence is display-only (Epic 33 consumers
			// read cost from message events); the transcript itself stays
			// on the adapter path (I12 stitch by ID).
		}
	case abiv1.EventType_EVENT_TYPE_MESSAGE_START:
		// W2: a user message starting is a turn admission — a new turn
		// identity, whether or not an idle edge preceded it.
		// (markBusy counts the busy-rising case; a user message while
		// already busy is the queued-at-boundary turn.)
		if rec.busy && evt.GetMessage().GetType() == abiv1.MessageType_MESSAGE_TYPE_USER {
			rec.turnID++
		}
		rec.markBusy(a.seq)
		if m := evt.GetMessage(); m != nil {
			for _, p := range m.GetParts() {
				a.upsertPartLocked(rec, p)
			}
		}
	case abiv1.EventType_EVENT_TYPE_MESSAGE_END:
		if m := evt.GetMessage(); m != nil {
			for _, p := range m.GetParts() {
				a.upsertPartLocked(rec, p)
			}
		}
		// The turn ends when the status says so; MESSAGE_END alone keeps
		// parts renderable (completed, in place).
	case abiv1.EventType_EVENT_TYPE_PART_START:
		rec.markBusy(a.seq)
		if p := evt.GetPart(); p != nil {
			a.upsertPartLocked(rec, p)
		}
	case abiv1.EventType_EVENT_TYPE_PART_DELTA:
		pid := evt.PartId
		if p := evt.GetPart(); pid == "" && p != nil {
			pid = p.GetId()
		}
		if i := rec.partIndex(pid); i >= 0 {
			if t := rec.inFly[i].GetText(); t != "" || evt.Delta != "" {
				rec.inFly[i].Payload = &abiv1.Part_Text{Text: t + evt.Delta}
			}
		} else if pid != "" {
			rec.inFly = append(rec.inFly, &abiv1.Part{Id: pid, Type: abiv1.PartType_PART_TYPE_TEXT,
				Payload: &abiv1.Part_Text{Text: evt.Delta}})
		}
	case abiv1.EventType_EVENT_TYPE_PART_END:
		if p := evt.GetPart(); p != nil {
			a.upsertPartLocked(rec, p)
		} else if i := rec.partIndex(evt.PartId); i >= 0 {
			rec.inFly = append(rec.inFly[:i], rec.inFly[i+1:]...)
		}
	case abiv1.EventType_EVENT_TYPE_INPUT_REQUEST:
		if in := evt.GetInput(); in != nil && in.GetId() != "" {
			rec.pending[in.GetId()] = proto.Clone(in).(*abiv1.InputRequest)
			a.rememberAskLocked(sid, in)
			if rec.pendingSince == nil {
				rec.pendingSince = map[string]uint64{}
			}
			rec.pendingSince[in.GetId()] = a.seq
			// #2127: first-seen stamps only when absent — the idempotent
			// stamp (a lease-diff re-appearance keeps the original age; the
			// bound window is measured from the ask's first fold).
			if rec.pendingFirstSeen == nil {
				rec.pendingFirstSeen = map[string]time.Time{}
			}
			if _, seen := rec.pendingFirstSeen[in.GetId()]; !seen {
				rec.pendingFirstSeen[in.GetId()] = time.Now()
			}
		}
	case abiv1.EventType_EVENT_TYPE_INPUT_RESOLVED:
		if in := evt.GetInput(); in != nil {
			delete(rec.pending, in.GetId())
			if rec.resolvedSeq == nil {
				rec.resolvedSeq = map[string]uint64{}
			}
			rec.resolvedSeq[in.GetId()] = a.seq
			// #2127: the ask is gone — its age anchor goes with it (a
			// same-id re-appearance starts a fresh bound window).
			if rec.pendingFirstSeen != nil {
				delete(rec.pendingFirstSeen, in.GetId())
			}
		}
	case abiv1.EventType_EVENT_TYPE_ERROR:
		// A failed step clears busy (the 2026-08-15 orphaned-busy class):
		// the turn is over; the store will confirm on the next reseed.
		rec.busy = false
		if evt.GetError() != nil {
			rec.status = abiv1.SessionStatus_SESSION_STATUS_ERROR
		}
	}
	rec.revision = a.seq
	// Design 0073 lane 1: the presence fold's transition accounting —
	// ONE call under the same a.mu hold, after the event is fully
	// folded (state transitions, turn boundaries, ask-resolution
	// cycles). Cheap field arithmetic only; no seam calls under the
	// lock.
	a.accountPresenceLocked(sid, rec)
}

// DeclaredTimeoutReason is the synthetic terminal-state error folded
// onto tool parts terminated by #1576 layer 2 — past their own
// DECLARED timeout (the input's "timeout" milliseconds; the model
// specified the bound, not a heuristic).
const DeclaredTimeoutReason = "declared timeout exceeded"

// upsertPartLocked stores a PRIVATE clone: the event object is also
// referenced by the fanout frame (serialized outside the lock by the
// Events handler) — retaining the shared pointer would race later
// mutations (PART_DELTA) against in-flight sends. Caught by the S1 shadow
// harness under -race. A CUSTOM part application also bumps the
// custom-valve counter (the retired API-side unknown-taxonomy signal's
// agentd successor: extension kinds flowing through the valve, counted at
// the projection — the sole place parts are applied).
func (a *Authority) upsertPartLocked(rec *sessionRecord, p *abiv1.Part) {
	if p == nil || p.GetId() == "" {
		return
	}
	if p.GetType() == abiv1.PartType_PART_TYPE_CUSTOM {
		a.customValveEvents++
	}
	clone := proto.Clone(p).(*abiv1.Part)
	// #1576 layer 2: register/clear the part's declared deadline. The
	// timeout lives in the tool INPUT JSON (the harness contract, e.g.
	// bash's milliseconds); StartedAt anchors it. No declared timeout →
	// no entry (zero heuristics); terminal states clear.
	a.registerToolDeadlineLocked(rec, clone)
	if i := rec.partIndex(p.GetId()); i >= 0 {
		rec.inFly[i] = clone
		return
	}
	rec.inFly = append(rec.inFly, clone)
}

// declaredTimeoutInput is the tool-input shape layer 2 reads: only the
// timeout field matters (milliseconds), everything else ignored.
type declaredTimeoutInput struct {
	Timeout *int64 `json:"timeout"`
}

// registerToolDeadlineLocked records (or clears) a tool part's declared
// deadline on the session record.
func (a *Authority) registerToolDeadlineLocked(rec *sessionRecord, p *abiv1.Part) {
	tool, ok := p.GetPayload().(*abiv1.Part_Tool)
	if !ok {
		return
	}
	id := p.GetId()
	terminal := tool.Tool.GetState().GetStatus() == abiv1.ToolStatus_TOOL_STATUS_COMPLETED ||
		tool.Tool.GetState().GetStatus() == abiv1.ToolStatus_TOOL_STATUS_ERROR
	if terminal {
		delete(rec.toolDeadlines, id)
		return
	}
	var in declaredTimeoutInput
	if err := json.Unmarshal(tool.Tool.GetInput(), &in); err != nil || in.Timeout == nil || *in.Timeout <= 0 {
		return
	}
	anchor := time.Now()
	if s := tool.Tool.GetState().GetStartedAt(); s != nil {
		anchor = s.AsTime()
	}
	rec.toolDeadlines[id] = anchor.Add(time.Duration(*in.Timeout) * time.Millisecond)
}

// seedLocked rebuilds one session's record from store truth.
func seedLocked(seed SessionSeed) *sessionRecord {
	rec := newSessionRecord(seed.Status)
	// #2495: the store read's title lands on the record AT THE SEED —
	// the title-less record shape's fix (a reseeded record is never
	// title-less while the harness knows the title; the pi's ListSessions
	// title assignment mirrored at the sync's seam). Empty seeds nothing
	// (honest absence — the live title-bearing events own the update).
	rec.title = seed.Title
	now := time.Now()
	for _, in := range seed.PendingInputs {
		if in != nil && in.GetId() != "" {
			rec.pending[in.GetId()] = in
			// #2127: a seeded ask (an agentd restart under a live ask) gets
			// its first-seen stamped AT THE SEED — the conservative floor:
			// the ask already waited the restart gap we cannot measure, so
			// the bound runs from here, never a boot-time denial.
			if rec.pendingFirstSeen == nil {
				rec.pendingFirstSeen = map[string]time.Time{}
			}
			rec.pendingFirstSeen[in.GetId()] = now
		}
	}
	return rec
}

// deriveBusyComponents is the #1574 single busy definition, computed
// here once and served to every view: busy ⇔ autonomous progress
// pending. Streaming (the status-event busy-mark), tool parts running
// or queued, and ledger deliveries in flight all count; pending
// QUESTION/PERMISSION asks are the owner's carve-out — blocked on the
// USER, never busy, surfaced via pending_inputs as their own signal.
// Two definitions of busy is how the #1573 tracker/projection
// divergence happened; this is the only one.
func deriveBusyComponents(streaming bool, parts, queue, pendingUser int32) *abiv1.BusyComponents {
	return &abiv1.BusyComponents{
		Streaming:         streaming,
		InFlightParts:     parts,
		QueueDepth:        queue,
		PendingUserInputs: pendingUser,
		Busy:              streaming || parts > 0 || queue > 0,
	}
}

// enrichBusyLocked overlays the derived busy truth onto a record's
// view (State() and sessionSnapshotLocked share this — one definition,
// both surfaces).
func (a *Authority) enrichBusyLocked(id string, v *SessionView) {
	var queue int32
	if a.ledger != nil {
		queue = int32(a.ledger.queueDepth(id)) //nolint:gosec // G115: bounded by delivery rate limits
	}
	// #1576 layer 2's busy effect (r1): the busy derivation counts
	// only ACTIVE parts — a Tool part in a terminal state (the
	// declared-timeout fold's ERROR, or a COMPLETED part pending
	// cleanup) is a dead leg that must not hold the session busy; it
	// stays in InFlightParts (renderable — the fold's whole point is
	// visible failure) but drops out of the busy count. Components
	// still report the residual parts as data (InFlightParts below).
	comp := deriveBusyComponents(v.Busy, activePartCount(v.InFlightParts), queue, //nolint:gosec // G115: part count bounded by admission
		pendingUserInputsOf(v.PendingInputs))
	// The terminal veto (#1578 r3): an errored session does nothing
	// autonomously — EVENT_TYPE_ERROR deliberately leaves its parts in
	// the record (renderable), and those orphans must never flip the
	// status back to BUSY (the mask was unbounded: the reconcile sweep
	// skips busy==false records, so nothing cleared it but a reseed).
	// Components still report the residual parts as data; only the
	// busy/status flip is vetoed. A new turn re-marks via status events.
	if v.Status == abiv1.SessionStatus_SESSION_STATUS_ERROR {
		comp.Busy = false
	}
	v.Busy = comp.GetBusy()
	v.BusyComponents = comp
	// The derived truth flips the rendered status on EVERY surface (the
	// #1574 incident shape: harness IDLE while a tool runs renders BUSY
	// in State() exactly as in the snapshots). The carve-out is
	// one-directional: a pending ask never flips busy by itself.
	if comp.GetBusy() {
		v.Status = abiv1.SessionStatus_SESSION_STATUS_BUSY
	}
}

// pendingUserInputsOf counts the carve-out asks on a rendered view.
func pendingUserInputsOf(pending []*abiv1.InputRequest) int32 {
	var n int32
	for _, in := range pending {
		switch in.GetKind() {
		case abiv1.InputKind_INPUT_KIND_QUESTION, abiv1.InputKind_INPUT_KIND_PERMISSION:
			n++
		}
	}
	return n
}

// activePartCount counts the parts that may still hold the session
// busy: every non-Tool part, plus Tool parts whose state is not
// terminal. Terminal TOOL parts (the declared-timeout fold's ERROR,
// COMPLETED parts awaiting cleanup) render in InFlightParts but are
// dead legs (#1576 layer 2's stated busy effect — r1's finding was
// that the fold alone left busy latched true forever).
func activePartCount(parts []*abiv1.Part) int32 {
	var n int32
	for _, p := range parts {
		if tool, isTool := p.GetPayload().(*abiv1.Part_Tool); isTool {
			switch tool.Tool.GetState().GetStatus() {
			case abiv1.ToolStatus_TOOL_STATUS_COMPLETED, abiv1.ToolStatus_TOOL_STATUS_ERROR:
				continue
			}
		}
		n++
	}
	return n
}

// sessionSnapshotLocked renders one session's I12-complete snapshot:
// status (busy-aware), in-flight parts with partials, pending inputs.
// Queue depth is ledger-derived and lands with US-69.7.
func (a *Authority) sessionSnapshotLocked(id string, rec *sessionRecord) *abiv1.SessionSnapshot {
	v := rec.view()
	a.enrichBusyLocked(id, v)
	snap := &abiv1.SessionSnapshot{
		SessionId:     id,
		Status:        v.Status,
		InFlightParts: v.InFlightParts,
		PendingInputs: v.PendingInputs,
	}
	// #1574: busy-from-data. The derived truth (not the raw status
	// event) flips the rendered status — the incident's shape (harness
	// IDLE while a tool runs) renders BUSY here. The carve-out is
	// one-directional: a pending ask never flips busy by itself.
	if v.BusyComponents.GetBusy() {
		snap.Status = abiv1.SessionStatus_SESSION_STATUS_BUSY
	}
	snap.Busy = v.BusyComponents
	snap.Revision = rec.revision
	snap.TurnSeq = rec.turnID
	if a.ledger != nil {
		snap.QueueDepth = int32(a.ledger.queueDepth(id)) //nolint:gosec // G115: bounded by delivery rate limits
	}
	return snap
}

// podSnapshotsLocked renders the pod-wide snapshot payload. #1817/#1821
// piece 1: this is the EMISSION surface for subscribe-time frames — the
// wire session_id is the PHRASE when the translator resolves one (the
// harness id rides additively as internal_session_id). State() and the
// internal map stay harness-keyed; only the leaving frame translates.
// Nil translator / unresolved id → harness id (the heal window).
func (a *Authority) podSnapshotsLocked() []*abiv1.SessionSnapshot {
	out := make([]*abiv1.SessionSnapshot, 0, len(a.sessions))
	for id, rec := range a.sessions {
		snap := a.sessionSnapshotLocked(id, rec)
		if a.cfg.IDTranslator != nil {
			if phrase := a.cfg.IDTranslator(id); phrase != "" && phrase != id {
				snap.InternalSessionId = id
				snap.SessionId = phrase
			}
		}
		out = append(out, snap)
	}
	return out
}
