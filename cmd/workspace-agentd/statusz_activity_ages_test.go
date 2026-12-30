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
//   - s1 tracker-busy with a part event 10 min ago → ~600s,
//   - s2 tracker-busy with a fresh tool event → ~0s,
//   - s3 tracker-busy but authority-idle → absent (a stale busy never
//     holds a restart),
//   - s4 authority-busy, never touched by the stream → -1 (no evidence).
func TestStatuszHandler_ActivityAgesOverTheRenderedBusySet(t *testing.T) {
	client := newBusyTruthTestClient(t, "s1", "s2", "s3", "s4")
	tracker := newSessionStatusTracker()
	for _, id := range []string{"s1", "s2", "s3"} {
		tracker.set(id, "busy")
	}
	tracker.noteActivity("s1")
	tracker.noteActivity("s2")
	tracker.noteActivity("s3")
	tracker.mu.Lock()
	tracker.lastEventAt["s1"] = time.Now().Add(-10 * time.Minute)
	tracker.lastEventAt["s3"] = time.Now().Add(-2 * time.Hour)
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
// the age of their last event, never-evented busy sessions -1, idle
// sessions nothing; the map is non-nil even when empty (a new
// supervisor stays distinguishable from a pre-field one).
func TestPiSnapshot_ActivityAges(t *testing.T) {
	now := time.Now()
	a := newPiStateAggregator()
	a.sessions["p1"] = &piSessionState{ID: "p1", busy: true, busySince: now.Add(-time.Hour), lastEventAt: now.Add(-4 * time.Minute)}
	a.sessions["p2"] = &piSessionState{ID: "p2", busy: true, busySince: now}
	a.sessions["p3"] = &piSessionState{ID: "p3", lastEventAt: now}

	snap := a.Snapshot(now)
	assert.Equal(t, map[string]int{"p1": 240, "p2": -1}, snap.ActivityAges)
	assert.Equal(t, snap.ActivityAges, piStatuszResponse(snap, true, now, nil, nil, nil).ActivityAges)

	empty := newPiStateAggregator().Snapshot(now)
	raw, err := json.Marshal(empty)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"activityAges":{}`)
}
