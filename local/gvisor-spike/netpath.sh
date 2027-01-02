#!/usr/bin/env bash
# Copyright (C) 2027 Michael Kao
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# netpath.sh — the gVisor spike's network leg. Reproduces (or refutes)
# the 2026-12-22 production finding that made ops-prod turn gVisor off
# (llmsafespaces-ops-prod 88d5716 / 7236f75): "a gVisor workspace pod
# times out on a ClusterIP a runc pod reaches in 2ms; pod-IP traffic
# works", on Cilium 1.17.6 with kubeProxyReplacement=true.
#
# Hypothesis under test: Cilium's socket-LB translates ClusterIPs in
# the connect()/sendmsg() cgroup hooks of the HOST kernel. A gVisor pod
# never makes those syscalls on the host (its netstack runs in the
# Sentry and emits raw packets on the veth), and with socket-LB on in
# pod namespaces Cilium skips the per-packet service translation at the
# veth, so ClusterIP packets leave untranslated. Cilium documents the
# fix: socketLB.hostNamespaceOnly=true ("KubeVirt, Kata Containers,
# gVisor"), which moves pod-namespace service LB back to tc.
#
# Usage:
#   netpath.sh cilium <default|hostns>   install/upgrade Cilium in that socket-LB mode
#   netpath.sh setup                     server Deployment + Service + RuntimeClasses
#   netpath.sh probe <leg>               client pods (runc + gvisor), prints R lines
#
# Env: CTX (kubectl context), CILIUM_VERSION (default 1.17.6 = prod pin),
#      CP_HOST (the API server host Cilium dials; default the kind
#      control-plane container name), ROUNDS (default 20).
set -Eeuo pipefail

CTX="${CTX:-kind-gvisor-netpath}"
CILIUM_VERSION="${CILIUM_VERSION:-1.17.6}"
CP_HOST="${CP_HOST:-gvisor-netpath-control-plane}"
ROUNDS="${ROUNDS:-20}"
NS=netpath
K="kubectl --context $CTX"
CURL_IMG="docker.io/curlimages/curl:8.11.1"
SRV_IMG="registry.k8s.io/e2e-test-images/agnhost:2.53"

r() { printf 'R %s %s\n' "$1" "$2"; }

cilium_install() { # default|hostns
    local mode=$1 hostns=false
    [ "$mode" = hostns ] && hostns=true
    helm repo add cilium https://helm.cilium.io/ >/dev/null 2>&1 || true
    helm repo update cilium >/dev/null
    # Mirrors ops-prod kube-system/cilium (KPR on, native routing) minus
    # the AWS-only ENI IPAM, which kind cannot run (kubernetes IPAM here).
    helm upgrade --install cilium cilium/cilium --kube-context "$CTX" \
        --version "$CILIUM_VERSION" -n kube-system \
        --set kubeProxyReplacement=true \
        --set k8sServiceHost="$CP_HOST" --set k8sServicePort=6443 \
        --set ipam.mode=kubernetes \
        --set routingMode=native --set autoDirectNodeRoutes=true \
        --set ipv4NativeRoutingCIDR=10.244.0.0/16 \
        --set socketLB.hostNamespaceOnly="$hostns" \
        --set operator.replicas=1 \
        --wait --timeout 10m
    $K -n kube-system rollout restart ds/cilium
    $K -n kube-system rollout status ds/cilium --timeout=5m
    $K -n kube-system rollout status deploy/coredns --timeout=5m || true
    $K -n kube-system exec ds/cilium -c cilium-agent -- cilium-dbg status --verbose 2>/dev/null \
        | grep -E 'KubeProxyReplacement:|Socket LB|Socket LB Coverage|Routing' || true
}

setup() {
    $K create namespace $NS --dry-run=client -o yaml | $K apply -f -
    cat <<EOF | $K apply -f -
apiVersion: node.k8s.io/v1
kind: RuntimeClass
metadata: {name: runc}
handler: runc
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: echo, namespace: $NS}
spec:
  replicas: 2
  selector: {matchLabels: {app: echo}}
  template:
    metadata: {labels: {app: echo}}
    spec:
      topologySpreadConstraints:
        - {maxSkew: 1, topologyKey: kubernetes.io/hostname, whenUnsatisfiable: ScheduleAnyway, labelSelector: {matchLabels: {app: echo}}}
      containers:
        - name: echo
          image: $SRV_IMG
          args: ["netexec", "--http-port=8080"]
          ports: [{containerPort: 8080}]
---
apiVersion: v1
kind: Service
metadata: {name: echo, namespace: $NS}
spec:
  selector: {app: echo}
  ports: [{port: 80, targetPort: 8080}]
EOF
    $K -n $NS rollout status deploy/echo --timeout=5m
}

client_pod() { # name runtimeclass
    cat <<EOF | $K apply -f -
apiVersion: v1
kind: Pod
metadata: {name: $1, namespace: $NS}
spec:
  runtimeClassName: $2
  terminationGracePeriodSeconds: 1
  containers:
    - name: c
      image: $CURL_IMG
      command: ["sleep", "infinity"]
EOF
}

# loop <key> <cmd...>: run ROUNDS times (3s timeout each); prints
# ok/total and the p50 wall time of the successes.
loop() {
    local key=$1; shift
    local ok=0 times=() s e
    for _ in $(seq 1 "$ROUNDS"); do
        s=$(date +%s%N)
        if timeout 4 "$@" >/dev/null 2>&1; then
            e=$(date +%s%N); ok=$((ok + 1)); times+=($(( (e - s) / 1000000 )))
        fi
    done
    local p50=na
    [ "$ok" -gt 0 ] && p50=$(printf '%s\n' "${times[@]}" | sort -n | awk '{a[NR]=$1} END{print a[int((NR+1)/2)]}')
    r "$key" "${ok}/${ROUNDS}_ok_p50=${p50}ms"
}

probe() { # leg
    local leg=$1 rt pod svc_ip pod_ip dns_ip
    svc_ip=$($K -n $NS get svc echo -o jsonpath='{.spec.clusterIP}')
    pod_ip=$($K -n $NS get pods -l app=echo -o jsonpath='{.items[0].status.podIP}')
    dns_ip=$($K -n kube-system get svc kube-dns -o jsonpath='{.spec.clusterIP}')
    api_ip=$($K -n default get svc kubernetes -o jsonpath='{.spec.clusterIP}')
    for rt in runc gvisor; do
        pod="client-$rt"
        $K -n $NS delete pod "$pod" --ignore-not-found --wait=true >/dev/null
        client_pod "$pod" "$rt"
        # A client that never goes Ready IS a finding (the runsc sandbox
        # could not start the pod): record it and keep the leg going.
        if ! $K -n $NS wait --for=condition=Ready "pod/$pod" --timeout=3m >/dev/null 2>&1; then
            r "$leg.$rt.ready" "fail:not-ready-3m"
            continue
        fi
        local X="$K -n $NS exec $pod --"
        r "$leg.$rt.kernel" "$($X uname -r)"
        loop "$leg.$rt.clusterip_tcp" $X curl -fsS -m 3 -o /dev/null "http://$svc_ip/hostname"
        loop "$leg.$rt.svc_dns_name_tcp" $X curl -fsS -m 3 -o /dev/null "http://echo.$NS.svc.cluster.local/hostname"
        loop "$leg.$rt.podip_tcp" $X curl -fsS -m 3 -o /dev/null "http://$pod_ip:8080/hostname"
        loop "$leg.$rt.kubedns_udp" $X nslookup -timeout=2 kubernetes.default.svc.cluster.local "$dns_ip"
        loop "$leg.$rt.apiserver_clusterip_tls" $X curl -sk -m 3 -o /dev/null "https://$api_ip/healthz"
        loop "$leg.$rt.external_https" $X curl -fsS -m 3 -o /dev/null https://www.google.com/generate_204
    done
}

case "${1:-}" in
    cilium) cilium_install "${2:?default|hostns}" ;;
    setup) setup ;;
    probe) probe "${2:?leg label}" ;;
    *) echo "usage: netpath.sh cilium <default|hostns> | setup | probe <leg>" >&2; exit 2 ;;
esac
