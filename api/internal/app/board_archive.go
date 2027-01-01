// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_archive.go — the M1 archive verb's production wiring (#2265,
// design 0076 §3.3): the board engine hands the terminal story's
// census-clean session HERE, and the app executes the platform archive
// in-process (the API and the session index share the platform DB):
//
//   - MARKER first: sessionindex.SetArchived (workspace-scoped,
//     owner-check-free — the engine has no user; the user surface's
//     verifyOwner would violate board ownership-agnosticism). The
//     marker is the truth: archived ids are refused at the API proxy
//     BEFORE any adapter call, so they can never be re-attached as
//     live children — the #2265 rebuild half.
//   - SSE second: proxyHandler.PublishSessionArchived — the
//     session.status: archived frame on the workspace + user streams
//     (publishing after persistence; every open tab converges).
//   - RELEASE third, best-effort: the pod-side stop leg (§3.5) —
//     shrink the LIVE fleet (the accumulation-within-a-pod-lifetime
//     half). Marker-first is the conservative order: a failed release
//     leaves an archived-but-idle child (no new turns can be
//     DISPATCHED to it — the proxy refuses sends to archived ids) that
//     the sweep's idempotent re-run or the next pod restart retires;
//     never a live-but-unarchived child that was just stopped.
//
// Failure contract: the marker's error RETURNS (the board logs it
// loudly and the RC6 sweep re-runs the verb — idempotent); the release
// leg's failure is logged here and does NOT fail the archive.

import (
	"context"
	"fmt"
	"log/slog"

	apiwf "github.com/lenaxia/llmsafespaces/api/internal/workflows"
	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// boardSessionArchiveIndex is the marker leg's dependency (satisfied by
// *sessionindex.Service — the engine-facing, owner-check-free half of
// the #1627 archive lifecycle).
type boardSessionArchiveIndex interface {
	SetArchived(ctx context.Context, workspaceID, sessionID string, archived bool) error
}

// boardSessionArchivePublisher is the SSE leg's dependency (satisfied
// by *handlers.ProxyHandler.PublishSessionArchived).
type boardSessionArchivePublisher func(workspaceID, sessionID string, archived bool)

// newBoardSessionArchiver builds the board.WithSessionArchiver seam
// closure. scope resolves (owner, target workspace) for the release
// leg's adapter addressing (the task's project — the board passes the
// workspace as the verb's first argument; the owner is only the
// adapter's routing key); sender carries the release + phrase
// resolution (the #1959c discipline: a PHRASE-form stored identity
// resolves to its RAW harness id before the adapter call — a phrase
// posted to a raw-keyed route is a deterministic 404).
func newBoardSessionArchiver(scope boardScopeResolver, sender boardV1Sender, index boardSessionArchiveIndex, publish boardSessionArchivePublisher) board.SessionArchiver {
	return func(ctx context.Context, workspaceID, sessionID, taskShortID, reason string) error {
		if apiwf.IsProtectedSession(ctx, workspaceID, sessionID) {
			// tsk-junior-henna-wounds: the board never archives the
			// workspace orchestrator.
			slog.InfoContext(ctx, "board: session archive skipped — the session is the workspace orchestrator",
				"workspace_id", workspaceID, "session_id", sessionID, "task_short_id", taskShortID)
			return nil
		}
		// MARKER FIRST (the archive's truth — its failure returns for
		// the sweep's idempotent re-run).
		if err := index.SetArchived(ctx, workspaceID, sessionID, true); err != nil {
			return fmt.Errorf("board: session archive marker: %w", err)
		}
		// SSE second (projection after persistence — subscribers never
		// see a state the DB does not hold).
		if publish != nil {
			publish(workspaceID, sessionID, true)
		}
		// RELEASE third (best-effort — logged, never failed).
		if taskShortID == "" {
			return nil
		}
		userID, ws, err := scope(ctx, taskShortID)
		if err != nil || ws != workspaceID || userID == "" {
			slog.WarnContext(ctx, "board: session archive release leg skipped — task scope unresolvable (the marker stands; a pod restart retires the idle child)",
				"workspace_id", workspaceID, "session_id", sessionID, "task_short_id", taskShortID, "err", errStringOf(err))
			return nil
		}
		raw, err := sender.ResolveSessionRef(ctx, ws, sessionID)
		if err != nil {
			// An unresolvable phrase after the marker write: the session
			// is gone from the registry (already reaped) — nothing to
			// stop. The archive stands.
			slog.DebugContext(ctx, "board: session archive release leg skipped — session ref unresolved (already gone?)",
				"workspace_id", workspaceID, "session_id", sessionID, "err", err.Error())
			return nil
		}
		if err := sender.Release(ctx, userID, ws, raw); err != nil {
			slog.WarnContext(ctx, "board: session archive release leg failed — archived-but-live child; the RC6 sweep re-runs the verb idempotently",
				"workspace_id", workspaceID, "session_id", sessionID, "resolved", raw, "task_short_id", taskShortID, "err", err.Error())
		}
		return nil
	}
}

// errStringOf renders a nil-safe error string for the warn lines.
func errStringOf(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
