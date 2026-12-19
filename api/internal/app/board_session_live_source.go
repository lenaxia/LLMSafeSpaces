// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_session_live_source.go — the chain reconcile's live-process leg
// (pkg/board/resume_reconcile.go's SessionLiveSource): the production
// adapter over the resolver host's wsstate Store — the workspace's
// ACTIVE session set, the platform's operational "this session has a
// live process" memory (admission on live contact + the auto-recovery
// TTL + the boot-epoch converge pass that clears a proven-restarted
// pod's stale entries, proxy_state_converge.go).
//
// WHY THIS SET AND NOT THE SESSION INDEX: the index is control-plane
// DB state — its rows persist across a pod recreation, and the harness
// store's boot reseed re-attests every historical session, so a
// refresh-killed session still "resolves" there. That vouch is exactly
// what starved the 2026-12-15 dispatch window (the incident: two 24h
// leases from refresh-killed sessions held both heavy-mint slots while
// the ready set sat unclaimed; the idle-suspend then entombed the
// starvation — the drive skips suspended workspaces and the freeze
// renewed the ghost leases). The ACTIVE set is evidence-driven: a dead
// session's stale entry is cleared by the converge pass, a live one is
// admitted on contact.
//
// Call hygiene (the seams' house rule): one store read per workspace
// per sweep — an in-memory map read or one Redis SMEMBERS — never a
// Kubernetes round trip; the answer is keyed on the RAW session ids
// the board scan hands over (the #1756 phrase resolution happens
// engine-side, resume_reconcile.go's resolveAssigneeRaw). A nil store
// function or a nil store answers the empty set — the honest
// no-evidence posture (absence of evidence never decodes as life, and
// an empty set vouches nothing; the arm's nil-seam inert contract is
// upstream).
import (
	"context"
	"errors"

	"github.com/lenaxia/llmsafespaces/api/internal/services/wsstate"
	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// errLiveLegUnwired is the adapter's dark answer when no store is
// installed (the arm skips its reaps on a dark leg — the suspend
// source's "a broken source must not freeze the fleet" mirror).
var errLiveLegUnwired = errors.New("board: session live leg unwired (no wsstate store installed)")

// newBoardSessionLiveSource builds the production SessionLiveSource
// over the resolver host's state store accessor (State() is
// lazy-init/race-free — #1641 r2 — and returns whatever store the
// wiring installed: in-memory or the Redis backend).
func newBoardSessionLiveSource(store func() wsstate.Store) board.SessionLiveSource {
	return boardSessionLiveSource{store: store}
}

type boardSessionLiveSource struct {
	store func() wsstate.Store
}

// LiveSessions answers the workspace's ACTIVE session set (the
// board scan's raw-id keys), gated on the backend's own health: a
// PING FAILURE IS DARK — the answer cannot distinguish "no sessions"
// from "cannot ask" (GetActiveSessions swallows backend errors by
// contract), and a dark leg must read as an ERROR upstream, never as
// an empty fleet (the mass-reap failure direction). A nil store
// function or a nil store is ALSO dark (unwired = cannot ask) — the
// honest no-evidence posture; the arm's nil-seam inert contract is
// upstream.
func (s boardSessionLiveSource) LiveSessions(ctx context.Context, workspaceID string) (map[string]bool, error) {
	if s.store == nil {
		return nil, errLiveLegUnwired
	}
	st := s.store()
	if st == nil {
		return nil, errLiveLegUnwired
	}
	if err := st.Ping(ctx); err != nil {
		return nil, err
	}
	ids := st.GetActiveSessions(ctx, workspaceID)
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}
