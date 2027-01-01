# Runbook: relay-only key delivery flip (Epic 72 / US-72.5, design 0058)

**Owner:** platform operator
**Closes:** the delivery half of #820 (the sweep close-out is US-72.6)

The chart default flipped to `relayOnlyKeyDelivery.enabled: true` in the
US-72.5 PR. This runbook is the live-fleet companion: the gate evidence,
the canary waves for existing clusters upgrading to the flipped chart,
the stop conditions, and the rollback.

## What the flip does

- The controller seals bound BYO provider credentials into per-workspace
  envelope Secrets in `llm-relay` and stages per-pod tokens
  (`CredentialsStaged` / `CredentialStale` / `CredentialRejected`
  conditions; revocation = Secret deletion).
- The API records whether each pod's secret batch actually carried the
  relay credentials as `CredentialsDelivered` (`True` on a clean batch,
  `False/<reason>` — `relay_staging_not_ready`, `relay_fallback_delivery`
  — on a degrade).

### Reading the two credential conditions

| `CredentialsStaged` (controller) | `CredentialsDelivered` (API) | Meaning |
|---|---|---|
| True | True | healthy: sealed, handed off, and delivered |
| True | False/`relay_staging_not_ready` | staged, but the pod's last batch carried no token — **AI calls fail**; force a fresh batch (suspend → activate) and check the handoff Secret `workspace-relay-<ws>` |
| True | False/`relay_fallback_delivery` | migration mode: the pod got its raw key instead of a token (works, but not key-free) |
| False/<reason> | True | staging is failing now; the pod still holds the last delivered credentials — fix staging before they expire |
| False/<reason> | False/<reason> | nothing usable staged or delivered — AI calls fail |
| any | absent | the pod has not fetched a batch since the flip (or the flag is off) |

`CredentialsDelivered` predicts whether AI calls work; `CredentialsStaged`
only says the controller's half is done. Both show in
`GET /api/v1/workspaces/<id>/status` as `relayCredentials.{staged,delivered}`,
in the MCP `workspace_status` tool, and in the chat health banner.

```bash
kubectl get workspace <ws> -o jsonpath='{range .status.conditions[?(@.type=="CredentialsStaged")]}{.type}={.status}/{.reason}{"\n"}{end}{range .status.conditions[?(@.type=="CredentialsDelivered")]}{.type}={.status}/{.reason}{"\n"}{end}'
```
- The API's batch builder emits `apiKey = token`, `baseURL = router URL`
  for llm-provider entries — the raw provider key never enters the pod
  (K1).
- agentd stays non-decrypt-capable (K4); boot-time router failure
  degrades loudly (`relay_unreachable`) and re-arms (US-72.0's loop) —
  no raw-key fallback exists under the flag (design §4.8).

## Gate evidence (code-side, closed)

| Gate | Evidence |
|---|---|
| #910 relay injector re-arm | merged via #1401 (US-72.0) |
| Envelope staging (`StagingProvider`) | #1407 (US-72.1) |
| Router: token mint/verify, per-request resolve, sanitization, quota/alerts, drain | #1432 (US-72.2) — sanitization suite + drain drill green |
| Controller staging + conditions + startup guard | #1448 (US-72.3) |
| Token-only emission + relay-only liveness | #1529 (US-72.4) |
| Rollback drill | `local/us-72-relay-only-flip-drill.sh` (US-72.5) — flip → canary → rollback (positive control: the raw key RETURNS) → re-flip |
| Default-flip pin | `helm/llm_relay_chart_test.go` `TestRelayOnlyKeyDelivery_DefaultFlippedOn` |

## Live-fleet canary (operator, post-upgrade)

Existing clusters take the new default on their next `helm upgrade`
(unless values pin the flag). The drill's cluster-level rehearsal
validates mechanics; the fleet waves validate SLO:

1. **Canary one Active workspace** with a bound BYO credential:
   suspend → activate (fresh pod, fresh batch), then verify:
   - `CredentialsStaged=True` **and** `CredentialsDelivered=True` on the
     Workspace;
   - in-pod: `agent-config.json` apiKey is the token, baseURL is the
     router; **zero raw-key bytes** in any uid-1000-readable path
     (the drill's `sweep_hits` is the reference sweep);
   - one chat turn through the router (resolve + forward healthy).
2. **Waves (≤25% of BYO-credential workspaces per wave)**, same
   verification per wave. Stop conditions — the real router series
   (`cmd/relay-router/byo_metrics.go`, alert group
   `llmsafespaces.llm-relay` in `helm/templates/prometheus-rules.yaml`;
   CounterVec-absent-while-zero semantics apply to the counters):
   - `llm_relay_byo_requests_total{status=~"401|403|429"}` climbing on
     canary workspaces (auth/scope/quota rejections — the alert fires at
     >20 per workspace per 10m);
   - `llm_relay_byo_requests_total{status=~"5.."}` (router errors — the
     alert fires at >10 per workspace per 10m);
   - resolve/forward latency regression vs the pre-flip baseline (the
     #1432 e2e budget: <10ms added vs direct proxy).

## Rollback

`--set relayOnlyKeyDelivery.enabled=false` (or pin the value pre-upgrade):

- staged envelope Secrets go inert (the router stops resolving them);
  raw-key batches resume; **pods heal on the next batch apply** —
  suspend/activate the workspace (the drill's R3 leg pins exactly this:
  the raw key RETURNS and the workspace is functional);
- no data migration to undo — tokens die with their pods, envelopes are
  inert until deleted (GC rides the workspace-unbind path).

### The fast lever: `relayOnlyKeyDelivery.api.enabled=false`

When only the EMISSION side regresses (bad batches, registry fallout)
and staging + the router are healthy, the narrow lever is
`--set relayOnlyKeyDelivery.api.enabled=false`: the API Deployment drops
the builder env and resumes raw-key batches within one reconcile/resync
apply, while the controller staging, the envelopes, and the router stay
up (design 0058 §6.4; pinned by `helm/relay_api_emission_chart_test.go`
`TestRelayEmission_APIRollbackLever`). Staged material is inert the
moment the builder stops reading it — no namespace teardown, no
re-seal on the way back. Use the full flag off (above) when the
controller/router legs themselves are the problem.

### Namespace-termination budget on the full rollback

The full flag off deletes the chart-gated `llm-relay` namespace with
everything in it (envelopes, keypair, mint key). Namespace termination
waits out the router pods' `terminationGracePeriodSeconds` (630s — a cap
that drains in seconds when idle but can take the full window under
load), and `helm --wait` does NOT wait for namespace deletion. **Do not
flip the flag back on until `kubectl get ns llm-relay` returns NotFound**
— recreating the namespace while it is Terminating fails. On re-flip,
the router bootstraps a FRESH keypair; the controller's pub-generation
check sees the change and force-re-seals every envelope (the design §4.2
re-seal path — expect one staging pass per workspace).

## Known behaviors (flip-state accuracy)

- **Non-frontable provider kinds stay raw under the flag (K1 carve-out,
  accepted):** `bedrock` / `vertex` / `azure_openai` / `opencode`-kind
  credentials cannot ride the router (US-72.3 D5) and keep the raw
  mixed-fleet path **with the flag ON** — pods with only these kinds are
  NOT key-free post-flip. Every such raw emission is audited
  (`relay_raw_emission` rows: credentialID, slug, kind, reason) — the
  observable signal for the residual raw window. "The raw provider key
  never enters the pod" holds for the frontable kinds; the US-72.6 sweep
  scopes accordingly.
- **Relay conditions freeze on flag-off:** the staging pass no-ops when
  the controller runs without the relay flags, the API stops writing
  `CredentialsDelivered` once its relay source is off, and no cleanup branch
  removes `CredentialsStaged`/`CredentialsDelivered`/`CredentialStale`/`CredentialRejected`
  from existing Workspace CRs — they persist as inert metadata after a
  rollback. Ignore or clear manually.
- **`CredentialStaged=False/PubUnreadable` is ambiguous (KMS wiring
  deferred):** the controller cannot distinguish a KMS-mode deployment
  (`llm-relay-kek` present, pub absent) from an unbootstrapped router —
  design 0058 trade-off (iii) named US-72.5's KMS wiring for the split;
  the board scope omitted it and it is deferred to an owner decision.
  Treat PubUnreadable as "router not bootstrapped or unreadable"; check
  the router pods first.
- **No live resolve-latency histogram:** the router exposes counters
  (`llm_relay_byo_requests_total{workspace,provider,status}`,
  `…_response_bytes_total`, `…_internal_requests_total{path,status}`,
  gauge `…_envelopes_cached`) but no latency histogram — a live resolve
  p99 is not queryable. The latency gate rides the #1432 e2e overhead
  budget (<10ms added vs direct proxy); adding a histogram to
  `byo_metrics.go` is a small follow-up if SLOs tighten.
- **Relay liveness probes consume the router's per-workspace quota**
  (~1 request/provider per 30s against the 120/60s default budget, ~3%
  for two providers — US-72.4 sizing): if quotas are tightened, size
  `LLMSAFESPACES_RELAY_LIVENESS_INTERVAL` accordingly.

## Post-flip evidence: the rogue-agent sweep (US-72.6, #820)

The epic's exit criterion — zero provider-key bytes in any
uid-1000-readable path in a live post-flip pod (K1) — is proven by
`local/us-72-rogue-agent-sweep.sh`, wired into the nightly AFTER the
flip drill (it rides the drill's flipped-ON end state: relay on,
cluster scope, router up). The step SKIPs loudly until the sweep
script merges (its vehicle is #1537); a SKIP row means the exit
criterion is UNVERIFIED for that run, not passed.

- **R1** binds a planted-canary credential (frontable kind), boots a
  post-flip workspace, and greps every uid-1000-readable surface +
  `/proc/*/environ` for the canary's bytes: zero hits is the criterion.
- **R2** is the positive control (the #1505 rule — a negative sweep
  must prove it can fail): plant the canary in the pre-US-35.7 legacy
  shape, the sweep FINDS it, the in-pod `scrub-legacy-keys` exec
  removes it, and the post-sweep read is zero.
- **K1 carve-out (owner-accepted):** zero-raw-bytes is ASSERTED for
  frontable kinds only; non-frontable kinds
  (bedrock/vertex/azure_openai/opencode) are EXCLUDED pending the
  owner's K1 decision.
- **#820 state (recorded 2026-09-22):** the issue was AUTO-CLOSED at
  #1534's merge (09:04Z, its body said "closes #820") — BEFORE the
  sweep ever executed. The design's exit criterion (a recorded green
  sweep run) therefore remains UNMET; reopening #820 is an owner
  decision. This nightly row is the evidence lane either way: the
  first green run satisfies the criterion, a red run is the
  regression signal.

## Cluster-scope installs (`rbac.scope=cluster`)

Design 0058 §4.3 (the cluster-scope addendum): the controller never reads
the `llm-relay` private-key Secret and never lists `llm-relay` Secrets —
and that binds its informer cache too. Under `rbac.scope=cluster` +
relay-only the chart renders the controller's Secret access NAMESPACED
while every other informer stays cluster-wide (#469):

| Controller Secret access | Where | Verbs |
|---|---|---|
| workspace-lifecycle Role | workspace namespace (`api.config.kubernetes.namespace`, default the release namespace) | get/list/watch/create/update/patch/delete |
| release-namespace Role (InferenceRelay fleet only) | release namespace | its existing token/VM-key grants |
| `llmsafespaces-controller-llm-relay` Role | `llm-relay` | create/update/delete (write-blind); get + update on `llm-relay-mint-key`; get on `llm-relay-hpke-pub` — never list/watch, never `llm-relay-hpke-key` |
| `<release>-controller-cluster` ClusterRole | cluster | **no Secrets** (pods, PVCs, events, serviceaccounts, configmaps, networkpolicies, the CRs only) |

The controller runs with `--secret-namespaces=<the namespaced set above>`
(no `--watch-namespaces`), so its Secret informer lists exactly the
namespaces its Roles grant. Fail-closed checks:

- **render:** the `llm-relay-rbac.yaml` guard inspects the exact cluster
  rules (`llmsafespaces.controller.clusterRules`) and fails on any rule
  whose apiGroups include `""`/`"*"` and resources include
  `secrets`/`"*"`; it also fails if the Secret-informer namespaces would
  include the relay namespace (e.g. `controller.watchNamespaces`
  containing `llm-relay`, or a workspace namespace of `llm-relay`);
- **startup:** the controller refuses relay-only with a cluster-wide
  Secret cache (no `--secret-namespaces`/`--watch-namespaces`), a `"*"`
  in `--secret-namespaces`, or the relay namespace in the Secret cache.

Operator-bound workspace namespaces (`controller.watchNamespaces`
entries) are added to `--secret-namespaces`; they need their own Secret
RoleBinding for the controller exactly as under namespace scope.

### Flip procedure for an existing cluster-scope install

Pre-checks:

1. The chart version carries this change: `helm template` with
   `rbac.scope=cluster` + `relayOnlyKeyDelivery.enabled=true` renders
   (older charts fail with "requires rbac.scope=namespace").
2. The workspace egress policy admits the router: workspace pods must
   reach `llm-relay-router.llm-relay.svc.cluster.local:80` (the chart's
   `llm-relay-router-allow-workspaces` ingress policy ships with the
   flag; an operator-managed egress allowlist — e.g. a Cilium FQDN CNP
   — must allow the `llm-relay` namespace / router Service too, or every
   relayed request fails as `relay_unreachable`).
3. The router image is pullable (`controller.inferenceRelay.router.image`,
   default the release's ghcr image).

Rollout:

1. Remove the `relayOnlyKeyDelivery.enabled: false` pin (leave
   `fallbackMode` at the chart default `migration` — not-ready staging
   delivers the pre-flip raw key and counts
   `relay_fallback_deliveries_total` instead of failing closed; strict
   mode is a later, separate flip, "The strict-mode flip" below).
2. Apply (`helm upgrade` / the GitOps reconcile). Expect: the
   `llm-relay` namespace + router Deployment (2 replicas), a controller
   rollout with the new args, an api rollout with the batch-builder env.

Verify (in order; stop and roll back on any failure):

1. `kubectl -n llm-relay rollout status deploy/llm-relay-router` and
   `kubectl -n <release-ns> rollout status deploy/<release>-controller`
   both complete; the controller log has `secret cache confined` and
   **no** `secrets is forbidden` lines.
2. The controller's live args carry `--relay-only-key-delivery=true` and
   `--secret-namespaces=…`, and no `--watch-namespaces` unless
   `controller.watchNamespaces` is set deliberately (operator-bound
   namespaces, above; the can-i script reports it as a NOTE, not a FAIL).
3. The `auth can-i` matrix:
   `CTX=<ctx> NS=<release-ns> RELEASE=<release> bash local/relay-only-cluster-scope-cani.sh`
   — every row PASS (no Secret get/list/watch outside the allowed set,
   cluster-wide non-Secret reads kept, impersonated reads of a foreign
   Secret / `llm-relay-hpke-key` Forbidden). It creates and deletes one
   throwaway namespace.
4. Canary one workspace (the "Live-fleet canary" steps above):
   suspend → activate, `CredentialsStaged=True` and `CredentialsDelivered=True`, `agent-config.json`
   apiKey is a token and baseURL the router, zero raw-key bytes in the
   pod (`local/us-72-rogue-agent-sweep.sh` is the reference sweep), one
   chat turn through the router.
5. Watch `relay_fallback_deliveries_total` and the
   `llmsafespaces.llm-relay` alert group through the waves; a non-zero
   fallback counter means a workspace still received its raw key
   (migration mode) — investigate before strict.

Rollback: re-add the pin (`relayOnlyKeyDelivery.enabled: false`) — the
cluster grant regains its legacy Secret read and `--secret-namespaces`
disappears in the same render; then the "Rollback" section above
(namespace-termination budget included).

Kind evidence: the nightly (`e2e-nightly.yml`) installs with
`rbac.scope=cluster`, flips relay-only ON in the drill-shape step
keeping cluster scope, runs the can-i matrix step, then the flip drill,
the rogue-agent sweep and the migration rows in that posture. The
envtest leg (`controller/secret_cache_scope_envtest_test.go`) applies
the rendered RBAC to an RBAC-authorizing apiserver and proves the
confined cache syncs while a cluster-wide Secret informer cannot.

## The strict-mode flip (M2, design 0061 §4)

Migration mode (the chart default since M2) delivers pre-flip raw keys when staging is not ready, counted per provider by `relay_fallback_deliveries_total` — the alert fires on ANY increase (10m window); every firing means the migration is still live. **Flip to `relayOnlyKeyDelivery.fallbackMode: "strict"` only when BOTH hold:**

1. `relay_fallback_deliveries_total` has read **zero for 7 consecutive days** fleet-wide, and
2. the posture gate is green on the current chart.

After the flip, strict-mode detection rides `relay_degraded_batches_total` (the mode-independent series — a strict-mode staging death is a CRITICAL alert, not a silent mute). Rollback is the value back to `migration` — one helm upgrade, no re-flip machinery.

## Known interactions

- **`rbac.scope=cluster` installs**: supported since tsk-inky-finch-masks
  (see "Cluster-scope installs" above). Before that change the chart
  refused relay-only + cluster scope at render and cluster-scope installs
  had to pin `relayOnlyKeyDelivery.enabled=false`; a pin that is still in
  place keeps working (it is the pre-flip posture) and is removed by the
  procedure in that section.
- **Namespaced scope implies cache scoping (the migration's first
  exercise, nightly run 35872827066)**: migrating
  `rbac.scope=cluster → namespace` deletes the ClusterRole/Binding —
  and until the chart derived it, the controller's manager kept a
  CLUSTER-WIDE cache whose Secret/ServiceAccount/Pod/PVC informers need
  list/watch across ALL namespaces. Against the namespaced Role those
  LISTs are Forbidden → `Could not wait for Cache to sync` →
  CrashLoopBackOff → the `helm upgrade --wait` that performed the
  migration times out (10m `context deadline exceeded`, the exact
  nightly signature). The chart now derives
  `--watch-namespaces=<workspace namespace>` under namespace scope
  whenever `controller.watchNamespaces` is unset (explicit values win;
  cluster scope renders byte-identically). Any value containing `"*"`
  under namespace scope fails the render loudly — watch-all and a
  bogus `"*"` namespace are both incoherent against namespaced RBAC
  (the same crashloop); set covered namespaces or keep cluster scope.
  Split-namespace topologies
  (`api.config.kubernetes.namespace` ≠ release namespace) accept the
  free-models refresher caveat instead: the derived single-namespace
  cache leaves the refresher's catalog upsert unreachable (the cached
  read errors — not IsNotFound — so no ConfigMap ever exists;
  non-fatal). Listing BOTH namespaces remedies it ONLY under cluster
  scope or wherever RBAC covers both — under namespace scope the
  release-ns Role does not cover the workspace-lifecycle core
  resources (its exact grants are conditional; rbac.yaml's rules are
  authoritative), so a release-ns informer is the same Forbidden
  CrashLoopBackOff. The
  relay startup guard and all llm-relay reads are unaffected — they
  ride the direct API reader by design (§4.3), which is why the guard
  passed while the informers died.
- **`networkPolicy.enabled=false`**: relay-only's own ingress policy
  (`llm-relay-router-allow-workspaces`) renders on the relay-only flag,
  NOT the chart-level networkPolicy master toggle — a networkPolicy=false
  install still gets the llm-relay policy (the router is otherwise
  unreachable from workspaces). Pin `relayOnlyKeyDelivery.enabled=false`
  if the dev posture must omit ALL policies.
- **Free-tier Zen provider**: untouched (`shouldSkipRelay` is the
  personal-Zen-key concern, orthogonal by verification in US-72.4).
- **Sidecar mode**: the batch file was already uid-isolated there; the
  flip removes the remaining S1/S2 surfaces for both modes.
- **#821 egress allowlist**: separate epic; the router's
  NetworkPolicy carve-out ships with the chart (US-72.2).
