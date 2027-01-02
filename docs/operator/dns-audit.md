# Workspace DNS audit log

Every DNS query a workspace pod makes is recorded with the workspace id, pod, query name and type, answers, and a timestamp. Records are kept for 30 days in a CloudWatch Logs group that only platform admins can read. The log lets an admin trace a DNS finding (GuardDuty, the Route 53 Resolver query log) back to the workspace and session that made the lookup.

To trace a finding, see the runbook: [Tracing a GuardDuty DNS finding](../runbooks/guardduty-dns-finding.md).

## On this page

- [Why this exists](#why-this-exists)
- [Design choice: Hubble, not the CoreDNS log plugin](#design-choice-hubble-not-the-coredns-log-plugin)
- [How it works](#how-it-works)
- [What a record contains](#what-a-record-contains)
- [Retention and storage](#retention-and-storage)
- [Privacy and access](#privacy-and-access)
- [Chart values](#chart-values)
- [Cluster-side change (ops repos)](#cluster-side-change-ops-repos)
- [Verify](#verify)
- [Limitations](#limitations)

## Why this exists

GuardDuty DNS findings, such as `UnauthorizedAccess:EC2/MetadataDNSRebind` (a lookup of `169.254.169.254.nip.io`) and `Trojan:EC2/PhishingDomainRequest!DNS`, name the EC2 instance that sent the query to the VPC resolver. Pods resolve names through CoreDNS, which forwards cache misses to the VPC resolver. Cilium also masquerades pod egress to the node IP. So a finding names a node, or the node running CoreDNS, never the pod. The Route 53 Resolver query log has the same limit: nearly every query in it comes from the two CoreDNS pod IPs. Before this change there was no record of which pod asked. Findings from 2026-12-27 to 2026-12-30 could not be attributed, and records that were never captured cannot be recovered.

## Design choice: Hubble, not the CoreDNS log plugin

The prod cluster runs Cilium 1.17.6 with Hubble enabled (`llmsafespaces-ops-prod`, `kubernetes/apps/kube-system/cilium/`), so both options were available.

| | Hubble L7 DNS + static exporter (chosen) | CoreDNS `log` plugin |
|---|---|---|
| Pod identity | Pod name and labels (workspace id, owner) in the record itself | Client IP only. Mapping an IP to a pod needs a time-indexed IP→pod history, and ENI IPs are reused (`awsReleaseExcessIPs`). |
| Answers | Yes: IPs, CNAMEs, TTL, rcode | No (the plugin logs name, type, rcode, size, duration) |
| Queries that bypass CoreDNS | Direct queries are blocked rather than logged: the chart's egress policy allows port 53 only to the workspace resolver (and kube-dns while it is open). `publicResolvers: always` and `resolverCIDRs` add proxied (logged) direct paths, at the cost of allowing them. | No: a pod querying 8.8.8.8 or the VPC resolver directly is invisible |
| Scope | Filtered at the source: the exporter writes only workspace-pod DNS flows | Every query in the cluster, including system pods and ndots search-path expansion (about 5 lines per lookup). Scoping by client IP doesn't work with ENI IPs. |
| IaC | Cilium HelmRelease + chart (Flux-managed) | CoreDNS here is EKS-bootstrapped and not in any IaC repo, so an upgrade can overwrite the Corefile |
| Cost | Hubble is already running. The DNS proxy adds one userspace hop per query (sub-millisecond). Export volume is workspace DNS only. | Cheap per query, but the volume is cluster-wide |
| Risk | DNS for workspace pods goes through the cilium-agent DNS proxy, so a cilium-agent restart briefly interrupts their DNS on that node | None to the data path |

Hubble is complete where it matters (identity and answers, attributed at capture) and costs less in volume. The risk is a short DNS interruption during cilium-agent rollouts on the affected node. That is accepted, and [Verify](#verify) is rerun after every Cilium upgrade.

## How it works

```
workspace pod ──DNS──▶ Cilium DNS proxy ──▶ CoreDNS / public resolver
                          │  (L7 rule from the chart's dnsAudit CiliumNetworkPolicy)
                          ▼
                 Hubble flow (query + answer, pod labels)
                          │  static exporter, allowList = workspace pods + protocol dns
                          ▼
        /var/run/cilium/hubble/events.log on each node (rotated, ≤ 300 MB)
                          │  Vector DaemonSet: file source → remap (workspace_id, flat record)
                          ▼
        CloudWatch Logs /llmsafespaces/prod/workspace-dns  (30 days, KMS, admin-only read)
```

1. **Chart** (`networkPolicy.dnsAudit.enabled`, `helm/templates/workspace-dns-audit-cnp.yaml`). This is a `CiliumNetworkPolicy` on the workspace pods with `enableDefaultDeny` false for egress and ingress, so it never puts a pod into default-deny. Every rule is port 53 with `matchPattern: "*"`: to the chart's workspace resolver (`workspaceDNS.enabled`, the default; workspace pods use it instead of kube-dns), to the cluster DNS pods only while they are open to workspaces (`workspaceDNS` off, or the `legacyClusterDNSEgress` lever), and, opt-in, to public resolvers (`publicResolvers: always`; `0.0.0.0/0` minus the sandbox deny ranges) and to `resolverCIDRs`. Cilium records a DNS query's name and answers only when an L7 DNS rule sends the query through its proxy, and these rules do that. Names the workspace resolver refuses (DNS-rebind names such as `169.254.169.254.nip.io`) are logged too, with rcode 5 (REFUSED).

   **It is not enforcement-neutral by construction.** Cilium unions allow rules across every policy selecting a pod (NetworkPolicy and CNP alike), so each destination in this policy is *allowed* on port 53 even where another egress policy leaves it out. The default rules therefore mirror the chart's egress NetworkPolicy DNS rules exactly (workspace resolver; kube-dns only while open), and `TestDNSAudit_RulesMirrorTheEgressPosture` fails if the audit CNP allows an in-cluster resolver the NetworkPolicy does not. No chart egress posture allows direct public DNS (the public-mode internet rule skips ports 53 and 853), so `publicResolvers: auto` (the default) and `never` render no public rule. `publicResolvers: always` and any `resolverCIDRs` entry **do widen** the egress posture (re-opening direct-to-resolver DNS, an exfiltration channel); use them only knowingly. Egress-deny rules (the sandbox policy's `egressDeny` to `world:53` with `networkPolicy.cilium.enabled`) still win over these allows.
2. **Cilium** (`hubble.export.static`). The exporter writes only flows matching `{"source_label":["k8s:app=llmsafespaces,k8s:component=workspace"],"protocol":["dns"]}` (queries) or the same selector as `destination_label` (answers: the proxy records a response from the resolver to the pod). The field mask is limited to time, node, IPs, L4, endpoints (namespace, pod, labels), L7 and `is_reply`.
3. **Vector** (`deploy/observability/dns-audit/vector-dns-audit.yaml`). Vector tails the export file and drops anything without the `llmsafespaces.dev/workspace` label. It flattens each flow into one record and ships it to the CloudWatch group, with a disk buffer. It has no Loki output.
4. **CloudWatch** (the `WorkspaceDnsAudit` CDK construct). The log group has 30-day retention and is encrypted with a customer-managed KMS key. Vector writes through a write-only IRSA role, and only the admin role can read. A `llmsafespaces-workspace-dns-audit-silent` alarm fires when no record arrives for an hour.

## What a record contains

One JSON record per query and per answer:

| Field | Example | Notes |
|---|---|---|
| `timestamp` | `2027-01-02T20:41:07.123Z` | When the proxy saw it (CloudWatch event time) |
| `kind` | `query` / `answer` | |
| `workspace_id` | `6f1c2b7e-…` | The pod's `llmsafespaces.dev/workspace` label (= workspace CR name = `workspaces.id`) |
| `owner_user` | `u-123` | The pod's `llmsafespaces.dev/owner-user` label, if set |
| `namespace`, `pod`, `pod_ip` | `llmsafespaces`, `6f1c…-8c1d2`, `10.42.7.19` | |
| `node` | `ip-10-42-7-5.us-west-2.compute.internal` | Also the log stream name |
| `resolver`, `resolver_ip` | `kube-system/coredns-…`, `10.42.4.229` | The other side |
| `qname`, `qtypes` | `169.254.169.254.nip.io.`, `["A"]` | Fully qualified, with a trailing dot |
| `rcode`, `answers`, `cnames`, `rrtypes`, `ttl` | `0`, `["169.254.169.254"]` | Answers only |
| `verdict` | `FORWARDED` | |

## Retention and storage

- **Durable copy:** CloudWatch Logs group `/llmsafespaces/prod/workspace-dns` (account `572169125554`, `us-west-2`). It has a 30-day retention policy set by IaC (`logs.RetentionDays.ONE_MONTH`). Vector is configured with `create_missing_group: false`, so it can never create the group with infinite retention. The group and key use `RemovalPolicy.RETAIN`.
- **Transient copies:**
  - The node export file: rotated at 50 MB × 6 files, in `/var/run` on the node (a tmpfs on current EKS AMIs, so it counts against node memory and is gone at reboot).
  - Vector's disk buffer: at most 512 MB, on the Vector data hostPath.
  - Hubble's in-memory flow ring (agent and relay).
- **Not stored:** Loki, VictoriaMetrics. Hubble's `dns` metric records no query names.

## Privacy and access

Workspace DNS shows what users look up, and so what they browse, fetch and install. Treat it like a browsing history.

- **Who can read:** only the platform admin role (`adminRoleArn` in the CDK config) gets the `llmsafespaces-workspace-dns-reader` policy. Vector's role can only write: it carries an explicit deny on reads. Any account principal with `logs:*` on `*` can also read it. In this account those principals are the platform admins. Don't grant `logs:*` broadly.
- **When to read:** only for a security investigation, such as a GuardDuty or Resolver finding or an abuse report. Record the finding id in the incident notes. Don't browse the log.
- **Not Loki.** Loki in this cluster is single-tenant with auth off and is reachable in-cluster, so the DNS records never go there. The pipeline test `TestDNSAudit_ClusterConfig_VectorShipsToCloudWatchOnly` fails if a Loki sink consumes them.
- **Hubble itself.** Before this change, `hubble-relay` already served plaintext, unauthenticated gRPC on a ClusterIP (`disable-server-tls: true`), and `hubble-ui` proxied it. So any pod that could reach kube-system could read every flow in the cluster. With the DNS audit on, those flows also carry workspace query names. The cluster-side change therefore adds `CiliumNetworkPolicy` ingress lockdowns: only `hubble-ui` may reach `hubble-relay`, and nothing in-cluster may reach `hubble-ui`. Admins keep using `kubectl -n kube-system port-forward svc/hubble-ui 12000:80` or `cilium hubble port-forward`, which enter the pod's network namespace and are not subject to policy.
- **What is not recorded:** query payloads beyond the name and type, HTTP, and non-DNS L7 data (the exporter allowList is DNS-only).

## Chart values

```yaml
networkPolicy:
  dnsAudit:
    enabled: false          # Cilium >= 1.15 clusters only
    publicResolvers: auto   # auto | never: no public rule (no chart posture allows direct public DNS); always: add one (widens)
    resolverCIDRs: []       # internal resolvers a pod may query directly (opt-in; see values.yaml)
```

The policy reuses the `workspaceDNS` selector labels for the workspace resolver rule, `networkPolicy.dnsNamespace` and `dnsPodLabelSelector` for the cluster DNS rule, and the sandbox deny ranges (`blockedEgressCIDRs` + `clusterCIDRs`) for the public-resolver exclusions. Keep `resolverCIDRs` empty when the egress policy blocks link-local and VPC ranges: the direct queries are then dropped instead of passing unlogged. Listing the VPC resolver allows port 53 to it from every workspace pod, which bypasses the workspace resolver's name refusals.

Don't use a Cilium DNS rule to refuse names (for example DNS-rebind names). Cilium has no L7 deny, and allow rules union, so this policy's `"*"` would widen a narrower one. Refuse names in CoreDNS.

## Cluster-side change (ops repos)

The exact changes are checked in as patches under `deploy/observability/dns-audit/`. The ops side applies them with `git apply` and reviews the diff. Apply them in this order:

1. **`llmsafespaces-aws-cdk`: `aws-cdk.patch`** (base `da03df0`).
   - Adds `lib/workspace-dns-audit.ts` (the `WorkspaceDnsAudit` construct: KMS key, log group, Vector writer role, admin reader policy, silence alarm) and wires it into `ClusterStack`.
   - Adds `test/workspace-dns-audit.test.ts` and updates the `Custom::AWSCDKCfnJson` count in `test/stacks.test.ts` (6 → 7).
   - Verified: `tsc --noEmit` clean; `jest test/stacks.test.ts test/workspace-dns-audit.test.ts` 40/40.
   - `cdk deploy` the Cluster stack. The outputs are `WriterRoleArn` (`arn:aws:iam::572169125554:role/llmsafespaces-vector-dns-audit`) and `LogGroupName`.
2. **`llmsafespaces-ops-prod`: `ops-prod.patch`** (base `a96fb87`). The patch:
   - `kubernetes/apps/kube-system/cilium/app/helm-release.yaml`: adds `hubble.export` (= `cilium-hubble-export.values.yaml`). Cilium agents roll (`rollOutCiliumPods: true`).
   - `kubernetes/apps/kube-system/hubble-access/` (new Flux Kustomization, `dependsOn` cilium) and `kubernetes/apps/kube-system/kustomization.yaml`: the hubble-relay and hubble-ui ingress lockdown.
   - `kubernetes/apps/monitoring/vector/app/helm-release.yaml`: the IRSA annotation, a read-only hostPath mount of `/var/run/cilium/hubble`, `AWS_REGION`, and the `dns_audit_hubble` → `dns_audit` → `dns_audit_cloudwatch` pipeline (= `vector-helmrelease.values.yaml` + `vector-dns-audit.yaml`, with `stream_name` escaped for the chart's `tpl`).
   - `kubernetes/apps/llmsafespaces/llmsafespaces/app/helm-release.yaml`: `networkPolicy.dnsAudit.enabled: true`. This needs a chart version that includes this change. That chart version also carries the workspace network sandbox, which refuses to render prod's `workspaceEgress.enabled: false` without `networkPolicy.cilium.enabled: true` (or `workspaceEgress.externalPolicies`); apply that sandbox values change first, or in the same commit ([networking](networking.md)).

   Verified offline against the pinned charts:
   - `helm template` of Cilium 1.17.6 renders `hubble-export-*` into `cilium-config`.
   - `helm template` of Vector chart 0.36.1 renders a config that `vector validate` accepts, and the pipeline's VRL unit tests pass on that rendered config.
   - The CNPs validate against the Cilium 1.17.6 CRD schema.

Rollback, in reverse order: set `dnsAudit.enabled: false` (DNS no longer goes through the proxy), revert the Vector and Cilium hunks, and keep the hubble-access lockdown. The log group is retained and expires records on its own.

## Verify

In CI, the kind + Cilium sandbox e2e (`scripts/workspace-egress-sandbox-e2e.sh`, workflow `workspace-egress-sandbox-e2e.yml`) installs Cilium with the shipped `cilium-hubble-export.values.yaml`, applies the chart's egress NetworkPolicy with the audit CNP, and requires (1) a query and a REFUSED rebind answer (the synthetic `169.254.169.254.<nonce>.rebind.invalid`, refused for its decimal address spelling) from a workspace pod in the node's export file, stamped `k8s:llmsafespaces.dev/workspace=<id>`, and (2) every internal target still closed with the audit CNP on (it widens nothing). The CloudWatch leg needs the real account, so on a live cluster:

After the ops change reconciles, and after every Cilium or Vector upgrade, run this as a platform admin with a cluster-admin context and the admin AWS role:

```bash
hack/dns-audit/e2e-verify.sh                 # picks a Running workspace pod
hack/dns-audit/e2e-verify.sh --pod <pod>     # or a specific one
```

The script resolves a random `dns-audit-e2e-….example.com` name inside the pod and checks two things:

1. The node's Hubble export file has the flow with that pod's `llmsafespaces.dev/workspace` label.
2. The CloudWatch group has the record with `workspace_id` and `pod` equal to that pod's.

It exits non-zero and names the stage that failed.

The kind-based CI cannot run this check: it uses kindnet, not Cilium. CI runs:

- the chart render tests (`helm/dns_audit_chart_test.go`)
- the pipeline's VRL unit tests through the real `vector` binary
- label parity with the controller (`controller/internal/workspace/dns_audit_labels_test.go`)
- hermetic tests of both scripts (`hack/dns-audit/*_test.go`)

## No real rebind names in runnable code

GuardDuty flagged PROD nodes looking up a real wildcard-DNS rebind name. So `repolint` (`pkg/repolint/rebind_names.go`, run in pre-commit and CI) fails when a name under any zone in `workspaceDNS.rebindZones` (or `nip.io`, `sslip.io`, `xip.io`) appears in `.github/`, `hack/`, `scripts/`, `docs/runbooks/`, `deploy/`, or any test file (`*_test.go`, `*.test.*`, `testdata/`). Bare zone names are fine; names are not. Use the reserved `.invalid` TLD (`169.254.169.254.rebind.invalid`): the workspace resolver refuses the decimal spelling in every zone, and `.invalid` never resolves anywhere.

The one exemption is `scripts/workspace-egress-sandbox-e2e.sh`, which must show the real zones are REFUSED by the in-cluster resolver. The same check pins that it stays confined:
- it creates its own kind cluster and refuses to run unless the kubectl context is `kind-<cluster>`;
- only workflows invoke it, never another script;
- every job that runs it uses a literal GitHub-hosted `ubuntu-NN.NN` runner, never self-hosted, ARC, or an expression;
- those jobs have no deployment environment, no cloud credentials and no kubeconfig secret.

## Limitations

- **Not retroactive.** Only queries made after the change is applied are recorded.
- **Encrypted DNS (DoH, DoT on 853) is not seen.** GuardDuty doesn't see it either: it never reaches the VPC resolver.
- **Direct queries to public resolvers.** With `publicResolvers: auto` a pod querying `8.8.8.8` directly is not proxied, so not logged. The chart's egress posture blocks it (the internet rule skips 53 and 853, and the Cilium sandbox deny refuses `world:53`). With `workspaceEgress.enabled: false` and no Cilium sandbox deny, nothing blocks it and it goes out unlogged; the chart now refuses that configuration unless `externalPolicies` names a replacement. Such a query never reaches the VPC resolver, so it cannot be the source of a GuardDuty DNS finding.
- **Direct queries to internal resolvers.** They are logged only if listed in `resolverCIDRs`. Otherwise they need the egress policy to drop them (the sibling egress story blocks link-local and VPC ranges). Until that policy is in place, a pod querying `169.254.169.253` or the VPC `.2` address directly is not logged.
- **Session attribution is a candidate list, not a fact.** The platform doesn't tag DNS queries with a session. The runbook narrows a (workspace, time) to the sessions active in the window, and then to the tool call in the transcript.
