// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// presence_2151_lane4b_integration_test.go — design 0073 lane 4b
// (issue #2151 Option 5): the store-side SQL pins for the two NEW read
// legs — the re-sourced busy flight's phrase-joined Snapshot and the
// presence watcher's RowsPublishedSince watermark poll. The logic
// halves (verdicts, diff-over-rows, emissions) are pinned hermetically
// in api/internal/handlers; these pins own the SQL truth: the join
// resolves phrases through session_index's live rows ONLY, and the
// watermark read is ordered, phrase-joined, and monotone.

import (
	"context"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// seedLane4bIndexRow plants one session_index row (the phrase join's
// probe side). short_id "" inserts NULL (the pre-backfill shape).
func (s *BoardSuite) seedLane4bIndexRow(ws, sessionID, shortID string) {
	var short any
	if shortID != "" {
		short = shortID
	}
	_, err := s.pool.Exec(context.Background(),
		`INSERT INTO session_index (workspace_id, session_id, created_at, updated_at, short_id)
		 VALUES ($1, $2, now(), now(), $3)
		 ON CONFLICT (workspace_id, session_id) DO UPDATE SET short_id = EXCLUDED.short_id, updated_at = now()`,
		ws, sessionID, short)
	s.Require().NoError(err)
}

// TestPin_2151_SnapshotPhraseJoin — the flight's one-SQL-read shape:
// every row carries the phrase resolved through session_index's LIVE
// row (deleted sessions and never-indexed harness ids resolve to ""
// — the DEGRADE shape the handler flags, never a mint).
func (s *BoardSuite) TestPin_2151_SnapshotPhraseJoin() {
	ws := s.seedWorkspace()
	store := board.NewPresenceStore(s.pool)
	ctx := context.Background()
	now := time.Now().UTC()

	s.seedLane4bIndexRow(ws, "ses_l4b_known", "phrase-known")
	s.seedLane4bIndexRow(ws, "ses_l4b_noidx", "")
	s.seedLane4bIndexRow(ws, "ses_l4b_dead", "phrase-dead")
	_, err := s.pool.Exec(ctx, `UPDATE session_index SET deleted_at = now() WHERE workspace_id=$1 AND session_id='ses_l4b_dead'`, ws)
	s.Require().NoError(err)

	s.Require().NoError(store.UpsertPresence(ctx, ws, []board.PresenceRowIn{
		{SessionID: "ses_l4b_known", State: board.PresenceStateMidTurn, StateSince: now.Add(-time.Minute),
			TurnStartedAt: ptrTime(now.Add(-time.Minute)), TurnSeq: 1, Harness: "opencode"},
		{SessionID: "ses_l4b_noidx", State: board.PresenceStateIdle, StateSince: now, Harness: "opencode"},
		{SessionID: "ses_l4b_dead", State: board.PresenceStateIdle, StateSince: now, Harness: "opencode"},
		{SessionID: "ses_l4b_unindexed", State: board.PresenceStateIdle, StateSince: now, Harness: "opencode"},
	}, board.PresenceChannelIn{AgentdInstance: "agentd-l4b"}))

	snap, err := store.Snapshot(ctx, ws, board.PresenceFreshnessDefault, board.PresenceChannelStaleAfterDef, board.ChannelDownEscalationDefault, now)
	s.Require().NoError(err)

	phrase := map[string]string{}
	for _, r := range snap.Rows {
		phrase[r.SessionID] = r.Phrase
	}
	s.Equal("phrase-known", phrase["ses_l4b_known"], "the live index row's short_id joins onto the presence row")
	s.Equal("", phrase["ses_l4b_noidx"], "a NULL short_id (pre-backfill) resolves to no phrase — the degrade shape")
	s.Equal("", phrase["ses_l4b_dead"], "a DELETED index row resolves to no phrase (a deleted session has no pill)")
	s.Equal("", phrase["ses_l4b_unindexed"], "a presence row the index never knew resolves to no phrase — never a mint")
}

// TestPin_2151_RowsPublishedSinceWatermark — the watcher's poll: the
// read returns only rows whose publication advanced past the
// watermark, phrase-joined, ordered by published_at; the watermark
// advances monotonically with the max published_at seen.
func (s *BoardSuite) TestPin_2151_RowsPublishedSinceWatermark() {
	ws := s.seedWorkspace()
	store := board.NewPresenceStore(s.pool)
	ctx := context.Background()
	now := time.Now().UTC()

	s.seedLane4bIndexRow(ws, "ses_w1", "phrase-w1")
	s.seedLane4bIndexRow(ws, "ses_w2", "phrase-w2")

	s.Require().NoError(store.UpsertPresence(ctx, ws, []board.PresenceRowIn{
		{SessionID: "ses_w1", State: board.PresenceStateMidTurn, StateSince: now.Add(-time.Minute),
			TurnStartedAt: ptrTime(now.Add(-time.Minute)), TurnSeq: 1, Harness: "opencode"},
		{SessionID: "ses_w2", State: board.PresenceStateIdle, StateSince: now, Harness: "opencode"},
	}, board.PresenceChannelIn{AgentdInstance: "agentd-l4b"}))
	// The boot read: everything (the watcher's seed pass).
	seedRows, err := store.RowsPublishedSince(ctx, time.Time{})
	s.Require().NoError(err)
	var seenW1, seenW2 bool
	var watermark time.Time
	for _, r := range seedRows {
		switch r.SessionID {
		case "ses_w1":
			seenW1 = true
			s.Equal("phrase-w1", r.Phrase, "the watermark read joins the phrase")
			s.Equal(board.PresenceStateMidTurn, r.State)
		case "ses_w2":
			seenW2 = true
		default:
			s.Failf("unexpected seed row", "session %q", r.SessionID)
		}
		if r.PublishedAt.After(watermark) {
			watermark = r.PublishedAt
		}
	}
	s.True(seenW1 && seenW2, "the zero watermark reads the whole fleet (the seed pass)")

	// Nothing re-published: the next poll reads NOTHING (an idle poll
	// is one indexed probe, the watcher's steady state).
	quiet, err := store.RowsPublishedSince(ctx, watermark)
	s.Require().NoError(err)
	s.Empty(quiet, "no publication advances: the poll reads nothing")

	// One row transitions (the store stamps a fresh published_at)…
	s.Require().NoError(store.UpsertPresence(ctx, ws, []board.PresenceRowIn{
		{SessionID: "ses_w1", State: board.PresenceStateIdle, StateSince: now.Add(10 * time.Second), TurnSeq: 1, Harness: "opencode"},
	}, board.PresenceChannelIn{AgentdInstance: "agentd-l4b"}))

	// …and exactly that row is served, phrase-joined, ordered.
	delta, err := store.RowsPublishedSince(ctx, watermark)
	s.Require().NoError(err)
	s.Require().Len(delta, 1, "only the re-published row is served")
	s.Equal("ses_w1", delta[0].SessionID)
	s.Equal("phrase-w1", delta[0].Phrase)
	s.Equal(board.PresenceStateIdle, delta[0].State, "the transition's new state rides the row")
	s.Greater(delta[0].PublishedAt, watermark, "the delta's publication advanced past the watermark")
}
