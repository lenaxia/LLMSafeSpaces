// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_bridge_dedupe_test.go — the #2257 boundary dedup key at the pi
// bridge's session-message admission (design 0076 §7.1): a command
// carrying an ALREADY-ADMITTED dedupeKey is answered 200 with the
// synthetic "handled" envelope and never reaches the child; a command
// without the key takes the verbatim pass-through path byte-
// identically (the dumb-pipe contract's declared exception is exactly
// one field).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

func TestPiBridgeDedupe_ReAdmissionNoOps(t *testing.T) {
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
	handler := b.handler()
	// The spawned fake-pi child outlives the assertions (it writes its
	// transcript entries asynchronously): shut it down before t.TempDir's
	// cleanup, or the RemoveAll races the child's writes (the CI
	// coverage runner's observed "directory not empty" red).
	t.Cleanup(func() { _ = sup.policy.Shutdown(context.Background()) })

	sid := "dedupetest1"
	createReq := httptest.NewRequest(http.MethodPost, "/v1/pi/sessions/"+sid, strings.NewReader("{}"))
	createReq.SetBasicAuth(agentd.AuthUsername, "test-bridge-pw")
	createRec := httptest.NewRecorder()
	handler.ServeHTTP(createRec, createReq)
	require.Equal(t, http.StatusCreated, createRec.Code, "session create must spawn the child")

	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/pi/sessions/"+sid+"/rpc", strings.NewReader(body))
		req.SetBasicAuth(agentd.AuthUsername, "test-bridge-pw")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// First admission: the command reaches the child (the fake's
	// prompt answers a disposition).
	first := post(`{"type":"prompt","message":"wake one","dedupeKey":"evt-1"}`)
	require.Equal(t, http.StatusOK, first.Code, "the first admission posts to the child")
	var env struct {
		Type    string `json:"type"`
		Command string `json:"command"`
		Success *bool  `json:"success"`
		Data    struct {
			Disposition string `json:"disposition"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(first.Body.Bytes(), &env))
	require.True(t, *env.Success)

	// RE-ADMISSION of the seen key: 200, the synthetic handled
	// envelope, and the child is never reached.
	second := post(`{"type":"prompt","message":"wake one (retry)","dedupeKey":"evt-1"}`)
	require.Equal(t, http.StatusOK, second.Code, "re-admission of a seen key answers 200")
	require.NoError(t, json.Unmarshal(second.Body.Bytes(), &env))
	require.True(t, *env.Success, "the no-op is a success verdict (200)")
	assert.Equal(t, "prompt", env.Command)
	assert.Equal(t, "handled", env.Data.Disposition, "the synthetic disposition — no run started, nothing enqueued")

	// A DIFFERENT key on the same session reaches the child again
	// (dedup is per key, not per session mute).
	third := post(`{"type":"prompt","message":"wake two","dedupeKey":"evt-2"}`)
	require.Equal(t, http.StatusOK, third.Code)
	require.NoError(t, json.Unmarshal(third.Body.Bytes(), &env))
	require.True(t, *env.Success)
	assert.NotEqual(t, "handled", env.Data.Disposition, "a fresh key is a fresh admission")

	// A command WITHOUT the key takes the verbatim path (the
	// pass-through shape is unchanged — the declared exception is one
	// field).
	bare := post(`{"type":"prompt","message":"bare wake"}`)
	require.Equal(t, http.StatusOK, bare.Code)
	require.NoError(t, json.Unmarshal(bare.Body.Bytes(), &env))
	require.True(t, *env.Success)
	assert.NotEqual(t, "handled", env.Data.Disposition, "the bare command reached the child")
}

func TestPiBridgeDedupe_LedgerBounds(t *testing.T) {
	l := newBridgeDedupeLedger()
	l.now = func() time.Time { return time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC) }

	assert.True(t, l.admit("k1"), "the first admission is new")
	assert.False(t, l.admit("k1"), "the re-admission no-ops")
	assert.True(t, l.admit("k2"), "a different key is new")

	// The verdict is per session by construction: another session owns
	// its OWN ledger (dedupeLedgerFor), so its k1 is new.
	l2s := newBridgeDedupeLedger()
	assert.True(t, l2s.admit("k1"), "another session's ledger is independent")

	// The TTL expiry re-admits (a retry older than the record it
	// belongs to is no longer a retry).
	l.now = func() time.Time { return time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC) } // +24h
	assert.True(t, l.admit("k1"), "the expired key re-admits")

	// The LRU bound: the oldest key evicts at capacity.
	l2 := newBridgeDedupeLedger()
	for i := 0; i < bridgeDedupeMax+8; i++ {
		l2.admit(fmt.Sprintf("k-%d", i))
	}
	assert.True(t, l2.admit("k-0"), "the evicted oldest key re-admits as new (the bound is 256)")
	assert.False(t, l2.admit(fmt.Sprintf("k-%d", bridgeDedupeMax+7)), "the newest key is still seen (the no-op verdict)")
}

func TestPiBridgeDedupe_NoopResponseShape(t *testing.T) {
	raw := dedupeNoopResponse("prompt")
	var env struct {
		Type    string `json:"type"`
		Command string `json:"command"`
		Success bool   `json:"success"`
		Data    struct {
			Disposition string `json:"disposition"`
			Deduped     bool   `json:"deduped"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(raw, &env))
	assert.Equal(t, "response", env.Type)
	assert.Equal(t, "prompt", env.Command)
	assert.True(t, env.Success)
	assert.Equal(t, "handled", env.Data.Disposition)
	assert.True(t, env.Data.Deduped)

	// The key extraction is the ONLY inspected field.
	assert.Equal(t, "evt-9", bridgeDedupeKeyOf(map[string]any{"type": "prompt", "dedupeKey": "evt-9"}))
	assert.Equal(t, "", bridgeDedupeKeyOf(map[string]any{"type": "prompt"}))
	assert.Equal(t, "", bridgeDedupeKeyOf(map[string]any{"type": "prompt", "dedupeKey": 42}))
	assert.Equal(t, "", bridgeDedupeKeyOf(nil))
}

// --- review round 0: the failed-forward retry (the at-least-once leg) ------------

// stubHandleCallRaw is the child-side stub: CallRaw counts the
// commands that actually reached "the child" and answers one fixed
// real envelope.
type stubHandleCallRaw struct {
	mu       sync.Mutex
	calls    int
	envelope []byte
}

func (h *stubHandleCallRaw) Call(_ context.Context, _ map[string]any) ([]byte, error) {
	return h.envelope, nil
}

func (h *stubHandleCallRaw) CallRaw(_ context.Context, _ map[string]any) ([]byte, error) {
	h.mu.Lock()
	h.calls++
	h.mu.Unlock()
	return h.envelope, nil
}

func (h *stubHandleCallRaw) Generation() uint64 { return 1 }
func (h *stubHandleCallRaw) Restarts() int      { return 0 }

// stubPolicyFailFirstAttach fails the FIRST Attach per session (the
// child-restart window — the retryable 502 class the worker books)
// and hands out the inner handle afterwards.
type stubPolicyFailFirstAttach struct {
	seen   map[string]bool
	handle piSessionHandle
}

func (p *stubPolicyFailFirstAttach) Attach(_ context.Context, id string) (piSessionHandle, error) {
	if p.seen == nil {
		p.seen = map[string]bool{}
	}
	if !p.seen[id] {
		p.seen[id] = true
		return nil, fmt.Errorf("pi per-session policy: session %q supervisor exited", id)
	}
	return p.handle, nil
}

func (p *stubPolicyFailFirstAttach) Release(string)                   {}
func (p *stubPolicyFailFirstAttach) Snapshot() harnessStatusSnapshot  { return harnessStatusSnapshot{} }
func (p *stubPolicyFailFirstAttach) ReconcileDir()                    {}
func (p *stubPolicyFailFirstAttach) HealthPoll(_ context.Context)     {}
func (p *stubPolicyFailFirstAttach) ReapIdle(_ time.Time) int         { return 0 }
func (p *stubPolicyFailFirstAttach) Shutdown(_ context.Context) error { return nil }

// TestPiBridgeDedupe_RetryAfterAttachFailure pins the review round 0
// correctness finding: an admission whose command never reached the
// child (attach 502 — the pod-restart window) must NOT poison the
// key. The worker's legitimate retry re-admits and reaches the child
// (a LOST wake acked delivered is the #2257 anti-pattern); a retry
// after a SUCCESSFUL delivery still no-ops (the at-most-once-per-key
// contract, unchanged).
func TestPiBridgeDedupe_RetryAfterAttachFailure(t *testing.T) {
	withTestLogger(t)
	handle := &stubHandleCallRaw{envelope: []byte(
		`{"type":"response","command":"prompt","success":true,"data":{"disposition":"accepted","stub":true}}`)}
	sup := &piSupervisor{
		log:       zap.NewNop(),
		policy:    &stubPolicyFailFirstAttach{handle: handle},
		agg:       newPiStateAggregator(),
		cfg:       piSpawnConfig{},
		pollEvery: time.Hour,
	}
	b := newPiBridge(sup, "test-bridge-pw")
	handler := b.handler()
	sid := "retryafter502"

	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/pi/sessions/"+sid+"/rpc", strings.NewReader(body))
		req.SetBasicAuth(agentd.AuthUsername, "test-bridge-pw")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// FIRST delivery: the attach fails (the child is restarting) — a
	// 502, and the child was never reached.
	first := post(`{"type":"prompt","message":"wake one","dedupeKey":"evt-r"}`)
	require.Equal(t, http.StatusBadGateway, first.Code, "the failed forward answers 502 (the retryable class)")

	// The RETRY (the worker's at-least-once leg, the SAME key): it
	// must reach the child — never the synthetic handled no-op — and
	// answer with the child's REAL envelope.
	second := post(`{"type":"prompt","message":"wake one","dedupeKey":"evt-r"}`)
	require.Equal(t, http.StatusOK, second.Code, "the retry re-admits after the failed forward")
	var env struct {
		Type    string `json:"type"`
		Command string `json:"command"`
		Success bool   `json:"success"`
		Data    struct {
			Disposition string `json:"disposition"`
			Stub        bool   `json:"stub"`
			Deduped     bool   `json:"deduped"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(second.Body.Bytes(), &env))
	assert.True(t, env.Success)
	assert.Equal(t, "accepted", env.Data.Disposition, "the child's REAL envelope, not the synthetic handled one")
	assert.True(t, env.Data.Stub, "the child's own marker crossed verbatim")
	assert.False(t, env.Data.Deduped)
	handle.mu.Lock()
	calls := handle.calls
	handle.mu.Unlock()
	assert.Equal(t, 1, calls, "exactly one command reached the child")

	// After the SUCCESSFUL delivery the no-op contract is unchanged:
	// a third POST of the same key answers the synthetic handled
	// envelope and the child is not reached again.
	third := post(`{"type":"prompt","message":"wake one (again)","dedupeKey":"evt-r"}`)
	require.Equal(t, http.StatusOK, third.Code)
	require.NoError(t, json.Unmarshal(third.Body.Bytes(), &env))
	assert.True(t, env.Success)
	assert.Equal(t, "handled", env.Data.Disposition)
	assert.True(t, env.Data.Deduped)
	handle.mu.Lock()
	calls = handle.calls
	handle.mu.Unlock()
	assert.Equal(t, 1, calls, "the child is never reached twice for one key")
}
