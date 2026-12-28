# Workspace Lifecycle

A `Workspace` moves through a state machine driven by the controller. This page covers every phase, what each transition does, how PVC state is preserved across suspend/resume, what happens when a pod dies, and the recovery policy that decides whether to recreate a failed pod.

## The state machine

```mermaid
stateDiagram-v2
    [*] --> Pending: POST /workspaces<br/>(API sets spec)
    Pending --> Creating: PVC bound
    Pending --> Failed: pendingPhaseTimeout (5m)
    Creating --> Active: pod Ready + agentd healthy
    Creating --> Failed: pod build/PVC bind failure
    Creating --> Creating: recovery backoff<br/>(see recovery policy)
    Active --> Suspending: spec.suspend=true<br/>/ idle timeout / org suspend
    Active --> Failed: pod death<br/>(transient → recovery)
    Suspending --> Suspended: pod deleted, PVC retained
    Suspended --> Resuming: spec.suspend=false<br/>(POST /activate)
    Resuming --> Active: new pod Ready
    Active --> Terminating: DELETE /workspaces/:id
    Suspended --> Terminating: DELETE + finalizer
    Failed --> Creating: recovery backoff expires
    Terminating --> Terminated: pod + PVC + Secret deleted<br/>finalizer removed
    Terminated --> [*]
```

Nine phases total, dispatched in `reconciler.go` by `switch workspace.Status.Phase`:

| Phase | Handler | Meaning |
|---|---|---|
| `Pending` | `handlePending` | CRD created; PVC provisioning in progress |
| `Creating` | `handleCreating` | PVC bound; pod being built/scheduled |
| `Active` | `handleActive` | Pod Ready, agentd healthy; serving requests |
| `Suspending` | `handleSuspending` | Deleting the pod (transient) |
| `Suspended` | `handleSuspended` | Pod deleted; PVC retained |
| `Resuming` | `handleResuming` | Recreating the pod on the existing PVC |
| `Terminating` | `handleTerminating` | Finalizer cleaning up pod + PVC + Secret |
| `Terminated` | `handleTerminating` | All resources gone; finalizer removed |
| `Failed` | `handleFailed` | Recovery exhausted or unrecoverable |

## Phase-by-phase

### Pending → Creating

A `POST /api/v1/workspaces` creates the CRD with an empty `status.phase`. The controller's `handlePending`:

1. Adds the `workspace.llmsafespaces.dev/finalizer` finalizer (so deletion can clean up).
2. Records the `pendingAt` startup-latency anchor (prefers the `llmsafespaces.dev/requested-at` annotation the API writes at POST time, so the measurement covers full user-perceived latency).
3. Creates the PVC, owner-referenced to the Workspace, labeled `app=llmsafespaces`, `component=workspace`, `llmsafespaces.dev/workspace=<name>`.
4. Transitions to `Creating` once the PVC is `Bound` (or `WaitForFirstConsumer` binding mode is in play and the pod is scheduling).

If the workspace stays Pending beyond `pendingPhaseTimeout` (5 minutes), it enters recovery → `Failed` with `FailureReason: PendingTimeout`.

### Creating → Active

`handleCreating` builds the pod (init containers + main + agentd sidecar), creates the password Secret, and waits. Pod state changes arrive via the `Owns(Pod)` watch; PVC Bound transitions via `Owns(PersistentVolumeClaim)`. A 2s safety-net poll (`requeueCreating`) catches anything the watches miss.

Transition to `Active` requires:

- The pod is `Ready`.
- The agentd sidecar reports healthy (`/v1/healthz`).
- Credentials are resolved (the `CredentialsAvailable` condition).

At this point the controller records `WorkspaceCreateDurationSeconds`, the API proxy can reach the pod, and the active-session limit starts enforcing.

### Active

`handleActive` runs every 15s (`requeueActive`) plus on every watch event. Each reconcile:

- Refreshes the egress NetworkPolicy (FQDN → IP resolution, 5-min refresh).
- Runs health checks against agentd (3-strike threshold).
- Enriches status with disk/memory/CPU/session metrics scraped from agentd's `/v1/statusz`.
- Checks idle auto-suspend.
- Checks org-level suspension (if `OrgStatusClient` is wired).

### Active → Suspending → Suspended

A suspend is triggered by `POST /api/v1/workspaces/:id/suspend` (which sets `spec.suspend: true`), idle timeout, org-level suspension, or a TTL. `handleSuspending`:

1. Deletes the pod (graceful SIGTERM, 30s for in-flight LLM calls, then SIGKILL).
2. **Retains the PVC.** This is the whole point of suspend.
3. Clears `spec.suspend` to `nil` (so a stale value doesn't cause an immediate re-trigger).
4. Transitions to `Suspended`.

### Suspended → Resuming → Active

A resume is `POST /api/v1/workspaces/:id/activate` (sets `spec.suspend: false`). `handleResuming`:

1. Creates a new pod with the same spec, mounting the **existing** PVC.
2. The init containers re-run: `credential-setup` re-materializes credentials from the K8s Secret, `workspace-setup` re-installs declared packages (idempotent).
3. Transitions to `Active` when the pod is Ready.

This is the "warm" path: the PVC is already bound, so resume is just "create a new pod mounting an existing PVC" — measured at ~22s post-optimization (PVC reattach + opencode boot dominate; the original ~3s was an unvalidated design target).

### Terminating → Terminated

`DELETE /api/v1/workspaces/:id` (or `ttlSecondsAfterSuspended` expiring) sets a deletion timestamp. `handleTerminating`:

1. Deletes the pod by name.
2. **Deletes the PVC** (this is what distinguishes delete from suspend).
3. Deletes the password Secret (`workspace-pw-<name>`).
4. Records the `WorkspacesDeleted` metric.
5. Clears pod-related status fields.
6. Removes the finalizer → Kubernetes GC reaps the object.

!!! info "G36 is fixed"
    The termination path now calls `cleanupFailedWorkspaceSecrets` from `handleTerminating`, deleting both `workspace-pw-*` and `workspace-creds-*` Secrets. No ephemeral secrets persist after workspace deletion.

## PVC retention semantics

The PVC is the durable state. Its lifecycle is intentionally simple:

| Operation | Pod | PVC | Credentials (Secret) |
|---|---|---|---|
| Suspend | Deleted | **Retained** | Retained |
| Activate/Resume | Recreated | Reattached | Re-read by init container |
| Restart | Deleted + recreated | Retained (same pod) | Reloaded |
| Delete (Terminating) | Deleted | **Deleted** | Deleted (password + workspace-creds; G36 fixed) |

The PVC is `ReadWriteOnce` by default — one pod at a time. `ReadWriteMany` is supported for storage classes that allow it (NFS, CephFS), but the user is responsible for coordination. There is no `maxSessions` field; the reconciler enforces the constraint via the access mode.

### What survives on the PVC

`/workspace`, `/home/sandbox`, and `/tmp` are all PVC subPaths. This means:

- **Agent session history** at `/workspace/.local/opencode/` survives suspend/resume.
- **Project files** survive.
- **Package caches** survive (so `pip install --target /workspace/packages` is fast on resume).
- **SSH keys / git credentials** as symlinks — the symlink target lives in tmpfs and is wiped on pod death, so the PVC retains only a dangling symlink with **no plaintext bytes**.

### What does NOT survive (tmpfs)

`/sandbox-runtime` (the agent's live config: `agent-config.json`, `secrets-env`, `admin-prompt.md`, the `auth.json` symlink target) is a `tmpfs` (RAM-backed emptyDir). On pod death it's wiped. The next pod's init containers re-pull the batch file (`/sandbox-cfg/secrets.json`, an emptyDir that survives container restarts) and re-materialize from it; the reconcile loop re-notifies any pod that boots stale.

This is deliberate: it keeps plaintext credentials off the PVC at rest. See [secrets](secrets.md).

## Pod death and recovery

When a pod dies (crash, OOM, node loss), the controller doesn't just blindly recreate it. It classifies the failure and applies a recovery policy.

### Failure classification

```mermaid
flowchart TD
    DEATH["Pod death detected<br/>(health check fail / pod Failed)"]
    DEATH --> CLASS{Classify failure}
    CLASS -->|kubelet/PVC/image pull| INF["Infrastructure<br/>exhaustion: 10<br/>backoff 5s→2m"]
    CLASS -->|resource limits| RES["Resource<br/>exhaustion: 6<br/>backoff 10s→5m"]
    CLASS -->|opencode exit| PRC["Process<br/>exhaustion: 6<br/>backoff 10s→5m"]
    CLASS -->|bad config / secret| CFG["Configuration<br/>exhaustion: 3<br/>backoff 30s→5m"]
    INF --> REC[enterRecovery]
    RES --> REC
    PRC --> REC
    CFG --> REC
    REC --> BK["ConsecutiveFailures++<br/>NextRetryAt = now + backoff<br/>Phase → Creating"]
    BK --> EXH{Crossed class threshold?}
    EXH -->|yes, first time| SIG["RecoveryExhausted condition<br/>+ warning Event + counter"]
    EXH -->|no / already flagged| BK2[Requeue after backoff]
    SIG --> BK2
    BK2 --> WAIT{Stable for 2m?}
    WAIT -->|yes| RESET[Reset counters<br/>clear condition]
    WAIT -->|no| BK2
    BK2 --> RETRY[Re-create pod]
```

The four failure classes and their policies:

| Class | Examples | Backoff base / max / factor | Exhaustion threshold |
|---|---|---|---|
| `Infrastructure` | kubelet unreachable, PVC bind, image pull | 5s / 2m / 2x | 10 failures |
| `Resource` | OOM, CPU exhaustion | 10s / 5m / 2x | 6 failures |
| `Process` | opencode panic, exit non-zero | 10s / 5m / 2x | 6 failures |
| `Configuration` | bad secret, invalid config | 30s / 5m / 2x | 3 failures |

`MaxAttempts: 0` means no hard cap on retries — the controller backs off exponentially and will keep trying. There is no behavioral gate: nothing halts reconciliation. The operator's halt is `spec.suspend: true` (#699).

### Recovery exhaustion (#760)

When `ConsecutiveFailures` crosses the class's exhaustion threshold, the workspace is flagged **recovery exhausted**: a `RecoveryExhausted` condition, a Kubernetes warning Event (`ReasonRecoveryExhausted`), and one increment of `WorkspaceRecoveryExhaustedTotal{failure_class}` — all fired once, on the crossing. This is a derived signal, not a mode: backoff retries continue, and the condition clears wherever the recovery counters reset:

- 2 minutes of stability (`maybeResetConsecutiveFailures`),
- a `restartGeneration` bump (the user-initiated retry),
- suspend, or
- the workspace entering the terminal Failed path.

Every class carries a non-zero threshold. `Infrastructure` gets 10 (vs 6 for Resource/Process) because infra failures back off faster (5s base → 2m cap): 10 failures span roughly 12 minutes of retries, long enough to ride out transient kubelet/PVC hiccups while still escalating the silent permanent loops (the Longhorn case that previously retried forever with no signal at all). A per-class threshold of `0` disables the signal for that class — no shipped class uses it.

### Counter reset

After 2 minutes of stability (`maybeResetConsecutiveFailures`), the controller clears `ConsecutiveFailures`, `LastFailureClass`, `LastFailureAt`, `NextRetryAt`, `LastStableAt`, the derived `RecoveryExhausted` condition, and `ControllerRestartCount`. This prevents a workspace that had one bad day from carrying recovery baggage forever. The guard checks **both** `ConsecutiveFailures` and `ControllerRestartCount` because a health-check restart bumps the latter without touching the former (worklog 0372 C1).

### Transient pod loss

A specific, recoverable case: the pod disappeared but the PVC and configuration are intact (node drain, spot interruption, kubelet restart). `FailureReason: TransientPodLoss` skips the heavy recovery machinery and just recreates the pod — the PVC reattaches, init containers re-run, and the workspace comes back. This is the common case in production.

## Auto-suspend

When `autoSuspend.enabled: true` (default), the controller watches for idle periods:

1. On each `Active` reconcile, compute remaining idle time.
2. Requeue at `idleTimeoutSeconds * 0.8` from last activity (scales with the timeout, not a fixed poll).
3. If `time.Since(lastActivityAt) > idleTimeoutSeconds`, transition to `Suspending`.
4. **Race guard:** immediately before deleting the pod, re-read the freshest activity. If activity arrived after the requeue trigger, cancel the suspend.

Activity is recorded by the proxy handler on each proxied request and flushed to the `llmsafespaces.dev/last-activity-at` annotation at most once per 60s (batched, `RetryOnConflict` with 3-attempt backoff, strategic merge patch on only the annotation to minimize conflict surface).

If `ttlSecondsAfterSuspended > 0`, the reconciler also requeues for suspended workspaces and transitions to `Terminating` when the TTL expires. `Terminating` deletes the PVC, so this permanently deletes the workspace's files. The deletion is held while the board still reports pending work targeting the workspace, and also while the board cannot be reached: the controller records a `TTLDeletionDeferred` condition and a Warning Event, then re-checks every 5 minutes (`controller/internal/workspace/ttl_board_gate.go`).

`spec.autoSuspend` and `spec.ttlSecondsAfterSuspended` are copied from the instance settings `workspace.autoSuspend.*` and `workspace.ttlDaysAfterSuspended` when a workspace is created. A later settings change reaches existing workspaces only when an admin runs **Apply defaults** (`POST /api/v1/admin/workspaces/apply-defaults`). That action also re-stamps the four `defaultResources` values (guaranteed `cpu`/`memory` and maximum `cpuLimit`/`memoryLimit`, validated together first), which take effect at the workspace's next pod start; a workspace resized per-workspace (`llmsafespaces.dev/custom-resources`) keeps its resources, as with Refresh compute. `autoSuspend.enabled` is serialized without `omitempty`, so an explicit `false` survives the CRD's `default: true`.

## Org-level suspension (D20)

When the controller's `OrgStatusClient` is wired (`--api-service-url` + `internalToken`), every `Active` reconcile of an org-owned workspace (`spec.owner.orgID != ""`) consults the API (30s cached lookup). If the org is suspended, the workspace transitions `Active → Suspending` — pod killed, PVC retained, identical to a user-initiated suspend. Lookups fail open (workspace keeps running) to avoid a controller-API outage suspending everything.

## Measuring startup and resume latency

The controller records two histograms for observability:

- `WorkspaceCreateDurationSeconds` — from `pendingAt` (preferring the `requested-at` annotation) to `Active`.
- `WorkspaceResumeDurationSeconds` — from `resumedAt` to `Active`.

Both have stale-anchor protection: if more than `maxStartupAnchorAge` elapses between anchor and transition (e.g. after a controller restart), the observation is dropped and the anchor cleared to avoid inflating the histogram with multi-hour values.
