// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// notify_glue.go — #2152 (the binding amendment): the ask-notification
// outbox's handler-side seams. Mint at ask-projection time (the live
// InputRequested path AND the whileAway re-present — the inbox's
// recovering-write discipline), clear on resolution (the #2155
// dependency: a resolved ask never re-notifies), ack from the browser
// leg, and the REST observability surface ("attempts + ack state
// observable"). The DELIVERY worker (webhook, digest, TTL escalation)
// is app-level wiring — ask_notify_worker.go — because it needs the
// email/settings/board seams this package does not hold.

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/lenaxia/llmsafespaces/api/internal/services/asknotify"
	"github.com/lenaxia/llmsafespaces/api/internal/services/inbox"
	apitypes "github.com/lenaxia/llmsafespaces/api/internal/types"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// askSummary renders the one-line human summary the notification
// surfaces carry (the native notification's body, the digest's ask
// line, the webhook payload's text).
func askSummary(kind, question, permission string, patterns []string) string {
	if kind == asknotify.KindPermission {
		var b strings.Builder
		b.WriteString("Permission request")
		if permission != "" {
			b.WriteString(": " + permission)
		}
		if len(patterns) > 0 {
			b.WriteString(" (" + strings.Join(patterns, ", ") + ")")
		}
		return b.String()
	}
	if question != "" {
		return question
	}
	return "Question from a session"
}

// notifyMintAsk mints the durable notification record at ask-projection
// time. Failures never block the primary path (the snapshot re-presents
// re-mint — deduped) but are logged: a silent outbox is a silent #2152
// regression.
func (h *ProxyHandler) notifyMintAsk(ctx context.Context, workspaceID string, req *abiv1.InputRequest) {
	if h.askNotify == nil || req == nil || req.GetId() == "" || req.GetSessionId() == "" {
		return
	}
	kind := asknotify.KindQuestion
	if req.GetKind() == abiv1.InputKind_INPUT_KIND_PERMISSION {
		kind = asknotify.KindPermission
	}
	rec := asknotify.Record{
		ID:        req.GetId(),
		SessionID: req.GetSessionId(),
		Kind:      kind,
		Status:    asknotify.StatusPending,
		Summary:   askSummary(kind, req.GetQuestion(), req.GetPermission(), req.GetPatterns()),
		CreatedAt: nowUTC(),
	}
	if _, err := h.askNotify.Mint(ctx, workspaceID, rec); err != nil {
		h.logger.Warn("asknotify mint failed", "error", err, "workspace", workspaceID, "ask", req.GetId())
	}
}

// notifyMintAskFromRecord is the snapshot-path sibling (the whileAway
// re-present): the recovering mint under droppable events — deduped by
// ask ID, so the re-present of a live ask is a no-op and the FIRST
// presentation after a failed live mint is the repair.
func (h *ProxyHandler) notifyMintAskFromRecord(ctx context.Context, workspaceID string, rec inbox.Record) {
	if h.askNotify == nil || rec.ID == "" || rec.SessionID == "" {
		return
	}
	kind := asknotify.KindQuestion
	if rec.Kind == inbox.KindPermission {
		kind = asknotify.KindPermission
	}
	mint := asknotify.Record{
		ID:        rec.ID,
		SessionID: rec.SessionID,
		Kind:      kind,
		Status:    asknotify.StatusPending,
		Summary:   askSummary(kind, rec.Question, rec.Permission, rec.Patterns),
		CreatedAt: nowUTC(),
	}
	if _, err := h.askNotify.Mint(ctx, workspaceID, mint); err != nil {
		h.logger.Warn("asknotify snapshot mint failed", "error", err, "workspace", workspaceID, "ask", rec.ID)
	}
}

// notifyAskResolved clears the notification record on EVERY resolution
// path (the #2155 inbox-terminalization dependency: resolved asks must
// clear, or the outbox lies). Idempotent — the terminal Lua scripts
// no-op on absent and already-terminal records, so the bridge's
// InputResolved racing the API edge's publishInputResolved is safe.
func (h *ProxyHandler) notifyAskResolved(ctx context.Context, workspaceID, sessionID, askID string) {
	if h.askNotify == nil || workspaceID == "" || askID == "" {
		return
	}
	if _, err := h.askNotify.Resolve(ctx, workspaceID, askID); err != nil {
		h.logger.Warn("asknotify resolve failed", "error", err, "workspace", workspaceID, "ask", askID)
	}
}

// terminalizeAskOnBridgeResolution is the #2155 fix proper: the
// harness-side ask resolution (usageBridge.InputResolved — the SSE
// publish seam for pod-originated answers, deny-bounded answers, and
// resolve-by-absence) previously terminalized NOTHING — no inbox call,
// no outbox call — leaving PENDING records that re-presented as
// whileAway zombies for 24h. The bridge now terminalizes the inbox
// record (answered) AND clears the notification record. Both writes
// are idempotent no-ops when another path already terminalized.
func (h *ProxyHandler) terminalizeAskOnBridgeResolution(ctx context.Context, workspaceID, sessionID, askID string) {
	if askID == "" {
		return
	}
	if h.inbox != nil && sessionID != "" {
		if err := h.inbox.Resolve(ctx, workspaceID, sessionID, askID, inbox.StatusAnswered); err != nil {
			h.logger.Warn("bridge resolution: inbox terminalize failed", "error", err, "workspace", workspaceID, "ask", askID)
		}
	}
	h.notifyAskResolved(ctx, workspaceID, sessionID, askID)
}

// ListAskNotifications is the observability surface (GET
// /workspaces/:id/notifications): every notification record inside the
// retention window with its per-channel delivery ledger — the
// acceptance shape's "attempts + ack state observable".
func (h *ProxyHandler) ListAskNotifications(c *gin.Context) {
	workspaceID := c.Param("id")
	if workspaceID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "workspace ID required"})
		return
	}
	if h.askNotify == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "ask notifications not configured"})
		return
	}
	records, err := h.askNotify.List(c.Request.Context(), workspaceID)
	if err != nil {
		h.logger.Warn("asknotify list failed", "error", err, "workspace", workspaceID)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "notification list failed"})
		return
	}
	if records == nil {
		records = []asknotify.Record{}
	}
	c.JSON(http.StatusOK, gin.H{"notifications": records})
}

// AckAskNotification is the browser channel's ack (POST
// /workspaces/:id/notifications/:askID/ack): the connected tab
// confirmed the ask rendered. When every channel carries an ack the
// record terminalizes as acked (cleared). Idempotent — a re-ack on a
// terminal record is a no-op.
func (h *ProxyHandler) AckAskNotification(c *gin.Context) {
	workspaceID := c.Param("id")
	askID := c.Param("askID")
	if workspaceID == "" || askID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "workspace and ask IDs required"})
		return
	}
	if h.askNotify == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "ask notifications not configured"})
		return
	}
	done, err := h.askNotify.Ack(c.Request.Context(), workspaceID, askID, asknotify.ChannelBrowser)
	if err != nil {
		h.logger.Warn("asknotify ack failed", "error", err, "workspace", workspaceID, "ask", askID)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "notification ack failed"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"acked": true, "cleared": done})
}

// PublishAskNotifyEscalation is the LOUD leg (#2152's "never a silent
// drop"): an undeliverable notification past TTL surfaces on the D6
// alert surfaces — the SSE workspace.alert event (connected tabs) and
// the persisted session_alerts row (the badge + reconnect surface,
// facts carrying the ask and the channel ledger so the escalation
// names WHAT failed to reach the human). Called by the app-level
// delivery worker's expiry arm; one call per record (the store's
// terminal flip dedups — a replayed pass cannot re-escalate).
func (h *ProxyHandler) PublishAskNotifyEscalation(workspaceID string, rec asknotify.Record) {
	if workspaceID == "" {
		return
	}
	age := time.Since(rec.CreatedAt).Round(time.Second).Seconds()
	h.publishWorkspaceAndUserEvent(workspaceID, apitypes.WorkspaceSSEEvent{
		Type:      "workspace.alert",
		SessionID: rec.SessionID,
		Status:    "notify_undeliverable",
		Data: map[string]any{
			"alert":       "notify_undeliverable",
			"ask_id":      rec.ID,
			"kind":        rec.Kind,
			"age_seconds": age,
		},
	})
	if h.sessionAlerts != nil {
		facts := map[string]string{
			"ask_id":  rec.ID,
			"kind":    rec.Kind,
			"summary": rec.Summary,
		}
		for name, ch := range rec.Channels {
			if ch != nil && !ch.Delivered {
				facts["undelivered_"+name] = fmt.Sprintf("attempts=%d last_error=%q", ch.Attempts, ch.LastError)
			}
		}
		if br := rec.Channels[asknotify.ChannelBrowser]; br == nil || !br.Acked {
			facts["undelivered_browser"] = "no tab ever confirmed the ask render"
		}
		h.sessionAlerts.RecordTaskAlert(workspaceID, rec.SessionID, "notify_undeliverable", int(age), facts)
	}
}
