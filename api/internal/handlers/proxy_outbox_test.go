// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// D3 outbox handler tests (design 0050 §D3, #907): accept-then-202,
// clientMessageID dedupe, cap 429, queue listing reads the real outbox,
// and the full worker delivery through the agentd ledger terminus.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/outbox"
)

// newOutboxTestEnv wires a miniredis-backed outbox into an e2e env whose
// stub pod's delivery ledger admits every POST (the production delivery
// seam is the agentd terminus).
func newOutboxTestEnv(t *testing.T) *e2eEnv {
	t.Helper()
	backend := httptest.NewServer(&admittingLedger{})
	t.Cleanup(backend.Close)
	env := newE2EEnv(t, backend)
	mr := miniredis.RunT(t)
	env.handler.SetOutboxForTest(outbox.New(redis.NewClient(&redis.Options{Addr: mr.Addr()})))
	env.miniredis = mr
	return env
}

// outboxMiniredis returns the env's outbox store for direct key
// manipulation (e.g. simulating a held session lock).
func (e *e2eEnv) outboxMiniredis() *miniredis.Miniredis { return e.miniredis }

func postPrompt(t *testing.T, env *e2eEnv, body string) *httptest.ResponseRecorder {
	t.Helper()
	return env.do(http.MethodPost, "/api/v1/workspaces/ws-1/sessions/ses_1/prompt", strings.NewReader(body))
}

func TestOutbox_AcceptReturns202(t *testing.T) {
	env := newOutboxTestEnv(t)

	w := postPrompt(t, env, `{"clientMessageID":"cm-1","parts":[{"type":"text","text":"hello"}]}`)
	require.Equal(t, http.StatusAccepted, w.Code, "accept must 202 immediately, not carry the turn: %s", w.Body.String())
	var body struct {
		MessageID       string `json:"messageID"`
		ClientMessageID string `json:"clientMessageID"`
		Status          string `json:"status"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, "cm-1", body.ClientMessageID)
	assert.Equal(t, "queued", body.Status)
	assert.NotEmpty(t, body.MessageID)
}

func TestOutbox_DedupeReturnsOriginal(t *testing.T) {
	env := newOutboxTestEnv(t)

	w1 := postPrompt(t, env, `{"clientMessageID":"cm-dup","parts":[{"type":"text","text":"hello"}]}`)
	require.Equal(t, http.StatusAccepted, w1.Code)
	var accepted struct {
		MessageID       string `json:"messageID"`
		ClientMessageID string `json:"clientMessageID"`
		Status          string `json:"status"`
	}
	require.NoError(t, json.Unmarshal(w1.Body.Bytes(), &accepted))
	require.Equal(t, "cm-dup", accepted.ClientMessageID)
	require.Equal(t, "queued", accepted.Status)

	// #1304: the 200 duplicate row is the PromptAccepted receipt echoing
	// the ORIGINAL accepted entry — pinned at the handler level so the
	// spec's 200 row can never drift from the wire again.
	w2 := postPrompt(t, env, `{"clientMessageID":"cm-dup","parts":[{"type":"text","text":"hello"}]}`)
	assert.Equal(t, http.StatusOK, w2.Code, "retry with the same clientMessageID is 200-idempotent, not a second accept")
	var duplicate struct {
		MessageID       string `json:"messageID"`
		ClientMessageID string `json:"clientMessageID"`
		Status          string `json:"status"`
	}
	require.NoError(t, json.Unmarshal(w2.Body.Bytes(), &duplicate))
	assert.Equal(t, accepted.MessageID, duplicate.MessageID, "duplicate echoes the ORIGINAL messageID")
	assert.Equal(t, "cm-dup", duplicate.ClientMessageID)
	assert.Equal(t, "duplicate", duplicate.Status)

	entries := listOutbox(t, env)
	require.Len(t, entries, 1, "exactly one entry exists after a duplicate retry")
}

func TestOutbox_CapReturns429(t *testing.T) {
	env := newOutboxTestEnv(t)

	for i := 0; i < outbox.Cap; i++ {
		w := postPrompt(t, env, fmt.Sprintf(`{"clientMessageID":"cm-%d","parts":[{"type":"text","text":"m%d"}]}`, i, i))
		require.Equal(t, http.StatusAccepted, w.Code, "fill %d", i)
	}
	w := postPrompt(t, env, `{"clientMessageID":"cm-over","parts":[{"type":"text","text":"over"}]}`)
	assert.Equal(t, http.StatusTooManyRequests, w.Code, "outbox cap must 429")
}

func TestOutbox_ListQueueReadsOutbox(t *testing.T) {
	env := newOutboxTestEnv(t)
	env.router.GET("/api/v1/workspaces/:id/sessions/:sessionId/queue", env.handler.ListQueue)

	w := postPrompt(t, env, `{"clientMessageID":"cm-q","parts":[{"type":"text","text":"queued message"}]}`)
	require.Equal(t, http.StatusAccepted, w.Code)

	w2 := env.do(http.MethodGet, "/api/v1/workspaces/ws-1/sessions/ses_1/queue", nil)
	require.Equal(t, http.StatusOK, w2.Code)
	assert.Contains(t, w2.Body.String(), "queued message", "queue listing reads the real outbox")
}

// TestOutbox_WorkerDeliversThroughLedger is the D3 end-to-end seam test:
// accept (202) → worker → the agentd ledger Deliver POST → entry leaves
// the outbox, the model selector forwarded on the Deliver payload.
func TestOutbox_WorkerDeliversThroughLedger(t *testing.T) {
	ledger := &admittingLedger{}
	backend := httptest.NewServer(ledger)
	defer backend.Close()

	env := newE2EEnv(t, backend)
	mr := miniredis.RunT(t)
	env.handler.SetOutboxForTest(outbox.New(redis.NewClient(&redis.Options{Addr: mr.Addr()})))

	w := postPrompt(t, env, `{"clientMessageID":"cm-w","model":{"modelID":"glm-5.3","providerID":"thekaocloud"},"parts":[{"type":"text","text":"deliver me"}]}`)
	require.Equal(t, http.StatusAccepted, w.Code)

	// Drive one delivery tick through the real bridge.
	ok := env.handler.DeliverOutboxOnceForTest("ws-1", "ses_1")
	require.True(t, ok, "worker must find the pending entry")

	sent := ledger.deliveries()
	require.Len(t, sent, 1)
	assert.Equal(t, "deliver me", deliveredText(t, sent[0]))
	m, ok := sent[0]["model"].(map[string]any)
	require.True(t, ok, "model selector forwarded on the Deliver payload")
	assert.Equal(t, "glm-5.3", m["id"])
	assert.Equal(t, "thekaocloud", m["provider"])

	entries, err := env.handler.GetOutboxForTest().List(context.Background(), "ws-1", "ses_1")
	require.NoError(t, err)
	assert.Empty(t, entries, "delivered entry leaves the outbox")
}

// TestOutbox_WorkerDisconnectImmunity pins the incident class the outbox
// exists for: the accepting request's context is canceled immediately
// after 202 — the delivery worker's detached context is unaffected and
// the message still delivers.
func TestOutbox_WorkerDisconnectImmunity(t *testing.T) {
	env := newOutboxTestEnv(t)

	// Accept with a context that dies right after the 202.
	ctx, cancel := context.WithCancel(context.Background())
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces/ws-1/sessions/ses_1/prompt",
		strings.NewReader(`{"clientMessageID":"cm-dc","parts":[{"type":"text","text":"survive disconnect"}]}`)).
		WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	env.router.ServeHTTP(w, req)
	require.Equal(t, http.StatusAccepted, w.Code)
	cancel() // client gone — iOS killed the POST

	// The worker delivers on its own context.
	ok := env.handler.DeliverOutboxOnceForTest("ws-1", "ses_1")
	require.True(t, ok, "detached worker must deliver after the accepting context died")
	entries, err := env.handler.GetOutboxForTest().List(context.Background(), "ws-1", "ses_1")
	require.NoError(t, err)
	assert.Empty(t, entries, "message delivered despite client disconnect — the D3 contract")
}

func listOutbox(t *testing.T, env *e2eEnv) []outbox.Entry {
	t.Helper()
	entries, err := env.handler.GetOutboxForTest().List(context.Background(), "ws-1", "ses_1")
	require.NoError(t, err)
	return entries
}

// TestOutbox_RetryEndpoint_Integration exercises the retry flow at the
// HTTP wire level (the review's missing integration case): park an entry
// terminal via real deliveries, then POST /queue/:id/retry → 204, entry
// is pending again with attempts reset, and the next bridge delivery
// completes it. Also covers the 404 for an unknown id (the frontend's
// fallback trigger).
func TestOutbox_RetryEndpoint_Integration(t *testing.T) {
	env := newOutboxTestEnv(t)
	env.router.POST("/api/v1/workspaces/:id/sessions/:sessionId/queue/:messageId/retry", env.handler.RetryQueueMessage)
	env.router.DELETE("/api/v1/workspaces/:id/sessions/:sessionId/queue/:messageId", env.handler.DeleteQueueMessage)
	env.router.GET("/api/v1/workspaces/:id/sessions/:sessionId/queue", env.handler.ListQueue)

	origBackoff, origMax := outbox.RetryBackoff, outbox.MaxBackoff
	outbox.RetryBackoff, outbox.MaxBackoff = time.Millisecond, time.Millisecond
	t.Cleanup(func() { outbox.RetryBackoff, outbox.MaxBackoff = origBackoff, origMax })

	// Accept one entry.
	w := postPrompt(t, env, `{"clientMessageID":"cm-it","parts":[{"type":"text","text":"integration retry"}]}`)
	require.Equal(t, http.StatusAccepted, w.Code)
	var acc struct {
		MessageID string `json:"messageID"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &acc))
	require.NotEmpty(t, acc.MessageID)

	// Park it terminal: MaxAttempts failing deliveries through the real
	// bridge (the stub ledger admits, so fail via a dead session id is
	// not possible — instead drive the service seam with a failing
	// deliverer, which is the same state machine).
	ob := env.handler.GetOutboxForTest()
	for i := 0; i < outbox.MaxAttempts; i++ {
		_ = ob.DeliverOnce(context.Background(), "ws-1", "ses_1",
			func(context.Context, string, string, outbox.Entry) error { return errors.New("down") })
		time.Sleep(2 * time.Millisecond)
	}
	entries, _ := ob.List(context.Background(), "ws-1", "ses_1")
	require.Len(t, entries, 1)
	require.Equal(t, outbox.StatusError, entries[0].Status, "parked terminal after MaxAttempts")

	// ListQueue shows it as error (the UI's retry affordance).
	w2 := env.do(http.MethodGet, "/api/v1/workspaces/ws-1/sessions/ses_1/queue", nil)
	require.Equal(t, http.StatusOK, w2.Code)
	require.Contains(t, w2.Body.String(), `"status":"error"`)
	require.Contains(t, w2.Body.String(), acc.MessageID)

	// POST retry → 204; entry pending, attempts zeroed.
	w3 := env.do(http.MethodPost, "/api/v1/workspaces/ws-1/sessions/ses_1/queue/"+acc.MessageID+"/retry", nil)
	require.Equal(t, http.StatusNoContent, w3.Code)
	entries, _ = ob.List(context.Background(), "ws-1", "ses_1")
	require.Len(t, entries, 1)
	require.Equal(t, outbox.StatusPending, entries[0].Status)
	require.Zero(t, entries[0].Attempts)

	// Unknown id → 404 (the frontend's fallback-to-local-re-enqueue path).
	w4 := env.do(http.MethodPost, "/api/v1/workspaces/ws-1/sessions/ses_1/queue/ob_missing/retry", nil)
	require.Equal(t, http.StatusNotFound, w4.Code)

	// Bridge delivery now completes it (the stub ledger admits).
	ok := env.handler.DeliverOutboxOnceForTest("ws-1", "ses_1")
	require.True(t, ok)
	entries, _ = ob.List(context.Background(), "ws-1", "ses_1")
	assert.Empty(t, entries, "retried entry delivers and leaves the outbox")
}

// TestOutbox_RetryQueueMessage_NoOutbox: the 501 shape when the outbox
// is unwired (dev/test fallback), so the frontend's catch falls through
// to local re-enqueue deterministically.
func TestOutbox_RetryQueueMessage_NoOutbox(t *testing.T) {
	gin.SetMode(gin.TestMode)
	env := newTestEnv(t)
	router := gin.New()
	router.POST("/api/v1/workspaces/:id/sessions/:sessionId/queue/:messageId/retry", env.handler.RetryQueueMessage)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/workspaces/ws-1/sessions/ses_1/queue/ob_x/retry", nil))
	assert.Equal(t, http.StatusNotImplemented, w.Code)
}

// TestOutbox_DismissEndpoint_ContendedIs503Not404 (#1316 r4 finding
// 1, handler level): while a delivery or sweep holds the session lock,
// DELETE /queue/:id reports 503 busy — never a false 404 — and the
// entry survives for the retry.
func TestOutbox_DismissEndpoint_ContendedIs503Not404(t *testing.T) {
	env := newOutboxTestEnv(t)
	env.router.DELETE("/api/v1/workspaces/:id/sessions/:sessionId/queue/:messageId", env.handler.DeleteQueueMessage)
	env.router.GET("/api/v1/workspaces/:id/sessions/:sessionId/queue", env.handler.ListQueue)

	origBackoff, origMax := outbox.RetryBackoff, outbox.MaxBackoff
	outbox.RetryBackoff, outbox.MaxBackoff = time.Millisecond, time.Millisecond
	t.Cleanup(func() { outbox.RetryBackoff, outbox.MaxBackoff = origBackoff, origMax })

	w := postPrompt(t, env, `{"clientMessageID":"cm-busy","parts":[{"type":"text","text":"busy dismiss"}]}`)
	require.Equal(t, http.StatusAccepted, w.Code)

	ob := env.handler.GetOutboxForTest()
	// Park the entry terminal so dismiss is the targeted action.
	for i := 0; i < outbox.MaxAttempts; i++ {
		_ = ob.DeliverOnce(context.Background(), "ws-1", "ses_1",
			func(context.Context, string, string, outbox.Entry) error { return errors.New("down") })
		time.Sleep(2 * time.Millisecond)
	}
	entries, _ := ob.List(context.Background(), "ws-1", "ses_1")
	require.Len(t, entries, 1)
	require.Equal(t, outbox.StatusError, entries[0].Status)

	// Simulate a held session lock (delivery/sweep): Dismiss's bounded
	// retry expires and reports busy — the handler must not claim 404.
	require.NoError(t, env.outboxMiniredis().Set("outboxlock:ws-1:ses_1", "lk_someone_else"))
	w2 := env.do(http.MethodDelete, "/api/v1/workspaces/ws-1/sessions/ses_1/queue/"+entries[0].ID, nil)
	require.Equal(t, http.StatusServiceUnavailable, w2.Code)
	assert.Contains(t, w2.Body.String(), "busy")

	after, _ := ob.List(context.Background(), "ws-1", "ses_1")
	require.Len(t, after, 1, "the dismissal was not silently applied")
}
