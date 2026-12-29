// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_presence_gap.go — the presence-gap signal (#2688, the
// 2026-12-29 P0). The watchdog already froze claims and logged
// "channel down — claims frozen" when a workspace stopped beating, but
// nothing turned that into a signal: the only escalation was the 2h
// stale_presence owner question, so a sidecar-mode fleet that never
// started its presence publisher froze every claim silently until the
// board reaped them.
//
// This file is the metric half: per workspace carrying live claims, a
// down gauge (1 exactly while the channel is stale AND live claims > 0)
// beside the last-beat age and the live-claim count. The
// LLMSafeSpacesBoardPresenceChannelDown alert keys on the down gauge.
// It only OBSERVES — the freeze/escalation writes are untouched.

import (
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

const (
	boardPresenceDownMetricName       = "llmsafespaces_board_presence_channel_down"
	boardPresenceBeatAgeMetricName    = "llmsafespaces_board_presence_channel_last_beat_age_seconds"
	boardPresenceLiveClaimsMetricName = "llmsafespaces_board_presence_channel_live_claims"
	boardPresenceGapObserveFailures   = "llmsafespaces_board_presence_gap_observe_failures_total"
)

var (
	boardPresenceDownGauge = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: boardPresenceDownMetricName,
		Help: "1 while a workspace's board presence channel is stale (no beat within the channel-stale bound) AND it carries live claims (in-flight claims are frozen by the watchdog; paused or escalated claims are held); 0 while it beats. Series exist only for workspaces with live claims and a channel row.",
	}, []string{"workspace_id"})
	boardPresenceBeatAgeGauge = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: boardPresenceBeatAgeMetricName,
		Help: "Seconds since the workspace's last board presence beat (workspaces with live claims only).",
	}, []string{"workspace_id"})
	boardPresenceLiveClaimsGauge = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: boardPresenceLiveClaimsMetricName,
		Help: "Live claims (in_progress with a claim token) in the workspace, as seen by the presence watchdog.",
	}, []string{"workspace_id"})
	// boardPresenceGapObserveFailuresCounter is the metric's own
	// blindness detector: a pass that could not read the channels or
	// count the live claims leaves the gauges at their last values (a
	// down=0 could be a stale "ok"), so every such pass ticks here and
	// LLMSafeSpacesBoardPresenceGapBlind pages on a sustained rate.
	boardPresenceGapObserveFailuresCounter = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: boardPresenceGapObserveFailures,
		Help: "Presence watchdog passes whose presence-gap observation failed (stage=channel_read|claim_count); the presence-gap gauges were not refreshed on that pass.",
	}, []string{"stage"})
)

const (
	presenceGapStageChannelRead = "channel_read"
	presenceGapStageClaimCount  = "claim_count"
)

// presenceGapObservation is one workspace's channel row joined with its
// live-claim count for one watchdog pass.
type presenceGapObservation struct {
	workspaceID string
	lastBeat    time.Time
	liveClaims  int
}

// presenceGapState is one tracked workspace's current state.
type presenceGapState struct {
	state       string // board.PresenceStateOK or board.PresenceStateDown
	since       time.Time
	lastBeatAge time.Duration
	liveClaims  int
}

// presenceGapTransition is one edge the tracker observed (logged by the
// watchdog — the entry/exit of the down state is announced once, not
// per tick).
type presenceGapTransition struct {
	workspaceID string
	from, to    string // "" = untracked
	state       presenceGapState
}

// presenceGapTracker is the metric state machine. Per workspace:
//
//	untracked ──(row + live claims)──▶ ok | down
//	ok ──(age > staleAfter)──▶ down     (since = the last beat)
//	down ──(fresh beat)──▶ ok
//	ok|down ──(no live claims, or row gone)──▶ untracked (series deleted)
//
// A stale channel with NO live claims is untracked: nothing is frozen,
// nothing to page about (and the escalation arm never touches it).
type presenceGapTracker struct {
	mu     sync.Mutex
	states map[string]presenceGapState
}

func newPresenceGapTracker() *presenceGapTracker {
	return &presenceGapTracker{states: map[string]presenceGapState{}}
}

// observe folds one pass's observations into the state machine, moves
// the gauges, and returns the state edges. staleAfter is the caller's
// channel-stale bound (the watchdog passes its own cfg value, so the
// metric's verdict and the freeze's can never disagree); <=0 means the
// design default. The observation set is authoritative: a previously
// tracked workspace absent from it is dropped.
func (t *presenceGapTracker) observe(now time.Time, staleAfter time.Duration, obs []presenceGapObservation) []presenceGapTransition {
	if staleAfter <= 0 {
		staleAfter = board.PresenceChannelStaleAfterDef
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	var edges []presenceGapTransition
	seen := make(map[string]bool, len(obs))
	for _, o := range obs {
		if o.workspaceID == "" || o.liveClaims <= 0 {
			continue
		}
		seen[o.workspaceID] = true
		age := now.Sub(o.lastBeat)
		next := presenceGapState{state: board.PresenceStateOK, lastBeatAge: age, liveClaims: o.liveClaims}
		if age > staleAfter {
			next.state = board.PresenceStateDown
			next.since = o.lastBeat
		}
		prev, tracked := t.states[o.workspaceID]
		if !tracked || prev.state != next.state {
			from := ""
			if tracked {
				from = prev.state
			}
			edges = append(edges, presenceGapTransition{workspaceID: o.workspaceID, from: from, to: next.state, state: next})
		}
		t.states[o.workspaceID] = next
		down := 0.0
		if next.state == board.PresenceStateDown {
			down = 1
		}
		boardPresenceDownGauge.WithLabelValues(o.workspaceID).Set(down)
		boardPresenceBeatAgeGauge.WithLabelValues(o.workspaceID).Set(age.Seconds())
		boardPresenceLiveClaimsGauge.WithLabelValues(o.workspaceID).Set(float64(o.liveClaims))
	}
	for ws, prev := range t.states {
		if seen[ws] {
			continue
		}
		delete(t.states, ws)
		boardPresenceDownGauge.DeleteLabelValues(ws)
		boardPresenceBeatAgeGauge.DeleteLabelValues(ws)
		boardPresenceLiveClaimsGauge.DeleteLabelValues(ws)
		edges = append(edges, presenceGapTransition{workspaceID: ws, from: prev.state, to: "", state: prev})
	}
	return edges
}

// snapshot returns a copy of one workspace's tracked state.
func (t *presenceGapTracker) snapshot(workspaceID string) (presenceGapState, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	s, ok := t.states[workspaceID]
	return s, ok
}
