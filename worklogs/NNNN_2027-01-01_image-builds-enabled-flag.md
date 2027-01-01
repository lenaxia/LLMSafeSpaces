# Worklog: image builds — buildsEnabled + a user-safe reason

Task `tsk-modest-raspberry-verifies`. Cluster side (thread 149): builds are
live in prod on `codebuild-ecr`. Before that, a member could fill in the
whole image-build form and then get a reason-less 503; the cause was only
in the admin health view's `probe.error`.

## What changed

- `ImageFactoryHealth.BuildsStatus()` (handlers/imagefactory_admin_health.go):
  no provider → `no image-build provider configured`; a recorded failed
  probe → `the provider probe failed: <kind>`, where the kind comes from
  the new `provider.KindOf` (taxonomy sentinel name), `timed out`, or
  `unclassified error`. The raw probe error never leaves the admin view.
- The cache lock is split: `probeMu` serializes the networked Probe,
  `mu` guards the cached outcome only. Member reads never block on a
  probe. A stale (> TTL) outcome starts one background re-probe
  (`TryLock`), so recovery shows up within about a minute. A provider
  that was never probed (the legacy github-runner path) counts as enabled.
- Catalog: `buildsEnabled` + `buildsDisabledReason` (omitempty). Create
  (member/org/platform): the same check gates the 503, whose body now
  carries `buildsDisabledReason`. The provider is never dispatched to.
- app.go hands the same health instance to the member handler.
- UI (WorkspaceImagesTab): a `role="alert"` notice with the reason sits
  above the fields, and Save is disabled ("Builds unavailable").
  `buildsEnabled` absent (an older API) = enabled.

## Tests

- handlers/imagefactory_builds_status_test.go covers: enabled,
  never-probed, disabled no-provider (with and without health wired),
  disabled probe-failed (no ARN/account/message leak, no dispatch), the
  class table, and a stale failure that re-probes in the background.
- provider: `TestKindOf`.
- frontend: disabled state (reason shown up front, Save disabled, no
  create call) and enabled (no notice).
