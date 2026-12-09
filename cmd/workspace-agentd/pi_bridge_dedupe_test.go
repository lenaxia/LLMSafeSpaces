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
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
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
