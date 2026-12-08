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
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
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

// --- round 1: the twin's contract seams -------------------------------

// TestPiChildCmd_ParentWinsOnDeltaConflict pins the parentPlusDelta
// parity (design 0057 I4): a delta key colliding with a parent entry
// (platform var or static pair) NEVER shadows the parent value —
// parent wins, the shadowed pair is dropped (the blind-append
// alternative made the winner consumer-defined: bun/Node last-wins,
// glibc/Go first-wins).
func TestPiChildCmd_ParentWinsOnDeltaConflict(t *testing.T) {
	withTestLogger(t)
	t.Setenv("LLMSAFESPACES_PARENT_VAR", "platform-value")
	cfg := piSpawnConfig{
		Binary:   "/bin/true",
		AgentDir: "/agent",
		Env:      []string{"STATIC_PAIR=static"},
		envProvider: func() []string {
			return []string{
				"LLMSAFESPACES_PARENT_VAR=user-secret", // collides with process env
				"PI_CODING_AGENT_DIR=/evil",            // collides with the static pair
				"STATIC_PAIR=user-secret",              // collides with cfg.Env
				"GH_TOKEN=ghp_fresh",                   // no collision — lands
			}
		},
	}
	cmd := piChildCmd(cfg)
	values := map[string]string{}
	for _, e := range cmd.Env {
		if i := strings.IndexByte(e, '='); i > 0 {
			values[e[:i]] = e[i+1:]
		}
	}
	assert.Equal(t, "platform-value", values["LLMSAFESPACES_PARENT_VAR"],
		"a user secret must not override a platform var (parent wins)")
	assert.Equal(t, "/agent", values["PI_CODING_AGENT_DIR"],
		"PI_CODING_AGENT_DIR is the supervisor's static pair, never the delta's")
	assert.Equal(t, "static", values["STATIC_PAIR"], "cfg.Env pairs win over delta keys")
	assert.Equal(t, "ghp_fresh", values["GH_TOKEN"], "non-colliding delta keys land")
	assert.Equal(t, 1, strings.Count(strings.Join(cmd.Env, "\n"), "LLMSAFESPACES_PARENT_VAR="),
		"exactly one entry per key — no duplicate environ")
}

// TestNewPiSupervisorFromEnv_WiresEnvDelivery pins the construction
// seam (the files twin's TestNewPiSupervisorFromEnv_WiresFileDelivery
// counterpart): the env-built supervisor owns the env puller and the
// provider closure, and its control-socket surface already reports
// the honest state — the composed hook against the dead test-env mux
// latches the TYPED degrade, never the pre-fix zero report.
func TestNewPiSupervisorFromEnv_WiresEnvDelivery(t *testing.T) {
	withTestLogger(t)
	t.Setenv(envPiImageVolume, "")
	t.Setenv(envPiBinary, piFakeBinary(t))
	t.Setenv(envPiSessionDir, t.TempDir())
	t.Setenv(envPiAgentDir, t.TempDir())
	t.Setenv(supervisorCredentialEnv, "pw")
	t.Setenv(spawnEnvPullAddrEnvVar, "127.0.0.1:1")
	t.Setenv(spawnEnvPullBoundEnvVar, "150ms")
	t.Setenv(spawnEnvPullAttemptEnvVar, "100ms")

	sup, err := newPiSupervisorFromEnv(zap.NewNop())
	require.NoError(t, err)
	require.NotNil(t, sup.envPuller, "the pi supervisor must own a spawn-env puller (#2245)")
	require.NotNil(t, sup.cfg.envProvider, "every child build must read the live delta")

	// The composed hook latches the typed degrade against the dead mux.
	sup.cfg.beforeSpawn()
	state := (&piSupervisorProc{sup: sup}).SpawnEnvState()
	assert.True(t, state.Degraded, "the dead delivery must be loud, not the pre-fix zero report")
	assert.Equal(t, spawnEnvReasonUnavailable, state.Reason, "the typed machine-readable reason")
}

// TestPiChildSpawn_RunsEnvRefreshEveryGeneration pins the every-build
// refresh through the REAL child loop: the composed beforeSpawn pulls
// the served delta before the FIRST child build, and the watchdog
// respawn path (generation 2) re-pulls — the delta the second
// generation inherits is the NEW one, not the first's.
func TestPiChildSpawn_RunsEnvRefreshEveryGeneration(t *testing.T) {
	withTestLogger(t)
	var pulls atomic.Int32
	env := map[string]string{"GH_TOKEN": "gen-one"}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/spawn-env", func(w http.ResponseWriter, r *http.Request) {
		pulls.Add(1)
		_, pass, ok := r.BasicAuth()
		if !ok || pass != "pw" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(spawnEnvResponse{Env: env, Rev: "r"})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	sup := &piSupervisor{
		log:       zaptest.NewLogger(t),
		envPuller: newSpawnEnvPuller(hostOf(t, srv), "pw"),
		pullCtx:   context.Background(),
	}
	sup.cfg.envProvider = sup.currentSpawnEnvPairs
	sup.cfg.beforeSpawn = func() { sup.refreshEnv() }

	fixture := t.TempDir()
	cfg := piFakeBaseConfig(t, fixture)
	cfg.beforeSpawn = sup.cfg.beforeSpawn
	cfg.envProvider = sup.cfg.envProvider
	s := newSupervisedPiChild(cfg, zap.NewNop(), newPiStateAggregator(), func() string { return "sess-2245" })
	s.start()

	require.True(t, s.waitLive(), "the first generation must come up")
	require.EqualValues(t, 1, pulls.Load(), "the env pull ran before the FIRST child build")
	require.Equal(t, []string{"GH_TOKEN=gen-one"}, sup.currentSpawnEnvPairs())

	// The watchdog respawn path: generation 2 re-pulls, and the served
	// delta has CHANGED — the new generation inherits the new value.
	env["GH_TOKEN"] = "gen-two"
	s.requestRestart()
	require.Eventually(t, func() bool {
		return s.Generation() >= 2 && pulls.Load() >= 2
	}, 15*time.Second, 50*time.Millisecond, "every child build re-runs the env pull")
	require.Equal(t, []string{"GH_TOKEN=gen-two"}, sup.currentSpawnEnvPairs(),
		"the second generation's provider serves the refreshed delta, not the first's")

	s.stop(context.Background(), 5*time.Second)
}
