// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/eventbroker"
	"github.com/lenaxia/llmsafespaces/api/internal/services/wsstate"
)

// Session-state reconciliation tests (statusz-driven) — moved out of the
// deleted proxy_v2_test.go (#828 batch 2): they cover reconcileSessionState,
// not the V2 queue paths that died with enqueueV2/abortV2.

func TestReconcileSessionState_ClearsStaleActiveSess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/statusz" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"sessions":[{"id":"ses-stale","status":"idle"}]}`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	srvAddr := srv.Listener.Addr().String()
	httpClient := &http.Client{
		Transport: &routingTransport{eventHost: srvAddr, promptHost: srvAddr},
		Timeout:   5 * time.Second,
	}
	k8sMock := newMockK8sWithWorkspace(t, "ws-1", srvAddr)
	handler, err := NewProxyHandler(k8sMock, &testLogger{}, "default", httpClient, newLenientMockAdapter())
	require.NoError(t, err)
	handler.SetCachedPasswordForTest("ws-1", "test-pw")
	handler.userBroker = eventbroker.NewUserEventBroker()
	t.Cleanup(stubUsageStream())

	sub, err := handler.userBroker.SubscribeWorkspace("ws-1")
	require.NoError(t, err)
	defer handler.userBroker.UnsubscribeWorkspace("ws-1", sub)

	handler.SetActiveSessionsForTest("ws-1", []string{"ses-stale"})

	// podIP must be a bare host — reconcile formats "http://%s:%d".
	host, _, err := net.SplitHostPort(srvAddr)
	require.NoError(t, err)
	handler.reconcileSessionState("ws-1", host, "test-pw")

	assert.Equal(t, 0, handler.activeSessionCount(context.Background(), "ws-1"),
		"session idle in opencode must be cleared from the local active map")
	select {
	case evt := <-sub.Ch:
		assert.Equal(t, "session.status", evt.Type)
		assert.Equal(t, "ses-stale", evt.SessionID)
		assert.Equal(t, "idle", evt.Status)
	case <-time.After(2 * time.Second):
		t.Fatal("reconcile must re-publish session.status=idle so open UIs clear their busy indicator")
	}
}

// TestReconcileSessionState_LargeStatuszDecodes (#892 D2 regression):
// statusz embeds one entry per session in opencode's DB. The old
// 16 KB io.LimitReader overflowed at >~55 sessions, silently no-op'ing
// the reconcile — stale activeSess entries persisted as phantom-busy.
func TestReconcileSessionState_LargeStatuszDecodes(t *testing.T) {
	// Build a statusz body comfortably over 16 KB (~120 sessions with
	// realistic per-session metadata) but well under the 1 MB cap.
	var sb strings.Builder
	sb.WriteString(`{"sessions":[`)
	for i := 0; i < 120; i++ {
		if i > 0 {
			sb.WriteString(",")
		}
		fmt.Fprintf(&sb,
			`{"id":"ses-%03d-paddingpaddingpaddingpaddingpadding","title":"session %d with a realistic length title","status":"idle","model":"glm-5.3","contextUsed":%d}`,
			i, i, 100000+i*7)
	}
	sb.WriteString(`]}`)
	body := sb.String()
	require.Greater(t, len(body), 16*1024, "fixture must overflow the old cap")
	require.Less(t, len(body), 1<<20, "fixture must fit the new cap")

	target := "ses-000-paddingpaddingpaddingpaddingpadding"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/statusz" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	srvAddr := srv.Listener.Addr().String()
	httpClient := &http.Client{
		Transport: &routingTransport{eventHost: srvAddr, promptHost: srvAddr},
		Timeout:   5 * time.Second,
	}
	k8sMock := newMockK8sWithWorkspace(t, "ws-1", srvAddr)
	handler, err := NewProxyHandler(k8sMock, &testLogger{}, "default", httpClient, newLenientMockAdapter())
	require.NoError(t, err)
	handler.SetCachedPasswordForTest("ws-1", "test-pw")
	handler.userBroker = eventbroker.NewUserEventBroker()
	t.Cleanup(stubUsageStream())

	handler.SetActiveSessionsForTest("ws-1", []string{target})

	host, _, err := net.SplitHostPort(srvAddr)
	require.NoError(t, err)
	handler.reconcileSessionState("ws-1", host, "test-pw")

	assert.Equal(t, 0, handler.activeSessionCount(context.Background(), "ws-1"),
		"a >16 KB statusz must still decode and clear the stale entry — pre-fix this silently no-op'd")
}

// The phantom-busy heal pins (tsk-viridian-magnet-snorts, folded into
// tsk-savvy-sequoia-invokes's accuracy audit): the dead-turn class — a
// session whose turn died with the pod, whose child never re-attached,
// is ABSENT from statusz; the pre-fix reconcile only ever iterated the
// REPORTED sessions, so the entry latched busy forever (the 2026-12-11
// incident's ≥6 hand-healed sessions). The pins below are the born-red
// set: each was RED against the pre-fix head (verified by
// mutation-rollback — see the worklog), green on the fixed head.

// phantomHealFixture is one reconcile scenario: a statusz body, the
// active-session seeds with their busy anchors, and the expectations.
// Uptime 3600 says the pod booted one hour ago; anchors are backdated
// relative to real now (the heal computes podBoot from time.Now()).
type phantomHealFixture struct {
	name        string
	statuszBody string
	seed        map[string]time.Duration // sessionID -> anchor age before now
	wantCleared map[string]bool
}

func runPhantomHealFixture(t *testing.T, fx phantomHealFixture) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/statusz" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(fx.statuszBody))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	srvAddr := srv.Listener.Addr().String()
	httpClient := &http.Client{
		Transport: &routingTransport{eventHost: srvAddr, promptHost: srvAddr},
		Timeout:   5 * time.Second,
	}
	k8sMock := newMockK8sWithWorkspace(t, "ws-1", srvAddr)
	handler, err := NewProxyHandler(k8sMock, &testLogger{}, "default", httpClient, newLenientMockAdapter())
	require.NoError(t, err)
	handler.SetCachedPasswordForTest("ws-1", "test-pw")
	handler.userBroker = eventbroker.NewUserEventBroker()
	t.Cleanup(stubUsageStream())

	ids := make([]string, 0, len(fx.seed))
	for sid := range fx.seed {
		ids = append(ids, sid)
	}
	handler.SetActiveSessionsForTest("ws-1", ids)
	for sid, age := range fx.seed {
		handler.SetActiveSessionBusySinceForTest("ws-1", sid, time.Now().Add(-age))
	}

	host, _, err := net.SplitHostPort(srvAddr)
	require.NoError(t, err)
	handler.reconcileSessionState("ws-1", host, "test-pw")

	ctx := context.Background()
	for sid, want := range fx.wantCleared {
		if want {
			assert.Equal(t, 0, handler.activeSessionCount(ctx, "ws-1"),
				"%s: the phantom entry must be cleared", fx.name)
			assert.False(t, handler.isSessionActive(ctx, "ws-1", sid),
				"%s: %s must be cleared from the active set", fx.name, sid)
		} else {
			assert.True(t, handler.isSessionActive(ctx, "ws-1", sid),
				"%s: %s must be KEPT (a live turn, not a phantom)", fx.name, sid)
		}
	}
	if len(fx.wantCleared) == 0 {
		assert.Equal(t, len(fx.seed), handler.activeSessionCount(ctx, "ws-1"),
			"%s: a guarded/no-op reconcile must clear NOTHING", fx.name)
	}
}

// TestReconcileSessionState_HealsAbsentPhantomBusy is the headline pin
// (criterion 1 + 2): an entry absent from a HEALTHY, authoritative
// statusz report whose busy anchor predates the pod boot beyond the
// attach grace is cleared AND the session.status=idle event is
// published — the same event discipline the present-but-idle path
// uses (phrase-keyed, user-stream copy). A concurrently REPORTED busy
// session in the same report must be untouched (the absent pass never
// clears what the pod vouches for).
func TestReconcileSessionState_HealsAbsentPhantomBusy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/statusz" {
			// The dead-turn shape: the pod (booted 1h ago) knows ONE
			// session — a live busy one. The phantom is ABSENT.
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"healthy":true,"ready":true,"sessions_ok":true,"uptime_seconds":3600,"sessions":[{"id":"ses-live","status":"busy"}]}`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	srvAddr := srv.Listener.Addr().String()
	httpClient := &http.Client{
		Transport: &routingTransport{eventHost: srvAddr, promptHost: srvAddr},
		Timeout:   5 * time.Second,
	}
	k8sMock := newMockK8sWithWorkspace(t, "ws-1", srvAddr)
	handler, err := NewProxyHandler(k8sMock, &testLogger{}, "default", httpClient, newLenientMockAdapter())
	require.NoError(t, err)
	handler.SetCachedPasswordForTest("ws-1", "test-pw")
	handler.userBroker = eventbroker.NewUserEventBroker()
	t.Cleanup(stubUsageStream())

	sub, err := handler.userBroker.SubscribeWorkspace("ws-1")
	require.NoError(t, err)
	defer handler.userBroker.UnsubscribeWorkspace("ws-1", sub)

	// The phantom: busy flip 3h ago; the pod booted 1h ago. The turn
	// CANNOT be running on the current pod.
	handler.SetActiveSessionsForTest("ws-1", []string{"ses-live", "ses-phantom"})
	handler.SetActiveSessionBusySinceForTest("ws-1", "ses-live", time.Now().Add(-5*time.Minute))
	handler.SetActiveSessionBusySinceForTest("ws-1", "ses-phantom", time.Now().Add(-3*time.Hour))

	host, _, err := net.SplitHostPort(srvAddr)
	require.NoError(t, err)
	handler.reconcileSessionState("ws-1", host, "test-pw")

	ctx := context.Background()
	assert.False(t, handler.isSessionActive(ctx, "ws-1", "ses-phantom"),
		"the absent + pre-boot phantom entry must be cleared (pre-fix: latched busy forever)")
	assert.True(t, handler.isSessionActive(ctx, "ws-1", "ses-live"),
		"a session the pod reports BUSY must never be cleared by the absent pass")

	// The idle event — the badge-clear the incident's hand-heal produced
	// by hand (one send_message). The event must be phrase-translated on
	// the SAME discipline as the present-but-idle clear.
	gotIdle := false
	deadline := time.After(2 * time.Second)
	for !gotIdle {
		select {
		case evt := <-sub.Ch:
			if evt.Type == "session.status" && evt.Status == "idle" && evt.SessionID == "ses-phantom" {
				gotIdle = true
			}
		case <-deadline:
			t.Fatal("the phantom clear must publish session.status=idle so open UIs drop the badge")
		}
	}
}

// TestReconcileSessionState_BootWindowFreshKept (criterion 3b): an
// entry absent from the report whose anchor falls INSIDE the attach
// grace around the pod's boot is KEPT — the boot/attach ordering gap:
// the anchor predates the boot (an uncleared pre-boot episode re-
// admitted into), but the grace must hold it until the evidence is old
// enough. Two freshness shapes pinned: an anchor 5 minutes BEFORE the
// boot (inside the window) and an anchor AFTER the boot (a live
// post-boot episode — trivially kept, the same arm).
func TestReconcileSessionState_BootWindowFreshKept(t *testing.T) {
	runPhantomHealFixture(t, phantomHealFixture{
		name: "boot-window-fresh",
		// Healthy, authoritative, pod booted 1h ago, sessions ABSENT —
		// the anchors: 65m ago (5m BEFORE the boot, inside the 10m grace)
		// and 5m ago (post-boot, live).
		statuszBody: `{"healthy":true,"sessions_ok":true,"uptime_seconds":3600,"sessions":[]}`,
		seed: map[string]time.Duration{
			"ses-just-before-boot": 65 * time.Minute,
			"ses-live-post-boot":   5 * time.Minute,
		},
		wantCleared: map[string]bool{
			"ses-just-before-boot": false,
			"ses-live-post-boot":   false,
		},
	})
}

// TestReconcileSessionState_UnhealthyPodNoOps (criterion 3c): a pod
// reporting unhealthy must read as "unknown", never as an empty truth —
// nothing clears.
func TestReconcileSessionState_UnhealthyPodNoOps(t *testing.T) {
	runPhantomHealFixture(t, phantomHealFixture{
		name:        "unhealthy-pod",
		statuszBody: `{"healthy":false,"sessions_ok":true,"uptime_seconds":3600,"sessions":[]}`,
		seed:        map[string]time.Duration{"ses-x": 3 * time.Hour},
		wantCleared: map[string]bool{"ses-x": false},
	})
}

// TestReconcileSessionState_SessionListNotAuthoritativeNoOps (the
// #1848 r0 finding 4 posture): a 200 whose session listing FAILED is
// not an authoritative empty set — sessions_ok=false holds every
// entry, no matter how stale its anchor.
func TestReconcileSessionState_SessionListNotAuthoritativeNoOps(t *testing.T) {
	runPhantomHealFixture(t, phantomHealFixture{
		name:        "sessions-ok-false",
		statuszBody: `{"healthy":true,"sessions_ok":false,"uptime_seconds":3600,"sessions":[]}`,
		seed:        map[string]time.Duration{"ses-x": 3 * time.Hour},
		wantCleared: map[string]bool{"ses-x": false},
	})
}

// TestReconcileSessionState_UnreachableStatuszNoOps (criterion 3c, the
// transport arm): a statusz the reconcile cannot fetch is the existing
// no-op posture — the pre-fix behavior, pinned so the heal never adds
// a clear-on-failure path.
func TestReconcileSessionState_UnreachableStatuszNoOps(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	srvAddr := srv.Listener.Addr().String()
	httpClient := &http.Client{
		Transport: &routingTransport{eventHost: srvAddr, promptHost: srvAddr},
		Timeout:   5 * time.Second,
	}
	k8sMock := newMockK8sWithWorkspace(t, "ws-1", srvAddr)
	handler, err := NewProxyHandler(k8sMock, &testLogger{}, "default", httpClient, newLenientMockAdapter())
	require.NoError(t, err)
	handler.SetCachedPasswordForTest("ws-1", "test-pw")
	handler.SetActiveSessionsForTest("ws-1", []string{"ses-x"})
	handler.SetActiveSessionBusySinceForTest("ws-1", "ses-x", time.Now().Add(-3*time.Hour))

	host, _, err := net.SplitHostPort(srvAddr)
	require.NoError(t, err)
	handler.reconcileSessionState("ws-1", host, "test-pw")

	assert.True(t, handler.isSessionActive(context.Background(), "ws-1", "ses-x"),
		"an unreachable statusz must no-op (no clear-on-failure)")
}

// zeroStampStore delegates to the in-memory store but reads ONE
// session's anchor as the zero time — the shape no production store
// read path emits today (InMemory always stamps; Redis drops unknown
// fields), but the heal's guard defends against exactly it: a future
// store surfacing an unstamped entry must read UNKNOWN and keep it,
// never treat the zero value as a clearable pre-boot epoch.
type zeroStampStore struct {
	*wsstate.InMemoryStore
	zeroFor string
}

func (s *zeroStampStore) GetActiveSessionBusySince(ctx context.Context, workspaceID string) map[string]time.Time {
	m := s.InMemoryStore.GetActiveSessionBusySince(ctx, workspaceID)
	if m == nil {
		return m
	}
	if _, ok := m[s.zeroFor]; ok {
		cp := make(map[string]time.Time, len(m))
		for k, v := range m {
			cp[k] = v
		}
		cp[s.zeroFor] = time.Time{}
		return cp
	}
	return m
}

// TestReconcileSessionState_UnknownAnchorKept: an entry absent from a
// healthy, authoritative report whose anchor reads UNKNOWN (the zero
// time) is KEPT — "never worse than the pre-fix behavior" is the
// guard's contract, and the round-0 review found it unpinned.
func TestReconcileSessionState_UnknownAnchorKept(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/statusz" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"healthy":true,"sessions_ok":true,"uptime_seconds":3600,"sessions":[]}`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	srvAddr := srv.Listener.Addr().String()
	httpClient := &http.Client{
		Transport: &routingTransport{eventHost: srvAddr, promptHost: srvAddr},
		Timeout:   5 * time.Second,
	}
	k8sMock := newMockK8sWithWorkspace(t, "ws-1", srvAddr)
	handler, err := NewProxyHandler(k8sMock, &testLogger{}, "default", httpClient, newLenientMockAdapter())
	require.NoError(t, err)
	handler.SetCachedPasswordForTest("ws-1", "test-pw")
	handler.SetActiveSessionsForTest("ws-1", []string{"ses-unknown"})
	handler.SetActiveSessionBusySinceForTest("ws-1", "ses-unknown", time.Now().Add(-3*time.Hour))

	// Swap in the zero-reading store: membership intact, anchor UNKNOWN.
	handler.SetStateStore(&zeroStampStore{
		InMemoryStore: wsstate.NewInMemoryStore(),
		zeroFor:       "ses-unknown",
	})
	handler.SetActiveSessionsForTest("ws-1", []string{"ses-unknown"})

	handler.userBroker = eventbroker.NewUserEventBroker()
	t.Cleanup(stubUsageStream())

	host, _, err := net.SplitHostPort(srvAddr)
	require.NoError(t, err)
	handler.reconcileSessionState("ws-1", host, "test-pw")

	assert.True(t, handler.isSessionActive(context.Background(), "ws-1", "ses-unknown"),
		"an UNKNOWN anchor (zero time) must be KEPT — unknown is never evidence of staleness")
}
