# Worklog: Settings S2 — truthful auto-suspend / TTL settings, apply-defaults, TTL board gate

**Date:** 2026-12-27
**Session:** tsk-gusty-shanty-upholds. Settings audit S2 (`/workspace/settings-audit/00-summary.md` §4 S2; findings F2, F3, F11; detail in 02-lifecycle §1–§2).
**Status:** Complete (PR open; the orchestrator merges)

---

## Objective

1. F2: `workspace.autoSuspend.enabled=false` did nothing. The CR field was `json:"enabled,omitempty"`, so `false` was dropped on the wire, and the CRD's structural `default: true` put it back.
2. F3: the auto-suspend, TTL and CPU/memory defaults were copied into a workspace at create and never again. Admins need an action that applies the current defaults to existing workspaces, and the setting descriptions need to say how the settings behave.
3. F11: TTL deletion removes the PVC with no board check and no Event. Hold it while board work is pending, and make the description say it deletes the volume.

---

## Work Completed

### F2: `enabled:false` survives (born-red at three tiers)
- `pkg/apis/llmsafespaces/v1/workspace_types.go`: `Enabled bool \`json:"enabled"\``. I removed `omitempty` and kept `+kubebuilder:default=true`. The CRD YAML is unchanged, so the CRD-drift and flux-mirror checks still pass.
- Unit pin: `TestWorkspaceAutoSuspend_EnabledFalseIsSerialized` (workspace_types_test.go).
- Envtest (real apiserver, shipped `helm/crds`):
  - `api/internal/services/workspace/autosuspend_envtest_test.go`: `CreateWorkspace` with the setting false, using the production `pkg/kubernetes` client, reads back `enabled:false`. It has an enabled control arm.
  - `controller/internal/workspace/autosuspend_envtest_test.go`: the CR is written through the API's REST client, and the production `handleActive` runs five times past the idle threshold. Result: stays Active. Control arm (enabled) → Suspending. A third test pins that an omitted block still defaults on.
  - Both are wired into `.github/workflows/envtest.yml` as explicit steps, avoiding the #820 drift class.

### F3: admin apply-defaults
- `api/internal/services/workspace/apply_defaults.go`: `ApplyDefaultsToExistingWorkspaces`.
  - It reads the settings snapshot once. Any read error returns 500 before any write; a nil settings service returns 503.
  - It lists the workspaces and skips Terminating, Terminated and deletion-marked ones.
  - Each workspace gets a conflict-retried GET-mutate-UPDATE that stamps autoSuspend, TTL (0 clears an existing TTL) and cpu/memory. A workspace already at the defaults gets no write.
  - Per-workspace failures are collected in the result.
  - It does not touch the storage class (immutable PVC class, F9), restartGeneration (no recycle), securityLevel or maxActiveSessions.
- Route: `POST /api/v1/admin/workspaces/apply-defaults`, behind AuthMiddleware and AdminGuard. It is registered in `registerAdminWorkspaceRoutes`, which also moved the US-44.11 force-abort registration out of `NewRouter` to fix funlen.
  - Handler: `api/internal/handlers/admin_workspace_defaults.go`, with a best-effort `audit_log` row (`admin` / `workspace_apply_defaults`).
  - Wiring: `api/internal/app/admin_workspace_defaults_wiring.go`.
- Documented in openapi (`adminApplyWorkspaceDefaults`) and in the router contract fixture, plus `docs/api/rest.md`.
- Admin UI: an "Existing Workspaces → Apply defaults" section in `AdminSettingsPage`, shown when the Auto-Suspend category exists. It uses the house `useConfirmDialog`, and the dialog note warns that lowering the TTL deletes already-overdue workspaces.
- Schema descriptions for the three keys now include "Default for new workspaces; use Apply defaults for existing ones." The TTL label is now "Delete After Suspend (days)", and its description says it deletes the workspace volume and is held while board work targets the workspace. `SchemaVersion` is 22 (rebased over the #2548 explicit-limits bump to 21), and the canary twins were bumped in lockstep.

### F11: TTL board gate
- `controller/internal/workspace/ttl_board_gate.go` and the hook in `phase_suspend.go`. When the TTL has elapsed, the controller consults `BoardPendingClient`:
  - pending > 0 → defer;
  - source unavailable → defer (fail toward keeping data);
  - empty → proceed and clear the deferral;
  - nil client → the inert seam (pre-fix behaviour).
- A defer records the new `TTLDeletionDeferred` condition and an edge-triggered Warning Event, then requeues every 5m (`ttlBoardDeferRequeue`). Status is written only when it changes.
- The condition is cleared on resume, on proceed, and when the TTL is set to 0.
- Docs: `docs/architecture/lifecycle.md` (TTL paragraph plus an apply-defaults note) and `docs/reference/crds.md`.

### Review round 1 (CHANGES_REQUESTED on d9c9e1bc5)
- **test-integrity:** the apply-defaults audit INSERT had no test. I ported the `admin_session_test.go` sqlmock pattern:
  - `TestAdminApplyDefaults_AuditRowWritten` asserts the exact SQL shape, `admin-1` / `all-workspaces`, and the metadata JSON counts plus the applied snapshot.
  - `_AuditLogFailure_DoesNotFailRequest` checks the request still returns 200.
  - `_NilDB_DoesNotPanic`.
  - `_ServiceError_WritesNoAuditRow`.
  - Mutation check: renaming the action string turns `AuditRowWritten` red.
- **docs-truth:** in `docs/api/rest.md`, the force-abort row said `GET`. It is now `POST` (pre-existing error).
- CI note: the first "Workspace lifecycle (skewed CRD)" run failed in image setup with a GitHub API rate limit (mise python attestation 403). That is infra, not this change, so I re-ran it.

---

### Rebase over #2548 (explicit guaranteed + maximum CPU/memory, schema v21)

#2548 merged first and took `SchemaVersion` 21; this PR now takes 22 (S6 #2581 also claims 22 on its branch — whichever merges second re-bumps). Conflicts in `pkg/settings/schema.go` (bump history: kept #2548's v21 entry, added S2 as v22) and `pkg/types/workspace.go` (kept #2548's `WorkspaceResource*` types next to S2's `ApplyWorkspaceDefaults*` types).

Semantic integration, not just textual: apply-defaults stamped only `cpu`/`memory`, which under the explicit-limits model would (a) leave a backfilled legacy maximum next to a new guarantee (possibly limit < request) and (b) clobber a deliberate per-workspace resize. Apply-defaults now follows the Refresh compute rule exactly:
- reads all four values through `defaultResources` (validated: maximum >= guaranteed, cluster caps); an invalid set refuses the run with the 422 naming the field before any write;
- stamps them together through `mergeResources` (CPU pinning preserved), so a stale maximum alone also counts as a change;
- skips resources on a workspace with `llmsafespaces.dev/custom-resources` (auto-suspend/TTL still applied) and counts it in the new `resourcesKept` result field (also in the audit metadata, OpenAPI and the admin toast);
- `applied` echoes `cpuLimit`/`memoryLimit`.

Tests: `TestApplyDefaults_StaleMaximumAloneIsRestamped`, `_CustomResourcesAreKept`, `_CustomResourcesOnlyIsUnchanged`, `_CPUPinningIsPreserved`, `_InvalidResourceDefaultsRefuseBeforeAnyWrite`; the fleet/envtest pins now assert all four values; admin page test for the kept count.

## Key Decisions

- **Drop `omitempty` rather than switch to `*bool`.** There is one Go writer (`applyWorkspaceDefaults`), nothing else constructs the struct in production code, and no readers change. Writers that omit the block still get the CRD default. A side benefit: every API GET-mutate-UPDATE path, such as refresh-compute, no longer silently flips a kubectl-set `false` back to `true`.
- **Apply-defaults changes the spec only and does not recycle pods.** Auto-suspend and TTL take effect at the next reconcile, which the Update itself triggers. CPU/memory are read only at pod build (`pod_builder.go:688`), so they apply at the next start. A fleet-wide restart would kill in-flight turns.
- **tsk-sober-steeple-covers (#2548, explicit request+limit) is NOT merged** (`git merge-base --is-ancestor c3d4110e7 origin/main` → not an ancestor; PR 2548 is OPEN). Apply-defaults therefore re-stamps today's `defaultResources.cpu/memory`. When #2548 lands, its limit keys need to be added to `workspaceDefaultsSnapshot.stamp`.
- **The TTL gate reuses the idle-veto source and reasons** (`PendingBoardWork` / `SourceUnavailable`), with a separate condition type, so the two surfaces never overwrite each other.
- **cpu/memory descriptions are unchanged here**, because S4 relabels them and that avoids a merge conflict. S4 should mention Apply defaults.

### Rule 7 assumptions (each validated)
1. The CRD is hand-maintained and the drift check is name-set only, so removing `omitempty` needs no YAML change. Verified: `pkg/repolint/crd_drift.go:26-33`, and `make repolint` passes.
2. There is no other production writer of `WorkspaceAutoSuspend`. Verified: `grep -rn "WorkspaceAutoSuspend{"` outside tests finds only `defaults.go:54` (an unused production defaulter) and `workspace_service.go:1744`.
3. The apiserver re-defaults a missing `enabled`. Verified by the envtest born-red run (read back `true` before the fix).
4. No per-workspace request overrides exist for autoSuspend, TTL or resources, so overwriting is safe. Verified: no such fields in `pkg/types` `CreateWorkspaceRequest` or in `buildWorkspaceCRD`.
5. Resources are read only at pod build. Verified: `grep Spec.Resources controller/internal/workspace` → `pod_builder.go:688` only.
6. Settings `Get*` return the schema default with a nil error for unset keys, and an error on a type mismatch. Verified: `instance_service.go:108-118`, and pinned by `TestApplyDefaults_UnreadableSettingFailsBeforeAnyWrite`.
7. gin 1.10 allows a static `/apply-defaults` next to `/:workspaceId/...`. Verified: `TestApplyDefaultsRoute_CoexistsWithAdminSessionRoutes`.
8. The `audit_log` constraint allows domain `admin` with any action. Verified: `api/migrations/000001_initial_schema.up.sql:51-60`.

---

## Blockers

None. Environment notes:
- Arm64 pod. I used the image Go `go1.26.12 linux/arm64` (mise). The envtest binaries are k8s 1.31.0 linux-arm64, from `setup-envtest@release-0.20` into `/workspace/.local/envtest`.
- The shared `/sandbox-cache` tmpfs (GOCACHE + GOTMPDIR, 4G) was 99% full, so I used a private GOCACHE/GOTMPDIR under `/tmp/opencode`.
- `memory.current` was mostly page cache. Before each heavy run I gated on cgroup `anon` < 3e9.

---

## Tests Run

- Born-red before each fix:
  - `TestWorkspaceAutoSuspend_EnabledFalseIsSerialized` FAIL.
  - `TestEnvtestAPIAutoSuspend_DisabledSettingReadsBackFalse` FAIL ("Should be false").
  - `TestEnvtestAutoSuspend_DisabledSurvivesAndNeverIdleSuspends` FAIL.
  - 6 of 9 `TestTTLDeletion_*` FAIL. The 3 that passed (empty board, unwired client, TTL not yet expired) are the arms that preserve the old behaviour.
  - `TestInstanceSettings_AutoSuspendDescriptionsAreTruthful` FAIL.
  - `TestApplyDefaults_*`: build failure (method absent).
- After the fixes:
  - `go test ./pkg/apis/llmsafespaces/v1/ ./pkg/settings/ ./pkg/types/ ./api/internal/services/workspace/ ./controller/internal/workspace/ ./api/internal/server/`: ok.
  - `go test ./api/internal/handlers/ -run 'TestAdmin|TestSettings'`: ok.
  - envtest `-tags envtest`: `TestEnvtestAPIAutoSuspend|TestEnvtestAPIApplyDefaults` (3/3), `TestEnvtestAutoSuspend` (3/3), and the `pkg/apis` `TestEnvtest` set: ok.
- `vitest run src/pages/AdminSettingsPage.test.tsx`: 15/15. `tsc --noEmit` and eslint on the changed files: clean.
- `make repolint`: all checks pass. `golangci-lint run` on the 8 touched packages: 0 issues.

---

## Next Steps

- PR review loop to APPROVED, then stop; the orchestrator merges.
- After #2548 merges: extend `workspaceDefaultsSnapshot` and `stamp` with the explicit limit keys, and add a test.
- S3 owns the timer docs (lifecycle.md steps 1–4) and the veto narrowing. S4 owns the cpu/memory labels.

---

## Files Modified

- pkg/apis/llmsafespaces/v1/workspace_types.go, workspace_types_test.go
- pkg/types/workspace.go
- pkg/settings/schema.go, schema_test.go
- sdks/canary/go/scenarios/s-user-settings/main.go, sdks/canary/python/scenarios/s_user_settings.py, sdks/canary/typescript/scenarios/s-user-settings.ts
- sdks/openapi.yaml, docs/api/rest.md, docs/architecture/lifecycle.md, docs/reference/crds.md
- api/internal/services/workspace/apply_defaults.go (new), apply_defaults_test.go (new), autosuspend_envtest_test.go (new)
- api/internal/handlers/admin_workspace_defaults.go (new), admin_workspace_defaults_test.go (new)
- api/internal/server/router.go, router_openapi_contract_test.go, router_admin_workspace_defaults_test.go (new)
- api/internal/app/app.go, admin_workspace_defaults_wiring.go (new)
- controller/internal/workspace/phase_suspend.go, constants.go, ttl_board_gate.go (new), ttl_board_gate_test.go (new), autosuspend_envtest_test.go (new)
- frontend/src/api/settings.ts, frontend/src/pages/AdminSettingsPage.tsx, AdminSettingsPage.test.tsx
- .github/workflows/envtest.yml
- worklogs/NNNN_2026-12-27_settings-s2-autosuspend-truthful.md
