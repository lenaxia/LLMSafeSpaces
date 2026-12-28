# Worklog: envtest proves a refused pod surfaces PodCreateFailed; the unselected unhappy-path envtests run in CI

**Date:** 2026-12-28
**Session:** Board task `tsk-velvet-condor-tints` (coverage audit S8, gap 7, AC3).
**Status:** Complete

## Objective

A refused pod has been surfaced since #2568, but only a fake-client interceptor pinned it. `TestEnvtestPlatformInit_*` and `TestEnvtestRecoveryExhausted_*` existed but no workflow selected them (`test-audit/raw/orphans.list`).

## Work Completed

- `pod_refused_envtest_test.go`: a real kube-apiserver's LimitRanger refuses the controller's own pod, and the test then checks four things:
  - `PodCreateFailed=True` (reason `Forbidden`, carrying the apiserver's words) is on the stored CR within 6 reconciles. It surfaced on reconcile 2 locally.
  - The phase is Creating and no pod object exists.
  - A repeat refusal writes nothing (the resourceVersion is unchanged).
  - Deleting the LimitRange heals it: the pod is created and the condition flips to False.
- `envtest.yml`: one step that selects `TestEnvtestPlatformInit|TestEnvtestRecoveryExhausted|TestEnvtestPodRefused`.

## Tests Run

- Local (`KUBEBUILDER_ASSETS` 1.31.0): all five legs PASS.
- Revert demonstration: `recordPodCreateRefused` was replaced by `return ctrl.Result{}, err` (the pre-#2568 shape). The new leg FAILs at reconcile 2 ("a refusal is surfaced, never returned as an error"). With the line restored, it PASSes.
- `go test ./tests/ghaworkflows/`: ok.
