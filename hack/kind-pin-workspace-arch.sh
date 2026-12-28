#!/usr/bin/env bash
# Copyright (C) 2026 Michael Kao
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# hack/kind-pin-workspace-arch.sh — point the installed Workspace CRD's
# spec.architecture DEFAULT at the kind cluster's own node architecture.
#
# Why: #2538 (2026-12-27) moved the shipped default from amd64 to arm64
# for the Graviton node-group migration. The default lives only in the
# CRD's +kubebuilder:default; CreateWorkspaceRequest has no architecture
# field. Every workspace created without an explicit architecture now
# gets nodeSelector kubernetes.io/arch=arm64. On the amd64 GitHub-hosted
# runners, and on most dev laptops' kind clusters, those pods stay
# Pending forever with no node to land on. e2e-nightly's 2026-12-27 runs
# (52136024791, 52139174435) failed exactly so: test.sh Test 4 "Workspace
# did not reach Active", pods Pending, NODE <none>.
#
# The shipped CRD is right for production. A single-arch kind cluster is
# the environment that differs, so the lane adapts its own copy of the
# CRD after install, much as posture-gate.yml writes architecture: amd64
# explicitly. helm upgrade never re-applies crds/, so the patch survives
# the lanes' later helm upgrades.
#
# Usage: hack/kind-pin-workspace-arch.sh [kubectl-context]
# Idempotent. Fails loudly if the CRD has no architecture default to
# patch: a schema move must update this script, not silently skip it.
set -euo pipefail

ctx_args=()
[[ -n "${1:-}" ]] && ctx_args=(--context "$1")
crd=workspaces.llmsafespaces.dev

node_arch=$(kubectl "${ctx_args[@]}" get nodes -o jsonpath='{.items[0].status.nodeInfo.architecture}')
[[ "${node_arch}" == "amd64" || "${node_arch}" == "arm64" ]] \
    || { echo "kind-pin-workspace-arch: unsupported node architecture '${node_arch}'" >&2; exit 1; }

crd_json=$(kubectl "${ctx_args[@]}" get crd "${crd}" -o json)
idx=$(jq -r '[.spec.versions[].name] | index("v1") // empty' <<<"${crd_json}")
[[ -n "${idx}" ]] || { echo "kind-pin-workspace-arch: ${crd} has no v1 version" >&2; exit 1; }
path="/spec/versions/${idx}/schema/openAPIV3Schema/properties/spec/properties/architecture/default"
current=$(jq -r ".spec.versions[${idx}].schema.openAPIV3Schema.properties.spec.properties.architecture.default // empty" <<<"${crd_json}")
[[ -n "${current}" ]] || { echo "kind-pin-workspace-arch: ${crd} v1 spec.architecture carries no default — the schema moved; update this script" >&2; exit 1; }

if [[ "${current}" == "${node_arch}" ]]; then
    echo "kind-pin-workspace-arch: default already ${node_arch} — nothing to do"
    exit 0
fi
kubectl "${ctx_args[@]}" patch crd "${crd}" --type=json \
    -p "[{\"op\":\"replace\",\"path\":\"${path}\",\"value\":\"${node_arch}\"}]" >/dev/null
after=$(kubectl "${ctx_args[@]}" get crd "${crd}" -o json \
    | jq -r ".spec.versions[${idx}].schema.openAPIV3Schema.properties.spec.properties.architecture.default // empty")
[[ "${after}" == "${node_arch}" ]] \
    || { echo "kind-pin-workspace-arch: patch did not take (default='${after}')" >&2; exit 1; }
echo "kind-pin-workspace-arch: Workspace spec.architecture default ${current} → ${node_arch} (kind nodes are ${node_arch})"
