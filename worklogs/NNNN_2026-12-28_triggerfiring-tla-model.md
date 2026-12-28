# Worklog: TriggerFiring.tla, a model of cron firing across replicas and the workflow-run status machine, with four lane-enforced negatives

**Date:** 2026-12-28
**Session:** Board task `tsk-quixotic-outpost-rambles` (coverage audit S11, gap 10; `test-audit/01-matrix.md` §7.2 M5).
**Status:** Complete

---

## Objective

Cron firing, the run status machine and the auto-disable breaker had no model, and the defect shapes found in the audit (L1 unguarded terminal writes, L3 lost cron ticks, L4 orphaned runs) had no counterexample. The goal was a model whose must-fail configs redden the lane when a guard is deleted.

## Work Completed

- `spec/tla/TriggerFiring.tla`: two-step cron claim (`ClaimBegin` = the `FOR UPDATE SKIP LOCKED` select, `ClaimCommit` = the advance plus the L3 account), `Fire` after the commit (late-tick skip, single-in-flight skip, or fire row + queued run in one tx), the Reconciler (`ClaimRun`, the #1834 `Gate`, `Succeed`, `FailRun` with the breaker), the L4 `Sweep`, the cancel API (`CancelRead` / `CancelWrite`), replica `Crash`, the owner's disable and the clock.
- Invariants: `TypeOK`, `AtMostOncePerSlot`, `NoFireWhenDisabled`, `BreakerOpenBlocksFire`, `RunCreateAtomic`, `CronTickAccounted`. Action property `TerminalAbsorbing`. Liveness `RunEventuallyTerminal`, `DueEventuallyFires`.
- `MC_TriggerFiring.cfg`: 7,592 distinct, 0 pruned; `models.tsv` bound 10,000, allowance 100.
- `negatives.tsv`: `NEG_NoRowLock` → `AtMostOncePerSlot`, `NEG_RunUnguarded` → `TerminalAbsorbing` (L1), `NEG_DisableRace` → `NoFireWhenDisabled`, `NEG_FireAfterCommit` → `CronTickAccounted` (L3).
- README section with the check ↔ Go pin table, the NEG traces, and two shapes noted while modeling (the two-statement breaker trip; the double row for a stalled tick under #2591).

## Key Decisions

- The model is the fixed protocol (#2587 guard, #2590 sweep, #2591 account), one boolean per defense, so one module serves the MC config and every NEG.
- `NoFireWhenDisabled` is stated at execution, not at mint: the claim commits before the fire, so a disable can land between them and the run is still minted. The #1834 gate is what keeps it from executing. Stating it at mint would fail against today's code by design.
- The breaker trip is one step in the model; the real two-statement window is documented, not modeled.
- The sweep is always on. Removing it fails `RunEventuallyTerminal` (scratch run); it is not a pinned NEG because negatives pin safety properties of one defense each.

## Tests Run

- Local TLC 1.8.0 via `run-tlc-lane.sh` on a copy holding only the TriggerFiring rows: MC 7,592 distinct, 0 pruned, PASS; each NEG fails on exactly its pinned property.
- Scratch mutation (not committed): `Sweep` disabled → `RunEventuallyTerminal` violated.
- `go test ./spec/tla/` (lane script + README/TSV consistency): ok.

## Files Modified

- `spec/tla/TriggerFiring.tla`, `MC_TriggerFiring.cfg`, `NEG_NoRowLock.cfg`, `NEG_RunUnguarded.cfg`, `NEG_DisableRace.cfg`, `NEG_FireAfterCommit.cfg` (new)
- `spec/tla/models.tsv`, `spec/tla/negatives.tsv`, `spec/tla/README.md`
- this worklog
