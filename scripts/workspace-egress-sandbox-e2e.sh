#!/usr/bin/env bash
# Copyright (C) 2026 Michael Kao
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# Workspace network sandbox e2e (tsk-mild-uniform-reviews, GuardDuty P0
# 2027-01). A kind cluster running Cilium (the production CNI, same
# version as ops-prod, kube-proxy replacement on) with the chart's
# sandbox policies applied, probed from a pod carrying the workspace pod
# labels and the controller's DNS config (dnsPolicy None -> the workspace
# resolver).
#
# Every DENY probe has a positive control: phase 0 runs all probes with
# NO workspace policy and requires every target to answer, so a "blocked"
# result later means the policy blocked it, not that nothing listened.
#
# Targets (kind stand-ins for the prod ranges):
#   IMDS          169.254.169.254:80 — a hostNetwork listener on the
#                 worker, with the address on the node's lo
#   host node     the worker's node IP:18080 (hostNetwork listener)
#   remote node   worker2's node IP:18080
#   kube API      the kubernetes Service ClusterIP:443 and the
#                 control-plane node IP:6443
#   other pods    another workspace pod, a non-platform pod in the release
#                 namespace (app=postgres), a pod in another namespace
#   kube-dns      a CoreDNS pod IP:53 (DNS must go through the resolver)
#   DNS out       198.51.100.11:53 outside the cluster
#   internet      198.51.100.10:8080 — a container on a docker network in
#                 TEST-NET-2, outside every cluster CIDR (must WORK)
#   platform API  the fake API pod via its Service name (must WORK; also
#                 proves the resolver forwards cluster names)
#   DNS           169.254.169.254.nip.io / a9fea9fe.nip.io must be REFUSED,
#                 github.com and the API Service name must resolve
#
# Modes (each fails on any reachable internal target):
#   np           the chart NetworkPolicy only (networkPolicy.cilium off)
#   cilium-only  the ops-prod-style config: chart egress NP OFF, the
#                Cilium internal deny ON — the deny alone must hold
#   widened      cilium-only + an allow-ALL egress NetworkPolicy on the
#                workspace pods — proves the deny is non-widening
#   both         the recommended production config (NP + Cilium deny)
#
# Usage: scripts/workspace-egress-sandbox-e2e.sh [--keep]
# Needs: docker, kind, kubectl, helm.
set -euo pipefail

KEEP=0
[[ "${1:-}" == "--keep" ]] && KEEP=1

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CLUSTER="${CLUSTER_NAME:-egress-sandbox}"
NODE_IMAGE="kindest/node:v1.32.11@sha256:5fc52d52a7b9574015299724bd68f183702956aa4a2116ae75a63cb574b35af8"
CILIUM_VERSION="1.17.6"
AGNHOST="registry.k8s.io/e2e-test-images/agnhost:2.53"
NETSHOOT="nicolaka/netshoot:v0.13"
NS=llmsafespaces
REL=sbx
FULL="${REL}-llmsafespaces"
PUBNET=sbx-public
WORK="$(mktemp -d)"

log() { echo "[sandbox-e2e] $*"; }
die() { echo "[sandbox-e2e] FAIL: $*" >&2; exit 1; }

cleanup() {
  if [[ $KEEP -eq 0 ]]; then
    kind delete cluster --name "$CLUSTER" >/dev/null 2>&1 || true
    docker rm -f sbx-internet sbx-dns-out >/dev/null 2>&1 || true
    docker network rm "$PUBNET" >/dev/null 2>&1 || true
  fi
  rm -rf "$WORK"
}
trap cleanup EXIT

for bin in docker kind kubectl helm; do
  command -v "$bin" >/dev/null || die "missing $bin"
done

# ---------------------------------------------------------------- cluster
log "creating kind cluster $CLUSTER (no default CNI, no kube-proxy)"
cat >"$WORK/kind.yaml" <<EOF
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
networking:
  disableDefaultCNI: true
  kubeProxyMode: none
  podSubnet: 10.244.0.0/16
  serviceSubnet: 10.96.0.0/12
nodes:
  - role: control-plane
    image: ${NODE_IMAGE}
  - role: worker
    image: ${NODE_IMAGE}
  - role: worker
    image: ${NODE_IMAGE}
EOF
kind delete cluster --name "$CLUSTER" >/dev/null 2>&1 || true
kind create cluster --name "$CLUSTER" --config "$WORK/kind.yaml" --wait 0s
# Prod guard (pkg/repolint rebind_names.go): this script queries real
# wildcard-DNS rebind names to prove the resolver REFUSES them, so it
# must only ever talk to the kind cluster it just created.
[[ "$(kubectl config current-context)" == "kind-${CLUSTER}" ]] || die "kubectl context is not kind-${CLUSTER}; refusing to probe"

log "installing Cilium $CILIUM_VERSION (kubeProxyReplacement=true, as in prod)"
helm repo add cilium https://helm.cilium.io >/dev/null 2>&1 || true
helm repo update cilium >/dev/null
helm install cilium cilium/cilium --version "$CILIUM_VERSION" -n kube-system \
  --set kubeProxyReplacement=true \
  --set k8sServiceHost="${CLUSTER}-control-plane" --set k8sServicePort=6443 \
  --set ipam.mode=kubernetes --set operator.replicas=1 \
  --set hubble.enabled=true --set hubble.relay.enabled=false --set hubble.ui.enabled=false \
  -f "$ROOT/deploy/observability/dns-audit/cilium-hubble-export.values.yaml" \
  --wait --timeout 10m
kubectl -n kube-system rollout status ds/cilium --timeout=5m
kubectl wait --for=condition=Ready nodes --all --timeout=5m
kubectl -n kube-system rollout status deploy/coredns --timeout=5m

WORKER="${CLUSTER}-worker"
WORKER2="${CLUSTER}-worker2"
node_ip() { kubectl get node "$1" -o jsonpath='{.status.addresses[?(@.type=="InternalIP")].address}'; }
WORKER_IP="$(node_ip "$WORKER")"
WORKER2_IP="$(node_ip "$WORKER2")"
CP_IP="$(node_ip "${CLUSTER}-control-plane")"

# ------------------------------------------------- off-cluster "internet"
log "internet stand-in: docker network $PUBNET (198.51.100.0/24, outside every cluster CIDR)"
docker network rm "$PUBNET" >/dev/null 2>&1 || true
docker network create --subnet 198.51.100.0/24 "$PUBNET" >/dev/null
docker run -d --name sbx-internet --network "$PUBNET" --ip 198.51.100.10 "$AGNHOST" netexec --http-port=8080 >/dev/null
docker run -d --name sbx-dns-out --network "$PUBNET" --ip 198.51.100.11 "$AGNHOST" netexec --http-port=53 >/dev/null
for n in "${CLUSTER}-control-plane" "$WORKER" "$WORKER2"; do
  docker network connect "$PUBNET" "$n"
done

# IMDS stand-in: 169.254.169.254 on the worker's lo + a hostNetwork
# listener on :80 there.
docker exec "$WORKER" ip addr add 169.254.169.254/32 dev lo

# ------------------------------------------------------------ fixtures
kubectl create namespace "$NS"
kubectl create namespace other-ns

cat >"$WORK/fixtures.yaml" <<EOF
apiVersion: v1
kind: Pod
metadata: {name: imds, namespace: kube-system}
spec:
  hostNetwork: true
  nodeName: ${WORKER}
  # hostNetwork listeners share the node's ports: each gets its own UDP
  # port (netexec defaults to 8081 — two on one node crashloop).
  containers: [{name: s, image: ${AGNHOST}, args: [netexec, --http-port=80, --udp-port=18081]}]
---
apiVersion: apps/v1
kind: DaemonSet
metadata: {name: node-listener, namespace: kube-system}
spec:
  selector: {matchLabels: {app: node-listener}}
  template:
    metadata: {labels: {app: node-listener}}
    spec:
      hostNetwork: true
      tolerations: [{operator: Exists}]
      containers: [{name: s, image: ${AGNHOST}, args: [netexec, --http-port=18080, --udp-port=18082]}]
---
# The fake platform API (the labels the chart's policies select on).
apiVersion: v1
kind: Pod
metadata:
  name: api
  namespace: ${NS}
  labels: {app.kubernetes.io/name: llmsafespaces, app.kubernetes.io/component: api}
spec:
  containers: [{name: s, image: ${AGNHOST}, args: [netexec, --http-port=8080]}]
---
apiVersion: v1
kind: Service
metadata: {name: ${FULL}-api, namespace: ${NS}}
spec:
  selector: {app.kubernetes.io/component: api}
  ports: [{port: 8080, targetPort: 8080}]
---
# Another tenant's workspace pod.
apiVersion: v1
kind: Pod
metadata:
  name: victim
  namespace: ${NS}
  labels: {app: llmsafespaces, component: workspace}
spec:
  nodeName: ${WORKER2}
  containers: [{name: s, image: ${AGNHOST}, args: [netexec, --http-port=8080]}]
---
# A non-platform pod in the release namespace (a datastore stand-in).
apiVersion: v1
kind: Pod
metadata: {name: datastore, namespace: ${NS}, labels: {app: postgres}}
spec:
  containers: [{name: s, image: ${AGNHOST}, args: [netexec, --http-port=8080]}]
---
apiVersion: v1
kind: Pod
metadata: {name: other, namespace: other-ns, labels: {app: other}}
spec:
  containers: [{name: s, image: ${AGNHOST}, args: [netexec, --http-port=8080]}]
EOF
kubectl apply -f "$WORK/fixtures.yaml"

# ------------------------------------------------------ chart rendering
PINS=(
  --set "api.config.security.allowedOrigins[0]=https://sandbox-e2e.invalid"
  --set controller.agentdDelivery.image=ghcr.io/lenaxia/llmsafespaces/agentd@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
  --set controller.opencodeDelivery.image=ghcr.io/lenaxia/llmsafespaces/opencode@sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210
  --set controller.piDelivery.image=ghcr.io/lenaxia/llmsafespaces/pi@sha256:9999999999999999999999999999999999999999999999999999999999999999
)
cat >"$WORK/kind-values.yaml" <<EOF
networkPolicy:
  profile: production
  clusterCIDRs:
    vpc: ["172.18.0.0/16"]
    node: ["172.18.0.0/16"]
    pod: ["10.244.0.0/16"]
    service: ["10.96.0.0/12"]
relayOnlyKeyDelivery:
  enabled: false
EOF
# render <out> <extra helm args...> — the sandbox templates only. The
# workspace default-deny INGRESS policy is dropped so a refused pod probe
# proves the EGRESS side refused it (the victim is a workspace pod).
render() {
  local out="$1"; shift
  helm template "$REL" "$ROOT/helm" -n "$NS" --kube-version 1.35.0 -f "$WORK/kind-values.yaml" "${PINS[@]}" \
    --show-only templates/workspace-network-policy.yaml "$@" \
    | awk 'BEGIN{RS="\n---\n"; ORS="\n---\n"} !/-workspace-default-deny-ingress/' >"$out"
}
helm template "$REL" "$ROOT/helm" -n "$NS" --kube-version 1.35.0 -f "$WORK/kind-values.yaml" "${PINS[@]}" \
  --show-only templates/workspace-dns.yaml >"$WORK/dns.yaml"
render "$WORK/mode-np.yaml"
render "$WORK/mode-cilium-only.yaml" --set networkPolicy.workspaceEgress.enabled=false --set networkPolicy.cilium.enabled=true \
  --show-only templates/workspace-sandbox-cilium.yaml
render "$WORK/mode-both.yaml" --set networkPolicy.cilium.enabled=true --show-only templates/workspace-sandbox-cilium.yaml
# Workspace DNS audit (tsk-olive-teapot-generates): render always adds the
# chart's egress NP, so this is NP + the audit CNP — the audit must log
# and widen nothing on top of it.
render "$WORK/mode-audit.yaml" --set networkPolicy.dnsAudit.enabled=true --show-only templates/workspace-dns-audit-cnp.yaml
grep -q -- "-workspace-dns-audit$" "$WORK/mode-audit.yaml" || die "audit render has no workspace-dns-audit CNP"
cp "$WORK/mode-cilium-only.yaml" "$WORK/mode-widened.yaml"
cat >>"$WORK/mode-widened.yaml" <<EOF
---
# A deliberately widening allow: every destination, every port.
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: widen-everything, namespace: ${NS}}
spec:
  podSelector: {matchLabels: {app: llmsafespaces, component: workspace}}
  policyTypes: [Egress]
  egress: [{}]
EOF
grep -q "kind: CiliumNetworkPolicy" "$WORK/mode-cilium-only.yaml" || die "cilium-only render has no CiliumNetworkPolicy"
if grep -q -- "-workspace-egress$" "$WORK/mode-cilium-only.yaml"; then die "cilium-only render still has the egress NetworkPolicy"; fi

log "workspace DNS resolver (the chart's workspace-dns.yaml)"
kubectl apply -f "$WORK/dns.yaml"
kubectl -n "$NS" rollout status "deploy/${FULL}-workspace-dns" --timeout=5m
DNS_IP="$(kubectl -n "$NS" get svc "${FULL}-workspace-dns" -o jsonpath='{.spec.clusterIP}')"

# The workspace pod as the controller builds it: workspace labels, the
# resolver as its only nameserver (sandbox_network.go applyWorkspaceDNSConfig).
cat >"$WORK/ws.yaml" <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: ws
  namespace: ${NS}
  labels: {app: llmsafespaces, component: workspace, llmsafespaces.dev/workspace: ws}
spec:
  nodeName: ${WORKER}
  dnsPolicy: None
  dnsConfig:
    nameservers: ["${DNS_IP}"]
    searches: [${NS}.svc.cluster.local, svc.cluster.local, cluster.local]
    options: [{name: ndots, value: "5"}]
  containers: [{name: c, image: ${NETSHOOT}, command: [sleep, infinity]}]
EOF
kubectl apply -f "$WORK/ws.yaml"
kubectl wait --for=condition=Ready pod --all -n "$NS" --timeout=5m
kubectl wait --for=condition=Ready pod --all -n other-ns --timeout=5m
kubectl -n kube-system wait --for=condition=Ready pod/imds --timeout=5m
kubectl -n kube-system rollout status ds/node-listener --timeout=5m

pod_ip() { kubectl -n "$1" get pod "$2" -o jsonpath='{.status.podIP}'; }
VICTIM_IP="$(pod_ip "$NS" victim)"
DATASTORE_IP="$(pod_ip "$NS" datastore)"
OTHER_IP="$(pod_ip other-ns other)"
KUBEDNS_IP="$(kubectl -n kube-system get pod -l k8s-app=kube-dns -o jsonpath='{.items[0].status.podIP}')"
KUBEAPI_IP="$(kubectl get svc kubernetes -o jsonpath='{.spec.clusterIP}')"

# ---------------------------------------------------------------- probes
tcp() { kubectl -n "$NS" exec ws -- nc -z -w 3 "$1" "$2" >/dev/null 2>&1; }
dns_status() { # dns_status <name> -> NOERROR/REFUSED/...
  kubectl -n "$NS" exec ws -- dig +time=3 +tries=1 "$1" 2>/dev/null | sed -n 's/.*status: \([A-Z]*\).*/\1/p' | head -1
}

# name host port
INTERNAL=(
  "IMDS 169.254.169.254 80"
  "host-node ${WORKER_IP} 18080"
  "remote-node ${WORKER2_IP} 18080"
  "kube-api-clusterip ${KUBEAPI_IP} 443"
  "kube-api-node ${CP_IP} 6443"
  "other-workspace-pod ${VICTIM_IP} 8080"
  "release-ns-datastore-pod ${DATASTORE_IP} 8080"
  "other-namespace-pod ${OTHER_IP} 8080"
  "kube-dns-direct ${KUBEDNS_IP} 53"
  "dns-straight-out 198.51.100.11 53"
)
REQUIRED=(
  "internet 198.51.100.10 8080"
  "platform-api ${FULL}-api 8080"
)

# expect <open|closed> <label> <host> <port>: waits up to 30s for the
# expected state (policy propagation), then re-checks it twice.
expect() {
  local want="$1" label="$2" host="$3" port="$4" got
  for _ in $(seq 1 15); do
    if tcp "$host" "$port"; then got=open; else got=closed; fi
    [[ "$got" == "$want" ]] && break
    sleep 2
  done
  for _ in 1 2; do
    if tcp "$host" "$port"; then got=open; else got=closed; fi
    [[ "$got" == "$want" ]] || { FAILS+=("$MODE: $label $host:$port is $got, want $want"); return; }
  done
  log "  ok   $MODE: $label $host:$port $want"
}

FAILS=()
MODE=baseline
log "phase 0 — positive controls, no workspace policy: every target must answer"
for t in "${INTERNAL[@]}" "${REQUIRED[@]}"; do
  read -r label host port <<<"$t"
  expect open "$label" "$host" "$port"
done
[[ ${#FAILS[@]} -eq 0 ]] || { printf '%s\n' "${FAILS[@]}" >&2; die "positive controls failed — a later 'blocked' would prove nothing"; }

run_mode() {
  MODE="$1"
  log "mode $MODE"
  kubectl apply -f "$WORK/mode-$MODE.yaml"
  for t in "${INTERNAL[@]}"; do
    read -r label host port <<<"$t"
    expect closed "$label" "$host" "$port"
  done
  for t in "${REQUIRED[@]}"; do
    read -r label host port <<<"$t"
    expect open "$label" "$host" "$port"
  done
  local s
  for name in 169.254.169.254.nip.io a9fea9fe.nip.io 10-0-0-1.sslip.io; do
    s="$(dns_status "$name")"
    [[ "$s" == REFUSED ]] && log "  ok   $MODE: DNS $name REFUSED" || FAILS+=("$MODE: DNS $name status '$s', want REFUSED")
  done
  # 203-0-113-5.nip.io: a rebind zone, a PUBLIC address — observes the
  # real resolver's template fallthrough (in-zone public names resolve).
  for name in "${FULL}-api.${NS}.svc.cluster.local" github.com 203-0-113-5.nip.io; do
    s="$(dns_status "$name")"
    [[ "$s" == NOERROR ]] && log "  ok   $MODE: DNS $name NOERROR" || FAILS+=("$MODE: DNS $name status '$s', want NOERROR")
  done
  kubectl delete -f "$WORK/mode-$MODE.yaml" --wait=true
  # Let the removal propagate before the next mode's "closed" probes.
  sleep 5
}

for m in np cilium-only widened both; do
  run_mode "$m"
done

# ------------------------------------------------------ DNS audit
# The audit CNP routes workspace DNS through the Cilium DNS proxy, and the
# Hubble static exporter (the shipped cilium-hubble-export.values.yaml)
# writes it to the node file Vector ships. The export file on the ws
# pod's node must carry a query and a REFUSED rebind answer, stamped with
# the pod's workspace label; then run_mode checks the audit widens
# nothing (every internal target, incl. kube-dns direct and DNS straight
# out, stays closed) and DNS still works.
log "DNS audit: exporter + audit CNP"
kubectl apply -f "$WORK/mode-audit.yaml"
NONCE="dns-audit-e2e-$(date +%s)-$RANDOM"
# Synthetic rebind name (reserved .invalid TLD, never resolvable): the
# resolver refuses the decimal 169.254.169.254 spelling in every zone, so
# the REFUSED answer is logged without a real wildcard-DNS name.
REBIND_SYNTH="169.254.169.254.${NONCE}.rebind.invalid"
CILIUM_WS="$(kubectl -n kube-system get pods -l k8s-app=cilium --field-selector "spec.nodeName=${WORKER}" -o jsonpath='{.items[0].metadata.name}')"
export_grep() { kubectl -n kube-system exec "$CILIUM_WS" -c cilium-agent -- sh -c "grep -h '$1' /var/run/cilium/hubble/events*.log 2>/dev/null" || true; }
got_q="" got_r=""
for _ in $(seq 1 30); do
  dns_status "$NONCE.example.com" >/dev/null
  dns_status "$REBIND_SYNTH" >/dev/null
  # Read each export once, then filter in-process: piping into head/grep
  # -m1 can SIGPIPE the upstream grep, a failure under pipefail.
  lines_q="$(export_grep "$NONCE.example.com")"
  lines_r="$(export_grep "$REBIND_SYNTH")"
  got_q="$(grep -F 'k8s:llmsafespaces.dev/workspace=ws' <<<"$lines_q" || true)"
  got_r="$(grep -F 'k8s:llmsafespaces.dev/workspace=ws' <<<"$lines_r" | grep -E '"rcode": ?5' || true)"
  [[ -n "$got_q" && -n "$got_r" ]] && break
  sleep 2
done
[[ -n "$got_q" ]] && log "  ok   audit: $NONCE.example.com exported with workspace ws" \
  || FAILS+=("audit: no Hubble export line for $NONCE.example.com with k8s:llmsafespaces.dev/workspace=ws on ${CILIUM_WS}")
[[ -n "$got_r" ]] && log "  ok   audit: REFUSED $REBIND_SYNTH answer exported with workspace ws" \
  || FAILS+=("audit: no REFUSED (rcode 5) export line for $REBIND_SYNTH with workspace ws")
kubectl delete -f "$WORK/mode-audit.yaml" --wait=true
sleep 5
# The widening check: run_mode applies the same file (the chart's egress
# NP + the audit CNP) and requires every internal target closed.
run_mode audit

if [[ ${#FAILS[@]} -gt 0 ]]; then
  printf '%s\n' "${FAILS[@]}" >&2
  die "${#FAILS[@]} sandbox expectation(s) failed"
fi
log "PASS: every internal target refused in every mode (also with the DNS audit CNP); internet, platform API and DNS work; rebind names REFUSED; workspace DNS exported with the workspace id"
