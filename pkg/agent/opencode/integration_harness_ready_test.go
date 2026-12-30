// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package opencode

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// opencode 2.x answers GET /api/info with 503 during its database schema
// bootstrap while the body already carries the version record. A health
// wait that reads only the body returns inside that window, and the
// first status-checked probe (Client.Capabilities) then misclassifies
// the binary as not-2.x — the LEG 4 CI failure on run 51888200932.

func TestWaitForHealthy_IgnoresBootWindow503(t *testing.T) {
	var ready atomic.Bool
	var infoCalls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/global/health" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html></html>"))
			return
		}
		infoCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if !ready.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_, _ = w.Write([]byte(`{"version":"2.5.1"}`))
	}))
	t.Cleanup(ts.Close)

	srv := &opencodeServer{baseURL: ts.URL, t: t}
	readyAt := time.Now().Add(600 * time.Millisecond)
	go func() {
		time.Sleep(time.Until(readyAt))
		ready.Store(true)
	}()

	srv.waitForHealthy(5 * time.Second)

	assert.True(t, ready.Load(), "waitForHealthy must not return while /api/info answers 503")
	assert.GreaterOrEqual(t, infoCalls.Load(), int32(2), "the boot-window 503 must have been observed and retried")
}

func TestWaitForHealthy_Accepts200Info(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/global/health" {
			_, _ = w.Write([]byte("<html></html>"))
			return
		}
		_, _ = w.Write([]byte(`{"version":"2.5.1"}`))
	}))
	t.Cleanup(ts.Close)

	start := time.Now()
	(&opencodeServer{baseURL: ts.URL, t: t}).waitForHealthy(5 * time.Second)
	assert.Less(t, time.Since(start), 2*time.Second, "a 200 /api/info with a version is ready immediately")
}

func TestWaitForHealthy_AcceptsV1Health(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/global/health" {
			_, _ = w.Write([]byte(`{"healthy":true}`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(ts.Close)

	start := time.Now()
	(&opencodeServer{baseURL: ts.URL, t: t}).waitForHealthy(5 * time.Second)
	assert.Less(t, time.Since(start), 2*time.Second, "the 1.x health shape stays ready immediately")
}
