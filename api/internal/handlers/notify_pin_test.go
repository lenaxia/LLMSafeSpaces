// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/asknotify"
	"github.com/lenaxia/llmsafespaces/api/internal/services/wsstate"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// notify_pin_test.go — #2152's born-red pins at the handler seam: the
// mint (created + observable, deduped), the resolution clear (the
// #2155 dependency: resolved asks never re-notify), and the browser
// ack leg.

func newNotifyBackend(t *testing.T) (*ProxyHandler, *asknotify.Service, *miniredis.Miniredis) {
	t.Helper()
	h, _, _, _ := newInboxBackend(t)
	mr, err := miniredis.Run()
	require.NoError(t, err)
	t.Cleanup(mr.Close)
	nf := asknotify.New(redis.NewClient(&redis.Options{Addr: mr.Addr()}))
	h.SetAskNotifyStoreForTest(nf)
	return h, nf, mr
}

// Pin (a): a worker's ask mints a durable notification record that is
// delivered (the browser channel's delivery is the mint-site SSE
// publish — seeded delivered) and observable with its attempt/ack
// ledger via the REST surface.
func TestNotifyPin_MintOnAskProjection(t *testing.T) {
	h, nf, _ := newNotifyBackend(t)

	(&usageBridge{h: h}).InputRequested("ws-1", inboxAbiPermission("per_1", "ses_1"))

	got, err := nf.List(context.Background(), "ws-1")
	require.NoError(t, err)
	require.Len(t, got, 1, "the ask mints exactly one notification record")
	rec := got[0]
	assert.Equal(t, "per_1", rec.ID)
	assert.Equal(t, asknotify.StatusPending, rec.Status)
	assert.Equal(t, asknotify.KindPermission, rec.Kind)
	assert.Contains(t, rec.Summary, "bash", "the summary renders the permission")
	br := rec.Channels[asknotify.ChannelBrowser]
	require.NotNil(t, br, "the browser channel is seeded at mint")
	assert.True(t, br.Delivered, "the browser channel's delivery is the mint-site SSE publish")
	assert.False(t, br.Acked, "the ack waits for a connected tab's confirm")
}

// Pin (a), the retry leg's observability: the REST surface answers
// with the per-record channel ledgers (attempts + ack state).
func TestNotifyPin_ListSurfaceObservesAttemptsAndAck(t *testing.T) {
	h, nf, _ := newNotifyBackend(t)
	(&usageBridge{h: h}).InputRequested("ws-1", inboxAbiQuestion("que_1", "ses_1"))
	require.NoError(t, nf.Book(context.Background(), "ws-1", "que_1", asknotify.ChannelWebhook, asknotify.AttemptResult{
		Attempts: 2, LastError: "connection refused", NextAttemptAt: time.Now().Add(time.Minute),
	}))

	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/workspaces/ws-1/notifications", nil)
	c.Params = gin.Params{{Key: "id", Value: "ws-1"}}
	h.ListAskNotifications(c)
	rec := w.Body.String()
	assert.Contains(t, rec, `"notifications"`)
	assert.Contains(t, rec, `"webhook"`)
	assert.Contains(t, rec, `"attempts":2`)
	assert.Contains(t, rec, `"connection refused"`)
}

// Pin (d): the same ask-id emitting twice produces exactly one
// notification (the snapshot re-present re-mints as a no-op).
func TestNotifyPin_DuplicateEmissionsOneNotification(t *testing.T) {
	h, nf, _ := newNotifyBackend(t)

	(&usageBridge{h: h}).InputRequested("ws-1", inboxAbiQuestion("que_1", "ses_1"))
	(&usageBridge{h: h}).InputRequested("ws-1", inboxAbiQuestion("que_1", "ses_1"))

	got, err := nf.List(context.Background(), "ws-1")
	require.NoError(t, err)
	assert.Len(t, got, 1, "duplicate emissions produce exactly one notification record")
}

// Pin (b): a resolved ask clears its notification record (never
// re-notified) — the bridge-resolution leg (#2155's inbox
// terminalization wired as this issue's first dependency).
func TestNotifyPin_ResolvedAskClearsNotificationRecord(t *testing.T) {
	h, nf, _ := newNotifyBackend(t)
	(&usageBridge{h: h}).InputRequested("ws-1", inboxAbiQuestion("que_1", "ses_1"))

	(&usageBridge{h: h}).InputResolved("ws-1", "ses_1", "que_1")

	got, err := nf.List(context.Background(), "ws-1")
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, asknotify.StatusResolved, got[0].Status, "the resolved ask's notification record is cleared")
	assert.True(t, got[0].ResolvedAt.After(time.Time{}))

	// The cleared record never re-notifies: a late duplicate emission
	// cannot resurrect it.
	(&usageBridge{h: h}).InputRequested("ws-1", inboxAbiQuestion("que_1", "ses_1"))
	got, err = nf.List(context.Background(), "ws-1")
	require.NoError(t, err)
	assert.Len(t, got, 1)
	assert.Equal(t, asknotify.StatusResolved, got[0].Status, "a re-mint after resolution is a no-op")
}

// Pin (b), the API-edge leg: every resolution through
// publishInputResolved clears the notification record (late answers,
// dismiss, live replies, typed actions all funnel through the seam).
func TestNotifyPin_PublishInputResolvedClearsRecord(t *testing.T) {
	h, nf, _ := newNotifyBackend(t)
	(&usageBridge{h: h}).InputRequested("ws-1", inboxAbiQuestion("que_1", "ses_1"))

	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
	h.publishInputResolved(c, "ws-1", "ses_1", "que_1", "question", "answered")

	got, err := nf.List(context.Background(), "ws-1")
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, asknotify.StatusResolved, got[0].Status)
}

// Pin (b), the dismiss exit: the inbox dismiss terminalizes BOTH the
// inbox record and the notification record.
func TestNotifyPin_DismissClearsNotificationRecord(t *testing.T) {
	h, nf, _ := newNotifyBackend(t)
	(&usageBridge{h: h}).InputRequested("ws-1", inboxAbiQuestion("que_1", "ses_1"))
	h.adapter = &mockAdapter{
		listPendingFn: func(_ context.Context, _, _, _ string) ([]session.InputRequest, error) {
			return nil, nil // ask dead: the dismiss arm terminalizes
		},
	}

	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodDelete, "/", nil)
	c.Params = gin.Params{
		{Key: "id", Value: "ws-1"},
		{Key: "sessionId", Value: "ses_1"},
		{Key: "requestID", Value: "que_1"},
	}
	h.DismissInboxRecord(c)
	assert.Equal(t, http.StatusNoContent, c.Writer.Status())

	got, err := nf.List(context.Background(), "ws-1")
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, asknotify.StatusResolved, got[0].Status, "dismiss clears the notification record")
}

// The browser ack leg: the tab's confirm acks the browser channel and
// (single channel) completes the record.
func TestNotifyPin_BrowserAckClearsRecord(t *testing.T) {
	h, nf, _ := newNotifyBackend(t)
	(&usageBridge{h: h}).InputRequested("ws-1", inboxAbiQuestion("que_1", "ses_1"))

	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
	c.Params = gin.Params{
		{Key: "id", Value: "ws-1"},
		{Key: "askID", Value: "que_1"},
	}
	h.AckAskNotification(c)
	assert.Equal(t, http.StatusOK, c.Writer.Status())

	got, err := nf.List(context.Background(), "ws-1")
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, asknotify.StatusAcked, got[0].Status, "the browser ack clears the record")
	assert.True(t, got[0].Channels[asknotify.ChannelBrowser].Acked)
}

// The auto-approve headless path never mints (asks the platform is
// about to resolve itself must not notify).
func TestNotifyPin_AutoApproveDoesNotMint(t *testing.T) {
	h, nf, _ := newNotifyBackend(t)
	h.state().SetWorkspaceConfig(context.Background(), "ws-1", wsstate.Config{AutoApprovePermissions: true})
	h.adapter = &mockAdapter{
		listPendingFn:     livePending("per_1"),
		replyPermissionFn: func(_ context.Context, _, _, _, _, _ string) error { return nil },
	}
	bridgeActToMock(t, h)

	(&usageBridge{h: h}).InputRequested("ws-1", inboxAbiPermission("per_1", "ses_1"))

	got, err := nf.List(context.Background(), "ws-1")
	require.NoError(t, err)
	assert.Empty(t, got, "auto-approved permissions never surface; they must not mint notifications")
}

// The nil-store posture: every seam is a no-op (dev/test without
// Redis) — mint, resolve, and the REST surface degrade, never panic.
func TestNotifyPin_NilStoreIsNoOp(t *testing.T) {
	h, _, _ := newNotifyBackend(t)
	h.SetAskNotifyStoreForTest(nil)

	(&usageBridge{h: h}).InputRequested("ws-1", inboxAbiQuestion("que_1", "ses_1"))
	(&usageBridge{h: h}).InputResolved("ws-1", "ses_1", "que_1")

	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	c.Params = gin.Params{{Key: "id", Value: "ws-1"}}
	h.ListAskNotifications(c)
	assert.Equal(t, http.StatusServiceUnavailable, c.Writer.Status())
}
