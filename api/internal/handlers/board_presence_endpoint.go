// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// board_presence_endpoint.go — design 0073 §3.2 (lease ladder v3, lane
// 1): the ground-truth publisher's landing surface. agentd's presence
// loop POSTs here on the pod-identity automation seam (SA token, the
// same resolve() as every board route); the platform upserts the rows
// and the channel heartbeat — agentd stays the ONLY writer class, the
// engine reads read-only (lane 2, board.ladderV3).
//
// The publication is a machine heartbeat, not a tool call: no owner
// semantics, no claim tokens, no task knowledge — the body carries ONLY
// per-session fold facts. The workspace binding is structural (the
// resolved pod workspace — a pod can never write another tenant's
// presence). Validation is the store's wire-vocabulary gate; the
// endpoint re-models nothing.

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// SetPresenceStore installs the presence store (app wiring —
// construction and route registration move together with the board
// service; nil keeps the route unregistered, the flag-off shape).
func (h *PodAutomationHandler) SetPresenceStore(s *board.PresenceStore) { h.presence = s }

// HasPresence reports presence-store wiring (route gating).
func (h *PodAutomationHandler) HasPresence() bool { return h.presence != nil }

// boardPresencePublication is the wire body: one batch of session rows
// plus the channel heartbeat. Rows carry NO published_at — the store
// stamps it at write time (the POST is the loop's attestation).
type boardPresencePublication struct {
	Rows    []board.PresenceRowIn   `json:"rows" binding:"dive"`
	Channel board.PresenceChannelIn `json:"channel"`
}

// BoardPresencePublish is the publisher's upsert: idempotent, batched,
// best-effort-by-contract on the agentd side (a failed POST retries on
// the loop's next tick; the freshness clock degrades honestly in the
// gap — §3.6, loss never regresses safety, only latency).
func (h *PodAutomationHandler) BoardPresencePublish(c *gin.Context) {
	raw, workspaceID, _, ok := h.resolve(c)
	if !ok {
		return
	}
	if h.presence == nil {
		// Route registered without the store (wiring drift): refuse
		// loudly rather than 404 the loop's cadence into silence.
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "presence store unwired"})
		return
	}
	var req boardPresencePublication
	if !bindBoardBody(c, raw, &req) {
		return
	}
	// The workspace stamp is server-side truth: even a body carrying a
	// foreign workspaceID field is overridden by the resolved pod
	// workspace (resolve's sniff only SELECTS the field; this write
	// never reads it back).
	res, err := h.presence.UpsertPresenceRows(c.Request.Context(), workspaceID, req.Rows, req.Channel)
	if err != nil {
		// The wire-vocabulary refusals (every row refused, or the batch
		// cap) are 400s naming the rows — the caller's payload is out of
		// contract. Everything else is a store/DB failure: a 500 the
		// loop retries next tick, NEVER a 400 misreporting a platform
		// outage as agent wire drift (review round: the error map).
		if errors.Is(err, board.ErrPresenceWireDrift) || errors.Is(err, board.ErrPresenceBatchTooLarge) {
			c.JSON(http.StatusBadRequest, gin.H{"code": "invalid_input", "error": err.Error(), "rejected": rejectedOrEmpty(res.Rejected)})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"code": "store_failure", "error": err.Error()})
		return
	}
	// Rows validate individually: the valid rows landed, the refused
	// ones are named per row — one drifted row never blacks out the
	// workspace's presence (the 2026-12-30 aacdc929 restart).
	c.JSON(http.StatusOK, gin.H{"published": res.Applied, "rejected": rejectedOrEmpty(res.Rejected), "workspaceId": workspaceID})
}

func rejectedOrEmpty(r []board.PresenceRowError) []board.PresenceRowError {
	if r == nil {
		return []board.PresenceRowError{}
	}
	return r
}
