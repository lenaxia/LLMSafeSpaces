# Worklog: Coverage policy — combined profile, error-branch metric, critical-package floors

**Date:** 2026-12-27
**Session:** Coverage audit story S7 (task tsk-mossy-diagram-reprints; test-audit 01-matrix.md §6, gap 6)
**Status:** In Progress

---

## Objective

Make CI coverage measure what the tests actually exercise, then gate on it:

1. Emit `-coverprofile` from the PG integration, envtest and real-binary lanes and merge those profiles with the `-short` profile.
2. Adopt the audit's `errpaths.py` error-branch metric as a CI step.
3. Raise the total floor from 50% to 68% and add a ratchet.
4. Add per-package statement and error-branch floors for the §6.3 critical packages.
5. Make `coverage-delta` blocking for touched critical packages (more than a 1 pt drop fails).

---

## Work Completed

### pkg/covgate + cmd/covgate

- `profile.go` merges any number of text cover profiles as a union: a block is covered when any lane covered it. It also records which lanes covered each block (a bitmask), so the summary can show the `-short`-only number next to the combined one. Duplicate blocks are the norm under `-coverpkg=./...`, where every test binary reports every block.
- `report.go` ports `errpaths.py`:
  - The `ERR` regex is copied verbatim.
  - The block text is the full source lines `start..end`.
  - `.pb.go` files and mocks are excluded.
  - It tallies per file, per package and in total.
- `policy.go` defines `.github/coverage-policy.yaml`: the total floor, `ratchetSlack`, `deltaMaxDrop`, and the groups (package dirs or file globs, each with an enforced floor and the audit's target). Unknown keys are rejected (strict parse).
- `gate.go` implements:
  - `CheckFloors`: compares at one decimal, as printed. A group that matches no statements is a violation, so a renamed package fails loudly instead of silently gating nothing.
  - `ComputeDelta`: compares touched groups only. A drop of exactly `deltaMaxDrop` passes; more than that fails. When the base summary comes from an older ancestor and an intervening commit touched the same group, the group is marked inconclusive and does not block.
  - `Ratchet`: normal mode sets `max(floor, floor1(measured − slack))`. The `initial` mode sets `min(target, measured − slack)`, the §6.3 first-run rule.
- `lanes.go` lifts every `go test` command out of a workflow job, and `CoverageCommand` rewrites each one: it drops `-race` and adds `-covermode=atomic -coverpkg=./... -coverprofile=…`. Step shapes it cannot reproduce faithfully are refused: `if:`, step `env:`, `working-directory:`, compound shell commands, and commands that already set coverage flags.
- `render.go` renders the step-summary markdown and the PR comment.

### Workflows

- `ci.yml`:
  - New `coverage-pg` and `coverage-envtest` jobs. They re-run exactly the `go test` commands of `secrets-integration.yml` (`pkg-secrets-integration`) and `envtest.yml` (`envtest`) with coverage, via `hack/coverage-lane.sh`. They are not path-gated, so every PR gets a complete profile. Test failures here are warnings, because the original lanes own pass/fail.
  - `board-generation-suite` and `origin-plugin-pin` now write a profile from every `go test` step into `$COVDIR` and upload it with `if: always()`.
  - New `coverage-gate` job. It runs under `!cancelled()`, merges the five lanes, prints combined per-package statement and error-branch coverage to the step summary, uploads `coverage-summary` (kept 90 days) and `coverage-combined` (kept 14 days), and runs `covgate gate`.
  - `coverage-delta` was rewritten. It no longer re-runs the base suite. `hack/coverage-base.sh` finds the base commit's `coverage-summary` artifact. The job comments on the PR and then fails when `covgate delta` reports a blocking drop.
  - The `test` job's hard-coded 50% step was removed.
- `coverage-ratchet.yml`: a monthly (and dispatchable) bot PR that applies `covgate ratchet` to the newest main summary.
- `Makefile`:
  - New `covgate-build` target.
  - `cover-floor` now checks the `-short` total against the policy's total floor. The `-short` total is a lower bound of the combined total.

---

### First combined measurement and the initial floors (PR #2595, CI run 52161515070)

- All five lanes contributed. Profile counts: `short` 1, `pg` 21, `envtest` 8, `board-suite` 5, `real-binary` 7. None of the 29 re-run commands failed. The PG coverage lane took about 5 min.
- Total: **79.3%** combined against **71.7%** for `-short` alone. Error branches: **38.6%** combined against 35.6% (of 7,123 blocks).
- `pkg/board`: **81.5%** stmt / **20.0%** error-branch combined. On `-short` alone it is 18.4% / 4.4%.
- Other gains from the integration lanes:

  | package | `-short` | combined |
  |---|---:|---:|
  | `pkg/secrets` | 56.8% | 69.6% |
  | `cmd/rotate-kek` | 31.2% | 69.7% |
  | `cmd/migrate-kek` | 29.4% | 51.4% |
  | `api/internal/services/passkey` | 62.1% | 77.3% |
  | `pkg/agent/opencode` | 82.1% | 85.0% |

- The initial group floors come from `covgate ratchet --initial` over that run's summary: `min(audit target, measured − 2)`.
- `total.stmt` was put back to **68**, the story's number. `--initial` would have raised it to 77.2, and the first monthly ratchet will do that anyway.

### Review round 0 (two findings)

- **Unreadable delta base.** `covgate delta` now treats a base summary that fails to load the same way as a missing one. That covers a future `SummaryVersion` bump and corrupt JSON: the delta is reported but not enforced, and the comment gives the reason. Before this change it exited 2, which would have turned every PR's delta job red for the artifact's 90-day retention.
- **CLI exit codes.** `cmd/covgate/main_test.go` builds and runs the binary. It pins:
  - `report --require` failing when a required lane has no profile (an optional absent lane is fine);
  - `gate` exiting 1 below a floor and 0 at the floor, and `--total-only`;
  - `delta` exiting 1 on a touched drop, 0 on an untouched drop or no base, and 0 on an unreadable base.

  `TestDelta_DegradedOnUnreadableBase` was confirmed to fail against the previous `main.go`.

### The docs-only fast path skipped the gate on large PRs

- The AC2 fixture (#2604, 841 deleted test files) did not fail the gate. Every test job and the gate were **skipped** (run 52176214342). The `changes` job had reported `docs_only=true`.
- Cause: `git diff --name-only origin/main...HEAD | grep -qvE …` under `set -o pipefail`. `grep -q` exits at the first match while `git diff` is still writing. `git diff` takes SIGPIPE (141), the pipeline fails, and the `if` falls through to `docs_only=true`. Any PR whose diff names exceed a pipe buffer (about 40 KB here) skipped all tests, so the coverage gate could be bypassed by deleting enough tests. Reproduced locally against the fixture branch.
- Fix: capture the diff first, and let grep read all of it (no `-q`). A failed `git diff` now yields `docs_only=false`, which is what the job comment already claimed.
- `tests/ghaworkflows/docs_only_detect_test.go` runs the real step script from `ci.yml` in temp repos: a 10k-file code diff, docs-only, mixed, and missing `origin/main`. Against the old script the 10k-file and missing-base cases fail.
- Not changed: `secrets-integration.yml`'s detect step uses `printf | grep -qE`. A builtin `printf` of a captured variable finishes writing before grep exits for diffs below a pipe buffer, so #2604's PG lane did run. S10 (#2599) is editing that step.

## Key Decisions

- **The coverage lanes re-run the gating lanes' commands instead of making those lanes emit profiles in place.** Artifacts cannot be combined across workflows in a way that gates a PR: `workflow_run` checks attach to the default branch, not the PR head. Both gating workflows are also path-gated, and a skipped PG lane would make `pkg/board` read 16% again. Reading the commands from the workflow files at run time keeps the measured set identical to the gating set by construction. `TestRepoLanes_RewriteCleanly` fails in the `-short` lane if a future step takes a shape the rewrite refuses. Cost: one extra PG run (~10 min) and one extra envtest run (~6 min) per PR, both off the critical path.
- **Floors are measured on the combined `-coverpkg=./...` profile, not on own-package profiles** (deviation from §6.3, bullet 2). Own-package profiles would need a second, non-`-coverpkg` run of every lane. The `-coverpkg` inflation is bounded and stable, and the ratchet and delta work on the same basis, so a regression still shows. This deviation is recorded here and in the PR.
- **The total floor moved from the `-short` profile to the combined profile.** The 68% value is the audit's. The ratchet works on the combined total.
- **The delta base is the base commit's own CI summary, not a re-run.** If that summary does not exist yet (the main run is in flight, or the commit was `[skip ci]`), the nearest first-parent ancestor's summary is used, and any group an intervening commit touched is inconclusive. If no summary exists within 50 commits, the delta is reported but not enforced. That state is expected until main carries summaries.
- **Error-branch coverage is not part of the delta.** Small error-block counts make a 1 pt delta noisy. The error-branch floors still apply.

---

## Blockers

None.

---

## Tests Run

- `go test ./pkg/covgate/ ./tests/ghaworkflows/` passes. It covers the union merge, the error-branch heuristic, the floors (including float noise at the floor), the delta (touched/untouched, exactly 1.0 pt, inconclusive, no base), the ratchet (initial, monthly, idempotent, re-parse) and the lane rewrite. It also runs the repo's own `secrets-integration.yml`/`envtest.yml`, checks that every policy group selects real code, and executes both hack scripts against fakes. The fakes include a real git fixture with a merge ref, and the script's `--jq` filters run through real jq.
- Parity with the audit on main run 52133567071 (`17536de18`, -short profile, 662 MB):
  - `covgate report` prints a total of 72.1%, matching CI's "OK: total coverage 72.1%".
  - Error branches: 2,494 of 6,995 blocks covered (35.7%).
  - `errpaths.py` on the same profile and source gives 6,995 / 2,494 / 35.7%, and its per-package table matches all 92 packages exactly.
  - Run time is about 7 s.
- `make repolint`, `golangci-lint` (changed packages) and `actionlint` on `ci.yml` and `coverage-ratchet.yml` are all clean.

---

## Next Steps

- Demonstrate the floors with a fixture PR that deletes tests, and the blocking delta with a fixture PR stacked on this branch. Record the red runs in the PR.

---

## Files Modified

- `.github/coverage-policy.yaml` (new)
- `.github/workflows/ci.yml`
- `.github/workflows/coverage-ratchet.yml` (new)
- `.gitignore`
- `CHANGELOG.md`
- `Makefile`
- `cmd/covgate/main.go`, `cmd/covgate/main_test.go` (new)
- `docs/contributing/{testing,index,development}.md`
- `hack/coverage-lane.sh`, `hack/coverage-base.sh` (new)
- `pkg/covgate/{profile,report,policy,gate,lanes,render}.go`, `pkg/covgate/covgate_test.go` (new)
- `tests/ghaworkflows/coverage_policy_test.go` (new)
- `worklogs/NNNN_2026-12-27_coverage-policy-combined-profile.md` (new)
