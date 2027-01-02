// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"context"
	"log/slog"

	"github.com/lenaxia/llmsafespaces/pkg/shortid"
)

// session_index_sweep.go — #2470's second leg: the reconciler sweeps the
// index gap for EXACTLY the sessions the board already claims.
//
// The root cause (#2470): board workers were created inside the workspace
// pod with NOTHING registering them in the platform's session index — the
// index is what mints the 3-word name (EnsureSessionRegistered,
// short_session_ids.go:88), the spawner never called it, and the proxy's
// background cleanup (proxy_session_index.go backfillShortIDs) only fixes
// sessions ALREADY in the index (it walks ListByWorkspace's rows). A
// worker got a name only by accident, when an unrelated path happened to
// see it (the context-usage updates streamed from the pod,
// proxy_usagestream.go:421 — the accident #2367's lane tears kill). The
// cascade on the #2420/#2446 run: raw-ID claims (the read edge's
// raw + assignee_session_deprecated shape), unroutable send_message
// ("session not found in this workspace" for sessions session_list
// itself returned), generation_unhealthy spam, ghost claims blocking
// every manager verb, and a missing Workers group (the sidebar is built
// from the index — a worker not in it isn't listed at all).
//
// The FIRST leg is the spawner registering at the mint
// (api/internal/app/board_spawner.go — the session registry's Create immediately
// after the session is created, before the claim is recorded). This sweep
// is the belt beneath it: the reconciler knows the claims (the tasks'
// assignee ids), so the index gap for exactly those ids is REPAIRABLE
// HERE — not left to the usagestream's accident paths. A live claim whose
// owning session the index cannot resolve is what the phantom reap
// (phantom_reap.go) is forced to read as a ghost; the sweep runs BEFORE
// that verdict, so a repairable gap heals instead of reaping a live
// worker. A claim whose session has a DELETED index row is NOT repaired:
// the mint cannot resurrect it (ON CONFLICT DO NOTHING never clears
// deleted_at) and the reap owns that verdict — the row is excluded so the
// sweep never counts a permanent gap as repaired, sweep after sweep.
//
// ID1 (session anti-entropy): the sweep no longer mints. It resolves each
// gap through the registry's adopter: a by-id harness probe, then an
// existence-checked Create (the parent comes from the harness). A claim
// on a session the harness does not hold gets no row — that is
// runtime-plane drift (RT2's orphan reaper), not an identity create. The
// sweep is bounded (a single pass adopts at most sessionIndexRepairBudget
// gaps — the
// shortIDBackfillBudget posture: the steady state is zero gaps, the
// budget only paces a catch-up storm).

// sessionIndexRepairBudget bounds one pass's mint count (the
// shortIDBackfillBudget posture — proxy_session_index.go): steady state
// is zero gap rows; the budget only paces the catch-up.
const sessionIndexRepairBudget = 25

// rcSessionIndexRepair adopts every live board-claimed session the
// session index cannot resolve, up to the budget. Returns the repaired
// count (gaps the adopter resolved to a row).
// Best-effort per row — the sweep converges, never errors the pass.
//
// The gap predicate is the phantom reap's own resolution shape (both
// identity forms — the raw harness id the spawn stamps, and the #1756
// wire phrase): a claim resolvable EITHER way is not a gap, so the sweep
// and the reap can never disagree about the same claim. A claim whose
// assignee IS phrase-shaped but rowless is skipped, never minted for:
// a phrase-keyed row would be the #1817 phantom-row class (a session
// row keyed by the phrase itself); that identity's death is the depose/
// #1850 machinery's business, not a mint repair.
func (s *Service) rcSessionIndexRepair(ctx context.Context) (int, error) {
	if s.sessionIndex == nil {
		return 0, nil
	}
	rows, err := s.q().Query(ctx, `
		SELECT DISTINCT p.target_workspace_id::text, t.assignee_session
		FROM tasks t
		JOIN projects p ON p.id = t.project_id
		WHERE t.claim_token IS NOT NULL
		  AND COALESCE(t.assignee_session, '') <> ''
		  AND p.target_workspace_id IS NOT NULL
		  -- the gap: the claim's session resolves in NO live index row
		  -- (either identity form — the reap's own NOT EXISTS shape)
		  AND NOT EXISTS (
		      SELECT 1 FROM session_index si
		      WHERE si.workspace_id = p.target_workspace_id::text
		        AND si.deleted_at IS NULL
		        AND (si.session_id = t.assignee_session
		             OR lower(si.short_id) = lower(t.assignee_session)))
		  -- a DELETED row is the reap's verdict, not a repairable gap:
		  -- the mint cannot un-delete, so claiming it would re-count the
		  -- same permanent gap every sweep
		  AND NOT EXISTS (
		      SELECT 1 FROM session_index si2
		      WHERE si2.workspace_id = p.target_workspace_id::text
		        AND (si2.session_id = t.assignee_session
		             OR lower(si2.short_id) = lower(t.assignee_session)))
		  -- S4: a TOMBSTONED session was deleted — not a gap. Register
		  -- would refuse it anyway; excluding it keeps the budget for
		  -- real gaps (the claim itself is the phantom reap's business)
		  AND NOT EXISTS (
		      SELECT 1 FROM session_tombstones st
		      WHERE st.workspace_id = p.target_workspace_id::text
		        AND st.session_id = t.assignee_session)
		LIMIT $1`, sessionIndexRepairBudget)
	if err != nil {
		return 0, err
	}
	defer rows.Close()

	type gap struct{ ws, session string }
	var gaps []gap
	for rows.Next() {
		var ws, session string
		if err := rows.Scan(&ws, &session); err != nil {
			return 0, err
		}
		// Phrase-shaped assignees are never minted for (the doc block).
		if shortid.IsShortIDForm(session) {
			continue
		}
		gaps = append(gaps, gap{ws: ws, session: session})
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}

	repaired := 0
	for _, g := range gaps {
		// ID1: the registry's adopter — the #2470 blind re-mint is gone.
		// A by-id harness probe, then an existence-checked Create; ""
		// for a session the harness does not hold (or an indeterminate
		// probe — the next pass retries).
		if phrase := s.sessionIndex.Adopt(ctx, g.ws, g.session); phrase != "" {
			repaired++
		}
	}
	if repaired > 0 {
		slog.InfoContext(ctx, "board: session-index gap swept — board-claimed sessions resolved",
			"repaired", repaired)
	}
	return repaired, nil
}
