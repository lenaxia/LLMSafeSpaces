# L7 — a workspace suspended before its PVC existed could never resume

Found by the S8 `WorkspaceLifecycle.tla` model (PR #2662); task `tsk-tender-jockey-orders`.

## Root cause (pre-fix main, d276c504b)

- `controller/internal/workspace/phase_pending.go:37` — `handlePending` honours
  `spec.suspend` (`suspendFromPreActive`) *before* its PVC step (`:41`), so a
  workspace suspended right after create leaves Pending with `Status.PVCName == ""`
  (the name is only written at `:75` / `:88` / `:130`).
- `controller/internal/workspace/phase_suspend.go:226-231` — `handleResuming` goes
  straight to Creating with no PVC step.
- `controller/internal/workspace/pod_builder.go:271` — `buildPod` mounts
  `ClaimName: workspace.Status.PVCName` = `""`. The apiserver refuses the pod
  (`spec.volumes[0].persistentVolumeClaim.claimName: Required value`) on every
  attempt: `PodCreateFailed=True`, parked forever.

## Fix

1. `ensurePVC` factored out of `handlePending` (same create / adopt / stale-delete /
   backoff / bind / WaitForFirstConsumer / timeout logic). `handleResuming` runs it
   when `Status.PVCName` is empty and stays Resuming until the PVC exists
   (Suspended → Resuming(converge PVC) → Creating). `ResumedAt` is stamped once per
   resume; `pendingTimedOut` anchors on `ResumedAt` so a PVC provisioned on resume
   is not timed out against the original creation time.
2. `buildPod` refuses an empty `Status.PVCName` (`errPVCNameUnset`);
   `handleCreating` surfaces `VolumeNotProvisioned=True` (reason `PVCNameUnset`) and
   sends the workspace back to Pending, whose `ensurePVC` converges it. The condition
   flips False once a pod builds. It is deliberately not `PodBuildFailed` (the API
   treats that one as terminal).

## Evidence

- `suspend_before_pvc_envtest_test.go` (real kube-apiserver): red on pre-fix
  code with the apiserver's `claimName: Required value` refusal after 3 reconciles;
  green with the fix (the PVC is created on resume, the pod mounts it, and the
  workspace reaches Active).
- `suspend_before_pvc_test.go`: unit pins for the build guard, the resume
  convergence, and the Creating → Pending heal.
- TLA+: `ProvisionBeforeBuild` constant; `NoClaimlessBuild` action property and
  `ResumeSucceeds` liveness. `MC_WorkspaceLifecycle` green (1,877 states);
  `NEG_ResumeNeverProvisions` fails on exactly `ResumeSucceeds`.

## Review round 1 (findings on b474952ff)

- `resuming-pvc-anchor-never-persisted`: `handleResuming` now persists a freshly
  stamped `ResumedAt` before running `ensurePVC` (whose unbound, non-WFFC branch
  writes no status), so the Pending timeout can age and enter recovery from
  Resuming. Pin: `TestResuming_ConvergenceWaits_AnchorPersisted`, red without the fix.
- `volume-not-provisioned-stale-on-active`: the Active promotion also runs
  `clearVolumeNotProvisioned`, so a 409 on the build write cannot leave an Active
  workspace with `VolumeNotProvisioned=True`. Pin:
  `TestCreating_BuildWriteConflict_ActiveClearsVolumeNotProvisioned` (interceptor
  409s the build write), red without the fix.
