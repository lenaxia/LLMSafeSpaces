// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"k8s.io/client-go/kubernetes"

	apierrors "github.com/lenaxia/llmsafespaces/api/internal/errors"
	"github.com/lenaxia/llmsafespaces/api/internal/services/orchestrator"
	agent "github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/interfaces"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// podSessionArchiver is the workspace-service surface the archive
// endpoint delegates to (production: interfaces.WorkspaceService).
type podSessionArchiver interface {
	SetSessionArchived(ctx context.Context, userID, workspaceID, sessionID string, archived bool) error
}

// podSessionProxyAPI is the proxy surface the delete endpoint rides
// (production: *ProxyHandler). HardDeleteSession is the same flow the
// REST DELETE uses — agent side AND platform index both die.
type podSessionProxyAPI interface {
	HardDeleteSession(ctx context.Context, workspaceID, sessionID string) error
	PublishSessionArchived(workspaceID, sessionID string, archived bool)
}

// podOrchestratorAPI is the orchestrator half of the proxy
// (*ProxyHandler); a proxy without it has no guard and no pointer routes.
type podOrchestratorAPI interface {
	GuardOrchestratorRemoval(c *gin.Context, workspaceID, sessionID string, d orchestrator.Decision) bool
	Orchestrator() *orchestrator.Service
	OrchestratorViewFor(ctx context.Context, workspaceID string) (OrchestratorView, error)
	SetOrchestratorFromPod(c *gin.Context, workspaceID, sessionRef, expected, caller string)
}

func (h *PodSessionArchiveHandler) orch() podOrchestratorAPI {
	o, _ := h.proxy.(podOrchestratorAPI)
	return o
}

// podSessionLister feeds the archived-set read (production: the
// session-index service).
type podSessionLister interface {
	ListByWorkspace(ctx context.Context, workspaceID string) ([]types.SessionListItem, error)
}

// PodSessionArchiveHandler exposes session archive/unarchive, hard
// delete, and the archived set to THIS workspace's agent (the agentd
// MCP tools, #1627) over the pod-identity auth contract — identical to
// PodWorkspaceRenameHandler/PodAutomationHandler: TokenReview, SA
// name/namespace bound to the workspace, owner resolved server-side.
// A compromised pod gains nothing it didn't already have as its
// owner's agent (the owner can archive/delete via REST today).
type PodSessionArchiveHandler struct {
	tokenReviewer     TokenReviewer
	lookup            bootstrapWorkspaceLookup
	archiver          podSessionArchiver
	proxy             podSessionProxyAPI
	lister            podSessionLister
	expectedNamespace string
	logger            interfaces.LoggerInterface
}

// NewPodSessionArchiveHandler constructs the handler; the
// FromClientset variant wraps the shared TokenReview clientset.
func NewPodSessionArchiveHandler(reviewer TokenReviewer, lookup bootstrapWorkspaceLookup, archiver podSessionArchiver, proxy podSessionProxyAPI, lister podSessionLister, expectedNamespace string) *PodSessionArchiveHandler {
	return &PodSessionArchiveHandler{
		tokenReviewer:     reviewer,
		lookup:            lookup,
		archiver:          archiver,
		proxy:             proxy,
		lister:            lister,
		expectedNamespace: expectedNamespace,
	}
}

// NewPodSessionArchiveHandlerFromClientset is the production constructor.
func NewPodSessionArchiveHandlerFromClientset(clientset kubernetes.Interface, lookup bootstrapWorkspaceLookup, archiver podSessionArchiver, proxy podSessionProxyAPI, lister podSessionLister, expectedNamespace string) *PodSessionArchiveHandler {
	return NewPodSessionArchiveHandler(&k8sTokenReviewer{clientset: clientset}, lookup, archiver, proxy, lister, expectedNamespace)
}

// SetLogger installs the failure-path logger (pod-bootstrap #407 precedent).
func (h *PodSessionArchiveHandler) SetLogger(l interfaces.LoggerInterface) { h.logger = l }

// HasLogger reports logger wiring (app-level guard).
func (h *PodSessionArchiveHandler) HasLogger() bool { return h.logger != nil }

// resolve authenticates the pod and returns the workspace ID + owner
// userID. The workspace arrives in-body on the writes and in-query on
// the archived-set read; writes the failure response itself.
func (h *PodSessionArchiveHandler) resolve(c *gin.Context, workspaceID string) (string, bool) {
	token := extractBearerToken(c.GetHeader("Authorization"))
	if token == "" {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "missing authorization"})
		return "", false
	}
	username, err := h.tokenReviewer.Review(c.Request.Context(), token)
	if err != nil {
		if errors.Is(err, errTokenNotAuthenticated) {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "token not authenticated"})
			return "", false
		}
		if h.logger != nil {
			h.logger.Error("session-archive: token review failed", err)
		}
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "token review failed"})
		return "", false
	}
	if exp, hasExp := unverifiedJWTExp(token); hasExp && time.Now().After(exp.Add(jwtExpiryLeeway)) {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "token expired"})
		return "", false
	}
	if workspaceID == "" {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "workspaceID required"})
		return "", false
	}
	saNamespace, saWorkspaceID, principalOK := parseSAPrincipal(username)
	if !principalOK || saWorkspaceID != workspaceID || saNamespace != h.expectedNamespace {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "workspace identity mismatch"})
		return "", false
	}
	ws, err := h.lookup.GetWorkspace(c.Request.Context(), workspaceID)
	if err != nil {
		if h.logger != nil {
			h.logger.Error("session-archive: lookup failed", err, "workspaceID", workspaceID)
		}
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "workspace lookup failed"})
		return "", false
	}
	if ws == nil {
		c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": "workspace not found"})
		return "", false
	}
	return ws.UserID, true
}

// Archive handles POST /internal/v1/session-archive — the agentd
// session_archive MCP tool's platform half.
func (h *PodSessionArchiveHandler) Archive(c *gin.Context) {
	var req struct {
		WorkspaceID string `json:"workspaceID"`
		SessionID   string `json:"sessionID"`
		Archived    *bool  `json:"archived"`
		Successor   string `json:"successor,omitempty"`
		Replace     string `json:"replace,omitempty"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.WorkspaceID == "" || req.SessionID == "" || req.Archived == nil {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "workspaceID, sessionID, and archived (boolean) are required"})
		return
	}
	// The session ID is model-supplied and flows into URL paths on the
	// agent side — the same charset/length/traversal guard the REST
	// surfaces enforce (review r1 finding 2).
	if err := validateSessionID(req.SessionID); err != nil {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "invalid sessionID: " + err.Error()})
		return
	}
	ownerID, ok := h.resolve(c, req.WorkspaceID)
	if !ok {
		return
	}
	if *req.Archived && !h.guardOrchestrator(c, req.WorkspaceID, req.SessionID, req.Successor, req.Replace) {
		return
	}
	if err := h.archiver.SetSessionArchived(c.Request.Context(), ownerID, req.WorkspaceID, req.SessionID, *req.Archived); err != nil {
		var apiErr *apierrors.APIError
		if errors.As(err, &apiErr) {
			c.AbortWithStatusJSON(apiErr.StatusCode(), gin.H{"error": apiErr.Error()})
			return
		}
		if h.logger != nil {
			h.logger.Error("session-archive: set failed", err, "workspaceID", req.WorkspaceID, "sessionID", req.SessionID)
		}
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "failed to set archive state"})
		return
	}
	if h.proxy != nil {
		h.proxy.PublishSessionArchived(req.WorkspaceID, req.SessionID, *req.Archived)
	}
	c.Status(http.StatusNoContent)
}

// Delete handles POST /internal/v1/session-delete — the agentd
// delete_session MCP tool's platform half. HARD DELETE both sides via
// the same flow the REST DELETE rides.
func (h *PodSessionArchiveHandler) Delete(c *gin.Context) {
	var req struct {
		WorkspaceID string `json:"workspaceID"`
		SessionID   string `json:"sessionID"`
		Successor   string `json:"successor,omitempty"`
		Replace     string `json:"replace,omitempty"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.WorkspaceID == "" || req.SessionID == "" {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "workspaceID and sessionID are required"})
		return
	}
	// Same guard as the archive write — the delete path is the stronger
	// mutation and gets the same input discipline.
	if err := validateSessionID(req.SessionID); err != nil {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "invalid sessionID: " + err.Error()})
		return
	}
	if _, ok := h.resolve(c, req.WorkspaceID); !ok {
		return
	}
	if h.proxy == nil {
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "delete unavailable"})
		return
	}
	if !h.guardOrchestrator(c, req.WorkspaceID, req.SessionID, req.Successor, req.Replace) {
		return
	}
	if err := h.proxy.HardDeleteSession(c.Request.Context(), req.WorkspaceID, req.SessionID); err != nil {
		// The absence class renders 404 — #1836's destructive ruling at
		// the session seam (absence ≡ miss ≡ foreign: all three surface
		// as the agent-side not-found verdict, and the route classifies
		// exactly like the Archive route classifies its apiErr). The
		// 404 wire shape is what agentd's isSessionNotFoundErr matches
		// (typed since #2190: the seam wraps that 404 with
		// agent.ErrSessionNotFound);
		// pre-classification every delete error flattened to 502 and a
		// re-submitted batch rendered the permanent absence class as
		// retryable internal_error forever (review r1 F1). Every OTHER
		// failure keeps the honest 502.
		if sessionDeleteAbsent(err) {
			c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": "not found: session " + req.SessionID})
			return
		}
		if h.logger != nil {
			h.logger.Error("session-delete: hard delete failed", err, "workspaceID", req.WorkspaceID, "sessionID", req.SessionID)
		}
		c.AbortWithStatusJSON(http.StatusBadGateway, gin.H{"error": "failed to delete session"})
		return
	}
	c.Status(http.StatusNoContent)
}

// sessionDeleteAbsent reports whether a HardDeleteSession error is the
// agent-side session-not-found verdict — the #1836 absence class:
//   - adapter regime: agent.ErrSessionNotFound is wrapped into the
//     session-route 404 shape (httpSessionError — the #1340
//     definitiveness the read routes carry, extended to the DELETE
//     route by r2: the adapter's DeleteSession originally wrapped only
//     ErrHTTPStatus, leaving this arm dead code in the
//     production-default regime);
//   - Act regime: the connect not_found code rides the error
//     (mapConnectError's 404 class — agentd's opencodeActor maps the
//     harness's HTTP 404 to CodeNotFound).
//
// An absent row (a prior delete landed), a mistyped id, and a foreign
// workspace's id all die at the SAME agent-side 404 — one bare 404 for
// all three is the never-disclose rendering the ruling pins (the
// caller's own ref echoes back; no class information beyond
// not-found). Both arms are pinned against their REAL producers
// (the adapter leg drives the actual Adapter against a 404 harness).
func sessionDeleteAbsent(err error) bool {
	if errors.Is(err, agent.ErrSessionNotFound) {
		return true
	}
	var cce *connectCodeError
	if errors.As(err, &cce) && cce.code == "not_found" {
		return true
	}
	return false
}

// ArchivedSet handles GET /internal/v1/session-archived — the archived
// session IDs of this workspace (the agentd session_metadata annotation
// source).
func (h *PodSessionArchiveHandler) ArchivedSet(c *gin.Context) {
	workspaceID := c.Query("workspaceID")
	if _, ok := h.resolve(c, workspaceID); !ok {
		return
	}
	if h.lister == nil {
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "session index unavailable"})
		return
	}
	items, err := h.lister.ListByWorkspace(c.Request.Context(), workspaceID)
	if err != nil {
		if h.logger != nil {
			h.logger.Error("session-archive: list failed", err, "workspaceID", workspaceID)
		}
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "failed to list sessions"})
		return
	}
	archived := make([]string, 0)
	for _, it := range items {
		if it.Archived {
			// The archived set is consumed by the agentd replica
			// against RAW harness row ids — InternalID, never the
			// post-#1756 wire phrase (it.ID), or the filter never
			// matches and archived sessions leak back into the
			// default session_list (#1735 regression).
			archived = append(archived, it.InternalID)
		}
	}
	c.JSON(http.StatusOK, gin.H{"archived": archived})
}

// guardOrchestrator is the pod twin of the REST guard: removing the
// workspace orchestrator needs successor or replace=fresh
// (tsk-junior-henna-wounds).
func (h *PodSessionArchiveHandler) guardOrchestrator(c *gin.Context, workspaceID, sessionID, successor, replace string) bool {
	o := h.orch()
	if o == nil {
		return true
	}
	d := orchestrator.Decision{Successor: strings.TrimSpace(successor)}
	switch strings.TrimSpace(replace) {
	case "":
	case "fresh":
		d.ReplaceFresh = true
	default:
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "replace must be \"fresh\"", "code": "invalid_replace"})
		return false
	}
	if d.Successor != "" && d.ReplaceFresh {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "pass successor or replace=fresh, not both", "code": "invalid_decision"})
		return false
	}
	return o.GuardOrchestratorRemoval(c, workspaceID, sessionID, d)
}

// GetOrchestrator handles GET /internal/v1/session-orchestrator
// ?workspaceID=&callerSessionID= — the agentd session_get_orchestrator
// tool: the pointer plus whether the calling session is it.
func (h *PodSessionArchiveHandler) GetOrchestrator(c *gin.Context) {
	ws := c.Query("workspaceID")
	if ws == "" {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "workspaceID is required"})
		return
	}
	if _, ok := h.resolve(c, ws); !ok {
		return
	}
	o := h.orch()
	if o == nil || o.Orchestrator() == nil {
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "orchestrator pointer unavailable"})
		return
	}
	v, err := o.OrchestratorViewFor(c.Request.Context(), ws)
	if err != nil {
		if h.logger != nil {
			h.logger.Error("session-orchestrator: read failed", err, "workspaceID", ws)
		}
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "failed to read the workspace orchestrator"})
		return
	}
	if caller := strings.TrimSpace(c.Query("callerSessionID")); caller != "" {
		you := false
		if v.SessionID != "" {
			raw, rerr := o.Orchestrator().Resolve(c.Request.Context(), ws, caller)
			you = caller == v.SessionID || (rerr == nil && raw == v.SessionID)
		}
		v.You = &you
	}
	c.JSON(http.StatusOK, v)
}

// SetOrchestrator handles POST /internal/v1/session-orchestrator
// {workspaceID, sessionID, expected?, callerSessionID} — the agentd
// session_set_orchestrator tool. Only the current orchestrator session
// may move the role from inside the pod.
func (h *PodSessionArchiveHandler) SetOrchestrator(c *gin.Context) {
	var req struct {
		WorkspaceID     string `json:"workspaceID"`
		SessionID       string `json:"sessionID"`
		Expected        string `json:"expected,omitempty"`
		CallerSessionID string `json:"callerSessionID,omitempty"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.WorkspaceID == "" || req.SessionID == "" {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "workspaceID and sessionID are required"})
		return
	}
	if err := validateSessionID(req.SessionID); err != nil {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "invalid sessionID: " + err.Error()})
		return
	}
	if _, ok := h.resolve(c, req.WorkspaceID); !ok {
		return
	}
	o := h.orch()
	if o == nil {
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "orchestrator pointer unavailable"})
		return
	}
	MarkPodOrchestratorRoute(c)
	o.SetOrchestratorFromPod(c, req.WorkspaceID, req.SessionID, req.Expected, req.CallerSessionID)
}
