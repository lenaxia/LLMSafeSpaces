// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/asknotify"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// ask_notify_worker_test.go — #2152's delivery-worker pins: the
// webhook retry leg (fail → backoff → success, the ledger observable),
// the LOUD TTL escalation (one escalation per record, never quiet for
// the undeliverable class), and the digest's state-change dedup.

// fakeEscalator records escalation calls (the app-wired seam's stand-in).
type fakeEscalator struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeEscalator) PublishAskNotifyEscalation(workspaceID string, rec asknotify.Record) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, workspaceID+"/"+rec.ID)
}

// fakeOwnerConfig answers static channel config.
type fakeOwnerConfig struct {
	webhook string
	digest  bool
}

func (f fakeOwnerConfig) WebhookURL(context.Context, string) string { return f.webhook }
func (f fakeOwnerConfig) DigestEmail(context.Context, string) bool  { return f.digest }

// fakeOwners answers the workspace→owner map.
type fakeOwners map[string]string

func (f fakeOwners) ListAllWorkspaceOwners(context.Context) (map[string]string, error) {
	return f, nil
}

// fakeUserDB answers one user's email.
type fakeUserDB struct{ email string }

func (f fakeUserDB) GetUser(context.Context, string) (*types.User, error) {
	return &types.User{Email: f.email}, nil
}

// fakeEmailer counts digest sends.
type fakeEmailer struct {
	mu    sync.Mutex
	sends []string
	err   error
}

func (f *fakeEmailer) SendAskDigest(_ context.Context, to, workspaceID string, _ []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sends = append(f.sends, to+"@"+workspaceID)
	return f.err
}

// fakeWaiting renders a static waiting line set (the board health
// shape's stand-in).
type fakeWaiting struct{ lines []string }

func (f fakeWaiting) BoardHealthInWorkspace(context.Context, string) (*board.Health, error) {
	h := &board.Health{}
	for _, l := range f.lines {
		h.Waiting = append(h.Waiting, board.HealthWait{ShortID: l, WaitOn: "user"})
	}
	return h, nil
}

func newWorkerStore(t *testing.T) (*asknotify.Service, *miniredis.Miniredis) {
	t.Helper()
	mr, err := miniredis.Run()
	require.NoError(t, err)
	t.Cleanup(mr.Close)
	return asknotify.New(redis.NewClient(&redis.Options{Addr: mr.Addr()})), mr
}

func mintedRecord(id string, age time.Duration) asknotify.Record {
	return asknotify.Record{
		ID: id, SessionID: "ses_1", Kind: asknotify.KindPermission,
		Status: asknotify.StatusPending, Summary: "Deploy the widget?",
		CreatedAt: time.Now().UTC().Add(-age),
	}
}

// Pin (a)'s retry leg: a failing webhook books observable attempts with
// backoff; a later success delivers. The ledger rides the record.
func TestAskNotifyWorker_WebhookRetryLeg(t *testing.T) {
	store, _ := newWorkerStore(t)
	ctx := context.Background()

	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if hits < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	_, err := store.Mint(ctx, "ws-1", mintedRecord("per_1", 0))
	require.NoError(t, err)

	// Shrink the backoff so the retry clock is test-scale.
	asknotify.BackoffBase = time.Millisecond
	t.Cleanup(func() { asknotify.BackoffBase = time.Minute })

	w := newAskNotifyWorker(askNotifyWorkerDeps{
		Store: store, Cfg: fakeOwnerConfig{webhook: srv.URL},
		Owners: fakeOwners{"ws-1": "user-1"},
	})

	now := time.Now().UTC()
	w.webhookArm(ctx, "ws-1", map[string]string{"ws-1": "user-1"}, now)
	got, _ := store.List(ctx, "ws-1")
	ch := got[0].Channels[asknotify.ChannelWebhook]
	require.NotNil(t, ch)
	assert.Equal(t, 1, ch.Attempts, "the failed attempt books its count")
	assert.NotEmpty(t, ch.LastError, "the failure reason is observable")
	assert.False(t, ch.Delivered)
	assert.True(t, ch.NextAttemptAt.After(now), "the backoff schedules the retry")

	// The backoff window gates the retry: an immediate second pass is a
	// no-op (the at-least-once engine never hammers a failing endpoint).
	hitsBefore := hits
	w.webhookArm(ctx, "ws-1", map[string]string{"ws-1": "user-1"}, now)
	assert.Equal(t, hitsBefore, hits, "inside the backoff window: no attempt")

	// Past the window: attempt 2 fails, attempt 3 delivers + acks.
	after := now.Add(10 * time.Millisecond)
	w.webhookArm(ctx, "ws-1", map[string]string{"ws-1": "user-1"}, after)
	after2 := after.Add(10 * time.Millisecond)
	w.webhookArm(ctx, "ws-1", map[string]string{"ws-1": "user-1"}, after2)
	got, _ = store.List(ctx, "ws-1")
	ch = got[0].Channels[asknotify.ChannelWebhook]
	require.NotNil(t, ch)
	assert.True(t, ch.Delivered, "the third attempt delivers")
	assert.True(t, ch.Acked, "the 2xx is the webhook channel's ack")
	assert.Equal(t, 3, ch.Attempts)
}

// Pin (c): an undeliverable notification past TTL escalates LOUDLY —
// the escalator seam fires exactly once per record, and a replayed pass
// cannot re-escalate.
func TestAskNotifyWorker_LoudExpiryEscalates(t *testing.T) {
	store, _ := newWorkerStore(t)
	ctx := context.Background()

	_, err := store.Mint(ctx, "ws-1", mintedRecord("per_1", asknotify.TTL+time.Minute))
	require.NoError(t, err)

	esc := &fakeEscalator{}
	w := newAskNotifyWorker(askNotifyWorkerDeps{Store: store, Esc: esc})
	now := time.Now().UTC()

	w.expiryArm(ctx, "ws-1", now)
	require.Len(t, esc.calls, 1, "the undeliverable record escalates exactly once")
	assert.Equal(t, "ws-1/per_1", esc.calls[0])

	got, _ := store.List(ctx, "ws-1")
	assert.Equal(t, asknotify.StatusExpired, got[0].Status)
	assert.True(t, got[0].Escalated, "the escalation marker persists (one per record)")

	w.expiryArm(ctx, "ws-1", now.Add(time.Minute))
	assert.Len(t, esc.calls, 1, "a replayed pass cannot re-escalate")
}

// The quiet arm: delivered + browser-acked records age out without
// escalation (the inbox convention — the human was reached).
func TestAskNotifyWorker_QuietExpiryDoesNotEscalate(t *testing.T) {
	store, _ := newWorkerStore(t)
	ctx := context.Background()

	_, err := store.Mint(ctx, "ws-1", mintedRecord("per_1", asknotify.TTL+time.Minute))
	require.NoError(t, err)
	_ = store.Book(ctx, "ws-1", "per_1", asknotify.ChannelWebhook, asknotify.AttemptResult{Attempts: 1, Delivered: true})
	_, _ = store.Ack(ctx, "ws-1", "per_1", asknotify.ChannelBrowser)

	esc := &fakeEscalator{}
	w := newAskNotifyWorker(askNotifyWorkerDeps{Store: store, Esc: esc})
	w.expiryArm(ctx, "ws-1", time.Now().UTC())

	assert.Empty(t, esc.calls, "delivered+acked: quiet aging, no escalation")
}

// The digest's state-change dedup: a NEW ask fires exactly one digest;
// unchanged state re-fires nothing; a new ask re-fires. Never per
// snapshot.
func TestAskNotifyWorker_DigestStateChange(t *testing.T) {
	store, _ := newWorkerStore(t)
	ctx := context.Background()

	em := &fakeEmailer{}
	w := newAskNotifyWorker(askNotifyWorkerDeps{
		Store:   store,
		Cfg:     fakeOwnerConfig{digest: true},
		Owners:  fakeOwners{"ws-1": "user-1"},
		Emailer: em, EmailOn: true,
		UserDB:  fakeUserDB{email: "owner@example.com"},
		Waiting: fakeWaiting{lines: []string{"tsk-x — waiting on user"}},
	})
	owners := map[string]string{"ws-1": "user-1"}
	now := time.Now().UTC()

	_, err := store.Mint(ctx, "ws-1", mintedRecord("que_1", time.Minute))
	require.NoError(t, err)

	w.digestArm(ctx, []string{"ws-1"}, owners, now)
	require.Len(t, em.sends, 1, "a new ask fires one digest")

	// No new asks, same waiting shape: nothing fires (never per
	// snapshot — the zombie re-presentation class).
	w.digestArm(ctx, []string{"ws-1"}, owners, now.Add(askNotifyDigestInterval))
	assert.Len(t, em.sends, 1)

	// A NEW ask re-fires (a state change).
	_, err = store.Mint(ctx, "ws-1", mintedRecord("que_2", time.Minute))
	require.NoError(t, err)
	w.digestArm(ctx, []string{"ws-1"}, owners, now.Add(2*askNotifyDigestInterval))
	assert.Len(t, em.sends, 2)

	// Delivered: the digest channel is booked on every included record.
	got, _ := store.List(ctx, "ws-1")
	for _, rec := range got {
		dg := rec.Channels[asknotify.ChannelDigest]
		require.NotNil(t, dg, "record %s carries its digest ledger", rec.ID)
		assert.True(t, dg.Delivered)
	}
}

// A digest send failure books the attempt (observable) and leaves the
// records undelivered — the retry is the next digest pass, and a
// stuck failure escalates at TTL (never a silent drop).
func TestAskNotifyWorker_DigestFailureBooksAttempt(t *testing.T) {
	store, _ := newWorkerStore(t)
	ctx := context.Background()

	em := &fakeEmailer{err: assert.AnError}
	w := newAskNotifyWorker(askNotifyWorkerDeps{
		Store:   store,
		Cfg:     fakeOwnerConfig{digest: true},
		Owners:  fakeOwners{"ws-1": "user-1"},
		Emailer: em, EmailOn: true,
		UserDB: fakeUserDB{email: "owner@example.com"},
	})
	owners := map[string]string{"ws-1": "user-1"}

	_, err := store.Mint(ctx, "ws-1", mintedRecord("que_1", time.Minute))
	require.NoError(t, err)

	w.digestArm(ctx, []string{"ws-1"}, owners, time.Now().UTC())
	got, _ := store.List(ctx, "ws-1")
	dg := got[0].Channels[asknotify.ChannelDigest]
	require.NotNil(t, dg, "the failed digest books its channel ledger")
	assert.False(t, dg.Delivered)
	assert.NotEmpty(t, dg.LastError, "the digest failure is observable")
}
