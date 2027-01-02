// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/lenaxia/llmsafespaces/api/internal/interfaces"
	"github.com/lenaxia/llmsafespaces/api/internal/services/sessionindex"
	agent "github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// Session anti-entropy S5: the kept-for-operator rows. The reconcile
// pass never auto-deletes a history-bearing row the harness list omits
// (DefaultReapGuard). Before S5 such a row stayed counted toward the
// top-level quota forever, and nothing showed or purged it.
//
// Now each kept row gets the #1850 by-ID probe. Only the definitive
// not-found verdict counts as a confirmation; after orphanConfirmPasses
// confirmations (on distinct, cadence-claimed passes) the row is
// orphaned: listed by GET .../sessions/orphaned, purgeable, and excluded
// from CountTopLevelSessions. A list miss alone never confirms, and a
// session seen live (listed, or alive by ID) has its bookkeeping reset,
// so a live list-invisible session (#1452) is never orphaned. This is
// SurfaceKept + ProbeKept in spec/tla/SessionIndexReconcile.tla
// (NoLiveOrphaned; NEG_OrphanWithoutProbe removes the probe gate).

// orphanConfirmPasses is N: the definitive not-found verdicts, one per
// pass, before a kept row is orphaned.
const orphanConfirmPasses = 2

// orphanReadProbeCap bounds the read-time liveness re-check of the
// orphaned list and the purge (one by-ID probe per row).
const orphanReadProbeCap = 200

// orphanReadProbeTimeout bounds the whole read-time re-check.
const orphanReadProbeTimeout = 10 * time.Second

func (h *ProxyHandler) orphanStore() (interfaces.SessionOrphanStore, bool) {
	if h.sessionIndex == nil {
		return nil, false
	}
	o, ok := h.sessionIndex.(interfaces.SessionOrphanStore)
	return o, ok
}

// reconcileOrphans is the pass's S5 leg. kept is the pass's
// history-bearing kept_for_operator population (at threshold, absent
// from the list, guard-refused); present is the pass's list snapshot
// (nil when the list failed); next is the pass's miss-counter map.
func (h *ProxyHandler) reconcileOrphans(ctx context.Context, workspaceID string, kept []string, present map[string]bool, next map[string]int) {
	store, ok := h.orphanStore()
	if !ok {
		return
	}
	state, err := store.ListSessionOrphanState(ctx, workspaceID)
	if err != nil {
		if !errors.Is(err, sessionindex.ErrOrphanStoreUnavailable) {
			h.logger.Warn("session reconcile: orphan state read failed — the S5 leg skips this pass",
				"workspaceID", workspaceID, "error", err.Error())
		}
		return
	}
	// Listed again: the session is present, so it is no orphan.
	for id := range state {
		if present[id] {
			h.clearOrphan(ctx, store, workspaceID, id, "orphan_cleared_listed")
		}
	}
	missReset := false
	for _, id := range kept {
		st := state[id]
		if st.OrphanedAt != nil {
			// Decided: never re-probed by the pass (modeling finding F1:
			// decided rows must not spend the pass's probe budget).
			sessionindex.ReconcileOutcome("orphan_decided")
			continue
		}
		alive, perr := h.probeSessionAliveByID(ctx, workspaceID, id)
		switch {
		case perr == nil && alive:
			// Live and list-invisible (#1452): never an orphan. Reset the
			// miss counter so the next absence starts a fresh count.
			sessionindex.ReconcileOutcome("orphan_vetoed_live")
			if st.Confirmations > 0 {
				h.clearOrphan(ctx, store, workspaceID, id, "")
			}
			delete(next, id)
			missReset = true
		case perr != nil && errors.Is(perr, agent.ErrSessionNotFound):
			orphaned, rerr := store.RecordSessionOrphanConfirmation(ctx, workspaceID, id, orphanConfirmPasses)
			switch {
			case rerr != nil:
				sessionindex.ReconcileOutcome("orphan_record_failed")
				h.logger.Warn("session reconcile: orphan confirmation write failed",
					"workspaceID", workspaceID, "sessionID", id, "error", rerr.Error())
			case orphaned:
				sessionindex.ReconcileOutcome("orphaned")
				h.logger.Info("session reconcile: history-bearing row confirmed gone — orphaned (listed, purgeable, out of the quota)",
					"workspaceID", workspaceID, "sessionID", id)
			default:
				sessionindex.ReconcileOutcome("orphan_confirmed")
			}
		default:
			// Indeterminate: no confirmation, no reset.
			sessionindex.ReconcileOutcome("orphan_probe_deferred")
		}
	}
	if missReset {
		h.state().SetReconcileMisses(ctx, workspaceID, next)
	}
}

func (h *ProxyHandler) clearOrphan(ctx context.Context, store interfaces.SessionOrphanStore, workspaceID, sessionID, outcome string) {
	if err := store.ClearSessionOrphan(ctx, workspaceID, sessionID); err != nil {
		h.logger.Warn("session orphan: clear failed", "workspaceID", workspaceID, "sessionID", sessionID, "error", err.Error())
		return
	}
	if outcome != "" {
		sessionindex.ReconcileOutcome(outcome)
	}
}

// OrphanedSessionsResponse is GET /workspaces/:id/sessions/orphaned.
type OrphanedSessionsResponse struct {
	Sessions []types.SessionListItem `json:"sessions"`
	Count    int                     `json:"count"`
}

// ListOrphanedSessions returns the workspace's orphaned rows, re-checked
// by ID at read time: a row whose session answers alive is cleared and
// left out (criterion 3 holds at the surface even if the session came
// back after it was orphaned). An indeterminate probe keeps the row:
// it was already confirmed gone on N passes.
func (h *ProxyHandler) ListOrphanedSessions(ctx context.Context, workspaceID string) ([]types.SessionListItem, error) {
	store, ok := h.orphanStore()
	if !ok {
		return []types.SessionListItem{}, nil
	}
	rows, err := store.ListOrphanedSessions(ctx, workspaceID)
	if err != nil {
		if errors.Is(err, sessionindex.ErrOrphanStoreUnavailable) {
			return []types.SessionListItem{}, nil
		}
		return nil, err
	}
	pctx, cancel := context.WithTimeout(ctx, orphanReadProbeTimeout)
	defer cancel()
	out := make([]types.SessionListItem, 0, len(rows))
	for i, row := range rows {
		if i < orphanReadProbeCap {
			if alive, perr := h.probeSessionAliveByID(pctx, workspaceID, row.InternalID); perr == nil && alive {
				h.clearOrphan(ctx, store, workspaceID, row.InternalID, "orphan_cleared_live_read")
				continue
			}
		}
		out = append(out, row)
	}
	return out, nil
}

// OrphanedSessionsHandler serves GET /workspaces/:id/sessions/orphaned.
func (h *ProxyHandler) OrphanedSessionsHandler(c *gin.Context, workspaceID string) {
	rows, err := h.ListOrphanedSessions(c.Request.Context(), workspaceID)
	if err != nil {
		h.logger.Warn("orphaned sessions: list failed", "workspaceID", workspaceID, "error", err.Error())
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to list orphaned sessions"})
		return
	}
	c.JSON(http.StatusOK, OrphanedSessionsResponse{Sessions: rows, Count: len(rows)})
}

// PurgeOrphanedRequest is the optional body of the purge: the sessions
// to purge (phrase or harness id). Empty purges every orphaned row.
type PurgeOrphanedRequest struct {
	SessionIDs []string `json:"sessionIds"`
}

// PurgeSkip names one requested session the purge did not remove.
type PurgeSkip struct {
	ID     string `json:"id"`
	Reason string `json:"reason"` // not_orphaned | live | probe_indeterminate | delete_failed
}

// PurgeOrphanedResponse is the purge's result. Remaining is the orphaned
// count after the purge.
type PurgeOrphanedResponse struct {
	Purged    []string    `json:"purged"`
	Skipped   []PurgeSkip `json:"skipped"`
	Remaining int         `json:"remaining"`
}

// PurgeOrphanedSessions removes orphaned rows through the one hard-delete
// flow (HardDeleteSession: the 2.x tagged 404 is the idempotent success,
// then the tombstone, the death mark, the tree delete and the SSE
// deleted event). Each row is re-probed first and purged only on the
// definitive not-found verdict (the model's OperatorPurge requires the
// session not live): a live session is cleared and skipped, never
// deleted.
func (h *ProxyHandler) PurgeOrphanedSessions(ctx context.Context, workspaceID string, ids []string) (PurgeOrphanedResponse, error) {
	resp := PurgeOrphanedResponse{Purged: []string{}, Skipped: []PurgeSkip{}}
	store, ok := h.orphanStore()
	if !ok {
		for _, id := range ids {
			resp.Skipped = append(resp.Skipped, PurgeSkip{ID: id, Reason: "not_orphaned"})
		}
		return resp, nil
	}
	rows, err := store.ListOrphanedSessions(ctx, workspaceID)
	if err != nil && !errors.Is(err, sessionindex.ErrOrphanStoreUnavailable) {
		return resp, err
	}
	targets := rows
	if len(ids) > 0 {
		byRef := make(map[string]types.SessionListItem, 2*len(rows))
		for _, r := range rows {
			byRef[r.InternalID] = r
			if r.ID != "" {
				byRef[r.ID] = r
			}
		}
		targets = targets[:0:0]
		seen := map[string]bool{}
		for _, id := range ids {
			r, found := byRef[id]
			if !found {
				resp.Skipped = append(resp.Skipped, PurgeSkip{ID: id, Reason: "not_orphaned"})
				continue
			}
			if seen[r.InternalID] {
				continue
			}
			seen[r.InternalID] = true
			targets = append(targets, r)
		}
	}
	for i, r := range targets {
		if i >= orphanReadProbeCap {
			resp.Skipped = append(resp.Skipped, PurgeSkip{ID: r.ID, Reason: "probe_indeterminate"})
			continue
		}
		alive, perr := h.probeSessionAliveByID(ctx, workspaceID, r.InternalID)
		switch {
		case perr == nil && alive:
			h.clearOrphan(ctx, store, workspaceID, r.InternalID, "orphan_cleared_live_read")
			resp.Skipped = append(resp.Skipped, PurgeSkip{ID: r.ID, Reason: "live"})
			continue
		case perr != nil && errors.Is(perr, agent.ErrSessionNotFound):
		default:
			resp.Skipped = append(resp.Skipped, PurgeSkip{ID: r.ID, Reason: "probe_indeterminate"})
			continue
		}
		if derr := h.HardDeleteSession(ctx, workspaceID, r.InternalID); derr != nil {
			h.logger.Warn("orphaned sessions: purge delete failed",
				"workspaceID", workspaceID, "sessionID", r.InternalID, "error", derr.Error())
			resp.Skipped = append(resp.Skipped, PurgeSkip{ID: r.ID, Reason: "delete_failed"})
			continue
		}
		sessionindex.ReconcileOutcome("orphan_purged")
		resp.Purged = append(resp.Purged, r.ID)
	}
	if left, lerr := store.ListOrphanedSessions(ctx, workspaceID); lerr == nil {
		resp.Remaining = len(left)
	}
	return resp, nil
}

// PurgeOrphanedSessionsHandler serves POST
// /workspaces/:id/sessions/orphaned/purge (the sidebar's one-click purge
// sends no body: purge every orphaned row).
func (h *ProxyHandler) PurgeOrphanedSessionsHandler(c *gin.Context, workspaceID string) {
	var req PurgeOrphanedRequest
	if c.Request.Body != nil && c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "request body must be JSON: {\"sessionIds\": [...]} or empty"})
			return
		}
	}
	if _, ok := h.resolveWorkspaceForAdapter(c, workspaceID); !ok {
		return
	}
	defer h.releaseConnection(workspaceID)
	resp, err := h.PurgeOrphanedSessions(c.Request.Context(), workspaceID, req.SessionIDs)
	if err != nil {
		h.logger.Warn("orphaned sessions: purge failed", "workspaceID", workspaceID, "error", err.Error())
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to purge orphaned sessions"})
		return
	}
	c.JSON(http.StatusOK, resp)
}
