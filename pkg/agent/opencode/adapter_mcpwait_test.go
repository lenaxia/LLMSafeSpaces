// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// adapter_mcpwait_test.go — the #1312 MCP-startup wait's pins: the
// per-generation status predicates (preserved from the service's raw
// wait), the ready-in-one-poll wire, the 404 fast-proceed (route
// absent — nothing to wait for), the bounded timeout that still
// PROCEEDS to the create, and the ctx-cancellation exit.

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
		if r.URL.Path == "/mcp" || r.URL.Path == "/api/mcp" {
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
// client pinned to the fixture's generation (the wait's route choice
// rides the same isV2Server read the verb dispatch uses).
func mcpWaitAdapter(t *testing.T, f *mcpWaitFixture, v2 bool) (*Adapter, *Client) {
	t.Helper()
	pw, ip := staticResolver("127.0.0.1", testPassword)
	a := NewAdapter(pw, ip, zap.NewNop())
	c := NewClient(f.URL, testPassword, zap.NewNop(), WithHTTPClient(f.Client()))
	c.PinServerGeneration(v2)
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

// The V1 predicate (the 1.x status map), preserved from the service's
// raw wait: every server connected → ready; pending/failed or an
// empty map → not ready (no error — the wait keeps polling); an
// unparseable body → error.
func TestMCPReadyV1_Predicate(t *testing.T) {
	ready, err := mcpReadyV1([]byte(`{"llmsafespaces":{"status":"connected"},"remote":{"status":"connected"}}`))
	require.NoError(t, err)
	assert.True(t, ready, "every server connected")

	notReady := map[string]string{
		"a pending server": `{"llmsafespaces":{"status":"connected"},"remote":{"status":"pending"}}`,
		"a failed server":  `{"llmsafespaces":{"status":"failed"}}`,
		"an empty map":     `{}`,
	}
	for name, body := range notReady {
		ready, err := mcpReadyV1([]byte(body))
		assert.NoError(t, err, name)
		assert.False(t, ready, name)
	}

	for name, body := range map[string]string{
		"not an object":    `[]`,
		"unparseable body": `<html>shell</html>`,
	} {
		_, err := mcpReadyV1([]byte(body))
		assert.Error(t, err, name)
	}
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

// The generation dispatch: a V1-pinned client polls GET /mcp, a
// V2-pinned client polls GET /api/mcp — one poll when all servers
// report connected.
func TestWaitForMCPServers_GenerationRoutes_OnePollReady(t *testing.T) {
	for _, tc := range []struct {
		name  string
		v2    bool
		route string
		body  string
	}{
		{
			name:  "1.x polls the flat map",
			v2:    false,
			route: "GET /mcp",
			body:  `{"llmsafespaces":{"status":"connected"}}`,
		},
		{
			name:  "2.x polls the server list",
			v2:    true,
			route: "GET /api/mcp",
			body:  `{"location":{},"data":[{"name":"llmsafespaces","status":{"status":"connected"}}]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMCPWaitFixture(t, http.StatusOK, tc.body)
			a, c := mcpWaitAdapter(t, f, tc.v2)
			require.NoError(t, a.waitForMCPServers(context.Background(), c))
			assert.Equal(t, []string{tc.route}, f.requests,
				"the wait dials its generation's status route exactly once when ready")
		})
	}
}

// The 404 fast-proceed: the status route is absent from the binary —
// the wait returns ready after ONE poll (nothing to wait for; a 10s
// poll of a route that cannot appear is pure latency burn). Test
// fakes that model only the create route ride this path.
func TestWaitForMCPServers_RouteAbsent_ProceedsImmediately(t *testing.T) {
	f := newMCPWaitFixture(t, http.StatusNotFound, `{"name":"NotFoundError"}`)
	a, c := mcpWaitAdapter(t, f, true)
	require.NoError(t, a.waitForMCPServers(context.Background(), c))
	assert.Equal(t, []string{"GET /api/mcp"}, f.requests, "exactly one poll — no bounded retry on an absent route")
}

// The bounded timeout: servers never reach connected → the wait
// exhausts its budget and returns the timeout error. The CALLER
// proceeds anyway (pinned at the CreateSession level: the wait's miss
// never blocks the create).
func TestWaitForMCPServers_NeverReady_TimesOut(t *testing.T) {
	shortMCPWait(t, 60*time.Millisecond, 10*time.Millisecond)
	f := newMCPWaitFixture(t, http.StatusOK, `{"llmsafespaces":{"status":"pending"}}`)
	a, c := mcpWaitAdapter(t, f, false)

	start := time.Now()
	err := a.waitForMCPServers(context.Background(), c)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "waiting for MCP servers")
	assert.GreaterOrEqual(t, time.Since(start), 60*time.Millisecond,
		"the wait polls until its budget, then reports — it never hangs")
	assert.Greater(t, len(f.requests), 1, "a pending server keeps the wait polling")
}

// The ctx exit: a canceled caller context surfaces immediately as the
// wait's verdict — the caller's deadline is the caller's.
func TestWaitForMCPServers_ContextCanceled(t *testing.T) {
	shortMCPWait(t, 60*time.Millisecond, 10*time.Millisecond)
	f := newMCPWaitFixture(t, http.StatusOK, `{"llmsafespaces":{"status":"pending"}}`)
	a, c := mcpWaitAdapter(t, f, false)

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
		case r.URL.Path == "/api/info":
			// 1.18.x: the HTML catch-all — the resolve pins V1.
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<!doctype html>"))
		case r.URL.Path == "/mcp":
			mcpPolls++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"llmsafespaces":{"status":"pending"}}`))
		case r.URL.Path == "/session" && r.Method == http.MethodPost:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"id":"ses_degraded","title":"","status":{"type":"idle"}}}`))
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
