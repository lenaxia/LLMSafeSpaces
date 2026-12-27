#!/usr/bin/env bash
# local/demo.sh — the one-command demo (issue #2305, Phase 0: "make demo").
#
# The thesis of LLMSafeSpaces, in order, every phase idempotent and
# re-runnable (re-running converges; nothing is destroyed by a re-run):
#
#   Phase 0 — prerequisites (docker, kind, kubectl, helm; curl + python3
#              for the e2e leg)
#   Phase 1 — idempotent bootstrap, delegated to local/bootstrap.sh with
#              the web frontend ENABLED (a values override carried on the
#              SAME helm install via HELM_EXTRA_ARGS — chart defaults are
#              untouched) and the frontend image built + loaded into kind
#   Phase 2 — the demo workspace + one real chat exchange, delegated to
#              local/test.sh (the same machinery CI's nightly runs)
#   Phase 3 — THE MOMENT: suspend → resume → the session history is still
#              there. test.sh's own step-8 assertion is re-surfaced here
#              as visible demo output — the demo never re-implements it
#   Phase 4 — the browser URL: kubectl port-forward of the frontend
#              Service the chart actually exposes, plus the teardown hint
#
# Why port-forward and not the ingress: the frontend ingress routes
# /api/* to the API Service by DNS host (helm/templates/frontend-ingress.yaml)
# and a demo machine has no DNS for it. What the install actually exposes
# is llmsafespaces-frontend (ClusterIP, Service port 80 → container 8080;
# helm/templates/frontend-service.yaml) and llmsafespaces-api (Service
# port 8080). Two port-forwards plus a browser-reachable apiBaseUrl
# (values override baked at install time) give the SPA a working API
# with zero DNS. The frontend nginx deliberately 502s /api/ (same-origin
# ingress routing is its contract), so the SPA's apiBaseUrl must point
# at the forwarded API port, and the API's CORS must admit the frontend
# origin — both are set in Phase 1's values override.
#
# Environment (all optional):
#   CLUSTER_NAME        - kind cluster name (default llmsafespaces; passed
#                         through to bootstrap.sh / test.sh)
#   IMAGE_TAG           - tag for locally built images (default dev)
#   DEMO_FRONTEND_PORT  - local port for the browser URL (default 3000)
#   DEMO_API_PORT       - local port the browser's SPA talks to the API
#                         on (default 18081 — deliberately NOT test.sh's
#                         18080, whose forward test.sh owns and kills)
#   LLM_BASE_URL / LLM_API_KEY / LLM_MODEL
#                       - LLM provider credentials, passed through to
#                         test.sh. Without them the chat exchange and the
#                         persistence moment are skipped LOUDLY (the
#                         bootstrap + browser URL still work):
#                         LLM_BASE_URL=... LLM_API_KEY=... LLM_MODEL=... \
#                             make demo
#   SKIP_FRONTEND_BUILD=1 - re-use an existing llmsafespaces/frontend
#                         image instead of rebuilding it
#   DEMO_LOG            - where the test.sh transcript is kept
#                         (default /tmp/llmsafespaces-demo-e2e.log)
#   SKIP_BUILD / SKIP_CERT_MANAGER / SKIP_DEPS / SKIP_RUNTIME_BUILD /
#   OPENCODE_VERSION / GOPROXY / DISABLE_DISK_PRUNE
#                       - passed through to local/bootstrap.sh unchanged.
#
# Lifecycle:
#   ./local/demo.sh                 run the demo (make demo)
#   ./local/demo.sh --stop-forwards stop only the demo's port-forwards
#   make demo-teardown              stop the forwards + remove the cluster
set -Eeuo pipefail

# -----------------------------------------------------------------------------
# Pretty logging (same conventions as local/bootstrap.sh)
# -----------------------------------------------------------------------------
if [[ -t 1 ]]; then
    BOLD=$'\033[1m'; DIM=$'\033[2m'; RED=$'\033[31m'; GREEN=$'\033[32m'
    YELLOW=$'\033[33m'; CYAN=$'\033[36m'; RESET=$'\033[0m'
else
    BOLD=''; DIM=''; RED=''; GREEN=''; YELLOW=''; CYAN=''; RESET=''
fi
log()  { printf '%s==>%s %s\n' "${CYAN}${BOLD}" "${RESET}" "$*"; }
ok()   { printf '%s ✓%s %s\n' "${GREEN}" "${RESET}" "$*"; }
warn() { printf '%s !%s %s\n' "${YELLOW}" "${RESET}" "$*" >&2; }
die()  { printf '%s ✗%s %s\n' "${RED}${BOLD}" "${RESET}" "$*" >&2; exit 1; }

# -----------------------------------------------------------------------------
# Configuration
# -----------------------------------------------------------------------------
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

CLUSTER_NAME="${CLUSTER_NAME:-llmsafespaces}"
IMAGE_TAG="${IMAGE_TAG:-dev}"
NS="${NS:-llmsafespaces}"
RELEASE_NAME="llmsafespaces"
FRONTEND_IMAGE="llmsafespaces/frontend:${IMAGE_TAG}"

# Browser-facing ports. DEMO_API_PORT must differ from test.sh's
# PORTFWD_PORT (default 18080): test.sh starts AND kills its own forward
# on that port; the demo's API forward is the one the browser keeps.
DEMO_FRONTEND_PORT="${DEMO_FRONTEND_PORT:-3000}"
DEMO_API_PORT="${DEMO_API_PORT:-18081}"

# The demo workspace: test.sh's own env contract (a UUID — the API casts
# the workspace name to Postgres uuid), with a demo-flavored default so
# the demo's artifacts are distinguishable from e2e runs. The default
# must parse as a UUID (test.sh's own default e2e00000-… is the shape
# this mirrors: 8 hex chars, not the word "demo" — a non-UUID dies at
# test.sh's Postgres seed with 'invalid input syntax for type uuid').
DEMO_WORKSPACE_NAME="${WORKSPACE_NAME:-deb00000-0000-0000-0000-000000000001}"

DEMO_LOG="${DEMO_LOG:-/tmp/llmsafespaces-demo-e2e.log}"
PF_DIR="${TMPDIR:-/tmp}/llmsafespaces-demo"

kc() { kubectl --context "kind-${CLUSTER_NAME}" -n "${NS}" "$@"; }

# -----------------------------------------------------------------------------
# Port-forward lifecycle (the demo deliberately LEAVES the forwards up
# after it exits — the browser URL is the deliverable. --stop-forwards
# and make demo-teardown are the stop paths; a stale forward from an
# earlier run is killed before a new one starts, so re-runs converge.)
# -----------------------------------------------------------------------------
stop_stale_forward() { # <pidfile>
    local pidfile="$1" pid
    [ -f "${pidfile}" ] || return 0
    pid=$(cat "${pidfile}" 2>/dev/null || true)
    if [ -n "${pid}" ] && kill -0 "${pid}" 2>/dev/null; then
        warn "stopping stale demo port-forward (pid ${pid})"
        kill "${pid}" 2>/dev/null || true
        for _ in $(seq 1 10); do
            kill -0 "${pid}" 2>/dev/null || break
            sleep 0.2
        done
        kill -9 "${pid}" 2>/dev/null || true
    fi
    rm -f "${pidfile}"
}

start_forward() { # <pidfile> <logfile> <resource> <localport:remoteport>
    local pidfile="$1" logfile="$2" resource="$3" ports="$4" pid
    stop_stale_forward "${pidfile}"
    mkdir -p "$(dirname "${pidfile}")"
    # nohup: the forward must outlive this script (the browser URL works
    # after the demo exits). Its stdout lands in the logfile for debugging.
    nohup kubectl --context "kind-${CLUSTER_NAME}" -n "${NS}" \
        port-forward "${resource}" "${ports}" >"${logfile}" 2>&1 &
    pid=$!
    echo "${pid}" >"${pidfile}"
}

wait_http() { # <url> <label> <tries>
    local url="$1" label="$2" tries="$3" i
    for i in $(seq 1 "${tries}"); do
        if curl -sfm 2 -o /dev/null "${url}" >/dev/null 2>&1; then
            return 0
        fi
        sleep 1
    done
    die "${label} not reachable at ${url} after ${tries}s (port-forward failed to come up — is something else on the port? ./local/demo.sh --stop-forwards, then retry)"
}

stop_forwards() {
    stop_stale_forward "${PF_DIR}/frontend.pf.pid"
    stop_stale_forward "${PF_DIR}/api.pf.pid"
    ok "demo port-forwards stopped"
}

if [ "${1:-}" = "--stop-forwards" ]; then
    stop_forwards
    exit 0
fi

# -----------------------------------------------------------------------------
# Phase 0: prerequisites
# -----------------------------------------------------------------------------
log "Phase 0/4 — prerequisite checks"
for cmd in docker kind kubectl helm curl python3; do
    if ! command -v "$cmd" >/dev/null 2>&1; then
        die "$cmd not found in PATH. Install it and re-run."
    fi
done
docker info >/dev/null 2>&1 || die "Docker daemon not reachable. Start Docker and re-run."
ok "docker=$(docker version --format '{{.Server.Version}}' 2>/dev/null | head -1)"
ok "kind=$(kind version 2>&1 | head -1)"
ok "kubectl=$(kubectl version --client 2>&1 | grep -oE 'v[0-9.]+' | head -1)"
ok "helm=$(helm version --short 2>&1 | head -1)"

# -----------------------------------------------------------------------------
# Phase 1: bootstrap with the frontend enabled
# -----------------------------------------------------------------------------
log "Phase 1/4 — bootstrap (delegating to local/bootstrap.sh, frontend enabled)"

# The frontend image must be inside kind BEFORE bootstrap's phase 6:
# `helm ... --wait` waits for EVERY Deployment, the frontend's included,
# and an unpullable image fails the install. kind load needs a cluster,
# so ensure it exists first — the same idempotent guard bootstrap itself
# uses (bootstrap re-runs its own check and skips creation when present).
if kind get clusters 2>&1 | grep -qx "${CLUSTER_NAME}"; then
    ok "cluster '${CLUSTER_NAME}' already exists"
else
    log "  creating kind cluster '${CLUSTER_NAME}'"
    kind create cluster --config "${SCRIPT_DIR}/kind-cluster.yaml"
    ok "cluster created"
fi

# Build + load the frontend image (bootstrap builds api/controller/
# runtime-base; the frontend is demo scope, so the demo owns its image
# with the same conventions: local repository, IMAGE_TAG, kind load).
if [ "${SKIP_FRONTEND_BUILD:-0}" = "1" ] && \
   docker image inspect "${FRONTEND_IMAGE}" >/dev/null 2>&1; then
    warn "SKIP_FRONTEND_BUILD=1 — re-using ${FRONTEND_IMAGE}"
else
    if [ "${SKIP_FRONTEND_BUILD:-0}" = "1" ]; then
        warn "SKIP_FRONTEND_BUILD=1 but ${FRONTEND_IMAGE} not found locally — building it"
    fi
    log "  building ${FRONTEND_IMAGE}"
    # Build context is the frontend/ directory (CI's own shape,
    # context: ./frontend): the Dockerfile COPYs package.json from the
    # context root, and no package.json exists at the repo root.
    docker build --network host -f "${REPO_ROOT}/frontend/Dockerfile" \
        -t "${FRONTEND_IMAGE}" "${REPO_ROOT}/frontend"
fi
kind load docker-image "${FRONTEND_IMAGE}" --name "${CLUSTER_NAME}"
ok "frontend image loaded into kind"

# The values override that turns the demo's install into a browser-facing
# one (chart defaults untouched — this rides the SAME helm install via
# bootstrap's HELM_EXTRA_ARGS hook, so re-runs never flip values back):
#   frontend.enabled       - the web UI (chart default: true since S8;
#                            bootstrap.sh opts out, this re-enables it)
#   frontend.image         - the locally built image (chart default: the
#                            released GHCR image; the demo runs the
#                            from-checkout build, no version skew)
#   frontend.apiBaseUrl    - absolute URL to the forwarded API: the
#                            frontend nginx 502s /api/ by design (ingress
#                            owns that routing), so the SPA needs the
#                            forwarded API origin baked into env.json
#   allowedOrigins + allowCredentials - the API must admit the
#                            frontend's browser origin for the SPA's
#                            credentialed (cookie) cross-origin calls
#   terminal.allowedOrigins - same origin for the WebSocket terminal
DEMO_HELM_ARGS="\
--set frontend.enabled=true \
--set frontend.image.repository=llmsafespaces/frontend \
--set frontend.image.tag=${IMAGE_TAG} \
--set frontend.apiBaseUrl=http://localhost:${DEMO_API_PORT}/api/v1 \
--set api.config.security.allowedOrigins[0]=http://localhost:${DEMO_FRONTEND_PORT} \
--set api.config.security.allowCredentials=true \
--set terminal.allowedOrigins[0]=http://localhost:${DEMO_FRONTEND_PORT}"

log "  delegating to ${SCRIPT_DIR}/bootstrap.sh (env passthrough)"
CLUSTER_NAME="${CLUSTER_NAME}" \
IMAGE_TAG="${IMAGE_TAG}" \
SKIP_BUILD="${SKIP_BUILD:-0}" \
SKIP_CERT_MANAGER="${SKIP_CERT_MANAGER:-0}" \
SKIP_DEPS="${SKIP_DEPS:-0}" \
SKIP_RUNTIME_BUILD="${SKIP_RUNTIME_BUILD:-0}" \
OPENCODE_VERSION="${OPENCODE_VERSION:-2.4.5}" \
GOPROXY="${GOPROXY:-}" \
DISABLE_DISK_PRUNE="${DISABLE_DISK_PRUNE:-0}" \
HELM_EXTRA_ARGS="${DEMO_HELM_ARGS}" \
bash "${SCRIPT_DIR}/bootstrap.sh"

log "  waiting for the frontend rollout (proof the enablement took)"
kc rollout status "deployment/${RELEASE_NAME}-frontend" --timeout=180s
ok "frontend deployed (values override applied on the bootstrap install)"

# -----------------------------------------------------------------------------
# Phase 2: the demo workspace + one real chat exchange
# -----------------------------------------------------------------------------
log "Phase 2/4 — demo workspace + one real chat exchange (delegating to local/test.sh)"

LLM_BASE_URL="${LLM_BASE_URL:-}"
LLM_API_KEY="${LLM_API_KEY:-}"
LLM_MODEL="${LLM_MODEL:-}"
if [ -z "${LLM_BASE_URL}" ] || [ -z "${LLM_API_KEY}" ] || [ -z "${LLM_MODEL}" ]; then
    warn "LLM credentials not set — the chat exchange AND the persistence moment will be SKIPPED."
    warn "  export LLM_BASE_URL=https://your-llm-gateway/v1 LLM_API_KEY=... LLM_MODEL=... and re-run"
fi

# Delegate the whole workspace/chat/suspend/resume arc to test.sh — the
# demo never re-implements it. The transcript is kept in DEMO_LOG so
# Phase 3 can surface the assertion lines as the demo's own output.
CLUSTER_NAME="${CLUSTER_NAME}" \
NS="${NS}" \
WORKSPACE_NAME="${DEMO_WORKSPACE_NAME}" \
PORTFWD_PORT="${PORTFWD_PORT:-18080}" \
LLM_BASE_URL="${LLM_BASE_URL}" \
LLM_API_KEY="${LLM_API_KEY}" \
LLM_MODEL="${LLM_MODEL}" \
bash "${SCRIPT_DIR}/test.sh" 2>&1 | tee "${DEMO_LOG}"
ok "e2e smoke passed (transcript: ${DEMO_LOG})"

# Surface the chat leg (test.sh's own ok-lines, re-printed as demo
# output — the demo asserts nothing itself, it SHOWS test.sh's results).
log "  the chat exchange:"
grep -m1 "Workspace reached phase=Active" "${DEMO_LOG}" || true
grep -m1 "created session via API proxy" "${DEMO_LOG}" || true
grep -m1 "prompt round-trip: assistant replied" "${DEMO_LOG}" || \
    warn "chat exchange skipped (no LLM credentials — see above)"

# -----------------------------------------------------------------------------
# Phase 3: THE MOMENT — suspend → resume → it remembers
# -----------------------------------------------------------------------------
log "Phase 3/4 — THE MOMENT: suspend → resume → it remembers"

# test.sh's step-8 assertion ("session history persisted across
# suspend/resume") is the demo's payoff; re-surface it and the suspend/
# resume arc around it from the transcript instead of letting it scroll
# by as one ✓ among thirteen.
MOMENT_SUSPEND=$(grep -m1 "Workspace suspended after" "${DEMO_LOG}" || true)
MOMENT_PODGONE=$(grep -m1 "Workspace pod deleted after" "${DEMO_LOG}" || true)
MOMENT_RESUME=$(grep -m1 "Workspace back to Active after" "${DEMO_LOG}" || true)
MOMENT_HISTORY=$(grep -m1 "session history persisted across suspend/resume" "${DEMO_LOG}" || true)

if [ -n "${MOMENT_HISTORY}" ]; then
    printf '\n%s%s────────────────────────────────────────────────────────────────%s\n' "${BOLD}" "${GREEN}" "${RESET}"
    printf '%s%s THE MOMENT — suspend → resume → it remembers%s\n' "${BOLD}" "${GREEN}" "${RESET}"
    printf '%s%s────────────────────────────────────────────────────────────────%s\n' "${BOLD}" "${GREEN}" "${RESET}"
    printf ' %s✓%s %s\n' "${GREEN}" "${RESET}" "${MOMENT_SUSPEND:-workspace suspended}"
    printf ' %s✓%s %s   (pod deleted, PVC kept)\n' "${GREEN}" "${RESET}" "${MOMENT_PODGONE:-pod deleted}"
    printf ' %s✓%s %s (pod re-created, PVC re-attached)\n' "${GREEN}" "${RESET}" "${MOMENT_RESUME:-workspace resumed}"
    printf ' %s✓%s %s\n' "${GREEN}" "${RESET}" "${MOMENT_HISTORY}"
    printf '%s%s────────────────────────────────────────────────────────────────%s\n' "${BOLD}" "${GREEN}" "${RESET}"
    printf ' The assistant reply from BEFORE the suspend is still in the\n'
    printf ' session history AFTER the resume. That persistence — the PVC\n'
    printf ' surviving the pod — is what LLMSafeSpaces is for.\n'
    printf '%s%s────────────────────────────────────────────────────────────────%s\n\n' "${BOLD}" "${GREEN}" "${RESET}"
else
    warn "THE MOMENT was not exercised: test.sh skipped the history-continuity"
    warn "assertion (no LLM credentials — there was no chat to remember)."
    warn "  export LLM_BASE_URL=... LLM_API_KEY=... LLM_MODEL=... && make demo"
fi

# -----------------------------------------------------------------------------
# Phase 4: the browser URL
# -----------------------------------------------------------------------------
log "Phase 4/4 — the browser URL (port-forward of what the install exposes)"

# The API forward first: the SPA's apiBaseUrl (baked at install time)
# points here, so the browser needs it up before the URL is printed.
start_forward "${PF_DIR}/api.pf.pid" "${PF_DIR}/api.pf.log" \
    "svc/${RELEASE_NAME}-api" "${DEMO_API_PORT}:8080"
wait_http "http://localhost:${DEMO_API_PORT}/livez" "API port-forward" 15
ok "API at http://localhost:${DEMO_API_PORT} (port-forward svc/${RELEASE_NAME}-api)"

# The frontend forward: the Service the chart exposes (ClusterIP :80 →
# container :8080; helm/templates/frontend-service.yaml). This is the
# URL a browser opens.
start_forward "${PF_DIR}/frontend.pf.pid" "${PF_DIR}/frontend.pf.log" \
    "svc/${RELEASE_NAME}-frontend" "${DEMO_FRONTEND_PORT}:80"
wait_http "http://localhost:${DEMO_FRONTEND_PORT}/" "frontend port-forward" 15
ok "frontend at http://localhost:${DEMO_FRONTEND_PORT} (port-forward svc/${RELEASE_NAME}-frontend)"

cat <<EOF

${BOLD}${GREEN}Demo complete.${RESET}

${BOLD}Browser URL:${RESET}  http://localhost:${DEMO_FRONTEND_PORT}
${BOLD}API:${RESET}          http://localhost:${DEMO_API_PORT} (the SPA's apiBaseUrl)
${BOLD}Transcript:${RESET}   ${DEMO_LOG}

The port-forwards stay up in the background (logs: ${PF_DIR}/).

Stop the port-forwards:
    ./local/demo.sh --stop-forwards

Tear everything down (forwards + kind cluster):
    make demo-teardown        (or: ./local/teardown.sh)

EOF
