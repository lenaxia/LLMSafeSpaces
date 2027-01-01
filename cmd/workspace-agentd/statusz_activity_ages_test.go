// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStatuszHandler_ActivityAgesOverTheRenderedBusySet
// (tsk-atomic-lantern-rushes): statusz activity_ages — the controller
// drain's no-progress clock — covers exactly the sessions statusz renders
// busy after the authority overlay (the busy truth session_metadata reads):
//   - s1 tracker-busy with a work event 10 min ago → ~600s,
//   - s2 tracker-busy with a fresh work event → ~0s,
//   - s3 tracker-busy but authority-idle → absent (a stale busy never
//     holds a restart),
//   - s4 authority-busy, never touched by the stream → -1 (no evidence).
func TestStatuszHandler_ActivityAgesOverTheRenderedBusySet(t *testing.T) {
	client := newBusyTruthTestClient(t, "s1", "s2", "s3", "s4")
	tracker := newSessionStatusTracker()
	for _, id := range []string{"s1", "s2", "s3"} {
		tracker.set(id, "busy")
	}
	tracker.noteWork("s1")
	tracker.noteWork("s2")
	tracker.noteWork("s3")
	tracker.mu.Lock()
	tracker.busySince["s1"] = time.Now().Add(-time.Hour)
	tracker.lastWorkAt["s1"] = time.Now().Add(-10 * time.Minute)
	tracker.lastWorkAt["s3"] = time.Now().Add(-2 * time.Hour)
	tracker.mu.Unlock()

	busyTruth := func() map[string]busyVerdict {
		return map[string]busyVerdict{
			"s1": {Busy: true}, "s2": {Busy: true}, "s3": {Busy: false}, "s4": {Busy: true},
		}
	}
	handler := buildStatuszHandler(client, &providerCache{}, tracker, busyTruth, newMemoryPressureMonitor(),
		time.Now(), "", defaultSysMetrics(), nil, nil, nil, nil, nil, nil)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/statusz", nil))
	require.Equal(t, http.StatusOK, rec.Code)

	var body struct {
		ActivityAges map[string]int `json:"activity_ages"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&body))
	require.NotNil(t, body.ActivityAges, "a busy pod must emit activity_ages")

	assert.InDelta(t, 600, body.ActivityAges["s1"], 2)
	assert.LessOrEqual(t, body.ActivityAges["s2"], 1)
	assert.NotContains(t, body.ActivityAges, "s3", "an authority-unbusied session carries no activity age")
	assert.Equal(t, -1, body.ActivityAges["s4"], "a busy session the stream never touched has no activity evidence")
}

// TestPiSnapshot_ActivityAges: the pi parity leg — busy sessions carry
// the age of their last WORK event or of their turn start, whichever is
// newer (a fresh lifecycle event does not count), busy sessions with
// neither -1, idle sessions nothing; the map is non-nil even when empty (a new
// supervisor stays distinguishable from a pre-field one).
func TestPiSnapshot_ActivityAges(t *testing.T) {
	now := time.Now()
	a := newPiStateAggregator()
	a.sessions["p1"] = &piSessionState{ID: "p1", busy: true, busySince: now.Add(-time.Hour), lastEventAt: now, lastWorkAt: now.Add(-4 * time.Minute)}
	a.sessions["p2"] = &piSessionState{ID: "p2", busy: true, busySince: now.Add(-2 * time.Minute), lastEventAt: now}
	a.sessions["p3"] = &piSessionState{ID: "p3", lastWorkAt: now}
	// p4: a fresh turn (started 30s ago) after a previous turn's work 2h
	// ago — the turn start opens its window, not the stale work.
	a.sessions["p4"] = &piSessionState{ID: "p4", busy: true, busySince: now.Add(-30 * time.Second), lastWorkAt: now.Add(-2 * time.Hour)}
	// p5: busy with no turn-start mark and no work — no evidence.
	a.sessions["p5"] = &piSessionState{ID: "p5", busy: true}

	snap := a.Snapshot(now)
	assert.Equal(t, map[string]int{"p1": 240, "p2": 120, "p4": 30, "p5": -1}, snap.ActivityAges)
	assert.Equal(t, snap.ActivityAges, piStatuszResponse(snap, true, now, nil, nil, nil).ActivityAges)

	empty := newPiStateAggregator().Snapshot(now)
	raw, err := json.Marshal(empty)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"activityAges":{}`)
}

// TestActivityAges_LifecycleChurnIsNotProgress (review finding on #2744):
// a wedged harness that keeps re-emitting lifecycle frames for a dead
// turn — repeated session.status busy/retry, session.updated,
// session.execution.started (the d8bed486 class) — stays LIVE
// (lastEventAt advances) but must not reset the drain's work clock, or
// it would hold the restart to the cap. A part / message / tool frame
// does reset it.
func TestActivityAges_LifecycleChurnIsNotProgress(t *testing.T) {
	tracker := newSessionStatusTracker()
	tracker.processEvent(`{"type":"session.status","properties":{"sessionID":"s1","status":{"type":"busy"}}}`)
	tracker.processEvent(`{"type":"message.part.updated","properties":{"sessionID":"s1","part":{"type":"text","text":"hi"}}}`)
	require.Equal(t, 0, tracker.activityAges([]string{"s1"})["s1"], "a part frame is work")

	// Age the work 10 minutes; then churn lifecycle frames only.
	tracker.mu.Lock()
	tracker.busySince["s1"] = time.Now().Add(-time.Hour)
	tracker.lastWorkAt["s1"] = time.Now().Add(-10 * time.Minute)
	tracker.lastEventAt["s1"] = time.Now().Add(-10 * time.Minute)
	tracker.mu.Unlock()
	for _, frame := range []string{
		`{"type":"session.status","properties":{"sessionID":"s1","status":{"type":"busy"}}}`,
		`{"type":"session.status","properties":{"sessionID":"s1","status":{"type":"retry"}}}`,
		`{"type":"session.updated","properties":{"sessionID":"s1","info":{"id":"s1"}}}`,
		`{"id":"evt_9","type":"session.execution.started","data":{"sessionID":"s1"}}`,
		`{"payload":{"type":"session.status","properties":{"sessionID":"s1","status":{"type":"busy"}}}}`,
		`{"payload":{"type":"session.updated","properties":{"sessionID":"s1"}}}`,
	} {
		tracker.processEvent(frame)
	}
	assert.InDelta(t, 600, tracker.activityAges([]string{"s1"})["s1"], 2,
		"lifecycle churn must not reset the drain's work clock")
	tracker.mu.RLock()
	live := time.Since(tracker.lastEventAt["s1"])
	tracker.mu.RUnlock()
	assert.Less(t, live, time.Minute, "lifecycle frames still prove liveness (#1342 clock unchanged)")

	// A tool frame (2.x) is work again.
	tracker.processEvent(`{"id":"evt_10","type":"session.next.tool.called","data":{"sessionID":"s1"}}`)
	assert.LessOrEqual(t, tracker.activityAges([]string{"s1"})["s1"], 1, "a tool frame is work")

	// A busy session whose only frames were lifecycle: its window opened
	// at the turn start, and re-marking it busy does not reopen it.
	tracker.processEvent(`{"type":"session.status","properties":{"sessionID":"s2","status":{"type":"busy"}}}`)
	tracker.mu.Lock()
	tracker.busySince["s2"] = time.Now().Add(-10 * time.Minute)
	tracker.mu.Unlock()
	tracker.processEvent(`{"type":"session.status","properties":{"sessionID":"s2","status":{"type":"busy"}}}`)
	tracker.processEvent(`{"id":"evt_11","type":"session.execution.started","data":{"sessionID":"s2"}}`)
	assert.InDelta(t, 600, tracker.activityAges([]string{"s2"})["s2"], 2,
		"re-busy churn must not reopen the turn's work window")

	// A session never marked busy and never worked has no evidence.
	assert.Equal(t, -1, tracker.activityAges([]string{"s3"})["s3"])
}

// TestActivityAges_FreshTurnOpensWorkWindow (review finding
// fresh-turn-cut-on-stale-cross-turn-work on #2744): a turn that has
// just begun has done no work yet; its busy transition opens the work
// window, so the PREVIOUS turn's stale work stamp does not make it read
// as silent (the drain would otherwise cut it on the first poll). A turn
// genuinely silent past the window since it began still ages.
func TestActivityAges_FreshTurnOpensWorkWindow(t *testing.T) {
	tracker := newSessionStatusTracker()
	// Previous turn: worked, then ended 2h ago.
	tracker.processEvent(`{"type":"session.status","properties":{"sessionID":"s1","status":{"type":"busy"}}}`)
	tracker.processEvent(`{"type":"message.part.updated","properties":{"sessionID":"s1","part":{"type":"text","text":"hi"}}}`)
	tracker.processEvent(`{"type":"session.status","properties":{"sessionID":"s1","status":{"type":"idle"}}}`)
	tracker.mu.Lock()
	tracker.lastWorkAt["s1"] = time.Now().Add(-2 * time.Hour)
	tracker.mu.Unlock()

	// A new turn begins now (V1 status and the 2.x execution start alike).
	tracker.processEvent(`{"type":"session.status","properties":{"sessionID":"s1","status":{"type":"busy"}}}`)
	tracker.processEvent(`{"id":"evt_1","type":"session.execution.started","data":{"sessionID":"s2"}}`)
	ages := tracker.activityAges([]string{"s1", "s2"})
	assert.LessOrEqual(t, ages["s1"], 1, "a fresh turn is not silent against the previous turn's work")
	assert.LessOrEqual(t, ages["s2"], 1, "a fresh 2.x turn with no prior work opens its window at execution.started")

	// The same turn, silent 10 min since it began → ages from the start.
	tracker.mu.Lock()
	tracker.busySince["s1"] = time.Now().Add(-10 * time.Minute)
	tracker.mu.Unlock()
	assert.InDelta(t, 600, tracker.activityAges([]string{"s1"})["s1"], 2,
		"a turn genuinely silent since it began still ages past the window")

	// Through statusz: the rendered activity age is the fresh one.
	tracker.processEvent(`{"type":"session.status","properties":{"sessionID":"s3","status":{"type":"busy"}}}`)
	tracker.mu.Lock()
	tracker.lastWorkAt["s3"] = time.Now().Add(-2 * time.Hour)
	tracker.mu.Unlock()
	client := newBusyTruthTestClient(t, "s3")
	busyTruth := func() map[string]busyVerdict { return map[string]busyVerdict{"s3": {Busy: true}} }
	handler := buildStatuszHandler(client, &providerCache{}, tracker, busyTruth, newMemoryPressureMonitor(),
		time.Now(), "", defaultSysMetrics(), nil, nil, nil, nil, nil, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/statusz", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		ActivityAges map[string]int `json:"activity_ages"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&body))
	assert.LessOrEqual(t, body.ActivityAges["s3"], 1)
}

// TestActivityAges_WorkArms (review finding usage-message-work-arms-
// untested on #2744): every usage and message frame shape stamps the
// work clock through the real tracker — step usage is progress, and
// message-level progress is work. Sessions are never marked busy, so
// the turn-start fallback cannot mask a missing stamp (-1 = unstamped).
func TestActivityAges_WorkArms(t *testing.T) {
	cases := []struct {
		name  string
		frame string
	}{
		{"flat 2.x step.ended usage", `{"id":"evt_1","type":"session.step.ended","data":{"sessionID":"ses","assistantMessageID":"msg_a","finish":"stop","tokens":{"input":42,"output":3,"reasoning":0,"cache":{"read":10,"write":5}}}}`},
		{"flat 2.x step.failed usage", `{"id":"evt_2","type":"session.step.failed","data":{"sessionID":"ses","tokens":{"input":1,"output":0,"reasoning":0,"cache":{"read":0,"write":0}},"error":{"type":"x","message":"y"}}}`},
		{"flat legacy step.ended usage", `{"type":"session.next.step.ended","properties":{"sessionID":"ses","tokens":{"input":800,"output":400,"reasoning":100,"cache":{"read":200,"write":50}}}}`},
		{"flat step-finish part usage", `{"type":"message.part.updated","properties":{"sessionID":"ses","part":{"type":"step-finish","tokens":{"input":42,"output":1,"reasoning":0,"cache":{"read":10,"write":5}}}}}`},
		{"nested legacy step.ended usage", `{"payload":{"type":"session.next.step.ended","properties":{"sessionID":"ses","tokens":{"input":500,"output":200,"reasoning":50,"cache":{"read":100,"write":25}}}}}`},
		{"nested step-finish part usage", `{"payload":{"type":"message.part.updated","properties":{"sessionID":"ses","part":{"type":"step-finish","tokens":{"input":5,"output":1,"reasoning":0,"cache":{"read":0,"write":0}}}}}}`},
		{"flat completed assistant message", `{"type":"message.updated","properties":{"sessionID":"ses","info":{"role":"assistant","time":{"created":1,"completed":2}}}}`},
		{"flat user message", `{"type":"message.updated","properties":{"sessionID":"ses","info":{"role":"user","time":{"created":1}}}}`},
		{"nested completed assistant message", `{"payload":{"type":"message.updated","properties":{"sessionID":"ses","info":{"role":"assistant","time":{"created":1,"completed":2}}}}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tracker := newSessionStatusTracker()
			require.Equal(t, -1, tracker.activityAges([]string{"ses"})["ses"])
			tracker.processEvent(tc.frame)
			assert.Equal(t, 0, tracker.activityAges([]string{"ses"})["ses"], "the frame must stamp the work clock")
		})
	}

	// The message-level frames also stamp the #1685 message clock.
	tracker := newSessionStatusTracker()
	tracker.processEvent(cases[6].frame)
	tracker.mu.RLock()
	_, stamped := tracker.lastMessageAt["ses"]
	tracker.mu.RUnlock()
	assert.True(t, stamped, "message-level progress stamps the message clock")
}

// TestPiActivity_LifecycleChurnIsNotProgress: the pi leg — agent_start /
// auto_retry churn does not advance the work clock; a tool event does.
func TestPiActivity_LifecycleChurnIsNotProgress(t *testing.T) {
	now := time.Now()
	s := &piSessionState{ID: "p1"}
	for _, typ := range []string{"agent_start", "auto_retry_start", "auto_retry_end", "agent_end"} {
		s.applyEvent(&piRecord{Type: typ}, []byte(`{"type":"`+typ+`"}`), now)
	}
	assert.True(t, s.lastWorkAt.IsZero(), "lifecycle/retry events are not work")
	assert.Equal(t, now, s.lastEventAt)
	s.applyEvent(&piRecord{Type: "tool_execution_start"}, []byte(`{"type":"tool_execution_start"}`), now)
	assert.Equal(t, now, s.lastWorkAt, "a tool event is work")
}
