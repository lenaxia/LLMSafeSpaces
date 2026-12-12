// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// pod_automation_workspace_refresh.go — tsk-rugged-porcupine-seizes:
// POST /internal/v1/automation/workspace/refresh, the pod-side trigger
// of the refresh-compute path. The agentd refresh_workspace MCP tool
// (an in-workspace session refreshing ITS OWN pod without bothering
// the human) fires this ONE request after its receipt-then-fire grace;
// the surface is the same SA-token TokenReview channel the board
// directives ride, with the same delegation posture: the handler
// resolves the pod (TokenReview → SA principal workspace-<id> in the
// expected namespace → the workspace's owner) and invokes the EXISTING
// user-path service method as that owner — all validation, the #1505
// force-marker stamp, the suspended-resume leg, quota checks, and
// audit flow through unchanged. Delegation, not duplication.
//
// The scoping is structural on BOTH ends: the pod's request carries
// its own WORKSPACE_ID (the only workspace the SA principal can name —
// resolve() 403s any mismatch), and the tool that calls this has no
// workspace-addressing argument at all. Another workspace is
// unaddressable through this surface; the REST user path (owner-
// verified) remains the only cross-workspace refresh surface.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// workspaceRefreshReasonMaxLength bounds the advisory reason riding
// the wire (audit-log hygiene; the agentd tool enforces its own ≥16
// floor and the same cap on its side — the marker is the reason's
// durable home, the wire copy is attribution).
const workspaceRefreshReasonMaxLength = 512

// podWorkspaceRefresher is the delegated surface: the workspace
// Service's RefreshWorkspaceCompute (the #1505 user-consented force
// path — the story's receipt text is the agent-facing consent). The
// interface exists so handler tests (and the fail-closed fallback)
// need no full service graph.
type podWorkspaceRefresher interface {
	RefreshWorkspaceCompute(ctx context.Context, userID, workspaceID string) (*types.RefreshWorkspaceResult, error)
}

// SetWorkspaceRefresher installs the delegated refresh surface
// (app.go wires the concrete *workspace.Service; broken wiring
// installs FailClosedRefresher instead — the route never silently
// vanishes, the rename path's fail-closed posture).
func (h *PodAutomationHandler) SetWorkspaceRefresher(r podWorkspaceRefresher) {
	h.refresher = r
}

// HasWorkspaceRefresher reports wiring (route gating: unwired answers
// 503, the boardSubs precedent).
func (h *PodAutomationHandler) HasWorkspaceRefresher() bool { return h.refresher != nil }

// FailClosedRefresher is the fail-closed fallback: every call errors
// loudly instead of letting the route silently no-op.
type FailClosedRefresher struct{}

func (FailClosedRefresher) RefreshWorkspaceCompute(context.Context, string, string) (*types.RefreshWorkspaceResult, error) {
	return nil, errors.New("workspace refresh unavailable: service wiring failed at boot (see api server logs)")
}

// WorkspaceRefresh handles POST /internal/v1/automation/workspace/refresh.
// Body: {workspaceID, reason?} — workspaceID is the pod's own (checked
// against the SA principal by resolve()); reason is advisory audit
// attribution carried from the agent's required tool argument.
// 202 {restartGeneration} on success (the same body the user REST
// path returns); the APIError family passes through with its status
// (409 on Terminating/Terminated, 404, 500).
func (h *PodAutomationHandler) WorkspaceRefresh(c *gin.Context) {
	raw, ws, owner, ok := h.resolve(c)
	if !ok {
		return
	}
	if h.refresher == nil {
		if h.logger != nil {
			h.logger.Error("automation: workspace refresh unwired", nil, "workspaceID", ws)
		}
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "workspace refresh unavailable (service wiring)"})
		return
	}
	var req struct {
		Reason string `json:"reason"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "body must be a JSON object"})
			return
		}
	}
	reason := strings.TrimSpace(req.Reason)
	if len(reason) > workspaceRefreshReasonMaxLength {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "reason exceeds maximum length"})
		return
	}

	res, err := h.refresher.RefreshWorkspaceCompute(c.Request.Context(), owner, ws)
	if err != nil {
		if h.logger != nil {
			h.logger.Error("automation: workspace refresh failed", err, "workspaceID", ws, "userID", owner)
		}
		respondWithAPIError(c, err)
		return
	}
	if h.logger != nil {
		h.logger.Info("automation: agent-initiated workspace refresh accepted",
			"workspaceID", ws, "userID", owner, "reason", reason,
			"restartGeneration", res.RestartGeneration)
	}
	c.JSON(http.StatusAccepted, res)
}
