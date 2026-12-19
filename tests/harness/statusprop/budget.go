// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package statusprop

// budget.go — the #2387 budget discipline (tier-2/3): "budgets are
// acceptance-critical... A runaway must fail cheap and diagnosable,
// never drain the gateway" (governance rule 4). The posted decision
// (#2387, the README's run-discipline lane) caps 50 turns / 200K
// tokens / 30 min per harness per night; THIS suite owns the WALL-TIME
// cap (its turns are few and its tokens ride the harness's own
// accounting): a run whose wall clock crosses the cap fails LOUDLY
// naming the cap, the run, and the partial ledger — never a silent
// truncate.
//
// The cap binds the REAL-LLM arms (the fake legs are deterministic and
// sub-second); the ledger they dump is the per-leg accounting the
// driver records.

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
)

// Budget cap env knobs (the #2387 decision's parameterization).
const (
	// EnvWallTimeBudget caps ONE harness's full matrix run (default 30m
	// — the nightly's per-harness-per-night wall clock).
	EnvWallTimeBudget = "STATUSPROP_WALL_TIME_BUDGET"
	// EnvLegBudget caps ONE matrix leg (default 90s — a leg that cannot
	// converge inside its own budget fails now, with its partial state,
	// instead of starving the run's remaining legs).
	EnvLegBudget = "STATUSPROP_LEG_BUDGET"
)

// RunBudget is one run's wall-time budget + its partial ledger.
type RunBudget struct {
	// Total is the run's wall-time cap.
	Total time.Duration
	// Leg is one leg's wall-time cap.
	Leg time.Duration

	start     time.Time
	ledger    []budgetEntry
	startedBy string
}

type budgetEntry struct {
	leg     string
	spent   time.Duration
	outcome string // pass | skip | FAIL
}

// BudgetFromEnv resolves the caps (defaults are the #2387 decision's
// numbers; a malformed value fails LOUD — a silently-defaulted cap is
// a loosened run wearing the cap's name).
func BudgetFromEnv() RunBudget {
	return RunBudget{
		Total: budgetEnvDuration(EnvWallTimeBudget, 30*time.Minute),
		Leg:   budgetEnvDuration(EnvLegBudget, 90*time.Second),
	}
}

func budgetEnvDuration(name string, def time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return def
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		panic(fmt.Sprintf("statusprop: %s=%q is malformed — a budget must be a positive duration (loud, never a silent default)", name, raw))
	}
	return d
}

// Start marks the run's wall clock.
func (b *RunBudget) Start(run string) {
	b.start = time.Now()
	b.startedBy = run
	b.ledger = nil
}

// CheckLeg verifies the run's wall clock BEFORE the leg runs; a breach
// returns the typed error naming the cap, the value, the elapsed time,
// and the partial ledger. The LEG cap is deliberately NOT checked here:
// this check reads the RUN's cumulative clock, and comparing it against
// the per-leg cap was the budget bug the 2026-12-18 local-spawn leg
// caught (a 38s restore leg "breached" at the run's 1m57s cumulative
// mark — the run's clock wearing the leg cap's name, every leg after
// the 90th second red regardless of its own duration). The leg's own
// bound rides the leg ctx (timeoutCtx: WithTimeout(b.Leg, scaled) — a
// leg can never outlive its budget silently); the ledger's per-leg
// spent column keeps the accounting honest.
func (b *RunBudget) CheckLeg(leg string) error {
	return b.check(b.Total, EnvWallTimeBudget, "run ["+leg+"]")
}

func (b *RunBudget) check(cap time.Duration, env, what string) error {
	elapsed := time.Since(b.start)
	if elapsed <= cap {
		return nil
	}
	return &BudgetBreach{
		Cap:     cap,
		Env:     env,
		Scope:   what,
		Elapsed: elapsed,
		Run:     b.startedBy,
		Ledger:  b.dump(),
	}
}

// Record lands one leg's outcome in the partial ledger (the dump's
// rows).
func (b *RunBudget) Record(leg string, spent time.Duration, outcome string) {
	b.ledger = append(b.ledger, budgetEntry{leg: leg, spent: spent, outcome: outcome})
}

// dump renders the partial ledger (sorted by spend, worst first — the
// diagnosable shape).
func (b *RunBudget) dump() string {
	rows := append([]budgetEntry(nil), b.ledger...)
	sort.Slice(rows, func(i, j int) bool { return rows[i].spent > rows[j].spent })
	var sb strings.Builder
	fmt.Fprintf(&sb, "partial ledger (%d legs accounted):\n", len(rows))
	for _, r := range rows {
		fmt.Fprintf(&sb, "  %-58s spent %-10s %s\n", r.leg, r.spent.Truncate(time.Millisecond), r.outcome)
	}
	return sb.String()
}

// BudgetBreach is the typed cap breach (governance rule 4's loud
// exceed-failure).
type BudgetBreach struct {
	Cap     time.Duration
	Env     string
	Scope   string
	Elapsed time.Duration
	Run     string
	Ledger  string
}

// Error renders the breach: the cap, the run, the partial state.
func (e *BudgetBreach) Error() string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "BUDGET BREACH: %s cap %s exceeded on run %q — scope %q elapsed %s\n",
		e.Env, e.Cap, e.Run, e.Scope, e.Elapsed.Truncate(time.Millisecond))
	sb.WriteString("the run fails LOUDLY with its partial state (never a silent truncate — #2387):\n")
	sb.WriteString(e.Ledger)
	return sb.String()
}
