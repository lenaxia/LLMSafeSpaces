#!/usr/bin/env bash
# Copyright (C) 2026 Michael Kao
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# s4-failure-journeys-e2e.sh — the five kind-backed FAILURE journeys.
# Source: the 2026-12-27 test-coverage audit (an out-of-repo working
# document, `01-matrix.md`): story S4 in its §8 closes gap 3, and the
# evidence is its §3 matrix rows 2 and 3. As of 2026-12-27 the e2e lanes
# covered only happy paths: "no refused-pod / ImagePull / OOM / CrashLoop
# e2e" (row 3), and "no 403-on-core-action" (row 2).
# Each journey drives the real stack (API → controller → kubelet →
# workspace pod → opencode → in-cluster mock upstream). Each one asserts
# the error state the USER sees: an API error body's text, a workspace
# status message or condition, or a session message's error. An HTTP
# code alone never passes a row.
#
#   J1 pod-admission-refused — the tenant-quota pod admission webhook
#      (helm webhooks.tenantQuota.maxMemoryMiPerTenant, set by the
#      nightly install) refuses the workspace pod. The user sees GET
#      /workspaces/{id}/status message "pod creation refused: …" and the
#      PodCreateFailed=True condition carrying the webhook's verdict. A
#      session open answers 422 workspace_pod_refused. It does not hang
#      for 60s and then return a bare 500 workspace_timeout. (Requires
#      the #2568 surfacing; born-red on a controller without it.)
#   J2 workspace-limit-exceeded — workspace.maxWorkspacesPerUser=1 (set
#      through the admin settings API); the user's second create answers
#      429 {"error":"workspace quota exceeded","limit":1} and the
#      user's workspace list does not grow.
#   J3 oom-mid-turn-recovery — a memory hog drives the workspace
#      container past its memory limit WHILE an async (SPA-path) turn is
#      in flight (kubelet: OOMKilled + restart). The interrupted turn
#      must be marked failed in the user's transcript (an assistant
#      error, and the session no longer busy). It must not silently
#      vanish or spin forever. The workspace must return to Active, and
#      the same session must answer a fresh turn.
#   J4 provider-5xx / provider-timeout — the mock upstream answers 503
#      on every call. After opencode's retry ladder (about 100s), the
#      turn's assistant message carries error {code:"provider_error"},
#      with the upstream's text verbatim. A provider that accepts and
#      never answers (J4b, #2585) is ended by the platform's provider
#      deadline with NO user action: the turn carries error
#      {code:"provider_timeout"} with opencode's "Timed out waiting for
#      response headers", within the deadline budget, and the session is
#      idle. The user's own way out still works (J4c): an abort before
#      the deadline ends the turn "aborted". A fresh turn then succeeds.
#   J5 cross-user-403 — user B GETs, DELETEs and opens a session on user
#      A's workspace. Every call answers 403 with "workspace access
#      denied". B's workspace list does not show A's workspace, and A's
#      workspace survives B's DELETE.
#
# Rows are independent: a failing row records its failure and the next
# row still runs. The script exits non-zero if any row failed.
# Environment: the us70-common.sh conventions (CTX, NS, PORTFWD_PORT,
# API_KEY, USER_ID, IMAGE_TAG) plus:
#   S4_ROWS            space-separated subset to run (default "J1 J2 J3 J4 J5")
#   S4_TENANT_MEM_MI   the install's webhooks.tenantQuota.maxMemoryMiPerTenant
#                      (default 32768; J1 asks for more than this)
#   S4_FIRST_TOKEN_S   the install's controller.providerDeadlines.firstTokenSeconds
#                      (default 30; J4b's deadline budget derives from it)

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# Set BEFORE sourcing: us70-common.sh assigns its own WS_BASE default, and a
# post-source ${WS_BASE:-…} would be a no-op that collides with the us70
# suite's workspace names (the first probe, run 52139174435, did exactly
# that).
WS_BASE="${WS_BASE:-e2e54000-0000-4000-8000-000000000000}"
# shellcheck source=lib/us70-common.sh
source "${SCRIPT_DIR}/lib/us70-common.sh"

# USER_ID / API_KEY keep the us70 defaults on purpose: seed_session
# upserts the shared api_keys row by id, so a distinct key here would
# rewrite another suite's credential. Every call below authenticates
# with a JWT (AUTH_TOKEN / per-user tokens), not the API key.
S4_ROWS="${S4_ROWS:-J1 J2 J3 J4 J5}"
S4_TENANT_MEM_MI="${S4_TENANT_MEM_MI:-32768}"
S4_FIRST_TOKEN_S="${S4_FIRST_TOKEN_S:-30}"
# J4b's budget: opencode 2.5.1 makes four attempts on a timed-out request
# (measured 2026-12-28: backoff about 2s, 3s, 9s), so a hung provider ends
# the turn in about 4 x firstToken + 14s. Allow 6 x firstToken + 60s for
# kind's scheduling noise; anything past that is no deadline at all.
S4_DEADLINE_BUDGET_S=$(( 6 * S4_FIRST_TOKEN_S + 60 ))
API="http://127.0.0.1:${PORTFWD_PORT}/api/v1"
MOCK_BASE="http://mock-llm-s4.${NS}.svc/v1"

failures=()
row_fail() { failures+=("$1"); warn "FAIL $1: $2"; }
want_row() { [[ " ${S4_ROWS} " == *" $1 "* ]]; }

# api METHOD PATH TOKEN [BODY] → writes the body to $RESP_BODY, echoes the code.
RESP_BODY=$(mktemp)
api() {
    local method="$1" path="$2" token="$3" body="${4:-}"
    local args=(-s -m "${API_TIMEOUT:-60}" -o "${RESP_BODY}" -w '%{http_code}' -X "${method}"
        -H "Authorization: Bearer ${token}")
    [[ -n "${body}" ]] && args+=(-H 'Content-Type: application/json' -d "${body}")
    curl "${args[@]}" "${API}${path}" 2>/dev/null || echo 000
}
body_field() { jq -r "$1 // empty" "${RESP_BODY}" 2>/dev/null || true; }
body_head() { head -c 400 "${RESP_BODY}" 2>/dev/null || true; }

# register_user NAME → echoes "<token> <user-id>" (registers on first use).
register_user() {
    local name="$1" email="$1@example.test" pw="${HARNESS_PASSWORD}" tok
    tok=$(curl -sfm 15 -X POST "${API}/auth/login" -H 'Content-Type: application/json' \
        -d "{\"email\":\"${email}\",\"password\":\"${pw}\"}" | jq -r '.token // empty' 2>/dev/null) || tok=""
    if [[ -z "${tok}" ]]; then
        curl -sm 15 -X POST "${API}/auth/register" -H 'Content-Type: application/json' \
            -d "{\"username\":\"${name}\",\"email\":\"${email}\",\"password\":\"${pw}\"}" >/dev/null || true
        tok=$(curl -sfm 15 -X POST "${API}/auth/login" -H 'Content-Type: application/json' \
            -d "{\"email\":\"${email}\",\"password\":\"${pw}\"}" | jq -r '.token // empty' 2>/dev/null) || tok=""
    fi
    [[ -n "${tok}" ]] || die "register/login of ${name} failed"
    local id
    id=$(curl -sfm 15 "${API}/auth/me" -H "Authorization: Bearer ${tok}" | jq -r '.user.id // .id // empty')
    [[ -n "${id}" ]] || die "could not resolve ${name}'s user id"
    echo "${tok} ${id}"
}

# ws_status WS → the user-visible status document (GET …/status) in $RESP_BODY.
ws_status() { API_TIMEOUT=20 api GET "/workspaces/$1/status" "${AUTH_TOKEN}" >/dev/null; }

# deploy_mock_s4 — the journeys' own in-cluster OpenAI-compatible
# upstream. The requested model id selects its behavior:
#   s4-ok      → 200, reply MOCK-TURN-OK
#   s4-5xx     → 503 {"error":{"message":"S4-UPSTREAM-503: …"}} on every call
#   s4-hang    → accepts and never answers (holds for 1h)
#   s4-slow    → streams: headers and the role chunk at once, MOCK-TURN-OK
#                after 90s (J3's in-flight window). Headers first so the
#                nightly's first-token deadline (30s) never fires on it;
#                the 90s gap sits under the stall deadline (120s).
# GET /v1/models vouches for all four (the #1575 live-catalog contract:
# without the catalog, the enricher delivers no model and the registry
# never admits one).
deploy_mock_s4() {
    kubectl --context "${CTX}" apply -f - >/dev/null <<'MOCK'
apiVersion: v1
kind: ConfigMap
metadata:
  name: mock-llm-s4-config
  namespace: llmsafespaces
data:
  serve.py: |
    import json, time
    from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
    MODELS = ["s4-ok", "s4-5xx", "s4-hang", "s4-slow"]
    def sse(marker, model):
        def chunk(delta, finish=None):
            return json.dumps({"id": "chatcmpl-s4", "object": "chat.completion.chunk",
                "created": 0, "model": model,
                "choices": [{"index": 0, "delta": delta, "finish_reason": finish}]})
        return "".join(["data: " + chunk({"role": "assistant", "content": ""}) + "\n\n",
                        "data: " + chunk({"content": marker}) + "\n\n",
                        "data: " + chunk({}, finish="stop") + "\n\n",
                        "data: [DONE]\n\n"]).encode()
    class H(BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"
        def send(self, code, body, ctype="application/json"):
            self.send_response(code)
            self.send_header("content-type", ctype)
            self.send_header("content-length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
        def do_GET(self):
            if self.path.rstrip("/").endswith("/models"):
                return self.send(200, json.dumps({"data": [{"id": m} for m in MODELS]}).encode())
            self.send(404, b"not found\n", "text/plain")
        def do_POST(self):
            n = int(self.headers.get("content-length", 0))
            raw = self.rfile.read(n)
            try:
                req = json.loads(raw)
            except Exception:
                req = {}
            model = req.get("model", "")
            print(f"S4-HIT {time.time():.0f} model={model}", flush=True)
            if model == "s4-5xx":
                return self.send(503, json.dumps({"error": {"message": "S4-UPSTREAM-503: upstream overloaded", "type": "server_error"}}).encode())
            if model == "s4-hang":
                time.sleep(3600)
                return
            if model == "s4-slow" and req.get("stream"):
                body = sse("MOCK-TURN-OK", model).split(b"\n\n", 1)
                self.send_response(200)
                self.send_header("content-type", "text/event-stream")
                self.send_header("connection", "close")
                self.end_headers()
                self.wfile.write(body[0] + b"\n\n")
                self.wfile.flush()
                time.sleep(90)
                self.wfile.write(body[1])
                self.wfile.flush()
                self.close_connection = True
                return
            if model == "s4-slow":
                time.sleep(90)
            if req.get("stream"):
                return self.send(200, sse("MOCK-TURN-OK", model), "text/event-stream")
            self.send(200, json.dumps({"id": "chatcmpl-s4", "object": "chat.completion", "created": 0, "model": model,
                "choices": [{"index": 0, "message": {"role": "assistant", "content": "MOCK-TURN-OK"}, "finish_reason": "stop"}],
                "usage": {"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}}).encode())
        def log_message(self, *a):
            pass
    ThreadingHTTPServer(("0.0.0.0", 8080), H).serve_forever()
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: mock-llm-s4
  namespace: llmsafespaces
spec:
  replicas: 1
  selector: {matchLabels: {app: mock-llm-s4}}
  template:
    metadata:
      labels:
        app: mock-llm-s4
        # Ride the relay-router egress allow (networkPolicy.allowRelayRouterEgress):
        # the only mechanism that admits sandbox traffic to an in-cluster Service.
        app.kubernetes.io/name: llmsafespaces
        app.kubernetes.io/instance: llmsafespaces
        app.kubernetes.io/component: relay-router
    spec:
      containers:
        - name: serve
          image: python:3.12-alpine
          command: ["python", "/srv/serve.py"]
          volumeMounts: [{name: cfg, mountPath: /srv}]
      volumes:
        - name: cfg
          configMap: {name: mock-llm-s4-config}
---
apiVersion: v1
kind: Service
metadata:
  name: mock-llm-s4
  namespace: llmsafespaces
spec:
  selector: {app: mock-llm-s4}
  ports: [{port: 80, targetPort: 8080}]
MOCK
    kubectl --context "${CTX}" -n "${NS}" rollout status deployment/mock-llm-s4 --timeout=180s >/dev/null \
        || die "mock-llm-s4 failed to roll out"
}

# s4_credential_setup → creates the provider credential allowlisting all
# four mock models, ONCE, in the parent shell before the rows run. The rows
# run in subshells, so a lazily cached id would be lost between rows. The
# 2nd row's re-create then answered 409 "slug already exists" (probe
# 52139174435). An existing credential from an earlier run is reused by slug.
S4_CRED=""
s4_credential_setup() {
    local code
    code=$(api POST "/provider-credentials" "${AUTH_TOKEN}" \
        "{\"name\":\"s4-mock\",\"kind\":\"openai_compatible\",\"slug\":\"s4-mock\",\"apiKey\":\"sk-s4\",\"baseURL\":\"${MOCK_BASE}\",\"modelAllowlist\":[\"s4-ok\",\"s4-5xx\",\"s4-hang\",\"s4-slow\"]}")
    if [[ "${code}" == 2* ]]; then
        S4_CRED=$(body_field '.id // .credential.id')
    elif [[ "${code}" == "409" ]]; then
        api GET "/provider-credentials" "${AUTH_TOKEN}" >/dev/null
        S4_CRED=$(jq -r '[(if type=="array" then . else (.credentials // .items // .data // []) end)[] | select(.slug=="s4-mock")][0].id // empty' "${RESP_BODY}" 2>/dev/null || true)
    else
        die "s4 credential create failed: HTTP ${code}: $(body_head)"
    fi
    [[ -n "${S4_CRED}" ]] || die "s4 credential: no id (HTTP ${code}: $(body_head))"
}
s4_credential() { echo "${S4_CRED:?s4_credential_setup must run first}"; }

# turn_ws WS [RESOURCES] → seeds an Active, mock-bound workspace for the turn rows.
turn_ws() {
    local ws="$1" res="${2:-}"
    seed_workspace "${ws}" "" "${res}"
    local code
    code=$(api POST "/provider-credentials/$(s4_credential)/bind/${ws}" "${AUTH_TOKEN}")
    [[ "${code}" == 2* ]] || die "bind s4 credential to ${ws} failed: HTTP ${code}: $(body_head)"
    wait_phase "${ws}" Active 300 || { diagnose_workspace "${ws}" || true; die "${ws} never Active"; }
    registry_admits "${ws}" "s4-mock" "s4-ok" 180 || die "${ws}: s4-mock/s4-ok never admitted by the model registry"
}

# open_session WS → echoes the platform session id.
open_session() {
    api POST "/workspaces/$1/sessions/new" "${AUTH_TOKEN}" >/dev/null
    body_field '.sessionId'
}

# send_turn WS SID MODEL OUT [TIMEOUT] → the synchronous platform send.
# Writes the body to OUT and echoes the http code.
send_turn() {
    local ws="$1" sid="$2" model="$3" out="$4" t="${5:-300}"
    curl -s -m "${t}" -o "${out}" -w '%{http_code}' -X POST \
        -H "Authorization: Bearer ${AUTH_TOKEN}" -H 'Content-Type: application/json' \
        -d "{\"parts\":[{\"type\":\"text\",\"text\":\"s4 journey turn\"}],\"model\":{\"modelID\":\"${model}\",\"providerID\":\"s4-mock\"}}" \
        "${API}/workspaces/${ws}/sessions/${sid}/message" 2>/dev/null || echo 000
}

# last_assistant_error WS SID → "<code>|<message>" of the newest assistant
# message carrying an error in the user-visible history ("" if none).
last_assistant_error() {
    API_TIMEOUT=30 api GET "/workspaces/$1/sessions/$2/message" "${AUTH_TOKEN}" >/dev/null
    jq -r '[ (if type=="array" then . else (.messages // .data // []) end)[]
             | select(.type=="assistant" and .error != null) ] | last
           | if . == null then "" else "\(.error.code // "")|\(.error.message // "")" end' \
        "${RESP_BODY}" 2>/dev/null || true
}

session_status() {
    API_TIMEOUT=20 api GET "/workspaces/$1/sessions/$2" "${AUTH_TOKEN}" >/dev/null
    body_field '.status // .session.status'
}

# ----------------------------------------------------------------------------
log "S4 failure journeys: harness setup (rows: ${S4_ROWS})"
harness_start
OWNER_A_TOKEN="${AUTH_TOKEN}"
OWNER_A_ID="${OWNER_ID}"
if want_row J3 || want_row J4; then
    deploy_mock_s4
    ok "mock-llm-s4 upstream deployed (s4-ok / s4-5xx / s4-hang / s4-slow)"
    s4_credential_setup
    ok "s4-mock provider credential ready (${S4_CRED})"
fi

# ----------------------------------------------------------------------------
# J1 — pod admission refused by the tenant-quota webhook
# ----------------------------------------------------------------------------
j1() {
    log "J1 — workspace pod refused at admission (tenant-quota webhook, ${S4_TENANT_MEM_MI}Mi/tenant)"
    if ! kubectl --context "${CTX}" get validatingwebhookconfiguration -o json 2>/dev/null \
        | jq -e '[.items[].webhooks[]?.name] | index("vpodtenantquota.llmsafespaces.dev")' >/dev/null; then
        row_fail J1 "the tenant-quota pod webhook is not installed — the lane must set webhooks.tenantQuota.maxMemoryMiPerTenant=${S4_TENANT_MEM_MI}"
        return
    fi
    local ws mem
    ws=$(ws_id 1)
    mem=$(( S4_TENANT_MEM_MI + 1024 ))
    # The webhook counts REQUESTS. Pin the limit equal to the request so
    # the 4x burst default does not trip the workspace webhook's
    # per-workspace cap first.
    seed_workspace "${ws}" "" "    memory: ${mem}Mi
    memoryLimit: ${mem}Mi"
    local cond="" msg="" i
    for i in $(seq 1 24); do   # ~120s at 5s
        ws_status "${ws}"
        msg=$(body_field '.message')
        cond=$(jq -c '[.conditions[]? | select(.type=="PodCreateFailed")][0] // empty' "${RESP_BODY}" 2>/dev/null || true)
        [[ -n "${cond}" ]] && break
        sleep 5
    done
    if [[ -z "${cond}" ]]; then
        row_fail J1 "no PodCreateFailed condition on GET /workspaces/${ws}/status within 120s (message='${msg}'). A refused pod is invisible to the user (the pre-#2568 shape: phase stuck at Creating, nothing said)"
    else
        local cstatus creason cmsg
        cstatus=$(jq -r '.status' <<<"${cond}"); creason=$(jq -r '.reason' <<<"${cond}"); cmsg=$(jq -r '.message' <<<"${cond}")
        if [[ "${cstatus}" == "True" && "${cmsg}" == *"would exceed limit ${S4_TENANT_MEM_MI}Mi"* && "${msg}" == "pod creation refused: "* ]]; then
            ok "J1: status message '${msg:0:120}…' + PodCreateFailed=True (${creason}) carrying the webhook verdict"
        else
            row_fail J1 "PodCreateFailed present but not user-legible: status=${cstatus} reason=${creason} message='${cmsg}' ws.message='${msg}'"
        fi
    fi
    # Opening a session on the refused workspace must say WHY, at once.
    local t0 code
    t0=$(date +%s)
    code=$(API_TIMEOUT=90 api POST "/workspaces/${ws}/sessions/new" "${AUTH_TOKEN}")
    local err
    err=$(body_field '.error')
    if [[ "${code}" == "422" && "${err}" == *"workspace_pod_refused"* && "${err}" == *"would exceed limit"* ]]; then
        ok "J1: sessions/new → 422 '${err:0:140}…' in $(( $(date +%s) - t0 ))s"
        (( ${#failures[@]} == 0 )) && ok "J1 PASS: the refused pod is legible on the status surface and at session open"
    else
        row_fail J1 "sessions/new on the refused workspace answered HTTP ${code} after $(( $(date +%s) - t0 ))s: '$(body_head)' — want 422 workspace_pod_refused naming the webhook verdict"
    fi
    kc delete workspace "${ws}" --ignore-not-found --wait=false >/dev/null 2>&1 || true
}

# ----------------------------------------------------------------------------
# J2 — workspace limit exceeded on create
# ----------------------------------------------------------------------------
J2_RESTORE=""
j2_restore() {
    [[ -n "${J2_RESTORE}" ]] || return 0
    curl -sm 15 -o /dev/null -X PUT -H "Authorization: Bearer ${J2_RESTORE}" -H 'Content-Type: application/json' \
        -d '{"value":0}' "${API}/admin/settings/workspace.maxWorkspacesPerUser" || true
    J2_RESTORE=""
}
j2() {
    log "J2 — workspace-limit exceeded on create (workspace.maxWorkspacesPerUser=1)"
    local admin admin_tok admin_id
    admin=$(register_user "e2e-s4-admin"); admin_id=${admin#* }
    kc exec "${PGPOD}" -- env PGPASSWORD="${PG_PWD}" psql -U llmsafespaces -d llmsafespaces -v ON_ERROR_STOP=1 \
        -c "UPDATE users SET role='admin' WHERE id='${admin_id}'" >/dev/null
    admin=$(register_user "e2e-s4-admin"); admin_tok=${admin%% *}   # re-login: the role rides the token
    local code
    code=$(api PUT "/admin/settings/workspace.maxWorkspacesPerUser" "${admin_tok}" '{"value":1}')
    if [[ "${code}" != 2* ]]; then
        row_fail J2 "admin could not set workspace.maxWorkspacesPerUser=1: HTTP ${code}: $(body_head)"
        return
    fi
    J2_RESTORE="${admin_tok}"
    # A fresh user, so earlier suites' rows don't pre-fill the quota.
    local c c_tok first second list_total
    c=$(register_user "e2e-s4-quota-$(date +%s)"); c_tok=${c%% *}
    code=$(api POST "/workspaces" "${c_tok}" '{"name":"s4-quota-first","runtime":"python:3.11","storageSize":"1Gi"}')
    first=$(body_field '.id')
    if [[ "${code}" != "201" || -z "${first}" ]]; then
        row_fail J2 "the first create under limit=1 must succeed: HTTP ${code}: $(body_head)"
        j2_restore; return
    fi
    code=$(api POST "/workspaces" "${c_tok}" '{"name":"s4-quota-second","runtime":"python:3.11","storageSize":"1Gi"}')
    local err limit
    err=$(body_field '.error'); limit=$(body_field '.limit')
    second=$(body_field '.id')
    api GET "/workspaces" "${c_tok}" >/dev/null
    list_total=$(jq -r '.pagination.total // (.items | length)' "${RESP_BODY}" 2>/dev/null || echo "?")
    if [[ "${code}" == "429" && "${err}" == "workspace quota exceeded" && "${limit}" == "1" && -z "${second}" && "${list_total}" == "1" ]]; then
        ok "J2 PASS: second create → 429 '${err}' (limit ${limit}); the user's list still shows 1 workspace"
    else
        row_fail J2 "second create under limit=1: HTTP ${code} error='${err}' limit='${limit}' id='${second}' list_total=${list_total} — want 429 'workspace quota exceeded' (limit 1), no new workspace"
    fi
    api DELETE "/workspaces/${first}" "${c_tok}" >/dev/null || true
    [[ -n "${second}" ]] && api DELETE "/workspaces/${second}" "${c_tok}" >/dev/null || true
    j2_restore
}

# ----------------------------------------------------------------------------
# J3 — OOM-kill mid-turn → recovery
# ----------------------------------------------------------------------------
j3() {
    log "J3 — the workspace container is OOM-killed mid-turn, then recovers"
    local ws sid pod
    ws=$(ws_id 3)
    turn_ws "${ws}" "    memory: 512Mi
    memoryLimit: 1Gi"
    sid=$(open_session "${ws}")
    [[ -n "${sid}" ]] || { row_fail J3 "sessions/new failed: $(body_head)"; return; }
    pod=$(pod_of "${ws}")
    local rc0
    rc0=$(kc get pod "${pod}" -o jsonpath='{.status.containerStatuses[?(@.name=="workspace")].restartCount}' 2>/dev/null || echo 0)

    # The turn in flight, on the SPA's own path: the async prompt (the
    # synchronous /message route held the sender for its whole 400s
    # client budget with no response after the OOM, in probe 52145205491).
    # s4-slow holds the provider call for 90s.
    local code
    code=$(api POST "/workspaces/${ws}/sessions/${sid}/prompt" "${AUTH_TOKEN}" \
        '{"parts":[{"type":"text","text":"s4 journey turn (to be OOM-interrupted)"}],"model":{"modelID":"s4-slow","providerID":"s4-mock"}}')
    [[ "${code}" == 2* ]] || { row_fail J3 "async prompt not accepted: HTTP ${code}: $(body_head)"; return; }
    local st="" i
    for i in $(seq 1 15); do
        st=$(session_status "${ws}" "${sid}")
        [[ "${st}" == "busy" ]] && break
        sleep 2
    done
    [[ "${st}" == "busy" ]] || warn "J3: the turn never showed busy before the OOM (status '${st}'); continuing"
    # The hog: tail buffers its whole input, so it grows until the
    # container's cgroup OOMs. On cgroup v2 kubelet sets memory.oom.group,
    # so the whole container dies, opencode included.
    kc exec "${pod}" -c workspace -- sh -c 'head -c 4G /dev/zero | tail >/dev/null' >/dev/null 2>&1 || true
    local reason=""
    for i in $(seq 1 40); do   # ~120s at 3s
        reason=$(kc get pod "${pod}" -o jsonpath='{.status.containerStatuses[?(@.name=="workspace")].lastState.terminated.reason}' 2>/dev/null || true)
        [[ "${reason}" == "OOMKilled" ]] && break
        sleep 3
    done
    if [[ "${reason}" != "OOMKilled" ]]; then
        row_fail J3 "precondition: the workspace container was not OOMKilled (lastState.terminated.reason='${reason}', restartCount was ${rc0})"
        return
    fi
    ok "J3: workspace container OOMKilled mid-turn (restartCount ${rc0} → $(kc get pod "${pod}" -o jsonpath='{.status.containerStatuses[?(@.name=="workspace")].restartCount}' 2>/dev/null))"

    if ! wait_phase "${ws}" Active 300; then
        ws_status "${ws}"
        row_fail J3 "the workspace never returned to Active after the OOM kill: status=$(body_head)"
        return
    fi

    # (a) the interrupted turn is marked failed in the user's transcript.
    # It must not stay busy forever, and it must not vanish: the newest
    # assistant message carries an error. That is what a reloaded SPA
    # renders.
    local hist=""
    for i in $(seq 1 36); do   # ~180s at 5s
        st=$(session_status "${ws}" "${sid}")
        hist=$(last_assistant_error "${ws}" "${sid}")
        [[ "${st}" != "busy" && -n "${hist}" ]] && break
        sleep 5
    done
    # Diagnostics, every run: what the user's surfaces say after the OOM.
    API_TIMEOUT=30 api GET "/workspaces/${ws}/sessions/${sid}/message" "${AUTH_TOKEN}" >/dev/null
    log "J3 diag: transcript tail: $(jq -c '[(if type=="array" then . else (.messages // .data // []) end)[] | {type, error, text: ((.text // "")[0:60]), parts: (.parts | length? // 0)}] | .[-4:]' "${RESP_BODY}" 2>/dev/null | head -c 900)"
    ws_status "${ws}"
    log "J3 diag: status: $(jq -c '{phase, message, agentHealth, supervisor, conditions: [.conditions[]? | {type, status, reason, message: ((.message // "")[0:120])}]}' "${RESP_BODY}" 2>/dev/null | head -c 1200)"
    if [[ "${st}" != "busy" && -n "${hist}" ]]; then
        ok "J3: the interrupted turn is marked failed in the transcript (error ${hist%%|*}: '${hist#*|}'); session status '${st}'"
    else
        row_fail J3 "after the OOM kill the interrupted turn is not marked failed: session status='${st}', newest assistant error='${hist}' — the user sees a turn that silently vanished or spins forever"
    fi

    # (b) recovery the user can observe: a fresh turn on the same session answers.
    local ok_turn="" t out
    out=$(mktemp)
    for t in 1 2 3 4 5 6; do
        code=$(send_turn "${ws}" "${sid}" "s4-ok" "${out}" 120)
        if [[ "${code}" == "200" ]] && grep -q MOCK-TURN-OK "${out}"; then ok_turn=1; break; fi
        sleep 15
    done
    if [[ -n "${ok_turn}" ]]; then
        ok "J3: recovered. Phase Active again and the same session answers a fresh turn (MOCK-TURN-OK)"
        (( ${#failures[@]} == 0 )) && ok "J3 PASS: OOM mid-turn surfaced to the sender, and the workspace recovered"
    else
        row_fail J3 "after the OOM kill the session never answered a fresh turn: HTTP ${code} body='$(head -c 300 "${out}")'"
    fi
    rm -f "${out}"
}

# ----------------------------------------------------------------------------
# J4 — provider 5xx / provider timeout (mock-llm-s4)
# ----------------------------------------------------------------------------
j4() {
    log "J4 — the provider fails: persistent 503, then a hung upstream"
    local ws sid out code
    ws=$(ws_id 4)
    turn_ws "${ws}"
    sid=$(open_session "${ws}")
    [[ -n "${sid}" ]] || { row_fail J4 "sessions/new failed: $(body_head)"; return; }
    out=$(mktemp)

    # J4a — persistent 5xx. opencode 2.5.1 retries the 503 on a backoff
    # ladder: about 11 attempts over about 100s, measured first-hand
    # 2026-12-27. Then it records the failure, and the platform must carry
    # it to the user.
    local t0; t0=$(date +%s)
    code=$(send_turn "${ws}" "${sid}" "s4-5xx" "${out}" 400)
    local ecode emsg
    ecode=$(jq -r '.error.code // empty' "${out}" 2>/dev/null || true)
    emsg=$(jq -r '.error.message // empty' "${out}" 2>/dev/null || true)
    if [[ -z "${ecode}" ]]; then
        # The send's own body may predate the failure record; the history is the user's transcript.
        local hist; hist=$(last_assistant_error "${ws}" "${sid}")
        ecode=${hist%%|*}; emsg=${hist#*|}
    fi
    if [[ "${ecode}" == "provider_error" && "${emsg}" == *"S4-UPSTREAM-503"* ]]; then
        ok "J4a: persistent 503 → assistant error {code:provider_error, message:'${emsg:0:100}'} after $(( $(date +%s) - t0 ))s"
    else
        row_fail J4 "J4a: persistent provider 503 did not reach the user as provider_error with the upstream text: HTTP ${code} code='${ecode}' message='${emsg}' body='$(head -c 300 "${out}")'"
    fi

    # J4b — hung provider, NO user action (#2585). The platform renders
    # the provider deadlines into the opencode provider block; opencode
    # aborts the silent request, retries it a few times, and records the
    # timeout. The user must see a typed provider_timeout on the turn,
    # within the deadline budget, and the session must be idle again.
    local st="" i hist
    t0=$(date +%s)
    ( send_turn "${ws}" "${sid}" "s4-hang" "${out}" $(( S4_DEADLINE_BUDGET_S + 60 )) >/dev/null ) &
    local sender=$!
    for i in $(seq 1 20); do
        st=$(session_status "${ws}" "${sid}")
        [[ "${st}" == "busy" || "${st}" == "running" ]] && break
        sleep 3
    done
    [[ "${st}" == "busy" || "${st}" == "running" ]] \
        || row_fail J4 "J4b: the hung turn never showed as in flight (session status '${st}')"
    while (( $(date +%s) - t0 < S4_DEADLINE_BUDGET_S )); do
        st=$(session_status "${ws}" "${sid}")
        [[ "${st}" == "idle" ]] && break
        sleep 5
    done
    local took=$(( $(date +%s) - t0 ))
    kill "${sender}" 2>/dev/null || true; wait "${sender}" 2>/dev/null || true
    hist=$(last_assistant_error "${ws}" "${sid}")
    if [[ "${st}" == "idle" && "${hist%%|*}" == "provider_timeout" && "${hist#*|}" == *"Timed out waiting for response headers"* ]]; then
        ok "J4b: the hung provider, with no user action, ends the turn as error {code:provider_timeout, message:'${hist#*|}'} after ${took}s (budget ${S4_DEADLINE_BUDGET_S}s) and the session is idle"
    else
        row_fail J4 "J4b: a hung provider was not ended by the provider deadline within ${S4_DEADLINE_BUDGET_S}s: after ${took}s session status='${st}', newest assistant error='${hist}' — want idle + {code:provider_timeout, message:'Timed out waiting for response headers'} (#2585)"
        # Leave the session usable for J4c: the user's own way out.
        api POST "/workspaces/${ws}/sessions/${sid}/abort" "${AUTH_TOKEN}" >/dev/null || true
        sleep 5
    fi

    # J4c — the user's own way out still works: abort a hung turn BEFORE
    # the deadline fires. The session must show the turn as busy, the
    # abort must end it as "aborted", and the session must recover.
    ( send_turn "${ws}" "${sid}" "s4-hang" "${out}" 600 >/dev/null ) &
    sender=$!
    for i in $(seq 1 20); do
        st=$(session_status "${ws}" "${sid}")
        [[ "${st}" == "busy" || "${st}" == "running" ]] && break
        sleep 1
    done
    if [[ "${st}" != "busy" && "${st}" != "running" ]]; then
        row_fail J4 "J4c: the hung turn never showed as in flight (session status '${st}')"
    fi
    code=$(api POST "/workspaces/${ws}/sessions/${sid}/abort" "${AUTH_TOKEN}")
    [[ "${code}" == 2* ]] || row_fail J4 "J4c: abort answered HTTP ${code}: $(body_head)"
    kill "${sender}" 2>/dev/null || true; wait "${sender}" 2>/dev/null || true
    for i in $(seq 1 30); do
        st=$(session_status "${ws}" "${sid}")
        [[ "${st}" == "idle" ]] && break
        sleep 3
    done
    hist=$(last_assistant_error "${ws}" "${sid}")
    if [[ "${st}" == "idle" && "${hist%%|*}" == "aborted" ]]; then
        ok "J4c: a hung turn aborted by the user before the deadline ends as error 'aborted' ('${hist#*|}') and the session is idle"
    else
        row_fail J4 "J4c: after abort, session status='${st}' newest assistant error='${hist}' — want idle + an 'aborted' error on the turn"
    fi
    code=$(send_turn "${ws}" "${sid}" "s4-ok" "${out}" 120)
    if [[ "${code}" == "200" ]] && grep -q MOCK-TURN-OK "${out}"; then
        ok "J4: after both provider failures the same session answers a fresh turn"
        (( ${#failures[@]} == 0 )) && ok "J4 PASS: provider 5xx reached the user as provider_error, a hung provider was ended by the deadline as provider_timeout, the user's abort still works, and the session recovered"
    else
        row_fail J4 "J4: the session did not recover after the provider failures: HTTP ${code} body='$(head -c 300 "${out}")'"
    fi
    rm -f "${out}"
}

# ----------------------------------------------------------------------------
# J5 — 403 on a cross-user workspace action
# ----------------------------------------------------------------------------
j5() {
    log "J5 — user B acts on user A's workspace"
    local code a_ws b b_tok
    code=$(api POST "/workspaces" "${OWNER_A_TOKEN}" '{"name":"s4-owned-by-a","runtime":"python:3.11","storageSize":"1Gi"}')
    a_ws=$(body_field '.id')
    [[ "${code}" == "201" && -n "${a_ws}" ]] || { row_fail J5 "user A's create failed: HTTP ${code}: $(body_head)"; return; }
    b=$(register_user "e2e-s4-intruder"); b_tok=${b%% *}

    local method path err all_ok=1
    for spec in "GET /workspaces/${a_ws}" "DELETE /workspaces/${a_ws}" "POST /workspaces/${a_ws}/sessions/new" "GET /workspaces/${a_ws}/status"; do
        method=${spec%% *}; path=${spec#* }
        code=$(api "${method}" "${path}" "${b_tok}")
        err=$(body_field '.error')
        if [[ "${code}" == "403" && "${err}" == *"workspace access denied"* ]]; then
            ok "J5: B ${method} ${path} → 403 '${err:0:60}…'"
        else
            all_ok=""
            row_fail J5 "B ${method} ${path}: HTTP ${code} error='${err}' — want 403 'workspace access denied'"
        fi
    done
    api GET "/workspaces" "${b_tok}" >/dev/null
    if jq -e --arg id "${a_ws}" '[.items[]? | select(.id == $id)] | length > 0' "${RESP_BODY}" >/dev/null 2>&1; then
        all_ok=""; row_fail J5 "A's workspace ${a_ws} is visible in B's workspace list"
    fi
    code=$(api GET "/workspaces/${a_ws}" "${OWNER_A_TOKEN}")
    if [[ "${code}" == "200" && "$(body_field '.id')" == "${a_ws}" ]]; then
        ok "J5: A's workspace survived B's DELETE (A still reads it)"
    else
        all_ok=""; row_fail J5 "after B's DELETE, A's GET answered HTTP ${code}: $(body_head)"
    fi
    [[ -n "${all_ok}" ]] && ok "J5 PASS: every cross-user action refused with 'workspace access denied'; nothing leaked or changed"
    api DELETE "/workspaces/${a_ws}" "${OWNER_A_TOKEN}" >/dev/null || true
}

trap 'j2_restore; cleanup' EXIT
for row in J1 J2 J3 J4 J5; do
    want_row "${row}" || continue
    # Each row runs in a subshell: a die inside a row aborts only that row,
    # and later rows still run. The subshell starts with an empty failure
    # list and exits non-zero if the row recorded any failure. J2's
    # instance-setting restore rides the subshell's own EXIT trap.
    if ! ( failures=(); trap 'j2_restore' EXIT; "${row,,}"; (( ${#failures[@]} == 0 )) ); then
        failures+=("${row}")
    fi
done

if (( ${#failures[@]} > 0 )); then
    printf '%s\n' "S4 failure journeys: ${#failures[@]} failing row(s): ${failures[*]}" >&2
    exit 1
fi
ok "S4 failure journeys: all rows passed (${S4_ROWS})"
