// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// tsk-junior-henna-wounds: the workspace orchestrator's HTTP and cleanup
// pins — the guarded delete/archive (successor / replace=fresh / typed
// 409), the ghost-reap exemption and the pointer routes.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/orchestrator"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// memOrchBackend is an in-memory pointer store: every known session is
// eligible unless listed in ineligible.
type memOrchBackend struct {
	mu         sync.Mutex
	ptr        orchestrator.Pointer
	known      map[string]bool
	ineligible map[string]string
}

func newMemOrch(ptr string, known ...string) *memOrchBackend {
	b := &memOrchBackend{ptr: orchestrator.SessionPointer(ptr), known: map[string]bool{}, ineligible: map[string]string{}}
	for _, k := range known {
		b.known[k] = true
	}
	return b
}

func (b *memOrchBackend) Get(context.Context, string) (orchestrator.State, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return orchestrator.State{Pointer: b.ptr}, nil
}

func (b *memOrchBackend) CAS(_ context.Context, _ string, exp, next orchestrator.Pointer, _ string) (bool, orchestrator.Pointer, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ptr != exp {
		return false, b.ptr, nil
	}
	b.ptr = next
	return true, next, nil
}

func (b *memOrchBackend) ResolveSession(_ context.Context, _, ref string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.known[ref] {
		return ref, nil
	}
	return "", nil
}

func (b *memOrchBackend) Ineligible(_ context.Context, _, sid string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if r := b.ineligible[sid]; r != "" {
		return r, nil
	}
	if !b.known[sid] {
		return orchestrator.ReasonNotFound, nil
	}
	return "", nil
}

func (b *memOrchBackend) MostRecentEligible(context.Context, string) (string, error) { return "", nil }
func (b *memOrchBackend) WorkspaceRoleSlug(context.Context, string) (string, error)  { return "", nil }
func (b *memOrchBackend) IsTombstoned(context.Context, string, string) (bool, error) {
	return false, nil
}

func (b *memOrchBackend) current() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ptr.SessionID()
}

// orchDeleteHandler wires a handler whose adapter records deletes and
// creates sessions on demand.
func orchDeleteHandler(t *testing.T, b *memOrchBackend) (*ProxyHandler, *[]string, *[]string) {
	t.Helper()
	h := newProxyHandlerForAdapterTest(t)
	h.sessionIndex = newMockSessionIndex()
	var deleted, events []string
	var mu sync.Mutex
	h.adapter = &mockAdapter{
		deleteSessionFn: func(_ context.Context, _, _, sid string) error {
			mu.Lock()
			defer mu.Unlock()
			deleted = append(deleted, sid)
			events = append(events, "delete:"+sid+":ptr="+b.current())
			return nil
		},
		createSessionFn: func(_ context.Context, _, _, title string) (*session.Session, error) {
			mu.Lock()
			defer mu.Unlock()
			events = append(events, "create:ptr="+b.current())
			assert.Equal(t, orchestratorSessionTitle, title)
			return &session.Session{ID: "ses_fresh"}, nil
		},
	}
	h.SetOrchestrator(orchestrator.New(b, nil, nil))
	return h, &deleted, &events
}

func doDelete(h *ProxyHandler, sid, query string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Params = gin.Params{{Key: "id", Value: "ws-1"}, {Key: "sessionId", Value: sid}}
	c.Request = httptest.NewRequest(http.MethodDelete, "/?"+query, nil)
	h.DeleteSession(c)
	c.Writer.WriteHeaderNow()
	return w
}

func TestDeleteSession_OrchestratorWithoutDecisionIsTyped409(t *testing.T) {
	b := newMemOrch("ses_orch", "ses_orch", "ses_other")
	h, deleted, _ := orchDeleteHandler(t, b)

	w := doDelete(h, "ses_orch", "")
	require.Equal(t, http.StatusConflict, w.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, "orchestrator_delete_needs_decision", body["code"])
	assert.Equal(t, "ses_orch", body["orchestratorSessionId"])
	assert.ElementsMatch(t, []any{"successor", "replace=fresh"}, body["options"])
	assert.Empty(t, *deleted, "nothing is deleted without a decision")
	assert.Equal(t, "ses_orch", b.current())
}

func TestDeleteSession_NonOrchestratorNeedsNoDecision(t *testing.T) {
	b := newMemOrch("ses_orch", "ses_orch", "ses_other")
	h, deleted, _ := orchDeleteHandler(t, b)

	w := doDelete(h, "ses_other", "")
	assert.Equal(t, http.StatusNoContent, w.Code)
	assert.Equal(t, []string{"ses_other"}, *deleted)
	assert.Equal(t, "ses_orch", b.current())
}

func TestDeleteSession_OrchestratorWithSuccessorMovesTheRoleThenDeletes(t *testing.T) {
	b := newMemOrch("ses_orch", "ses_orch", "ses_next")
	h, deleted, events := orchDeleteHandler(t, b)

	w := doDelete(h, "ses_orch", "successor=ses_next")
	assert.Equal(t, http.StatusNoContent, w.Code)
	assert.Equal(t, []string{"ses_orch"}, *deleted)
	assert.Equal(t, "ses_next", b.current())
	assert.Equal(t, []string{"delete:ses_orch:ptr=ses_next"}, *events, "the CAS lands before the delete")
}

func TestDeleteSession_OrchestratorWithIneligibleSuccessorIs422(t *testing.T) {
	b := newMemOrch("ses_orch", "ses_orch", "ses_worker")
	b.ineligible["ses_worker"] = orchestrator.ReasonBoard
	h, deleted, _ := orchDeleteHandler(t, b)

	w := doDelete(h, "ses_orch", "successor=ses_worker")
	require.Equal(t, http.StatusUnprocessableEntity, w.Code)
	assert.Contains(t, w.Body.String(), `"reason":"board_owned"`)
	assert.Empty(t, *deleted)
	assert.Equal(t, "ses_orch", b.current())
}

func TestDeleteSession_OrchestratorReplaceFreshCreatesThenCASesThenDeletes(t *testing.T) {
	b := newMemOrch("ses_orch", "ses_orch")
	h, deleted, events := orchDeleteHandler(t, b)

	w := doDelete(h, "ses_orch", "replace=fresh")
	assert.Equal(t, http.StatusNoContent, w.Code)
	assert.Equal(t, []string{"ses_orch"}, *deleted)
	assert.Equal(t, "ses_fresh", b.current())
	assert.Equal(t, []string{"create:ptr=ses_orch", "delete:ses_orch:ptr=ses_fresh"}, *events,
		"ordered create → CAS → delete: the workspace is never without an orchestrator")
}

func TestDeleteSession_BadDecisionIs400(t *testing.T) {
	b := newMemOrch("ses_orch", "ses_orch", "ses_next")
	h, deleted, _ := orchDeleteHandler(t, b)

	assert.Equal(t, http.StatusBadRequest, doDelete(h, "ses_orch", "replace=stale").Code)
	assert.Equal(t, http.StatusBadRequest, doDelete(h, "ses_orch", "replace=fresh&successor=ses_next").Code)
	assert.Empty(t, *deleted)
}

func TestSessionIndexReconcile_NeverReapsTheOrchestrator(t *testing.T) {
	h, idx := reconcileTestHandler(t, map[string]bool{}, nil)
	h.SetOrchestrator(orchestrator.New(newMemOrch("ses_orch", "ses_orch"), nil, nil))
	idx.seedRow("ws-1", "ses_orch")  // count 0, absent, probe not-found: a ghost by every other rule
	idx.seedRow("ws-1", "ses_ghost") // the control

	runReconcile(t, h, "ws-1")
	runReconcile(t, h, "ws-1")
	assert.True(t, idx.deletedTree["ws-1/ses_ghost"], "the control ghost is reaped")
	assert.False(t, idx.deletedTree["ws-1/ses_orch"], "the ghost reap never removes the orchestrator's row")
}

func TestProbeOrchestratorSession_OnlyTypedNotFoundIsGone(t *testing.T) {
	h := newProxyHandlerForAdapterTest(t)
	var answer error
	h.adapter = &mockAdapter{getSessionFn: func(context.Context, string, string, string) (*session.Session, error) {
		if answer != nil {
			return nil, answer
		}
		return &session.Session{ID: "ses_orch"}, nil
	}}
	ctx := context.Background()
	assert.Equal(t, orchestrator.Present, h.probeOrchestratorSession(ctx, "ws-1", "ses_orch"))
	answer = agent.ErrSessionNotFound
	assert.Equal(t, orchestrator.Gone, h.probeOrchestratorSession(ctx, "ws-1", "ses_orch"))
	answer = context.DeadlineExceeded
	assert.Equal(t, orchestrator.Indeterminate, h.probeOrchestratorSession(ctx, "ws-1", "ses_orch"),
		"a timeout never reads as a loss")
}

func TestWorkspaceOrchestratorRoutes_GetAndSet(t *testing.T) {
	b := newMemOrch("ses_a", "ses_a", "ses_b", "ses_kid")
	b.ineligible["ses_kid"] = orchestrator.ReasonChild
	h := newProxyHandlerForAdapterTest(t)
	h.SetOrchestrator(orchestrator.New(b, nil, nil))

	call := func(method, body string, fn gin.HandlerFunc) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Params = gin.Params{{Key: "id", Value: "ws-1"}}
		c.Request = httptest.NewRequest(method, "/", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		fn(c)
		return w
	}

	w := call(http.MethodGet, "", h.GetWorkspaceOrchestrator)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"sessionId":"ses_a"`)
	assert.Contains(t, w.Body.String(), `"state":"set"`)

	w = call(http.MethodPut, `{"sessionId":"ses_b"}`, h.SetWorkspaceOrchestrator)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "ses_b", b.current())

	w = call(http.MethodPut, `{"sessionId":"ses_a","expected":"ses_a"}`, h.SetWorkspaceOrchestrator)
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Contains(t, w.Body.String(), `"code":"orchestrator_changed"`)

	w = call(http.MethodPut, `{"sessionId":"ses_kid"}`, h.SetWorkspaceOrchestrator)
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
	assert.Contains(t, w.Body.String(), `"reason":"child_session"`)
	assert.Equal(t, "ses_b", b.current())
}

func TestPodSetOrchestrator_OnlyTheCurrentOrchestratorMayMoveIt(t *testing.T) {
	b := newMemOrch("ses_a", "ses_a", "ses_b")
	h := newProxyHandlerForAdapterTest(t)
	h.SetOrchestrator(orchestrator.New(b, nil, nil))

	call := func(caller string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
		MarkPodOrchestratorRoute(c)
		h.SetOrchestratorFromPod(c, "ws-1", "ses_b", "", caller)
		return w
	}
	assert.Equal(t, http.StatusForbidden, call("ses_b").Code, "another session cannot take the role")
	assert.Equal(t, http.StatusForbidden, call("").Code, "an unidentified caller is never the owner")
	assert.Equal(t, "ses_a", b.current())
	assert.Equal(t, http.StatusOK, call("ses_a").Code)
	assert.Equal(t, "ses_b", b.current())
}

func (b *memOrchBackend) ShortIDOf(context.Context, string, string) (string, error) { return "", nil }
