// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// agent_reload_pi_test.go — issue #2174 (parent #2164 scope 6) pins:
// the reload handler's harness-keyed arms. On a pi pod the harness
// port is the supervise-pi bridge (only /v1/pi/*), so the opencode
// dispose probe 404s and EVERY credential reload reported 502
// dispose_failed even though the pi writer's apply had landed — the
// API dispatches here on resync (api/internal/handlers/agent_reload.go,
// the "Dispatch to agentd" leg).
//
// The pi arm is the recorded piSupervisorProc.Restart ruling applied to
// reload: children read config at spawn, the ConfigWriter apply IS the
// delivery — no instance cache exists to dispose. Born-red at HEAD
// (pre-#2174 the handler had one arm): a POST on pi wiring returned
// 502 dispose_failed here (nothing opencode-shaped listens on the test
// host's harness port — the bridge on a real pi pod). The opencode
// arm's dead-dispose 502 is pinned as PRESERVED semantics.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// TestAgentReloadHandler_PiHarness_NoDisposeProbe_Returns200 is the
// born-red acceptance pin: a credential resync dispatch on a pi wiring
// completes without dispose_failed. Nothing opencode-shaped is
// listening on the harness port in this environment (on a real pi pod
// the bridge would 404 the probe) — a 200 here proves the pi arm never
// issues the probe.
func TestAgentReloadHandler_PiHarness_NoDisposeProbe_Returns200(t *testing.T) {
	handler := agentReloadHandler(zaptest.NewLogger(t), "pi", "test-pw")

	req := httptest.NewRequest(http.MethodPost, "/v1/agent/reload", nil)
	req.Header.Set("Authorization", "Basic "+basicAuth("test-pw"))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "pi reload must report success (the apply already landed), body=%s", rec.Body.String())

	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "pi", body["harness"], "the response names its arm")
	assert.Equal(t, false, body["disposed"], "pi has no instance dispose — the answer must not claim one")
}

// TestAgentReloadHandler_PiHarness_RequiresAuth pins #848 on the pi
// arm: the reload route is a disruption primitive; the no-op arm stays
// behind the Basic gate (the disruption surface is not widened).
func TestAgentReloadHandler_PiHarness_RequiresAuth(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/agent/reload", nil)
	rec := httptest.NewRecorder()
	agentReloadHandler(zaptest.NewLogger(t), "pi", "test-pw")(rec, req)

	require.Equal(t, http.StatusUnauthorized, rec.Code, "unauthenticated pi reload must be rejected")
	require.Equal(t, `Basic realm="agentd"`, rec.Header().Get("WWW-Authenticate"))
}

// TestAgentReloadHandler_PiHarness_MethodNotPost_405 pins the method
// gate on the pi arm (parity with the opencode arm's 405).
func TestAgentReloadHandler_PiHarness_MethodNotPost_405(t *testing.T) {
	handler := agentReloadHandler(zaptest.NewLogger(t), "pi", "test-pw")
	for _, m := range []string{http.MethodGet, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		req := httptest.NewRequest(m, "/v1/agent/reload", nil)
		req.Header.Set("Authorization", "Basic "+basicAuth("test-pw"))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusMethodNotAllowed, rec.Code, "method %s", m)
	}
}

// TestAgentReloadHandler_OpencodeHarness_DeadDispose_502 pins the
// opencode arm's preserved semantics: a dispose failure (nothing
// listening on the harness port — the pre-#2174 behavior every pi pod
// hit) still surfaces as 502 dispose_failed. The opencode arm is
// byte-identical to pre-#2174.
func TestAgentReloadHandler_OpencodeHarness_DeadDispose_502(t *testing.T) {
	handler := agentReloadHandler(zaptest.NewLogger(t), "", "test-pw")

	req := httptest.NewRequest(http.MethodPost, "/v1/agent/reload", nil)
	req.Header.Set("Authorization", "Basic "+basicAuth("test-pw"))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadGateway, rec.Code, "opencode wiring keeps the dead-dispose 502, body=%s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), "dispose failed", "the error names the dispose leg")
}
