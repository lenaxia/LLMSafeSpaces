// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// board_pending_client_test.go — the CachedBoardPendingClient contract
// (tsk-fuzzy-whistle-recants): authoritative counts inside the TTL, the
// 404-means-no-board decode, and — the load-bearing rule — a fetch failure
// NEVER serves a stale-empty answer (absence of evidence never decodes as
// "empty board": that decode is the 2026-12-15 suspend-the-pending-board
// incident in client form).

func boardPendingServer(t *testing.T, status int, body string, hits *int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		*hits++
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCachedBoardPending_FetchesAndCaches(t *testing.T) {
	var hits int
	srv := boardPendingServer(t, http.StatusOK,
		`{"total":6,"backlog":4,"inProgress":1,"reviewClaims":1,"pendingInput":0,"projects":2}`, &hits)
	c := NewCachedBoardPendingClient(srv.URL, "tok", 30*time.Second, nil)

	counts, ok := c.GetBoardPendingWork(context.Background(), "ws-1")
	require.True(t, ok)
	require.NotNil(t, counts)
	require.Equal(t, 6, counts.Total)
	require.Equal(t, 4, counts.Backlog)
	require.Equal(t, 1, counts.InProgress)
	require.Equal(t, 1, counts.ReviewClaims)
	require.Equal(t, 2, counts.Projects)

	counts2, ok := c.GetBoardPendingWork(context.Background(), "ws-1")
	require.True(t, ok)
	require.Same(t, counts, counts2, "a fresh cache hit must serve the same answer without a fetch")
	require.Equal(t, 1, hits, "inside the TTL there must be no second fetch")

	_, ok = c.GetBoardPendingWork(context.Background(), "ws-other")
	require.True(t, ok)
	require.Equal(t, 2, hits, "a different workspace is a different cache entry")
}

func TestCachedBoardPending_TTLExpiryRefetches(t *testing.T) {
	var hits int
	srv := boardPendingServer(t, http.StatusOK, `{"total":0,"projects":0}`, &hits)
	c := NewCachedBoardPendingClient(srv.URL, "", 5*time.Millisecond, nil)

	_, ok := c.GetBoardPendingWork(context.Background(), "ws-1")
	require.True(t, ok)
	time.Sleep(10 * time.Millisecond)
	_, ok = c.GetBoardPendingWork(context.Background(), "ws-1")
	require.True(t, ok)
	require.Equal(t, 2, hits, "a stale entry must refetch")
}

func TestCachedBoardPending_404MeansNoBoard(t *testing.T) {
	var hits int
	srv := boardPendingServer(t, http.StatusNotFound, `{"error":"not found"}`, &hits)
	c := NewCachedBoardPendingClient(srv.URL, "", time.Minute, nil)

	counts, ok := c.GetBoardPendingWork(context.Background(), "ws-1")
	require.True(t, ok, "404 decodes as 'board not wired in this build' — an authoritative EMPTY answer")
	require.NotNil(t, counts)
	require.True(t, counts.IsZero())
	require.Equal(t, 1, hits)
}

func TestCachedBoardPending_NeverServesStaleOnFailure(t *testing.T) {
	var hits int
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"total":0,"projects":0}`))
	}))
	t.Cleanup(srv.Close)
	// TTL 0: every consult is stale and refetches — the sequence walks the
	// answer from authoritative-empty into failure.
	c := NewCachedBoardPendingClient(srv.URL, "", 0, nil)

	counts, ok := c.GetBoardPendingWork(context.Background(), "ws-1")
	require.True(t, ok)
	require.True(t, counts.IsZero())

	status = http.StatusInternalServerError
	counts, ok = c.GetBoardPendingWork(context.Background(), "ws-1")
	require.False(t, ok, "a fetch failure must defer (ok=false), never serve the stale-empty answer")
	require.Nil(t, counts)
}

func TestCachedBoardPending_DisabledAndMalformed(t *testing.T) {
	c := NewCachedBoardPendingClient("", "", time.Minute, nil) // no baseURL = feature off
	_, ok := c.GetBoardPendingWork(context.Background(), "ws-1")
	require.False(t, ok, "an unwired client is not an empty-board answer")

	var nilClient *CachedBoardPendingClient
	_, ok = nilClient.GetBoardPendingWork(context.Background(), "ws-1")
	require.False(t, ok, "nil receiver must not panic and must not answer")
}

// TestCachedBoardPending_AuthTokenSent pins the X-Internal-Token header on
// the wire (the internal endpoints' only boundary besides network policy).
func TestCachedBoardPending_AuthTokenSent(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("X-Internal-Token")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"total":0}`))
	}))
	t.Cleanup(srv.Close)
	c := NewCachedBoardPendingClient(srv.URL, "sekret", time.Minute, nil)

	_, ok := c.GetBoardPendingWork(context.Background(), "ws-1")
	require.True(t, ok)
	require.Equal(t, "sekret", gotAuth)
}

// The idle-activity member decodes (tsk-visioned-toybox-restricts); an
// answer without it leaves Activity nil (a pre-activity API build).
func TestCachedBoardPending_DecodesIdleActivity(t *testing.T) {
	var hits int
	srv := boardPendingServer(t, http.StatusOK,
		`{"total":0,"activity":{"lastActivityAt":"2026-12-29T07:30:00Z","lastSessionFrameAt":"2026-12-29T07:30:00Z","liveClaims":2,"declaredWaits":1}}`, &hits)
	c := NewCachedBoardPendingClient(srv.URL, "tok", 30*time.Second, nil)

	counts, ok := c.GetBoardPendingWork(context.Background(), "ws-1")
	require.True(t, ok)
	require.True(t, counts.IsZero(), "activity never inflates the pending-work total")
	require.NotNil(t, counts.Activity)
	require.Equal(t, time.Date(2026, 12, 29, 7, 30, 0, 0, time.UTC), counts.Activity.LastActivityAt.UTC())
	require.Equal(t, 2, counts.Activity.LiveClaims)
	require.Equal(t, 1, counts.Activity.DeclaredWaits)

	srv2 := boardPendingServer(t, http.StatusOK, `{"total":0}`, &hits)
	counts, ok = NewCachedBoardPendingClient(srv2.URL, "tok", 30*time.Second, nil).GetBoardPendingWork(context.Background(), "ws-1")
	require.True(t, ok)
	require.Nil(t, counts.Activity)
}
