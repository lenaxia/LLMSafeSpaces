// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// proxy_presence_watcher.go — design 0073 lane 4b (issue #2151 Option
// 5, the delta leg; phase-1 state audit finding D6): the API-side
// presence watcher. The truth is the table (the read leg — the
// re-sourced busy-snapshot flight — reads it for decisions); display
// consumers need PUSH-shaped freshness, so this watcher derives
// session.status deltas FROM the same rows: ONE 2s watermark poll per
// replica (not per workspace, not per viewer), a stateless
// diff-over-rows, emissions on state transitions only.
//
// STATELESS BY CONSTRUCTION (the new-failure-mode ruling in the option
// doc: "watcher could latch — design it stateless"): the only state is
// the in-memory last-seen map + the published_at watermark, both
// rebuilt from rows on restart. A restart re-seeds from rows WITHOUT
// emitting — the boot rule at the CONSUMER level: a fresh watcher
// knows nothing about which sessions' pills are latched, so its first
// read is a seed, never a verdict (an emission flood after every API
// restart would false-idle nothing but would mark every idle session
// unread — the frontend's idle delta sets hasUnread; the seed stays
// silent and the 30s lease recheck owns convergence instead).
//
// DUPLICATE-SAFE ACROSS THE TWO API REPLICAS (the board_sse fail-open
// precedent, board_sse.go): both replicas may run a watcher; both
// derive their deltas from the same rows. The broker stamps each
// emission with its own per-user monotonic EventID and the frontend's
// per-session ordering watermark (the #1821 piece-3 discipline)
// applies the newest evidence per session — a duplicate delta is
// idempotent at the consumer (busy re-latches, idle re-clears), never
// a divergence. The payload additionally carries turn_seq/state_since
// (the idempotency keys named in the option doc) for consumers that
// prefer content dedupe.
//
// FAILURE DIRECTIONS: a failed poll (postgres down) logs + counts and
// retries next tick — deltas pause, never fabricate; the 30s lease
// recheck (the re-sourced flight) heals the latency, never the
// correctness. agentd down stops the rows advancing: the watcher emits
// nothing (a stale row re-published unchanged is not a transition),
// which is the honest hold — the flight's channel-stale verdict owns
// the unknown. The boot window (agentd re-publishing unknown until
// re-derivation) emits nothing for those rows: unknown is not a truth
// claim, and "never a false idle" is the consumer-level boot rule.

import (
	"context"
	"expvar"
	"sync"
	"time"

	apitypes "github.com/lenaxia/llmsafespaces/api/internal/types"
	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// presenceWatchInterval is the watcher's poll cadence — the staleness
// contract's delta leg (issue #2151: pills ≤5s typical = publish +
// watcher + broker). ONE query per replica per tick over the
// published_at index.
const presenceWatchInterval = 2 * time.Second

// Presence watcher gauges (the visible posture — /debug/vars).
var (
	presenceWatcherPolls   expvar.Int
	presenceWatcherRows    expvar.Int
	presenceWatcherDeltas  expvar.Int
	presenceWatcherErrors  expvar.Int
	presenceWatcherSeeds   expvar.Int
	presenceWatcherSkipsUn expvar.Int
)

func init() {
	expvar.Publish("presence_watcher_polls_total", &presenceWatcherPolls)
	expvar.Publish("presence_watcher_rows_total", &presenceWatcherRows)
	expvar.Publish("presence_watcher_deltas_total", &presenceWatcherDeltas)
	expvar.Publish("presence_watcher_errors_total", &presenceWatcherErrors)
	expvar.Publish("presence_watcher_seeds_total", &presenceWatcherSeeds)
	expvar.Publish("presence_watcher_unknown_holds_total", &presenceWatcherSkipsUn)
}

// presenceSource is lane 4b's read seam: the ONE PresenceStore surface
// the handler-side consumers read through. *board.PresenceStore
// satisfies it in production (app wiring — SetPresenceSource); tests
// inject hermetic fakes so the failure-mode matrix pins run without
// postgres.
type presenceSource interface {
	// Snapshot is the read leg: one workspace's rows (freshness
	// decay applied) + channel state — the re-sourced busy flight.
	Snapshot(ctx context.Context, workspaceID string, freshness, channelStaleAfter, channelEscalation time.Duration, now time.Time) (board.PresenceSnapshot, error)
	// RowsPublishedSince is the delta leg: the watcher's watermark
	// poll (rows whose publication advanced, phrase-joined).
	RowsPublishedSince(ctx context.Context, watermark time.Time) ([]board.PresenceDeltaRow, error)
}

// SetPresenceSource installs the presence read seam (app wiring —
// construction moves together with the board service, the
// SetFrameObserver style). nil keeps every consumer on today's statusz
// path (the unwired shape is v3-off parity by construction).
func (h *ProxyHandler) SetPresenceSource(src presenceSource) {
	h.presence = src
}

// SetLadderV3 arms lane 4b's presence-truth legs at the handler
// surface — the same flip that arms the board engine's consult
// (design 0073 §11, cfg.Board.LadderV3). Off: the flight consults
// statusz verbatim, the watcher never runs, the usagestream bridge
// emits session.status exactly as today (v3-off parity, pinned).
func (h *ProxyHandler) SetLadderV3(on bool) {
	h.ladderV3.Store(on)
}

// presenceWatchState is the watcher's per-session last-seen truth: the
// fields a TRANSITION is defined over. turn_seq/state_since ride the
// emission payload as the idempotency keys; the diff itself keys on
// the state (a re-publish with the same state is the loop's
// attestation, not a transition).
type presenceWatchState struct {
	state      string
	stateSince time.Time
	turnSeq    int64
}

// presenceWatcher is the delta leg's loop owner: stateless
// diff-over-rows with a test-injectable cadence.
type presenceWatcher struct {
	h        *ProxyHandler
	interval time.Duration

	mu        sync.Mutex
	last      map[string]presenceWatchState
	watermark time.Time
	seeded    bool
}

func newPresenceWatcher(h *ProxyHandler, interval time.Duration) *presenceWatcher {
	return &presenceWatcher{
		h:        h,
		interval: interval,
		last:     make(map[string]presenceWatchState),
	}
}

// RunPresenceWatcher runs the delta leg for the app's lifetime — ONE
// poll loop per replica. Inert when unwired or v3-off (the flag-off
// posture is today's path byte-for-byte: no watcher, deltas flow from
// the usagestream gate's bridge as before).
func (h *ProxyHandler) RunPresenceWatcher(ctx context.Context) {
	if h == nil || h.presence == nil || !h.ladderV3.Load() {
		return
	}
	w := newPresenceWatcher(h, presenceWatchInterval)
	w.Run(ctx)
}

// Run drives the poll loop.
func (w *presenceWatcher) Run(ctx context.Context) {
	if w.interval <= 0 {
		w.interval = presenceWatchInterval
	}
	tick := time.NewTicker(w.interval)
	defer tick.Stop()
	for {
		w.poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// poll runs ONE watermark read + diff pass — DRAINING the seed to a
// short batch when the read comes back full (finding 1). Fails open
// on a store error: nothing is emitted, the watermark stays (the next
// poll re-reads the same window — loss never happens, latency
// accrues).
func (w *presenceWatcher) poll(ctx context.Context) {
	for {
		// Each read is bounded (10s — a hung store stalls the loop
		// fail-open, never the app): the drain's sequential reads each
		// carry their own budget.
		readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		rows, err := w.h.presence.RowsPublishedSince(readCtx, w.currentWatermark())
		cancel()
		if err != nil {
			presenceWatcherErrors.Add(1)
			if w.h.logger != nil {
				w.h.logger.Debug("presence watcher: poll failed (deltas pause this tick; the lease recheck heals)",
					"error", err.Error())
			}
			return
		}
		presenceWatcherPolls.Add(1)
		presenceWatcherRows.Add(int64(len(rows)))

		seedPass := !w.isSeeded()
		for i := range rows {
			row := rows[i]
			w.observe(row, seedPass)
			w.setWatermark(row.PublishedAt)
		}
		if seedPass && len(rows) >= board.PresenceWatchBatch {
			// Review finding 1 (the seed-truncation flood): a FULL batch
			// means the fleet read is INCOMPLETE — the store's LIMIT cut
			// it. The remaining rows must not wait for the next poll:
			// poll 2 would no longer be the seed pass, so every tail row
			// would read as a NEW session (no diff state) and emit —
			// flooding the frontend's unread marks on every API restart
			// once the fleet exceeds the batch cap. The seed DRAINS to a
			// short batch instead (all silent); each full batch advances
			// the watermark strictly, so the drain terminates unless the
			// table grows faster than the cap per read — the publisher's
			// arithmetic precludes that (a publication POST carries at
			// most 1024 rows; ~120 rows/s fleet-wide at 10x).
			continue
		}
		if seedPass {
			w.markSeeded()
			presenceWatcherSeeds.Add(1)
		}
		return
	}
}

func (w *presenceWatcher) isSeeded() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.seeded
}

func (w *presenceWatcher) currentWatermark() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.watermark
}

func (w *presenceWatcher) setWatermark(t time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if t.After(w.watermark) {
		w.watermark = t
	}
}

func (w *presenceWatcher) markSeeded() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seeded = true
}

// observe folds one row into the diff state and emits on a transition.
// The seed pass records without emitting (restart = re-seed from rows,
// the consumer-level boot rule — no emission flood, no false idle).
// A row whose state is unknown never emits: unknown is a measurement
// gap, not a verdict (the anti-false-idle rule), and the hold is the
// frontend's own current state.
func (w *presenceWatcher) observe(row board.PresenceDeltaRow, seedPass bool) {
	prev, known := w.recall(row.SessionID)
	if row.State == board.PresenceStateDead {
		// Review finding 2 (the diff map never evicts): dead is the
		// TERMINAL settle — one-shot, the session cannot transition
		// again — so its diff entry dies with it. Without the prune
		// w.last grows by one entry per session the fleet has EVER
		// observed (dead rows linger stable under staleness), an
		// unbounded leak on a long-lived replica. A row for the same
		// harness id published LATER (a revival) reads as NEW state
		// and emits — correct: a revival is a transition.
		w.forget(row.SessionID)
	} else {
		w.remember(row)
	}
	if seedPass {
		return
	}
	if known && prev.state == row.State {
		return // re-published attestation, not a transition
	}
	switch row.State {
	case board.PresenceStateMidTurn, board.PresenceStateSuspendedAsk:
		w.emit(row, "busy")
	case board.PresenceStateIdle, board.PresenceStateDead:
		// dead is a terminal settle (the turn ended with the session);
		// the idle vocabulary is the frontend's clear path.
		w.emit(row, "idle")
	case board.PresenceStateUnknown:
		// unknown-never-idle at decision time: no emission, the hold.
		presenceWatcherSkipsUn.Add(1)
	default:
		// wire drift is not a truth claim either way — record only.
	}
}

func (w *presenceWatcher) recall(sessionID string) (presenceWatchState, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	s, ok := w.last[sessionID]
	return s, ok
}

func (w *presenceWatcher) remember(row board.PresenceDeltaRow) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.last[row.SessionID] = presenceWatchState{
		state:      row.State,
		stateSince: row.StateSince,
		turnSeq:    row.TurnSeq,
	}
}

// forget prunes one session's diff entry (the dead settle's terminal
// prune — see observe).
func (w *presenceWatcher) forget(sessionID string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.last, sessionID)
}

// diffSize is the diff map's entry count (the prune pin's oracle).
func (w *presenceWatcher) diffSize() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.last)
}

// emit publishes one session.status delta on the user stream — the
// #1821 piece-1 id discipline (phrase on the wire, harness id
// ADDITIVE) with the #1817 piece-3 NO-MINT posture: the watcher is a
// 2s fleet-wide poll, not a user-facing emission surface — it must
// never Register (mint) index rows; a row without a resolvable phrase
// (SQL join empty AND the LRU cold) emits no delta — full session ids
// never reach the wire.
func (w *presenceWatcher) emit(row board.PresenceDeltaRow, status string) {
	h := w.h
	if h.userBroker == nil {
		return
	}
	userID := h.userBroker.WorkspaceOwner(row.WorkspaceID)
	if userID == "" {
		// No subscriber: the transition is still folded into the diff
		// state (a later connect must not emit a stale transition).
		return
	}
	data := map[string]any{
		// the idempotency keys (duplicate-safe consumers dedupe on
		// these; the frontend's EventID ordering is the load-bearing
		// discipline, these are content-level belt).
		"turn_seq":    row.TurnSeq,
		"state_since": row.StateSince.UTC().Format(time.RFC3339Nano),
	}
	evt := apitypes.WorkspaceSSEEvent{
		Type:        "session.status",
		WorkspaceID: row.WorkspaceID,
		Status:      status,
		Data:        data,
	}
	phrase := row.Phrase
	if phrase == "" && h.sessionIndex != nil {
		phrase = h.sessionIndex.ResolveShortID(row.WorkspaceID, row.SessionID)
	}
	if phrase == "" {
		// Full session ids never reach the wire (owner decision
		// 2026-12-31): a session with no phrase yet emits no delta —
		// the next busy snapshot carries it once it is registered.
		return
	}
	evt.SessionID = phrase
	data["internal_session_id"] = row.SessionID
	h.userBroker.PublishToUser(userID, evt)
	presenceWatcherDeltas.Add(1)
}
