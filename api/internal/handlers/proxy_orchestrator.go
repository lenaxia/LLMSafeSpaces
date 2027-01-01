// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// proxy_orchestrator.go — the workspace orchestrator pointer's HTTP and
// lifecycle half (tsk-junior-henna-wounds; spec/tla/WorkspaceOrchestrator.tla).
// The pointer itself and its rules live in services/orchestrator; this
// file wires them to the harness (provision, probe), the converge pass,
// the guarded delete/archive and the REST/pod routes.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/lenaxia/llmsafespaces/api/internal/services/orchestrator"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// orchestratorSessionTitle is the provisioned session's title.
const orchestratorSessionTitle = "Orchestrator"

// orchestratorConvergeCadence bounds the converge pass to one run per
// workspace per interval across replicas.
const orchestratorConvergeCadence = 55 * time.Second

// SetOrchestrator wires the pointer service and gives it this handler's
// harness provisioner and by-key prober.
func (h *ProxyHandler) SetOrchestrator(s *orchestrator.Service) {
	h.orch = s
	if s != nil {
		s.SetProvisioner(h.provisionOrchestratorSession)
		s.SetProber(h.probeOrchestratorSession)
	}
}

// Orchestrator returns the wired pointer service (nil when unwired).
func (h *ProxyHandler) Orchestrator() *orchestrator.Service { return h.orch }

// provisionOrchestratorSession creates a fresh top-level session on the
// workspace's bound harness and registers it in the session index. The
// workspace must be running (the converge pass only visits Active
// workspaces; replace=fresh needs a reachable harness).
func (h *ProxyHandler) provisionOrchestratorSession(ctx context.Context, workspaceID string) (string, error) {
	var s *session.Session
	var err error
	if h.agentdTerminus.Load() {
		s, err = h.actCreateSession(ctx, workspaceID, orchestratorSessionTitle)
	} else {
		s, err = h.adapter.CreateSession(ctx, "", workspaceID, orchestratorSessionTitle)
	}
	if err != nil {
		return "", err
	}
	if s == nil || s.ID == "" {
		return "", errors.New("create session returned no id")
	}
	if h.sessionIndex != nil {
		// ID1: the registry's Create, with the harness's create response
		// as the existence evidence; the title is an update-only
		// observation on the row just born.
		//nolint:contextcheck // the registration must survive the caller
		if _, cerr := h.sessionIndex.Create(context.Background(), workspaceID, s.ID, types.SessionBirth{
			Evidence: types.SessionEvidenceCreated,
		}); cerr != nil {
			h.logger.Warn("orchestrator: session registry create failed",
				"workspaceID", workspaceID, "sessionID", s.ID, "error", cerr.Error())
		}
		//nolint:contextcheck // the registration must survive the caller
		h.persistSessionMeta(context.Background(), workspaceID, s.ID, orchestratorSessionTitle, "")
	}
	h.recordActivityIfTracked(workspaceID)
	return s.ID, nil
}

// probeOrchestratorSession is the identity plane's by-key probe: only the
// harness's typed not-found is Gone; every other failure is Indeterminate.
func (h *ProxyHandler) probeOrchestratorSession(ctx context.Context, workspaceID, sessionID string) orchestrator.Verdict {
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	alive, err := h.probeSessionAliveByID(pctx, workspaceID, sessionID)
	switch {
	case err == nil && alive:
		return orchestrator.Present
	case err != nil && errors.Is(err, agent.ErrSessionNotFound):
		return orchestrator.Gone
	}
	return orchestrator.Indeterminate
}

// convergeOrchestrators runs the pointer's converge pass for each running
// workspace (the state reconciler's tick).
func (h *ProxyHandler) convergeOrchestrators(workspaceIDs []string) {
	if h.orch == nil {
		return
	}
	for _, id := range workspaceIDs {
		ctx := context.Background()
		if !h.state().ClaimReconcileTurn(ctx, id+"/orchestrator", orchestratorConvergeCadence) {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		out, err := h.orch.Converge(cctx, id)
		cancel()
		if err != nil {
			h.logger.Warn("orchestrator converge failed; the next pass retries",
				"workspaceID", id, "outcome", string(out), "error", err.Error())
			continue
		}
		if out != orchestrator.OutcomeNoop {
			h.logger.Info("orchestrator converge", "workspaceID", id, "outcome", string(out))
		}
	}
}

// RemovalDecision reads the delete/archive decision from the query
// string: successor=<session> or replace=fresh. It writes the 400 and
// returns false on a malformed decision.
func RemovalDecision(c *gin.Context) (orchestrator.Decision, bool) {
	d := orchestrator.Decision{Successor: strings.TrimSpace(c.Query("successor"))}
	switch r := strings.TrimSpace(c.Query("replace")); r {
	case "":
	case "fresh":
		d.ReplaceFresh = true
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "replace must be \"fresh\"", "code": "invalid_replace"})
		return d, false
	}
	if d.Successor != "" && d.ReplaceFresh {
		c.JSON(http.StatusBadRequest, gin.H{"error": "pass successor or replace=fresh, not both", "code": "invalid_decision"})
		return d, false
	}
	return d, true
}

// GuardOrchestratorRemoval runs the guard before a user delete or archive.
// It writes the error response and returns false when the removal must
// not proceed.
func (h *ProxyHandler) GuardOrchestratorRemoval(c *gin.Context, workspaceID, sessionID string, d orchestrator.Decision) bool {
	if h.orch == nil {
		return true
	}
	err := h.orch.GuardRemoval(c.Request.Context(), workspaceID, sessionID, d)
	if err == nil {
		return true
	}
	WriteOrchestratorError(c, err, h.logger.Error)
	return false
}

// WriteOrchestratorError renders a typed pointer error.
func WriteOrchestratorError(c *gin.Context, err error, logErr func(msg string, err error, kv ...any)) {
	var oe *orchestrator.Error
	if !errors.As(err, &oe) {
		if logErr != nil {
			logErr("orchestrator: pointer operation failed", err)
		}
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "orchestrator pointer operation failed"})
		return
	}
	body := gin.H{"error": oe.Error(), "code": oe.Code()}
	status := http.StatusInternalServerError
	switch {
	case errors.Is(oe, orchestrator.ErrNeedsDecision):
		status = http.StatusConflict
		body["error"] = "this session is the workspace orchestrator: pass successor=<session> to hand the role to another session, or replace=fresh to start a new orchestrator session first"
		body["orchestratorSessionId"] = oe.Current
		body["options"] = []string{"successor", "replace=fresh"}
	case errors.Is(oe, orchestrator.ErrChanged):
		status = http.StatusConflict
		body["current"] = oe.Current
	case errors.Is(oe, orchestrator.ErrIneligible):
		status = http.StatusUnprocessableEntity
		body["reason"] = oe.Reason
	case errors.Is(oe, orchestrator.ErrProvision):
		status = http.StatusBadGateway
	case errors.Is(oe, orchestrator.ErrForbidden):
		status = http.StatusForbidden
	}
	c.AbortWithStatusJSON(status, body)
}

// OrchestratorView is the GET body.
type OrchestratorView struct {
	SessionID string     `json:"sessionId,omitempty"`
	ShortID   string     `json:"shortId,omitempty"`
	State     string     `json:"state"` // set | pending | unset
	Note      string     `json:"note,omitempty"`
	ChangedAt *time.Time `json:"changedAt,omitempty"`
	// You is set on the pod route: whether the calling session is it.
	You *bool `json:"you,omitempty"`
}

// OrchestratorViewFor reads the pointer for a GET.
func (h *ProxyHandler) OrchestratorViewFor(ctx context.Context, workspaceID string) (OrchestratorView, error) {
	if h.orch == nil {
		return OrchestratorView{}, errors.New("orchestrator pointer unavailable")
	}
	st, err := h.orch.Get(ctx, workspaceID)
	if err != nil {
		return OrchestratorView{}, err
	}
	v := OrchestratorView{Note: st.Note, ChangedAt: st.ChangedAt}
	switch {
	case !st.Pointer.Valid:
		v.State = "unset"
	case st.Pointer.IsPending():
		v.State = "pending"
	default:
		v.State = "set"
		v.SessionID = st.Pointer.SessionID()
		v.ShortID = h.orch.ShortID(ctx, workspaceID, v.SessionID)
	}
	return v, nil
}

// GetWorkspaceOrchestrator serves GET /workspaces/:id/orchestrator.
func (h *ProxyHandler) GetWorkspaceOrchestrator(c *gin.Context) {
	v, err := h.OrchestratorViewFor(c.Request.Context(), c.Param("id"))
	if err != nil {
		if errors.Is(err, orchestrator.ErrWorkspaceNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "workspace not found"})
			return
		}
		h.logger.Error("orchestrator: read failed", err, "workspaceID", c.Param("id"))
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to read the workspace orchestrator"})
		return
	}
	c.JSON(http.StatusOK, v)
}

// SetWorkspaceOrchestrator serves PUT /workspaces/:id/orchestrator
// {sessionId, expected?} — the owner's session_set_orchestrator.
func (h *ProxyHandler) SetWorkspaceOrchestrator(c *gin.Context) {
	var req struct {
		SessionID string `json:"sessionId"`
		Expected  string `json:"expected"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.SessionID) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "sessionId is required"})
		return
	}
	h.setOrchestrator(c, c.Param("id"), req.SessionID, req.Expected, "")
}

// SetOrchestratorFromPod is the pod-identity route's body: the agentd
// session_set_orchestrator tool. Only the CURRENT orchestrator session
// may move the role from inside the workspace (or any session while the
// pointer is unset/pending); the owner uses the REST route.
func (h *ProxyHandler) SetOrchestratorFromPod(c *gin.Context, workspaceID, sessionRef, expected, caller string) {
	h.setOrchestrator(c, workspaceID, sessionRef, expected, caller)
}

func (h *ProxyHandler) setOrchestrator(c *gin.Context, workspaceID, sessionRef, expected, podCaller string) {
	if h.orch == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "orchestrator pointer unavailable"})
		return
	}
	ctx := c.Request.Context()
	sid, err := h.orch.Resolve(ctx, workspaceID, strings.TrimSpace(sessionRef))
	if err != nil {
		WriteOrchestratorError(c, err, h.logger.Error)
		return
	}
	if sid == "" {
		WriteOrchestratorError(c, &orchestrator.Error{Kind: orchestrator.ErrIneligible, Reason: orchestrator.ReasonNotFound}, nil)
		return
	}
	if podCaller != "" || c.GetBool(podOrchestratorRouteKey) {
		cur, err := h.orch.Current(ctx, workspaceID)
		if err != nil {
			WriteOrchestratorError(c, err, h.logger.Error)
			return
		}
		callerRaw := podCaller
		if podCaller != "" {
			if r, rerr := h.orch.Resolve(ctx, workspaceID, podCaller); rerr == nil && r != "" {
				callerRaw = r
			}
		}
		if cur != "" && callerRaw != cur {
			WriteOrchestratorError(c, &orchestrator.Error{Kind: orchestrator.ErrForbidden,
				Cause: fmt.Errorf("only the current orchestrator session or the workspace owner can move the role")}, nil)
			return
		}
	}
	if err := h.orch.Set(ctx, workspaceID, sid, expected); err != nil {
		WriteOrchestratorError(c, err, h.logger.Error)
		return
	}
	v, err := h.OrchestratorViewFor(ctx, workspaceID)
	if err != nil {
		c.Status(http.StatusNoContent)
		return
	}
	c.JSON(http.StatusOK, v)
}

// podOrchestratorRouteKey marks a pod-identity request (set by the pod
// handler) so an empty caller is never treated as the owner.
const podOrchestratorRouteKey = "lss.podOrchestratorRoute"

// MarkPodOrchestratorRoute flags the request as pod-originated.
func MarkPodOrchestratorRoute(c *gin.Context) { c.Set(podOrchestratorRouteKey, true) }

// orchestratorGuard is one pass's view of the pointer for the ghost
// reap: failClosed protects every row when the pointer can't be read.
type orchestratorGuard struct {
	id         string
	failClosed bool
}

func (g orchestratorGuard) protects(sessionID string) bool {
	return g.failClosed || (g.id != "" && g.id == sessionID)
}

func (h *ProxyHandler) orchestratorID(ctx context.Context, workspaceID string) orchestratorGuard {
	if h.orch == nil {
		return orchestratorGuard{}
	}
	id, err := h.orch.Current(ctx, workspaceID)
	if err != nil && !errors.Is(err, orchestrator.ErrWorkspaceNotFound) {
		return orchestratorGuard{failClosed: true}
	}
	return orchestratorGuard{id: id}
}
