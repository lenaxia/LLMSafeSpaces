// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// statusclient_test.go — issue #2174 (parent #2164 scope 6) pins for
// the status-checker arm: the client probes the BRIDGE shape
// (GET /v1/pi/status, workspace-password Basic auth) and surfaces read
// failures as errors — a down bridge is not drain completion.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

func TestStatusClient_ProbesBridgeShape_WithBasicAuth(t *testing.T) {
	var (
		hits      atomic.Int64
		gotUser   atomic.Value
		gotPass   atomic.Value
		gotMethod atomic.Value
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		user, pass, _ := r.BasicAuth()
		gotUser.Store(user)
		gotPass.Store(pass)
		gotMethod.Store(r.Method)
		if r.URL.Path != "/v1/pi/status" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"harness":"pi","sessions":{"s1":"busy","s2":"idle"},"sessionsActive":1}`))
	}))
	defer srv.Close()

	c := NewStatusClient(srv.URL, "bridge-pw", zap.NewNop())
	statuses, err := c.GetSessionStatuses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"s1": "busy", "s2": "idle"}, statuses)
	assert.EqualValues(t, 1, hits.Load(), "one probe, at the bridge status route")
	assert.Equal(t, agentd.AuthUsername, gotUser.Load(), "the workspace-password Basic pair the bridge gates on")
	assert.Equal(t, "bridge-pw", gotPass.Load())
	assert.Equal(t, http.MethodGet, gotMethod.Load())
}

func TestStatusClient_EmptySessionsMap_DecodesToEmpty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"harness":"pi","sessions":{},"sessionsActive":0}`))
	}))
	defer srv.Close()

	c := NewStatusClient(srv.URL, "pw", zap.NewNop())
	statuses, err := c.GetSessionStatuses(context.Background())
	require.NoError(t, err)
	assert.Empty(t, statuses)
}

func TestStatusClient_NonOK_IsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// An opencode-shaped surface would answer exactly this 404 for
		// /v1/pi/status — the pre-#2174 burn: the probe must ERROR,
		// never read as "idle".
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := NewStatusClient(srv.URL, "pw", zap.NewNop())
	statuses, err := c.GetSessionStatuses(context.Background())
	require.Error(t, err, "a 404 at the probed surface is a read failure, not drain completion")
	assert.Nil(t, statuses)
	assert.Contains(t, err.Error(), "/v1/pi/status")
}

func TestStatusClient_Unreachable_IsError(t *testing.T) {
	c := NewStatusClient("http://127.0.0.1:1", "pw", zap.NewNop())
	_, err := c.GetSessionStatuses(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "GET /v1/pi/status")
}

func TestStatusClient_WrongHarnessField_IsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"harness":"opencode","sessions":{}}`))
	}))
	defer srv.Close()

	c := NewStatusClient(srv.URL, "pw", zap.NewNop())
	_, err := c.GetSessionStatuses(context.Background())
	require.Error(t, err, "an opencode-shaped body at this route is a wrong-harness probe — fail loud")
	assert.Contains(t, err.Error(), "wrong-harness")
}
