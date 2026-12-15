// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// US-22.1 — process-only liveness for /v1/healthz.
//
// These tests pin the contract: /v1/healthz must answer from in-process state
// only and never depend on opencode's responsiveness. Worklog 0096 documented
// the failure mode the redesign fixes — when opencode is busy under SSE load,
// the kubelet liveness probe cascades to "kill the pod" within ~3 minutes
// even though agentd itself is fine.

// TestHealthzHandler_ReturnsHealthyWithoutOpencode asserts the canonical
// happy path: handler runs, response is 200, body shape matches
// agentd.HealthzResponse, healthy=true, version=buildVersion, uptime
// reflects the supplied startedAt.
func TestHealthzHandler_ReturnsHealthyWithoutOpencode(t *testing.T) {
	startedAt := time.Now().Add(-42 * time.Second)
	handler := healthzHandler(startedAt, "", nil, nil, nil, nil, nil, nil, nil)

	req := httptest.NewRequest("GET", "/v1/healthz", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))

	var resp agentd.HealthzResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.True(t, resp.Healthy, "process-only liveness must always report healthy when the handler runs")
	assert.Equal(t, buildVersion, resp.Version, "version must be the workspace-agentd build version")
	assert.Equal(t, buildCommit, resp.CommitSHA, "commit_sha must surface the build commit (incident 2026-08-15: deployed code was untraceable)")
	assert.Equal(t, buildTime, resp.BuildTime, "build_time must surface the build timestamp")
	assert.GreaterOrEqual(t, resp.UptimeSeconds, 42, "uptime must reflect time since startedAt")
	assert.Less(t, resp.UptimeSeconds, 60, "uptime must not be unreasonably large")
}

// TestHealthzHandler_NeverCallsOpencode is the central contract test. The
// handler must NOT make any HTTP calls to opencode. We verify this by
// pointing agentAddr at a server that fails the test if it receives any
// request, then exercising the handler.
func TestHealthzHandler_NeverCallsOpencode(t *testing.T) {
	var opencodeCallCount int32
	opencodeMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&opencodeCallCount, 1)
		t.Errorf("opencode received unexpected request to %s — /v1/healthz must not call opencode", r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer opencodeMock.Close()

	origAddr := getAgentAddr()
	defer func() { setAgentAddr(origAddr) }()
	setAgentAddr(opencodeMock.URL)

	handler := healthzHandler(time.Now(), "", nil, nil, nil, nil, nil, nil, nil)

	req := httptest.NewRequest("GET", "/v1/healthz", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, int32(0), atomic.LoadInt32(&opencodeCallCount),
		"opencode must receive zero requests from /v1/healthz; got %d",
		atomic.LoadInt32(&opencodeCallCount))
}

// TestHealthzHandler_LatencyUnderOpencodeStarvation is the regression test
// for the worklog 0096 incident class. We make the opencode mock hang for
// 30 seconds; the handler must still return < 100ms because it doesn't
// touch opencode.
func TestHealthzHandler_LatencyUnderOpencodeStarvation(t *testing.T) {
	opencodeMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(30 * time.Second) // hang
	}))
	defer opencodeMock.Close()

	origAddr := getAgentAddr()
	defer func() { setAgentAddr(origAddr) }()
	setAgentAddr(opencodeMock.URL)

	handler := healthzHandler(time.Now(), "", nil, nil, nil, nil, nil, nil, nil)

	const probes = 50
	maxLatency := time.Duration(0)
	for i := 0; i < probes; i++ {
		req := httptest.NewRequest("GET", "/v1/healthz", nil)
		rec := httptest.NewRecorder()
		start := time.Now()
		handler.ServeHTTP(rec, req)
		elapsed := time.Since(start)
		assert.Equal(t, http.StatusOK, rec.Code)
		if elapsed > maxLatency {
			maxLatency = elapsed
		}
	}
	assert.Less(t, maxLatency, 100*time.Millisecond,
		"max latency over %d probes was %v; should be < 100ms even when opencode hangs", probes, maxLatency)
}

// TestHealthzHandler_ConcurrentRequestsAreRaceFree asserts the handler is
// safe to run from many goroutines simultaneously (which is exactly what
// kubelet + the controller's frequent probe + arbitrary diagnostic clients
// produce in practice). Run with -race to catch data races.
func TestHealthzHandler_ConcurrentRequestsAreRaceFree(t *testing.T) {
	handler := healthzHandler(time.Now(), "", nil, nil, nil, nil, nil, nil, nil)

	const concurrent = 100
	var wg sync.WaitGroup
	wg.Add(concurrent)
	for i := 0; i < concurrent; i++ {
		go func() {
			defer wg.Done()
			req := httptest.NewRequest("GET", "/v1/healthz", nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("expected 200, got %d", rec.Code)
			}
		}()
	}
	wg.Wait()
}

// TestHealthzHandler_IgnoresRequestBodyAndMethod asserts the handler is
// liberal in what it accepts: kubelet uses GET, but stricter test
// fixtures may probe with POST or with a body. The handler should
// respond identically.
func TestHealthzHandler_IgnoresRequestBodyAndMethod(t *testing.T) {
	handler := healthzHandler(time.Now(), "", nil, nil, nil, nil, nil, nil, nil)

	for _, method := range []string{"GET", "POST", "HEAD", "PUT", "DELETE"} {
		t.Run(method, func(t *testing.T) {
			req := httptest.NewRequest(method, "/v1/healthz", nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			assert.Equal(t, http.StatusOK, rec.Code)
		})
	}
}

// TestHealthzHandler_UptimeAdvances asserts uptime is monotonically advancing
// and reflects real wall-clock from startedAt. Two calls separated by 1.1s
// must show uptime advancing by at least 1 second.
func TestHealthzHandler_UptimeAdvances(t *testing.T) {
	startedAt := time.Now()
	handler := healthzHandler(startedAt, "", nil, nil, nil, nil, nil, nil, nil)

	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, httptest.NewRequest("GET", "/v1/healthz", nil))
	var resp1 agentd.HealthzResponse
	require.NoError(t, json.Unmarshal(rec1.Body.Bytes(), &resp1))

	time.Sleep(1100 * time.Millisecond)

	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, httptest.NewRequest("GET", "/v1/healthz", nil))
	var resp2 agentd.HealthzResponse
	require.NoError(t, json.Unmarshal(rec2.Body.Bytes(), &resp2))

	assert.GreaterOrEqual(t, resp2.UptimeSeconds, resp1.UptimeSeconds+1,
		"uptime must advance: first=%d, second=%d", resp1.UptimeSeconds, resp2.UptimeSeconds)
}

// TestHealthzHandler_DoesNotConstructOpenCodeClient is a defensive test
// asserting the implementation does not even hold a reference to an
// OpenCodeClient. We accomplish this by passing nil and verifying the
// handler still works. If the implementation regresses to depend on a
// client, this test fails with a nil pointer panic.
func TestHealthzHandler_DoesNotConstructOpenCodeClient(t *testing.T) {
	// healthzHandler takes (startedAt time.Time). It MUST NOT take an
	// *OpenCodeClient. If a future change adds the dependency, the
	// signature changes and this test fails to compile — also acceptable.
	handler := healthzHandler(time.Now(), "", nil, nil, nil, nil, nil, nil, nil)
	require.NotNil(t, handler)

	req := httptest.NewRequest("GET", "/v1/healthz", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code)
}

// === Benchmark — establishes the < 100ms p99 SLO empirically.
// Run with: go test -bench=BenchmarkHealthzHandler -benchtime=5s
// ./cmd/workspace-agentd/

func BenchmarkHealthzHandler(b *testing.B) {
	handler := healthzHandler(time.Now(), "", nil, nil, nil, nil, nil, nil, nil)
	req := httptest.NewRequest("GET", "/v1/healthz", nil)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
	}
}

// TestHealthzHandler_ContextCancellationIgnored verifies the handler does
// not consult ctx (it has no opencode call to cancel, no goroutine to
// cancel). A canceled context must still produce a 200 response.
func TestHealthzHandler_ContextCancellationIgnored(t *testing.T) {
	handler := healthzHandler(time.Now(), "", nil, nil, nil, nil, nil, nil, nil)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already canceled

	req := httptest.NewRequestWithContext(ctx, "GET", "/v1/healthz", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code,
		"healthz must not consult ctx — cancellation has no meaning for a process-only check")
}

// TestHealthzHandler_ResponseShapeIsExactlyAgentdHealthzResponse asserts
// the JSON body has exactly the documented fields and no extras.
// Any new fields require coordinated updates in pkg/agentd/types.go and
// downstream consumers (kubelet, controller's probe).
//
// commit_sha and build_time were added 2026-08-15 (incident follow-up): a
// devel hash build stamped with a release VERSION was indistinguishable
// from the real release, making deployed-code identification require
// binary disassembly. Un-stamped builds report "unknown" (pkg/version
// defaults); the omitempty tags are inert by design.
func TestHealthzHandler_ResponseShapeIsExactlyAgentdHealthzResponse(t *testing.T) {
	handler := healthzHandler(time.Now(), "", nil, nil, nil, nil, nil, nil, nil)

	req := httptest.NewRequest("GET", "/v1/healthz", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	var raw map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &raw))

	assert.ElementsMatch(t, []string{"healthy", "version", "uptime_seconds", "delivery", "commit_sha", "build_time"},
		keys(raw), "response must contain exactly the six documented fields")
}

func keys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestHealthzHandler_BurstThroughput asserts the handler can sustain a
// high request rate without leaking goroutines. This is a regression
// test for the implicit assumption that /v1/healthz is essentially free.
func TestHealthzHandler_BurstThroughput(t *testing.T) {
	handler := healthzHandler(time.Now(), "", nil, nil, nil, nil, nil, nil, nil)

	const requests = 10_000
	deadline := time.Now().Add(2 * time.Second)
	var processed atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < requests; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest("GET", "/v1/healthz", nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code == http.StatusOK {
				processed.Add(1)
			}
		}()
	}
	wg.Wait()
	assert.LessOrEqual(t, time.Now().UnixNano(), deadline.UnixNano(),
		fmt.Sprintf("expected to process %d requests within 2s; processed=%d", requests, processed.Load()))
	assert.Equal(t, int64(requests), processed.Load())
}

// TestHealthzHandler_SurfacesModelResolutionWarning pins the user-warning
// pipeline for the 2026-08-16 unresolvable-default-model incident: the
// materialize subcommand writes a warning marker beside agent-config.json;
// healthz must surface it so the controller can relay it into the
// AgentHealthy condition the frontend renders. A read failure or absent
// marker must yield NO warnings (liveness is unaffected).
func TestHealthzHandler_SurfacesModelResolutionWarning(t *testing.T) {
	dir := t.TempDir()
	warnPath := modelResolutionWarningPath(dir)

	t.Run("marker present", func(t *testing.T) {
		require.NoError(t, os.WriteFile(warnPath, []byte(`{"defaultModel":"deepseek-v4-flash-free"}`), 0o600))
		handler := healthzHandler(time.Now(), warnPath, nil, nil, nil, nil, nil, nil, nil)

		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/healthz", nil))

		var resp agentd.HealthzResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		require.Len(t, resp.Warnings, 1)
		assert.Contains(t, resp.Warnings[0], "deepseek-v4-flash-free",
			"warning must name the unavailable model")
		assert.True(t, resp.Healthy, "warning is observability, never a liveness failure")
	})

	t.Run("marker absent", func(t *testing.T) {
		handler := healthzHandler(time.Now(), filepath.Join(dir, "nonexistent.json"), nil, nil, nil, nil, nil, nil, nil)

		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/healthz", nil))

		var resp agentd.HealthzResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		assert.Empty(t, resp.Warnings)
		assert.True(t, resp.Healthy)
	})

	t.Run("marker corrupt", func(t *testing.T) {
		require.NoError(t, os.WriteFile(warnPath, []byte("not-json"), 0o600))
		handler := healthzHandler(time.Now(), warnPath, nil, nil, nil, nil, nil, nil, nil)

		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/healthz", nil))

		var resp agentd.HealthzResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		assert.Empty(t, resp.Warnings, "corrupt marker degrades to no-warning, not an error")
		assert.True(t, resp.Healthy)
	})
}

// TestModelResolutionWarning_RoundTrip pins that the marker written by the
// materialize subcommand parses back through the health-endpoint renderer
// with the exact model name intact (PR #909 review round: the two shapes
// were previously pinned only by divergent literals in separate tests).
func TestModelResolutionWarning_RoundTrip(t *testing.T) {
	dir := t.TempDir()
	warnPath := modelResolutionWarningPath(dir)
	writeModelResolutionWarning(warnPath, "deepseek-v4-flash-free")

	warnings := modelResolutionWarnings(warnPath)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], `"deepseek-v4-flash-free"`,
		"the written model name must survive the write→read round trip quoted")
	assert.NotContains(t, warnings[0], ";",
		"warning copy must never contain semicolons — the API splits the structured suffix on \"; \"")
}

// TestHealthzHandler_DeliveryCapabilityMarker pins the US-70.5
// fleet-version evidence: this build reports delivery="v2" (the
// conditional-pull stack). Pre-US-70.2 runtimes omit the field — a
// fleet scrape over healthz counts them directly. The marker is a
// capability statement only; it must never grow into a convergence
// signal (secretsreconcile still judges from spawned_rev).
func TestHealthzHandler_DeliveryCapabilityMarker(t *testing.T) {
	handler := healthzHandler(time.Now(), "", nil, nil, nil, nil, nil, nil, nil)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/healthz", nil))

	var resp agentd.HealthzResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, agentd.DeliveryCapability, resp.Delivery)
	assert.Equal(t, "v2", resp.Delivery, "the capability constant must stay the v2 marker")
}

// TestHealthz_RendersLegacyScrubSlice (US-72.6, r3): a non-nil
// legacyScrub snapshot must actually RENDER in /v1/healthz's JSON — the
// surface the controller's LegacyKeysScrubbed mirror polls.
func TestHealthz_RendersLegacyScrubSlice(t *testing.T) {
	snap := func() *agentd.LegacyScrubHealth {
		return &agentd.LegacyScrubHealth{RanAt: 1758518400, AuthKeysRemoved: 2, ConfigKeysRemoved: 1}
	}
	handler := healthzHandler(time.Now(), "", nil, nil, nil, snap, nil, nil, nil)
	rec := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodGet, "/v1/healthz", nil)
	handler(rec, req)

	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	slice, ok := body["legacyScrub"].(map[string]any)
	require.True(t, ok, "the legacyScrub slice must render: %s", rec.Body.String())
	assert.InDelta(t, float64(2), slice["authKeysRemoved"], 0)
	assert.InDelta(t, float64(1), slice["configKeysRemoved"], 0)

	// And the nil case OMITS the field (a flag-off pod).
	handler2 := healthzHandler(time.Now(), "", nil, nil, nil, nil, nil, nil, nil)
	rec2 := httptest.NewRecorder()
	handler2(rec2, req)
	var body2 map[string]any
	require.NoError(t, json.Unmarshal(rec2.Body.Bytes(), &body2))
	assert.NotContains(t, body2, "legacyScrub", "nil snapshot omits the field")
}

// TestHealthzRoute_PiMarkerCoordinate pins the 2026-12-05 incident's
// reader half: on a pi workspace the healthz route must read the
// model-resolution-warning marker from the pi agent dir (the pi
// ConfigWriter's dir-relative default) — not the opencode
// agent-config coordinate. Writer and reader must derive identically
// wherever the controller mounts the agent dir.
func TestHealthzRoute_PiMarkerCoordinate(t *testing.T) {
	piDir := t.TempDir()
	ocDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(ocDir, "agent-config.json"), []byte("{}"), 0o640))
	require.NoError(t, os.WriteFile(filepath.Join(piDir, "model-resolution-warning.json"), []byte(`{"defaultModel":"pi-ghost-model"}`), 0o600))

	t.Run("pi reads the pi agent dir marker", func(t *testing.T) {
		t.Setenv("AGENTD_HARNESS", "pi")
		t.Setenv("LLMSAFESPACES_PI_AGENT_DIR", piDir)
		t.Setenv("LLMSAFESPACES_AGENT_CONFIG_PATH", filepath.Join(ocDir, "agent-config.json"))

		rec := httptest.NewRecorder()
		healthzRoute(serverDeps{startedAt: time.Now()}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/healthz", nil))

		var resp agentd.HealthzResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		require.Len(t, resp.Warnings, 1, "the pi marker must surface: %s", rec.Body.String())
		assert.Contains(t, resp.Warnings[0], "pi-ghost-model")
	})

	t.Run("opencode keeps the agent-config coordinate", func(t *testing.T) {
		t.Setenv("AGENTD_HARNESS", "")
		t.Setenv("LLMSAFESPACES_PI_AGENT_DIR", piDir)
		t.Setenv("LLMSAFESPACES_AGENT_CONFIG_PATH", filepath.Join(ocDir, "agent-config.json"))

		rec := httptest.NewRecorder()
		healthzRoute(serverDeps{startedAt: time.Now()}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/healthz", nil))

		var resp agentd.HealthzResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		assert.Empty(t, resp.Warnings, "the pi-side marker must not leak into the opencode coordinate")
	})
}
