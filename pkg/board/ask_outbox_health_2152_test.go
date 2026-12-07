// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// ask_outbox_health_2152_test.go — the ask_outbox health line's pins
// (#2152): the line renders when the source is wired, loud expirations
// read DEGRADED (the outbox's failure direction on the panel a human
// already reads), ages render honestly (null when nothing is pending),
// and an unwired source keeps the line absent (back-compat).

import (
	"context"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

func (s *BoardSuite) TestPin_2152_AskOutboxHealthLine() {
	_, c := s.seedClaimedTask("ask-outbox-health")

	// No source wired: the line is ABSENT (back-compat for every
	// existing health consumer).
	h, err := s.svc.BoardHealth(context.Background(), testUser)
	require.NoError(s.T(), err)
	require.Nil(s.T(), h.AskOutbox, "unwired source ⇒ no ask_outbox line")

	var wsID string
	require.NoError(s.T(), s.pool.QueryRow(context.Background(),
		`SELECT p.target_workspace_id::text FROM tasks t JOIN projects p ON p.id=t.project_id WHERE t.id=$1`,
		c.TaskID).Scan(&wsID))

	svc2 := board.NewService(s.pool, s.cfg, board.WithLivenessSource(&fakeLiveness{}))
	answered := map[string]board.AskOutboxFacts{
		wsID: {
			Pending:     2,
			Oldest:      time.Now().UTC().Add(-30 * time.Minute),
			Expired:     1,
			LoudExpired: 1,
		},
	}
	svc2.SetAskOutboxSource(func(ids []string) map[string]board.AskOutboxFacts {
		out := map[string]board.AskOutboxFacts{}
		for _, id := range ids {
			if f, ok := answered[id]; ok {
				out[id] = f
			}
		}
		return out
	})

	h2, err := svc2.BoardHealthInWorkspace(context.Background(), wsID)
	require.NoError(s.T(), err)
	require.NotNil(s.T(), h2.AskOutbox, "the line renders when the source answers")
	require.Len(s.T(), h2.AskOutbox.Workspaces, 1, "one workspace row per answered workspace")
	w := h2.AskOutbox.Workspaces[0]
	require.Equal(s.T(), wsID, w.WorkspaceID)
	require.Equal(s.T(), 2, w.Pending, "pending count renders")
	require.Equal(s.T(), 1, w.LoudExpired, "the loud expiry count renders")
	require.NotNil(s.T(), w.OldestAgeSeconds, "a pending record renders an age")
	require.GreaterOrEqual(s.T(), *w.OldestAgeSeconds, float64(1790), "the oldest age renders in seconds")
	require.True(s.T(), h2.AskOutbox.Degraded, "a loud expiry ⇒ DEGRADED (never a silent drop)")
	require.Equal(s.T(), 2, h2.AskOutbox.Pending)
	require.Equal(s.T(), 1, h2.AskOutbox.LoudExpired)

	// The honest render (the event_channel line's own convention): no
	// pending records ⇒ null age, never a fabricated zero; nothing
	// loud ⇒ not degraded.
	svc2.SetAskOutboxSource(func(ids []string) map[string]board.AskOutboxFacts {
		return map[string]board.AskOutboxFacts{wsID: {}}
	})
	h3, err := svc2.BoardHealthInWorkspace(context.Background(), wsID)
	require.NoError(s.T(), err)
	require.NotNil(s.T(), h3.AskOutbox)
	require.Nil(s.T(), h3.AskOutbox.Workspaces[0].OldestAgeSeconds, "no pending ⇒ the null age")
	require.False(s.T(), h3.AskOutbox.Degraded, "nothing loud ⇒ not degraded")

	// A source that answers nothing (no records anywhere): the line is
	// absent, never an empty zero-valued row.
	svc2.SetAskOutboxSource(func(ids []string) map[string]board.AskOutboxFacts {
		return nil
	})
	h4, err := svc2.BoardHealthInWorkspace(context.Background(), wsID)
	require.NoError(s.T(), err)
	require.Nil(s.T(), h4.AskOutbox, "no answered facts ⇒ no line")
}
