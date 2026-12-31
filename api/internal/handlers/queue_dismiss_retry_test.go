// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// queue_dismiss_retry_test.go — tsk-windy-spectacle-speeds: the queue
// UI's Dismiss and Retry while a delivery is stuck (the #2761 wedge).
//
// The repro this story opened with (main before the fix; message A
// staged and handed to the agent, its delivery stuck; message B pending
// in the outbox):
//
//	GET    queue          B pending blockedByInFlight, A delivering
//	DELETE B              503 "session busy delivering; retry shortly" (after a 2 s lock wait)
//	DELETE A              503 (and nothing ever reached the agent's own queue)
//	POST   B/retry        503 while held; with the lock free a pending
//	                      entry with lastError "transient delivery failure:
//	                      context deadline exceeded" answered
//	                      404 "error entry not found (retry targets error entries only)"
//
// These pins hold the fixed contract.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/outbox"
)

type agentDismissRecorder struct {
	mu      sync.Mutex
	calls   []string
	outcome agentDismissOutcome
	err     error
}

func (r *agentDismissRecorder) fn(_ context.Context, _, _, entryID string) (agentDismissOutcome, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, entryID)
	return r.outcome, r.err
}

func (r *agentDismissRecorder) called() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

func newQueueActionsEnv(t *testing.T) (*e2eEnv, *outbox.Service, *agentDismissRecorder) {
	t.Helper()
	env := newOutboxTestEnv(t)
	env.router.DELETE("/api/v1/workspaces/:id/sessions/:sessionId/queue/:messageId", env.handler.DeleteQueueMessage)
	env.router.POST("/api/v1/workspaces/:id/sessions/:sessionId/queue/:messageId/retry", env.handler.RetryQueueMessage)
	env.router.GET("/api/v1/workspaces/:id/sessions/:sessionId/queue", env.handler.ListQueue)
	env.handler.agentdTerminus.Store(true)
	rec := &agentDismissRecorder{outcome: agentDismissRemoved}
	env.handler.agentDismiss = rec.fn
	return env, env.handler.GetOutboxForTest(), rec
}

// stuckOutboxDelivery stages the first due entry and blocks its
// delivery until the returned release is called.
func stuckOutboxDelivery(t *testing.T, ob *outbox.Service, derr error) (staged string, release func(), done <-chan struct{}) {
	t.Helper()
	ch := make(chan string, 1)
	rel := make(chan struct{})
	fin := make(chan struct{})
	go func() {
		defer close(fin)
		ob.DeliverOnce(context.Background(), "ws-1", "ses_1", func(_ context.Context, _, _ string, e outbox.Entry) error {
			ch <- e.ID
			<-rel
			return derr
		})
	}()
	var once sync.Once
	return <-ch, func() { once.Do(func() { close(rel) }) }, fin
}

func queueIDs(t *testing.T, env *e2eEnv) []string {
	t.Helper()
	w := env.do(http.MethodGet, "/api/v1/workspaces/ws-1/sessions/ses_1/queue", nil)
	require.Equal(t, http.StatusOK, w.Code)
	var list queueListResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	out := []string{}
	for _, m := range list.Messages {
		out = append(out, m.ID)
	}
	return out
}

func TestQueueDismiss_OutboxOnly_204_NoPodLeg(t *testing.T) {
	env, ob, rec := newQueueActionsEnv(t)
	a, err := ob.Accept(context.Background(), "ws-1", "ses_1", "u", "cm-a", "A", nil)
	require.NoError(t, err)

	w := env.do(http.MethodDelete, "/api/v1/workspaces/ws-1/sessions/ses_1/queue/"+a.ID, nil)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	assert.Empty(t, rec.called(), "a never-sent entry needs no pod leg")
	assert.Empty(t, queueIDs(t, env))
}

// The entry being delivered (handed to the agent; its delivery stuck):
// Dismiss answers 204 at once, withdraws the agent's copy, and the
// entry never delivers again.
func TestQueueDismiss_DuringStuckDelivery_Prompt204_NeverDelivers(t *testing.T) {
	env, ob, rec := newQueueActionsEnv(t)
	ctx := context.Background()
	a, _ := ob.Accept(ctx, "ws-1", "ses_1", "u", "cm-a", "A", nil)
	b, _ := ob.Accept(ctx, "ws-1", "ses_1", "u", "cm-b", "B", nil)
	staged, release, done := stuckOutboxDelivery(t, ob, outbox.Transient(context.DeadlineExceeded))
	require.Equal(t, a.ID, staged)

	start := time.Now()
	w := env.do(http.MethodDelete, "/api/v1/workspaces/ws-1/sessions/ses_1/queue/"+a.ID, nil)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	assert.Less(t, time.Since(start), 5*time.Second, "bounded: never waits out the stuck delivery")
	assert.Equal(t, []string{a.ID}, rec.called(), "the agent's copy is withdrawn")
	assert.Equal(t, []string{b.ID}, queueIDs(t, env))

	release()
	<-done
	var sent []string
	for i := 0; i < 3; i++ {
		ob.DeliverOnce(ctx, "ws-1", "ses_1", func(_ context.Context, _, _ string, e outbox.Entry) error {
			sent = append(sent, e.ID)
			return nil
		})
	}
	assert.Equal(t, []string{b.ID}, sent, "the dismissed entry never delivers; B keeps its turn")
}

// An outbox entry waiting behind the stuck delivery: 204 promptly,
// never delivers.
func TestQueueDismiss_BehindStuckDelivery_Prompt204(t *testing.T) {
	env, ob, _ := newQueueActionsEnv(t)
	ctx := context.Background()
	_, _ = ob.Accept(ctx, "ws-1", "ses_1", "u", "cm-a", "A", nil)
	b, _ := ob.Accept(ctx, "ws-1", "ses_1", "u", "cm-b", "B", nil)
	_, release, done := stuckOutboxDelivery(t, ob, nil)

	w := env.do(http.MethodDelete, "/api/v1/workspaces/ws-1/sessions/ses_1/queue/"+b.ID, nil)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	release()
	<-done
	var sent atomic.Int32
	ob.DeliverOnce(ctx, "ws-1", "ses_1", func(context.Context, string, string, outbox.Entry) error {
		sent.Add(1)
		return nil
	})
	assert.Zero(t, sent.Load())
	assert.Empty(t, queueIDs(t, env))
}

func TestQueueDismiss_AgentAlreadyStarted_409(t *testing.T) {
	env, ob, rec := newQueueActionsEnv(t)
	rec.outcome = agentDismissAlreadyDelivered
	ctx := context.Background()
	a, _ := ob.Accept(ctx, "ws-1", "ses_1", "u", "cm-a", "A", nil)
	_, release, done := stuckOutboxDelivery(t, ob, nil)
	defer func() { release(); <-done }()

	w := env.do(http.MethodDelete, "/api/v1/workspaces/ws-1/sessions/ses_1/queue/"+a.ID, nil)
	require.Equal(t, http.StatusConflict, w.Code)
	assert.Contains(t, w.Body.String(), "already_delivered")
}

func TestQueueDismiss_AgentUnreachable_502StopHint(t *testing.T) {
	env, ob, rec := newQueueActionsEnv(t)
	rec.err = errors.New("dial tcp: i/o timeout")
	ctx := context.Background()
	a, _ := ob.Accept(ctx, "ws-1", "ses_1", "u", "cm-a", "A", nil)
	_, release, done := stuckOutboxDelivery(t, ob, nil)
	defer func() { release(); <-done }()

	w := env.do(http.MethodDelete, "/api/v1/workspaces/ws-1/sessions/ses_1/queue/"+a.ID, nil)
	require.Equal(t, http.StatusBadGateway, w.Code)
	assert.Contains(t, w.Body.String(), "agent_unconfirmed")
	assert.Contains(t, w.Body.String(), `"action":"stop"`)
	assert.Empty(t, queueIDs(t, env), "the platform will not send it again")

	// Dismissing again re-runs the pod leg (the outbox no longer knows it).
	rec.err = nil
	w = env.do(http.MethodDelete, "/api/v1/workspaces/ws-1/sessions/ses_1/queue/"+a.ID, nil)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	assert.Len(t, rec.called(), 2)
}

func TestQueueDismiss_Unknown_404(t *testing.T) {
	env, _, rec := newQueueActionsEnv(t)
	rec.outcome = agentDismissNotFound
	w := env.do(http.MethodDelete, "/api/v1/workspaces/ws-1/sessions/ses_1/queue/ob_missing", nil)
	require.Equal(t, http.StatusNotFound, w.Code)
}

// The entries the UI showed as failed (pending, lastError): retry
// re-arms them instead of 404ing.
func TestQueueRetry_PendingWithLastError_204(t *testing.T) {
	env, ob, _ := newQueueActionsEnv(t)
	ctx := context.Background()
	b, _ := ob.Accept(ctx, "ws-1", "ses_1", "u", "cm-b", "B", nil)
	ob.DeliverOnce(ctx, "ws-1", "ses_1", func(context.Context, string, string, outbox.Entry) error {
		return outbox.Transient(context.DeadlineExceeded)
	})
	w := env.do(http.MethodPost, "/api/v1/workspaces/ws-1/sessions/ses_1/queue/"+b.ID+"/retry", nil)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	entries, _ := ob.List(ctx, "ws-1", "ses_1")
	require.Len(t, entries, 1)
	assert.Empty(t, entries[0].LastError)
	assert.Zero(t, entries[0].TransientFails)
}

// Retry behind a stuck delivery: 409 session_stuck with the Stop hint
// once the hold is long; 202 (applies when the lock frees) while young;
// 409 delivering for the entry being delivered.
func TestQueueRetry_BehindStuckDelivery(t *testing.T) {
	env, ob, _ := newQueueActionsEnv(t)
	ctx := context.Background()
	a, _ := ob.Accept(ctx, "ws-1", "ses_1", "u", "cm-a", "A", nil)
	b, _ := ob.Accept(ctx, "ws-1", "ses_1", "u", "cm-b", "B", nil)
	_, release, done := stuckOutboxDelivery(t, ob, nil)
	defer func() { release(); <-done }()

	w := env.do(http.MethodPost, "/api/v1/workspaces/ws-1/sessions/ses_1/queue/"+a.ID+"/retry", nil)
	require.Equal(t, http.StatusConflict, w.Code)
	assert.Contains(t, w.Body.String(), `"code":"delivering"`)

	w = env.do(http.MethodPost, "/api/v1/workspaces/ws-1/sessions/ses_1/queue/"+b.ID+"/retry", nil)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())

	old := outbox.StuckAfter
	outbox.StuckAfter = 0
	t.Cleanup(func() { outbox.StuckAfter = old })
	w = env.do(http.MethodPost, "/api/v1/workspaces/ws-1/sessions/ses_1/queue/"+b.ID+"/retry", nil)
	require.Equal(t, http.StatusConflict, w.Code)
	assert.Contains(t, w.Body.String(), `"code":"session_stuck"`)
	assert.Contains(t, w.Body.String(), "Stop the session first")
}

// The pod leg's wire shape: the dismiss_delivery Act verb, its outcomes
// decoded, and an older agentd's unimplemented mapped to "unsupported".
func TestDismissAtAgent_Wire(t *testing.T) {
	cases := []struct {
		outcome string
		want    agentDismissOutcome
	}{
		{"DISMISS_OUTCOME_REMOVED", agentDismissRemoved},
		{"DISMISS_OUTCOME_NOT_FOUND", agentDismissNotFound},
		{"DISMISS_OUTCOME_ALREADY_DELIVERED", agentDismissAlreadyDelivered},
	}
	for _, tc := range cases {
		env := newSessionsActEnv(t, sessionsActOpts{terminus: true, result: map[string]any{
			"sessionId":       "ses_1",
			"dismissDelivery": map[string]any{"outcome": tc.outcome},
		}})
		got, err := env.handler.dismissAtAgent(context.Background(), "ws-s1", "ses_1", "ob_1")
		require.NoError(t, err)
		assert.Equal(t, tc.want, got, tc.outcome)
		sent := <-env.stub.got
		assert.Equal(t, "ses_1", sent["sessionId"])
		assert.Equal(t, map[string]any{"entryId": "ob_1"}, sent["dismissDelivery"])
	}

	env := newSessionsActEnv(t, sessionsActOpts{terminus: true, fail: "unimplemented"})
	_, err := env.handler.dismissAtAgent(context.Background(), "ws-s1", "ses_1", "ob_1")
	assert.ErrorIs(t, err, errAgentDismissUnsupported)
}
