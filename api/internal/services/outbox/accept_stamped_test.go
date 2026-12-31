// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package outbox

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/session/agentmessage"
)

// TestAcceptStamped_EnvelopeCarriesOutboxIDAndQueuedAt
// (tsk-outland-yoke-covers): a production accept stores the text behind
// a user-origin envelope naming the entry's own id and acceptance time —
// what the worker forwards verbatim and what the transcript shows.
func TestAcceptStamped_EnvelopeCarriesOutboxIDAndQueuedAt(t *testing.T) {
	s, _ := newTestService(t)
	ctx := context.Background()
	e, err := s.AcceptStamped(ctx, "ws", "ses", "u-1", "cmid-1", "status", nil, agentmessage.Envelope{
		Origin: agentmessage.OriginUser, Component: "api.prompt_async", Client: "Firefox/140.0",
	})
	require.NoError(t, err)
	env, found, rest := agentmessage.ParseEnvelope(e.Text)
	require.True(t, found)
	assert.Equal(t, agentmessage.OriginUser, env.Origin)
	assert.Equal(t, e.ID, env.OutboxID)
	assert.Equal(t, "Firefox/140.0", env.Client)
	assert.True(t, e.AcceptedAt.Truncate(1e6).Equal(env.QueuedAtTime()), "queuedAt is the accept time")
	assert.Equal(t, "status", rest)

	// The persisted entry is the stamped one (List reads the stored bytes).
	entries, err := s.List(ctx, "ws", "ses")
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, e.Text, entries[0].Text)

	// A missing origin refuses before anything is persisted.
	_, err = s.AcceptStamped(ctx, "ws", "ses", "u-1", "cmid-2", "x", nil, agentmessage.Envelope{Component: "c"})
	require.ErrorIs(t, err, agentmessage.ErrNoOrigin)
	entries, err = s.List(ctx, "ws", "ses")
	require.NoError(t, err)
	assert.Len(t, entries, 1)
}
