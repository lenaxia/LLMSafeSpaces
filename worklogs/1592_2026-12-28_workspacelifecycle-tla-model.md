# Worklog: WorkspaceLifecycle.tla, a model of the controller's workspace phase machine, with five lane-enforced negatives and the FN3d fix it forced

**Date:** 2026-12-28
**Session:** Board task `tsk-velvet-condor-tints` (coverage audit S8, gap 7; `test-audit/01-matrix.md` §7.2 M3).
**Status:** Complete

---

## Objective

The workspace phase machine (`controller/internal/workspace/phase_*.go`, `recovery_policy.go`) had no model, and its unhappy paths (refused pod, recovery loops, generation bumps, suspend) had no counterexample in CI. The goal was a model whose must-fail configs redden the lane when a guard is deleted.

## Work Completed

- `spec/tla/WorkspaceLifecycle.tla`: one CR, its deterministically-named pod, its PVC, and the API's spec-side requests. One reconcile per atomic step, each handler's branches in the code's order. The environment is the kubelet (settle and reap are weakly fair, crash and recover are unfair), admission (refusal may persist), and the user (suspend, resume, restart, delete).
- Invariants: `TypeOK`, `ActiveImpliesRunningPod`, `SuspendPreservesPVC`, `RecoveryBounded`, `RefusalSurfaced`, `ResumeRestoresState`. Action properties: `AtMostOnePod`, `TerminatingAbsorbing`. Liveness: `CreateResolves`, `SuspendResolves`, `DeleteResolves`, `ResumeResolves`.
- `MC_WorkspaceLifecycle.cfg`: 2,021 distinct states, 0 pruned. `models.tsv` bound 2,700, allowance 100.
- `negatives.tsv`:
  - `NEG_NoRecoveryCap` → `RecoveryBounded`
  - `NEG_RefusedPodRetriesForever` → `CreateResolves`
  - `NEG_SuspendDeletesPVC` → `SuspendPreservesPVC`
  - `NEG_StaleGenerationActive` → `ActiveImpliesRunningPod`
  - `NEG_CreatingIgnoresCrashloop` → `CreateResolves`
- **FN3d** (`phase_creating.go`): a main-container CrashLoopBackOff in Creating beyond `stuckScheduledPendingTimeout` deletes the pod and enters Process recovery. The first faithful model run violated `CreateResolves`; a unit test reproduced the gap (`creating_main_crashloop_test.go`).

## Key Decisions

- The model describes the fixed protocol, with one boolean per defense, so one module serves the MC config and every NEG.
- Failure classes collapse into one counter saturated at `ExhaustionAfter`. The code's counters are class-agnostic and every decision tests `>= ExhaustionAfter`, so the quotient is exact and the model stays finite without a pruning constraint.
- `seen` (no unobserved event) is the bounded grace in `ActiveImpliesRunningPod`.
- L5 (the `clearSuspendRequest` window) is left to PR #2588; requests are cleared atomically here.
- L7 (suspended before the PVC exists, so resume can never build a pod) is documented, not fixed. It is surfaced (`PodCreateFailed`), so `CreateResolves` holds.

## Tests Run

- Local TLC 1.8.0 via `run-tlc-lane.sh` on a copy holding only the WorkspaceLifecycle rows: `LANE PASS`. Each NEG fails on exactly its pinned property.
- `go test ./spec/tla/` (README/TSV consistency): ok.
- `go test -short -run 'MainCrashLoop|MainContainerCrashLooping|Creating' ./controller/internal/workspace/`: red without FN3d, green with it.

## Files Modified

- `spec/tla/WorkspaceLifecycle.tla`, `MC_WorkspaceLifecycle.cfg`, five `NEG_*.cfg` (new)
- `spec/tla/models.tsv`, `spec/tla/negatives.tsv`, `spec/tla/README.md`
- `controller/internal/workspace/phase_creating.go`, `creating_main_crashloop_test.go` (new)
- this worklog
