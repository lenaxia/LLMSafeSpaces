#!/usr/bin/env bash
# Copyright (C) 2027 Michael Kao
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# workspace.sh — the gVisor spike's workspace leg. Runs against a kind
# cluster with the chart installed with gvisor.enabled=true (the
# chart's RuntimeClass + --default-runtime-class=gvisor),
# agentdSidecar.enabled=true and the inference relay on (the production
# overlay's topology), runsc on every node. Creates three REAL
# controller-built workspaces:
#
#   gv-oc  opencode harness, the chart default (gvisor)
#   rc-oc  opencode harness, the admin-gated opt-out (spec.runtimeClass "")
#   gv-pi  pi harness, the chart default (gvisor)
#
# and records boot time, node-side memory, the pi control RPC, and the
# in-pod probe battery (probe.sh) for gv-oc vs rc-oc. Prints R lines.
#
# Env: NS (default llmsafespaces), CLUSTER_NAME (kind cluster), ROUNDS.
set -Eeuo pipefail

NS="${NS:-llmsafespaces}"
CLUSTER_NAME="${CLUSTER_NAME:?CLUSTER_NAME required}"
HERE="$(cd "$(dirname "$0")" && pwd)"
K="kubectl -n $NS"

GV_OC=9a0e5c1e-0001-4a00-8000-00000000a001
RC_OC=9a0e5c1e-0002-4a00-8000-00000000a002
GV_PI=9a0e5c1e-0003-4a00-8000-00000000a003

r() { printf 'R %s %s\n' "$1" "$2"; }
label() { case "$1" in "$GV_OC") echo gv-oc ;; "$RC_OC") echo rc-oc ;; "$GV_PI") echo gv-pi ;; esac; }
podof() { $K get pods -l "llmsafespaces.dev/workspace=$1" -o jsonpath='{.items[0].metadata.name}' 2>/dev/null; }

seed_db() { # id
    local pg pw
    pg=$($K get pod -l app=postgres -o jsonpath='{.items[0].metadata.name}')
    pw=$($K get secret llmsafespaces-credentials -o jsonpath='{.data.postgres-password}' | base64 -d)
    $K exec "$pg" -- env PGPASSWORD="$pw" psql -U llmsafespaces -d llmsafespaces -v ON_ERROR_STOP=1 -c "
      INSERT INTO users (id, username, email, password_hash, role)
      VALUES ('gvisor-spike', 'gvisor-spike', 'gvisor-spike@example.test', 'unused', 'user')
      ON CONFLICT (id) DO NOTHING;
      INSERT INTO workspaces (id, name, user_id, namespace, runtime, storage_size)
      VALUES ('$1', 'gvisor-spike-$(label "$1")', 'gvisor-spike', '$NS', 'base', '2Gi')
      ON CONFLICT (id) DO NOTHING;" >/dev/null
}

create_ws() { # id harness optout(0|1)
    local ann="" rc=""
    if [ "$3" = 1 ]; then
        ann=$'  annotations:\n    llmsafespaces.dev/allow-runtime-class-override: "true"'
        rc='  runtimeClass: ""'
    fi
    seed_db "$1" || { echo "db seed failed"; return 1; }
    cat <<EOF | kubectl apply -f -
apiVersion: llmsafespaces.dev/v1
kind: Workspace
metadata:
  name: $1
  namespace: $NS
$ann
spec:
  owner:
    userID: gvisor-spike
  runtime: base
  harness: $2
  architecture: amd64
$rc
  storage:
    size: 2Gi
EOF
}

# launch_ws <id> <harness> <optout>: create + wait, record-and-continue.
# A refused apply (e.g. the webhook denying the admin opt-out) or a failed
# DB seed is a FINDING for that workspace, never an abort of the leg.
launch_ws() {
    local out
    if ! out=$(create_ws "$@" 2>&1); then
        r "$(label "$1").apply" "fail:$(printf '%s' "$out" | tail -c 200 | tr ' \n' '_|')"
        return 0
    fi
    wait_ready "$1" || true
}

# wait_ready <id>: seconds from now until every container of the pod is
# Ready (the agentd sidecar's startup probe gates the main container,
# and the main container's readiness is the harness answering).
wait_ready() {
    local id=$1 s e pod
    s=$(date +%s.%N)
    if ! timeout 600 bash -c "until [ \"\$(kubectl -n $NS get pods -l llmsafespaces.dev/workspace=$id -o jsonpath='{.items[0].status.conditions[?(@.type==\"Ready\")].status}' 2>/dev/null)\" = True ]; do sleep 2; done"; then
        r "$(label "$id").boot_s" "fail:not-ready-600s"
        pod=$(podof "$id")
        $K get pods -l "llmsafespaces.dev/workspace=$id" -o wide || true
        [ -n "$pod" ] && { $K describe pod "$pod" | tail -40 || true; $K logs "$pod" -c agentd --tail=40 || true; $K logs "$pod" -c workspace --tail=40 || true; }
        return 1
    fi
    e=$(date +%s.%N)
    r "$(label "$id").boot_s" "$(awk -v a="$s" -v b="$e" 'BEGIN{printf "%.1f", b-a}')"
}

facts() { # id
    local id=$1 l pod node uid cg
    l=$(label "$id"); pod=$(podof "$id")
    r "$l.runtimeClassName" "$($K get pod "$pod" -o jsonpath='{.spec.runtimeClassName}')"
    r "$l.restarts" "$($K get pod "$pod" -o jsonpath='{range .status.containerStatuses[*]}{.name}={.restartCount},{end}{range .status.initContainerStatuses[*]}{.name}={.restartCount},{end}')"
    r "$l.guest_kernel" "$($K exec "$pod" -c workspace -- uname -r 2>&1 | tr ' ' _)"
    r "$l.guest_dmesg_gvisor" "$($K exec "$pod" -c workspace -- sh -c 'dmesg 2>/dev/null | head -1' 2>&1 | tr ' ' _ | head -c 80)"
    # Node-side memory: the pod cgroup as the kubelet accounts it (what
    # eviction and the scheduler's view of usage see).
    node=$($K get pod "$pod" -o jsonpath='{.spec.nodeName}')
    uid=$($K get pod "$pod" -o jsonpath='{.metadata.uid}')
    cg=$(docker exec "$node" sh -c "find /sys/fs/cgroup -maxdepth 6 -type d -name '*pod${uid//-/_}*.slice' | head -1")
    if [ -n "$cg" ]; then
        r "$l.pod_cgroup_memory_current_mib" "$(docker exec "$node" sh -c "echo \$((\$(cat $cg/memory.current) / 1048576))")"
        r "$l.pod_cgroup_anon_mib" "$(docker exec "$node" sh -c "awk '/^anon /{print int(\$2/1048576)}' $cg/memory.stat")"
        r "$l.pod_cgroup_file_mib" "$(docker exec "$node" sh -c "awk '/^file /{print int(\$2/1048576)}' $cg/memory.stat")"
        r "$l.pod_cgroup_procs" "$(docker exec "$node" sh -c "find $cg -name cgroup.procs -exec cat {} + | wc -l")"
    else
        r "$l.pod_cgroup" "not-found"
    fi
}

runsc_rss() {
    local node
    for node in $(kind get nodes --name "$CLUSTER_NAME"); do
        r "node.$node.runsc_procs_rss_mib" "$(docker exec "$node" sh -c "ps -eo rss,args | awk '/runsc/ && !/awk/ {s+=\$1; n++} END{printf \"%d_in_%d_procs\", s/1024, n}'")"
        r "node.$node.runsc_version" "$(docker exec "$node" runsc --version 2>/dev/null | head -1 | tr ' ' _)"
    done
}

# api_reach <id>: the path production lost (resync-secrets pull-back to
# llmsafespaces-api's ClusterIP) — from the workspace container.
api_reach() {
    local id=$1 pod l ok=0
    pod=$(podof "$id"); l=$(label "$id")
    for _ in $(seq 1 10); do
        if $K exec "$pod" -c workspace -- sh -c 'curl -sS -m 3 -o /dev/null -w "%{http_code}" "$LLMSAFESPACE_API_URL/health" | grep -q "^[1-4]"' 2>/dev/null; then ok=$((ok + 1)); fi
    done
    r "$l.api_clusterip_from_workspace" "${ok}/10"
}

pi_rpc() {
    local pod pw out
    pod=$(podof "$GV_PI")
    pw=$($K get secret "workspace-pw-$GV_PI" -o jsonpath='{.data.password}' | base64 -d)
    out=$($K exec "$pod" -c workspace -- curl -s -m 60 -u "opencode:$pw" -X POST http://localhost:4096/v1/pi/control/rpc \
        -H "Content-Type: application/json" -d '{"type":"get_available_models"}' 2>&1 || true)
    if echo "$out" | grep -q '"success":true'; then
        r gv-pi.control_rpc "ok_models=$(echo "$out" | jq '.data.models | length' 2>/dev/null || echo '?')"
    else
        r gv-pi.control_rpc "fail:$(echo "$out" | head -c 200 | tr ' \n' '_|')"
    fi
}

oc_session() { # id — the opencode harness answers an authenticated API call through agentd
    local id=$1 pod pw code
    pod=$(podof "$id")
    pw=$($K get secret "workspace-pw-$id" -o jsonpath='{.data.password}' | base64 -d)
    code=$($K exec "$pod" -c workspace -- curl -s -m 30 -o /dev/null -w '%{http_code}' -u "opencode:$pw" http://localhost:4096/session 2>&1 || true)
    r "$(label "$id").opencode_session_list_http" "$code"
}

battery() { # id round
    local pod
    pod=$(podof "$1")
    $K exec -i "$pod" -c workspace -- sh -c 'mkdir -p /tmp/spike && cat > /tmp/spike/probe.py' < "$HERE/probe.py"
    $K exec -i "$pod" -c workspace -- sh -c 'cat > /tmp/spike/probe.sh' < "$HERE/probe.sh"
    $K exec "$pod" -c workspace -- env SPIKE_DIR=/tmp/spike bash /tmp/spike/probe.sh "$2" 2>&1 \
        | sed -n "s/^R /R $(label "$1")./p"
}

main() {
    launch_ws "$GV_OC" opencode 0
    launch_ws "$RC_OC" opencode 1
    launch_ws "$GV_PI" pi 0
    sleep 30 # settle: first harness poll, idle steady state
    for id in "$GV_OC" "$RC_OC" "$GV_PI"; do facts "$id" || true; done
    runsc_rss || true
    for id in "$GV_OC" "$RC_OC"; do api_reach "$id" || true; oc_session "$id" || true; done
    api_reach "$GV_PI" || true
    pi_rpc || true
    # The battery, runc first then gvisor, then runc again so a warm
    # runner cache does not favour the second leg.
    battery "$RC_OC" rc1 || true
    battery "$GV_OC" gv1 || true
    # Memory after the battery (build caches, node_modules, opencode).
    for id in "$GV_OC" "$RC_OC"; do facts "$id" | grep -E 'memory|anon|file|restarts' | sed 's/^R \([^.]*\)\./R \1.post_battery_/' || true; done
    # Suspend → resume under gVisor (the pod is deleted and rebuilt on
    # the same PVC): the second boot time is the warm-image number.
    kubectl -n "$NS" patch workspace "$GV_OC" --type merge -p '{"spec":{"suspend":true}}' >/dev/null 2>&1 \
        && timeout 180 bash -c "while [ -n \"\$(kubectl -n $NS get pods -l llmsafespaces.dev/workspace=$GV_OC -o name)\" ]; do sleep 2; done" \
        && kubectl -n "$NS" patch workspace "$GV_OC" --type merge -p '{"spec":{"suspend":false}}' >/dev/null \
        && { wait_ready "$GV_OC" | sed 's/boot_s/resume_boot_s/'; } || r gv-oc.resume "skipped_or_failed"
}

main "$@"
