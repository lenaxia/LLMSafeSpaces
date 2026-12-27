# Storage

This page covers how LLMSafeSpaces uses storage: the PVC layout mounted into every workspace pod, how to select and size a StorageClass, the tmpfs-backed emptyDir volumes used for credentials and runtime config, and why the chart deliberately does not set `ephemeral-storage` limits on workspace pods.

## On this page

- [Volume layout at a glance](#volume-layout-at-a-glance)
- [PVC-backed mounts](#pvc-backed-mounts)
- [tmpfs emptyDir mounts](#tmpfs-emptydir-mounts)
- [The build cache: tmpfs emptyDir (#1758, #2420)](#the-build-cache-tmpfs-emptydir-1758-2420)
- [StorageClass selection](#storageclass-selection)
- [Sizing](#sizing)
- [Backup and recovery](#backup-and-recovery)
- [The storage-settings trace](#the-storage-settings-trace)
- [Why ephemeral-storage limits are not set](#why-ephemeral-storage-limits-are-not-set)
- [cgroup v2 requirement](#cgroup-v2-requirement)

---

## Volume layout at a glance

Every workspace pod has six volume mounts. Three are PVC-backed (persist across suspend/resume), and three are tmpfs-backed emptyDir (wiped on pod death): two credential surfaces plus — since #2420 — the regenerable build-cache economy (#1758, by design: caches are correct to lose). This split is deliberate: it keeps plaintext credentials off the PVC at rest, keeps user data durable, and keeps rebuildable caches OFF the PVC entirely.

| Mount | Type | Persists? | Purpose |
|---|---|---|---|
| `/workspace` | PVC (`subPath: workspace`) | **Yes** | User workspace data, `opencode.db`, `auth.json` (symlink) |
| `/home/sandbox` | PVC (`subPath: home`) | **Yes** | SSH keys (symlink target), secrets base dir, enricher cache, tool caches |
| `/tmp` | PVC (`subPath: tmp`) | **Yes** | init scripts, package caches |
| `/sandbox-cfg` | emptyDir (`Medium: Memory`, 32Mi) | No | `secrets.json`, `workspace-config.json`, bootstrap password |
| `/sandbox-runtime` | emptyDir (`Medium: Memory`, 96Mi, RW) | No | `agent-config.json`, `secrets-env`, `admin-prompt.md`, symlink targets |
| `/sandbox-cache/{go-build,gotmp}` | emptyDir (`Medium: Memory`, derived `SizeLimit` — #2420) | No | `GOCACHE` / `GOTMPDIR` — the regenerable Go build-cache economy (#1758) |

```mermaid
graph LR
    PVC["PVC<br/>(one per Workspace)"] --> WS["/workspace<br/>(subPath: workspace)"]
    PVC --> HOME["/home/sandbox<br/>(subPath: home)"]
    PVC --> TMP["/tmp<br/>(subPath: tmp)"]
    MEM["tmpfs emptyDir<br/>(RAM, wiped on death)"] --> CFG["/sandbox-cfg<br/>(32Mi, read-only on main)"]
    MEM --> RT["/sandbox-runtime<br/>(96Mi, RW)"]
    MEM --> SC["/sandbox-cache/go-build<br/>+ /sandbox-cache/gotmp<br/>(GOCACHE/GOTMPDIR, #1758)<br/>tmpfs + derived SizeLimit (#2420)"]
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

Used for init scripts and package caches. Note: `agent-config.json` and `secrets-env` were **moved off `/tmp`** to `/sandbox-runtime` (tmpfs) — both for at-rest data isolation and because the `credential-setup` init container's `/tmp` is read-only (`ReadOnlyRootFilesystem` with no writable emptyDir mounted). The Go build cache no longer lands here either: since #1758 `GOCACHE`/`GOTMPDIR` point at the dedicated `/sandbox-cache` emptyDir (below — since #2420 a tmpfs volume with a derived bound), so concurrent Go lanes cannot fill the PVC with regenerable build artifacts (~5G/hour observed pre-#1758).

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

## The build cache: tmpfs emptyDir (#1758, #2420)

`/sandbox-cache` is an emptyDir holding the two subPath mounts `go-build` and `gotmp`. The pod env points `GOCACHE=/sandbox-cache/go-build` and `GOTMPDIR=/sandbox-cache/gotmp` there, so the entire regenerable Go build-cache economy — previously Go's `$HOME/.cache/go-build` and `/tmp` defaults, both PVC subPaths — dies with the pod instead of accumulating on the PVC (the #1744 evidence: 55%→93% in minutes under five concurrent Go lanes, ~5G/hour regrowth; the PVC is never resized).

!!! warning "Amended by #2420: the disk-backed era is superseded"
    #1758 shipped this volume as a **disk-backed** emptyDir (`Medium: ""`, 8Gi `SizeLimit`) — "build caches need capacity, not RAM", with eviction named the correct failure mode for a cache that dies with the pod anyway. That trade had two kill paths, both measured in the 0.44.48–.51 window (issue #2420: pods killed mid-turn while lanes ran; the work survives on the PVC, the in-flight turns do not):

    1. **Per-volume eviction** — kubelet evicts the POD when `GOCACHE` crosses the `SizeLimit` (ephemeral-storage accounting), killing the in-flight turn for the sake of regenerable state.
    2. **Node-pressure eviction** — the disk-backed volume consumes node disk, so sustained Go lanes push the node toward kubelet's disk-pressure thresholds; neighbors die too.

    Since #2420 the volume is **MEMORY-backed tmpfs** (`Medium: Memory`) with a **derived** `SizeLimit` = `min(memoryLimit/4, ceiling)`, ceiling default 8Gi (the #1758 addendum's bound, kept as the fleet-wide RAM ceiling; operator-dialable via `controller.workspaceBuildCacheSizeLimit` → `--workspace-build-cache-size-limit`, which can lower but never lift the bound past the fraction). tmpfs re-grounds the bound's enforcement as **ENOSPC**: a cache that crosses it fails the BUILD (regenerable, visible, recoverable in-turn via a cache prune) while the POD stays alive; tmpfs consumes no node disk, killing path 2 outright. Because tmpfs pages charge the container's memory cgroup, the bound is derived from the memory limit — cache growth ALONE caps strictly below the OOM threshold, so the naive Memory flip's third kill path (cgroup OOM) is unreachable too. The posture is pinned by `TestPin_BC_EvictionSafeCacheStrategyKeepsPodAlive`.

The subPath mounts put both directories in place at container start — kubelet creates missing subPath directories in the volume (`SafeMakeDir`) with the emptyDir root's `0777` mode, so the uid-1000 tooling can write immediately; the `go` tool itself never creates `GOTMPDIR` (it `MkdirTemp`s inside it, requiring the parent to exist). The volume is mounted on every container that runs platform tooling — the main container and the `workspace-setup` init, whose read-only root filesystem would otherwise fail every `go install`.

Notes:

- **GOPATH deliberately stays on the PVC** (`/workspace/.local/share/go`): the module cache is re-downloadable but network-expensive and valuable across suspend/resume; the disk-recovery lever covers it under pressure.
- npm/pip/playwright caches still live under their `$HOME` conventions on the PVC; the disk-recovery allowlist (#1753) remains the sweep for those.
- The bound's enforcement semantics (tmpfs `SizeLimit` → `ENOSPC` on the build, never pod eviction) and the standing ephemeral-storage decision are documented in [Why ephemeral-storage limits are not set](#why-ephemeral-storage-limits-are-not-set).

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

!!! note "PVCs are never resized"
    A PVC's size is set once at creation. Changing `defaultStorageSize` does not affect existing PVCs. Online PVC expansion is not implemented in the controller; if you need to grow a workspace, create a new one and migrate.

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

- Affects only **new** workspaces. Existing PVCs are never resized.
- Takes effect immediately on the next workspace creation — no redeploy needed.
- The hard ceiling is `webhooks.maxWorkspaceStorageGi` (default `1024 Gi`), enforced at the Kubernetes admission layer for all paths including direct `kubectl apply`.

### Removed settings

- `workspace.maxStorageSize` — removed. PVC size is set once at creation; the webhook ceiling is the correct infrastructure-level control.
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
| `/sandbox-cache` (emptyDir, tmpfs, derived `SizeLimit`, #1758/#2420) | **No** | Since #2420 tmpfs — counts toward the container's memory cgroup (the derived bound keeps cache growth below the OOM threshold), not ephemeral storage; consumes no node disk. |

Pre-#1758 the only consumer was container logs, and kubelet's own log rotation already bounded them — a per-pod ephemeral-storage limit added no protection beyond that. #1758 added a second, deliberate consumer and bounded it where the concern actually lived. #2420 moved that consumer OFF node disk entirely (tmpfs), so the standing decision holds again with logs as the only node-disk consumer:

!!! warning "Amended by #1758: the disk-backed emptyDir era"
    The original warning here said: *"If a future feature introduces a node-disk-backed `emptyDir` (`Medium: ""`), per-pod ephemeral limits would need to come back, scoped to the actual concern."* That future arrived with #1758's build cache, and the scope-accurate mechanism chosen is the **per-volume `SizeLimit` (8Gi)** — not per-pod/per-container `ephemeral-storage` limits:

    - The `SizeLimit` bounds exactly the new surface (the cache volume) and fires eviction at the right threshold (cache overflow), scoped to the pod that owns it.
    - A container `ephemeral-storage` limit would additionally sweep kubelet log usage and any writable-layer noise into the same eviction trigger — the spurious-eviction class that motivated removing the limits in the first place — while adding no bound the `SizeLimit` doesn't already provide for the cache.
    - Enforcement is **eviction-manager scan-based, not instantaneous**: between scans the volume can overshoot 8Gi by whatever the workload wrote in the window; the overshoot heals via eviction on the next scan. The cache is regenerable and dies with the pod, so overshoot-tolerant bounding is the right trade. The bound itself is pinned by test (`TestGoCacheEconomy_RelocatedToEmptyDir`).

    If a SECOND unbounded disk-backed surface is ever introduced, revisit per-pod ephemeral limits — this amendment covers exactly one deliberate, self-bounded consumer.

!!! note "Amended by #2420: the eviction-based enforcement is the bug, not the trade"
    #2420 measured #1758's eviction-based enforcement killing pods mid-turn (issue #2420: per-volume eviction on `SizeLimit` crossings, plus node-disk consumption feeding kubelet's disk-pressure eviction — neighbors died too). The build cache moved to **tmpfs** (`Medium: Memory`) with a **derived** bound (`min(memoryLimit/4, ceiling)`, ceiling default 8Gi, operator-dialable via `controller.workspaceBuildCacheSizeLimit`): the bound's enforcement is now `ENOSPC` on the build — regenerable state fails regenerably, the pod survives — and the node-disk consumer is gone, so the "second deliberate disk-backed consumer" this section was amended for no longer exists. The per-pod `ephemeral-storage` limits stay unset for the original reason, unchanged: the only node-disk consumers are kubelet's rotated container logs. The posture is pinned by `TestPin_BC_EvictionSafeCacheStrategyKeepsPodAlive` and `TestGoCacheEconomy_RelocatedToEmptyDir`.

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
