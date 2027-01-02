// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// session_tracker_connected_test.go — pins for the SECOND race the
// 2026-12-24 credential-auth incident exposed: subscribe() runs as an
// independent background goroutine with its own 2s-30s reconnect
// backoff, started roughly concurrently with opencode's own process
// launch. Before WaitConnected existed, nothing let a caller
// (startBootTurnReplay) know whether the SSE stream had actually
// opened, so a resumed turn's failure event emitted before the first
// successful connection was silently lost — never observed by
// turnResumeSup.Observe, the SAME self-heal path that already works
// correctly for this exact failure class at steady-state runtime.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPin_SSEConnected_FiresOnFirstSuccessfulConnect: the common case
// — connectAndRead succeeds — must close the connected channel so a
// concurrent WaitConnected caller unblocks promptly.
func TestPin_SSEConnected_FiresOnFirstSuccessfulConnect(t *testing.T) {
	var rec trackerWireRecorder
	srv := serveSSE(t, &rec, "data: {\"type\":\"session.status\",\"properties\":{\"sessionID\":\"ses_x\",\"status\":{\"type\":\"idle\"}}}\n\n")
	defer srv.Close()
	pinAgentAddr(t, srv)

	client := &OpenCodeClient{password: "pw", client: srv.Client()}
	tracker := newSessionStatusTracker()

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- tracker.WaitConnected(context.Background())
	}()

	require.NoError(t, tracker.connectAndRead(context.Background(), client))

	select {
	case err := <-waitDone:
		assert.NoError(t, err, "WaitConnected must return nil once the stream opened")
	case <-time.After(2 * time.Second):
		t.Fatal("WaitConnected did not unblock after a successful connectAndRead")
	}
}

// TestPin_SSEConnected_TimesOutWhenNeverConnected: the race's actual
// shape — the stream never opens within the caller's bound (opencode
// still refusing connections) — WaitConnected must return the ctx
// error, not hang.
func TestPin_SSEConnected_TimesOutWhenNeverConnected(t *testing.T) {
	tracker := newSessionStatusTracker()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	err := tracker.WaitConnected(ctx)
	require.Error(t, err, "a tracker that never connects must not report success")
	assert.ErrorIs(t, err, context.DeadlineExceeded)
}

// TestPin_SSEConnected_AlreadyConnectedReturnsImmediately: a
// WaitConnected call made AFTER the first successful connect (the
// steady-state case — most boots are not mid-race) must return
// immediately rather than block on a channel that's already closed.
func TestPin_SSEConnected_AlreadyConnectedReturnsImmediately(t *testing.T) {
	var rec trackerWireRecorder
	srv := serveSSE(t, &rec, "data: {\"type\":\"session.status\",\"properties\":{\"sessionID\":\"ses_y\",\"status\":{\"type\":\"idle\"}}}\n\n")
	defer srv.Close()
	pinAgentAddr(t, srv)

	client := &OpenCodeClient{password: "pw", client: srv.Client()}
	tracker := newSessionStatusTracker()
	require.NoError(t, tracker.connectAndRead(context.Background(), client))

	start := time.Now()
	err := tracker.WaitConnected(context.Background())
	elapsed := time.Since(start)

	require.NoError(t, err)
	assert.Less(t, elapsed, 100*time.Millisecond, "a post-connect wait must not block")
}

// TestPin_SSEConnected_OnlyFiresOnceAcrossReconnects: sync.Once must
// hold across multiple connectAndRead calls (the real subscribe()
// loop's reconnect churn) — a second successful connect must not
// panic on a double-close and must not re-signal callers who already
// observed the first connect (the point is "has it EVER connected",
// not "is it connected right now").
func TestPin_SSEConnected_OnlyFiresOnceAcrossReconnects(t *testing.T) {
	var rec trackerWireRecorder
	srv := serveSSE(t, &rec, "data: {\"type\":\"session.status\",\"properties\":{\"sessionID\":\"ses_z\",\"status\":{\"type\":\"idle\"}}}\n\n")
	defer srv.Close()
	pinAgentAddr(t, srv)

	client := &OpenCodeClient{password: "pw", client: srv.Client()}
	tracker := newSessionStatusTracker()

	require.NoError(t, tracker.connectAndRead(context.Background(), client))
	require.NoError(t, tracker.WaitConnected(context.Background()))

	// Second connection (the loop's reconnect behavior) must not panic
	// on close-of-closed-channel.
	assert.NotPanics(t, func() {
		_ = tracker.connectAndRead(context.Background(), client)
	})
	require.NoError(t, tracker.WaitConnected(context.Background()))
}

// TestPin_SSEConnected_MultipleWaitersAllUnblock: the boot sequence
// is not the channel's only conceivable reader — confirm close()
// (not a single-value send) correctly wakes every concurrent waiter.
func TestPin_SSEConnected_MultipleWaitersAllUnblock(t *testing.T) {
	var rec trackerWireRecorder
	srv := serveSSE(t, &rec, "data: {\"type\":\"session.status\",\"properties\":{\"sessionID\":\"ses_w\",\"status\":{\"type\":\"idle\"}}}\n\n")
	defer srv.Close()
	pinAgentAddr(t, srv)

	client := &OpenCodeClient{password: "pw", client: srv.Client()}
	tracker := newSessionStatusTracker()

	const waiters = 5
	var wg sync.WaitGroup
	results := make([]error, waiters)
	for i := range waiters {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx] = tracker.WaitConnected(context.Background())
		}(i)
	}

	require.NoError(t, tracker.connectAndRead(context.Background(), client))

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("not every waiter unblocked")
	}
	for i, err := range results {
		assert.NoError(t, err, "waiter %d", i)
	}
}

// TestPin_SSEConnected_FailedConnectNeverFiresTheSignal: a
// connectAndRead that fails before reaching HTTP 200 (connection
// refused — opencode not listening yet, the real pre-boot-replay
// state) must NOT close connected. Confirms the signal fires on the
// real "stream opened" moment, not merely "connectAndRead was
// called".
func TestPin_SSEConnected_FailedConnectNeverFiresTheSignal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	pinAgentAddr(t, srv)

	client := &OpenCodeClient{password: "pw", client: srv.Client()}
	tracker := newSessionStatusTracker()

	err := tracker.connectAndRead(context.Background(), client)
	require.Error(t, err, "a 503 must be reported as a connection failure")

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	waitErr := tracker.WaitConnected(ctx)
	assert.Error(t, waitErr, "a failed connect attempt must never have closed the connected channel")
}
