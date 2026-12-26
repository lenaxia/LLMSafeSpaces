# Worklog: Pin the Playwright CI jobs to ubuntu-24.04

**Date:** 2026-12-26
**Session:** Main CI red on every run since #2492 — the origin-plugin-pin job's #2480 D4 step cannot install Playwright chromium on the 26.04 ubuntu-latest image.
**Status:** In Progress (PR open)

---

## Objective

Return the "Origin plugin freeze pin" job (and every other job that installs Playwright) to green without a Playwright bump.

---

## Work Completed

### Root cause

The job log of run 51888200932 (PR #2528, attempt 3) and the main runs since 2026-12-24: the D4 step (`npx playwright install --with-deps chromium`, added by #2492) fails with `Playwright does not support chromium on ubuntu26.04-x64`. The `origin-plugin-pin` job runs on `ubuntu-latest`, which GitHub rolled to 26.04. `frontend-test` (ci.yml) and `release.yml`'s `frontend-test` were already pinned to `ubuntu-24.04` for exactly this break on 2026-11-09/10 (`a97242fd8`); #2492 added a new Playwright install to an unpinned job.

Scan of all workflows for enabled jobs running `playwright install`: `ci.yml:frontend-test` (pinned), `release.yml:frontend-test` (pinned), `ci.yml:origin-plugin-pin` (**unpinned**), `e2e-pr.yml:e2e-frontend` (**unpinned** — same latent break on any PR touching `frontend/`). `e2e-pr.yml`'s full-stack job is `if: false`.

### Fix

- `ci.yml:origin-plugin-pin` and `e2e-pr.yml:e2e-frontend` → `runs-on: ubuntu-24.04`, with the same "unpin together" note as the existing pins.
- `tests/ghaworkflows/playwright_runner_test.go` (NEW): parses every workflow and fails for any enabled job that installs Playwright but is not on `ubuntu-24.04`; a self-test pins the scanner (detects an unpinned job in a multi-line `run`, skips `if: false` jobs and unrelated jobs).

---

## Key Decisions

- **Pin, not bump.** Matches the established repo pattern (`a97242fd8`); a `@playwright/test` bump is a frontend dependency change with its own test surface, and all pins carry the "unpin together" note so the bump can lift them in one place.
- **Pin `e2e-frontend` too**, though it is not currently red on main: it carries the identical break for any frontend PR.

---

## Blockers

None.

---

## Tests Run

- `go test -count=1 -timeout 300s ./tests/ghaworkflows/` — ok.
- Born-red: with the two workflow edits stashed, `TestPlaywrightJobs_PinnedToSupportedRunner` FAILS naming exactly `ci.yml:origin-plugin-pin` and `e2e-pr.yml:e2e-frontend`; restored → ok.
- `make repolint` — all checks passed. golangci-lint v2.13.1 `--new-from-merge-base=origin/main ./tests/ghaworkflows/` — 0 issues. gofmt/goimports clean.

---

## Next Steps

- Confirm the PR's origin-plugin-pin job runs the D4 step green on ubuntu-24.04.
- When `@playwright/test` is bumped past 26.04 support, lift all four pins and `playwrightRunner` together.

---

## Files Modified

- `.github/workflows/ci.yml`
- `.github/workflows/e2e-pr.yml`
- `tests/ghaworkflows/playwright_runner_test.go` (new)
- `worklogs/1492_2026-12-26_playwright-runner-pin.md` (new)
