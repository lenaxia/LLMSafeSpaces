// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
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
	tr := newPresenceGapTracker()
	t0 := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	t.Cleanup(func() { tr.observe(t0, 90*time.Second, nil) })

	// Beating with live claims: tracked ok, down=0.
	edges := tr.observe(t0, 90*time.Second, []presenceGapObservation{{workspaceID: ws, lastBeat: t0.Add(-10 * time.Second), liveClaims: 2}})
	require.Len(t, edges, 1)
	require.Equal(t, "", edges[0].from)
	require.Equal(t, board.PresenceStateOK, edges[0].to)
	down, age, claims := gapSeries(ws)
	require.Equal(t, 0.0, down)
	require.Equal(t, 10.0, age)
	require.Equal(t, 2.0, claims)

	// Still beating: no edge.
	require.Empty(t, tr.observe(t0.Add(30*time.Second), 90*time.Second, []presenceGapObservation{{workspaceID: ws, lastBeat: t0.Add(25 * time.Second), liveClaims: 2}}))

	// The publisher stops (the #2688 shape): last beat frozen at
	// t0+25s. At exactly the bound it is still ok …
	lastBeat := t0.Add(25 * time.Second)
	require.Empty(t, tr.observe(lastBeat.Add(90*time.Second), 90*time.Second, []presenceGapObservation{{workspaceID: ws, lastBeat: lastBeat, liveClaims: 2}}))
	// … past it, down — once, since = the last beat.
	edges = tr.observe(lastBeat.Add(91*time.Second), 90*time.Second, []presenceGapObservation{{workspaceID: ws, lastBeat: lastBeat, liveClaims: 2}})
	require.Len(t, edges, 1)
	require.Equal(t, board.PresenceStateOK, edges[0].from)
	require.Equal(t, board.PresenceStateDown, edges[0].to)
	require.Equal(t, lastBeat, edges[0].state.since)
	down, age, _ = gapSeries(ws)
	require.Equal(t, 1.0, down)
	require.Equal(t, 91.0, age)

	// Staying down: no new edge, the age keeps climbing, since holds.
	require.Empty(t, tr.observe(lastBeat.Add(10*time.Minute), 90*time.Second, []presenceGapObservation{{workspaceID: ws, lastBeat: lastBeat, liveClaims: 3}}))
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
	edges = tr.observe(healed.Add(time.Second), 90*time.Second, []presenceGapObservation{{workspaceID: ws, lastBeat: healed, liveClaims: 3}})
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
	tr := newPresenceGapTracker()
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)

	// A stale channel with no live claims: nothing frozen, untracked,
	// no series exported.
	before := testutil.CollectAndCount(boardPresenceDownGauge)
	require.Empty(t, tr.observe(now, 90*time.Second, []presenceGapObservation{{workspaceID: ws, lastBeat: now.Add(-time.Hour), liveClaims: 0}}))
	_, ok := tr.snapshot(ws)
	require.False(t, ok)
	require.Equal(t, before, testutil.CollectAndCount(boardPresenceDownGauge))
}

func TestPresenceGapTracker_UntrackDeletesSeries(t *testing.T) {
	const wsA, wsB = "ws-gap-untrack-a", "ws-gap-untrack-b"
	tr := newPresenceGapTracker()
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	stale := now.Add(-5 * time.Minute)

	before := testutil.CollectAndCount(boardPresenceDownGauge)
	tr.observe(now, 90*time.Second, []presenceGapObservation{
		{workspaceID: wsA, lastBeat: stale, liveClaims: 1},
		{workspaceID: wsB, lastBeat: stale, liveClaims: 1},
	})
	require.Equal(t, before+2, testutil.CollectAndCount(boardPresenceDownGauge))

	// wsA's claims released (the board reaped or the worker finished):
	// down → untracked, its three series deleted. wsB's row vanished
	// (workspace deleted): the same.
	edges := tr.observe(now.Add(30*time.Second), 90*time.Second, []presenceGapObservation{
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
	edges = tr.observe(now.Add(time.Minute), 90*time.Second, []presenceGapObservation{{workspaceID: wsA, lastBeat: stale, liveClaims: 1}})
	require.Len(t, edges, 1)
	require.Equal(t, "", edges[0].from)
	require.Equal(t, board.PresenceStateDown, edges[0].to)
	tr.observe(now, 90*time.Second, nil)
	require.Equal(t, before, testutil.CollectAndCount(boardPresenceDownGauge))
}

func TestPresenceGapTracker_DefaultStaleBound(t *testing.T) {
	const ws = "ws-gap-default-bound"
	tr := newPresenceGapTracker()
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	t.Cleanup(func() { tr.observe(now, 0, nil) })
	// staleAfter<=0 falls back to the design default (90s).
	tr.observe(now, 0, []presenceGapObservation{{workspaceID: ws, lastBeat: now.Add(-board.PresenceChannelStaleAfterDef), liveClaims: 1}})
	st, _ := tr.snapshot(ws)
	require.Equal(t, board.PresenceStateOK, st.state)
	tr.observe(now, 0, []presenceGapObservation{{workspaceID: ws, lastBeat: now.Add(-board.PresenceChannelStaleAfterDef - time.Second), liveClaims: 1}})
	st, _ = tr.snapshot(ws)
	require.Equal(t, board.PresenceStateDown, st.state)
	require.NotNil(t, newBoardPresenceWatchdog(nil, time.Minute).gap, "the production watchdog carries the tracker")
}

// gapRecordingLogger captures the watchdog's warn/info lines.
type gapRecordingLogger struct{ warns, infos []string }

func (l *gapRecordingLogger) Warn(msg string, _ ...any) { l.warns = append(l.warns, msg) }
func (l *gapRecordingLogger) Info(msg string, _ ...any) { l.infos = append(l.infos, msg) }

// TestObserveGap_CountFailureHoldsGauges — the metric's dependency-failure
// shape (#2688 review): a failing live-claim count leaves the gauges at
// their last values and the tracker unmoved, ticks the observe-failure
// counter (the LLMSafeSpacesBoardPresenceGapBlind input) and logs a warn.
// observeGap never writes (no pool here — any arm write would panic).
func TestObserveGap_CountFailureHoldsGauges(t *testing.T) {
	const ws = "ws-gap-count-failure"
	log := &gapRecordingLogger{}
	w := newBoardPresenceWatchdog(nil, time.Minute)
	w.setLogger(log)
	now := time.Now()
	lastBeat := now.Add(-5 * time.Minute)
	chans := []presenceChannelRow{{workspaceID: ws, lastBeat: lastBeat}}
	t.Cleanup(func() { w.gap.observe(now, 0, nil) })

	// A healthy count first: down with 2 live claims.
	w.countLiveClaims = func(context.Context) (map[string]int, error) { return map[string]int{ws: 2}, nil }
	w.observeGap(context.Background(), chans, now)
	down, age, claims := gapSeries(ws)
	require.Equal(t, 1.0, down)
	require.Equal(t, 2.0, claims)
	require.Len(t, log.warns, 1, "the down edge is announced once")

	failures := boardPresenceGapObserveFailuresCounter.WithLabelValues(presenceGapStageClaimCount)
	before := testutil.ToFloat64(failures)

	// The count fails (e.g. a statement timeout): nothing moves …
	w.countLiveClaims = func(context.Context) (map[string]int, error) { return nil, errors.New("statement timeout") }
	w.observeGap(context.Background(), chans, now.Add(30*time.Second))
	d2, a2, c2 := gapSeries(ws)
	require.Equal(t, down, d2, "gauges hold their last values")
	require.Equal(t, age, a2)
	require.Equal(t, claims, c2)
	st, ok := w.gap.snapshot(ws)
	require.True(t, ok)
	require.Equal(t, board.PresenceStateDown, st.state, "the tracker is not advanced on a blind pass")
	// … but the blindness is counted and logged (never silent).
	require.Equal(t, before+1, testutil.ToFloat64(failures))
	require.Len(t, log.warns, 2)
	require.Contains(t, log.warns[1], "live-claim count failed")

	// Recovery: the next good count refreshes the gauges.
	w.countLiveClaims = func(context.Context) (map[string]int, error) { return map[string]int{ws: 1}, nil }
	w.observeGap(context.Background(), chans, now.Add(time.Minute))
	_, _, c3 := gapSeries(ws)
	require.Equal(t, 1.0, c3)
	require.Equal(t, before+1, testutil.ToFloat64(failures), "a good pass does not tick the failure counter")
}

// TestObserveGap_UsesWatchdogStaleBound — the metric's verdict reads the
// watchdog's own cfg.channelStaleAfter (the freeze's bound), never a
// second copy of the default.
func TestObserveGap_UsesWatchdogStaleBound(t *testing.T) {
	const ws = "ws-gap-cfg-bound"
	w := newBoardPresenceWatchdog(nil, time.Minute)
	w.cfg.channelStaleAfter = 10 * time.Minute
	now := time.Now()
	t.Cleanup(func() { w.gap.observe(now, 0, nil) })
	w.countLiveClaims = func(context.Context) (map[string]int, error) { return map[string]int{ws: 1}, nil }
	// 5m silent: stale under the 90s default, NOT stale under the cfg bound.
	w.observeGap(context.Background(), []presenceChannelRow{{workspaceID: ws, lastBeat: now.Add(-5 * time.Minute)}}, now)
	st, ok := w.gap.snapshot(ws)
	require.True(t, ok)
	require.Equal(t, board.PresenceStateOK, st.state)
}

// TestChannelDownArm_ChannelReadFailureCounted — the channel_read stage
// of the blindness counter (#2688 review r1): a dead DB fails the arm's
// channel read, which ticks {stage="channel_read"}, logs a warn and
// leaves the presence-gap gauges and tracker at their last values.
func TestChannelDownArm_ChannelReadFailureCounted(t *testing.T) {
	const ws = "ws-gap-channel-read-failure"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, "postgres://nobody:nopass@127.0.0.1:1/none?sslmode=disable")
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	log := &gapRecordingLogger{}
	w := newBoardPresenceWatchdog(pool, time.Minute)
	w.setLogger(log)
	now := time.Now()
	t.Cleanup(func() { w.gap.observe(now, 0, nil) })

	// Establish a down state through the seam (no DB needed).
	w.countLiveClaims = func(context.Context) (map[string]int, error) { return map[string]int{ws: 1}, nil }
	w.observeGap(ctx, []presenceChannelRow{{workspaceID: ws, lastBeat: now.Add(-5 * time.Minute)}}, now)
	down, age, claims := gapSeries(ws)
	require.Equal(t, 1.0, down)
	warnsBefore := len(log.warns)

	failures := boardPresenceGapObserveFailuresCounter.WithLabelValues(presenceGapStageChannelRead)
	countFailures := boardPresenceGapObserveFailuresCounter.WithLabelValues(presenceGapStageClaimCount)
	before, countBefore := testutil.ToFloat64(failures), testutil.ToFloat64(countFailures)

	w.channelDownArm(ctx)

	require.Equal(t, before+1, testutil.ToFloat64(failures), "the channel-read failure is counted under its own stage")
	require.Equal(t, countBefore, testutil.ToFloat64(countFailures), "never mislabeled as claim_count")
	require.Len(t, log.warns, warnsBefore+1)
	require.Contains(t, log.warns[warnsBefore], "channel read failed")
	d2, a2, c2 := gapSeries(ws)
	require.Equal(t, down, d2, "gauges hold")
	require.Equal(t, age, a2)
	require.Equal(t, claims, c2)
	st, ok := w.gap.snapshot(ws)
	require.True(t, ok)
	require.Equal(t, board.PresenceStateDown, st.state)
}
