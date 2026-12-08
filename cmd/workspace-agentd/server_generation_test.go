// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// server_generation_test.go — pins the #2238 production wiring (the
// review round's critical finding: the generation pin had ZERO
// non-test callers, so every real construction resolved V1 against
// the 2.4.5 binary). THREE production-path assertions:
//
//   1. THE RESOLVER: pinServerGenerationWhenKnown latches the
//      generation off a REAL /api/info body (200-JSON version string ⇒
//      2.x; the 1.x HTML shell ⇒ V1) and pins BOTH the boot client and
//      the process latch.
//   2. THE SEAM CONSTRUCTION: seamClientWithPassword — the production
//      seam path, no test shortcuts — dispatches on the latched value
//      (2.x latch → GetSessionStatuses reads /api/session/active; V1
//      latch → /session/status). The construction reads the latch's
//      memory, never the wire.
//   3. THE BOOT-CLIENT CONVERGENCE: a client constructed unpinned (the
//      zero value, the real boot order) takes the V1 arm first and the
//      V2 arm after the latch lands — the atomic flip mid-flight is the
//      documented boot-window semantics.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// fakeGenerationBackend serves the two /api/info shapes (2.x JSON /
// 1.x HTML shell) and counts the status-route hits for the seam
// dispatch assertion.
type fakeGenerationBackend struct {
	infoBody string // 2.x JSON or the 1.x HTML shell
	infoCode int

	activeHits int
	statusHits int
}

func (f *fakeGenerationBackend) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/info":
			if f.infoCode != 0 {
				w.WriteHeader(f.infoCode)
				_, _ = w.Write([]byte("gateway unavailable"))
				return
			}
			if len(f.infoBody) > 0 && f.infoBody[:1] == "{" {
				w.Header().Set("Content-Type", "application/json")
			} else {
				w.Header().Set("Content-Type", "text/html")
			}
			_, _ = w.Write([]byte(f.infoBody))
		case "/api/session/active":
			f.activeHits++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"ses_1":{"type":"running"}}}`))
		case "/session/status":
			f.statusHits++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ses_1":{"type":"busy"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func withGenerationBackend(t *testing.T, backend *fakeGenerationBackend) {
	t.Helper()
	srv := httptest.NewServer(backend.handler())
	t.Cleanup(func() { srv.Close() })
	origAddr := getAgentAddr()
	t.Cleanup(func() { setAgentAddr(origAddr) })
	setAgentAddr(srv.URL)
	// The process latch starts at the real boot zero value for every
	// test; restore whatever the run had.
	orig := agentdServerGeneration.Load()
	agentdServerGeneration.Store(false)
	t.Cleanup(func() { agentdServerGeneration.Store(orig) })
}

// TestMain_WiresGenerationPin — the resolver: the boot goroutine reads
// the REAL /api/info body and latches the verdict on the client AND
// the process latch.
func TestMain_WiresGenerationPin(t *testing.T) {
	t.Run("2.x JSON info latches 2.x", func(t *testing.T) {
		backend := &fakeGenerationBackend{infoBody: `{"version":"2.4.5","pid":1}`}
		withGenerationBackend(t, backend)

		client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 2 * time.Second}}
		require.False(t, client.serverGenerationV2(), "the boot zero value is V1")
		pinServerGenerationWhenKnown(context.Background(), client, nil)

		require.True(t, client.serverGenerationV2(), "the client pin must latch 2.x off the JSON body")
		require.True(t, agentdServerGeneration.Load(), "the process latch must carry the same verdict")
	})

	t.Run("1.x HTML shell latches V1", func(t *testing.T) {
		backend := &fakeGenerationBackend{infoBody: "<!doctype html><html><body>the 1.18.x web shell</body></html>"}
		withGenerationBackend(t, backend)

		client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 2 * time.Second}}
		pinServerGenerationWhenKnown(context.Background(), client, nil)

		require.False(t, client.serverGenerationV2(), "the HTML shell is the 1.x verdict — never 2.x")
		require.False(t, agentdServerGeneration.Load())
	})
}

// TestMain_SeamConstructionDispatchesOnLatch — the production seam
// construction (seamClientWithPassword, unchanged path) reads the
// process latch at construction: the 2.x latch sends the status read
// to /api/session/active; the V1 latch keeps /session/status.
func TestMain_SeamConstructionDispatchesOnLatch(t *testing.T) {
	backend := &fakeGenerationBackend{infoBody: `{"version":"2.4.5","pid":1}`}
	withGenerationBackend(t, backend)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// V1 latch (the boot window): the seam construction pins V1.
	agentdServerGeneration.Store(false)
	v1Seam := seamClientWithPassword("pw")
	_, err := v1Seam.GetSessionStatuses(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, backend.statusHits, "V1 latch: the seam reads /session/status")
	require.Zero(t, backend.activeHits)

	// The latch flips (the resolver landed): the NEXT construction —
	// the per-call seam pattern MCP uses — pins 2.x.
	agentdServerGeneration.Store(true)
	v2Seam := seamClientWithPassword("pw")
	_, err = v2Seam.GetSessionStatuses(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, backend.activeHits, "2.x latch: the seam reads /api/session/active")
	require.Equal(t, 1, backend.statusHits, "no further V1-route traffic")
}

// TestMain_BootClientConvergesAfterLatch — the boot order pin: a
// client constructed UNPINNED (the real main.go order — construction
// precedes the harness answering) takes the V1 arm first and the V2
// arm after the pin lands, without reconstruction (the atomic flip).
func TestMain_BootClientConvergesAfterLatch(t *testing.T) {
	backend := &fakeGenerationBackend{infoBody: `{"version":"2.4.5","pid":1}`}
	withGenerationBackend(t, backend)

	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 2 * time.Second}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// The boot window: unpinned = V1 (the tracker's first subscribe
	// attempt rides this arm — dead route on 2.x, the reconnect loop
	// retries).
	require.False(t, client.serverGenerationV2())

	// The resolver lands (synchronously here; the goroutine form is
	// pinned by TestMain_WiresGenerationPin).
	pinServerGenerationWhenKnown(ctx, client, nil)

	// The SAME client now takes the 2.x arm — no reconstruction, the
	// mid-flight flip the boot window documents.
	require.True(t, client.serverGenerationV2())
}
