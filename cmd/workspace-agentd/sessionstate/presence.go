// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate

// presence.go — design 0073 §3 (lease ladder v3, lane 1): the
// ground-truth presence fold. The harness that RUNS the workers
// publishes session state directly to the store (the §3.1 principle);
// this file owns the fold-side semantics — the state derivation, the
// ordinals (reaction_seq/turn_seq, harness-attested only), the
// transition accounting, the boot rule, and the publication snapshot.
// The publisher LOOP (cadence, forced-settle consult, re-derivation,
// the sink discipline) lives in presence_loop.go; the transport is the
// injected PresenceSink (store-native by ruling — §8.2: no eventbus
// dependency, the POST is the attestation).
//
// SEMANTICS INDEX (each pinned born-red):
//   - state: mid_turn | suspended_ask | idle | dead | unknown (§3.2).
//     suspended_ask wins over mid_turn (the ask suspends a live turn);
//     the #2127 ask surfaces through the pendingCoupling fed by the
//     suspended_ask publication.
//   - reaction_seq: per-session monotonic ordinal over TOOL-part events
//     (#2130's reaction class). Stepped ONLY at the harness-event
//     boundary (applyHarnessEventLocked) — assistant TEXT claiming tool
//     results (#2133's fabricated class) emits no TOOL part and moves
//     nothing; store-derived and synthetic events never feed the
//     ordinal. Timestamp-based, Lamport rule (presence_ordinal.go):
//     every step is new = max(prev+1, event_ts_ms) — strictly
//     increasing on new activity, never a total.
//   - turn_seq: per-session monotonic ordinal over turn ends (busy-to-idle
//     edges), the same Lamport rule over the edge's clock.
//   - ask_episodes: COMPLETED ask-resolution cycles (§3.3 F2) — the
//     deny bound's resolutions count here; the engine escalates origin
//     ask_loop at AskEpisodeCap.
//   - The boot rule (§3.4): a reseeded session publishes UNKNOWN until
//     its ordinals re-derive from the harness store's newest ≤10
//     messages (PresenceTailReader — the optional StoreReader
//     extension; one page, never the history); never a false idle/dead
//     without evidence, and never a permanent unknown (the failed-read
//     bound degrades to the fold's store-attested state).

import (
	"context"
	"errors"
	"fmt"
	"time"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// PresenceState is the presence state vocabulary (§3.2; the wire terms
// the store validates).
type PresenceState string

const (
	PresenceStateMidTurn      PresenceState = "mid_turn"
	PresenceStateSuspendedAsk PresenceState = "suspended_ask"
	PresenceStateIdle         PresenceState = "idle"
	PresenceStateDead         PresenceState = "dead"
	PresenceStateUnknown      PresenceState = "unknown"
)

// PresenceHarnessOpencode is the authority class (§3.4): opencode pods
// carry a durable harness event log, so their rows may hold R3/R4
// authority. The pi class is diagnostic-only — consults filter on the
// harness column (the wiring sets it per topology).
const PresenceHarnessOpencode = "opencode"

// PresenceHarnessPi is the diagnostic class (§3.4): pi rows publish
// from the authority's fold but never carry authority weight — every
// consult filters on the class (#2165 names the pi leg's source: the
// authority's ordered stream, one projection, diagnostic class).
const PresenceHarnessPi = "pi"

// Publisher cadence defaults (§3.3; the wiring's env knobs override).
const (
	// PresenceTickDefault: transition flushes + the bounded passes.
	PresenceTickDefault = 15 * time.Second
	// PresenceRepublishDefault: the non-idle re-publish period — the
	// loop's attestation (red-team F5: a frozen-but-attested cell is
	// bounded by forced-settle and the ceiling, never by freshness).
	PresenceRepublishDefault = 60 * time.Second
	// PresenceChannelEveryDefault: the per-workspace channel heartbeat.
	PresenceChannelEveryDefault = 30 * time.Second
	// FrameSilenceBoundDefault (§3.3 F5): the forced-settle bound.
	FrameSilenceBoundDefault = 10 * time.Minute
	// AskEpisodeCapDefault (§3.3 F2): the repeated-ask orbit bound.
	AskEpisodeCapDefault = 3
	// presenceRederiveBatch bounds the boot re-derivation work per tick
	// (one bounded message-history read per session; the rest wait —
	// unknown is the honest state while they do).
	//
	// 128/tick with 8 parallel walkers (the 2026-12-20 storm's second
	// lesson — the owner's ruling): the first bump's 32/serial tick was
	// still ~2.1/s — a 993-session boot drowned the truth plane in
	// unknown for ~8 minutes and the operator had NO indication while
	// it drained. The batch caps TOTAL consults per tick: 993 ÷ 128 ≈
	// 8 ticks ≈ 2 minutes at the 15s tick — the 8 walkers only cut the
	// wall time per tick (8 × the bounded walk fits the 15s budget).
	// The walkers are independent per session (the file-scan evidence
	// arm — no fleet attach, no shared mutable state outside a.mu).
	// The flood is VISIBLE while it drains (the truth_plane health
	// line's UnknownFresh count — the operator sees the drain, never
	// silence). The unknown window itself stays honest (§3.4 — the
	// state machine's boot rule is untouched).
	presenceRederiveBatch = 128
)

// PresenceRow is one session's published facts — the snapshot the
// publisher hands the sink. PublishedAt is the LOOP's stamp (when this
// row was composed); the store re-stamps at write time (the POST is the
// attestation), so the sink implementation carries the facts only.
type PresenceRow struct {
	SessionID     string
	State         PresenceState
	StateSince    time.Time
	TurnStartedAt *time.Time
	LastFrameAt   *time.Time
	ReactionSeq   int64
	TurnSeq       int64
	AskEpisodes   int
	Harness       string
}

// PresenceSink is the store transport: one batched publication of
// session rows, one channel heartbeat. Implementations must be safe
// for concurrent use, respect ctx, and treat every failure as
// best-effort (the loop retries next tick; freshness degrades honestly
// in the gap — §3.6, loss never regresses safety).
type PresenceSink interface {
	PublishPresence(ctx context.Context, rows []PresenceRow) error
	PublishChannel(ctx context.Context, sessionsPublished int) error
}

// PresencePartialError is a sink's typed PARTIAL outcome: the
// publication landed except the rows at the Refused indexes (positions
// in the posted slice → the platform's refusal text). The platform
// validates rows individually, so one drifted row never refuses its
// chunk; the publisher commits only the landed rows and keeps the
// refused ones dirty (refused reaps re-queue).
type PresencePartialError struct {
	Refused map[int]string
}

func (e *PresencePartialError) Error() string {
	return fmt.Sprintf("sessionstate presence: %d row(s) refused by the platform", len(e.Refused))
}

// presencePartial unwraps a sink error into its refused set; ok=false
// for every other error (a whole-publication failure).
func presencePartial(err error) (map[int]string, bool) {
	var pe *PresencePartialError
	if errors.As(err, &pe) && pe != nil {
		return pe.Refused, true
	}
	return nil, false
}

// presenceDeadRow is one queued reap publication (§8.3).
type presenceDeadRow struct {
	sessionID string
	at        time.Time
}

// accountPresenceEventLocked runs at the HARNESS-event boundary only
// (applyHarnessEventLocked): the ordinals' harness-attested accounting.
// reaction_seq moves on TOOL-part events (#2130's class — every PART
// arm carries the typed part; PART_DELTA's payload-less frames count
// only when the part itself rides the event, mirroring the API hub's
// reaction allowlist). lastFrameAt stamps on worker-activity events
// (message/part — the #2047 quiet-clock class). a.mu must be held.
func (a *Authority) accountPresenceEventLocked(evt *abiv1.Event, sid string) {
	rec := a.sessions[sid]
	if rec == nil {
		return
	}
	now := a.presenceClock()
	// The fold's own activity clock: ANY harness speech is activity —
	// frame silence means the harness said NOTHING for the bound (the
	// quiet-build class), and the forced-settle's consult is the only
	// thing that may act on that silence. A zero clock (no event ever)
	// is no measurement: the candidates snapshot skips it (the
	// anti-false-dead rule).
	rec.lastFrameAt = now
	switch evt.GetType() {
	case abiv1.EventType_EVENT_TYPE_PART_START:
		// The empty-turn breaker's per-turn part accounting (any part
		// type — a tool-call turn is NOT zero-part): START is once per
		// part, so replacement snapshots never double-count (an
		// under-count is the safe direction — fewer breaker trips,
		// never a false one).
		rec.turnParts++
		if evt.GetPart().GetType() == abiv1.PartType_PART_TYPE_TOOL {
			rec.reactionSeq = lamportOrdinal(rec.reactionSeq, presenceEventMs(evt, now))
		}
	case abiv1.EventType_EVENT_TYPE_PART_DELTA,
		abiv1.EventType_EVENT_TYPE_PART_END:
		if evt.GetPart().GetType() == abiv1.PartType_PART_TYPE_TOOL {
			rec.reactionSeq = lamportOrdinal(rec.reactionSeq, presenceEventMs(evt, now))
		}
	case abiv1.EventType_EVENT_TYPE_ERROR:
		// The provider-failure clock: the error's message rides verbatim
		// (the breaker's typed condition carries the provider's own
		// words — the 2026-12-13 diagnosis rule).
		if e := evt.GetError(); e != nil && e.GetMessage() != "" {
			rec.turnLastError = e.GetMessage()
		}
	}
}

// presenceEventMs is a live event's ordinal clock: the event's own
// timestamp when the harness stamped one, else the fold's receipt clock
// (epoch ms). Either feeds the Lamport rule — a skewed clock can lift
// the ordinal early, never stall or lower it.
func presenceEventMs(evt *abiv1.Event, now time.Time) int64 {
	if ts := evt.GetTimestamp(); ts != nil {
		if ms, ok := TimeToStoreMs(ts.AsTime()); ok {
			return ms
		}
	}
	return now.UnixMilli()
}

// accountPresenceLocked is the fold's transition detector: ONE call at
// the end of every applied event (applyContractLocked — harness,
// store-derived, and synthetic alike; the state derivation is a
// projection over the fold, not over provenance). Edges:
//   - busy false→true: a turn started (turn_started_at anchors busySince).
//   - busy true→false: a turn ended (turn_seq steps — the Lamport rule).
//   - ask-open false→true: an ask episode opened (askSince anchors).
//   - ask-open true→false: an ask episode CLOSED — ask_episodes++
//     (the F2 cycle count; the deny bound's resolutions land here too,
//     through the same INPUT_RESOLVED fold).
//
// The derived state + state_since update on every transition. Cheap
// field arithmetic only — no seam calls under the lock. a.mu must be
// held.
func (a *Authority) accountPresenceLocked(sid string, rec *sessionRecord) {
	now := a.presenceClock()
	if !rec.busy && rec.presenceBusyLast {
		rec.turnSeq = lamportOrdinal(rec.turnSeq, now.UnixMilli())
	}
	if rec.busy && !rec.presenceBusyLast {
		// A turn started: the breaker's per-turn accounting resets here
		// (the episode's parts count and error text belong to THIS turn
		// only — a previous turn's empty tail never leaks into it).
		rec.turnParts = 0
		rec.turnLastError = ""
	}
	rec.presenceBusyLast = rec.busy

	askOpen := len(rec.pending) > 0
	if askOpen && !rec.presenceAskOpenLast {
		rec.askSince = now
	}
	if !askOpen && rec.presenceAskOpenLast {
		rec.askEpisodes++
	}
	rec.presenceAskOpenLast = askOpen

	next := derivePresenceState(rec)
	if next == PresenceStateIdle {
		rec.storeTurnStart = time.Time{}
	}
	if next != rec.PresenceState {
		rec.PresenceState = next
		rec.PresenceStateSince = a.PresenceStateSinceLocked(rec, now)
	}
}

// PresenceStateSinceLocked anchors the freshly-entered state's clock:
// the ask's own opening for suspended_ask, the busy-mark's own clock
// for mid_turn (the turn window), now for everything else.
func (a *Authority) PresenceStateSinceLocked(rec *sessionRecord, now time.Time) time.Time {
	switch rec.PresenceState {
	case PresenceStateSuspendedAsk:
		if !rec.askSince.IsZero() && rec.askSince.Before(now) {
			return rec.askSince
		}
	case PresenceStateMidTurn:
		if !rec.busySince.IsZero() && rec.busySince.Before(now) {
			return rec.busySince
		}
	}
	return now
}

// derivePresenceState is the §3.2 state machine over the fold's own
// truth. Precedence: the boot rule's unknown (re-derivation pending)
// first — never a false idle; then a pending ask (suspended_ask wins:
// the ask suspends a live turn); then the fold's busy (mid_turn); else
// idle.
func derivePresenceState(rec *sessionRecord) PresenceState {
	if rec.presenceRederive {
		return PresenceStateUnknown
	}
	if len(rec.pending) > 0 {
		return PresenceStateSuspendedAsk
	}
	if rec.busy {
		return PresenceStateMidTurn
	}
	return PresenceStateIdle
}

// toolInFlight reports whether the fold's turn state holds a
// non-terminal TOOL part (the FrameSilenceBound predicate's
// "no tool in flight" arm — §3.3 F5: a silent tool call is mid-turn
// truth, never frame-silence-settled).
func toolInFlight(rec *sessionRecord) bool {
	for _, p := range rec.inFly {
		if tool, ok := p.GetPayload().(*abiv1.Part_Tool); ok {
			switch tool.Tool.GetState().GetStatus() {
			case abiv1.ToolStatus_TOOL_STATUS_COMPLETED, abiv1.ToolStatus_TOOL_STATUS_ERROR:
				continue
			}
			return true
		}
	}
	return false
}

// capturePresenceDeadLocked queues the reseed reap: pre-restart
// sessions absent from a CLEAN seeds read publish dead ONCE (§8.3 — "a
// restart that finds the session dead publishes dead"; never a false
// idle). a.mu must be held.
func (a *Authority) capturePresenceDeadLocked(seeds map[string]SessionSeed) {
	now := a.presenceClock()
	for sid, rec := range a.sessions {
		if rec == nil {
			continue
		}
		if _, live := seeds[sid]; live {
			continue
		}
		a.presenceDeadQueue = append(a.presenceDeadQueue, presenceDeadRow{sessionID: sid, at: now})
	}
}

// presenceClock is the presence seam's clock (tests age frame-silence
// and re-publish windows without wall-clock waits). Reads the atomic —
// safe under a.mu holds (the fold's accounting calls it there).
func (a *Authority) presenceClock() time.Time {
	if fn, ok := a.presenceNowFnVal.Load().(func() time.Time); ok && fn != nil {
		return fn()
	}
	return time.Now()
}

// SetPresenceClockForTest swaps the presence clock (nil restores
// wall time). Store-before-use (test seam): the write races no reader.
func (a *Authority) SetPresenceClockForTest(fn func() time.Time) {
	a.presenceNowFnVal.Store(fn)
}

// presenceBootUnknownLocked counts sessions still in the boot rule's
// unknown window (the Metrics gauge). a.mu must be held.
func (a *Authority) presenceBootUnknownLocked() int64 {
	var n int64
	for _, rec := range a.sessions {
		if rec != nil && rec.presenceRederive {
			n++
		}
	}
	return n
}

// PresenceSnapshot is the exported read: every session's derived
// presence row (the wiring's diagnostics and the pin suites; the
// publisher itself uses the same derivation through
// collectPresenceLocked). Rows are private copies — safe outside a.mu.
func (a *Authority) PresenceSnapshot() []PresenceRow {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.collectPresenceLocked()
}

// collectPresenceLocked renders the publication rows for every session
// in the projection (plus the queued dead reaps — drained ONE-SHOT into
// this snapshot by the publisher pass). a.mu must be held.
func (a *Authority) collectPresenceLocked() []PresenceRow {
	out := make([]PresenceRow, 0, len(a.sessions))
	now := a.presenceClock()
	for sid, rec := range a.sessions {
		if rec == nil {
			continue
		}
		out = append(out, a.presenceRowLocked(sid, rec, now))
	}
	return out
}

// presenceRowLocked renders ONE session's publication row — the single
// row builder behind BOTH the production publisher
// (publicationBatchLocked) and the diagnostics snapshot
// (collectPresenceLocked), so the two can never diverge. A record the
// fold has not yet accounted (created by a path that skips the
// presence transition, e.g. RegisterDeliverySession before its first
// harness event — the 2026-12-27 e845e1d1 pod published state "" every
// tick and the board writer refused the WHOLE chunk as wire drift, so
// no session's presence landed) renders the boot rule's honest shape:
// unknown, since now. a.mu must be held.
func (a *Authority) presenceRowLocked(sid string, rec *sessionRecord, now time.Time) PresenceRow {
	state, since := rec.PresenceState, rec.PresenceStateSince
	if state == "" {
		state = PresenceStateUnknown
	}
	if since.IsZero() {
		since = now
	}
	row := PresenceRow{
		SessionID:   sid,
		State:       state,
		StateSince:  since,
		ReactionSeq: rec.reactionSeq,
		TurnSeq:     rec.turnSeq,
		AskEpisodes: rec.askEpisodes,
		Harness:     a.cfg.PresenceHarness,
	}
	switch state {
	case PresenceStateMidTurn, PresenceStateSuspendedAsk:
		// The turn's clock: the fold's own busy-mark, else the store's
		// open-turn start the boot re-derivation read. With neither, the
		// row publishes the boot rule's unknown — the writer refuses a
		// mid_turn/suspended_ask row without turnStartedAt, and the
		// 2026-12-30 aacdc929 restart showed one such row is a refused
		// publication (never publish a row the store cannot accept).
		var t time.Time
		switch {
		case !rec.busySince.IsZero():
			t = rec.busySince
		case !rec.storeTurnStart.IsZero():
			t = rec.storeTurnStart
		}
		if t.IsZero() {
			row.State = PresenceStateUnknown
		} else {
			row.TurnStartedAt = &t
		}
	}
	if !rec.lastFrameAt.IsZero() {
		t := rec.lastFrameAt
		row.LastFrameAt = &t
	}
	return row
}
