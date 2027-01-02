{{/*
Expand the name of the chart.
*/}}
{{- define "llmsafespaces.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
*/}}
{{- define "llmsafespaces.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Common labels.
*/}}
{{- define "llmsafespaces.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{ include "llmsafespaces.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels.
*/}}
{{- define "llmsafespaces.selectorLabels" -}}
app.kubernetes.io/name: {{ include "llmsafespaces.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Component-specific labels.
*/}}
{{- define "llmsafespaces.api.labels" -}}
{{ include "llmsafespaces.labels" . }}
app.kubernetes.io/component: api
{{- end }}

{{- define "llmsafespaces.api.selectorLabels" -}}
{{ include "llmsafespaces.selectorLabels" . }}
app.kubernetes.io/component: api
{{- end }}

{{- define "llmsafespaces.controller.labels" -}}
{{ include "llmsafespaces.labels" . }}
app.kubernetes.io/component: controller
{{- end }}

{{- define "llmsafespaces.controller.selectorLabels" -}}
{{ include "llmsafespaces.selectorLabels" . }}
app.kubernetes.io/component: controller
{{- end }}

{{/*
Service account names.
*/}}
{{- define "llmsafespaces.api.serviceAccountName" -}}
{{- if .Values.serviceAccount.api.create }}
{{- default (printf "%s-api" (include "llmsafespaces.fullname" .)) .Values.serviceAccount.api.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.api.name }}
{{- end }}
{{- end }}

{{/*
Image factory provider codebuild-ecr (thread 149): two settings the
provider cannot work without.

llmsafespaces.imageFactory.codebuildEcrRegistryPrefix renders the
webhooks.allowedImageRegistries entry for the provider's configured
repository, or "" for any other provider. The webhook matches prefixes on
a "/" boundary and a built image is "<repository>:<tag>@<digest>", so the
entry is the repository's parent path ("<acct>.dkr.ecr.<region>.amazonaws.com/llmsafespaces/"
for ".../llmsafespaces/ws"). A missing or non-ECR repository fails the
render (the API would fail boot on it anyway).

llmsafespaces.imageFactory.validate fails the render when the provider
needs IRSA and the chart-created API ServiceAccount has no
eks.amazonaws.com/role-arn annotation: without it every AWS call fails.
With serviceAccount.api.create=false the operator owns the ServiceAccount
and the chart cannot see its annotations, so the check is skipped.
*/}}
{{- define "llmsafespaces.imageFactory.codebuildEcrRegistryPrefix" -}}
{{- $if := .Values.imageFactory | default dict -}}
{{- if eq (toString ($if.provider | default "")) "codebuild-ecr" -}}
{{- $sub := index ($if.providers | default dict) "codebuild-ecr" | default dict -}}
{{- $repo := "" -}}
{{- range $k, $v := $sub -}}
{{- if eq (lower $k) "repository" -}}{{- $repo = trim (toString $v) -}}{{- end -}}
{{- end -}}
{{- if not $repo -}}
{{- fail "imageFactory.provider=codebuild-ecr requires imageFactory.providers.codebuild-ecr.repository (the ECR repository URI <account>.dkr.ecr.<region>.amazonaws.com/<name>); the chart derives the webhooks.allowedImageRegistries entry from it" -}}
{{- end -}}
{{- if not (regexMatch `^[0-9]{12}\.dkr\.ecr\.[a-z0-9-]+\.amazonaws\.com(\.cn)?/[a-z0-9]+([._-][a-z0-9]+)*(/[a-z0-9]+([._-][a-z0-9]+)*)*$` $repo) -}}
{{- fail (printf "imageFactory.providers.codebuild-ecr.repository %q must be a private ECR repository URI <account>.dkr.ecr.<region>.amazonaws.com/<name>, without scheme, tag or digest (an unsubstituted ${...} lands here too)" $repo) -}}
{{- end -}}
{{- regexReplaceAll "/[^/]*$" $repo "/" -}}
{{- end -}}
{{- end }}

{{- define "llmsafespaces.imageFactory.validate" -}}
{{- $if := .Values.imageFactory | default dict -}}
{{- if and (eq (toString ($if.provider | default "")) "codebuild-ecr") .Values.serviceAccount.api.create -}}
{{- $ann := .Values.serviceAccount.api.annotations | default dict -}}
{{- if not (trim (toString (index $ann "eks.amazonaws.com/role-arn" | default ""))) -}}
{{- fail "imageFactory.provider=codebuild-ecr needs IRSA: set serviceAccount.api.annotations.\"eks.amazonaws.com/role-arn\" to the image factory API role ARN (IMAGE_FACTORY_API_ROLE_ARN). Without it every AWS call the provider makes fails" -}}
{{- end -}}
{{- end -}}
{{- end }}

{{- define "llmsafespaces.controller.serviceAccountName" -}}
{{- if .Values.serviceAccount.controller.create }}
{{- default (printf "%s-controller" (include "llmsafespaces.fullname" .)) .Values.serviceAccount.controller.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.controller.name }}
{{- end }}
{{- end }}

{{- define "llmsafespaces.frontend.labels" -}}
{{ include "llmsafespaces.labels" . }}
app.kubernetes.io/component: frontend
{{- end }}

{{- define "llmsafespaces.frontend.selectorLabels" -}}
{{ include "llmsafespaces.selectorLabels" . }}
app.kubernetes.io/component: frontend
{{- end }}

{{- define "llmsafespaces.frontend.serviceAccountName" -}}
{{- if .Values.serviceAccount.frontend.create }}
{{- default (printf "%s-frontend" (include "llmsafespaces.fullname" .)) .Values.serviceAccount.frontend.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.frontend.name }}
{{- end }}
{{- end }}

{{/*
Resolve the name of the credentials secret.
*/}}
{{- define "llmsafespaces.secretName" -}}
{{- if .Values.externalSecret.existingSecret }}
{{- .Values.externalSecret.existingSecret }}
{{- else }}
{{- printf "%s-credentials" (include "llmsafespaces.fullname" .) }}
{{- end }}
{{- end }}

{{/*
Resolve the namespace where sandbox/workspace CRDs are created. Falls back to
the release namespace if not explicitly set.
*/}}
{{- define "llmsafespaces.workspaceNamespace" -}}
{{- default .Release.Namespace .Values.api.config.kubernetes.namespace }}
{{- end }}

{{/*
The controller's Secret-informer namespaces under rbac.scope=cluster +
relayOnlyKeyDelivery.enabled (design 0058 §4.3: the controller never reads
the llm-relay keypair Secret, and a cluster-wide Secret informer would LIST
it). Comma-joined, deduplicated, in order: the workspace namespace (the
workspace-lifecycle Role grants Secrets there), the release namespace when
the InferenceRelay fleet is on (the release-ns Role grants Secrets there for
its tokens/VM keys), then any explicit controller.watchNamespaces entries
(operator-bound namespaces; "*" contributes nothing). Empty on every other
path (namespace scope keeps Secrets on --watch-namespaces). The llm-relay
namespace is never added; the guard in llm-relay-rbac.yaml refuses a render
where it would appear.
*/}}
{{- define "llmsafespaces.controller.secretNamespaces" -}}
{{- if and (eq (.Values.rbac.scope | default "namespace") "cluster") .Values.relayOnlyKeyDelivery.enabled -}}
{{- $ns := list (include "llmsafespaces.workspaceNamespace" .) -}}
{{- if .Values.controller.inferenceRelay.enabled -}}
{{- $ns = append $ns .Release.Namespace -}}
{{- end -}}
{{- range (splitList "," (default "" .Values.controller.watchNamespaces | toString)) -}}
{{- $w := trim . -}}
{{- if and $w (ne $w "*") -}}
{{- $ns = append $ns $w -}}
{{- end -}}
{{- end -}}
{{- join "," (uniq $ns) -}}
{{- end -}}
{{- end }}

{{/*
The rules of the controller's opt-in cluster-wide grant
(<fullname>-controller-cluster, bound only under rbac.scope=cluster). A
named template so the relay-only guard in llm-relay-rbac.yaml inspects
the exact rules rbac.yaml renders. Under relayOnlyKeyDelivery.enabled the
core read rule omits secrets: the controller's Secret reads come from the
namespaced Roles, and its Secret informer is confined by
--secret-namespaces (design 0058 §4.3).
*/}}
{{- define "llmsafespaces.controller.clusterRules" -}}
- apiGroups: ["llmsafespaces.dev"]
  resources:
    - workspaces
    - workspaces/status
    - workspaces/finalizers
    - runtimeenvironments
{{- if .Values.controller.inferenceRelay.enabled }}
    - inferencerelays
    - inferencerelays/status
    - inferencerelays/finalizers
{{- end }}
  verbs: ["get", "list", "watch", "create", "update", "patch", "delete"]
# Read-only cluster-wide watches for the controller-runtime
# informer cache. CRUD on these resources is restricted to the
# workspace namespace via the Role above. Without these the cache
# reflector fails to start and the controller crash-loops.
- apiGroups: [""]
{{- if .Values.relayOnlyKeyDelivery.enabled }}
  resources: ["pods", "persistentvolumeclaims", "events", "serviceaccounts"]
{{- else }}
  resources: ["pods", "secrets", "persistentvolumeclaims", "events", "serviceaccounts"]
{{- end }}
  verbs: ["get", "list", "watch"]
{{- if .Values.controller.inferenceRelay.enabled }}
# ConfigMaps for relay-router-peers sync (InferenceRelay reconciler).
# Full CRUD including delete (the reconciler destroys + reprovisions
# relay VMs, which involves deleting the peer-config ConfigMap).
- apiGroups: [""]
  resources: ["configmaps"]
  verbs: ["get", "list", "watch", "create", "update", "patch", "delete"]
{{- else if .Values.controller.freeModelsRefresher.enabled }}
# ConfigMaps for the free-models refresher informer cache (#469).
# Read-only at cluster scope — the manager's cache creates a cluster-
# wide ConfigMap informer on first Get; without this grant the
# reflector fails with "configmaps is forbidden ... at the cluster
# scope". Writes (create/update/patch) go through the namespace-scoped
# Role, which restricts them to the release namespace. Mirrors the
# read-only ClusterRole pattern used for pods/PVCs.
- apiGroups: [""]
  resources: ["configmaps"]
  verbs: ["get", "list", "watch"]
{{- end }}
- apiGroups: ["networking.k8s.io"]
  resources: ["networkpolicies"]
  verbs: ["get", "list", "watch"]
{{- end }}

{{/*
Resolve image references — defaults the tag to .Chart.AppVersion if omitted.
When .Values.<svc>.image.digest is set, the image is pinned to
repo@digest (immutable content-addressable ref, ignoring tag). Operators
use this to avoid GHCR tag GC issues (#454, #476).
*/}}
{{- define "llmsafespaces.api.image" -}}
{{- if .Values.api.image.digest -}}
{{- printf "%s@%s" .Values.api.image.repository .Values.api.image.digest -}}
{{- else -}}
{{- $tag := default .Chart.AppVersion .Values.api.image.tag -}}
{{- printf "%s:%s" .Values.api.image.repository $tag -}}
{{- end -}}
{{- end }}

{{/*
Pod selector labels for workspace (sandbox) pods. The controller's
pod-builder applies these labels at controller/internal/workspace/
controller.go:566 so this helper MUST stay in sync.

Used by the workspace NetworkPolicy templates (Epic 17 G16) to scope
default-deny ingress and egress allow-list rules.
*/}}
{{- define "llmsafespaces.workspacePodSelectorLabels" -}}
app: llmsafespaces
component: workspace
{{- end }}

{{- define "llmsafespaces.controller.image" -}}
{{- if .Values.controller.image.digest -}}
{{- printf "%s@%s" .Values.controller.image.repository .Values.controller.image.digest -}}
{{- else -}}
{{- $tag := default .Chart.AppVersion .Values.controller.image.tag -}}
{{- printf "%s:%s" .Values.controller.image.repository $tag -}}
{{- end -}}
{{- end }}

{{- define "llmsafespaces.relayRouter.labels" -}}
{{ include "llmsafespaces.labels" . }}
app.kubernetes.io/component: relay-router
{{- end }}

{{- define "llmsafespaces.relayRouter.selectorLabels" -}}
{{ include "llmsafespaces.selectorLabels" . }}
app.kubernetes.io/component: relay-router
{{- end }}

{{- define "llmsafespaces.llmRelayRouter.selectorLabels" -}}
app.kubernetes.io/name: llm-relay-router
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "llmsafespaces.llmRelayRouter.labels" -}}
{{ include "llmsafespaces.llmRelayRouter.selectorLabels" . }}
app.kubernetes.io/component: relay-router
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
llmsafespaces.positiveIntEnv coerces a numeric value (values-file int,
values-file float, --set string in decimal/exponential notation) to an
exact decimal string for env consumption (strconv.Atoi on the router side).
Fails the render for negative or non-numeric results (a silent 0 would disable the bound): the byte quota and body caps are
security-adjacent §4.7 bounds, and a silent "0" would disable them
(quota 0 = unlimited) just as silently as the scientific-notation class
this replaces.
*/}}
{{- define "llmsafespaces.positiveIntEnv" -}}
{{- $n := (. | float64 | int64) -}}
{{- if lt $n 1 -}}
{{- fail (printf "value %v must coerce to an integer >= 1 (got %d)" . $n) -}}
{{- end -}}
{{- $n | quote -}}
{{- end }}

{{/*
llmsafespaces.agedArgWindowEnv coerces the aged-arg recent-tool-call
window (values-file int/float, --set decimal/exponential string) to an
exact decimal string for env consumption (strconv.Atoi on the router
side). Legal values: -1 (kill switch), 0 (legacy restructure-everything
posture — explicit operator choice only, never a default), >=1 (the
protected recent window; default 2, #2141). A nil/unset value renders
the default 2; garbage, < -1, or NON-INTEGRAL input fails the render
LOUDLY: sprig's float64 silently maps unparseable strings to 0, and
int64 truncation would silently land fractional inputs ("0.4", "1e-30",
"-0.5") on "0" — the exact #2141 poison posture — so numeric shape is
regex-gated BEFORE coercion and integrality is gated AFTER. Note the
template must NOT pipe this through `default` (helm treats 0 as falsy
and would silently rewrite an explicit 0 into 2 — the same
silent-drift class).
*/}}
{{- define "llmsafespaces.agedArgWindowEnv" -}}
{{- $raw := . -}}
{{- if eq (kindOf $raw) "invalid" -}}
{{- $raw = 2 -}}
{{- end -}}
{{- if eq (toString $raw) "" -}}
{{- $raw = 2 -}}
{{- end -}}
{{- if not (regexMatch "^[+-]?[0-9]+(\\.[0-9]+)?([eE][+-]?[0-9]+)?$" (toString $raw)) -}}
{{- fail (printf "agedArgRecentToolCalls value %v must be a number >= -1 (kill switch -1, legacy 0, recent window >= 1; default 2)" $raw) -}}
{{- end -}}
{{- $f := ($raw | float64) -}}
{{- $n := ($f | int64) -}}
{{- if ne $f ($n | float64) -}}
{{- fail (printf "agedArgRecentToolCalls value %v must be an integer >= -1 (coerces to %v) — truncation would silently land a different window (r0 review: \"0.4\"/\"1e-30\" truncate to the #2141 poison zero)" $raw $f) -}}
{{- end -}}
{{- if lt $n -1 -}}
{{- fail (printf "agedArgRecentToolCalls value %v must coerce to an integer >= -1 (got %d)" $raw $n) -}}
{{- end -}}
{{- $n | quote -}}
{{- end }}

{{/*
llmsafespaces.agedArgVoiceEnv validates the aged-arg v4 render voice.
Legal values: user (default — user-role tool logs the model does not
pattern-continue as its own output), legacy (v3 bullets — reproduces
the #2141 fabricated-transcript class; explicit operator choice only,
never a default), sentinel (assistant role wrapped in never-imitate
markers). Nil/unset renders the default; anything else fails the
render LOUDLY (an unknown voice must never silently fall back to the
poison shape — the runtime constructor falls back to "user", the chart
catches it earlier). Note: no `default` pipe — every value is compared
explicitly.
*/}}
{{- define "llmsafespaces.agedArgVoiceEnv" -}}
{{- $raw := . -}}
{{- if eq (kindOf $raw) "invalid" -}}
{{- $raw = "user" -}}
{{- end -}}
{{- if eq (toString $raw) "" -}}
{{- $raw = "user" -}}
{{- end -}}
{{- $v := toString $raw -}}
{{- if not (has $v (list "user" "legacy" "sentinel")) -}}
{{- fail (printf "agedArgRenderVoice value %v must be one of user|legacy|sentinel (default user; legacy reproduces the #2141 fabricated-transcript class)" $v) -}}
{{- end -}}
{{- $v | quote -}}
{{- end }}

{{/*
llmsafespaces.agedArgHeadCapEnv coerces an aged-arg v4 head cap
(rendered args/result chars) to an exact decimal string. Legal values:
-1 (uncapped — legacy rendering), >= 0 (head cap in chars; defaults
480 results / 640 args, #2141 v4). Same numeric-shape regex gate +
integrality gate as agedArgWindowEnv (sprig float64 maps garbage to 0;
int64 truncation would silently land "0.4" on a different cap) — and
the same no-`default` rule (0 is a legal cap meaning "render the head
marker only").
*/}}
{{- define "llmsafespaces.agedArgHeadCapEnv" -}}
{{- $raw := . -}}
{{- if eq (kindOf $raw) "invalid" -}}
{{- fail "agedArg head-cap value is required (nil is not a legal cap; use -1 for uncapped or >=0 for the char cap)" -}}
{{- end -}}
{{- if eq (toString $raw) "" -}}
{{- fail "agedArg head-cap value is required (empty is not a legal cap; use -1 for uncapped or >=0 for the char cap)" -}}
{{- end -}}
{{- if not (regexMatch "^[+-]?[0-9]+(\\.[0-9]+)?([eE][+-]?[0-9]+)?$" (toString $raw)) -}}
{{- fail (printf "agedArg head-cap value %v must be a number (-1 uncapped, >=0 chars)" $raw) -}}
{{- end -}}
{{- $f := ($raw | float64) -}}
{{- $n := ($f | int64) -}}
{{- if ne $f ($n | float64) -}}
{{- fail (printf "agedArg head-cap value %v must be an integer (coerces to %v) — truncation would silently land a different cap (agedArgWindowEnv precedent)" $raw $f) -}}
{{- end -}}
{{- if lt $n -1 -}}
{{- fail (printf "agedArg head-cap value %v must be >= -1 (got %d; -1 = uncapped)" $raw $n) -}}
{{- end -}}
{{- $n | quote -}}
{{- end }}

{{/*
llmsafespaces.agedArgScrubEnv renders the v4 fabrication-scrub bool as
a runtime bool string. Legal: true (default — the scrub breaks the
self-amplification loop) / false. Values of other shapes fail LOUDLY
(helm's `toString` would otherwise stringify e.g. `banana` and the
runtime getEnvBool would silently fall back to the default true —
drift must be visible, not absorbed).
*/}}
{{- define "llmsafespaces.agedArgScrubEnv" -}}
{{- $raw := . -}}
{{- if eq (kindOf $raw) "invalid" -}}
{{- $raw = true -}}
{{- end -}}
{{- if eq (kindOf $raw) "bool" -}}
{{- $raw | toString | quote -}}
{{- else if eq (toString $raw) "true" -}}
{{- "true" | quote -}}
{{- else if eq (toString $raw) "false" -}}
{{- "false" | quote -}}
{{- else -}}
{{- fail (printf "agedArgScrubFabricated value %v must be a bool (true default / false to disable the #2141 v4 scrub)" $raw) -}}
{{- end -}}
{{- end }}

{{- define "llmsafespaces.relayRouter.image" -}}
{{- if .Values.controller.inferenceRelay.router.image.digest -}}
{{- printf "%s@%s" .Values.controller.inferenceRelay.router.image.repository .Values.controller.inferenceRelay.router.image.digest -}}
{{- else -}}
{{- $tag := default .Chart.AppVersion .Values.controller.inferenceRelay.router.image.tag -}}
{{- printf "%s:%s" .Values.controller.inferenceRelay.router.image.repository $tag -}}
{{- end -}}
{{- end }}

{{/*
Resolve the frontend image. Same digest-pinning semantics as the other
image helpers (#476): when .Values.frontend.image.digest is set, produces
repo@digest (ignoring tag); otherwise repo:tag with AppVersion fallback.
*/}}
{{- define "llmsafespaces.frontend.image" -}}
{{- if .Values.frontend.image.digest -}}
{{- printf "%s@%s" .Values.frontend.image.repository .Values.frontend.image.digest -}}
{{- else -}}
{{- $tag := default .Chart.AppVersion .Values.frontend.image.tag -}}
{{- printf "%s:%s" .Values.frontend.image.repository $tag -}}
{{- end -}}
{{- end }}

{{/*
#821: report whether an IPv4 or IPv6 CIDR string falls inside the
private / internal ranges covered by the blockedEgressCIDRs defaults
(IPv4: RFC1918, CGNAT, link-local/metadata, loopback, multicast;
IPv6: ULA fc00::/7, link-local fe80::/10, multicast ff00::/8, loopback
::1). Lexical first/second-octet (v4) / prefix (v6, lowercased) check —
anything that does not parse as a dotted quad or IPv6 literal reports
false and is left to the API server's own ipBlock validation at apply
time.

Used as a render-time footgun guard: allowlist group entries and narrow
allowedEgressCIDRs entries render WITHOUT the blockedEgressCIDRs
subtraction (Kubernetes rejects ipBlock except: entries that are not
subnets of the cidr), so a private entry there would silently reopen
in-cluster or metadata ranges. Callers fail the render instead and
direct the operator to networkPolicy.extraEgressCIDRs, which is the
deliberate no-subtraction escape hatch for internal destinations.

Guard scope (documented honestly): catches well-formed private entries —
the realistic footgun class, IPv4 AND IPv6 (well-formed IPv6-internal
CIDRs are API-valid, so no apply-time backstop exists for them — the
round-3 review finding). Malformed spellings report false here but are
rejected loudly at apply time by the API server's ipBlock validation;
an aggregate CIDR spanning private space (e.g. 0.0.0.0/1, ::/0) is a
residual silent case (contrived input).

Pinned by TestEgress_Allowlist_PrivateGroupCIDRFailsRender,
TestEgress_PublicMode_PrivateNarrowAllowedCIDRFailsRender, and
TestEgress_Allowlist_PublicGroupCIDRsStillRender (over-match guard).
*/}}
{{- define "llmsafespaces.isPrivateInternalCIDR" -}}
{{- $parts := splitList "/" . -}}
{{- $octets := splitList "." (index $parts 0) -}}
{{- if eq (len $octets) 4 -}}
{{- $a := index $octets 0 | int -}}
{{- $b := index $octets 1 | int -}}
{{- if or (eq $a 10) (eq $a 127) -}}
true
{{- else if and (eq $a 172) (ge $b 16) (le $b 31) -}}
true
{{- else if and (eq $a 192) (eq $b 168) -}}
true
{{- else if and (eq $a 169) (eq $b 254) -}}
true
{{- else if and (eq $a 100) (ge $b 64) (le $b 127) -}}
true
{{- else if and (ge $a 224) (le $a 239) -}}
true
{{- else -}}
false
{{- end -}}
{{- else if contains ":" (index $parts 0) -}}
{{- $ip := lower (index $parts 0) -}}
{{- if or (hasPrefix "fc" $ip) (hasPrefix "fd" $ip) (hasPrefix "ff" $ip) (hasPrefix "fe8" $ip) (hasPrefix "fe9" $ip) (hasPrefix "fea" $ip) (hasPrefix "feb" $ip) (eq $ip "::1") -}}
true
{{- else -}}
false
{{- end -}}
{{- else -}}
false
{{- end -}}
{{- end -}}

{{/*
Workspace network sandbox (tsk-mild-uniform-reviews).

llmsafespaces.sandbox.denyV4 / denyV6: the address ranges a workspace pod
must never reach, as a JSON array (callers: `include ... | fromJsonArray`).
IPv4 = networkPolicy.blockedEgressCIDRs + the IPv4 entries of every
networkPolicy.clusterCIDRs list; IPv6 = networkPolicy.blockedEgressCIDRsV6 +
the IPv6 entries. Used as the except: lists of the 0.0.0.0/0 and ::/0
internet rules and as the Cilium deny's toCIDRSet.
*/}}
{{- define "llmsafespaces.sandbox.clusterCIDRs" -}}
{{- $c := default (dict) .Values.networkPolicy.clusterCIDRs -}}
{{- $all := list -}}
{{- range $k := list "vpc" "node" "pod" "service" "kubeAPIServer" -}}
{{- range (index $c $k | default list) -}}
{{- $all = append $all (toString .) -}}
{{- end -}}
{{- end -}}
{{- toJson $all -}}
{{- end -}}

{{- define "llmsafespaces.sandbox.denyV4" -}}
{{- $out := list -}}
{{- range (.Values.networkPolicy.blockedEgressCIDRs | default list) -}}
{{- if not (contains ":" .) -}}{{- $out = append $out . -}}{{- end -}}
{{- end -}}
{{- range (include "llmsafespaces.sandbox.clusterCIDRs" . | fromJsonArray) -}}
{{- if not (contains ":" .) -}}{{- $out = append $out . -}}{{- end -}}
{{- end -}}
{{- toJson (uniq $out) -}}
{{- end -}}

{{- define "llmsafespaces.sandbox.denyV6" -}}
{{- $out := list -}}
{{- range (.Values.networkPolicy.blockedEgressCIDRsV6 | default list) -}}
{{- $out = append $out . -}}
{{- end -}}
{{- range (.Values.networkPolicy.blockedEgressCIDRs | default list) -}}
{{- if contains ":" . -}}{{- $out = append $out . -}}{{- end -}}
{{- end -}}
{{- range (include "llmsafespaces.sandbox.clusterCIDRs" . | fromJsonArray) -}}
{{- if contains ":" . -}}{{- $out = append $out . -}}{{- end -}}
{{- end -}}
{{- toJson (uniq $out) -}}
{{- end -}}

{{/*
llmsafespaces.sandbox.validate: render-time guards. Fails the render when
  - networkPolicy.profile=production and networkPolicy.enabled is false, or
    any networkPolicy.clusterCIDRs list is empty;
  - networkPolicy.workspaceEgress.enabled=false without either the Cilium
    deny (networkPolicy.cilium.enabled) or a declared replacement
    (networkPolicy.workspaceEgress.externalPolicies) — the configuration
    that left prod workspaces with no egress policy (2026-12).
Emits nothing.
*/}}
{{- define "llmsafespaces.sandbox.validate" -}}
{{- $np := .Values.networkPolicy -}}
{{- $profile := default "" $np.profile -}}
{{- if not (has $profile (list "" "production")) -}}
{{- fail (printf "networkPolicy.profile must be \"\" or \"production\", got %q" $profile) -}}
{{- end -}}
{{- if eq $profile "production" -}}
{{- if not $np.enabled -}}
{{- fail "networkPolicy.profile=production requires networkPolicy.enabled=true (workspace pods would run with no network sandbox)" -}}
{{- end -}}
{{- $c := default (dict) $np.clusterCIDRs -}}
{{- range $k := list "vpc" "node" "pod" "service" -}}
{{- if not (index $c $k) -}}
{{- fail (printf "networkPolicy.profile=production requires networkPolicy.clusterCIDRs.%s (the workspace egress deny must name the cluster's own ranges)" $k) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- $we := default (dict) $np.workspaceEgress -}}
{{- $weEnabled := true -}}
{{- if hasKey $we "enabled" -}}{{- $weEnabled = $we.enabled -}}{{- end -}}
{{- $cilium := default (dict) $np.cilium -}}
{{- if and $np.enabled (not $weEnabled) (not $cilium.enabled) (not $we.externalPolicies) -}}
{{- fail "networkPolicy.workspaceEgress.enabled=false needs a replacement: set networkPolicy.cilium.enabled=true (the chart then always renders the non-widening internal deny) or declare the replacement policy in networkPolicy.workspaceEgress.externalPolicies — otherwise workspace pods have NO egress policy" -}}
{{- end -}}
{{- range ($we.externalPolicies | default list) -}}
{{- if not (and .kind .name (has .kind (list "NetworkPolicy" "CiliumNetworkPolicy"))) -}}
{{- fail (printf "networkPolicy.workspaceEgress.externalPolicies entries need kind (NetworkPolicy or CiliumNetworkPolicy) and name, got %v" .) -}}
{{- end -}}
{{- end -}}
{{- if and $cilium.enabled $np.extraEgressCIDRs -}}
{{- fail "networkPolicy.extraEgressCIDRs cannot be combined with networkPolicy.cilium.enabled: the Cilium internal deny wins over every allow, so the extra internal CIDRs would be silently unreachable. Reach in-cluster destinations by pod (networkPolicy.cilium.internalDeny.allowedNamespaces)" -}}
{{- end -}}
{{- end -}}

{{/*
llmsafespaces.sandbox.requiredPolicies: the "Kind/name" list the
controller must find in the workspace namespace before it creates a
workspace pod (--required-sandbox-policies). Comma-joined; empty when
networkPolicy.enabled is false.
*/}}
{{- define "llmsafespaces.sandbox.requiredPolicies" -}}
{{- $np := .Values.networkPolicy -}}
{{- $out := list -}}
{{- if $np.enabled -}}
{{- $fn := include "llmsafespaces.fullname" . -}}
{{- $out = append $out (printf "NetworkPolicy/%s-workspace-default-deny-ingress" $fn) -}}
{{- $we := default (dict) $np.workspaceEgress -}}
{{- $weEnabled := true -}}
{{- if hasKey $we "enabled" -}}{{- $weEnabled = $we.enabled -}}{{- end -}}
{{- if $weEnabled -}}
{{- $out = append $out (printf "NetworkPolicy/%s-workspace-egress" $fn) -}}
{{- end -}}
{{- if (default (dict) $np.cilium).enabled -}}
{{- $out = append $out (printf "CiliumNetworkPolicy/%s-workspace-internal-deny" $fn) -}}
{{- end -}}
{{- range ($we.externalPolicies | default list) -}}
{{- $out = append $out (printf "%s/%s" .kind .name) -}}
{{- end -}}
{{- end -}}
{{- join "," $out -}}
{{- end -}}

{{- define "llmsafespaces.workspaceDNS.fullname" -}}
{{- printf "%s-workspace-dns" (include "llmsafespaces.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "llmsafespaces.workspaceDNS.selectorLabels" -}}
{{ include "llmsafespaces.selectorLabels" . }}
app.kubernetes.io/component: workspace-dns
{{- end -}}

{{/*
llmsafespaces.workspaceDNS.clusterDNSOpen: "true" when workspace pods may
still send DNS to the cluster DNS (kube-dns): the dedicated resolver is
off, or the legacyClusterDNSEgress rollout lever is set.
*/}}
{{- define "llmsafespaces.workspaceDNS.clusterDNSOpen" -}}
{{- if or (not .Values.workspaceDNS.enabled) .Values.workspaceDNS.legacyClusterDNSEgress -}}true{{- else -}}false{{- end -}}
{{- end -}}

{{- define "llmsafespaces.workspaceDNS.selectorFlag" -}}
{{- $m := include "llmsafespaces.workspaceDNS.selectorLabels" . | fromYaml -}}
{{- $out := list -}}
{{- range $k, $v := $m -}}
{{- $out = append $out (printf "%s=%s" $k $v) -}}
{{- end -}}
{{- join "," $out -}}
{{- end -}}
