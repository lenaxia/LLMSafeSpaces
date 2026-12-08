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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agentd/delivery"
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
// zero-value supervisors elsewhere keep the env family unwired and
// skip). Design 0075 §4.3 adaptation (intent-preserving): the env
// family has no supervisor fields anymore — the helper wires the core
// directly with the same Config production composes in
// newPiSupervisorFromEnv (the puller + pi's BoundaryDropKeys
// declaration; assertions unchanged).
func newPiSupervisorWithEnv(t *testing.T, puller *spawnEnvPuller) *piSupervisor {
	t.Helper()
	sup := &piSupervisor{
		log: zaptest.NewLogger(t),
		deliveryCore: delivery.New(delivery.Config{
			EnvPuller:        puller,
			PullCtx:          context.Background(),
			BoundaryDropKeys: []string{supervisorCredentialEnv},
		}),
	}
	sup.cfg.envProvider = sup.deliveryCore.EnvProvider()
	return sup
}

// scriptedSpawnEnv is the MOVING mux state a scripted timeline
// serves: the delta+rev pair RESTAGES between pulls. Design 0075 §4.3
// adaptation (intent-preserving): the pre-core pins swapped
// sup.envPuller mid-flight (a deleted field — the puller is the
// core's Config now); the equivalent — and the production shape the
// swap modeled, the platform re-staging the manifest — is ONE puller
// with a mux that moves.
type scriptedSpawnEnv struct {
	mu  sync.Mutex
	env map[string]string
	rev string
}

func (s *scriptedSpawnEnv) restage(env map[string]string, rev string) {
	s.mu.Lock()
	s.env, s.rev = env, rev
	s.mu.Unlock()
}

// serveSpawnEnvScripted is serveSpawnEnv2245 over a moving state: the
// handler reads the CURRENT delta+rev per request under the §D1
// Basic gate (a wrong password gets the production 401).
func serveSpawnEnvScripted(t *testing.T, password string, served *scriptedSpawnEnv) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/spawn-env", func(w http.ResponseWriter, r *http.Request) {
		_, pass, ok := r.BasicAuth()
		if !ok || pass != password {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		served.mu.Lock()
		env, rev := served.env, served.rev
		served.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(spawnEnvResponse{Env: env, Rev: rev})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// TestPiRefreshEnv_AppliesDeltaToChildEnv is the #2245 born-red
// acceptance pin: the served delta reaches the child build's
// environment (was: zero env vars in every pi child while the
// endpoint served both values), composed with parent-wins, and the
// recorded SpawnedRev is DERIVED from the delta that actually lands
// (I4 — never the served claim).
func TestPiRefreshEnv_AppliesDeltaToChildEnv(t *testing.T) {
	withTestLogger(t)
	srv := serveSpawnEnv2245(t, "pw", map[string]string{
		"GH_TOKEN":                  "ghp_testtoken",
		"AGENTIC_ACTOR_CODER_APPID": "5111445",
	}, "36:manifest:irrelevant", nil)
	sup := newPiSupervisorWithEnv(t, newSpawnEnvPuller(hostOf(t, srv), "pw"))

	// (design 0075 §4.3 adaptation, intent-preserving) The env pass
	// rides the core's BeforeChildSpawn — the exact hook production
	// wires as cfg.beforeSpawn (the files family is unwired in this
	// pin, so the hook IS the env pull; the historical refreshEnv had
	// no public single-family equivalent on the core).
	sup.deliveryCore.BeforeChildSpawn()
	sup.cfg.Binary = "/bin/true"
	cmd := piChildCmd(sup.cfg)
	joined := strings.Join(cmd.Env, "\n")
	assert.Contains(t, joined, "GH_TOKEN=ghp_testtoken")
	assert.Contains(t, joined, "AGENTIC_ACTOR_CODER_APPID=5111445")
	assert.Contains(t, joined, "PI_CODING_AGENT_DIR=")
	assert.NotContains(t, joined, "OPENCODE_SERVER_PASSWORD=")

	// I4: the rev covers what actually landed — the served content
	// segment is ignored, the derived hash is anchored by the served
	// prefix.
	proc := &piSupervisorProc{sup: sup}
	want := anchoredSpawnRev("36:manifest", spawnDeltaRev(map[string]string{
		"GH_TOKEN":                  "ghp_testtoken",
		"AGENTIC_ACTOR_CODER_APPID": "5111445",
	}))
	assert.Equal(t, want, proc.SpawnEnvState().SpawnedRev,
		"SpawnedRev derives from the effective delta at build time, never the served content claim")
}

// TestPiRefreshEnv_EmptyDeltaIsRevocation pins I12 for the pi arm: a
// successful pull with an EMPTY delta clears the delivered set —
// absence is the delete, no restart needed.
func TestPiRefreshEnv_EmptyDeltaIsRevocation(t *testing.T) {
	withTestLogger(t)
	// (design 0075 §4.3 adaptation, intent-preserving) The pre-core
	// pin swapped envPuller mid-flight between two servers; the mux
	// now RESTAGES between pulls (scriptedSpawnEnv — one puller, the
	// served delta+rev moves, the production shape of a re-stage).
	// Assertions unchanged.
	served := &scriptedSpawnEnv{env: map[string]string{"GH_TOKEN": "ghp_one"}, rev: "39:a"}
	srv := serveSpawnEnvScripted(t, "pw", served)
	sup := newPiSupervisorWithEnv(t, newSpawnEnvPuller(hostOf(t, srv), "pw"))
	sup.deliveryCore.BeforeChildSpawn()
	sup.cfg.Binary = "/bin/true"
	require.NotEmpty(t, piChildCmd(sup.cfg).Env, "the delta landed in the child env")

	served.restage(map[string]string{}, "40:manifest:claim")
	sup.deliveryCore.BeforeChildSpawn()
	sup.cfg.Binary = "/bin/true"

	assert.NotContains(t, strings.Join(piChildCmd(sup.cfg).Env, "\n"), "GH_TOKEN=",
		"an empty served delta revokes the set (I12: absence is the delete)")
	// r3 (composeChild parity): the revocation build MOVES the rev to
	// the derived empty rev — a stale claim over the revoked set would
	// read as permanent seq divergence downstream (classify()).
	assert.Equal(t, "40:manifest:"+spawnDeltaRev(nil),
		(&piSupervisorProc{sup: sup}).SpawnEnvState().SpawnedRev,
		"the revocation build records the derived EMPTY rev (anchored by the new prefix)")
}

// TestPiRefreshEnv_FailureKeepsLastGoodAndDegrades pins the loud
// degrade: a failed pull keeps the last-good delta in memory and
// SpawnEnvState reports Degraded with the typed reason (was: the
// zero report — "no spawn-env contract" — hid a dead delivery); a
// recovered pull heals both.
func TestPiRefreshEnv_FailureKeepsLastGoodAndDegrades(t *testing.T) {
	withTestLogger(t)
	var fail atomic.Bool
	srv := serveSpawnEnv2245(t, "pw", map[string]string{"GH_TOKEN": "ghp_lastgood"}, "38:manifest:claim", &fail)
	sup := newPiSupervisorWithEnv(t, newSpawnEnvPuller(hostOf(t, srv), "pw"))
	proc := &piSupervisorProc{sup: sup}

	sup.deliveryCore.BeforeChildSpawn()
	sup.cfg.Binary = "/bin/true"
	_ = piChildCmd(sup.cfg) // the build records the derived rev
	healthyRev := proc.SpawnEnvState().SpawnedRev
	require.NotEmpty(t, healthyRev, "a build happened; the rev is the derived one")
	require.False(t, proc.SpawnEnvState().Degraded)

	fail.Store(true)
	sup.deliveryCore.BeforeChildSpawn()
	state := proc.SpawnEnvState()
	assert.True(t, state.Degraded, "the failure must be loud")
	assert.NotEmpty(t, state.Reason, "a typed machine-readable reason, never the silent zero report")
	assert.Equal(t, healthyRev, state.SpawnedRev, "the rev describes the last build, not a failed pull")
	sup.cfg.Binary = "/bin/true"
	assert.Contains(t, strings.Join(piChildCmd(sup.cfg).Env, "\n"), "GH_TOKEN=ghp_lastgood",
		"last-good delta kept in memory")

	fail.Store(false)
	sup.deliveryCore.BeforeChildSpawn()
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
		envProvider: func([]string) []string {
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
	sup := newPiSupervisorWithEnv(t, nil) // push-only: no puller
	// The delta attempts every conflict class: process env, the static
	// PI_CODING_AGENT_DIR pair, and cfg.Env.
	sup.deliveryCore.SetSpawnEnv(map[string]string{
		"LLMSAFESPACES_PARENT_VAR": "user-secret",
		"PI_CODING_AGENT_DIR":      "/evil",
		"STATIC_PAIR":              "user-secret",
		"GH_TOKEN":                 "ghp_fresh",
	})
	cfg := sup.cfg
	cfg.Binary = "/bin/true"
	cfg.AgentDir = "/agent"
	cfg.Env = []string{"STATIC_PAIR=static"}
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
		"the delta must not override the static PI_CODING_AGENT_DIR pair")
	assert.Equal(t, "static", values["STATIC_PAIR"],
		"the delta must not override cfg.Env pairs")
	assert.Equal(t, "ghp_fresh", values["GH_TOKEN"],
		"a collision-free delta key lands")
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

	sup, err := newPiSupervisorFromEnv(context.Background(), zap.NewNop())
	require.NoError(t, err)
	// (design 0075 §4.3 adaptation, intent-preserving) The puller is
	// the core's Config now — the wiring pin asserts the embedding:
	// the core exists and the hook/provider are wired; that the env
	// family is LIVE is proven by the pass below (a nil family would
	// no-op and report healthy — the typed degrade is the wiring
	// proof, not just the state).
	require.NotNil(t, sup.deliveryCore, "the pi supervisor must embed a delivery core wired with the spawn-env family (#2245)")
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
		log: zaptest.NewLogger(t),
		// (design 0075 §4.3 adaptation, intent-preserving) The pin
		// wires the core directly — the same Config shape production
		// composes (env family + pi's boundary declaration); the
		// historical envPuller field is the core's Config now.
		deliveryCore: delivery.New(delivery.Config{
			EnvPuller:        newSpawnEnvPuller(hostOf(t, srv), "pw"),
			PullCtx:          context.Background(),
			BoundaryDropKeys: []string{supervisorCredentialEnv},
		}),
	}
	sup.cfg.envProvider = sup.deliveryCore.EnvProvider()
	sup.cfg.beforeSpawn = sup.deliveryCore.BeforeChildSpawn

	fixture := t.TempDir()
	cfg := piFakeBaseConfig(t, fixture)
	cfg.beforeSpawn = sup.cfg.beforeSpawn
	cfg.envProvider = sup.cfg.envProvider
	s := newSupervisedPiChild(cfg, zap.NewNop(), newPiStateAggregator(), func() string { return "sess-2245" })
	s.start()

	require.True(t, s.waitLive(), "the first generation must come up")
	require.EqualValues(t, 1, pulls.Load(), "the env pull ran before the FIRST child build")
	require.Equal(t, []string{"GH_TOKEN=gen-one"}, sup.deliveryCore.EnvProvider()(nil))

	// The watchdog respawn path: generation 2 re-pulls, and the served
	// delta has CHANGED — the new generation inherits the new value.
	env["GH_TOKEN"] = "gen-two"
	s.requestRestart()
	require.Eventually(t, func() bool {
		return s.Generation() >= 2 && pulls.Load() >= 2
	}, 15*time.Second, 50*time.Millisecond, "every child build re-runs the env pull")
	require.Equal(t, []string{"GH_TOKEN=gen-two"}, sup.deliveryCore.EnvProvider()(nil),
		"the second generation's provider serves the refreshed delta, not the first's")

	s.stop(context.Background(), 5*time.Second)
}

// TestPiRefreshEnv_SkewedServedRevNotTrusted pins the I4 negative
// (TestAdapterComposeChild_RecordsEffectiveRevNotServerRev's pi twin):
// the server-advertised rev is deliberately wrong and a delta key
// attempts to shadow a platform var — the pi arm reports the DERIVED
// rev over the effective delta and the platform value wins.
func TestPiRefreshEnv_SkewedServedRevNotTrusted(t *testing.T) {
	withTestLogger(t)
	env := map[string]string{"A": "1", "PI_CODING_AGENT_DIR": "/shadow-attempt"}
	srv := serveSpawnEnv2245(t, "pw", env, "deliberately-stale-server-rev", nil)
	sup := newPiSupervisorWithEnv(t, newSpawnEnvPuller(hostOf(t, srv), "pw"))

	sup.deliveryCore.BeforeChildSpawn()
	sup.cfg.Binary = "/bin/true"
	sup.cfg.AgentDir = "/parent-pi-dir"
	cmd := piChildCmd(sup.cfg)

	require.Contains(t, cmd.Env, "A=1")
	assert.Contains(t, cmd.Env, "PI_CODING_AGENT_DIR=/parent-pi-dir",
		"platform vars win over the delta (parentPlusDelta parity)")

	proc := &piSupervisorProc{sup: sup}
	st := proc.SpawnEnvState()
	require.NotEqual(t, "deliberately-stale-server-rev", st.SpawnedRev,
		"the served claim is never terminal verification truth")
	assert.Equal(t, spawnDeltaRev(map[string]string{"A": "1"}), st.SpawnedRev,
		"the shadowed key drops out of the derived revision")
}

// TestPiRefreshEnv_PasswordKeyExcludedFromDerivedRev pins the r4
// boundary-parity: a user-bound OPENCODE_SERVER_PASSWORD pair (it
// passes the validation blocklists) is dropped at the exec boundary —
// so it must also drop out of the DERIVED rev. Counting it (the
// pre-r4 behavior) is the over-claim family: the terminal hash
// describes a set the child never received.
func TestPiRefreshEnv_PasswordKeyExcludedFromDerivedRev(t *testing.T) {
	withTestLogger(t)
	sup := newPiSupervisorWithEnv(t, nil) // push-only
	sup.deliveryCore.SetSpawnEnv(map[string]string{
		"OPENCODE_SERVER_PASSWORD": "never-leak-me",
		"GH_TOKEN":                 "ghp_ok",
	})
	sup.cfg.Binary = "/bin/true"
	cmd := piChildCmd(sup.cfg)
	joined := strings.Join(cmd.Env, "\n")
	assert.Contains(t, joined, "GH_TOKEN=ghp_ok")
	assert.NotContains(t, joined, "never-leak-me")

	proc := &piSupervisorProc{sup: sup}
	assert.Equal(t, spawnDeltaRev(map[string]string{"GH_TOKEN": "ghp_ok"}),
		proc.SpawnEnvState().SpawnedRev,
		"the derived rev covers exactly the child-received set (no anchor: push-only state)")
}
