// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis/v8"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/asknotify"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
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

// permissiveWebhookDial is the delivery-mechanics pins' dial stand-in:
// the local test server is a loopback literal, which the real dial's
// destination policy refuses — these pins exercise the RETRY/ledger
// mechanics, not the destination policy (pinned separately by the
// internal-target and rebinding tests).
func permissiveWebhookDial(ctx context.Context, network, addr string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, network, addr)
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

	// The permissive guard stand-in: this pin exercises the RETRY
	// mechanics (backoff window, ledger, 2xx-ack) against a local test
	// server — the destination policy itself (127.0.0.1 refused by the
	// default guard and dial) is pinned separately in
	// TestAskNotifyWorker_WebhookInternalURLBlocked.
	w := newAskNotifyWorker(askNotifyWorkerDeps{
		Store: store, Cfg: fakeOwnerConfig{webhook: srv.URL},
		Owners:       fakeOwners{"ws-1": "user-1"},
		WebhookGuard: func(context.Context, string) error { return nil },
		WebhookDial:  permissiveWebhookDial,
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

// The SSRF pin (the #2152 review round-1 security finding, born red):
// a webhook URL aimed at the internal network — the local test
// server's 127.0.0.1 literal is exactly that — is refused at the
// per-pass delivery point: NO HTTP attempt, NO ledger booking (an
// invalid channel claims no delivery), the refusal Warned (a misaimed
// URL never reads as a silently-dead channel) and counted. The API
// pod must not become a tenant-aimable probe or status-code oracle
// for RFC1918/link-local/loopback/cluster internals.
func TestAskNotifyWorker_WebhookInternalURLBlocked(t *testing.T) {
	store, _ := newWorkerStore(t)
	ctx := context.Background()

	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	_, err := store.Mint(ctx, "ws-1", mintedRecord("per_1", 0))
	require.NoError(t, err)

	lg := &recordingLogger{}
	before := askNotifyWebhookRefused.Value()
	// Default guard (no seam injection): srv.URL is http://127.0.0.1:…
	// — a loopback literal.
	w := newAskNotifyWorker(askNotifyWorkerDeps{
		Store: store, Cfg: fakeOwnerConfig{webhook: srv.URL},
		Owners: fakeOwners{"ws-1": "user-1"},
		Logger: lg,
	})

	w.webhookArm(ctx, "ws-1", map[string]string{"ws-1": "user-1"}, time.Now().UTC())

	assert.Zero(t, hits, "no HTTP attempt against an internal destination")
	got, _ := store.List(ctx, "ws-1")
	ch := got[0].Channels[asknotify.ChannelWebhook]
	assert.Nil(t, ch, "no ledger booking: the refused channel claims no delivery")
	assert.Equal(t, int64(1), askNotifyWebhookRefused.Value()-before, "the refusal is countable")
	assert.GreaterOrEqual(t, lg.warnsContaining("SSRF guard"), 1, "the refusal is loud, never a silently-dead channel")
}

// The destination-policy table (the guard's own contract — the same
// rules the settings-write path enforces): every internal shape is
// refused — loopback literals and the localhost alias, RFC1918,
// link-local (the 169.254.169.254 metadata oracle), IPv6 loopback /
// link-local / ULA, shared carrier space, unspecified, and the
// cluster-internal name spaces — while a public destination passes
// and a name that RESOLVES onto an internal address is refused too
// (the rebinding posture; the static shape alone cannot see it).
func TestAskNotifyWorker_WebhookInternalTargetsBlocked(t *testing.T) {
	ctx := context.Background()
	internal := []string{
		"http://127.0.0.1:9090/hook",         // loopback literal
		"http://localhost/hook",              // loopback alias
		"http://svc.localhost/hook",          // *.localhost
		"http://10.0.0.5/hook",               // RFC1918
		"http://172.16.0.9/hook",             // RFC1918
		"http://172.31.255.255/hook",         // RFC1918 upper edge
		"http://192.168.1.13/hook",           // RFC1918
		"http://169.254.169.254/latest/meta", // link-local: the cloud-metadata oracle
		"http://100.64.0.7/hook",             // carrier-NAT shared space
		"http://0.0.0.0/hook",                // unspecified (dials loopback on Linux)
		"http://[::1]/hook",                  // IPv6 loopback
		"http://[fe80::1]/hook",              // IPv6 link-local
		"http://[fc00::9]/hook",              // IPv6 ULA
		"http://[::ffff:10.0.0.5]/hook",      // IPv4-mapped IPv6 RFC1918
		"http://kubernetes.default.svc/hook", // in-cluster DNS
		"http://kubernetes.default/hook",     // apiserver short name
		"http://api.internal/hook",           // .internal convention (metadata services)
		"http://printer.local/hook",          // mDNS
		"http://db.prod.svc.cluster.local/hook",
		"ftp://10.0.0.5/hook",       // scheme restriction
		"gopher://example.com/hook", // scheme restriction
	}
	for _, url := range internal {
		t.Run("refused/"+url, func(t *testing.T) {
			require.Error(t, askWebhookGuardDefault(ctx, url), "internal destination must be refused")
			require.Error(t, settings.ValidateAskWebhookURL(url), "the write-time guard refuses the same shapes")
		})
	}
	allowed := []string{
		"",                                   // channel off
		"https://example.com/hook",           // public name (DNS-independent pass)
		"http://93.184.216.34/hook",          // public literal
		"https://hooks.example.net:8443/ask", // public name + port
	}
	for _, url := range allowed {
		t.Run("allowed/"+url, func(t *testing.T) {
			require.NoError(t, askWebhookGuardDefault(ctx, url))
			require.NoError(t, settings.ValidateAskWebhookURL(url))
		})
	}

	// The resolution leg: a public-SHAPED name that ANSWERS on an
	// internal address is refused (DNS repointing / split-horizon);
	// an unresolvable name is not a refusal (the POST fails loudly on
	// its own and books the attempt).
	saved := askWebhookLookup
	t.Cleanup(func() { askWebhookLookup = saved })
	askWebhookLookup = func(context.Context, string) ([]string, error) {
		return []string{"93.184.216.34", "10.0.0.9"}, nil
	}
	require.Error(t, askWebhookGuardDefault(ctx, "https://rebind.example.com/hook"),
		"a name resolving onto an internal address is refused")
	askWebhookLookup = func(context.Context, string) ([]string, error) {
		return nil, fmt.Errorf("no such host")
	}
	require.NoError(t, askWebhookGuardDefault(ctx, "https://unresolvable.example.com/hook"),
		"DNS failure is not a refusal")
	askWebhookLookup = func(context.Context, string) ([]string, error) {
		return []string{"93.184.216.34"}, nil
	}
	require.NoError(t, askWebhookGuardDefault(ctx, "https://public.example.com/hook"))
}

// The DNS-rebinding pin (the #2152 review round-2 security finding,
// born red): the per-pass guard resolves the webhook hostname once,
// but the POST's transport must not resolve independently at dial
// time — an authoritative nameserver (TTL 0) answering PUBLIC to the
// guard's query and INTERNAL to the dial's would land the POST on
// RFC1918/loopback from the API pod, regaining the round-1
// status-code oracle via the delivery ledger. The dial therefore owns
// its resolution and re-checks every dialed address against the
// internal ranges: the rebinding answer never connects, never books a
// delivery. The internal target is a REAL loopback listener — if the
// unguarded dial ever reached it, the POST would land (hits ticks,
// 2xx books delivered+acked).
func TestAskNotifyWorker_WebhookRebindingDialPinned(t *testing.T) {
	store, _ := newWorkerStore(t)
	ctx := context.Background()

	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	port := srv.Listener.Addr().(*net.TCPAddr).Port

	_, err := store.Mint(ctx, "ws-1", mintedRecord("per_1", 0))
	require.NoError(t, err)

	// The rebinding nameserver: per-query answers — public to the
	// guard's resolution (so the per-pass check PASSES: a
	// public-shaped name answering publicly is exactly what it
	// admits), loopback to the dial's resolution (the rebinding leg
	// the guard alone cannot see).
	savedLookup, savedDial := askWebhookLookup, askWebhookDialResolve
	t.Cleanup(func() { askWebhookLookup, askWebhookDialResolve = savedLookup, savedDial })
	askWebhookLookup = func(context.Context, string) ([]string, error) {
		return []string{"93.184.216.34"}, nil
	}
	askWebhookDialResolve = func(context.Context, string) ([]string, error) {
		return []string{"127.0.0.1"}, nil
	}

	lg := &recordingLogger{}
	// Default guard AND default dial — the pin exercises the real
	// delivery path, not a stand-in.
	w := newAskNotifyWorker(askNotifyWorkerDeps{
		Store:  store,
		Cfg:    fakeOwnerConfig{webhook: fmt.Sprintf("http://rebind.example.test:%d/hook", port)},
		Owners: fakeOwners{"ws-1": "user-1"},
		Logger: lg,
	})

	w.webhookArm(ctx, "ws-1", map[string]string{"ws-1": "user-1"}, time.Now().UTC())

	assert.Zero(t, hits, "the rebinding dial never lands on the internal listener — no internal connection, ever")
	got, _ := store.List(ctx, "ws-1")
	ch := got[0].Channels[asknotify.ChannelWebhook]
	require.NotNil(t, ch, "the refused attempt is observable in the delivery ledger")
	assert.False(t, ch.Delivered, "an internal-target POST never books a delivery (the round-1 oracle stays closed)")
	assert.False(t, ch.Acked)
	assert.Equal(t, 1, ch.Attempts, "the refusal is a booked, countable failure — not a silently-dead channel")
	assert.Contains(t, ch.LastError, "internal", "the booked failure names the SSRF refusal")
}

// The waiting-only digest failure pin (the #2152 review round-2
// robustness finding, born red): a digest with ZERO undelivered ask
// records (the board's waiting lines are the whole digest) whose send
// fails previously warned nowhere and booked nowhere — a permanently
// broken channel retried silently every digest interval. The failure
// Warn is hoisted out of the undelivered guard: every digest send
// failure is loud regardless of what rides it.
func TestAskNotifyWorker_DigestWaitingOnlyFailureWarns(t *testing.T) {
	store, _ := newWorkerStore(t)
	ctx := context.Background()

	// No ask records at all: the waiting lines are the digest.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable) // the channel is broken
	}))
	t.Cleanup(srv.Close)

	lg := &recordingLogger{}
	w := newAskNotifyWorker(askNotifyWorkerDeps{
		Store:   store,
		Cfg:     fakeOwnerConfig{webhook: srv.URL},
		Owners:  fakeOwners{"ws-1": "user-1"},
		Waiting: fakeWaiting{lines: []string{"tsk-a — waiting on user"}},
		// Permissive stand-ins: this pin is about the digest's failure
		// path, not the destination policy.
		WebhookGuard: func(context.Context, string) error { return nil },
		WebhookDial:  permissiveWebhookDial,
		Logger:       lg,
	})

	w.digestArm(ctx, []string{"ws-1"}, map[string]string{"ws-1": "user-1"}, time.Now().UTC())

	assert.GreaterOrEqual(t, lg.warnsContaining("digest send failed"), 1,
		"a waiting-only digest whose send fails is loud — a permanently broken channel never reads as silently dead")
}

// The escalation-failure pin (the #2152 review round-1 robustness
// finding, born red): the loud expiry's board-event leg previously
// swallowed every failure on bare returns — the audit row silently
// dropped while expiryArm logged "loud escalation" unconditionally,
// and a terminal record is never retried. A dead pool must surface:
// the failure Warned by name, the drop counted on /debug/vars, the
// escalation log line carrying the leg's outcome — while the OTHER
// escalation surfaces (SSE/session-alerts via the escalator seam)
// still fire.
func TestAskNotifyWorker_EscalateBoardEventFailureObservable(t *testing.T) {
	store, _ := newWorkerStore(t)
	ctx := context.Background()

	// A pool pointed at a dead address: the task lookup fails on
	// connect — exactly the leg the bare return used to swallow.
	pool, err := pgxpool.New(ctx, "postgres://nobody:nopass@127.0.0.1:1/none?sslmode=disable")
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	_, err = store.Mint(ctx, "ws-1", mintedRecord("per_1", asknotify.TTL+time.Minute))
	require.NoError(t, err)

	esc := &fakeEscalator{}
	lg := &recordingLogger{}
	w := newAskNotifyWorker(askNotifyWorkerDeps{Store: store, Esc: esc, Pool: pool, Logger: lg})
	before := askNotifyEscalationBoardFailures.Value()

	w.expiryArm(ctx, "ws-1", time.Now().UTC())

	assert.Equal(t, int64(1), askNotifyEscalationBoardFailures.Value()-before,
		"the dropped board-event row is countable, never silent")
	assert.GreaterOrEqual(t, lg.warnsContaining("DROPPED its board-event leg"), 1,
		"the failure is Warned by name (record + leg + cause)")
	assert.GreaterOrEqual(t, lg.warnsContaining("loud escalation"), 1,
		"the escalation log line still fires")
	assert.GreaterOrEqual(t, lg.warnsContaining("failed: board-event escalation"), 1,
		"the escalation log names the board-event leg's outcome (never unconditionally 'written')")
	require.Len(t, esc.calls, 1,
		"the SSE/session-alerts escalation surfaces still fire — a failed leg degrades, never drops the escalation")
}

// The digest's webhook leg rides the same per-pass destination guard
// (the review named both POST sites): an internal webhook URL is
// skipped — no HTTP attempt — while the email leg still carries the
// digest and books the records delivered.
func TestAskNotifyWorker_DigestWebhookInternalURLRefused(t *testing.T) {
	store, _ := newWorkerStore(t)
	ctx := context.Background()

	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	_, err := store.Mint(ctx, "ws-1", mintedRecord("que_1", time.Minute))
	require.NoError(t, err)

	em := &fakeEmailer{}
	lg := &recordingLogger{}
	// Default guard; the webhook is the local server's 127.0.0.1 URL
	// plus the digest email leg — only the email may carry it.
	w := newAskNotifyWorker(askNotifyWorkerDeps{
		Store:   store,
		Cfg:     fakeOwnerConfig{webhook: srv.URL, digest: true},
		Owners:  fakeOwners{"ws-1": "user-1"},
		Emailer: em, EmailOn: true,
		UserDB: fakeUserDB{email: "owner@example.com"},
		Logger: lg,
	})
	w.digestArm(ctx, []string{"ws-1"}, map[string]string{"ws-1": "user-1"}, time.Now().UTC())

	assert.Zero(t, hits, "no digest POST against an internal destination")
	require.Len(t, em.sends, 1, "the email leg still carries the digest")
	got, _ := store.List(ctx, "ws-1")
	dg := got[0].Channels[asknotify.ChannelDigest]
	require.NotNil(t, dg, "the digest books its ledger")
	assert.True(t, dg.Delivered, "delivered by the email leg")
	assert.GreaterOrEqual(t, lg.warnsContaining("SSRF guard"), 1, "the skipped leg is loud")
}

// The digest store-failure pin (the #2152 review round-3 robustness
// finding, born red): the digest arm swallowed its store errors —
// ListPending failed on a bare return, DigestChanged on a silent
// return, MarkDigestSent discarded — while every other arm in the
// file warns its equivalent store failure, so a Redis outage disabled
// the digest channel with zero observability: a silently-dead
// channel. A dead store must be loud.
func TestAskNotifyWorker_DigestStoreFailureWarns(t *testing.T) {
	store, mr := newWorkerStore(t)
	ctx := context.Background()

	// A pending ask exists: the digest has work to consider, so the
	// failure is the store read, not an empty pass.
	_, err := store.Mint(ctx, "ws-1", mintedRecord("que_1", time.Minute))
	require.NoError(t, err)

	lg := &recordingLogger{}
	w := newAskNotifyWorker(askNotifyWorkerDeps{
		Store:  store,
		Cfg:    fakeOwnerConfig{digest: true},
		Owners: fakeOwners{"ws-1": "user-1"},
		Logger: lg,
	})

	// The store dies (a Redis outage shape): the digest pass's first
	// store read fails.
	mr.Close()

	w.digestArm(ctx, []string{"ws-1"}, map[string]string{"ws-1": "user-1"}, time.Now().UTC())

	assert.GreaterOrEqual(t, lg.warnsContaining("digest list failed"), 1,
		"a dead store is loud — the digest channel never fails silently")
}
