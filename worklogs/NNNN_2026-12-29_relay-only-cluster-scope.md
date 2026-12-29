# Worklog: relay-only key delivery under rbac.scope=cluster — the controller's Secret access goes namespaced

Task `tsk-inky-finch-masks`. Owner ruling 2026-12-28: "auth.json should
not hold real keys. All keys should be rewritten as requests go out. The
sandbox should only have the dummy key." Design 0058 (relay-only key
delivery) already does that, but production pins it OFF because the
chart refused relay-only + `rbac.scope=cluster` (the cluster scope #469
needs). The refusal guarded a real hole: the cluster-scope ClusterRole
granted the controller Secret get/list/watch everywhere, so its Secret
informer would LIST the `llm-relay` keypair into controller memory
(design 0058 §4.3's no-read guarantee). The fix target, per the
orchestrator correction of 2026-12-27, is the **controller's** Secret
access, not a router Role.

## Secret access map (relay-only, verified in code)

| Component | Secret access | Path |
|---|---|---|
| controller, workspace reconciler | password / handoff / owned Secrets in the workspace namespace (cached client; `Owns(&corev1.Secret{})` informer) | `phase_active.go`, `pod_builder.go`, `health.go`, `secrets.go`, `staging.go` handoff |
| controller, relay staging | `llm-relay-hpke-pub` + `llm-relay-mint-key` GET, mint-key update, envelope create/update/delete — all **uncached** (`RelayStagingConfig.APIReader` = `mgr.GetAPIReader()`; startup guard uses the direct client) | `staging.go:135`, `staging_guard.go:73`, `staging_client.go:131` |
| controller, InferenceRelay reconciler (fleet only) | relay tokens + cloud keys in the release namespace (cached) | `relay/reconciler.go:624`, `oci_driver.go`, `aws_driver.go` |
| API | release/workspace namespace Role only (unchanged by scope) | `rbac.yaml` api Role |
| router | get/list/watch in `llm-relay` + name-scoped keypair update (it is the key holder) | `llm-relay-rbac.yaml` |

So every cached controller Secret read is in the workspace namespace
(+ the release namespace for the fleet), and every `llm-relay` read is a
name-scoped uncached GET. Nothing needs a cluster-wide Secret informer.

## Change

- `helm/templates/_helpers.tpl`: `llmsafespaces.controller.clusterRules`
  (the controller ClusterRole rules, moved out of `rbac.yaml` so the
  guard inspects the exact rendered rules) drops `secrets` from the core
  read rule under relay-only; `llmsafespaces.controller.secretNamespaces`
  derives the Secret-informer namespaces (workspace ns, release ns when
  the fleet is on, explicit `controller.watchNamespaces` entries).
- `controller-deployment.yaml`: `--secret-namespaces=…` under
  cluster scope + relay-only; non-Secret informers stay cluster-wide.
- `llm-relay-rbac.yaml`: the blanket cluster-scope `fail` becomes a
  fail-closed guard — any controller cluster rule with `""`/`"*"`
  apiGroups and `secrets`/`"*"` resources fails the render, as does a
  Secret-informer namespace equal to the relay namespace.
- `controller/secret_cache_scope.go`: `--secret-namespaces` →
  `cache.Options.ByObject[Secret].Namespaces`; startup refuses relay-only
  with a cluster-wide Secret cache, `"*"`, or the relay namespace.
- Design 0058 §4.3 gets the cluster-scope addendum; runbook
  `docs/runbooks/relay-only-flip.md` gets "Cluster-scope installs".

## Evidence

- Chart: `helm/relay_only_cluster_scope_chart_test.go` (no controller
  ClusterRole grants Secrets; namespaced Roles exactly workspace ns +
  name-scoped llm-relay; `--secret-namespaces` derivation table; off
  paths unchanged; relay-namespace refusals; mutation proof that
  re-adding `secrets` or `"*"` to the cluster rules fails the render).
- Controller unit: `controller/secret_cache_scope_test.go`.
- Envtest (RBAC-authorizing apiserver, the rendered chart RBAC applied):
  `controller/secret_cache_scope_envtest_test.go` — 41-row can-i matrix,
  the confined cache syncs and holds only workspace-ns Secrets (cache
  Get of `llm-relay/llm-relay-hpke-key` → "unknown namespace for the
  cache"), negative control (cluster-wide Secret informer: `secrets is
  forbidden … at the cluster scope`, never syncs), uncached reader
  forbidden on the private key. Local run: PASS (18.3s).
- Kind: the nightly drill-shape step now flips relay-only ON keeping the
  install's `rbac.scope=cluster`; a new armed step runs
  `local/relay-only-cluster-scope-cani.sh` (can-i + impersonated
  Forbidden reads + controller args/log); the flip drill, rogue-agent
  sweep and migration rows then run in the production posture.

## Assumptions

- Workspaces live only in the workspace namespace under cluster scope —
  verified: the workspace-lifecycle Role is bound only there
  (`rbac.yaml`), so a workspace elsewhere could not be reconciled anyway.
- controller-runtime supports per-object namespaces with a cluster-wide
  default cache — verified by the envtest sync subtest.
- The CI consumers that still pin relay-off under cluster scope neither
  build nor load the router image; their pins stay (pins test reworded).
