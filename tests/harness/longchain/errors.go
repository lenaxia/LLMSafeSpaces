// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package longchain

// errors.go — the typed failure vocabulary of the B4 chain. Every
// mid-chain failure is a typed fact carrying the diagnosis (the cap, the
// run, the partial ledger) — never silence (contract §2 B0/B4, §5 rule 4:
// budgets are acceptance-critical, loud-exceed, never quiet truncation).

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrUnknownHarness marks a harness handle the ONE registry does not
// carry (or a registry entry with no §1.3 binding): the suite fails
// typed BEFORE any turn drives — a harness name is never guessed.
var ErrUnknownHarness = errors.New("longchain: unknown harness handle (the §1.3 binding table is the vocabulary; a difference not in the registry is a defect — contract §1.3)")

// ErrCarriedLedger marks a carried ledger that cannot be resumed: a
// corrupt file, a shortfall against its own declared count, a record
// that starts but never resolved. Resuming into a half-ledger silently
// would be the IC-0 loss shape; the resume fails loud instead.
var ErrCarriedLedger = errors.New("longchain: carried ledger unusable")

// The budget-cap names. A CapExceededError always names one of these.
const (
	CapTurns      = "turns"       // the per-run turn cap (the #2387 posted number: 50/night/harness)
	CapTokens     = "tokens"      // the per-run combined input+output token cap (200K posted)
	CapWallTime   = "wall_time"   // the per-run wall-clock cap (30 min posted)
	CapNoProgress = "no_progress" // the no-ledger-progress window (parameterized; contract §2 B4 bounds)
)

// CapExceededError is the LOUD budget-cap breach (contract §5 rule 4):
// it names the cap, the run, the consumption against the limit, and the
// partial ledger tail. The run FAILS on exceed — it never truncates
// quietly; the ledger's partial progress is carried before this error
// is returned.
type CapExceededError struct {
	Cap     string
	RunID   string
	Limits  Budget
	Turns   int
	Tokens  int64
	Elapsed time.Duration
	// LedgerTail is the partial ledger's one-line tail (the breach's
	// witness: exactly where the run stopped).
	LedgerTail []string
}

func (e *CapExceededError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "budget cap exceeded — cap=%s run=%s ", e.Cap, e.RunID)
	switch e.Cap {
	case CapTurns:
		fmt.Fprintf(&b, "turns=%d limit=%d ", e.Turns, e.Limits.MaxTurns)
	case CapTokens:
		fmt.Fprintf(&b, "tokens=%d limit=%d ", e.Tokens, e.Limits.MaxTokens)
	case CapWallTime:
		fmt.Fprintf(&b, "elapsed=%s limit=%s ", e.Elapsed, e.Limits.MaxWall)
	}
	fmt.Fprintf(&b, "(the #2387 posted caps fail LOUDLY — never a silent truncate); partial ledger tail: %s", strings.Join(e.LedgerTail, " | "))
	return b.String()
}

// NoProgressError is the no-progress timeout firing mid-chain (contract
// §2 B4: "a mid-chain no-progress window FAILS the run loudly with a
// diagnostic dump — a halt can never pass silently"). The turn that
// stalled stays UNRESOLVED in the ledger — the halt is itself recorded,
// never swallowed.
type NoProgressError struct {
	RunID          string
	Window         time.Duration
	TurnIndex      int // the in-flight turn the window expired on
	LastProgressAt time.Time
	LedgerTail     []string
}

func (e *NoProgressError) Error() string {
	return fmt.Sprintf(
		"no-progress timeout — run=%s no ledger progress for %s (the in-flight turn %d never resolved; last progress at %s); partial ledger tail: %s — a halt can never pass silently (contract §2 B4)",
		e.RunID, e.Window, e.TurnIndex, e.LastProgressAt.Format(time.RFC3339Nano), strings.Join(e.LedgerTail, " | "))
}

// StatusTruthError is B3's status-truth violation at chain depth: a
// sampled point's status did not match actual state within the bounded
// propagation window (the latched-busy wedge class, IC-4). The unknown
// status degrades conservatively (never idle-by-default) and breaches
// the window LOUD.
type StatusTruthError struct {
	RunID     string
	TurnIndex int
	Phase     string // "pre_send" | "post_settle"
	Got       string
	Window    time.Duration
}

func (e *StatusTruthError) Error() string {
	return fmt.Sprintf(
		"status truth violated — run=%s turn=%d phase=%s status=%q did not settle to idle within %s (the busy latched: IC-4, contract §2 B3 at chain depth)",
		e.RunID, e.TurnIndex, e.Phase, e.Got, e.Window)
}

// LedgerLossKind enumerates the ledger/transcript completeness failures
// (the IC-0 loss shapes B4 pins).
type LedgerLossKind string

const (
	LossUnresolvedTurn   LedgerLossKind = "unresolved_turn"    // started but never settled-or-typed (the halt shape)
	LossIndexGap         LedgerLossKind = "index_gap"          // the 1..N contiguity broke
	LossTranscriptCount  LedgerLossKind = "transcript_count"   // the transcript's count ≠ the ledger's (the no-loss arm)
	LossToolDensity      LedgerLossKind = "tool_density"       // the chain's tool-call density below the end-condition bound
	LossHistoryToolTotal LedgerLossKind = "history_tool_total" // the transcript walk's tool-part count ≠ the ledger's
)

// LedgerLossError is the ledger-completeness / no-loss failure: every
// turn accounted, the transcript's turn count equal to the drive's
// ledger count, the density bound met. Any shortfall is typed and loud.
type LedgerLossError struct {
	Kind   LedgerLossKind
	RunID  string
	Detail string
}

func (e *LedgerLossError) Error() string {
	return fmt.Sprintf("ledger/end-condition violation — run=%s kind=%s: %s (contract §2 B4: no halt, no stall, no loss)", e.RunID, e.Kind, e.Detail)
}
