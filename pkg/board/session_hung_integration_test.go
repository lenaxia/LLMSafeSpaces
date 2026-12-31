// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// session_hung_integration_test.go — the D6 hang's manager-facing wake
// source (2026-12-14 incident), BoardSuite pins (CI; PG suites skip
// locally). The notify-only sweep logged SEVEN escalations across 2.5h
// and nothing woke the orchestrator; these pins own the STORE leg's SQL
// behaviors: the claimed-row resolution (workspace-scoped, live claims
// only), the audit event's identity/metrics/story payload, the window-
// bucketed deterministic event id (one wake per cooldown window,
// cross-replica dedup), the no-candidate no-op, and the wire refusals.

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

func (s *BoardSuite) sessionHungPayload(taskID string) map[string]any {
	var blob []byte
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT payload FROM board_events WHERE item_id=$1 AND action=$2 ORDER BY created_at DESC LIMIT 1`,
		taskID, board.ActionSessionHung).Scan(&blob))
	var p map[string]any
	s.Require().NoError(json.Unmarshal(blob, &p))
	return p
}

// TestSessionHung_RecordsEventWithIdentityMetricsAndStory: the wake's
// entire acceptance shape rides ONE committed board event — the session
// identity, the hang metrics, the rendered detail line, and the claim's
// story (task_id + short_id) — with the task row itself UNTOUCHED (the
// policy stays notify-only: no park, no stage move, no claim release).
func (s *BoardSuite) TestSessionHung_RecordsEventWithIdentityMetricsAndStory() {
	ws, c := s.seedClaimedTask("d6-wake")
	store := board.NewSessionHungStore(s.pool)
	before := s.rawTask(c.TaskID)

	out, err := store.RecordSessionHung(context.Background(), ws, board.SessionHungIn{
		SessionID:           s.rawAssignee(c.TaskID),
		OldestBusySeconds:   7354,
		LastProgressSeconds: 7388,
	})
	s.Require().NoError(err)
	s.Require().True(out.Acted, "a live claimed row is acted on")
	s.Equal(c.TaskID, out.TaskID)
	s.Equal(c.Task.ShortID, out.ShortID, "the claim's story rides the outcome")

	// The notify-only policy is preserved bit-for-bit: the sweep still
	// owns the hang; the wake surface mints no state change.
	row := s.rawTask(c.TaskID)
	s.Equal(before.Stage, row.Stage, "no stage move — the wake is advisory")
	s.False(row.PendingInput, "no park — D6 stays notify-only")
	s.NotNil(row.ClaimToken, "the claim is untouched")
	s.Equal(before.Attempts, row.Attempts, "no attempt burn")

	evt := s.sessionHungPayload(c.TaskID)
	s.Equal(s.rawAssignee(c.TaskID), evt["session_id"], "the session identity rides the payload")
	s.EqualValues(7354, evt["oldest_busy_seconds"], "the busy-age metric rides the payload")
	s.EqualValues(7388, evt["last_progress_seconds"], "the message-silence metric rides the payload")
	s.Equal("notify_only", evt["policy"])
	s.Equal(c.Task.ShortID, evt["short_id"], "the claim's story rides the payload")
	s.Contains(evt["detail"], s.rawAssignee(c.TaskID), "the rendered detail carries the session identity")
	s.Contains(evt["detail"], "7354", "the rendered detail carries the hang metric")
}

// TestSessionHung_DeterministicEventIDPerWindow: the event id is
// deterministic per (task, claim, window bucket) — a re-record inside
// the same window is a dedup no-op (one row, one wake; the cross-replica
// concurrent-sweep posture), and the id is the subscriber's redelivery
// key end to end.
func (s *BoardSuite) TestSessionHung_DeterministicEventIDPerWindow() {
	ws, c := s.seedClaimedTask("d6-wake-dedup")
	store := board.NewSessionHungStore(s.pool)

	var mu sync.Mutex
	var published []board.Event
	store.SetEventPublisher(func(e board.Event) {
		mu.Lock()
		published = append(published, e)
		mu.Unlock()
	})

	out, err := store.RecordSessionHung(context.Background(), ws, board.SessionHungIn{
		SessionID: s.rawAssignee(c.TaskID), OldestBusySeconds: 7200, LastProgressSeconds: 7300,
	})
	s.Require().NoError(err)
	s.True(out.Acted)
	var firstID string
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT id FROM board_events WHERE item_id=$1 AND action=$2`, c.TaskID, board.ActionSessionHung).Scan(&firstID))
	s.Require().True(len(firstID) > 0)

	// The same window re-records: no second row, no second publish, and
	// the outcome reports the PUBLISH truth — Acted=false (nothing landed
	// on any subscriber; the handler must not log "wake published" for a
	// dedup re-record — the cross-replica path is real, the per-replica
	// sweep cooldowns are in-memory while the window bucket is shared).
	out2, err := store.RecordSessionHung(context.Background(), ws, board.SessionHungIn{
		SessionID: s.rawAssignee(c.TaskID), OldestBusySeconds: 7400, LastProgressSeconds: 7500,
	})
	s.Require().NoError(err)
	s.False(out2.Acted, "the dedup re-record publishes nothing — the outcome must not claim a wake that never landed")
	s.Equal(c.TaskID, out2.TaskID, "the session identity still resolved")
	mu.Lock()
	got := append([]board.Event(nil), published...)
	mu.Unlock()
	s.Len(got, 1, "the dedup no-op publishes nothing — one wake per window")

	var n int
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM board_events WHERE item_id=$1 AND action=$2`, c.TaskID, board.ActionSessionHung).Scan(&n))
	s.Equal(1, n, "exactly one event row per (task, claim, window)")
}

// TestSessionHung_PublishesCommittedEvent: the committed view rides the
// installed publisher chain (the matcher and the SSE plane see ONE
// canonical shape — the same publishCommitted discipline every board
// event follows); nil publisher = ledger only, no fan-out, no panic.
func (s *BoardSuite) TestSessionHung_PublishesCommittedEvent() {
	ws, c := s.seedClaimedTask("d6-wake-publish")
	store := board.NewSessionHungStore(s.pool)
	var mu sync.Mutex
	var published []board.Event
	store.SetEventPublisher(func(e board.Event) {
		mu.Lock()
		published = append(published, e)
		mu.Unlock()
	})

	out, err := store.RecordSessionHung(context.Background(), ws, board.SessionHungIn{
		SessionID: s.rawAssignee(c.TaskID), OldestBusySeconds: 7354, LastProgressSeconds: 7388,
	})
	s.Require().NoError(err)
	s.Require().True(out.Acted)

	mu.Lock()
	got := append([]board.Event(nil), published...)
	mu.Unlock()
	s.Require().Len(got, 1)
	evt := got[0]
	s.Equal(board.ActionSessionHung, evt.Action)
	s.Equal("task", evt.ItemKind, "the wake rides the story surface — the matcher's task fan-out applies")
	s.Equal(c.TaskID, evt.ItemID)
	s.NotEmpty(evt.ID, "the event id is the subscriber's dedup key")

	// Nil publisher (bare store): the ledger row lands, nothing fans out.
	ws2, c2 := s.seedClaimedTask("d6-wake-nil-publisher")
	store2 := board.NewSessionHungStore(s.pool)
	out2, err := store2.RecordSessionHung(context.Background(), ws2, board.SessionHungIn{
		SessionID: s.rawAssignee(c2.TaskID), OldestBusySeconds: 7354, LastProgressSeconds: 7388,
	})
	s.Require().NoError(err)
	s.True(out2.Acted)
	var n int
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM board_events WHERE item_id=$1 AND action=$2`, c2.TaskID, board.ActionSessionHung).Scan(&n))
	s.Equal(1, n)
}

// TestSessionHung_NoClaimedRow_NoOp: a hung session holding no live
// claim (user-chat session, parked row, event-wait row) is a no-op —
// nothing to ride, no event, no publish.
func (s *BoardSuite) TestSessionHung_NoClaimedRow_NoOp() {
	ws, _ := s.seedClaimedTask("d6-wake-noclaim")
	store := board.NewSessionHungStore(s.pool)

	out, err := store.RecordSessionHung(context.Background(), ws, board.SessionHungIn{
		SessionID: "ses-nobody", OldestBusySeconds: 7354, LastProgressSeconds: 7388,
	})
	s.Require().NoError(err)
	s.False(out.Acted, "no claimable row is a no-op")
	s.Empty(out.TaskID)

	var n int
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM board_events WHERE action=$1`, board.ActionSessionHung).Scan(&n))
	s.Equal(0, n, "no event without a claim")
}

// TestSessionHung_WireRefusals: a report without a session identity is
// refused loudly at the writer (the wire-vocabulary posture).
func (s *BoardSuite) TestSessionHung_WireRefusals() {
	store := board.NewSessionHungStore(s.pool)

	_, err := store.RecordSessionHung(context.Background(), "ws-anywhere", board.SessionHungIn{})
	s.Require().Error(err, "empty session id refuses")

	_, err = store.RecordSessionHung(context.Background(), "", board.SessionHungIn{SessionID: "ses-x"})
	s.Require().Error(err, "empty workspace refuses")

	// An unknown workspace (a VALID uuid that seeds nothing — the
	// resolution is uuid-cast) / unknown session: the resolution finds
	// nothing — the no-op posture, never an error (the sweep must not
	// log failures for workspaces whose board was archived mid-sweep).
	_, err = store.RecordSessionHung(context.Background(), "00000000-0000-0000-0000-000000000000", board.SessionHungIn{SessionID: "ses-x"})
	s.Require().NoError(err)

	var n int
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM board_events WHERE action=$1`, board.ActionSessionHung).Scan(&n))
	s.Equal(0, n)

	// Unwired store refuses honestly.
	var nilStore *board.SessionHungStore
	_, err = nilStore.RecordSessionHung(context.Background(), "ws", board.SessionHungIn{SessionID: "ses-x"})
	s.Require().Error(err, "nil store refuses (the panic-free inert posture)")
}

// TestSessionHung_EventWindowMatchesCooldown: the store's window bucket
// mirrors the proxy sweep's re-alert cooldown — one wake per window, a
// persistent hang re-waking its subscribers each window (parity with
// the workspace.alert's re-fire cadence). Pinned as a range (the knob
// stays a var for tests).
func (s *BoardSuite) TestSessionHung_EventWindowMatchesCooldown() {
	s.GreaterOrEqual(board.SessionHungEventWindow(), 20*time.Minute, "the window must be cooldown-shaped (the D6 knob's 30m)")
}
