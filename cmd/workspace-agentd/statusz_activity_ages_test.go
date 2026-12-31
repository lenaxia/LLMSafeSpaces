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
// the age of their last WORK event (a fresh lifecycle event does not
// count), busy sessions with no work -1, idle
// sessions nothing; the map is non-nil even when empty (a new
// supervisor stays distinguishable from a pre-field one).
func TestPiSnapshot_ActivityAges(t *testing.T) {
	now := time.Now()
	a := newPiStateAggregator()
	a.sessions["p1"] = &piSessionState{ID: "p1", busy: true, busySince: now.Add(-time.Hour), lastEventAt: now, lastWorkAt: now.Add(-4 * time.Minute)}
	a.sessions["p2"] = &piSessionState{ID: "p2", busy: true, busySince: now, lastEventAt: now}
	a.sessions["p3"] = &piSessionState{ID: "p3", lastWorkAt: now}

	snap := a.Snapshot(now)
	assert.Equal(t, map[string]int{"p1": 240, "p2": -1}, snap.ActivityAges)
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

	// A busy session whose only frames were lifecycle has no work evidence.
	tracker.processEvent(`{"type":"session.status","properties":{"sessionID":"s2","status":{"type":"busy"}}}`)
	assert.Equal(t, -1, tracker.activityAges([]string{"s2"})["s2"])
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
