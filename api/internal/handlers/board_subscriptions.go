// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// board_subscriptions.go — design 0076 §9: the board-entity
// subscription REST surface (the /api/v1/me/board family —
// entity-agnostic routes, the user-level view R7). The registry
// itself is the backend story's (§4: the guards run in the store);
// this file is the thin identity + rendering adapter:
//
//   - POST /api/v1/me/board/subscriptions {entity, entityId, events?,
//     sessionId} — sessionId is the SUBSCRIBER (phrase or raw, the
//     session_index consult, #1816); the project scope resolves from
//     the entity. Returns the edge row, phrase-rendered.
//   - GET /api/v1/me/board/subscriptions[?sessionId=] — omitted:
//     every edge the caller's boards carry (the user-level view);
//     with sessionId: that session's outbound edges (scoped to the
//     caller's boards — the R7 perimeter).
//   - DELETE /api/v1/me/board/subscriptions/:subId — idempotent
//     (absent/foreign ⇒ 200 {"status":"not_subscribed"}, the
//     unsubscribe_session contract).
//
// The wire vocabulary is entity: task|epic|project ("story" is the
// MCP layer's canonical spelling, mapped there — the REST enum is the
// board's established wire term, design §2).

import (
	"context"
	"net/http"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/shortid"
)

// boardSubscriptions is the registry seam the surface speaks (§4's
// store narrowed for handler testability; *board.SubscriptionStore
// satisfies it).
type boardSubscriptions interface {
	ResolveSubscribeEntity(ctx context.Context, kind, idOrShort string, scope board.SubscriptionScope) (*board.SubscribeEntityInfo, error)
	SubscribeEntity(ctx context.Context, in board.SubscribeInput, info *board.SubscribeEntityInfo) (*board.SubscriptionRow, error)
	UnsubscribeScoped(ctx context.Context, entityKind, entityID, subscriber string, scope board.SubscriptionScope) (bool, error)
	SubscriptionsOfScoped(ctx context.Context, subscriber string, scope board.SubscriptionScope) ([]board.SubscriptionView, error)
	SubscriptionsForUser(ctx context.Context, userID string) ([]board.SubscriptionView, error)
	DeleteSubscriptionScoped(ctx context.Context, subID string, scope board.SubscriptionScope) (bool, error)
}

// subscriberProber is the identity consult seam (the session_index
// reads: phrase resolution + liveness + the subtask exclusion, and
// the read-side phrase rendering) — satisfied by boardPhraseProber
// (the board pool adapter); tests install fakes.
type subscriberProber interface {
	ResolveSubscriberSession(ctx context.Context, workspaceID, ref string) (string, error)
	RenderSubscriberPhrases(ctx context.Context, workspaceID string, raws []string) (map[string]string, []string)
}

// boardPhraseProber adapts the pool to the prober seam (pkg/board's
// free functions over the PhraseQueryer interface).
type boardPhraseProber struct{ q board.PhraseQueryer }

func (p boardPhraseProber) ResolveSubscriberSession(ctx context.Context, workspaceID, ref string) (string, error) {
	return board.ResolveSubscriberSession(ctx, p.q, workspaceID, ref)
}

func (p boardPhraseProber) RenderSubscriberPhrases(ctx context.Context, workspaceID string, raws []string) (map[string]string, []string) {
	return board.RenderSubscriberPhrases(ctx, p.q, workspaceID, raws)
}

// SetBoardSubscriptions installs the registry store + the subscriber
// consult (app wiring — moves with the board routes; nil = the routes
// register but answer 503 "unwired", the presence-store posture). The
// prober rides the board pool (the session_index consult — board-
// adjacent relational state, the phrase_read family).
func (h *BoardHandler) SetBoardSubscriptions(subs boardSubscriptions, pool *pgxpool.Pool) {
	h.boardSubs = subs
	if pool != nil {
		h.boardSubProber = boardPhraseProber{q: pool}
	}
}

// boardSubscriptionScope is the R7 perimeter: the acting user's boards.
func (h *BoardHandler) boardSubscriptionScope(c *gin.Context) board.SubscriptionScope {
	return board.SubscriptionScope{UserID: c.GetString("userID")}
}

// boardSubscriptionRequest is the surface's request DTO: the wire
// enum (task|epic|project), the entity address (short id phrase/UUID
// — the #1663 machinery), the optional per-kind events set, and the
// subscriber (REQUIRED on POST — a wake edge lands in a SESSION; a
// REST caller is a human, and a human is not a wake target).
type boardSubscriptionRequest struct {
	Entity    string   `json:"entity" binding:"required"`
	EntityID  string   `json:"entityId" binding:"required"`
	Events    []string `json:"events"`
	SessionID string   `json:"sessionId"`
}

// canonicalBoardEntity validates the wire enum (case-insensitive) —
// the REST vocabulary is task|epic|project; "story" is the MCP
// layer's canonical spelling and maps THERE (a REST "story" is a loud
// refusal naming the wire term, never a silent coercion).
func canonicalBoardEntity(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case board.SubEntityTask:
		return board.SubEntityTask, nil
	case board.SubEntityEpic:
		return board.SubEntityEpic, nil
	case board.SubEntityProject:
		return board.SubEntityProject, nil
	case "story":
		return "", &board.GuardError{Code: board.GuardSubscriptionKind, Detail: `entity "story" is the MCP tool vocabulary — the REST wire enum is "task" (the board's established wire term for a story); re-send with entity:"task"`}
	default:
		return "", &board.GuardError{Code: board.GuardSubscriptionKind, Detail: strings.TrimSpace(raw) + ` is not one of task|epic|project (the REST wire enum)`}
	}
}

// boardSubsUnavailable is the unwired-store refusal (the presence
// route's posture: construction and route registration move together
// in app.go; a nil store here is a wiring hole, answered loudly).
func (h *BoardHandler) boardSubsUnavailable(c *gin.Context) bool {
	if h.boardSubs == nil || h.boardSubProber == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "board subscriptions unavailable — the subscription registry is not wired in this deployment"})
		return true
	}
	return false
}

// BoardSubscribe arms one edge: binding, the entity resolution (the
// #1663 machinery → did-you-mean, the R7 perimeter on a foreign
// entity), the subscriber resolution (ONE session_index consult:
// liveness + the subtask exclusion), then the store's §4 admission
// (terminal/cap/vocabulary/idempotent upsert) and the phrase-rendered
// row.
func (h *BoardHandler) BoardSubscribe(c *gin.Context) {
	if h.boardSubsUnavailable(c) {
		return
	}
	var req boardSubscriptionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error()})
		return
	}
	kind, kerr := canonicalBoardEntity(req.Entity)
	if kerr != nil {
		renderBoardError(c, kerr)
		return
	}
	// Fast-fail the closed vocabulary before any consult (0071's
	// discipline — no seam traffic on a bad event name).
	if err := board.ValidateSubscriptionEvents(kind, req.Events); err != nil {
		renderBoardError(c, err)
		return
	}
	if strings.TrimSpace(req.SessionID) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "sessionId is required — the subscriber is a session (board wakes land in a session's thread as its next turn); a REST caller is a user, not a wake target", "code": board.GuardInput})
		return
	}
	if shortid.IsRetiredInputForm(req.SessionID) {
		c.JSON(http.StatusBadRequest, sessionIDFormatRetiredBody())
		return
	}
	scope := h.boardSubscriptionScope(c)
	info, ierr := h.boardSubs.ResolveSubscribeEntity(c.Request.Context(), kind, req.EntityID, scope)
	if ierr != nil {
		renderBoardError(c, ierr)
		return
	}
	// The subscriber resolves within the ENTITY's workspace (the
	// project scope the entity carries — the boardBusScope read).
	subscriber, serr := h.boardSubProber.ResolveSubscriberSession(c.Request.Context(), info.WorkspaceID, req.SessionID)
	if serr != nil {
		renderBoardError(c, serr)
		return
	}
	row, rerr := h.boardSubs.SubscribeEntity(c.Request.Context(), board.SubscribeInput{
		EntityKind: kind, EntityID: info.EntityID, Subscriber: subscriber, Events: req.Events,
	}, info)
	if rerr != nil {
		renderBoardError(c, rerr)
		return
	}
	phrases, _ := h.boardSubProber.RenderSubscriberPhrases(c.Request.Context(), info.WorkspaceID, []string{subscriber})
	h.renderBoardSubscription(c, http.StatusOK, board.SubscriptionView{SubscriptionRow: *row, ShortID: info.ShortID},
		phrases[subscriber])
}

// BoardListSubscriptions lists edges: with sessionId, that session's
// outbound edges (the phrase resolves against the caller's boards'
// workspaces — the R7 perimeter binds the view); omitted, every edge
// the caller's boards carry (the user-level view). The rows render
// display addresses + subscriber phrases.
func (h *BoardHandler) BoardListSubscriptions(c *gin.Context) {
	if h.boardSubsUnavailable(c) {
		return
	}
	scope := h.boardSubscriptionScope(c)
	if ref := strings.TrimSpace(c.Query("sessionId")); ref != "" {
		if shortid.IsRetiredInputForm(ref) {
			c.JSON(http.StatusBadRequest, sessionIDFormatRetiredBody())
			return
		}
		// Resolve the phrase within the caller's boards' workspaces
		// (a user's boards may target several; the consult is bounded
		// by that distinct set, the first hit wins; a ref no board
		// workspace knows is a 404 with did-you-mean suggestions).
		byProject, perr := h.boardWorkspaceByProject(c)
		if perr != nil {
			renderBoardError(c, perr)
			return
		}
		var subscriber string
		var lastErr error
		for _, ws := range distinctWorkspaceIDs(byProject) {
			raw, serr := h.boardSubProber.ResolveSubscriberSession(c.Request.Context(), ws, ref)
			if serr == nil {
				subscriber = raw
				break
			}
			lastErr = serr
		}
		if subscriber == "" {
			if lastErr != nil {
				renderBoardError(c, lastErr)
			} else {
				c.JSON(http.StatusNotFound, gin.H{"error": "board: session \"" + ref + "\" not found"})
			}
			return
		}
		rows, lerr := h.boardSubs.SubscriptionsOfScoped(c.Request.Context(), subscriber, scope)
		if lerr != nil {
			renderBoardError(c, lerr)
			return
		}
		renderBoardSubscriptionList(c, h.boardSubProber, rows, phraseWorkspaceMap(rows, byProject))
		return
	}
	rows, err := h.boardSubs.SubscriptionsForUser(c.Request.Context(), scope.UserID)
	if err != nil {
		renderBoardError(c, err)
		return
	}
	byProject, perr := h.boardWorkspaceByProject(c)
	if perr != nil {
		renderBoardError(c, perr)
		return
	}
	renderBoardSubscriptionList(c, h.boardSubProber, rows, phraseWorkspaceMap(rows, byProject))
}

// BoardUnsubscribe removes one edge by row id — idempotent (absent or
// foreign ⇒ 200 {"status":"not_subscribed"}, never an error: the
// perimeter never disclosed the row, so its removal reports the same
// clean no-op the unsubscribe_session contract holds).
func (h *BoardHandler) BoardUnsubscribe(c *gin.Context) {
	if h.boardSubsUnavailable(c) {
		return
	}
	removed, err := h.boardSubs.DeleteSubscriptionScoped(c.Request.Context(), c.Param("subId"), h.boardSubscriptionScope(c))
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

// boardWorkspaceByProject maps the caller's board projects to their
// target workspaces (the session-phrase consult's routing table).
func (h *BoardHandler) boardWorkspaceByProject(c *gin.Context) (map[string]string, error) {
	projects, err := h.board.ListProjects(c.Request.Context(), c.GetString("userID"))
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(projects))
	for i := range projects {
		if projects[i].TargetWorkspaceID != "" {
			out[projects[i].ID] = projects[i].TargetWorkspaceID
		}
	}
	return out, nil
}

// distinctWorkspaceIDs renders the map's distinct workspace set,
// sorted (deterministic consult order).
func distinctWorkspaceIDs(byProject map[string]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, ws := range byProject {
		if !seen[ws] {
			seen[ws] = true
			out = append(out, ws)
		}
	}
	sort.Strings(out)
	return out
}

// phraseWorkspaceMap groups the rows' subscribers by the workspace
// their consult needs (the row's project's target workspace — absent
// from the map ⇒ the row renders raw, degraded).
func phraseWorkspaceMap(rows []board.SubscriptionView, byProject map[string]string) map[string][]string {
	out := map[string][]string{}
	for _, row := range rows {
		ws := byProject[row.ProjectID]
		if ws == "" {
			continue
		}
		if _, seen := out[ws]; !seen {
			out[ws] = nil
		}
		if !containsString(out[ws], row.Subscriber) {
			out[ws] = append(out[ws], row.Subscriber)
		}
	}
	return out
}

// boardSubscriptionViewJSON is the surfaced row's wire body (the
// same rendering on both §9 surfaces — REST + the internal seam
// twins): the registry row with the entity's display address and the
// subscriber's phrase. A subscriber the session index does not know
// has the field omitted — the raw harness id the registry stores is
// never emitted (full session ids are retired).
func boardSubscriptionViewJSON(row board.SubscriptionView, subscriberPhrase string) gin.H {
	body := gin.H{
		"id":          row.ID,
		"project_id":  row.ProjectID,
		"entity_kind": row.EntityKind,
		"entity_id":   row.EntityID,
		"short_id":    row.ShortID,
		"events":      eventsOrEmpty(row.Events),
		"created_at":  row.CreatedAt,
	}
	if phrase := strings.TrimSpace(subscriberPhrase); phrase != "" && phrase != row.Subscriber {
		body["subscriber"] = phrase
	}
	return body
}

// BoardSubscriptionWireKeysForTest lists every key the subscription row
// renderers can emit (a registered subscriber's full row, plus the POST
// response's status) — the OpenAPI
// parity pin (api/internal/server) checks them against the spec.
func BoardSubscriptionWireKeysForTest() []string {
	body := boardSubscriptionViewJSON(board.SubscriptionView{SubscriptionRow: board.SubscriptionRow{Subscriber: "ses_x"}}, "amber-falcon-glides")
	body["status"] = "subscribed" // the POST response's shape (renderBoardSubscription)
	keys := make([]string, 0, len(body))
	for k := range body {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// renderBoardSubscriptionList renders the surfaced rows with the
// subscriber phrases rendered — ONE consult per DISTINCT workspace the
// rows span (bounded: the caller's board workspaces); a session the
// index does not know has its subscriber field omitted.
func renderBoardSubscriptionList(c *gin.Context, prober subscriberProber, rows []board.SubscriptionView, byWorkspace map[string][]string) {
	phrases := map[string]string{}
	for ws, raws := range byWorkspace {
		p, _ := prober.RenderSubscriberPhrases(c.Request.Context(), ws, raws)
		for raw, phrase := range p {
			phrases[raw] = phrase
		}
	}
	out := make([]gin.H, 0, len(rows))
	for _, row := range rows {
		out = append(out, boardSubscriptionViewJSON(row, phrases[row.Subscriber]))
	}
	c.JSON(http.StatusOK, gin.H{"count": len(out), "subscriptions": out})
}

// renderBoardSubscription renders one armed edge (the POST responses
// on both surfaces): the row with the entity's display address and
// the subscriber's phrase (omitted when the index does not know it).
func (h *BoardHandler) renderBoardSubscription(c *gin.Context, status int, row board.SubscriptionView, subscriberPhrase string) {
	body := boardSubscriptionViewJSON(row, subscriberPhrase)
	body["status"] = "subscribed"
	c.JSON(status, body)
}

// eventsOrEmpty marshals the events set as [] never null.
func eventsOrEmpty(events []string) []string {
	if events == nil {
		return []string{}
	}
	return events
}

// containsString is the tiny membership probe (the small sets the
// degrade flags and phrase groups ride on).
func containsString(set []string, v string) bool {
	for _, s := range set {
		if s == v {
			return true
		}
	}
	return false
}
