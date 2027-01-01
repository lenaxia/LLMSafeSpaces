# NNNN — per-PR CI cost: path filters, one Go suite, single-arch PR builds

Story `tsk-basic-okra-rockets`. This is the owner's "too many PRs backing
up" concern (2026-12-31). One CI run on a code PR was 31 running jobs (39
check entries), and the account runs about 20 jobs at once, so CI got
through about one PR at a time. This change is stacked on #2770 (the
`Required: <workflow>` aggregators).

## Changes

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

## Effect (last 60 merged PRs, simulated on their real file lists)

CI: 30.1 → 15.8 running jobs and 137 → 78 job-minutes per PR. All PR
workflows: 38.5 → 28.1 jobs and 181 → 119 job-minutes. A docs-only PR
goes 9 → 13 jobs, because of #2770's five aggregators and the TLA
`changes` job.
