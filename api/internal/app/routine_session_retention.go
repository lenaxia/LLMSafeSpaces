// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// routine_session_retention.go — the preserved-routine retention cap
// (session anti-entropy root cause S8 / inventory-A G2): a routine fire
// whose session SURVIVES (PreserveAlways, PreserveOnFailure-failed, a
// failed ephemeral teardown) leaves an origin='routine' kind='session'
// row that nothing ever removed. An hourly PreserveAlways routine grew
// the set by 24 a day, with no bound. This retainer mirrors the #1966
// worker retention: a hard cap on preserved routine sessions per
// workspace (default 25); past the cap the OLDEST are hard-deleted
// through the #1882 authorized core.
//
// The top-level quota no longer counts these sessions (CountTopLevelSessions
// excludes origin routine), so the cap is what bounds them now — the
// user's 75 stays the user's.
//
// Triggers: on preserve (the engine's hook, after the fire records the
// session — the pod is warm) and the 15-minute sweep over every
// workspace that holds a preserved routine session.
//
// Safety disciplines (same as the worker retainer, pinned in
// routine_session_retention_test.go):
//   - routine-only eviction, proven before trusted: the retainer re-applies
//     the predicate to each row's RAW signals, then re-verifies every
//     candidate with a fresh single-row read immediately before the delete;
//   - archived rows are never evicted (the user's deliberate retirement);
//   - grace floor: a row updated less than the grace ago (default 1h) is
//     never deleted — a session the operator is reading right now
//     survives. When the floor excludes every candidate the prune deletes
//     nothing and the next trigger retries.
//
// Best-effort: any failure logs; the fire's outcome is untouched.

import (
	"context"
	"log/slog"
	"sort"
	"time"

	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

const (
	// defaultRoutineSessionCap bounds a workspace's preserved routine
	// sessions: one day of an hourly routine plus one.
	defaultRoutineSessionCap = 25
	// defaultRoutineSessionGraceSecs: never delete a preserved routine
	// session updated in the last hour.
	defaultRoutineSessionGraceSecs = 3600
	// deletePurposeRoutineRetention labels the authorized delete (the
	// carrier mark's origin resolves to routine — originForPurpose's
	// default arm).
	deletePurposeRoutineRetention = "routine session retention cap (S8)"
)

// routineRetentionLister is the store face the retainer reads.
// Satisfied by *workflows.Store.
type routineRetentionLister interface {
	ListRoutineSessions(ctx context.Context, workspaceID string) ([]wf.RoutineSessionRow, error)
	IsRoutineSession(ctx context.Context, workspaceID, sessionID string) (bool, error)
}

type routineSessionRetainer struct {
	lister  routineRetentionLister
	deleter workerSessionDeleter
	cap     int
	grace   time.Duration
}

func newRoutineSessionRetainer(lister routineRetentionLister, deleter workerSessionDeleter, cap, graceSeconds int) *routineSessionRetainer {
	if cap <= 0 {
		cap = defaultRoutineSessionCap
	}
	if graceSeconds <= 0 {
		graceSeconds = defaultRoutineSessionGraceSecs
	}
	return &routineSessionRetainer{lister: lister, deleter: deleter, cap: cap, grace: time.Duration(graceSeconds) * time.Second}
}

// prune enforces the cap for the workspace. keepSessionID (the
// just-preserved session) is never a candidate; podIP is the delete
// leg's target. Returns the number of sessions deleted.
func (r *routineSessionRetainer) prune(ctx context.Context, workspaceID, podIP, keepSessionID string) int {
	rows, err := r.lister.ListRoutineSessions(ctx, workspaceID)
	if err != nil {
		slog.ErrorContext(ctx, "routine retention: candidate listing failed",
			"error", err.Error(), "workspaceID", workspaceID)
		return 0
	}
	if len(rows) <= r.cap {
		return 0
	}
	over := len(rows) - r.cap

	eligible := make([]wf.RoutineSessionRow, 0, len(rows))
	for _, row := range rows {
		if row.SessionID == keepSessionID || row.Archived {
			continue
		}
		if !row.OriginRoutine || row.Parented {
			slog.WarnContext(ctx, "routine retention: refusing non-routine row in candidate list",
				"workspaceID", workspaceID, "sessionId", row.SessionID)
			continue
		}
		if time.Since(row.UpdatedAt) < r.grace {
			continue
		}
		eligible = append(eligible, row)
	}
	sort.SliceStable(eligible, func(i, j int) bool {
		return eligible[i].LastActivity.Before(eligible[j].LastActivity)
	})

	deleted := 0
	for _, row := range eligible {
		if deleted >= over {
			break
		}
		ok, err := r.lister.IsRoutineSession(ctx, workspaceID, row.SessionID)
		if err != nil {
			slog.ErrorContext(ctx, "routine retention: re-verification read failed",
				"error", err.Error(), "workspaceID", workspaceID, "sessionId", row.SessionID)
			continue
		}
		if !ok {
			slog.WarnContext(ctx, "routine retention: re-verification refused the candidate",
				"workspaceID", workspaceID, "sessionId", row.SessionID)
			continue
		}
		if !r.deleter(ctx, workspaceID, podIP, row.SessionID) {
			continue
		}
		deleted++
	}
	if deleted > 0 {
		slog.InfoContext(ctx, "routine retention: pruned preserved routine sessions past the cap",
			"workspaceID", workspaceID, "cap", r.cap, "deleted", deleted, "remaining", len(rows)-deleted)
	}
	return deleted
}
