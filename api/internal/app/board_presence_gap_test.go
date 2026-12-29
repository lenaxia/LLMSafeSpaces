// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// board_presence_gap_test.go — the #2688 presence-gap state machine
// (pure; no DB): ok ⇄ down on the stale bound, untracked when the
// workspace has no live claims or its row is gone, gauges moving in
// lockstep and deleted on untrack.

func gapSeries(ws string) (down, age, claims float64) {
	return testutil.ToFloat64(boardPresenceDownGauge.WithLabelValues(ws)),
		testutil.ToFloat64(boardPresenceBeatAgeGauge.WithLabelValues(ws)),
		testutil.ToFloat64(boardPresenceLiveClaimsGauge.WithLabelValues(ws))
}

func TestPresenceGapTracker_Transitions(t *testing.T) {
	const ws = "ws-gap-transitions"
	tr := newPresenceGapTracker(90 * time.Second)
	t0 := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	t.Cleanup(func() { tr.observe(t0, nil) })

	// Beating with live claims: tracked ok, down=0.
	edges := tr.observe(t0, []presenceGapObservation{{workspaceID: ws, lastBeat: t0.Add(-10 * time.Second), liveClaims: 2}})
	require.Len(t, edges, 1)
	require.Equal(t, "", edges[0].from)
	require.Equal(t, board.PresenceStateOK, edges[0].to)
	down, age, claims := gapSeries(ws)
	require.Equal(t, 0.0, down)
	require.Equal(t, 10.0, age)
	require.Equal(t, 2.0, claims)

	// Still beating: no edge.
	require.Empty(t, tr.observe(t0.Add(30*time.Second), []presenceGapObservation{{workspaceID: ws, lastBeat: t0.Add(25 * time.Second), liveClaims: 2}}))

	// The publisher stops (the #2688 shape): last beat frozen at
	// t0+25s. At exactly the bound it is still ok …
	lastBeat := t0.Add(25 * time.Second)
	require.Empty(t, tr.observe(lastBeat.Add(90*time.Second), []presenceGapObservation{{workspaceID: ws, lastBeat: lastBeat, liveClaims: 2}}))
	// … past it, down — once, since = the last beat.
	edges = tr.observe(lastBeat.Add(91*time.Second), []presenceGapObservation{{workspaceID: ws, lastBeat: lastBeat, liveClaims: 2}})
	require.Len(t, edges, 1)
	require.Equal(t, board.PresenceStateOK, edges[0].from)
	require.Equal(t, board.PresenceStateDown, edges[0].to)
	require.Equal(t, lastBeat, edges[0].state.since)
	down, age, _ = gapSeries(ws)
	require.Equal(t, 1.0, down)
	require.Equal(t, 91.0, age)

	// Staying down: no new edge, the age keeps climbing, since holds.
	require.Empty(t, tr.observe(lastBeat.Add(10*time.Minute), []presenceGapObservation{{workspaceID: ws, lastBeat: lastBeat, liveClaims: 3}}))
	down, age, claims = gapSeries(ws)
	require.Equal(t, 1.0, down)
	require.Equal(t, 600.0, age)
	require.Equal(t, 3.0, claims)
	st, ok := tr.snapshot(ws)
	require.True(t, ok)
	require.Equal(t, board.PresenceStateDown, st.state)
	require.Equal(t, lastBeat, st.since)

	// The publisher comes back: down → ok, gauge clears.
	healed := lastBeat.Add(11 * time.Minute)
	edges = tr.observe(healed.Add(time.Second), []presenceGapObservation{{workspaceID: ws, lastBeat: healed, liveClaims: 3}})
	require.Len(t, edges, 1)
	require.Equal(t, board.PresenceStateDown, edges[0].from)
	require.Equal(t, board.PresenceStateOK, edges[0].to)
	down, _, _ = gapSeries(ws)
	require.Equal(t, 0.0, down)
	st, _ = tr.snapshot(ws)
	require.True(t, st.since.IsZero(), "since is only set while down")
}

func TestPresenceGapTracker_NoLiveClaimsIsNotDown(t *testing.T) {
	const ws = "ws-gap-quiet"
	tr := newPresenceGapTracker(90 * time.Second)
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)

	// A stale channel with no live claims: nothing frozen, untracked,
	// no series exported.
	before := testutil.CollectAndCount(boardPresenceDownGauge)
	require.Empty(t, tr.observe(now, []presenceGapObservation{{workspaceID: ws, lastBeat: now.Add(-time.Hour), liveClaims: 0}}))
	_, ok := tr.snapshot(ws)
	require.False(t, ok)
	require.Equal(t, before, testutil.CollectAndCount(boardPresenceDownGauge))
}

func TestPresenceGapTracker_UntrackDeletesSeries(t *testing.T) {
	const wsA, wsB = "ws-gap-untrack-a", "ws-gap-untrack-b"
	tr := newPresenceGapTracker(90 * time.Second)
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	stale := now.Add(-5 * time.Minute)

	before := testutil.CollectAndCount(boardPresenceDownGauge)
	tr.observe(now, []presenceGapObservation{
		{workspaceID: wsA, lastBeat: stale, liveClaims: 1},
		{workspaceID: wsB, lastBeat: stale, liveClaims: 1},
	})
	require.Equal(t, before+2, testutil.CollectAndCount(boardPresenceDownGauge))

	// wsA's claims released (the board reaped or the worker finished):
	// down → untracked, its three series deleted. wsB's row vanished
	// (workspace deleted): the same.
	edges := tr.observe(now.Add(30*time.Second), []presenceGapObservation{
		{workspaceID: wsA, lastBeat: stale, liveClaims: 0},
	})
	require.Len(t, edges, 2)
	for _, e := range edges {
		require.Equal(t, board.PresenceStateDown, e.from)
		require.Equal(t, "", e.to)
	}
	require.Equal(t, before, testutil.CollectAndCount(boardPresenceDownGauge))
	require.Equal(t, before, testutil.CollectAndCount(boardPresenceBeatAgeGauge))
	require.Equal(t, before, testutil.CollectAndCount(boardPresenceLiveClaimsGauge))

	// Re-entering straight into down (claims re-minted on a still-dead
	// channel) is one untracked → down edge.
	edges = tr.observe(now.Add(time.Minute), []presenceGapObservation{{workspaceID: wsA, lastBeat: stale, liveClaims: 1}})
	require.Len(t, edges, 1)
	require.Equal(t, "", edges[0].from)
	require.Equal(t, board.PresenceStateDown, edges[0].to)
	tr.observe(now, nil)
	require.Equal(t, before, testutil.CollectAndCount(boardPresenceDownGauge))
}

func TestPresenceGapTracker_DefaultStaleBound(t *testing.T) {
	tr := newPresenceGapTracker(0)
	require.Equal(t, board.PresenceChannelStaleAfterDef, tr.staleAfter)
	require.NotNil(t, newBoardPresenceWatchdog(nil, time.Minute).gap, "the production watchdog carries the tracker")
}
