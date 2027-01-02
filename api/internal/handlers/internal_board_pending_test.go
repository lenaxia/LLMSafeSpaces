// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// fakeInternalBoardPendingStore is a PendingWorkForWorkspace-only store for
// the internal board-pending endpoint tests.
type fakeInternalBoardPendingStore struct {
	counts *board.WorkspacePendingWork
	err    error
}

func (f *fakeInternalBoardPendingStore) PendingWorkForWorkspace(context.Context, string) (*board.WorkspacePendingWork, error) {
	return f.counts, f.err
}

func setupInternalBoardPendingRouter(t *testing.T, store *fakeInternalBoardPendingStore, setToken bool) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	if setToken {
		t.Setenv("LLMSAFESPACES_INTERNAL_TOKEN", "sekret")
	}
	h := NewInternalBoardPendingHandler(store)
	r := gin.New()
	r.GET("/api/v1/internal/workspaces/:workspaceID/board-pending", h.GetBoardPending)
	return r
}

func boardPendingRequest(r *gin.Engine, workspaceID, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "/api/v1/internal/workspaces/"+workspaceID+"/board-pending", nil)
	if token != "" {
		req.Header.Set("X-Internal-Token", token)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// TestInternalBoardPending_CountsPassthrough verifies the pending-work
// counts reach the controller verbatim — the veto's raw material.
func TestInternalBoardPending_CountsPassthrough(t *testing.T) {
	r := setupInternalBoardPendingRouter(t, &fakeInternalBoardPendingStore{
		counts: &board.WorkspacePendingWork{Total: 6, Backlog: 4, InProgress: 1, ReviewClaims: 1, Projects: 2},
	}, true)

	w := boardPendingRequest(r, "b7e9c337-0000-0000-0000-000000000000", "sekret")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	for _, want := range []string{`"total":6`, `"backlog":4`, `"inProgress":1`, `"reviewClaims":1`, `"projects":2`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("expected %s in body, got %s", want, w.Body.String())
		}
	}
}

// TestInternalBoardPending_EmptyBoardIsZero verifies the empty-board answer
// (no targeting projects) is an explicit zero struct, not an error — the
// suspend-proceeds decode.
func TestInternalBoardPending_EmptyBoardIsZero(t *testing.T) {
	r := setupInternalBoardPendingRouter(t, &fakeInternalBoardPendingStore{
		counts: &board.WorkspacePendingWork{},
	}, true)

	w := boardPendingRequest(r, "b7e9c337-0000-0000-0000-000000000000", "sekret")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), `"total":0`) {
		t.Errorf("expected total:0, got %s", w.Body.String())
	}
}

func TestInternalBoardPending_AuthRequired(t *testing.T) {
	r := setupInternalBoardPendingRouter(t, &fakeInternalBoardPendingStore{}, true)

	if w := boardPendingRequest(r, "b7e9c337-0000-0000-0000-000000000000", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("missing token must 401, got %d", w.Code)
	}
	if w := boardPendingRequest(r, "b7e9c337-0000-0000-0000-000000000000", "wrong"); w.Code != http.StatusUnauthorized {
		t.Errorf("wrong token must 401, got %d", w.Code)
	}
}

// TestInternalBoardPending_TokenUnsetFailsClosed mirrors the F5 rule: an
// unconfigured deployment refuses rather than serves unauthenticated.
func TestInternalBoardPending_TokenUnsetFailsClosed(t *testing.T) {
	r := setupInternalBoardPendingRouter(t, &fakeInternalBoardPendingStore{}, false)

	w := boardPendingRequest(r, "b7e9c337-0000-0000-0000-000000000000", "")
	if w.Code != http.StatusForbidden {
		t.Errorf("unset LLMSAFESPACES_INTERNAL_TOKEN must fail closed with 403, got %d", w.Code)
	}
}

// TestInternalBoardPending_MalformedIDRejected pins the UUID gate: a bad id
// must 400 BEFORE the store query — the engine's uuid-cast failure must be
// unreachable from the wire (a bad id must never decode as "empty board"
// downstream).
func TestInternalBoardPending_MalformedIDRejected(t *testing.T) {
	store := &fakeInternalBoardPendingStore{}
	r := setupInternalBoardPendingRouter(t, store, true)

	w := boardPendingRequest(r, "not-a-uuid", "sekret")
	if w.Code != http.StatusBadRequest {
		t.Errorf("malformed workspaceID must 400, got %d", w.Code)
	}
	if store.err != nil || store.counts != nil {
		t.Errorf("the store must never be consulted for a malformed id")
	}
}

// TestInternalBoardPending_MissingIDRejected pins the empty-id leg: an
// empty workspaceID must 400 (never reach the store — an empty id must
// never decode as "empty board" downstream). The route pattern itself
// already rejects a missing segment; this pin holds the handler's own
// guard for an empty-valued segment.
func TestInternalBoardPending_MissingIDRejected(t *testing.T) {
	store := &fakeInternalBoardPendingStore{}
	r := setupInternalBoardPendingRouter(t, store, true)

	w := boardPendingRequest(r, "", "sekret")
	if w.Code != http.StatusBadRequest {
		t.Errorf("empty workspaceID must 400, got %d", w.Code)
	}
	if store.err != nil || store.counts != nil {
		t.Errorf("the store must never be consulted for an empty id")
	}
}

// TestInternalBoardPending_StoreErrorFailsClosed verifies a store failure is
// a 500 (the controller's decode: source unavailable → defer the suspend,
// loudly — never an empty-board answer).
func TestInternalBoardPending_StoreErrorFailsClosed(t *testing.T) {
	r := setupInternalBoardPendingRouter(t, &fakeInternalBoardPendingStore{
		err: errors.New("db down"),
	}, true)

	w := boardPendingRequest(r, "b7e9c337-0000-0000-0000-000000000000", "sekret")
	if w.Code != http.StatusInternalServerError {
		t.Errorf("store failure must 500, got %d", w.Code)
	}
}
