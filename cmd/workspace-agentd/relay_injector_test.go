// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// Tests for relay_injector.go — the Epic 26 post-boot relay config injection.
//
// Note: buildRelayConfig logic (merge relay provider into existing config) is
// now tested via agent_config_writer_test.go (TestAgentConfigWriter_Rebuild_*).
// activeRelayModels coordination is removed; relay state lives in
// AgentConfigWriter and is tested via TestAgentConfigWriter_HasRelay.

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	promtestutil "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	opencode "github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
)

// --- shouldSkipRelay tests ---

func TestShouldSkipRelay_SkipsWhenPersonalKey(t *testing.T) {
	dir := t.TempDir()
	authPath := filepath.Join(dir, "auth.json")
	require.NoError(t, os.WriteFile(authPath,
		[]byte(`{"opencode":{"type":"api","key":"sk-personal-abc123"}}`), 0o600))

	skip, reason := shouldSkipRelay(authPath)
	assert.True(t, skip)
	assert.Contains(t, reason, "personal")
}

func TestShouldSkipRelay_DoesNotSkipWithPublicKey(t *testing.T) {
	dir := t.TempDir()
	authPath := filepath.Join(dir, "auth.json")
	require.NoError(t, os.WriteFile(authPath,
		[]byte(`{"opencode":{"type":"api","key":"public"}}`), 0o600))

	skip, _ := shouldSkipRelay(authPath)
	assert.False(t, skip)
}

func TestShouldSkipRelay_DoesNotSkipWithNoEntry(t *testing.T) {
	dir := t.TempDir()
	authPath := filepath.Join(dir, "auth.json")
	require.NoError(t, os.WriteFile(authPath, []byte(`{}`), 0o600))

	skip, _ := shouldSkipRelay(authPath)
	assert.False(t, skip)
}

func TestShouldSkipRelay_DoesNotSkipWithMissingFile(t *testing.T) {
	skip, _ := shouldSkipRelay("/nonexistent/auth.json")
	assert.False(t, skip)
}

// --- fetchFreeModels tests ---

// relayCatalogServer serves the opencode 2.x catalog routes the relay
// reads: GET /api/provider (the loaded providers) and GET /api/model
// (the catalog rows; the Model.Info shape of openapi-2.4.5.json).
func relayCatalogServer(t *testing.T, providers []string, models []map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveRelayCatalog(w, r, providers, models)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// serveRelayCatalog answers one request on the 2.x catalog routes
// (GET /api/provider, GET /api/model); any other path — the deleted 1.x
// routes included — answers the 2.x web-app shell.
func serveRelayCatalog(w http.ResponseWriter, r *http.Request, providers []string, models []map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/api/provider":
		data := make([]map[string]any, 0, len(providers))
		for _, id := range providers {
			data = append(data, map[string]any{"id": id, "name": id, "activation": "auto", "package": "@ai-sdk/" + id})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"location": map[string]any{"directory": "/ws"}, "data": data})
	case "/api/model":
		_ = json.NewEncoder(w).Encode(map[string]any{"location": map[string]any{"directory": "/ws"}, "data": models})
	default:
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html><html><body>opencode</body></html>"))
	}
}

// relayFreeCatalog is the one-free-model opencode catalog the injector
// success paths serve.
func relayFreeCatalog() []map[string]any {
	return []map[string]any{relayModelRow("opencode", "free-model", 0, 100000)}
}

func relayModelRow(provider, id string, input float64, context int) map[string]any {
	return map[string]any{
		"id": provider + "/" + id, "modelID": id, "providerID": provider, "name": id, "enabled": true,
		"cost":  []map[string]any{{"input": input, "output": input * 3, "cache": map[string]float64{"read": 0, "write": 0}}},
		"limit": map[string]int{"context": context, "output": context / 10},
	}
}

func TestFetchFreeModels_FiltersCorrectly(t *testing.T) {
	srv := relayCatalogServer(t, []string{"opencode", "anthropic"}, []map[string]any{
		relayModelRow("opencode", "free-model", 0, 100000),
		relayModelRow("opencode", "paid-model", 0.01, 200000),
		relayModelRow("anthropic", "claude", 0, 200000),
	})

	models, err := fetchFreeModels(context.Background(), srv.URL, "pw")
	require.NoError(t, err)
	require.Len(t, models, 1, "only free opencode models")
	assert.Equal(t, "free-model", models[0].ID)
	assert.Equal(t, 100000, models[0].ContextLimit)
	assert.Equal(t, 10000, models[0].OutputLimit)
}

// TestFetchFreeModels_OpencodeNotLoadedIsEmpty: the opencode provider
// absent from /api/provider (no public key yet) yields no models and no
// error — the caller re-arms.
func TestFetchFreeModels_OpencodeNotLoadedIsEmpty(t *testing.T) {
	srv := relayCatalogServer(t, []string{"anthropic"}, []map[string]any{
		relayModelRow("opencode", "free-model", 0, 100000),
	})
	models, err := fetchFreeModels(context.Background(), srv.URL, "pw")
	require.NoError(t, err)
	assert.Empty(t, models)
}

func TestFetchFreeModels_ServerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	_, err := fetchFreeModels(context.Background(), srv.URL, "pw")
	assert.Error(t, err)
}

// --- updateAuthJSONForRelay tests ---

func TestUpdateAuthJSONForRelay_AddsRelayEntry(t *testing.T) {
	dir := t.TempDir()
	authPath := filepath.Join(dir, "auth.json")
	require.NoError(t, os.WriteFile(authPath,
		[]byte(`{"opencode":{"type":"api","key":"public"}}`), 0o600))

	require.NoError(t, updateAuthJSONForRelay(authPath))

	data, _ := os.ReadFile(authPath)
	var auth map[string]map[string]string
	require.NoError(t, json.Unmarshal(data, &auth))
	assert.Equal(t, "public", auth["opencode-relay"]["key"])
	assert.Equal(t, "public", auth["opencode"]["key"], "existing entry preserved")
}

func TestUpdateAuthJSONForRelay_CreatesFileIfMissing(t *testing.T) {
	dir := t.TempDir()
	authPath := filepath.Join(dir, "auth.json")

	require.NoError(t, updateAuthJSONForRelay(authPath))

	data, err := os.ReadFile(authPath)
	require.NoError(t, err)
	var auth map[string]map[string]string
	require.NoError(t, json.Unmarshal(data, &auth))
	assert.Equal(t, "public", auth["opencode-relay"]["key"])
}

// --- startRelayInjector integration tests ---

func TestStartRelayInjector_SkipsWhenNoRelayURL(t *testing.T) {
	killed := false
	startRelayInjector(context.Background(), relayInjectorConfig{
		RelayURL:     "",
		KillOpenCode: func() { killed = true },
		HealthCheck:  func() bool { return true },
	})
	time.Sleep(50 * time.Millisecond)
	assert.False(t, killed, "KillOpenCode must not be called when RelayURL is empty")
}

func TestStartRelayInjector_SkipsWhenPersonalKey(t *testing.T) {
	dir := t.TempDir()
	authPath := filepath.Join(dir, "auth.json")
	require.NoError(t, os.WriteFile(authPath,
		[]byte(`{"opencode":{"type":"api","key":"sk-personal-abc123"}}`), 0o600))

	killed := false
	writer := opencode.NewConfigWriter(filepath.Join(dir, "agent-config.json"))
	startRelayInjector(context.Background(), relayInjectorConfig{
		RelayURL:          "https://relay.example.test/path",
		AuthJSONPath:      authPath,
		AgentConfigWriter: writer,
		HealthCheck:       func() bool { return true },
		KillOpenCode:      func() { killed = true },
	})
	time.Sleep(100 * time.Millisecond)
	assert.False(t, killed, "KillOpenCode must not be called when user has personal key")
	assert.False(t, writer.HasRelay(), "writer must not have relay when skipped")
}

// TestStartRelayInjector_RetriesTransientFetchErrors verifies that a transient
// GET /api/provider failure (e.g. truncated response → decode EOF, observed in
// production pods as the 1.x "decode /provider: unexpected EOF") is retried
// within the fetch deadline instead of permanently skipping relay injection
// for the pod's lifetime. Before this fix, one transient error left
// free-tier sessions routing direct-to-Zen, which then failed with
// ModelUnavailableError.
func TestStartRelayInjector_RetriesTransientFetchErrors(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "agent-config.json")
	authPath := filepath.Join(dir, "auth.json")
	require.NoError(t, os.WriteFile(authPath,
		[]byte(`{"opencode":{"type":"api","key":"public"}}`), 0o600))

	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/provider" && atomic.AddInt32(&attempts, 1) == 1 {
			// Truncated body — mimics the production decode EOF failure
			// (1.x: "decode /provider: unexpected EOF").
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"data":[{"id":"open`))
			return
		}
		serveRelayCatalog(w, r, []string{"opencode"}, relayFreeCatalog())
	}))
	defer srv.Close()

	writer := opencode.NewConfigWriter(cfgPath)
	killed := make(chan struct{}, 1)
	startRelayInjector(context.Background(), relayInjectorConfig{
		RelayURL:          "https://relay.example.test/path",
		OpenCodeBaseURL:   srv.URL,
		OpenCodePassword:  "testpw",
		AgentConfigPath:   cfgPath,
		AuthJSONPath:      authPath,
		AgentConfigWriter: writer,
		HealthCheck:       func() bool { return true },
		KillOpenCode:      func() { close(killed) },
		FetchRetryDelay:   10 * time.Millisecond,
		FetchDeadline:     2 * time.Second,
	})

	select {
	case <-killed:
	case <-time.After(3 * time.Second):
		t.Fatal("KillOpenCode was not called within 3s — transient fetch error was not retried")
	}
	assert.True(t, writer.HasRelay(), "writer must have relay after retry succeeds")
	assert.GreaterOrEqual(t, atomic.LoadInt32(&attempts), int32(2), "fetch must have been retried")
}

// TestStartRelayInjector_FetchErrorDeadlineExhausted_Skips verifies the
// give-up path: persistent fetch errors are retried until the deadline, then
// the injector skips (bounded, no infinite loop, no kill).
func TestStartRelayInjector_FetchErrorDeadlineExhausted_Skips(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "agent-config.json")
	authPath := filepath.Join(dir, "auth.json")
	require.NoError(t, os.WriteFile(authPath,
		[]byte(`{"opencode":{"type":"api","key":"public"}}`), 0o600))

	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	writer := opencode.NewConfigWriter(cfgPath)
	killed := make(chan struct{}, 1)
	startRelayInjector(rearmTestCtx(t), relayInjectorConfig{
		RelayURL:          "https://relay.example.test/path",
		OpenCodeBaseURL:   srv.URL,
		OpenCodePassword:  "testpw",
		AgentConfigPath:   cfgPath,
		AuthJSONPath:      authPath,
		AgentConfigWriter: writer,
		HealthCheck:       func() bool { return true },
		KillOpenCode:      func() { close(killed) },
		FetchRetryDelay:   10 * time.Millisecond,
		FetchDeadline:     200 * time.Millisecond,
	})

	// No kill, no relay — but the injector must have stopped (deadline).
	select {
	case <-killed:
		t.Fatal("KillOpenCode must not be called when fetch never succeeds")
	case <-time.After(500 * time.Millisecond):
	}
	assert.False(t, writer.HasRelay())
	assert.GreaterOrEqual(t, atomic.LoadInt32(&attempts), int32(2), "errors must be retried before giving up")
}

// TestStartRelayInjector_WritesConfigAndKills verifies the full injection path:
// health check passes → models fetched → writer.SetRelay + Rebuild → auth.json
// updated → KillOpenCode called.
func TestStartRelayInjector_WritesConfigAndKills(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "agent-config.json")
	authPath := filepath.Join(dir, "auth.json")
	require.NoError(t, os.WriteFile(authPath,
		[]byte(`{"opencode":{"type":"api","key":"public"}}`), 0o600))

	srv := relayCatalogServer(t, []string{"opencode"}, relayFreeCatalog())

	writer := opencode.NewConfigWriter(cfgPath)
	killed := make(chan struct{}, 1)
	startRelayInjector(context.Background(), relayInjectorConfig{
		RelayURL:          "https://relay.example.test/path",
		OpenCodeBaseURL:   srv.URL,
		OpenCodePassword:  "testpw",
		AgentConfigPath:   cfgPath,
		AuthJSONPath:      authPath,
		AgentConfigWriter: writer,
		HealthCheck:       func() bool { return true },
		KillOpenCode:      func() { close(killed) },
	})

	select {
	case <-killed:
		time.Sleep(10 * time.Millisecond)
	case <-time.After(2 * time.Second):
		t.Fatal("KillOpenCode was not called within 2s")
	}

	// Verify writer has relay state
	assert.True(t, writer.HasRelay(), "writer must have relay after injection")

	// Verify config file was written by the writer
	data, err := os.ReadFile(cfgPath)
	require.NoError(t, err)

	var cfg map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &cfg))

	var disabled []string
	require.NoError(t, json.Unmarshal(cfg["disabled_providers"], &disabled))
	assert.Contains(t, disabled, "opencode")

	// Verify auth.json updated
	authData, _ := os.ReadFile(authPath)
	var auth map[string]map[string]string
	require.NoError(t, json.Unmarshal(authData, &auth))
	assert.Equal(t, "public", auth["opencode-relay"]["key"])
}

// TestStartRelayInjector_ConfigWriteFailure_DoesNotKill verifies the
// config_write_failed outcome path (relay_injector.go ~line 379-382):
// when Apply returns an error, the relay injector must log the error
// and RETURN without calling KillOpenCode. Killing opencode after a
// failed config write would boot it with the previous (relay-less)
// config — defeating the injection attempt.
//
// Review follow-up on PR #713: the reviewer flagged this outcome path
// as untested. Triggered by pointing the writer at an unwritable path.
func TestStartRelayInjector_ConfigWriteFailure_DoesNotKill(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root — chmod bits ineffective, cannot test write failure")
	}

	readonlyDir := t.TempDir()
	targetDir := filepath.Join(readonlyDir, "noread")
	require.NoError(t, os.Mkdir(targetDir, 0o555)) // r-x for all, no w

	cfgPath := filepath.Join(targetDir, "agent-config.json")
	authPath := filepath.Join(readonlyDir, "auth.json")
	require.NoError(t, os.WriteFile(authPath,
		[]byte(`{"opencode":{"type":"api","key":"public"}}`), 0o600))

	srv := relayCatalogServer(t, []string{"opencode"}, relayFreeCatalog())

	writer := opencode.NewConfigWriter(cfgPath)
	killed := make(chan struct{}, 1)
	startRelayInjector(rearmTestCtx(t), relayInjectorConfig{
		RelayURL:          "https://relay.example.test/path",
		OpenCodeBaseURL:   srv.URL,
		OpenCodePassword:  "testpw",
		AgentConfigPath:   cfgPath,
		AuthJSONPath:      authPath,
		AgentConfigWriter: writer,
		HealthCheck:       func() bool { return true },
		KillOpenCode:      func() { close(killed) },
	})

	// The injector must NOT call KillOpenCode when Apply fails. Give
	// it the same 2s window as the success-path test to be sure.
	select {
	case <-killed:
		t.Fatal("KillOpenCode called after Apply failed — would restart opencode with stale config")
	case <-time.After(2 * time.Second):
		// Expected: no kill.
	}

	assert.False(t, writer.HasRelay(), "writer must not report relay set when Apply failed")
}

// TestStartRelayInjector_RetriesWhenZeroModels verifies the race-condition fix:
// when the first catalog read finds opencode loaded (GET /api/provider) but
// no free models on GET /api/model
// (catalog not yet fully initialized), the relay injector retries rather than
// permanently skipping.
func TestStartRelayInjector_RetriesWhenZeroModels(t *testing.T) {
	callCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/global/health":
			_ = json.NewEncoder(w).Encode(map[string]bool{"healthy": true})
		case "/api/provider":
			callCount++
			serveRelayCatalog(w, r, []string{"opencode"}, nil)
		case "/api/model":
			var models []map[string]any
			if callCount > 1 {
				models = []map[string]any{relayModelRow("opencode", "glm-5.1-free", 0, 8192)}
			}
			serveRelayCatalog(w, r, []string{"opencode"}, models)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	agentConfigPath := filepath.Join(dir, "agent-config.json")
	authPath := filepath.Join(dir, "auth.json")
	require.NoError(t, os.WriteFile(authPath,
		[]byte(`{"opencode":{"type":"api","key":"public"}}`), 0o600))

	writer := opencode.NewConfigWriter(agentConfigPath)
	killed := make(chan struct{})

	cfg := relayInjectorConfig{
		RelayURL:          "https://relay.test/secret",
		OpenCodeBaseURL:   srv.URL,
		OpenCodePassword:  "pw",
		AgentConfigPath:   agentConfigPath,
		AuthJSONPath:      authPath,
		AgentConfigWriter: writer,
		HealthCheck:       func() bool { return true },
		KillOpenCode:      func() { close(killed) },
	}

	startRelayInjector(context.Background(), cfg)

	select {
	case <-killed:
	case <-time.After(30 * time.Second):
		t.Fatal("relay injector did not retry after 0-model response within 30s")
	}

	assert.True(t, writer.HasRelay(), "writer must have relay after successful retry")
	assert.Equal(t, 2, callCount, "expected exactly 2 /api/provider calls (initial + retry)")
}

// TestStartRelayInjector_DoesNotSetRelayWhenSkipped verifies that when relay
// injection is skipped (personal key), the writer does not have relay state
// so the readyz handler reports RelayInjected=false.
func TestStartRelayInjector_DoesNotSetRelayWhenSkipped(t *testing.T) {
	dir := t.TempDir()
	authPath := filepath.Join(dir, "auth.json")
	require.NoError(t, os.WriteFile(authPath,
		[]byte(`{"opencode":{"type":"api","key":"sk-personal-key"}}`), 0o600))

	writer := opencode.NewConfigWriter(filepath.Join(dir, "agent-config.json"))
	killed := false
	startRelayInjector(context.Background(), relayInjectorConfig{
		RelayURL:          "https://relay.example.test/path",
		AuthJSONPath:      authPath,
		AgentConfigWriter: writer,
		HealthCheck:       func() bool { return true },
		KillOpenCode:      func() { killed = true },
	})
	time.Sleep(100 * time.Millisecond)

	assert.False(t, killed)
	assert.False(t, writer.HasRelay(),
		"writer must not have relay when injection is skipped for personal key")
}

// --- relayURLHost test ---

func TestRelayURLHost(t *testing.T) {
	tests := []struct {
		rawURL string
		want   string
	}{
		{"https://relay.example.test/path", "https://relay.example.test"},
		{"https://relay.example.test/path", "https://relay.example.test"},
		{"https://relay.example.test", "https://relay.example.test"},
		{"http://localhost:8080/secret", "http://localhost:8080"},
		{"not-a-url", "://"},
		{"", "://"},
	}
	for _, tt := range tests {
		t.Run(tt.rawURL, func(t *testing.T) {
			got := relayURLHost(tt.rawURL)
			assert.Equal(t, tt.want, got)
			assert.NotContains(t, got, "supersecrettoken")
			assert.NotContains(t, got, "/secret")
		})
	}
}

// TestStartRelayInjector_SkipsWhenPreBootApplied verifies the
// Phase D short-circuit: if the materialize subcommand has already
// pre-injected the relay block via the cluster-wide free-models
// ConfigMap, the in-pod injector goroutine MUST exit immediately
// without waiting for opencode health, fetching models, or killing
// opencode.
//
// This is the entire point of Phases A+B+C+D collectively — opencode
// boots ONCE with the final config.
//
// 2026-06-23 cold-start optimization, item #1a (Phase D).
func TestStartRelayInjector_SkipsWhenPreBootApplied(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "agent-config.json")

	// Seed agent-config.json with a pre-injected relay block (as
	// applyRelayConfigPreBoot would have written). The writer's
	// loadExisting will detect provider.opencode-relay and set
	// w.relay → hasRelay() returns true.
	require.NoError(t, os.WriteFile(cfgPath, []byte(`{
		"$schema": "https://opencode.ai/config.json",
		"provider": {
			"opencode-relay": {
				"name": "OpenCode Zen (Free)",
				"npm": "@ai-sdk/openai-compatible",
				"options": {"baseURL": "https://relay.test/", "apiKey": "public"},
				"models": {"free-a": {"name": "Free A", "limit": {"context": 100000, "output": 8000}}}
			}
		},
		"disabled_providers": ["opencode"]
	}`), 0o600))

	writer := opencode.NewConfigWriter(cfgPath)
	require.True(t, writer.HasRelay(),
		"writer must observe pre-injected relay block via loadExisting — "+
			"this is what enables the Phase D short-circuit")

	healthChecks := 0
	killed := false
	startRelayInjector(context.Background(), relayInjectorConfig{
		RelayURL:          "https://relay.test/",
		AgentConfigWriter: writer,
		HealthCheck: func() bool {
			healthChecks++
			return true
		},
		KillOpenCode: func() { killed = true },
	})
	// Give any goroutine a chance to fire.
	time.Sleep(100 * time.Millisecond)

	assert.Zero(t, healthChecks,
		"HealthCheck must not be called — the goroutine must short-circuit before starting")
	assert.False(t, killed,
		"KillOpenCode must not be called — opencode is already booting with the right config")
}

// --- #906 review F3/F4: terminal paths drive state + exactly one outcome ---

// counter deltas (package counters accumulate across tests)
var fetchFailedDelta, noFreeDelta float64

// resetRelayState restores the injector state after a test mutates it.
func resetRelayState(t *testing.T) {
	t.Helper()
	relayFreeModelsState.Store(0)
	t.Cleanup(func() { relayFreeModelsState.Store(0) })
}

// rearmTestCtx is the ctx failure-path tests pass to startRelayInjector:
// since #910 a terminally failing boot spawns the re-arm loop, and this
// ctx's t.Cleanup cancel tears that goroutine down with the test instead
// of leaking it on context.Background() until the 5m default delay fires
// past the test's already-torn-down server/tempdir.
func rearmTestCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return ctx
}

// TestStartRelayInjector_FetchFailedTerminal: a permanently erroring
// GET /api/provider ends at the deadline-exhausted terminal — state 2 (degraded),
// exactly ONE fetch_failed tick, and NO no_free_models tick (the double-Inc
// bug #906 F3 pinned).
func TestStartRelayInjector_FetchFailedTerminal(t *testing.T) {
	resetRelayState(t)
	fetchFailedDelta = -promtestutil.ToFloat64(relayInjectorOutcomes.WithLabelValues("fetch_failed"))
	noFreeDelta = -promtestutil.ToFloat64(relayInjectorOutcomes.WithLabelValues("no_free_models"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	dir := t.TempDir()

	startRelayInjector(rearmTestCtx(t), relayInjectorConfig{
		RelayURL:          "https://relay.example.test/path",
		OpenCodeBaseURL:   srv.URL,
		AuthJSONPath:      filepath.Join(dir, "auth.json"), // absent → no personal-key skip
		AgentConfigWriter: opencode.NewConfigWriter(filepath.Join(dir, "agent-config.json")),
		KillOpenCode:      func() {},
		HealthCheck:       func() bool { return true },
		FetchRetryDelay:   10 * time.Millisecond,
		FetchDeadline:     150 * time.Millisecond,
	})

	require.Eventually(t, func() bool { return RelayFreeModelsState() == 2 },
		2*time.Second, 10*time.Millisecond,
		"deadline-exhausted fetch must mark the generation degraded (state 2)")
	// Package-level counters accumulate across tests — assert DELTAS.
	fetchFailedDelta += promtestutil.ToFloat64(relayInjectorOutcomes.WithLabelValues("fetch_failed"))
	noFreeDelta += promtestutil.ToFloat64(relayInjectorOutcomes.WithLabelValues("no_free_models"))
	assert.InDelta(t, 1.0, fetchFailedDelta, 0,
		"exactly one fetch_failed tick")
	assert.InDelta(t, 0.0, noFreeDelta, 0,
		"fetch_failed must NOT also tick no_free_models (F3: one outcome, one tick)")
}

// TestStartRelayInjector_CatalogEmptyTerminal: a healthy but EMPTY
// catalog ends at the no_free_models terminal — state 2, one
// no_free_models tick.
func TestStartRelayInjector_CatalogEmptyTerminal(t *testing.T) {
	resetRelayState(t)
	fetchFailedDelta = -promtestutil.ToFloat64(relayInjectorOutcomes.WithLabelValues("fetch_failed"))
	noFreeDelta = -promtestutil.ToFloat64(relayInjectorOutcomes.WithLabelValues("no_free_models"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer srv.Close()
	dir := t.TempDir()

	startRelayInjector(rearmTestCtx(t), relayInjectorConfig{
		RelayURL:          "https://relay.example.test/path",
		OpenCodeBaseURL:   srv.URL,
		AuthJSONPath:      filepath.Join(dir, "auth.json"),
		AgentConfigWriter: opencode.NewConfigWriter(filepath.Join(dir, "agent-config.json")),
		KillOpenCode:      func() {},
		HealthCheck:       func() bool { return true },
		FetchRetryDelay:   10 * time.Millisecond,
		FetchDeadline:     150 * time.Millisecond,
	})

	require.Eventually(t, func() bool { return RelayFreeModelsState() == 2 },
		2*time.Second, 10*time.Millisecond,
		"empty catalog past deadline must mark the generation degraded (state 2)")
	noFreeDelta += promtestutil.ToFloat64(relayInjectorOutcomes.WithLabelValues("no_free_models"))
	fetchFailedDelta += promtestutil.ToFloat64(relayInjectorOutcomes.WithLabelValues("fetch_failed"))
	assert.InDelta(t, 1.0, noFreeDelta, 0, "one no_free_models tick")
	assert.InDelta(t, 0.0, fetchFailedDelta, 0, "the two failure modes stay distinct (F3)")
}

// TestStartRelayInjector_SuccessTerminal: a catalog with a free model
// completes the injection — state 1 (ok).
func TestStartRelayInjector_SuccessTerminal(t *testing.T) {
	resetRelayState(t)
	srv := relayCatalogServer(t, []string{"opencode"}, relayFreeCatalog())
	dir := t.TempDir()

	startRelayInjector(context.Background(), relayInjectorConfig{
		RelayURL:          "https://relay.example.test/path",
		OpenCodeBaseURL:   srv.URL,
		OpenCodePassword:  "pw",
		AuthJSONPath:      filepath.Join(dir, "auth.json"),
		AgentConfigWriter: opencode.NewConfigWriter(filepath.Join(dir, "agent-config.json")),
		KillOpenCode:      func() {},
		HealthCheck:       func() bool { return true },
	})

	require.Eventually(t, func() bool { return RelayFreeModelsState() == 1 },
		2*time.Second, 10*time.Millisecond,
		"successful injection must mark the generation ok (state 1)")
}

// TestUpdateAuthJSONForRelay_CrossUIDMode (2026-08-29 + 2026-09-06
// regressions): the auth store is written across the uid split — this
// writer runs as the uid-2000 sidecar boot while uid-1000 opencode READS
// AND WRITES the file through the ~/.local/opencode symlink. A 0600
// landing made every custom provider unresolvable fleet-wide (#1119,
// ModelUnavailableError — the read half). 0640 fixed the read but left
// opencode unable to WRITE its own auth store: every PUT /auth died
// PermissionDenied, provider registration failed at boot, and the model
// registry came up empty — "Model unavailable" for EVERY provider on any
// pod whose auth.json the sidecar created (#1296, the write half; the
// mode must be 0660: shared-gid read AND write).
func TestUpdateAuthJSONForRelay_CrossUIDMode(t *testing.T) {
	dir := t.TempDir()
	authPath := filepath.Join(dir, "auth.json")

	t.Run("create lands 0660", func(t *testing.T) {
		require.NoError(t, updateAuthJSONForRelay(authPath))
		info, err := os.Stat(authPath)
		require.NoError(t, err)
		require.Equal(t, fs.FileMode(0o660), info.Mode().Perm(), "auth.json must be shared-gid read+write (#1296: opencode PUTs /auth through it)")
	})

	t.Run("legacy 0600 file is repaired on rewrite", func(t *testing.T) {
		require.NoError(t, os.WriteFile(authPath,
			[]byte(`{"thekaocloud":{"type":"api","key":"sk-legacy"}}`), 0o600))
		require.NoError(t, updateAuthJSONForRelay(authPath))
		info, err := os.Stat(authPath)
		require.NoError(t, err)
		require.Equal(t, fs.FileMode(0o660), info.Mode().Perm(),
			"WriteFile perm applies only on CREATE — the rewrite must explicitly repair legacy 0600/0640 modes")
		// The preserved entry survives the repair.
		data, err := os.ReadFile(authPath)
		require.NoError(t, err)
		require.Contains(t, string(data), "sk-legacy")
		require.Contains(t, string(data), "opencode-relay")
	})
}

// TestFetchFreeModels_WireDriftCorruption (leg-10, epic-71 / leg10-pins,
// #1312 — r2 sweep): the four canonical corruption shapes riding a 200
// on GET /api/provider must fail AT THE PARSE — a lenient decode would
// hand the relay injector a phantom (empty) free-model catalog.
func TestFetchFreeModels_WireDriftCorruption(t *testing.T) {
	for _, mode := range []struct {
		name string
		body string
	}{
		{"invalid_json", `{"data":[{"id":"opencode"`},
		{"trailing_garbage", `{"data":[{"id":"opencode"}]}garbage`},
		{"empty_body", ``},
		{"html_error_page", `<html><body>502 Bad Gateway</body></html>`},
	} {
		t.Run(mode.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(mode.body))
			}))
			t.Cleanup(srv.Close)

			models, err := fetchFreeModels(context.Background(), srv.URL, "pw")
			require.Error(t, err, "a corrupted 200 must never parse as a model catalog")
			assert.Empty(t, models, "no phantom free-model list escapes the injector")
		})
	}
}
