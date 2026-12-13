// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// board_generation_health_endpoint.go — the empty-turn circuit
// breaker's landing surface (2026-12-13 provider-exhaustion incident).
// agentd's generation breaker POSTs here on the pod-identity automation
// seam (SA token, the same resolve() as every board route) when a
// claim-holder session's consecutive zero-part assistant turns cross
// the threshold; the platform parks the claim (pending_input origin
// provider_unhealthy, the typed condition as the wait reason — the
// cause travels with the escalation) and attempts stop burning.
//
// The report is a machine heartbeat, not a tool call: no owner
// semantics, no claim tokens — the platform resolves the claim by
// assignee and arbitrates every guard. The workspace binding is
// structural (the resolved pod workspace — a pod can never park
// another tenant's claim).

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// SetGenerationStore installs the breaker store (app wiring —
// construction and route registration move together with the board
// service; nil keeps the route unregistered, the flag-off shape).
func (h *PodAutomationHandler) SetGenerationStore(s *board.GenerationStore) { h.generation = s }

// HasGenerationStore reports breaker-store wiring (route gating).
func (h *PodAutomationHandler) HasGenerationStore() bool { return h.generation != nil }

// BoardGenerationUnhealthy is the breaker's upsert: idempotent per
// claim episode, best-effort-by-contract on the agentd side (a failed
// POST retries on the next trip observation; loss never regresses
// safety — the worst case is the pre-breaker posture one episode
// longer).
func (h *PodAutomationHandler) BoardGenerationUnhealthy(c *gin.Context) {
	raw, workspaceID, _, ok := h.resolve(c)
	if !ok {
		return
	}
	if h.generation == nil {
		// Route registered without the store (wiring drift): refuse
		// loudly rather than 404 the breaker's cadence into silence.
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "generation store unwired"})
		return
	}
	var req board.GenerationUnhealthyIn
	if !bindBoardBody(c, raw, &req) {
		return
	}
	outcome, err := h.generation.RecordGenerationUnhealthy(c.Request.Context(), workspaceID, req)
	if err != nil {
		if errors.Is(err, board.ErrGenerationWireDrift) {
			c.JSON(http.StatusBadRequest, gin.H{"code": "invalid_input", "error": err.Error()})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"code": "store_failure", "error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"parked": outcome.Acted, "class": outcome.Class, "policy": outcome.Policy, "workspaceId": workspaceID})
}
