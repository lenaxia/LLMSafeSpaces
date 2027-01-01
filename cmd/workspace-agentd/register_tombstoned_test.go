// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// tsk-worldly-coach-dines: a register the platform answers tombstoned
// (410 {"reason":"tombstoned"}) drops the id for good — no retry from the
// warm worker, no re-enqueue from the emission translator or the session
// tracker. Any other failure (a 500) keeps the retry/backoff.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tombPlatform answers every register with one fixed status; the registry
// pull always lists nothing.
type tombPlatform struct {
	mu        sync.Mutex
	status    int
	body      string
	registers map[string]int
}

func (p *tombPlatform) count(id string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.registers[id]
}

func tombSetup(t *testing.T, status int, body string) *tombPlatform {
	t.Helper()
	p := &tombPlatform{status: status, body: body, registers: map[string]int{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/v1/session-registry":
			_ = json.NewEncoder(w).Encode(map[string]any{"sessions": []any{}})
		case "/internal/v1/session-register":
			var req struct {
				SessionID string `json:"sessionID"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			p.mu.Lock()
			p.registers[req.SessionID]++
			p.mu.Unlock()
			w.WriteHeader(p.status)
			_, _ = w.Write([]byte(p.body))
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("{}"))
		}
	}))
	t.Cleanup(srv.Close)

	// Isolation without pinERSetup: it swaps the package-global log,
	// which races goroutines other tests leak. This test never writes it.
	setupPodSessionEnv(t, srv)

	resetShortIDWarmForTest(t)
	t.Cleanup(func() { resetShortIDWarmForTest(t) })
	oldStore := sessionShortIDsAtomic.Load()
	sessionShortIDsAtomic.Store(newSessionShortIDStore(filepath.Join(t.TempDir(), "replica.json")))
	t.Cleanup(func() { sessionShortIDsAtomic.Store(oldStore) })
	withShortIDWarmPullInterval(t, time.Millisecond)
	return p
}

func warmTracked(id string) (pending, backedOff, tombstoned bool) {
	warmMu.Lock()
	defer warmMu.Unlock()
	_, pending = warmPending[id]
	_, backedOff = warmBackoff[id]
	_, tombstoned = warmTombstoned[id]
	return
}

func TestRegisterTombstoned_DropsIDNoRetryNoReEnqueue(t *testing.T) {
	platform := tombSetup(t, http.StatusGone, `{"code":"session_gone","reason":"tombstoned","error":"deleted"}`)
	const id = "ses_d2fac14fbffe5R3AIXKPGw8Hwb"

	require.Empty(t, emissionIDTranslator(id))
	pinERDriveWorker(t, id, func() bool {
		_, _, gone := warmTracked(id)
		return gone
	})
	require.Equal(t, 1, platform.count(id), "the first miss registers once")
	pending, backedOff, gone := warmTracked(id)
	assert.True(t, gone, "a tombstoned answer marks the id")
	assert.False(t, pending, "the id leaves the pending set")
	assert.False(t, backedOff, "the id leaves the backoff set")

	// The emission path (sessionstate_wiring.go emissionIDTranslator) and
	// the tracker arm (warmSessionShortIDsOnMiss) must not re-enqueue it.
	for i := 0; i < 5; i++ {
		require.Empty(t, emissionIDTranslator(id))
		warmSessionShortIDsOnMiss(id)
	}
	pending, backedOff, _ = warmTracked(id)
	assert.False(t, pending, "no re-enqueue from the emission path")
	assert.False(t, backedOff)
	assert.False(t, emissionMissFirstWarn(id), "a dropped id never warns again")

	// Run the worker past the backoff floor: nothing may re-register it.
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	warmSessionShortIDsOnMiss(id)
	shortIDWarmWorker(ctx)
	assert.Equal(t, 1, platform.count(id), "a tombstoned id is never retried")
}

func TestRegisterTombstoned_ServerErrorStillRetries(t *testing.T) {
	platform := tombSetup(t, http.StatusInternalServerError, `{"error":"failed to register session"}`)
	const id = "ses_register_500"

	require.Empty(t, emissionIDTranslator(id))
	pinERDriveWorker(t, id, func() bool { return platform.count(id) >= 2 })

	assert.GreaterOrEqual(t, platform.count(id), 2, "a 500 keeps today's retry/backoff")
	pending, backedOff, gone := warmTracked(id)
	assert.False(t, gone, "a 500 is never read as tombstoned")
	assert.True(t, pending, "the id stays pending for the next retry")
	assert.True(t, backedOff, "the id stays under backoff")
}
