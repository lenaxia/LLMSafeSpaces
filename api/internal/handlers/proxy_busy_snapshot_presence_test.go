// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// proxy_busy_snapshot_presence_test.go — design 0073 lane 4b (issue
// #2151 Option 5, the read leg; phase-1 state audit finding D5): the
// re-sourced busy-snapshot flight's pin suite. BORN RED on pre-lane
// main: the presence source seam, the verdict vocabulary, and the
// v3-gated branch do not exist there — every behavioral pin below
// fails against it (the flight consults statusz unconditionally).
//
// The failure-mode × flight-leg matrix rows (issue #2151 §6):
//   - agentd down    → the channel row is stale: the honest UNKNOWN
//     (ok=false, keep your state) — never rows, never stale-true.
//   - postgres down  → the store read fails: FALLBACK to today's
//     statusz path, VISIBLE (the statusz stub answers; the Warn is
//     logged).
//   - never published→ no channel row (a pre-flip pod): the
//     feature-off shape is honest BY DATA — today's statusz path
//     verbatim.
//   - boot window    → a fresh-but-unknown row (agentd's honest
//     re-derivation window): the row rides as a busy-HOLD — unknown
//     NEVER answers idle at decision time.
//   - flag off       → v3-off runs today's busy path VERBATIM: the
//     statusz compose is consulted (the stub counts the hits) and the
//     Register seam still mints phrases for statusz rows.

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/eventbroker"
	apitypes "github.com/lenaxia/llmsafespaces/api/internal/types"
	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// presenceRowFixture mints one store row.
func presenceRowFixture(session, phrase, state string, publishedAgo time.Duration) board.PresenceRow {
	now := time.Now()
	return board.PresenceRow{
		SessionID:      session,
		WorkspaceID:    "ws-l4b",
		State:          state,
		StateSince:     now.Add(-2 * time.Minute),
		TurnStartedAt:  &now,
		PublishedAt:    now.Add(-publishedAgo),
		Harness:        board.PresenceHarnessOpencode,
		EffectiveState: state,
		Phrase:         phrase,
	}
}

// freshFlightChannel mints a healthy channel row (beaten now).
func freshFlightChannel() board.PresenceChannelState {
	return board.PresenceChannelState{
		WorkspaceID:       "ws-l4b",
		LastBeatAt:        time.Now().Add(-5 * time.Second),
		SessionsPublished: 3,
	}
}

// drainFlightEvents reads every buffered broker event.
func drainFlightEvents(t *testing.T, sub *eventbroker.Subscriber) []apitypes.WorkspaceSSEEvent {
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

// newPresenceFlightHarness wires a struct-literal handler whose ONLY
// authority is the fake presence source (the pure presence shapes —
// no k8s, no statusz: the presence path must not need them).
func newPresenceFlightHarness(t *testing.T) (*ProxyHandler, *fakePresenceSource, *eventbroker.Subscriber) {
	t.Helper()
	ws := "ws-l4b-flight"
	busyFlightsInFlight.Delete(ws)
	t.Cleanup(func() { busyFlightsInFlight.Delete(ws) })

	broker := eventbroker.NewUserEventBroker()
	sub, err := broker.SubscribeUser("user-l4b")
	require.NoError(t, err)
	broker.RecordWorkspaceOwner(ws, "user-l4b")
	t.Cleanup(func() { broker.UnsubscribeUser("user-l4b", sub) })

	src := &fakePresenceSource{}
	h := &ProxyHandler{userBroker: broker, logger: &testLogger{}}
	h.SetPresenceSource(src)
	h.SetLadderV3(true)
	return h, src, sub
}

// flightFrames runs one synchronous flight and returns its events.
func flightFrames(t *testing.T, h *ProxyHandler, sub *eventbroker.Subscriber) []apitypes.WorkspaceSSEEvent {
	t.Helper()
	h.requestSessionStatusSnapshotSync("ws-l4b-flight")
	return drainFlightEvents(t, sub)
}

// flightSnapshotRows decodes the snapshot frame's TYPED payload (the
// broker carries the struct; the JSON shape is pinned by the wire
// tier in proxy_busy_snapshot_test.go).
func flightSnapshotRows(t *testing.T, evts []apitypes.WorkspaceSSEEvent) []busySnapshotRow {
	t.Helper()
	snap := findEvent(evts, "session.status.snapshot")
	require.NotNil(t, snap, "the snapshot frame must emit")
	payload, ok := snap.Data.(busySnapshotPayload)
	require.True(t, ok, "snapshot payload type, got %T", snap.Data)
	return payload.Sessions
}

func flightRowBySession(rows []busySnapshotRow, sid string) *busySnapshotRow {
	for i := range rows {
		if rows[i].SessionID == sid {
			return &rows[i]
		}
	}
	return nil
}

// FP1 (the happy path): a fresh channel serves the presence rows —
// phrase-keyed (the SQL join is the resolution seam), harness id
// additive, the busy vocabulary per the lane-6 ruling (only idle and
// dead declare the turn ended).
func TestPresenceFlight_FreshChannelServesPhraseKeyedRows(t *testing.T) {
	h, src, sub := newPresenceFlightHarness(t)

	src.snap = board.PresenceSnapshot{
		WorkspaceID: "ws-l4b",
		Channel:     freshFlightChannel(),
		Rows: []board.PresenceRow{
			presenceRowFixture("h-busy", "phrase-busy", board.PresenceStateMidTurn, 10*time.Second),
			presenceRowFixture("h-idle", "phrase-idle", board.PresenceStateIdle, 10*time.Second),
			presenceRowFixture("h-ask", "phrase-ask", board.PresenceStateSuspendedAsk, 10*time.Second),
			presenceRowFixture("h-dead", "phrase-dead", board.PresenceStateDead, 10*time.Second),
		},
	}

	evts := flightFrames(t, h, sub)
	require.NotEmpty(t, evts, "the flight must emit")
	rows := flightSnapshotRows(t, evts)

	busy := flightRowBySession(rows, "phrase-busy")
	require.NotNil(t, busy)
	assert.True(t, busy.DerivedBusy, "mid_turn is a live turn")
	assert.Equal(t, "h-busy", busy.InternalSessionID, "the harness id rides additively")

	idle := flightRowBySession(rows, "phrase-idle")
	require.NotNil(t, idle)
	assert.False(t, idle.DerivedBusy)

	ask := flightRowBySession(rows, "phrase-ask")
	require.NotNil(t, ask)
	assert.True(t, ask.DerivedBusy, "suspended_ask suspends a LIVE turn (the ask does not end it)")

	dead := flightRowBySession(rows, "phrase-dead")
	require.NotNil(t, dead)
	assert.False(t, dead.DerivedBusy, "dead is a terminal settle")

	complete := findEvent(evts, "session.status.snapshot_complete")
	require.NotNil(t, complete)
	require.NotNil(t, complete.SnapshotOK)
	assert.True(t, *complete.SnapshotOK, "rows served: ok=true")
}

// FP2 (the agentd-down matrix row): a STALE channel (≥2 missed beats)
// is the honest UNKNOWN — ok=false, "keep your state", NEVER rows:
// the indicator must not stale-true off decaying rows and must not
// false-idle either.
func TestPresenceFlight_StaleChannelIsHonestUnknown(t *testing.T) {
	h, src, sub := newPresenceFlightHarness(t)

	stale := time.Now().Add(-3 * time.Minute) // > the 90s stale bound
	src.snap = board.PresenceSnapshot{
		WorkspaceID: "ws-l4b",
		Channel: board.PresenceChannelState{
			WorkspaceID:      "ws-l4b",
			LastBeatAt:       stale,
			Stale:            true,
			DownEscalationAt: stale.Add(2 * time.Hour),
		},
		Rows: []board.PresenceRow{
			// Rows still claim mid_turn (they have not decayed past the
			// 5m freshness yet — the channel bound fires FIRST): the
			// flight must refuse to serve them either direction.
			presenceRowFixture("h-busy", "phrase-busy", board.PresenceStateMidTurn, 3*time.Minute),
		},
	}

	evts := flightFrames(t, h, sub)
	snap := findEvent(evts, "session.status.snapshot")
	assert.Nil(t, snap, "agentd down: NO rows — never a stale-true, never a false idle")
	complete := findEvent(evts, "session.status.snapshot_complete")
	require.NotNil(t, complete)
	require.NotNil(t, complete.SnapshotOK)
	assert.False(t, *complete.SnapshotOK, "the D10 marker: ok=false, keep your state")
}

// FP3 (the boot-window matrix row): a FRESH channel whose row is
// honestly unknown (agentd's re-derivation window) rides as a
// busy-HOLD — unknown NEVER answers idle at decision time.
func TestPresenceFlight_UnknownRowNeverAnswersIdle(t *testing.T) {
	h, src, sub := newPresenceFlightHarness(t)

	src.snap = board.PresenceSnapshot{
		WorkspaceID: "ws-l4b",
		Channel:     freshFlightChannel(),
		Rows: []board.PresenceRow{
			presenceRowFixture("h-boot", "phrase-boot", board.PresenceStateUnknown, 2*time.Second),
		},
	}

	evts := flightFrames(t, h, sub)
	rows := flightSnapshotRows(t, evts)
	row := flightRowBySession(rows, "phrase-boot")
	require.NotNil(t, row)
	assert.True(t, row.DerivedBusy, "the boot-window hold: the commit's removal path cannot clear on unknown")
	assert.Equal(t, board.PresenceStateUnknown, row.Status, "the honest vocabulary rides the row")
}

// FP4 (the retired-id shape): a row the phrase join cannot resolve is
// OMITTED (full session ids never reach the wire) — NO Register, NO
// mint (the #1817 piece-3 no-mint ruling at the read surface).
func TestPresenceFlight_UnresolvedPhraseOmittedNeverMints(t *testing.T) {
	h, src, sub := newPresenceFlightHarness(t)
	idx := newShortIDSeamIndex()
	h.sessionIndex = idx

	src.snap = board.PresenceSnapshot{
		WorkspaceID: "ws-l4b",
		Channel:     freshFlightChannel(),
		Rows: []board.PresenceRow{
			presenceRowFixture("h-noidx", "", board.PresenceStateMidTurn, 10*time.Second),
		},
	}

	evts := flightFrames(t, h, sub)
	rows := flightSnapshotRows(t, evts)
	assert.Nil(t, flightRowBySession(rows, "h-noidx"), "an unresolved row is omitted — the raw harness id never rides the wire")
	for _, r := range rows {
		assert.NotEqual(t, "h-noidx", r.InternalSessionID)
	}
	assert.Empty(t, idx.registerCalls(), "the presence flight never Registers (mints) index rows")
}

// FP5 (the postgres-down matrix row): a store read failure falls back
// to TODAY's statusz path — visibly (the statusz stub answers, its
// call counted) — the §3.6 no-regression rule.
func TestPresenceFlight_StoreFailureFallsBackToStatusz(t *testing.T) {
	hs := newBusySnapHarness(t, "user-fb", statuszHandlerFixture, nil)
	hs.handler.SetPresenceSource(&fakePresenceSource{
		snapErr: errFakeStoreDown,
	})
	hs.handler.SetLadderV3(true)

	sub, err := hs.broker.SubscribeUser("user-fb")
	require.NoError(t, err)
	t.Cleanup(func() { hs.broker.UnsubscribeUser("user-fb", sub) })

	before := hs.statuszN()
	hs.handler.requestSessionStatusSnapshotSync(hs.ws)
	after := hs.statuszN()
	assert.Greater(t, after, before, "postgres down: the statusz fallback RAN (and was counted — visible)")

	// The fallback's answer is served through the same D9/D10 markers
	// (the sync seam completes before DrainFlightEvents runs).
	evts := drainFlightEvents(t, sub)
	complete := findEvent(evts, "session.status.snapshot_complete")
	require.NotNil(t, complete, "the fallback flight completed")
	require.NotNil(t, complete.SnapshotOK)
	assert.True(t, *complete.SnapshotOK, "the statusz authority answered")
}

// FP6 (the never-published matrix row): NO channel row is the
// feature-off shape — honest BY DATA (a pre-flip pod): today's statusz
// path verbatim, no error, no unknown.
func TestPresenceFlight_NeverPublishedFallsBackToStatusz(t *testing.T) {
	hs := newBusySnapHarness(t, "user-np", statuszHandlerFixture, nil)
	hs.handler.SetPresenceSource(&fakePresenceSource{
		snap: board.PresenceSnapshot{WorkspaceID: hs.ws}, // no rows, no channel row
	})
	hs.handler.SetLadderV3(true)

	before := hs.statuszN()
	hs.handler.requestSessionStatusSnapshotSync(hs.ws)
	assert.Greater(t, hs.statuszN(), before, "never published: the statusz path serves the workspace verbatim")
}

// FP7 (THE flag-off parity pin): v3-off with a fully-wired presence
// source runs today's busy path VERBATIM — the statusz compose is
// consulted, the Register seam still translates (and mints) the
// statusz rows' phrases.
func TestPresenceFlight_FlagOffRunsStatuszVerbatim(t *testing.T) {
	idx := newShortIDSeamIndex()
	hs := newBusySnapHarness(t, "user-par", statuszHandlerFixture, idx)
	// The presence source is wired AND carries rows — the flag alone
	// must keep the flight off it (the parity contract).
	hs.handler.SetPresenceSource(&fakePresenceSource{
		snap: board.PresenceSnapshot{
			WorkspaceID: hs.ws,
			Channel:     freshFlightChannel(),
			Rows: []board.PresenceRow{
				{SessionID: "h-never-served", State: board.PresenceStateMidTurn, PublishedAt: time.Now(), EffectiveState: board.PresenceStateMidTurn},
			},
		},
	})
	// v3 stays OFF (the zero value).

	before := hs.statuszN()
	hs.handler.requestSessionStatusSnapshotSync(hs.ws)
	assert.Greater(t, hs.statuszN(), before, "v3-off: statusz is the authority")

	// And the statusz leg's Register discipline runs verbatim: the
	// stub's harness ids were translated through the seam (the mint
	// path today's flight owns).
	require.NotEmpty(t, idx.registerCalls(), "v3-off: the statusz rows ride the Register seam (mint included) — today's path byte-for-byte")
}

// errFakeStoreDown stands in for a postgres outage at the seam.
var errFakeStoreDown = errors.New("fake store down")

// statuszHandlerFixture answers one healthy statusz body (a busy +
// an idle session — the shape the fallback pins assert serving).
var statuszHandlerFixture = func(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"healthy":true,"sessions":[{"id":"h-stub-busy","status":"busy"},{"id":"h-stub-idle","status":"idle"}]}`))
}
