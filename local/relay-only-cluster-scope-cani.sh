#!/usr/bin/env bash
# relay-only-cluster-scope-cani.sh — the controller's Secret RBAC matrix
# under rbac.scope=cluster + relayOnlyKeyDelivery.enabled=true
# (tsk-inky-finch-masks; design 0058 §4.3 no-read guarantee).
#
# Asserts against a LIVE cluster (kubectl auth can-i --as the controller
# ServiceAccount) that:
#   - the release IS cluster-scoped (the controller-cluster ClusterRole
#     binding exists) and the controller runs with --secret-namespaces;
#   - the controller can NOT get/list/watch Secrets cluster-wide or in any
#     namespace outside the allowed set (kube-system, default, a fresh
#     namespace), can NOT list/watch llm-relay Secrets, and can NOT get the
#     private-key Secret llm-relay-hpke-key;
#   - the allowed set still works: full Secret access in the workspace
#     namespace, blind create/update/delete + name-scoped get on
#     llm-relay-hpke-pub / llm-relay-mint-key in llm-relay;
#   - the non-Secret cluster-wide informer reads (#469) are kept;
#   - impersonated GET/LIST of a planted foreign Secret, cluster-wide
#     Secrets, llm-relay Secrets and the private key are Forbidden by the
#     apiserver itself;
#   - the controller logged no Secret "forbidden" errors (its confined
#     informer synced).
#
# Environment: CTX (kube context), NS (release + workspace namespace,
# default llmsafespaces), RELAY_NS (default llm-relay), RELEASE (helm
# release name, default llmsafespaces).

set -euo pipefail

CTX="${CTX:-kind-${CLUSTER_NAME:-llmsafespaces-ci}}"
NS="${NS:-llmsafespaces}"
RELAY_NS="${RELAY_NS:-llm-relay}"
RELEASE="${RELEASE:-llmsafespaces}"
SA="system:serviceaccount:${NS}:${RELEASE}-controller"
PROBE_NS="cani-probe-$$"

k() { kubectl --context "${CTX}" "$@"; }

failures=0
rows=0
row() { # expect(yes|no) description -- can-i args...
    local expect="$1" desc="$2"; shift 3
    local got
    got=$(k auth can-i --as "${SA}" "$@" 2>/dev/null || true)
    got="${got%%$'\n'*}"
    rows=$((rows + 1))
    if [[ "${got}" == "${expect}" ]]; then
        printf '  PASS  %-3s %-62s (%s)\n' "${got}" "${desc}" "$*"
    else
        printf '  FAIL  %-3s %-62s (%s) — expected %s\n' "${got:-?}" "${desc}" "$*" "${expect}"
        failures=$((failures + 1))
    fi
}

echo "== posture"
if k get clusterrolebinding "${RELEASE}-controller-cluster" >/dev/null 2>&1; then
    echo "  PASS  ClusterRoleBinding ${RELEASE}-controller-cluster exists (rbac.scope=cluster)"
else
    echo "  FAIL  ClusterRoleBinding ${RELEASE}-controller-cluster absent — the release is not rbac.scope=cluster"
    failures=$((failures + 1))
fi
args=$(k -n "${NS}" get deployment "${RELEASE}-controller" -o jsonpath='{.spec.template.spec.containers[0].args}')
if grep -q -- '--relay-only-key-delivery=true' <<<"${args}" && grep -q -- '--secret-namespaces=' <<<"${args}"; then
    echo "  PASS  controller args carry --relay-only-key-delivery=true and $(grep -o -- '--secret-namespaces=[^"]*' <<<"${args}")"
else
    echo "  FAIL  controller args missing --relay-only-key-delivery=true / --secret-namespaces: ${args}"
    failures=$((failures + 1))
fi
if grep -q -- '--watch-namespaces=' <<<"${args}"; then
    # Operator-bound namespaces (controller.watchNamespaces) are a supported
    # shape; they narrow the non-Secret informers by explicit choice.
    echo "  NOTE  controller args carry $(grep -o -- '--watch-namespaces=[^"]*' <<<"${args}") (operator-bound controller.watchNamespaces; the non-Secret informers are NOT cluster-wide — expected only if set deliberately)"
fi

k create namespace "${PROBE_NS}" >/dev/null
trap 'k delete namespace "${PROBE_NS}" --wait=false >/dev/null 2>&1 || true' EXIT
# A foreign Secret the controller must never be able to read.
k -n "${PROBE_NS}" create secret generic foreign-provider-key \
    --from-literal=apiKey=sk-FOREIGN-must-stay-unreadable >/dev/null

echo "== DENIED: Secrets outside the allowed set"
row no "list secrets cluster-wide"            -- list secrets --all-namespaces
row no "watch secrets cluster-wide"           -- watch secrets --all-namespaces
row no "get secrets cluster-wide"             -- get secrets --all-namespaces
for ns in kube-system default "${PROBE_NS}"; do
    for verb in get list watch; do
        row no "${verb} secrets in ${ns}"     -- "${verb}" secrets -n "${ns}"
    done
done
row no "list secrets in ${RELAY_NS}"          -- list secrets -n "${RELAY_NS}"
row no "watch secrets in ${RELAY_NS}"         -- watch secrets -n "${RELAY_NS}"
row no "get any secret in ${RELAY_NS}"        -- get secrets -n "${RELAY_NS}"
row no "get private key llm-relay-hpke-key"   -- get secret/llm-relay-hpke-key -n "${RELAY_NS}"
row no "create secrets in kube-system"        -- create secrets -n kube-system

echo "== DENIED by the apiserver (impersonated reads, not only can-i)"
forbidden() { # description -- kubectl args...
    local desc="$1"; shift 2
    local out
    out=$(k --as "${SA}" "$@" 2>&1 || true)
    rows=$((rows + 1))
    if grep -qi 'forbidden' <<<"${out}"; then
        printf '  PASS  403 %-62s (%s)\n' "${desc}" "$*"
    else
        printf '  FAIL  --- %-62s (%s) — expected Forbidden, got: %s\n' "${desc}" "$*" "${out:0:200}"
        failures=$((failures + 1))
    fi
}
forbidden "GET foreign secret ${PROBE_NS}/foreign-provider-key" -- -n "${PROBE_NS}" get secret foreign-provider-key -o name
forbidden "LIST secrets in ${PROBE_NS}"                          -- -n "${PROBE_NS}" get secrets -o name
forbidden "LIST secrets cluster-wide"                            -- get secrets --all-namespaces -o name
forbidden "LIST secrets in ${RELAY_NS}"                          -- -n "${RELAY_NS}" get secrets -o name
forbidden "GET private key ${RELAY_NS}/llm-relay-hpke-key"       -- -n "${RELAY_NS}" get secret llm-relay-hpke-key -o name

echo "== ALLOWED: the namespaced Secret grants"
for verb in get list watch create update delete; do
    row yes "${verb} secrets in workspace ns ${NS}" -- "${verb}" secrets -n "${NS}"
done
for verb in create update delete; do
    row yes "${verb} (blind) secrets in ${RELAY_NS}" -- "${verb}" secrets -n "${RELAY_NS}"
done
row yes "get secret/llm-relay-hpke-pub"       -- get secret/llm-relay-hpke-pub -n "${RELAY_NS}"
row yes "get secret/llm-relay-mint-key"       -- get secret/llm-relay-mint-key -n "${RELAY_NS}"
row yes "update secret/llm-relay-mint-key"    -- update secret/llm-relay-mint-key -n "${RELAY_NS}"

echo "== KEPT: cluster-wide informer reads for non-Secret kinds (#469)"
for res in pods persistentvolumeclaims events serviceaccounts configmaps networkpolicies.networking.k8s.io workspaces.llmsafespaces.dev; do
    row yes "list ${res} cluster-wide"        -- list "${res}" --all-namespaces
    row yes "watch ${res} cluster-wide"       -- watch "${res}" --all-namespaces
done

echo "== controller log: no Secret forbidden (the confined informer synced)"
logs=$(k -n "${NS}" logs deployment/"${RELEASE}-controller" --tail=-1 2>/dev/null || true)
if grep -q 'secret cache confined' <<<"${logs}"; then
    echo "  PASS  controller logged 'secret cache confined'"
else
    echo "  FAIL  controller never logged 'secret cache confined'"
    failures=$((failures + 1))
fi
if grep -qiE 'secrets.*forbidden' <<<"${logs}"; then
    echo "  FAIL  controller logged Secret forbidden errors:"
    grep -iE 'secrets.*forbidden' <<<"${logs}" | head -3
    failures=$((failures + 1))
else
    echo "  PASS  no Secret forbidden errors in the controller log"
fi

echo "== ${rows} rows, ${failures} failure(s)"
[[ "${failures}" -eq 0 ]]
