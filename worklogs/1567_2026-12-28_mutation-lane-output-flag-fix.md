# Worklog: the mutation lane runs, with recorded thresholds (measured − 5) and a ratchet

**Date:** 2026-12-28
**Session:** Board task `tsk-fuzzy-henna-drills` (coverage audit S9, gap 8; `test-audit/01-matrix.md` §3.3, §6 item "Fix the mutation lane").
**Status:** Complete (AC "green on 3 consecutive nights" can only be observed after merge; see Next Steps)

---

## Objective

`mutation.yml` failed every recorded run. Its matrix also listed `pkg/credentials`, which does not exist. The goal was a lane that runs, a recorded real score per target, and a threshold of measured − 5 with a ratchet.

## Work Completed

- **Root cause (not the 80% threshold):** gremlins v0.6.0 has no `--output-format` flag. `unleash` exited with `ERROR: unknown flag: --output-format` (run 52098260613, all four jobs) and wrote no report, so the gate failed on "no gremlins report". The gate also read `stats.mutationScore`, a key gremlins never emits. The real field is `test_efficacy`, in percent.
- `.github/mutation-thresholds.json` lists the targets and their floors, and the matrix is built from it. `pkg/credentials` is removed.
- `hack/mutation-gate.py gate` reads gremlins' real schema and prints efficacy, coverage and the live mutants. It fails in four cases:
  - efficacy below the threshold;
  - no report;
  - zero tested mutants;
  - no threshold for the target.

  It also prints a `::warning::` with the value to raise a threshold to when measured − 5 is more than 2 points above it.
- `hack/mutation-gate.py ratchet` runs as a `pull_request` job when the thresholds file, the gate or the workflow changes. It fails if a threshold is lowered or a target is dropped.
- `tests/ghaworkflows/mutation_lane_test.go` pins three things:
  - every target is a real Go package dir;
  - every threshold is recorded with measured and run, is above zero, and is at most measured − 5;
  - the gate and ratchet decisions, by executing the script against fixture reports.

## Recorded scores

Measuring dispatch: run 52231981558, head `e0e0177c2`, gate at threshold 0.

| Target | Killed | Lived | Not covered | Test efficacy | Mutator coverage | Threshold |
|---|---|---|---|---|---|---|
| `pkg/secrets` | 405 | 54 | 280 | 88.24% | 62.11% | 83 |
| `pkg/agentd/secrets` | 140 | 22 | 27 | 86.42% | 85.71% | 81 |
| `api/internal/services/auth` | 192 | 69 | 34 | 73.56% | 88.47% | 68 |

## Key Decisions

- The floor gates test efficacy (killed / (killed + lived)), not mutator coverage. Uncovered code is the coverage floors' job (S7). Efficacy answers whether the tests that execute a line would notice it changing.
- The ratchet blocks lowering at PR time and only warns at night. A nightly that edits its own floor would need write permissions and would hide regressions.
- Thresholds are integers rounded down from measured − 5, which gives about 5 points of slack against gremlins' run-to-run variance (timeouts, scheduling).

## Blockers

None in this diff. `Lint`, `govulncheck` and `Test` are red on main for an unrelated reason: the `controller/internal/workspace/ttl_board_gate.go` compile break, which #2634 fixes.

## Tests Run

- `go test -count=1 -run Mutation ./tests/ghaworkflows/` passes at this head. It failed at the placeholder head, as the review noted.
- Measuring dispatch 52231981558: all three gremlins jobs completed. Scores are in the table above.

## Next Steps

- After merge, confirm three consecutive green scheduled runs (04:00 UTC) at these thresholds.
- Extend the lane to `pkg/board` and `pkg/agent/opencode/permissiontiers.go` (audit §6).

## Files Modified

- `.github/workflows/mutation.yml`
- `.github/mutation-thresholds.json` (new)
- `hack/mutation-gate.py` (new)
- `tests/ghaworkflows/mutation_lane_test.go` (new)
- `CHANGELOG.md`
- this worklog
