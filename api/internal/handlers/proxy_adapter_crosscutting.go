// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

const AdapterRetryAfterSec = 10

// workspaceFromContextOrFetch resolves the workspace CRD: the
// context-cached object first (the workspaceRef middleware's stash),
// then the live get. The failure shapes (400 empty id, 500 client,
// 404 not-found) write their own responses and return nil. Shared by
// the adapter resolve and the creation resolve — the readiness and
// connection-slot arms differ per caller and stay with them.
func (h *ProxyHandler) workspaceFromContextOrFetch(c *gin.Context, workspaceID string) (*v1.Workspace, bool) {
	if workspaceID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "workspace ID required"})
		return nil, false
	}

	var workspace *v1.Workspace
	if cached, exists := c.Get("workspace"); exists {
		if sb, ok := cached.(*v1.Workspace); ok {
			workspace = sb
		}
	}
	if workspace != nil {
		return workspace, true
	}

	v1Client, v1Err := h.k8sClient.LlmsafespacesV1()
	if v1Err != nil {
		h.logger.Error("Failed to get LLMSafespacesV1 client", v1Err, "workspaceID", workspaceID)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
		return nil, false
	}
	var err error
	workspace, err = v1Client.Workspaces(h.namespace).Get(c.Request.Context(), workspaceID, metav1.GetOptions{})
	if err != nil {
		h.logger.Error("Failed to get workspace CRD", err, "workspaceID", workspaceID)
		c.JSON(http.StatusNotFound, gin.H{"error": "workspace not found"})
		return nil, false
	}
	return workspace, true
}

// resolveWorkspaceForAdapter performs the workspace-readiness check
// used by every adapter-served route. It fetches
// the workspace CRD, verifies the workspace is Active with a PodIP, and
// enforces the per-workspace connection limit.
//
// Returns the workspace CRD and true on success. On failure, it writes
// the appropriate HTTP error (503 not-ready, 429 connection-limit,
// 404 not-found, 500 internal) and returns nil, false.
func (h *ProxyHandler) resolveWorkspaceForAdapter(c *gin.Context, workspaceID string) (*v1.Workspace, bool) {
	workspace, ok := h.workspaceFromContextOrFetch(c, workspaceID)
	if !ok {
		return nil, false
	}

	if workspace.Status.Phase != phaseActive || workspace.Status.PodIP == "" {
		c.Header("Retry-After", fmt.Sprintf("%d", AdapterRetryAfterSec))
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"error":      "workspace not ready",
			"phase":      workspace.Status.Phase,
			"retryAfter": AdapterRetryAfterSec,
		})
		return nil, false
	}

	if !h.acquireConnection(workspaceID) {
		c.Header("Retry-After", fmt.Sprintf("%d", AdapterRetryAfterSec))
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error":      "connection limit reached",
			"retryAfter": AdapterRetryAfterSec,
		})
		return nil, false
	}

	return workspace, true
}

// resolveWorkspaceForCreation is the sessions/new creation path's
// resolve — the adapter resolve's CRD fetch with ONE deliberate
// difference: the not-ready arm does NOT write the 503. The creation
// route is the one adapter-adjacent route whose handler ESTABLISHES
// readiness: EnsureSession's first-session harness bind writes
// spec.harness (the parked-unbound record holds the chosen harness)
// and that bind is what releases Creating to build the pod; the
// service then waits for Active itself. A not-ready 503 here is a
// retry-forever trap on a parked-unbound workspace — nothing but the
// gated call itself can make it ready (#2446: the bind-once picker's
// choice was lost at this gate and the workspace stayed stuck
// unbound, "waiting for harness selection").
//
// Returns the workspace with ready=false when the workspace is not
// Active-with-PodIP (the caller proceeds — the service owns the wait).
// The failure shapes (400 empty id, 500 client, 404 not-found) still
// write their own responses and return nil. The ready path acquires a
// connection slot exactly like the adapter resolve (the caller's defer
// releases it); the not-ready path acquires none — this request never
// proxies to the pod, and ReleaseAdapterConnection's decrement is
// guarded.
func (h *ProxyHandler) resolveWorkspaceForCreation(c *gin.Context, workspaceID string) (*v1.Workspace, bool) {
	workspace, ok := h.workspaceFromContextOrFetch(c, workspaceID)
	if !ok {
		return nil, false
	}

	if workspace.Status.Phase != phaseActive || workspace.Status.PodIP == "" {
		// NO 503 here — see the doc comment. The workspace object still
		// returns: the gate enforces MaxActiveSessions from the SAME spec
		// regardless of phase, and the service owns the readiness wait.
		return workspace, false
	}

	if !h.acquireConnection(workspaceID) {
		c.Header("Retry-After", fmt.Sprintf("%d", AdapterRetryAfterSec))
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error":      "connection limit reached",
			"retryAfter": AdapterRetryAfterSec,
		})
		return nil, false
	}

	return workspace, true
}

// checkAdapterSessionLimit enforces the MaxActiveSessions limit for
// write operations. Returns true on success. On failure, writes a 429
// and returns false. Must be called AFTER resolveWorkspaceForAdapter
// succeeded and the connection slot was acquired.
func (h *ProxyHandler) checkAdapterSessionLimit(c *gin.Context, workspace *v1.Workspace, workspaceID, sessionID string) bool {
	if sessionID == "" {
		return true
	}
	maxSessions := int(workspace.Spec.MaxActiveSessions)
	if maxSessions <= 0 {
		maxSessions = defaultMaxActiveSessions
	}
	if !h.checkAndAddActiveSession(c.Request.Context(), workspaceID, sessionID, maxSessions) {
		c.Header("Retry-After", fmt.Sprintf("%d", AdapterRetryAfterSec))
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error":             "active session limit reached",
			"maxActiveSessions": maxSessions,
			"retryAfter":        AdapterRetryAfterSec,
		})
		return false
	}
	return true
}

// checkAdapterQuota verifies the caller has not exceeded their LLM
// request quota. Returns true if the request should proceed. On failure,
// writes a 429 and returns false.
func (h *ProxyHandler) checkAdapterQuota(c *gin.Context, workspace *v1.Workspace) bool {
	if h.meteringSvc == nil {
		return true
	}
	return h.checkProxyQuota(c, workspace)
}

// postAdapterSuccess performs the cross-cutting post-success side
// effects used by every adapter-served route:
// activity tracking, session-index message recording, and metering.
func (h *ProxyHandler) postAdapterSuccess(c *gin.Context, workspace *v1.Workspace, workspaceID, sessionID string, isWriteOp bool) {
	if h.activityTracker != nil {
		h.activityTracker.Record(workspaceID)
	}

	if h.sessionIndex != nil && sessionID != "" && isWriteOp {
		// Design 0066 registration seam: the first row-creating write
		// for a (workspace, session) pair mints the short id; the
		// known-registered LRU keeps the hot path write-free after
		// first sight. The harness type is the adapter serving this
		// request — opencode, the only live adapter today (the CRD's
		// Runtime field names the sandbox image, not the harness);
		// a second adapter plumbs its own type at its landing PR.
		h.sessionIndex.Register(c.Request.Context(), workspaceID, sessionID, "opencode")
		h.sessionIndex.RecordMessage(workspaceID, sessionID, "", time.Now())
	}

	if h.meteringSvc != nil && workspaceID != "" {
		userID, _ := extractAuth(c)
		if userID != "" && workspace.Labels["llmsafespaces.dev/canary"] != "true" {
			h.meteringSvc.Record(types.UsageEvent{
				IdempotencyKey: fmt.Sprintf("llmreq:%s:%d", workspaceID, time.Now().UnixNano()),
				Owner:          types.BillingOwner{ID: userID, Type: types.OwnerTypeUser},
				ActorID:        userID,
				WorkspaceID:    workspaceID,
				EventType:      "llm_request",
				EventSubtype:   "message",
				Quantity:       1,
				Source:         "api",
				EventTime:      time.Now(),
				RequestContext: map[string]any{
					"ip":         c.ClientIP(),
					"request_id": c.GetString("request_id"),
					"session_id": sessionID,
				},
			})
		}
	}
}

// adapterEnsureSSEWatch arms the busy-gated usage stream for the
// workspace (adapter write ops may start a turn — billing and the state
// bridge must see it; the gate drops itself after the idle window).
func (h *ProxyHandler) adapterEnsureSSEWatch(workspaceID string) {
	if h.agentdTerminus.Load() {
		h.UsageStream().Open(workspaceID)
	}
}

// recordActivityIfTracked records workspace activity for adapter arms
// (GetSession/GetHistory/ListSessions/CreateSession reads, and the
// AbortSession/DeleteSession 2xx writes). The raw-proxy transport that
// recorded activity on every successful 2xx was deleted (#828 final
// batch); adapter arms record explicitly (#828 batch 2 parity — batch 1
// missed this for create/list, r6 added the write routes).
func (h *ProxyHandler) recordActivityIfTracked(workspaceID string) {
	if h.activityTracker != nil {
		h.activityTracker.Record(workspaceID)
	}
}

// RecordActivity records human activity on a workspace from a non-proxy
// surface (the web terminal, authenticated dev-preview; settings audit S3).
// A no-op until Start has created the tracker.
func (h *ProxyHandler) RecordActivity(workspaceID string) {
	h.recordActivityIfTracked(workspaceID)
}
