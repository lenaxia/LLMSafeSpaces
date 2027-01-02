# Worklog: A cluster-refused workspace pod reaches the user (PodCreateFailed + LimitRange pre-check)

**Date:** 2026-12-27
**Session:** Workspace `e845e1d1`, 2026-12-26 9:19 PM PT. `POST sessions/new` returned 500 `workspace_timeout` and the UI showed "Creating". The real cause, the namespace LimitRange refusing the pod ("maximum cpu usage per Container is 2, but limit is 4"), reached nobody.
**Status:** Complete

---

## Objective

When the apiserver refuses a workspace pod, the refusal must reach the user with its real reason. A spec the namespace LimitRange would refuse should be rejected before any pod is built.

---

## Work Completed

1. **Controller** (`phase_creating.go`):
   - An admission refusal of the pod create (Forbidden, Invalid or BadRequest: a LimitRange max, a ResourceQuota, a policy webhook) now sets **`PodCreateFailed=True`**. Its reason is the apiserver's (for example `Forbidden`) and its message is the apiserver's own text, capped at 1 KiB. `status.message` reads `pod creation refused: …`.
   - The status write is persisted, and the reconcile requeues every 30s instead of hot-retrying the same refusal.
   - A later successful create flips the condition to False and drops the message.
   - `clearHarnessBindingPending` now also drops the parked "waiting for harness selection" status message once the harness is set. Before, the refusal path's status write never ran, so the stale condition and message stayed.
2. **API** (`waitForWorkspaceActive`): a `PodCreateFailed=True` condition returns at once as **422 `workspace_pod_refused`**, with the apiserver's message. It no longer waits 60s and returns a generic 500 `workspace_timeout`. The UI's existing session-create error path (Sidebar `body.error`, the picker dialog inline) shows that text, and the Creating panel shows `status.message`.
3. **API pre-check** (create and refresh-compute): the computed container requests and limits are checked against every Container-type LimitRange in the workspace namespace before any write. The check covers max, min and maxLimitRequestRatio. A violation is **422 `workspace_resources_exceed_limits`**, and the message names the cap and the computed value in the apiserver's own wording.
   - The computation is now ONE shared function, `pkg/workspaceresources.Compute` (explicit limit, else request × 4), used by both the controller's pod builder and the API, so the pre-check can't drift from what the controller builds.
   - The check fails open on a read failure (RBAC not yet rolled out, an apiserver hiccup); the controller's condition still surfaces a real refusal.
   - **RBAC:** the API Role gains read-only `get, list` on `limitranges` in the workspace namespace.

---

## Key Decisions

- **422, not 500.** A spec/cluster mismatch is not a server fault, and the client can act on it.
- **The pre-check covers create and refresh-compute,** the two API writes that set resources. The resources come from instance defaults, and refresh converges an existing workspace to them.

---

## Blockers

None.

---

## Tests Run

- **Controller:**
  - `TestReconcile_Creating_PodRefusedByAdmission_SurfacesPodCreateFailed`: the condition and message are persisted, the requeue paces, and the stale harness-pending state is cleared;
  - `TestReconcile_Creating_PodCreateAfterRefusal_ClearsPodCreateFailed`.
  - Both fail with the fix neutralized. The full `controller/internal/workspace` suite passes.
- **API:**
  - `TestEnsureSession_PodRefusedByCluster_ReturnsTheCause`: red takes 60s and returns `workspace_timeout`; green returns at once with the cause;
  - `TestCreateWorkspace_ExceedsNamespaceLimitRange_Refused422`;
  - `TestRefreshWorkspaceCompute_ExceedsNamespaceLimitRange_Refused422`.
  - All are red without the fix (red reaches the CRD write).
- **`pkg/workspaceresources`:** a Compute table and a CheckLimitRanges table (the incident shape, memory max, ratio, min, a pod-type item ignored).
- `go test -short -race` on the controller workspace package, the API workspace service, the app package and workspaceresources: all pass. repolint, fmt-check, imports-check and golangci-lint are clean.

---

## Next Steps

None for this class.

---

## Files Modified

- `pkg/apis/llmsafespaces/v1/workspace_types.go` (the `WorkspaceConditionPodCreateFailed` const)
- `controller/internal/workspace/phase_creating.go`, `harness_binding.go`, `pod_builder.go`, `pod_create_failed_test.go` (new)
- `pkg/workspaceresources/resources.go`, `resources_test.go` (new)
- `api/internal/services/workspace/workspace_service.go`, `workspace_ensure_session_test.go`, `workspace_refresh_test.go`
- `api/internal/app/app.go`
- `helm/templates/rbac.yaml`
- `worklogs/1535_2026-12-27_pod-create-refusal-surfacing.md`

## Rebased onto main after #2548 (explicit guaranteed and maximum CPU/memory)

#2548 removed the hidden 4x limit: a container's limit is now the explicit maximum, else the request (Guaranteed QoS), and a maximum below the request clamps the request. `workspaceresources.Compute` now implements exactly that rule (it is the controller's pod-builder computation, moved), so the API pre-check and the controller still agree number for number. The incident-shape tests now state the 4-CPU limit as an explicit maximum (`cpuLimit: "4.0"`) instead of relying on the removed burst. The refusal surfacing, the 422 and the pre-check are unchanged.

Review r1: an unchanged refusal now writes no status (`TestReconcile_Creating_PodRefused_SecondPassWritesNoStatus`), and the pre-check's fail-open path and the within-caps create are pinned (`TestCreateWorkspace_LimitRangePreCheck_PassesThrough`). Both tests fail without their fix.
