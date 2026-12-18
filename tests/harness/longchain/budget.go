// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package longchain

// budget.go — the tier-2 budget accounting (contract §2 B4 bounds, §5
// rule 4: "Budgets are acceptance-critical. Every tier-2/3 run carries
// turn/token/wall-time caps with loud exceed-failure … A runaway must
// fail cheap and diagnosable, never drain the gateway").
//
// The posted operating numbers are the #2387 decision of 2026-12-17
// (issue #2387, the tier-2 nightly caps): 50 turns / 200K input+output
// tokens combined / 30 min wall, per harness per nightly run. B4's ≥200
// turns reconcile with those caps through SEGMENTED runs + the carried
// ledger (see doc.go); a breach of any cap MID-segment is a loud typed
// failure, never a silent truncate.

import (
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
)

// PostedTier2Caps returns the #2387 posted decision's operating numbers
// as a Budget (the NoProgress/StatusWindow bounds stay parameterized —
// they are per-behavior bounds, not posted nightly caps).
func PostedTier2Caps() Budget {
	return Budget{
		MaxTurns:  50,
		MaxTokens: 200_000,
		MaxWall:   30 * time.Minute,
	}
}

// Budget is the per-run cap set (fresh per segment-run; the LEDGER is
// cumulative across segments — the caps bind the run, the ledger binds
// the chain).
type Budget struct {
	// MaxTurns is the run's turn cap (the posted number is 50).
	MaxTurns int
	// MaxTokens is the run's combined input+output token cap (the
	// posted number is 200K).
	MaxTokens int64
	// MaxWall is the run's wall-clock cap (the posted number is
	// 30 min).
	MaxWall time.Duration
	// NoProgress is the no-ledger-progress window (contract §2 B4's
	// parameterized stall bound; firing = typed NoProgressError +
	// dump).
	NoProgress time.Duration
	// StatusWindow is B3's bounded propagation window the chain
	// samples against (busy→idle must land within it at every
	// sampled point).
	StatusWindow time.Duration
}

// BudgetAccountant charges one run's consumption against its Budget.
// AdmitTurn runs before a send (a run may not START a turn past its cap
// — the runaway fails cheap); ChargeSettled runs after one (tokens +
// wall). Every breach is a typed *CapExceededError naming the cap, the
// run, and the partial ledger tail.
type BudgetAccountant struct {
	budget Budget
	runID  string
	start  time.Time
	turns  int
	tokens int64
}

// NewBudgetAccountant starts one run's accounting.
func NewBudgetAccountant(budget Budget, runID string) *BudgetAccountant {
	return &BudgetAccountant{budget: budget, runID: runID, start: time.Now()}
}

// TurnsCharged is the run's consumed turn count.
func (a *BudgetAccountant) TurnsCharged() int { return a.turns }

// TokensCharged is the run's consumed token count.
func (a *BudgetAccountant) TokensCharged() int64 { return a.tokens }

// Elapsed is the run's wall-clock age.
func (a *BudgetAccountant) Elapsed() time.Duration { return time.Since(a.start) }

// AdmitTurn admits one more turn into the run. A turn cap or wall-cap
// breach (starting a new turn past either) is the loud typed failure.
// ledgerTail is the partial-ledger witness the error carries.
func (a *BudgetAccountant) AdmitTurn(ledgerTail []string) error {
	if a.turns+1 > a.budget.MaxTurns {
		return &CapExceededError{Cap: CapTurns, RunID: a.runID, Limits: a.budget,
			Turns: a.turns, Tokens: a.tokens, Elapsed: a.Elapsed(), LedgerTail: ledgerTail}
	}
	if elapsed := a.Elapsed(); elapsed > a.budget.MaxWall {
		return &CapExceededError{Cap: CapWallTime, RunID: a.runID, Limits: a.budget,
			Turns: a.turns, Tokens: a.tokens, Elapsed: elapsed, LedgerTail: ledgerTail}
	}
	return nil
}

// ChargeSettled books a resolved turn's tokens and re-checks the caps
// (a token cap or a wall-cap crossed mid-run breaches LOUD). ledgerTail
// is the partial-ledger witness the error carries.
func (a *BudgetAccountant) ChargeSettled(tokens int64, ledgerTail []string) error {
	a.turns++
	a.tokens += tokens
	if a.budget.MaxTokens > 0 && a.tokens > a.budget.MaxTokens {
		return &CapExceededError{Cap: CapTokens, RunID: a.runID, Limits: a.budget,
			Turns: a.turns, Tokens: a.tokens, Elapsed: a.Elapsed(), LedgerTail: ledgerTail}
	}
	if elapsed := a.Elapsed(); elapsed > a.budget.MaxWall {
		return &CapExceededError{Cap: CapWallTime, RunID: a.runID, Limits: a.budget,
			Turns: a.turns, Tokens: a.tokens, Elapsed: elapsed, LedgerTail: ledgerTail}
	}
	return nil
}

// EnvWindowScale is the ONE window scale knob (the statusprop window
// discipline's twin): the REAL arms on a live pod scale the contract's
// parameterized windows via the knob, never by editing the constants.
// A malformed value fails LOUD — a silently-defaulted scale knob would
// let a loosened run masquerade as the contract's bounds.
const EnvWindowScale = "LONGCHAIN_WINDOW_SCALE"

// windowScale reads the scale knob (default 1 — the contract bounds'
// own magnitudes).
func windowScale() float64 {
	raw := strings.TrimSpace(os.Getenv(EnvWindowScale))
	if raw == "" {
		return 1
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || v <= 0 || math.IsNaN(v) {
		panic(fmt.Sprintf("longchain: %s=%q is malformed — a scale must be a positive finite number (loud, never a silent default)", EnvWindowScale, raw))
	}
	return v
}

func scaleDuration(d time.Duration) time.Duration {
	s := windowScale()
	if s == 1 {
		return d
	}
	scaled := time.Duration(float64(d) * s)
	if scaled < time.Millisecond {
		scaled = time.Millisecond
	}
	return scaled
}
