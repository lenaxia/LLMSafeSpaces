// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_backpressure_wake_test.go — the pressure gate's delivery pins.
//
// 2026-12-27 shipped the debounced backpressure_started / _cleared rows
// (one per project) as project-LOCAL, filterable wakes. 2027-01-02
// (cluster thread 149): a 96% disk gate refused every claim mint for ~5h
// and the orchestrator — watching its EPICS — was never told. The wake
// now rides ONE pressure_notice row per (workspace, episode, phase) to
// the workspace's MANAGER LANE: every project AND epic edge in the
// workspace's projects, filter-immune, one wake per subscriber. Story
// edges and other workspaces' edges are not stormed; the per-project
// transition rows are acked unread (never a double wake).

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

func pressureNoticeEvent(id, phase string) board.Event {
	detail := "BOARD PRESSURE GATE DEFERRING on workspace ws-1 since 2027-01-02T08:29:00Z: backpressure: disk 96%. Gated: " +
		board.PressureGated + ". Reopens when: disk below 85% (now 96%). Top space consumers on the workspace volume: /workspace/wt-a 21.0 GiB, /tmp/build 4.0 GiB."
	switch phase {
	case board.PressureNoticeContinuing:
		detail = "BOARD PRESSURE GATE STILL DEFERRING on workspace ws-1 for 30m0s (since 2027-01-02T08:29:00Z): backpressure: disk 96%. Top space consumers on the workspace volume: /workspace/wt-a 21.0 GiB."
	case board.PressureNoticeLifted:
		detail = "BOARD PRESSURE GATE LIFTED on workspace ws-1 after 5h1m0s (deferring since 2027-01-02T08:29:00Z) — claim admission reopened; ready stories are claimed on the next drive."
	}
	payload := `{"workspace_id":"ws-1","phase":"` + phase + `","detail":` + quoteJSON(detail) + `}`
	return board.Event{
		ID: id, ProjectID: "prj-1", ItemKind: "project", ItemID: "prj-1",
		Action:    board.ActionPressureNotice,
		Actor:     []byte(`{"kind":"system","surface":"engine"}`),
		Payload:   []byte(payload),
		CreatedAt: time.Date(2027, 1, 2, 8, 30, 0, 0, time.UTC),
	}
}

func quoteJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// The incident's exact shape: the orchestrator watches only its EPIC
// (with a narrowing filter) — it still receives started, continuing,
// and the lift; the project watcher too; each exactly once.
func TestBoardPressureNotice_ReachesEpicOnlyManager(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("epic", "epc-1", "ses-orch", []string{board.SubEventCompleted}) // done-only epic watch
	h.db.setEpicProject("epc-1", "prj-1")
	h.db.addEdge("project", "prj-1", "ses-proj", nil)
	h.db.addEdge("task", "tsk-1", "ses-story", nil) // a story watch is not the manager lane
	h.db.setTaskProject("tsk-1", "prj-1")
	// Another workspace's manager is not told.
	h.db.scopes["prj-2"] = boardBusScope{owner: "user-1", workspaceID: "ws-2"}
	h.db.addEdge("project", "prj-2", "ses-other", nil)
	h.db.setShort("project", "prj-1", "prj-amber-falcon-glides")

	h.pub(pressureNoticeEvent("pn-start", board.PressureNoticeStarted))
	recs := h.requireRecordsFor(t, "pn-start", 2, "the epic watcher AND the project watcher")
	subs := map[string]bool{}
	for _, r := range recs {
		subs[r.Subscriber] = true
		assert.Equal(t, board.SubEventBackpressureStarted, r.Event)
		assert.Equal(t, "prj-amber-falcon-glides", r.EntityShortID)
		assert.Contains(t, r.Detail, "disk 96%", "the numbers ride the wake")
		assert.Contains(t, r.Detail, "Reopens when: disk below 85%", "the reopen threshold rides the wake")
		assert.Contains(t, r.Detail, "/workspace/wt-a 21.0 GiB", "the top consumers ride the wake")
		assert.Contains(t, r.Detail, "deferred", "what is gated rides the wake")
	}
	assert.True(t, subs["ses-orch"], "filter-immune: a done-only epic watch still hears the gate")
	assert.True(t, subs["ses-proj"])

	h.pub(pressureNoticeEvent("pn-cont-1", board.PressureNoticeContinuing))
	recs = h.requireRecordsFor(t, "pn-cont-1", 2, "the repeat reaches the same lane")
	assert.Equal(t, board.SubEventBackpressureContinuing, recs[0].Event)

	h.pub(pressureNoticeEvent("pn-lift", board.PressureNoticeLifted))
	recs = h.requireRecordsFor(t, "pn-lift", 2, "the lift is announced too")
	assert.Equal(t, board.SubEventBackpressureCleared, recs[0].Event)
	assert.Contains(t, recs[0].Detail, "admission reopened")

	// A redelivery of the same event id mints nothing new.
	h.pub(pressureNoticeEvent("pn-start", board.PressureNoticeStarted))
	h.pass(t)
	require.Eventually(t, func() bool { return h.sender.inboxCount("ses-orch") == 3 }, 3*time.Second, 10*time.Millisecond)
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, 3, h.sender.inboxCount("ses-orch"), "exactly started + continuing + lifted")
	h.sender.mu.Lock()
	inbox := append([]string(nil), h.sender.inbox["ses-orch"]...)
	h.sender.mu.Unlock()
	var sawStarted, sawContinuing, sawCleared bool
	for _, body := range inbox {
		sawStarted = sawStarted || strings.Contains(body, "BOARD WAKE: project prj-amber-falcon-glides backpressure_started (by system).")
		sawContinuing = sawContinuing || strings.Contains(body, "BOARD WAKE: project prj-amber-falcon-glides backpressure_continuing (by system).")
		sawCleared = sawCleared || strings.Contains(body, "BOARD WAKE: project prj-amber-falcon-glides backpressure_cleared (by system).")
	}
	assert.True(t, sawStarted, "%q", inbox)
	assert.True(t, sawContinuing, "%q", inbox)
	assert.True(t, sawCleared, "%q", inbox)
	assert.Zero(t, h.sender.inboxCount("ses-story"), "story edges are not stormed")
	assert.Zero(t, h.sender.inboxCount("ses-other"), "another workspace's manager is not told")
}

// A session holding BOTH a project edge and an epic edge in the
// workspace receives ONE wake per notice.
func TestBoardPressureNotice_OneWakePerSubscriber(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("project", "prj-1", "ses-orch", nil)
	h.db.addEdge("epic", "epc-1", "ses-orch", nil)
	h.db.addEdge("epic", "epc-2", "ses-orch", nil)
	h.db.setEpicProject("epc-1", "prj-1")
	h.db.setEpicProject("epc-2", "prj-1")
	h.pub(pressureNoticeEvent("pn-dedup", board.PressureNoticeStarted))
	recs := h.requireRecordsFor(t, "pn-dedup", 1, "one wake per subscriber")
	assert.Equal(t, "ses-orch", recs[0].Subscriber)
}

// The per-project transition rows stay the audit record — acked unread,
// never a double wake next to the notice.
func TestBoardPressureNotice_TransitionRowsAckedUnread(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("project", "prj-1", "ses-orch", nil)
	for _, action := range []string{board.ActionBackpressureStarted, board.ActionBackpressureCleared} {
		h.pub(board.Event{ID: "bp-" + action, ProjectID: "prj-1", ItemKind: "project", ItemID: "prj-1",
			Action: action, Actor: []byte(`{"kind":"system"}`), Payload: []byte(`{"workspace_id":"ws-1"}`)})
	}
	h.pass(t)
	h.requireRecordCount(t, 0, "the transition rows never wake")
	assert.Equal(t, 0, h.db.consults, "acked unread — zero matcher cost")
}

func TestBoardPressureNotice_NonProjectOrUnknownPhaseAckedUnread(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("project", "prj-1", "ses-orch", nil)
	evt := pressureNoticeEvent("pn-task", board.PressureNoticeStarted)
	evt.ItemKind = "task"
	h.pub(evt)
	h.pub(pressureNoticeEvent("pn-bogus", "bogus"))
	h.pass(t)
	h.requireRecordCount(t, 0, "a non-project or unknown-phase notice never wakes")
	h.db.mu.Lock()
	defer h.db.mu.Unlock()
	assert.Equal(t, 0, h.db.laneConsults)
}

// The admission vocabulary: project AND epic watches may name the
// three wakes (they arrive filter-immune regardless); a story watch
// refuses them loudly.
func TestBoardBackpressureWake_AdmissionVocabulary(t *testing.T) {
	for _, kind := range []string{board.SubEntityProject, board.SubEntityEpic} {
		v := board.SubscriptionEventVocabulary(kind)
		assert.Contains(t, v, board.SubEventBackpressureStarted, kind)
		assert.Contains(t, v, board.SubEventBackpressureContinuing, kind)
		assert.Contains(t, v, board.SubEventBackpressureCleared, kind)
	}
	assert.NotContains(t, board.SubscriptionEventVocabulary(board.SubEntityTask), board.SubEventBackpressureStarted)
	assert.True(t, board.SubscriptionBackpressureEvent(board.SubEventBackpressureContinuing))
	assert.False(t, board.SubscriptionTerminalEvent(board.SubEventBackpressureCleared), "the edge survives the lift")
}
