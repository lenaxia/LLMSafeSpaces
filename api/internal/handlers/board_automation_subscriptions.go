// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// board_automation_subscriptions.go — design 0076 §9's internal
// automation seam twins: the pod-identity routes the agentd MCP tools
// speak (SA token + the sessionId query param, the BoardManagerList-
// Tasks wire shape). Same registry, same §4 guards, same rendering as
// the user surface — the perimeter is the POD's workspace (the
// structural binding every board seam route carries), and the
// subscriber arrives as the wire's sessionId (phrase or raw, resolved
// through the ONE session_index consult; the agentd resolves the
// caller's injected identity before the wire, the platform
// re-attests — belt and suspenders, 0071's posture).
//
// Routes (registered under HasBoard, beside the manager set):
//
//	POST   /internal/v1/automation/board/subscriptions            — subscribe
//	GET    /internal/v1/automation/board/subscriptions?sessionId= — list that session's edges
//	DELETE /internal/v1/automation/board/subscriptions?entity=&entityId= — unsubscribe by entity (the MCP leg's one wire call)
//	DELETE /internal/v1/automation/board/subscriptions/:subId     — unsubscribe by row id (the user surface's twin)

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/shortid"
)

// SetBoardSubscriptions installs the registry store + the subscriber
// consult on the pod automation seam (app wiring, beside
// SetBoardService — construction and route registration move
// together; the routes answer 503 unwired without it).
func (h *PodAutomationHandler) SetBoardSubscriptions(subs boardSubscriptions, pool *pgxpool.Pool) {
	h.boardSubs = subs
	if pool != nil {
		h.boardSubProber = boardPhraseProber{q: pool}
	}
}

// boardSubsUnavailable is the pod seam's unwired refusal.
func (h *PodAutomationHandler) boardSubsUnavailable(c *gin.Context) bool {
	if h.boardSubs == nil || h.boardSubProber == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "board subscriptions unavailable — the subscription registry is not wired in this deployment"})
		return true
	}
	return false
}

// BoardSubscribe is the POST twin: {entity, entityId, events?} ride
// the body verbatim (the agentd's boardManagerPost stamps workspaceID
// + sessionId into it — "sessionId riding the wire"); the subscriber
// resolves within the pod's workspace, then the §4 admission and the
// phrase-rendered row.
func (h *PodAutomationHandler) BoardSubscribe(c *gin.Context) {
	if h.boardSubsUnavailable(c) {
		return
	}
	raw, workspaceID, _, sessionID, ok := h.resolveManager(c)
	if !ok {
		return
	}
	var req struct {
		Entity   string   `json:"entity"`
		EntityID string   `json:"entityId"`
		Events   []string `json:"events"`
		// sessionId may ride the body (boardManagerPost's stamp) —
		// boardSessionID reads query first, exact body key second.
	}
	if !bindBoardBody(c, raw, &req) {
		return
	}
	kind, kerr := canonicalBoardEntity(req.Entity)
	if kerr != nil {
		renderBoardError(c, kerr)
		return
	}
	if err := board.ValidateSubscriptionEvents(kind, req.Events); err != nil {
		renderBoardError(c, err)
		return
	}
	subscriber := boardSessionID(c, raw)
	if strings.TrimSpace(subscriber) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "sessionId is required — the subscriber is a session; the MCP caller's identity rides the wire as sessionId", "code": board.GuardInput})
		return
	}
	subscriber, serr := h.boardSubProber.ResolveSubscriberSession(c.Request.Context(), workspaceID, subscriber)
	if serr != nil {
		renderBoardError(c, serr)
		return
	}
	scope := board.SubscriptionScope{WorkspaceID: workspaceID}
	info, ierr := h.boardSubs.ResolveSubscribeEntity(c.Request.Context(), kind, req.EntityID, scope)
	if ierr != nil {
		renderBoardError(c, ierr)
		return
	}
	row, rerr := h.boardSubs.SubscribeEntity(c.Request.Context(), board.SubscribeInput{
		EntityKind: kind, EntityID: info.EntityID, Subscriber: subscriber, Events: req.Events,
	}, info)
	if rerr != nil {
		renderBoardError(c, rerr)
		return
	}
	phrases, _ := h.boardSubProber.RenderSubscriberPhrases(c.Request.Context(), workspaceID, []string{subscriber})
	h.renderPodSubscription(c, board.SubscriptionView{SubscriptionRow: *row, ShortID: info.ShortID}, phrases[subscriber], sessionID)
}

// BoardListSubscriptions is the GET twin: that session's outbound
// board edges within the pod's workspace (list_subscriptions' ONE
// internal-seam consult feeds on this). sessionId is REQUIRED — the
// consult is subscriber-addressed by construction.
func (h *PodAutomationHandler) BoardListSubscriptions(c *gin.Context) {
	if h.boardSubsUnavailable(c) {
		return
	}
	_, workspaceID, _, _, ok := h.resolveManager(c)
	if !ok {
		return
	}
	ref := strings.TrimSpace(c.Query("sessionId"))
	if ref == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "sessionId query parameter is required — the listing is subscriber-addressed (list_subscriptions consults it per caller)", "code": board.GuardInput})
		return
	}
	subscriber, serr := h.boardSubProber.ResolveSubscriberSession(c.Request.Context(), workspaceID, ref)
	if serr != nil {
		renderBoardError(c, serr)
		return
	}
	rows, lerr := h.boardSubs.SubscriptionsOfScoped(c.Request.Context(), subscriber, board.SubscriptionScope{WorkspaceID: workspaceID})
	if lerr != nil {
		renderBoardError(c, lerr)
		return
	}
	// The pod's workspace is the one consult scope for every row here
	// (the structural binding — one bounded consult, not per row).
	byWorkspace := map[string][]string{workspaceID: nil}
	for _, row := range rows {
		if !containsString(byWorkspace[workspaceID], row.Subscriber) {
			byWorkspace[workspaceID] = append(byWorkspace[workspaceID], row.Subscriber)
		}
	}
	renderBoardSubscriptionList(c, h.boardSubProber, rows, byWorkspace)
}

// BoardUnsubscribeByEntity is the entity-addressed DELETE — the MCP
// unsubscribe_board leg's ONE wire call ({entity, entityId} ride the
// query, the BoardRemoveDependency shape). Idempotent: absent or
// foreign ⇒ {"status":"not_subscribed"}.
func (h *PodAutomationHandler) BoardUnsubscribeByEntity(c *gin.Context) {
	if h.boardSubsUnavailable(c) {
		return
	}
	_, workspaceID, _, _, ok := h.resolveManager(c)
	if !ok {
		return
	}
	kind, kerr := canonicalBoardEntity(c.Query("entity"))
	if kerr != nil {
		renderBoardError(c, kerr)
		return
	}
	entityID := strings.TrimSpace(c.Query("entityId"))
	if entityID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "entityId query parameter is required", "code": board.GuardInput})
		return
	}
	ref := strings.TrimSpace(c.Query("sessionId"))
	if ref == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "sessionId query parameter is required — the edge removed is the caller's own", "code": board.GuardInput})
		return
	}
	subscriber, serr := h.boardSubProber.ResolveSubscriberSession(c.Request.Context(), workspaceID, ref)
	if serr != nil {
		renderBoardError(c, serr)
		return
	}
	removed, err := h.boardSubs.UnsubscribeScoped(c.Request.Context(), kind, entityID, subscriber, board.SubscriptionScope{WorkspaceID: workspaceID})
	if err != nil {
		renderBoardError(c, err)
		return
	}
	status := "unsubscribed"
	if !removed {
		status = "not_subscribed"
	}
	c.JSON(http.StatusOK, gin.H{"status": status})
}

// BoardUnsubscribeByID is the row-id-addressed DELETE (the user
// surface's twin). Idempotent: absent or foreign ⇒
// {"status":"not_subscribed"}.
func (h *PodAutomationHandler) BoardUnsubscribeByID(c *gin.Context) {
	if h.boardSubsUnavailable(c) {
		return
	}
	_, workspaceID, _, _, ok := h.resolveManager(c)
	if !ok {
		return
	}
	removed, err := h.boardSubs.DeleteSubscriptionScoped(c.Request.Context(), c.Param("subId"), board.SubscriptionScope{WorkspaceID: workspaceID})
	if err != nil {
		renderBoardError(c, err)
		return
	}
	status := "unsubscribed"
	if !removed {
		status = "not_subscribed"
	}
	c.JSON(http.StatusOK, gin.H{"status": status})
}

// renderPodSubscription renders the armed row with the audit
// attribution (the caller session the wire carried — empty when the
// caller was unattributed, the manager seam's never-a-refusal
// posture; the SUBSCRIBER is the resolved session, which the seam
// DID refuse to guess).
func (h *PodAutomationHandler) renderPodSubscription(c *gin.Context, row board.SubscriptionView, subscriberPhrase string, attribSessionID string) {
	body := boardSubscriptionViewJSON(row, subscriberPhrase)
	body["status"] = "subscribed"
	// The attribution is the wire's (raw) caller identity: it renders
	// only as a phrase — the subscriber's own when they are the same
	// session — never as a raw harness id.
	switch attrib := strings.TrimSpace(attribSessionID); {
	case attrib == "":
	case shortid.IsShortIDForm(attrib):
		body["attributed_session"] = shortid.Normalize(attrib)
	case attrib == row.Subscriber && strings.TrimSpace(subscriberPhrase) != "":
		body["attributed_session"] = strings.TrimSpace(subscriberPhrase)
	}
	c.JSON(http.StatusOK, body)
}
