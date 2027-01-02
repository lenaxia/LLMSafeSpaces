# Helm Values Reference

This is a reference for the most commonly-configured values in `helm/values.yaml`. Grouped by section. For each value: type, default, what it does, and when to change it. For values not documented here (some `*.image.*` sub-fields, `*.resources`, `migrations.*`, `dbInit.*`, `monitoring.*` sub-fields), consult `helm/values.yaml` directly — comments there are extensive.

For installation steps, see the [operator installation guide](../operator/installation.md). For the security-relevant values, cross-reference the [threat model](../architecture/threat-model.md).

## Top-level

| Key | Type | Default | Description |
|---|---|---|---|
| `nameOverride` | string | `""` | Override the chart name (standard Helm). |
| `fullnameOverride` | string | `""` | Override the full resource name prefix. |

## `namespace`

Controls the namespace the platform's own components run in. Workspaces are created in the same namespace by default.

| Key | Type | Default | Description |
|---|---|---|---|
| `namespace.create` | bool | `false` | If `true`, the chart creates the release namespace. Set `false` if installing with `--namespace --create-namespace`. |
| `namespace.podSecurityEnforce` | string | `"restricted"` | Pod Security Admission label applied at enforce/audit/warn levels. Empty string opts out (G11). All chart pods comply with `restricted`. |
| `namespace.podSecurityVersion` | string | `"latest"` | PSA policy version. |

## `api`

The Gin API service. Stateless, horizontally scalable.

| Key | Type | Default | Description |
|---|---|---|---|
| `api.enabled` | bool | `true` | Deploy the API service. |
| `api.replicaCount` | int | `2` | Number of API replicas. Stateless — no sticky sessions required. Bump to scale. |
| `api.opencodeV2Delivery` | bool | `true` | Renders `OPENCODE_V2_DELIVERY` ("1"/"0") — V2 inboard delivery (design 0052). An `api.extraEnv` entry of the same name wins. |
| `api.agentdStateAuthority` | bool | `true` | Renders `AGENTD_STATE_AUTHORITY` ("1"/"0") — the agentd session-state authority (design 0055). Requires `api.opencodeV2Delivery`; the render fails otherwise. |
| `api.image.repository` | string | `ghcr.io/lenaxia/llmsafespaces/api` | API image repository. |
| `api.image.tag` | string | `""` | Image tag. Falls back to `Chart.AppVersion`. **Pin to immutable `sha-<7char>` or `ts-<unix>` tags in production** — moving tags (`dev`, `latest`) interact poorly with kubelet image caching. |
| `api.image.digest` | string | `""` | Immutable digest pin (#476). When set, takes precedence over `tag` — image reference becomes `repository@digest`. Avoids GHCR tag-GC issues (#454); makes the ref content-addressable. Format: `sha256:<64 hex>`. |
| `api.image.pullPolicy` | string | `IfNotPresent` | Standard Kubernetes pull policy. |
| `api.imagePullSecrets` | list | `[]` | Private registry credentials. |
| `api.service.type` | string | `ClusterIP` | Service type. |
| `api.service.port` | int | `8080` | Service port. |

### `api.resources`

| Key | Default | Description |
|---|---|---|
| `api.resources.requests.cpu` | `100m` | |
| `api.resources.requests.memory` | `128Mi` | |
| `api.resources.limits.cpu` | `1000m` | |
| `api.resources.limits.memory` | `1Gi` | |

### `api.podSecurityContext` / `api.containerSecurityContext`

Both default to restricted-profile compliance: `runAsNonRoot: true`, `runAsUser/Group: 65532`, `readOnlyRootFilesystem: true`, `capabilities.drop: [ALL]`, `seccompProfile: RuntimeDefault`. Override only if you have a specific reason.

### `api.config`

Rendered into a ConfigMap. Sensitive fields (passwords, JWT secret) come from the `externalSecret` block or an existing secret. See `api/config/config.yaml` for the full schema.

| Key | Type | Default | Description |
|---|---|---|---|
| `api.config.server.host` | string | `"0.0.0.0"` | Bind address. |
| `api.config.server.port` | int | `8080` | Listen port. |
| `api.config.server.shutdownTimeout` | duration | `30s` | Graceful shutdown deadline. |
| `api.config.kubernetes.configPath` | string | `""` | Kubeconfig path (dev only; in-cluster uses the SA token). |
| `api.config.kubernetes.inCluster` | bool | `true` | Use the in-cluster config. |
| `api.config.kubernetes.namespace` | string | `""` | Namespace for workspaces. Defaults to the release namespace. |
| `api.config.kubernetes.leaderElection.enabled` | bool | `true` | API leader election. |
| `api.config.kubernetes.leaderElection.leaseDuration` | duration | `15s` | |
| `api.config.kubernetes.leaderElection.renewDeadline` | duration | `10s` | |
| `api.config.kubernetes.leaderElection.retryPeriod` | duration | `2s` | |
| `api.config.logging.level` | string | `"info"` | Log level (`debug`, `info`, `warn`, `error`). |
| `api.config.logging.development` | bool | `false` | Zap dev mode (console encoder, stacktraces). |
| `api.config.logging.encoding` | string | `"json"` | `json` or `console`. |

#### `api.config.auth`

| Key | Type | Default | Description |
|---|---|---|---|
| `api.config.auth.tokenDuration` | duration | `24h` | JWT lifetime. |
| `api.config.auth.apiKeyPrefix` | string | `"lsp_"` | API key prefix. |
| `api.config.auth.jwtIssuer` | string | `""` | `iss` claim. Default `"llmsafespaces"` applied at boot if empty. **Set when deploying multiple instances** that should not accept each other's tokens. |
| `api.config.auth.jwtAudience` | string | `""` | `aud` claim. Same default behavior as `jwtIssuer`. |

!!! note "JWT iss/aud (v0.3.0)"
    JWTs now carry explicit `iss` and `aud` claims, minted from these values and validated on every parse. Pre-fix tokens carried only `sub/jti/exp/iat`, so any service sharing the same HMAC secret could mint accepted tokens. Pre-fix tokens are rejected after upgrade; rotation is fast (24h default lifetime).

#### Rate limiting (no Helm value)

`api.config.rateLimiting` was removed (settings audit S6, F15): the `rateLimiting.*` instance settings always overrode it (`enabled: false` could not disable the limiter) and `limits` was never read. Configure the global limiter in `/admin/settings` → Rate Limiting; it is read per request. Under the default `token_bucket` strategy `rateLimiting.defaultLimit` is requests **per second per API replica**.

#### `api.config.security`

| Key | Type | Default | Description |
|---|---|---|---|
| `api.config.security.allowedOrigins` | list | `[]` | CORS allow-list. **Required when `frontend.enabled` is true** — the render fails on an empty list (the env spelling `LLMSAFESPACES_SECURITY_ALLOWEDORIGINS` via `api.extraEnv` also satisfies it). |
| `api.config.security.allowCredentials` | bool | `false` | Set `Access-Control-Allow-Credentials: true`. **Cannot be `true` with `allowedOrigins=["*"]`** — the API refuses to start in that state (CORS spec violation, fail-closed guard). |

### `api.livenessProbe` / `api.readinessProbe`

`/livez` always returns 200 if the process is responsive. `/readyz` pings Postgres and Redis; returns 503 if either is down. `/health` is a legacy alias for `/livez`. Defaults: liveness initial 10s/period 10s; readiness initial 5s/period 5s.

### `api.ingress`

| Key | Type | Default | Description |
|---|---|---|---|
| `api.ingress.enabled` | bool | `false` | Create an Ingress for the API. Most deployments front the API via the frontend ingress instead. |
| `api.ingress.className` | string | `""` | IngressClass. |
| `api.ingress.annotations` | object | `{}` | Ingress annotations. |
| `api.ingress.hosts` | list | see values | Host/path rules. |
| `api.ingress.tls` | list | `[]` | TLS configuration. |

## `controller`

The controller-runtime operator. Single leader-elected replica by default.

| Key | Type | Default | Description |
|---|---|---|---|
| `controller.enabled` | bool | `true` | Deploy the controller. |
| `controller.replicaCount` | int | `1` | Replicas. Leader election means only one is active; extras are standby. |
| `controller.image.repository` | string | `ghcr.io/lenaxia/llmsafespaces/controller` | |
| `controller.image.tag` | string | `""` | Same pinning recommendation as `api.image.tag`. |
| `controller.image.digest` | string | `""` | Same semantics as `api.image.digest` (#476). |
| `controller.watchNamespaces` | string | `""` | Comma-separated namespaces to watch. `""` under `rbac.scope=cluster` = cluster-wide; under `rbac.scope=namespace` (the default) it DERIVES the workspace namespace (a cluster-wide cache cannot sync informers against namespaced RBAC — run 35872827066). Any value containing `"*"` fails the render under namespace scope (watch-all or a bogus `"*"` namespace — both crashloop there; valid under cluster scope only). Split-namespace topologies (`api.config.kubernetes.namespace` ≠ release ns): the derived cache leaves the free-models refresher's catalog unreachable (no ConfigMap at all, non-fatal) — listing BOTH namespaces remedies it ONLY under cluster scope; under namespace scope the release-ns Role cannot cover a release-ns informer (same crashloop). |
| `controller.leaderElection.enabled` | bool | `true` | |
| `controller.apiServiceURL` | string | `""` | In-cluster API URL the controller polls (30s, cached) for org-level suspension (D20). Empty derives from release name + namespace. |
| `controller.apiPublicURL` | string | `""` | Publicly reachable API origin for user-facing dev-preview URLs (`LLMSAFESPACE_API_PUBLIC_URL` on workspace pods, #1332). Not the in-cluster service URL. Empty derives `https://api.<previewOrigin.baseDomain>` when preview origins are enabled; agentd refuses cluster-internal origins either way. |
| `controller.metricsAddr` | string | `"127.0.0.1:8080"` | Metrics bind address. Loopback by default (F1.4.3) — run a `kube-rbac-proxy` sidecar for Prometheus. Override to `0.0.0.0:8080` only if you accept the unauthenticated-metrics trade-off. |
| `controller.probeAddr` | string | `":8081"` | Health probe port. |
| `controller.webhookPort` | int | `9443` | Webhook server port. |

### `controller.inferenceRelay` (opt-in, Epic 42)

The self-hosted multi-cloud relay fleet. Disabled by default. Works under both scopes: under `rbac.scope=namespace` (the default) it additionally **requires `controller.watchNamespaces`** (the install-time guard — the fleet's cluster-wide Secret informer needs the scoped cache; the relay-safe ClusterRole covers the CRD lifecycle); `rbac.scope=cluster` grants the broader original set.

| Key | Type | Default | Description |
|---|---|---|---|
| `controller.inferenceRelay.enabled` | bool | `false` | Feature gate. |
| `controller.inferenceRelay.routerURL` | string | `"http://relay-router:8080"` | Router `/metrics` scrape URL (controller → router, in-cluster). |
| `controller.inferenceRelay.workspaceRouterURL` | string | `""` | URL workspace pods use to reach the router. Empty → derived cross-namespace FQDN. |
| `controller.inferenceRelay.artifact.urls` | list | `[github.com/.../v0.1.0-relay]` | Mirror URLs for the relay-proxy binary (cloud-init downloads + verifies). At least one required. |
| `controller.inferenceRelay.artifact.sha256Arm64` | string | `671c46...` | Hex SHA-256 of the arm64 binary. **Required** when enabled. |
| `controller.inferenceRelay.artifact.sha256Amd64` | string | `ac12e2...` | Hex SHA-256 of the amd64 binary. **Required** when enabled. |
| `controller.inferenceRelay.upstreamURL` | string | `"https://opencode.ai/zen/v1"` | Upstream the fleet proxies to. Default uses the anonymous `public` key for free Zen models. |
| `controller.inferenceRelay.upstreamAuth.keySecret.name` | string | `""` | Optional K8s Secret with a real upstream key (paid gateway). Empty = forward `Bearer public` unchanged. |
| `controller.inferenceRelay.upstreamAuth.keySecret.key` | string | `"key"` | Key within the Secret. |
| `controller.inferenceRelay.upstreamAuth.header` | string | `""` | Header name to set. Empty = `Authorization`. Use `x-api-key` for Anthropic-native upstreams. |

The `router` sub-block configures the in-cluster relay-router Deployment (image, service, resources, scheduling).

### `controller.freeModelsRefresher`

| Key | Type | Default | Description |
|---|---|---|---|
| `controller.freeModelsRefresher.enabled` | bool | `true` | Periodically fetch the opencode free-tier model catalog from models.dev and publish as a ConfigMap. Eliminates the in-pod relay-injector restart cycle (~6-8s saved per cold start and resume). Disable to fall back to the legacy in-pod injector. |
| `controller.freeModelsRefresher.refreshInterval` | duration | `6h` | Refetch cadence. Catalog changes ~weekly. |
| `controller.freeModelsRefresher.apiURL` | string | `""` | Override catalog URL. Empty defaults to `https://models.dev/api.json`. Useful for air-gapped clusters. |

### `controller.resources`

Defaults: requests `100m` / `256Mi`, limits `500m` / `512Mi`.

## `workspace`

Platform requirements for workspace pods.

| Key | Type | Default | Description |
|---|---|---|---|
| `workspace.cgroupV2Required` | bool | `true` | cgroup v2 is a **hard requirement** for memory-pressure warnings, `workspace_memory_bytes`, and OOM attribution. On cgroup v1 these features silently produce nothing (agentd logs a single Warn per boot). |
| `workspace.defaultStorageClass` | string | `""` | When non-empty, pins the `workspace.defaultStorageClass` instance setting at API boot (read-only in admin UI; PUTs return 409) and enforces it: a create with a different `storageClass` is a 422, and `webhooks.allowedStorageClassNames` defaults to the pin. When empty, the setting stays admin-mutable and saves are checked against the cluster's StorageClasses (422 if not found). |

## `terminal`

| Key | Type | Default | Description |
|---|---|---|---|
| `terminal.allowedOrigins` | list | `[]` | Additional origins accepted by the WebSocket terminal proxy. Default is same-origin only (G39 fix). Non-browser clients (no Origin) authenticate via the single-use ticket. `"*"` disables Origin checking entirely — use only if you understand the cross-site WebSocket hijacking risk. |

## CRDs

There is no values toggle (the former `crds.install` key was read by no template). Helm 3 installs `crds/` on first install and never upgrades it; to manage CRDs out-of-band, install with `helm install --skip-crds` and apply `helm/crds/` yourself before every upgrade.

## `externalSecret`

The chart creates a Secret with DB/Redis/JWT/master credentials. All auto-generated as 32-char random strings on first install (G26 fix) when left empty.

| Key | Type | Default | Description |
|---|---|---|---|
| `externalSecret.create` | bool | `true` | Create the Secret. `false` = use `existingSecret`. |
| `externalSecret.existingSecret` | string | `""` | Existing Secret name (keys: `postgres-password`, `redis-password`, `jwt-secret`, `master-secret`). |
| `externalSecret.postgresPassword` | string | `""` | Postgres password. Empty = auto-generate. **Pinning a value rotates it on upgrade;** the Secret is `helm.sh/resource-policy: keep` so the random value is stable across upgrades. |
| `externalSecret.redisPassword` | string | `""` | Redis password. Empty = auto-generate. |
| `externalSecret.jwtSecret` | string | `""` | JWT HMAC signing key. Empty = auto-generate. |
| `externalSecret.masterSecret` | string | `""` | Root KEK. Auto-generated as 64-char random. **Rotating invalidates all admin-encrypted credentials.** |

!!! warning "Rotation out of vulnerable state"
    If a previous chart version left `postgres-password="changeme"` or `redis-password=""`, the next `helm upgrade` re-randomizes both. You **must** then run the `ALTER USER` procedure in `NOTES.txt` to sync the Postgres role.

## `masterSecret` (KEK delivery — US-50.1)

How the master KEK reaches the API container. Distinct from `externalSecret.masterSecret` (which is the *value*).

| Key | Type | Default | Description |
|---|---|---|---|
| `masterSecret.deliveryMethod` | string | `"file"` | `file` (default) projects the KEK as a read-only file mount at `fileMountPath` (mode 0440). `env` is the legacy opt-in (delivers as `LLMSAFESPACES_MASTER_SECRET` env var) — retained for non-Helm deploys, logs a deprecation warning. |
| `masterSecret.fileMountPath` | string | `/var/run/secrets/llmsafespaces/master-secret` | File mount path. **Must NOT be inside `/etc/llmsafespaces`** (the config volume mountPath) — nested subPath mounts fail on some kernel/runtime combinations. |

## `kms` (Cloud KMS — Epic 57 US-57.1)

Opt-in. When enabled, the master KEK is backed by cloud KMS instead of the local static/sealed file. The key never leaves the cloud service.

| Key | Type | Default | Description |
|---|---|---|---|
| `kms.aws.enabled` | bool | `false` | Enable AWS KMS provider. |
| `kms.aws.region` | string | `""` | AWS region. |
| `kms.aws.credentialsSecret` | string | `""` | Existing K8s Secret with a credentials-file key at `credentials` (AWS shared-credentials INI format). File-mounted, not IRSA — narrower trust surface per US-50.1's pattern. |
| `kms.aws.keyArns.providerCredentials` | string | `""` | KMS key ARN for admin/org LLM API keys. |
| `kms.aws.keyArns.orgCredentials` | string | `""` | KMS key ARN for org-level credentials. |
| `kms.aws.keyArns.masterKek` | string | `""` | KMS key ARN for API keys + org SSO client secrets. |

Three keys required (D4 per-purpose domain separation). The master-secret file mount is **retained under KMS** to protect the Redis DEK cache.

## `datastore` (NetworkPolicies)

| Key | Type | Default | Description |
|---|---|---|---|
| `datastore.networkPolicy.enabled` | bool | `true` | Block ingress to Postgres/Valkey except from the API and migration Job. Workspace pods cannot reach datastores. Gated by the master `networkPolicy.enabled`. |
| `datastore.networkPolicy.postgresPodSelectorLabels` | object | `{app: postgres}` | Pod selector for the postgres pods. Override for Bitnami (`{app.kubernetes.io/name: postgresql}`). |
| `datastore.networkPolicy.valkeyPodSelectorLabels` | object | `{app: valkey}` | Pod selector for the valkey pods. |

## `postgresql`

Connection details consumed by the API config. The chart does **not** bundle Postgres.

| Key | Type | Default | Description |
|---|---|---|---|
| `postgresql.host` | string | `postgres` | |
| `postgresql.port` | int | `5432` | |
| `postgresql.user` | string | `llmsafespaces` | |
| `postgresql.database` | string | `llmsafespaces` | |
| `postgresql.sslMode` | string | `disable` | `disable`/`require`/`verify-ca`/`verify-full`. **Use `verify-full` in production.** |
| `postgresql.maxOpenConns` | int | `25` | |
| `postgresql.maxIdleConns` | int | `10` | |
| `postgresql.connMaxLifetime` | duration | `5m` | |

## `redis`

The chart does **not** bundle Redis.

| Key | Type | Default | Description |
|---|---|---|---|
| `redis.host` | string | `redis-master` | |
| `redis.port` | int | `6379` | |
| `redis.db` | int | `0` | |
| `redis.poolSize` | int | `20` | |
| `redis.tls` | bool | `false` | TLS-in-transit to Redis (#465). Required for AWS ElastiCache (TransitEncryptionEnabled), GCP Memorystore with TLS, or self-hosted Redis/Valkey with TLS. The API client uses a `tls.Config` with `ServerName` set from `redis.host`. |
| `redis.insecureSkipVerify` | bool | `false` | When `redis.tls=true`, skip certificate verification. **DEV ONLY** — for self-signed certs on a local cluster. Never enable in production; use a CA-signed cert instead. |

!!! warning "H3 production requirement"
    The API caches per-workspace `opencode` passwords in Redis in **plaintext**. Production Redis **must** provide TLS in-transit, at-rest encryption, and a NetworkPolicy restricting ingress to API pods.

## `migrations`

| Key | Type | Default | Description |
|---|---|---|---|
| `migrations.enabled` | bool | `true` | Run migrations as a Helm pre-install/pre-upgrade Job (`migrate/migrate` image). |
| `migrations.image.repository` | string | `""` | Empty falls back to `migrate/migrate:v4.17.1`. |
| `migrations.image.tag` | string | `""` | |
| `migrations.backoffLimit` | int | `3` | Job backoff limit. |
| `migrations.ttlSecondsAfterFinished` | int | `600` | TTL for completed Job. |

## `dbInit` (optional role/database bootstrap)

Disabled by default. Enable on green-field Postgres where the role+DB don't exist yet.

| Key | Type | Default | Description |
|---|---|---|---|
| `dbInit.enabled` | bool | `false` | Render a pre-install Job that runs idempotent `CREATE ROLE`/`CREATE DATABASE` as a superuser. |
| `dbInit.image.repository` / `tag` | string | `postgres` / `16-alpine` | Image with the `psql` client. |
| `dbInit.superuserSecret.name` | string | `""` | **Required** when enabled. Secret holding Postgres superuser credentials. |
| `dbInit.superuserSecret.userKey` | string | `username` | |
| `dbInit.superuserSecret.passwordKey` | string | `password` | |

## `networkPolicy` (Epic 17 G16)

| Key | Type | Default | Description |
|---|---|---|---|
| `networkPolicy.enabled` | bool | `true` | Master toggle. Ships `workspace-default-deny-ingress` and `workspace-egress`. **Threat model A2 requires SOME default-deny** — if you disable this, document the equivalent control. |
| `networkPolicy.workspaceEgress.enabled` | bool | `true` | Workspace egress NetworkPolicy. Disable **only** when a CNI-native policy (Cilium CNP, Calico GNP) enforces a strict FQDN allowlist — otherwise pods have no egress restriction. The K8s NP allows `0.0.0.0/0` which would union-defeat a Cilium CNP. |
| `networkPolicy.workspaceEgress.mode` | string | `public` | Egress posture (#821): `public` = legacy 0.0.0.0/0-minus-blocked-CIDRs deny-list (staged default); `allowlist` = explicit destination allowlist (no general public rule; DNS + API relay + optional relay-router + the CIDR groups below). Invalid values fail the render. |
| `networkPolicy.workspaceEgress.externalPolicies` | list | `[]` | Replacement policies (`{kind: NetworkPolicy\|CiliumNetworkPolicy, name}`) in the workspace namespace. With `workspaceEgress.enabled=false` the render fails unless this is set or `networkPolicy.cilium.enabled=true`. The controller holds workspace pods until each exists. |
| `networkPolicy.profile` | string | `""` | `production` requires `networkPolicy.enabled` and non-empty `clusterCIDRs.vpc/node/pod/service`. |
| `networkPolicy.clusterCIDRs.{vpc,node,pod,service,kubeAPIServer}` | list | `[]` | The cluster's own ranges (IPv4/IPv6), subtracted from the workspace internet rules and denied by the Cilium deny. |
| `networkPolicy.blockedEgressCIDRsV6` | list | ULA, link-local, loopback, multicast | IPv6 ranges subtracted from `::/0` (ULA includes the IMDS `fd00:ec2::254`). |
| `networkPolicy.cilium.enabled` | bool | `false` | Always render the non-widening CiliumNetworkPolicy `<release>-workspace-internal-deny` (egressDeny on nodes, kube API, internal CIDRs, non-platform pods, DNS to the world). |
| `networkPolicy.cilium.internalDeny.allowedNamespaces` | list | `[]` | Namespaces whose pods an allow policy may still grant (e.g. `kubernetes-mcp`). |
| `networkPolicy.cilium.internalDeny.allowedReleaseComponents` | list | `[api, relay-router, workspace-dns]` | Release-namespace `app.kubernetes.io/component` values not denied. |
| `workspaceDNS.enabled` | bool | `true` | Workspace-only CoreDNS that refuses DNS-rebind names; workspace pods get `dnsPolicy: None` pointing at it. |
| `workspaceDNS.rebindZones` / `extraBlockedZones` | list | wildcard-IP zones / `[]` | Zones where hex/IPv6 address spellings are refused too / zones refused outright. |
| `workspaceDNS.legacyClusterDNSEgress` | bool | `false` | Rollout lever: also allow DNS to kube-dns (for pods created before the resolver). Skips the rebind refusal while on. |
| `networkPolicy.dnsAudit.enabled` | bool | `false` | Cilium only. Render `<release>-workspace-dns-audit`, a CNP that sends workspace DNS through the Cilium DNS proxy so Hubble logs it with the pod's workspace labels. Rules mirror the egress NP's DNS rules. See [DNS audit](../operator/dns-audit.md); workspace DNS is privacy-sensitive. |
| `networkPolicy.dnsAudit.publicResolvers` | string | `auto` | `auto`/`never`: no public-resolver rule. `always`: proxy direct public DNS too, which **widens** egress to public port 53 unless the Cilium deny is on. |
| `networkPolicy.dnsAudit.resolverCIDRs` | list | `[]` | Internal resolvers a workspace may query directly (e.g. `169.254.169.253/32`). **Allows** port 53 to them; bypasses the workspace resolver's refusals. |
| `networkPolicy.workspaceEgress.allowlist.llmCIDRs` | list | `[]` | Data-plane group: LLM inference endpoint CIDRs (direct-to-Zen, provider APIs), rendered on TCP 443/80 in `allowlist` mode. Resolve CDN-fronted endpoints at deploy time. |
| `networkPolicy.workspaceEgress.allowlist.tooling.enabled` | bool | `true` | Tooling group toggle — the #821 data-plane/tooling split. `false` yields an LLM/relay-only egress posture. |
| `networkPolicy.workspaceEgress.allowlist.tooling.cidrs` | list | `[]` | Tooling group: package-registry + git-host CIDRs, rendered on TCP 443/80 in `allowlist` mode when `tooling.enabled=true`. |
| `networkPolicy.apiPodLabelSelector` | object | `{app.kubernetes.io/name: llmsafespaces, app.kubernetes.io/component: api}` | Selector for the API pods allowed to reach workspaces on agentd port 4097. |
| `networkPolicy.controllerPodLabelSelector` | object | `{app.kubernetes.io/name: llmsafespaces, app.kubernetes.io/component: controller}` | Selector for controller pods (health polling on admin port 4098). |
| `networkPolicy.prometheusPodLabelSelector` | object | `{app.kubernetes.io/name: prometheus}` | Selector for Prometheus (scraping :4098/metrics). Only effective when `monitoring.serviceMonitors.agentdPodMonitor.enabled` is true. |
| `networkPolicy.prometheusNamespace` | string | `""` | Namespace where Prometheus runs. Defaults to release namespace; typically override to e.g. `monitoring`. |
| `networkPolicy.apiIngressRestricted` | bool | `false` | Opt-in default-deny ingress for the API pod. Admits only controller, kube-system (kubelet probes), and `apiIngressSourcePodSelector`. Default `false` because the user-traffic source is deployment-specific. |
| `networkPolicy.apiIngressSourcePodSelector` | object | `{app.kubernetes.io/name: llmsafespaces, app.kubernetes.io/component: frontend}` | Pod selector allowed to send user traffic to the API when `apiIngressRestricted=true`. Override to your ingress controller. |
| `networkPolicy.dnsNamespace` | string | `kube-system` | Namespace for the DNS service. |
| `networkPolicy.dnsPodLabelSelector` | object | `{k8s-app: kube-dns}` | DNS pod selector. |
| `networkPolicy.allowedEgressCIDRs` | list | `[0.0.0.0/0]` | CIDR allowlist for sandbox egress in the legacy `public` posture. Default allows all public internet. The `blockedEgressCIDRs` subtraction (`except:`) is attached only to the `0.0.0.0/0` entry — Kubernetes rejects `except` entries that are not subnets of the `cidr`. For a real destination allowlist use `workspaceEgress.mode=allowlist`. |
| `networkPolicy.blockedEgressCIDRs` | list | see below | Block egress to RFC1918 + CGNAT + cloud-metadata. **Keep in sync with `controller/internal/workspace/network_policy.go`** — the chart-test `TestG16_DefaultRender_BlockedEgressIncludesAllControllerSideCIDRs` pins parity. |

Default `blockedEgressCIDRs`:

```yaml
blockedEgressCIDRs:
  - 10.0.0.0/8        # RFC1918
  - 172.16.0.0/12     # RFC1918
  - 192.168.0.0/16    # RFC1918
  - 169.254.0.0/16    # link-local + cloud metadata (169.254.169.254)
  - 100.64.0.0/10     # CGNAT — managed K8s pod CIDRs (AKS, some EKS, k3s)
  - 127.0.0.0/8       # loopback
  - 224.0.0.0/4       # multicast
```

## `serviceAccount`

| Key | Type | Default | Description |
|---|---|---|---|
| `serviceAccount.api.create` | bool | `true` | Create the API SA. |
| `serviceAccount.api.annotations` | object | `{}` | E.g. `eks.amazonaws.com/role-arn` for SES IRSA. |
| `serviceAccount.api.name` | string | `""` | Override SA name. |
| `serviceAccount.controller.create` | bool | `true` | |
| `serviceAccount.controller.annotations` | object | `{}` | |
| `serviceAccount.controller.name` | string | `""` | |

## `rbac`

| Key | Type | Default | Description |
|---|---|---|---|
| `rbac.create` | bool | `true` | Create (Cluster)Role + (Cluster)RoleBinding. |
| `rbac.scope` | string | `"namespace"` | **`namespace`** (default, G5): WRITES namespace-bound — the workspace-lifecycle Role binds in the WORKSPACE namespace (the `api.config.kubernetes.namespace` override, else the release namespace). **`cluster`**: adds the gated ClusterRole + binding — full CRUD cluster-wide on the `llmsafespaces.dev` CR families, cluster-wide READS on the core resource families its rules list (writes on those stay namespace-bound), plus conditional branches that differ — RELAY extends reads AND writes cluster-wide, REFRESHER (default-active) extends configmap READS only (its writes ride the release-ns Role); `rbac.yaml`'s rules blocks are the authoritative enumeration. (The read-only `storageclasses` ClusterRole is always created regardless of scope.) Under `namespace` scope, `controller.inferenceRelay.enabled` additionally requires `controller.watchNamespaces` (install-time guard). Even in cluster mode, no mutating verbs on secrets/pods in the base (non-conditional) rules (chart_test.go:1796-1826). |

## `webhooks`

Validating webhooks for Workspace and RuntimeEnvironment. **Requires cert-manager.**

| Key | Type | Default | Description |
|---|---|---|---|
| `webhooks.enabled` | bool | `true` | Deploy webhook configuration. Set `false` if you lack cert-manager; validation still happens server-side in the API. |
| `webhooks.issuerKind` | string | `"Issuer"` | `Issuer` (namespace-scoped) or `ClusterIssuer`. |
| `webhooks.existingIssuer` | string | `""` | Use an existing Issuer. Empty = create self-signed. |
| `webhooks.failurePolicy` | string | `"Fail"` | `Fail` (recommended) or `Ignore`. |
| `webhooks.timeoutSeconds` | int | `10` | Max 30s. |
| `webhooks.allowedImageRegistries` | list | `["ghcr.io/lenaxia/"]` | Registry prefixes a Workspace runtime image reference must match. Empty = only RuntimeEnvironment-name references allowed. |
| `webhooks.allowedStorageClassNames` | list | `[]` | If non-empty, `spec.storage.storageClassName` must be one of these on create (or a class-changing update). Unset = `[workspace.defaultStorageClass]` when pinned, otherwise any. An explicit list must include the pin. |
| `webhooks.maxWorkspaceStorageGi` | int | `1024` | Max workspace storage in GiB. 0 disables. |
| `webhooks.maxWorkspaceCPUMillicores` | int | `16000` | Max CPU per workspace. 0 disables. |
| `webhooks.maxWorkspaceMemoryMi` | int | `65536` | Max memory per workspace. 0 disables. |
| `webhooks.tenantQuota.maxWorkspacesPerTenant` | int | `0` | Max concurrent workspace pods per tenant (Epic 51 S51.2). 0 = disabled. Recommended: 10-20. |
| `webhooks.tenantQuota.maxCPUMillisPerTenant` | int | `0` | Max aggregate CPU per tenant. Recommended: 8000. |
| `webhooks.tenantQuota.maxMemoryMiPerTenant` | int | `0` | Max aggregate memory per tenant. Recommended: 16384. |

## `gvisor` (Epic 51)

| Key | Type | Default | Description |
|---|---|---|---|
| `gvisor.enabled` | bool | `false` | Create a `gvisor` RuntimeClass (handler: `runsc`) and set `--default-runtime-class=gvisor` on the controller. **Prerequisites:** runsc installed on all workspace nodes, container runtime configured with the runsc handler. |
| `gvisor.defaultRuntimeClass` | string | `"gvisor"` | RuntimeClass name. Change if you have a custom one. |

Individual workspaces opt out via `spec.runtimeClass: "runc"` — admin-gated by the validating webhook (requires annotation `llmsafespaces.dev/allow-runtime-class-override: "true"`).

## `runtimeEnvironments`

Seeded `RuntimeEnvironment` CRDs.

| Key | Type | Default | Description |
|---|---|---|---|
| `runtimeEnvironments.base.image.repository` | string | `ghcr.io/lenaxia/llmsafespaces/base` | Base runtime image. |
| `runtimeEnvironments.base.image.tag` | string | `"2026.09.0"` | CalVer `YYYY.MM.x`, mirrors the image-factory catalog seed default row (design 0053 D5/S4). NEVER the platform version — the release train does not build base tags. Drift from the seed fails repolint (issue #1237). |

## `frontend`

Optional web UI. React 19 + TypeScript + Vite.

| Key | Type | Default | Description |
|---|---|---|---|
| `frontend.enabled` | bool | `true` | Deploy the frontend. Requires `api.config.security.allowedOrigins`. |
| `frontend.replicaCount` | int | `1` | |
| `frontend.image.repository` / `tag` / `pullPolicy` | | `ghcr.io/lenaxia/llmsafespaces/frontend` / `""` / `IfNotPresent` | |
| `frontend.apiBaseUrl` | string | `"/api/v1"` | API base URL injected at container start. |
| `frontend.ingress.enabled` | bool | `false` | Create a frontend Ingress. |
| `frontend.ingress.className` | string | `""` | |
| `frontend.ingress.host` | string | `safespace.example.com` | Primary hostname. |
| `frontend.ingress.tls` | bool | `true` | **Default flipped `false → true` (RT-6.14).** Pre-fix exposed the frontend over plain HTTP, leaking JWT cookies. |
| `frontend.ingress.tlsSecret` | string | `""` | Existing TLS Secret name. |
| `frontend.ingress.annotations` | object | see values | Security headers for ingress-nginx: CSP (`frame-ancestors 'none'`), `X-Frame-Options: DENY`, HSTS, `X-Content-Type-Options`, `Referrer-Policy`. Override for Traefik/HAProxy. |
| `frontend.ingress.additionalHosts` | list | `[]` | Additional hostnames. Each: `{host, [tlsSecret]}`. |

## `mcp`

The MCP server (stdio/SSE). Delegates auth to the API.

| Key | Type | Default | Description |
|---|---|---|---|
| `mcp.enabled` | bool | `false` | Deploy the MCP server (the default image is not published). |
| `mcp.replicaCount` | int | `1` | |
| `mcp.service.type` / `port` | | `ClusterIP` / `3001` | |
| `mcp.apiBaseUrl` | string | `"http://{{ .Release.Name }}-api:8080"` | In-cluster API URL. |
| `mcp.timeout` | duration | `300s` | `session_message` timeout. |

| `internalToken` | string | `""` | Shared secret for controller↔API internal org-status calls (D20). Empty = auto-generate. The internal org-status endpoint **fails closed (403)** when unset. |

## `email` (Epic 49)

| Key | Type | Default | Description |
|---|---|---|---|
| `email.enabled` | bool | `false` | Enable transactional email (org invitations, password reset, verification). Disabled = NoopProvider logs to stderr. |
| `email.provider` | string | `""` | `""` (noop) or `"ses"`. `"smtp"` is future. |
| `email.sesRegion` | string | `""` | AWS region. |
| `email.fromAddress` | string | `""` | Verified SES sender. |
| `email.baseUrl` | string | `""` | Public origin for email body links. Must match the frontend ingress host. |

For SES, configure IRSA via `serviceAccount.api.annotations` (`eks.amazonaws.com/role-arn`). No static AWS credentials stored.

These values are the only email configuration: the admin settings page shows them read-only (`email.*`, "Not configured" when empty) and refuses edits with `409`.

## `oidc` (per-org SSO plumbing — Epic 43)

Instance-level wiring for the per-org OIDC flow. Does **not** configure an IdP — each org does that via `/api/v1/orgs/:id/sso`.

| Key | Type | Default | Description |
|---|---|---|---|
| `oidc.redirectBaseUrl` | string | `""` | Absolute origin the IdP redirects back to. Full callback: `{redirectBaseUrl}/api/v1/auth/sso/:orgSlug/callback`. **Set in production.** Empty derives from `X-Forwarded-*` headers (F11 gap documented). |
| `oidc.frontendRedirectUrl` | string | `""` | Where the browser lands after SSO callback. Empty = `/`. |
| `oidc.stateCookieName` | string | `""` | Signed PKCE/state cookie name. Empty = `"lsp_sso_state"`. |

## `orgSubdomainRouting` (Epic 54, US-54.3)

Org-scoped login via wildcard subdomain routing. Disabled by default.

| Key | Type | Default | Description |
|---|---|---|---|
| `orgSubdomainRouting.enabled` | bool | `false` | Enable wildcard subdomain routing. |
| `orgSubdomainRouting.baseDomain` | string | `""` | Parent domain. E.g. `app.example.com` → org `acme` → `acme.app.example.com`. **Required** when enabled. |
| `orgSubdomainRouting.cookieDomain` | string | `""` | Cookie Domain attribute. Must start with `.`. **Required** when enabled. |
| `orgSubdomainRouting.wildcardCert.tlsSecret` | string | `""` | Existing wildcard TLS Secret. |
| `orgSubdomainRouting.wildcardCert.issuerRef.name` / `kind` | string | `""` / `ClusterIssuer` | cert-manager Issuer for the wildcard cert. |

**Prerequisites:** wildcard DNS, cert-manager, an ingress controller supporting wildcard host rules.

## `monitoring`

Grafana dashboards, Prometheus alerts, ServiceMonitors. Requires Grafana sidecar + Prometheus Operator.

| Key | Type | Default | Description |
|---|---|---|---|
| `monitoring.enabled` | bool | `false` | Master toggle. |
| `monitoring.dashboards.enabled` | bool | `true` | Deploy dashboard ConfigMaps (`grafana_dashboard: "1"` label). |
| `monitoring.dashboards.namespace` | string | `""` | Override namespace. |
| `monitoring.datasources.enabled` | bool | `true` | Deploy Postgres datasource for the billing dashboard. Requires `${PG_PASSWORD}` env in the Grafana pod. |
| `monitoring.datasources.postgres.uid` | string | `"llmsafespaces-postgres"` | Datasource UID referenced by dashboard panels. |
| `monitoring.prometheusRules.enabled` | bool | `true` | Deploy PrometheusRule resources. |
| `monitoring.serviceMonitors.enabled` | bool | `true` | Deploy ServiceMonitors for API + controller. |
| `monitoring.serviceMonitors.api.bearerTokenSecret` | object | `{}` | Optional bearer token Secret for the API `/metrics` endpoint (required when `LLMSAFESPACES_METRICS_TOKEN` is set). |
| `monitoring.serviceMonitors.agentdPodMonitor.enabled` | bool | `true` | PodMonitor for workspace pods' agentd admin port (`:4098/metrics`). Also extends the workspace NetworkPolicy to permit Prometheus ingress on 4098. |

## `turnstile` (Cloudflare CAPTCHA — US-63.x)

| Key | Type | Default | Description |
|---|---|---|---|
| `turnstile.enabled` | bool | `false` | Enable Turnstile on `/register`. |
| `turnstile.siteKey` | string | `""` | Public site key (baked into frontend HTML). |
| `turnstile.secretKey.existingSecret` | string | `"llmsafespaces-credentials"` | K8s Secret holding the secret key. |
| `turnstile.secretKey.key` | string | `"turnstile-secret"` | Key within the Secret. |
| `turnstile.verifyURL` | string | `"https://challenges.cloudflare.com/turnstile/v0/siteverify"` | Cloudflare verification endpoint. |
