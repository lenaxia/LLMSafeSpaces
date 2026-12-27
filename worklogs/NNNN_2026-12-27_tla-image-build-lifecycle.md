# Worklog: TLA+ ImageBuildLifecycle model + NEG lane support (image factory S0)

**Date:** 2026-12-27
**Session:** Story S0 of the image-factory provider design (`01-design.md` §7, §8): port the
build-lifecycle prototype into `spec/tla/`, give the lane expected-violation (`NEG_*.cfg`) support,
document the model ↔ `buildsvc` ↔ conformance-suite mapping.
**Status:** Complete

---

## Objective

Land the provider-agnostic build-lifecycle model before any provider code (S1–S4 derive their state
machine and conformance cases from it), checked by `make tla` with a faulty provider, plus four
counterexample regressions the lane keeps red.

---

## Work Completed

### Model port (`spec/tla/ImageBuildLifecycle.tla`)

- Ported the §7 prototype. Three changes: a new `Abandon(b)` action (Dispatch error → 503, or
  commit conflict → cancel-on-conflict, `handlers/imagefactory_create.go:297-311`; the prototype
  reached `abandoned` only via `Crash`); `DispatchCall` encodes Strict idempotency in the action
  (`runs` unchanged on a Strict retry) instead of a `MaxRuns` constant; `Deliver`/`LoseCallback`
  take `(b, o)` so counterexample traces name them.
- Four lane configs, all `FaultyProvider = TRUE`: `MC_ImageBuildLifecycle_{Poll,Push}` (safety,
  2 builds, SYMMETRY) and `MC_ImageBuildLifecycleLive_{Poll,Push}` (1 build; liveness + the safety
  invariants re-checked).
- Push safety runs with `MaxCrashes = 0`: 3,013,762 → 1,088,218 distinct (~3.3 min → ~75 s,
  1 worker). Rationale in the README (a crash's core effect is reachable through `Abandon`; crash
  interleavings remain in the Poll safety and both Live configs).

### Lane (`run-tlc-lane.sh`, `models.tsv`, `negatives.tsv`, `lane_script_test.go`)

- `models.tsv` gains an optional 5th `module` column (several configs per module).
- `negatives.tsv` + failure mode 7: each `NEG_*.cfg` must exit 12/13 with exactly one violation
  line naming its pinned property; passing, another property, or a config error is red. Closed set
  like `models.tsv`.
- Stub-java tests for the module column, the NEG happy path, the three NEG failure modes plus exact
  name matching, the closed set; static pins on the real `negatives.tsv` ↔ README and on the four
  configs' `FaultyProvider = TRUE` + property lists.

---

## Key Decisions

- NEG configs check only `TypeOK` + the pinned property, so "fails with exactly the pinned property"
  is deterministic (TLC stops at the first violation found).
- The design `01-design.md` that every `§` reference cites is out-of-repo (orchestrator workspace,
  `/workspace/image-factory/01-design.md`); the README section says so explicitly (review finding on
  PR #2565). Landing it under `design/` is the orchestrator's call, outside S0's scope.
- `ErrBuildNotFound ×3` and the non-active-provider expiry are not separate actions; they map onto
  `Timeout`'s shape (documented abstraction in the README).

---

## Blockers

None. (S0-pre: `main` already carries the repinned sha from #2543; the vendoring follow-up #2552 is
independent of this change.)

---

## Tests Run

- `make tla` (local, pinned jar sha256 `660e7b33…`, `TLA_JAVA_OPTS=-Xmx3g`): LANE PASS — all nine
  models within bounds, four NEG configs fail as pinned.
- Mutation check with real TLC: `NEG_NoVerifyGate` with `VerifyGate = TRUE` → "COUNTEREXAMPLE
  REGRESSION LOST"; `NEG_Unguarded` re-pinned to another property → "wrong violation". Both red.
- `go test ./spec/tla/` — pass.

---

## Next Steps

- S1: implement `providertest` cases with the `TestTrace_*` names from the README's conformance table.
- S2/S3b: `buildsvc` transitions per the README's transition → action table; any new transition
  changes `ImageBuildLifecycle.tla` first.

---

## Files Modified

- `spec/tla/ImageBuildLifecycle.tla` (new)
- `spec/tla/MC_ImageBuildLifecycle_Poll.cfg`, `MC_ImageBuildLifecycle_Push.cfg`,
  `MC_ImageBuildLifecycleLive_Poll.cfg`, `MC_ImageBuildLifecycleLive_Push.cfg` (new)
- `spec/tla/NEG_NoVerifyGate.cfg`, `NEG_Unguarded.cfg`, `NEG_UnguardedPublish.cfg`,
  `NEG_PushNoDeadline.cfg` (new)
- `spec/tla/negatives.tsv` (new), `spec/tla/models.tsv`, `spec/tla/run-tlc-lane.sh`,
  `spec/tla/lane_script_test.go`, `spec/tla/README.md`
- `worklogs/1506_2026-12-27_tla-image-build-lifecycle.md`
