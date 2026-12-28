// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"

	pkginterfaces "github.com/lenaxia/llmsafespaces/pkg/interfaces"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// WorkspaceDefaultsApplier is the workspace-service surface behind the admin
// apply-defaults action (settings audit S2 / F3).
type WorkspaceDefaultsApplier interface {
	ApplyDefaultsToExistingWorkspaces(ctx context.Context) (*types.ApplyWorkspaceDefaultsResult, error)
}

// AdminWorkspaceDefaultsHandler serves POST /api/v1/admin/workspaces/apply-defaults:
// re-stamp the CURRENT instance defaults for auto-suspend, TTL and CPU/memory
// onto every non-terminal workspace. Those settings are otherwise copied at
// create only, so changing them never reached the existing fleet.
//
// Admin-only (the router mounts it behind AuthMiddleware + AdminGuard). A
// partial run (some workspace writes failed) is still 200 with the failures
// listed — the rest of the fleet did converge. Audit is best-effort, like
// AdminSessionHandler: a DB hiccup does not fail an action that already ran.
type AdminWorkspaceDefaultsHandler struct {
	applier WorkspaceDefaultsApplier
	db      *sql.DB
	logger  pkginterfaces.LoggerInterface
}

// NewAdminWorkspaceDefaultsHandler builds the handler; db may be nil (no audit row).
func NewAdminWorkspaceDefaultsHandler(applier WorkspaceDefaultsApplier, db *sql.DB, logger pkginterfaces.LoggerInterface) *AdminWorkspaceDefaultsHandler {
	return &AdminWorkspaceDefaultsHandler{applier: applier, db: db, logger: logger}
}

// ApplyDefaults handles POST /api/v1/admin/workspaces/apply-defaults.
func (h *AdminWorkspaceDefaultsHandler) ApplyDefaults(c *gin.Context) {
	if h.applier == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "workspace service unavailable"})
		return
	}
	res, err := h.applier.ApplyDefaultsToExistingWorkspaces(c.Request.Context())
	if err != nil {
		h.logger.Error("admin apply-defaults failed", err)
		respondWithAPIError(c, err)
		return
	}
	actorID, _ := extractAuth(c)
	h.logAudit(c.Request.Context(), actorID, res)
	h.logger.Info("admin applied current workspace defaults to existing workspaces",
		"actor", actorID, "updated", res.Updated, "unchanged", res.Unchanged,
		"skipped", res.Skipped, "failed", len(res.Failed), "resourcesKept", res.ResourcesKept)
	c.JSON(http.StatusOK, res)
}

func (h *AdminWorkspaceDefaultsHandler) logAudit(ctx context.Context, actorID string, res *types.ApplyWorkspaceDefaultsResult) {
	if h.db == nil {
		return
	}
	metadata, err := json.Marshal(map[string]any{
		"updated":   res.Updated,
		"unchanged": res.Unchanged,
		"skipped":   res.Skipped,
		"failed":    len(res.Failed),
		// Workspaces resized per-workspace whose resources were kept.
		"resourcesKept": res.ResourcesKept,
		"applied":       res.Applied,
	})
	if err != nil {
		h.logger.Error("failed to marshal apply-defaults audit metadata", err)
		return
	}
	if _, err := h.db.ExecContext(ctx,
		`INSERT INTO audit_log (actor_id, domain, action, target_id, metadata)
		 VALUES ($1, 'admin', 'workspace_apply_defaults', $2, $3)`,
		actorID, "all-workspaces", string(metadata)); err != nil {
		h.logger.Error("failed to write audit log for apply-defaults", fmt.Errorf("audit insert: %w", err))
	}
}
