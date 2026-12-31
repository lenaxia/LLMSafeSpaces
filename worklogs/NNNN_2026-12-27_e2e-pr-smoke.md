# Worklog: Slim PR-time kind smoke (coverage audit S4)

**Date:** 2026-12-27
**Session:** tsk-scenic-whistle-mines: re-enable e2e-pr.yml or add a slim PR-time real-stack smoke
**Status:** In Progress (the smoke's payload, local/test.sh, goes green once #2521 lands)

---

## Objective

Real-stack regressions should surface on the PR, not on a nightly that
nobody watches. `e2e-pr.yml` is `disabled_manually` (last run
2026-06-04) and its full-stack job is `if: false`. `e2e-nightly.yml` was
the only real-stack lane, and it stayed red for four months.

---

## Work Completed

### `.github/workflows/e2e-pr-smoke.yml`
- Triggers on `pull_request` to main, path-gated to the stack:
  `api/ controller/ cmd/workspace-agentd/ pkg/ helm/ runtimes/
  local/test.sh local/lib/ local/kind-cluster-nightly.yaml` and itself.
  It can also be dispatched manually.
- Its setup is copied verbatim from e2e-nightly: checkout, go, kind,
  helm, local registry, kind cluster, image builds, cert-manager,
  credentials, Postgres/Redis, helm install, and rollout wait. It then
  runs e2e-nightly's "Run e2e test suite" step (`local/test.sh`), plus
  its own failure dump and teardown.
- Concurrency is per PR (`e2e-pr-smoke-<PR number>`) with
  cancel-in-progress. That group is distinct from e2e-nightly's global
  group, so a PR smoke never cancels the scheduled run. Token:
  `contents: read`.

### `tests/ghaworkflows/e2e_pr_smoke_test.go`
- `TestE2EPRSmoke_SetupIsTheNightlysSetup`: every smoke step except the
  smoke's own dump and teardown must DeepEqual the nightly step of the
  same name (uses, with, env, if, run, id) and keep the nightly's order.
  The workflow-level env must match too.
- `TestE2EPRSmoke_LaneShape`: PR trigger, required paths, a per-PR
  concurrency group distinct from the nightly's, read-only token.

---

## Key Decisions

- **A new smoke instead of re-enabling `e2e-pr.yml`.** e2e-pr's live job
  is mocked Playwright, which `ci.yml`'s Frontend job already runs. Its
  full-stack job is a docker-compose API with no controller, pods or
  agent. So it would cover none of the cross-component class the audit
  flags.
- **Copied setup with a DeepEqual pin, not a composite action.** About 30
  nightly pins (`us72_nightly_lane_hardening_test.go` and others) parse
  the nightly's step names, ids and `if:` conditions. Moving the setup
  into a composite action would break every `steps.helm-install`
  reference. The pin keeps the copy honest.
- **Payload: `local/test.sh` only.** "Slim" means the cross-component
  floor (create → Active → opencode healthy → sandbox CRUD → delete).
  The long rows (us70, relay drills, journeys J3/J4) stay nightly. The
  fast journeys J2/J5 (#2584) can join once that script lands.
- **Not required for merge**, like the lifecycle lane.

---

## Blockers

- `local/test.sh` on main still probes the 1.x `/global/health`, which
  is fixed by #2521 (approved). Until #2521 merges, the smoke's own run
  is red for that known reason.
- Drift-pin coupling: #2584 adds `--set
  webhooks.tenantQuota.maxMemoryMiPerTenant=32768` to the nightly's helm
  install. Whichever of #2584 and this PR merges second must mirror that
  line, or `TestE2EPRSmoke_SetupIsTheNightlysSetup` goes red. That
  failure is the pin working as intended.

---

## Tests Run

- `go test ./tests/ghaworkflows/`: PASS.
- Revert demonstration (local, restored afterwards): I changed the
  smoke's rollout timeout from 180s to 90s. The pin went red with
  `smoke step "Wait for rollout" drifted from e2e-nightly.yml`.
- Both YAMLs parse, and the step list was checked.

---

## Next Steps

After #2521 merges, rebase this branch and confirm the PR's own smoke
run is green. Record the run link in the PR. Mark it ready.

---

## Files Modified

- `.github/workflows/e2e-pr-smoke.yml` (new)
- `tests/ghaworkflows/e2e_pr_smoke_test.go` (new)
- `CHANGELOG.md`
- `worklogs/NNNN_2026-12-27_e2e-pr-smoke.md` (new)

---

## Addendum: review round 1

- **e2e-pr-smoke-test-98-test-integrity.** The pin now derives the
  nightly's setup prefix (every step through "Wait for rollout", in
  order) plus its "Run e2e test suite" step. It requires the smoke's
  shared steps to equal that list exactly in membership and order, and
  each step must DeepEqual its nightly counterpart.
  - Revert demonstration (scratch, restored): deleting "Install
    cert-manager" from the smoke turns it red with "smoke steps must be
    exactly the nightly's setup prefix + its test step".
- **LaneShape** now pins `cancel-in-progress: true` (demonstrated red
  when flipped to false) and the full trigger-path list.
  `local/postgres-redis.yaml`, which the lane deploys, is added to the
  trigger paths.

---

## Addendum: rebase onto #2592

#2592 merged and added the "Pin the Workspace architecture default to
the kind node arch (#2538)" step to the nightly's setup. The smoke now
mirrors that step verbatim, as the drift pin requires. The same shape
went green on probe 52153091964.
