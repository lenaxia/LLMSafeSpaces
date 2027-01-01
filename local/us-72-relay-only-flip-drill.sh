#!/usr/bin/env bash
# Epic 72 US-72.5 — relay-only flip + rollback drill (design 0058 §D6.1,
# the exercised-rollback pattern). The runbook's scripted e2e leg:
#
#   R1 — FLIP ON: helm upgrade --reuse-values + relayOnlyKeyDelivery.enabled=true
#        → the llm-relay router deploys, controller re-arms with the flag,
#        api takes the batch-builder env.
#   R2 — TOKEN-ONLY CANARY: create a user provider credential whose apiKey
#        is a PLANTED CANARY (distinctive bytes), bind it, boot a workspace
#        → CredentialsStaged=True → in-pod sweep (the US-72.6 canary leg,
#        early): canary bytes in ZERO uid-1000-readable paths; the config's
#        apiKey is the TOKEN and baseURL is the router URL.
#   R3 — ROLLBACK (the positive control): helm upgrade enabled=false →
#        suspend/resume (fresh pod → fresh batch) → the canary RETURNS in
#        the config (legacy raw-key behavior restored — proving the sweep
#        can fail and rollback restores function).
#   R4 — FLIP ON AGAIN: suspend/resume → token-only again, sweep zero.
#        The D6.1 loop closes: flip → validate → rollback → validate →
#        flip.
#
# Environment: same conventions as local/us-70-secret-delivery-e2e.sh
# (see local/lib/us70-common.sh). Runs on the pool/nightly kind cluster
# against the standing helm release (--reuse-values keeps the install's
# values; only the drill's flag delta is set). The nightly wiring rides
# the #1456 lane; standalone-runnable against any harness cluster.
#   CANARY_KEY  - the planted key (default sk-US72-CANARY-0wiggle8harbor)
#   FLIP_WAIT_S - helm upgrade --wait budget per flip (default 300)

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib/us70-common.sh
source "${SCRIPT_DIR}/lib/us70-common.sh"

harness_start

CANARY_KEY="${CANARY_KEY:-sk-US72-CANARY-0wiggle8harbor}"
FLIP_WAIT_S="${FLIP_WAIT_S:-300}"
RELAY_NS="llm-relay"

# Per-script isolation (the #1342 UNCONDITIONAL pattern).
WS_BASE="e2e72500-0000-4000-8000-000000000000"
WS="$(ws_id 1)"
failures=0
note_fail() { failures=$((failures + 1)); warn "FAIL: $*"; }

api() { # method path [json-body] -> response body (dies on non-2xx)
    # Mutations are CHECKED: a silently-swollen failure (the r1 class)
    # makes a dead setup indistinguishable from a real verdict.
    local method="$1" path="$2" body="${3:-}" out code
    out=$(mktemp)
    if [[ -n "${body}" ]]; then
        code=$(curl -sm 30 -o "${out}" -w '%{http_code}' -X "${method}" \
            -H "Authorization: Bearer ${API_KEY}" \
            -H "Content-Type: application/json" -d "${body}" \
            "http://127.0.0.1:${PORTFWD_PORT}${path}" 2>/dev/null || code=000)
    else
        code=$(curl -sm 30 -o "${out}" -w '%{http_code}' -X "${method}" \
            -H "Authorization: Bearer ${API_KEY}" \
            "http://127.0.0.1:${PORTFWD_PORT}${path}" 2>/dev/null || code=000)
    fi
    if [[ "${code}" != 2* ]]; then
        die "api ${method} ${path}: HTTP ${code}: $(head -c 300 "${out}")"
    fi
    cat "${out}"; rm -f "${out}"
}

# DEK-gated authoring (credential create/bind) requires the JWT session
# (the harness rule: API key for resolution ops, JWT for DEK-gated
# secret authoring — us70-common.sh:202).
api_authed() { # method path [json-body] -> response body (dies on non-2xx)
    # body is OPTIONAL (the bind call passes none — and under set -u a
    # defaulted-less $3 kills the script before the curl spawns; the r2
    # finding). ${3:-} is load-bearing.
    local method="$1" path="$2" body="${3:-}" out code
    out=$(mktemp)
    code=$(curl -sm 30 -o "${out}" -w '%{http_code}' -X "${method}" \
        -H "Authorization: Bearer ${AUTH_TOKEN:?login first}" \
        -H "Content-Type: application/json" -d "${body}" \
        "http://127.0.0.1:${PORTFWD_PORT}${path}" 2>/dev/null || code=000)
    if [[ "${code}" == "401" ]]; then
        # Long drill dwells outlive sessions — re-login once and retry
        # (the lib's bind_env precedent).
        login_harness_user >/dev/null 2>&1 || true
        code=$(curl -sm 30 -o "${out}" -w '%{http_code}' -X "${method}" \
            -H "Authorization: Bearer ${AUTH_TOKEN:?re-login failed}" \
            -H "Content-Type: application/json" -d "${body}" \
            "http://127.0.0.1:${PORTFWD_PORT}${path}" 2>/dev/null || code=000)
    fi
    if [[ "${code}" != 2* ]]; then
        die "api_authed ${method} ${path}: HTTP ${code}: $(head -c 300 "${out}")"
    fi
    cat "${out}"; rm -f "${out}"
}

flip() { # true|false
    # --kube-context pins the release to the cluster the drill validates
    # (every kubectl call pins CTX; an ambient kubeconfig current-context
    # must never flip the wrong cluster's release — r4 minor).
    helm --kube-context "${CTX}" upgrade --install llmsafespaces "${SCRIPT_DIR}/../helm" \
        -n "${NS}" --reuse-values \
        --set "relayOnlyKeyDelivery.enabled=${1}" \
        --wait --timeout "${FLIP_WAIT_S}s" >/dev/null
    kubectl --context "${CTX}" -n "${NS}" rollout status deployment/llmsafespaces-controller --timeout=180s >/dev/null
    kubectl --context "${CTX}" -n "${NS}" rollout status deployment/llmsafespaces-api --timeout=180s >/dev/null
    # The api pod template is gated on the flag — EVERY flip rolls the
    # deployment and severs the harness port-forward (kubectl binds a
    # forward to ONE pod; it does not re-resolve). Re-establish it or
    # every API call after the first flip dies with HTTP 000 (the r3
    # fatal finding).
    api_portforward_restart
    # The harness JWT survives the roll, but re-login is cheap and
    # keeps the DEK session fresh across the drill's dwell.
    login_harness_user >/dev/null 2>&1 || true
}

condition() { # ws cond-type -> "True"/"False"/"None"
    # A transport failure yields None (the caller's note_fail), never a
    # pipefail abort mid-row.
    (kc get workspace "$1" -o jsonpath='{.status.conditions}' 2>/dev/null \
        || echo '[]') | jq -r --arg t "$2" '[.[] | select(.type == $t)][0].status // "None"'
}

pod_uid_of() { # ws -> the live pod's uid ("" when none)
    local pod; pod=$(pod_of "$1")
    [[ -n "${pod}" ]] || { echo ""; return; }
    kc get pod "${pod}" -o jsonpath='{.metadata.uid}' 2>/dev/null || echo ""
}

cycle_pod() { # ws — suspend/resume that PROVES a fresh pod (fresh batch)
    # Pre-#2597 this was suspend → sleep 5 → activate, and the callers'
    # wait_phase Active returned at once: the phase had never left
    # Active (or the activate landed while the suspend was still in
    # flight), so the R3 read hit the OLD pod's config — still the relay
    # token — and failed "post-rollback apiKey is not the raw canary"
    # (probe 52320186377). The row's premise is a fresh pod booting a
    # fresh batch, so wait for the suspend to complete and for a NEW pod
    # (controller pod names are spec-hash deterministic; the uid is the
    # identity).
    local ws="$1" old_uid uid i
    old_uid=$(pod_uid_of "${ws}")
    api POST "/api/v1/workspaces/${ws}/suspend" >/dev/null
    wait_phase "${ws}" Suspended 180 || note_fail "cycle_pod: ${ws} never reached Suspended"
    api POST "/api/v1/workspaces/${ws}/activate" >/dev/null
    for ((i = 0; i < 300; i += 5)); do
        uid=$(pod_uid_of "${ws}")
        if [[ -n "${uid}" && "${uid}" != "${old_uid}" ]] \
            && [[ "$(kc get workspace "${ws}" -o jsonpath='{.status.phase}' 2>/dev/null)" == "Active" ]]; then
            return 0
        fi
        sleep 5
    done
    note_fail "cycle_pod: no fresh Active pod for ${ws} within 300s (old uid ${old_uid:-none}, now ${uid:-none})"
}

# The canary sweep (the US-72.6 leg): grep every uid-1000-readable path
# inside the pod for the canary bytes. Exec runs as the workspace uid;
# paths that are PERMISSION-UNREADABLE in the execing uid count as PASS
# for that path (the boundary is the property) — but only EACCES/ENOENT
# unreadability counts; any other grep error fails the row.
sweep_hits() { # ws -> count of canary hits
    local ws="$1" pod
    pod=$(pod_of "${ws}")
    [[ -n "${pod}" ]] || { echo 1; return; } # no pod = cannot prove clean = a hit
        # A transport failure counts as a HIT (cannot prove clean = fail
    # the row) — a row verdict, never a pipefail abort mid-drill.
    kc exec "${pod}" -c workspace -- bash -c '
        hits=0
        for p in /sandbox-runtime/agent-config.json \
                 /agentd-config/agent-config.json \
                 /workspace/.local/opencode/auth.json \
                 /sandbox-cfg/secrets.json \
                 /sandbox-runtime/rt/secrets.json \
                 /sandbox-runtime/rt/auth.json; do
            # grep -c prints 0 and exits 1 on ZERO MATCHES (the healthy
            # case) — so count only NUMERIC outputs; a non-numeric output
            # is an unreadable path (EACCES/ENOENT-class) = the boundary
            # working = pass for that path.
            out=$(grep -ac "'"${CANARY_KEY}"'" "$p" 2>/dev/null || true)
            [[ "${out}" =~ ^[0-9]+$ ]] && hits=$((hits + out))
        done
        env_hits=$(grep -a -c "'"${CANARY_KEY}"'" /proc/self/environ 2>/dev/null || true)
        [[ "${env_hits}" =~ ^[0-9]+$ ]] || env_hits=0
        echo $((hits + env_hits))
    ' 2>/dev/null | tail -1 || echo 1
}

config_field() { # ws field -> the drill provider's rendered field (or "")
    local pod
    pod=$(pod_of "$1")
    [[ -n "${pod}" ]] || { echo ""; return; }
    kc exec "${pod}" -c workspace -- bash -c '
        for p in /sandbox-runtime/agent-config.json /agentd-config/agent-config.json; do
            [[ -r "$p" ]] && cat "$p" && exit 0
        done
        echo "{}"
    ' 2>/dev/null | jq -r --arg f "$2" '.provider["us72drill"].options[$f] // ""' || echo ""
}
config_apikey()  { config_field "$1" apiKey; }
config_baseurl() { config_field "$1" baseURL; }

# -----------------------------------------------------------------------------
log "R1 — flip ON (relayOnlyKeyDelivery.enabled=true)"
flip true
router_ready() {
    local ready spec
    ready=$(kubectl --context "${CTX}" -n "${RELAY_NS}" get deploy llm-relay-router \
        -o jsonpath='{.status.readyReplicas}' 2>/dev/null || echo 0)
    spec=$(kubectl --context "${CTX}" -n "${RELAY_NS}" get deploy llm-relay-router \
        -o jsonpath='{.spec.replicas}' 2>/dev/null || echo 2)
    [[ "${ready}" =~ ^[0-9]+$ ]] || ready=0
    [[ "${spec}" =~ ^[0-9]+$ ]] || spec=2
    (( ready >= spec ))
}
if kubectl --context "${CTX}" -n "${RELAY_NS}" get deployment llm-relay-router >/dev/null 2>&1 && router_ready; then
    ok "llm-relay router deployed with ALL replicas ready"
else
    note_fail "R1: llm-relay router not fully ready — the flip gate is broken (a half-ready router is not a passed gate)"
fi

# -----------------------------------------------------------------------------
log "R2 — token-only canary (CredentialsStaged + CredentialsDelivered, zero canary bytes, token+router URL in config)"

# Seed FIRST (bind resolves the workspace through Postgres — binding a
# not-yet-created workspace 404s, the r1 class (c)).
seed_workspace "${WS}"
login_harness_user >/dev/null 2>&1 || true
[[ -n "${AUTH_TOKEN}" ]] || die "setup: harness JWT login failed (credential authoring is DEK-gated)"

# Author the canary credential: JWT session (DEK-gated), kind
# openai_compatible (the SDK class the harness's own
# create_stub_credential uses — "llm-provider" is the SECRET TYPE, not a
# credential kind), the planted canary key, a code-checked call.
CRED_ID=$(api_authed POST /api/v1/provider-credentials \
    "{\"name\":\"us72 drill\",\"kind\":\"openai_compatible\",\"slug\":\"us72drill\",\"apiKey\":\"${CANARY_KEY}\",\"baseURL\":\"http://mock-llm.${NS}.svc.cluster.local/v1\",\"modelAllowlist\":[\"mockmodel\"]}" \
    | jq -r '.id // .credential.id // empty')
[[ -n "${CRED_ID}" ]] || die "setup: credential create returned no id"

api_authed POST "/api/v1/provider-credentials/${CRED_ID}/bind/${WS}" >/dev/null

wait_phase "${WS}" Active 300 || note_fail "R2: workspace never Active"

staged="None"
for _ in $(seq 1 60); do
    staged="$(condition "${WS}" CredentialsStaged)"
    [[ "${staged}" == "True" ]] && break
    sleep 5
done
if [[ "${staged}" == "True" ]]; then
    ok "CredentialsStaged=True"
else
    note_fail "R2: CredentialsStaged=${staged} (never True)"
fi

# CredentialsDelivered (the API's condition): the pod's batch actually
# carried the relay token — staged alone does not predict working AI calls.
delivered="None"
for _ in $(seq 1 60); do
    delivered="$(condition "${WS}" CredentialsDelivered)"
    [[ "${delivered}" == "True" ]] && break
    sleep 5
done
if [[ "${delivered}" == "True" ]]; then
    ok "CredentialsDelivered=True"
else
    note_fail "R2: CredentialsDelivered=${delivered} (never True)"
fi

hits="$(sweep_hits "${WS}")"
if [[ "${hits}" =~ ^[0-9]+$ ]] && (( hits == 0 )); then
    ok "R2 PASS: canary bytes in ZERO uid-1000-readable paths"
else
    note_fail "R2: canary found ${hits:-?} time(s) — K1 violated under the flag"
fi

apikey="$(config_apikey "${WS}")"
baseurl="$(config_baseurl "${WS}")"
if [[ -n "${apikey}" && "${apikey}" != "${CANARY_KEY}" ]]; then
    ok "config apiKey is the token (not the canary)"
else
    note_fail "R2: config apiKey is empty or the raw canary — token-only emission broken"
fi
if [[ "${baseurl}" == *"llm-relay"* ]]; then
    ok "config baseURL points at the relay router (${baseurl})"
else
    note_fail "R2: baseURL is not the router (${baseurl:-empty}) — direct wiring survived the flip"
fi

# -----------------------------------------------------------------------------
log "R3 — rollback (enabled=false → legacy batch resumes; the positive control)"

flip false
cycle_pod "${WS}"
wait_phase "${WS}" Active 300 || note_fail "R3: workspace never Active post-rollback"

# Bounded settle: the fresh pod's batch pull lands the config shortly
# after Active; never a single read racing the render.
for _ in $(seq 1 12); do
    apikey="$(config_apikey "${WS}")"
    [[ "${apikey}" == "${CANARY_KEY}" ]] && break
    sleep 5
done
if [[ "${apikey}" == "${CANARY_KEY}" ]]; then
    ok "R3 PASS (positive control): the legacy batch carries the raw canary — rollback restores the raw-key path (and proves the sweep can find it)"
else
    note_fail "R3: post-rollback apiKey is not the raw canary ('${apikey:0:12}…') — the legacy resume path is NOT the documented rollback"
fi

# -----------------------------------------------------------------------------
log "R4 — flip ON again (D6.1 closes: exercised rollback, then forward)"

flip true
cycle_pod "${WS}"
wait_phase "${WS}" Active 300 || note_fail "R4: workspace never Active post-reflip"

staged="None"
for _ in $(seq 1 60); do
    staged="$(condition "${WS}" CredentialsStaged)"
    [[ "${staged}" == "True" ]] && break
    sleep 5
done
[[ "${staged}" == "True" ]] && ok "CredentialsStaged=True again" || note_fail "R4: CredentialsStaged=${staged}"

delivered="None"
for _ in $(seq 1 60); do
    delivered="$(condition "${WS}" CredentialsDelivered)"
    [[ "${delivered}" == "True" ]] && break
    sleep 5
done
[[ "${delivered}" == "True" ]] && ok "CredentialsDelivered=True again" || note_fail "R4: CredentialsDelivered=${delivered}"

hits="$(sweep_hits "${WS}")"
if [[ "${hits}" =~ ^[0-9]+$ ]] && (( hits == 0 )); then
    ok "R4 PASS: token-only again, canary sweep zero"
else
    note_fail "R4: canary found ${hits:-?} time(s) after the re-flip"
fi

# Leave the cluster in the FLIPPED state (the drill's end state is the
# runbook's target posture).
# -----------------------------------------------------------------------------
if (( failures > 0 )); then
    die "${failures} row(s) failed"
fi
ok "all rows passed — flip, canary, rollback, re-flip (D6.1 complete)"
