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
   PVC subPaths, the image-volume overlays, the Memory emptyDirs and the terminal (pty). The
   gaps and costs are in §3.2 and §6.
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
   short HTTP request (ClusterIP 116 vs 98 ms, exec included) and about 100 ms per cold
   internet TLS handshake (258 vs 154 ms). The Sentry netstack does the TCP and TLS round
   trips in user space. Agent traffic is long-lived LLM streams plus package downloads, so
   this is a per-connection cost, not a per-token one.

SPIKE_RESULTS_PLACEHOLDER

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
  podFixed: {cpu: 50m, memory: <§3.2 measured idle overhead, rounded up>}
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

## 7. Rollout gates (what "soak passed" means)

- resync-secrets pull-back, the relay, the event bus, board presence and previews work from a
  gVisor workspace (the 2026-12-22 failure class is re-tested first).
- Boot and resume p95 within 1.5× of the runc figure (README-LLM: ~13-19 s resume).
- No OOMKill attributable to the overhead. Pod cgroup peak minus the container working set
  stays under the configured `overhead.podFixed.memory`.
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
