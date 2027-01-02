// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// Ghost-row delete (tsk-lacy-henna-squeals): a session_index row the
// harness no longer has answers the definitive not-found on the
// agent-side delete. HardDeleteSession treats that as already gone and
// still tombstones and removes the row; an indeterminate answer fails
// the delete and touches nothing; a live delete is unchanged.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	agent "github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
)

const ghostID = "ses_ghost0001"

// v2NotFoundAdapter is the REAL opencode adapter against a 2.x harness
// that answers the typed SessionNotFoundError on every session route:
// its DeleteSession reads the miss as the idempotent already-gone
// verdict (SessionDeleteV2, the #2176 rule).
func v2NotFoundAdapter(t *testing.T) *opencode.Adapter {
	t.Helper()
	harness := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/info" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version":"2.4.5"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"_tag":"SessionNotFoundError","message":"session not found"}`))
	}))
	t.Cleanup(harness.Close)
	host, portStr, ok := strings.Cut(strings.TrimPrefix(harness.URL, "http://"), ":")
	require.True(t, ok)
	port, err := strconv.Atoi(portStr)
	require.NoError(t, err)
	return opencode.NewAdapter(
		func(context.Context, string) (string, error) { return "pw", nil },
		&staticPodIPForPodSession{ip: host},
		zap.NewNop(),
		opencode.WithAdapterHTTPClient(harness.Client()),
		opencode.WithAdapterPort(port),
	)
}

func ghostDeleteRequest(h *ProxyHandler, workspaceID, sessionID string) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.DELETE("/api/v1/workspaces/:id/sessions/:sessionId", h.DeleteSession)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/api/v1/workspaces/"+workspaceID+"/sessions/"+sessionID, nil))
	return w
}

func indexHas(idx *mockSessionIndex, workspaceID, sessionID string) bool {
	rows, _ := idx.ListByWorkspace(context.Background(), workspaceID)
	for _, r := range rows {
		if r.InternalID == sessionID {
			return true
		}
	}
	return false
}

// The harness's definitive not-found in each of its producer shapes,
// surfaced by agentd's actor as the connect not_found (the Act bridge
// runs each through the handler's adapter) → 204, both tombstones, the
// row gone, and the next reconcile pass does not bring it back.
func TestHardDeleteSession_GhostRow_HarnessNotFound_TombstonesAndSucceeds(t *testing.T) {
	for _, tc := range []struct {
		name    string
		adapter func(t *testing.T) agent.Adapter
	}{
		{name: "2.x harness SessionNotFoundError (real adapter)", adapter: func(t *testing.T) agent.Adapter { return v2NotFoundAdapter(t) }},
		{name: "typed SessionNotFoundError", adapter: func(*testing.T) agent.Adapter {
			return &mockAdapter{deleteSessionFn: func(context.Context, string, string, string) error {
				return &agent.SessionNotFoundError{Err: errors.New("DELETE /api/session/x (2.x) returned 404")}
			}}
		}},
		{name: "pi session gone", adapter: func(*testing.T) agent.Adapter {
			return &mockAdapter{deleteSessionFn: func(_ context.Context, _, _, sid string) error {
				return fmt.Errorf("pi session %s: %w", sid, agent.ErrSessionNotFound)
			}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, idx := reconcileTestHandler(t, map[string]bool{"ses_live": true}, nil)
			idx.dropOnDelete = true
			idx.seedRowCounted("ws-1", "ses_live", 5)
			idx.seedRowCounted("ws-1", ghostID, 40) // history-bearing: kept for operator by the pass
			reconcileAdapter := h.adapter
			h.adapter = tc.adapter(t)

			w := ghostDeleteRequest(h, "ws-1", ghostID)
			require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
			assert.True(t, h.state().IsSessionDeleted(context.Background(), "ws-1", ghostID), "the wsstate tombstone is written")
			assert.True(t, idx.markedDeleted["ws-1/"+ghostID], "the durable tombstone is written")
			assert.True(t, idx.deletedTree["ws-1/"+ghostID], "the index row is removed")
			assert.False(t, indexHas(idx, "ws-1", ghostID))
			assert.True(t, indexHas(idx, "ws-1", "ses_live"), "a sibling is untouched")

			h.adapter = reconcileAdapter
			runReconcile(t, h, "ws-1")
			assert.False(t, indexHas(idx, "ws-1", ghostID), "the next reconcile pass does not re-mint the row")
		})
	}
}

// agentd's connect not_found is the definitive verdict.
func TestHardDeleteSession_GhostRow_ActNotFound_TombstonesAndSucceeds(t *testing.T) {
	env := newSessionsActEnv(t, sessionsActOpts{fail: "not_found", failMessage: "session not found"})
	idx := newMockSessionIndex()
	idx.dropOnDelete = true
	idx.seedRowCounted("ws-s1", ghostID, 40)
	env.handler.sessionIndex = idx

	w := env.do(t, http.MethodDelete, "/api/v1/workspaces/ws-s1/sessions/"+ghostID, "")
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	assert.Equal(t, ghostID, env.captured(t)["sessionId"], "the delete reached agentd")
	assert.True(t, env.handler.isSessionDeleted("ws-s1", ghostID))
	assert.True(t, idx.markedDeleted["ws-s1/"+ghostID])
	assert.False(t, indexHas(idx, "ws-s1", ghostID))
}

// Indeterminate answers fail the delete and tombstone nothing (the
// anti-entropy rule): the row stays for a retry.
func TestHardDeleteSession_Indeterminate_FailsWithoutTombstone(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "5xx", err: errors.New("DELETE /api/session/x (2.x) returned 503: upstream")},
		{name: "timeout", err: fmt.Errorf("DELETE /api/session/x: %w", context.DeadlineExceeded)},
		{name: "harness down", err: errors.New("dial tcp 10.0.0.1:4096: connect: connection refused")},
	} {
		t.Run("adapter/"+tc.name, func(t *testing.T) {
			h, idx := reconcileTestHandler(t, map[string]bool{}, nil)
			idx.dropOnDelete = true
			idx.seedRowCounted("ws-1", ghostID, 40)
			h.adapter = &mockAdapter{deleteSessionFn: func(context.Context, string, string, string) error { return tc.err }}

			w := ghostDeleteRequest(h, "ws-1", ghostID)
			assert.Equal(t, http.StatusBadGateway, w.Code)
			assertGhostIntact(t, h, idx, "ws-1")
		})
	}
	for _, code := range []string{"unavailable", "deadline_exceeded", "internal"} {
		t.Run("act/"+code, func(t *testing.T) {
			env := newSessionsActEnv(t, sessionsActOpts{fail: code})
			idx := newMockSessionIndex()
			idx.dropOnDelete = true
			idx.seedRowCounted("ws-s1", ghostID, 40)
			env.handler.sessionIndex = idx

			w := env.do(t, http.MethodDelete, "/api/v1/workspaces/ws-s1/sessions/"+ghostID, "")
			assert.Equal(t, http.StatusBadGateway, w.Code)
			assertGhostIntact(t, env.handler, idx, "ws-s1")
		})
	}
}

func assertGhostIntact(t *testing.T, h *ProxyHandler, idx *mockSessionIndex, workspaceID string) {
	t.Helper()
	assert.False(t, h.state().IsSessionDeleted(context.Background(), workspaceID, ghostID), "no wsstate tombstone")
	assert.False(t, idx.markedDeleted[workspaceID+"/"+ghostID], "no durable tombstone")
	assert.False(t, idx.deletedTree[workspaceID+"/"+ghostID], "no row removal")
	assert.True(t, indexHas(idx, workspaceID, ghostID), "the row stays")
}

// The not-found verdict for an id the index does not hold (mistyped,
// foreign, already deleted) keeps its absence error and writes no
// tombstone; a failed index lookup likewise keeps the agent's error.
func TestHardDeleteSession_NotFoundWithoutIndexRow_KeepsAbsence(t *testing.T) {
	notFound := &mockAdapter{deleteSessionFn: func(context.Context, string, string, string) error {
		return &agent.SessionNotFoundError{Err: errors.New("404")}
	}}
	t.Run("no row", func(t *testing.T) {
		h, idx := reconcileTestHandler(t, map[string]bool{}, nil)
		idx.seedRow("ws-1", "ses_other")
		h.adapter = notFound
		err := h.HardDeleteSession(context.Background(), "ws-1", "ses_typo")
		require.Error(t, err)
		assert.True(t, sessionDeleteAbsent(err), "the absence class survives for the pod route's 404")
		assert.False(t, h.state().IsSessionDeleted(context.Background(), "ws-1", "ses_typo"))
		assert.Empty(t, idx.markedDeleted)
	})
	t.Run("index lookup fails", func(t *testing.T) {
		h, idx := reconcileTestHandler(t, map[string]bool{}, nil)
		idx.seedRowCounted("ws-1", ghostID, 40)
		idx.failList = true
		h.adapter = notFound
		require.Error(t, h.HardDeleteSession(context.Background(), "ws-1", ghostID))
		assert.False(t, h.state().IsSessionDeleted(context.Background(), "ws-1", ghostID))
		assert.Empty(t, idx.markedDeleted)
	})
}

// A live session's delete is unchanged: the harness delete succeeds,
// then the same tombstone and row removal.
func TestHardDeleteSession_LiveSession_Unchanged(t *testing.T) {
	h, idx := reconcileTestHandler(t, map[string]bool{"ses_live": true}, nil)
	idx.dropOnDelete = true
	idx.seedRowCounted("ws-1", "ses_live", 5)
	var deleted []string
	h.adapter = &mockAdapter{deleteSessionFn: func(_ context.Context, _, _, sid string) error {
		deleted = append(deleted, sid)
		return nil
	}}

	w := ghostDeleteRequest(h, "ws-1", "ses_live")
	require.Equal(t, http.StatusNoContent, w.Code)
	assert.Equal(t, []string{"ses_live"}, deleted)
	assert.True(t, h.state().IsSessionDeleted(context.Background(), "ws-1", "ses_live"))
	assert.True(t, idx.markedDeleted["ws-1/ses_live"])
	assert.False(t, indexHas(idx, "ws-1", "ses_live"))
}
