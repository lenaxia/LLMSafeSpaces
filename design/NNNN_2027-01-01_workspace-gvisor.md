# Workspaces under gVisor: why `runtimeClassName` is empty, and the plan back

**Status:** design + spike. **Nothing is rolled out**: no chart default, no ops-prod value and
no node group changes without the owner's go. Story `tsk-slick-rosemary-picnics` (owner order
P0, thread 149). Sibling: the egress-policy story (GuardDuty findings).
**Inputs:** `lenaxia/llmsafespaces-ops-prod` @ `a96fb87` (2027-01-01),
`lenaxia/llmsafespaces-aws-cdk` @ `da03df0` (2027-01-01), this repo @ `62a24848e`, the spike
kit in `local/gvisor-spike/` and its CI runs (§3).

---

## 0. Summary

1. **The machinery exists and always did.** Epic 51 S51.1 shipped a chart `RuntimeClass`
   (`gvisor.enabled`, handler `runsc`), the controller flag `--default-runtime-class`, and an
   admin-gated per-workspace override (`spec.runtimeClass` plus the
   `llmsafespaces.dev/allow-runtime-class-override: "true"` annotation, enforced by the
   validating webhook). The chart default is `gvisor.enabled: false`.
   `runtimeClassName` is already configurable per instance and per workspace, so **no code
   change is needed to make it configurable** (task item 4).
2. **Production ran gVisor from 2026-06-30 to 2026-12-22.** Ops-prod had
   `gvisor.enabled: true` from its initial commit (`cb38bb3`). On 2026-12-22 it was flipped
   three times in 30 minutes and ended **off** (`88d5716` off, `4df3142` on, `7236f75` off),
   with the explicit owner line "if you need to get rid of gvisor then do so". The recorded
   cause: from gVisor pods, the in-cluster API's **ClusterIP** timed out every time while
   pod-IP traffic worked. That silently broke agentd's `/v1/resync-secrets` pull-back for
   every workspace. Three egress-policy shapes were tried and none fixed it.
3. **Root cause (reproduced and fixed in the spike, §3.1): Cilium socket-LB, not gVisor and not policy.** The
   cluster runs Cilium 1.17.6 with `kubeProxyReplacement: true` and the default socket-LB,
   which rewrites ClusterIPs inside the *host kernel's* `connect()`/`sendmsg()` hooks. A gVisor
   pod never makes those syscalls on the host, because its netstack runs in the Sentry and
   sends raw packets out of the veth. With socket-LB active in pod namespaces, Cilium also
   skips the per-packet service translation at the veth, so the ClusterIP packets leave
   untranslated and die. Cilium's own documentation names this case and its fix:
   `socketLB.hostNamespaceOnly=true` ("KubeVirt, Kata Containers, gVisor"). The fix is a
   one-line Cilium value, not an application workaround.
4. **Workspaces work under gVisor** (spike §3.2). Real controller-built pods booted under
   `runsc` and served: the agentd native sidecar, the opencode harness, the pi harness, the
   PVC subPaths, the image-volume overlays, the Memory emptyDirs and the terminal (pty). pi's
   control RPC returned 60 models, resume took 16.7 s, and the API ClusterIP (resync-secrets)
   answered 10/10.
   - **Costs:** compiles +16-34%, fork/exec-heavy tool calls 2-6× (about +10-20 ms per shell
     call), fsync unchanged. The fixed memory cost is ≤ 85-102 MiB per pod (the whole pi pod)
     and lost in page-cache noise against runc.
   - **One real gap needs a fix before default-on (§6 G1):** cgroupfs is not visible inside
     the sandbox and `/proc/meminfo` shows the node. agentd's memory guards, the board's
     SpawnDefer and the pressure latch, would therefore not fire before an OOM kill. The fix
     is a small, runtime-independent downward-API limit env.
   - RWX is unmeasured (§6 G6). Debuggers, io_uring and Docker are unchanged relative to
     runc.
5. **Plan:** a dedicated, tainted AL2023 workspace node group with runsc baked in at boot (no
   privileged installer DaemonSet, §4.1). Cilium `socketLB.hostNamespaceOnly=true` lands
   first (§4.2). A RuntimeClass with `scheduling` and `overhead` (§4.3). The existing
   controller default, with per-workspace opt-out kept admin-gated (§4.4). Existing
   workspaces migrate at their next pod rebuild, with a batched forced refresh after a soak
   (§5). Rollback is one Helm value (§8).

---

## 1. History: why `runtimeClassName` is empty

| When | Where | What |
|---|---|---|
| 2026-05/06 | Epic 51 S51.1 (`design/stories/epic-51-tenant-isolation/README.md:87-92`, worklog 0444) | Chart `RuntimeClass gvisor` (handler `runsc`) gated on `gvisor.enabled`; controller `--default-runtime-class`; `spec.runtimeClass` override. Acceptance criterion 8 keeps the chart default **off** until someone measures gVisor overhead as under 30% on a real workload (`helm/scripts/gvisor-benchmark.sh`, worklog 0637: "default NOT flipped"). |
| worklog 0610 | `controller/internal/webhooks/workspace_webhook.go:23-85` | The override is admin-gated. Any non-nil `spec.runtimeClass`, `""` included, is denied without the annotation. The API never exposes the field (worklog 0637:124). |
| 2026-06-30 | ops-prod `cb38bb3` | Production chart values have `gvisor.enabled: true`. CDK installs runsc through a privileged `gvisor-installer` DaemonSet (`lib/gvisor-installer.ts`: `hostPath: /`, `hostPID`, `nsenter` to restart containerd) on AL2023 nodes. Bottlerocket was rejected because its containerd config is immutable (`lib/cluster-stack.ts:299-301`). |
| 2026-09 | CI (`local/lib/gvisor.sh`, #1375, #1406) | Upstream removed gVisor's apt repo and its standalone GCS binaries. The containerd shim now ships only inside the GitHub release bundle, and runsc ≥ 2026.5 needs the `gvisor-bin/` sentry tree staged (STRICT sidecar policy). The CDK installer still downloads the standalone GCS path at pin `20260622` (§4.1: a rebuilt node may not be able to install). |
| 2026-09 | US-70 pool (`us-70-delivery-pool.yml:469-475`) | 58 concurrent full gVisor workspaces (agentd sidecar + opencode) healthy on one kind node; cascade at about 59. This is the only prior at-scale gVisor run. |
| 2026-09 | S5.7 rootless podman (branch `spike/rootless-podman-s5.7`, `c2272823b`) | Nested containers run under gVisor only in host-userns mode. Full Dockerfile builds need subuid maps, which are blocked by google/gvisor#13944. Podman was shelved. |
| 2026-10 | `/shared` spike #1709 (`design/evidence/shared-folder-spike/README.md:45`) | The runsc×RWX leg **never produced a verdict**: Longhorn under nested dind never attached. Owner ruling: deferred to the first real-cluster soak. |
| 2026-12-22 | ops-prod `a627c80` → `88d5716` → `4df3142` → `7236f75` | resync-secrets was broken cluster-wide. The live diagnosis: a runc pod reached the API ClusterIP in 2 ms, a gVisor pod timed out every time, and direct pod-IP traffic worked. toEndpoints, toServices and toCIDR rules were all tried. Final state: `enabled: false`, and the comment in the values records the trade-off: "removes the gVisor container-escape sandboxing boundary … accepted because this is POC infrastructure … revisit, and re-root-cause the Cilium/gVisor interaction properly … in a non-live test cluster". §3.1 is that re-root-cause. |
| 2026-12-26 | ops-prod `2db3c55` | The workspace egress CiliumNetworkPolicy was removed as well (the sibling story). |

So today the controller runs without `--default-runtime-class`, pod_builder leaves
`RuntimeClassName` nil (`pod_builder.go:473-480,562-564`), and every workspace runs under runc
with seccomp `RuntimeDefault`, all capabilities dropped, a read-only rootfs and uid 1000 as the
only boundary. The CDK-created `gvisor` RuntimeClass and the installer DaemonSet are still
deployed. Nothing references them.

Pods created while gVisor was on kept `runsc` until their next rebuild. The controller has no
drift detection on `runtimeClassName` (no reference outside `pod_builder.go`), so both the
2026-12-22 flip and any future flip only take effect at each workspace's next pod build. §5
depends on this.

---

## 2. What "a workspace" is, for the runtime

This is the pod shape the runtime must carry (production topology:
`controller.agentdSidecar.enabled=true`, inference relay on):

- The **agentd native sidecar** (init container with `restartPolicy: Always`) runs as uid 2000.
  Its binary comes from the digest-pinned agentd **image volume** (`/agentd`). It mounts
  `/platform` (PVC subPath), `/sandbox-runtime` (Memory emptyDir, shared with main) and the
  config and secret Memory emptyDirs.
- The **main `workspace` container** runs as uid 1000 with a read-only rootfs, drop ALL and
  RuntimeDefault seccomp. It mounts `/workspace`, `/home/sandbox`, `/tmp` and `/exchange`
  (PVC subPaths, RWO gp3 EBS in production). The harness comes from an image volume
  (`/opencode` or `/pi`), which agentd supervises. This container is where the terminal
  (pty), the agent's tool calls, git, language toolchains and builds run.
- **No in-pod image builds and no Docker.** The image factory builds on CodeBuild or GitHub
  runners (`api/internal/imagefactory/provider/`). No docker, podman or buildkit ships in the
  base catalog.
- **Egress** goes to the API (ClusterIP: resync-secrets, bootstrap), the relay router
  (ClusterIP), the event bus, and the internet (model providers, package registries, git).

---

## 3. Spike

Kit: `local/gvisor-spike/` (`netpath.sh`, `workspace.sh`, `probe.sh`, `probe.py`,
`kind-cilium.yaml`). Workflow: `.github/workflows/workspace-gvisor-spike.yml`. Each leg runs on
a fresh kind 1.35.5 cluster on a GitHub-hosted `ubuntu-24.04` runner (4 vCPU / 16 GiB), with
runsc from the latest gVisor release bundle installed on every node through
`local/lib/gvisor.sh`. That script uses the runsc defaults: the systrap platform, the Sentry
netstack, and `overlay2=root:self`.

### 3.1 Network path: gVisor × Cilium kubeProxyReplacement (the 2026-12-22 failure, reproduced and fixed)

Run [53208418998](https://github.com/lenaxia/LLMSafeSpaces/actions/runs/53208418998), job
"gVisor × Cilium KPR network path":
- **Cluster:** kind, 2 nodes, no kube-proxy, no kindnet, Cilium **1.17.6** (the prod pin),
  `kubeProxyReplacement=true`, native routing.
- **Pods:** one `curl` client pod per runtime (`runtimeClassName: runc` / `gvisor`) and a
  2-replica echo Deployment behind a ClusterIP Service.
- **Probes:** 20 attempts each, 3 s timeout, from `kubectl exec`. p50 includes about 95 ms of
  exec round trip, which is the runc pod-IP floor.

| Probe (20 attempts) | runc, socket-LB all namespaces (**prod today**) | gVisor, same | runc, `socketLB.hostNamespaceOnly=true` | gVisor, same |
|---|---|---|---|---|
| Cilium status | `Socket LB Coverage: Full` | | `Socket LB Coverage: Hostns-only` | |
| Service ClusterIP (TCP) | 20/20, 98 ms | **0/20** | 20/20, 98 ms | **20/20**, 116 ms |
| Service DNS name (TCP) | 20/20, 103 ms | **0/20** | 20/20, 103 ms | 20/20, 122 ms |
| Pod IP (TCP, no Service) | 20/20, 99 ms | **20/20**, 117 ms | 20/20, 98 ms | 20/20, 116 ms |
| kube-dns ClusterIP (UDP) | 20/20, 96 ms | **0/20** | 20/20, 95 ms | 20/20, 99 ms |
| apiserver ClusterIP (TLS) | 20/20, 107 ms | **0/20** | 20/20, 105 ms | 20/20, 147 ms |
| Internet HTTPS (by name) | 20/20, 156 ms | **0/20** | 20/20, 154 ms | 20/20, 258 ms |

Findings:

1. **This is exactly production's 2026-12-22 signature, with the full explanation.**
   - Pod-IP traffic works from gVisor and every ClusterIP fails. That includes **kube-dns**,
     so every lookup by name fails too, including internet names.
   - With socket-LB on in pod namespaces, the only service translation for pod traffic is in
     the host `connect()`/`sendmsg()` hooks, and a gVisor pod's netstack never calls them.
   - Production only looked "intermittent" and seemed "policy" shaped because of fallbacks it
     had: literal IPs and DNS answers cached by node-local paths. The datapath itself fails
     deterministically.
2. **`socketLB.hostNamespaceOnly=true` fixes every row.** Nothing else changed: same cluster,
   same pods, one Helm value plus a Cilium restart. The runc rows do not move (98 → 98 ms
   ClusterIP), so per-packet LB at the veth costs runc pods nothing measurable here.
3. **gVisor's network cost is visible but small for this workload.** It adds about 18 ms per
   short HTTP request (ClusterIP 116 vs 98 ms, exec included). The cold internet handshake was
   258 vs 154 ms here, but §3.2's two rounds showed no consistent internet-path penalty. The Sentry netstack does the TCP and TLS round
   trips in user space. Agent traffic is long-lived LLM streams plus package downloads, so
   this is a per-connection cost, not a per-token one.

### 3.2 Workspaces under gVisor (real controller-built pods)

Run [53208418998](https://github.com/lenaxia/LLMSafeSpaces/actions/runs/53208418998), job
"Workspaces under gVisor":
- **Chart:** the chart built from this commit, with `gvisor.enabled=true` (so the chart's
  RuntimeClass and `--default-runtime-class=gvisor`), `controller.agentdSidecar.enabled=true`,
  the inference relay on, and digest-pinned agentd/opencode/pi image volumes.
- **Cluster:** kind's default kindnet/kube-proxy CNI, so no Cilium socket-LB; §3.1 covers that.
  runsc is `release-20261231.0` with defaults.
- **Workspaces:** three real Workspace CRs:
  - `gv-oc`: opencode harness, chart default, so gVisor.
  - `rc-oc`: opencode harness, the admin opt-out (`spec.runtimeClass: ""` + annotation), so runc.
  - `gv-pi`: pi harness, gVisor.
- **Probes:** the battery (`probe.sh`) runs as uid 1000 in the `workspace` container, runc
  first, then gVisor. Round 2 ([53212335151](https://github.com/lenaxia/LLMSafeSpaces/actions/runs/53212335151)) re-ran it with the fixed dispatcher for the Python
  probes (inotify, fs, spawn), which round 1 skipped.

**Works unchanged under gVisor:**
- All three pods went Ready with **0 restarts** in any container. That covers the agentd
  native sidecar's startup probe gating main, `platform-init` and `platform-dirs`, and agentd
  supervising the harness.
- The pod carries `runtimeClassName: gvisor`, and the guest kernel reports `4.19.0-gvisor`.
- The harness answers:
  - opencode answers `GET /session` with 200 through agentd's auth.
  - pi answers `get_available_models` on its control RPC with **60 models**. That is the
    #2348 chain: the uid-2000-rendered config is read through the links by uid 1000 across
    the container split.
- The API's ClusterIP (the resync-secrets path) is reachable from all three workspaces,
  10/10.
- Image-volume overlays (`/agentd`, `/opencode`, `/pi`), PVC subPaths (`/workspace`,
  `/home/sandbox`, `/tmp`) and Memory emptyDirs all mount. Under gVisor every one of them
  appears as a 9p gofer mount (`ext4`/`overlay`/`tmpfs` under runc).
- pty (the terminal) works (`/dev/pts/0`). POSIX shm works. gcc, go, node, npm, tsc, git,
  sqlite and python all run.
- Suspend → resume under gVisor: the pod is rebuilt and Ready in **16.7 s / 16.4 s** (warm images).
  README-LLM's runc resume figure is ~13-19 s.
- There is no Docker, podman or socket in the image, under either runtime (as §2 says).

**Same under both runtimes, so not a gVisor gap:**
- `io_uring_setup` → EPERM, because RuntimeDefault seccomp blocks it under runc too.
- `ptrace(PTRACE_TRACEME)` works (strace/gdb-run shape: 60 syscall stops).
  `PTRACE_ATTACH` to a sibling → EPERM on **both**: the pod has no `CAP_SYS_PTRACE`, and Yama
  applies under runc. gVisor does not make debuggers worse than today.

**Latency** (wall seconds unless noted; **round 1 / round 2** on fresh runners, because runner speed varies about 1.6× between rounds; ratio = gVisor / runc within a round; "—" = that probe was skipped in round 1, see above):

| Operation | runc r1 / r2 | gVisor r1 / r2 | Ratio | What it stands for |
|---|---|---|---|---|
| 50 × `bash -c "cd; ls -la; git --version"` | 0.211 / 0.128 | 1.320 / 0.734 | 5.7-6.3× | one agent shell tool call: ~3-4 ms → ~15-26 ms |
| `/bin/true` spawn p50 (300×) | — / 0.34 ms | — / 1.91 ms | 5.6× | fork+exec |
| `stat()` µs/call (PVC / tmpfs) | — / 0.80, 0.75 | — / 3.03, 2.95 | 3.8-3.9× | metadata syscall |
| 5000 small files create / stat / unlink (PVC), ms | — / 91 / 8.5 / 32 | — / 233 / 46 / 63 | 2.6× / 5.4× / 2.0× | tree-walking tools |
| 20 × `python3 -c pass` | 0.673 / 0.402 | 1.359 / 0.837 | 2.0-2.1× | interpreter start |
| 20 × `node -e 0` | 0.891 / 0.535 | 1.917 / 1.103 | 2.1-2.2× |  |
| `git commit` of 2000 new files | 0.432 / 0.159 | 1.938 / 0.922 | 4.5-5.8× | metadata-heavy FS |
| 20 × `git status` (2000 files) | 0.382 / 0.154 | 0.966 / 0.433 | 2.5-2.8× | ~8-19 ms → ~22-48 ms each |
| `go build` cold (net/http + json) | 19.73 / 12.24 | 25.98 / 14.67 | **1.20-1.32×** | CPU-bound compile |
| `go build` warm (cache hit) | 0.121 / 0.073 | 0.608 / 0.273 | 3.7-5.0× | stat/open of the cache |
| `go test -count=1 strings` | 6.47 / 3.86 | 7.82 / 4.46 | 1.16-1.21× |  |
| `npm install typescript@5` | 1.53 / 1.04 | 3.25 / 1.50 | 1.45-2.1× | network + many small files |
| `tsc` one file | 1.17 / 0.79 | 1.56 / 0.94 | 1.19-1.34× |  |
| 4 KiB write+fsync p50 / p99 (PVC, 300×) | — / 0.16 / 0.45 ms | — / 0.15 / 0.22 ms | ≈1× | fsync is host-bound |
| 256 MiB write + fsync (PVC) | 0.432 / 0.211 | 0.524 / 0.159 | 0.75-1.2× | streaming I/O |
| 500 sqlite inserts, WAL, synchronous=FULL | 0.164 / 0.082 | 0.270 / 0.116 | 1.4-1.6× | fsync-bound |
| opencode `serve` → listening | 0.373 / 0.246 | 0.848 / 0.345 | 1.4-2.3× | harness start |
| opencode `GET /config` p50 (loopback) | 0.85 / 0.57 ms | 2.26 / 1.16 ms | 2.0-2.7× | per local API call |
| DNS lookup p50 (github.com) | — / 1.26 ms | — / 2.06 ms | 1.6× |  |
| shallow `git clone`, HTTPS TTFB, 40 MB download | 0.20 s, 52 ms, 1994 Mbit/s / 0.79 s, 147 ms, 930 Mbit/s | 0.41 s, 76 ms, 969 Mbit/s / 0.51 s, 69 ms, 1059 Mbit/s | noise | internet-bound; no consistent direction |

Reading:
- CPU-bound work (compiles, tests) costs **+16-34%**. fsync and streaming I/O cost nothing
  measurable (host-bound).
- fork/exec and metadata syscalls cost **2-6×**. In absolute terms that is about **+10-20 ms
  per shell tool call** and tens of ms per git operation on a 2000-file tree.
- An agent turn is dominated by model latency (seconds) plus a handful of tool calls. The
  expected added wall time is **well under a second per turn**. It is noticeable only in
  tool-call storms (a `find`/`grep` loop over a big tree, a large `npm install`).
- Internet throughput showed no consistent gVisor penalty across the two rounds. The §3.1
  TLS-handshake delta is within that noise too.
- Epic 51 AC-8's end-to-end "<30% on an LLM-coding session" still needs a real model. The
  spike has no provider credentials, so that measurement is phase 1's canary soak (§7).

**Compatibility, round 2** (the Python probes):
- inotify on the PVC and on the Memory emptyDir: **ok** under both runtimes (a watch and a
  write in the same sandbox).
- A unix socket on the shared `/sandbox-runtime` emptyDir: **ok**.

**Memory** (node-side pod cgroup, `memory.current`, MiB; idle is 30 s after Ready; r1 / r2):

| | runc (`rc-oc`) | gVisor (`gv-oc`) | gVisor pi (`gv-pi`) |
|---|---|---|---|
| idle total | 278 / 593 | 346 / 365 | 102 / 85 |
| idle anon / file | 250, 23 / 261, 326 | 28, 305 / 28, 325 | 19, 76 / 20, 59 |
| after the battery | 316 / 662 | 522 / 480 | — |

- The runc pod's total swings 278 → 593 MiB between rounds, because the host page cache
  charged to the pod (file 23 → 326 MiB) swings. The gVisor pod stays at 346-365 MiB. The
  gVisor cost therefore **does not show up as a reliable delta** at this resolution: it is
  smaller than the page-cache noise.
- Under gVisor almost everything is charged as file/shmem (the Sentry's memory file holds
  the guest's memory and its own file cache). The host's anon/file split stops meaning
  "process vs cache".
- **Upper bound on the fixed sandbox cost:** the *whole* gVisor pi pod (Sentry, gofer,
  agentd, pi) is 85-102 MiB idle. That matches the 50-100 MiB upstream estimate in
  `docs/operator/gvisor-benchmark.md:136`. §4.3's `overhead.podFixed.memory: 128Mi` is sized
  from this.
- Guest-reported RSS (opencode 426-436 MB under gVisor vs 196-210 MB under runc) counts
  differently inside the Sentry, so it is not comparable.

**Boot** (CR create → pod Ready, r1 / r2): gv-oc 54.8 / 61.6 s and rc-oc 58.8 / 49.3 s. Both include a **cold pull**
of the ~2 GB base image onto their node, so the two cannot be compared with each other.
gv-pi: 20.8 / 22.6 s (warm). gv-oc resume: 16.7 / 16.4 s (warm). The runtime is not the boot bottleneck;
image pulls are.


---

## 4. Design

### 4.1 Node pool: gVisor-capable nodes

| Option | Verdict | Why |
|---|---|---|
| **A. AL2023 managed node group, runsc installed at boot from launch-template user data** | **Recommended (v1)** | Nothing privileged runs in the cluster. The install happens before kubelet starts, so no pod can schedule onto a half-installed node and no running pod ever sees containerd restart. It uses the same AMI family as today. |
| B. AL2023 custom AMI (EC2 Image Builder bakes runsc) | Follow-up | It removes the boot-time download. It costs an AMI pipeline, and every EKS AMI bump means a rebake. Worth doing once the pool is stable. |
| C. The existing CDK `gvisor-installer` DaemonSet | **Retire** | It is privileged, with `hostPID`, `hostPath: /` and `nsenter` into PID 1 to restart containerd. That is the GuardDuty `ContainerMountsHostDirectory` / privileged-container finding class the sibling story is chasing (CDK `c5deb78` narrowed the alert filter around exactly this). It also restarts containerd under running pods, and it downloads the standalone GCS path, which upstream no longer publishes for the shim (§1, 2026-09 row). Its `GvisorReady` NodeCondition also cannot gate scheduling: node affinity matches labels, not conditions (`lib/gvisor-installer.ts:53-58` assumes otherwise). |
| D. Bottlerocket | Rejected | Its settings API has no way to register an extra containerd runtime, and the containerd config is generated and immutable (the CDK's original reason, `cluster-stack.ts:299-301`). Only a custom Bottlerocket variant build would work, which is an OS-build pipeline of our own. |
| E. Fargate / EKS Auto Mode | Rejected | No custom runtimes. Fargate also lacks EBS PVCs and image volumes, both of which the workspace pod needs (§2). |
| F. Kata / Firecracker microVMs instead of gVisor | Out of scope | A stronger boundary, but it needs bare-metal or nested-virt instances, which changes the cost envelope. Recorded in Epic 51's alternatives table. |

**Option A, concretely** (CDK, `lib/cluster-stack.ts`: a new `WorkspaceGvisorNodes` group):

- **Arch and instances:** follow the Graviton migration (`armNodeInstanceTypes`, r7g/r6g/r8g
  .2xlarge). gVisor publishes `aarch64` bundles and systrap supports arm64. Keep x86
  `m6a.xlarge` as a fallback list while x86 is still enabled.
- **Labels and taints:** the node group sets the label `llmsafespaces.dev/runtime=gvisor` and
  the taint `llmsafespaces.dev/runtime=gvisor:NoSchedule`. Only pods whose RuntimeClass carries
  the matching toleration (§4.3) land there. System DaemonSets (Cilium, EBS CSI, vector,
  node-exporter) already tolerate everything.
- **AZs:** the group must cover **every AZ that holds a workspace PV**. EBS volumes are
  AZ-bound, so a workspace whose PV lives in an AZ with no gVisor node stays Pending forever.
- **User data** (MIME multipart, before nodeadm):
  1. A shell part downloads `gvisor-$(uname -m).tar.zstd` for a **pinned** release tag from an
     S3 mirror (populated by a CDK asset from the GitHub release, so no GitHub dependency at
     boot). It verifies the **pinned** sha512 stored in CDK, not only the release's
     `SHA512SUMS`. It then installs `runsc`, `containerd-shim-runsc-v1` and `gvisor-bin/` to
     `/usr/local/bin`, and writes `/etc/containerd/runsc.toml`:
     ```toml
     [runsc_config]
       platform = "systrap"      # KVM needs .metal; systrap is the default and what the spike ran
       overlay2 = "root:self"    # default; rootfs is read-only anyway
       # network stays "sandbox" (the Sentry netstack). NOT "host": host networking
       # hands the host kernel's TCP/IP stack back to tenant code.
     ```
  2. A nodeadm `NodeConfig` part, `spec.containerd.config`, which nodeadm merges into the
     generated config:
     ```toml
     [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.runsc]
       runtime_type = "io.containerd.runsc.v1"
     [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.runsc.options]
       TypeUrl = "io.containerd.runsc.v1.options"
       ConfigPath = "/etc/containerd/runsc.toml"
     ```
  If the install fails, the script exits non-zero before nodeadm runs, so the node never
  joins. That is fail-closed: capacity is lost, but no node is ever mislabeled as gVisor.
- **Upgrades:** bump the pin and its sha512 in CDK. The launch template changes, so the
  managed node group does a rolling replace. Workspaces move at drain (a suspend/resume
  equivalent).

### 4.2 Cilium: `socketLB.hostNamespaceOnly=true` (prerequisite, lands first)

In ops-prod `kubernetes/apps/kube-system/cilium/app/helm-release.yaml`:

```yaml
    kubeProxyReplacement: true
    socketLB:
      hostNamespaceOnly: true   # gVisor pods' netstack never hits the host connect() hook
```

Effect: pod-namespace ClusterIP traffic, for runc and gVisor alike, is load-balanced per
packet at the pod's veth (tc), which is exactly what Cilium does without socket-LB. The host
namespace (node processes, hostNetwork pods) keeps socket-LB. Cost: one DNAT/reverse-NAT
lookup per packet instead of one translation per connect. Cilium documents it as the
supported mode for Istio sidecars, KubeVirt, Kata and gVisor. It is independent of gVisor and
safe to ship and soak on its own (§5 phase 0). Verify with
`cilium-dbg status --verbose | grep "Socket LB"` and a ClusterIP probe from a workspace.

The 2026-12-22 observations that looked like intermittent **policy** failures (the kube-dns
`toEndpoints` rule "denying and allowing the identical query") are consistent with the same
cause: kube-dns is reached through a ClusterIP too. §3.1 measures DNS separately.

### 4.3 RuntimeClass and scheduling

One owner: **the chart**. CDK stops creating its own `gvisor` RuntimeClass, because two
writers of one object are not a design. The chart template gains two optional blocks, both
empty by default so today's render does not change:

```yaml
apiVersion: node.k8s.io/v1
kind: RuntimeClass
metadata: {name: gvisor}
handler: runsc
overhead:                       # gvisor.overhead (default: none)
  podFixed: {cpu: 50m, memory: 128Mi}   # §3.2: whole gVisor pi pod 85-102 MiB idle
scheduling:                     # gvisor.scheduling (default: none)
  nodeSelector: {llmsafespaces.dev/runtime: gvisor}
  tolerations:
    - {key: llmsafespaces.dev/runtime, operator: Equal, value: gvisor, effect: NoSchedule}
```

- `scheduling` is merged into every pod that names the class by the RuntimeClass admission
  controller. pod_builder changes nothing, and its `kubernetes.io/arch` selector
  (`pod_builder.go:708-716`) composes with it.
- `overhead.podFixed` makes the scheduler, the kubelet's pod cgroup limit and ResourceQuota
  account for the Sentry and gofer. Without it, gVisor nodes overcommit by the overhead ×
  pods, and the pod cgroup's memory limit (the workspace's "maximum", design
  NNNN_2026-12-27) silently includes the Sentry. The tenant then gets less than they were
  sold.
- This chart addition is the only code change the rollout needs. It ships as its own PR with
  helm unit tests (the `helm/epic51_chart_test.go` pattern): empty renders byte-identical
  output, and set renders the blocks. It is deliberately **not** in this PR. Item 4 asked for a
  change only if one is needed to make `runtimeClassName` configurable, and it already is.

### 4.4 Controller: per-instance default and per-workspace override

This already exists and stays as is:

- **Per instance:** `gvisor.enabled` renders `--default-runtime-class=gvisor`
  (`helm/templates/controller-deployment.yaml:275-280`, `controller/main.go:315-320`).
- **Per workspace:** `spec.runtimeClass` plus the admin annotation
  `llmsafespaces.dev/allow-runtime-class-override: "true"`. `""` means runc. The webhook
  denies the field without the annotation (`workspace_webhook.go:47-85`). The API does not
  expose it, so tenants cannot opt themselves out. Opt-out stays kubectl/cluster-admin only.
  The kubernetes-mcp design (k8s-mcp §0.3, #2510) already plans to pin its granted workspaces
  to runc this way if needed.

**Default on for new workspaces? Yes**, once phase 1's soak (§5) passes the gates in §7.
Multi-tenant arbitrary code is the case gVisor exists for (Epic 51 "Why gVisor";
`docs/operator/multi-tenant.md:86`: "the primary control against kernel-exploitation
container escape"). The chart default (`gvisor.enabled: false`) stays off for
single-tenant/dev installs, as Epic 51 AC-8 wants. The production overlay turns it on.

Small follow-ups (not blocking; each no-op by default):

1. `status.runtimeClass` on the Workspace, plus a pod label, so migration progress and drift
   are one `kubectl get` away (§5 phase 3 needs it).
2. Surface a pod-admission failure (`RuntimeClass "gvisor" not found`, or an unsatisfiable
   `scheduling`) as a Workspace condition. Today that is a silent Pending; the ops runbook
   `llmsafespaces-workspace-stuck-creating.md:33-46` is the manual version.

---

## 5. Migration

No data migration is needed. The PVC bytes, ownership (uid 1000/2000, gid 1000) and modes are
runtime-independent. What moves is where the pod runs and under which runtime, and that
happens only at a pod build (§1: no drift detection).

| Phase | Change | Gate to proceed | Reversible by |
|---|---|---|---|
| 0 | Cilium `socketLB.hostNamespaceOnly=true` (ops-prod) | 24 h: no ClusterIP/DNS regressions for runc workspaces (resync-secrets, relay, event bus); Hubble drop metrics flat | Revert the value |
| 1 | CDK `WorkspaceGvisorNodes` (desired 1) + chart `gvisor.overhead/scheduling` values, with **`gvisor.enabled` still false**; remove the CDK installer DaemonSet and RuntimeClass | Canary: the owner's workspaces get `spec.runtimeClass: gvisor` + annotation via kubectl, then a refresh. 48 h soak under real use against §7's checklist | Annotation + `spec.runtimeClass: ""`, refresh |
| 2 | ops-prod `gvisor.enabled: true` | Every new create, resume and refresh runs gVisor. Existing pods migrate at their natural next rebuild (idle-suspend → resume). Watch boot p95, OOMKills and restarts for 1 week | `gvisor.enabled: false` |
| 3 | Forced migration of the rest: list workspace pods with an empty `runtimeClassName` that are not admin-opted-out, then refresh them in batches of 5 at low activity (suspend → resume, the same path as idle suspend) | All pods on runsc except recorded opt-outs | Per-workspace opt-out |
| 4 | Shrink the general pool to system + opted-out capacity | 2 weeks after phase 3 with no rollback | Scale it back up |

Sessions survive a rebuild the way they survive idle suspend today: state is on the PVC and
the harness restarts. Phase 3 therefore uses suspend/resume, not pod deletion under a running
turn.

---

## 6. Compatibility gaps and mitigations

| # | Gap | Evidence | Impact | Mitigation |
|---|---|---|---|---|
| G0 | **ClusterIP, and therefore DNS, is dead from gVisor pods under Cilium KPR + pod-namespace socket-LB** | §3.1: 0/20 on every Service path; pod IP 20/20 | Total. This is why production turned gVisor off | `socketLB.hostNamespaceOnly=true` (§4.2), **phase 0, before any gVisor pod**. §3.1 measured it as a complete fix |
| G1 | **The cgroup v2 interface files are absent inside the sandbox.** `/sys/fs/cgroup/memory.max`, `memory.current` and `cpu.max` return ENOENT, and `/proc/meminfo` reports the **host's** 16 GiB, not the pod's 2 GiB limit | §3.2 `cgroup.*` rows | agentd's memory guards read exactly these files: `memory_pressure.go:219`, `board_pressure.go:307-309` (SpawnDefer / the #1747 pressure latch), `socket_metrics.go:52-55`, `sysmetrics.go:70,85`. They fall back to `/proc/meminfo`, so under gVisor the board's spawn-defer floor and the memory-pressure warning compare against the node's memory. **They will not arm before the pod is OOM-killed.** Runtimes that size themselves from cgroups (JVM, Node's `availableMemory`, automaxprocs) see the node too. `GOMAXPROCS` is already set by env (`pod_builder.go:654`) | Before phase 2: the controller injects the container's memory and CPU **limits** through the downward API (`resourceFieldRef: limits.memory/limits.cpu`) as `LLMSAFESPACES_MEMORY_LIMIT_BYTES` / `_CPU_LIMIT`. agentd uses them as the denominator when `memory.max` is absent, and reads usage from the sandbox's `/proc/meminfo` (`MemTotal − MemAvailable`, which gVisor computes per sandbox). Also set `NODE_OPTIONS=--max-old-space-size` and `JAVA_TOOL_OPTIONS=-XX:MaxRAM` from the same values. This is a small, runtime-independent agentd + pod_builder change with its own tests. It is a no-op under runc, where `memory.max` exists |
| G2 | The guest's memory **and its file cache** are charged as pod file/shmem (gv-oc file 305-325 MiB idle, 437-545 MiB after the battery) | §3.2 memory table | Totals matched runc within page-cache noise. But if the host cannot reclaim the Sentry's cache at the limit the way it reclaims runc page cache, I/O-heavy workspaces reach OOM earlier. The spike did not test this | `overhead.podFixed.memory` covers idle (§4.3). Phase 1 runs a deliberate fill-to-limit test (a large `npm install` plus builds at a 2 GiB limit) and watches `memory.events` `oom_kill`. If it OOMs where runc does not, raise the overhead or cap the Sentry's cache |
| G3 | fork/exec and metadata syscalls are 2-6× slower | §3.2 latency table | ~+20 ms per shell tool call, 2-5× on git over big trees | Accept (per-turn cost well under 1 s). The per-workspace runc opt-out (§4.4) exists for measured outliers. Revisit platform=KVM only if metal instances ever make sense |
| G4 | Netstack cost | §3.1: +~18 ms per short in-cluster request. §3.2: download and TTFB showed no consistent direction over two rounds (0.49× then 1.14×) | Small | Accept. Re-measure on EKS in the soak (the ENA path differs from kind's veth) |
| G5 | inotify | §3.2 round 2: **ok** on the PVC and the Memory emptyDir for watch+write inside the sandbox. Writes from **outside** the sandbox (another pod on a shared volume, the host) are not delivered to gVisor watches on gofer mounts | None today: agentd already polls its config layer (`cmd/workspace-agentd/xdg_config_layer.go:391-397`) instead of trusting inotify under the sandbox runtime, and no workspace volume is shared across pods | Keep polling for cross-boundary signals. G6 covers the RWX case |
| G6 | **RWX / cross-pod shared volumes are unmeasured** | kind has no RWX. The #1709 runsc×RWX leg never ran (§1) | Nothing today: production workspaces use RWO gp3 only. It becomes relevant for design 0068's `/shared` | Gate 0068's implementation on a real-cluster runsc×RWX leg (EFS or Longhorn): file visibility latency across pods, inotify (expected **not** to fire for writes from another sandbox, because gVisor only sees its own mutations on gofer mounts), and fsync. Use gVisor mount hints (`dev.gvisor.spec.mount.<vol>.share=shared`) if coherence needs them |
| G7 | Docker/podman inside the workspace | None ships (§2). S5.7 found rootless podman only works in host-userns mode under gVisor, and full builds are blocked by google/gvisor#13944 | None today | Keep image builds off-pod (the image factory). Any future in-pod container feature needs its own design under gVisor |
| G8 | Debuggers | TRACEME works; ATTACH is EPERM on **both** runtimes | None new | None needed. `gdb -p`/`py-spy` need `CAP_SYS_PTRACE` on either runtime |
| G9 | Host-side observability: GuardDuty runtime monitoring and Falco (removed 2027-01-01, ops-prod #66) see the Sentry, not guest processes | Architecture | Process-level findings inside workspaces become invisible to host eBPF agents | Tell the sibling egress/GuardDuty story. Network-level detection (VPC flow logs, Hubble) is unaffected. gVisor's own `runsc` trace points (seccheck) can feed a collector if process-level visibility is required |
| G10 | The CDK installer's pinned GCS download path | `lib/gvisor-installer.ts` uses `storage.googleapis.com/…/20260622`. Upstream stopped publishing the shim there (§1), and the repo moved to `gvisor/gvisor` (this PR's `gvisor.sh` fix: `google/gvisor`'s first redirect is now the rename) | A new node may fail to install | Replaced by §4.1 option A (pinned bundle from an S3 mirror, pinned sha512) |

## 7. Rollout gates (what "soak passed" means)

- resync-secrets pull-back, the relay, the event bus, board presence and previews work from a
  gVisor workspace (the 2026-12-22 failure class is re-tested first).
- Boot and resume p95 within 1.5× of the runc figure (README-LLM: ~13-19 s resume).
- No OOMKill attributable to the overhead. A deliberate fill-to-limit test (G2) OOMs no
  earlier than under runc.
- The §6 gap list holds: no new user-visible breakage reported beyond it.
- GuardDuty: no new runtime findings from the gVisor pool. gVisor pods produce *fewer* host
  syscalls to observe. Check that the runtime-monitoring agent still sees process events,
  because GuardDuty's eBPF agent observes the Sentry, not the guest processes. That is a
  visibility change the sibling story must know about.

---

## 8. Rollback

- **One workspace:** `kubectl annotate workspace <id> llmsafespaces.dev/allow-runtime-class-override=true`
  plus `kubectl patch workspace <id> --type merge -p '{"spec":{"runtimeClass":""}}'`, then a
  refresh. The pod rebuilds under runc on the general pool (it carries no gVisor toleration).
- **The instance:** ops-prod `gvisor.enabled: false`. New builds are runc immediately. Running
  pods move at the next rebuild, or with a phase-3-style batched refresh. This is what
  2026-12-22 did, and it is the whole rollback. No data is involved.
- **Cilium:** `hostNamespaceOnly` can stay. It is correct for runc pods too. Revert it only if
  phase 0 itself regressed.
- **Precondition:** rollback needs runc capacity, so the general pool keeps headroom until
  phase 4 plus 2 weeks. With cluster-autoscaler/Karpenter this is just its max size.

---

## 9. Cost

Inputs:
- **Per-workspace overhead (§3.2):** ≤ ~100 MiB fixed memory (sized as 128Mi). CPU is +16-34%
  on compiles, 2-6× on syscall-bound bursts. Bursts run inside the same CPU limit,
  so the effect is longer wall time, not more reserved CPU.
- **Workspace sizing (design NNNN_2026-12-27):** a guaranteed memory request (owner value
  4 GiB) and a CPU request of 500m.

| Item | Estimate |
|---|---|
| `overhead.podFixed` 128Mi / 50m per pod | 3% of a 4 GiB workspace request. At 30 workspaces: 3.75 GiB plus 1.5 vCPU of reservations. That is < 0.1 of an r7g.2xlarge (64 GiB) on memory and ~0.2 on CPU |
| Dedicated pool fragmentation | The gVisor pool must exist in every AZ that holds workspace PVs (§4.1). The floor is 1 node per such AZ, where a shared pool could pack them. At today's scale (well under 2 nodes of workspaces) that is **+1 to +2 nodes** during migration. After phase 4 the general pool shrinks by about the same amount |
| Instance price | r7g.2xlarge ≈ $0.43/h on demand (≈ $310/month), spot roughly ⅓ of that; m6a.xlarge ≈ $0.17/h (approximate us-west-2 list prices). Net steady-state delta after phase 4: **≈ $0-300/month** at current scale, dominated by the per-AZ floor, not by overhead |
| CPU time | Syscall-heavy agent work finishes later, inside the same limits. More node CPU-seconds are consumed per turn, but idle-dominated workspaces (waiting on the model) keep reservations flat. The soak measures the real utilisation delta |
| Engineering | CDK node group + user data (§4.1). Chart `overhead/scheduling` values (§4.3). The G1 agentd/pod_builder limit-env change. The Cilium value (§4.2). Each is an independent, no-op-by-default PR |

No cost comes from the runtime itself: gVisor is free software and needs no special
instances (systrap; no `.metal`, no nested virtualisation).
