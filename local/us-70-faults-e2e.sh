#!/usr/bin/env bash
# Epic 70 US-70.0 — fault/partition/corruption/token/chaos e2e rows.
#
# Runs on the US-70.0 delivery pool (.github/workflows/us-70-delivery-pool.yml)
# which installs SEAM-INERT and arms the fault seam AFTER the delivery suite
# (kubectl set env deployment/llmsafespaces-api
#  LLMSAFESPACES_FAULT_INJECTION=COUNT:METHOD:PATH_PREFIX, e.g.
#  8:POST:/internal/v1/pod-bootstrap + rollout — the env is read once per
# process, so the rollout arms a fresh API process) and provisions runsc.
# Shared helpers + the env contract live in lib/us70-common.sh. Rows:
#
#   F1   — API 500s at boot (AC-8): fault-injected pod-bootstrap failures
#          never block boot; after the count exhausts, the autopush heal
#          (UserCredsPresent=false → autopush → reload-secrets) converges
#          full env delivery with no manual reload. Skipped loudly when the
#          deploy lacks the fault env (probe sees no 500s) — never a silent
#          pass.
#   F2   — partition at resume (W5): suspend, scale the API to 0, resume via
#          the API-independent kubectl patch; the sessionless boot comes up
#          degraded (env var ABSENT); API restore + port-forward
#          re-establish → autopush converges the env.
#   F3   — key-row corruption (AC-9 degrade half): corrupted user_keys.
#          wrapped_dek → sessionless degrade + the #1114 loud-degrade audit
#          row (secret_audit_log action pod_bootstrap_dek_failed); exact-byte
#          restore → converge.
#   F4   — SA-token rows (kubectl-minted tokens — the real TokenReview path
#          server-side; audience llmsafespace-api + SA-name binding checks
#          in api/internal/handlers/pod_bootstrap.go (audience, SA binding, exp) apply to
#          minted tokens exactly as to projected ones):
#          (a) tampered mint → exactly 401, untampered mint control → NOT
#              401; (b) expired mint (sleep past the JWT's OWN .exp,
#              bounded ≤~3700s) → exactly 401, fresh mint → NOT 401. The
#              pod-side per-call fresh read is proven by every converge row
#          (each resume re-bootstraps); no pod-volume exec (agentd is
#          FROM-scratch — no cat) and no sidecar/single-container asymmetry.
#   F5   — chaos kills: (a) agentd sidecar container killed via crictl on
#          the kind node (FROM-scratch image has no kill binary; PID-1
#          SIGKILL from inside the pid-namespace is dropped) → restart +
#          converge; (b) pod-delete mid-bind → recreate + converge.
#
# Environment (beyond lib/us70-common.sh):
#   FAULT_COUNT    - expected fault-rule count (default 8, F1-sized: probe 1
#                    + boot retries 3 + divergent-pod slack 2 + heal burns 2 —
#                    at 16/24 the heal could not exhaust the budget and
#                    converge inside F1's 300s window, run 34549292454); the
#                    workflow's arming step sets LLMSAFESPACES_FAULT_INJECTION
#                    from the SAME number (workflow env FAULT_COUNT) — one
#                    source.
#   WS_BASE        - distinct UUID workspace base (default e2e5f000-…; the
#                    names are 36-char UUIDs == workspaces.id, exactly
#                    fitting secret_audit_log.workspace_id varchar(36)
set -Eeuo pipefail

SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
source "$SCRIPT_DIR/lib/us70-common.sh"

export FAULT_COUNT="${FAULT_COUNT:-8}"
WS_BASE="${WS_BASE:-e2e5f000-0000-4000-8000-000000000000}"

PASS=0
SKIP=0
declare -a SKIPPED_ROWS=()

skip_row() { # row msg...
    local row="$1"; shift
    warn "SKIPPED ${row}: $*"
    SKIP=$((SKIP + 1))
    SKIPPED_ROWS+=("${row}")
}

psql_q() { # -Atc query (or -c for effect-only) via the postgres pod
    kc exec "${PGPOD}" -- env PGPASSWORD="${PG_PWD}" \
        psql -U llmsafespaces -d llmsafespaces "$@"
}

# reconnect_api — the port-forward died when the API scaled to 0; after the
# rollout completes, re-establish it and wait for /livez.
reconnect_api() {
    if [[ -n "${PF_PID:-}" ]]; then
        kill "${PF_PID}" 2>/dev/null || true
        wait "${PF_PID}" 2>/dev/null || true
        PF_PID=""
    fi
    kc -n "${NS}" port-forward svc/llmsafespaces-api "${PORTFWD_PORT}:8080" >/dev/null 2>&1 &
    PF_PID=$!
    local i
    for i in $(seq 1 30); do
        curl -sfm 2 "http://127.0.0.1:${PORTFWD_PORT}/livez" >/dev/null 2>&1 && return 0
        sleep 2
    done
    die "reconnect_api: API /livez unreachable after restore"
}

# probe_seam arm_count — detects the fault seam through whatever forward
# is currently pinned, RE-ESTABLISHING the forward between failed rounds
# (r11: `kubectl port-forward svc/…` pins ONE pod at establishment; if it
# resolves to the terminating pre-arm pod, /livez passes (livez ignores
# the fault env) but every probe returns 401-while-alive → 000-on-reap —
# no probe can ever see a 500 through it. Only a fresh forward can reach
# the armed pod). Rounds: probe loop (2s settle between tries — spacing
# probes in time; a pinned tunnel re-resolves nothing per connection,
# the ROUND BOUNDARY's reconnect does the re-resolution) → on miss,
# reconnect_api (fresh pod resolution) → repeat. Bounded by rounds ×
# tries; the first 500 breaks out burning exactly one fault.
probe_seam() {
    local arm="$1" _round _i _code
    for _round in 1 2 3 4 5; do
        for _i in $(seq 1 "${arm}"); do
            (( _i > 1 || _round > 1 )) && sleep 2
            _code=$(curl -sm 10 -o /dev/null -w '%{http_code}' -X POST \
                -H 'Content-Type: application/json' -d '{"workspaceID":"fault-probe"}' \
                "http://127.0.0.1:${PORTFWD_PORT}/internal/v1/pod-bootstrap" || true)
            if [[ "${_code}" == "500" ]]; then
                return 0
            fi
        done
    (( _round == 5 )) && return 1
    # Seam not visible through this forward: re-resolve before the next
    # round (the pinned pod may be the terminating pre-arm one). Skipped
    # on the final round's way out — the skip path must not convert into
    # a die via reconnect_api's /livez gate.
    reconnect_api
    done
}

# wait_env_absent ws VAR timeout_s — poll until the child environ is
# non-empty (agent spawned) and assert VAR never appears in it.
wait_env_absent() {
    local ws="$1" var="$2" timeout_s="$3" i env
    for ((i = 0; i < timeout_s; i += 3)); do
        env=$(agent_environ "${ws}")
        if [[ -n "${env}" ]]; then
            if [[ "${env}" == *"${var}"* ]]; then
                return 1
            fi
            return 0
        fi
        sleep 3
    done
    warn "wait_env_absent ${ws}: child environ never became readable"
    return 1
}

# wait_env_present ws VAR timeout_s — poll for VAR in the child environ.
wait_env_present() {
    local ws="$1" var="$2" timeout_s="$3" i
    for ((i = 0; i < timeout_s; i += 3)); do
        if env_in_child "${ws}" "${var}"; then
            return 0
        fi
        sleep 3
    done
    return 1
}

suspend_ws() { # ws — API suspend + wait Suspended
    local ws="$1"
    curl -sfm 10 -X POST -H "Authorization: Bearer ${API_KEY}" \
        "http://127.0.0.1:${PORTFWD_PORT}/api/v1/workspaces/${ws}/suspend" >/dev/null \
        || die "suspend ${ws} call failed"
    wait_phase "${ws}" Suspended 180 || die "${ws} never Suspended"
}

activate_ws() { # ws — API activate + wait Active
    local ws="$1"
    curl -sfm 30 -X POST -H "Authorization: Bearer ${API_KEY}" \
        "http://127.0.0.1:${PORTFWD_PORT}/api/v1/workspaces/${ws}/activate" >/dev/null \
        || die "activate ${ws} call failed"
    wait_phase "${ws}" Active 240 || die "${ws} never re-Active after resume"
}

total_start=$(date +%s%3N)
harness_start

# The arm step rolls the API deployment to inject the fault seam BEFORE
# this script starts (sequential workflow steps). harness_start then
# establishes the svc port-forward inside the rollout-complete →
# old-pod-reap overlap window: the forward resolves to the DYING pod and
# is pinned there for this script's lifetime (run 34618847909: rollout
# at 16:34:39, F1's probe at 16:34:40 hit the dead pod and skipped the
# row). Re-establish the forward after the reap window settles — the
# same dance F2/F6 do after their own rollouts; idempotent.
reconnect_api

# -----------------------------------------------------------------------------
# F1 — API 500s at boot (AC-8): never-block-boot + autopush heal
# -----------------------------------------------------------------------------
log "F1 — fault-injected pod-bootstrap 500s → boot never blocked, autopush heals"

# Probe the fault seam first: with rule ${FAULT_COUNT}:POST:/internal/v1/
# pod-bootstrap the first matching POSTs return 500 BEFORE auth (no bearer
# needed). An inert API (no LLMSAFESPACES_FAULT_INJECTION at process start)
# answers 401 to the unauthenticated probe — that means the row can't
# exercise the seam, so it skips loudly (exit-tracked like the gVisor
# gate), never silently passes.
# r10/r11 (main run 34711974833): the arm rollout completed 0.02s before
# this script started; the forward was pinned to the TERMINATING env-less
# pod (readiness and /livez outlive the rollout marker; the 660s
# termination grace means no probe through THAT forward can ever see a
# 500). probe_seam alternates probing and FORWARD RE-ESTABLISHMENT until
# the armed pod is reached — the settle alone (r10 draft) could not.
FAULT_SEEN=0
if probe_seam "${FAULT_COUNT}"; then
    FAULT_SEEN=1
fi
if (( FAULT_SEEN == 0 )); then
    skip_row "F1" "deploy lacks the fault seam (LLMSAFESPACES_FAULT_INJECTION unset on the API process — probe never saw a 500); AC-8 needs the pool's armed deploy"
else
    ok "fault seam active (probe_seam; ≈$((FAULT_COUNT - 1)) remaining for the pod's bootstraps — stale-forward probes never burn the armed pod's budget)"

    WS1=$(ws_id 1)
    log "F1: seed workspace ${WS1} + bind env-secret before boot"
    seed_workspace "${WS1}"
    bind_env "${WS1}" "SD_F1" "fault-f1-value"

    wait_phase "${WS1}" Active 240 || die "F1: workspace never Active despite failed bootstraps (never-block-boot violated)"

    # M8: sample the degrade window ONCE — bootstrap 500s mean the pod
    # boots sessionless, so the bound env var must be ABSENT here (the
    # window is real and observed). Race guard: if autopush already healed
    # between Active and this sample, log it and continue (do NOT die) —
    # the deterministic asserts are the convergence below plus F2's burn
    # loop.
    if env_in_child "${WS1}" "SD_F1=fault-f1-value"; then
        warn "F1: degrade window closed early (SD_F1 already present at sample time) — heal raced the sample; continuing"
    else
        ok "F1: degrade-window sample: SD_F1 absent from child env while seam faults exhaust (sessionless boot observed)"
    fi
    # Count-exhaustion leg: exercised by F2's burn loop below — the
    # bootstrap client's retry (#1300 Fix B) absorbs transient faults
    # itself; sustained faults fall through to autopush, which remains
    # the guaranteed heal path.

    if secrets_converged "${WS1}" 300 && wait_env_present "${WS1}" "SD_F1=fault-f1-value" 300; then
        ok "F1 PASS: Active through faulted bootstraps, autopush healed env (SD_F1 present, spawnedRev converged)"
        PASS=$((PASS + 1))
    else
        die "F1 FAIL: autopush heal did not converge env delivery within 300s"
    fi
fi

# -----------------------------------------------------------------------------
# F6 — faulted bootstrap → registry convergence (the #1300 end-to-end path)
#
# F1 pins env delivery through faulted bootstraps; F6 pins the MODEL
# REGISTRY — the layer #1300 broke. A workspace booting while the seam
# fires gets a degraded (empty) credential batch (retries exhausted or
# straddled), boots sessionless, then the heal path (autopush +
# reconcile re-push) re-delivers the batch → materialize re-writes
# agent-config → the supervisor's config watcher restarts opencode so
# the registry rebuilds (Fix C) → the credential-backed model must
# appear in GET /api/model (model.available()). Asserting on
# /config/providers here would repeat #1300's blind spot — that view
# goes green as soon as the file lands, registry or not.
#
# Budget note: the bootstrap retry burns up to 3 faults per faulted
# first boot (3× the pre-#1300 rate) — F1's FAULT_COUNT (8) is sized to
# F1's own burn alone; F6 re-arms its own seam below.
# -----------------------------------------------------------------------------
log "F6 — faulted bootstrap → heal → model REGISTRY converges (#1300 path)"

# F6 re-arms its OWN seam (r21 follow-up): the count budget is shared
# across rows, and F1's autopush heal loop legitimately burns one fault
# per reconcile re-pull while faulted — at FAULT_COUNT=16 AND 24 the
# seam was inert by F6's turn (runs 34276744182, 34284549387). A fresh
# small arm (probe 1 + faulted-boot retries 3 + slack 2) makes F6
# deterministic instead of budget-lottery. Same mechanism as the arm
# step: env change → API rollout → fresh process with a full budget.
# The live catalog F6's stub binds against (#1575: the enricher delivers
# the model only when {baseURL}/models vouches for it — the pre-#1575
# unreachable 127.0.0.1:9 stub left the registry permanently empty, the
# same dead-row class the 2026-12-25 nightly triage fixed in AC-1b).
# Deployed BEFORE the seam re-arm so its rollout never eats the arm's
# timing budget.
deploy_mock_llm
ok "F6: mock-llm live catalog deployed (vouches f6-model-1)"

F6_ARM="6:POST:/internal/v1/pod-bootstrap"
kc set env deployment/llmsafespaces-api LLMSAFESPACES_FAULT_INJECTION="${F6_ARM}" >/dev/null
kc rollout status deployment/llmsafespaces-api --timeout=300s >/dev/null \
    || die "F6: seam re-arm rollout failed"
# The rollout replaced the API pod the port-forward was pinned to —
# re-establish it (reconnect_api, the same dance F2 uses after scale-0)
# or every subsequent API call dies with HTTP 000.
reconnect_api
ok "F6: seam re-armed (${F6_ARM}) + API forward re-established"

FAULT_SEEN6=0
if probe_seam 6; then
    FAULT_SEEN6=1
fi

CRED6=$(create_stub_credential "f6-stub" "f6-model-1" "http://mock-llm.${NS}.svc/v1")
ok "F6: stub credential created (${CRED6})"

WS6=$(ws_id 6)
seed_workspace "${WS6}"
BIND6=$(curl -sm 30 -o /dev/null -w '%{http_code}' -X POST \
    -H "Authorization: Bearer ${AUTH_TOKEN}" \
    "http://127.0.0.1:${PORTFWD_PORT}/api/v1/provider-credentials/${CRED6}/bind/${WS6}")
[[ "${BIND6}" == 2* ]] || die "F6: credential bind failed: HTTP ${BIND6}"

if (( FAULT_SEEN6 == 0 )); then
    # r3 review: a warn would let the fault row silently degrade to the
    # unfaulted path. skip_row records it in the exit tracker instead —
    # the fault-path guarantee is only claimed when the seam fired.
    skip_row "F6" "seam inert even after the dedicated re-arm — the boot consumed all 6 faults without F6's probe seeing one (timing); end-state convergence covered by AC-1c"
else
    ok "F6: seam still active (probe_seam) — this boot is faulted"

    wait_phase "${WS6}" Active 300 || die "F6: workspace never Active (never-block-boot violated with retries armed)"

    # Soft evidence: the retry actually firing shows in the sidecar's boot
    # stderr. Non-deterministic (depends on whether this boot straddled the
    # remaining fault budget) — observed, never gating.
    POD6=$(pod_of "${WS6}")
    if [[ -n "${POD6}" ]] && kc logs "${POD6}" -c agentd 2>/dev/null | grep -q 'bootstrap: fetch attempt'; then
        ok "F6: retry observed in sidecar boot logs (bootstrap: fetch attempt)"
    fi

    # The end-state contract: registry admission via the truthful endpoint,
    # through heal + watcher restart + opencode boot. Generous budget: the
    # reconcile re-push interval + materialize + one opencode restart.
    if registry_admits "${WS6}" "f6-stub" "f6-model-1" 360; then
        ok "F6 PASS: f6-stub/f6-model-1 admitted by the registry after a faulted boot + heal (#1300 path closed)"
        PASS=$((PASS + 1))
    else
        die "F6 FAIL: model never reached the registry within 360s of Active — the #1300 failure mode through the fault path"
    fi
fi

# -----------------------------------------------------------------------------
# F7 — credential_reload rev gate (the 2026-10-01 restart storm) at pod
# level, asserting ONLY what each process can observe:
#   (a) SUPPRESSION: a same-rev credential_restart driven over the real
#       control socket (in-pod python3 in the workspace container — the
#       socket is loopback-by-contract) answers {restarted:false,
#       in_progress:false} and leaves the supervisor's child pid alone.
#       Both facts come from the socket itself — the supervisor's own
#       counters live in a process with no HTTP surface, so scraped-side
#       suppression assertions are unsatisfiable by construction (r3
#       review finding; asserting them was a red-in-waiting).
#   (b) COUNTED RESTART: a sidecar-INITIATED restart (new env value →
#       controller push → reload handler → socketReloadProc) is recorded
#       by the sidecar in the registry the PodMonitor scrapes —
#       workspace_restarts_total{reason="credential_reload"} moves and
#       the new value reaches the child.
# -----------------------------------------------------------------------------
log "F7 — credential_reload rev gate: same-rev suppressed (socket-verifiable), new-rev restart counted (sidecar-verifiable)"

WS7=$(ws_id 7)
seed_workspace "${WS7}"
bind_env "${WS7}" "SD_F7" "gate-f7-value"
wait_phase "${WS7}" Active 240 || die "F7: workspace never Active"
secrets_converged "${WS7}" 120 || die "F7: pre-probe secretsDelivery unhealthy"
if ! env_in_child "${WS7}" "SD_F7=gate-f7-value"; then
    die "F7: pre-probe env missing — setup broken"
fi

# --- (a) suppression, verified through the socket only ----------------------
ctl_f7() {
    # $1 = method, $2 = reason (empty for status). Prints the parsed
    # result as name=value lines for the caller's asserts.
    kc exec -c workspace "$(pod_of "${WS7}")" -- python3 -c "
import json, socket, sys
s = socket.create_connection(('127.0.0.1', 4099), timeout=60)
params = {'reason': sys.argv[2], 'grace_seconds': 5} if sys.argv[2] else {}
s.sendall((json.dumps({'v': 1, 'id': 7, 'method': sys.argv[1],
                       'params': params}) + '\n').encode())
buf = b''
while True:
    chunk = s.recv(4096)
    if not chunk:
        break
    buf += chunk
    try:
        r = json.loads(buf)
    except Exception:
        continue
    res = r.get('result') or {}
    print('restarted=%s' % res.get('restarted'))
    print('in_progress=%s' % res.get('in_progress'))
    print('child_pid=%s' % res.get('child_pid'))
    s.close()
    sys.exit(0)
sys.exit(3)
" "$1" "$2" 2>/dev/null
}

PID7_A=$(ctl_f7 status "" | grep '^child_pid=[0-9]' | cut -d= -f2)
[[ -n "${PID7_A}" ]] || die "F7 FAIL: status over the control socket returned no numeric child_pid (error responses print child_pid=None — a vacuous pass guard)"

RES7=$(ctl_f7 restart credential_reload)
echo "${RES7}" | grep -q '^restarted=False' \
    || die "F7 FAIL: same-rev credential_reload not suppressed at the socket ($(echo "${RES7}" | tr '\n' ' '))"
echo "${RES7}" | grep -q '^in_progress=False' \
    || die "F7 FAIL: suppression confused with an in-progress drop ($(echo "${RES7}" | tr '\n' ' '))"
ok "F7: socket answered {restarted:False, in_progress:False} (suppressed)"

PID7_B=$(ctl_f7 status "" | grep '^child_pid=[0-9]' | cut -d= -f2)
[[ "${PID7_B}" == "${PID7_A}" ]] \
    || die "F7 FAIL: suppressed restart changed the child pid (${PID7_A} -> ${PID7_B})"
ok "F7: child pid unchanged across the suppressed request (${PID7_A})"

# --- (b) sidecar-initiated restart, counted on the scraped surface ----------
MPORT=$(( RESYNC_PORT + 210 ))
M7_LOG=$(mktemp)
kc port-forward "pod/$(pod_of "${WS7}")" "${MPORT}:4098" >"${M7_LOG}" 2>&1 &
M7_PID=$!
M7_WAIT=0
until grep -q "Forwarding from" "${M7_LOG}" 2>/dev/null; do
    kill -0 "${M7_PID}" 2>/dev/null || break
    M7_WAIT=$(( M7_WAIT + 1 ))
    [[ "${M7_WAIT}" -gt 20 ]] && { kill "${M7_PID}" 2>/dev/null || true; die "F7: admin-metrics port-forward never established"; }
    sleep 0.5
done
rm -f "${M7_LOG}"
metric_f7() {
    curl -sm 10 "http://127.0.0.1:${MPORT}/metrics" 2>/dev/null \
        | awk -v ws="${WS7}" '$0 ~ "workspace_restarts_total" && $0 ~ "workspace_id=\""ws"\"" && $0 ~ "credential_reload" {s+=$NF} END {print s+0}'
}
R7_A=$(metric_f7)

bind_env "${WS7}" "SD_F7" "gate-f7-value-2"
if ! wait_env_present "${WS7}" "SD_F7=gate-f7-value-2" 360; then
    kill "${M7_PID}" 2>/dev/null || true
    die "F7 FAIL: new env value never reached the child — the sidecar restart path did not converge"
fi
R7_B=$(metric_f7)
kill "${M7_PID}" 2>/dev/null || true
[[ "${R7_B}" -gt "${R7_A}" ]] \
    || die "F7 FAIL: sidecar-initiated restart not counted on the scraped surface (${R7_A} -> ${R7_B})"
ok "F7 PASS: same-rev suppressed + child untouched; new-rev sidecar restart fired, converged, and counted (${R7_A} -> ${R7_B})"
PASS=$((PASS + 1))

# -----------------------------------------------------------------------------
# F2 — partition at resume (W5): API scale-to-zero through suspend/resume
# -----------------------------------------------------------------------------
WS2=$(ws_id 2)
log "F2 — partition at resume: suspend → API to 0 → patch-resume → degraded boot → restore → converge"

seed_workspace "${WS2}"
bind_env "${WS2}" "SD_F2" "partition-f2-value"
wait_phase "${WS2}" Active 240 || die "F2: workspace never Active"
secrets_converged "${WS2}" 120 || die "F2: pre-suspend secretsDelivery unhealthy"
if ! env_in_child "${WS2}" "SD_F2=partition-f2-value"; then
    die "F2: pre-suspend env missing — setup broken"
fi
ok "F2: pre-suspend env present"

suspend_ws "${WS2}"
ok "F2: suspended; partitioning the API before resume"

# Partition: scale the API to 0 (kindnet does not enforce NetworkPolicy —
# scale-to-zero is the real API-unreachable mechanism on kind).
kc scale deployment/llmsafespaces-api --replicas=0
for _i in $(seq 1 30); do
    [[ -z "$(kc get pod -l app.kubernetes.io/component=api -o name 2>/dev/null)" ]] && break
    sleep 2
done
[[ -z "$(kc get pod -l app.kubernetes.io/component=api -o name 2>/dev/null)" ]] || die "F2: API pod never gone after scale-to-0"
ok "F2: API partitioned (0 replicas, pod gone)"

# Resume API-independently: the API is down, so patch the CR directly.
kc patch workspace "${WS2}" --type=merge -p '{"spec":{"suspend":false}}' >/dev/null
wait_phase "${WS2}" Active 240 || die "F2: never re-Active after partition resume"

# Documented W5 coupling: resume without the API boots sessionless — the
# env var is ABSENT from the child until the API returns and autopush heals.
if wait_env_absent "${WS2}" "SD_F2=partition-f2-value" 120; then
    ok "F2: sessionless boot under partition (SD_F2 absent from child env)"
else
    die "F2 FAIL: env present at resume under partition — W5 coupling not as documented"
fi
POD2=$(pod_of "${WS2}")
RC2=$(runtime_container "${POD2}")
if kc exec "${POD2}" ${RC2:+-c "${RC2}"} -- sh -c 'pgrep -f "opencode serve" >/dev/null' 2>/dev/null; then
    ok "F2: opencode child alive despite the degraded boot"
else
    die "F2 FAIL: opencode child not running after partition resume"
fi

kc scale deployment/llmsafespaces-api --replicas=1
kc rollout status deployment/llmsafespaces-api --timeout=180s >/dev/null
reconnect_api
ok "F2: API restored + port-forward re-established"

# The API restart reset the fault counter (it is per-process memory): burn
# any residual count now so F3/F4/F5 fresh-pod bootstraps hit a clean API
# instead of timing through fault retries meant for F1. FAULT_COUNT+1
# probes: a seam sized ≤FAULT_COUNT must go inert inside the loop; if the
# FINAL probe still 500s the rule count exceeds FAULT_COUNT — the seam is
# misconfigured vs this script's expectation (M10), so die, don't limp on.
CODE=""
for _i in $(seq 1 "$((FAULT_COUNT + 1))"); do
    CODE=$(curl -sm 10 -o /dev/null -w '%{http_code}' -X POST \
        -H 'Content-Type: application/json' -d '{"workspaceID":"fault-probe"}' \
        "http://127.0.0.1:${PORTFWD_PORT}/internal/v1/pod-bootstrap" || true)
    [[ "${CODE}" == "500" ]] || break
done
if [[ "${CODE}" == "500" ]]; then
    die "F2 FAIL: fault seam still firing after ${FAULT_COUNT} burn probes — LLMSAFESPACES_FAULT_INJECTION count exceeds FAULT_COUNT=${FAULT_COUNT} (seam misconfigured)"
fi
ok "F2: residual fault count burned (probe now returns ${CODE})"

if secrets_converged "${WS2}" 300 && wait_env_present "${WS2}" "SD_F2=partition-f2-value" 300; then
    ok "F2 PASS: converged after API restore (autopush delivered SD_F2)"
    PASS=$((PASS + 1))
else
    die "F2 FAIL: no convergence within 300s of API restore"
fi

# -----------------------------------------------------------------------------
# F3 — key-row corruption (AC-9 degrade half): loud degrade + restore
# -----------------------------------------------------------------------------
WS3=$(ws_id 3)
log "F3 — corrupted wrapped_dek → sessionless degrade + pod_bootstrap_dek_failed audit → restore"

seed_workspace "${WS3}"
bind_env "${WS3}" "SD_F3" "corrupt-f3-value"
wait_phase "${WS3}" Active 240 || die "F3: workspace never Active"
secrets_converged "${WS3}" 120 || die "F3: pre-suspend secretsDelivery unhealthy"
if ! env_in_child "${WS3}" "SD_F3=corrupt-f3-value"; then
    die "F3: pre-suspend env missing — setup broken"
fi
ok "F3: pre-suspend env present"

ORIG_HEX=$(psql_q -Atc "SELECT encode(wrapped_dek,'hex') FROM user_keys WHERE user_id='${OWNER_ID}'")
[[ -n "${ORIG_HEX}" ]] || die "F3: no user_keys.wrapped_dek row for ${OWNER_ID} (seed a DEK first)"

suspend_ws "${WS3}"
psql_q -c "UPDATE user_keys SET wrapped_dek=decode('00','hex') WHERE user_id='${OWNER_ID}'" >/dev/null
ok "F3: wrapped_dek corrupted (decode('00','hex')) while suspended"

activate_ws "${WS3}"

if wait_env_absent "${WS3}" "SD_F3=corrupt-f3-value" 120; then
    ok "F3: sessionless degrade (SD_F3 absent — user creds not delivered)"
else
    die "F3 FAIL: env present despite corrupted DEK — degrade contract violated"
fi

AUDIT_N=0
for _i in $(seq 1 20); do
    AUDIT_N=$(psql_q -Atc "SELECT count(*) FROM secret_audit_log WHERE user_id='${OWNER_ID}' AND action='pod_bootstrap_dek_failed' AND workspace_id='${WS3}'")
    (( AUDIT_N >= 1 )) && break
    sleep 3
done
if (( AUDIT_N >= 1 )); then
    ok "F3: loud-degrade audit row present (pod_bootstrap_dek_failed ×${AUDIT_N} for ${WS3})"
else
    die "F3 FAIL: no pod_bootstrap_dek_failed audit row — the #1114 silent-degrade regression"
fi

psql_q -c "UPDATE user_keys SET wrapped_dek=decode('${ORIG_HEX}','hex') WHERE user_id='${OWNER_ID}'" >/dev/null
RESTORED_HEX=$(psql_q -Atc "SELECT encode(wrapped_dek,'hex') FROM user_keys WHERE user_id='${OWNER_ID}'")
[[ "${RESTORED_HEX}" == "${ORIG_HEX}" ]] || die "F3: restore mismatch — user_keys left corrupted, aborting"

# A DEK restore is INVISIBLE to the revision system, and BY DESIGN no
# in-place heal exists: the key is not manifest data (classify() sees
# applied==seq, never notifies), the resync 304 path is blocked by the W2
# apply-guard at the same seq, and runMaterializeCommand skips identically
# (runs 33885850468/33891666924: forced resync = 200 not_modified, no
# delivery). The anchor — and thus the ONLY state that pins the failed
# materialization — is wiped with the pod: suspend→resume is the
# deterministic recovery operation, exactly what an operator would run
# after a key restore. It exercises the real recovery path end to end.
curl -sfm 10 -X POST -H "Authorization: Bearer ${API_KEY}" \
    "http://127.0.0.1:${PORTFWD_PORT}/api/v1/workspaces/${WS3}/suspend" >/dev/null
wait_phase "${WS3}" Suspended 180 || die "F3: never Suspended after restore"
curl -sfm 30 --retry 5 --retry-delay 2 --retry-all-errors -X POST -H "Authorization: Bearer ${API_KEY}" \
    "http://127.0.0.1:${PORTFWD_PORT}/api/v1/workspaces/${WS3}/activate" >/dev/null
wait_phase "${WS3}" Active 240 || die "F3: never Active after restore-resume"

if secrets_converged "${WS3}" 300 && wait_env_present "${WS3}" "SD_F3=corrupt-f3-value" 300; then
    ok "F3 PASS: exact-byte restore → resume re-materializes with the restored key → converged"
    PASS=$((PASS + 1))
else
    die "F3 FAIL: no convergence after restore + resume (key still failing to decrypt?)"
fi

# -----------------------------------------------------------------------------
# F4 — SA-token rows: kubectl-minted tokens on the REAL TokenReview path.
# Minting via `kubectl create token workspace-<ws> --audience=…` produces a
# credential the API validates exactly like the projected one (audience +
# SA-name binding + handler-side exp check) — no
# pod-volume exec (the FROM-scratch agentd image has no cat) and no
# sidecar/single-container asymmetry (minting works in both modes). The
# pod-side per-call fresh token read is proven by every converge row (each
# resume re-bootstraps with a then-current token).
# -----------------------------------------------------------------------------
WS4=$(ws_id 4)
log "F4 — SA-token rows: tampered mint → 401; expired mint (JWT-exp time-travel, handler-enforced) → 401 + fresh mint works"

seed_workspace "${WS4}"
bind_env "${WS4}" "SD_F4" "token-f4-value"
wait_phase "${WS4}" Active 240 || die "F4: workspace never Active"
secrets_converged "${WS4}" 120 || die "F4: secretsDelivery unhealthy"
ok "F4: workspace healthy"

bootstrap_post() { # token → http code
    curl -sm 10 -o /dev/null -w '%{http_code}' -X POST \
        -H "Authorization: Bearer $1" -H 'Content-Type: application/json' \
        -d "{\"workspaceID\":\"${WS4}\"}" \
        "http://127.0.0.1:${PORTFWD_PORT}/internal/v1/pod-bootstrap" || true
}

mint_token() { # → fresh SA token for WS4's bootstrap SA, API audience
    # 35m (not the 1h default): keeps WAIT_S (exp−now+120s leeway-sleep)
    # well inside the row's ~1h budget — with the 1h mint the row burned a
    # full hour of sleep per run; same loud die at ~61% of the wall clock (2215s vs 3607s).
    kubectl --context "${CTX}" -n "${NS}" create token "workspace-${WS4}" \
        --audience=llmsafespace-api --duration=35m
}

# --- F4a: tampered mint → exactly 401; untampered mint control → NOT 401 ---
TOKEN=$(mint_token) || die "F4a: kubectl create token failed (needs create serviceaccounts/token RBAC)"
[[ -n "${TOKEN}" ]] || die "F4a: minted an empty token"

LAST_CH="${TOKEN: -1}"
FLIP_CH=$(printf '%s' "${LAST_CH}" | tr 'A-Za-z' 'a-zA-Z')
[[ "${FLIP_CH}" == "${LAST_CH}" ]] && FLIP_CH=x
TAMPERED="${TOKEN%?}${FLIP_CH}"

CODE=$(bootstrap_post "${TAMPERED}")
if [[ "${CODE}" == "401" ]]; then
    ok "F4a PASS: tampered minted token → 401 (TokenReview rejected the broken signature)"
    PASS=$((PASS + 1))
else
    die "F4a FAIL: tampered token returned ${CODE}, expected exactly 401"
fi

# Control with the UNTAMPERED mint: assert NOT 401 specifically — the row
# isolates the TokenReview verdict. This is a real token for the right SA
# (workspace-<WS4> exists because the pod runs under it) and the right
# audience, so auth MUST pass; the response past auth (200 on the valid
# body, 4xx on a shape mismatch) is the converge rows' territory, not
# F4a's pin. A 401 here means the audience/SA binding rejects valid mints.
CODE=$(bootstrap_post "${TOKEN}")
if [[ "${CODE}" != "401" ]]; then
    ok "F4a: untampered mint control → ${CODE} (auth passed)"
else
    die "F4a FAIL: untampered minted token → 401 — TokenReview path rejects a valid SA+audience mint"
fi

# --- F4b: expired mint (time-travel past the JWT's OWN exp) → exactly 401
# (the API's own defense-in-depth exp check — the cluster's TokenReview
# does NOT enforce TokenRequest exp, #1244); a fresh mint must then still
# work (rotation/fresh-read equivalence). The 35m mint bounds the
# leeway-aware sleep at ~2220s.
# JWT payload decode: base64url segment + jq @base64d (accepts the URL-safe
# alphabet and tolerates the "===" over-padding on any mod-4 remainder —
# validated against synthetic JWTs). Guard: a mint without .exp skips.
# || echo x: a payload jq cannot parse must skip the row, not abort the
# suite (pipefail propagates jq's exit 5 otherwise).
EXP=$(jq -R 'split(".")[1] + "===" | @base64d | fromjson | .exp' <<<"${TOKEN}" 2>/dev/null || echo x)
if ! [[ "${EXP}" =~ ^[0-9]+$ ]]; then
    skip_row "F4b" "minted JWT carries no numeric .exp (got '${EXP}') — cannot time-travel past it"
else
    NOW=$(date +%s)
    # +120s: past the API's own 60s expiry leeway (defense-in-depth exp
    # check added after the cluster's TokenReview proved to accept
    # expired mints — kind v1.35, #1244). A +10s sleep lands INSIDE the
    # leeway and the token correctly still authenticates.
    WAIT_S=$(( EXP - NOW + 120 ))
    if (( WAIT_S > 3700 )); then
        skip_row "F4b" "mint's exp lands ${WAIT_S}s out — past the ~1h budget (mint --duration drifted?)"
    else
        (( WAIT_S > 0 )) && sleep "${WAIT_S}"
        CODE=$(bootstrap_post "${TOKEN}")
        if [[ "${CODE}" != "401" ]]; then
            die "F4b FAIL: expired token (exp=${EXP}, slept ${WAIT_S}s) returned ${CODE}, expected exactly 401"
        fi
        ok "F4b: expired token → 401 (the API's own exp check — TokenReview does NOT enforce it)"

        FRESH=$(mint_token) || die "F4b: fresh mint failed after expiry leg"
        CODE=$(bootstrap_post "${FRESH}")
        if [[ "${CODE}" != "401" ]]; then
            ok "F4b PASS: expired → 401 AND fresh mint → ${CODE} (auth passed)"
            PASS=$((PASS + 1))
        else
            die "F4b FAIL: fresh minted token → 401 — a fresh credential must always authenticate"
        fi
    fi
fi

# -----------------------------------------------------------------------------
# F5 — chaos kills: sidecar container kill; pod-delete mid-bind
# -----------------------------------------------------------------------------
WS5=$(ws_id 5)
log "F5a — kill the agentd sidecar container → restart → converge"

seed_workspace "${WS5}"
bind_env "${WS5}" "SD_F5" "chaos5-value"
wait_phase "${WS5}" Active 240 || die "F5a: workspace never Active"
secrets_converged "${WS5}" 120 || die "F5a: pre-kill secretsDelivery unhealthy"
if ! env_in_child "${WS5}" "SD_F5=chaos5-value"; then
    die "F5a: pre-kill env missing — setup broken"
fi
ok "F5a: pre-kill env present"

POD5=$(pod_of "${WS5}")
# agentd is a NATIVE sidecar (initContainer, restartPolicy Always —
# agentd_sidecar.go:271+): its status lives in initContainerStatuses,
# not containerStatuses. Query both and concatenate — exactly one is
# non-empty (first-execution finding, run 33927738086: the container
# restart happened but the wrong field was read as a perpetual 0).
agentd_restarts() {
    kc get pod "${POD5}" -o jsonpath='{.status.containerStatuses[?(@.name=="agentd")].restartCount}{.status.initContainerStatuses[?(@.name=="agentd")].restartCount}' 2>/dev/null || echo 0
}
RS_BEFORE=$(agentd_restarts); RS_BEFORE="${RS_BEFORE:-0}"

# B3: kill the agentd container from the NODE via crictl. agentd is a
# FROM-scratch image (no kill binary) and a PID-1 SIGKILL raised from
# inside the pid-namespace is dropped — the in-pod exec can't do this.
# docker/crictl exist on kind nodes (S5.5 precedent,
# local/s5-overlay-validation.sh:413-417). Scope the lookup to POD5's own
# sandbox: plain `crictl ps --name agentd` is ambiguous by F5 time (the
# F1–F4 pods still run their own agentd sidecars).
NODE=$(kubectl --context "${CTX}" get nodes -o jsonpath='{.items[0].metadata.name}')
SBX=$(docker exec "${NODE}" crictl pods --name "^${POD5}\$" -q 2>/dev/null | head -1 || true)
CID=""
if [[ -n "${SBX}" ]]; then
    CID=$(docker exec "${NODE}" crictl ps --pod "${SBX}" --name agentd -q 2>/dev/null | head -1 || true)
fi
if [[ -z "${CID}" ]]; then
    skip_row "F5a" "no agentd container resolvable for ${POD5} on node ${NODE} (crictl pods/ps lookup empty — container-runtime access missing?)"
else
    docker exec "${NODE}" crictl stop --timeout 0 "${CID}" >/dev/null

    RS_AFTER="-1"
    for _i in $(seq 1 40); do
        RS_AFTER=$(agentd_restarts)
        RS_AFTER="${RS_AFTER:-0}"
        (( RS_AFTER > RS_BEFORE )) && break
        sleep 3
    done
    if (( RS_AFTER > RS_BEFORE )); then
        ok "F5a: agentd container restarted (restartCount ${RS_BEFORE} → ${RS_AFTER})"
    else
        die "F5a FAIL: agentd restartCount never incremented after crictl stop"
    fi

    if secrets_converged "${WS5}" 120 && wait_env_present "${WS5}" "SD_F5=chaos5-value" 120; then
        ok "F5a PASS: sidecar restart converged (env re-delivered)"
        PASS=$((PASS + 1))
    else
        die "F5a FAIL: no convergence after sidecar kill"
    fi
fi

WS6=$(ws_id 6)
log "F5b — pod-delete mid-bind → recreate → converge"

seed_workspace "${WS6}"
wait_phase "${WS6}" Active 240 || die "F5b: workspace never Active"
POD6=$(pod_of "${WS6}")
[[ -n "${POD6}" ]] || die "F5b: no pod to delete"

bind_env "${WS6}" "SD_F6B" "midbind-value"
kc delete pod "${POD6}" --ignore-not-found >/dev/null 2>&1 || true
ok "F5b: bind issued + pod deleted immediately"

wait_phase "${WS6}" Active 240 || die "F5b: workspace never re-Active after pod delete"
if secrets_converged "${WS6}" 300 && wait_env_present "${WS6}" "SD_F6B=midbind-value" 300; then
    ok "F5b PASS: pod recreated, mid-bind secret delivered (SD_F6B present)"
    PASS=$((PASS + 1))
else
    die "F5b FAIL: no convergence after pod-delete mid-bind"
fi

# -----------------------------------------------------------------------------
total_ms=$(( $(date +%s%3N) - total_start ))
log "US-70.0 fault/chaos suite complete — pass=${PASS} skip=${SKIP} fail=0 (${total_ms}ms)"
if (( ${#SKIPPED_ROWS[@]} > 0 )); then
    warn "loud skips: ${SKIPPED_ROWS[*]}"
    warn "skipped rows are environment gates (fault seam / crictl container access / token-validity shape), tracked above — never a silent pass"
fi
