#!/usr/bin/env bash
# pi-restart-e2e.sh — the pi end-to-end lane (tsk-crimson-tanker-endures:
# "pi harnesses supported by default").
#
# A pi workspace on the agentd SIDECAR topology, with NO instance-setting
# seeding (the [opencode, pi] default must offer pi by itself), driven
# through the real API against an in-cluster mock OpenAI-compatible
# upstream (deterministic, no LLM secrets needed, runs on fork PRs):
#
#   P0  the offer: GET /harnesses lists pi enabled, buildable, not
#       withheld, and in the effective offer list — the default, on the
#       sidecar topology; the Helm-rendered API config reports the
#       controller's deliverable set (workspace.harnessDelivery)
#   P1  create: POST /workspaces {harness: pi} (create-time bind) →
#       Active; the pod runs the sidecar topology (agentd native sidecar)
#       and the agentd container is wired AGENTD_HARNESS=pi
#   P2  provider: an openai_compatible credential pointing at the mock,
#       bound to the workspace; the models picker lists the model and the
#       workspace default model persists
#   P3  turn 1: session create → message (synchronous V1 route) → the
#       assistant reply (the mock echoes the marker) is in history, and
#       the mock saw the request
#   P4  restart: delete the workspace pod; the controller rebuilds it
#       (new pod UID) and the workspace returns to Active
#   P5  survive: the session is still listed and its history still
#       carries turn 1's assistant reply
#   P6  turn 2: the SAME session accepts another turn and replies
#
# Must-fail pin: breaking the pi overlay path (e.g. the controller's
# piBinaryRelPath) turns P1 red (the pod never verifies pi) — the demo
# run is linked from the PR that introduced this lane.
#
# Prerequisites: a kind cluster installed the way e2e-nightly.yml's
# setup does (controller.piDelivery + controller.agentdSidecar.enabled),
# kubectl + jq + python3. Exit 0 = every row passed.

set -Eeuo pipefail

# shellcheck source=local/lib/us70-common.sh
source "$(dirname "$0")/lib/us70-common.sh"

PORTFWD_PORT="${PORTFWD_PORT:-18097}"
RUNTIME_REF="${RUNTIME_REF:-${RUNTIME_IMAGE_REF:-ghcr.io/lenaxia/llmsafespaces/runtime-base:ci}}"
WS_NAME="${WS_NAME:-pi-restart-e2e}"
MOCK_NAME="${MOCK_NAME:-mock-llm-pi}"
SLUG="${SLUG:-mockpi}"
MODEL="${MODEL:-mock-pi-model}"
ACTIVE_TIMEOUT_S="${ACTIVE_TIMEOUT_S:-420}"
TURN_TIMEOUT_S="${TURN_TIMEOUT_S:-180}"
MARKER1="PIONE${RANDOM}${RANDOM}"
MARKER2="PITWO${RANDOM}${RANDOM}"

cleanup_pi_restart() {
    kc delete deployment/"${MOCK_NAME}" configmap/"${MOCK_NAME}-config" service/"${MOCK_NAME}" \
        --ignore-not-found >/dev/null 2>&1 || true
    return 0
}
# Chain onto us70-common's EXIT trap (the API port-forward cleanup).
_prev_cleanup=$(trap -p EXIT | sed "s/trap -- '\(.*\)' EXIT/\1/")
trap "cleanup_pi_restart; ${_prev_cleanup}" EXIT

harness_start

api_call() { # method path [data] -> sets API_CODE, API_BODY (no subshell)
    local method="$1" path="$2" data="${3:-}" out attempt
    for attempt in 1 2; do
        local args=(-s -m "${API_TIMEOUT_S:-30}" -X "${method}" -H "Authorization: Bearer ${AUTH_TOKEN:?}"
            -w '\n%{http_code}' "http://127.0.0.1:${PORTFWD_PORT}/api/v1${path}")
        [[ -n "${data}" ]] && args+=(-H "Content-Type: application/json" -d "${data}")
        out=$(curl "${args[@]}") || out=$'\n000'
        API_CODE="${out##*$'\n'}"
        API_BODY="${out%$'\n'*}"
        [[ "${API_CODE}" == "401" && "${attempt}" == "1" ]] || break
        login_harness_user # JWT expiry mid-suite: re-login once
    done
}

api() { # method path [data] -> body on stdout; dies on non-2xx
    api_call "$@"
    [[ "${API_CODE}" =~ ^2 ]] || die "API $1 $2 -> HTTP ${API_CODE}: ${API_BODY:0:400}"
    printf '%s' "${API_BODY}"
}

# history_has SID MARKER — the persisted transcript carries an ASSISTANT
# part whose text is exactly MARKER (the user prompt is
# "reply with exactly: MARKER", so only the reply equals the bare token).
history_has() {
    local sid="$1" marker="$2"
    api_call GET "/workspaces/${WS_ID}/sessions/${sid}/message"
    [[ "${API_CODE}" =~ ^2 ]] || return 1
    MARKER="${marker}" HIST_JSON="${API_BODY}" python3 - <<'PYEOF'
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
    if not isinstance(m, dict):
        continue
    for p in m.get("parts", []) or []:
        if isinstance(p, dict) and str(p.get("text", "")).strip() == marker:
            sys.exit(0)
sys.exit(1)
PYEOF
}

# send_turn SID MARKER — one synchronous V1 turn; retries ONLY the
# harness-warming answers (409/502/503/504 right after a pod rebuild),
# bounded by TURN_TIMEOUT_S. Any other non-2xx dies.
send_turn() {
    local sid="$1" marker="$2" body deadline
    body=$(python3 -c "
import json
print(json.dumps({'model':{'providerID':'${SLUG}','modelID':'${MODEL}'},'parts':[{'type':'text','text':'reply with exactly: ${marker}'}]}))")
    deadline=$((SECONDS + TURN_TIMEOUT_S))
    while :; do
        API_TIMEOUT_S="${TURN_TIMEOUT_S}" api_call POST "/workspaces/${WS_ID}/sessions/${sid}/message" "${body}"
        [[ "${API_CODE}" =~ ^2 ]] && return 0
        case "${API_CODE}" in
            409|502|503|504|000)
                (( SECONDS < deadline )) || die "turn (${marker}) still HTTP ${API_CODE} after ${TURN_TIMEOUT_S}s: ${API_BODY:0:400}"
                sleep 5 ;;
            *) die "turn (${marker}) -> HTTP ${API_CODE}: ${API_BODY:0:400}" ;;
        esac
    done
}

wait_history() { # SID MARKER TIMEOUT_S
    local i
    for ((i = 0; i < $3; i += 3)); do
        history_has "$1" "$2" && return 0
        sleep 3
    done
    return 1
}

pod_uid() { kc get pod "$1" -o jsonpath='{.metadata.uid}' 2>/dev/null || true; }

# -----------------------------------------------------------------------------
# P0 — the default offer (no seeding: the [opencode, pi] default + the
# sidecar topology must offer pi by themselves)
# -----------------------------------------------------------------------------
log "P0 — pi is offered by default on the sidecar topology"
CATALOG=$(api GET /harnesses)
echo "${CATALOG}" | jq -e '
    (.enabled | index("pi")) != null and
    ([.harnesses[] | select(.id == "pi" and .enabled == true and .buildable == true and (.withheld | not))] | length) == 1
' >/dev/null || die "pi is not offered by default: $(jq -c . <<<"${CATALOG}")"
ok "catalog offers pi (enabled by default, buildable): $(jq -c '.enabled' <<<"${CATALOG}")"
# The API fails OPEN when the controller's topology is not reported, so a
# buildable catalog alone does not prove the channel. Pin that the
# Helm-rendered API config (workspace.harnessDelivery, the same values as
# the controller's --agentd-sidecar / --pi-image args) reports the
# sidecar topology with the pi overlay.
API_CFG=$(kc get configmap "${API_CONFIGMAP:-llmsafespaces-api-config}" -o jsonpath='{.data.config\.yaml}' 2>/dev/null || true)
DELIVERY=$(python3 -c '
import json, sys, yaml
print(json.dumps((yaml.safe_load(sys.stdin.read()) or {}).get("workspace", {}).get("harnessDelivery")))' <<<"${API_CFG}" 2>/dev/null ||
    yq -o=json '.workspace.harnessDelivery' <<<"${API_CFG}" 2>/dev/null || echo null)
jq -e '.reported == true and .agentdSidecar == true and (.overlayImages | index("pi")) != null' <<<"${DELIVERY}" >/dev/null ||
    die "the API config does not report pi deliverable on the sidecar topology: ${DELIVERY}"
ok "API config reports the controller's deliverable harnesses: ${DELIVERY}"

# -----------------------------------------------------------------------------
# P1 — create the pi workspace through the API (create-time bind)
# -----------------------------------------------------------------------------
log "P1 — create a pi workspace (sidecar topology)"
OLD_WS_ID=$(kc exec "${PGPOD}" -- env PGPASSWORD="${PG_PWD}" psql -U llmsafespaces -d llmsafespaces -t -A \
    -c "SELECT id FROM workspaces WHERE name='${WS_NAME}' AND user_id='${OWNER_ID}' LIMIT 1;" 2>/dev/null || true)
if [[ -n "${OLD_WS_ID}" ]]; then
    kc delete workspace "${OLD_WS_ID}" --ignore-not-found --wait=false >/dev/null 2>&1 || true
    kc exec "${PGPOD}" -- env PGPASSWORD="${PG_PWD}" psql -U llmsafespaces -d llmsafespaces \
        -c "DELETE FROM workspaces WHERE id='${OLD_WS_ID}';" >/dev/null 2>&1 || true
fi

CREATE_BODY=$(python3 -c "
import json
print(json.dumps({'name':'${WS_NAME}','runtime':'${RUNTIME_REF}','storageSize':'1Gi','harness':'pi'}))")
WS_ID=$(api POST /workspaces "${CREATE_BODY}" | jq -r '.id // .workspace.id // empty')
[[ -n "${WS_ID}" ]] || die "workspace create returned no id"
ok "workspace ${WS_ID} created with harness=pi"

wait_phase "${WS_ID}" Active "${ACTIVE_TIMEOUT_S}" \
    || die "pi workspace never reached Active — the pi delivery (overlay, supervise-pi) or the sidecar pod wiring is broken"
ok "workspace phase=Active"

POD1=$(pod_of "${WS_ID}")
[[ -n "${POD1}" ]] || die "no pod for workspace ${WS_ID}"
UID1=$(pod_uid "${POD1}")
SIDECAR=$(kc get pod "${POD1}" -o json | jq -r '[.spec.initContainers[]? | select(.restartPolicy == "Always") | .name] | join(",")')
[[ -n "${SIDECAR}" ]] || die "pod ${POD1} has no native sidecar — this lane requires the agentd sidecar topology (controller.agentdSidecar.enabled)"
HARNESS_ENV=$(kc get pod "${POD1}" -o json | jq -r '[(.spec.initContainers // [])[], .spec.containers[]] | map(select(any(.env[]?; .name == "AGENTD_HARNESS" and .value == "pi"))) | map(.name) | join(",")')
[[ -n "${HARNESS_ENV}" ]] || die "no container in ${POD1} is wired AGENTD_HARNESS=pi"
ok "pod ${POD1} (uid ${UID1}): sidecar [${SIDECAR}], AGENTD_HARNESS=pi on [${HARNESS_ENV}]"

# -----------------------------------------------------------------------------
# P2 — the mock upstream + the provider credential + the default model
# -----------------------------------------------------------------------------
log "P2 — mock OpenAI-compatible upstream + credential + model selection"
kc apply -f - >/dev/null <<MOCK
apiVersion: v1
kind: ConfigMap
metadata:
  name: ${MOCK_NAME}-config
data:
  serve.py: |
    # Echo mock: replies with the bare token after "reply with exactly:"
    # in the LAST user message (streamed or not — pi's openai-completions
    # client streams). Logs one MOCK-HIT line per request.
    import json, re, time
    from http.server import BaseHTTPRequestHandler, HTTPServer
    def last_user_text(req):
        for m in reversed(req.get("messages") or []):
            if m.get("role") != "user":
                continue
            c = m.get("content")
            if isinstance(c, list):
                c = "".join(p.get("text") or "" for p in c if isinstance(p, dict))
            return c if isinstance(c, str) else ""
        return ""
    def chunk(delta, finish=None):
        return json.dumps({"id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": int(time.time()),
                           "model": "${MODEL}", "choices": [{"index": 0, "delta": delta, "finish_reason": finish}]})
    class H(BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"
        def do_GET(self):
            body = json.dumps({"object": "list", "data": [{"id": "${MODEL}", "object": "model"}]}).encode()
            self.send_response(200)
            self.send_header("content-type", "application/json")
            self.send_header("content-length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
        def do_POST(self):
            n = int(self.headers.get("content-length", 0))
            raw = self.rfile.read(n)
            try:
                req = json.loads(raw or b"{}")
            except Exception:
                req = {}
            m = re.search(r"reply with exactly:\s*(\S+)", last_user_text(req))
            reply = m.group(1) if m else "MOCK-PI-OK"
            print("MOCK-HIT", self.path, "stream=%s" % bool(req.get("stream")), "reply=%s" % reply, flush=True)
            if req.get("stream"):
                usage = {"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}
                frames = "".join([
                    "data: " + chunk({"role": "assistant", "content": ""}) + "\n\n",
                    "data: " + chunk({"content": reply}) + "\n\n",
                    "data: " + chunk({}, finish="stop") + "\n\n",
                    "data: " + json.dumps({"id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": int(time.time()),
                                           "model": "${MODEL}", "choices": [], "usage": usage}) + "\n\n",
                    "data: [DONE]\n\n",
                ]).encode()
                ctype = "text/event-stream"
                body = frames
            else:
                body = json.dumps({"id": "chatcmpl-mock", "object": "chat.completion", "created": int(time.time()),
                                   "model": "${MODEL}",
                                   "choices": [{"index": 0, "message": {"role": "assistant", "content": reply}, "finish_reason": "stop"}],
                                   "usage": {"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}}).encode()
                ctype = "application/json"
            self.send_response(200)
            self.send_header("content-type", ctype)
            self.send_header("cache-control", "no-cache")
            self.send_header("content-length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
        def log_message(self, *a):
            pass
    HTTPServer(("0.0.0.0", 8080), H).serve_forever()
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: ${MOCK_NAME}
spec:
  replicas: 1
  selector: {matchLabels: {app: ${MOCK_NAME}}}
  template:
    metadata:
      labels:
        app: ${MOCK_NAME}
        # Ride the relay-router egress allow (rendered via
        # networkPolicy.allowRelayRouterEgress — the AC-1d mock's
        # mechanism): podSelector rules match the post-DNAT endpoint pod.
        app.kubernetes.io/name: llmsafespaces
        app.kubernetes.io/instance: llmsafespaces
        app.kubernetes.io/component: relay-router
    spec:
      containers:
        - name: serve
          image: python:3.12-alpine
          command: ["python", "/srv/serve.py"]
          ports: [{containerPort: 8080}]
          volumeMounts: [{name: cfg, mountPath: /srv}]
      volumes:
        - name: cfg
          configMap: {name: ${MOCK_NAME}-config}
---
apiVersion: v1
kind: Service
metadata:
  name: ${MOCK_NAME}
spec:
  selector: {app: ${MOCK_NAME}}
  ports: [{port: 80, targetPort: 8080}]
MOCK
kc rollout status deployment/"${MOCK_NAME}" --timeout=180s >/dev/null || die "mock upstream failed to deploy"
ok "mock upstream ${MOCK_NAME} ready"

CRED_ID=$(create_stub_credential "${SLUG}" "${MODEL}" "http://${MOCK_NAME}.${NS}.svc/v1")
[[ -n "${CRED_ID}" ]] || die "credential create returned no id"
api POST "/provider-credentials/${CRED_ID}/bind/${WS_ID}" >/dev/null
ok "credential ${CRED_ID} (${SLUG}) bound to ${WS_ID}"

# The bind's delivery is async; SetModel validates against the LIVE
# catalog and answers 400 until the model lands (the pi-chat R3 loop).
selected=""
for i in $(seq 1 60); do
    api_call GET "/workspaces/${WS_ID}/models"
    if [[ "${API_CODE}" =~ ^2 ]] && jq -e --arg m "${MODEL}" \
        '[.models[]? | select(.id == $m or ((.id // "") | split("/") | .[1:] | join("/")) == $m)] | length > 0' \
        >/dev/null 2>&1 <<<"${API_BODY}"; then
        api_call PUT "/workspaces/${WS_ID}/model" "{\"model\":\"${SLUG}/${MODEL}\"}"
        if [[ "${API_CODE}" =~ ^2 ]]; then selected=yes; break; fi
        [[ "${API_CODE}" == "400" ]] || die "model selection -> HTTP ${API_CODE}: ${API_BODY:0:400}"
    fi
    sleep 3
done
[[ -n "${selected}" ]] || die "the models picker never listed ${SLUG}/${MODEL} (credential delivery through the pi seam did not converge): ${API_BODY:0:300}"
ok "models catalog lists ${MODEL}; workspace default ${SLUG}/${MODEL} set"

# -----------------------------------------------------------------------------
# P3 — turn 1
# -----------------------------------------------------------------------------
log "P3 — turn 1: session → message → assistant reply"
SID=$(api POST "/workspaces/${WS_ID}/sessions/new" '{}' | jq -r '.sessionId // .id // empty')
[[ -n "${SID}" ]] || die "session create returned no sessionId"
ok "session ${SID} created"
send_turn "${SID}" "${MARKER1}"
wait_history "${SID}" "${MARKER1}" 60 \
    || die "turn 1: history has no assistant reply ${MARKER1} (raw: ${API_BODY:0:400})"
HITS1=$(kc logs deployment/"${MOCK_NAME}" 2>/dev/null | grep -c "reply=${MARKER1}" || true)
[[ "${HITS1}" -ge 1 ]] || die "turn 1 replied but the mock never saw ${MARKER1} — the reply did not come from the upstream"
ok "turn 1 replied ${MARKER1} (mock hits: ${HITS1})"

# -----------------------------------------------------------------------------
# P4 — restart the pod
# -----------------------------------------------------------------------------
log "P4 — restart: delete pod ${POD1}"
kc delete pod "${POD1}" --wait=true --timeout=180s >/dev/null || die "pod ${POD1} delete did not complete"
POD2=""; UID2=""
for i in $(seq 1 $((ACTIVE_TIMEOUT_S / 3))); do
    POD2=$(pod_of "${WS_ID}")
    if [[ -n "${POD2}" ]]; then
        UID2=$(pod_uid "${POD2}")
        if [[ -n "${UID2}" && "${UID2}" != "${UID1}" ]] \
            && [[ "$(kc get pod "${POD2}" -o jsonpath='{.status.phase}' 2>/dev/null)" == "Running" ]] \
            && [[ "$(kc get workspace "${WS_ID}" -o jsonpath='{.status.phase}' 2>/dev/null)" == "Active" ]]; then
            break
        fi
    fi
    UID2=""
    sleep 3
done
[[ -n "${UID2}" ]] || { diagnose_workspace "${WS_ID}"; die "the workspace pod was not rebuilt to Running/Active within ${ACTIVE_TIMEOUT_S}s"; }
ok "pod rebuilt: ${POD2} (uid ${UID2} ≠ ${UID1}), workspace Active"

# -----------------------------------------------------------------------------
# P5 — the session survives
# -----------------------------------------------------------------------------
log "P5 — the session survives the restart"
listed=""
for i in $(seq 1 40); do
    api_call GET "/workspaces/${WS_ID}/sessions"
    if [[ "${API_CODE}" =~ ^2 ]] && jq -e --arg s "${SID}" \
        '[(if type == "array" then . else (.sessions // .data // []) end)[] | select(.id == $s or .sessionId == $s)] | length == 1' \
        >/dev/null 2>&1 <<<"${API_BODY}"; then
        listed=yes; break
    fi
    sleep 3
done
[[ -n "${listed}" ]] || die "session ${SID} is not listed after the restart (last HTTP ${API_CODE}: ${API_BODY:0:300})"
wait_history "${SID}" "${MARKER1}" 120 \
    || die "session ${SID} lost turn 1's reply ${MARKER1} across the restart (raw: ${API_BODY:0:400})"
ok "session ${SID} listed; history still carries ${MARKER1}"

# -----------------------------------------------------------------------------
# P6 — turn 2 on the same session
# -----------------------------------------------------------------------------
log "P6 — turn 2 on the surviving session"
send_turn "${SID}" "${MARKER2}"
wait_history "${SID}" "${MARKER2}" 60 \
    || die "turn 2: history has no assistant reply ${MARKER2} (raw: ${API_BODY:0:400})"
history_has "${SID}" "${MARKER1}" || die "turn 2 landed but turn 1 (${MARKER1}) vanished from the history"
HITS2=$(kc logs deployment/"${MOCK_NAME}" 2>/dev/null | grep -c "reply=${MARKER2}" || true)
[[ "${HITS2}" -ge 1 ]] || die "turn 2 replied but the mock never saw ${MARKER2}"
ok "turn 2 replied ${MARKER2} on session ${SID}; turn 1 still in history"

log "pi-restart e2e: P0–P6 green (pi by default → sidecar → turn → restart → survive → turn)"
