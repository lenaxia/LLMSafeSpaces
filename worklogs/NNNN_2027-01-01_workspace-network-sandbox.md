# Workspace network sandbox (tsk-mild-uniform-reviews)

GuardDuty, 2026-12-27..30: four sev-8 findings on prod nodes. Lookups of
`169.254.169.254.nip.io` (an IMDS DNS-rebind probe) came from 3 nodes and
`manhwahub.to` from 1, most likely from workspace pods through CoreDNS.
Node credentials were not reached (IMDSv2 with hop limit 1; CloudTrail
clean).

## Root cause

- ops-prod `helm-release.yaml` sets `networkPolicy.workspaceEgress.enabled:
  false`. Its comment names the CNP `workspace-egress-allowlist` as the
  authority, but ops-prod #18 (2db3c55, 2026-12-26) deleted that CNP at
  operator request. So workspace pods had no egress policy at all.
- Nothing checked that a declared replacement existed.

## Design

- The egress NP (allow side) subtracts every internal range from
  `0.0.0.0/0` and `::/0`, adds the new `networkPolicy.clusterCIDRs`, and
  skips ports 53/853.
- Cilium `egressDeny` CNP (deny side, non-widening). It always renders
  when `networkPolicy.cilium.enabled` is set. `enableDefaultDeny` is off,
  so it never closes the internet on its own.
- Render guards: the NP cannot be disabled without a replacement, and the
  production profile requires the CIDRs.
- Controller gate: no pod until the declared policies and the resolver
  exist.
- Workspace-only CoreDNS: refuses rebind names by qname.

## Assumptions and how each was checked

1. **Prod runs Cilium 1.17.6 with ENI IPAM and KPR, VPC 10.42.0.0/16,
   service CIDR 172.20.0.0/16.**
   - ops-prod `kube-system/cilium/app/helm-release.yaml`.
   - llmsafespaces-aws-cdk `lib/network-stack.ts`.
   - From inside a prod workspace: pod IP 10.42.9.220, resolv.conf
     nameserver 172.20.0.10.
2. **A Cilium deny overrides allows from any policy.** Cilium 1.17 docs,
   "Simple Egress Deny".
3. **Cilium CIDR selectors don't match cluster endpoints or nodes**, so
   entities and endpoint selectors are needed for those. Cilium 1.17 docs,
   "IP/CIDR based".
4. **A namespaced CNP selector that names the namespace key in
   matchExpressions is not re-scoped to the policy's namespace.** Cilium
   v1.17.6 `pkg/k8s/apis/cilium.io/utils/utils.go` `getEndpointSelector`
   plus `EndpointSelector.HasKey`, which checks matchExpressions.
5. **NotIn matches identities without the key, such as world.** That is
   k8s label-selector semantics. Each namespace NotIn selector therefore
   carries an `Exists` guard, which matches what Cilium itself adds for
   CCNPs. Pinned by `TestSandbox_CiliumDeny_RendersEvenWithEgressNPOff`.
6. **Cilium DNS L7 rules cannot deny names, and an L4-only allow on the
   same port disables them.** Cilium 1.17 docs, "Layer 7 Examples". This is
   why the design uses a dedicated CoreDNS.
7. **Core CoreDNS cannot filter answers.** The in-tree plugin list
   (coredns.io/plugins, v1.14.6) has nothing for it. This is residual risk,
   documented.
8. **The `template` plugin matches the lower-cased qname, with
   `fallthrough`.** The plugin README. The patterns also carry `(?i)`.
9. **`net.ipv4.ip_unprivileged_port_start` is a safe sysctl.** Kubernetes
   has listed it as safe since 1.22. The kind e2e shows whether it is
   accepted.

## Still to be proven by CI (kind + Cilium e2e)

- The IMDS stand-in (a lo address on the worker) answers from a pod in
  phase 0.
- All four policy modes refuse every internal target, while the internet,
  the API and DNS work.
