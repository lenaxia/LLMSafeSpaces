// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_child_exit_idle_test.go — tsk-outland-porcupine-orders: the v0.44.84
// rollout on 9e2704ef. The restart drain read 16 of 35 pi sessions busy
// with 0 live children: a child that ended without a folded agent_settled
// (released, evicted or stopped mid-turn) left its aggregator cell busy
// forever — GenerationStart voids a dead generation's episode only on a
// respawn, and the get_state poll that reconciles busy needs a live child.
// The exit itself now voids the episode (ChildExited), so statusz — the
// surface the controller's drain reads — renders every such session idle.

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPiChildExit_StaleBusyRendersIdle_9e2704ef reproduces the rollout's
// pod: 35 sessions with live children, 16 of them with a turn started
// whose settle never folds, then every child released (0 live). The pi
// statusz the drain consumes must count none busy.
func TestPiChildExit_StaleBusyRendersIdle_9e2704ef(t *testing.T) {
	const total, busy = 35, 16
	f := newReapFixture(t, reapConfig{})
	var turnEnds []string
	f.agg.setTurnEndObserver(func(sessionID string, _, _ time.Time) {
		turnEnds = append(turnEnds, sessionID)
	})

	ids := make([]string, total)
	for i := range ids {
		ids[i] = fmt.Sprintf("exit_idle_%02d", i)
		attachWait(t, f.policy, ids[i])
	}
	for _, id := range ids[:busy] {
		f.agg.ApplyEvent(id, &piRecord{Type: "agent_start"}, []byte(`{"type":"agent_start"}`), time.Now())
	}
	pre := piStatuszResponse(f.sup.HarnessStatus(), true, time.Now(), nil, nil, nil)
	require.Equal(t, busy, pre.SessionsActive, "fixture sanity: the started turns read busy")
	require.Equal(t, total, pre.PiChildren.Live)

	// The children go away with no settle folded (the released /
	// archived / evicted leg — none of them respawns).
	for _, id := range ids {
		f.policy.Release(id)
	}

	resp := piStatuszResponse(f.sup.HarnessStatus(), true, time.Now(), nil, nil, nil)
	require.NotNil(t, resp.PiChildren)
	assert.Equal(t, 0, resp.PiChildren.Live, "every child exited")
	assert.Equal(t, 0, resp.SessionsActive, "no live child: no session is active")
	assert.Zero(t, resp.OldestBusySeconds)
	assert.Empty(t, resp.BusyAges)
	require.Len(t, resp.Sessions, total, "the released sessions keep their (idle) rows")
	for _, s := range resp.Sessions {
		assert.Equal(t, "idle", s.Status, "session %s: the drain reads Status — a dead child's session is idle", s.ID)
	}
	assert.Empty(t, f.agg.busySessions())
	assert.Empty(t, turnEnds, "a child exit is not a harness-attested turn end — no board emission")
}

// TestPiChildExit_KillKeepsAttestedSettle: the kill path's settle stays
// ApplyKilled's — the exit fold leaves the busy episode to it, so the
// killed turn still emits exactly one turn end and renders idle.
func TestPiChildExit_KillKeepsAttestedSettle(t *testing.T) {
	f := newReapFixture(t, reapConfig{})
	var turnEnds []string
	f.agg.setTurnEndObserver(func(sessionID string, _, _ time.Time) {
		turnEnds = append(turnEnds, sessionID)
	})
	const sid = "exit_kill_1"
	attachWait(t, f.policy, sid)
	f.agg.ApplyEvent(sid, &piRecord{Type: "agent_start"}, []byte(`{"type":"agent_start"}`), time.Now())

	require.True(t, f.policy.Kill(sid))

	assert.Equal(t, []string{sid}, turnEnds, "the kill's attested settle emits once")
	snap := f.sup.HarnessStatus()
	assert.Equal(t, 0, snap.SessionsActive)
	assert.Equal(t, 0, snap.ChildrenLive)
}

// TestPiStateAggregator_ChildExitedVoidsEpisode pins the fold directly.
func TestPiStateAggregator_ChildExitedVoidsEpisode(t *testing.T) {
	agg := newPiStateAggregator()
	fired := 0
	agg.setTurnEndObserver(func(string, time.Time, time.Time) { fired++ })
	now := time.Now()
	agg.SetLive("s1", true)
	agg.ApplyEvent("s1", &piRecord{Type: "agent_start"}, nil, now)
	agg.ApplyEvent("s1", &piRecord{Type: "queue_update"}, []byte(`{"type":"queue_update","followUp":["x"]}`), now)
	require.True(t, agg.unreleasableSession("s1"))

	agg.ChildExited("s1", now.Add(time.Minute))

	snap := agg.Snapshot(now.Add(2 * time.Minute))
	require.Len(t, snap.Sessions, 1)
	assert.Equal(t, "idle", snap.Sessions[0].Status)
	assert.Equal(t, 0, snap.SessionsActive)
	assert.Equal(t, 0, agg.liveChildren())
	assert.False(t, agg.unreleasableSession("s1"), "the queue died with the process")
	assert.Zero(t, fired, "silent: not an attested turn end")

	agg.ChildExited("", now) // no session attributed: no phantom cell
	assert.Len(t, agg.Snapshot(now).Sessions, 1)
}
