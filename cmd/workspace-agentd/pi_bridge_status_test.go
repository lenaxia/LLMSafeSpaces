// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_bridge_status_test.go — issue #2174 (parent #2164 scope 6) pins
// for the bridge's GET /v1/pi/status route: the API server's
// status-checker arm reads the supervisor's LIVE harness-status
// snapshot here (the control socket's harness_status surface is
// loopback-only; the bridge is the pod's reachable port), projected
// to the session→status map the drain leg consumes. Pins: live truth
// (a mutation between reads is visible on the next read), the
// busy/idle vocabulary, and the route riding the bridge's existing
// fail-closed Basic gate.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

func piStatusBridgeRig(t *testing.T) (*piBridge, http.Handler) {
	t.Helper()
	withTestLogger(t)
	fixture := t.TempDir()
	cfg := piFakeBaseConfig(t, fixture)
	agg := newPiStateAggregator()
	sup := &piSupervisor{
		log:       zap.NewNop(),
		policy:    newProcessPerSessionPolicy(cfg, zap.NewNop(), agg),
		agg:       agg,
		cfg:       cfg,
		pollEvery: time.Hour,
	}
	b := newPiBridge(sup, "test-bridge-pw")
	return b, b.handler()
}

// piStatusBodyMirror is the API-side mirror of the route's body
// (pkg/agent/pi statusclient.go decodes the same shape).
type piStatusBodyMirror struct {
	Harness        string            `json:"harness"`
	Sessions       map[string]string `json:"sessions"`
	SessionsActive int               `json:"sessionsActive"`
}

func TestPiBridgeStatus_ServesLiveHarnessStatus(t *testing.T) {
	b, handler := piStatusBridgeRig(t)

	t0 := time.Now()
	b.sup.agg.ApplyEvent("ses-busy", &piRecord{Type: "agent_start"}, nil, t0)
	b.sup.agg.ApplyEvent("ses-idle", &piRecord{Type: "agent_start"}, nil, t0)
	b.sup.agg.ApplyEvent("ses-idle", &piRecord{Type: "agent_settled"}, nil, t0.Add(time.Second))

	get := func() piStatusBodyMirror {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/pi/status", nil)
		req.SetBasicAuth(agentd.AuthUsername, "test-bridge-pw")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, "body=%s", rec.Body.String())
		var body piStatusBodyMirror
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		return body
	}

	first := get()
	require.Equal(t, "pi", first.Harness)
	require.Equal(t, map[string]string{"ses-busy": "busy", "ses-idle": "idle"}, first.Sessions)
	require.Equal(t, 1, first.SessionsActive)

	// LIVE truth: a busy→settled transition between reads must be
	// visible on the next read (no caching at the route).
	b.sup.agg.ApplyEvent("ses-busy", &piRecord{Type: "agent_settled"}, nil, t0.Add(2*time.Second))
	second := get()
	require.Equal(t, map[string]string{"ses-busy": "idle", "ses-idle": "idle"}, second.Sessions)
	require.Equal(t, 0, second.SessionsActive)
}

func TestPiBridgeStatus_MethodNotGet_405(t *testing.T) {
	_, handler := piStatusBridgeRig(t)
	req := httptest.NewRequest(http.MethodPost, "/v1/pi/status", nil)
	req.SetBasicAuth(agentd.AuthUsername, "test-bridge-pw")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusMethodNotAllowed, rec.Code)
}

func TestPiBridgeStatus_WrongCredential_401(t *testing.T) {
	_, handler := piStatusBridgeRig(t)
	req := httptest.NewRequest(http.MethodGet, "/v1/pi/status", nil)
	req.SetBasicAuth(agentd.AuthUsername, "wrong-pw")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusUnauthorized, rec.Code, "the status route rides the bridge's Basic gate (fail-closed)")
}
