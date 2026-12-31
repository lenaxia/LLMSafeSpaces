// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestEmitRegistration_BoundedWhenPlatformSlow — the never-wedge rule
// for emission-time registration: with the platform's session-register
// HUNG, one output over many unknown sessions pays at most one attempt's
// timeout (the first timeout suspends synchronous registration), never
// N sequential timeouts; the unknown ids are omitted, never raw.
func TestEmitRegistration_BoundedWhenPlatformSlow(t *testing.T) {
	var attempts atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/v1/session-register" {
			attempts.Add(1)
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	setupPodSessionEnv(t, srv)
	withShortIDStore(t)
	emitRegisterSuspendedUntil.Store(0)
	t.Cleanup(func() { emitRegisterSuspendedUntil.Store(0) })

	ctx := withEmitBudget(context.Background(), emitRegisterPerOutput)
	start := time.Now()
	for i := 0; i < 10; i++ {
		id := "ses_slowplatform" + string(rune('a'+i))
		require.Empty(t, emitSessionID(ctx, id), "an unregistered session is omitted, never raw")
	}
	elapsed := time.Since(start)
	require.Less(t, elapsed, emitRegisterAttemptTimeout+time.Second,
		"a hung platform costs at most one attempt's timeout per output, got %s", elapsed)
	// One emission attempt (the first timeout suspends the rest); the
	// background warm worker may add its own, never one per id.
	require.LessOrEqual(t, attempts.Load(), int32(2), "the first timeout suspends emission-time registration")
}

// TestEmitRegistration_PerOutputBudget — one output pays at most
// emitRegisterPerOutput synchronous attempts; a budget-less context is
// bounded only by the suspension; a suspension refuses every context.
func TestEmitRegistration_PerOutputBudget(t *testing.T) {
	emitRegisterSuspendedUntil.Store(0)
	t.Cleanup(func() { emitRegisterSuspendedUntil.Store(0) })

	ctx := withEmitBudget(context.Background(), emitRegisterPerOutput)
	allowed := 0
	for i := 0; i < 10; i++ {
		if emitRegisterAllowed(ctx) {
			allowed++
		}
	}
	require.Equal(t, emitRegisterPerOutput, allowed)
	require.True(t, emitRegisterAllowed(context.Background()))

	suspendEmitRegistration()
	require.False(t, emitRegisterAllowed(context.Background()))
	require.False(t, emitRegisterAllowed(withEmitBudget(context.Background(), 5)))
}
