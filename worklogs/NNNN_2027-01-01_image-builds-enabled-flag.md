# Worklog: image builds — buildsEnabled and a user-safe reason

**Date:** 2027-01-01
**Session:** Task `tsk-modest-raspberry-verifies` (PR #2829): tell members when image builds are off, before they fill in the form
**Status:** In Progress (PR open, awaiting CI + review)

---

## Objective

Cluster thread 149: builds are live in prod on `codebuild-ecr`. Before
that, a member could fill in the whole image-build form and then get a
503 `image builds are not configured` with no reason; the cause was only
in the admin health view's `probe.error`, and there was no builds-enabled
flag. Expose `buildsEnabled` + a user-safe reason on the catalog, carry
the reason in the create 503, and disable Save in the UI.

---

## Work Completed

### API: the builds gate

- `ImageFactoryHealth.BuildsStatus()` (`api/internal/handlers/imagefactory_admin_health.go`):
  no provider → `no image-build provider configured`; a recorded failed
  probe → `the provider probe failed: <kind>`. The kind comes from the
  new `provider.KindOf` (the taxonomy sentinel name), or is `timed out`
  or `unclassified error`. The raw probe error stays in the admin view.
- The cache lock is split: `probeMu` serializes the networked Probe, and
  `mu` guards only the cached outcome, so member reads never block on a
  probe. An outcome older than the TTL starts one background re-probe
  (`TryLock`).
- `ImageFactoryHandler.SetHealth` / `BuildsStatus` (`imagefactory.go`):
  the catalog returns `buildsEnabled` and `buildsDisabledReason`
  (omitempty). `createConfigAtScope` (`imagefactory_create.go`) gates on
  the same check: 503 with `buildsDisabledReason`, no dispatch.
- `wireImageFactoryHealth` (`api/internal/app/imagefactory_provider.go`)
  builds the cache, records it on the selection (the boot probe feeds
  it) and hands the same instance to the member handler. app.go calls it
  and hands the result to the admin handler.

### UI

- `WorkspaceImagesTab`: a `role="alert"` notice with the reason sits
  above the form fields, and Save is disabled ("Builds unavailable").
  `buildsEnabled` absent (an older API) = enabled.

### Contract and docs

- OpenAPI: `ImageFactoryCatalog.buildsEnabled` (required) and
  `buildsDisabledReason`; `ImageFactoryBuildsUnavailable` as the 503
  body on the three create routes. Frontend types updated; no language
  SDK in `sdks/` binds image-factory.
- `docs/operator/image-factory.md` § When builds are unavailable;
  CHANGELOG.

### Review round 0

- Pinned the app wiring (finding `health-wiring-unpinned`):
  `TestWireImageFactoryHealth_MemberGateSharesProbeCache` runs
  select → wire → the real boot probe, and asserts the member gate sees
  the failure. Also added a handler pin that provider-set + health-nil
  reports enabled.
- Rewrote this worklog into the mandated template (finding
  `worklog-template-missing`).

---

## Key Decisions

- **A failed probe blocks creates, not only the UI.** The catalog and
  the 503 must agree, or the UI could be bypassed into the same
  reason-less dispatch failure.
- **Never-probed = enabled.** The legacy github-runner path makes no
  call at boot. An unknown outcome must not block builds that worked
  before.
- **Stale failure → background re-probe, not inline.** A catalog read
  must not wait up to the 10 s probe timeout. A fixed provider shows up
  within about one TTL (60 s) without an admin visit.
- **Reason = kind, never the message.** Provider messages can carry
  ARNs or account ids. The taxonomy kind names are fixed strings.
- **503 error text changed** to `image builds are unavailable: <reason>`
  (it is what the toast shows). Nothing matched the old string except
  the callback path, which is unchanged.

---

## Blockers

None. The round-0 `pkg/board` `TestSlotGate_ExpiredLeaseNeverCounted`
failure is in code this PR does not touch; re-run on the next push.

---

## Tests Run

- `go test -race ./api/internal/handlers/ ./api/internal/imagefactory/... ./api/internal/app/`: pass
- `golangci-lint run` on the changed packages: 0 issues
- `make -C sdks sdk-check`, `make repolint`: pass
- `npx vitest run src/components/settings/` (253 passed), `tsc --noEmit`, `eslint`: pass

---

## Next Steps

- Wait for PR #2829 CI and the re-review. On green + approval, move the
  task to in_review/done per the board flow. The worker does not merge.

---

## Files Modified

- `CHANGELOG.md`
- `api/internal/app/app.go`
- `api/internal/app/imagefactory_provider.go`
- `api/internal/app/imagefactory_health_wiring_test.go` (new)
- `api/internal/handlers/imagefactory.go`
- `api/internal/handlers/imagefactory_admin_health.go`
- `api/internal/handlers/imagefactory_create.go`
- `api/internal/handlers/imagefactory_builds_status_test.go` (new)
- `api/internal/imagefactory/provider/errors.go`
- `api/internal/imagefactory/provider/provider_test.go`
- `docs/operator/image-factory.md`
- `frontend/src/api/imageFactory.ts`
- `frontend/src/components/settings/WorkspaceImagesTab.tsx`
- `frontend/src/components/settings/WorkspaceImagesTab.test.tsx`
- `sdks/openapi.yaml`
- `worklogs/NNNN_2027-01-01_image-builds-enabled-flag.md` (new)
