// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"k8s.io/client-go/kubernetes"

	"github.com/lenaxia/llmsafespaces/api/internal/services/sessionindex"
	"github.com/lenaxia/llmsafespaces/pkg/interfaces"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// podSessionRegistry is the registration surface the endpoints below
// ride (production: the session registry, *sessionindex.Service — the
// single row-birth owner, design 0066 §4.2 rule 1: agentd reads or
// replicates, never mints; session anti-entropy ID1: Create is the one
// birth path).
type podSessionRegistry interface {
	Create(ctx context.Context, workspaceID, sessionID string, birth types.SessionBirth) (string, error)
}

// podSessionRegistryLister feeds the boot/on-miss replica pulls.
type podSessionRegistryLister interface {
	ListSessionIndex(ctx context.Context, workspaceID string) ([]types.SessionListItem, error)
}

// PodSessionRegistryHandler exposes the short-id registry to THIS
// workspace's agentd over the pod-identity auth contract — identical
// to PodSessionArchiveHandler: TokenReview, SA name/namespace bound
// to the workspace, owner resolved server-side. agentd is a REPLICA:
// it pulls the mapping (boot + on-miss) and asks the control plane to
// register freshly created sessions; it never writes mappings.
type PodSessionRegistryHandler struct {
	tokenReviewer     TokenReviewer
	lookup            bootstrapWorkspaceLookup
	registry          podSessionRegistry
	lister            podSessionRegistryLister
	probe             func(ctx context.Context, workspaceID, sessionID string) sessionindex.AdoptProbeResult
	expectedNamespace string
	logger            interfaces.LoggerInterface

	// Tombstoned refusals of the current summary window (noteTombstoned).
	tombstonedMu      sync.Mutex
	tombstonedCount   int
	tombstonedArmed   bool
	tombstonedAfterFn func(d time.Duration, f func()) // nil = time.AfterFunc
}

// tombstonedSummaryWindow is the summary window of the tombstoned
// refusals: each refusal logs at debug, and one info line per window
// carries the window's count.
const tombstonedSummaryWindow = time.Minute

// registerTombstonedReason is the typed reason on the 410 a register of
// a deleted (tombstoned) session answers. agentd keys on it to drop the
// id for good instead of retrying.
const registerTombstonedReason = "tombstoned"

// NewPodSessionRegistryHandler constructs the handler; the
// FromClientset variant wraps the shared TokenReview clientset.
func NewPodSessionRegistryHandler(reviewer TokenReviewer, lookup bootstrapWorkspaceLookup, registry podSessionRegistry, lister podSessionRegistryLister, expectedNamespace string) *PodSessionRegistryHandler {
	return &PodSessionRegistryHandler{
		tokenReviewer:     reviewer,
		lookup:            lookup,
		registry:          registry,
		lister:            lister,
		expectedNamespace: expectedNamespace,
	}
}

// SetSessionProbe wires the by-id harness probe the register endpoint
// runs before the birth (ID1): it supplies the session's parent, so a
// subagent row the pod registers is born linked (never counted as
// top-level), and refuses an id the harness definitively does not hold.
// Nil keeps the pod's report as the only evidence (parentless birth).
func (h *PodSessionRegistryHandler) SetSessionProbe(p func(ctx context.Context, workspaceID, sessionID string) sessionindex.AdoptProbeResult) {
	h.probe = p
}

// NewPodSessionRegistryHandlerFromClientset is the production constructor.
func NewPodSessionRegistryHandlerFromClientset(clientset kubernetes.Interface, lookup bootstrapWorkspaceLookup, registry podSessionRegistry, lister podSessionRegistryLister, expectedNamespace string) *PodSessionRegistryHandler {
	return NewPodSessionRegistryHandler(&k8sTokenReviewer{clientset: clientset}, lookup, registry, lister, expectedNamespace)
}

// SetLogger installs the failure-path logger (pod-bootstrap #407 precedent).
func (h *PodSessionRegistryHandler) SetLogger(l interfaces.LoggerInterface) { h.logger = l }

// HasLogger reports logger wiring (app-level guard).
func (h *PodSessionRegistryHandler) HasLogger() bool { return h.logger != nil }

// List handles GET /internal/v1/session-registry?workspaceID= — the
// agentd replica's boot + on-miss pull: every indexed session of the
// pod's own workspace with its short id (the complete set — #1886
// removed the listing's row cap, so a workspace past 100 rows no
// longer ships a registry blind to its own tail).
func (h *PodSessionRegistryHandler) List(c *gin.Context) {
	workspaceID := c.Query("workspaceID")
	if _, ok := h.resolve(c, workspaceID); !ok {
		return
	}
	if h.lister == nil {
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "session registry unavailable"})
		return
	}
	items, err := h.lister.ListSessionIndex(c.Request.Context(), workspaceID)
	if err != nil {
		if h.logger != nil {
			h.logger.Error("session-registry: list failed", err, "workspaceID", workspaceID)
		}
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "failed to list session registry"})
		return
	}
	// The registry pull feeds the agentd replica's phrase→harness-id
	// mapping: `sessionID` is the CANONICAL harness id (InternalID —
	// the post-#1756 wire `ID` is the phrase and would poison the
	// replica phrase→phrase), `shortID` is the phrase. Rows without a
	// minted phrase stay unknown to the replica until registered —
	// the replica's install rejects an empty short id, so they are
	// skipped here rather than shipped as degenerate entries.
	out := make([]gin.H, 0, len(items))
	for _, it := range items {
		if it.ShortID == "" {
			continue
		}
		out = append(out, gin.H{"sessionID": it.InternalID, "shortID": it.ShortID})
	}
	c.JSON(http.StatusOK, gin.H{"sessions": out})
}

// Register handles POST /internal/v1/session-register — the agentd
// create_session tool's platform half: register (mint-and-persist,
// idempotent) one session of the pod's own workspace and return its
// short id. The harness type is the calling pod's agent — opencode,
// the only live adapter today (design 0066 §4.2).
//
// A session that was deleted (tombstoned) answers 410 Gone with
// {"code":"session_gone","reason":"tombstoned"}: the refusal is final,
// and the caller must not retry it. Other registry failures stay 500.
func (h *PodSessionRegistryHandler) Register(c *gin.Context) {
	var req struct {
		WorkspaceID string `json:"workspaceID"`
		SessionID   string `json:"sessionID"`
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
	if h.registry == nil {
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "session registry unavailable"})
		return
	}
	// ID1: the pod hosts the harness and observed or created the session
	// — its pod-identity-authenticated report is the existence evidence.
	// The by-id probe adds the harness's parent (the pod's emission arm
	// registers subagents too) and refuses an id the harness has lost; an
	// indeterminate probe keeps the pod's report alone.
	birth := types.SessionBirth{Evidence: types.SessionEvidencePod, Harness: "opencode"}
	if h.probe != nil {
		probeCtx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
		res := h.probe(probeCtx, req.WorkspaceID, req.SessionID)
		cancel()
		switch res.Verdict {
		case sessionindex.AdoptGone:
			c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": "session not found in the harness"})
			return
		case sessionindex.AdoptLive:
			birth.Parent = res.Parent
		}
	}
	shortID, err := h.registry.Create(c.Request.Context(), req.WorkspaceID, req.SessionID, birth)
	if errors.Is(err, types.ErrSessionTombstoned) {
		// S4: a deleted session is never re-registered. The refusal is
		// the ghost-cleanup design working, not a server fault; the typed
		// reason tells agentd to stop asking.
		h.noteTombstoned(req.WorkspaceID, req.SessionID)
		c.AbortWithStatusJSON(http.StatusGone, gin.H{
			"code":   "session_gone",
			"reason": registerTombstonedReason,
			"error":  "session deleted",
		})
		return
	}
	if err != nil {
		if h.logger != nil {
			h.logger.Error("session-register: registration failed", err, "workspaceID", req.WorkspaceID, "sessionID", req.SessionID)
		}
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "failed to register session"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"shortID": shortID})
}

// noteTombstoned logs one tombstoned refusal at debug and counts it. The
// first refusal of a window arms a one-shot timer; when it fires, one
// info line carries the window's count (an API restart can see hundreds
// of these; one error line per session was noise). Every window's total
// is logged, including a burst followed by silence, and no goroutine
// outlives an idle handler.
func (h *PodSessionRegistryHandler) noteTombstoned(workspaceID, sessionID string) {
	if h.logger == nil {
		return
	}
	h.logger.Debug("session-register: refused, session is tombstoned", "workspaceID", workspaceID, "sessionID", sessionID)
	h.tombstonedMu.Lock()
	h.tombstonedCount++
	arm := !h.tombstonedArmed
	h.tombstonedArmed = true
	after := h.tombstonedAfterFn
	h.tombstonedMu.Unlock()
	if !arm {
		return
	}
	if after == nil {
		after = func(d time.Duration, f func()) { time.AfterFunc(d, f) }
	}
	after(tombstonedSummaryWindow, h.flushTombstoned)
}

// flushTombstoned logs the window's tombstoned count and closes the window.
func (h *PodSessionRegistryHandler) flushTombstoned() {
	h.tombstonedMu.Lock()
	n := h.tombstonedCount
	h.tombstonedCount = 0
	h.tombstonedArmed = false
	h.tombstonedMu.Unlock()
	if n > 0 && h.logger != nil {
		h.logger.Info("session-register: registrations refused: tombstoned", "count", n, "window", tombstonedSummaryWindow.String())
	}
}

// resolve authenticates the pod and returns the workspace's owner —
// the shared pod-identity contract (TokenReview + SA principal bound
// to this workspace), the PodSessionArchiveHandler.resolve shape.
func (h *PodSessionRegistryHandler) resolve(c *gin.Context, workspaceID string) (string, bool) {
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
			h.logger.Error("session-registry: token review failed", err)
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
			h.logger.Error("session-registry: lookup failed", err, "workspaceID", workspaceID)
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
