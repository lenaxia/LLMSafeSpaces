# Explicit workspace limits: guaranteed + maximum CPU/memory, no hidden 4×

**Status:** implemented (2026-12-27). Story `tsk-sober-steeple-covers`, epic "Workspace memory:
explicit guaranteed/maximum (keep tight packing), build cache off tmpfs, per-workspace sizing".
**Inputs:** settings audit `01-resources.md` (§1.3–1.4, §2.1, §3, §4 fixes 1, 2, 9); owner
decision 2026-12-27; live-deployment note 2026-12-27 (owner DB value `memory = 4Gi`).
**Code anchors verified against `4e1a7aae9` (origin/main, 2026-12-27).**

---

## 1. Problem

Before this change, `workspace.defaultResources.{cpu,memory}` were labeled "Default CPU/memory
**limit**". In fact they were the Kubernetes **request**. The API wrote them to
`spec.resources.{cpu,memory}` (`workspace_service.go:1719-1727`). The pod builder then made the
limit a hidden `burstFactor = 4` (`pod_builder.go:672,698-720`) unless the CR stated
`cpuLimit`/`memoryLimit`, which only kubectl could do. Three consequences:

1. Admins mis-sized pods. Typing "2.0 to cap at 2 cores" produced a 2-core request and an
   8-core limit.
2. The webhook caps (`webhooks.maxWorkspace{CPUMillicores,MemoryMi}`) bounded the request but
   not the derived limit. A 16-core request could burst to 64 cores.
3. The API never received the caps (`controller-deployment.yaml:124-131` only). An
   over-cap default reached the webhook and came back as an opaque 500
   `workspace_creation_failed`.

The owner decision keeps the overcommit, because tight packing of workspaces is the point. It
just makes the overcommit **explicit**.

## 2. Model

Each resource has two numbers, and both are written into every Workspace CR the API creates:

| Setting key | Meaning | Kubernetes field | Schema default |
|---|---|---|---|
| `workspace.defaultResources.memory` | **Guaranteed memory**: what the scheduler packs by | `requests.memory` | `2Gi` |
| `workspace.defaultResources.memoryLimit` | **Maximum memory**: what a workspace can use (OOM above) | `limits.memory` | `16Gi` |
| `workspace.defaultResources.cpu` | **Guaranteed CPU** | `requests.cpu` | `500m` |
| `workspace.defaultResources.cpuLimit` | **Maximum CPU** (throttled above) | `limits.cpu` | `4.0` |

The defaults are sized for the arm64 node group (r7g/r6g/r8g.2xlarge = 8 vCPU / 64 GiB,
llmsafespaces-aws-cdk#24).

- **Packing ratio** = maximum ÷ guaranteed. It is shown in the admin settings UI
  (`ResourcePackingSummary`) and in the per-workspace resize control. The defaults give 8×
  memory and 8× CPU. The owner's live DB value (`memory = 4Gi`) gives 4× memory.
- **Validation** (`pkg/settings/resources.go` `ValidateWorkspaceResources`) has one rule set
  with three call sites:
  - every maximum must be ≥ its guarantee;
  - every value must be ≤ the cluster cap;
  - every value must match the settings pattern.

  The call sites are: (a) admin settings `Set`, which checks the candidate value against the
  other three effective values and returns 422 at save time; (b) `CreateWorkspace` and Refresh
  compute, which return 422 naming the bad default and write nothing; (c) the per-workspace
  resize, which returns 422 naming the field.
- **Controller** (`resourceRequirementsFor`): `requests = spec.{cpu,memory}` and
  `limits = spec.{cpuLimit,memoryLimit}`. `burstFactor` and `multiplyQuantity` are **deleted**.
  If a CR states no limit, the pod runs at `limit == request` (Guaranteed QoS). The only way to
  get such a CR is to create it by hand with kubectl after the migration. The safe reading of
  "no maximum stated" is "no burst above the guarantee", never a hidden multiple. A limit below
  its request can only be reached if the webhook is bypassed; in that case the request is
  clamped down to the limit, because the kubelet would otherwise reject the pod.

## 3. Migration: a one-time controller backfill (chosen)

**The problem.** Every CR the API created before this change has no limit. Without a migration,
the new pod builder would shrink each one to Guaranteed QoS on its next restart. For example,
the owner's 4Gi workspaces would drop from a 16Gi limit to a 4Gi limit.

**The choice.** A one-time backfill, run by the controller
(`controller/internal/workspace/limits_backfill.go`, `LegacyLimitsBackfill`, a leader-elected
`manager.Runnable`). For every CR that lacks `cpuLimit` or `memoryLimit`, it writes the limit
that CR was already running with: 4 × its effective request, clamped to the cluster cap but
never below the request. It also makes a missing request explicit at the CRD default
(500m / 512Mi) that the CR was already receiving. Stated values are never changed. The
sequence is:

1. A first pass at leader start.
2. A **settle window** (5 min). During a Helm upgrade, an old API replica can still create a
   limitless CR after the first pass.
3. A final pass.
4. A completion marker: ConfigMap `llmsafespaces-controller-migrations`, key
   `explicit-workspace-limits`, in the controller namespace.

Later starts read the marker and do nothing.

While the migration is open (`ExplicitLimitsReady` false), the Creating phase never builds a
pod from a CR that still lacks a limit: it writes the same legacy backfill into that CR inline
(`backfillLegacyLimitsInline`, same caps), requeues, and builds the pod from the migrated CR on
the next reconcile. A start therefore never waits for the settle window. (The first cut deferred
the build until the runnable's final pass; CI's skewed-CRD lifecycle test, LC-K1, caught a legacy
CR stuck in `Creating` for the full 5-minute window.) CRs that state limits are never touched,
so new API-created workspaces start immediately. A permanent admission refusal of the inline
write is handled exactly like the runnable's skip (logged; the pod runs at `limit == request`).

The factor 4 survives only as `legacyDerivedLimitFactor`, inside the migration file. It
computes a historical fact (the limit these CRs ran with) and is used nowhere else.

**Why not "missing limit = the instance default limit" in the controller?** That would be a
permanent second limit path. The controller would need the API's setting value, through a new
flag or a read of the settings DB, which is a new cross-service coupling. It would also be
wrong for the owner's fleet: a CR created at 1Gi request ran at 4Gi, and would jump to 16Gi
under that rule. The backfill writes each CR's own previous effective limit into the CR,
where it is visible (`kubectl get workspace -o yaml`), editable (the resize API) and
auditable. After that there is exactly one rule.

**Why the controller, not the API?** The controller already holds update rights on every
Workspace CR. It is the component whose behavior changed. It can also gate its own pod
builds, so no restart can win the race against the backfill.

**Edge cases.**
- If admission permanently refuses a CR's update (Forbidden/Invalid, e.g. a policy tightened
  after creation), the CR is skipped loudly and runs at `limit == request` until an operator
  fixes it. The migration still completes, and the skip is counted in the marker.
- Transient errors retry every 15 s and write no marker.
- Cancellation (leader loss) writes no marker, so the next leader reruns the whole migration.
- Pin tests:
  - `TestLegacyLimitsBackfill_ExistingCRKeepsPreviousEffectiveLimit`: a 4Gi CR is backfilled by
    the runnable, then gets a pod with 4Gi request / 16Gi limit;
  - `TestLegacyLimitsBackfill_StartDuringOpenMigration_BackfillsInlineNoStall`: a 4Gi CR that
    starts while the migration is open is backfilled inline (immediate requeue, no pod from the
    un-migrated CR), then gets 4Gi / 16Gi; `TestBackfillLegacyLimitsInline` pins the error
    handling;
  - `TestBackfilledLegacyResources_ReproducesPreviousEffectiveLimit`;
  - `TestLegacyLimitsBackfill_SettleWindowCatchesRolloutStragglers`;
  - `…MarkerMakesItOneTime`, `…TransientFailureRetriesWithoutMarker`,
    `…PermanentDenialIsSkipped`, `…CancelDuringSettle_NoMarker`.

**Deleting the migration.** Once every deployment has recorded the marker, delete
`limits_backfill.go`, the inline backfill (`phase_creating.go`, `ExplicitLimitsReady`,
`LegacyLimitsCaps`), the RBAC rule
for the marker ConfigMap, and the `SetupControllers` argument. Nothing else references them.

### 3.1 The live deployment (owner DB `memory = 4Gi`)

- **New workspaces.** The DB holds `memory = 4Gi` and no `memoryLimit`. The settings service
  serves the new schema default `16Gi` for the missing key. The API seed inserts it on boot
  (`settings.Seed`, `InsertInstanceSettingIfMissing`) and leaves the saved 4Gi alone. New CRs
  get `500m / 4.0 / 4Gi / 16Gi`, and the pod is 4Gi request / 16Gi limit, exactly what the
  4× derivation produced before. Pinned through the API → CRD → controller contract fixture
  `api-owner-db-4gi-create-resources.json`:
  `TestCreateWorkspace_OwnerDBMemory4Gi_NoSavedLimit` (API leg) and
  `TestE2E_Reconcile_APIOwnerDB4GiFixture_Renders4GiOver16Gi` (controller leg).
- **Existing 4Gi CRs.** The backfill gives them `memoryLimit = 16Gi`, which is their previous
  effective limit (test above).
- **CPU.** Saved CPU stays at the 500m schema default. New CRs get 500m / 4. Legacy CRs keep
  500m / 2000m (their previous 4× limit). Refresh compute moves a legacy workspace to the new
  defaults when its owner chooses.
- **Packing at the owner's values.** 4Gi + 500m packs about 15 workspaces per 8 vCPU / 64 GiB
  node on both axes.

### 3.2 Deployments whose DB was seeded with the old defaults

`settings.Seed` inserts every schema default that is missing. So a deployment that never
customized memory has `memory = "1Gi"` (the old default) stored in the DB, and the DB beats
the schema. Such deployments keep a 1Gi guarantee with the new 16Gi maximum (16×) until an
admin saves a new value; the admin UI shows the ratio. This is the standard precedence rule
(helm > DB > schema), and changing it is out of scope.

If a DB holds a guarantee above the new default maximum (e.g. `memory = 32Gi` with no saved
`memoryLimit`), creates fail with a 422 that names the setting, until the admin raises the
maximum first. That is deliberate: the alternative is silently inventing a limit.

## 4. Caps

`webhooks.maxWorkspace{CPUMillicores,MemoryMi}` (Helm) is now the single source of truth for
both enforcement points:

- **Controller webhook:** `--max-workspace-*` flags (unchanged). It already capped both
  requests and explicit limits (`workspace_webhook.go:513-575`). With no derived limit left,
  those two checks bound the **effective** pod limit. A limitless kubectl CR runs at its
  request, which is capped too.
- **API:** the same values are rendered into the API ConfigMap (`configmap-api.yaml`
  `workspace.maxCPUMillicores` / `maxMemoryMi`, with the same `hasKey` semantics as the
  controller args; if unset, the API defaults to the controller-flag values 16000 / 65536)
  → `config.Workspace.Max*` → `workspace.Config` (create, refresh, resize) and
  `InstanceService.SetResourceCaps` (admin saves). An over-cap value is a 422 naming the field
  and the Helm key. If the webhook still denies a create, Refresh compute or resize (e.g. its
  caps changed before the API's during a rollout), the API returns 422 with the webhook's own
  reason, not 500 (`admissionRefusal`; an RBAC Forbidden of the API's own ServiceAccount stays
  a 500). Admin saves that break a resource rule return 422 with the offending `field`
  (`SetAdminSetting` maps `*settings.ResourceError`; other malformed settings stay 400).
- `0` disables a cap on both sides.

## 5. Per-workspace resize

`GET` / `PATCH /api/v1/workspaces/:id/resources` takes `{cpu?, cpuLimit?, memory?, memoryLimit?}`
or `{resetToDefaults: true}`.

- **Who.** Owner or org admin: `WorkspaceAccessMiddleware` plus `verifyOwner`.
- **Behavior.** Omitted fields keep their value. Gaps in a legacy CR are filled from the
  defaults. The result is validated against the rule set in §2.
- **Effect on the running pod.** The CR is updated in place. The pod is **not** restarted:
  pods are only built in Creating, so the new values apply on the next restart, Refresh
  compute or resume. The API response (`appliesOnRestart: true`) and the UI both say so.
- **Interaction with Refresh compute.** The resize stamps `llmsafespaces.dev/custom-resources`,
  so Refresh compute keeps deliberate values instead of re-applying the defaults.
  `resetToDefaults` clears the marker.
- **Audit.** Every applied resize is audit-logged as `workspace.resources.update`, with
  before/after values and `appliesOnRestart`. It goes to the org domain for org workspaces and
  to the admin domain for personal ones. Refused resizes are not logged as changes.
- **Surfaces.** The SDK OpenAPI spec covers both operations. The UI control is the
  "Resources" section of the workspace settings drawer (kebab → Settings).

## 6. Assumptions (Rule 7)

| Assumption | Validation |
|---|---|
| A spec edit never rebuilds a running pod; only Creating builds pods | `buildPod`'s only call site is `phase_creating.go`; grep shows no spec-hash or generation watch in `controller/internal/workspace` |
| Every pre-change API CR lacks both limits | `applyWorkspaceDefaults` wrote only `CPU`/`Memory` (audit §1.3–1.4; `git show 4e1a7aae9:api/internal/services/workspace/workspace_service.go`) |
| The controller can update every Workspace CR and read/create ConfigMaps in its namespace | The workspace Role grants update on workspaces; this change adds a scoped `get/update` on the marker plus `create` (the same pattern as the agentd-pins grant) |
| The webhook accepts the backfilled values | The values are ≤ caps (clamped) and ≥ request; the format matches the CRD patterns (`NNNNm`, `NNGi/Mi/Ki`), pinned by `TestBackfilledLegacyResources_*` |
| Kubelet memory-pressure eviction ranks pods by usage above request (within a priority) | Kubernetes "Node-pressure Eviction" docs (pod selection: exceeds-requests, then priority, then usage relative to requests). **UNVERIFIED live** (no node-pressure observation) |
