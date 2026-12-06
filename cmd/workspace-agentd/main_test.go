// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// === ListSessions ===

func TestListSessions_HappyPath(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		assert.True(t, ok)
		assert.Equal(t, "opencode", user)
		assert.Equal(t, "testpw", pass)
		switch r.URL.Path {
		case "/session":
			json.NewEncoder(w).Encode([]struct {
				ID string `json:"id"`
			}{
				{ID: "ses_1"},
				{ID: "ses_2"},
			})
		case "/session/ses_1":
			json.NewEncoder(w).Encode(map[string]string{"id": "ses_1", "title": "My Chat"})
		case "/session/ses_2":
			json.NewEncoder(w).Encode(map[string]string{"id": "ses_2", "title": ""})
		}
	}))
	defer server.Close()

	client := &OpenCodeClient{password: "testpw", client: &http.Client{Timeout: 5 * time.Second}}
	origAddr := getAgentAddr()
	defer func() { setAgentAddr(origAddr) }()
	setAgentAddr(server.URL)

	sessions, err := client.ListSessions(context.Background())
	require.NoError(t, err)
	assert.Len(t, sessions, 2)
	assert.Equal(t, "ses_1", sessions[0].ID)
	assert.Equal(t, "My Chat", sessions[0].Title)
	assert.Equal(t, "idle", sessions[0].Status)
	assert.Equal(t, "ses_2", sessions[1].ID)
	assert.Equal(t, "", sessions[1].Title)
}

func TestListSessions_EmptyList(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode([]struct{}{})
	}))
	defer server.Close()

	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
	origAddr := getAgentAddr()
	defer func() { setAgentAddr(origAddr) }()
	setAgentAddr(server.URL)

	sessions, err := client.ListSessions(context.Background())
	require.NoError(t, err)
	assert.Len(t, sessions, 0)
}

func TestListSessions_ServerError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
	origAddr := getAgentAddr()
	defer func() { setAgentAddr(origAddr) }()
	setAgentAddr(server.URL)

	// Server returns 500 but body is empty — decode will fail
	_, err := client.ListSessions(context.Background())
	assert.Error(t, err)
}

func TestListSessions_ConnectionRefused(t *testing.T) {
	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 1 * time.Second}}
	origAddr := getAgentAddr()
	defer func() { setAgentAddr(origAddr) }()
	setAgentAddr("http://127.0.0.1:1") // nothing listening

	_, err := client.ListSessions(context.Background())
	assert.Error(t, err)
}

// === cachedState ===

func TestCachedState_CachesWithinTTL(t *testing.T) {
	callCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		switch r.URL.Path {
		case "/provider":
			json.NewEncoder(w).Encode(map[string][]string{"connected": {"opencode"}})
		case "/config/providers":
			json.NewEncoder(w).Encode(map[string][]struct{}{"providers": {{}}})
		case "/session":
			json.NewEncoder(w).Encode([]struct {
				ID string `json:"id"`
			}{{ID: "ses_1"}})
		case "/session/ses_1":
			json.NewEncoder(w).Encode(map[string]string{"id": "ses_1", "title": "cached"})
		}
	}))
	defer server.Close()

	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
	origAddr := getAgentAddr()
	defer func() { setAgentAddr(origAddr) }()
	setAgentAddr(server.URL)

	cache := &providerCache{}

	// First call populates cache
	connected1, configured1, sessions1, _ := cachedState(context.Background(), client, cache, newSessionStatusTracker(), nil)
	assert.Equal(t, []string{"opencode"}, connected1)
	assert.Equal(t, 1, configured1)
	assert.Len(t, sessions1, 1)
	firstCallCount := callCount

	// Second call within TTL should use cache
	connected2, configured2, sessions2, _ := cachedState(context.Background(), client, cache, newSessionStatusTracker(), nil)
	assert.Equal(t, connected1, connected2)
	assert.Equal(t, configured1, configured2)
	assert.Equal(t, sessions1, sessions2)
	assert.Equal(t, firstCallCount, callCount, "should not make additional HTTP calls within TTL")
}

// === statusz endpoint integration ===

func TestStatuszEndpoint_IncludesSessionsAndDisk(t *testing.T) {
	// Mock opencode server
	opencodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/global/health":
			json.NewEncoder(w).Encode(map[string]interface{}{"healthy": true, "version": "1.0.0"})
		case "/provider":
			json.NewEncoder(w).Encode(map[string][]string{"connected": {"opencode"}})
		case "/config/providers":
			json.NewEncoder(w).Encode(map[string][]struct{}{"providers": {{}}})
		case "/session":
			json.NewEncoder(w).Encode([]struct {
				ID string `json:"id"`
			}{
				{ID: "ses_1"},
			})
		case "/session/ses_1":
			json.NewEncoder(w).Encode(map[string]string{"id": "ses_1", "title": "Test Session"})
		}
	}))
	defer opencodeSrv.Close()

	origAddr := getAgentAddr()
	defer func() { setAgentAddr(origAddr) }()
	setAgentAddr(opencodeSrv.URL)

	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
	cache := &providerCache{}
	tracker := newSessionStatusTracker()
	startedAt := time.Now()

	// Build the handler
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		healthy, version, _ := client.IsHealthy(r.Context())
		connected, configured, sessions, _ := cachedState(r.Context(), client, cache, tracker, nil)
		ready := healthy && len(connected) > 0

		activeCnt := 0
		for _, s := range sessions {
			if s.Status == "busy" {
				activeCnt++
			}
		}

		json.NewEncoder(w).Encode(agentd.StatuszResponse{
			Healthy:             healthy,
			Ready:               ready,
			Connected:           connected,
			ProvidersConfigured: configured,
			Sessions:            sessions,
			SessionsActive:      activeCnt,
			AgentType:           "opencode",
			AgentVersion:        version,
			UptimeSeconds:       int(time.Since(startedAt).Seconds()),
			Disk:                &agentd.DiskUsage{UsedBytes: 100, TotalBytes: 1000},
		})
	})

	req := httptest.NewRequest("GET", "/v1/statusz", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp agentd.StatuszResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.True(t, resp.Healthy)
	assert.True(t, resp.Ready)
	assert.Len(t, resp.Sessions, 1)
	assert.Equal(t, "ses_1", resp.Sessions[0].ID)
	assert.Equal(t, "Test Session", resp.Sessions[0].Title)
	assert.Equal(t, "idle", resp.Sessions[0].Status)
	assert.NotNil(t, resp.Disk)
	assert.Equal(t, int64(100), resp.Disk.UsedBytes)
	assert.Equal(t, int64(1000), resp.Disk.TotalBytes)
}

// === statusz context usage integration (S36.3): exercises the real buildStatuszHandler ===

func TestStatuszEndpoint_ContextUsage_PerSessionContextUsed(t *testing.T) {
	opencodeSrv := newOpenCodeTestServer()
	defer opencodeSrv.Close()

	client, cache, tracker := newStatuszTestFixture(t, opencodeSrv)
	tracker.setPromptTokens("ses_1", 15000)
	tracker.setPromptTokens("ses_2", 80000)
	handler := buildStatuszHandler(client, cache, tracker, nil, newMemoryPressureMonitor(), time.Now(), "", defaultSysMetrics(), nil, nil, nil, nil, nil, nil)

	req := httptest.NewRequest("GET", "/v1/statusz", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp agentd.StatuszResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Len(t, resp.Sessions, 2)
	assert.Equal(t, int64(15000), resp.Sessions[0].ContextUsed)
	assert.Equal(t, int64(80000), resp.Sessions[1].ContextUsed)
	assert.NotNil(t, resp.Context)
	assert.Equal(t, int64(0), resp.Context.UsedTokens, "top-level UsedTokens should be 0")
}

func TestStatuszEndpoint_ContextUsage_EmptySessions(t *testing.T) {
	opencodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]interface{}{
			"healthy": true, "version": "1.0.0",
			"connected": []string{"opencode"},
			"providers": []interface{}{},
			"sessions":  []interface{}{},
		})
	}))
	defer opencodeSrv.Close()

	client, cache, tracker := newStatuszTestFixture(t, opencodeSrv)
	handler := buildStatuszHandler(client, cache, tracker, nil, newMemoryPressureMonitor(), time.Now(), "", defaultSysMetrics(), nil, nil, nil, nil, nil, nil)

	req := httptest.NewRequest("GET", "/v1/statusz", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp agentd.StatuszResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Empty(t, resp.Sessions)
	assert.NotNil(t, resp.Context, "context field always present")
	assert.Equal(t, int64(0), resp.Context.TotalTokens, "no sessions → context limit unknown")
	assert.Contains(t, w.Body.String(), `"context":`, "JSON wire format must include context object")
}

func TestStatuszEndpoint_ContextUsage_ColdStart(t *testing.T) {
	opencodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/global/health":
			json.NewEncoder(w).Encode(map[string]interface{}{"healthy": true, "version": "1.0.0"})
		case "/provider":
			json.NewEncoder(w).Encode(map[string][]string{"connected": {"opencode"}})
		case "/config/providers":
			json.NewEncoder(w).Encode(map[string][]struct{}{"providers": {{}}})
		case "/session":
			json.NewEncoder(w).Encode([]struct {
				ID    string `json:"id"`
				Model *struct {
					ID string `json:"id"`
				} `json:"model"`
			}{{ID: "ses_1", Model: &struct {
				ID string `json:"id"`
			}{ID: "glm-5.1"}}})
		case "/session/ses_1":
			json.NewEncoder(w).Encode(map[string]string{"title": ""})
		}
	}))
	defer opencodeSrv.Close()

	client, cache, tracker := newStatuszTestFixture(t, opencodeSrv)
	handler := buildStatuszHandler(client, cache, tracker, nil, newMemoryPressureMonitor(), time.Now(), "", defaultSysMetrics(), nil, nil, nil, nil, nil, nil)

	req := httptest.NewRequest("GET", "/v1/statusz", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp agentd.StatuszResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Len(t, resp.Sessions, 1)
	assert.Equal(t, int64(0), resp.Sessions[0].ContextUsed, "cold-start session has no SSE data, ContextUsed=0")
}

func TestStatuszEndpoint_OldFieldsUnchanged(t *testing.T) {
	opencodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/global/health":
			json.NewEncoder(w).Encode(map[string]interface{}{"healthy": true, "version": "1.0.0"})
		case "/provider":
			json.NewEncoder(w).Encode(map[string][]string{"connected": {"opencode"}})
		case "/config/providers":
			json.NewEncoder(w).Encode(map[string][]struct{}{"providers": {{}}})
		case "/session":
			json.NewEncoder(w).Encode([]struct {
				ID string `json:"id"`
			}{{ID: "ses_1"}})
		case "/session/ses_1":
			json.NewEncoder(w).Encode(map[string]string{"id": "ses_1", "title": "Test"})
		}
	}))
	defer opencodeSrv.Close()

	origAddr := getAgentAddr()
	defer func() { setAgentAddr(origAddr) }()
	setAgentAddr(opencodeSrv.URL)

	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
	cache := &providerCache{}
	tracker := newSessionStatusTracker()
	startedAt := time.Now()

	handler := buildStatuszHandler(client, cache, tracker, nil, newMemoryPressureMonitor(), startedAt, "", defaultSysMetrics(), nil, nil, nil, nil, nil, nil)

	req := httptest.NewRequest("GET", "/v1/statusz", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp agentd.StatuszResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.True(t, resp.Healthy)
	assert.True(t, resp.Ready)
	assert.Len(t, resp.Sessions, 1)
	assert.Equal(t, "ses_1", resp.Sessions[0].ID)
	assert.Equal(t, "Test", resp.Sessions[0].Title)
	assert.Equal(t, "idle", resp.Sessions[0].Status)
	if resp.Disk != nil {
		assert.Greater(t, resp.Disk.UsedBytes, int64(0))
		assert.Greater(t, resp.Disk.TotalBytes, int64(0))
	}
}

// newOpenCodeTestServer creates a minimal opencode mock for statusz tests.
func newOpenCodeTestServer() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/global/health":
			json.NewEncoder(w).Encode(map[string]interface{}{"healthy": true, "version": "1.0.0"})
		case "/provider":
			json.NewEncoder(w).Encode(map[string][]string{"connected": {"opencode"}})
		case "/config/providers":
			json.NewEncoder(w).Encode(map[string]interface{}{
				"providers": []map[string]interface{}{
					{
						"id": "opencode",
						"models": map[string]interface{}{
							"claude-sonnet-4-20250514": map[string]interface{}{
								"id":    "claude-sonnet-4-20250514",
								"limit": map[string]interface{}{"context": 200000},
							},
						},
					},
				},
			})
		case "/session":
			json.NewEncoder(w).Encode([]struct {
				ID    string `json:"id"`
				Model *struct {
					ID string `json:"id"`
				} `json:"model"`
			}{
				{ID: "ses_1", Model: &struct {
					ID string `json:"id"`
				}{ID: "claude-sonnet-4-20250514"}},
				{ID: "ses_2"},
			})
		case "/session/ses_1", "/session/ses_2":
			json.NewEncoder(w).Encode(map[string]string{"title": ""})
		}
	}))
}

// newStatuszTestFixture sets up OpenCodeClient, providerCache, tracker, and agentAddr
// pointing at the given opencode test server. Returns (client, cache, tracker).
func newStatuszTestFixture(t *testing.T, opencodeSrv *httptest.Server) (*OpenCodeClient, *providerCache, *sessionStatusTracker) {
	t.Helper()
	origAddr := getAgentAddr()
	setAgentAddr(opencodeSrv.URL)
	t.Cleanup(func() { setAgentAddr(origAddr) })
	return &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}},
		&providerCache{},
		newSessionStatusTracker()
}

// === buildStatuszHandler integration: exercises the real production handler ===
// Unlike the hand-rolled tests above, these call buildStatuszHandler() directly
// so that any change to the production closure is automatically covered.

func TestBuildStatuszHandler_ContextUsed_PerSession(t *testing.T) {
	opencodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/global/health":
			json.NewEncoder(w).Encode(map[string]interface{}{"healthy": true, "version": "2.0.0"})
		case "/provider":
			json.NewEncoder(w).Encode(map[string][]string{"connected": {"opencode"}})
		case "/config/providers":
			json.NewEncoder(w).Encode(map[string]interface{}{
				"providers": []map[string]interface{}{
					{
						"id": "opencode",
						"models": map[string]interface{}{
							"big-pickle": map[string]interface{}{
								"id":    "big-pickle",
								"limit": map[string]interface{}{"context": 128000},
							},
						},
					},
				},
			})
		case "/session":
			json.NewEncoder(w).Encode([]struct {
				ID    string `json:"id"`
				Model *struct {
					ID string `json:"id"`
				} `json:"model"`
			}{{ID: "ses_A", Model: &struct {
				ID string `json:"id"`
			}{ID: "big-pickle"}}})
		case "/session/ses_A":
			json.NewEncoder(w).Encode(map[string]string{"title": "integration test"})
		}
	}))
	defer opencodeSrv.Close()

	origAddr := getAgentAddr()
	defer func() { setAgentAddr(origAddr) }()
	setAgentAddr(opencodeSrv.URL)

	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
	cache := &providerCache{}
	tracker := newSessionStatusTracker()
	tracker.setPromptTokens("ses_A", 55000)
	startedAt := time.Now()

	// Use the real buildStatuszHandler, not a hand-rolled copy.
	handler := buildStatuszHandler(client, cache, tracker, nil, newMemoryPressureMonitor(), startedAt, "", defaultSysMetrics(), nil, nil, nil, nil, nil, nil)

	req := httptest.NewRequest("GET", "/v1/statusz", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp agentd.StatuszResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))

	assert.True(t, resp.Healthy)
	assert.Len(t, resp.Sessions, 1)
	assert.Equal(t, "ses_A", resp.Sessions[0].ID)
	assert.Equal(t, int64(55000), resp.Sessions[0].ContextUsed, "ContextUsed must be threaded from sseTracker into session")
	assert.NotNil(t, resp.Context)
	assert.Equal(t, int64(0), resp.Context.UsedTokens, "top-level UsedTokens must be 0")
	assert.Equal(t, int64(128000), resp.Context.TotalTokens, "TotalTokens from model context limit")
}

func TestBuildStatuszHandler_NoContextUsed_WhenTrackerEmpty(t *testing.T) {
	opencodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/global/health":
			json.NewEncoder(w).Encode(map[string]interface{}{"healthy": true, "version": "1.0.0"})
		case "/provider":
			json.NewEncoder(w).Encode(map[string][]string{"connected": {"opencode"}})
		case "/config/providers":
			json.NewEncoder(w).Encode(map[string]interface{}{"providers": []interface{}{}})
		case "/session":
			json.NewEncoder(w).Encode([]struct {
				ID string `json:"id"`
			}{{ID: "ses_cold"}})
		case "/session/ses_cold":
			json.NewEncoder(w).Encode(map[string]string{"title": "cold start"})
		}
	}))
	defer opencodeSrv.Close()

	origAddr := getAgentAddr()
	defer func() { setAgentAddr(origAddr) }()
	setAgentAddr(opencodeSrv.URL)

	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
	cache := &providerCache{}
	tracker := newSessionStatusTracker() // empty — no SSE data yet
	startedAt := time.Now()

	handler := buildStatuszHandler(client, cache, tracker, nil, newMemoryPressureMonitor(), startedAt, "", defaultSysMetrics(), nil, nil, nil, nil, nil, nil)

	req := httptest.NewRequest("GET", "/v1/statusz", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp agentd.StatuszResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))

	assert.Len(t, resp.Sessions, 1)
	assert.Equal(t, int64(0), resp.Sessions[0].ContextUsed, "cold-start: no SSE data → ContextUsed must be 0")
	assert.Contains(t, w.Body.String(), `"contextUsed":0`, "JSON wire format must include contextUsed:0 (omitempty regression guard)")
}

// setAgentAddr is a test helper to override the package-level agentAddr.
func setAgentAddr(addr string) {
	agentAddrAtomic.Store(addr)
}

// === sessionStatusTracker ===

func TestSessionStatusTracker_SetAndGet(t *testing.T) {
	tracker := newSessionStatusTracker()

	assert.Equal(t, "idle", tracker.get("ses_1"), "unknown session defaults to idle")

	tracker.set("ses_1", "busy")
	assert.Equal(t, "busy", tracker.get("ses_1"))

	tracker.set("ses_1", "idle")
	assert.Equal(t, "idle", tracker.get("ses_1"))
}

func TestSessionStatusTracker_ProcessEvent_Flat(t *testing.T) {
	tracker := newSessionStatusTracker()

	// Flat format
	tracker.processEvent(`{"type":"session.status","properties":{"sessionID":"ses_abc","status":{"type":"busy"}}}`)
	assert.Equal(t, "busy", tracker.get("ses_abc"))

	tracker.processEvent(`{"type":"session.status","properties":{"sessionID":"ses_abc","status":{"type":"idle"}}}`)
	assert.Equal(t, "idle", tracker.get("ses_abc"))
}

func TestSessionStatusTracker_ProcessEvent_Nested(t *testing.T) {
	tracker := newSessionStatusTracker()

	// Nested format
	tracker.processEvent(`{"payload":{"type":"session.status","properties":{"sessionID":"ses_xyz","status":{"type":"busy"}}}}`)
	assert.Equal(t, "busy", tracker.get("ses_xyz"))
}

func TestSessionStatusTracker_ProcessEvent_IgnoresOtherTypes(t *testing.T) {
	tracker := newSessionStatusTracker()

	tracker.processEvent(`{"type":"message.created","properties":{"sessionID":"ses_1"}}`)
	assert.Equal(t, "idle", tracker.get("ses_1"), "non session.status events should not set status")
}

func TestSessionStatusTracker_ProcessEvent_StepEnded_CapturesPromptTokens(t *testing.T) {
	tracker := newSessionStatusTracker()

	tracker.processEvent(`{"type":"session.next.step.ended","properties":{"sessionID":"ses_abc","tokens":{"input":800,"output":400,"reasoning":100,"cache":{"read":200,"write":50}}}}`)
	assert.Equal(t, int64(1050), tracker.getPromptTokens("ses_abc"))
}

func TestSessionStatusTracker_ProcessEvent_StepEnded_MissingTokensIgnored(t *testing.T) {
	tracker := newSessionStatusTracker()

	tracker.processEvent(`{"type":"session.next.step.ended","properties":{"sessionID":"ses_abc"}}`)
	assert.Equal(t, int64(0), tracker.getPromptTokens("ses_abc"))
}

func TestSessionStatusTracker_ProcessEvent_StepEnded_EmptySessionIDIgnored(t *testing.T) {
	tracker := newSessionStatusTracker()

	tracker.processEvent(`{"type":"session.next.step.ended","properties":{"sessionID":"","tokens":{"input":100,"output":50,"reasoning":0,"cache":{"read":0,"write":0}}}}`)
	assert.Equal(t, int64(0), tracker.getPromptTokens(""))
}

func TestSessionStatusTracker_ProcessEvent_StepEnded_NestedFormat(t *testing.T) {
	tracker := newSessionStatusTracker()

	tracker.processEvent(`{"payload":{"type":"session.next.step.ended","properties":{"sessionID":"ses_nest","tokens":{"input":500,"output":200,"reasoning":50,"cache":{"read":100,"write":25}}}}}`)
	assert.Equal(t, int64(625), tracker.getPromptTokens("ses_nest"))
}

func TestSessionStatusTracker_GetPromptTokens_NoData_ReturnsZero(t *testing.T) {
	tracker := newSessionStatusTracker()
	assert.Equal(t, int64(0), tracker.getPromptTokens("nonexistent"))
}

func TestSessionStatusTracker_GetPromptTokens_ExistingData_ReturnsValue(t *testing.T) {
	tracker := newSessionStatusTracker()
	tracker.setPromptTokens("ses_1", 5000)
	assert.Equal(t, int64(5000), tracker.getPromptTokens("ses_1"))
}

func TestSessionStatusTracker_HasPromptTokens(t *testing.T) {
	tracker := newSessionStatusTracker()
	assert.False(t, tracker.hasPromptTokens("ses_1"))
	tracker.setPromptTokens("ses_1", 100)
	assert.True(t, tracker.hasPromptTokens("ses_1"))
}

func TestSessionStatusTracker_Prune_RemovesPromptTokens(t *testing.T) {
	tracker := newSessionStatusTracker()
	tracker.set("ses_1", "busy")
	tracker.setPromptTokens("ses_1", 5000)
	tracker.set("ses_2", "idle")
	tracker.setPromptTokens("ses_2", 3000)
	tracker.set("ses_old", "busy")
	tracker.setPromptTokens("ses_old", 90000)

	tracker.prune([]string{"ses_1", "ses_2"})

	assert.Equal(t, int64(5000), tracker.getPromptTokens("ses_1"))
	assert.Equal(t, int64(3000), tracker.getPromptTokens("ses_2"))
	assert.Equal(t, int64(0), tracker.getPromptTokens("ses_old"), "pruned session should return 0 prompt tokens")
	assert.False(t, tracker.hasPromptTokens("ses_old"))
}

func TestSessionStatusTracker_ProcessEvent_SessionStatus_UnchangedBehavior(t *testing.T) {
	tracker := newSessionStatusTracker()

	tracker.processEvent(`{"type":"session.status","properties":{"sessionID":"ses_abc","status":{"type":"busy"}}}`)
	assert.Equal(t, "busy", tracker.get("ses_abc"))

	tracker.processEvent(`{"type":"session.status","properties":{"sessionID":"ses_abc","status":{"type":"idle"}}}`)
	assert.Equal(t, "idle", tracker.get("ses_abc"))
}

func TestSessionStatusTracker_ProcessEvent_InvalidJSON(t *testing.T) {
	tracker := newSessionStatusTracker()
	tracker.processEvent(`not json at all`)
	assert.Equal(t, "idle", tracker.get("anything"))
}

func TestSessionStatusTracker_Prune(t *testing.T) {
	tracker := newSessionStatusTracker()
	tracker.set("ses_1", "busy")
	tracker.set("ses_2", "idle")
	tracker.set("ses_old", "busy")

	tracker.prune([]string{"ses_1", "ses_2"})

	assert.Equal(t, "busy", tracker.get("ses_1"))
	assert.Equal(t, "idle", tracker.get("ses_2"))
	assert.Equal(t, "idle", tracker.get("ses_old"), "pruned session should return default idle")

	// Verify map size
	tracker.mu.RLock()
	assert.Len(t, tracker.statuses, 2)
	tracker.mu.RUnlock()
}

func TestSessionStatusTracker_MergesIntoCachedState(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/provider":
			json.NewEncoder(w).Encode(map[string][]string{"connected": {"opencode"}})
		case "/config/providers":
			json.NewEncoder(w).Encode(map[string][]struct{}{"providers": {{}}})
		case "/session":
			json.NewEncoder(w).Encode([]struct {
				ID string `json:"id"`
			}{{ID: "ses_1"}, {ID: "ses_2"}})
		case "/session/ses_1", "/session/ses_2":
			json.NewEncoder(w).Encode(map[string]string{"title": ""})
		}
	}))
	defer server.Close()

	origAddr := getAgentAddr()
	defer func() { setAgentAddr(origAddr) }()
	setAgentAddr(server.URL)

	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
	cache := &providerCache{}
	tracker := newSessionStatusTracker()

	// Simulate SSE event marking ses_1 as busy
	tracker.set("ses_1", "busy")

	_, _, sessions, _ := cachedState(context.Background(), client, cache, tracker, nil)

	assert.Len(t, sessions, 2)
	assert.Equal(t, "busy", sessions[0].Status)
	assert.Equal(t, "idle", sessions[1].Status)
}

// === fetchSessionPromptTokens ===

func TestFetchSessionPromptTokens_AssistantWithTokens(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/session/ses_1/message", r.URL.Path)
		assert.Equal(t, "20", r.URL.Query().Get("limit"))
		json.NewEncoder(w).Encode([]struct {
			Info struct {
				Role   string `json:"role"`
				Tokens *struct {
					Input int64 `json:"input"`
					Cache struct {
						Read  int64 `json:"read"`
						Write int64 `json:"write"`
					} `json:"cache"`
				} `json:"tokens"`
			} `json:"info"`
		}{
			{Info: struct {
				Role   string `json:"role"`
				Tokens *struct {
					Input int64 `json:"input"`
					Cache struct {
						Read  int64 `json:"read"`
						Write int64 `json:"write"`
					} `json:"cache"`
				} `json:"tokens"`
			}{Role: "user"}},
			{Info: struct {
				Role   string `json:"role"`
				Tokens *struct {
					Input int64 `json:"input"`
					Cache struct {
						Read  int64 `json:"read"`
						Write int64 `json:"write"`
					} `json:"cache"`
				} `json:"tokens"`
			}{Role: "assistant", Tokens: &struct {
				Input int64 `json:"input"`
				Cache struct {
					Read  int64 `json:"read"`
					Write int64 `json:"write"`
				} `json:"cache"`
			}{Input: 1024, Cache: struct {
				Read  int64 `json:"read"`
				Write int64 `json:"write"`
			}{Read: 200, Write: 50}}}},
		})
	}))
	defer server.Close()

	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
	origAddr := getAgentAddr()
	defer func() { setAgentAddr(origAddr) }()
	setAgentAddr(server.URL)

	tokens := client.fetchSessionPromptTokens(context.Background(), "ses_1")
	assert.Equal(t, int64(1274), tokens) // 1024 + 200 + 50
}

func TestFetchSessionPromptTokens_NoAssistant_ReturnsZero(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode([]struct {
			Info struct {
				Role string `json:"role"`
			} `json:"info"`
		}{
			{Info: struct {
				Role string `json:"role"`
			}{Role: "user"}},
		})
	}))
	defer server.Close()

	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
	origAddr := getAgentAddr()
	defer func() { setAgentAddr(origAddr) }()
	setAgentAddr(server.URL)

	tokens := client.fetchSessionPromptTokens(context.Background(), "ses_1")
	assert.Equal(t, int64(0), tokens)
}

func TestFetchSessionPromptTokens_APIError_ReturnsZero(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
	origAddr := getAgentAddr()
	defer func() { setAgentAddr(origAddr) }()
	setAgentAddr(server.URL)

	tokens := client.fetchSessionPromptTokens(context.Background(), "ses_1")
	assert.Equal(t, int64(0), tokens)
}

func TestFetchSessionPromptTokens_InvalidJSON_ReturnsZero(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("not json"))
	}))
	defer server.Close()

	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
	origAddr := getAgentAddr()
	defer func() { setAgentAddr(origAddr) }()
	setAgentAddr(server.URL)

	tokens := client.fetchSessionPromptTokens(context.Background(), "ses_1")
	assert.Equal(t, int64(0), tokens)
}

func TestFillGaps_SkipsKnownSessions(t *testing.T) {
	tracker := newSessionStatusTracker()
	tracker.setPromptTokens("ses_1", 5000)

	var fetched []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetched = append(fetched, r.URL.Path)
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode([]struct{}{})
	}))
	defer server.Close()

	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
	origAddr := getAgentAddr()
	defer func() { setAgentAddr(origAddr) }()
	setAgentAddr(server.URL)

	state := &fillGapsState{}
	runFill(context.Background(), client, tracker, func() []agentd.SessionInfo {
		return []agentd.SessionInfo{{ID: "ses_1"}}
	}, state)

	assert.Empty(t, fetched, "should not fetch for sessions with known prompt tokens")
}

func TestFillGaps_FillsUnknownSessions(t *testing.T) {
	tracker := newSessionStatusTracker()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode([]struct {
			Info struct {
				Role   string `json:"role"`
				Tokens *struct {
					Input int64 `json:"input"`
					Cache struct {
						Read  int64 `json:"read"`
						Write int64 `json:"write"`
					} `json:"cache"`
				} `json:"tokens"`
			} `json:"info"`
		}{
			{Info: struct {
				Role   string `json:"role"`
				Tokens *struct {
					Input int64 `json:"input"`
					Cache struct {
						Read  int64 `json:"read"`
						Write int64 `json:"write"`
					} `json:"cache"`
				} `json:"tokens"`
			}{Role: "assistant", Tokens: &struct {
				Input int64 `json:"input"`
				Cache struct {
					Read  int64 `json:"read"`
					Write int64 `json:"write"`
				} `json:"cache"`
			}{Input: 3000, Cache: struct {
				Read  int64 `json:"read"`
				Write int64 `json:"write"`
			}{Read: 500, Write: 100}}}},
		})
	}))
	defer server.Close()

	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
	origAddr := getAgentAddr()
	defer func() { setAgentAddr(origAddr) }()
	setAgentAddr(server.URL)

	state := &fillGapsState{}
	runFill(context.Background(), client, tracker, func() []agentd.SessionInfo {
		return []agentd.SessionInfo{{ID: "ses_new"}}
	}, state)

	assert.Equal(t, int64(3600), tracker.getPromptTokens("ses_new"))
}

func TestFillGaps_SkipsIfAlreadyRunning(t *testing.T) {
	tracker := newSessionStatusTracker()
	state := &fillGapsState{}
	state.running = true

	callCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode([]struct{}{})
	}))
	defer server.Close()

	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
	origAddr := getAgentAddr()
	defer func() { setAgentAddr(origAddr) }()
	setAgentAddr(server.URL)

	runFill(context.Background(), client, tracker, func() []agentd.SessionInfo {
		return []agentd.SessionInfo{{ID: "ses_1"}}
	}, state)

	assert.Equal(t, 0, callCount, "should not fetch when already running")
}

// TestFillGaps_PruneStaleSessions verifies that runFill prunes sessions
// from the tracker that no longer exist in opencode's session list.
// This is Pattern 2 Fix S8 from #792 — without prune, deleted sessions
// stay in the tracker forever, causing phantom busy counts and incorrect
// restart gating.
func TestFillGaps_PruneStaleSessions(t *testing.T) {
	tracker := newSessionStatusTracker()
	// Seed a stale session that doesn't exist in opencode anymore.
	tracker.set("ses_stale", "busy")
	tracker.setPromptTokens("ses_stale", 9999)

	// Active sessions from opencode — does NOT include ses_stale.
	activeSessions := []agentd.SessionInfo{
		{ID: "ses_active_1"},
		{ID: "ses_active_2"},
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode([]struct{}{})
	}))
	defer server.Close()

	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
	origAddr := getAgentAddr()
	defer func() { setAgentAddr(origAddr) }()
	setAgentAddr(server.URL)

	state := &fillGapsState{}
	runFill(context.Background(), client, tracker, func() []agentd.SessionInfo {
		return activeSessions
	}, state)

	// Stale session must be pruned. get() returns "idle" for unknown sessions.
	staleStatus := tracker.get("ses_stale")
	assert.Equal(t, "idle", staleStatus, "stale session must be pruned (get returns default 'idle')")
	assert.False(t, tracker.hasPromptTokens("ses_stale"),
		"stale session must be pruned from promptTokens")
}

func TestGracefulShutdown(t *testing.T) {
	srv := &http.Server{
		Handler:           http.NewServeMux(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(ln)
	}()

	resp, err := http.Get("http://" + ln.Addr().String() + "/")
	require.NoError(t, err)
	_ = resp.Body.Close()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = srv.Shutdown(shutdownCtx)
	require.NoError(t, err)

	select {
	case err := <-done:
		assert.Equal(t, http.ErrServerClosed, err)
	case <-time.After(5 * time.Second):
		t.Fatal("server did not shut down within 5s")
	}
}

func TestBackgroundContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())

	exited := make(chan struct{})
	go func() {
		<-ctx.Done()
		close(exited)
	}()

	cancel()

	select {
	case <-exited:
	case <-time.After(2 * time.Second):
		t.Fatal("goroutine did not exit after context cancellation")
	}
}

func TestConcurrentServerShutdown(t *testing.T) {
	blockDuration := 500 * time.Millisecond
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(blockDuration)
		w.WriteHeader(http.StatusOK)
	})

	srv1 := &http.Server{Handler: handler}
	srv2 := &http.Server{Handler: handler}

	ln1, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ln2, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	go srv1.Serve(ln1)
	go srv2.Serve(ln2)
	defer srv1.Close()
	defer srv2.Close()

	time.Sleep(100 * time.Millisecond)

	go func() { _, _ = http.Get("http://" + ln1.Addr().String() + "/") }()
	go func() { _, _ = http.Get("http://" + ln2.Addr().String() + "/") }()

	time.Sleep(50 * time.Millisecond)

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	start := time.Now()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = srv1.Shutdown(shutdownCtx)
	}()
	go func() {
		defer wg.Done()
		_ = srv2.Shutdown(shutdownCtx)
	}()
	wg.Wait()

	elapsed := time.Since(start)
	assert.Less(t, elapsed, 2*blockDuration,
		"concurrent shutdown should complete in less than %v, got %v", 2*blockDuration, elapsed)
}

func TestFetchFreeModels_RespectsContextCancellation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(5 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := fetchFreeModels(ctx, srv.URL, "pw")
	elapsed := time.Since(start)

	require.Error(t, err)
	assert.Less(t, elapsed, 1*time.Second,
		"fetchFreeModels should return promptly after context cancellation, got %v", elapsed)
}

func TestStartRelayInjector_ExitsOnContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())

	killed := make(chan struct{}, 1)
	startRelayInjector(ctx, relayInjectorConfig{
		RelayURL:     "https://relay.example.com/s",
		HealthCheck:  func() bool { return false },
		KillOpenCode: func() { killed <- struct{}{} },
	})

	baseline := runtime.NumGoroutine()
	cancel()

	exited := false
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() < baseline {
			exited = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	assert.True(t, exited, "relay injector goroutine should exit within 1s after context cancellation")

	select {
	case <-killed:
		t.Fatal("KillOpenCode must not be called when health check never passes")
	default:
	}
}

// === G46: readAgentPassword ===

// TestReadAgentPasswordFromPath_HappyPath verifies the password is read
// and trimmed correctly. This exercises the real production code path
// (readAgentPasswordFromPath) rather than testing Go stdlib functions.
func TestReadAgentPasswordFromPath_HappyPath(t *testing.T) {
	dir := t.TempDir()
	pwPath := dir + "/password"
	const want = "super-secret-password-12345"
	require.NoError(t, os.WriteFile(pwPath, []byte(want+"\n"), 0o600))

	got, err := readAgentPasswordFromPath(pwPath)
	require.NoError(t, err)
	assert.Equal(t, want, got, "password should be read and trimmed (trailing newline stripped)")
}

// TestReadAgentPasswordFromPath_MissingFileReturnsError verifies the
// G46 behavioral contract: a missing password file returns an error
// (not an empty string with nil error). The caller (readAgentPassword)
// uses this error to trigger os.Exit(1) — pre-fix the function returned
// an empty string and logged only a Warn, leaving the workspace silently
// non-functional.
//
// This test does NOT exercise os.Exit (which would kill the test
// process). The error return is the meaningful contract; the caller's
// Error+exit behavior is the caller's responsibility.
func TestReadAgentPasswordFromPath_MissingFileReturnsError(t *testing.T) {
	dir := t.TempDir()
	pwPath := dir + "/nonexistent-password"

	got, err := readAgentPasswordFromPath(pwPath)
	require.Error(t, err, "G46: missing password file must return an error (pre-fix: returned empty string + nil error)")
	assert.Empty(t, got, "error path must not return a partial password")
}

// TestBuildStatuszHandler_SurfacesModelResolutionWarning pins the statusz
// leg of the user-warning pipeline (2026-08-16 incident): the deep-status
// scrape feeds the controller's AgentHealthy condition message, so the
// model-resolution warning must appear here too — otherwise enrichAgentStatus
// would intermittently overwrite the liveness-path warning between scrapes.
func TestBuildStatuszHandler_SurfacesModelResolutionWarning(t *testing.T) {
	srv := newOpenCodeTestServer()
	t.Cleanup(srv.Close)
	client, cache, tracker := newStatuszTestFixture(t, srv)
	dir := t.TempDir()
	warnPath := modelResolutionWarningPath(dir)
	require.NoError(t, os.WriteFile(warnPath, []byte(`{"defaultModel":"deepseek-v4-flash-free"}`), 0o600))

	handler := buildStatuszHandler(client, cache, tracker, nil, newMemoryPressureMonitor(), time.Now(), warnPath, defaultSysMetrics(), nil, nil, nil, nil, nil, nil)

	req := httptest.NewRequest("GET", "/v1/statusz", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp agentd.StatuszResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Warnings, 1)
	assert.Contains(t, resp.Warnings[0], "deepseek-v4-flash-free")
}

// TestStatuszEndpoint_RelayFreeModelsField (#906 r5): the REAL handler
// must surface the injector's state — not just the struct field (the
// tautological round-4 test is retained for the state machine itself).
func TestStatuszEndpoint_RelayFreeModelsField(t *testing.T) {
	opencodeSrv := newOpenCodeTestServer()
	defer opencodeSrv.Close()

	client, cache, tracker := newStatuszTestFixture(t, opencodeSrv)
	handler := buildStatuszHandler(client, cache, tracker, nil, newMemoryPressureMonitor(), time.Now(), "", defaultSysMetrics(), nil, nil, nil, nil, nil, nil)

	orig := relayFreeModelsState.Load()
	t.Cleanup(func() { relayFreeModelsState.Store(orig) })

	for _, state := range []struct {
		v    int32
		want int32
	}{{0, 0}, {1, 1}, {2, 2}} {
		relayFreeModelsState.Store(state.v)
		req := httptest.NewRequest("GET", "/v1/statusz", nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		var resp agentd.StatuszResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.EqualValues(t, state.want, resp.RelayFreeModels,
			"statusz must serialize the injector state %d", state.v)
	}
}

// TestStatuszEndpoint_LedgerInFlight (US-69.13): statusz must surface
// the ledger's unresolved delivery count from the wired func, and 0
// when none is wired (nil deps.ledgerInFlight — e.g. server-only boot).
func TestStatuszEndpoint_LedgerInFlight(t *testing.T) {
	opencodeSrv := newOpenCodeTestServer()
	defer opencodeSrv.Close()

	client, cache, tracker := newStatuszTestFixture(t, opencodeSrv)

	get := func(inFlightFn func() int64) *httptest.ResponseRecorder {
		handler := buildStatuszHandler(client, cache, tracker, nil, newMemoryPressureMonitor(), time.Now(), "", defaultSysMetrics(), nil, inFlightFn, nil, nil, nil, nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", "/v1/statusz", nil))
		return w
	}

	w := get(nil)
	require.Equal(t, http.StatusOK, w.Code)
	var resp agentd.StatuszResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.EqualValues(t, 0, resp.InFlightDeliveries, "nil inFlight func must serialize as 0")

	w = get(func() int64 { return 7 })
	require.Equal(t, http.StatusOK, w.Code)
	resp = agentd.StatuszResponse{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.EqualValues(t, 7, resp.InFlightDeliveries, "statusz must reflect the wired in-flight count")
	var raw map[string]any
	require.NoError(t, jsonDecode(w.Body.Bytes(), &raw))
	assert.Equal(t, float64(7), raw["ledger_in_flight"], "wire name stays ledger_in_flight (the flip gate's drain signal)")
}

func TestSessionStatusTracker_ProcessEvent_StepFinishPart_CapturesPromptTokens(t *testing.T) {
	// The 1.18.x live-wire shape: usage inside step-finish parts of
	// message.part.updated events (the legacy session.next.step.ended no
	// longer exists on the wire). Verified by verbatim /event capture —
	// see pkg/agent/opencode/testdata/sse_events_1_18_10_live.jsonl.
	tracker := newSessionStatusTracker()

	tracker.processEvent(`{"id":"evt1","type":"message.part.updated","properties":{"sessionID":"ses_new","part":{"type":"step-finish","reason":"tool-calls","cost":0,"tokens":{"total":3950,"input":2310,"output":285,"reasoning":75,"cache":{"read":1280,"write":0}}}}}`)
	assert.Equal(t, int64(3590), tracker.getPromptTokens("ses_new"), "occupancy = input + cache.read + cache.write")
}

func TestSessionStatusTracker_ProcessEvent_StepFinishPart_SuffixedType(t *testing.T) {
	// Store-surface variant emits version-suffixed type names.
	tracker := newSessionStatusTracker()

	tracker.processEvent(`{"id":"evt1","type":"message.part.updated.1","properties":{"sessionID":"ses_sfx","part":{"type":"step-finish","tokens":{"input":100,"cache":{"read":40,"write":10}}}}}`)
	assert.Equal(t, int64(150), tracker.getPromptTokens("ses_sfx"))
}

func TestSessionStatusTracker_ProcessEvent_TextParts_NoUsage(t *testing.T) {
	tracker := newSessionStatusTracker()

	tracker.processEvent(`{"id":"evt1","type":"message.part.updated","properties":{"sessionID":"ses_t","part":{"type":"text","text":"hi"}}}`)
	assert.Equal(t, int64(0), tracker.getPromptTokens("ses_t"), "non-finish parts carry no usage")
}

func TestSessionStatusTracker_ProcessEvent_StepFinishPart_MissingTokens_NoCaptureNoPanic(t *testing.T) {
	// Drift shape for the CURRENT wire generation: a step-finish part
	// without tokens exercises the seam's drift-error branch (warn, no
	// capture) — the analog of the legacy StepEnded_MissingTokens test.
	tracker := newSessionStatusTracker()

	tracker.processEvent(`{"id":"evt1","type":"message.part.updated","properties":{"sessionID":"ses_drift","part":{"type":"step-finish","reason":"stop"}}}`)
	assert.Equal(t, int64(0), tracker.getPromptTokens("ses_drift"), "undecodable usage must not capture")
}

// --- D5.3: a readable-but-empty password file must be fatal (G46 path) ---

func TestReadAgentPasswordFromPath_EmptyFileIsError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "password")
	if err := os.WriteFile(path, []byte("  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readAgentPasswordFromPath(path); err == nil {
		t.Fatal("an empty password file must be an error — it arms a guessable Basic credential (Basic b3BlbmNvZGU6)")
	}
}

// TestStatuszEndpoint_OldestBusySeconds (#998 D6): busy-age escalation
// inputs surface through the REAL handler.
func TestStatuszEndpoint_OldestBusySeconds(t *testing.T) {
	opencodeSrv := newOpenCodeTestServer()
	defer opencodeSrv.Close()

	client, cache, tracker := newStatuszTestFixture(t, opencodeSrv)
	handler := buildStatuszHandler(client, cache, tracker, nil, newMemoryPressureMonitor(), time.Now(), "", defaultSysMetrics(), nil, nil, nil, nil, nil, nil)

	req := httptest.NewRequest("GET", "/v1/statusz", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var resp agentd.StatuszResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Zero(t, resp.OldestBusySeconds, "idle tracker: no busy age")
	assert.Empty(t, resp.BusyAges)

	// Busy for a while → oldest reflects it.
	tracker.statuses["ses-x"] = "busy"
	tracker.busySince["ses-x"] = time.Now().Add(-20 * time.Minute)
	req2 := httptest.NewRequest("GET", "/v1/statusz", nil)
	w2 := httptest.NewRecorder()
	handler.ServeHTTP(w2, req2)
	require.Equal(t, http.StatusOK, w2.Code)
	var resp2 agentd.StatuszResponse
	require.NoError(t, json.Unmarshal(w2.Body.Bytes(), &resp2))
	assert.GreaterOrEqual(t, resp2.OldestBusySeconds, 1199, "20-minute busy session surfaces as oldest_busy_seconds")
	assert.Contains(t, resp2.BusyAges, "ses-x")
}

// The twin of the seam's zero-stamp regression (PR #1379 finding 1):
// a zeroed in-flight (or #1342-abandoned) assistant stamp after a
// completed step must not blind fillGaps/statusz ContextUsed.
func TestFetchSessionPromptTokens_SkipsZeroedInFlightStamp(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[
			{"info":{"role":"assistant","tokens":{"input":455,"cache":{"read":559168,"write":0}}}},
			{"info":{"role":"user"}},
			{"info":{"role":"assistant","tokens":{"input":0,"cache":{"read":0,"write":0}}}}
		]`))
	}))
	defer server.Close()

	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
	origAddr := getAgentAddr()
	defer func() { setAgentAddr(origAddr) }()
	setAgentAddr(server.URL)

	tokens := client.fetchSessionPromptTokens(context.Background(), "ses_1")
	assert.Equal(t, int64(455+559168), tokens, "must report the last COMPLETED step, skipping the zeroed stamp")
}

// First-turn mid-flight: the ONLY assistant stamp is zeroed → 0 is the
// honest answer (nothing has completed yet).
func TestFetchSessionPromptTokens_OnlyZeroStamps_ReturnsZero(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[
			{"info":{"role":"user"}},
			{"info":{"role":"assistant","tokens":{"input":0,"cache":{"read":0,"write":0}}}}
		]`))
	}))
	defer server.Close()

	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
	origAddr := getAgentAddr()
	defer func() { setAgentAddr(origAddr) }()
	setAgentAddr(server.URL)

	assert.Equal(t, int64(0), client.fetchSessionPromptTokens(context.Background(), "ses_1"))
}

// TestTimeTzdataImported gates the FROM-scratch delivery property
// (review PR #1389 round 3): the delivery image carries NO
// /usr/share/zoneinfo, so /v1/user-timezone and get_datetime resolve
// arbitrary IANA zones ONLY through the embedded time/tzdata import in
// main. Nothing at any other test level can see its removal (runners
// carry system tzdata; the live pod leg is manual) — this static gate
// is the automated tripwire.
func TestTimeTzdataImported(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Skipf("go list unavailable: %v", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if line == "time/tzdata" {
			return
		}
	}
	t.Fatal("time/tzdata is NOT in the agentd dependency graph — the _ \"time/tzdata\" import in main.go was removed; the FROM-scratch delivery image has no system zoneinfo and every timezone feature goes dark at runtime")
}
