# A deterministic pod-build error is surfaced and parked, never retried forever (2026-12-28)

## Incident

Workspace `57d76dfa` was created with harness `pi` (offered via `harness.enabled`, #2561). The controller can never build its pod: `validateWorkspaceHarness` returns `workspace harness "pi" requires the agentd sidecar topology … set helm agentdSidecar.enabled`, and ops-prod runs `controller.agentdSidecar.enabled: false`. `handleCreating` sent that error to `enterRecovery(FailureClassConfiguration)`. The workspace went `RecoveryExhausted` and retried every 5 minutes forever, while every `sessions/new` answered 500 `workspace_timeout`, so the user saw "broken" with no reason.

## Fix (scope: every deterministic pod-build configuration error, not only pi)

1. **Typed error.** `validateWorkspaceHarness` returns a `*podBuildConfigError` for a configuration the controller itself makes unbuildable: no delivery, no overlay image, or pi without the sidecar topology.
2. **The PodBuildFailed condition.** `handleCreating` records `PodBuildFailed=True`, Reason `ConfigurationError`, the message verbatim (bounded like `PodCreateFailed`), and `Status.Message`. A successful build clears it.
3. **Park, don't loop.** No `enterRecovery` and no `RequeueAfter`. An identical standing record writes nothing (the #2568 parked-state discipline), because every status write fires a watch event. A spec change (watch event) or a controller restart (which any controller config change requires) reconciles again. A workspace already cycling in recovery from the old behavior converges on its next pass: its recovery state is cleared and it parks.
4. **API.** `podCreateRefusal` maps `PodBuildFailed=True` to a 422 `workspace_pod_build_failed` carrying the controller's message, so `sessions/new` and the create-wait return at once, never `workspace_timeout`.

## Not in this PR (owned elsewhere)

Not offering an unbuildable harness (the published buildable set, catalog and admin-UI hiding, the `harness.enabled` 422, the create/bind 422) is owned by the workspace orchestrator's story `tsk-crimson-tanker-endures`. With sidecar mode now mandatory (`tsk-claret-octave-upholds` deletes the single-container path), pi becomes always buildable.

## Tests

- `TestReconcile_Creating_UnbuildableHarness_SurfacesPodBuildFailedAndParks`: the first pass sets the condition with the verbatim message, with RequeueAfter 0 and no recovery side effects; a second pass makes zero status writes.
- `TestReconcile_Creating_UnbuildableHarness_ConvergesFromOldRecoveryLoop`: a workspace already in RecoveryExhausted parks and its recovery state clears.
- `TestReconcile_Creating_PodBuildFailed_ClearedWhenSidecarEnabled`: a controller that can build it builds the pod and clears the condition.
- `TestValidateWorkspaceHarness_ReturnsPodBuildConfigError`.
- `TestEnsureSession_PodBuildFailed_Returns422Immediately`: 422 `workspace_pod_build_failed`, with the controller's words, at once.

The local fails-without-the-fix runs are pending: this sandbox's Go module cache lacks `aws-sdk-go-v2@v1.51.2` and cannot reach `proxy.golang.org`. CI is the build check.
