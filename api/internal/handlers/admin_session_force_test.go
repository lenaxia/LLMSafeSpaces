// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// admin_session_force_test.go — tsk-ember-pelican-supports: the admin
// force-abort reaches agentd (an Act interrupt with force set, which on
// pi kills the session's agent process and clears agentd's live state)
// before it clears the API's busy marker, and says what happened. When
// agentd is unreachable the marker-only clear still runs, and the
// response says so.

func forceAbortEnv(t *testing.T, opts sessionsActOpts) (*sessionsActEnv, *AdminSessionHandler) {
	t.Helper()
	opts.terminus = true
	env := newSessionsActEnv(t, opts)
	return env, newAdminSessionHandlerForTest(t, env.handler, nil)
}

func decodeForceAbort(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var body map[string]any
	require.NoError(t, json.Unmarshal(raw, &body))
	return body
}

func TestAdminForceAbort_KillsInAgentdThenClearsMarker(t *testing.T) {
	env, h := forceAbortEnv(t, sessionsActOpts{
		result: map[string]any{"sessionId": "ses_1", "interrupt": map[string]any{"outcome": "INTERRUPT_OUTCOME_KILLED"}},
	})
	env.handler.SetActiveSessionsForTest("ws-s1", []string{"ses_1"})
	r := setupAdminSessionRouter(t, h, "admin")

	w := doAdminForceAbort(r, "ws-s1", "ses_1")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	payload := env.captured(t)
	assert.Equal(t, "ses_1", payload["sessionId"])
	assert.Equal(t, map[string]any{"reason": "INTERRUPT_REASON_ADMIN", "force": true}, payload["interrupt"],
		"the force path is a forced interrupt in agentd, not only the API marker")

	body := decodeForceAbort(t, w.Body.Bytes())
	assert.Equal(t, true, body["aborted"])
	assert.Equal(t, "killed", body["outcome"])
	assert.Equal(t, "killed and restarted the agent process; the session's history is kept", body["detail"])
	assert.False(t, env.handler.isSessionActive(context.Background(), "ws-s1", "ses_1"), "the API marker is cleared too")
}

// agentd stopped the session although the API marker was already gone
// (the marker is the API's view; agentd's registry is the truth).
func TestAdminForceAbort_NoMarkerButAgentdStopped_Is200(t *testing.T) {
	_, h := forceAbortEnv(t, sessionsActOpts{
		result: map[string]any{"sessionId": "ses_1", "interrupt": map[string]any{"outcome": "INTERRUPT_OUTCOME_ABORTED"}},
	})
	r := setupAdminSessionRouter(t, h, "admin")

	w := doAdminForceAbort(r, "ws-s1", "ses_1")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "aborted", decodeForceAbort(t, w.Body.Bytes())["outcome"])
}

func TestAdminForceAbort_AgentdUnreachable_MarkerOnlyFallback(t *testing.T) {
	env, h := forceAbortEnv(t, sessionsActOpts{})
	// Point the ABI port at a closed listener: the pod is gone.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	env.handler.agentdPortOverride = ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())
	env.handler.SetActiveSessionsForTest("ws-s1", []string{"ses_1"})
	r := setupAdminSessionRouter(t, h, "admin")

	w := doAdminForceAbort(r, "ws-s1", "ses_1")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	body := decodeForceAbort(t, w.Body.Bytes())
	assert.Equal(t, "marker_only", body["outcome"])
	assert.Equal(t, "agent unreachable: cleared the busy marker only", body["detail"])
	assert.False(t, env.handler.isSessionActive(context.Background(), "ws-s1", "ses_1"), "the marker-only clear still runs")
}

func TestAdminForceAbort_AgentdStopFails_MarkerOnlyFallbackSaysSo(t *testing.T) {
	env, h := forceAbortEnv(t, sessionsActOpts{fail: "internal", failMessage: "pi stop: killing the agent process failed: boom"})
	env.handler.SetActiveSessionsForTest("ws-s1", []string{"ses_1"})
	r := setupAdminSessionRouter(t, h, "admin")

	w := doAdminForceAbort(r, "ws-s1", "ses_1")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	body := decodeForceAbort(t, w.Body.Bytes())
	assert.Equal(t, "marker_only", body["outcome"])
	assert.Contains(t, body["detail"], "agent error (pi stop: killing the agent process failed: boom)")
	assert.Contains(t, body["detail"], "cleared the busy marker only")
}

// Neither agentd nor the marker has anything to stop: the 404 stands.
func TestAdminForceAbort_UnreachableAndNoMarker_Is404(t *testing.T) {
	_, h := forceAbortEnv(t, sessionsActOpts{fail: "unavailable"})
	r := setupAdminSessionRouter(t, h, "admin")
	w := doAdminForceAbort(r, "ws-s1", "ses_1")
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
}
