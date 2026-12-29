// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"crypto/subtle"
	"net/http"
	"os"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// internalBoardPendingReader is the minimal store surface the internal
// board-pending endpoint needs. *board.Service satisfies it.
type internalBoardPendingReader interface {
	PendingWorkForWorkspace(ctx context.Context, workspaceID string) (*board.WorkspacePendingWork, error)
}

// internalBoardActivityReader is the optional activity half of the answer
// (pkg/board/idle_activity.go — agent session frames and live claims, the
// idle detector's agent-side sources). *board.Service satisfies it; a store
// without it answers counts only, which the controller reads as "no agent
// activity known" (the pre-activity semantics).
type internalBoardActivityReader interface {
	IdleActivityForWorkspace(ctx context.Context, workspaceID string) (*board.WorkspaceIdleActivity, error)
}

// boardPendingResponse is the endpoint's wire shape: the pending-work
// counts (flattened, the original contract) plus the activity answer.
type boardPendingResponse struct {
	*board.WorkspacePendingWork
	Activity *board.WorkspaceIdleActivity `json:"activity,omitempty"`
}

// InternalBoardPendingHandler serves GET
// /api/v1/internal/workspaces/:workspaceID/board-pending — the
// cluster-internal endpoint the workspace controller polls (with a tight
// TTL cache) to drive the idle-suspend BOARD VETO (tsk-fuzzy-whistle-recants;
// 2026-12-15 incident, workspace b7e9c337: the controller suspended a
// workspace holding six pending board stories because its heuristic counted
// live sessions/leases and was blind to pending work sitting between claim
// cycles). The answer is the counts of pending rows (claimable backlog,
// in_progress, live reviewer claims; see pkg/board/pending_counts.go) across
// every active, unpaused project targeting the workspace; total > 0 vetoes
// the AUTOMATIC idle-suspend. The "activity" member carries the agent-side
// idle sources (newest session frame / live-claim heartbeat, live claims
// and declared waits in any pause state — tsk-visioned-toybox-restricts).
//
// Auth contract is the InternalOrgStatusHandler's, byte for byte: NOT behind
// AuthMiddleware (the controller has no user identity); the PRIMARY boundary
// is the mandatory shared-secret header (X-Internal-Token, read from
// LLMSAFESPACES_INTERNAL_TOKEN); unset token FAILS CLOSED with 403;
// constant-time compare. It returns counts only — never secrets, never row
// contents.
type InternalBoardPendingHandler struct {
	store internalBoardPendingReader
}

// NewInternalBoardPendingHandler constructs the handler. store is the board
// Service; nil store (board disabled) means the route is never registered —
// a 404 on this endpoint is the controller's honest "this build has no
// board" signal, which decodes as an empty board (suspend allowed).
func NewInternalBoardPendingHandler(store internalBoardPendingReader) *InternalBoardPendingHandler {
	return &InternalBoardPendingHandler{store: store}
}

// GetBoardPending handles GET /api/v1/internal/workspaces/:workspaceID/board-pending.
//
// Fail-safe mapping (the controller mirrors it):
//   - unknown workspace / no targeting projects → 200 {"total":0,...} (the
//     zero struct — genuinely idle by the board's lights);
//   - malformed workspaceID (not a UUID) → 400 (the controller's client
//     pre-validates and never sends one; a 400 decodes as source
//     unavailable → defer, loudly);
//   - store error → 500 (same decode: defer, loudly).
func (h *InternalBoardPendingHandler) GetBoardPending(c *gin.Context) {
	expected := os.Getenv("LLMSAFESPACES_INTERNAL_TOKEN")
	if expected == "" {
		// F5: fail closed. No shared secret configured → refuse rather than
		// serve unauthenticated (the InternalOrgStatusHandler's rule).
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "internal endpoint not configured"})
		return
	}
	// Constant-time compare to avoid leaking the shared secret via timing.
	if subtle.ConstantTimeCompare([]byte(c.GetHeader("X-Internal-Token")), []byte(expected)) != 1 {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}

	workspaceID := c.Param("workspaceID")
	if workspaceID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "workspaceID required"})
		return
	}
	// The board graph keys on uuid-typed target_workspace_id. Rejecting a
	// malformed id BEFORE the query keeps the engine's cast-failure path
	// unreachable from the wire (a bad id must never decode as "empty
	// board" downstream).
	if _, err := uuid.Parse(workspaceID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "workspaceID must be a UUID"})
		return
	}

	counts, err := h.store.PendingWorkForWorkspace(c.Request.Context(), workspaceID)
	if err != nil {
		// Source failure → the controller defers the suspend (its fail-open
		// contract); here it is a plain 500 with the reason.
		c.JSON(http.StatusInternalServerError, gin.H{"error": "board pending-work lookup failed"})
		return
	}
	resp := boardPendingResponse{WorkspacePendingWork: counts}
	if ar, ok := h.store.(internalBoardActivityReader); ok {
		activity, err := ar.IdleActivityForWorkspace(c.Request.Context(), workspaceID)
		if err != nil {
			// Same fail-toward-defer decode as a counts failure: an
			// unreadable activity source is not evidence of idleness.
			c.JSON(http.StatusInternalServerError, gin.H{"error": "board idle-activity lookup failed"})
			return
		}
		resp.Activity = activity
	}
	c.JSON(http.StatusOK, resp)
}
