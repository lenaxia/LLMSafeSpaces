#!/usr/bin/env bash
# pi-chat-e2e.sh — the born-red pi-chat e2e (#2192, epic #2164 Am. 10 —
# the pi-epic audit's headline gap: the epic-level requirement that
# fell between the per-PR charters).
#
# THE test the epic's review demanded: a pi-harness workspace CHATS
# end-to-end — create -> deliver -> stream -> turn-end -> history
# under AGENTD_HARNESS=pi — on the EXISTING nightly rail (the rail
# already builds/deploys the pi delivery artifacts; this is the test
# leg that never landed). Until it, "the chat works end-to-end" was
# verified at the wiring level (real mux, real bridge, fixture
# children) but never by the single end-to-end row.
#
# GATE (the precondition): the statusz seam-routing block — the
# five-leg Am. 10 observability that ALSO lands in this PR. Before
# any chat row runs, the pod's statusz must report agent_type=pi and
# every leg (authority:mounted, models:routed, config:landed,
# mcp:seam-routed, reload:harness-aware) routed; a red leg FAILS
# LOUDLY naming the seam — never a silent skip, never a chat row
# against an un-gated pod.
#
# Rows:
#   R0  instance harness offer: enable pi (instance_settings seed;
#       the API's 60s settings cache makes the enable converge)
#   R1  create: a pi workspace through the REAL API path
#       (POST /workspaces with harness=pi — the create-time bind),
#       phase Active, and the pod's agentd wired AGENTD_HARNESS=pi
#   R2  the seam-routing block gate (statusz, five legs, loud)
#   R3  the models seam end-to-end: the REAL user credential flow
#       (POST /provider-credentials, bind — the actual API surfaces)
#       then ONE convergence loop: the picker listing the model AND
#       the PUT /model selection persisting it (the bind's delivery
#       is async; the 400 delivery-lag verdict is retried, never a
#       death) — the scope-2 seam whose #2164 failure was the
#       frontend's "failed to load models"
#   R4  the chat: session create -> SSE stream attached -> message
#       deliver (the synchronous V1 turn) -> stream events observed
#       -> turn end -> history carries the assistant's echo
#
# LLM credentials: R3/R4 drive a REAL turn — without LLM_BASE_URL /
# LLM_API_KEY / LLM_MODEL the script SKIPs those rows loudly (the
# #1342 absent-creds precedent; not gating the teardown) after R0-R2
# have already gated the block.
#
# Prerequisites: the nightly cluster (helm install with
# controller.piDelivery + agentdSidecar.enabled), API port-forward
# (harness_start), kubectl+jq+python3. Exit 0 = every armed row
# passed.

set -Eeuo pipefail

# shellcheck source=local/lib/us70-common.sh
source "$(dirname "$0")/lib/us70-common.sh"

PORTFWD_PORT="${PORTFWD_PORT:-18094}"
STATUSZ_PORT="${STATUSZ_PORT:-18095}"
SSE_PORT="${SSE_PORT:-18096}"
RUNTIME_REF="${RUNTIME_REF:-${RUNTIME_IMAGE_REF:-ghcr.io/lenaxia/llmsafespaces/runtime-base:ci}}"
LLM_BASE_URL="${LLM_BASE_URL:-}"
LLM_API_KEY="${LLM_API_KEY:-}"
# LLM_MODEL arrives BARE (glm-4.7) or qualified (litellm/glm-4.7 — the
# graceful-restart suite's contract); these rows consume the BARE id
# (the provider is fixed at litellm — the credential slug, the model
# selection, and the message modelID all compose it). Normalize once,
# at the top, so either owner setting works.
LLM_MODEL="${LLM_MODEL:-}"
LLM_MODEL="${LLM_MODEL#litellm/}"
WS_NAME="${WS_NAME:-pi-chat-e2e}"
MARKER="PICHAT${RANDOM}"

statusz_pf_pid=""
sse_pid=""

cleanup_pi_chat() {
    [[ -n "${statusz_pf_pid:-}" ]] && { kill "${statusz_pf_pid}" 2>/dev/null || true; }
    [[ -n "${sse_pid:-}" ]] && { kill "${sse_pid}" 2>/dev/null || true; }
    # return 0: under set -e a trailing false `[[ -n "" ]] &&` aborts
    # the EXIT trap mid-chain — the script's exit 0 becomes 1 AND the
    # chained lib cleanup (the API port-forward) never runs.
    return 0
}
# Chain onto us70-common's EXIT trap (a bare trap would drop its
# port-forward cleanup — the 1601-disk-recovery precedent).
_prev_cleanup=$(trap -p EXIT | sed "s/trap -- '\(.*\)' EXIT/\1/")
trap "cleanup_pi_chat; ${_prev_cleanup}" EXIT

# The shared harness: API port-forward, the postgres pod + password,
# the seeded e2e user (JWT for authoring, API key for resolution
# ops) — AUTH_TOKEN/OWNER_ID/PGPOD/PG_PWD all come from here.
harness_start

api() { # method path [data] -> body (JWT-gated API call, dies on non-2xx)
    local method="$1" path="$2" data="${3:-}" code body attempt
    body=$(mktemp)
    for attempt in 1 2; do
        if [[ -n "${data}" ]]; then
            code=$(curl -sm 30 -o "${body}" -w '%{http_code}' -X "${method}" \
                -H "Authorization: Bearer ${AUTH_TOKEN:?}" \
                -H "Content-Type: application/json" \
                -d "${data}" \
                "http://127.0.0.1:${PORTFWD_PORT}/api/v1${path}" || echo 000)
        else
            code=$(curl -sm 30 -o "${body}" -w '%{http_code}' -X "${method}" \
                -H "Authorization: Bearer ${AUTH_TOKEN:?}" \
                "http://127.0.0.1:${PORTFWD_PORT}/api/v1${path}" || echo 000)
        fi
        [[ "${code}" == "401" && "${attempt}" == "1" ]] || break
        # JWT expiry mid-suite (the bind_env precedent): re-login once.
        login_harness_user
    done
    if [[ ! "${code}" =~ ^2 ]]; then
        die "API ${method} ${path} -> HTTP ${code}: $(head -c 400 "${body}")"
    fi
    cat "${body}"
    rm -f "${body}"
}

# -----------------------------------------------------------------------------
# R0 + R1 — enable the pi harness, then create the pi workspace through
# the REAL API path (one create call; the 422-not-yet-offered retries
# are the settings-cache convergence, never a throwaway workspace)
# -----------------------------------------------------------------------------
log "R0 — enable the pi harness in the instance offer set"

kc exec "${PGPOD}" -- env PGPASSWORD="${PG_PWD}" psql -U llmsafespaces -d llmsafespaces -v ON_ERROR_STOP=1 \
    -c "INSERT INTO instance_settings (key, value) VALUES ('harness.enabled', '[\"opencode\",\"pi\"]')
        ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value;" >/dev/null

log "R1 — create the pi workspace (API create-time harness bind)"

# Idempotent re-runs: clear a prior run's row (name-keyed; the CR name
# is the API-minted UUID, so the id resolves through postgres first).
OLD_WS_ID=$(kc exec "${PGPOD}" -- env PGPASSWORD="${PG_PWD}" psql -U llmsafespaces -d llmsafespaces -t -A \
    -c "SELECT id FROM workspaces WHERE name='${WS_NAME}' AND user_id='${OWNER_ID}' LIMIT 1;" 2>/dev/null || true)
if [[ -n "${OLD_WS_ID}" ]]; then
    kc delete workspace "${OLD_WS_ID}" --ignore-not-found >/dev/null 2>&1 || true
    kc exec "${PGPOD}" -- env PGPASSWORD="${PG_PWD}" psql -U llmsafespaces -d llmsafespaces -v ON_ERROR_STOP=1 \
        -c "DELETE FROM workspaces WHERE id='${OLD_WS_ID}';" >/dev/null 2>&1 || true
fi

CREATE_BODY=$(python3 -c "
import json
print(json.dumps({'name':'${WS_NAME}','runtime':'${RUNTIME_REF}','storageSize':'1Gi','harness':'pi'}))")

# The API caches instance settings for 60s (InstanceService TTL): a
# 422 "harness not enabled" answer is the cache's lag, retried until
# the offer set converges — the create either lands or dies loudly.
created=""
for i in $(seq 1 40); do
    code=$(curl -sm 15 -o /tmp/pi-chat-create.json -w '%{http_code}' -X POST \
        -H "Authorization: Bearer ${AUTH_TOKEN}" -H "Content-Type: application/json" \
        -d "${CREATE_BODY}" \
        "http://127.0.0.1:${PORTFWD_PORT}/api/v1/workspaces" || echo 000)
    if [[ "${code}" == "422" ]]; then
        grep -qi 'harness' /tmp/pi-chat-create.json 2>/dev/null || break
        sleep 3
        continue
    fi
    break
done
[[ "${code}" =~ ^2 ]] || die "workspace create -> HTTP ${code}: $(head -c 400 /tmp/pi-chat-create.json 2>/dev/null)"
created=$(cat /tmp/pi-chat-create.json)
WS_ID=$(echo "${created}" | jq -r '.id // .workspace.id // empty')
[[ -n "${WS_ID}" ]] || die "workspace create response carried no id: $(head -c 300 <<<"${created}")"
ok "pi harness offered + workspace ${WS_ID} created with harness=pi (bound at create)"

if ! wait_phase "${WS_ID}" Active 300; then
    die "pi workspace never reached Active — the pi delivery (controller.piDelivery) or the pod wiring is broken"
fi
ok "workspace phase=Active"

POD=$(pod_of "${WS_ID}")
[[ -n "${POD}" ]] || die "no pod for workspace ${WS_ID}"

# The born-red wiring check: the controller wires AGENTD_HARNESS=pi on
# the agentd container ONLY on pi workspaces (sidecar_mode's
# harnessName source). A missing var silently degrades the pod to the
# opencode arm — every seam then mis-routes — so it is asserted
# directly, not left to the block to catch implicitly.
# The agentd sidecar is a NATIVE sidecar (spec.initContainers with
# restartPolicy: Always — controller/internal/workspace/agentd_sidecar.go),
# so the scan covers initContainers too: a containers-only range never
# saw it, and the no-match grep then killed the script SILENTLY under
# set -e/pipefail right after R1 (#2597, probe 52152397089) instead of
# reaching the die below. `|| true` keeps a genuine miss on the loud path.
HARNESS_ENV=$(kc get pod "${POD}" -o jsonpath='{range .spec.initContainers[*]}{.name}{"="}{.env[?(@.name=="AGENTD_HARNESS")].value}{"\n"}{end}{range .spec.containers[*]}{.name}{"="}{.env[?(@.name=="AGENTD_HARNESS")].value}{"\n"}{end}' 2>/dev/null || true)
AGENTD_HARNESS_WIRED=$(echo "${HARNESS_ENV}" | grep '=pi$' | head -1 || true)
[[ -n "${AGENTD_HARNESS_WIRED}" ]] || die "agentd container not wired AGENTD_HARNESS=pi (pod ${POD}; env dump: ${HARNESS_ENV:-<none>})"
ok "pod ${POD} agentd wired AGENTD_HARNESS=pi"

# -----------------------------------------------------------------------------
# R2 — THE GATE: the statusz seam-routing block (five legs, loud)
# -----------------------------------------------------------------------------
log "R2 — the seam-routing block gate (statusz, Am. 10)"

ADMIN_TOKEN=$(kc get secret "workspace-pw-${WS_ID}" -o jsonpath='{.data.admin-token}' 2>/dev/null | base64 -d 2>/dev/null || echo "")
[[ -n "${ADMIN_TOKEN}" ]] || die "no admin-token in secret workspace-pw-${WS_ID} (statusz bearer source)"

kc port-forward pod/"${POD}" "${STATUSZ_PORT}:4098" >/dev/null 2>&1 &
statusz_pf_pid=$!
for i in $(seq 1 15); do
    # /v1/healthz is the admin mux's one ungated route — the readiness
    # probe (a -f probe on / would 404-fail forever).
    curl -sfm 2 -o /dev/null "http://127.0.0.1:${STATUSZ_PORT}/v1/healthz" 2>/dev/null && break
    sleep 1
done

STATUSZ=$(curl -sfm 10 -H "Authorization: Bearer ${ADMIN_TOKEN}" \
    "http://127.0.0.1:${STATUSZ_PORT}/v1/statusz" 2>/dev/null || echo "")
[[ -n "${STATUSZ}" ]] || die "statusz unreachable on pod ${POD} (port-forward + admin bearer both failed)"

echo "${STATUSZ}" | STATUSZ_JSON="${STATUSZ}" python3 - <<'PYEOF' > /tmp/pi-chat-block.json || die "the seam-routing block gate FAILED — see the leg dump above"
import json, os, sys

try:
    resp = json.loads(os.environ["STATUSZ_JSON"])
except Exception as e:
    print(f"PARSE-FAIL: statusz body is not JSON: {e}", file=sys.stderr)
    sys.exit(1)

block = resp.get("seam_routing")
if block is None:
    print("GATE-FAIL: statusz carries NO seam_routing block — the pod's agentd predates #2192"
          " (mixed-fleet) or the field was dropped; the e2e never chats against an un-gated pod.",
          file=sys.stderr)
    sys.exit(1)

agent_type = resp.get("agent_type", "")
failures = []
if agent_type != "pi":
    failures.append(f"agent_type={agent_type!r} (expected 'pi' — the env wiring regressed)")
legs = ["authority", "models", "config", "mcp", "reload"]
for leg in legs:
    entry = block.get(leg) or {}
    if not entry.get("routed"):
        failures.append(f"{leg}: routed={entry.get('routed')} detail={entry.get('detail', '<none>')}")
if not block.get("routed"):
    failures.append("block AND-gate routed=false")

if failures:
    print("GATE-FAIL: the pi-chat e2e's precondition failed — the seam-routing block is RED:", file=sys.stderr)
    for f in failures:
        print(f"  ✗ {f}", file=sys.stderr)
    print("Full block:", file=sys.stderr)
    print(json.dumps(block, indent=2), file=sys.stderr)
    sys.exit(1)

print(json.dumps(block, indent=2))
PYEOF
ok "seam-routing block green (5/5 legs): $(jq -c '{harness, routed, authority, models, config, mcp, reload}' /tmp/pi-chat-block.json 2>/dev/null || echo 'rendered')"

# -----------------------------------------------------------------------------
# R3/R4 — the chat (LLM-gated, the #1342 skip-loudly precedent)
# -----------------------------------------------------------------------------
if [[ -z "${LLM_BASE_URL}" || -z "${LLM_API_KEY}" || -z "${LLM_MODEL}" ]]; then
    warn "SKIP: LLM_BASE_URL / LLM_API_KEY / LLM_MODEL not all set — R3 (models picker) and R4 (the chat) are real-turn rows; configure secrets.LLM_API_KEY (+ vars.E2E_LLM_MODEL) to restore coverage. R0-R2 (the block gate) have already gated this run."
    exit 0
fi

log "R3 — the models seam: user credential -> bind -> model selection -> the picker lists it"

# The REAL user flow (review r1: the workspace-scoped credential PUT
# this row first drafted NEVER existed — the user provider-credential,
# the bind, and the model selection are the actual API surfaces): an
# openai_compatible credential keyed to the litellm slug, bound to
# THIS workspace, then the workspace default model set. The bind's
# resync lands the provider through the pi writer (children read
# config at spawn — the #2175 spawn-bounded ruling, no pod recycle);
# PUT /model persists the default (applied=false on pi is the honest
# ErrModelPushSpawnBounded verdict, never a failure).
CRED_BODY=$(python3 -c "
import json
print(json.dumps({
    'name': 'pi-chat-e2e-litellm',
    'kind': 'openai_compatible',
    'slug': 'litellm',
    'apiKey': '${LLM_API_KEY}',
    'baseURL': '${LLM_BASE_URL}',
    'modelAllowlist': ['${LLM_MODEL}']
}))")
cred=$(api POST /provider-credentials "${CRED_BODY}")
CRED_ID=$(echo "${cred}" | jq -r '.id // empty')
[[ -n "${CRED_ID}" ]] || die "credential create returned no id: $(head -c 300 <<<"${cred}")"
ok "user provider-credential created (id ${CRED_ID}, kind openai_compatible, slug litellm)"

BIND_CODE=$(curl -sm 30 -o /dev/null -w '%{http_code}' -X POST \
    -H "Authorization: Bearer ${AUTH_TOKEN}" \
    "http://127.0.0.1:${PORTFWD_PORT}/api/v1/provider-credentials/${CRED_ID}/bind/${WS_ID}" || echo 000)
[[ "${BIND_CODE}" =~ ^2 ]] || die "credential bind -> HTTP ${BIND_CODE} (expected 2xx)"
ok "credential bound to ${WS_ID}"

# The selection + delivery convergence, ONE bounded loop (review r2:
# the old shape PUT the selection BEFORE the poll, racing the bind's
# ASYNC delivery — MarkCredentialChanged is best-effort, the
# controller re-syncs on its reconcile interval — while SetModel
# validates against the LIVE catalog and 400s "model not found in
# workspace catalog" until the resync lands it; the selection is
# therefore RETRIED inside the loop, tolerating exactly that 400 and
# dying loudly on every other non-2xx). The picker reads through the
# scope-2 seam — the pi control child's get_available_models over the
# landed models.json — so the loop is BOTH the scope-2 assert and the
# credential-delivery assert: the #2164 failure it names is the
# frontend's "failed to load models". GET /workspaces/:id/models
# answers the FLAT annotated list ({"models":[{id,providerID,...}],
# currentModel, ...} — models_handler.go renders annotatedModel; no
# all/data grouping); matching follows SetModel's own convention —
# the full catalog ID first, then the first-slash-stripped flat form
# (slashed catalog IDs match whole).
selected=""
for i in $(seq 1 40); do
    MODELS=$(api GET "/workspaces/${WS_ID}/models")
    if MODEL="${LLM_MODEL}" MODELS_JSON="${MODELS}" python3 - <<'PYEOF'
import json, os, sys
model = os.environ["MODEL"]
try:
    d = json.loads(os.environ["MODELS_JSON"])
except Exception:
    sys.exit(1)
entries = d.get("models", [])
if not isinstance(entries, list):
    sys.exit(1)
for m in entries:
    if not isinstance(m, dict):
        continue
    mid = m.get("id")
    if mid == model:
        sys.exit(0)
    if isinstance(mid, str) and "/" in mid and mid.split("/", 1)[1] == model:
        sys.exit(0)
sys.exit(1)
PYEOF
    then
        MODEL_CODE=$(curl -sm 30 -o /tmp/pi-chat-model.json -w '%{http_code}' -X PUT \
            -H "Authorization: Bearer ${AUTH_TOKEN}" -H "Content-Type: application/json" \
            -d "{\"model\":\"litellm/${LLM_MODEL}\"}" \
            "http://127.0.0.1:${PORTFWD_PORT}/api/v1/workspaces/${WS_ID}/model" || echo 000)
        if [[ "${MODEL_CODE}" =~ ^2 ]]; then
            selected=yes
            break
        fi
        # 400 = the live catalog has not landed the model YET (delivery
        # lag, the loop's own subject); anything else is a real defect.
        if [[ "${MODEL_CODE}" == "400" ]]; then
            sleep 3
            continue
        fi
        die "model selection -> HTTP ${MODEL_CODE} (expected 2xx or the retryable delivery-lag 400): $(head -c 400 /tmp/pi-chat-model.json 2>/dev/null)"
    fi
    sleep 3
done
[[ -n "${selected}" ]] \
    || die "the models picker never listed ${LLM_MODEL} (or the selection never persisted) in 120s — the scope-2 seam is not routing or the credential delivery did not converge (the #2164 'failed to load models' class): $(head -c 300 <<<"${MODELS}")"
ok "models catalog lists ${LLM_MODEL} + workspace default set (litellm/${LLM_MODEL}) — the credential delivered through the seam"

log "R4 — the chat: create -> deliver -> stream -> turn-end -> history"

# create: the session
SID=$(api POST "/workspaces/${WS_ID}/sessions/new" '{}' | jq -r '.sessionId // .id // empty')
[[ -n "${SID}" ]] || die "session create returned no sessionId"
ok "session created: ${SID}"

# stream: attach the SSE listener BEFORE the message so the turn's
# events are observed live (not reconstructed from history).
SSE_OUT=$(mktemp)
curl -sNm 240 -N \
    -H "Authorization: Bearer ${AUTH_TOKEN}" \
    "http://127.0.0.1:${PORTFWD_PORT}/api/v1/workspaces/${WS_ID}/session-events" \
    >"${SSE_OUT}" 2>/dev/null &
sse_pid=$!
sleep 2

# deliver: the synchronous V1 turn (the response body IS the completed
# exchange — turn-end). The API-level verdict is asserted here; the
# transcript-level verdict lands at the history row below.
MSG_BODY=$(python3 -c "
import json
print(json.dumps({'model':{'providerID':'litellm','modelID':'${LLM_MODEL}'},'parts':[{'type':'text','text':'reply with exactly: ${MARKER}'}]}))")
TURN_OUT=$(mktemp)
TURN_CODE=$(curl -sm 240 -o "${TURN_OUT}" -w '%{http_code}' -X POST \
    -H "Authorization: Bearer ${AUTH_TOKEN}" -H "Content-Type: application/json" \
    -d "${MSG_BODY}" \
    "http://127.0.0.1:${PORTFWD_PORT}/api/v1/workspaces/${WS_ID}/sessions/${SID}/message" 2>/dev/null || echo 000)
[[ "${TURN_CODE}" =~ ^2 ]] \
    || die "message deliver -> HTTP ${TURN_CODE} (the turn itself failed; body: $(head -c 400 "${TURN_OUT}"))"
ok "message delivered (turn completed — the synchronous V1 route returned ${TURN_CODE})"

# stream assertion: the listener observed events during the turn.
wait_sse() {
    local deadline=$((SECONDS + 60))
    while (( SECONDS < deadline )); do
        # The listener exits (or flushes) once the turn's events land;
        # enough bytes = live events observed.
        if (( $(wc -c <"${SSE_OUT}") > 64 )); then return 0; fi
        sleep 2
    done
    return 1
}
if ! wait_sse; then
    kill "${sse_pid}" 2>/dev/null || true
    die "the SSE stream produced no events during the turn (the stream leg — usage/event routing is broken; raw: $(head -c 200 "${SSE_OUT}"))"
fi
SSE_LINES=$(grep -c '^data:' "${SSE_OUT}" || true)
[[ "${SSE_LINES}" -gt 0 ]] || { kill "${sse_pid}" 2>/dev/null || true; die "SSE connection carried no data: events (raw: $(head -c 200 "${SSE_OUT}"))"; }
kill "${sse_pid}" 2>/dev/null || true
ok "stream observed live: ${SSE_LINES} SSE data events during the turn"

# turn-end + history: the persisted transcript carries the assistant's
# echo (the bare marker — the user prompt says 'reply with exactly:',
# so only the assistant's part equals the bare token; the us-63
# history_contains discipline).
HIST=""
for i in $(seq 1 20); do
    HIST=$(api GET "/workspaces/${WS_ID}/sessions/${SID}/message")
    if MARKER="${MARKER}" HIST_JSON="${HIST}" python3 - <<'PYEOF'
import json, os, sys
marker = os.environ["MARKER"]
try:
    d = json.loads(os.environ["HIST_JSON"])
except Exception:
    sys.exit(1)
msgs = d if isinstance(d, list) else d.get("data", d.get("messages", []))
if not isinstance(msgs, list):
    sys.exit(1)
for m in msgs:
    for p in (m.get("parts", []) if isinstance(m, dict) else []):
        if isinstance(p, dict) and p.get("text", "").strip() == marker:
            sys.exit(0)
sys.exit(1)
PYEOF
    then break; fi
    sleep 3
done
if ! MARKER="${MARKER}" HIST_JSON="${HIST}" python3 - <<'PYEOF'
import json, os, sys
marker = os.environ["MARKER"]
d = json.loads(os.environ["HIST_JSON"])
msgs = d if isinstance(d, list) else d.get("data", d.get("messages", []))
for m in msgs:
    for p in (m.get("parts", []) if isinstance(m, dict) else []):
        if isinstance(p, dict) and p.get("text", "").strip() == marker:
            sys.exit(0)
sys.exit(1)
PYEOF
then
    die "history does not carry the assistant's echo of ${MARKER} — the turn's persisted transcript is missing (raw history head: $(head -c 400 <<<"${HIST}"))"
fi
ok "history carries the assistant's turn (marker ${MARKER})"

ok "R4 PASSED — the pi chat works end-to-end (create -> deliver -> stream -> turn-end -> history)"
log "pi-chat e2e: every armed row green"
