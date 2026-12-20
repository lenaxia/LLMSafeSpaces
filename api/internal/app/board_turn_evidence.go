// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_turn_evidence.go — the #1832 WS4 stillborn guard's production
// evidence source: the session index's message_count (agentd-maintained,
// the same counter session_metadata serves). A session id is a globally
// unique platform key, so the lookup needs no workspace scoping.
//
// The honesty mapping (corrected 2026-12-20 — the pickup-starvation
// storm): a MISSING row is UNKNOWN, never zero. The old mapping ("never
// indexed = never turned") assumed the index was complete at consult
// time; it is event-fed and demonstrably is not — the storm declared
// zero_turn_evidence on a session whose index row held 112 live
// messages (the row lagged the verdict, and sessions the projection
// never saw read the same). An evidence consult that cannot answer is
// an error — the board's consumers (the spawn-death scan, the bounce
// pre-check) already treat an error as skip/defer (unknown is never
// death, never zero, per the #2124 honest direction). Only a PRESENT
// row can answer: message_count 0 is the stillborn trigger, positive
// counts refute it.

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrTurnEvidenceUnknown reports a consult that cannot answer: the
// index holds no row for the session. A lagging event-fed index, a
// session the projection never saw, and a hard-deleted session all
// present identically — none is evidence about turns. Consumers must
// treat it as skip/defer, never as zero (the 2026-12-20 storm's class:
// false stillborn verdicts on live, turned sessions).
var ErrTurnEvidenceUnknown = errors.New("board: turn evidence: no index row (unknown — never zero)")

// boardTurnEvidence adapts the session index to the board seam.
type boardTurnEvidence struct {
	pool *pgxpool.Pool
}

// SessionTurnEvidence reports the session's message count. A row the
// index never recorded answers ErrTurnEvidenceUnknown — unknown is
// never zero (the stillborn guard's trigger is a PRESENT row with
// message_count 0, the indexed-but-quiet shape, not an absent one).
func (b *boardTurnEvidence) SessionTurnEvidence(ctx context.Context, sessionID string) (int, error) {
	if b == nil || b.pool == nil {
		return 0, fmt.Errorf("board: turn evidence: no pool")
	}
	var n int
	err := b.pool.QueryRow(ctx,
		`SELECT message_count FROM session_index WHERE session_id = $1`, sessionID).Scan(&n)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, ErrTurnEvidenceUnknown // never indexed = unknown, never zero
		}
		return 0, err
	}
	return n, nil
}
