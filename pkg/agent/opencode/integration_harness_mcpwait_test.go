//go:build integration

// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// integration_harness_mcpwait_test.go — the strict harness MCP wait's
// unhappy shapes (#2621 review). WaitMCPConnected guards every
// real-binary leg that asserts on a tool call; if its strict branch
// regressed (an inverted deadline, a 404 or a pending list read as
// ready), those legs would prompt before the MCP connect again and
// flake under lag with nothing red. These pins need no binary: the
// status route is an httptest fake.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

const (
	mcpV1Pending   = `{"llmsafespaces":{"status":"pending"}}`
	mcpV1Connected = `{"llmsafespaces":{"status":"connected"}}`
	mcpV2Pending   = `{"location":{},"data":[{"name":"llmsafespaces","status":{"status":"pending"}}]}`
	mcpV2Connected = `{"location":{},"data":[{"name":"llmsafespaces","status":{"status":"connected"}}]}`
)

// scriptedMCPStatus is a fake opencode status route whose answer can
// change mid-wait; every status-route poll is counted.
type scriptedMCPStatus struct {
	*httptest.Server
	mu     sync.Mutex
	status int
	body   string
	polls  atomic.Int32
	paths  []string
}

func newScriptedMCPStatus(t *testing.T, status int, body string) *scriptedMCPStatus {
	t.Helper()
	f := &scriptedMCPStatus{status: status, body: body}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mcp", "/api/mcp":
			f.mu.Lock()
			st, b := f.status, f.body
			f.paths = append(f.paths, r.URL.Path)
			f.mu.Unlock()
			f.polls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(st)
			_, _ = w.Write([]byte(b))
		case "/api/info":
			// The 2.x info record: ResolvedGeneration reads it as 2.x.
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version":"2.5.1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *scriptedMCPStatus) set(status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.body = status, body
}

func (f *scriptedMCPStatus) client(v2 bool) *Client {
	c := NewClient(f.URL, testPassword, zap.NewNop(), WithHTTPClient(f.Client()))
	c.PinServerGeneration(v2)
	return c
}

// Ready on the first poll: one GET on the generation's own route, nil.
func TestIntegrationHarness_WaitMCPConnected_ReadyOnePoll(t *testing.T) {
	for _, tc := range []struct {
		name string
		v2   bool
		body string
		path string
	}{
		{"v1", false, mcpV1Connected, "/mcp"},
		{"v2", true, mcpV2Connected, "/api/mcp"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newScriptedMCPStatus(t, http.StatusOK, tc.body)
			require.NoError(t, waitMCPConnectedStrict(f.client(tc.v2), 2*time.Second, 10*time.Millisecond))
			assert.Equal(t, []string{tc.path}, f.paths)
		})
	}
}

// Pending, then connected: the wait keeps polling through the pending
// window and returns only once the route reports connected. This is
// the netlag shape (the connect lands seconds after health).
func TestIntegrationHarness_WaitMCPConnected_PendingThenConnected(t *testing.T) {
	f := newScriptedMCPStatus(t, http.StatusOK, mcpV2Pending)
	done := make(chan error, 1)
	go func() { done <- waitMCPConnectedStrict(f.client(true), 5*time.Second, 10*time.Millisecond) }()

	require.Eventually(t, func() bool { return f.polls.Load() >= 3 }, 2*time.Second, 5*time.Millisecond,
		"a pending server keeps the wait polling")
	select {
	case err := <-done:
		t.Fatalf("the wait returned (%v) while the server was still pending", err)
	default:
	}

	f.set(http.StatusOK, mcpV2Connected)
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("the wait did not return after the server reported connected")
	}
}

// Never connected: the bound runs out and the verdict is an error
// naming the bound and the last poll. Covers both generations and the
// empty list (an empty list is the status surface still booting).
func TestIntegrationHarness_WaitMCPConnected_NeverConnected_Errors(t *testing.T) {
	for _, tc := range []struct {
		name string
		v2   bool
		body string
	}{
		{"v1-pending", false, mcpV1Pending},
		{"v2-pending", true, mcpV2Pending},
		{"v2-empty", true, `{"location":{},"data":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newScriptedMCPStatus(t, http.StatusOK, tc.body)
			start := time.Now()
			err := waitMCPConnectedStrict(f.client(tc.v2), 150*time.Millisecond, 10*time.Millisecond)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "not connected within 150ms")
			assert.Contains(t, err.Error(), "servers not yet connected")
			assert.GreaterOrEqual(t, time.Since(start), 150*time.Millisecond, "the wait holds for its whole bound")
			assert.Greater(t, f.polls.Load(), int32(1), "the wait polls repeatedly within the bound")
		})
	}
}

// The deliberate divergence from production: the production wait
// treats a 404 status route as "nothing to wait for" and proceeds
// (pinned by TestWaitForMCPServers_RouteAbsent_ProceedsImmediately).
// The strict harness wait must NOT: on the pinned binary a missing
// route means the leg cannot know the tools are there, so it keeps
// polling and then fails, carrying the 404 in its verdict.
func TestIntegrationHarness_WaitMCPConnected_RouteAbsent_IsFailure(t *testing.T) {
	f := newScriptedMCPStatus(t, http.StatusNotFound, `{"name":"NotFoundError"}`)

	// Same fixture, production wait: proceeds (nil) — the contrast.
	a := &Adapter{}
	require.NoError(t, a.waitForMCPServers(context.Background(), f.client(true)))

	err := waitMCPConnectedStrict(f.client(true), 100*time.Millisecond, 10*time.Millisecond)
	require.Error(t, err, "a 404 status route is never ready for the strict wait")
	assert.Contains(t, err.Error(), "status 404")
	assert.Greater(t, f.polls.Load(), int32(2), "the strict wait keeps polling a 404 until its bound")
}

// The method's own contract: when the bound runs out it FAILS the test
// (t.Fatalf), never returns to let the leg prompt degraded. Proven in a
// child process, because a fatal in this process would fail this test.
func TestIntegrationHarness_WaitMCPConnected_TimeoutFailsTheTest(t *testing.T) {
	if os.Getenv("WAIT_MCP_FATAL_CHILD") == "1" {
		f := newScriptedMCPStatus(t, http.StatusOK, mcpV2Pending)
		s := &opencodeServer{baseURL: f.URL, t: t}
		s.WaitMCPConnected(300 * time.Millisecond)
		t.Log("WAIT_MCP_RETURNED")
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestIntegrationHarness_WaitMCPConnected_TimeoutFailsTheTest$", "-test.v") //nolint:gosec // re-exec of this test binary
	cmd.Env = append(os.Environ(), "WAIT_MCP_FATAL_CHILD=1")
	out, err := cmd.CombinedOutput()
	require.Error(t, err, "the child must fail: %s", out)
	assert.Contains(t, string(out), "opencode MCP servers not connected within 300ms")
	assert.Contains(t, string(out), "a turn started now would find no MCP tools")
	assert.NotContains(t, string(out), "WAIT_MCP_RETURNED", "WaitMCPConnected must not return on timeout")
}
