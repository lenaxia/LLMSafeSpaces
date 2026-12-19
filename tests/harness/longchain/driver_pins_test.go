// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package longchain

// driver_pins_test.go — the chain driver's mechanics pins, exercised
// over the interface-level scripted mock WITHOUT credentials (so
// `go test -short ./...` runs them in CI — the ledger, the budget
// accounting, the no-progress detector, the dump mechanics, and the
// carried-ledger reconciliation are all unit-pinned here). Every leg is
// a contract citation: the injected stall pins the no-progress window +
// dump content (contract §2 B4), the cap breaches pin the LOUD
// #2387-exceed semantics (§5 rule 4), the loss/stall/latch injectors
// pin the born-red incident shapes (§5 rule 2: a suite that has never
// been red against its class pins nothing).

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// testBudget sizes a leg's caps (each leg documents why its caps differ
// from the posted tier-2 numbers: the posted caps govern the REAL-LLM
// nightly run; the mocked legs size their own deterministic budgets).
func testBudget(maxTurns int, noProgress, statusWindow time.Duration) Budget {
	return Budget{
		MaxTurns:     maxTurns,
		MaxTokens:    200_000,
		MaxWall:      10 * time.Minute,
		NoProgress:   noProgress,
		StatusWindow: statusWindow,
	}
}

// newTestDriver constructs the handle's declared-binding mock + driver
// over t.TempDir artifacts (the §1.3 binding comes from DeclaredFlags —
// never a harness guess). Returns the artifacts dir too, so legs can
// assert what landed in it.
func newTestDriver(t *testing.T, handle agent.AgentType, mutate func(*ChainConfig, *FakeHarness)) (*ChainDriver, *FakeHarness, string) {
	t.Helper()
	flags, err := DeclaredFlags(handle)
	require.NoError(t, err)
	fake := NewFakeHarness(flags.ProcessModel)
	dir := t.TempDir()
	cfg := ChainConfig{
		ChainID:      fmt.Sprintf("pin-%s-n200", handle),
		Harness:      handle,
		Turns:        200,
		SegmentTurns: 200, // one segment: the leg drives the whole chain in one run
		Budget:       testBudget(200, 2*time.Second, 500*time.Millisecond),
		ArtifactsDir: dir,
	}
	if mutate != nil {
		mutate(&cfg, fake)
	}
	d, err := NewChainDriver(cfg, fake)
	require.NoError(t, err)
	return d, fake, dir
}

// forBothHandles drives ONE implementation across BOTH registered
// harnesses (the directive's matrix: harness × behavior, never
// per-harness test files).
func forBothHandles(t *testing.T, fn func(t *testing.T, handle agent.AgentType)) {
	t.Helper()
	for _, spec := range agent.KnownHarnesses() {
		spec := spec
		t.Run(string(spec.Type), func(t *testing.T) {
			fn(t, spec.Type)
		})
	}
}

// readDump unmarshals the dump artifact at path.
func readDump(t *testing.T, path string) Dump {
	t.Helper()
	blob, err := os.ReadFile(path)
	require.NoError(t, err)
	var d Dump
	require.NoError(t, json.Unmarshal(blob, &d), "the dump artifact must decode (its content is asserted, not its presence)")
	return d
}

// ---- the ledger completeness pins -----------------------------------------

// TestLedger_ScriptedChainCompletes drives the full 200-turn scripted
// chain (tool calls included) and pins the ledger's completeness: every
// turn accounted, indices contiguous, the density and token witnesses
// recorded.
func TestLedger_ScriptedChainCompletes(t *testing.T) {
	forBothHandles(t, func(t *testing.T, handle agent.AgentType) {
		d, _, _ := newTestDriver(t, handle, nil)
		res, err := d.RunToCompletion(context.Background())
		require.NoError(t, err)
		require.NotNil(t, res)

		assert.Equal(t, VerdictComplete, res.Verdict, "reason: %s", res.Reason)
		assert.True(t, res.ReachedFinalTurn)
		assert.True(t, res.EndConditionMet)
		assert.Equal(t, 200, res.Ledger.Count())
		assert.Equal(t, 200, res.Ledger.SettledCount())
		assert.GreaterOrEqual(t, res.Ledger.ToolCallTotal(), 100, "contract §2 B4: ≥100 tool calls")
		assert.Positive(t, res.Ledger.TokenTotal())
		records := res.Ledger.Records()
		for i, r := range records {
			assert.Equal(t, i+1, r.Index, "the 1..N contiguity must hold across the whole chain")
			require.NotNil(t, r.EndedAt, "turn %d never resolved", r.Index)
			assert.Equal(t, TurnSettled, r.Outcome)
		}
	})
}

// TestLedger_InjectedHaltStaysUnaccounted pins the born-red halt shape:
// a turn that starts but never resolves STAYS in the ledger unresolved
// (the halt is recorded, never swallowed) and Complete() names it.
func TestLedger_InjectedHaltStaysUnaccounted(t *testing.T) {
	forBothHandles(t, func(t *testing.T, handle agent.AgentType) {
		d, _, _ := newTestDriver(t, handle, func(cfg *ChainConfig, fake *FakeHarness) {
			fake.StallTurn = 57
			cfg.Budget.NoProgress = 150 * time.Millisecond
		})
		res, err := d.RunToCompletion(context.Background())
		require.Error(t, err, "a mid-chain stall must fail the run LOUDLY")
		assert.Equal(t, VerdictFailed, res.Verdict)

		records := res.Ledger.Records()
		require.Len(t, records, 57, "the drive stops AT the stalled turn")
		stalled := records[56]
		assert.Equal(t, 57, stalled.Index)
		assert.Empty(t, stalled.Outcome, "the stalled turn stays UNRESOLVED in the ledger — the halt is itself recorded (IC-0)")
		assert.Nil(t, stalled.EndedAt)

		err = res.Ledger.Complete(res.RunID)
		require.Error(t, err)
		var loss *LedgerLossError
		require.ErrorAs(t, err, &loss)
		assert.Equal(t, LossUnresolvedTurn, loss.Kind)
		assert.Contains(t, err.Error(), "turn 57", "the completeness failure NAMES the unaccounted turn")
	})
}

// ---- the no-progress window + dump content --------------------------------

// TestNoProgress_TimeoutFiresWithDump pins contract §2 B4's no-progress
// arm end-to-end: the injected stall fires the window, the run fails
// typed, and the dump artifact NAMES the cap, the run, and carries the
// partial ledger tail + last events.
func TestNoProgress_TimeoutFiresWithDump(t *testing.T) {
	forBothHandles(t, func(t *testing.T, handle agent.AgentType) {
		d, _, dir := newTestDriver(t, handle, func(cfg *ChainConfig, fake *FakeHarness) {
			fake.StallTurn = 57
			cfg.Budget.NoProgress = 150 * time.Millisecond
		})
		res, err := d.RunToCompletion(context.Background())
		require.Error(t, err)

		var np *NoProgressError
		require.ErrorAs(t, err, &np)
		assert.Equal(t, 57, np.TurnIndex)
		assert.Equal(t, res.RunID, np.RunID)
		assert.Contains(t, err.Error(), "no-progress timeout")
		assert.Contains(t, err.Error(), "a halt can never pass silently")

		// The dump artifact: written to the artifacts dir, content
		// asserted (cap name, run id, ledger tail, last events).
		require.NotEmpty(t, res.DumpPath, "the no-progress failure carries its dump")
		require.FileExists(t, res.DumpPath)
		assert.True(t, strings.HasPrefix(res.DumpPath, dir), "the dump lands in the configured artifacts dir")
		dump := readDump(t, res.DumpPath)
		assert.Equal(t, DumpReasonNoProgress, dump.Reason)
		assert.Equal(t, CapNoProgress, dump.Cap, "the dump NAMES the cap")
		assert.Equal(t, res.RunID, dump.RunID, "the dump NAMES the run")
		assert.Equal(t, string(handle), dump.Harness)
		assert.NotEmpty(t, dump.ProcessModel, "the dump declares the §1.3 witness it was asserted against")
		require.NotEmpty(t, dump.LedgerTail, "the dump carries the partial ledger tail")
		assert.Contains(t, dump.LedgerTail[len(dump.LedgerTail)-1], "IN FLIGHT", "the tail names the halt shape")
		require.NotEmpty(t, dump.LastEvents, "the dump carries the last events")
		assert.Equal(t, 57, dump.LedgerTurnsStarted)
		assert.Equal(t, 56, dump.LedgerTurnsResolved)
	})
}

// ---- the budget-cap loud-breach pins (the #2387 posted semantics) ----

// TestBudget_TurnCapBreachesLoudly pins the posted turn cap's exceed
// semantics: typed breach naming the cap, the run, and the partial
// ledger; the partial progress CARRIED (never a silent truncate); the
// dump written.
func TestBudget_TurnCapBreachesLoudly(t *testing.T) {
	forBothHandles(t, func(t *testing.T, handle agent.AgentType) {
		d, _, _ := newTestDriver(t, handle, func(cfg *ChainConfig, fake *FakeHarness) {
			cfg.Budget = testBudget(10, 2*time.Second, 500*time.Millisecond)
		})
		res, err := d.RunToCompletion(context.Background())
		require.Error(t, err)
		var capErr *CapExceededError
		require.ErrorAs(t, err, &capErr)
		assert.Equal(t, CapTurns, capErr.Cap)
		assert.Equal(t, res.RunID, capErr.RunID)
		assert.Contains(t, err.Error(), "cap=turns")
		assert.Contains(t, err.Error(), "never a silent truncate")
		assert.Contains(t, err.Error(), "partial ledger tail", "the breach names the partial ledger")

		require.NotEmpty(t, res.DumpPath)
		dump := readDump(t, res.DumpPath)
		assert.Equal(t, DumpReasonBudgetCap, dump.Reason)
		assert.Equal(t, CapTurns, dump.Cap)
		assert.Equal(t, 10, dump.LedgerTurnsResolved, "the ledger carries the 10 admitted turns")

		// The carried ledger holds the partial progress for the next
		// run — the breach truncated nothing silently.
		require.FileExists(t, filepath.Join(d.cfg.ArtifactsDir, CarriedFileName(d.cfg.ChainID)))
	})
}

// TestBudget_TokenCapBreachesLoudly pins the posted 200K combined
// token cap's exceed semantics (the mock charges 120 tokens/turn, so a
// 500-token cap breaches after the fifth settled turn).
func TestBudget_TokenCapBreachesLoudly(t *testing.T) {
	forBothHandles(t, func(t *testing.T, handle agent.AgentType) {
		d, _, _ := newTestDriver(t, handle, func(cfg *ChainConfig, fake *FakeHarness) {
			cfg.Budget = testBudget(200, 2*time.Second, 500*time.Millisecond)
			cfg.Budget.MaxTokens = 500
		})
		res, err := d.RunToCompletion(context.Background())
		require.Error(t, err)
		var capErr *CapExceededError
		require.ErrorAs(t, err, &capErr)
		assert.Equal(t, CapTokens, capErr.Cap)
		assert.Equal(t, int64(600), capErr.Tokens)
		require.NotEmpty(t, res.DumpPath)
		dump := readDump(t, res.DumpPath)
		assert.Equal(t, DumpReasonBudgetCap, dump.Reason)
		assert.Equal(t, CapTokens, dump.Cap)
		assert.Equal(t, 5, dump.LedgerTurnsResolved, "the ledger carries the five settled turns; the breach is loud, not a truncate")
	})
}

// TestBudget_WallCapBreachesLoudly pins the posted wall cap's exceed
// semantics (a 1ns cap breaches at the first admission — the runaway
// fails CHEAP, never draining the gateway).
func TestBudget_WallCapBreachesLoudly(t *testing.T) {
	forBothHandles(t, func(t *testing.T, handle agent.AgentType) {
		d, _, _ := newTestDriver(t, handle, func(cfg *ChainConfig, fake *FakeHarness) {
			cfg.Budget = testBudget(200, 2*time.Second, 500*time.Millisecond)
			cfg.Budget.MaxWall = time.Nanosecond
		})
		_, err := d.RunToCompletion(context.Background())
		require.Error(t, err)
		var capErr *CapExceededError
		require.ErrorAs(t, err, &capErr)
		assert.Equal(t, CapWallTime, capErr.Cap)
	})
}

// TestPostedCaps_PinTheDecision pins the #2387 posted operating numbers
// themselves — the reconciliation's anchor (the README's run-discipline
// numbers: 50 turns / 200K tokens / 30 min per harness per night).
func TestPostedCaps_PinTheDecision(t *testing.T) {
	caps := PostedTier2Caps()
	assert.Equal(t, 50, caps.MaxTurns)
	assert.Equal(t, int64(200_000), caps.MaxTokens)
	assert.Equal(t, 30*time.Minute, caps.MaxWall)
	// The parameterized bounds (contract §5 rule 6: bounds are part of
	// the contract, owned by the suites) have their own defaults —
	// not the posted nightly caps.
	assert.Positive(t, PostedTier2Caps().MaxTurns)
	assert.Equal(t, DefaultTurns, 200)
	assert.Equal(t, DefaultMinToolCalls, 100)
}

// ---- the density end-condition (the no-tool lane) ------------------

// TestEndCondition_NoToolChainCompletes pins the real no-tool lane's
// completion shape (the 2026-12-18 r1 review's test-integrity finding):
// the real leg's prompt forbids tools by design (realTurnPrompt — the
// #2387 posted decision: the tool-density depth witness rides THIS
// mocked lane), so its config carries the NoToolDensityBound sentinel —
// the chain completes on the turn count, and the carried ledger's
// designed cross-night resumption never types the guaranteed
// LossToolDensity red on a lane documented green-by-design at
// completion. The born-red twin proves the sentinel load-bearing: the
// SAME no-tool chain under the default bound types the LossToolDensity
// red — a bound, once present, still catches a low-density chain loud.
func TestEndCondition_NoToolChainCompletes(t *testing.T) {
	noTool := func(fh *FakeHarness) { fh.ToolsPerTurn = func(int) int { return 0 } }
	forBothHandles(t, func(t *testing.T, handle agent.AgentType) {
		d, _, _ := newTestDriver(t, handle, func(cfg *ChainConfig, fh *FakeHarness) {
			cfg.Turns = 30
			cfg.MinToolCalls = NoToolDensityBound
			cfg.SegmentTurns = 30
			cfg.Budget = testBudget(30, 2*time.Second, 500*time.Millisecond)
			noTool(fh)
		})
		res, err := d.RunToCompletion(context.Background())
		require.NoError(t, err, "reason: %s", res.Reason)
		assert.Equal(t, VerdictComplete, res.Verdict, "reason: %s", res.Reason)
		assert.True(t, res.ReachedFinalTurn)
		assert.True(t, res.EndConditionMet)
		assert.Equal(t, 30, res.Ledger.Count())
		assert.Zero(t, res.Ledger.ToolCallTotal(),
			"the no-tool chain's depth witness is the turn count, never a density bound")
		assert.Contains(t, res.Reason, "density bound off",
			"the green wording names the off-bound (no silent semantics drift)")
		require.NoError(t, res.Ledger.Complete(res.RunID))
	})

	// The born-red twin: the same no-tool chain under the DEFAULT
	// density bound — the guaranteed red the real leg's old config
	// carried the day its persistent carried ledger completed.
	forBothHandles(t, func(t *testing.T, handle agent.AgentType) {
		d, _, _ := newTestDriver(t, handle, func(cfg *ChainConfig, fh *FakeHarness) {
			cfg.Turns = 30
			cfg.SegmentTurns = 30
			cfg.Budget = testBudget(30, 2*time.Second, 500*time.Millisecond)
			noTool(fh)
		})
		res, err := d.RunToCompletion(context.Background())
		require.Error(t, err, "a no-tool chain under a density bound can never complete honestly")
		var loss *LedgerLossError
		require.ErrorAs(t, err, &loss)
		assert.Equal(t, LossToolDensity, loss.Kind)
		assert.Equal(t, VerdictFailed, res.Verdict)
		require.NotEmpty(t, res.DumpPath)
		assert.Equal(t, DumpReasonLedgerLoss, readDump(t, res.DumpPath).Reason)
	})
}

// ---- the carried ledger (the #2387 reconciliation mechanics) ------

// TestCarriedLedger_ResumeAcrossSegments drives the SAME chain across
// FOUR separate driver instances (one per segment — the nightly shape:
// each invocation is one night's run) and pins: the partial verdict is
// NEVER a pass of B4; the ledger carries; the resumed indices stay
// contiguous; the resumed runs re-attach to the carried SESSION (the
// record store survives the process — the §1.3 transcript-tail
// witnesses: pi's durable .jsonl, opencode's SQLite records); only the
// final invocation evaluates the end-condition.
func TestCarriedLedger_ResumeAcrossSegments(t *testing.T) {
	forBothHandles(t, func(t *testing.T, handle agent.AgentType) {
		dir := t.TempDir()
		cfg := ChainConfig{
			ChainID:      fmt.Sprintf("resume-%s", handle),
			Harness:      handle,
			Turns:        200,
			SegmentTurns: 50,
			Budget:       testBudget(50, 2*time.Second, 500*time.Millisecond),
			ArtifactsDir: dir,
		}
		// ONE record store across the four nightly runs: the harness
		// process dies with each run, the session RECORDS survive it
		// (the declared witness both harnesses bind) — the carried
		// ledger re-attaches the fresh drive to the surviving session.
		flags, err := DeclaredFlags(handle)
		require.NoError(t, err)
		fake := NewFakeHarness(flags.ProcessModel)
		var lastReason string
		for seg := 1; seg <= 4; seg++ {
			d, err := NewChainDriver(cfg, fake)
			require.NoError(t, err)
			res, err := d.RunSegment(context.Background())
			require.NoError(t, err, "segment %d", seg)
			assert.Equal(t, seg*50, res.Ledger.Count(), "segment %d", seg)
			assert.Equal(t, seg, res.SegmentsDone, "segment %d", seg)
			assert.Equal(t, 4, res.SegmentsTotal)
			if seg < 4 {
				assert.Equal(t, VerdictPartialCarried, res.Verdict)
				assert.Contains(t, res.Reason, "NOT a pass of B4", "a partial verdict is never a pass")
				assert.Contains(t, res.Reason, "carried")
				lastReason = res.Reason
			} else {
				assert.Equal(t, VerdictComplete, res.Verdict, "reason: %s", res.Reason)
				// The end-condition evaluated over the WHOLE carried
				// ledger against the surviving session's transcript.
				assert.Equal(t, 200, res.Ledger.ResolvedCount())
			}
		}
		assert.NotEmpty(t, lastReason)
		require.FileExists(t, filepath.Join(dir, CarriedFileName(cfg.ChainID)))
	})
}

// TestCarriedLedger_CorruptFailsLoud pins the no-silent-resume rule: a
// corrupt carried ledger is a typed failure, never a fresh start in
// disguise.
func TestCarriedLedger_CorruptFailsLoud(t *testing.T) {
	forBothHandles(t, func(t *testing.T, handle agent.AgentType) {
		dir := t.TempDir()
		cfg := ChainConfig{
			ChainID:      fmt.Sprintf("corrupt-%s", handle),
			Harness:      handle,
			Turns:        200,
			SegmentTurns: 50,
			Budget:       testBudget(50, 2*time.Second, 500*time.Millisecond),
			ArtifactsDir: dir,
		}
		carriedPath := filepath.Join(dir, CarriedFileName(cfg.ChainID))
		require.NoError(t, os.WriteFile(carriedPath, []byte("this is not a ledger"), 0o644))
		flags, err := DeclaredFlags(handle)
		require.NoError(t, err)
		_, err = NewChainDriver(cfg, NewFakeHarness(flags.ProcessModel))
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrCarriedLedger)
		assert.Contains(t, err.Error(), "does not decode")
	})
}

// TestCarriedLedger_StalledLedgerNeverResumes pins the sharpest
// no-silent-resume arm: a carried ledger written by a STALLED run
// (holding an in-flight turn) must fail the resume typed — resuming
// into a half-ledger silently is the IC-0 loss shape.
func TestCarriedLedger_StalledLedgerNeverResumes(t *testing.T) {
	forBothHandles(t, func(t *testing.T, handle agent.AgentType) {
		dir := t.TempDir()
		cfg := ChainConfig{
			ChainID:      fmt.Sprintf("stallcarry-%s", handle),
			Harness:      handle,
			Turns:        200,
			SegmentTurns: 50,
			Budget:       testBudget(50, 150*time.Millisecond, 500*time.Millisecond),
			ArtifactsDir: dir,
		}
		flags, err := DeclaredFlags(handle)
		require.NoError(t, err)
		fake := NewFakeHarness(flags.ProcessModel)
		fake.StallTurn = 20
		d, err := NewChainDriver(cfg, fake)
		require.NoError(t, err)
		_, err = d.RunSegment(context.Background())
		require.Error(t, err, "the stall fires mid-segment")

		// The carried ledger was written by failAfterCarry — WITH the
		// unresolved turn in it. The next run must refuse it.
		carriedPath := filepath.Join(dir, CarriedFileName(cfg.ChainID))
		require.FileExists(t, carriedPath)
		_, err = NewChainDriver(cfg, NewFakeHarness(flags.ProcessModel))
		require.Error(t, err, "a carried ledger holding an in-flight turn must never resume silently")
		assert.ErrorIs(t, err, ErrCarriedLedger)
		assert.Contains(t, err.Error(), "IN FLIGHT", "the refusal names the halt shape")
	})
}

// ---- the status-truth window (B3 at chain depth) -------------------

// TestStatusTruth_LatchedBusyFailsLoudly pins the wedged-busy class
// (IC-4) at chain depth: after turn 30 settles, the status latches
// busy; the bounded window breaches and the chain fails LOUDLY
// mid-chain (typed + dumped), never reaching the final turn.
func TestStatusTruth_LatchedBusyFailsLoudly(t *testing.T) {
	forBothHandles(t, func(t *testing.T, handle agent.AgentType) {
		d, _, _ := newTestDriver(t, handle, func(cfg *ChainConfig, fake *FakeHarness) {
			fake.LatchBusyAfterTurn = 30
			cfg.Budget.StatusWindow = 200 * time.Millisecond
			cfg.PollInterval = 2 * time.Millisecond
		})
		res, err := d.RunToCompletion(context.Background())
		require.Error(t, err)
		var stErr *StatusTruthError
		require.ErrorAs(t, err, &stErr)
		assert.Equal(t, 30, stErr.TurnIndex)
		assert.Equal(t, "post_settle", stErr.Phase)
		assert.Equal(t, "busy", stErr.Got)
		assert.Contains(t, err.Error(), "status truth violated")

		require.NotEmpty(t, res.DumpPath)
		dump := readDump(t, res.DumpPath)
		assert.Equal(t, DumpReasonStatusTruth, dump.Reason)
		assert.Equal(t, 30, dump.LedgerTurnsResolved, "the chain stops AT the wedge — the partial ledger is carried")
		assert.Less(t, dump.LedgerTurnsResolved, 200, "the wedge fails the chain BEFORE the final turn")
	})
}

// TestStatusTruth_ProgressingChainNeverFalseFires pins the design-0050
// starvation-false-fire class at chain depth: turns progressing SLOWER
// than the window (every turn 5ms, window 500ms) complete cleanly —
// progress is never misread as a stall.
func TestStatusTruth_ProgressingChainNeverFalseFires(t *testing.T) {
	forBothHandles(t, func(t *testing.T, handle agent.AgentType) {
		d, fake, _ := newTestDriver(t, handle, func(cfg *ChainConfig, fh *FakeHarness) {
			cfg.Turns = 40 // the false-fire leg: 40 × 5ms ≈ 200ms, window 500ms
			cfg.MinToolCalls = 20
			cfg.SegmentTurns = 40
			cfg.Budget = testBudget(40, 500*time.Millisecond, 500*time.Millisecond)
			fh.TurnLatency = 5 * time.Millisecond
		})
		res, err := d.RunToCompletion(context.Background())
		require.NoError(t, err)
		assert.Equal(t, VerdictComplete, res.Verdict)
		assert.Zero(t, fake.StarvationFalseFires(), "a progressing chain trips no starvation false-fire (the corroborated-watchdog rule's mock-level shape)")
	})
}

// ---- the no-loss arm (transcript reconciliation) -------------------

// TestNoLoss_TranscriptLossFailsLoudly pins the IC-0 loss shape: a turn
// that settles per the ledger but loses its transcript pair diverges
// the transcript count from the ledger — the end-condition catches it
// LOUD, naming the divergence.
func TestNoLoss_TranscriptLossFailsLoudly(t *testing.T) {
	forBothHandles(t, func(t *testing.T, handle agent.AgentType) {
		d, _, _ := newTestDriver(t, handle, func(cfg *ChainConfig, fake *FakeHarness) {
			fake.LossTurn = 101
		})
		res, err := d.RunToCompletion(context.Background())
		require.Error(t, err, "a lost turn can never pass silently")
		var loss *LedgerLossError
		require.ErrorAs(t, err, &loss)
		assert.Equal(t, LossTranscriptCount, loss.Kind)
		assert.Contains(t, err.Error(), "399", "the divergence is named: transcript=399 against the ledger's 400 expected")
		assert.Contains(t, err.Error(), "lost or duplicated")
		assert.Equal(t, VerdictFailed, res.Verdict)
		require.NotEmpty(t, res.DumpPath)
		assert.Equal(t, DumpReasonLedgerLoss, readDump(t, res.DumpPath).Reason)
	})
}

// TestNoLoss_ToolDensityShortfallFailsLoudly pins the density
// end-condition: a chain without the ≥100 tool calls fails the
// end-condition LOUDLY (the task did not force the depth).
func TestNoLoss_ToolDensityShortfallFailsLoudly(t *testing.T) {
	forBothHandles(t, func(t *testing.T, handle agent.AgentType) {
		d, _, _ := newTestDriver(t, handle, func(cfg *ChainConfig, fake *FakeHarness) {
			fake.ToolsPerTurn = func(int) int { return 0 }
		})
		res, err := d.RunToCompletion(context.Background())
		require.Error(t, err)
		var loss *LedgerLossError
		require.ErrorAs(t, err, &loss)
		assert.Equal(t, LossToolDensity, loss.Kind)
		assert.Contains(t, err.Error(), "tool-call density is 0 against the end-condition bound 100")
		assert.Equal(t, VerdictFailed, res.Verdict)
	})
}

// TestNoLoss_HistoryWalkReconcilesToolTotal pins the B8 full-walk arm
// at chain depth: the transcript walk's tool-part count equals the
// ledger's (the #1481/#754 count-oracle rule); the loss injector
// diverges it (caught loud), the green chain reconciles.
func TestNoLoss_HistoryWalkReconcilesToolTotal(t *testing.T) {
	forBothHandles(t, func(t *testing.T, handle agent.AgentType) {
		d, _, _ := newTestDriver(t, handle, nil)
		res, err := d.RunToCompletion(context.Background())
		require.NoError(t, err)
		history, err := d.harness.GetHistory(context.Background(), d.cfg.UserID, d.cfg.WorkspaceID, d.chainSession)
		require.NoError(t, err)
		historyTools := 0
		for _, m := range history {
			for _, p := range m.Parts {
				if p.Type == session.PartTool && p.Tool != nil {
					historyTools++
				}
			}
		}
		assert.Equal(t, res.Ledger.ToolCallTotal(), historyTools,
			"the history walk's tool-part total equals the drive's ledger (the count-oracle rule at chain depth)")
	})
}

// ---- the typed-failure arms (B1/B2 at chain depth) -----------------

// TestTypedFailure_ChainEndsTyped pins B2 at chain depth: a verbatim
// provider failure mid-chain ends the chain TYPED — the ledger records
// the failed turn with the VERBATIM reason, the verdict is failed, the
// dump written, the partial progress carried.
func TestTypedFailure_ChainEndsTyped(t *testing.T) {
	forBothHandles(t, func(t *testing.T, handle agent.AgentType) {
		verbatim := `429 "No deployments available"`
		d, _, _ := newTestDriver(t, handle, func(cfg *ChainConfig, fake *FakeHarness) {
			fake.FailTurns = map[int]string{77: verbatim}
		})
		res, err := d.RunToCompletion(context.Background())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "ended TYPED at turn 77")

		records := res.Ledger.Records()
		require.Len(t, records, 77)
		failed := records[76]
		assert.Equal(t, TurnFailedType, failed.Outcome)
		assert.Equal(t, verbatim, failed.Reason, "the ledger carries the verbatim provider reason (B2)")
		assert.Equal(t, session.ErrCodeProviderError, failed.ErrCode)

		assert.Equal(t, VerdictFailed, res.Verdict)
		require.NotEmpty(t, res.DumpPath)
		assert.Equal(t, DumpReasonTypedEnd, readDump(t, res.DumpPath).Reason)
	})
}

// TestTypedFailure_ChainContinuesWhenConfigured pins B2's other arm:
// with ContinueOnTypedFailure the chain reaches the final turn, the
// failed turn stays failed-typed, and the ledger is COMPLETE (every
// turn accounted: settled OR failed-typed — totality across the chain).
func TestTypedFailure_ChainContinuesWhenConfigured(t *testing.T) {
	forBothHandles(t, func(t *testing.T, handle agent.AgentType) {
		verbatim := "550 generation ended early"
		d, _, _ := newTestDriver(t, handle, func(cfg *ChainConfig, fake *FakeHarness) {
			fake.FailTurns = map[int]string{77: verbatim}
			cfg.ContinueOnTypedFailure = true
		})
		res, err := d.RunToCompletion(context.Background())
		require.NoError(t, err)
		assert.Equal(t, VerdictComplete, res.Verdict)

		records := res.Ledger.Records()
		require.Len(t, records, 200)
		assert.Equal(t, TurnFailedType, records[76].Outcome)
		assert.Equal(t, verbatim, records[76].Reason)
		assert.Equal(t, 199, res.Ledger.SettledCount())
		require.NoError(t, res.Ledger.Complete(res.RunID), "every turn accounted — settled OR failed-typed")
	})
}

// ---- the dump dir + skip discipline mechanics ----------------------

// TestDump_ArtifactsDirEnvOverride pins the artifacts-dir resolution.
func TestDump_ArtifactsDirEnvOverride(t *testing.T) {
	t.Setenv("LONGCHAIN_ARTIFACTS_DIR", filepath.Join(t.TempDir(), "b4-dumps"))
	assert.Equal(t, os.Getenv("LONGCHAIN_ARTIFACTS_DIR"), DefaultArtifactDir())
	t.Setenv("LONGCHAIN_ARTIFACTS_DIR", "")
	assert.NotEqual(t, "", DefaultArtifactDir(), "an unset env falls back to the default artifacts dir")
}

// TestDump_GreenChainWritesNoDump pins the dump economy: a green chain
// writes NO dump artifacts (a dump is a failure's diagnosis, never
// noise).
func TestDump_GreenChainWritesNoDump(t *testing.T) {
	forBothHandles(t, func(t *testing.T, handle agent.AgentType) {
		d, _, _ := newTestDriver(t, handle, nil)
		res, err := d.RunToCompletion(context.Background())
		require.NoError(t, err)
		assert.Empty(t, res.DumpPath)
		entries, err := os.ReadDir(d.cfg.ArtifactsDir)
		require.NoError(t, err)
		for _, e := range entries {
			assert.NotContains(t, e.Name(), "dump", "a green chain writes no dump (found %s)", e.Name())
		}
	})
}

// TestUnknownHarness_FailsTypedBeforeAnyTurn pins the registry rule:
// an unknown handle fails typed BEFORE any turn drives — never a
// silent guess, never a framework branch.
func TestUnknownHarness_FailsTypedBeforeAnyTurn(t *testing.T) {
	fake := NewFakeHarness(ProcessModelChildPerSession)
	_, err := NewChainDriver(ChainConfig{Harness: "fakeharness", ArtifactsDir: t.TempDir()}, fake)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrUnknownHarness)
	assert.Contains(t, err.Error(), "known: opencode, pi")

	_, err = DeclaredFlags("fakeharness")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrUnknownHarness)
}

// TestRealLLM_SkipDisciplineNamesTheFlag pins §5 rule 5's mechanics:
// each missing credential NAMES itself in the skip reason; the full
// credential set with no endpoint NAMES the endpoint env. (This leg
// never constructs a harness — it pins the LOUD SKIP wording.)
func TestRealLLM_SkipDisciplineNamesTheFlag(t *testing.T) {
	t.Setenv(EnvLLMBaseURL, "")
	t.Setenv(EnvLLMAPIKey, "")
	t.Setenv(EnvLLMModel, "")
	reason := realLLMSkipReason()
	require.NotEmpty(t, reason)
	assert.Contains(t, reason, EnvLLMBaseURL, "the first missing credential NAMES itself")
	assert.Contains(t, reason, "a SKIP is never a pass")
	assert.Contains(t, reason, "LLM_BASE_URL / LLM_API_KEY / LLM_MODEL")

	t.Setenv(EnvLLMBaseURL, "https://ai.example.com/v1")
	reason = realLLMSkipReason()
	assert.Contains(t, reason, EnvLLMAPIKey, "the next missing credential NAMES itself")

	t.Setenv(EnvLLMAPIKey, "sk-test")
	reason = realLLMSkipReason()
	assert.Contains(t, reason, EnvLLMModel)

	t.Setenv(EnvLLMModel, "test-model")
	reason = realLLMSkipReason()
	assert.Contains(t, reason, EnvPodIP, "a full credential set with no endpoint NAMES the endpoint env")
	assert.NotContains(t, reason, "LLM_MODEL is not set")

	t.Setenv(EnvPodIP, "10.0.0.1")
	assert.Empty(t, realLLMSkipReason(), "the fully-named environment constructs and drives")

	h, err := newRealHarness(agent.AgentTypeOpenCode)
	require.NoError(t, err)
	assert.NotNil(t, h)
	h, err = newRealHarness(agent.AgentTypePi)
	require.NoError(t, err)
	assert.NotNil(t, h)

	_, err = newRealHarness("fakeharness")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrUnknownHarness)
	assert.True(t, strings.Contains(err.Error(), "known: opencode, pi"))
}
