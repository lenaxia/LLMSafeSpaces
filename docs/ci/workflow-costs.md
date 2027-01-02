# PR workflow costs

Written for the PR backlog of 2026-12-31 (story `tsk-basic-okra-rockets`).
In one day, 46 PRs were opened and 24 merged. About 72 approved PRs were
waiting, and about 39 workflow runs were queued. One CI run on a code PR
was **31 running jobs** (39 check entries, counting the 8 manifest merges
that are skipped on PRs). The account runs about 20 jobs at once, so CI
got through roughly one PR at a time.

This page lists every workflow that triggers on `pull_request`: its jobs,
their typical duration, and the inputs each one really depends on. It
also lists the path filters that now keep a job from running when its
inputs didn't change. [required-checks.md](required-checks.md) covers the
`Required: <workflow>` aggregators that keep a check reporting on every
PR.

**Method.** Durations are the median of the last 5–6 successful
`pull_request` runs of each workflow (2026-12-31 to 2027-01-01, from
`gh api .../actions/runs/<id>/jobs`). They are wall-clock minutes per job,
and a job-minute is one runner busy for one minute. "Hit rate" is the
share of the 161 CI runs in the same 24 h that also started the workflow.

## How the filters work

- **`.github/ci-filters.txt`** holds every filter as `<filter> <pattern>`
  lines. For each changed file, the last pattern that matches decides the
  result, and `!` excludes (gitignore style). A filter is true when any
  changed file matches it.
- **`hack/ci-filters.sh`** evaluates the filters. Each gated workflow's
  detect step pipes `git diff --name-only origin/main...HEAD` into it and
  writes the results as job outputs. A gated job runs unless its filter
  is an explicit `false`.
- **Only `pull_request` events are filtered.** Push to main,
  `merge_group`, schedule and dispatch runs get every filter set to true
  (`--all`) and run the full set. Main is the safety net for a filter
  that misses an input. One exception: CI's nightly schedule run sets
  `images` and `frontend` to false, so it runs the Go suites but never
  builds or publishes an image.
- **Go changes always run the Go suite.** `code` re-includes
  `**/*.go`, `**/go.mod` and `**/go.sum` last, so a Go or module file
  anywhere (even under `docs/`) runs `test-full`, as does any change to
  `.github/workflows/**`, `.github/ci-filters.txt`, `hack/**` or
  `scripts/**`. `TestCIFilters_GoSuiteRunsForGoAndCIInputs` feeds each
  class through `hack/ci-filters.sh` and the job scheduler simulation.
- **It fails safe.** An empty diff runs everything. A diff that can't be
  computed fails the detect job, which is visible and can be re-run;
  it never skips silently.
- **Required checks still report on every PR.** The filters sit at job
  level, never on the workflow's `on:` block. A filtered-out job reports
  `skipped`, and the workflow's `Required: <workflow>` aggregator
  (`if: always()`) counts skipped as passing.
- **Jobs downstream of a filtered job.** GitHub skips a job whose need
  was skipped, unless the job's `if:` has a status function. So a job
  with its own filter that needs a conditional job is written as
  `${{ !cancelled() && !failure() && <filter> }}`. An image build behind
  the PR-skipped coverage suite would otherwise never run, and the
  aggregator would count that skip as a pass.
- **Workflow-level `paths` filters** remain only on workflows outside the
  required set: the kind lanes (including the workspace egress sandbox
  e2e), Envtest, Migration safety, Mutation, and the spike.

### The filters

This list must equal the non-comment lines of `.github/ci-filters.txt`,
in the same order (`tests/ghaworkflows/ci_filters_test.go`). The reason
for each group is a comment in that file.

<!-- ci-filters:begin -->
```text
code **
code !docs/**
code !design/**
code !worklogs/**
code !reports/**
code !*.md
code docs/ci/**
code docs/automation/**
code docs/api/mcp.md
code docs/harness-behavior-*
code CHANGELOG.md
code **/*.go
code **/go.mod
code **/go.sum
images api/**
images cmd/**
images controller/**
images pkg/**
images mocks/**
images runtimes/**
images go.mod
images go.sum
images **/Dockerfile*
images **/.dockerignore
images !**/*_test.go
images !**/testdata/**
images .github/workflows/ci.yml
images .github/ci-filters.txt
images hack/ci-filters.sh
arm64 **/Dockerfile*
arm64 **/.dockerignore
arm64 runtimes/**
arm64 **/*_arm64.go
arm64 **/*_arm64.s
arm64 go.mod
arm64 go.sum
arm64 .github/ci-filters.txt
arm64 hack/ci-filters.sh
frontend frontend/**
frontend .github/workflows/ci.yml
frontend .github/workflows/e2e-pr.yml
frontend .github/ci-filters.txt
frontend hack/ci-filters.sh
abi abi/**
abi pkg/abi/**
abi pkg/session/**
abi cmd/sessiongen/**
abi frontend/src/abi/**
abi frontend/package.json
abi frontend/package-lock.json
abi buf.yaml
abi buf.gen.yaml
abi Makefile
abi go.mod
abi go.sum
abi .github/workflows/ci.yml
abi .github/ci-filters.txt
abi hack/ci-filters.sh
sdk sdks/**
sdk api/**
sdk pkg/**
sdk cmd/mcp/**
sdk go.mod
sdk go.sum
sdk !**/*_test.go
sdk !**/testdata/**
sdk sdks/**/*_test.go
sdk .github/workflows/ci.yml
sdk .github/ci-filters.txt
sdk hack/ci-filters.sh
tla spec/tla/**
tla !spec/tla/README.md
tla .github/workflows/tla-model-checking.yml
tla .github/ci-filters.txt
tla hack/ci-filters.sh
trivy **/go.mod
trivy **/go.sum
trivy **/package.json
trivy **/package-lock.json
trivy **/requirements*.txt
trivy **/pyproject.toml
trivy **/pom.xml
trivy **/Dockerfile*
trivy helm/**
trivy deploy/**
trivy values-cluster.yaml
trivy .trivyignore
trivy .github/workflows/security-scan.yml
trivy .github/ci-filters.txt
trivy hack/ci-filters.sh
gosrc **/*.go
gosrc **/go.mod
gosrc **/go.sum
gosrc .github/workflows/security-scan.yml
gosrc .github/ci-filters.txt
gosrc hack/ci-filters.sh
```
<!-- ci-filters:end -->

### Which job reads which filter

The test checks that this table is exactly the set of job-level gates
across `.github/workflows/`. It also checks that every filter in the list
is read somewhere. `arm64` is the exception: it feeds CI's `build_matrix`
output, not an `if:`.

<!-- gated-jobs:begin -->
| Workflow | Job | Filter |
|---|---|---|
| `.github/workflows/ci.yml` | `test` | `(not a PR)` |
| `.github/workflows/ci.yml` | `test-full` | `code` |
| `.github/workflows/ci.yml` | `test-root-seams` | `code` |
| `.github/workflows/ci.yml` | `board-generation-suite` | `code` |
| `.github/workflows/ci.yml` | `frontend-test` | `frontend` |
| `.github/workflows/ci.yml` | `abi-schema` | `abi` |
| `.github/workflows/ci.yml` | `origin-plugin-pin` | `code` |
| `.github/workflows/ci.yml` | `sdk-contract` | `sdk` |
| `.github/workflows/ci.yml` | `prepare` | `code` |
| `.github/workflows/ci.yml` | `build-api` | `images` |
| `.github/workflows/ci.yml` | `build-controller` | `images` |
| `.github/workflows/ci.yml` | `build-relay-router` | `images` |
| `.github/workflows/ci.yml` | `build-relay-proxy` | `images` |
| `.github/workflows/ci.yml` | `build-runtime` | `images` |
| `.github/workflows/ci.yml` | `build-agentd` | `images` |
| `.github/workflows/ci.yml` | `build-opencode` | `images` |
| `.github/workflows/ci.yml` | `build-pi` | `images` |
| `.github/workflows/ci.yml` | `build-frontend` | `frontend` |
| `.github/workflows/e2e-pr.yml` | `e2e-frontend` | `frontend` |
| `.github/workflows/secrets-integration.yml` | `pkg-secrets-integration` | `secrets-integration-paths.sh` |
| `.github/workflows/security-scan.yml` | `govulncheck` | `gosrc` |
| `.github/workflows/security-scan.yml` | `trivy` | `trivy` |
| `.github/workflows/tla-model-checking.yml` | `tlc` | `tla` |
<!-- gated-jobs:end -->

Jobs that run downstream of a gate and inherit it: `coverage-delta`
(needs `test-full`), `sdk-canary` (needs `sdk-contract`), and the
`merge-*` manifest jobs (main only).

## Inventory

### CI (`ci.yml`), required check `Required: CI`

| Job | Median | Before: on a PR | After: on a PR | Real inputs |
|---|---|---|---|---|
| Select runner (`runner`, from #2786) | 0.2m | always | always | the actor and `vars.CI_RUNNER` |
| Detect changed inputs (`changes`) | 0.2m | always | always | the diff |
| Lint | 6.0m | always | always | the whole tree: repolint (worklog and migration numbering, ledgers), gofmt/goimports, golangci-lint, helm render, OpenAPI validation (moved here from `test`) |
| Test (-short, with coverage) (`test`) | 22.6m | non-docs | **never** (main, merge groups, dispatch) | all Go code, the docs Go tests read |
| Coverage delta (vs merge-base) | 15.0m | non-docs | `code`, fed by `test-full` | the coverage profile and the merge-base tree |
| Test (full suite, race detector) (`test-full`) | 22.1m (about 24m with coverage, estimated) | non-docs | `code`; emits the coverage profile | all Go code, the docs Go tests read, frontend files read by parity tests |
| Test (root-only kernel seams) (`test-root-seams`) | ~2m (estimated; one `go test -run` under sudo, split out of `test-full` by #2846) | — (new) | `code`; always GitHub-hosted | `pkg/agent/pi` |
| Board suite (PG) | 4.1m | non-docs | `code` | pkg/board plus everything it imports |
| Frontend (unit + typecheck + e2e) | 10.5m | non-docs | `frontend` | `frontend/**` |
| Harness ABI schema | 5.6m | non-docs | `abi` | the .proto schema, codegen tools, Go and TS stubs |
| Origin plugin freeze pin | 5.9m | non-docs | `code` | agentd, pkg/agent/opencode, runtimes/opencode, the frontend 2480 spec, the pinned binaries |
| Pin-bump gate | 0.2m | always | always | the opencode/pi pins (on a PR it reads `test-full`'s result) |
| SDK Contract Tests | 1.7m | non-docs | `sdk` | `sdks/**`, the OpenAPI spec (`sdks/openapi.yaml`) |
| SDK Integration (live API canaries), advisory | 8.2m | non-docs | after `sdk-contract` | the API server (`api/**`, `pkg/**`), `sdks/**`, `cmd/mcp` |
| Prepare build metadata | 0.1m | non-docs | `code` | none |
| Build ×8 Go images, amd64 | 21.6m total | non-docs | `images` | `api/ cmd/ controller/ pkg/ mocks/ runtimes/`, go.mod/go.sum, Dockerfiles (no tests, no testdata) |
| Build ×8 Go images, arm64 | 14.1m total | non-docs | `images` **and** `arm64` | the same, plus arch-specific inputs: Dockerfiles, `runtimes/**`, `*_arm64.go` |
| Build Frontend, amd64 / arm64 | 1.9m / 1.8m | non-docs | `frontend` (arm64 only with `arm64`) | `frontend/**` |
| Merge ×8 manifests | — | skipped | skipped (main only) | the pushed digests |
| `Required: CI` | 0.2m | — (from #2770) | always | the results of the jobs it needs |

### The other required workflows

| Workflow / job | Median | Before: on a PR | After: on a PR | Real inputs |
|---|---|---|---|---|
| Security scan / Gitleaks (secrets) | 0.3m | always | always; it also computes the filters | the working tree |
| Security scan / govulncheck | 0.7m | always | `gosrc` | Go code, go.mod/go.sum |
| Security scan / Trivy (fs + config) | 0.3m | always | `trivy` | dependency manifests, Dockerfiles, helm/deploy manifests |
| Security scan / Gitleaks (full history) | — | never | never | git history (push, schedule, dispatch) |
| Secrets Integration / changes + suite | 0.2m + 11.7m | suite on `secrets-integration-paths.sh` | unchanged; merge groups now run it unfiltered | the packages whose `-tags=integration` suites it runs, plus PG-store handlers by import (the script's own pins) |
| E2E (PR) / changes + Frontend E2E | 0.2m + 1.8m | `frontend/**` | `frontend` | `frontend/**` |
| TLA model checking / changes + TLC | 0.2m + 11.4m | `spec/tla/**` (workflow-level paths) | `tla` (README excluded) | `spec/tla/**` |
| each `Required: <workflow>` | 0.2m | — (from #2770) | always | the needed jobs' results |

Secrets Integration isn't narrowed to `pkg/secrets/**`. Its gate script
already lists the packages whose integration suites the lane runs, and it
is pinned by `secrets_integration_paths_test.go`. It ran on 3 of the last
5 PRs because those PRs touched those packages.

### Not required: workflow-level `paths` filters

| Workflow | Median | Hit rate (24 h) | Real inputs | Change |
|---|---|---|---|---|
| PR Review (AI review) | 9.0m | every PR | the PR | none: its verdict is the approval |
| Posture Gate (kind) | 22.3m | 70% | `helm/**`, `controller/**`, `api/**` (owner ruling 3) | exclude `**/*_test.go`, `**/testdata/**`, `**/*.md` |
| pi e2e (kind, sidecar) | 19.3m | 45% | pi runtime and delivery paths | exclude `**/*_test.go`, `**/testdata/**` |
| Workspace lifecycle (kind, CRD-skew) | 13.1m | 34% | controller workspace/controller, CRDs, helm | exclude `**/*_test.go`, `**/*.md` (its script applies a testdata CRD, so testdata stays in) |
| Workspace egress sandbox (kind + Cilium) | — (new, #2834) | — | the workspace sandbox helm templates and its script | none: every input is a chart template or the script |
| Envtest | 6.5m | 25% | CRDs, webhooks, controller | none: it runs Go tests, so test files are inputs |
| Migration safety | 4 × 0.5m | 10% | `api/migrations/**` | none |
| Mutation (threshold ratchet) | 0.2m | rare | the thresholds file | none |
| Flake nightly, /shared spike | — | rare | their own scripts | none |

## The PR event's shape

- **One Go suite.** On a PR, the race suite (`test-full`) is the only Go
  suite. It runs `-race -coverprofile -covermode=atomic -coverpkg=./...`,
  enforces the 50% floor, and uploads `coverage-profile`. `Coverage
  delta` reads that profile, and its merge-base run drops `-short` to
  match. The `-short` coverage suite (`test`) runs on pushes to main,
  merge groups and dispatches.
- **The race suite on main.** `test-full` runs on every push to main and
  on CI's nightly schedule (05:23 UTC). The scheduled run sets the
  `images` and `frontend` filters to false, so it builds and publishes
  nothing, and it has its own concurrency group so it never replaces a
  pending push run. After either run, `track-red` feeds
  `hack/nightly-red-tracker.sh`: a red race suite (or a failed `changes`
  job, which would skip it) opens or comments on the `ci-race-red`
  issue, and the next green closes it. Pinned by
  `tests/ghaworkflows/race_suite_main_test.go`.
- **Single-arch builds.** On a PR, `changes` emits
  `build_matrix=[linux/amd64]`. It adds linux/arm64 only when the `arm64`
  filter hits (Dockerfiles, `runtimes/**`, arch-specific Go, go.mod).
  Main, merge groups and dispatches build both platforms, and the
  manifest merges run on main only. No PR job consumes an arm64 image.
- **Docs fast lane.** A PR that touches only `docs/**`, `design/**`,
  `worklogs/**`, `reports/**` or top-level `*.md` runs Lint, the
  pin-bump gate, gitleaks and the aggregators. Docs that a Go test
  reads are re-included in `code`: `docs/ci/**`, `docs/automation/**`,
  `docs/api/mcp.md`, `docs/harness-behavior-*`, `CHANGELOG.md`, and
  `spec/tla/README.md` (the providertest trace table). Editing one still
  runs the test that pins it.
- **Tests-only fast lane.** A PR that touches only `*_test.go` and
  `testdata/` runs the Go suites. It skips every image build, the SDK
  lanes, Trivy, Posture Gate and pi e2e.

## Per-PR cost, before and after

"Before" is main on 2026-12-31. "After" is this change on top of #2770,
and it includes #2770's five `Required:` aggregators (about 0.2m each)
and the TLA `changes` job. Counts are jobs that get a runner. Minutes are
job-minutes from the medians above, with `test-full` estimated at 24m
once it carries coverage. Neither side counts a runner-selector job:
#2787 removed #2786's `runner` job, and heavy jobs now pick their runner
inline in `runs-on`.

| PR shape | CI jobs | CI job-min | All PR workflows: jobs | All: job-min |
|---|---|---|---|---|
| Docs only | 3 → 4 | 6.4 → 6.6 | 9 → 13 | 17.1 → 17.3 |
| Go tests only | 31 → 9 | 141.6 → 55.7 | 38 → 20 | 164.0 → 78.8 |
| Frontend only | 31 → 11 | 141.6 → 68.1 | 38 → 21 | 154.1 → 80.6 |
| Go code (api + pkg) | 31 → 19 | 141.6 → 87.2 | 39 → 31 | 186.3 → 132.6 |
| Go code (controller) | 31 → 17 | 141.6 → 77.3 | 40 → 30 | 194.2 → 130.6 |
| Dockerfile / runtime | 31 → 25 | 141.6 → 91.4 | 38 → 36 | 171.6 → 121.7 |
| TLA spec only | 31 → 9 | 141.6 → 55.7 | 38 → 19 | 163.7 → 77.8 |
| **Mean of the last 60 merged PRs** | **30.1 → 15.8** | **137.1 → 77.8** | **38.5 → 28.1** | **181.0 → 119.1** |

For the last 60 merged PRs, the same simulation on their real file lists
cuts CI's running jobs per PR by about half (30.1 → 15.8) and total PR
job-minutes by a third (181 → 119). At about 20 concurrent jobs, CI fits
roughly one PR at a time today and about two after.

The docs-only row goes up because of #2770's aggregators (+5) and the
TLA `changes` job (+1). This change removes two jobs from that row
(govulncheck and Trivy).

## Follow-ups (not in this change)

- **E2E (PR)'s `e2e-frontend` duplicates CI's `frontend-test`.** Both run
  vitest, tsc and the mocked Playwright suite. Dropping one saves about
  10 job-minutes on every frontend PR. It is in the required set, so
  removing it needs a `required-checks.md` edit.
- **Posture Gate is the largest remaining cost** (22m on 70% of PRs).
  Narrowing `api/**` needs the owner to revisit ruling 3.
- **Coverage delta** (15m, advisory) re-runs the whole suite at the
  merge-base. Caching the base profile per main commit would remove
  that run.
