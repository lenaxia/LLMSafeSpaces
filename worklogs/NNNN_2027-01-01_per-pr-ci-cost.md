# NNNN — per-PR CI cost: path filters, one Go suite, single-arch PR builds

**Date:** 2027-01-01
**Session:** Branch `ci/path-filtered-ci` (PR #2784)
**Status:** Complete (awaiting CI)

## Objective

Story `tsk-basic-okra-rockets`. This is the owner's "too many PRs backing
up" concern (2026-12-31). One CI run on a code PR was 31 running jobs (39
check entries), and the account runs about 20 jobs at once, so CI got
through about one PR at a time. This change is stacked on #2770 (the
`Required: <workflow>` aggregators).

## Work Completed

- **`docs/ci/workflow-costs.md`** inventories every workflow that
  triggers on `pull_request`: jobs, median durations, hit rates, the real
  inputs, and the before/after per-PR job count and job-minutes.
- **`.github/ci-filters.txt` and `hack/ci-filters.sh`** hold the path
  filters (gitignore-style, last match wins) for CI, Security scan,
  E2E (PR) and TLA. `hack/ci-filters.sh` replaces
  `hack/ci-paths-changed.sh`. Only `pull_request` events are filtered;
  push, `merge_group`, schedule and dispatch get `--all` and run the full
  set. Secrets Integration keeps its own gate script and now runs
  unfiltered on merge groups.
- **Docs fast lane.** `code` excludes docs, design, worklogs, reports and
  top-level `*.md`, but re-includes the docs Go tests read, including
  `spec/tla/README.md`. **Tests-only fast lane:** `images` and `sdk`
  exclude `*_test.go` and testdata, and the kind lanes (Posture Gate,
  pi e2e, Workspace lifecycle) exclude them at workflow level.
- **One Go suite per PR.** `test` (the `-short` coverage suite) runs off
  PRs only. On a PR, `test-full` runs with `-race -coverprofile
  -coverpkg=./...`, enforces the 50% floor and uploads `coverage-profile`.
  `coverage-delta` reads it, and its base run drops `-short` to match.
  OpenAPI validation moved from `test` into Lint.
- **Single-arch PR builds.** The build matrices come from
  `changes.build_matrix`: linux/amd64 on a PR, plus arm64 when the
  `arm64` filter hits. Both platforms build everywhere else.
- **Downstream jobs.** Filtered jobs that need a conditional job use
  `!cancelled() && !failure()`, so a PR-skipped suite can't silently
  skip the builds behind it.
- **`tests/ghaworkflows/ci_filters_test.go`** simulates GitHub's job
  scheduler. It runs each workflow's own detect step against a `git`
  shim, evaluates every `if:` with a small expression evaluator, and
  expands the build matrices. The pins:
  - every required check reports on every PR shape;
  - the CI job set per PR shape;
  - one Go suite on PRs, both off PRs;
  - single-arch PR builds;
  - merge_group and push run the full set;
  - no inherited skips;
  - the doc's filter list and gated-jobs table equal the workflows.

## Key Decisions

- **Job-level gates, not workflow-level `paths`,** on every required
  workflow, so each `Required: <workflow>` aggregator reports on every PR.
- **Coverage on PRs comes from the race suite** (`-race -coverprofile`),
  so `Coverage delta` keeps working on PRs without a second Go suite.
- **The TLA lane's per-PR path filter moved into `.github/ci-filters.txt`**
  (`tla spec/tla/**`). `spec/tla/lane_script_test.go`'s
  `TestLane_EntryPointsAgree` pinned the old workflow-level
  `'spec/tla/**'` string; it now pins the `tla` gate in the workflow and
  the filter line in `ci-filters.txt`.

## Effect (last 60 merged PRs, simulated on their real file lists)

CI: 30.1 → 15.8 running jobs and 137 → 78 job-minutes per PR (no
runner-selector job on either side since #2787). All PR
workflows: 38.5 → 28.1 jobs and 181 → 119 job-minutes. A docs-only PR
goes 9 → 13 jobs, because of #2770's five aggregators and the TLA
`changes` job.

## Cluster-side guarantees (rebase onto main, 2027-01-02)

- The race suite runs on every push to main and nightly: ci.yml gains a
  daily `schedule` (its own concurrency group; the run sets `images` and
  `frontend` to false, so it never builds or publishes). `track-red`
  files / updates / closes the `ci-race-red` issue after every main push
  and nightly run (hack/nightly-red-tracker.sh). Pinned by
  `tests/ghaworkflows/race_suite_main_test.go`.
- Required checks report on every PR: beyond the hand-picked shapes, a
  PR per positive filter pattern (and per Go / CI input class) must run
  every aggregator with its needs resolved to success or skipped, and
  each aggregator runs on a hosted literal label with a literal name.
- The Go suite cannot be filtered off a Go change: `code` re-includes
  `**/*.go`, `**/go.mod`, `**/go.sum` last (a Go file under `docs/` used
  to skip it). `TestCIFilters_GoSuiteRunsForGoAndCIInputs` feeds `**/*.go`,
  go.mod/go.sum, `.github/workflows/**`, `.github/ci-filters.txt`,
  `hack/**` and `scripts/**` through hack/ci-filters.sh and the scheduler
  simulation.

## Tests Run

- `go test ./tests/ghaworkflows/ ./spec/tla/ ./scripts/ ./local/`
  green after merging main (#2788).
- CI on PR #2784 (the `Test (full suite, race detector)` leg caught the
  stale TLA pin above; fixed in this change).

## Files Modified

- `.github/ci-filters.txt`, `hack/ci-filters.sh`, `hack/ci-required-gate.sh`
- `.github/workflows/`: `ci.yml`, `e2e-pr.yml`, `pi-e2e.yml`,
  `posture-gate.yml`, `secrets-integration.yml`, `security-scan.yml`,
  `tla-model-checking.yml`, `workspace-lifecycle-integration.yml`
- `docs/ci/workflow-costs.md`, `docs/ci/required-checks.md`,
  `docs/ci/merge-queue-ruleset.json`
- `tests/ghaworkflows/ci_filters_test.go`, `required_checks_test.go`,
  `self_hosted_runners_test.go`, `race_suite_main_test.go`; `local/posture_gate_workflow_test.go`;
  `scripts/pin_bump_gate_test.go`; `spec/tla/lane_script_test.go`
