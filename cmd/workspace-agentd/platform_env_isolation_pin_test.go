// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/testguard"
)

// tsk-fabled-deckhand-remembers pins. Running this package inside a
// workspace pod created 10 real board projects named "p1":
// TestMCPEnvelope_BoardDeclaredSessionIDNotice calls board_create_project
// assuming the automation deps are unset, but the pod injects
// LLMSAFESPACE_API_URL, WORKSPACE_ID and a readable bootstrap token.
//
// Two independent defenses are pinned here:
//  1. isolatePlatformEnvForTests (TestMain) clears the pod env, so
//     "deps unset" really means unset.
//  2. testguard refuses any non-loopback platform endpoint from a test
//     binary, so a test that sets live-looking deps fails without
//     sending the request.

// platformHitCounter is the "live platform": an httptest server that
// counts every request it receives. Tests assert the count stays zero.
func platformHitCounter(t *testing.T, ln net.Listener) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		t.Errorf("request escaped the test process to the live platform: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusTeapot)
	}))
	if ln != nil {
		_ = srv.Listener.Close()
		srv.Listener = ln
	}
	srv.Start()
	t.Cleanup(srv.Close)
	return srv, &hits
}

// podLiveEnv sets the env a workspace pod injects, pointed at apiURL,
// with a bootstrap token file that exists and can be read.
func podLiveEnv(t *testing.T, apiURL string) {
	t.Helper()
	tok := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tok, []byte("live-sa-token"), 0o600))
	t.Setenv("LLMSAFESPACE_API_URL", apiURL)
	t.Setenv("WORKSPACE_ID", "ws-live")
	t.Setenv("LLMSAFESPACE_BOOTSTRAP_TOKEN_FILE", tok)
	t.Setenv("LLMSAFESPACE_BOOTSTRAP_SECRETS_OUT", filepath.Join(t.TempDir(), "secrets.json"))
	t.Setenv(testguard.AllowLiveEnv, "")
}

// callLeakingBoardPath runs the exact call that leaked:
// TestMCPEnvelope_BoardDeclaredSessionIDNotice's board_create_project.
func callLeakingBoardPath(t *testing.T) string {
	t.Helper()
	f := newFakeAgent()
	s1 := f.newSession("isolation-pin")
	withAgentServer(t, f.handler(t))
	result := callMCPEnvelope(t, mcpTestPassword, "board_create_project", map[string]any{
		"name": "p1", "sessionId": s1,
	})
	blocks := envelopeTextBlocks(t, result)
	require.NotEmpty(t, blocks)
	return blocks[0]
}

// Defense 1: with the pod's env present (the "live" URL is a
// fail-on-hit loopback server, so the testguard does NOT block it),
// the TestMain isolation alone keeps the leaking path off the wire.
func TestPlatformEnvIsolation_PodEnvNeverReachesPlatform(t *testing.T) {
	srv, hits := platformHitCounter(t, nil)
	podLiveEnv(t, srv.URL)

	isolatePlatformEnvForTests()

	assert.Empty(t, os.Getenv("LLMSAFESPACE_API_URL"))
	assert.Empty(t, os.Getenv("WORKSPACE_ID"))
	_, err := os.Stat(bootstrapTokenPathFromEnv())
	assert.True(t, os.IsNotExist(err), "the isolated token path must not exist")
	assert.NotEqual(t, bootstrapTokenPath, bootstrapTokenPathFromEnv(),
		"the default path is readable in a pod; isolation must override it")

	text := callLeakingBoardPath(t)
	assert.Contains(t, text, "Error:")
	assert.Zero(t, hits.Load(), "board_create_project must issue zero platform requests")
}

// Control: the same env WITHOUT isolation does reach the server. This
// proves the pin above can detect a leak (the fail-on-hit server is
// swapped for a plain counter so the control itself passes).
func TestPlatformEnvIsolation_ControlLeaksWithoutIsolation(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusTeapot)
	}))
	t.Cleanup(srv.Close)
	podLiveEnv(t, srv.URL)

	_ = callLeakingBoardPath(t)
	assert.Positive(t, hits.Load(), "control: with live deps the board path does reach the platform")
}

// nonLoopbackIPv4 returns an address on a non-loopback interface, so a
// real listener can stand in for the live platform. Skips if the host
// has none.
func nonLoopbackIPv4(t *testing.T) net.IP {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	require.NoError(t, err)
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if ok && ipn.IP.To4() != nil && !ipn.IP.IsLoopback() {
			return ipn.IP
		}
	}
	t.Skip("no non-loopback IPv4 interface on this host")
	return nil
}

// Defense 2: deps that look fully live (non-loopback URL, readable
// token, workspace id) are refused by the testguard on every platform
// call path, and the fail-on-hit server receives nothing.
func TestPlatformEnvIsolation_GuardRefusesNonLoopback(t *testing.T) {
	ip := nonLoopbackIPv4(t)
	ln, err := net.Listen("tcp", net.JoinHostPort(ip.String(), "0"))
	require.NoError(t, err)
	srv, hits := platformHitCounter(t, ln)
	require.False(t, testguard.IsLoopbackURL(srv.URL), "the stand-in must be non-loopback: %s", srv.URL)
	podLiveEnv(t, srv.URL)

	t.Run("board_create_project (the leaking path)", func(t *testing.T) {
		text := callLeakingBoardPath(t)
		assert.Contains(t, text, "testguard")
	})
	t.Run("automationDeps", func(t *testing.T) {
		_, _, _, err := automationDeps()
		require.Error(t, err)
		assert.Contains(t, err.Error(), testguard.AllowLiveEnv)
	})
	t.Run("harness_list", func(t *testing.T) {
		_, _, _, err := harnessPodEnv("harness_list")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "testguard")
	})
	t.Run("rename_workspace", func(t *testing.T) {
		_, err := mcpRenameWorkspace(t.Context(), "n")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "testguard")
	})
	t.Run("pod-bootstrap fetch", func(t *testing.T) {
		_, _, _, _, _, _, err := fetchBootstrapSecrets(t.Context(), srv.URL, "ws-live", "tok", "")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "testguard")
	})
	t.Run("workspace refresh fire", func(t *testing.T) {
		err := fireWorkspaceRefresh("tok", srv.URL, "ws-live", "test")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "testguard")
	})
	assert.Zero(t, hits.Load(), "no request may leave the process for a non-loopback platform")

	// The explicit opt-in lifts the guard (the request then really goes
	// out; a plain counter stands in so this leg does not fail on hit).
	t.Run("opt-in lifts the guard", func(t *testing.T) {
		var optHits atomic.Int64
		ln2, err := net.Listen("tcp", net.JoinHostPort(ip.String(), "0"))
		require.NoError(t, err)
		opt := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			optHits.Add(1)
			w.WriteHeader(http.StatusAccepted)
		}))
		_ = opt.Listener.Close()
		opt.Listener = ln2
		opt.Start()
		t.Cleanup(opt.Close)
		t.Setenv(testguard.AllowLiveEnv, "1")
		require.NoError(t, fireWorkspaceRefresh("tok", opt.URL, "ws-live", "test"))
		assert.Equal(t, int64(1), optHits.Load())
	})
	assert.True(t, strings.HasPrefix(srv.URL, "http://"+ip.String()))
}
