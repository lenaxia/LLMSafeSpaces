# Worklog: Workspace DNS audit log (Hubble → CloudWatch, 30 days, traceable)

**Date:** 2027-01-01
**Session:** tsk-olive-teapot-generates (P0, thread 149): log every workspace DNS query with the workspace identity, keep it 30 days admin-only, and make a GuardDuty DNS finding traceable to a workspace and session.
**Status:** Complete (PR open; the cluster side applies the ops patches)

---

## Objective

GuardDuty DNS findings on PROD nodes (Dec 27–30: `169.254.169.254.nip.io` on 3 nodes, `manhwahub.to` once) name a node, never a pod. Capture workspace DNS with identity, store it durably for 30 days with admin-only access, document the trace, and specify the ops-side change exactly.

---

## Work Completed

### Assumptions and how each was validated

- **Prod runs Cilium with Hubble.** `llmsafespaces-ops-prod` `kubernetes/apps/kube-system/cilium/app/helm-release.yaml`: Cilium 1.17.6, `hubble.enabled`, relay, ui.
- **No workspace CNP exists**, so Hubble has no L7 DNS for workspace pods. Ops-prod commit `2db3c55` removed `workspace-egress-allowlist`. L7 DNS is recorded only via the DNS proxy, and the proxy engages only through an L7 DNS rule.
- **A CNP can add the DNS rule without default-deny.** `enableDefaultDeny` is in the Cilium 1.17.6 CNP CRD ("useful for creating broad-based network policies that will not cause endpoints to enter default-deny mode").
- **The rendered CNP is schema-valid.** It validates against the 1.17.6 `ciliumnetworkpolicies` CRD openAPI schema (jsonschema), and a mutated `protocol` fails.
- **The exporter filter syntax.** Hubble CLI 1.17.5 `--print-raw-filters` produced the exact allowList JSON. `pkg/hubble/filters/labels.go` (1.17.6) supports full selectors with source prefixes, and `protocol.go` supports `dns`.
- **The exporter writes proto-JSON with proto names** (`flow.l7.dns.query`, `IP.source`, `source.labels`).
- **Cilium chart 1.17.6 renders the values** into `cilium-config` `hubble-export-*` (helm template).
- **Workspace pod labels.** From `controller/internal/workspace/pod_builder.go` + `constants.go`: `app=llmsafespaces`, `component=workspace`, `llmsafespaces.dev/workspace=<workspace.Name>` (= workspace UUID), `llmsafespaces.dev/owner-user`.
- **The existing log pipeline** is Vector → Loki, with Loki at 30d retention but `auth_enabled: false`, single PVC. It is not suitable for data that must be admin-only, so the records go to CloudWatch instead.
- **hubble-relay is unauthenticated plaintext** (`disable-server-tls: true`, ClusterIP:80) in the rendered 1.17.6 chart. So Hubble needs an access lockdown once it carries workspace DNS names.
- **The Vector config is valid and the VRL behaves.** Vector 0.41.1 (chart 0.36.1 appVersion) `vector validate` + `vector test` pass, including on the config rendered from the patched ops HelmRelease through the chart's `tpl`.
- **The CDK construct compiles and synthesizes.** `tsc --noEmit` is clean. `jest test/stacks.test.ts test/workspace-dns-audit.test.ts` passes 40/40, after updating the CfnJson count from 6 to 7.

### Product/chart (this repo)
- `helm/templates/workspace-dns-audit-cnp.yaml` and `networkPolicy.dnsAudit` values.
- `deploy/observability/dns-audit/`:
  - the exporter and Vector fragments
  - `ops-prod.patch` (base `a96fb87`, `git apply --check` ok)
  - `aws-cdk.patch` (base `da03df0`, applies)
- `hack/dns-audit/trace-dns-finding.sh` and `e2e-verify.sh`, with hermetic Go tests (stubbed aws/kubectl/psql).
- CI installs `vector` 0.41.1 (sha256 from the upstream SUMS file) in the test and test-full jobs.
- Docs (operator page, runbook, security and networking links, mkdocs nav) and CHANGELOG.

---

## Key Decisions

- **Hubble over the CoreDNS `log` plugin.** Hubble gives pod identity and answers at capture and sees queries that bypass CoreDNS. It exports workspace DNS only, and the config is IaC. The CoreDNS deployment is EKS-bootstrapped and outside IaC, and its log has only the client IP (ENI IPs get reused) and no answers. The comparison table is in docs/operator/dns-audit.md.
- **The public-resolver rule is `0.0.0.0/0` minus `blockedEgressCIDRs`, and `auto` by default.** Review round 1: Cilium unions allow rules, so an unconditional `0.0.0.0/0:53` allow re-opens direct public DNS under `mode: allowlist` or an operator CNP. `auto` renders it only where the chart's public-mode NP already allows that range on every port; `always` / `never` are explicit. Internal resolvers stay opt-in (`resolverCIDRs`).
- **The workspace resolver gets its own rule.** The sibling sandbox story (`workspaceDNS`) points workspace pods at a dedicated CoreDNS; without a rule for it every query would bypass the proxy and go unlogged. The rule is keyed on `.Values.workspaceDNS.enabled`, so it is inert until that lands.
- **The CNP is a separate template from the egress NP**, to stay out of the sibling story's way (`tsk-mild-uniform-reviews`).
- **Session attribution is a candidate list** (session_index / tombstones overlapping the window) plus the transcript check. The platform has no per-query session tag, and adding one would mean a DNS-aware agent hook.

---

## Blockers

None for this repo. The ops side has to apply the two patches, in order: CDK first, then ops-prod.

---

## Tests Run

- `go test ./helm/ -run TestDNSAudit` (with vector on PATH): 8 pass. A mutation (`enableDefaultDeny.egress: true`) fails.
- `go test ./controller/internal/workspace/ -run TestDNSAudit`: pass.
- `go test ./hack/dns-audit/`: 8 pass.
- `vector test deploy/observability/dns-audit/vector-dns-audit.yaml`: 4 pass. A mutation (no answer classification) fails.
- shellcheck: both scripts clean.
- Review round 1 (advisories): `go test ./helm/ -run TestDNSAudit` 11 pass (adds `PublicResolvers_AutoNeverWidens`, `PublicResolvers_RejectsUnknownValue`, `WorkspaceResolverIsProxied`); `go test ./helm/` full package pass; `go test ./hack/dns-audit/` pass (adds `TestTrace_Durations`: `1h30m`, bare seconds, and malformed values exit 2); the ops patch still `git apply --check`s on ops-prod `a96fb87`.
- Rebase onto main after the sibling sandbox story (#2834) merged: the audit CNP now mirrors its egress NP DNS rules exactly (workspace resolver via `llmsafespaces.workspaceDNS.selectorLabels`; kube-dns only while `workspaceDNS.clusterDNSOpen`; public rule only with `publicResolvers: always`, excepting `llmsafespaces.sandbox.denyV4`). `TestDNSAudit_RulesMirrorTheEgressPosture` (8 postures) cross-checks each in-cluster resolver rule against the rendered egress NP; an unconditional kube-dns rule fails it. `go test ./helm/` full package pass.
- E2e in CI: `scripts/workspace-egress-sandbox-e2e.sh` now installs Cilium with Hubble + the shipped exporter values, checks the export file for a workspace query and a REFUSED rebind answer with the workspace label, and re-runs the sandbox probes with the audit CNP applied (mode `audit`: every internal target closed, DNS works). shellcheck clean; the `audit` render was checked by hand (egress NP + audit CNP). Not runnable here (no Docker); the workflow now triggers on the audit files.
- Review bounce (novel-elephant-seizes): (1) the thread-149 hard rule, a repolint pin on real rebind names. `pkg/repolint/rebind_names.go` scans `.github/`, `hack/`, `scripts/`, `docs/runbooks/`, `deploy/` and every test file for a name under any `workspaceDNS.rebindZones` zone (values.yaml, plus nip.io/sslip.io/xip.io), exempting only `scripts/workspace-egress-sandbox-e2e.sh`, and pins that e2e's confinement (kind cluster, kind-context guard, workflow-only, literal GitHub-hosted runner, no environment/credentials/kubeconfig). `rebind_names_test.go`: clean tree, every scanned location, the allowed shapes (bare zones, `.invalid`, unscanned product code), a new chart zone, 10 confinement breaks, the real tree. Reintroducing one real name in `shell_test.go` fails `repolint`. (2) The synthetic-name switch: the e2e audit leg now queries `169.254.169.254.<nonce>.rebind.invalid` (REFUSED for its decimal spelling); the toolnet, tool-net audit and Vector fixtures use `169.254.169.254.rebind.invalid`; the sandbox resolver name cases render with synthetic `.invalid` zones (the default zone list is still pinned in the Corefile); the runbook describes the name without spelling it. `vector test` 4/4; `go test ./pkg/repolint/ ./pkg/agentd/toolnet/ ./hack/dns-audit/ ./helm/` pass. (3) Rebased onto main: the `mkdocs.yml` conflict was resolved by keeping both nav entries.
- Review round 2 (`test-integrity`: the writer role's read-deny had no pin): `aws-cdk.patch`'s jest test now asserts the `NoReads` Deny statement on the Vector role and the KMS key's log-group `EncryptionContext` condition (`jest --runInBand test/stacks.test.ts test/workspace-dns-audit.test.ts` 40/40; mutation `Effect.DENY`→`ALLOW` fails it; `tsc --noEmit` clean; patch applies on `da03df0`). Repo side, `TestDNSAudit_CDKPatchCarriesTheAccessControls` pins retention, the group name, the KMS scoping, the deny sid/effect/actions, the reader policy and its resource scope (mutating the sid fails it).

---

## Next Steps

- Ops: `git apply aws-cdk.patch` in llmsafespaces-aws-cdk, then `cdk deploy` the Cluster stack. Then `git apply ops-prod.patch` in llmsafespaces-ops-prod, once the chart release containing this change is pinned. Then run `hack/dns-audit/e2e-verify.sh`.
- Once the sibling egress policy lands, confirm that direct queries to `169.254.169.253` and the VPC `.2` address are dropped.

---

## Files Modified

- `helm/templates/workspace-dns-audit-cnp.yaml` (new), `helm/values.yaml`, `helm/dns_audit_chart_test.go` (new)
- `controller/internal/workspace/dns_audit_labels_test.go` (new)
- `deploy/observability/dns-audit/*` (new)
- `hack/dns-audit/*` (new)
- `.github/workflows/ci.yml`
- `docs/operator/dns-audit.md` (new), `docs/runbooks/guardduty-dns-finding.md` (new), `docs/operator/security.md`, `docs/operator/networking.md`, `mkdocs.yml`
- `CHANGELOG.md`
