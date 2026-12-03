// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_death.go — #2124's provably-dead consult: the production
// AssigneeDeathSource over the session index (the same store
// session_metadata serves, the same pool the turn-evidence source
// reads). The honest mapping for THIS seam (deliberately narrower than
// the liveness adapter's — the questions differ):
//
//   - row absent            → gone (no session record: the #2124 class
//     — session_metadata/session_read answering not-found)
//   - row present, deleted_at NOT NULL → gone (the soft delete is a
//     deliberate write — provably gone)
//   - row present, deleted_at NULL     → not gone
//   - query failure         → error (UNKNOWN — never death; the engine's
//     safe direction refuses every escape on an unanswerable question)
//
// The row-absent arm is the whole point, and its lag risk (the index
// is event-fed) is bounded engine-side by the dead-claim grace: the
// escape and the failed-fire scan only act on claims past
// stage_entered_at + LeaseDuration + DeadClaimGrace, so a
// not-yet-propagated fresh session can never read as dead.

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// boardDeathSource adapts the session index to the #2124 death seam.
type boardDeathSource struct {
	pool *pgxpool.Pool
}

// SessionRecordGone reports whether the assignee's session record
// provably no longer exists (row absent or soft-deleted). An error
// means unknown — the caller must treat that as NOT dead.
func (b *boardDeathSource) SessionRecordGone(ctx context.Context, sessionID string) (bool, error) {
	if b == nil || b.pool == nil {
		return false, errors.New("board: death source: no pool")
	}
	var deletedAt *time.Time
	err := b.pool.QueryRow(ctx,
		`SELECT deleted_at FROM session_index WHERE session_id = $1`, sessionID).Scan(&deletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil // no session record — the provably-dead class
	}
	if err != nil {
		return false, err
	}
	return deletedAt != nil, nil
}

// compile-time contract: the adapter satisfies the seam.
var _ board.AssigneeDeathSource = (*boardDeathSource)(nil)
