// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// proxy_presence_watcher_test.go — design 0073 lane 4b (issue #2151
// Option 5, the delta leg; phase-1 state audit finding D6): the
// presence watcher's pin suite. BORN RED on pre-lane main: the
// watcher, its read seam, and its demotion target do not exist there
// — every behavioral pin below fails to compile/run against it.
//
// Matrix rows carried here (issue #2151 §6, the watcher column):
//   - API restart      → re-seeds from rows, no false idle, no flood
//     (the boot rule at the CONSUMER level).
//   - postgres down    → the poll fails open (no emission, watermark
//     holds — loss never happens, latency accrues), visible.
//   - boot window      → unknown rows never emit (never-idle at
//     decision time).
//   - agentd down      → rows stop advancing: no transitions, no
//     emissions (the honest hold); the flight's channel-stale
//     verdict owns the unknown (see the flight pins).
//   - duplicate-safety → two replicas (two watchers) over the same
//     rows emit identical idempotency-keyed deltas.

import (
	"context"
	"encoding/json"
	"errors"
	"expvar"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/eventbroker"
	apitypes "github.com/lenaxia/llmsafespaces/api/internal/types"
	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// fakePresenceSource is the hermetic read seam: canned Snapshot
// verdicts (the flight leg's pins live next door) and a scripted
// watermark read (the watcher leg's).
type fakePresenceSource struct {
	snap    board.PresenceSnapshot
	snapErr error

	mu        sync.Mutex
	watchRows []board.PresenceDeltaRow
	watchErr  error
	watermark time.Time
	polls     int
	// batchCap mimics the store's LIMIT (default: uncapped — most pins
	// read the whole scripted window in one call).
	batchCap int
}

func (f *fakePresenceSource) Snapshot(_ context.Context, _ string, _, _, _ time.Duration, _ time.Time) (board.PresenceSnapshot, error) {
	return f.snap, f.snapErr
}

func (f *fakePresenceSource) RowsPublishedSince(_ context.Context, watermark time.Time) ([]board.PresenceDeltaRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.polls++
	f.watermark = watermark
	if f.watchErr != nil {
		return nil, f.watchErr
	}
	var out []board.PresenceDeltaRow
	for _, r := range f.watchRows {
		if r.PublishedAt.After(watermark) {
			out = append(out, r)
			if f.batchCap > 0 && len(out) >= f.batchCap {
				break
			}
		}
	}
	return out, nil
}

func (f *fakePresenceSource) setRows(rows ...board.PresenceDeltaRow) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.watchRows = rows
}

func (f *fakePresenceSource) calls() (polls int, watermark time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.polls, f.watermark
}

// watchRow mints one delta-row fixture.
func watchRow(session, ws, phrase, state string, turnSeq int64, publishedAt time.Time) board.PresenceDeltaRow {
	return board.PresenceDeltaRow{
		SessionID:   session,
		WorkspaceID: ws,
		State:       state,
		StateSince:  publishedAt,
		TurnSeq:     turnSeq,
		PublishedAt: publishedAt,
		Phrase:      phrase,
	}
}

// drainDeltas reads every buffered emission off the subscriber.
func drainDeltas(t *testing.T, sub *eventbroker.Subscriber) []apitypes.WorkspaceSSEEvent {
	t.Helper()
	var out []apitypes.WorkspaceSSEEvent
	for {
		select {
		case evt := <-sub.Ch:
			out = append(out, evt)
		default:
			return out
		}
	}
}

// newWatcherHarness wires a handler + broker + fake seam and returns
// the pieces the pins drive. The workspace owner is recorded so
// emissions resolve a subscriber (the no-owner shape is its own pin).
func newWatcherHarness(t *testing.T, withOwner bool) (*ProxyHandler, *presenceWatcher, *eventbroker.UserEventBroker, *eventbroker.Subscriber, *fakePresenceSource) {
	t.Helper()
	broker := eventbroker.NewUserEventBroker()
	sub, err := broker.SubscribeUser("user-w")
	require.NoError(t, err)
	if withOwner {
		broker.RecordWorkspaceOwner("ws-w", "user-w")
	}
	src := &fakePresenceSource{}
	h := &ProxyHandler{userBroker: broker, logger: &testLogger{}}
	h.SetPresenceSource(src)
	h.SetLadderV3(true)
	w := newPresenceWatcher(h, 20*time.Millisecond)
	t.Cleanup(func() { broker.UnsubscribeUser("user-w", sub) })
	return h, w, broker, sub, src
}

func watcherDeltaPayload(t *testing.T, evt apitypes.WorkspaceSSEEvent) map[string]any {
	t.Helper()
	raw, ok := evt.Data.(map[string]any)
	require.True(t, ok, "watcher delta payload shape: map[string]any, got %T", evt.Data)
	return raw
}

// W1 (PS-1, the emission half): a state TRANSITION lands in
// session_presence and the NEXT poll emits the session.status delta —
// phrase-keyed, harness id additive, turn_seq/state_since idempotency
// keys in the payload. The 2s cadence is pinned separately (W5); the
// end-to-end "pill ≤5s typical" is this emission + broker + provider.
func TestPresenceWatcher_TransitionEmitsPhraseKeyedDelta(t *testing.T) {
	_, w, _, sub, src := newWatcherHarness(t, true)

	t0 := time.Now().Add(-time.Minute)
	// The seed pass: the fleet's rows as the watcher first reads them.
	src.setRows(
		watchRow("h-1", "ws-w", "phrase-one", board.PresenceStateIdle, 1, t0),
		watchRow("h-2", "ws-w", "phrase-two", board.PresenceStateMidTurn, 4, t0),
	)
	w.poll(context.Background())
	require.Empty(t, drainDeltas(t, sub), "the seed pass emits nothing")

	// The transition: h-1's turn starts (published one tick later).
	src.setRows(
		watchRow("h-1", "ws-w", "phrase-one", board.PresenceStateMidTurn, 2, t0.Add(2*time.Second)),
		watchRow("h-2", "ws-w", "phrase-two", board.PresenceStateMidTurn, 4, t0.Add(2*time.Second)),
	)
	w.poll(context.Background())

	deltas := drainDeltas(t, sub)
	require.Len(t, deltas, 1, "exactly the transition's delta — the re-published row stays silent")
	evt := deltas[0]
	assert.Equal(t, "session.status", evt.Type)
	assert.Equal(t, "ws-w", evt.WorkspaceID)
	assert.Equal(t, "phrase-one", evt.SessionID, "the wire id is the PHRASE (the frontend join key)")
	assert.Equal(t, "busy", evt.Status)
	data := watcherDeltaPayload(t, evt)
	assert.Equal(t, "h-1", data["internal_session_id"], "the harness id rides additively")
	assert.EqualValues(t, 2, data["turn_seq"], "the idempotency key (turn_seq) rides the payload")
	assert.NotEmpty(t, data["state_since"], "the idempotency key (state_since) rides the payload")
}

// W2 idempotency: a re-published UNCHANGED row is the loop's
// attestation, not a transition — no emission.
func TestPresenceWatcher_RepublishedRowStaysSilent(t *testing.T) {
	_, w, _, sub, src := newWatcherHarness(t, true)

	t0 := time.Now().Add(-time.Minute)
	src.setRows(watchRow("h-1", "ws-w", "phrase-one", board.PresenceStateMidTurn, 2, t0))
	w.poll(context.Background())
	require.Empty(t, drainDeltas(t, sub), "seed")

	// The 60s re-publish: same state, same state_since, same turn_seq,
	// fresher published_at.
	src.setRows(watchRow("h-1", "ws-w", "phrase-one", board.PresenceStateMidTurn, 2, t0.Add(time.Minute)))
	w.poll(context.Background())
	assert.Empty(t, drainDeltas(t, sub), "an attestation re-publish is not a transition")
}

// W3 (the API-restart matrix row, the boot rule at the CONSUMER
// level): a fresh watcher over rows whose transitions happened while
// the API was down re-seeds from rows and emits NOTHING — no unread
// flood, no false idle. The 30s lease recheck owns the convergence.
func TestPresenceWatcher_RestartReseedsSilently(t *testing.T) {
	_, w, _, sub, src := newWatcherHarness(t, true)

	// The turn ended while this replica was down: the rows already say
	// idle. A naive re-seed would emit idle for every session (the
	// unread-marking flood); a delta-shaped one would false-idle
	// nothing but still flood. The seed pass is silent.
	src.setRows(
		watchRow("h-1", "ws-w", "phrase-one", board.PresenceStateIdle, 3, time.Now().Add(-time.Minute)),
		watchRow("h-2", "ws-w", "phrase-two", board.PresenceStateIdle, 7, time.Now().Add(-time.Minute)),
	)
	w.poll(context.Background())
	assert.Empty(t, drainDeltas(t, sub), "restart re-seeds from rows WITHOUT emitting")

	// And it is live for the NEXT transition (a watcher that stayed
	// silent forever would be a dead leg).
	src.setRows(watchRow("h-1", "ws-w", "phrase-one", board.PresenceStateMidTurn, 4, time.Now()))
	w.poll(context.Background())
	deltas := drainDeltas(t, sub)
	require.Len(t, deltas, 1)
	assert.Equal(t, "busy", deltas[0].Status)
}

// W4 (the boot-window matrix row): unknown is a measurement gap, not
// a verdict — a session transitioning INTO unknown (agentd's honest
// re-derivation window) emits nothing. Never a false idle, never a
// busy claim.
func TestPresenceWatcher_UnknownNeverEmits(t *testing.T) {
	_, w, _, sub, src := newWatcherHarness(t, true)

	t0 := time.Now().Add(-time.Minute)
	src.setRows(watchRow("h-1", "ws-w", "phrase-one", board.PresenceStateMidTurn, 2, t0))
	w.poll(context.Background())
	require.Empty(t, drainDeltas(t, sub), "seed")

	src.setRows(watchRow("h-1", "ws-w", "phrase-one", board.PresenceStateUnknown, 2, t0.Add(2*time.Second)))
	w.poll(context.Background())
	assert.Empty(t, drainDeltas(t, sub), "unknown holds — no truth claim either direction")
}

// W5 (PS-1's cadence): the poll is ONE 2s watermark read per replica.
func TestPresenceWatcher_PollCadenceIsTwoSeconds(t *testing.T) {
	assert.Equal(t, 2*time.Second, presenceWatchInterval, "the staleness contract's delta-leg cadence (pills ≤5s typical)")
}

// W6 (the duplicate-safety matrix row, the board_sse fail-open
// precedent): BOTH API replicas run a watcher over the same rows.
// Each emits the same transition; the deltas carry identical
// idempotency keys (turn_seq/state_since) so content-level dedupe is
// possible, and the per-replica broker EventIDs own the ordering at
// the consumer (the #1821 piece-3 watermark discipline).
func TestPresenceWatcher_TwoReplicasDuplicateSafe(t *testing.T) {
	brokerA := eventbroker.NewUserEventBroker()
	brokerB := eventbroker.NewUserEventBroker()
	subA, err := brokerA.SubscribeUser("user-w")
	require.NoError(t, err)
	subB, err := brokerB.SubscribeUser("user-w")
	require.NoError(t, err)
	brokerA.RecordWorkspaceOwner("ws-w", "user-w")
	brokerB.RecordWorkspaceOwner("ws-w", "user-w")
	t.Cleanup(func() {
		brokerA.UnsubscribeUser("user-w", subA)
		brokerB.UnsubscribeUser("user-w", subB)
	})

	src := &fakePresenceSource{} // the same rows, read by both replicas
	t0 := time.Now().Add(-time.Minute)
	src.setRows(watchRow("h-1", "ws-w", "phrase-one", board.PresenceStateMidTurn, 2, t0))
	replicaA := newPresenceWatcher(&ProxyHandler{userBroker: brokerA, logger: &testLogger{}}, 20*time.Millisecond)
	replicaA.h.SetPresenceSource(src)
	replicaA.h.SetLadderV3(true)
	replicaB := newPresenceWatcher(&ProxyHandler{userBroker: brokerB, logger: &testLogger{}}, 20*time.Millisecond)
	replicaB.h.SetPresenceSource(src)
	replicaB.h.SetLadderV3(true)

	replicaA.poll(context.Background())
	replicaB.poll(context.Background())
	require.Empty(t, drainDeltas(t, subA))
	require.Empty(t, drainDeltas(t, subB))

	// The transition lands; both replicas see it on their next poll.
	src.setRows(watchRow("h-1", "ws-w", "phrase-one", board.PresenceStateIdle, 2, t0.Add(2*time.Second)))
	replicaA.poll(context.Background())
	replicaB.poll(context.Background())

	da, db := drainDeltas(t, subA), drainDeltas(t, subB)
	require.Len(t, da, 1)
	require.Len(t, db, 1)
	assert.Equal(t, da[0].Status, db[0].Status)
	assert.Equal(t, da[0].SessionID, db[0].SessionID)
	ka := watcherDeltaPayload(t, da[0])
	kb := watcherDeltaPayload(t, db[0])
	assert.Equal(t, ka["turn_seq"], kb["turn_seq"], "identical idempotency keys across replicas")
	assert.Equal(t, ka["state_since"], kb["state_since"])
}

// W7 (the postgres-down matrix row): a failed poll fails OPEN — no
// emission, no watermark advance (the window is re-read next tick:
// loss never happens, latency accrues) — and the failure is visible
// (the error counter).
func TestPresenceWatcher_StoreFailureFailsOpenAndIsVisible(t *testing.T) {
	_, w, _, sub, src := newWatcherHarness(t, true)

	errsBefore := expvar.Get("presence_watcher_errors_total").String()

	t0 := time.Now().Add(-time.Minute)
	src.setRows(watchRow("h-1", "ws-w", "phrase-one", board.PresenceStateIdle, 1, t0))
	w.poll(context.Background())
	require.Empty(t, drainDeltas(t, sub))

	// postgres goes down; a transition lands in the gap.
	src.mu.Lock()
	src.watchErr = errors.New("postgres down")
	src.mu.Unlock()
	w.poll(context.Background())
	assert.Empty(t, drainDeltas(t, sub), "a failed poll emits nothing")
	_, wmAfterFail := src.calls()
	assert.Equal(t, t0, wmAfterFail, "the failed poll re-requests the SEEDED window — the watermark holds, the outage window is not skipped")

	errsAfter := expvar.Get("presence_watcher_errors_total").String()
	assert.NotEqual(t, errsBefore, errsAfter, "the failed poll is visible (the error counter)")

	// postgres returns: the transition that landed in the outage is
	// delivered on the next poll — loss never happened.
	src.mu.Lock()
	src.watchErr = nil
	src.watchRows = []board.PresenceDeltaRow{watchRow("h-1", "ws-w", "phrase-one", board.PresenceStateMidTurn, 2, t0.Add(2*time.Second))}
	src.mu.Unlock()
	w.poll(context.Background())
	deltas := drainDeltas(t, sub)
	require.Len(t, deltas, 1)
	assert.Equal(t, "busy", deltas[0].Status)
}

// W8 (agentd-down, watcher column): the rows STOP ADVANCING (agentd
// is not publishing) — no new publications, no transitions, no
// emissions. The honest hold: the watcher never fabricates an idle
// from silence (the flight's channel-stale verdict owns the unknown).
func TestPresenceWatcher_SilenceEmitsNothing(t *testing.T) {
	_, w, _, sub, src := newWatcherHarness(t, true)

	t0 := time.Now().Add(-time.Minute)
	src.setRows(watchRow("h-1", "ws-w", "phrase-one", board.PresenceStateMidTurn, 2, t0))
	w.poll(context.Background())
	require.Empty(t, drainDeltas(t, sub))

	// agentd dies: nothing new is published. Repeated polls read the
	// same window (empty diff) and emit nothing.
	for i := 0; i < 3; i++ {
		w.poll(context.Background())
	}
	assert.Empty(t, drainDeltas(t, sub), "agentd down: no emission from silence — the hold, never a fabricated idle")
}

// W9 (the no-subscriber shape): no recorded owner → the transition is
// folded into the diff state but NOT published (no one to serve); a
// LATER transition (with the owner present) flows — the skipped
// window never emits stale.
func TestPresenceWatcher_NoOwnerSkipsThenRecoversWithFreshTransition(t *testing.T) {
	h, w, broker, sub, src := newWatcherHarness(t, false)
	_ = h

	t0 := time.Now().Add(-time.Minute)
	src.setRows(watchRow("h-1", "ws-w", "phrase-one", board.PresenceStateMidTurn, 2, t0))
	w.poll(context.Background())
	assert.Empty(t, drainDeltas(t, sub), "no subscriber: nothing published")

	// The owner connects; a NEW transition publishes.
	broker.RecordWorkspaceOwner("ws-w", "user-w")
	src.setRows(watchRow("h-1", "ws-w", "phrase-one", board.PresenceStateIdle, 2, t0.Add(time.Minute)))
	w.poll(context.Background())
	deltas := drainDeltas(t, sub)
	require.Len(t, deltas, 1)
	assert.Equal(t, "idle", deltas[0].Status, "the fresh transition flows once a subscriber exists")
}

// W10 (the retired-id shape): a row the phrase join cannot resolve AND
// the LRU cannot heal emits NO delta (full session ids never reach the
// wire — the next busy snapshot carries it once registered) — and never
// a mint (the #1817 piece-3 no-mint ruling).
func TestPresenceWatcher_UnresolvedPhraseEmitsNothingNeverMints(t *testing.T) {
	h, w, _, sub, src := newWatcherHarness(t, true)
	idx := newShortIDSeamIndex() // Register would record a mint; the watcher must not call it
	h.sessionIndex = idx

	t0 := time.Now().Add(-time.Minute)
	src.setRows(watchRow("h-unknown", "ws-w", "", board.PresenceStateIdle, 1, t0))
	w.poll(context.Background())
	require.Empty(t, drainDeltas(t, sub))

	src.setRows(watchRow("h-unknown", "ws-w", "", board.PresenceStateMidTurn, 2, t0.Add(2*time.Second)))
	w.poll(context.Background())
	assert.Empty(t, drainDeltas(t, sub), "no phrase: no delta — the harness key never passes through")
	assert.Empty(t, idx.registerCalls(), "the watcher never Registers (mints) index rows")

	// Once the LRU knows the phrase, the next transition flows phrase-keyed.
	idx.minted["h-unknown"] = "phrase-late"
	src.setRows(watchRow("h-unknown", "ws-w", "", board.PresenceStateIdle, 3, t0.Add(4*time.Second)))
	w.poll(context.Background())
	deltas := drainDeltas(t, sub)
	require.Len(t, deltas, 1)
	assert.Equal(t, "phrase-late", deltas[0].SessionID)
	data := watcherDeltaPayload(t, deltas[0])
	assert.NotContains(t, data, "session_id_deprecated")
}

// W11 (the dead settle): a session's dead reap is a terminal settle —
// the idle vocabulary (the turn ended with the session).
func TestPresenceWatcher_DeadSettlesIdle(t *testing.T) {
	_, w, _, sub, src := newWatcherHarness(t, true)

	t0 := time.Now().Add(-time.Minute)
	src.setRows(watchRow("h-1", "ws-w", "phrase-one", board.PresenceStateMidTurn, 2, t0))
	w.poll(context.Background())
	require.Empty(t, drainDeltas(t, sub))

	src.setRows(watchRow("h-1", "ws-w", "phrase-one", board.PresenceStateDead, 2, t0.Add(2*time.Second)))
	w.poll(context.Background())
	deltas := drainDeltas(t, sub)
	require.Len(t, deltas, 1)
	assert.Equal(t, "idle", deltas[0].Status)
}

// W12 (flag-off parity, the watcher half): v3-off never runs the loop
// — RunPresenceWatcher returns immediately (the deltas flow from the
// usagestream gate's bridge exactly as today).
func TestPresenceWatcher_FlagOffRunIsInert(t *testing.T) {
	broker := eventbroker.NewUserEventBroker()
	src := &fakePresenceSource{}
	h := &ProxyHandler{userBroker: broker, logger: &testLogger{}}
	h.SetPresenceSource(src)
	// v3 stays OFF (the zero value — the parity default).

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	h.RunPresenceWatcher(ctx) // returns without polling

	polls, _ := src.calls()
	assert.Zero(t, polls, "v3-off: the watcher never polls — today's delta path verbatim")
}

// W13 (PS-1, the timing half): the poll picks up a transition that
// landed between polls within ONE cadence — the emission follows the
// row by ≤ interval (+ the read itself).
func TestPresenceWatcher_TransitionHeardWithinOneCadence(t *testing.T) {
	h, w, _, sub, src := newWatcherHarness(t, true)
	w.interval = 2 * time.Second

	t0 := time.Now().Add(-time.Minute)
	src.setRows(watchRow("h-1", "ws-w", "phrase-one", board.PresenceStateIdle, 1, t0))
	w.poll(context.Background())
	require.Empty(t, drainDeltas(t, sub))

	// The transition lands the instant after this poll.
	src.setRows(watchRow("h-1", "ws-w", "phrase-one", board.PresenceStateMidTurn, 2, t0.Add(2*time.Second)))
	w.poll(context.Background()) // the NEXT poll — ≤ interval later

	deltas := drainDeltas(t, sub)
	require.Len(t, deltas, 1)
	_ = h
	assert.Equal(t, "busy", deltas[0].Status)
}

// W14: the payload rides JSON-clean (the wire contract the frontend
// ignores-extras on: turn_seq as a JSON number, state_since as an
// RFC3339 string).
func TestPresenceWatcher_PayloadWireShape(t *testing.T) {
	_, w, _, sub, src := newWatcherHarness(t, true)

	t0 := time.Now().UTC().Add(-time.Minute)
	src.setRows(watchRow("h-1", "ws-w", "phrase-one", board.PresenceStateMidTurn, 2, t0))
	w.poll(context.Background())
	require.Empty(t, drainDeltas(t, sub))

	src.setRows(watchRow("h-1", "ws-w", "phrase-one", board.PresenceStateIdle, 2, t0.Add(2*time.Second)))
	w.poll(context.Background())
	deltas := drainDeltas(t, sub)
	require.Len(t, deltas, 1)

	b, err := json.Marshal(deltas[0].Data)
	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(b, &decoded))
	assert.EqualValues(t, 2, decoded["turn_seq"])
	assert.Contains(t, decoded["state_since"], "T", "RFC3339-ish string")
	assert.Equal(t, "h-1", decoded["internal_session_id"])
}

// ===== Review round 1 (PR #2247) =====

// W15 (finding 1, the seed-truncation flood): a fleet PAST the batch
// cap must seed WITHOUT emitting — the store's LIMIT truncates the
// first read, and the tail must drain silently INSIDE the seed pass,
// never arrive on poll 2 as "new sessions" (the unread flood).
// Born red against the pre-fix watcher: poll 1 would markSeeded on the
// full batch, poll 2 would emit every tail row.
func TestPresenceWatcher_SeedTruncationNeverFloods(t *testing.T) {
	_, w, _, sub, src := newWatcherHarness(t, true)
	src.mu.Lock()
	src.batchCap = board.PresenceWatchBatch
	// A fleet past the cap: the cap-sized head plus a tail the first
	// read cannot carry (the flood's exact shape at restart).
	head := make([]board.PresenceDeltaRow, board.PresenceWatchBatch)
	t0 := time.Now().Add(-time.Minute)
	for i := range head {
		head[i] = watchRow(fmt.Sprintf("h-head-%d", i), "ws-w", "phrase-head", board.PresenceStateIdle, 1, t0)
	}
	tail := make([]board.PresenceDeltaRow, 64)
	for i := range tail {
		tail[i] = watchRow(fmt.Sprintf("h-tail-%d", i), "ws-w", "phrase-tail", board.PresenceStateIdle, 1, t0.Add(2*time.Second))
	}
	src.watchRows = append(head, tail...)
	src.mu.Unlock()

	w.poll(context.Background())

	// The seed drained to a short batch and emitted NOTHING (the
	// pre-fix watcher emits the 64-row tail here — the flood).
	assert.Empty(t, drainDeltas(t, sub), "a truncated seed drains silently — no unread flood at scale")
	assert.True(t, w.isSeeded(), "the drain completed the seed")

	// And the watcher is live for the NEXT real transition.
	src.setRows(watchRow("h-tail-0", "ws-w", "phrase-tail", board.PresenceStateMidTurn, 2, t0.Add(time.Minute)))
	w.poll(context.Background())
	deltas := drainDeltas(t, sub)
	require.Len(t, deltas, 1)
	assert.Equal(t, "busy", deltas[0].Status)
}

// W16 (finding 2, the diff map's bound): the dead settle is terminal —
// the entry is PRUNED, so w.last stays bounded by the LIVE fleet, not
// the fleet's history.
func TestPresenceWatcher_DeadSettlePrunesDiffState(t *testing.T) {
	_, w, _, sub, src := newWatcherHarness(t, true)

	t0 := time.Now().Add(-time.Minute)
	src.setRows(
		watchRow("h-live", "ws-w", "phrase-live", board.PresenceStateIdle, 1, t0),
		watchRow("h-doomed", "ws-w", "phrase-doomed", board.PresenceStateMidTurn, 2, t0),
	)
	w.poll(context.Background())
	require.Empty(t, drainDeltas(t, sub))
	require.Equal(t, 2, w.diffSize())

	// The dead settle emits the idle clear AND prunes the entry.
	src.setRows(
		watchRow("h-live", "ws-w", "phrase-live", board.PresenceStateIdle, 1, t0.Add(2*time.Second)),
		watchRow("h-doomed", "ws-w", "phrase-doomed", board.PresenceStateDead, 2, t0.Add(2*time.Second)),
	)
	w.poll(context.Background())
	deltas := drainDeltas(t, sub)
	require.Len(t, deltas, 1)
	assert.Equal(t, "idle", deltas[0].Status)
	assert.Equal(t, "phrase-doomed", deltas[0].SessionID)
	assert.Equal(t, 1, w.diffSize(), "the dead session's diff entry is pruned — the map tracks the LIVE fleet")

	// A re-published dead row after the prune is a first-sight again:
	// it re-emits (the clear is idempotent) and re-prunes — never a
	// silent resurrection, never unbounded growth.
	src.setRows(watchRow("h-doomed", "ws-w", "phrase-doomed", board.PresenceStateDead, 2, t0.Add(time.Minute)))
	w.poll(context.Background())
	deltas = drainDeltas(t, sub)
	assert.Len(t, deltas, 1, "a re-published dead row after the prune re-settles (idempotent clear)")
	assert.Equal(t, 1, w.diffSize())
}

// W17 (finding 3, the run loop): the flag-ON loop itself — ticker →
// poll → ctx cancel — is pinned (the poll-direct pins cover the diff
// logic; this owns the wiring).
func TestPresenceWatcher_RunLoopPolls(t *testing.T) {
	h, _, _, sub, src := newWatcherHarness(t, true)
	w := newPresenceWatcher(h, 5*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	go w.Run(ctx)
	t.Cleanup(cancel)

	require.Eventually(t, func() bool {
		polls, _ := src.calls()
		return polls >= 3
	}, 2*time.Second, 5*time.Millisecond, "the Run loop polls at its cadence (≥3 polls)")

	// The loop is silent while the rows are unchanged (the seed, then
	// the steady state — the drain discipline rides the same path).
	assert.Empty(t, drainDeltas(t, sub))
	cancel()
}
