// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// proxy_queue_actions.go — the queue UI's Dismiss and Retry
// (tsk-windy-spectacle-speeds). Before this change both acted on the
// platform outbox alone and only while no delivery held the session:
//
//   - Dismiss 503'd behind a stuck delivery's lock (which a wedged turn
//     holds for the whole DeliveryTimeout), and a message already handed
//     to pi's own queue stayed there and ran when the turn ended.
//   - Retry 404'd every entry the UI showed as failing: those are
//     pending entries with a lastError, and retry targeted error entries
//     only.
//
// Dismiss now withdraws the message wherever it lives: the outbox entry
// (marked dismissed first, so no delivery pass sends it, then removed
// under a bounded lock wait), and on the pod the agentd ledger rows and
// pi's queue copy (the dismiss_delivery Act verb). Retry re-arms pending
// entries too, and says when the session is stuck behind a delivery
// that only a Stop frees (tsk-ember-pelican-supports owns Stop's
// escalation).

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/lenaxia/llmsafespaces/api/internal/services/outbox"
	abi "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// agentDismissOutcome is the pod's answer to a dismissal.
type agentDismissOutcome int

const (
	agentDismissRemoved agentDismissOutcome = iota
	agentDismissNotFound
	agentDismissAlreadyDelivered
)

// agentDismissTimeout bounds the pod leg: agentd's own bounds (admission
// cancel, lock wait, harness queue removal) sum well below it.
const agentDismissTimeout = 30 * time.Second

// errAgentDismissUnsupported: the pod's agentd predates dismiss_delivery.
var errAgentDismissUnsupported = errors.New("the workspace agent does not support withdrawing a queued message")

func (h *ProxyHandler) dismissAtAgent(ctx context.Context, workspaceID, sessionID, entryID string) (agentDismissOutcome, error) {
	if h.agentDismiss != nil {
		return h.agentDismiss(ctx, workspaceID, sessionID, entryID)
	}
	ctx, cancel := context.WithTimeout(ctx, agentDismissTimeout)
	defer cancel()
	res, err := h.actSessionAction(ctx, workspaceID, sessionID, map[string]any{
		"dismissDelivery": map[string]any{"entryId": entryID},
	})
	if err != nil {
		var cce *connectCodeError
		if errors.As(err, &cce) && cce.code == "unimplemented" {
			return 0, errAgentDismissUnsupported
		}
		return 0, err
	}
	switch res.GetDismissDelivery().GetOutcome() {
	case abi.DismissOutcome_DISMISS_OUTCOME_ALREADY_DELIVERED:
		return agentDismissAlreadyDelivered, nil
	case abi.DismissOutcome_DISMISS_OUTCOME_NOT_FOUND:
		return agentDismissNotFound, nil
	default:
		return agentDismissRemoved, nil
	}
}

func (h *ProxyHandler) DeleteQueueMessage(c *gin.Context) {
	sid := c.Param("sessionId")
	if err := validateSessionID(sid); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid sessionId: " + err.Error()})
		return
	}
	wid := c.Param("id")
	msgID := c.Param("messageId")
	if msgID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "messageId required"})
		return
	}

	// Without an outbox there is nothing to dismiss (204).
	if h.outbox == nil {
		h.publishQueueEvent(wid, sid, "dismissed", msgID, "")
		c.Status(http.StatusNoContent)
		return
	}

	ctx := c.Request.Context()
	rep := h.outbox.DismissEntry(ctx, wid, sid, msgID)
	if rep.Result == outbox.DismissBusy {
		// A store failure: the outcome is unknown, and nothing was marked.
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "the queue store is unavailable; dismiss again shortly"})
		return
	}
	inOutbox := rep.Result != outbox.DismissNotFound
	// The pod leg runs whenever the agent may hold a copy: the entry was
	// handed over (or a delivery holds the session, possibly its own), or
	// the outbox no longer knows the entry — a repeated dismissal whose
	// first pod leg failed must still reach the pod.
	needAgent := h.agentdTerminus.Load() && (rep.HandedOver || !inOutbox)
	if !needAgent {
		if !inOutbox {
			c.JSON(http.StatusNotFound, gin.H{"error": "queue message not found"})
			return
		}
		h.publishQueueEvent(wid, sid, "dismissed", msgID, "")
		c.Status(http.StatusNoContent)
		return
	}

	outcome, err := h.dismissAtAgent(ctx, wid, sid, msgID)
	switch {
	case err == nil && outcome == agentDismissAlreadyDelivered:
		if inOutbox {
			h.publishQueueEvent(wid, sid, "dismissed", msgID, "")
		}
		c.JSON(http.StatusConflict, gin.H{
			"code":  "already_delivered",
			"error": "Too late to dismiss: the agent has already started on this message.",
		})
	case err == nil && outcome == agentDismissNotFound && !inOutbox:
		c.JSON(http.StatusNotFound, gin.H{"error": "queue message not found"})
	case err == nil:
		h.publishQueueEvent(wid, sid, "dismissed", msgID, "")
		c.Status(http.StatusNoContent)
	case errors.Is(err, errAgentDismissUnsupported):
		// An older agent: the platform will not send the message again,
		// but a copy the agent already holds is out of reach.
		if !inOutbox {
			c.JSON(http.StatusNotFound, gin.H{"error": "queue message not found"})
			return
		}
		h.publishQueueEvent(wid, sid, "dismissed", msgID, "")
		c.JSON(http.StatusAccepted, gin.H{
			"status":  "dismissed",
			"warning": "Removed from the queue. This workspace's agent is too old to withdraw a message it has already received; restart the workspace to update it.",
		})
	default:
		h.logger.Warn("queue dismiss: the pod leg failed", "workspaceID", wid, "sessionID", sid, "messageID", msgID, "error", err.Error())
		if inOutbox {
			h.publishQueueEvent(wid, sid, "dismissed", msgID, "")
		}
		c.JSON(http.StatusBadGateway, gin.H{
			"code":   "agent_unconfirmed",
			"error":  "Removed from the queue, but the agent did not confirm it dropped its copy. Stop the session to make sure it does not run, or dismiss again.",
			"action": "stop",
		})
	}
}

// RetryQueueMessage re-arms a queue entry (the queue UI's retry action).
// Outbox path only.
func (h *ProxyHandler) RetryQueueMessage(c *gin.Context) {
	sid := c.Param("sessionId")
	if err := validateSessionID(sid); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid sessionId: " + err.Error()})
		return
	}
	wid := c.Param("id")
	msgID := c.Param("messageId")
	if msgID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "messageId required"})
		return
	}
	if h.outbox == nil {
		c.JSON(http.StatusNotImplemented, gin.H{"error": "queue retry requires the outbox"})
		return
	}
	// #1627 (review round 1 finding 4): retrying into an archived
	// session would re-arm an entry the delivery pass terminally
	// refuses — the client must learn the send cannot succeed, not a
	// 2xx for a dead letter.
	if h.rejectIfArchived(c, wid, sid) {
		return
	}
	res, held := h.outbox.RetryEntry(c.Request.Context(), wid, sid, msgID)
	switch res {
	case outbox.RetryUpdated:
		c.Status(http.StatusNoContent)
	case outbox.RetryInFlight:
		c.JSON(http.StatusConflict, gin.H{
			"code":  "delivering",
			"error": "This message is being delivered right now.",
		})
	case outbox.RetryBlocked:
		// The session is wedged behind a delivery (#2761's shape): a
		// retry cannot jump it (the retry is recorded and applies once
		// the session frees). Stop frees the session
		// (tsk-ember-pelican-supports escalates a Stop the stuck turn
		// ignores).
		c.JSON(http.StatusConflict, gin.H{
			"code":       "session_stuck",
			"error":      fmt.Sprintf("The session is stuck: a delivery has held it for %s. Stop the session first, then retry.", held.Round(time.Second)),
			"action":     "stop",
			"stuckForMs": held.Milliseconds(),
		})
	case outbox.RetryQueued:
		// Another message is being delivered: the retry applies the
		// moment it finishes.
		c.JSON(http.StatusAccepted, gin.H{
			"status":  "queued",
			"message": "Will retry as soon as the message ahead of it is delivered.",
		})
	case outbox.RetryBusy:
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "the queue store is unavailable; retry shortly"})
	default:
		c.JSON(http.StatusNotFound, gin.H{"error": "queue message not found (already delivered or dismissed)"})
	}
}
