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
	"sync"
	"sync/atomic"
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
	// bootFor, when set, answers /api/info with bootBody/bootCode (a 2.x
	// server's boot window) for that WALL-CLOCK span from the first hit,
	// then the steady infoBody/infoCode answer. Time-based, not
	// hit-counted, so the pins never race the resolver's poll cadence
	// on a loaded runner.
	bootFor   time.Duration
	bootBody  string
	bootCode  int
	bootOnce  sync.Once
	bootUntil time.Time

	activeHits int
	statusHits int
}

func (f *fakeGenerationBackend) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/info":
			f.bootOnce.Do(func() { f.bootUntil = time.Now().Add(f.bootFor) })
			if f.bootFor > 0 && time.Now().Before(f.bootUntil) {
				if f.bootCode != 0 {
					w.WriteHeader(f.bootCode)
					_, _ = w.Write([]byte("bootstrapping"))
					return
				}
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte(f.bootBody))
				return
			}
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
	// Fast resolver tunables: the production confirm window is 10s.
	op, oc, or := generationPollEvery, generationV1Confirm, generationV1ReverifyEvery
	generationPollEvery, generationV1Confirm, generationV1ReverifyEvery = 10*time.Millisecond, 150*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { generationPollEvery, generationV1Confirm, generationV1ReverifyEvery = op, oc, or })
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

const htmlShell = "<!doctype html><html><body>the web shell</body></html>"

// The 2026-12-27 e845e1d1 incident (design 0081 PR-5): a 2.5.1 server
// latched V1 for the process lifetime because the boot resolver took
// ONE boot-window answer as definitive. Each pin below is red against
// the pre-fix resolver.

func TestProbeServerGeneration_5xxIsNotAVerdict(t *testing.T) {
	backend := &fakeGenerationBackend{infoCode: http.StatusServiceUnavailable}
	withGenerationBackend(t, backend)
	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 2 * time.Second}}
	_, definitive := probeServerGeneration(context.Background(), client)
	require.False(t, definitive, "a 503 is the harness boot window — never a generation verdict")
}

func TestPinServerGeneration_BootWindowHTMLThen2xLatches2x(t *testing.T) {
	backend := &fakeGenerationBackend{bootFor: 50 * time.Millisecond, bootBody: htmlShell, infoBody: `{"version":"2.5.1","pid":1}`}
	withGenerationBackend(t, backend)
	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 2 * time.Second}}
	pinServerGenerationWhenKnown(context.Background(), client, nil)
	require.True(t, client.serverGenerationV2(), "boot-window HTML shorter than the confirm window must not latch V1")
	require.True(t, agentdServerGeneration.Load())
}

func TestPinServerGeneration_BootWindow503Then2xLatches2x(t *testing.T) {
	backend := &fakeGenerationBackend{bootFor: 50 * time.Millisecond, bootCode: http.StatusServiceUnavailable, infoBody: `{"version":"2.5.1","pid":1}`}
	withGenerationBackend(t, backend)
	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 2 * time.Second}}
	pinServerGenerationWhenKnown(context.Background(), client, nil)
	require.True(t, client.serverGenerationV2(), "a 503 boot window must not latch V1")
}

func TestResolveServerGeneration_V1LatchReverifiesTo2x(t *testing.T) {
	// HTML long enough to outlast the 150ms confirm window (V1 latches),
	// then the server answers 2.x JSON: the lifetime re-verify flips it.
	backend := &fakeGenerationBackend{bootFor: 400 * time.Millisecond, bootBody: htmlShell, infoBody: `{"version":"2.5.1","pid":1}`}
	withGenerationBackend(t, backend)
	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 2 * time.Second}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { resolveServerGeneration(ctx, client, nil, nil); close(done) }()
	require.Eventually(t, func() bool { return client.serverGenerationV2() && agentdServerGeneration.Load() },
		4*time.Second, 10*time.Millisecond, "a V1 latch must flip once /api/info answers 2.x JSON")
	<-done
}

func TestOCAskGeneration_V1EvidenceIsReprobed(t *testing.T) {
	backend := &fakeGenerationBackend{bootFor: 30 * time.Millisecond, bootBody: htmlShell, infoBody: `{"version":"2.5.1","pid":1}`}
	withGenerationBackend(t, backend)
	orig := askGenerationReprobeEvery
	askGenerationReprobeEvery = 20 * time.Millisecond
	t.Cleanup(func() { askGenerationReprobeEvery = orig })
	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 2 * time.Second}}
	g := newOCAskGeneration(client)
	require.False(t, g.v2(context.Background()), "the first (boot-window) answer reads V1")
	require.Eventually(t, func() bool { return g.v2(context.Background()) },
		2*time.Second, 10*time.Millisecond, "the ask-surface pin must re-probe a V1 verdict and converge on 2.x")
}

// #2540 follow-up: a pod that mis-latched V1 skipped the 2.x-only boot
// credential sweep (it gave up NotV2 at its 90s bound), so a stale
// empty-key row in opencode's DB survived. The re-verify's flip to 2.x
// must run the sweep; a pod that was 2.x from the start must not run it
// twice (the boot sweep already ran).
func TestResolveServerGeneration_FlipToV2RunsTheCredentialSweep(t *testing.T) {
	backend := &fakeGenerationBackend{bootFor: 400 * time.Millisecond, bootBody: htmlShell, infoBody: `{"version":"2.5.1","pid":1}`}
	withGenerationBackend(t, backend)
	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 2 * time.Second}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var swept atomic.Int32
	resolveServerGeneration(ctx, client, nil, func() {
		require.True(t, agentdServerGeneration.Load(), "the sweep runs only after the latch reads 2.x")
		swept.Add(1)
	})
	require.True(t, client.serverGenerationV2())
	require.Equal(t, int32(1), swept.Load(), "the V1→2.x flip must run the credential sweep exactly once")
}

func TestResolveServerGeneration_V2FromBootDoesNotRerunTheSweep(t *testing.T) {
	backend := &fakeGenerationBackend{infoBody: `{"version":"2.5.1","pid":1}`}
	withGenerationBackend(t, backend)
	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 2 * time.Second}}
	var swept atomic.Int32
	resolveServerGeneration(context.Background(), client, nil, func() { swept.Add(1) })
	require.True(t, client.serverGenerationV2())
	require.Zero(t, swept.Load(), "a clean 2.x boot already ran the boot sweep — no second run")
}
