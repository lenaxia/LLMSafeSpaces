# NNNN — CI: drop the runner-selector job; runs-on decides inline

Task `tsk-early-javelin-refrains` (thread 149). #2786 put runner selection in
a reusable `ci-runner.yml` job that every heavy job `needs:`. That job ran
GitHub-hosted once per workflow, about six per PR against the account's cap
of about 20 concurrent hosted jobs. Every heavy job queued behind it in the
hosted backlog.

## What changed

- `.github/workflows/ci-runner.yml` deleted. 16 workflows lost their `runner`
  job and their `needs: runner`.
- 14 heavy jobs: `runs-on: ${{ (<trusted>) && vars.CI_RUNNER || 'ubuntu-24.04' }}`.
  4 pinned self-hosted jobs (canary, dind smoke, shared-folder-spike, US-70
  pool): `if: ${{ <trusted> }}`.
- `hack/ci-trusted-actor.sh` still holds the one allowlist. It now renders the
  expression (`runs-on` / `if` / `predicate`), and `sync` / `check` keep the
  workflow copies identical to the render.
- The trust rules are the same as #2786's, event by event. There are two
  edge differences, both documented: login comparison is case-insensitive,
  which matches GitHub's own login semantics; and a malformed `CI_RUNNER` is
  used verbatim instead of falling back (it strands trusted jobs but can't
  widen trust).

## Verification

- `go test ./tests/ghaworkflows/ ./local/ ./scripts/ ./pkg/repolint/
  ./pkg/runwatchdog/ ./spec/tla/ ./tests/...` passes.
- actionlint v1.7.7 on the changed workflows reports only the pre-existing
  custom-label notices.
- The truth table runs on the exact workflow text through `gha_expr_test.go`.
  Eight clause mutations each turn at least one row red.

## Follow-ups (orchestrator)

- The ops-prod copy of `ci-runner-canary.yml` needs the same inline `if:`.
