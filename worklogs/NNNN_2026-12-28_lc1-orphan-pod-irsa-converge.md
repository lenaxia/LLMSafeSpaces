# LC1: no pod under a Suspended CR; the per-workspace SA converges

2026-12-28 · branch `fix/lc1-orphan-pod-irsa` · tsk-profound-milestone-dines

Consolidation design (session-antientropy 02 §1 row 6b/7, §3.2 Lifecycle
`NoOrphanPod`, §4 wave 1). Closes B-G4 and B-G10.

## Problem

- **B-G4.** `handleSuspending` called `deletePodByName`, which dropped the
  delete error, then committed `Suspended`. A failed delete left a running
  pod (an invisible agent holding the RWO PVC) under a Suspended CR, and
  `handleSuspended` never looked for a pod again. This is
  `NEG_SuspendIgnoresPodDelete` in the Lifecycle model.
- **B-G10.** `ensureWorkspaceServiceAccount` returned early when the SA
  existed, so a changed `BedrockInvokeRoleArn` (or one set after install)
  never reached existing workspaces' SAs, and the EKS webhook kept
  injecting the old role (or none) into every new pod.

## Change

- `deletePodByNameErr` (NotFound is success). `handleSuspending` and
  `suspendFromPreActive` return its error, so controller-runtime requeues
  and the phase stays put until the delete lands.
- `handleSuspended` first deletes any non-terminating pod of the workspace
  (before the resume branch, so a resume never adopts a stale pod); an
  error requeues.
- `ensureWorkspaceServiceAccount` is create-or-update: on an existing SA it
  converges the `eks.amazonaws.com/role-arn` annotation (set, changed or
  removed) and `automountServiceAccountToken=false`, writing only on
  drift and leaving other annotations alone. It now also runs from
  `handleActive` and `handleSuspended` (non-fatal there), so every
  existing SA converges on its next reconcile. A non-NotFound Get error is
  returned instead of falling through to Create.

The protocol is the one the Lifecycle plane already models (the
`ScanTombstoned` defense on); no model change.

## Tests

- envtest `orphan_pod_envtest_test.go` (`TestEnvtestLC1_*`): delete
  failure during Suspending heals within one requeue; an orphan pod under
  Suspended is deleted; an ARN change and an ARN clear converge an existing
  SA on the next reconcile.
- unit: `suspend_orphan_pod_test.go`, `bootstrap_sa_test.go`
  (`Converges*`). Reverting the suspend fix makes the three suspend unit
  tests fail.
