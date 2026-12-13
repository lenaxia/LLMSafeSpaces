// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_models_source.go — the board's ModelCatalogSource concrete
// (design 0077 §4): the pkg/board write belt's and stale stamp's
// workspace-catalog seam, adapted over the SAME ModelClient selection
// point the models handler uses (models_client_factory.go — the ONE
// harness-selection point; a pi pod's catalog rides the pi arm, an
// opencode pod's the opencode arm, byte-identical to what
// GET /api/v1/workspaces/:id/models serves).
//
// The userID passed to ListModels is the WORKSPACE'S OWNER (the
// workspaces row's user_id — the same user every project targeting the
// workspace belongs to), NEVER an acting worker: a delegated manager's
// set-config and the owner's chat-UI models view must see the same
// catalog (the design's owner-not-actor ruling). The board service
// passes only the workspaceID — the owner lookup is this concrete's
// job.
//
// Deterministic ordering: the catalog's providers/models arrive as a
// map (opencode's /provider shape), so the projected entries are SORTED
// before returning — pkg/board's qualifyModelRef resolves a bare id
// through the FIRST-claiming provider in catalog order, and a
// map-ordered feed would make that claim race. Sorted (provider, id)
// is stable and harness-independent.

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// boardModelsCatalogSource adapts the harness ModelClient to the board's
// neutral catalog seam. client is the SAME routing client the models
// handler holds (the models_client_factory selection point — per-call
// harness dispatch inside).
type boardModelsCatalogSource struct {
	client  handlers.ModelClient
	ownerOf func(ctx context.Context, workspaceID string) (string, error)
	log     *zap.Logger
}

// boardWorkspaceOwner resolves the workspace row's owner (the projects
// targeting the workspace belong to the same user — the R7 ownership
// spine). An unknown workspace is an error: the belt answers the
// optimistic arm on it, the stamp answers no-stamp — never a
// fabricated catalog.
func boardWorkspaceOwner(pool *pgxpool.Pool) func(ctx context.Context, workspaceID string) (string, error) {
	return func(ctx context.Context, workspaceID string) (string, error) {
		var userID string
		err := pool.QueryRow(ctx, `SELECT user_id FROM workspaces WHERE id=$1::uuid`, workspaceID).Scan(&userID)
		if err != nil {
			return "", fmt.Errorf("board models source: workspace owner lookup: %w", err)
		}
		return userID, nil
	}
}

// WorkspaceModelCatalog projects the harness's typed catalog to the
// board's neutral entries (sorted — the first-claiming-provider order
// must be deterministic). A nil catalog is "no catalog" (the degraded
// verdict — the error surfaces the optimistic-persist/no-stamp arms in
// pkg/board).
func (s *boardModelsCatalogSource) WorkspaceModelCatalog(ctx context.Context, workspaceID string) ([]board.ModelCatalogEntry, error) {
	userID, err := s.ownerOf(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	catalog, err := s.client.ListModels(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}
	if catalog == nil {
		return nil, errors.New("board models source: the workspace's harness answered no catalog")
	}
	var entries []board.ModelCatalogEntry
	for _, p := range catalog.Providers {
		for _, m := range p.Models {
			if m.ID == "" {
				continue
			}
			entries = append(entries, board.ModelCatalogEntry{Provider: p.ID, ID: m.ID})
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Provider != entries[j].Provider {
			return entries[i].Provider < entries[j].Provider
		}
		return entries[i].ID < entries[j].ID
	})
	return entries, nil
}
