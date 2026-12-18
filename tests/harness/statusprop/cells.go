// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package statusprop

// cells.go — the 15 matrix cells (5 lifecycle edges × 3 turn phases),
// ONE implementation over the harness handle. Each cell: set the
// phase up → apply the edge → assert the propagation arms within the
// bounded window. The cells carry ZERO harness vocabulary: the flags
// decide which arms exist (a flag-off sub-arm returns the typed skip
// AFTER the universal arms have run); the windows bound every await;
// the breaches fail loud.

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// legContext wraps a leg name onto error messages (the dumps name the
// cell they died in).
func legContext(edge Edge, phase, label string) string {
	return fmt.Sprintf("statusprop[%s/%s] %s", edge, phase, label)
}

// drivePrompt frames ONE cell's driver turn as a bounded chat turn.
// The driver's phrase is the drive LEVER, never an assertion — the
// contract arms read the truth AROUND the drive (busy/settle/failure
// propagation, exactly-once), and on the REAL harness plane an
// open-ended driver phrase is tool-work invitation: the 2026-12-18
// live legs turned every statusprop drive into the harness's own
// tool loop (sixteen leaked sessions, each spinning tool-call rounds
// for minutes on the pod — the turn never settled, so no honest
// window could hold, and the leaked rounds' deltas flooded the
// server-global event stream every later cell's fold sampled). The
// bounded wording drives the SAME lever on both planes (a plain
// one-reply chat turn — live-validated 2026-12-18 on opencode 2.4.5 +
// glm-5.3: zero tool rounds, settle in ~1-3s), and the tag keeps the
// transcript identity the exactly-once arms count. The longchain
// suite's bounded scripted turn is the precedent
// (tests/harness/longchain/chain.go ChainConfig.TurnPrompt).
func drivePrompt(tag string) string {
	return "Reply with exactly one short word and use no tools. [" + tag + "]"
}

// The re-claim cells' claim clock (the cell scripts WHEN the re-read
// happens relative to the busy mark — the guard's arms are clock
// scripts over the authority's shortened CI bound, fakeLeaseBound):
const (
	// claimLapseTTL outlives the shortened lease bound: the lapsed
	// claim's busy mark is STALE when arm A's re-read lands.
	claimLapseTTL = 550 * time.Millisecond
	// claimLiveHold outlives the live-registry arm's bound (5ms): the
	// age gate alone would clear — only the live registry's veto
	// explains the busy surviving (arm B2's discriminator).
	claimLiveHold = 40 * time.Millisecond
)

// --- spawn ----------------------------------------------------------------

// cellSpawnBusy: the spawn edge, busy phase. A spawned session is
// idle-or-absent at rest (never busy at spawn); the driven turn's
// busy truth propagates within the window with ONE busy answer across
// every surface.
func cellSpawnBusy(ctx context.Context, t *testing.T, h HarnessHandle, b *RunBudget) (string, *SkipReason, error) {
	s, err := h.Spawn(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("spawn: %w", err)
	}
	assertSpawnAtRest(ctx, t, h, s)
	prompt := drivePrompt("statusprop spawn/busy driver turn")
	if err := h.DriveTurn(ctx, s, PhaseBusy, prompt); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeSpawn, "busy", "drive"), err)
	}
	view, err := AwaitTruth(ctx, WindowBusyPropagate, EdgeSpawn, PhaseBusy, string(h.ID()),
		truthOf(ctx, h, s), func(v TruthView) bool { return v.Busy })
	if err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeSpawn, "busy", "busy propagate"), err)
	}
	assertOneBusyAnswer(t, view, legContext(EdgeSpawn, "busy", "one busy answer"))
	// Leave the world settled (cells never leave latched busy behind).
	settleClean(ctx, t, h, s, drivePrompt("statusprop spawn/busy cleanup turn"), legContext(EdgeSpawn, "busy", "cleanup"))
	return fmt.Sprintf("busy truth propagated in %s (busy=%t streaming=%t in_flight=%d)",
		WindowBusyPropagate, view.Busy, view.Streaming, view.InFlightParts), nil, nil
}

// cellSpawnSettled: the spawn edge, settled phase — the settle gate
// clears ONLY against the settle witness, within the window, and the
// prompt lands EXACTLY ONCE (B1's dedupe at the edge).
func cellSpawnSettled(ctx context.Context, t *testing.T, h HarnessHandle, b *RunBudget) (string, *SkipReason, error) {
	s, err := h.Spawn(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("spawn: %w", err)
	}
	assertSpawnAtRest(ctx, t, h, s)
	prompt := drivePrompt("statusprop spawn/settled driver turn")
	if err := h.DriveTurn(ctx, s, PhaseSettled, prompt); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeSpawn, "settled", "drive"), err)
	}
	view := assertNotBusyWithin(ctx, t, h, s, WindowSettlePropagate, EdgeSpawn, PhaseSettled,
		legContext(EdgeSpawn, "settled", "settle propagate"))
	assertExactlyOnce(ctx, t, h, s, prompt, legContext(EdgeSpawn, "settled", "exactly-once"))
	return fmt.Sprintf("settle propagated in %s (witness.settle=%s, turns=%d)",
		WindowSettlePropagate, h.Flags().WitnessSettle, view.TurnCount), nil, nil
}

// cellSpawnFailed: the spawn edge, failed phase — the abort class
// fails TYPED within the window (never silence, never a completed-
// empty turn), and the truth folds not-busy with the typed mark
// surviving until idle evidence lands.
func cellSpawnFailed(ctx context.Context, t *testing.T, h HarnessHandle, b *RunBudget) (string, *SkipReason, error) {
	s, err := h.Spawn(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("spawn: %w", err)
	}
	assertSpawnAtRest(ctx, t, h, s)
	prompt := drivePrompt("statusprop spawn/failed driver turn")
	// The failed phase's script — the ONE implementation's DriveTurn
	// (hold, wait for the turn to be LIVE, abort, resolve typed). The
	// live-wait is the abort lever's own precondition, not a courtesy:
	// the abort of a not-yet-admitted turn is the platform's silent
	// no-op (live-evidenced 2026-12-18 on 2.4.5 — a 200 interrupt
	// fired 43ms before the prompt's inbox record existed; the turn
	// then ran to NORMAL completion and the typed class never
	// surfaced). The cell's former direct-abort shape raced the
	// async Drive's admission on the real plane (the fake plane's
	// instant teardown masked it).
	if err := h.DriveTurn(ctx, s, PhaseFailed, prompt); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeSpawn, "failed", "drive"), err)
	}
	outcome, err := h.AwaitFailure(ctx, s, WindowFailureTyped)
	if err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeSpawn, "failed", "typed failure"), err)
	}
	view := assertNotBusyWithin(ctx, t, h, s, WindowFailureTyped, EdgeSpawn, PhaseFailed,
		legContext(EdgeSpawn, "failed", "failure propagate"))
	if outcome.Code == "" {
		return "", nil, fmt.Errorf("%s: the failure carried NO typed class — a failed turn without its type is the silence class (B2)", legContext(EdgeSpawn, "failed", "typed"))
	}
	assertExactlyOnce(ctx, t, h, s, prompt, legContext(EdgeSpawn, "failed", "exactly-once"))
	return fmt.Sprintf("typed failure propagated in %s (code=%s verbatim=%q, truth status=%s)",
		WindowFailureTyped, outcome.Code, outcome.Verbatim, view.Status), nil, nil
}

// --- restore --------------------------------------------------------------
//
// The restore edge is B10's release (#1627's reversible contract) at
// B3's truth: a released session's truth folds idle-or-absent and is
// sampled NEVER busy across the window (a reap NEVER produces a
// phantom busy); re-attach on demand re-marks busy only when a turn
// actually runs; the transcript survives. The drain-observed arm is
// the fleet.release witness's own arm — a no_runtime_footprint
// harness skips it, loudly naming the flag.

// cellRestoreBusy: released-then-restored, driven to busy again.
func cellRestoreBusy(ctx context.Context, t *testing.T, h HarnessHandle, b *RunBudget) (string, *SkipReason, error) {
	s, err := h.Spawn(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("spawn: %w", err)
	}
	seedPrompt := drivePrompt("statusprop restore/busy seed driver turn")
	if err := h.DriveTurn(ctx, s, PhaseSettled, seedPrompt); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeRestore, "busy", "seed drive"), err)
	}
	if err := h.Release(ctx, s); err != nil {
		return "", nil, fmt.Errorf("%s: release: %w", legContext(EdgeRestore, "busy", "release"), err)
	}
	assertNeverBusyAcrossWindow(ctx, t, h, s, WindowReapFold, legContext(EdgeRestore, "busy", "no phantom busy after release"))
	if err := h.Restore(ctx, s); err != nil {
		return "", nil, fmt.Errorf("%s: restore: %w", legContext(EdgeRestore, "busy", "restore"), err)
	}
	assertNotBusyWithin(ctx, t, h, s, WindowSpawnAtRest, EdgeRestore, PhaseSettled,
		legContext(EdgeRestore, "busy", "restore at rest manufactures no busy"))
	prompt := drivePrompt("statusprop restore/busy re-drive driver turn")
	if err := h.DriveTurn(ctx, s, PhaseBusy, prompt); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeRestore, "busy", "re-drive"), err)
	}
	view, err := AwaitTruth(ctx, WindowBusyPropagate, EdgeRestore, PhaseBusy, string(h.ID()),
		truthOf(ctx, h, s), func(v TruthView) bool { return v.Busy })
	if err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeRestore, "busy", "busy re-propagate"), err)
	}
	assertOneBusyAnswer(t, view, legContext(EdgeRestore, "busy", "one busy answer"))
	assertExactlyOnce(ctx, t, h, s, seedPrompt, legContext(EdgeRestore, "busy", "release is non-destructive"))
	settleClean(ctx, t, h, s, drivePrompt("statusprop restore/busy cleanup turn"), legContext(EdgeRestore, "busy", "cleanup"))
	// The drain-observed arm LAST (the universal arms above ran first).
	f := h.Flags().FleetRelease
	if !f.DrainsRuntime {
		return "", skipReasonForReleaseFlag(legName(EdgeRestore, "busy")), nil
	}
	return fmt.Sprintf("release→restore→busy re-propagated within %s (fleet.release=%s)",
		WindowBusyPropagate, f.Value), nil, nil
}

// cellRestoreSettled: released-then-restored at rest — no busy truth
// is manufactured by the restore; the transcript survives (#1627).
func cellRestoreSettled(ctx context.Context, t *testing.T, h HarnessHandle, b *RunBudget) (string, *SkipReason, error) {
	s, err := h.Spawn(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("spawn: %w", err)
	}
	prompt := drivePrompt("statusprop restore/settled driver turn")
	if err := h.DriveTurn(ctx, s, PhaseSettled, prompt); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeRestore, "settled", "drive"), err)
	}
	if err := h.Release(ctx, s); err != nil {
		return "", nil, fmt.Errorf("%s: release: %w", legContext(EdgeRestore, "settled", "release"), err)
	}
	assertNeverBusyAcrossWindow(ctx, t, h, s, WindowReapFold, legContext(EdgeRestore, "settled", "no phantom busy after release"))
	if err := h.Restore(ctx, s); err != nil {
		return "", nil, fmt.Errorf("%s: restore: %w", legContext(EdgeRestore, "settled", "restore"), err)
	}
	assertNotBusyWithin(ctx, t, h, s, WindowSpawnAtRest, EdgeRestore, PhaseSettled,
		legContext(EdgeRestore, "settled", "restore at rest manufactures no busy"))
	assertTranscriptSurvives(ctx, t, h, s, prompt, legContext(EdgeRestore, "settled", "transcript survives"))
	f := h.Flags().FleetRelease
	if !f.DrainsRuntime {
		return "", skipReasonForReleaseFlag(legName(EdgeRestore, "settled")), nil
	}
	return fmt.Sprintf("release→restore at rest: no busy truth manufactured, transcript survived (fleet.release=%s)", f.Value), nil, nil
}

// cellRestoreFailed: a typed-failed turn survives the release honestly.
func cellRestoreFailed(ctx context.Context, t *testing.T, h HarnessHandle, b *RunBudget) (string, *SkipReason, error) {
	s, err := h.Spawn(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("spawn: %w", err)
	}
	prompt := drivePrompt("statusprop restore/failed driver turn")
	if err := h.DriveTurn(ctx, s, PhaseFailed, prompt); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeRestore, "failed", "drive"), err)
	}
	if err := h.Release(ctx, s); err != nil {
		return "", nil, fmt.Errorf("%s: release: %w", legContext(EdgeRestore, "failed", "release"), err)
	}
	assertNeverBusyAcrossWindow(ctx, t, h, s, WindowReapFold, legContext(EdgeRestore, "failed", "no phantom busy after release"))
	if err := h.Restore(ctx, s); err != nil {
		return "", nil, fmt.Errorf("%s: restore: %w", legContext(EdgeRestore, "failed", "restore"), err)
	}
	assertFailureStaysTyped(ctx, t, h, s, WindowFailureTyped, EdgeRestore,
		legContext(EdgeRestore, "failed", "failure stays typed across restore"))
	assertExactlyOnce(ctx, t, h, s, prompt, legContext(EdgeRestore, "failed", "transcript survives"))
	f := h.Flags().FleetRelease
	if !f.DrainsRuntime {
		return "", skipReasonForReleaseFlag(legName(EdgeRestore, "failed")), nil
	}
	return fmt.Sprintf("release→restore: the typed failure stayed honest (fleet.release=%s)", f.Value), nil, nil
}

// skipReasonForReleaseFlag builds the fleet.release OFF skip (the
// §1.3 OFF semantics: the skip NAMES the flag and cites the documented
// no-op). The row resolves THROUGH the flags table (the registry's
// declared data) — the driver reads declarations, never guesses; a
// registry with no declared no-drain row yields NO skip (the arm
// exists for every registered harness).
func skipReasonForReleaseFlag(arm string) *SkipReason {
	for _, id := range agent.KnownHarnesses() {
		row, err := flagsFor(id.Type)
		if err != nil {
			continue
		}
		if !row.FleetRelease.DrainsRuntime {
			return &SkipReason{
				Kind:     SkipKindFlagOff,
				Flag:     FlagFleetRelease,
				Witness:  row.FleetRelease.Value,
				Citation: row.FleetRelease.Citation,
				Arm:      arm + "/drain-observed",
			}
		}
	}
	return nil
}

// --- restart --------------------------------------------------------------

// cellRestartBusy: harness process death mid-turn. Within the
// boot-epoch convergence bound the truth converges idle-or-error —
// NEVER latched busy (IC-4); the documented recovery is OBSERVED (the
// re-drive completes; the re-driven prompt lands EXACTLY ONCE — the
// #2222 gap-4 class's dedupe).
func cellRestartBusy(ctx context.Context, t *testing.T, h HarnessHandle, b *RunBudget) (string, *SkipReason, error) {
	s, err := h.Spawn(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("spawn: %w", err)
	}
	prompt := drivePrompt("statusprop restart/busy interrupt driver turn")
	if err := h.DriveTurn(ctx, s, PhaseBusy, prompt); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeRestart, "busy", "drive"), err)
	}
	if err := h.Restart(ctx); err != nil {
		return skipCell(err, legName(EdgeRestart, "busy"))
	}
	assertNotBusyWithin(ctx, t, h, s, WindowDeathConvergence, EdgeRestart, PhaseBusy,
		legContext(EdgeRestart, "busy", "boot-epoch convergence (never latched busy)"))
	if err := h.Restore(ctx, s); err != nil {
		return "", nil, fmt.Errorf("%s: restore: %w", legContext(EdgeRestart, "busy", "restore"), err)
	}
	redrive := drivePrompt("statusprop restart/busy re-drive driver turn")
	if err := h.DriveTurn(ctx, s, PhaseSettled, redrive); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeRestart, "busy", "re-drive"), err)
	}
	assertExactlyOnce(ctx, t, h, s, redrive, legContext(EdgeRestart, "busy", "the re-drive duplicates nothing"))
	return fmt.Sprintf("death converged within %s, the re-drive settled, the transcript holds the re-drive exactly once (resume.evidence=%s)",
		WindowDeathConvergence, h.Flags().ResumeEvidence), nil, nil
}

// cellRestartSettled: a restart AT REST never manufactures busy.
func cellRestartSettled(ctx context.Context, t *testing.T, h HarnessHandle, b *RunBudget) (string, *SkipReason, error) {
	s, err := h.Spawn(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("spawn: %w", err)
	}
	prompt := drivePrompt("statusprop restart/settled driver turn")
	if err := h.DriveTurn(ctx, s, PhaseSettled, prompt); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeRestart, "settled", "drive"), err)
	}
	if err := h.Restart(ctx); err != nil {
		return skipCell(err, legName(EdgeRestart, "settled"))
	}
	assertNotBusyWithin(ctx, t, h, s, WindowDeathConvergence, EdgeRestart, PhaseSettled,
		legContext(EdgeRestart, "settled", "a restart at rest never manufactures busy"))
	if err := h.Restore(ctx, s); err != nil {
		return "", nil, fmt.Errorf("%s: restore: %w", legContext(EdgeRestart, "settled", "restore"), err)
	}
	assertNotBusyWithin(ctx, t, h, s, WindowSpawnAtRest, EdgeRestart, PhaseSettled,
		legContext(EdgeRestart, "settled", "restore at rest manufactures no busy"))
	assertTranscriptSurvives(ctx, t, h, s, prompt, legContext(EdgeRestart, "settled", "transcript survives"))
	return fmt.Sprintf("restart at rest: the truth stayed idle-or-absent, the transcript survived (witness.transcript_tail=%s)",
		h.Flags().WitnessTranscriptTail), nil, nil
}

// cellRestartFailed: a typed-failed turn's mark survives the restart
// honestly — never resurrected busy, never re-presented completed.
func cellRestartFailed(ctx context.Context, t *testing.T, h HarnessHandle, b *RunBudget) (string, *SkipReason, error) {
	s, err := h.Spawn(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("spawn: %w", err)
	}
	prompt := drivePrompt("statusprop restart/failed driver turn")
	if err := h.DriveTurn(ctx, s, PhaseFailed, prompt); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeRestart, "failed", "drive"), err)
	}
	if err := h.Restart(ctx); err != nil {
		return skipCell(err, legName(EdgeRestart, "failed"))
	}
	assertFailureStaysTyped(ctx, t, h, s, WindowDeathConvergence, EdgeRestart,
		legContext(EdgeRestart, "failed", "the failure stays honest across the restart"))
	if err := h.Restore(ctx, s); err != nil {
		return "", nil, fmt.Errorf("%s: restore: %w", legContext(EdgeRestart, "failed", "restore"), err)
	}
	assertNotBusyWithin(ctx, t, h, s, WindowSpawnAtRest, EdgeRestart, PhaseFailed,
		legContext(EdgeRestart, "failed", "restore manufactures no busy"))
	assertExactlyOnce(ctx, t, h, s, prompt, legContext(EdgeRestart, "failed", "transcript survives"))
	return fmt.Sprintf("restart over a typed failure: the mark stayed honest, the transcript survived (resume.evidence=%s)",
		h.Flags().ResumeEvidence), nil, nil
}

// --- re-claim -------------------------------------------------------------
//
// The re-claim edge is B7's claim re-drive at B3's truth: the evidence
// pass re-reads the lapsed claim's store truth (the claim-token
// guard's "the claim lapsed — re-read"); a stale busy clears from
// evidence within the lease bound; the live-turn never-idle guard
// holds (a busy mark younger than the bound, or a live registry still
// seeing the turn, is NEVER cleared); a lapsed claim never resurrects;
// the ledger stays complete.

// cellReclaimBusy: the lapsed claim's stale busy clears from evidence;
// the never-idle guard holds on both its arms. The cell scripts the
// claim clock: the lapse's TTL expiry (the mark ages past the
// shortened lease bound) before arm A's re-read; arm B1 re-reads
// IMMEDIATELY (the mark is younger than the bound — the guard holds);
// arm B2 holds the LIVE registry and ages past the bound (ONLY the
// live registry's veto explains the busy surviving).
func cellReclaimBusy(ctx context.Context, t *testing.T, h HarnessHandle, b *RunBudget) (string, *SkipReason, error) {
	s, err := h.Spawn(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("spawn: %w", err)
	}

	// Arm A: the stale busy clears from evidence (never resurrected).
	hold := drivePrompt("statusprop re-claim/busy held driver turn")
	if err := h.HoldTurn(ctx, s, hold); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeReclaim, "busy", "hold"), err)
	}
	if _, err := AwaitTruth(ctx, WindowBusyPropagate, EdgeReclaim, PhaseBusy, string(h.ID()),
		truthOf(ctx, h, s), func(v TruthView) bool { return v.Busy }); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeReclaim, "busy", "busy propagate"), err)
	}
	if err := h.LapseClaim(ctx, s); err != nil {
		return skipCell(err, legName(EdgeReclaim, "busy"))
	}
	time.Sleep(claimLapseTTL) // the claim's TTL expiry: the busy mark ages past the lease bound
	if _, err := h.ReclaimEvidence(ctx, s); err != nil {
		return skipCell(err, legName(EdgeReclaim, "busy"))
	}
	assertNotBusyWithin(ctx, t, h, s, WindowClaim, EdgeReclaim, PhaseBusy,
		legContext(EdgeReclaim, "busy", "the stale busy cleared from evidence (never resurrected)"))

	// Arm B1: the never-idle guard — a busy mark YOUNGER than the lease
	// bound is not stale; the re-read must NOT clear it (the #1311
	// freshness gate: a busy-fold landing during the store read
	// postdates the sweep's stamp).
	young := drivePrompt("statusprop re-claim/busy young driver turn")
	if err := h.HoldTurn(ctx, s, young); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeReclaim, "busy", "the young mark's hold"), err)
	}
	if _, err := AwaitTruth(ctx, WindowBusyPropagate, EdgeReclaim, PhaseBusy, string(h.ID()),
		truthOf(ctx, h, s), func(v TruthView) bool { return v.Busy }); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeReclaim, "busy", "the young mark's busy"), err)
	}
	if err := h.LapseClaim(ctx, s); err != nil {
		return skipCell(err, legName(EdgeReclaim, "busy"))
	}
	if _, err := h.ReclaimEvidence(ctx, s); err != nil {
		return skipCell(err, legName(EdgeReclaim, "busy"))
	}
	guardView, err := AwaitTruth(ctx, WindowClaim, EdgeReclaim, PhaseBusy, string(h.ID()),
		truthOf(ctx, h, s), func(v TruthView) bool { return v.Busy })
	if err != nil {
		return "", nil, fmt.Errorf("%s: the never-idle guard FAILED — a busy mark younger than the lease bound was cleared from stale evidence (the live-turn never-idle guard's own shape): %w",
			legContext(EdgeReclaim, "busy", "guard: young mark"), err)
	}
	assertOneBusyAnswer(t, guardView, legContext(EdgeReclaim, "busy", "guard: one busy answer"))

	// Arm B2: the LIVE registry still seeing the turn vetoes the
	// idle-biased LIST (the record-vs-alive rule's converse — the
	// LiveBusy seam's own arm). The mark's age passes the bound, so
	// ONLY the live registry's veto explains the busy surviving.
	if err := h.HoldLiveBusy(ctx, s); err != nil {
		return skipCell(err, legName(EdgeReclaim, "busy"))
	}
	time.Sleep(claimLiveHold) // age past the shortened bound: the age gate alone would clear
	if _, err := h.ReclaimEvidence(ctx, s); err != nil {
		return skipCell(err, legName(EdgeReclaim, "busy"))
	}
	if _, err := AwaitTruth(ctx, WindowClaim, EdgeReclaim, PhaseBusy, string(h.ID()),
		truthOf(ctx, h, s), func(v TruthView) bool { return v.Busy }); err != nil {
		return "", nil, fmt.Errorf("%s: the live registry's busy was cleared from the idle-biased record — the record-vs-alive conflation is the B3 violation class: %w",
			legContext(EdgeReclaim, "busy", "guard: live registry"), err)
	}

	// The re-drive under the fresh claim token: the held turn finishes,
	// the ledger stays complete, each prompt exactly once.
	if err := h.FinishHeldTurn(ctx, s); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeReclaim, "busy", "the re-drive"), err)
	}
	if _, err := h.AwaitSettle(ctx, s, WindowSettlePropagate); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeReclaim, "busy", "the re-drive settles"), err)
	}
	assertExactlyOnce(ctx, t, h, s, hold, legContext(EdgeReclaim, "busy", "exactly-once (first prompt)"))
	assertExactlyOnce(ctx, t, h, s, young, legContext(EdgeReclaim, "busy", "exactly-once (re-drive prompt)"))
	return fmt.Sprintf("the lapsed claim's stale busy cleared within %s; the never-idle guard held on both arms (young mark, live registry)",
		WindowClaim), nil, nil
}

// cellReclaimSettled: a lapsed claim over a settled session never
// resurrects; the re-drive's ledger stays unpolluted.
func cellReclaimSettled(ctx context.Context, t *testing.T, h HarnessHandle, b *RunBudget) (string, *SkipReason, error) {
	s, err := h.Spawn(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("spawn: %w", err)
	}
	prompt := drivePrompt("statusprop re-claim/settled driver turn")
	if err := h.DriveTurn(ctx, s, PhaseSettled, prompt); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeReclaim, "settled", "drive"), err)
	}
	if err := h.LapseClaim(ctx, s); err != nil {
		return skipCell(err, legName(EdgeReclaim, "settled"))
	}
	cleared, err := h.ReclaimEvidence(ctx, s)
	if err != nil {
		return skipCell(err, legName(EdgeReclaim, "settled"))
	}
	if cleared {
		return "", nil, fmt.Errorf("%s: the evidence pass reported a busy clear on a SETTLED session — the re-read manufactured a busy answer (the phantom shape)",
			legContext(EdgeReclaim, "settled", "no busy to clear"))
	}
	assertNotBusyWithin(ctx, t, h, s, WindowClaim, EdgeReclaim, PhaseSettled,
		legContext(EdgeReclaim, "settled", "the lapsed claim never resurrects"))
	redrive := drivePrompt("statusprop re-claim/settled re-drive driver turn")
	if err := h.DriveTurn(ctx, s, PhaseSettled, redrive); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeReclaim, "settled", "re-drive"), err)
	}
	assertExactlyOnce(ctx, t, h, s, prompt, legContext(EdgeReclaim, "settled", "the ledger is unpolluted"))
	return "the lapsed claim stayed lapsed, the re-drive settled, the ledger unpolluted", nil, nil
}

// cellReclaimFailed: a typed-failed turn behind a lapsed claim — the
// failure never resurrects as busy or completed.
func cellReclaimFailed(ctx context.Context, t *testing.T, h HarnessHandle, b *RunBudget) (string, *SkipReason, error) {
	s, err := h.Spawn(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("spawn: %w", err)
	}
	prompt := drivePrompt("statusprop re-claim/failed driver turn")
	if err := h.DriveTurn(ctx, s, PhaseFailed, prompt); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeReclaim, "failed", "drive"), err)
	}
	if err := h.LapseClaim(ctx, s); err != nil {
		return skipCell(err, legName(EdgeReclaim, "failed"))
	}
	if _, err := h.ReclaimEvidence(ctx, s); err != nil {
		return skipCell(err, legName(EdgeReclaim, "failed"))
	}
	assertFailureStaysTyped(ctx, t, h, s, WindowClaim, EdgeReclaim,
		legContext(EdgeReclaim, "failed", "the failure never resurrects"))
	redrive := drivePrompt("statusprop re-claim/failed re-drive driver turn")
	if err := h.DriveTurn(ctx, s, PhaseSettled, redrive); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeReclaim, "failed", "re-drive"), err)
	}
	assertExactlyOnce(ctx, t, h, s, prompt, legContext(EdgeReclaim, "failed", "the ledger stays complete"))
	return "the typed failure stayed honest across the re-drive; the ledger stays complete", nil, nil
}

// --- upgrade --------------------------------------------------------------

// cellUpgradeBusy: the generation boundary resets the busy registry
// (the old marks are exactly as fictional as the dead process) and the
// session continues coherently (the post-boundary turn settles — its
// events ordered after the flush).
func cellUpgradeBusy(ctx context.Context, t *testing.T, h HarnessHandle, b *RunBudget) (string, *SkipReason, error) {
	s, err := h.Spawn(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("spawn: %w", err)
	}
	prompt := drivePrompt("statusprop upgrade/busy driver turn")
	if err := h.DriveTurn(ctx, s, PhaseBusy, prompt); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeUpgrade, "busy", "drive"), err)
	}
	if err := h.Upgrade(ctx); err != nil {
		return skipCell(err, legName(EdgeUpgrade, "busy"))
	}
	assertNotBusyWithin(ctx, t, h, s, WindowReseed, EdgeUpgrade, PhaseBusy,
		legContext(EdgeUpgrade, "busy", "the busy registry reset at the boundary"))
	if err := h.Restore(ctx, s); err != nil {
		return "", nil, fmt.Errorf("%s: restore: %w", legContext(EdgeUpgrade, "busy", "restore"), err)
	}
	post := drivePrompt("statusprop upgrade/busy post-boundary driver turn")
	if err := h.DriveTurn(ctx, s, PhaseSettled, post); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeUpgrade, "busy", "the coherent continuation"), err)
	}
	return fmt.Sprintf("the boundary reset the busy marks within %s; the session continued coherently",
		WindowReseed), nil, nil
}

// cellUpgradeSettled: the upgrade at rest preserves idle truth and
// coherent continuation.
func cellUpgradeSettled(ctx context.Context, t *testing.T, h HarnessHandle, b *RunBudget) (string, *SkipReason, error) {
	s, err := h.Spawn(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("spawn: %w", err)
	}
	prompt := drivePrompt("statusprop upgrade/settled driver turn")
	if err := h.DriveTurn(ctx, s, PhaseSettled, prompt); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeUpgrade, "settled", "drive"), err)
	}
	if err := h.Upgrade(ctx); err != nil {
		return skipCell(err, legName(EdgeUpgrade, "settled"))
	}
	assertNotBusyWithin(ctx, t, h, s, WindowReseed, EdgeUpgrade, PhaseSettled,
		legContext(EdgeUpgrade, "settled", "the boundary manufactures no busy"))
	if err := h.Restore(ctx, s); err != nil {
		return "", nil, fmt.Errorf("%s: restore: %w", legContext(EdgeUpgrade, "settled", "restore"), err)
	}
	if err := h.DriveTurn(ctx, s, PhaseSettled, drivePrompt("statusprop upgrade/settled post-boundary driver turn")); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeUpgrade, "settled", "continuation"), err)
	}
	assertExactlyOnce(ctx, t, h, s, prompt, legContext(EdgeUpgrade, "settled", "the transcript survived the boundary"))
	return "the upgrade at rest: idle truth preserved, the session continued coherently", nil, nil
}

// cellUpgradeFailed: the typed failure survives the boundary honestly.
func cellUpgradeFailed(ctx context.Context, t *testing.T, h HarnessHandle, b *RunBudget) (string, *SkipReason, error) {
	s, err := h.Spawn(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("spawn: %w", err)
	}
	prompt := drivePrompt("statusprop upgrade/failed driver turn")
	if err := h.DriveTurn(ctx, s, PhaseFailed, prompt); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeUpgrade, "failed", "drive"), err)
	}
	if err := h.Upgrade(ctx); err != nil {
		return skipCell(err, legName(EdgeUpgrade, "failed"))
	}
	assertFailureStaysTyped(ctx, t, h, s, WindowReseed, EdgeUpgrade,
		legContext(EdgeUpgrade, "failed", "the failure stays honest across the boundary"))
	if err := h.Restore(ctx, s); err != nil {
		return "", nil, fmt.Errorf("%s: restore: %w", legContext(EdgeUpgrade, "failed", "restore"), err)
	}
	if err := h.DriveTurn(ctx, s, PhaseSettled, drivePrompt("statusprop upgrade/failed post-boundary re-drive driver turn")); err != nil {
		return "", nil, fmt.Errorf("%s: %w", legContext(EdgeUpgrade, "failed", "re-drive"), err)
	}
	assertExactlyOnce(ctx, t, h, s, prompt, legContext(EdgeUpgrade, "failed", "the failure's transcript survived"))
	return "the typed failure stayed honest across the boundary; the re-drive settled", nil, nil
}

// --- skip plumbing --------------------------------------------------------

// skipFromHandle converts a handle's *SkipError into the cell's typed
// skip (the composition's honest arm scope — never a fake arm); a
// non-skip error is the leg's failure and is returned verbatim.
func skipFromHandle(err error, arm string) (*SkipReason, error) {
	var se *SkipError
	if errors.As(err, &se) {
		se.Reason.Arm = arm
		return &se.Reason, nil
	}
	return nil, err
}

// skipCell is skipFromHandle in the cells' 3-tuple return shape.
func skipCell(err error, arm string) (string, *SkipReason, error) {
	skip, err := skipFromHandle(err, arm)
	return "", skip, err
}
