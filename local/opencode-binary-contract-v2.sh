#!/usr/bin/env bash
# opencode-binary-contract-v2.sh — the 2.x variant of the behavioral
# bump-gate (opencode 1.18.35 → 2.4.5 port, #2234). Run against every 2.x
# candidate binary BEFORE any pin bump merges — the 1.x contract
# (opencode-binary-contract.sh) stays the gate for 1.18.x binaries; this
# script gates the 2.x line the same way: execution behavior, not shapes.
#
# Usage: OPENCODE_BIN=/path/to/opencode ./local/opencode-binary-contract-v2.sh
#
# Requires: the candidate binary, curl, python3. jq NOT required.
#
# Checks (fail = do not bump):
#   C1  Generation: GET /api/info answers JSON {version} — an HTML body
#       fails (the 1.x catch-all serves the web-app shell here with 200:
#       version detection must never key off status codes — the
#       silent-200 trap, spike §1)
#   C2  The dead-V1 trap IS the documented shape: GET /session → 200
#       text/html (SPA catch-all); POST /session → 405. Asserted so a
#       "route works!" misreading is impossible.
#   C3  V2 prompt route + flat body: POST {} → 400 InvalidRequestError
#   C4  Model.Ref: {model:{}} → 400 naming ["model"]["id"]; the full
#       {id, providerID} ref → 204 (the capabilities.go probe contract)
#   C5  Inbox admission: create session → {data:{id: ses_}}; prompt
#       {text} → 200 inbox item {data:{id: msg_, type:"user"}} —
#       admission is observable even when the turn dies at model-resolve
#       (the defect-class trigger, same posture as the 1.x B4); the
#       idempotent re-POST (same msg_ id) returns the SAME item;
#       cross-session id reuse → 409
#   C6  Durable event log: per-aggregate seq strictly monotonic over the
#       live /api/event stream; session.inbox.enqueued carries the
#       inboxID; the turn's death is outcome-typed
#       (session.execution.failed)
#   C7  Busy truth: GET /api/session/active → 200 {data: map} (presence
#       semantics — only running sessions appear)
set -euo pipefail

OPENCODE_BIN="${OPENCODE_BIN:-opencode}"
PORT="${PORT:-40961}"
BASE="http://127.0.0.1:${PORT}"
PW="contract-v2-probe-password"
WORK="$(mktemp -d)"
FAIL=0
SSE_PID=""

log() { printf '[contract-v2] %s\n' "$*"; }
die() { printf '[contract-v2] FAIL: %s\n' "$*" >&2; FAIL=1; }
ok()  { printf '[contract-v2] ok: %s\n' "$*"; }

cleanup() {
    [[ -n "${SSE_PID:-}" ]] && kill "${SSE_PID}" 2>/dev/null || true
    [[ -n "${SRV_PID:-}" ]] && kill "${SRV_PID}" 2>/dev/null || true
    rm -rf "${WORK}" 2>/dev/null || true
}
trap cleanup EXIT

# ---- start candidate (fully isolated state; the 1.x script's discipline) ----
export HOME="${WORK}/home"
export XDG_DATA_HOME="${HOME}/.local/share"
export XDG_STATE_HOME="${HOME}/.local/state"
export XDG_CACHE_HOME="${HOME}/.cache"
mkdir -p "${XDG_DATA_HOME}"
cd "${WORK}"
OPENCODE_SERVER_PASSWORD="${PW}" "${OPENCODE_BIN}" serve --hostname 127.0.0.1 --port "${PORT}" >"${WORK}/serve.log" 2>&1 </dev/null &
SRV_PID=$!
# Readiness via the GENERATION route — never GET /session (it 200s
# forever on 2.x with the SPA shell; the 1.x script's readiness poll is
# exactly the trap this variant removes).
for i in $(seq 1 40); do
    curl -sf -m 2 -u "opencode:${PW}" "${BASE}/api/info" >/dev/null 2>&1 && break
    sleep 0.5
done

auth=(-u "opencode:${PW}" -H 'content-type: application/json')

# ---- C1: generation probe ----
C1_CODE=$(curl -s -o "${WORK}/info.json" -w '%{http_code}' "${auth[@]}" "${BASE}/api/info" || true)
if [[ "${C1_CODE}" == "200" ]] && python3 -c '
import json,sys
d=json.load(open(sys.argv[1]))
assert isinstance(d.get("version"), str) and d["version"]
' "${WORK}/info.json" 2>/dev/null; then
    ok "C1 /api/info answers JSON with a version ($(python3 -c 'import json; print(json.load(open("'"${WORK}"'/info.json"))["version"])' 2>/dev/null))"
else
    die "C1 /api/info is not JSON-with-version (code ${C1_CODE}: $(head -c 120 "${WORK}/info.json")) — not a 2.x HttpApi server, or the HTML catch-all won"
fi

# ---- C2: the dead-V1 trap, asserted as the documented shape ----
V1G_CODE=$(curl -s -o "${WORK}/v1g.body" -w '%{http_code}' "${auth[@]}" "${BASE}/session" || true)
V1G_TYPE=$(curl -s -o /dev/null -w '%{content_type}' "${auth[@]}" "${BASE}/session" || true)
if [[ "${V1G_CODE}" == "200" && "${V1G_TYPE}" == text/html* ]]; then
    ok "C2 GET /session → 200 text/html (the SPA catch-all — silent-200 trap documented)"
else
    die "C2 GET /session → ${V1G_CODE} ${V1G_TYPE} (expected the 200+HTML trap shape)"
fi
V1P_CODE=$(curl -s -o /dev/null -w '%{http_code}' "${auth[@]}" -X POST -d '{}' "${BASE}/session" || true)
[[ "${V1P_CODE}" == "405" ]] && ok "C2 POST /session → 405 (V1 write routes dead)" \
    || die "C2 POST /session → ${V1P_CODE} (expected 405)"

# ---- C3: prompt route + flat body via validation probe ----
P_CODE=$(curl -s -o "${WORK}/p.json" -w '%{http_code}' "${auth[@]}" -X POST -d '{}' "${BASE}/api/session/00000000000000000000000000/prompt" || true)
if [[ "${P_CODE}" == "400" ]] && grep -q InvalidRequestError "${WORK}/p.json"; then
    ok "C3 V2 prompt route present (400 InvalidRequestError on empty body)"
else
    die "C3 prompt route missing (code ${P_CODE}: $(head -c 120 "${WORK}/p.json"))"
fi

# ---- C5 (session lifecycle, before the model probe sets the defect trigger) ----
CREATE=$(curl -s "${auth[@]}" -X POST -d '{"title":"contract-v2"}' "${BASE}/api/session")
SID=$(printf '%s' "${CREATE}" | python3 -c 'import json,sys; print(json.load(sys.stdin)["data"]["id"])' 2>/dev/null || true)
if [[ "${SID}" == ses_* ]]; then
    ok "C5 session created (${SID})"
else
    die "C5 session create did not return a ses_ id: $(printf '%s' "${CREATE}" | head -c 120)"
fi
SID2=$(curl -s "${auth[@]}" -X POST -d '{"title":"contract-v2-b"}' "${BASE}/api/session" | python3 -c 'import json,sys; print(json.load(sys.stdin)["data"]["id"])' 2>/dev/null || true)

# ---- C4: Model.Ref shape ----
M_CODE=$(curl -s -o "${WORK}/m.json" -w '%{http_code}' "${auth[@]}" -X POST -d '{"model":{}}' "${BASE}/api/session/${SID}/model" || true)
if [[ "${M_CODE}" == "400" ]] && grep -q '\[\\"id\\"\]' "${WORK}/m.json"; then
    ok "C4 Model.Ref requires {id, providerID}"
else
    die "C4 model probe indeterminate (code ${M_CODE}: $(head -c 120 "${WORK}/m.json"))"
fi
M204=$(curl -s -o /dev/null -w '%{http_code}' "${auth[@]}" -X POST -d '{"model":{"id":"contract-bogus","providerID":"nonexistent"}}' "${BASE}/api/session/${SID}/model" || true)
[[ "${M204}" == "204" ]] && ok "C4 full Model.Ref accepted (204) — the defect-class trigger is set" \
    || die "C4 model set returned ${M204} (expected 204)"

# ---- C6 setup: SSE listener BEFORE any prompt (session.created too) ----
curl -sN -m 60 -u "opencode:${PW}" "${BASE}/api/event" >"${WORK}/sse.txt" 2>/dev/null &
SSE_PID=$!
sleep 1

# ---- C5: inbox admission (turn will die at model-resolve: defect class) ----
IDEM_ID="msg_contractv2idemprobe000001"
ADM=$(curl -s -m 15 -o "${WORK}/adm.json" -w '%{http_code}' "${auth[@]}" -X POST \
    -d '{"id":"'"${IDEM_ID}"'","text":"contract v2 idle admit","delivery":"queue"}' "${BASE}/api/session/${SID}/prompt" || true)
INBOX_ID=$(printf '%s' "$(cat "${WORK}/adm.json")" | python3 -c 'import json,sys; print(json.load(sys.stdin)["data"]["id"])' 2>/dev/null || true)
if [[ "${ADM}" == "200" && "${INBOX_ID}" == msg_* ]]; then
    ok "C5 prompt admitted → inbox item ${INBOX_ID} (type $(printf '%s' "$(cat "${WORK}/adm.json")" | python3 -c 'import json,sys; print(json.load(sys.stdin)["data"]["type"])' 2>/dev/null))"
else
    die "C5 prompt admission failed (code ${ADM}: $(head -c 120 "${WORK}/adm.json"))"
fi

# idempotent re-POST → the SAME item
ADM2=$(curl -s -m 15 -o "${WORK}/adm2.json" -w '%{http_code}' "${auth[@]}" -X POST \
    -d '{"id":"'"${IDEM_ID}"'","text":"contract v2 idle admit","delivery":"queue"}' "${BASE}/api/session/${SID}/prompt" || true)
INBOX_ID2=$(printf '%s' "$(cat "${WORK}/adm2.json")" | python3 -c 'import json,sys; print(json.load(sys.stdin)["data"]["id"])' 2>/dev/null || true)
if [[ "${ADM2}" == "200" && "${INBOX_ID2}" == "${INBOX_ID}" ]]; then
    ok "C5 idempotent re-POST returns the original item"
else
    die "C5 idempotency broken: ${INBOX_ID2} != ${INBOX_ID} (code ${ADM2})"
fi

# cross-session reuse → 409
X409=$(curl -s -o "${WORK}/x409.json" -w '%{http_code}' "${auth[@]}" -X POST \
    -d '{"id":"'"${IDEM_ID}"'","text":"cross"}' "${BASE}/api/session/${SID2}/prompt" || true)
[[ "${X409}" == "409" ]] && ok "C5 cross-session id reuse → 409" \
    || die "C5 cross-session reuse → ${X409}: $(head -c 120 "${WORK}/x409.json")"

# ---- C7: busy truth (the turn may already have died; shape is the gate) ----
A_CODE=$(curl -s -o "${WORK}/active.json" -w '%{http_code}' "${auth[@]}" "${BASE}/api/session/active" || true)
if [[ "${A_CODE}" == "200" ]] && python3 -c '
import json,sys
d=json.load(open(sys.argv[1]))
assert isinstance(d.get("data"), dict)
' "${WORK}/active.json" 2>/dev/null; then
    ok "C7 active map answers {data: map} (presence semantics)"
else
    die "C7 active map malformed (code ${A_CODE}: $(head -c 120 "${WORK}/active.json"))"
fi

# ---- C6: durable event envelope over the live stream ----
sleep 6   # let the admission + defect-class death land
kill "${SSE_PID}" 2>/dev/null || true
python3 - "${WORK}/sse.txt" "${INBOX_ID}" <<'PYEOF'
import json, sys
path, inbox_id = sys.argv[1], sys.argv[2]
seqs = {}
enqueued_id = None
execution_failed = False
for line in open(path):
    if not line.startswith("data: "):
        continue
    try:
        d = json.loads(line[6:])
    except Exception:
        continue
    dur = d.get("durable")
    if dur:
        agg, seq = dur["aggregateID"], dur["seq"]
        seqs.setdefault(agg, []).append(seq)
    ty = d.get("type")
    if ty == "session.inbox.enqueued" and d.get("data", {}).get("inboxID") == inbox_id:
        enqueued_id = d["data"]["inboxID"]
    if ty == "session.execution.failed":
        execution_failed = True
problems = []
for agg, s in seqs.items():
    if s != sorted(s) or len(set(s)) != len(s):
        problems.append(f"seq not strictly monotonic for {agg}: {s}")
if enqueued_id is None:
    problems.append("session.inbox.enqueued not observed for the admitted inboxID")
if not execution_failed:
    problems.append("session.execution.failed not observed — the defect-class death must be outcome-typed")
if problems:
    print("[contract-v2] FAIL: C6 " + "; ".join(problems), file=sys.stderr)
    sys.exit(1)
print(f"[contract-v2] ok: C6 durable envelope: {sum(len(s) for s in seqs.values())} durable events, seq monotonic, enqueued carries inboxID, death is outcome-typed")
PYEOF
[[ $? -eq 0 ]] || FAIL=1

if [[ "${FAIL}" -ne 0 ]]; then
    log "RESULT: FAIL — do NOT bump; see failures above"
    exit 1
fi
log "RESULT: PASS — the 2.x behavioral contract holds for this binary"
