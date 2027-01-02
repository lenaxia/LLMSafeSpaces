# Worklog: Explicit workspace limits (guaranteed + maximum CPU/memory)

**Date:** 2026-12-27
**Session:** tsk-sober-steeple-covers — replace the hidden 4× derived pod limit with explicit guaranteed/maximum settings, a one-time legacy-limits backfill, API-side caps, and a per-workspace resize API + UI.
**Status:** Complete (PR open for review)

---

## Objective

Implement the owner decision of 2026-12-27. Overcommit stays, but it becomes explicit:
- guaranteed (request) memory 2Gi, maximum (limit) memory 16Gi;
- guaranteed CPU 500m, maximum CPU 4.

The work covers settings, the create path, the controller, a migration, the caps, a
per-workspace resize, and docs. Inputs: settings audit `01-resources.md` and the owner's
live-deployment note (DB `memory = 4Gi` must keep rendering 4Gi / 16Gi).

---

## Work Completed

### Settings (`pkg/settings`)
- `workspace.defaultResources.{cpu,memory}` are relabeled "Guaranteed CPU/memory". The new
  keys `…cpuLimit` / `…memoryLimit` are "Maximum CPU/memory", with defaults 500m / 4.0 /
  2Gi / 16Gi.
- `SchemaVersion` goes from 20 to 21 (rebased over main's 18 triggers.maxPerOrg, 19 S7 and 20 harness.enabled bumps), with the three canary twins updated.
- `resources.go` `ValidateWorkspaceResources` enforces:
  - maximum ≥ guaranteed;
  - values ≤ the cluster caps;
  - values match the settings pattern.
- `InstanceService.Set` validates the candidate value against the other three effective
  values and rejects with 422. `SetResourceCaps` receives the caps.

### API (`api/internal/services/workspace`, `server`, `config`, `app`)
- `applyWorkspaceDefaults` writes all four values into every new CR. A bad default is a 422
  naming the setting, not a 500.
- `config.Workspace.Max{CPUMillicores,MemoryMi}` come from `configmap-api.yaml`, rendered
  from the same `webhooks.maxWorkspace*` values (and the same `hasKey` semantics) as the
  controller args.
- `GET` / `PATCH /api/v1/workspaces/:id/resources` (`resources.go`): owner or admin only,
  bounded by the caps, applied on the next restart (`appliesOnRestart: true`), audit-logged
  as `workspace.resources.update`. It stamps `llmsafespaces.dev/custom-resources` so Refresh
  compute keeps the values; `resetToDefaults` clears the stamp. A webhook denial maps to
  422.
- `sdks/openapi.yaml` covers both operations.

### Controller
- `burstFactor` and `multiplyQuantity` are deleted. The rule is now `limits =
  spec.{cpuLimit,memoryLimit}`; a missing limit means `limit == request`.
- `limits_backfill.go`: a one-time, leader-elected backfill. It writes 4 × the effective
  request, clamped to the caps, into every limitless CR. It has a 5-min settle window, then a
  final pass, then the marker ConfigMap `llmsafespaces-controller-migrations`. The
  Creating-phase gate defers pod builds for limitless CRs until the migration completes.
- RBAC is scoped to the marker ConfigMap.

### Frontend
- `ResourcePackingSummary`: the admin settings show both values plus the packing ratio.
- `WorkspaceResourcesSection` in the workspace settings drawer is the resize control. It
  shows the caps and the ratio, and says "applies on next restart".

### Docs
- Design note `design/1523_2026-12-27_explicit-workspace-limits.md`.
- `docs/operator/workspace-sizing.md`: packing ratio and eviction order.
- README-LLM.md Storage Settings section and `docs/operator/storage.md`.

---

## Key Decisions

- **Migration = one-time controller backfill**, not "missing limit = instance default
  limit". The rationale is in design §3:
  - no permanent second limit path;
  - no new controller → settings-DB coupling;
  - each CR keeps its *own* previous effective limit (a 1Gi legacy CR stays at 4Gi; it does
    not jump to 16Gi).
- **Owner DB `memory = 4Gi`.** The new `memoryLimit` schema default of 16Gi applies because
  no limit is saved, so new CRs get 4Gi / 16Gi. The backfill gives existing 4Gi CRs 16Gi.
  Both are pinned with tests.
- **The integration test is split across two packages** joined by a shared contract fixture
  (`pkg/apis/llmsafespaces/v1/testdata/contracts/*.json`). Go's `internal/` rule stops one
  test from importing both `api/internal/...` and `controller/internal/...`. The API test
  asserts the CR it writes equals the fixture. The controller test reconciles that fixture
  into a pod.

---

## Blockers

None.

---

## Tests Run

- Toolchain: image Go `/usr/local/share/mise/installs/go/1.26.6` (arm64) with
  `GOTOOLCHAIN=go1.26.12`, which auto-fetched `go1.26.12.linux-arm64`. The x86-64
  `/workspace/.local/toolchains/go1.26.12` was not used. `GOCACHE` was disk-backed under
  `/tmp/opencode`.
- `go build` of `pkg/settings`, `pkg/types`, `pkg/apis/...`, `api/...` and `controller/...`
  passed.
- `go test -count=1` of `./pkg/settings/`, `./api/internal/config/`,
  `./api/internal/services/workspace/`, `./pkg/apis/llmsafespaces/v1/`,
  `./controller/internal/workspace/`, `./api/internal/server/`, `./helm/` and
  `./controller/internal/webhooks/` all passed.
- `npx vitest run` of SettingsForm, WorkspaceSettingsDrawer, WorkspaceResourcesSection,
  resourceQuantity and settingsNormalize: 83/83 passed.

---

## Salvage pass (2026-12-27, tsk-remote-vestibule-indicates)

The first worker was stopped by the board wedge detector after pushing. This pass took PR #2548
through CI and review:

- **CI root cause (Workspace lifecycle, LC-K1).** A legacy (limitless) CR created right after
  a fresh controller start sat in `Creating` for the whole 5-minute settle window: the
  Creating-phase gate deferred the pod build until the runnable's final pass. Fix: the gate is
  now an inline backfill (`backfillLegacyLimitsInline`): while the migration is open, the
  reconciler writes the same legacy limits (same caps) into the CR, requeues immediately, and
  builds the pod from the migrated CR. Same semantics, no stall. Pinned by
  `TestLegacyLimitsBackfill_StartDuringOpenMigration_BackfillsInlineNoStall` and
  `TestBackfillLegacyLimitsInline`.
- **CI (Shipped-default posture gate).** Infra: GitHub API rate limit (403) while mise verified
  attestations in the `runtimes/base` image build. Not caused by this diff; re-run.
- **Review finding `webhook-denial-500-create-refresh`.** `CreateWorkspace` and
  `RefreshWorkspaceCompute` now map an admission-webhook Forbidden / schema Invalid to 422
  through one helper (`admissionRefusal`), shared with resize. An RBAC Forbidden of the API's
  own ServiceAccount stays a 500 on all three paths.
- **Review finding `admin-save-422-claim`.** `SetAdminSetting` now returns 422 with `field` for
  a `*settings.ResourceError` (maximum below guarantee, over cap). Malformed values stay 400.
  The operator guide, README-LLM.md, the design note and the OpenAPI spec say so.

Go used: the image's arm64 Go 1.26.6 with `GOTOOLCHAIN=go1.26.12` (auto-downloaded arm64
toolchain), because the persistent `/workspace/.local` Go 1.26.12 is an x86-64 build.

---

## Next Steps

- After the automated review is APPROVED, the orchestrator merges.
- Once every deployment has recorded the `explicit-workspace-limits` marker, delete
  `controller/internal/workspace/limits_backfill.go`, the `ExplicitLimitsReady` inline backfill in
  `phase_creating.go`, the marker RBAC rule in `helm/templates/rbac.yaml`, and the
  `SetupControllers` `legacyLimits` argument.

---

## Files Modified

See the PR file list (44 modified and 17 new files). The main ones:
- `pkg/settings/{schema,resources,instance_service,registry,normalize}.go`
- `api/internal/services/workspace/{workspace_service,resources}.go`
- `api/internal/server/router.go`
- `api/internal/config/config.go`
- `controller/internal/workspace/{pod_builder,limits_backfill,phase_creating,reconciler}.go`
- `controller/main.go`
- `helm/templates/{configmap-api,rbac}.yaml`
- `sdks/openapi.yaml`
- `frontend/src/components/{settings,workspace}/*`
- `frontend/src/lib/resourceQuantity.ts`
- the design note and docs listed above.
