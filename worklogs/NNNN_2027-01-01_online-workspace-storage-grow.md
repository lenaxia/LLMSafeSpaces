# Worklog: Online workspace storage grow (grow-only API + controller PVC grow + caps that agree)

**Date:** 2027-01-01
**Session:** tsk-petite-milestone-seizes. This replaces the manual two-patch PVC grows (091fa3f6 hit 85–89% on /workspace with 8 board lanes and was grown by hand twice in 3 days).
**Status:** Complete (PR open, awaiting review/CI)

---

## Objective

Replace the manual two-patch PVC grows with a supported online grow: a grow-only API that updates the CR and the `storage_size` column, a controller that grows the PVC request (never shrinks) and surfaces progress conditions, caps that agree with the namespace LimitRange, a disk-usage hint, and docs.

Context:

- There was no API to grow a workspace. The operator hand-patched the CR `spec.storage.size` and then the PVC request.
- The controller read `spec.storage.size` only at PVC create (`pvc.go` buildPVC).
- The `workspaces.storage_size` column (metering's input) went stale after a manual grow.
- The caps disagreed. The ops-prod LimitRange forbids PVCs over 100Gi, but the webhook/API cap was 1024Gi. A 150Gi request passed the API and the webhook, then failed at PVC admission.
- `docs/operator/storage.md` said "Online PVC expansion is not implemented".

---

## Work Completed


1. **API**: `PATCH /api/v1/workspaces/:id {storageSize}` (`api/internal/services/workspace/storage.go`, route in `registerWorkspaceResourceRoutes`). It uses the same authz as `/resources`: the idGroup's WorkspaceAccessMiddleware plus `verifyOwner`, so the owner or an org admin.
   - Grow-only: a shrink is a 422 `storage_shrink_refused`. The same size is a no-op on the CR that still writes the column, so a column left stale by an out-of-band grow heals.
   - Sizes are compared as `resource.Quantity`, so Gi and Mi mix correctly.
   - A Terminating workspace gets a 409.
   - It writes the CR `spec.storage.size` (RetryOnConflict) and then `workspaces.storage_size` (new `WorkspaceUpdates.StorageSize`). A column failure is a 500, never a silent success.
   - Audit action `workspace.storage.update`.
2. **Caps**: `workspace.maxStorageGi` now comes from the Helm `webhooks.maxWorkspaceStorageGi` (ConfigMap). It replaces the hardcoded `maxWorkspaceStorageGi = 1024` const.
   - Effective cap = min(platform cap, the smallest `PersistentVolumeClaim` LimitRange `max.storage` in the namespace), read on every request through the existing LimitRange lister (RBAC already granted).
   - Over the cap is a 422 `storage_exceeds_cap` that names the binding cap.
   - A grow fails CLOSED (503) when the LimitRange can't be read. A create fails OPEN to the platform cap, matching the existing create-time LimitRange pre-check.
   - `GET /resources` now carries `storageSize` and `maxStorageGi`.
3. **Webhook**: an UPDATE that lowers `spec.storage.size` is denied (`validateStorageGrowOnly`).
4. **Controller** (`controller/internal/workspace/pvc_resize.go`): `reconcilePVCSize` runs in Reconcile before phase dispatch, for every phase after Pending except Terminating.
   - spec > PVC request: MergeFrom-patch the request up. spec < request: ignored.
   - It mirrors the PVC `Resizing` / `FileSystemResizePending` conditions as Workspace conditions `Resizing` (ResizeRequested when request > capacity, ResizeInProgress, or False/ResizeRefused on a refused patch) and `FileSystemResizePending`. Both are removed when the grow is done.
   - Status is written only when these two conditions change. The refusal Warning event is edge-triggered.
   - A refused patch never blocks the phase machine.
5. **UI**: Settings → Resources gets a "Disk size" field with a "Grow disk" button (the existing settings surface; there is no MCP workspace-settings tool, so no MCP surface was added). DiskRecoveryStrip shows a one-line grow hint from 85% usage when size < cap (and adds it to the 95% critical banner). It reads `/resources` only at that tier.
6. **Docs**: `docs/operator/storage.md` has a new grow section (path, cap formula, conditions table, the StorageClass `allowVolumeExpansion` prerequisite). Also updated: the helm-values/crds references, the `values.yaml` comment, the README-LLM Storage Settings section, and `sdks/openapi.yaml`.

### Review round 1 (PR #2790)

- Added `TestStorageGrowRoute_TerminatingWorkspace_Is409` (Terminating and Terminated phases → 409, no CR/column/audit write). Mutation-checked: disabling the phase guard turns it red.
- Restructured this worklog to the README-LLM template sections.

---

## Key Decisions

- **The route is `PATCH /workspaces/:id`**, as the story asked. It is mounted next to `/resources` because the authz is the same. It returns a `WorkspaceStorageResult` instead of the whole workspace.
- **The cap is enforced at validation time** (the LimitRange is read on every request) rather than only by changing the chart default. This way an operator LimitRange edit takes effect with no redeploy. The chart value is also threaded through and documented.
- **A grow fails closed (503) on a LimitRange read error; a create fails open.** A grow is user-initiated and retryable. Create keeps the posture of the existing create-time pre-check.
- **The webhook denies a lowered `spec.storage.size`** as defense in depth. The controller also ignores one.
- **A UI surface was added; an MCP surface was not.** A workspace-settings UI surface already existed (Settings → Resources); no MCP workspace-settings tool exists.

### Assumptions and how they were validated


- **The apiserver only allows a PVC request change on a Bound claim, and the PersistentVolumeClaimResize admission refuses it when the StorageClass lacks `allowVolumeExpansion`.** Validated in envtest: the grow arm passes with a Bound PVC on an expandable class, and the refusal arm (class with `allowVolumeExpansion: false`) yields `Resizing=False/ResizeRefused`.
- **PVC status changes wake the reconciler.** The PVC is `Owns()`-watched with a controller ownerRef (`reconciler.go` SetupWithManager), so the conditions clear without polling.
- **Handlers that write the in-memory workspace after the grow pass carry its conditions.** The status write updates `ws` in place (new resourceVersion), so later handlers don't conflict or drop them.
- **The API ServiceAccount can list limitranges and update workspaces.** Both grants exist (`helm/templates/rbac.yaml`, the 2026-12-27 LimitRange pre-check).
- **The controller can patch persistentvolumeclaims.** Granted (`rbac.yaml` workspace Role).
- **Nothing in the API writes a smaller `spec.storage.size`.** Checked with a grep: no writer after create. So the webhook's shrink denial breaks no path.

---

## Blockers

None.

---

## Tests Run


- `go test ./api/internal/server -run 'TestStorageGrowRoute|TestResizeRoute|TestOpenAPIRouterContract'`: grow updates the CR and the column (audited); exactly-at-max is allowed; same size writes no CR and heals the column; refused: shrink (Gi and Mi), over the LimitRange, over the platform cap, LimitRange unreadable (503), malformed, missing, non-JSON, non-owner; a column failure is a 500; `/resources` reports size and cap.
- `go test ./api/internal/services/workspace -run 'TestLimitRangeStorageCap|TestCreateWorkspace_Storage'`: cap computation matrix; create above the LimitRange refused; create with an unreadable LimitRange still bounded by the platform cap.
- `go test ./api/internal/services/database -run TestUpdateWorkspace`: the `storage_size` SQL.
- `go test ./controller/internal/webhooks -run TestStorageGrowOnly`: grow, equal, shrink across units, create unaffected.
- `KUBEBUILDER_ASSETS=… go test -tags envtest ./controller/internal/workspace -run TestEnvtestPVCResize`: 3/3 pass.
  - Covers: grow patches the request; conditions ResizeRequested → ResizeInProgress → FileSystemResizePending → cleared; spec shrink ignored; refused patch surfaces once.
  - Born red: with the Reconcile call removed, the grow and refusal arms fail.
  - Wired into `.github/workflows/envtest.yml`.
- `go test ./helm -run TestWorkspace_`: `maxStorageGi` renders and mirrors the webhook flag.
- `go test ./api/internal/config`: default 1024, YAML override.
- Frontend (vitest): resourceQuantity helpers, the Disk size grow section (grow, shrink/over-cap blocked, server refusal), the strip hint (85%+ below the cap, none at the cap, none below 85% and no read, dismissible, in the critical banner).
- `go test ./api/internal/server -run TestStorageGrowRoute_Terminating`: pass (review round 1).

---

## Next Steps

- Orchestrator: merge #2790 once approved with CI green.
- The cluster side: set `webhooks.maxWorkspaceStorageGi: 100` in ops-prod to match its LimitRange. Point the disk-guard script at `PATCH /workspaces/:id` instead of hand patches.
- Follow-up candidates:

- The API does not pre-check the StorageClass's `allowVolumeExpansion`. A non-expandable class shows up as `Resizing=False/ResizeRefused` and a Warning event, and is documented.
- The orchestrator's disk-guard script is out of repo. Its hint can now call the PATCH instead of patching by hand.

---

## Files Modified

- `api/internal/services/workspace/storage.go` (new), `storage_test.go` (new), `workspace_service.go`, `resources.go`
- `api/internal/server/router.go`, `router_workspace_storage_test.go` (new)
- `api/internal/interfaces/interfaces.go`, `api/internal/mocks/workspace.go`
- `api/internal/services/database/database.go`, `database_test.go`
- `api/internal/services/services.go`, `api/internal/config/config.go`, `config_test.go`
- `pkg/types/workspace.go`, `pkg/apis/llmsafespaces/v1/workspace_types.go`
- `controller/internal/workspace/pvc_resize.go` (new), `pvc_resize_envtest_test.go` (new), `reconciler.go`
- `controller/internal/webhooks/workspace_webhook.go`, `workspace_storage_grow_only_test.go` (new)
- `helm/templates/configmap-api.yaml`, `helm/values.yaml`, `helm/chart_test.go`
- `.github/workflows/envtest.yml`
- `frontend/src/api/workspaces.ts`, `frontend/src/lib/resourceQuantity.ts` (+test), `frontend/src/components/workspace/DiskRecoveryStrip.tsx` (+test), `WorkspaceResourcesSection.tsx` (+test)
- `docs/operator/storage.md`, `docs/reference/crds.md`, `docs/reference/helm-values.md`, `README-LLM.md`, `sdks/openapi.yaml`
- `worklogs/NNNN_2027-01-01_online-workspace-storage-grow.md` (new)
