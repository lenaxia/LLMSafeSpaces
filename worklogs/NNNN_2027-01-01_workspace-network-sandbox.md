# Worklog: Workspace network sandbox (tsk-mild-uniform-reviews)

**Date:** 2027-01-01
**Session:** P0 GuardDuty follow-up — workspace egress denies internal ranges and refuses DNS-rebind names (PR #2834)
**Status:** In Progress

---

## Objective

GuardDuty, 2026-12-27..30: four sev-8 findings on prod nodes. Lookups of
`169.254.169.254.nip.io` (an IMDS DNS-rebind probe) came from 3 nodes and
`manhwahub.to` from 1, most likely from workspace pods through CoreDNS.
Node credentials were not reached (IMDSv2 with hop limit 1; CloudTrail
clean).

Close workspace access to INTERNAL ranges (link-local/IMDS, VPC, node,
pod, kube API) and refuse DNS-rebind names, keeping workspace internet
egress unfiltered (owner ruling). The deny must hold even when an operator
disables the chart NetworkPolicy in favour of a CNP.

---

## Work Completed

### Root cause

- ops-prod `helm-release.yaml` sets `networkPolicy.workspaceEgress.enabled:
  false`. Its comment names the CNP `workspace-egress-allowlist` as the
  authority, but ops-prod #18 (2db3c55, 2026-12-26) deleted that CNP at
  operator request. So workspace pods had no egress policy at all.
- Nothing checked that a declared replacement existed.

### Design (four layers)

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

### Review round 0 and CI fixes

- **CI: workspace-dns crashloop** (the sandbox e2e, the K1–K4 lifecycle
  and the pi e2e all died waiting for the resolver rollout). The
  `registry.k8s.io/coredns/coredns` image's `/coredns` carries the file
  capability `cap_net_bind_service=+ep` (coredns `Dockerfile`: `setcap`).
  With `capabilities.drop: [ALL]` the capability is outside the bounding
  set and `execve` fails with EPERM, so the container never starts. Fixed
  to the upstream CoreDNS shape: `drop: [ALL]` + `add: [NET_BIND_SERVICE]`
  (allowed by the restricted Pod Security Standard); the
  `ip_unprivileged_port_start` sysctl is dropped. Chart test pinned.
- **CI: lint** — `controller/main.go` `main` was 367 lines (funlen 350).
  The sandbox flags moved into `registerSandboxNetworkFlags()` /
  `sandboxNetworkFlagValues.mustParse()`.
- **Review `cnp-empty-tocidrset-null`** — with every deny list emptied the
  CNP rendered a bare (null) `toCIDRSet`. The rule is now guarded; new
  test `TestSandbox_CiliumDeny_EmptiedDenyListsRenderNoNullCIDRSet` (fails
  on the old template).
- **Review `e2e-rebind-zone-fallthrough`** — the e2e now also requires
  `203-0-113-5.nip.io` (rebind zone, public address) → NOERROR, observing
  the real resolver's `template` fallthrough.
- **Review `worklog-format-deviation`** — this file restructured to the
  README-LLM template.

---

## Key Decisions

- **CoreDNS resolver, not a Cilium DNS rule, for the rebind refusal.**
  Cilium L7 DNS rules can only allow-list names; an L4-only allow on port
  53 from another policy disables them; `toFQDNs` is not allowed in
  `egressDeny`. The cluster CoreDNS is not chart-owned and, with ENI IPAM,
  cannot tell workspace source IPs apart. A resolver only workspace pods
  use is scoped by construction.
- **Both safe-by-default options**: the non-widening deny always renders
  on Cilium, AND disabling the NP without a declared replacement fails the
  render (the controller gate then holds pods while a declared policy is
  missing).
- **ops-prod re-enables the chart NP** (the exact values are in the PR
  body) rather than restoring the deleted CNP.

### Assumptions and how each was checked

1. **Prod runs Cilium 1.17.6 with ENI IPAM and KPR, VPC 10.42.0.0/16,
   service CIDR 172.20.0.0/16.** ops-prod
   `kube-system/cilium/app/helm-release.yaml`; llmsafespaces-aws-cdk
   `lib/network-stack.ts`; from inside a prod workspace: pod IP
   10.42.9.220, resolv.conf nameserver 172.20.0.10.
2. **A Cilium deny overrides allows from any policy.** Cilium 1.17 docs,
   "Simple Egress Deny".
3. **Cilium CIDR selectors don't match cluster endpoints or nodes**, so
   entities and endpoint selectors are needed for those. Cilium 1.17 docs,
   "IP/CIDR based".
4. **A namespaced CNP selector that names the namespace key in
   matchExpressions is not re-scoped to the policy's namespace.** Cilium
   v1.17.6 `pkg/k8s/apis/cilium.io/utils/utils.go` `getEndpointSelector`
   plus `EndpointSelector.HasKey`.
5. **NotIn matches identities without the key, such as world.** Each
   namespace NotIn selector carries an `Exists` guard. Pinned by
   `TestSandbox_CiliumDeny_RendersEvenWithEgressNPOff`.
6. **Core CoreDNS cannot filter answers** (in-tree plugin list, v1.14.6).
   Residual risk, documented in `docs/operator/networking.md`.
7. **The `template` plugin matches the qname with `fallthrough`.** Checked
   against a real CoreDNS v1.14.6 binary with the rendered Corefile:
   `169.254.169.254.nip.io`, `a9fea9fe.nip.io`, `10-0-0-1.sslip.io`,
   `x-10-0-0-1.example.com` → REFUSED; `203-0-113-5.nip.io`,
   `1.2.3.4.sslip.io`, `github.com` → NOERROR.

---

## Blockers

None. `docs/security/guardduty-risk-registry.md` waits on #2827 (still
open); add the sandbox line there once it lands.

---

## Tests Run

- `go test ./helm/ -run TestSandbox` — pass (the new emptied-lists test
  fails against the pre-fix template).
- `go test -short ./controller/internal/workspace/` — pass.
- `golangci-lint run ./controller/...` (v2, repo `.golangci.yml`) — 0
  issues.
- Rendered Corefile run under CoreDNS v1.14.6 locally (results above).
- `bash -n scripts/workspace-egress-sandbox-e2e.sh` — ok. The kind +
  Cilium e2e runs in CI (`workspace-egress-sandbox-e2e.yml`).

---

## Next Steps

- Watch PR #2834 CI: the sandbox e2e, the K1–K4 lifecycle and the pi e2e
  must now get past the workspace-dns rollout.
- After release: apply the ops-prod `networkPolicy:` change from the PR
  body (cluster side), recycle workspaces, then drop
  `workspaceDNS.legacyClusterDNSEgress`.

---

## Files Modified

- `.github/workflows/workspace-egress-sandbox-e2e.yml`
- `CHANGELOG.md`
- `controller/internal/controller/controller.go`
- `controller/internal/controller/eventbuswiring/eventbus_wiring_envtest_test.go`
- `controller/internal/controller/setup_wiring_envtest_test.go`
- `controller/internal/workspace/network_policy.go`
- `controller/internal/workspace/phase_creating.go`
- `controller/internal/workspace/reconciler.go`
- `controller/internal/workspace/sandbox_network.go`
- `controller/internal/workspace/sandbox_network_test.go`
- `controller/main.go`
- `docs/architecture/threat-model.md`
- `docs/operator/networking.md`
- `docs/reference/helm-values.md`
- `helm/chart_test.go`
- `helm/networkpolicy_sandbox_test.go`
- `helm/templates/_helpers.tpl`
- `helm/templates/controller-deployment.yaml`
- `helm/templates/rbac.yaml`
- `helm/templates/workspace-dns.yaml`
- `helm/templates/workspace-network-policy.yaml`
- `helm/templates/workspace-sandbox-cilium.yaml`
- `helm/values.yaml`
- `scripts/workspace-egress-sandbox-e2e.sh`
- `worklogs/NNNN_2027-01-01_workspace-network-sandbox.md`
