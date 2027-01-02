#!/usr/bin/env bash
# Copyright (C) 2027 Michael Kao
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# e2e-verify.sh — end-to-end check of the workspace DNS audit on a live
# cluster (docs/operator/dns-audit.md#verify): a DNS query made inside a
# workspace pod must reach (1) the node's Hubble export file and (2) the
# CloudWatch audit group, stamped with that pod's workspace id.
#
# Run by a platform admin after the ops-side change is applied, and after
# any Cilium or Vector upgrade. Needs kubectl (cluster-admin context) and
# AWS credentials that can read the audit group.
#
# Usage:
#   hack/dns-audit/e2e-verify.sh [--namespace llmsafespaces] [--pod <workspace-pod>]
#       [--timeout 180] [--skip-cloudwatch]
#
# The probe name is a random label under example.com (RFC 2606, resolves
# to NXDOMAIN); it carries no user data.
set -euo pipefail

NS="llmsafespaces" POD="" TIMEOUT=180 SKIP_CW=0
REGION="${AWS_REGION:-us-west-2}"
GROUP="${DNS_AUDIT_LOG_GROUP:-/llmsafespaces/prod/workspace-dns}"
EXPORT_GLOB="/var/run/cilium/hubble/events*.log"
POLL_SECS="${DNS_AUDIT_POLL_SECS:-5}"

die() { echo "e2e-verify: FAIL: $*" >&2; exit 1; }
ok() { echo "e2e-verify: ok: $*"; }

while [ $# -gt 0 ]; do
  case "$1" in
    --namespace) NS="${2:-}"; shift 2 ;;
    --pod) POD="${2:-}"; shift 2 ;;
    --timeout) TIMEOUT="${2:-}"; shift 2 ;;
    --skip-cloudwatch) SKIP_CW=1; shift ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done
for bin in kubectl jq; do command -v "$bin" >/dev/null || die "$bin not on PATH"; done
[ "$SKIP_CW" -eq 1 ] || command -v aws >/dev/null || die "aws not on PATH (or pass --skip-cloudwatch)"

if [ -z "$POD" ]; then
  POD="$(kubectl -n "$NS" get pods -l app=llmsafespaces,component=workspace \
    --field-selector=status.phase=Running -o jsonpath='{.items[0].metadata.name}')"
  [ -n "$POD" ] || die "no Running workspace pod in $NS"
fi
POD_JSON="$(kubectl -n "$NS" get pod "$POD" -o json)"
WS="$(printf '%s' "$POD_JSON" | jq -r '.metadata.labels["llmsafespaces.dev/workspace"] // empty')"
NODE="$(printf '%s' "$POD_JSON" | jq -r '.spec.nodeName // empty')"
[ -n "$WS" ] || die "pod $POD has no llmsafespaces.dev/workspace label"
[ -n "$NODE" ] || die "pod $POD is not scheduled"
ok "probe pod $POD (workspace $WS) on node $NODE"

NONCE="dns-audit-e2e-$(date +%s)-$RANDOM"
NAME="$NONCE.example.com"
START_MS="$(( $(date +%s) * 1000 - 60000 ))"

# The answer is NXDOMAIN; only the lookup matters.
kubectl -n "$NS" exec "$POD" -c workspace -- sh -c \
  "getent hosts $NAME >/dev/null 2>&1 || python3 -c 'import socket,sys; socket.getaddrinfo(sys.argv[1], 80)' $NAME >/dev/null 2>&1 || true"
ok "queried $NAME from $POD"

deadline=$(( $(date +%s) + TIMEOUT ))

# Stage 1: the Hubble exporter on the pod's node wrote the flow.
CILIUM="$(kubectl -n kube-system get pods -l k8s-app=cilium --field-selector "spec.nodeName=$NODE" \
  -o jsonpath='{.items[0].metadata.name}')"
[ -n "$CILIUM" ] || die "no cilium agent pod on $NODE"
found=""
while [ "$(date +%s)" -lt "$deadline" ]; do
  found="$(kubectl -n kube-system exec "$CILIUM" -c cilium-agent -- \
    sh -c "grep -h '$NONCE' $EXPORT_GLOB 2>/dev/null | head -n 1" || true)"
  [ -n "$found" ] && break
  sleep "$POLL_SECS"
done
[ -n "$found" ] || die "no Hubble export line for $NAME in $CILIUM:$EXPORT_GLOB (is the chart's networkPolicy.dnsAudit CNP applied and hubble.export.static enabled?)"
grep -q "k8s:llmsafespaces.dev/workspace=$WS" <<<"$found" \
  || die "the export line for $NAME does not carry workspace $WS: $found"
ok "hubble export has $NAME with workspace $WS"

[ "$SKIP_CW" -eq 0 ] || { ok "cloudwatch stage skipped"; exit 0; }

# Stage 2: the record reached the 30-day CloudWatch group.
rec=""
while [ "$(date +%s)" -lt "$deadline" ]; do
  rec="$(aws logs filter-log-events --region "$REGION" --log-group-name "$GROUP" \
    --start-time "$START_MS" --filter-pattern "{ \$.qname = \"$NAME.\" }" \
    --output json | jq -c '[.events[].message | fromjson] | first // empty')"
  [ -n "$rec" ] && break
  sleep "$POLL_SECS"
done
[ -n "$rec" ] || die "no CloudWatch record for $NAME in $GROUP after ${TIMEOUT}s (Vector shipping / IRSA?)"
GOT_WS="$(printf '%s' "$rec" | jq -r '.workspace_id')"
GOT_POD="$(printf '%s' "$rec" | jq -r '.pod')"
[ "$GOT_WS" = "$WS" ] || die "CloudWatch record has workspace_id=$GOT_WS, want $WS: $rec"
[ "$GOT_POD" = "$POD" ] || die "CloudWatch record has pod=$GOT_POD, want $POD: $rec"
ok "cloudwatch $GROUP has $NAME with workspace_id $WS and pod $POD"
