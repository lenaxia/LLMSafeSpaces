# Worklog: CI guard for never-selected integration/envtest tests, and tier-1 in CI

**Date:** 2026-12-28
**Session:** Board task `tsk-candid-cliff-stencils` (coverage audit S6, gap 5; `test-audit/01-matrix.md` §2.3).
**Status:** Complete (pending CI evidence)

## Finding

Files behind `//go:build integration` or `//go:build envtest` are invisible to the `go test ./...` lanes. The audit (`raw/orphans.py`) found 47 integration and 8 envtest tests that no workflow selected, and `make harness-behavior-tier1` was called by no workflow although `tests/harness/README.md` says it runs on every PR. On this branch's base the guard finds 42 integration/envtest tests with no lane (one more envtest, `TestEnvtestBuildCache_RenderedPodCacheOnPVC`, landed after the audit).

## Change

- `tests/ghaworkflows/integration_selection_test.go`: a Go port of `raw/orphans.py`, run by the `test` jobs.
  - Reads every workflow with yaml.v3; skips jobs and steps with `if: false`; follows `make <target>` through the Makefile, including prerequisites.
  - Evaluates each test file's build constraint against the invocation's `-tags` (go/build/constraint), so `!integration` files do not count and a `-tags envtest` step does not select an integration file.
  - Splits `-run` per level like `go test`, so `TestBoardSuite/(A|B)` selects only suite methods A and B of the suite that `TestBoardSuite` runs.
  - `unselectedAllowlist`: tests that cannot run in CI, each with a reason (AWS driver, two child-process entry points, the pi real-binary pin: #2667). A stale entry fails.
  - `pendingSelection`: tests whose selector is in an open PR (#2638 keyrewrap, #2663 envtest, #2666 real-binary legs). A stale entry only logs, so the PRs can merge in any order.
  - `TestIntegrationSelection_FixtureOrphanIsReported`: a fixture repo under `testdata/integration_selection` with an orphan integration test, a suite method outside `-run`, an envtest only selected by an `if: false` job, and a wrong-tag-set file. The guard must report exactly those four.
- `ci.yml` job `harness-behavior-tier1`: `make harness-behavior-tier1 GOTEST="go test -v"` with a postgres service, so the questioncallback leg runs instead of skipping.
- `secrets-integration.yml`: `TestIntegrationBoardManagerMoveStageBulk|TestIntegrationBoardCreateProjectCreatorModelRestArm` added to the manager-semantics step; new verbose step for `./api/migrations/` (populated up/down pins for 000052/55/58).
- `envtest.yml`: new step for `TestEnvtestAgentdSidecar|TestEnvtestUS4B|TestEnvtestBuildCache`.
