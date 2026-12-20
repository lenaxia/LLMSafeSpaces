// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_death.go — #2124's provably-dead consult: the production
// AssigneeDeathSource over the session index (the same store
// session_metadata serves, the same pool the turn-evidence source
// reads). The honesty mapping (corrected 2026-12-20 — the
// pickup-starvation storm):
//
//   - row present, deleted_at NOT NULL → gone (the soft delete is a
//     deliberate write — provably gone)
//   - row present, deleted_at NULL     → not gone
//   - row ABSENT                       → UNKNOWN (error) — never death
//   - query failure                    → error (UNKNOWN — never death)
//
// The old mapping answered gone for an absent row ("no session record:
// the #2124 class"). That arm's safety argument assumed the index was
// complete at consult time and that every stored ref was raw-keyed; the
// storm broke both assumptions at once — PHRASE-form assignees (the
// session_index.short_id identity, never a session_id row) and a
// lagging event-fed index minted session_record_gone verdicts on
// sessions that were alive. An absent row cannot distinguish "deleted
// past the soft delete" from "never ingested" from "the wrong identity
// form" — so it answers nothing. The dead-claim escape keeps its
// provable arm (the soft-deleted row), the spawn-death scan skips the
// unknown, and a genuinely-dead claimant still converges through the
// lease-lapse ladder — the safe direction on an unanswerable question,
// exactly as the seam's own contract states.

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// ErrSessionRecordUnknown reports a death consult that cannot answer:
// the index holds no row for the session. Absent is NOT gone — the
// index is event-fed (lag) and stores two identity forms (the raw
// session_id and the short_id phrase), so an absent row cannot
// distinguish deletion from never-ingested from a wrong-form lookup.
// Consumers must treat it as NOT dead (unknown is never death — the
// #2124 contract's own safe direction).
var ErrSessionRecordUnknown = errors.New("board: death source: no index row (unknown — never death)")

// boardDeathSource adapts the session index to the #2124 death seam.
type boardDeathSource struct {
	pool *pgxpool.Pool
}

// SessionRecordGone reports whether the assignee's session record
// PROVABLY no longer exists: a soft-deleted row is gone; a live row is
// not; an ABSENT row is unknown (error) — never death.
func (b *boardDeathSource) SessionRecordGone(ctx context.Context, sessionID string) (bool, error) {
	if b == nil || b.pool == nil {
		return false, errors.New("board: death source: no pool")
	}
	var deletedAt *time.Time
	err := b.pool.QueryRow(ctx,
		`SELECT deleted_at FROM session_index WHERE session_id = $1`, sessionID).Scan(&deletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrSessionRecordUnknown // absent = unknown — never death
	}
	if err != nil {
		return false, err
	}
	return deletedAt != nil, nil
}

// compile-time contract: the adapter satisfies the seam.
var _ board.AssigneeDeathSource = (*boardDeathSource)(nil)
