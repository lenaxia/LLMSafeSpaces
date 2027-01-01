# Worklog: changes prerequisites on the trusted runner expression

**Date:** 2027-01-01
**Session:** Remove the last hosted-queue hop in front of self-hosted heavy jobs
**Status:** Complete

---

## Objective

After #2787 removed the runner-selector job, heavy jobs on llmsafespaces-ci
still waited in the hosted queue, because their `changes` prerequisites run
on `ubuntu-latest`.

---

## Work Completed

### Measurement (runs created 02:26–03:33 PT, CI_RUNNER set)

- Heavy job created → job started: median 20 s, max 92 s, which is the scale
  set plus node launch.
- Run created → heavy job created:
  - CI: 2740 s, behind `changes` (Detect docs-only change).
  - Secrets Integration: 1209 s, behind `changes` (Detect secrets-suite
    changes).

### Change

- `ci.yml/changes` and `secrets-integration.yml/changes` take the shared
  trusted expression, rendered by `hack/ci-trusted-actor.sh sync`. Both are
  added to `heavyJobs`.
- New `TestSelfHosted_HeavyJobsNeedNoHostedJob`: every job that a
  self-hosted-eligible job needs must itself be self-hosted-eligible.
- Docs: `docs/ci/self-hosted-runners.md` (runner model row, plus a new
  section).

---

## Key Decisions

- The trust rule is unchanged: untrusted and fork runs still resolve both
  jobs to `ubuntu-24.04`. Both `changes` jobs are read-only, run a `git diff`,
  and hold no write grants, so the existing self-hosted checks apply to
  them as-is.
- Cost: one short extra runner pod per run. That's seconds on a warm node,
  against 20–46 min in the hosted queue.

---

## Blockers

None.

---

## Tests Run

- `go test ./tests/ghaworkflows/ -run 'SelfHosted|FlakeNightly|CIRunnerImage|SecretsIntegration'`:
  pass.
- Born-red check: restoring `ci.yml/changes` to `ubuntu-latest` fails the
  heavyJobs pin and the new test (3 rows, one per dependent heavy job).

---

## Next Steps

Measure run created → heavy job start after the next `CI_RUNNER` flip.
Target: under 2 min.

---

## Files Modified

- `.github/workflows/ci.yml`
- `.github/workflows/secrets-integration.yml`
- `tests/ghaworkflows/self_hosted_runners_test.go`
- `docs/ci/self-hosted-runners.md`
- `CHANGELOG.md`
