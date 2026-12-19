// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package restartmidwork

// restartmidwork_test.go — the suite's entries: the legs over the two
// harness variants (ONE implementation, suite.go +
// restartmidwork_suite_test.go; the entries decide green and born-red).
//
//   - TestHarnessRestartMidWorkRecovery — the MOCKED arm (tier 1,
//     per-PR): the honest scripted pi world through the REAL pi
//     adapter; legs 1+2+3 green (zero violations).
//   - TestHarnessRestartMidWorkFailureModesBornRed — the born-red
//     proof: each mutant arm EXHIBITS its failure shape (the pin's
//     arm-contrast holds) AND the suite DETECTS the class (leg1's
//     honest continuation pin fires on the armed world); the honest
//     world matches its arm in every pin.
//   - TestHarnessRestartMidWorkRecoveryRealLLM — the REAL-LLM arm
//     (tier 2/3): the production stack (supervise-pi + PodTransport +
//     the real pi children) against a real provider; the same legs at
//     the declared LLM-tolerance posture. Skips LOUDLY naming its
//     flag on a cred-less lane or a port-conflicted pod; tier-3
//     strict mode (HARNESS_BEHAVIOR_TIER3_STRICT=1) turns every skip
//     into a failure — fail-closed.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// withMutant returns cfg with one mutant arm set (the born-red runs).
func withMutant(cfg suiteCfg, arm func(m *mutantSet)) suiteCfg {
	arm(&cfg.mutants)
	return cfg
}

// TestHarnessRestartMidWorkRecovery — the honest mocked world passes
// every leg: the restart-mid-task continuation, the
// transcript-as-source completeness, the multi-restart chain.
func TestHarnessRestartMidWorkRecovery(t *testing.T) {
	cfg := suiteCfg{steps: 5, killAt: 3, restarts: 3, countPinned: true}
	w := newMockedPiWorld(t, cfg)
	vs := runRecoveryLegs(context.Background(), w, cfg)
	require.Empty(t, vs, "the honest world must pass every leg:\n%s", renderViolations(vs))
}

// TestHarnessRestartMidWorkFailureModesBornRed — the four failure
// modes are pinned twice over: the armed world EXHIBITS the shape
// (the arm is live, never a dead mutant) and the suite DETECTS the
// class (leg1's honest continuation pin fires on the armed world).
// The unlogged-restart mutant's detection is the arm-contrast itself:
// the mid-run edge's record is present on the honest world and absent
// on the armed one — leg1 never touches the mid-run path, so the pin
// contrast is its detector.
func TestHarnessRestartMidWorkFailureModesBornRed(t *testing.T) {
	ctx := context.Background()
	base := suiteCfg{steps: 4, killAt: 2, restarts: 1, countPinned: true}

	t.Run("context-loss", func(t *testing.T) {
		cfg := withMutant(base, func(m *mutantSet) { m.contextLoss = true })
		armed := newMockedPiWorld(t, cfg)
		require.Empty(t, pinContextLoss(ctx, armed, cfg),
			"the armed context-loss world must EXHIBIT the stall:\n%s", renderViolations(pinContextLoss(ctx, armed, cfg)))
		detected := leg1RestartMidTask(ctx, newMockedPiWorld(t, cfg), cfg)
		require.NotEmpty(t, detected, "the suite must DETECT the context-loss class (leg1's continuation pin fires)")
	})

	t.Run("duplication", func(t *testing.T) {
		cfg := withMutant(base, func(m *mutantSet) { m.duplication = true })
		armed := newMockedPiWorld(t, cfg)
		require.Empty(t, pinDuplication(ctx, armed, cfg),
			"the armed duplication world must EXHIBIT the redo:\n%s", renderViolations(pinDuplication(ctx, armed, cfg)))
		detected := leg1RestartMidTask(ctx, newMockedPiWorld(t, cfg), cfg)
		require.NotEmpty(t, detected, "the suite must DETECT the duplication class (leg1's continuation pin fires)")
	})

	t.Run("recharter", func(t *testing.T) {
		cfg := withMutant(base, func(m *mutantSet) { m.recharter = true })
		armed := newMockedPiWorld(t, cfg)
		require.Empty(t, pinRecharter(ctx, armed, cfg),
			"the armed re-charter world must EXHIBIT the restart-from-step-1:\n%s", renderViolations(pinRecharter(ctx, armed, cfg)))
		detected := leg1RestartMidTask(ctx, newMockedPiWorld(t, cfg), cfg)
		require.NotEmpty(t, detected, "the suite must DETECT the re-charter class (leg1's continuation pin fires)")
	})

	t.Run("unlogged-restart", func(t *testing.T) {
		cfg := withMutant(base, func(m *mutantSet) { m.unlogged = true })
		armed := newMockedPiWorld(t, cfg)
		require.Empty(t, pinUnloggedRestart(ctx, armed, cfg),
			"the armed unlogged world must EXHIBIT the silent restart (the edge's record absent):\n%s",
			renderViolations(pinUnloggedRestart(ctx, armed, cfg)))
	})

	t.Run("honest-world-matches-its-arm", func(t *testing.T) {
		w := newMockedPiWorld(t, base)
		require.Empty(t, pinContextLoss(ctx, w, base), "the honest world must ADVANCE (context-loss pin's disarmed branch)")
		require.Empty(t, pinDuplication(ctx, newMockedPiWorld(t, base), base), "the honest world writes each step ONCE")
		require.Empty(t, pinRecharter(ctx, newMockedPiWorld(t, base), base), "the honest world charters ONCE")
		require.Empty(t, pinUnloggedRestart(ctx, newMockedPiWorld(t, base), base), "the honest world LOGS the mid-run edge")
	})
}

// TestHarnessRestartMidWorkRecoveryRealLLM — the same ONE suite
// against the production stack and a real provider. The wall budget
// is loud-exceed (the exceed FAILS with the elapsed evidence, never a
// silent truncate — the contract's budgets-are-contract rule).
func TestHarnessRestartMidWorkRecoveryRealLLM(t *testing.T) {
	if reason := skipRealLLM(t); reason != "" {
		skipOrFail(t, reason)
		return
	}
	const wallBudget = 8 * time.Minute
	start := time.Now()
	t.Cleanup(func() {
		if time.Since(start) > wallBudget {
			t.Errorf("the real-LLM restart-mid-work drive exceeded its wall budget (%v, took %v) — the exceed must fail the run loudly",
				wallBudget, time.Since(start))
		}
	})

	w := newRealPiWorld(t, t.TempDir())
	defer w.close()

	// The real arm's declared tolerance: the marker set's PROGRESSION
	// (countPinned=false — a real model may quote the protocol text in
	// its prose; the max-marker movement, never a regression, is the
	// pinned truth). Two restart edges over a 4-step task: the
	// recovery endurance at the real edge.
	cfg := suiteCfg{steps: 4, killAt: 2, restarts: 2, countPinned: false}
	vs := runRecoveryLegs(context.Background(), w, cfg)
	require.Empty(t, vs, "the real-LLM world must pass every leg:\n%s", renderViolations(vs))
}
