# Storage

This page covers how LLMSafeSpaces uses storage: the PVC layout mounted into every workspace pod, how to select and size a StorageClass, the tmpfs-backed emptyDir volumes used for credentials and runtime config, and why the chart deliberately does not set `ephemeral-storage` limits on workspace pods.

## On this page

- [Volume layout at a glance](#volume-layout-at-a-glance)
- [PVC-backed mounts](#pvc-backed-mounts)
- [tmpfs emptyDir mounts](#tmpfs-emptydir-mounts)
- [The build cache: on the workspace PVC](#the-build-cache-on-the-workspace-pvc)
- [StorageClass selection](#storageclass-selection)
- [Sizing](#sizing)
- [Backup and recovery](#backup-and-recovery)
- [The storage-settings trace](#the-storage-settings-trace)
- [Why ephemeral-storage limits are not set](#why-ephemeral-storage-limits-are-not-set)
- [cgroup v2 requirement](#cgroup-v2-requirement)

---

## Volume layout at a glance

Every workspace pod has five volume mounts. Three are PVC-backed (persist across suspend/resume), and two are small fixed-size tmpfs-backed emptyDir credential surfaces (wiped on pod death). This split is deliberate: it keeps plaintext credentials off the PVC at rest and keeps user data durable. The Go build cache lives on the PVC with an in-pod size bound (see [The build cache](#the-build-cache-on-the-workspace-pvc)).

| Mount | Type | Persists? | Purpose |
|---|---|---|---|
| `/workspace` | PVC (`subPath: workspace`) | **Yes** | User workspace data, `opencode.db`, `auth.json` (symlink) |
| `/home/sandbox` | PVC (`subPath: home`) | **Yes** | SSH keys (symlink target), secrets base dir, enricher cache, tool caches, `GOCACHE` (`.cache/go-build`) |
| `/tmp` | PVC (`subPath: tmp`) | **Yes** | init scripts, package caches, `GOTMPDIR` |
| `/sandbox-cfg` | emptyDir (`Medium: Memory`, 32Mi) | No | `secrets.json`, `workspace-config.json`, bootstrap password |
| `/sandbox-runtime` | emptyDir (`Medium: Memory`, 96Mi, RW) | No | `agent-config.json`, `secrets-env`, `admin-prompt.md`, symlink targets |

```mermaid
graph LR
    PVC["PVC<br/>(one per Workspace)"] --> WS["/workspace<br/>(subPath: workspace)"]
    PVC --> HOME["/home/sandbox<br/>(subPath: home)"]
    PVC --> TMP["/tmp<br/>(subPath: tmp)"]
    MEM["tmpfs emptyDir<br/>(RAM, wiped on death)"] --> CFG["/sandbox-cfg<br/>(32Mi, read-only on main)"]
    MEM --> RT["/sandbox-runtime<br/>(96Mi, RW)"]
    RT -.->|"symlinks"| HOME
    RT -.->|"symlinks"| WS
```

---

## PVC-backed mounts

A single PVC is created per Workspace CRD. The three PVC-backed paths are `subPath` mounts into that one PVC, so they share the PVC's capacity and StorageClass but are isolated directory-wise.

### `/workspace`

The primary user filesystem. Contains:

- Project files (the agent's working directory).
- `opencode.db` — opencode's session/message database.
- `/workspace/.local/opencode/` — opencode state. `XDG_DATA_HOME=/workspace/.local` is set so this path is a symlink to tmpfs at runtime (see below).

Because `/workspace` is PVC-backed, **agent session history survives suspend/resume**. Suspending a workspace deletes the pod but retains the PVC; activating re-creates the pod, which reattaches to the existing PVC.

### `/home/sandbox`

Persistent home-directory content that should survive restarts:

- `.ssh/` — SSH keys (these are symlink targets pointing into `/sandbox-runtime/rt/*`, created by the init container).
- Secrets base directory.
- Enricher cache, tool caches (mise, npm, pip, etc.).

### `/tmp`

Used for init scripts and package caches. Note: `agent-config.json` and `secrets-env` were **moved off `/tmp`** to `/sandbox-runtime` (tmpfs) — both for at-rest data isolation and because the `credential-setup` init container's `/tmp` is read-only (`ReadOnlyRootFilesystem` with no writable emptyDir mounted). `GOTMPDIR=/tmp`: the Go tool's per-build work dirs (`/tmp/go-build*`) land here and are removed by the go command when the build ends (stale corpses are the disk-recovery `tmp-build-residue` class).

---

## tmpfs emptyDir mounts

The two tmpfs-backed emptyDir volumes are the security-critical part of the layout. They hold plaintext credentials at runtime but are **wiped on pod death** — the PVC retains only dangling symlinks, no plaintext bytes.

### `/sandbox-cfg` (32Mi, read-only on main container)

Written by init containers, read-only in the main container. Contains:

- `secrets.json` — the base credential set (server-KEK credentials).
- `workspace-config.json` — workspace configuration (default model, etc.).
- `password` — the opencode basic-auth password for this workspace (from bootstrap).

### `/sandbox-runtime` (96Mi, read-write)

The runtime working area. Contains:

- `agent-config.json` — the file opencode reads for provider credentials. Written atomically by `AgentConfigWriter.Rebuild()` (temp-file + `os.Rename`).
- `secrets-env` — environment variables for env-secret-type credentials.
- `admin-prompt.md` — the merged platform→org→role→user system prompt.
- `rt/*` — symlink targets for `$HOME`-relative credential paths (`.ssh`, `.secrets`, `.git-credentials`, `auth.json`).

The symlink architecture is key: `$HOME`-relative credential paths are symlinks created by the init container pointing into `/sandbox-runtime/rt/*`. On pod death, tmpfs is wiped and the PVC retains only dangling symlinks.

??? info "Container-restart re-materialization (US-70.5)"
    User-DEK credentials (env-secrets like `GH_TOKEN`, SSH keys, user LLM providers) survive a main-container restart because every resync-applied revision is persisted verbatim to the batch file (`/sandbox-cfg/secrets.json`, an emptyDir that survives container restarts and is wiped on pod death); the next boot's materialize re-applies it. The old reload-replay cache (`last-reload-secrets.json`) was demolished.

---

## The build cache: on the workspace PVC

The pod env sets `GOCACHE=/home/sandbox/.cache/go-build` (the `home` subPath) and `GOTMPDIR=/tmp` (the `tmp` subPath). Both are on the workspace PVC, so a warm cache survives suspend/resume, and the cache uses neither node ephemeral storage nor memory. Both directories are mounted on every container that runs platform tooling: the main container and the `workspace-setup` init. The init gets the `home` subPath for this, because its read-only root filesystem would otherwise fail every `go install`.

**Size bound.** Go trims its cache by age only (entries unused for 5 days). Left alone, the cache can fill the PVC: #1744/#1758 measured 55%→93% in minutes under five concurrent Go lanes, about 5G/hour of regrowth, and the PVC is never resized. agentd therefore runs a size-based trimmer (`pkg/gocachetrim`, `cmd/workspace-agentd/gocache_trim.go`) every 10 minutes. It runs in the single-container agentd, or in the uid-1000 supervisor in sidecar mode. When the cache is over `min(PVC size ÷ 5, 8Gi)` (3Gi on the default 15Gi PVC), it deletes the least recently used entry files until the cache is at 3/4 of that cap. Safety rules:

- It only trims a directory that contains the go command's own cache `README`.
- It only deletes regular files named like Go cache entries.
- It never deletes an entry used in the last 2 hours. Go refreshes an entry's mtime on use only when the mtime is more than 1h old, so this protects files that a running build has already looked up.

A missing entry is a cache miss, so the worst case is a rebuild. While the whole cache is younger than 2h, it can stay above the cap. The disk-pressure prompt injection (README-LLM.md, "Disk-pressure prompt injection") covers that window: both tiers name `go clean -cache` as safe. The `go-build-cache` disk-recovery class is the full reclaim when the disk is under pressure.

**Mixed architectures.** A workspace PVC can be reattached on an arm64 node after running on amd64. GOOS, GOARCH and the toolchain version are inputs to every Go action ID, so builds for different architectures never share or overwrite each other's entries. The old architecture's entries go unused and are the first ones the size bound removes.

!!! note "History: #1758 → #2420 → PVC"
    #1758 moved the cache to a **disk-backed** emptyDir (`/sandbox-cache`, 8Gi `SizeLimit`) to stop the PVC fill. #2420 measured that shape killing pods mid-turn in two ways. First, kubelet's per-volume ephemeral-storage eviction when `GOCACHE` crossed the `SizeLimit`. Second, node-disk consumption that fed node-pressure eviction. #2420 moved the volume to `Medium: Memory` with a `min(memoryLimit/4, 8Gi)` bound. tmpfs pages are charged to the pod's memory cgroup and are never reclaimed while the files exist. One live workspace measured 855 MB of shmem. A warm cache therefore kept the pod above its memory request, which made it a preferred victim of node-pressure eviction, and builds hit `ENOSPC` at limit/4. The PVC removes all of these problems. It is not ephemeral storage, so there is no per-volume eviction and no node-disk use. It is not memory, so nothing is charged to the cgroup. The size concern that #1758 handled with a volume bound is now handled by the in-pod trimmer above. The `controller.workspaceBuildCacheSizeLimit` value and the `--workspace-build-cache-size-limit` flag have been removed. Pins: `TestPin_BC_GoBuildCacheOnWorkspacePVC`, `TestPin_BC_NoWorkloadSizedMemoryVolume`, `TestEnvtestBuildCache_RenderedPodCacheOnPVC`, `pkg/gocachetrim` tests.

Notes:

- **GOPATH stays on the PVC** (`/workspace/.local/share/go`): the module cache is re-downloadable but network-expensive and valuable across suspend/resume; the disk-recovery lever covers it under pressure.
- npm/pip/playwright caches live under their `$HOME` conventions on the PVC; the disk-recovery allowlist (#1753) is the sweep for those.

---

## Platform-delivered volumes (agentd / opencode overlays)

Besides the six mounts above, every workspace pod carries read-only
**image volumes** delivering platform binaries on platform cadence:
`/agentd` (always, #863) and `/opencode` (design 0053 §4.2) — digest-
pinned, never PVC-backed, wiped with the pod. They are invisible to user
data sizing and are NOT part of the storage layout's persistence
contract. Their upgrade behavior is a POLICY, not a side effect: under
the default `agentdDelivery.updatePolicy: OnRefresh` (#1746) a digest
bump never rolls running pods — the desired digest is recorded on the
Workspace status (`agentdPendingDigest`) and applies at the next natural
pod recreation. See [agentd-delivery.md](agentd-delivery.md) for the
policy matrix, the `forceRoll` escape hatch, and the N-1 seam-compat
discipline.

---

## StorageClass selection

### How the StorageClass is chosen

The StorageClass for a workspace PVC is resolved in this order:

1. **Workspace request** — if the create-workspace API call includes `storageClass`, that wins (subject to the webhook allow-list, see below). When the class is pinned via Helm, a request naming a different class is rejected with 422.
2. **`workspace.defaultStorageClass` setting** — the instance setting (Tier 1 if pinned via Helm, Tier 2 if admin-mutable).
3. **Cluster default StorageClass** — Kubernetes falls back to the StorageClass annotated `is-default-class`.

### Pinning the default via Helm

```yaml
workspace:
  defaultStorageClass: longhorn-2r
```

When non-empty, this promotes `workspace.defaultStorageClass` to Tier 1 (read-only in the admin UI) and enforces it: `POST /workspaces` with a different `storageClass` returns 422, and an unset `webhooks.allowedStorageClassNames` renders as `[<pinned class>]`. When empty (the default), the setting stays admin-mutable, and saving a class that does not exist in the cluster returns 422 ("StorageClass not found"). Refresh compute never changes an existing workspace's class. See [Configuration](configuration.md#helm-overrides-for-settings).

### Restricting allowed StorageClasses

The validating webhook can constrain which StorageClass names a workspace may request:

```yaml
webhooks:
  allowedStorageClassNames: []   # empty = any allowed
```

When non-empty, `spec.storage.storageClassName` must be one of these names on create, and on an update that changes it. An existing workspace whose class is unchanged is grandfathered, because a PVC's class is immutable. When this list is unset and `workspace.defaultStorageClass` is pinned, the chart renders it to the pinned class. An explicit list must include the pin, or `helm template` fails. This is defense-in-depth for clusters where users have direct `kubectl` access.

### Longhorn vs cloud-provider CSI

| StorageClass | Best for | Considerations |
|---|---|---|
| **Longhorn** (2-replica) | Homelab, single-cluster, cost-sensitive | Lower durability than cloud CSI; 2-replica is the minimum for non-data-loss on single-node failure. Set `workspace.defaultStorageClass` to your Longhorn class. |
| **Cloud CSI** (EBS, PD, Azure Disk) | Production, durability-critical | Higher durability, snapshots, often faster. RWO (single-node-attach) is correct — workspaces are one-pod-per-PVC. |
| **Cloud file CSI** (EFS, Filestore, Azure Files) | Shared access, cross-AZ attach | RWX works but is more expensive and slower for single-pod workloads. Use only if you have a specific reason. |
| **Local PV** | Performance-critical, ephemeral | No replication — node failure loses the PVC. Use only for throwaway workspaces with explicit user expectation. |

!!! tip "Mount options"
    The `/workspace` PVC mount lacks `nosuid`/`nodev` mount options (gap G23, accepted risk). If your StorageClass supports `mountOptions`, add `nosuid,nodev` there for defense-in-depth. This is mitigated at the pod level by `runAsNonRoot` + `NoNewPrivs` + cap-drop `ALL`.

```yaml
# Example: Longhorn StorageClass with hardening mount options
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata:
  name: longhorn-2r
provisioner: driver.longhorn.io
parameters:
  numberOfReplicas: "2"
  staleReplicaTimeout: "30"
reclaimPolicy: Retain
mountOptions:
  - nosuid
  - nodev
```

---

## Sizing

### Default size

The default workspace storage size is the `workspace.defaultStorageSize` instance setting (schema default `15Gi`). Operators can change it at runtime via the admin settings API; it affects only **new** workspaces.

```bash
curl -X PUT "$API/api/v1/admin/settings/workspace.defaultStorageSize" \
  -H "Authorization: Bearer $ADMIN_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"value":"20Gi"}'
```

### Hard ceiling

The maximum requested workspace storage is capped at the admission layer by `webhooks.maxWorkspaceStorageGi` (default `1024 Gi`). This applies to all paths including direct `kubectl apply`. Storage requests above this are rejected at admission. The CRD pattern (`^[0-9]+(Gi|Mi)$`) already enforces the shape; this enforces the magnitude.

```yaml
webhooks:
  maxWorkspaceStorageGi: 1024
```

The API applies the same cap, lowered to the workspace namespace's PersistentVolumeClaim `LimitRange` max when one exists. It reads the `LimitRange` on every request, so the effective cap is:

```
effective cap = min(webhooks.maxWorkspaceStorageGi, LimitRange[type=PersistentVolumeClaim].max.storage)
```

A create or a grow above the effective cap gets a 422 `storage_exceeds_cap` that names the binding cap (for example `exceeds the namespace LimitRange "workspace-limits" max (100Gi)`). The request is never accepted only to fail later at PVC admission. Set `webhooks.maxWorkspaceStorageGi` to the LimitRange max (for example `100` when the LimitRange forbids PVCs over 100Gi) so the admission webhook agrees for direct `kubectl` writes too. If a grow can't read the LimitRange, the API answers 503 `storage_cap_unavailable`. A create in the same situation fails open to the platform cap, the same posture as the create-time container LimitRange pre-check.

### Growing a workspace (online PVC expansion)

Changing `defaultStorageSize` does not affect existing PVCs. To grow one workspace, the owner (or an org admin) sends:

```bash
curl -X PATCH "$API/api/v1/workspaces/$WS" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"storageSize":"60Gi"}'
```

The same control is in the UI under the workspace kebab → **Settings → Resources → Disk size**. From about 85% disk usage, when the workspace is below the effective cap, the chat header shows a one-line hint pointing there.

- **Grow-only.** A smaller size gets a 422 `storage_shrink_refused`. The same size is a no-op that still re-syncs the stored size. The admission webhook also denies any UPDATE that lowers `spec.storage.size`.
- **What is written.** The Workspace CR `spec.storage.size` and the `workspaces.storage_size` column (which metering reads), audit-logged as `workspace.storage.update`.
- **The controller.** On each reconcile (any phase after Pending, Suspended included) it compares `spec.storage.size` with the PVC's `spec.resources.requests.storage`. When the spec is larger, it patches the request up. When the spec is smaller, it does nothing: a PVC is never shrunk. The CSI resizer grows the volume, then the kubelet grows the filesystem while the pod keeps running (no restart for online-capable drivers such as ext4/xfs on Longhorn or EBS).
- **Conditions.** The Workspace mirrors the grow's progress. Both conditions are removed once the grow completes:

| Condition | Status / reason | Meaning |
|---|---|---|
| `Resizing` | `True` / `ResizeRequested` | The PVC request exceeds its capacity; waiting for the resizer. |
| `Resizing` | `True` / `ResizeInProgress` | The PVC reports `Resizing` (message copied from the PVC). |
| `Resizing` | `False` / `ResizeRefused` | The apiserver refused the PVC patch (a LimitRange max, a StorageClass without `allowVolumeExpansion: true`). A Warning event is emitted once per refusal. |
| `FileSystemResizePending` | `True` / `FileSystemResizePending` | The volume grew; the kubelet has not yet grown the filesystem. |

```bash
kubectl -n "$NS" get workspace "$WS" -o jsonpath='{range .status.conditions[?(@.type=="Resizing")]}{.status} {.reason}: {.message}{"\n"}{end}'
```

**Prerequisite:** the workspace's StorageClass must set `allowVolumeExpansion: true`. Otherwise every grow ends as `Resizing=False/ResizeRefused` and the PVC keeps its size. The API does not pre-check the StorageClass.

### Resource caps

CPU and memory (guaranteed and maximum, the packing ratio, eviction under node pressure, the caps and per-workspace resize) are covered in [Workspace sizing](workspace-sizing.md). The caps that bound them are:

```yaml
webhooks:
  maxWorkspaceCPUMillicores: 16000   # 16 cores — guaranteed AND maximum CPU
  maxWorkspaceMemoryMi: 65536        # 64 GiB — guaranteed AND maximum memory
```

Set `0` to disable each cap individually. The same values reach the API, which rejects over-cap creates, resizes and settings saves with a 422.

### Sizing worksheet

When planning capacity for N tenants with the default quotas:

| Resource | Per workspace | Per tenant (15 ws) | 10 tenants |
|---|---|---|---|
| Storage (PVC) | 15 GiB (default) | 225 GiB | 2.2 TiB |
| CPU guaranteed (request) | 500m (default) | 7.5 cores | 75 cores |
| Memory guaranteed (request) | 2 GiB (default) | 30 GiB | 300 GiB |

These are aggregate ceilings; actual usage depends on workload. Monitor `workspace_memory_bytes` and PVC usage to right-size.

---

## Backup and recovery

Workspace PVCs hold user data and session history. Treat them as durable state that needs backup.

### Snapshot strategies

| StorageClass | Snapshot support | How |
|---|---|---|
| Longhorn | Yes (built-in) | Longhorn recurring snapshots; disaster-recovery volumes for cross-cluster. |
| EBS CSI | Yes | `VolumeSnapshotClass` + `VolumeSnapshot` resources; AWS Backup for cross-region. |
| PD CSI (GCE) | Yes | `VolumeSnapshotClass` + `VolumeSnapshot`; PD snapshots. |
| Azure Disk CSI | Yes | `VolumeSnapshotClass` + `VolumeSnapshot`. |
| Local PV | **No** | No snapshots — node failure loses the PVC. Use only for throwaway workspaces. |

### Enabling snapshots (example: Longhorn)

```yaml
# Ensure a VolumeSnapshotClass exists
apiVersion: snapshot.storage.k8s.io/v1
kind: VolumeSnapshotClass
metadata:
  name: longhorn
driver: driver.longhorn.io
deletionPolicy: Retain
```

Longhorn recurring snapshots are configured at the Longhorn level (UI or `recurringjob.longhorn.io` CRs), not per-PVC.

### Recovery

See the [Runbook](runbook.md#recovering-from-a-corrupted-pvc) for the PVC restore-from-snapshot procedure.

---

## The storage-settings trace

This is the full path a `storageSize` value takes from API request to PVC:

1. **Frontend** (`frontend/src/api/workspaces.ts`): `storageSize` is intentionally omitted from the create-workspace payload — the API resolves the default.
2. **API service** (`api/internal/services/workspace/workspace_service.go`): on `CreateWorkspace`, if `req.StorageSize` is empty, `instanceSettings.GetString(ctx, "workspace.defaultStorageSize")` supplies it.
3. The resolved size is written into `WorkspaceSpec.Storage.Size` in the CRD, persisted to the `workspace_metadata` PostgreSQL table, and returned in API responses as `storageSize`.

**Side effects of changing `defaultStorageSize`:**

- Affects only **new** workspaces. Existing workspaces grow only through an explicit per-workspace grow (see [Growing a workspace](#growing-a-workspace-online-pvc-expansion)).
- Takes effect immediately on the next workspace creation — no redeploy needed.
- The hard ceiling is `webhooks.maxWorkspaceStorageGi` (default `1024 Gi`), enforced at the Kubernetes admission layer for all paths including direct `kubectl apply`. The API also applies the namespace PVC LimitRange max.

### Removed settings

- `workspace.maxStorageSize` — removed. The webhook ceiling (clamped by the API to the namespace PVC LimitRange max) is the infrastructure-level control for create and grow.
- `workspace.defaultResources.ephemeralStorage` — removed alongside the entire ephemeral-storage concept (see below).

---

## Why ephemeral-storage limits are not set

The pod builder does **not** set `ephemeral-storage` requests or limits on workspace containers. The `Workspace` CRD has no `spec.resources.ephemeralStorage` field, the webhook has no corresponding cap, and Helm has no `maxWorkspaceEphemeralStorageGi` flag. All of these were removed because they protected against a threat the architecture already mitigates.

### What writes to node-local ephemeral storage on a workspace pod

| Source | Counts toward ephemeral storage? | Notes |
|---|---|---|
| Container writable layer (overlay FS) | **No** | `readOnlyRootFilesystem: true` — `EROFS` for all unmounted paths. |
| Container log files (stdout/stderr) | **Yes** | Kubelet writes to `/var/log/pods/` on node disk; kubelet rotation caps at ~50 Mi (10 Mi × 5 files) regardless of pod limits. |
| `/tmp` (PVC `subPath: tmp`) | **No** | PVC-backed. |
| `/workspace` (PVC `subPath: workspace`) | **No** | PVC-backed. |
| `/home/sandbox` (PVC `subPath: home`) | **No** | PVC-backed. |
| `/sandbox-cfg` (emptyDir, `Medium: Memory`) | **No** | Counts toward memory, not ephemeral storage. |

Pre-#1758 the only consumer was container logs, and kubelet's own log rotation already bounded them — a per-pod ephemeral-storage limit added no protection beyond that. #1758 added a second, deliberate consumer and bounded it where the concern actually lived. #2420 moved that consumer OFF node disk (tmpfs), and it now lives on the PVC, so the standing decision holds with logs as the only node-disk consumer:

!!! warning "Amended by #1758: the disk-backed emptyDir era"
    The original warning here said: *"If a future feature introduces a node-disk-backed `emptyDir` (`Medium: ""`), per-pod ephemeral limits would need to come back, scoped to the actual concern."* That future arrived with #1758's build cache, and the scope-accurate mechanism chosen is the **per-volume `SizeLimit` (8Gi)** — not per-pod/per-container `ephemeral-storage` limits:

    - The `SizeLimit` bounds exactly the new surface (the cache volume) and fires eviction at the right threshold (cache overflow), scoped to the pod that owns it.
    - A container `ephemeral-storage` limit would additionally sweep kubelet log usage and any writable-layer noise into the same eviction trigger — the spurious-eviction class that motivated removing the limits in the first place — while adding no bound the `SizeLimit` doesn't already provide for the cache.
    - Enforcement is **eviction-manager scan-based, not instantaneous**: between scans the volume can overshoot 8Gi by whatever the workload wrote in the window; the overshoot heals via eviction on the next scan. The cache is regenerable and dies with the pod, so overshoot-tolerant bounding is the right trade. 

    If a SECOND unbounded disk-backed surface is ever introduced, revisit per-pod ephemeral limits — this amendment covers exactly one deliberate, self-bounded consumer.

!!! note "Amended by #2420: the eviction-based enforcement is the bug, not the trade"
    #2420 measured #1758's eviction-based enforcement killing pods mid-turn (issue #2420: per-volume eviction on `SizeLimit` crossings, plus node-disk consumption feeding kubelet's disk-pressure eviction — neighbors died too). The build cache moved to **tmpfs** (`Medium: Memory`) with a **derived** bound (`min(memoryLimit/4, ceiling)`, ceiling default 8Gi, operator-dialable via `controller.workspaceBuildCacheSizeLimit`): the bound's enforcement is now `ENOSPC` on the build — regenerable state fails regenerably, the pod survives — and the node-disk consumer is gone, so the "second deliberate disk-backed consumer" this section was amended for no longer exists. The per-pod `ephemeral-storage` limits stay unset for the original reason, unchanged: the only node-disk consumers are kubelet's rotated container logs. (Superseded: the cache now lives on the PVC — see [The build cache](#the-build-cache-on-the-workspace-pvc); the operator dial is removed.)

---

## cgroup v2 requirement

The workspace-agentd sidecar reads memory usage and pressure from cgroup v2 (`/sys/fs/cgroup/memory.current`, `/sys/fs/cgroup/memory.max`). cgroup v2 is a **hard requirement** for:

- Memory-pressure warnings (>85% of limit).
- The `workspace_memory_bytes` ops gauge.
- OOM-limit detection / `workspace_oom_kills_total` attribution.

On cgroup v1 hosts these features silently produce nothing — agentd logs a single `Warn` per pod boot ("cgroup v2 memory.current unreadable") so the silent degradation is observable, but the features remain unavailable until the pod is scheduled on a cgroup v2 node.

The chart does **not** set a `nodeSelector` for cgroup v2 because scheduling-time detection is unreliable across distros. The runtime-time warning is the authoritative signal. cgroup v2 is the default on all supported runtime images (Debian bookworm-slim) and all modern Kubernetes node OSes.

---

## Related

- [Configuration](configuration.md) — the storage-settings system and tiered precedence.
- [Security Hardening](security.md) — why credentials live on tmpfs, not the PVC.
- [Helm Values Reference](../reference/helm-values.md) — `workspace.*`, `webhooks.maxWorkspaceStorageGi`.
- [Troubleshooting](troubleshooting.md#pvc-stuck-mounting) — diagnosing PVC mount failures.
