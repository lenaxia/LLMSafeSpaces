# NNNN — CI: prepare the workflows for the self-hosted EKS runners

Task `tsk-quaint-noodle-mines`. Owner decision (2027-01-01): CI gets
self-hosted runners on a separate CI-only EKS cluster (scale set
`llmsafespaces-ci`); only the owner and the agentic-actor bots open PRs.

## What changed

- `hack/ci-trusted-actor.sh` and `.github/workflows/ci-runner.yml`: one place
  that decides whether a run may use the self-hosted runners. For a PR, the
  head repo must be this repo and the author, actor and re-run actor must all be
  on the allowlist. It also resolves `vars.CI_RUNNER`, falling back to
  `ubuntu-24.04`.
- 14 heavy jobs take `runs-on: ${{ needs.runner.outputs.label }}`. The four jobs
  pinned to a self-hosted label (canary, shared-folder-spike, US-70 pool, dind
  smoke) now gate on `needs.runner.outputs.trusted == 'true'`. Before this,
  `shared-folder-spike` ran on `pull_request` on `lenaxia-dind-runner` with no
  guard.
- Publishing jobs keep their GitHub-hosted labels (literal, or a matrix of
  hosted labels).
- Permissions: 12 workflows had no top-level block, so they inherited the repo
  default. 12 others granted writes at the top level. Now every top-level block
  is `contents: read`, and the writes moved to the one job that needs them. For
  release.yml, the per-job grants were worked out from each job's token use:
  sign, chart, create-release, and the scan and SBOM package reads.
- Pinning: 27 distinct third-party refs were resolved to commit SHAs with
  `# vX.Y.Z` comments. `lenaxia/ai-workflows` callers stay on semver tags,
  because `propagate.yml` rewrites `@<ref>` to the new tag on every release.
  That exemption is narrow and explicit in the test.
- Tests: `tests/ghaworkflows/self_hosted_runners_test.go`. The existing run-watchdog
  and posture-gate pins were updated for the job-level permissions and the
  `runner` job.

## Verification

- `go test ./tests/ghaworkflows/ ./local/ ./pkg/repolint/ ./pkg/runwatchdog/
  ./scripts/ ./spec/tla/ ./tests/renovateanalysis/` passes.
- I made nine hand mutations, one per property (unguarded self-hosted label,
  self-hosted label in a publishing matrix, direct `vars.CI_RUNNER`, missing
  permissions, unpinned action, an `||` guard bypass, a release job on the
  variable, a dropped `needs: runner`, a top-level write). Each one reddened
  the pins.

## Follow-ups (orchestrator)

- After merge, set the repo default workflow token permissions to read.
- Set `CI_RUNNER=llmsafespaces-ci` to switch. Delete the variable to roll back.
- The ops-prod copy of `ci-runner-canary.yml` needs the same `runner` guard,
  or the next sync will fail the pin.
