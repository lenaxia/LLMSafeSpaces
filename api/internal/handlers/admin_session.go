// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	apitypes "github.com/lenaxia/llmsafespaces/api/internal/types"
	pkginterfaces "github.com/lenaxia/llmsafespaces/pkg/interfaces"
)

// AdminSessionHandler serves admin-only session recovery endpoints.
//
// ForceAbortSession stops a session that is stuck. It first asks the
// workspace's agentd to force the stop (tsk-ember-pelican-supports):
// an Act interrupt with force set, which on pi kills the session's
// agent process at once and clears agentd's live state for the session
// (opencode answers it with its normal abort). Then it clears the
// ProxyHandler's active-session marker (wsstate.Store.activeSess) and
// publishes "aborted", the local cleanup half of
// ProxyHandler.DeleteSession (proxy_handlers.go DeleteSession
// (post-delete side effects)) plus an audit-log row.
//
// When agentd cannot be reached (the pod was deleted or is
// unreachable — the case this endpoint was first built for) or its
// stop fails, the marker-only clear still runs, and the response says
// so (outcome "marker_only"): the busy marker is cleared, the agent
// may still be running.
//
// The session-index DB row is deliberately NOT cleaned: force-abort clears
// only the stuck state, not the session itself. DeleteWorkspace already
// does not clean session_index rows (pre-existing pattern).
//
// Audit-log failure is non-fatal: the force-abort succeeds even if the DB
// INSERT fails, because incident recovery must not be blocked by a DB hiccup
// (differs from AdminDiscardDLQ which returns 500 on audit failure — that
// operation is not incident-recovery-critical).
type AdminSessionHandler struct {
	proxyHandler *ProxyHandler
	db           *sql.DB
	logger       pkginterfaces.LoggerInterface
}

func NewAdminSessionHandler(proxy *ProxyHandler, db *sql.DB, logger pkginterfaces.LoggerInterface) *AdminSessionHandler {
	return &AdminSessionHandler{proxyHandler: proxy, db: db, logger: logger}
}

func (h *AdminSessionHandler) ForceAbortSession(c *gin.Context) {
	workspaceID := c.Param("workspaceId")
	sessionID := c.Param("sessionId")

	if err := validateSessionID(sessionID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid sessionId: " + err.Error()})
		return
	}
	if workspaceID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "workspaceId required"})
		return
	}

	agentOutcome, agentDetail, agentStopped := h.forceStopInAgent(c.Request.Context(), workspaceID, sessionID)

	if !agentStopped && !h.proxyHandler.isSessionActive(c.Request.Context(), workspaceID, sessionID) {
		body := gin.H{
			"error":       "session is not currently active (nothing to abort)",
			"sessionId":   sessionID,
			"workspaceId": workspaceID,
		}
		// Design 0066 §4.6: not-found-class verdicts carry the
		// did-you-mean payload (omitted when nothing scores).
		if s := h.proxyHandler.sessionSuggestions(c, workspaceID, sessionID); len(s) > 0 {
			body["suggestions"] = s
		}
		c.JSON(http.StatusNotFound, body)
		return
	}

	h.proxyHandler.removeActiveSession(c.Request.Context(), workspaceID, sessionID)

	// #786: aborted must reach the USER stream too (the activity
	// provider's stream) so the busy indicator clears in every open tab.
	// #1817 piece 3: the clear is keyed by the PHRASE so it matches the
	// phrase-keyed busy flip (a harness-keyed clear would never clear a
	// phrase-keyed latch — the lifecycle half of the stuck-busy).
	evt := apitypes.WorkspaceSSEEvent{
		Type:      "session.status",
		SessionID: sessionID,
		Status:    "aborted",
	}
	h.proxyHandler.translateSessionIDToPhrase(c.Request.Context(), workspaceID, &evt)
	h.proxyHandler.publishWorkspaceAndUserEvent(workspaceID, evt)

	actorID, _ := extractAuth(c)
	h.logAudit(c.Request.Context(), actorID, workspaceID, sessionID)

	h.logger.Info("admin force-aborted stuck session",
		"workspaceID", workspaceID, "sessionID", sessionID, "actor", actorID,
		"outcome", agentOutcome, "detail", agentDetail)

	c.JSON(http.StatusOK, gin.H{
		"aborted":     true,
		"sessionId":   sessionID,
		"workspaceId": workspaceID,
		"outcome":     agentOutcome,
		"detail":      agentDetail,
	})
}

// forceStopInAgent asks the workspace's agentd to force the stop. It
// reports the outcome name and the user-facing detail, and whether
// agentd actually stopped the session (false: the marker-only
// fallback is all that happens).
func (h *AdminSessionHandler) forceStopInAgent(ctx context.Context, workspaceID, sessionID string) (outcome, detail string, stopped bool) {
	if !h.proxyHandler.agentdTerminus.Load() {
		return stopOutcomeMarkerOnly, "the agent stop path is not enabled on this deployment: cleared the busy marker only", false
	}
	res, err := h.proxyHandler.actSessionAction(ctx, workspaceID, sessionID, map[string]any{
		"interrupt": map[string]any{"reason": "INTERRUPT_REASON_ADMIN", "force": true},
	})
	if err != nil {
		var cce *connectCodeError
		if errors.As(err, &cce) {
			h.logger.Warn("admin force-abort: agentd's forced stop failed; clearing the busy marker only",
				"workspaceID", workspaceID, "sessionID", sessionID, "error", err.Error())
			return stopOutcomeMarkerOnly, "agent error (" + cce.msg + "): cleared the busy marker only", false
		}
		h.logger.Warn("admin force-abort: agentd unreachable; clearing the busy marker only",
			"workspaceID", workspaceID, "sessionID", sessionID, "error", err.Error())
		return stopOutcomeMarkerOnly, "agent unreachable: cleared the busy marker only", false
	}
	outcome, detail = stopOutcomeReport(res.GetInterrupt(), true)
	return outcome, detail, true
}

func (h *AdminSessionHandler) logAudit(ctx context.Context, actorID, workspaceID, sessionID string) {
	if h.db == nil {
		return
	}
	metadata, err := json.Marshal(map[string]string{
		"workspaceId": workspaceID,
		"source":      "admin_force_abort",
	})
	if err != nil {
		h.logger.Error("failed to marshal audit metadata", err,
			"workspaceID", workspaceID, "sessionID", sessionID)
		return
	}
	if _, err := h.db.ExecContext(ctx,
		`INSERT INTO audit_log (actor_id, domain, action, target_id, metadata)
		 VALUES ($1, 'admin', 'session_force_abort', $2, $3)`,
		actorID, sessionID, string(metadata)); err != nil {
		h.logger.Error("failed to write audit log for session force-abort", err,
			"workspaceID", workspaceID, "sessionID", sessionID)
	}
}
