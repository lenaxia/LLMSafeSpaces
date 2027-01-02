// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_backpressure_wake_test.go — the 2026-12-27 backpressure
// delivery pins: the engine's debounced backpressure_started /
// backpressure_cleared rows (item_kind project) reach the PROJECT's
// subscribe_board watchers as wakes carrying the numbers, stay LOCAL
// (no epic/story storm), honor the events filter (an advisory, not an
// exception), and a non-project row is acked unread.

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

func backpressureEvent(id, action string) board.Event {
	detail := "backpressure started on workspace ws-1 (since 2026-12-27T07:30:00Z): backpressure: cpu 100%, memory 99%; memory guard: available 187.8 MiB below the spawn-admission floor 2.4 GiB (limit 16.0 GiB) — " + board.PressureGated
	if action == board.ActionBackpressureCleared {
		detail = "backpressure cleared on workspace ws-1 after 42m0s (since 2026-12-27T07:30:00Z) — claim admission reopened; lease aging resumed"
	}
	payload := `{"workspace_id":"ws-1","detail":` + quoteJSON(detail) + `}`
	return board.Event{
		ID: id, ProjectID: "prj-1", ItemKind: "project", ItemID: "prj-1",
		Action:    action,
		Actor:     []byte(`{"kind":"system","surface":"engine"}`),
		Payload:   []byte(payload),
		CreatedAt: time.Date(2026, 12, 27, 7, 31, 0, 0, time.UTC),
	}
}

func quoteJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestBoardBackpressureWake_StartedAndClearedReachProjectWatchers(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("project", "prj-1", "ses-orch", nil)
	h.db.addEdge("epic", "epc-1", "ses-epic", nil)
	h.db.epicProject["epc-1"] = "prj-1"
	h.db.shorts["project:prj-1"] = "prj-amber-falcon-glides"

	h.pub(backpressureEvent("bp-start-1", board.ActionBackpressureStarted))
	recs := h.requireRecordsFor(t, "bp-start-1", 1, "the project watcher gets exactly one started wake")
	rec := recs[0]
	assert.Equal(t, board.SubEventBackpressureStarted, rec.Event)
	assert.Equal(t, "ses-orch", rec.Subscriber, "local to the project's own watchers — the epic watcher is not stormed")
	assert.Equal(t, "project", rec.EntityKind)
	assert.Equal(t, "prj-amber-falcon-glides", rec.EntityShortID)
	assert.Contains(t, rec.Detail, "cpu 100%, memory 99%", "the numbers ride the wake")
	assert.Contains(t, rec.Detail, "deferred", "what is gated rides the wake")

	h.pub(backpressureEvent("bp-clear-1", board.ActionBackpressureCleared))
	recs = h.requireRecordsFor(t, "bp-clear-1", 1, "the clear is announced too")
	assert.Equal(t, board.SubEventBackpressureCleared, recs[0].Event)
	assert.Contains(t, recs[0].Detail, "admission reopened")

	// Delivered: the subscriber's body names the event.
	h.pass(t)
	require.Eventually(t, func() bool { return h.sender.inboxCount("ses-orch") == 2 }, 3*time.Second, 10*time.Millisecond)
	h.sender.mu.Lock()
	inbox := append([]string(nil), h.sender.inbox["ses-orch"]...)
	h.sender.mu.Unlock()
	// Delivery order across two wakes is not part of the contract (the
	// pass may deliver either first) — assert each is present.
	var sawStarted, sawCleared bool
	for _, body := range inbox {
		sawStarted = sawStarted || strings.Contains(body, "BOARD WAKE: project prj-amber-falcon-glides backpressure_started (by system).")
		sawCleared = sawCleared || strings.Contains(body, "BOARD WAKE: project prj-amber-falcon-glides backpressure_cleared (by system).")
	}
	assert.True(t, sawStarted, "the started wake body names the event: %q", inbox)
	assert.True(t, sawCleared, "the cleared wake body names the event: %q", inbox)
	assert.Zero(t, h.sender.inboxCount("ses-epic"))
}

// An advisory, not an exception: a done-only project watch narrows it
// away; a watch naming it receives it.
func TestBoardBackpressureWake_FilterApplies(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("project", "prj-1", "ses-done-only", []string{board.SubEventCompleted})
	h.db.addEdge("project", "prj-1", "ses-bp", []string{board.SubEventBackpressureStarted})

	h.pub(backpressureEvent("bp-start-2", board.ActionBackpressureStarted))
	recs := h.requireRecordsFor(t, "bp-start-2", 1, "only the watch that names it")
	assert.Equal(t, "ses-bp", recs[0].Subscriber)

	h.pub(backpressureEvent("bp-clear-2", board.ActionBackpressureCleared))
	h.pass(t)
	time.Sleep(50 * time.Millisecond)
	assert.Empty(t, h.recordsFor(t, "bp-clear-2"), "neither edge named backpressure_cleared")
}

func TestBoardBackpressureWake_NonProjectAckedUnread(t *testing.T) {
	h := newMatcherHarness(t)
	evt := backpressureEvent("bp-task", board.ActionBackpressureStarted)
	evt.ItemKind = "task"
	evt.ItemID = "task-1"
	h.pub(evt)
	h.pass(t)
	h.requireRecordCount(t, 0, "a non-project backpressure row never wakes")
	assert.Equal(t, 0, h.db.consults, "acked unread — zero matcher cost")
}

// The admission vocabulary: project watches may name both events; a
// story or epic watch refuses them loudly (they never reach those
// edges).
func TestBoardBackpressureWake_AdmissionVocabulary(t *testing.T) {
	proj := board.SubscriptionEventVocabulary(board.SubEntityProject)
	assert.Contains(t, proj, board.SubEventBackpressureStarted)
	assert.Contains(t, proj, board.SubEventBackpressureCleared)
	assert.NotContains(t, board.SubscriptionEventVocabulary(board.SubEntityTask), board.SubEventBackpressureStarted)
	assert.NotContains(t, board.SubscriptionEventVocabulary(board.SubEntityEpic), board.SubEventBackpressureStarted)
	assert.False(t, board.SubscriptionExceptionEvent(board.SubEventBackpressureStarted), "advisory, not an exception")
	assert.False(t, board.SubscriptionTerminalEvent(board.SubEventBackpressureCleared), "the edge survives the clear")
}
