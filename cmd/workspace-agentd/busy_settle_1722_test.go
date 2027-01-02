// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// busy_settle_1722_test.go — #1722 (session shows busy after turn end;
// repro: long tool call aborted mid-turn). The abort's clear burst
// (session.error + session.status idle + session.idle, ~30ms) rides
// agentd's replay-less /event subscription; lost to a recycle gap it
// leaves the sessionStatusTracker busy FOREVER — no evidence settle
// exists on that path (only a generation change or the next turn's
// events re-settle it). The composition (cachedState) already RENDERS
// the truth (the authority overlay un-busies the row — #1574), but the
// tracker's own mark sticks, keeping the pod phantom-busy for
// restart gating (trackerHasBusyOrUnknown defers credential applies
// and suspends), the ops gauge, and the #1685 evidence clock. These
// pins make the render-time settle explicit: when the authority's
// single busy definition proves a session not-busy (no pending user
// ask, no registry floor), the tracker mark converges too.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newSettleTestClient serves the session list plus a scriptable
// live-turn registry (the #1672 busy floor input) on the 2.x wire:
// GET /api/session/active is presence-only — a present session is a
// live turn, whatever its entry's type word. A nil registry serves the
// route as 404 — unreadable, so neither the floor nor the ceiling
// (busy_source.go) takes part and the authority settle is pinned on
// its own.
func newSettleTestClient(t *testing.T, registry map[string]string, ids ...string) *OpenCodeClient {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/provider":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"id": "opencode"}}})
		case "/api/model":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"modelID": "m", "providerID": "opencode"}}})
		case "/api/session/active":
			if registry == nil {
				http.NotFound(w, r)
				return
			}
			active := map[string]map[string]string{}
			for id := range registry {
				active[id] = map[string]string{"type": "running"}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": active})
		case "/api/session":
			rows := make([]map[string]string, 0, len(ids))
			for _, id := range ids {
				rows = append(rows, map[string]string{"id": id})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": rows})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	origAddr := getAgentAddr()
	t.Cleanup(func() { setAgentAddr(origAddr) })
	setAgentAddr(server.URL)
	return &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
}

// TestCachedState_SettlesTrackerFromAuthorityIdleTruth: THE #1722
// tracker pin — the composition that already renders idle must also
// SETTLE the tracker's raw mark, so restart gating, the busy gauge,
// and the #1685 evidence clock stop carrying the fiction. RED on the
// pre-fix tree: the render flips, the tracker stays busy.
func TestCachedState_SettlesTrackerFromAuthorityIdleTruth(t *testing.T) {
	client := newSettleTestClient(t, nil, "s1", "s2")
	tracker := newSessionStatusTracker()
	tracker.set("s1", "busy") // the wedge: clear burst lost to an SSE gap
	tracker.set("s2", "busy") // a permission wait — the carve-out

	busyTruth := func() map[string]busyVerdict {
		return map[string]busyVerdict{
			"s1": {Busy: false, PendingUserAsk: false}, // turn observably finished
			"s2": {Busy: false, PendingUserAsk: true},  // user-blocked: NOT settled
		}
	}

	cache := &providerCache{}
	_, _, sessions, _ := cachedState(context.Background(), client, cache, tracker, busyTruth)
	byID := map[string]string{}
	for _, s := range sessions {
		byID[s.ID] = s.Status
	}
	assert.Equal(t, "idle", byID["s1"], "the render already converges (the #1574 overlay)")
	assert.Equal(t, "idle", byID["s2"], "the carve-out renders idle too (pending ask is its own signal)")

	// THE PIN: the tracker itself converges.
	assert.Equal(t, "idle", tracker.get("s1"),
		"#1722: the authority's idle truth must settle the tracker mark — else restart gating and the busy gauge carry the fiction forever")
	assert.Equal(t, "busy", tracker.get("s2"),
		"the permission-wait carve-out must NOT settle the tracker (user-blocked is not turn-end)")

	// The settle stamps observed-idle (#1672 r2): a stale registry
	// cannot re-busy the session on later renders.
	assert.True(t, tracker.observedIdleAfter("s1", time.Now().Add(-time.Minute)),
		"the settle is honest idle evidence — it must outrank a stale registry floor")
}

// TestCachedState_NoSettleUnderRegistryFloor: the floor's whole job is
// catching turns the event paths never saw (#1672) — while the registry
// floors a session busy, the tracker mark is NOT settled even if the
// authority currently derives not-busy (conservative: the floor is live
// truth, the projection may be behind).
func TestCachedState_NoSettleUnderRegistryFloor(t *testing.T) {
	client := newSettleTestClient(t, map[string]string{"s1": "busy"}, "s1") // present in the active map = a live turn
	tracker := newSessionStatusTracker()
	tracker.set("s1", "busy")

	busyTruth := func() map[string]busyVerdict {
		return map[string]busyVerdict{"s1": {Busy: false, PendingUserAsk: false}}
	}

	cache := &providerCache{}
	_, _, sessions, _ := cachedState(context.Background(), client, cache, tracker, busyTruth)
	require.Equal(t, "busy", sessions[0].Status, "the floor re-busies the render (the #1672 contract)")
	assert.Equal(t, "busy", tracker.get("s1"),
		"a registry-floored session must not have its tracker mark settled")
}

// TestCachedState_SettleRequiresAuthorityKnowledge: sessions the
// projection does not know keep the tracker's answer verbatim — the
// settle is an overlay convergence, never a blind wipe.
func TestCachedState_SettleRequiresAuthorityKnowledge(t *testing.T) {
	client := newSettleTestClient(t, nil, "s_unknown")
	tracker := newSessionStatusTracker()
	tracker.set("s_unknown", "busy")

	cache := &providerCache{}
	_, _, _, _ = cachedState(context.Background(), client, cache, tracker, func() map[string]busyVerdict {
		return map[string]busyVerdict{} // projection knows nothing
	})
	assert.Equal(t, "busy", tracker.get("s_unknown"),
		"projection-unknown sessions keep the tracker's answer (the fallback contract)")
}

// TestCachedState_SessionsOKSignal (#1821 piece 2 / #1848 r0 finding 4):
// a failed ListSessions fetch must leave the cached list
// NON-authoritative (sessionsOK=false) — the swallowed empty slice
// otherwise renders in statusz as an authoritative "no sessions" and
// the API's busy snapshot would clear latched busy off it. A
// successful fetch flips the signal true; the verdict survives cache
// hits (a failed refresh must not launder into OK via the TTL).
func TestCachedState_SessionsOKSignal(t *testing.T) {
	failSessions := int32(0) // 0 = ok, 1 = 500, 2 = 200-with-error-body (the status-blind path)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/provider":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"id": "opencode"}}})
		case "/api/model":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"modelID": "m", "providerID": "opencode"}}})
		case "/api/session/active":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{}})
		case "/api/session":
			if failSessions == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if failSessions == 2 {
				// #1848 r1 robustness: a non-2xx whose body decodes as an
				// empty page — a status-blind ListSessions would return an
				// authoritative-looking empty list.
				w.WriteHeader(http.StatusBadGateway)
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"id": "s1"}}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	origAddr := getAgentAddr()
	t.Cleanup(func() { setAgentAddr(origAddr) })
	setAgentAddr(server.URL)
	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}

	cache := &providerCache{}
	// #1848 r1: the status-blind shape first — a 502 body decoding as [].
	atomic.StoreInt32(&failSessions, 2)
	cache2 := &providerCache{}
	_, _, _, ok2 := cachedState(context.Background(), client, cache2, newSessionStatusTracker(), nil)
	assert.False(t, ok2, "a non-2xx ListSessions must read sessionsOK=false even when the body decodes as an empty page")

	atomic.StoreInt32(&failSessions, 1)
	_, _, sessions, ok := cachedState(context.Background(), client, cache, newSessionStatusTracker(), nil)
	assert.False(t, ok, "a failed ListSessions must read sessionsOK=false")
	assert.Empty(t, sessions, "the swallowed failure leaves the empty slice")

	// Recover: the next fetch succeeds (cache TTL expired by clock —
	// force it) and the signal flips true.
	atomic.StoreInt32(&failSessions, 0)
	cache.lastFetchedAt = time.Time{}
	_, _, sessions, ok = cachedState(context.Background(), client, cache, newSessionStatusTracker(), nil)
	assert.True(t, ok, "a successful ListSessions must read sessionsOK=true")
	assert.Len(t, sessions, 1)

	// Cache-hit path carries the verdict.
	_, _, _, ok = cachedState(context.Background(), client, cache, newSessionStatusTracker(), nil)
	assert.True(t, ok, "the cache hit carries the successful verdict")
}
