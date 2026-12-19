// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package longchain

// dump.go — the diagnostic dump artifact (contract §2 B4: "a mid-chain
// no-progress window FAILS the run loudly with a diagnostic dump (state,
// ledger, last events)"; §5 rule 4: the run "uploads the diagnostic dump
// on failure (state, ledger, last events)"). Every typed chain failure
// writes exactly one dump BEFORE the error returns, so even a red CI run
// carries its own diagnosis. A GREEN chain writes no dump.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The dump reason vocabulary (one dump per typed failure class).
const (
	DumpReasonNoProgress  = "no_progress"
	DumpReasonBudgetCap   = "budget_cap"
	DumpReasonStatusTruth = "status_truth"
	DumpReasonLedgerLoss  = "ledger_loss"
	DumpReasonTypedEnd    = "typed_end"
)

// Dump is the on-disk diagnostic artifact. Its fields are asserted by
// the suite (cap name, run id, ledger tail, last events — the contract's
// dump clause, pinned as content, not presence).
type Dump struct {
	WrittenAt time.Time `json:"writtenAt"`
	// Reason is the failure class (DumpReason*).
	Reason string `json:"reason"`
	// Cap names the breached budget cap (empty unless Reason is a
	// budget/no-progress breach).
	Cap string `json:"cap,omitempty"`
	// RunID is the segment-run's id; ChainID scopes the chain (the
	// carried ledger's id).
	RunID   string `json:"runId"`
	ChainID string `json:"chainId"`
	// Harness + ProcessModel name the handle and its §1.3 binding —
	// every artifact declares the witness it was asserted against.
	Harness       string `json:"harness"`
	ProcessModel  string `json:"processModel,omitempty"`
	SettleWitness string `json:"settleWitness,omitempty"`
	// Detail is the typed error's verbatim wording (the diagnosis).
	Detail string `json:"detail"`
	// Budget is the run's cap set.
	Budget Budget `json:"budget"`
	// Ledger state: started vs resolved turns, the one-line tail, and
	// the last events (the "no halt passes silently" evidence).
	LedgerTurnsStarted  int      `json:"ledgerTurnsStarted"`
	LedgerTurnsResolved int      `json:"ledgerTurnsResolved"`
	LedgerSettled       int      `json:"ledgerSettled"`
	LedgerToolCalls     int      `json:"ledgerToolCalls"`
	LedgerTail          []string `json:"ledgerTail"`
	LastEvents          []string `json:"lastEvents"`
}

// DefaultArtifactDir resolves the artifacts dir: env
// LONGCHAIN_ARTIFACTS_DIR, else os.TempDir()/llmsafespaces-longchain-
// artifacts. Tests pass their own dir explicitly (t.TempDir) and assert
// the content; the env override exists for the tier lanes' artifact
// upload wiring.
func DefaultArtifactDir() string {
	if dir := os.Getenv("LONGCHAIN_ARTIFACTS_DIR"); dir != "" {
		return dir
	}
	return filepath.Join(os.TempDir(), "llmsafespaces-longchain-artifacts")
}

// WriteDump writes the dump as JSON into dir and returns its path. The
// file name carries the reason + run id (an artifacts page scans it).
func WriteDump(dir string, d Dump) (string, error) {
	d.WrittenAt = time.Now()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", fmt.Errorf("longchain: dump mkdir %s: %w", dir, err)
	}
	name := fmt.Sprintf("longchain-dump-%s-%s.json", sanitizeName(d.Reason), sanitizeName(d.RunID))
	path := filepath.Join(dir, name)
	blob, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return "", fmt.Errorf("longchain: dump marshal: %w", err)
	}
	if err := os.WriteFile(path, blob, 0o644); err != nil {
		return "", fmt.Errorf("longchain: dump write %s: %w", path, err)
	}
	return path, nil
}

// sanitizeName keeps run ids / reasons file-name safe (chain ids may
// carry slashes via env overrides).
func sanitizeName(s string) string {
	repl := strings.NewReplacer("/", "_", "\\", "_", " ", "_", ":", "_")
	return repl.Replace(s)
}

// buildDump assembles the dump from the driver's live state — the one
// place the ledger's shape feeds the artifact, so every failure class
// dumps the SAME evidence set (state, ledger, last events).
func buildDump(reason, cap, detail string, runID string, cfg ChainConfig, flags HarnessFlags, ledger *Ledger, ledgerTail int) Dump {
	return Dump{
		Reason:              reason,
		Cap:                 cap,
		RunID:               runID,
		ChainID:             cfg.ChainID,
		Harness:             string(cfg.Harness),
		ProcessModel:        flags.ProcessModel,
		SettleWitness:       flags.SettleWitness,
		Detail:              detail,
		Budget:              cfg.Budget,
		LedgerTurnsStarted:  ledger.Count(),
		LedgerTurnsResolved: ledger.ResolvedCount(),
		LedgerSettled:       ledger.SettledCount(),
		LedgerToolCalls:     ledger.ToolCallTotal(),
		LedgerTail:          ledger.Tail(ledgerTail),
		LastEvents:          ledger.EventTail(20),
	}
}
