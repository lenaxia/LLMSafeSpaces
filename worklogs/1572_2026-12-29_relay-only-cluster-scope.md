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

## Session 2 (2026-12-29): kind evidence, the auth.json gap, review fixes

### Kind evidence (run 52423284408, cluster scope, relay ON)
- The can-i matrix passed every row, and the flip drill passed R1–R4.
- The rogue-agent sweep failed R1: the canary was in `/sandbox-runtime/rt/auth.json`, through the `.local/opencode/auth.json` link, after `agent-config.json` had converged to token+router. `us72-m2-fallback-e2e` R1 saw a boot-time fallback, and its R2 rows failed.
- Namespace-scope control (run 52501465915; branch `throwaway/relay-cs-ns-control`, the same tree plus `--set rbac.scope=namespace`): the sweep fails the same way, so the gap does **not** come from the RBAC change. M2 R2 fails under both scopes: its direct `/v1/resync-secrets` call on 4097 fails and it falls back to suspend/activate, which re-stages before the pull. This is a lane issue that predates this branch. It is not addressed here and is not an acceptance criterion of this story.

### Root cause and fix
- On opencode 2.x the runtime `StageCredentials` PUT goes to opencode's own store and never rewrites `auth.json`. Only the boot materialize writes that file. A migration-mode boot that races staging (design 0061 §4) leaves the raw key there for the pod's lifetime.
- `cmd/workspace-agentd/auth_store_resync.go`: the opencode arm of `newCredentialStager` re-merges each runtime batch into the file on 2.x. It runs even when the PUT fails. 1.x is unchanged, because its PUT writes the file. The pi arm never calls it.
- Review round 1 (correctness): the merge skipped keyless staged entries, while the live path deletes them (`cleanupIRSACredential`). `writeStagedProvidersToAuthStoreW` now also drops the existing entry of a staged slug that is IRSA-backed or keyless, except the reserved `opencode` slug, which belongs to the relay injector. The pin for this is `TestSyncAuthStoreFileAfterStage_IRSATransitionDropsSupersededRealKey`.
- Lint: the cache-scope setup was split out of `main` into `mustCacheOptions` (funlen). The advisory review note is fixed: an operator-bound `--watch-namespaces` is now a NOTE in the can-i script and in runbook verify step 2.
- The sweep prints the pod's stage/reload log lines when R1 hits (diagnostic only).

### State and next steps
- Acceptance criterion 2 waits on a cluster-scope nightly at a head that includes the agentd fix (run 52505921571 is at `6565df6d5`). It is met when the sweep R1/R2 pass.
- The ops-prod pin removal is llmsafespaces-ops-prod#43 (draft). It can leave draft once a chart tag includes this PR.
