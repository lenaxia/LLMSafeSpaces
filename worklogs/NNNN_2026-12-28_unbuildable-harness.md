# Worklog: Never offer a harness the controller cannot build; surface pod-build config errors; stop the retry loop

**Date:** 2026-12-28
**Session:** Workspace `57d76dfa`, created 2026-12-27 3:04 PM PT with harness `pi`. The API offered pi through the `harness.enabled` setting (#2561), but ops-prod runs the controller with `controller.agentdSidecar.enabled: false`, so the controller can never build a pi pod. `validateWorkspaceHarness` refused it ("requires the agentd sidecar topology … set helm agentdSidecar.enabled"), `handleCreating` sent the error to `enterRecovery(FailureClassConfiguration)`, and the workspace reached `RecoveryExhausted` and retried every 5 minutes forever. Every `sessions/new` returned 500 `workspace_timeout`, so the user saw "broken" with no reason.
**Status:** Complete; local Go verification pending (disk), see Tests Run

---

## Objective

1. Never offer, enable, create with, or bind a harness the controller cannot build.
2. When the controller does hit a deterministic pod-build configuration error, show the error to the user (condition, status message, 422) instead of a timeout.
3. Stop the retry loop: such an error parks the workspace until its spec or the controller configuration changes.

---

## Work Completed

### 1. Never offer an unbuildable harness

- **One check, two consumers** (`controller/internal/workspace/harness_delivery.go`): `harnessBuildError(harness, deliveries, agentdSidecarEnabled)` is a pure function. `validateWorkspaceHarness` (pod build) and the new `WorkspaceReconciler.HarnessBuildability()` (the published verdicts) both call it, so the offer and the refusal cannot drift. A harness is buildable when its delivery image is set and, for pi, the agentd sidecar is enabled. The refusal is a typed `*podBuildConfigError`.
- **Publishing** (`controller/internal/workspace/harness_capabilities.go`, wired in `controller/main.go`): a leader-elected manager Runnable writes the verdicts at startup into the ConfigMap `llmsafespaces-controller-harnesses`, key `harnesses.json`, e.g. `{"opencode":{"buildable":true},"pi":{"buildable":false,"reason":"workspace harness \"pi\" requires the agentd sidecar topology (…set helm agentdSidecar.enabled…)"}}`.
  - Targets: every `--watch-namespaces` entry plus the new `--workspace-namespace` flag (the chart always passes the workspace namespace, where the API reads); falls back to the controller namespace when both are empty.
  - Create-or-update, read uncached (`APIReader`, so no ConfigMap informer), and no write when the stored content already matches. A failed namespace is retried with backoff (5s doubling to 5 min). It never returns an error to the manager.
  - The verdicts depend only on startup configuration; a configuration change requires a controller restart, which republishes.
- **Shared contract** (`pkg/types/harness_buildability.go`): the ConfigMap name, key and the `HarnessBuildability{buildable, reason}` type.
- **API** (`api/internal/services/workspace/harness_buildability.go`, `harness_binding.go`; wired in `api/internal/app/app.go`), following #2568's LimitRange pre-check pattern: a reader func injected through `SetHarnessBuildabilityReader`, the production `ClientsetHarnessBuildabilityReader`, and **fail-open** with a Warn on a read error (part 2 still surfaces a real failure). No ConfigMap (an older controller) also means "everything buildable".
  - `EnabledHarnesses` / `enabledHarnessSet` drop an unbuildable harness from the offer. opencode stays unconditional (its pin is boot-mandatory).
  - `HarnessCatalog` marks every entry with `buildable` and `unbuildableReason` (new fields on `types.HarnessCatalogEntry`).
  - `validateHarnessForBind` (workspace create with a harness, `PUT /harness`, and the first-session bind in `sessions/new`) refuses an unbuildable harness with **422 `workspace_harness_unbuildable`**, message naming the prerequisite, before the "not enabled" check and before any CRD write.
  - Writing `harness.enabled`: a `settings.ValueValidator` (`HarnessEnabledValidator`) is registered for the key, so `InstanceService.Set` rejects enabling an unbuildable harness with `ErrValueRejected`. The admin settings PUT already maps that to 422; the `harness_enabled_set` handler (`api/internal/handlers/harnesses.go`) now maps it to 422 too (and `ErrValidatorUnavailable` to 503) instead of 500. Disabling an unbuildable harness stays allowed.
- **Frontend** (`frontend/src/components/platform-admin/HarnessesControl.tsx`): an unbuildable harness shows "Unavailable: <reason>" and its toggle cannot be turned on. One that is already on can still be turned off.
- **agentd MCP** (`cmd/workspace-agentd/mcp_harness_tools.go`): `harness_list` / `harness_enabled_set` pass the two new catalog fields through (optional, so an older API is not misreported).

### 2. Show controller build errors

- New condition `WorkspaceConditionPodBuildFailed = "PodBuildFailed"` beside `PodCreateFailed`, and reason `ReasonPodBuildConfigurationError = "ConfigurationError"` (`pkg/apis/llmsafespaces/v1/workspace_types.go`).
- `handleCreating` checks the buildPod error with `errors.As(*podBuildConfigError)`. `recordPodBuildFailed` sets PodBuildFailed=True, Reason `ConfigurationError`, the error message verbatim (capped at `podCreateFailedMessageMax`), sets `status.message` to `pod build failed: …`, and emits a Warning event. `clearPodBuildFailed` flips it to False on a successful build (and when a built pod is then refused at create, so a stale build failure never outlives the fix).
- API `podCreateRefusal` maps PodBuildFailed=True to **422 `workspace_harness_unbuildable`** with the controller's message, so `sessions/new` (`EnsureSession`) and the create-wait return at once instead of `workspace_timeout` after 60s.

### 3. Stop the loop

- A `podBuildConfigError` never reaches `enterRecovery`: no ConsecutiveFailures, no RecoveryExhausted, no NextRetryAt, and the reconcile returns `ctrl.Result{}` with no RequeueAfter.
- Compare-before-write: an identical standing condition and message writes nothing (every status Update fires a watch event and the Workspace watch has no predicate). The one exception is a restartGeneration bump in the same pass, whose in-memory status fields must persist.
- A spec change (watch event) or a controller restart reconciles again and retries buildPod.
- A workspace already in recovery from the old behavior converges: its NextRetryAt backoff (at most 5 minutes) elapses, the next pass reaches buildPod, records PodBuildFailed, clears the recovery state (`clearRecoveryState`, and decrements the in-recovery gauge) and parks.

### RBAC (`helm/templates/rbac.yaml`)

- **controller-workspace Role** (workspace namespace): configmaps `get, update` scoped by `resourceNames: [llmsafespaces-controller-harnesses]`, plus an unscoped `create` (create cannot be resourceNames-scoped). No list/watch: the read is uncached.
- **API Role** (workspace namespace): configmaps `get` scoped by `resourceNames: [llmsafespaces-controller-harnesses]`. Nothing else on configmaps.
- **Controller Deployment**: new arg `--workspace-namespace=<workspaceNamespace>`.
- `TestF131_ControllerDoesNotGrantUnusedResources` (helm/chart_test.go) allow-lists the new ConfigMap like the pins ConfigMaps; `helm/harness_capabilities_chart_test.go` pins the exact rules for both Roles and the arg.

---

## Key Decisions

- **Typed error, not string matching.** Only the harness check returns `podBuildConfigError`; every other buildPod error (runtime image resolution, transient reads) keeps the old recovery path.
- **Park, not slow retry.** The verdict cannot change without a spec change or a controller restart, both of which reconcile again.
- **Fail open on the API side.** A verdict read failure must not withdraw pi everywhere; the controller condition is the backstop.
- **Reject the whole `harness.enabled` write** when it names an unbuildable harness, rather than silently dropping it.

---

## Tests Run

Local Go builds and tests were **not run**: free space on `/` stayed between 31G and 37G (below the 48G floor for Go builds in this sandbox) for the full 60-minute wait. `gofmt -l` and `goimports -l` are clean; GitHub CI is the compile and test check. The "fails without its fix" checks for the Go tests are therefore **pending** (each test below asserts behavior the pre-fix code does not have; the expected red is noted).

- **Controller** (`controller/internal/workspace/pod_build_failed_test.go`):
  - `TestReconcile_Creating_UnbuildableHarness_SurfacesPodBuildFailedAndParks`: first pass sets PodBuildFailed=True / `ConfigurationError` with the verbatim message, `status.message`, RequeueAfter 0, no Requeue, ConsecutiveFailures 0, no RecoveryExhausted, no pod; the second pass performs zero Workspace status writes (interceptor on `SubResourceUpdate` "status"). Expected red pre-fix: no condition, RequeueAfter = the recovery backoff, ConsecutiveFailures 1.
  - `TestReconcile_Creating_UnbuildableHarness_ConvergesFromOldRecoveryLoop`: a workspace with 6 failures, RecoveryExhausted and an elapsed NextRetryAt records the condition, clears the recovery state, and writes nothing on the next pass. Expected red pre-fix: ConsecutiveFailures 7.
  - `TestReconcile_Creating_PodBuildFailed_ClearedWhenSidecarEnabled`: with the sidecar on, the pi pod is created and the condition flips to False. Expected red pre-fix: the condition stays True.
  - `TestValidateWorkspaceHarness_ReturnsPodBuildConfigError`: the refusal is the typed error. Expected red pre-fix: a plain `fmt` error.
  - `TestHarnessBuildability_MatchesValidateWorkspaceHarness`: for both topologies and every harness, the published verdict equals the pod builder's refusal. Expected red pre-fix: does not compile (no `HarnessBuildability`).
  - `TestHarnessCapabilityPublisher_CreatesThenWritesOnlyOnChange`, `TestHarnessCapabilityPublisher_RetriesFailedNamespace`, `TestHarnessCapabilityNamespaces`: create when absent with the exact JSON, no write when unchanged, one update on change, retry of a failed namespace, target resolution. New code (no pre-fix counterpart).
- **API** (`api/internal/services/workspace/harness_buildability_test.go`):
  - `TestCreateWorkspace_UnbuildableHarness_Refused422`, `TestBindWorkspaceHarness_UnbuildableHarness_Refused422`, `TestEnsureSession_UnbuildableHarnessBind_Refused422`: 422 `workspace_harness_unbuildable` naming `agentdSidecar.enabled`, no CRD create/update. Expected red pre-fix: the create reaches the CRD write; the binds write spec.harness.
  - `TestHarnessCatalog_MarksAndHidesUnbuildable`: pi is dropped from `EnabledHarnesses`/`Enabled` and marked `buildable:false` with the reason. Expected red pre-fix: pi offered.
  - `TestHarnessBuildability_ReadErrorFailsOpen`: a read error leaves pi offered and bindable.
  - `TestHarnessEnabledSet_UnbuildableRejected`: the validator and `InstanceService.Set` reject enabling pi with `ErrValueRejected` naming the prerequisite; disabling stays allowed.
  - `TestClientsetHarnessBuildabilityReader`: no ConfigMap → no verdicts; a published ConfigMap decodes.
  - `TestEnsureSession_PodBuildFailed_Returns422Immediately`: PodBuildFailed=True returns 422 `workspace_harness_unbuildable` with the controller's message in under 10s. Expected red pre-fix: 500 `workspace_timeout` after 60s.
- **API handler** (`api/internal/handlers/harnesses_test.go`): `TestHarnesses_PodSetEnabled_UnbuildableHarnessRejected422`: the `harness_enabled_set` write answers 422 and persists nothing. Expected red pre-fix: 500.
- **Helm** (`helm/harness_capabilities_chart_test.go`): `TestHarnessCapabilities_ControllerWorkspaceRoleRBAC` and `TestHarnessCapabilities_APIRoleRBAC` pin the exact rules and the `--workspace-namespace` arg; `TestF131_ControllerDoesNotGrantUnusedResources` allow-lists the ConfigMap. The rendered chart was checked by hand with `helm template` (rules and arg present). The Go chart tests are pending with the rest.
- **Frontend** (`HarnessesControl.test.tsx`), run locally: `npx vitest run` 11/11 pass; `npx tsc --noEmit` and `npx eslint` clean. Verified fails-without-the-fix: with the component reverted, the two new tests (`shows a harness the controller cannot build as disabled, with the reason`, `lets an already-enabled unbuildable harness be turned off`) fail and the other 9 pass.

---

## Not covered

- The workspace `57d76dfa` itself needs no manual action beyond the deploy: it converges to PodBuildFailed on the first reconcile after its backoff elapses, and `sessions/new` then returns the 422. Fixing it for real is an operator decision (enable the agentd sidecar on ops-prod, or recreate the workspace on opencode).
- The published verdicts are not refreshed while the controller runs; none of their inputs can change without a restart.

## Error code (agreed with the workspace orchestrator)

One code for every "this harness cannot be built" answer: `workspace_harness_unbuildable` (422). It covers the create/bind refusal and the sessions/new PodBuildFailed path, with the controller's message verbatim on the latter. #2647 (workspace) rebases onto this PR and owns no ConfigMap or checks of its own.

## Review r1 fixes

- The verdict read's fail-open degrade is observable: `llmsafespaces_harness_buildability_read_fallback_total` ticks on every failed read (asserted in `TestHarnessBuildability_ReadErrorFailsOpen`).
- `recordPodBuildFailed` decrements `WorkspacesInRecovery` only after the status write lands, matching `enterRecovery`'s ordering, so a conflicted write cannot Dec twice: `TestReconcile_Creating_UnbuildableHarness_RecoveryGaugeDecsOnceAcrossAConflict`.

## Blockers

None.

## Next Steps

- #2647 (workspace) rebases onto this PR. It owns no ConfigMap or checks of its own.
- Workspace 57d76dfa converges to PodBuildFailed after deploy. Fixing it is an operator decision: enable the agentd sidecar, or recreate the workspace on opencode.

## Files Modified

- `api/internal/app/app.go`
- `api/internal/handlers/harnesses.go`
- `api/internal/handlers/harnesses_test.go`
- `api/internal/services/workspace/harness_binding.go`
- `api/internal/services/workspace/harness_buildability.go`
- `api/internal/services/workspace/harness_buildability_test.go`
- `api/internal/services/workspace/workspace_service.go`
- `cmd/workspace-agentd/mcp_harness_tools.go`
- `controller/internal/workspace/harness_capabilities.go`
- `controller/internal/workspace/harness_delivery.go`
- `controller/internal/workspace/phase_creating.go`
- `controller/internal/workspace/pod_build_failed_test.go`
- `controller/main.go`
- `controller/watch_namespaces.go`
- `frontend/src/api/harnesses.ts`
- `frontend/src/components/platform-admin/HarnessesControl.test.tsx`
- `frontend/src/components/platform-admin/HarnessesControl.tsx`
- `helm/chart_test.go`
- `helm/harness_capabilities_chart_test.go`
- `helm/templates/controller-deployment.yaml`
- `helm/templates/rbac.yaml`
- `pkg/apis/llmsafespaces/v1/workspace_types.go`
- `pkg/types/harness_buildability.go`
- `pkg/types/workspace.go`
- `worklogs/NNNN_2026-12-28_unbuildable-harness.md`
