# Worklog — TLC lane: per-config budgets + multiple workers

Lane: `tsk-swarthy-cyclone-verifies`. PR #2737. Unblocks #2716.

## Problem

`spec/tla/run-tlc-lane.sh` ran every config under one wall-clock guard
(`TLA_MODEL_TIMEOUT_SECS`, 600 s) on one TLC worker. SprintBoard was close
to it: 474,765 distinct in 343 s on main's CI, 633,005 in 536 s with #2689.
#2716's procGone/sessDeleted split (1,081,143 distinct) cannot fit 600 s on
one worker.

## Change

- `spec/tla/timeouts.tsv` (new): per-config budgets, `config timeout_secs`.
  A config with no row runs under the default (`TLA_MODEL_TIMEOUT_SECS`, 600 s).
  `MC_SprintBoard` gets 1800 s. The lane validates the table before any
  model runs (positive integers, 2 columns, no duplicates, no stale rows). A
  rc 124 failure names the exceeded budget.
- `MC_*` runs pass `-workers $TLA_WORKERS` (default `auto`). `NEG_*` runs
  stay at `-workers 1`: TLC stops at the first violation it finds, and
  with N workers which one is found first is a race, so the "exactly the
  pinned property" check could flip.
- `.github/workflows/tla-model-checking.yml`: `timeout-minutes` 30 → 60,
  pinned ≥ largest budget + 600 s by
  `TestTimeoutsTSV_JobTimeoutCoversLargestBudget`.
- README section "Per-model budgets and workers"; lane tests for budget
  selection, env/table precedence, malformed tables, the rc 124 message,
  worker args.
- No model, cfg, `models.tsv` bound or prune allowance changed.

## Verification

- Local, same jar and configs, `-workers 1` vs `-workers 4`: every
  distinct and generated count identical on all 13 `MC_*` configs (main)
  and on #2716's resolved SprintBoard (1,081,143 / 7,554,769; 1,215 s on
  1 worker, 431 s on 4).
- `StateConstraint` coverage counters are schedule-dependent under N
  workers: SprintBoard pruned 329,100 (1 worker) vs 328,956 (4 workers),
  −0.04%. The prune check is an upper bound with ~2× headroom, so this
  cannot change its verdict (documented in the README).
- CI run 52752039334 (PR head 8727be8bc): TLC "with 4 workers on 4 cores",
  every pinned count exact, SprintBoard 474,765 in 2 min 23 s (was
  5 min 43 s), TLC job 5 min 47 s (was ~12.5 min).

## Follow-up

#2716's SprintBoard prunes ~680,500 candidates, over main's 660,000
allowance: #2716 must raise `max_prunes` with its new bound.
