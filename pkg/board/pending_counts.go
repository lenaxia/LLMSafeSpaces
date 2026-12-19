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
// answers ONE POOR question per consult — does this workspace have pending
// non-terminal board work? — and the controller (via the API service's
// internal endpoint) turns that answer into the suspend decision. A
// non-terminal row is any stage except done: backlog rows are claimable
// work, in_progress rows are live claims, in_review rows await verdicts,
// and failed rows are the re-arm terminus (#1832) — all four hand work to a
// worker soon. Paused rows and pending_input rows count too: the pause flag
// and the ask-wait are scheduling levers, not terminal states. Archived
// projects count as well — archiving parks a project, it does not settle
// its rows.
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
	// Total counts every non-terminal row (stage <> done).
	Total int `json:"total"`
	// Backlog / InProgress / InReview / Failed break the total down by
	// stage (backlog+failed+in_progress+in_review is the deliverable's
	// pending-work vocabulary).
	Backlog    int `json:"backlog"`
	InProgress int `json:"inProgress"`
	InReview   int `json:"inReview"`
	Failed     int `json:"failed"`
	// PendingInput counts the rows currently wearing the pending_input
	// flag (a worker asked its question and is waiting) — pending work
	// with a named waiter, distinct from claimable backlog.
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
	       COUNT(*) FILTER (WHERE t.stage = $5),
	       COUNT(*) FILTER (WHERE t.pending_input),
	       COUNT(DISTINCT t.project_id)
	FROM tasks t
	JOIN projects p ON p.id = t.project_id
	WHERE p.target_workspace_id = $1::uuid
	  AND t.stage <> $6`

// PendingWorkForWorkspace answers the pending-work question for one
// workspace (the projects.target_workspace_id graph). A workspace with no
// targeting projects — or only settled (done) rows — returns the zero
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
		workspaceID, StageBacklog, StageInProgress, StageInReview, StageFailed, StageDone).Scan(
		&w.Total, &w.Backlog, &w.InProgress, &w.InReview, &w.Failed, &w.PendingInput, &w.Projects)
	if err != nil {
		return nil, fmt.Errorf("board: pending-work counts for workspace %s: %w", workspaceID, err)
	}
	return &w, nil
}
