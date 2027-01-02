// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"context"
	"fmt"
)

// pending_counts.go — the idle-suspend VETO seam (tsk-fuzzy-whistle-recants;
// 2026-12-15 incident, workspace b7e9c337): the workspace controller's
// idle-suspend heuristic counted live sessions and live leases and suspended
// a workspace holding SIX pending board stories, because the rows sat
// between claim cycles (zero busy workers, zero live leases — the normal
// inter-turn state). The failure was the SUSPEND DECISION, not the resume:
// the ledger survived, but the pod deletion burned every worker's in-flight
// claim and the reclaim machinery had to clean up behind it.
//
// The engine stays Kubernetes-agnostic and READ-ONLY on this seam: it
// answers ONE POOR question per consult — does this workspace have board
// work a running worker is about to pick up or is holding? — and the
// controller (via the API service's internal endpoint) turns that answer
// into the suspend decision.
//
// Settings audit S3 / F5 narrowed the question. The original "any stage
// except done" kept a pod up forever on one stale failed or in_review row,
// or on any row of an archived project. Pending work is now:
//
//   - backlog rows under an active epic (claimable),
//   - in_progress rows (claims, live or between claim cycles), and
//   - in_review rows holding a live reviewer claim (persona_claim mint:
//     claim_token set, lease unexpired) — suspending would burn it,
//
// excluding rows that are paused (task, epic, or project — the #1747
// effective pause) and rows of archived projects. failed rows and
// unclaimed in_review rows hand no work to a running worker; a re-arm or
// reviewer mint spawns through EnsureActive (api/internal/app/
// board_spawner.go), which resumes a suspended workspace. pending_input is
// a flag on the row, so an asking worker's row still counts; the
// controller's deferral max-age bounds how long any of this can hold a pod.
//
// Honesty mapping (the liveness.go discipline): zero rows ⇒ genuinely idle
// by the board's lights; the caller may suspend. A caller-side source
// failure is the CALLER's fail-open contract (the controller defers the
// suspend and says why loudly); the engine never pretends to have read an
// empty board it could not read.

// WorkspacePendingWork is the pending-work answer for one workspace: the
// non-terminal row counts across EVERY project targeting the workspace.
// The field breakdown is the deliverable's observable why-not-suspended
// surface — the controller logs/records these counts verbatim when they
// defer an idle-suspend.
type WorkspacePendingWork struct {
	// Total counts every pending row (Backlog + InProgress + ReviewClaims).
	Total int `json:"total"`
	// Backlog counts claimable rows, InProgress the in_progress rows,
	// ReviewClaims the in_review rows holding a live reviewer claim.
	Backlog      int `json:"backlog"`
	InProgress   int `json:"inProgress"`
	ReviewClaims int `json:"reviewClaims"`
	// PendingInput counts the pending rows currently wearing the
	// pending_input flag (a worker asked its question and is waiting).
	PendingInput int `json:"pendingInput"`
	// Projects is the number of DISTINCT projects contributing rows —
	// one line of provenance for the veto ("2 projects, 6 rows").
	Projects int `json:"projects"`
}

// IsZero reports whether the answer is "no pending work" — the only shape
// that lets the automatic idle-suspend proceed.
func (w *WorkspacePendingWork) IsZero() bool {
	return w == nil || w.Total == 0
}

// pendingWorkSQL is one indexed aggregate over the tasks of every project
// targeting the workspace. Cheap enough for the controller's per-reconcile
// consult; the client-side TTL (5s — tighter than the org-status 30s,
// because a stale-EMPTY answer can kill claims granted inside the staleness
// window, the incident's exact shape, while a wrong defer costs one
// reconcile) bounds the call rate further.
const pendingWorkSQL = `
	SELECT COUNT(*),
	       COUNT(*) FILTER (WHERE t.stage = $2),
	       COUNT(*) FILTER (WHERE t.stage = $3),
	       COUNT(*) FILTER (WHERE t.stage = $4),
	       COUNT(*) FILTER (WHERE t.pending_input),
	       COUNT(DISTINCT t.project_id)
	FROM tasks t
	JOIN projects p ON p.id = t.project_id
	JOIN epics e ON e.id = t.epic_id
	WHERE p.target_workspace_id = $1::uuid
	  AND p.status <> 'archived'
	  AND NOT (t.paused OR p.paused OR e.status = 'paused')
	  AND (t.stage = $3
	       OR (t.stage = $2 AND e.status = 'active')
	       OR (t.stage = $4 AND t.claim_token IS NOT NULL AND t.lease_expires_at > now()))`

// PendingWorkForWorkspace answers the pending-work question for one
// workspace (the projects.target_workspace_id graph). A workspace with no
// targeting projects — or no pending rows — returns the zero
// struct, nil. An invalid workspaceID is the CALLER's contract breach: the
// caller (the internal handler / client) validates the UUID first, because
// a cast failure here must decode as "source unavailable, defer", not as
// "empty board, suspend".
func (s *Service) PendingWorkForWorkspace(ctx context.Context, workspaceID string) (*WorkspacePendingWork, error) {
	if workspaceID == "" {
		return &WorkspacePendingWork{}, nil
	}
	var w WorkspacePendingWork
	err := s.q().QueryRow(ctx, pendingWorkSQL,
		workspaceID, StageBacklog, StageInProgress, StageInReview).Scan(
		&w.Total, &w.Backlog, &w.InProgress, &w.ReviewClaims, &w.PendingInput, &w.Projects)
	if err != nil {
		return nil, fmt.Errorf("board: pending-work counts for workspace %s: %w", workspaceID, err)
	}
	return &w, nil
}
