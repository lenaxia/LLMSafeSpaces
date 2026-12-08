// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_spawn_env_2245_test.go — issue #2245's pins, all born red at
// HEAD: env-class credentials (GH_TOKEN, AGENTIC_ACTOR_CODER_APPID)
// must reach pi children's environments. Pre-fix, piSupervisorProc
// dropped the control-socket push ("deliberately NOT injected") and
// nothing ever pulled /v1/spawn-env: the agentd served the delta at
// rev N while every pi child ran without the vars — the env twin of
// pre-#2226's silent file-delivery gap.
//
// The topology the pins model is the production one: the sidecar user
// mux's /v1/spawn-env under the §D1 Basic gate, the US-70.1
// spawn-time pull (refreshEnv, riding beforeSpawn beside #2226's
// files pull), the in-memory last-good delta (design 0057 I7), and
// cfg.envProvider — the closure every child build reads, so the
// policies' by-value cfg copies never serve a stale credential set.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// serveSpawnEnv fakes the sidecar user mux's /v1/spawn-env: the
// materialized env delta and its revision, served under the §D1 Basic
// gate (the puller always presents the pair; a wrong password gets
// the production 401).
func serveSpawnEnv2245(t *testing.T, password string, env map[string]string, rev string, fail *atomic.Bool) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/spawn-env", func(w http.ResponseWriter, r *http.Request) {
		_, pass, ok := r.BasicAuth()
		if !ok || pass != password {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if fail != nil && fail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(spawnEnvResponse{Env: env, Rev: rev})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// newPiSupervisorWithEnv builds a pi supervisor whose env-class
// delivery points at the fake server (tests construct directly; the
// zero-value supervisors elsewhere keep envPuller nil and skip).
func newPiSupervisorWithEnv(t *testing.T, puller *spawnEnvPuller) *piSupervisor {
	t.Helper()
	sup := &piSupervisor{
		log:       zaptest.NewLogger(t),
		envPuller: puller,
		pullCtx:   context.Background(),
	}
	sup.cfg.envProvider = sup.currentSpawnEnvPairs
	return sup
}

// TestPiRefreshEnv_AppliesDeltaToChildEnv is the #2245 born-red
// acceptance pin: the served delta reaches the child build's
// environment (was: zero env vars in every pi child while the
// endpoint served both values), appended after the process env.
func TestPiRefreshEnv_AppliesDeltaToChildEnv(t *testing.T) {
	withTestLogger(t)
	srv := serveSpawnEnv2245(t, "pw", map[string]string{
		"GH_TOKEN":                  "ghp_testtoken",
		"AGENTIC_ACTOR_CODER_APPID": "5111445",
	}, "38:abc", nil)
	sup := newPiSupervisorWithEnv(t, newSpawnEnvPuller(hostOf(t, srv), "pw"))

	sup.refreshEnv()

	pairs := sup.currentSpawnEnvPairs()
	require.Equal(t, []string{
		"AGENTIC_ACTOR_CODER_APPID=5111445",
		"GH_TOKEN=ghp_testtoken",
	}, pairs, "sorted K=V pairs, supervisor memory only")

	// The child build consumes the provider: the pairs land in cmd.Env
	// after the process env (PI_CODING_AGENT_DIR included).
	sup.cfg.Binary = "/bin/true"
	cmd := piChildCmd(sup.cfg)
	joined := strings.Join(cmd.Env, "\n")
	assert.Contains(t, joined, "GH_TOKEN=ghp_testtoken")
	assert.Contains(t, joined, "AGENTIC_ACTOR_CODER_APPID=5111445")
	assert.Contains(t, joined, "PI_CODING_AGENT_DIR=")
	assert.NotContains(t, joined, "OPENCODE_SERVER_PASSWORD=")
}

// TestPiRefreshEnv_EmptyDeltaIsRevocation pins I12 for the pi arm: a
// successful pull with an EMPTY delta clears the delivered set —
// absence is the delete, no restart needed.
func TestPiRefreshEnv_EmptyDeltaIsRevocation(t *testing.T) {
	withTestLogger(t)
	srv := serveSpawnEnv2245(t, "pw", map[string]string{"GH_TOKEN": "ghp_one"}, "39:a", nil)
	sup := newPiSupervisorWithEnv(t, newSpawnEnvPuller(hostOf(t, srv), "pw"))
	sup.refreshEnv()
	require.NotEmpty(t, sup.currentSpawnEnvPairs())

	srv2 := serveSpawnEnv2245(t, "pw", map[string]string{}, "40:b", nil)
	sup.envPuller = newSpawnEnvPuller(hostOf(t, srv2), "pw")
	sup.refreshEnv()

	assert.Empty(t, sup.currentSpawnEnvPairs(), "an empty served delta revokes the set")
}

// TestPiRefreshEnv_FailureKeepsLastGoodAndDegrades pins the loud
// degrade: a failed pull keeps the last-good delta in memory and
// SpawnEnvState reports Degraded with the typed reason (was: the
// zero report — "no spawn-env contract" — hid a dead delivery); a
// recovered pull heals both.
func TestPiRefreshEnv_FailureKeepsLastGoodAndDegrades(t *testing.T) {
	withTestLogger(t)
	var fail atomic.Bool
	srv := serveSpawnEnv2245(t, "pw", map[string]string{"GH_TOKEN": "ghp_lastgood"}, "38:good", &fail)
	sup := newPiSupervisorWithEnv(t, newSpawnEnvPuller(hostOf(t, srv), "pw"))
	proc := &piSupervisorProc{sup: sup}

	sup.refreshEnv()
	require.Equal(t, "38:good", proc.SpawnEnvState().SpawnedRev)
	require.False(t, proc.SpawnEnvState().Degraded)

	fail.Store(true)
	sup.refreshEnv()
	state := proc.SpawnEnvState()
	assert.True(t, state.Degraded, "the failure must be loud")
	assert.NotEmpty(t, state.Reason, "a typed machine-readable reason, never the silent zero report")
	assert.Equal(t, []string{"GH_TOKEN=ghp_lastgood"}, sup.currentSpawnEnvPairs(),
		"last-good delta kept in memory")

	fail.Store(false)
	sup.refreshEnv()
	assert.False(t, proc.SpawnEnvState().Degraded, "the next pass heals")
}

// TestPiSupervisor_SetSpawnEnvStores pins the push contract: the
// control-socket delta becomes the last-good set and the NEXT child
// build serves it (no restart — env applies at process start).
func TestPiSupervisor_SetSpawnEnvStores(t *testing.T) {
	withTestLogger(t)
	sup := newPiSupervisorWithEnv(t, nil) // no puller: push-only wiring
	proc := &piSupervisorProc{sup: sup}

	proc.SetSpawnEnv(map[string]string{"GH_TOKEN": "ghp_pushed"})

	sup.cfg.Binary = "/bin/true"
	cmd := piChildCmd(sup.cfg)
	assert.Contains(t, strings.Join(cmd.Env, "\n"), "GH_TOKEN=ghp_pushed")
}

// TestPiChildCmd_DropsBridgePasswordFromProvider pins the credential
// guard: a provider pair carrying the workspace bridge password is
// dropped at the child boundary — a pi child has no HTTP surface and
// must never see the workspace credential, whatever the delta
// contains.
func TestPiChildCmd_DropsBridgePasswordFromProvider(t *testing.T) {
	withTestLogger(t)
	cfg := piSpawnConfig{
		Binary: "/bin/true",
		envProvider: func() []string {
			return []string{
				"GH_TOKEN=ghp_ok",
				"OPENCODE_SERVER_PASSWORD=never-leak-me",
			}
		},
	}
	cmd := piChildCmd(cfg)
	joined := strings.Join(cmd.Env, "\n")
	assert.Contains(t, joined, "GH_TOKEN=ghp_ok")
	assert.NotContains(t, joined, "never-leak-me")
	assert.NotContains(t, joined, "OPENCODE_SERVER_PASSWORD=")
}
