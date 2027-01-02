// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// adapter_mcpwait_test.go — the #1312 MCP-startup wait's pins: the
// 2.x status predicate (preserved from the service's raw wait), the
// ready-in-one-poll wire, the 404 fast-proceed (route absent — nothing
// to wait for), the bounded timeout that still PROCEEDS to the create,
// and the ctx-cancellation exit.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// mcpWaitFixture is a fake opencode pod whose MCP-status route answers
// the given status + body; every request is counted.
type mcpWaitFixture struct {
	*httptest.Server
	requests []string
}

func newMCPWaitFixture(t *testing.T, status int, body string) *mcpWaitFixture {
	t.Helper()
	f := &mcpWaitFixture{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pw, _ := r.BasicAuth()
		if pw != testPassword {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.requests = append(f.requests, r.Method+" "+r.URL.Path)
		if r.URL.Path == "/api/mcp" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(f.Close)
	return f
}

// mcpWaitAdapter builds the wait's call frame: a real Adapter and a
// client at the fixture.
func mcpWaitAdapter(t *testing.T, f *mcpWaitFixture) (*Adapter, *Client) {
	t.Helper()
	pw, ip := staticResolver("127.0.0.1", testPassword)
	a := NewAdapter(pw, ip, zap.NewNop())
	c := NewClient(f.URL, testPassword, zap.NewNop(), WithHTTPClient(f.Client()))
	return a, c
}

// shortMCPWait shortens the wait's budget/spacing for the timeout and
// cancellation pins, restoring the legacy values on cleanup.
func shortMCPWait(t *testing.T, budget, spacing time.Duration) {
	t.Helper()
	origBudget, origSpacing := mcpWaitBudget, mcpPollSpacing
	mcpWaitBudget, mcpPollSpacing = budget, spacing
	t.Cleanup(func() {
		mcpWaitBudget, mcpPollSpacing = origBudget, origSpacing
	})
}

// The V2 predicate (the 2.x server list — {location, data}), same
// posture: every server connected → ready; anything else (pending,
// failed, disabled, needs_auth, or an empty list) keeps the wait
// polling; an unparseable body errors.
func TestMCPReadyV2_Predicate(t *testing.T) {
	ready, err := mcpReadyV2([]byte(`{"location":{"directory":"/ws"},"data":[
		{"name":"llmsafespaces","status":{"status":"connected"}},
		{"name":"remote","status":{"status":"connected"}}]}`))
	require.NoError(t, err)
	assert.True(t, ready, "every server connected")

	notReady := map[string]string{
		"a pending server":  `{"data":[{"name":"a","status":{"status":"pending"}}]}`,
		"a failed server":   `{"data":[{"name":"a","status":{"status":"failed","error":"boom"}}]}`,
		"a disabled server": `{"data":[{"name":"a","status":{"status":"disabled"}}]}`,
		"an empty list":     `{"location":{},"data":[]}`,
	}
	for name, body := range notReady {
		ready, err := mcpReadyV2([]byte(body))
		assert.NoError(t, err, name)
		assert.False(t, ready, name)
	}

	_, err = mcpReadyV2([]byte(`<!doctype html>`))
	assert.Error(t, err, "the 2.x HTML catch-all body is a decode error, not a ready verdict")
}

// The ready wire: the client polls GET /api/mcp — one poll when all
// servers report connected.
func TestWaitForMCPServers_OnePollReady(t *testing.T) {
	f := newMCPWaitFixture(t, http.StatusOK, `{"location":{},"data":[{"name":"llmsafespaces","status":{"status":"connected"}}]}`)
	a, c := mcpWaitAdapter(t, f)
	require.NoError(t, a.waitForMCPServers(context.Background(), c))
	assert.Equal(t, []string{"GET /api/mcp"}, f.requests,
		"the wait dials the status route exactly once when ready")
}

// The 404 fast-proceed: the status route is absent from the binary —
// the wait returns ready after ONE poll (nothing to wait for; a 10s
// poll of a route that cannot appear is pure latency burn). Test
// fakes that model only the create route ride this path.
func TestWaitForMCPServers_RouteAbsent_ProceedsImmediately(t *testing.T) {
	f := newMCPWaitFixture(t, http.StatusNotFound, `{"name":"NotFoundError"}`)
	a, c := mcpWaitAdapter(t, f)
	require.NoError(t, a.waitForMCPServers(context.Background(), c))
	assert.Equal(t, []string{"GET /api/mcp"}, f.requests, "exactly one poll — no bounded retry on an absent route")
}

// The bounded timeout: servers never reach connected → the wait
// exhausts its budget and returns the timeout error. The CALLER
// proceeds anyway (pinned at the CreateSession level: the wait's miss
// never blocks the create).
func TestWaitForMCPServers_NeverReady_TimesOut(t *testing.T) {
	// A budget of many poll spacings, so a loaded runner still fits
	// more than one poll inside it.
	shortMCPWait(t, 300*time.Millisecond, 10*time.Millisecond)
	f := newMCPWaitFixture(t, http.StatusOK, `{"location":{},"data":[{"name":"llmsafespaces","status":{"status":"pending"}}]}`)
	a, c := mcpWaitAdapter(t, f)

	start := time.Now()
	err := a.waitForMCPServers(context.Background(), c)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "waiting for MCP servers")
	assert.GreaterOrEqual(t, time.Since(start), 300*time.Millisecond,
		"the wait polls until its budget, then reports — it never hangs")
	assert.Greater(t, len(f.requests), 1, "a pending server keeps the wait polling")
}

// The ctx exit: a canceled caller context surfaces immediately as the
// wait's verdict — the caller's deadline is the caller's.
func TestWaitForMCPServers_ContextCanceled(t *testing.T) {
	shortMCPWait(t, 60*time.Millisecond, 10*time.Millisecond)
	f := newMCPWaitFixture(t, http.StatusOK, `{"location":{},"data":[{"name":"llmsafespaces","status":{"status":"pending"}}]}`)
	a, c := mcpWaitAdapter(t, f)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := a.waitForMCPServers(ctx, c)
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
}

// The create-level posture: a wait that misses (never-ready status)
// logs and PROCEEDS — the session still gets created. The legacy
// service behavior ("degraded > hung"), now the seam's.
func TestCreateSession_MCPRaceMiss_StillCreates(t *testing.T) {
	shortMCPWait(t, 40*time.Millisecond, 10*time.Millisecond)
	var mcpPolls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pw, _ := r.BasicAuth()
		if pw != testPassword {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case isV2InfoProbe(r):
			writeV2Info(w)
		case r.URL.Path == "/api/mcp":
			mcpPolls++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"location":{},"data":[{"name":"llmsafespaces","status":{"status":"pending"}}]}`))
		case r.URL.Path == "/api/session" && r.Method == http.MethodPost:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"id":"ses_degraded","title":"","time":{"created":1,"updated":1}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	a := newTestAdapter(t, srv)
	s, err := a.CreateSession(context.Background(), "u-1", "ws-1", "")
	require.NoError(t, err, "a missed MCP wait must never block the create — degraded > hung")
	require.NotNil(t, s)
	assert.Equal(t, "ses_degraded", s.ID)
	assert.Greater(t, mcpPolls, 0, "the wait actually polled before giving way")
}
