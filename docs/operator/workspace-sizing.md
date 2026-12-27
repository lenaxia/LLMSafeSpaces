# Workspace sizing: guaranteed vs. maximum CPU and memory

Every workspace states two numbers for each of CPU and memory:

| | Setting key | Kubernetes field | Default | What it means |
|---|---|---|---|---|
| **Guaranteed memory** | `workspace.defaultResources.memory` | `requests.memory` | `2Gi` | What the scheduler packs by. The workspace always gets at least this much. |
| **Maximum memory** | `workspace.defaultResources.memoryLimit` | `limits.memory` | `16Gi` | The most a workspace can use. Above it, the kernel OOM-kills the process. |
| **Guaranteed CPU** | `workspace.defaultResources.cpu` | `requests.cpu` | `500m` | What the scheduler packs by. |
| **Maximum CPU** | `workspace.defaultResources.cpuLimit` | `limits.cpu` | `4.0` | The most a workspace can use. Above it, the workspace is throttled, not killed. |

The API writes all four values into every new Workspace resource, so there is no hidden
multiplier. Before explicit limits (design `NNNN_2026-12-27_explicit-workspace-limits`), the
controller silently set every limit to 4× the request. Existing workspaces were migrated once,
on the first controller start of this version, to the limit they were already running with.
See [Upgrading](#upgrading-from-the-derived-4-limit).

Change the defaults in **Admin → Settings → Workspace**. That page shows all four values and
the derived **packing ratio**. Changes apply to **new** workspaces. An existing workspace
adopts the new defaults when its owner runs **Refresh compute**, unless it was resized
individually (see [Per-workspace resize](#per-workspace-resize)).

```bash
curl -X PUT "$API/api/v1/admin/settings/workspace.defaultResources.memoryLimit" \
  -H "Authorization: Bearer $ADMIN_TOKEN" -H "Content-Type: application/json" \
  -d '{"value":"16Gi"}'
```

Validation runs at save time. These two rules return 422 with the offending `field`:

- A maximum must be ≥ its guarantee. To raise the guarantee above the current maximum, raise
  the maximum first. To lower the maximum below the current guarantee, lower the guarantee
  first.
- No value may exceed the cluster caps (see [Caps](#caps)).

A malformed value returns 400, like any other setting: CPU must be written as millicores
(`500m`) or decimal cores (`1.0`, `4.0`), and a plain integer (`4`) is rejected. Memory must
be an integer followed by `Ki`, `Mi` or `Gi`.

---

## Packing ratio and overcommit

**Packing ratio = maximum ÷ guaranteed.** The scheduler places pods using **guaranteed**
values only. A node therefore holds roughly `allocatable ÷ guaranteed` workspaces, and their
combined maximums can exceed the node many times over. That overcommit is deliberate: most
workspaces are idle most of the time, and tight packing is the point.

Worked example on the arm64 node group (r7g/r6g/r8g.2xlarge: 8 vCPU / 64 GiB, roughly
7.9 cores / ~57 GiB allocatable):

| Guaranteed / maximum | Workspaces per node, memory axis | Workspaces per node, CPU axis | Binding axis | Packing ratio (mem / cpu) |
|---|---|---|---|---|
| 2Gi / 16Gi, 500m / 4 (schema defaults) | ~28 | ~15 | CPU, ~15 | 8× / 8× |
| 4Gi / 16Gi, 500m / 4 | ~14 | ~15 | both, ~14–15 | 4× / 8× |
| 4Gi / 4Gi, 1.0 / 1.0 (Guaranteed QoS) | ~14 | ~7 | CPU, ~7 | 1× / 1× (no overcommit) |

Workspace init and sidecar containers set no requests, so they add nothing to packing. Pods
per node are also bounded by the node's max-pods value (ENI-limited on EKS).

Two things to keep in mind when you choose the ratio:

- **CPU overcommit is cheap.** CPU is compressible. When the node is saturated, workspaces are
  throttled in proportion to their guaranteed CPU. Nothing is killed.
- **Memory overcommit is a bet.** Memory is not compressible. If enough workspaces burst at
  once, the node runs out of memory and the kubelet starts evicting pods (next section).

## Eviction under node memory pressure

When a node crosses its memory-pressure eviction threshold, the kubelet evicts pods in this
order (Kubernetes "Node-pressure Eviction"):

1. Pods whose memory usage **exceeds their guaranteed memory** (request) go first.
2. Among those, lower **priority** goes first.
3. Within a priority, the pod **furthest above its guaranteed memory** goes first.

So the workspace that bursts the most above its guarantee is the first to lose its pod. Its
files survive on the PVC, but in-flight agent turns do not. A workspace that stays within its
guaranteed memory is not evicted for memory pressure (unless system daemons alone exhaust
the node).

The build-cache tmpfs at `/sandbox-cache` counts as memory usage: its pages are charged to
the container's memory cgroup. Its size limit is `min(maximum memory ÷ 4, 8Gi)` (see
[Storage → build cache](storage.md#the-build-cache-tmpfs-emptydir-1758-2420)). With the
defaults (2Gi guaranteed / 16Gi maximum), the cache can hold 4Gi, so a full cache alone puts
a workspace 2Gi above its guarantee. That is the first thing pressure eviction looks at.
Raise the guarantee, or lower `controller.workspaceBuildCacheSizeLimit`, if Go-heavy
workspaces get evicted on busy nodes.

Rules of thumb:

- If nodes rarely approach memory pressure, a high memory ratio (8×) packs the most workspaces.
- If you see `Evicted` pods with reason `The node was low on resource: memory`, lower the
  memory ratio, either by raising the guarantee or by lowering the maximum. Or add nodes.
- For workloads that must never be evicted for memory pressure, use a 1× memory ratio
  (guaranteed = maximum). That is Guaranteed QoS when CPU is also 1×.

## Caps

The admission webhook and the API enforce one shared ceiling, set by Helm:

```yaml
webhooks:
  maxWorkspaceCPUMillicores: 16000   # 16 cores: caps guaranteed AND maximum CPU
  maxWorkspaceMemoryMi: 65536        # 64 GiB: caps guaranteed AND maximum memory
```

- **Where it is enforced.** The controller's webhook enforces the caps on every Workspace
  write, including `kubectl apply`. The same values are rendered into the API ConfigMap
  (`workspace.maxCPUMillicores` / `workspace.maxMemoryMi`).
- **What the API does with them.** It rejects workspace creation, Refresh compute,
  per-workspace resizes and admin settings saves above a cap with a 422 that names the field,
  instead of an opaque webhook denial.
- **What they bound.** No limit is derived any more, so the caps bound the **effective** pod
  limit.
- **Disabling.** Set `0` to disable a cap on both sides.

Set the caps to what one node can actually hold (for an 8 vCPU / 64 GiB node, about 7 cores /
56 GiB). A maximum larger than a node can never be used, and a guarantee larger than a node
leaves the pod `Pending`.

## Per-workspace resize

The owner of a workspace (or an org admin for org workspaces) can give that one workspace
different values:

- **UI:** in the workspace menu, open **Settings → Resources**.
- **API:** `PATCH /api/v1/workspaces/{id}/resources` with any of
  `{"memory","memoryLimit","cpu","cpuLimit"}`, or `{"resetToDefaults": true}`.

```bash
curl -X PATCH "$API/api/v1/workspaces/$WS/resources" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"memory":"8Gi","memoryLimit":"32Gi"}'
```

- **Validation.** The same rules apply as for the admin defaults: maximum ≥ guarantee, every
  value within the caps, otherwise 422.
- **When it takes effect.** On the **next restart**. The running pod is not restarted. Restart,
  Refresh compute or resume (after a suspend) rebuilds the pod with the new values.
- **Refresh compute.** It keeps per-workspace values. Reset to defaults to track the instance
  defaults again.
- **Audit.** Every resize is recorded in the audit log as `workspace.resources.update`, with
  the before/after values. Org workspaces go to the org audit log; personal ones go to the
  platform-admin audit log.

## Upgrading from the derived 4× limit

On the first leader start of a controller with explicit limits:

1. **Backfill.** Every existing Workspace that has no `cpuLimit`/`memoryLimit` gets the limit
   it was already running with: 4 × its request, clamped to the caps. For example, a workspace
   created at a 4Gi request keeps its 16Gi maximum.
2. **Starts during the backfill.** The backfill stays open for a first pass, a 5-minute settle
   window for API replicas still rolling, and a final pass. A workspace without limits that
   starts in that window is backfilled on the spot by the controller before its pod is built,
   so it never starts with a smaller limit and never waits for the window. Workspaces that
   state their limits start normally.
3. **Completion.** The controller records completion in the ConfigMap
   `llmsafespaces-controller-migrations` (key `explicit-workspace-limits`, e.g.
   `done 2026-12-27T… migrated=42 skipped=0`) and never runs the backfill again.
4. **Skips.** A workspace whose update the cluster refuses is skipped, with a log line
   `explicit-limits backfill refused for workspace`. It runs at limit = request until fixed:
   resize it, or run Refresh compute.

Admin settings keep their saved values. If your DB has a saved guarantee (e.g.
`memory = 4Gi`) and no saved maximum, the new default maximum (`16Gi`) applies, so new
workspaces get 4Gi / 16Gi, the same as before. If your saved guarantee is larger than the new
default maximum, creates fail with a 422 naming the setting until you save a larger maximum.

## Related

- [Storage](storage.md): PVC sizing and the build-cache tmpfs
- [Configuration](configuration.md): instance settings and Helm overrides
- [Multi-tenant isolation](multi-tenant.md): per-tenant quotas, which sum **guaranteed** values
