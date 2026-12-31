// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/outbox"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// #2761: /queue observability — a blocked entry says why and since when
// (blockedSince / turnStartedAt / blockedReason from the pod's watchdog
// rows) and carries its retry accounting against the caps.

func withQueueStatusz(t *testing.T, fn func(*ProxyHandler, context.Context, string) (*agentd.StatuszResponse, error)) {
	t.Helper()
	old := queueStatuszFetch
	queueStatuszFetch = fn
	queueStallCache.mu.Lock()
	queueStallCache.m = map[string]queueStallCacheEntry{}
	queueStallCache.mu.Unlock()
	t.Cleanup(func() {
		queueStatuszFetch = old
		queueStallCache.mu.Lock()
		queueStallCache.m = map[string]queueStallCacheEntry{}
		queueStallCache.mu.Unlock()
	})
}

type queueEntryWire struct {
	ID                   string `json:"id"`
	BlockedByInFlight    bool   `json:"blockedByInFlight"`
	BlockedSince         string `json:"blockedSince"`
	TurnStartedAt        string `json:"turnStartedAt"`
	BlockedReason        string `json:"blockedReason"`
	TransientFails       int    `json:"transientFails"`
	BlockedPasses        int    `json:"blockedPasses"`
	MaxAttempts          int    `json:"maxAttempts"`
	MaxTransientFailures int    `json:"maxTransientFailures"`
	NextAttemptAt        string `json:"nextAttemptAt"`
	DeadLetter           bool   `json:"deadLetter"`
}

func listQueueWire(t *testing.T, env *e2eEnv) []queueEntryWire {
	t.Helper()
	w := env.do(http.MethodGet, "/api/v1/workspaces/ws-1/sessions/ses_1/queue", nil)
	require.Equal(t, http.StatusOK, w.Code)
	var body struct {
		Messages []queueEntryWire `json:"messages"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	return body.Messages
}

func TestListQueue_BlockedEntryCarriesStallFacts(t *testing.T) {
	env := newOutboxTestEnv(t)
	env.router.GET("/api/v1/workspaces/:id/sessions/:sessionId/queue", env.handler.ListQueue)
	started := "2026-12-31T07:22:13Z"
	withQueueStatusz(t, func(*ProxyHandler, context.Context, string) (*agentd.StatuszResponse, error) {
		return &agentd.StatuszResponse{TurnStalls: map[string]agentd.TurnStall{
			"ses_1": {TurnStartedAt: started, LastEventSeconds: 700, Suspect: "event_silence"},
		}}, nil
	})

	w := postPrompt(t, env, `{"clientMessageID":"cm-s","parts":[{"type":"text","text":"stuck behind the turn"}]}`)
	require.Equal(t, http.StatusAccepted, w.Code)
	ob := env.handler.GetOutboxForTest()
	// One pass that ends blocked (the incident's transient deadline).
	require.True(t, ob.DeliverOnce(context.Background(), "ws-1", "ses_1",
		func(context.Context, string, string, outbox.Entry) error {
			return outbox.Transient(errors.New("context deadline exceeded"))
		}))
	// The session's delivery lock is held (the next pass is in flight).
	mr := env.outboxMiniredis()
	require.NoError(t, mr.Set("outboxlock:ws-1:ses_1", "lk_other"))
	mr.SetTTL("outboxlock:ws-1:ses_1", 10*time.Minute)

	msgs := listQueueWire(t, env)
	require.Len(t, msgs, 1)
	m := msgs[0]
	assert.True(t, m.BlockedByInFlight)
	assert.Equal(t, "turn_stalled", m.BlockedReason)
	assert.Equal(t, started, m.TurnStartedAt)
	_, err := time.Parse(time.RFC3339, m.BlockedSince)
	assert.NoError(t, err, "blockedSince is the first delivery attempt")
	assert.Equal(t, 1, m.TransientFails)
	assert.Equal(t, 1, m.BlockedPasses)
	assert.Equal(t, outbox.MaxAttempts, m.MaxAttempts)
	assert.Equal(t, outbox.MaxTransientFailures, m.MaxTransientFailures)
	assert.NotEmpty(t, m.NextAttemptAt, "the backoff gate is visible")
	assert.False(t, m.DeadLetter)
}

func TestListQueue_BlockingReasons(t *testing.T) {
	cases := []struct {
		name   string
		resp   *agentd.StatuszResponse
		err    error
		reason string
	}{
		{"turn running", &agentd.StatuszResponse{TurnStalls: map[string]agentd.TurnStall{"ses_1": {TurnStartedAt: "2026-12-31T07:22:13Z"}}}, nil, "turn_in_flight"},
		{"no in-flight turn on the pod", &agentd.StatuszResponse{TurnStalls: map[string]agentd.TurnStall{"other": {}}}, nil, "delivery_lock"},
		{"pod unreachable", nil, errors.New("no pod"), "turn_in_flight"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newOutboxTestEnv(t)
			env.router.GET("/api/v1/workspaces/:id/sessions/:sessionId/queue", env.handler.ListQueue)
			withQueueStatusz(t, func(*ProxyHandler, context.Context, string) (*agentd.StatuszResponse, error) {
				return tc.resp, tc.err
			})
			require.Equal(t, http.StatusAccepted, postPrompt(t, env, `{"clientMessageID":"cm-r","parts":[{"type":"text","text":"x"}]}`).Code)
			mr := env.outboxMiniredis()
			require.NoError(t, mr.Set("outboxlock:ws-1:ses_1", "lk_other"))
			mr.SetTTL("outboxlock:ws-1:ses_1", 10*time.Minute)
			msgs := listQueueWire(t, env)
			require.Len(t, msgs, 1)
			assert.Equal(t, tc.reason, msgs[0].BlockedReason)
		})
	}
}

func TestListQueue_UnblockedEntryHasNoStallFacts(t *testing.T) {
	env := newOutboxTestEnv(t)
	env.router.GET("/api/v1/workspaces/:id/sessions/:sessionId/queue", env.handler.ListQueue)
	calls := 0
	withQueueStatusz(t, func(*ProxyHandler, context.Context, string) (*agentd.StatuszResponse, error) {
		calls++
		return &agentd.StatuszResponse{}, nil
	})
	require.Equal(t, http.StatusAccepted, postPrompt(t, env, `{"clientMessageID":"cm-u","parts":[{"type":"text","text":"x"}]}`).Code)
	msgs := listQueueWire(t, env)
	require.Len(t, msgs, 1)
	assert.Empty(t, msgs[0].BlockedReason)
	assert.Empty(t, msgs[0].TurnStartedAt)
	assert.Zero(t, calls, "statusz is read only when something is blocked")
}
