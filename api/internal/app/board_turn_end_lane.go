// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_turn_end_lane.go — #2118: the claim-workspace set the ungated
// turn-end lane subscribes to. The query mirrors Service.ConsumeTurnEnd's
// OWN match predicate (pkg/board/due_mark.go: stage='in_progress' +
// claim_token + not paused + not pending_input, scoped by the project
// join) — the lane exists to deliver turn-ends the due-mark can act
// on, so its perimeter is exactly the due-mark's: no wider (never a
// gate-open heuristic), no narrower (a wait-cleared row re-enters on
// the next ~10s reconcile).
//
// Suspending/Suspended workspaces are skipped (the freeze's own truth,
// the newBoardSuspendSource posture over the watcher's phase cache):
// their pods are torn down or tearing — a lane there would only
// resolve-fail-retry — and their claims are frozen by RC1 anyway.
// Nil-cache/unseen is NOT suspended (the honest default); the resolve
// retry loop owns a mid-flight suspension.

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// boardClaimWorkspaces yields the DISTINCT workspaces holding live
// in-progress claims (the lane's subscription set). One cheap indexed
// read per reconcile cadence per replica; a query error fails OPEN
// (the lane holds its current subscriptions and retries — never tears
// down live lanes on a transient blip).
func boardClaimWorkspaces(pool *pgxpool.Pool, phases func() map[string]string) func(ctx context.Context) ([]string, error) {
	suspend := board.SuspendSource(newBoardSuspendSource(phases))
	return func(ctx context.Context) ([]string, error) {
		rows, err := pool.Query(ctx, `
			SELECT DISTINCT p.target_workspace_id::text
			FROM tasks t
			JOIN projects p ON p.id = t.project_id
			WHERE t.stage = 'in_progress'
			  AND t.claim_token IS NOT NULL
			  AND NOT t.paused
			  AND NOT t.pending_input`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		suspended := suspend.SuspendedWorkspaces(ctx)
		var out []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return nil, err
			}
			if suspended[id] {
				continue
			}
			out = append(out, id)
		}
		return out, rows.Err()
	}
}
