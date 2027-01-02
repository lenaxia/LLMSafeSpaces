// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// agent_reload_pi_test.go — issue #2174 (parent #2164 scope 6) pins at
// the API handler seam: a pi-bound workspace's reload/drain legs probe
// the BRIDGE status shape (the factory receives the workspace's bound
// harness; the pi arm reads /v1/pi/status), never the opencode
// status shape (2.x GET /api/session/active; the retired 1.x
// /session/status) that 404s on a pi pod — and the completed
// dispatch reports success (no dispose_failed) against the agentd pi
// arm's honest no-op contract.

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"github.com/lenaxia/llmsafespaces/api/internal/interfaces"
	agentpi "github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// piHarnessPtr is the bound-harness pointer on a pi workspace row.
func piHarnessPtr() *string {
	h := "pi"
	return &h
}

// piStatusProbeMock serves the BRIDGE status shape and counts every
// opencode-shaped probe it sees (the wrong-shape counter must stay 0).
type piStatusProbeMock struct {
	srv          *httptest.Server
	bridgeHits   int
	opencodeHits int
	mu           sync.Mutex
}

func newPiStatusProbeMock(t *testing.T, sessions string) *piStatusProbeMock {
	t.Helper()
	m := &piStatusProbeMock{}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		switch {
		case r.URL.Path == "/v1/pi/status" && r.Method == http.MethodGet:
			m.bridgeHits++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"harness":"pi","sessions":` + sessions + `,"sessionsActive":0}`))
		case r.URL.Path == "/api/session/active" || r.URL.Path == "/session/status":
			m.opencodeHits++
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *piStatusProbeMock) counts() (bridge, opencode int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.bridgeHits, m.opencodeHits
}

// piAgentdMock serves the agentd /v1/agent/reload contract for the PI
// arm: honest no-op success (#2174 — the pi response says what
// happened; the API's dispatch treats 200 as reload success).
func piAgentdMock(t *testing.T) (host string, port int) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"harness":"pi","disposed":false}`))
	}))
	srv.Listener = listener
	srv.Start()
	t.Cleanup(srv.Close)
	return "127.0.0.1", listener.Addr().(*net.TCPAddr).Port
}

// TestE2E_DrainMode_PiHarness_ProbesBridgeStatusShape is the born-red
// pin for the status-checker leg: a pi-bound workspace's drain resolves
// the PI arm (the factory receives harness "pi"), probes /v1/pi/status
// only (the opencode-shaped probe count stays zero — pre-#2174 the
// factory fed GetSessionStatuses an opencode client that 404d at the
// bridge and burned the drain to its full timeout), and the completed
// reload reports success with no dispose_failed.
func TestE2E_DrainMode_PiHarness_ProbesBridgeStatusShape(t *testing.T) {
	gin.SetMode(gin.TestMode)

	bridge := newPiStatusProbeMock(t, `{"s1":"idle"}`)
	agentdHost, agentdPort := piAgentdMock(t)

	wsSvc := &e2eWorkspaceSvc{workspaces: map[string]*types.Workspace{
		"ws-1": {ID: "ws-1", UserID: "user-1", Phase: "Active", Harness: piHarnessPtr()},
	}}
	agentDB := &e2eAgentStateStore{states: map[string]*agentState{
		"ws-1": {changedAt: time.Now().Add(-time.Hour), pending: true},
	}}
	pods := &e2ePodResolver{ips: map[string]string{"ws-1": agentdHost}}

	var gotHarness string
	handler := NewAgentReloadHandler(wsSvc, agentDB, pods, &http.Client{Timeout: 5 * time.Second}, nil)
	handler.agentdPort = agentdPort
	handler.SetPasswordGetter(interfaces.PasswordFunc(func(_ context.Context, _ string) (string, error) {
		return "pi-drain-pw", nil
	}))
	handler.SetStatusCheckerFactory(func(harness, podAddr, password string) SessionStatusChecker {
		gotHarness = harness
		// The production selection (api/internal/app
		// status_checker_factory.go) routes pi to the bridge-status
		// client; pin that the handler passes the BOUND harness.
		require.Equal(t, "pi", harness, "the factory must receive the workspace's bound harness")
		return agentpi.NewStatusClient(bridge.srv.URL, password, zaptest.NewLogger(t))
	})

	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("userID", "user-1"); c.Next() })
	router.POST("/workspaces/:id/agent/reload", handler.Reload)

	req := httptest.NewRequest(http.MethodPost, "/workspaces/ws-1/agent/reload?drain=true&drainTimeoutSeconds=5", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code,
		"pi drain must complete against the bridge status shape, body=%s", rec.Body.String())
	assert.NotContains(t, rec.Body.String(), "dispose_failed")
	require.Equal(t, "pi", gotHarness, "the drain leg must resolve the pi arm")

	bridgeHits, opencodeHits := bridge.counts()
	require.GreaterOrEqual(t, bridgeHits, 1, "the drain must probe the bridge status route")
	require.Zero(t, opencodeHits, "no opencode-shaped probe may leave a pi drain leg")
	require.False(t, agentDB.states["ws-1"].pending, "the reload must clear the pending banner state")
}

// TestE2E_ReloadWorkflow_PiHarness_ResyncCompletesWithoutDisposeFailed
// pins the two-sided contract: the agentd PI arm answers the honest
// no-op success, and the API reload completes through it — the
// credential resync path reports success, never 502 dispose_failed.
func TestE2E_ReloadWorkflow_PiHarness_ResyncCompletesWithoutDisposeFailed(t *testing.T) {
	gin.SetMode(gin.TestMode)

	agentdHost, agentdPort := piAgentdMock(t)

	wsSvc := &e2eWorkspaceSvc{workspaces: map[string]*types.Workspace{
		"ws-1": {ID: "ws-1", UserID: "user-1", Phase: "Active", Harness: piHarnessPtr()},
	}}
	agentDB := &e2eAgentStateStore{states: map[string]*agentState{
		"ws-1": {changedAt: time.Now().Add(-time.Hour), pending: true},
	}}
	pods := &e2ePodResolver{ips: map[string]string{"ws-1": agentdHost}}

	handler := NewAgentReloadHandler(wsSvc, agentDB, pods, &http.Client{Timeout: 5 * time.Second}, nil)
	handler.agentdPort = agentdPort
	handler.SetPasswordGetter(interfaces.PasswordFunc(func(_ context.Context, _ string) (string, error) {
		return "pi-resync-pw", nil
	}))

	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("userID", "user-1"); c.Next() })
	router.POST("/workspaces/:id/agent/reload", handler.Reload)

	req := httptest.NewRequest(http.MethodPost, "/workspaces/ws-1/agent/reload", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "body=%s", rec.Body.String())
	assert.NotContains(t, rec.Body.String(), "dispose_failed")
	require.False(t, agentDB.states["ws-1"].pending, "the resync-path reload must clear the pending state")
}

// TestE2E_BulkReload_PiHarness_DrainProbesBridgeShape pins the BULK
// drain leg: reloadOne passes the bound harness to the factory too.
func TestE2E_BulkReload_PiHarness_DrainProbesBridgeShape(t *testing.T) {
	gin.SetMode(gin.TestMode)

	bridge := newPiStatusProbeMock(t, `{}`)
	agentdHost, agentdPort := piAgentdMock(t)

	wsSvc := &e2eWorkspaceSvc{workspaces: map[string]*types.Workspace{
		"ws-1": {ID: "ws-1", UserID: "user-1", Phase: "Active", Harness: piHarnessPtr()},
	}}
	agentDB := &e2eAgentStateStore{states: map[string]*agentState{
		"ws-1": {changedAt: time.Now().Add(-time.Hour), pending: true},
	}}
	pods := &e2ePodResolver{ips: map[string]string{"ws-1": agentdHost}}
	pendingLister := &e2ePendingLister{pending: []*types.WorkspaceMetadata{
		{ID: "ws-1", UserID: "user-1"},
	}}

	var gotHarness string
	handler := NewBulkReloadHandler(pendingLister, wsSvc, agentDB, pods, &http.Client{Timeout: 5 * time.Second}, nil)
	handler.agentdPort = agentdPort
	handler.SetPasswordGetter(interfaces.PasswordFunc(func(_ context.Context, _ string) (string, error) {
		return "pi-bulk-pw", nil
	}))
	handler.SetStatusCheckerFactory(func(harness, podAddr, password string) SessionStatusChecker {
		gotHarness = harness
		return agentpi.NewStatusClient(bridge.srv.URL, password, zaptest.NewLogger(t))
	})

	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("userID", "user-1"); c.Next() })
	router.POST("/users/me/agents/reload", handler.BulkReload)

	req := httptest.NewRequest(http.MethodPost, "/users/me/agents/reload?drain=true&drainTimeoutSeconds=5", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "body=%s", rec.Body.String())
	require.Equal(t, "pi", gotHarness, "the bulk drain leg must resolve the pi arm")

	bridgeHits, opencodeHits := bridge.counts()
	require.GreaterOrEqual(t, bridgeHits, 1)
	require.Zero(t, opencodeHits, "no opencode-shaped probe may leave a pi bulk drain leg")

	var row map[string]any
	require.NoError(t, json.Unmarshal([]byte(strings.SplitN(rec.Body.String(), "\n", 2)[0]), &row))
	assert.Equal(t, "ws-1", row["workspaceId"])
	assert.Equal(t, true, row["disposed"], "row must report reload success, body=%s", rec.Body.String())
}
