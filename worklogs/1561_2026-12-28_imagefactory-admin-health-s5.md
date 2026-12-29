# Worklog: Image factory S5 — factory health / admin surface (read-only)

**Date:** 2026-12-28
**Session:** Image-factory design §8 story S5: a platform-admin view of the build provider (name, probe, in-flight count) and an admin build view carrying the admin-only `logs_url` / `failure_class` columns.
**Status:** Complete

---

## Objective

Implement S5 as written in the approved image-factory design (§3.6 step 5,
§3.7, §8 S5). Acceptance criteria:

1. The admin endpoint returns `{provider, probe:{ok,error}, inFlight}`.
2. `logs_url` and `failure_class` appear only for admins; a non-admin JSON
   test asserts they are absent.

## Work Completed

- `handlers/imagefactory_admin_health.go` (new):
  - `GET /api/v1/admin/image-factory/health` →
    `{provider, explicit, probe:{ok,error,checkedAt}, inFlight}`.
    `provider` is the selected provider's `Name()` (`""` = builds
    disabled; `probe.error` then carries the disabled reason).
    `inFlight` = `count(*)` of `dispatched` builds (any provider).
  - `ImageFactoryHealth` caches the networked `Probe` for 60 s (an admin
    page refresh must not become an STS/CodeBuild call each time), runs at
    most one Probe at a time, bounds each call to 10 s, truncates the
    error to 512 bytes; `?refresh=true` forces a probe. The one boot probe
    (`app.probeImageFactoryProvider`, explicit providers only) seeds it.
    For the legacy (non-explicit) github-runner path the first health read
    runs the probe lazily — boot stays call-free, as before.
  - `GET /api/v1/admin/image-factory/builds?limit=N` (default 50, max
    200), newest first, as `AdminBuildView`: the public `Build` JSON plus
    `provider`, `providerRef`, `logsUrl`, `failureClass`, `failureReason`,
    `deadlineAt`, `verifyPendingSince`. The callback token is never
    serialized.
- The handler sees the provider only through `ImageFactoryProvider`
  (`Name`, `Probe`) — no concrete provider, no SDK (Rule 12).
- `database`: `CountInFlightBuilds`, `ListRecentBuilds`.
- `server/router.go`: both routes in the existing AuthMiddleware +
  AdminGuard group. `sdks/openapi.yaml`: both paths +
  `ImageFactoryHealth` / `ImageFactoryProbeStatus` /
  `ImageFactoryAdminBuild` schemas, with spec↔struct parity tests.
- Frontend: `api/imageFactoryAdmin.ts`, `ImageFactoryHealthPanel`
  (provider, probe, in-flight, recent builds with failure class and an
  http(s)-only logs link; Re-check forces a probe) shown above the
  platform-admin Image Factory tab.

## Decisions

- JSON keys are camelCase (`logsUrl`, `failureClass`) like the rest of
  the API; `logs_url` / `failure_class` in the design are the DB column
  names. The non-admin test asserts neither spelling (nor the values)
  appears in `imagefactory.Build` JSON.
- No consumer endpoint serializes a build today; the non-admin guarantee
  is the `json:"-"` tags on `imagefactory.Build` (pinned by the test) plus
  AdminGuard on the only route that re-exposes them (pinned through the
  real route registration: a non-admin gets 404 with no admin data).
- Owner rulings: nothing here touches the ECR path or the multi-arch
  contract; the health view is provider-agnostic.

## Verification

- `go test ./api/internal/handlers -run 'TestAdminHealth|TestAdminBuilds|TestBuildJSON|TestAdmin_'`
- `go test ./api/internal/server -run 'TestImageFactoryAdminRoutes|OpenAPI'`
- `go test ./api/internal/services/database -run 'InFlightBuilds|RecentBuilds'`
- Spot check: making `Build.LogsURL` serialize (`json:"logsUrl"`) fails
  `TestBuildJSON_NonAdmin_OmitsLogsURLAndFailureClass`.
- `make -C sdks validate` + `sdks/validate` tests.
