# Worklog: CI canaries verify the kind binary's sha256

**Date:** 2027-01-01
**Session:** tsk-outland-outpost-recants, a follow-up to #2827 (the GuardDuty risk registry's `new-binaries` known gap)
**Status:** In Progress (the registry text edit waits for #2827 to merge)

---

## Objective

Two canaries download the kind binary and run it without checking it:
ci.yml `sdk-canary` and `ci-runner-canary.yml`. Make both use a pinned
version and a verified sha256. Once that's done, remove the known-gap text
from the registry. Leave `runs-on`, routing, `CI_RUNNER`, the trust rules
and `ci-runner-image.yml` untouched.

## What changed

- Both canary steps now set `KIND_VERSION`/`KIND_SHA256` in the step env.
  The values are the runner image's pin from
  `.github/ci-runner-image/Dockerfile` (v0.33.0), the only place in the repo
  that pins a kind version together with its checksum. Each step downloads
  from the GitHub release with `curl -f` and runs `sha256sum --check` before
  `chmod +x`.
- `tests/ghaworkflows/kind_pin_test.go` checks every workflow that downloads
  `kind-linux-amd64`:
  - it must use the Dockerfile's version and sha;
  - it must check the checksum before the binary is made executable, moved
    or run (the ordering check came from review round 1);
  - it must not download from `kind.sigs.k8s.io/dl/`.
  The heavy kind legs (ten after main added `workspace-egress-sandbox-e2e.yml`) are listed in a shrink-only allowlist.

## Assumptions and findings

- The task said the canaries were unpinned. They were pinned to v0.32.0 but
  had no checksum.
- No workflow kind install verified a checksum, so there was no existing
  pattern to copy. The Dockerfile's `fetch` helper is the model.
- The registry (`docs/security/guardduty-risk-registry.{md,tsv}`) exists
  only on #2827's branch. The gap isn't a separate tsv row. It is written in
  the `new-binaries` mitigation cell of the .md and in the reason text of the
  `kind ci.yml` row in the .tsv. Both get edited after #2827 merges.
- I didn't move the heavy legs from v0.32.0 to v0.33.0. That would change
  the kind version under every e2e/posture/nightly leg, and most of those
  legs don't run in PR CI, so the change can't be verified here.

## Validation

- `go test ./tests/ghaworkflows/` passes.
- Restoring main's `ci-runner-canary.yml` makes
  `TestKindPin_DownloadsUseRunnerImagePin` fail.
- The checker's negative cases cover: the old shape, no check, version
  drift, sha drift, a literal URL, an extra unpinned download, a check
  after the run, a check after chmod, and a second download with no check.
- I ran the step's commands locally. The v0.33.0 download passes
  `sha256sum --check`, and a file I modified fails it.
- `hack/ci-trusted-actor.sh check` passes.
- Unrelated CI flakes seen on this PR: #2831 (the outbox `SetOnDelivered`
  race) and `forbidden-403.spec.ts:161`.
