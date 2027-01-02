// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	sec "github.com/lenaxia/llmsafespaces/pkg/secrets"
)

// fakeOpencodeCredentialStore is an opencode 2.x server reduced to the
// routes the boot sweep touches: GET /api/credential, DELETE
// /api/credential/{id}, POST /api/location/reload. Nothing here
// touches the AWS credential resolver.
type fakeOpencodeCredentialStore struct {
	mu           sync.Mutex
	entries      map[string]string // id -> raw value JSON
	deleteStatus map[string]int
	listFailures int // first N lists answer 503 (opencode's boot window)
	deletes      []string
	reloads      int
	requests     atomic.Int64
}

func newFakeOpencodeCredentialStore(entries map[string]string) *fakeOpencodeCredentialStore {
	return &fakeOpencodeCredentialStore{entries: entries, deleteStatus: map[string]int{}}
}

func (f *fakeOpencodeCredentialStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.requests.Add(1)
	if _, _, ok := r.BasicAuth(); !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/credential":
		if f.listFailures > 0 {
			f.listFailures--
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		ids := make([]string, 0, len(f.entries))
		for id := range f.entries {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		data := []map[string]any{}
		for _, id := range ids {
			data = append(data, map[string]any{
				"id": id, "integrationID": id, "label": id, "active": true,
				"value": json.RawMessage(f.entries[id]),
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/credential/"):
		id := strings.TrimPrefix(r.URL.Path, "/api/credential/")
		f.deletes = append(f.deletes, id)
		if code, ok := f.deleteStatus[id]; ok {
			w.WriteHeader(code)
			return
		}
		if _, ok := f.entries[id]; !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		delete(f.entries, id)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && r.URL.Path == "/api/location/reload":
		f.reloads++
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeOpencodeCredentialStore) has(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.entries[id]
	return ok
}

func fastSweepConfig(t *testing.T, srvURL string, isV2 func() bool) bootCredentialSweepConfig {
	t.Helper()
	return bootCredentialSweepConfig{
		isV2: isV2,
		sweeper: func() bootCredentialSweeper {
			return opencode.NewClient(srvURL, "pw", zaptest.NewLogger(t), opencode.WithServerGeneration(true))
		},
		bound:          500 * time.Millisecond,
		retry:          10 * time.Millisecond,
		attemptTimeout: 2 * time.Second,
		lg:             zaptest.NewLogger(t),
	}
}

func always(v bool) func() bool { return func() bool { return v } }

// TestBootCredentialSweep_RemovesStaleEmptyKeyBedrock is the born-red
// pin for the live 091fa3f6 shape: opencode comes up with the stale
// active amazon-bedrock {"type":"key","key":""} row its PVC store kept
// across the restart; after the boot sweep it is gone, no reload was
// fired, and the real key credential is untouched.
func TestBootCredentialSweep_RemovesStaleEmptyKeyBedrock(t *testing.T) {
	store := newFakeOpencodeCredentialStore(map[string]string{
		"amazon-bedrock": `{"type":"key","key":""}`,
		"openai":         `{"type":"key","key":"sk-live"}`,
	})
	srv := httptest.NewServer(store)
	defer srv.Close()

	out := runBootCredentialSweep(context.Background(), fastSweepConfig(t, srv.URL, always(true)))

	assert.True(t, out.Swept)
	assert.Equal(t, []string{"amazon-bedrock"}, out.Removed)
	assert.False(t, store.has("amazon-bedrock"), "the stale empty-key amazon-bedrock credential must be gone after boot")
	assert.True(t, store.has("openai"), "a credential with a non-empty key must survive the sweep")
	store.mu.Lock()
	defer store.mu.Unlock()
	assert.Equal(t, []string{"amazon-bedrock"}, store.deletes, "no DELETE may target the non-empty key credential")
	assert.Zero(t, store.reloads, "the sweep must not fire a dispose-class location reload")
}

// A clean store: nothing deleted.
func TestBootCredentialSweep_CleanStore(t *testing.T) {
	store := newFakeOpencodeCredentialStore(map[string]string{"openai": `{"type":"key","key":"sk-live"}`})
	srv := httptest.NewServer(store)
	defer srv.Close()

	out := runBootCredentialSweep(context.Background(), fastSweepConfig(t, srv.URL, always(true)))
	assert.True(t, out.Swept)
	assert.Empty(t, out.Removed)
	store.mu.Lock()
	defer store.mu.Unlock()
	assert.Empty(t, store.deletes)
	assert.Zero(t, store.reloads)
}

// A DELETE that keeps failing is not fatal: the sweep gives up at its
// bound, returns, and leaves the non-empty credential alone.
func TestBootCredentialSweep_DeleteFailureNotFatal(t *testing.T) {
	store := newFakeOpencodeCredentialStore(map[string]string{
		"amazon-bedrock": `{"type":"key","key":""}`,
		"openai":         `{"type":"key","key":"sk-live"}`,
	})
	store.deleteStatus["amazon-bedrock"] = http.StatusInternalServerError
	srv := httptest.NewServer(store)
	defer srv.Close()

	start := time.Now()
	out := runBootCredentialSweep(context.Background(), fastSweepConfig(t, srv.URL, always(true)))
	assert.Less(t, time.Since(start), 5*time.Second, "the sweep must stop at its bound")
	assert.False(t, out.Swept)
	require.Error(t, out.LastErr)
	assert.Contains(t, out.LastErr.Error(), "500")
	assert.Greater(t, out.Attempts, 1, "a failed delete is retried within the bound")
	assert.True(t, store.has("openai"))
}

// A 404 on DELETE (already gone) is success.
func TestBootCredentialSweep_DeleteNotFoundIsSuccess(t *testing.T) {
	store := newFakeOpencodeCredentialStore(map[string]string{"amazon-bedrock": `{"type":"key","key":""}`})
	store.deleteStatus["amazon-bedrock"] = http.StatusNotFound
	srv := httptest.NewServer(store)
	defer srv.Close()

	out := runBootCredentialSweep(context.Background(), fastSweepConfig(t, srv.URL, always(true)))
	assert.True(t, out.Swept)
	assert.NoError(t, out.LastErr)
	assert.Equal(t, 1, out.Attempts)
}

// opencode's boot window: the generation latch resolves late and the
// first lists 503. The sweep waits it out and then removes the row.
func TestBootCredentialSweep_WaitsForOpencodeUp(t *testing.T) {
	store := newFakeOpencodeCredentialStore(map[string]string{"amazon-bedrock": `{"type":"key","key":""}`})
	store.listFailures = 3
	srv := httptest.NewServer(store)
	defer srv.Close()

	var latch atomic.Bool
	go func() {
		time.Sleep(50 * time.Millisecond)
		latch.Store(true)
	}()
	cfg := fastSweepConfig(t, srv.URL, latch.Load)
	cfg.bound = 3 * time.Second
	out := runBootCredentialSweep(context.Background(), cfg)
	assert.True(t, out.Swept)
	assert.False(t, store.has("amazon-bedrock"))
	assert.GreaterOrEqual(t, out.Attempts, 4)
}

// A 1.x (or never-resolved) generation sends no HTTP at all.
func TestBootCredentialSweep_NotV2SendsNothing(t *testing.T) {
	store := newFakeOpencodeCredentialStore(map[string]string{"amazon-bedrock": `{"type":"key","key":""}`})
	srv := httptest.NewServer(store)
	defer srv.Close()

	cfg := fastSweepConfig(t, srv.URL, always(false))
	cfg.bound = 50 * time.Millisecond
	out := runBootCredentialSweep(context.Background(), cfg)
	assert.True(t, out.NotV2)
	assert.False(t, out.Swept)
	assert.Zero(t, store.requests.Load())
}

// A canceled boot context ends the sweep promptly.
func TestBootCredentialSweep_ContextCancelEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cfg := fastSweepConfig(t, "http://127.0.0.1:1", always(false))
	cfg.bound = time.Hour
	done := make(chan struct{})
	go func() { runBootCredentialSweep(ctx, cfg); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the sweep must end when the boot context is canceled")
	}
}

// The boot sequence's wait is bounded even when the sweep is still
// running.
func TestWaitBootCredentialSweep_Bounded(t *testing.T) {
	never := make(chan struct{})
	start := time.Now()
	waitBootCredentialSweep(context.Background(), never, 30*time.Millisecond)
	assert.Less(t, time.Since(start), time.Second)

	closed := make(chan struct{})
	close(closed)
	start = time.Now()
	waitBootCredentialSweep(context.Background(), closed, time.Hour)
	assert.Less(t, time.Since(start), time.Second)
}

// A pi workspace has no opencode store: nothing starts.
func TestStartBootCredentialSweep_PiIsNoOp(t *testing.T) {
	done := startBootCredentialSweep(context.Background(), func(k string) string {
		if k == envAgentdHarness {
			return "pi"
		}
		return ""
	}, "pw", zaptest.NewLogger(t))
	select {
	case <-done:
	default:
		t.Fatal("a pi workspace must not run the opencode credential sweep")
	}
}

// The 1.x arm: the auth.json merge drops a stale empty-key entry a
// container restart kept, and keeps real keys and oauth entries.
func TestWriteStagedProvidersToAuthStore_DropsStaleEmptyKeyEntries(t *testing.T) {
	dir := t.TempDir()
	authPath := filepath.Join(dir, "auth.json")
	require.NoError(t, os.WriteFile(authPath, []byte(`{
  "amazon-bedrock": {"type":"api","key":""},
  "legacy-key": {"type":"key","key":""},
  "anthropic": {"type":"api","key":"sk-ant"},
  "zen": {"type":"oauth","refresh":"r","access":"","expires":1}
}`), 0o600))

	var log strings.Builder
	err := writeStagedProvidersToAuthStoreW(&log, authPath, []sec.LLMProviderData{
		{Kind: "amazon_bedrock", Slug: "amazon-bedrock", IsIRSABacked: true, Region: "us-west-2"},
	})
	require.NoError(t, err)

	raw, err := os.ReadFile(authPath)
	require.NoError(t, err)
	var got map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &got))
	assert.NotContains(t, got, "amazon-bedrock")
	assert.NotContains(t, got, "legacy-key")
	assert.Contains(t, got, "anthropic", "a non-empty key must survive the merge")
	assert.Contains(t, got, "zen", "an oauth entry is not a key credential and must survive")
	assert.Contains(t, log.String(), `dropped stale empty-key entry for "amazon-bedrock"`)
}

// The sweep's list→delete holds opencodeCredentialWriteMu: while an
// agentd credential push holds it, the sweep sends nothing.
func TestBootCredentialSweep_SerializedWithCredentialPush(t *testing.T) {
	store := newFakeOpencodeCredentialStore(map[string]string{"amazon-bedrock": `{"type":"key","key":""}`})
	srv := httptest.NewServer(store)
	defer srv.Close()

	opencodeCredentialWriteMu.Lock()
	cfg := fastSweepConfig(t, srv.URL, always(true))
	cfg.bound = 5 * time.Second
	done := make(chan bootCredentialSweepOutcome, 1)
	go func() { done <- runBootCredentialSweep(context.Background(), cfg) }()
	time.Sleep(100 * time.Millisecond)
	assert.Zero(t, store.requests.Load(), "no list/delete may run while a credential push holds the lock")
	opencodeCredentialWriteMu.Unlock()

	select {
	case out := <-done:
		assert.True(t, out.Swept)
		assert.False(t, store.has("amazon-bedrock"))
	case <-time.After(5 * time.Second):
		t.Fatal("the sweep must proceed once the push releases the lock")
	}
}

// The opencode credential stager takes the same lock, so a push waits
// for an in-flight sweep attempt rather than racing it.
func TestNewCredentialStager_HoldsCredentialWriteLock(t *testing.T) {
	stage := newCredentialStager(func(string) string { return "" }, "pw", zaptest.NewLogger(t))
	opencodeCredentialWriteMu.Lock()
	returned := make(chan error, 1)
	go func() { returned <- stage(context.Background(), nil) }()
	select {
	case <-returned:
		opencodeCredentialWriteMu.Unlock()
		t.Fatal("the stager must wait for opencodeCredentialWriteMu")
	case <-time.After(100 * time.Millisecond):
	}
	opencodeCredentialWriteMu.Unlock()
	select {
	case err := <-returned:
		assert.NoError(t, err) // empty batch: PushCredentials no-ops
	case <-time.After(2 * time.Second):
		t.Fatal("the stager must proceed once the lock is free")
	}
}

// The 1.x arm with nothing staged (the provider left the batch after
// the bad write): the drop still runs and the store is rewritten.
func TestWriteStagedProvidersToAuthStore_DropsStaleEmptyKeyEntries_NoProvidersStaged(t *testing.T) {
	dir := t.TempDir()
	authPath := filepath.Join(dir, "auth.json")
	require.NoError(t, os.WriteFile(authPath, []byte(`{"amazon-bedrock":{"type":"api","key":""},"anthropic":{"type":"api","key":"sk-ant"}}`), 0o600))

	require.NoError(t, writeStagedProvidersToAuthStoreW(&strings.Builder{}, authPath, nil))

	raw, err := os.ReadFile(authPath)
	require.NoError(t, err)
	var got map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &got))
	assert.NotContains(t, got, "amazon-bedrock")
	assert.Contains(t, got, "anthropic")
}

// Drop-only mode never touches a store it has nothing to drop from,
// a corrupt store, or a missing one.
func TestWriteStagedProvidersToAuthStore_NoProvidersStagedLeavesStoreAlone(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"clean.json":   `{"anthropic":{"type":"api","key":"sk-ant"}}`,
		"corrupt.json": `{not json`,
	} {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
		require.NoError(t, writeStagedProvidersToAuthStoreW(&strings.Builder{}, p, nil))
		raw, err := os.ReadFile(p)
		require.NoError(t, err)
		assert.Equal(t, content, string(raw), name)
	}
	missing := filepath.Join(dir, "sub", "auth.json")
	require.NoError(t, writeStagedProvidersToAuthStoreW(&strings.Builder{}, missing, nil))
	_, err := os.Stat(filepath.Dir(missing))
	assert.True(t, os.IsNotExist(err), "nothing staged and nothing to drop must create nothing")
}
