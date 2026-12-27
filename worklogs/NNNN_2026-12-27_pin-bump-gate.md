# Worklog: pin-bump gate — harness pin bumps require the real-binary legs

**Date:** 2026-12-27
**Session:** Board task `tsk-ember-condor-greets` (coverage audit S3, AC3; `test-audit/01-matrix.md` §4 #2574 "automated pin bumps had no positive-capability gate").
**Status:** Complete (pending CI evidence and the owner's required-check ruleset entry)

## Finding

`opencode-version-bump.yml` and `pi-version-bump.yml` open their PRs with GITHUB_TOKEN. GitHub starts no `pull_request` workflow run for events made with GITHUB_TOKEN. As a result:

- #2350 (opencode 2.4.5 → 2.5.1) and #2351 (pi 1.8.0 → 1.10.0) merged with only the `review` workflow on them. No CI ran.
- The main ruleset has no required status checks (rules: deletion, non_fast_forward).

## Change

- `scripts/pin-bump-gate.sh` (tested by `scripts/pin_bump_gate_test.go` against synthetic repos):
  - When neither pin changed, it is a no-op pass.
  - An opencode bump needs `origin-plugin-pin == success` and a fixture refresh.
  - A pi bump needs `test`, `lint` and `origin-plugin-pin == success`, plus a fixture refresh.
  - A skipped, cancelled or missing result is a fail.
  - It also runs the fixture checks on `workflow_dispatch`, where the lint job's PR-only fixture steps do not run.
- `ci.yml` job `pin-bump-gate`: `if: always()`, `needs: [changes, lint, test, origin-plugin-pin]`.
- Both bump workflows: `actions: write`, then `gh workflow run ci.yml --ref "$BRANCH"` after the PR is opened or updated. The PR body names the gate.
- The legs inside `origin-plugin-pin` each grep their own `--- PASS:` line, so a skip is red there: the permission-tier positive-capability legs (S3 PR 1/3) and the IRSA leg (S3 PR 2/3).

## Owner action (not doable from a PR)

"Cannot merge" needs the check to be **required**. Add `Pin-bump gate (real-binary legs on a harness pin change)` as a required status check to the "Main Branch Protection" ruleset. This is safe for every PR, because the job always runs and passes when no pin changed.

Limits of the dispatch path:
- The dispatched run's checks attach to the head commit, which is how the PR shows them.
- A dispatch run also builds and pushes `sha-` images, because the build jobs gate on `event_name != 'pull_request'`.
