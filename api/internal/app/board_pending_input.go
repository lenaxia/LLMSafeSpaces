// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_pending_input.go — #2127's production PendingInputSource wiring.
//
// The composition itself moved to pkg/board (pending_input_source.go) as
// the EXPORTED NewAdapterPendingInputSource — the harness-behavior
// question/callback suite (tests/harness/questioncallback) composes the
// SAME source over the legs' real adapters, so the production wiring and
// the suite's world are one implementation. This file keeps the app-side
// delegate wiring (the phrase lookup over the platform's pool lives in
// board_worker_comms.go — the same lookup every board comms seam rides).

import (
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// boardPendingInputSource is the app-side alias of the production source
// (the compile-level pin lives in board_pending_input_test.go).
type boardPendingInputSource = board.PendingInputSource

// newBoardPendingInputSource builds the production source: the
// seamless-lease adapter (the same delegate the worker-comms seams ride)
// plus the platform phrase registry consult (boardPhraseLookupFor —
// board_worker_comms.go).
func newBoardPendingInputSource(delegate agent.Adapter, lookup boardPhraseLookup) board.PendingInputSource {
	return board.NewAdapterPendingInputSource(delegate, board.PhraseLookup(lookup))
}
