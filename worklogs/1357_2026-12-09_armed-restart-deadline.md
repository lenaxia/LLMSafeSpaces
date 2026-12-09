# Worklog: the armed-restart deadline — closing the 05:14 liveness hole

**Date:** 2026-12-09
**Session:** tsk-distant-scallop-squeals (epic: TLA model implications — the architectural findings formal analysis proved; branch `tla-impl/restart-deadline`, stacked from `tla-impl/claim-unify`, carrying the `spec/tla-board-models` models)
**Status:** Complete (model + production fix + born-red pins)

---

## Objective

The TLA+ SessionPropagation model's `ArmedResolves` property pinned a liveness hole: `Arm` raises the restart flag, but the model only held the property by ASSUMING `WF_vars(Execute)` — a fairness assumption production never provides. Live shape: the 05:14 marker — a restart-reason marker written at decision time whose deferred restart never fired (unbounded while any busy session "progresses", per #1342's progress-keyed defer; and if the pod dies mid-arm, the boot reader misattributes it as "opencode restarted"). The user-visible symptom: the interrupted-turn churn (the 'Response interrupted' banner). The fix, per the task charter: a deadline. Arm sets a TTL; the supervisor's sweep enforces it — EXECUTE the restart (the conservative default) or CLEAR the arm with a loud typed reason (the operator's choice — SILENT is not an option).

---

## The model (spec/tla/SessionPropagation.tla)

The model's restart machinery now encodes the deadline:

- **`Arm` sets a TTL alongside the flag** — `armDeadline' = now + ttl`, `ttl \in ArmTTLs` (a CONSTANT: the bounded configuration space; no member admits an infinite TTL). The marker records the live arm (`marker' = "armed"`, the 05:14 on-disk shape).
- **The supervisor's sweep enforces the TTL** — new `Sweep` action: the clock tick (`now' = now + 1`) and the deadline enforcement are ONE observation (the SprintBoard lease-ladder finding applied: an unobserved deadline is no deadline). Crossing the deadline the sweep resolves the arm atomically: `SweepEnforceExecute` (child dies, marker `executed_on_deadline` — the conservative default) or `SweepEnforceClear` (the arm retires, marker `cleared_on_deadline` — the operator's choice). The two legs are modeled as the sweep's nondeterminism: `ArmedResolves` must hold under EITHER operator choice.
- **`WF_vars(Execute)` is REMOVED from `Fairness`**, replaced by `WF_vars(Sweep)`. That is the whole point: the guarantee is no longer an assumption that the executor fires on its own; it is the supervisor's periodic poll — real scheduled machinery — whose tick structurally carries the enforcement.
- **Two new safety invariants**:
  - `ArmBounded == armed => armDeadline > now` — the arm never outlives its TTL (the safety form of `ArmedResolves`; inductive over the full state space).
  - `NeverSilent == ~armed => marker # "armed"` — a resolved arm always leaves its typed outcome on the restart marker (the "never silent persistence" contract; the clear leg without its typed reason is caught here).

TLC (complete exploration, 4,235 distinct states / 8,470 with the liveness tableau): **no error** — `ArmedResolves` now holds with NO fairness on Execute, alongside the 7 safety invariants and `QueueDrainsNewWork`.

### Mutation evidence (born-red at the model level)

| Mutation (spec/tla/mutations/, scratch) | Result |
|---|---|
| Remove the sweep's deadline enforcement (Sweep = pure tick — the production truth pre-fix) | **`ArmBounded` VIOLATED in 3 states**: Arm sets `armDeadline=1`, the sweep ticks past it, `armed` stays TRUE — the 05:14 armed-forever state, formally reproduced |
| The clear leg without its marker stamp (the silent clear) | **`NeverSilent` VIOLATED in 3 states**: `armed = FALSE`, `marker = "armed"` — the arm cleared with no typed reason |

Both invariants are load-bearing: the deadline enforcement and the typed-reason ride are what the checker demands.

## The production fix (cmd/workspace-agentd)

The production seam is exactly the model's: the restart controller = `makeSessionAwareRestartDecision` (secrets.go) — the shared decision behind all four restart classes (credential apply, relay injector, XDG config watcher, prompt-path wedge); the supervisor's sweep = the deferred goroutine's poll loop; the marker = the restart-reason marker (`last-restart-reason.json` shape, restart_reason.go).

1. **Arm sets a bounded, configurable TTL alongside the flag** (restart_reason.go): env `LLMSAFESPACES_RESTART_ARM_TTL_SECONDS`, default 24h, clamped into **[1min, 24h]** — absent/garbage/zero → default, below floor → floor, above ceiling → ceiling. **No configuration can reintroduce the unbounded arm.** The default sits far beyond #1342's longest legitimate progressing turn (the 2026-09-11 incident's 30-minute builds) — the deadline is a liveness backstop, not a turn-length policy. Policy knob: `LLMSAFESPACES_RESTART_DEADLINE_POLICY` ∈ {execute, clear}, default `execute` (the conservative default); an invalid value (including `silent`) refuses to `execute`.
2. **The supervisor sweep enforces the TTL** (secrets.go): each poll tick checks the deadline FIRST. Expired → `enforceArmDeadline`: the **execute leg** force-restarts interrupt-first (the #1342 S12 semantics — a controlled death is graceful), and the **clear leg** retires the arm without restarting. Both legs are LOUD: a Warn log, the typed outcome on the restart marker, and the `agentd_restart_deadline_enforcements_total{policy,outcome}` counter. Never silent persistence: the #1342 progress-keyed defer ends at the deadline — a churning session can no longer hold an armed restart open forever.
3. **The typed reason rides the restart marker** (restart_reason.go): the marker JSON gains the additive `deadline` record — `{armedAt, ttlSeconds, policy, outcome?, outcomeAt?}` (`omitempty`: crash/oom/watchdog markers — the immediate-restart classes that never arm — are byte-identical to the old shape). Arm stamps the record (`armRestartDeadline`, riding the class's own decision-site marker — its reason is preserved); every resolution stamps its outcome write-once (`resolveRestartDeadlineOutcome`): `executed` (idle window / stall force), `executed_on_deadline`, `cleared_on_deadline`.
4. **The born-red pin, cross-boot leg** (restart_reason.go `logRestartReason`): the boot reader is the deadline's sweep across pod death. A marker whose arm never resolved PAST its TTL — the exact 05:14 shape — now WARNs with the typed reason ("armed restart never executed: the deadline passed without the restart firing") instead of the pre-fix behavior (the misattributed "opencode restarted" Info line, or Debug-stale silence). A resolved arm keys freshness off `outcomeAt` (the restart's execution time, not the arm time — an arm that rode a maintenance window for hours and executed minutes before the pod died is a FRESH attribution).

Wiring: the three production call sites pass `DeadlineMarkerPath` (the credential-apply handler's `markerPath`, `relayKillFunc`'s `markerPathFromEnv()` covering the relay + XDG classes, the wedge fire path's `markerPathFromEnv()`); tests and unwired topologies pass none — the deadline machinery still enforces (the marker is observability, never a gate, the house rule).

## Born-red evidence (production pins, restart_deadline_test.go — authored before the fix)

- Behavior-level: with the loud leg disabled (the pre-fix reader simulated), `TestLogRestartReason_ArmedNeverExecutedPastTTL_LoudNotSilent` FAILS — the expired-unresolved arm produces no Warn (silence/misattribution). With the fix: PASSES, and asserts the misattributed "opencode restarted" line is absent. Measured both ways this session (red → green).
- `TestMakeSessionAwareRestartDecision_DeadlineExecutePolicy`: busy-forever progressing source (the #1342 hold-open shape), 80ms TTL → the sweep executes, the marker carries `executed_on_deadline`, the Warn fires, pendingApply drops, the counter increments.
- `TestMakeSessionAwareRestartDecision_DeadlineClearPolicy`: same shape, clear policy → NO restart ever (`require.Never`), the marker carries `cleared_on_deadline`, the Warn fires.
- Arm/TTL/policy knob tests: defaults, clamps (floor + ceiling — "no configured forever"), garbage refusal; the arm stamp; the write-once outcome; never-armed markers untouched; the JSON shape (additive, old markers byte-compatible).
- Model-level: the two mutations above.

## Regression posture

`go build ./...` clean; `go vet` clean; the full `cmd/workspace-agentd` suite: **the only failures are the 8 pre-existing `TestPi*`/`TestSupervisePiSubprocess*` environment failures** — reproduced on a pristine `HEAD` worktree (no changes at all) this session, so they predate this branch (the pi spawn-env machinery, untouched by this change). Every restart/relay/admission/secrets/marker/xdg test family is green, including the untouched #1342 pins (`TestRestart1342_*` — the progress-keyed defer semantics are unchanged below the deadline).

## The implementation ↔ model correspondence

| Model | Production |
|---|---|
| `Arm` sets `armDeadline = now + ttl` + `marker = "armed"` | the deferral branch: `armRestartDeadline` stamps `{armedAt, ttlSeconds, policy}` on the class's marker |
| `Sweep` (tick + enforcement, one action) | the deferred goroutine's poll tick: deadline check first, `enforceArmDeadline` at expiry |
| `SweepEnforceExecute` / `SweepEnforceClear` (nondeterministic — both operator choices checked) | `LLMSAFESPACES_RESTART_DEADLINE_POLICY` = execute (default) / clear |
| `ArmBounded` (arm never outlives its TTL) | the bounded TTL knob + the sweep's enforcement |
| `NeverSilent` (resolved arm ⇒ typed outcome on the marker) | `resolveRestartDeadlineOutcome` on every resolution leg |
| `ArmedResolves` with NO `WF(Execute)` | the guarantee is the supervisor's real scheduled poll, not hope |

## Scope notes

- The sweep's resolution granularity is the poll cadence (`restartIdleCheckInterval`, 5s) — the enforcement lags the deadline by at most one tick.
- The shutdown-cancel leg (ctx.Done) leaves the marker unarmed-resolved deliberately: the arm died with the process, and the cross-boot sweep (the born-red leg above) is the loud channel for exactly that case.
- Sidecar mode: the deadline machinery runs agentd-side in both topologies (the decision + sweep live in agentd; the restart itself crosses the control socket, as today).

---

## Review round 1 (the PR's AI reviewer, verdict request-changes — remediated)

Four findings, all remediated (commit 2 of this branch):

1. **Overlapping arms cross-stamp the single-slot marker** (robustness, rule:7): a second concurrent arm (reachable — the restart decision runs outside `applyMu`; the wedge storm guard is fire-rate, not overlap) supersedes the live record, and the older arm's resolution could stamp the newer arm's LIVE record, with write-once then blocking the truthful stamp. **Fix — keyed stamps**: `armRestartDeadline` returns the arm's identity (RFC3339Nano `ArmedAt` — sub-second precision, unique per arm); `resolveRestartDeadlineOutcome` stamps ONLY the record whose `ArmedAt` matches the caller's key. Supersede semantics documented (the newest decision owns the shared marker); a superseded arm's marker stamp no-ops while its Warn log + metric stay loud. Pin: `TestMakeSessionAwareRestartDecision_TwoOverlappingArms_OutcomeStaysWithItsArm` (A clears late, B executes early; the marker keeps B's record + outcome; A never restarts) plus the unit-level foreign-key no-op case.
2. **`cleared_on_deadline` misattributed at boot** (correctness, rule:4): the clear leg fires NO restart, but the boot reader's Info line said "opencode restarted". **Fix**: the boot reader gains the outcome-aware leg — cleared arms log "armed restart cleared at its deadline (operator policy — no restart was fired)" (stale-aware); executed arms fall through to the restart line truthfully. Pin: `TestLogRestartReason_ArmedCleared_NoFalseRestartAttribution`.
3. **Corrupt-marker branches untested** (test-integrity, rule:0): torn-write cases added at both levels — `TestArmRestartDeadline_CorruptMarker_LoudErrorNeverWedge` (loud errors, no rewrite, no panic) and `TestMakeSessionAwareRestartDecision_CorruptMarker_StillEnforces` (the sweep still enforces at the TTL — the marker is never a gate).
4. **README mutation-state count** (docs-truth, advisory): corrected to the measured 3 states (Init → Arm → Sweep) at both occurrences.
