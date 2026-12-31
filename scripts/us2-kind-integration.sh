#!/usr/bin/env bash
# Copyright (C) 2026 Michael Kao
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# US-2 integration level L3 (design 0051) — kind-cluster execution of the
# K1–K14 checks (K14: docs/testing/0051-us2-integration-test-plan.md; mise shims,
# added 2026-08-27).
#
# What this level uniquely proves (everything below needs a real kubelet):
#   K1 native-sidecar start ordering (platform-init → agentd → main)
#   K2 #857 stamp-before-opencode-reads (sidecar startup gate)
#   K3 cross-uid file bridge + US-4b mount topology (0640/0770 via gid 1000)
#   K4 in-pod control-socket round trip (Appendix A over real TCP)
#   K5 supervisor crash-recovery + restart-reason marker
#   K6 a stopped SIDECAR restarts only the sidecar (probe isolation)
#   K7 a stopped WORKSPACE container restarts without touching the sidecar
#   K8 pod termination drains both containers within the grace budget
#   K9 step-1 migration: platform-init runs [binary, subcommand] (no shell)
#      from the pinned agentd image and builds the symlink farm on the PVC
#   K10 step-1 migration: a RESUMED legacy PVC (pre-planted dirs/files at
#      managed paths) boots and the planted state is replaced
#   K11 sidecar restart is idempotent for the boot secrets pull (US-70.2):
#      one conditional pull, no retry loop, last-good batch kept untouched
#   K12 step-2 migration: the main container runs the overlay supervisor
#      DIRECTLY — the baked entrypoint is bypassed, and the relocated
#      env (OPENCODE_CONFIG on the agentd-config mount, XDG_DATA_HOME,
#      event system, server password) is present
#   K16 the 2026-12-28 canary: the sidecar's board resource-pressure
#      reporter reads the WORKSPACE container's memory via the control
#      socket (never its own cgroup / node meminfo)
#   K15 the 2026-12-27 canary: a PVC created in SINGLE-CONTAINER mode
#      (uid-1000 agentd state) flipped to sidecar mode boots with the
#      session authority routed and no EACCES; flipping back (D6.1) leaves
#      it writable to the uid-1000 agentd
#   K15-pi the 0.44.80 re-flip (tsk-scenic-factory-loses): a pi sidecar
#      pod on a fs.protected_symlinks=1 node (uid-1000 /pi-agent links)
#      reports statusz seam_routing.config routed — no torn render
#   K13 the incident class (2026-08-25), regression form: a DEGRADED
#      runtime base (baked agentd and entrypoints DELETED) still boots
#      Ready in sidecar mode — platform code provably independent of
#      the runtime image
#
# Topology: controller-only chart install (api/mcp/webhooks off — no
# postgres, no cert-manager). The reconciler needs none of those to build
# pods; the sidecar split is what is under test. All images come from a
# throwaway local registry wired into the kind nodes via certs.d (the
# canonical kind local-registry pattern), because the agentd sidecar
# REQUIRES a digest-pinned reference (controller startup validation) and
# digest pulls must resolve.
#
# NOT runnable on the authoring sandbox (no docker): executed by
# .github/workflows/us2-kind-integration.yml (workflow_dispatch + weekly)
# or any docker-capable host.
#
# Usage:
#   scripts/us2-kind-integration.sh [--keep]   # --keep: no teardown
# Exit codes: 0 all PASS · 1 setup failure · 2 one or more checks FAILED.

set -euo pipefail

TMPDIR="${TMPDIR:-/tmp}"
KEEP=0
[ "${1:-}" = "--keep" ] && KEEP=1

CLUSTER_NAME="${CLUSTER_NAME:-us2-int}"
REG_NAME="${REG_NAME:-us2-int-registry}"
REG_PORT="${REG_PORT:-5001}"
NS="${NS:-llmsafespaces}"
RELEASE="${RELEASE:-lss}"
WORKSPACE_NAME="ws-us2-int"
# Node image pinned to match local/kind-cluster.yaml (chart floor 1.35).
NODE_IMAGE="kindest/node:v1.35.5@sha256:ce977ae6d65918d0b58a5f8b5e940429c2ce42fa3a5619ec2bbc60b949c0ac95"
REG="localhost:${REG_PORT}"
declare -a RESULTS=()

log()  { printf '[us2-int] %s\n' "$*"; }
pass() { RESULTS+=("PASS $1 — $2"); log "PASS $1 — $2"; }
fail() { RESULTS+=("FAIL $1 — $2"); log "FAIL $1 — $2"; }

finish() {
  local code=$?
  log "===== SUMMARY ====="
  local r fails=0
  for r in "${RESULTS[@]:-}"; do
    [ -z "$r" ] && continue
    printf '  %s\n' "$r"
    case "$r" in FAIL*) fails=$((fails+1));; esac
  done
  if [ "$code" -ne 0 ] && [ "$fails" -eq 0 ]; then
    log "SETUP FAILURE before checks ran (exit $code)"
  fi
  # Teardown ONLY on success (or --keep). On failure the cluster stays up
  # so the workflow's diagnostics step can inspect it — GitHub-hosted
  # runners are ephemeral, so a leaked cluster costs nothing.
  if [ "$KEEP" -ne 1 ] && [ "$fails" -eq 0 ] && [ "$code" -eq 0 ]; then
    kind delete cluster --name "$CLUSTER_NAME" >/dev/null 2>&1 || true
    docker rm -f "$REG_NAME" >/dev/null 2>&1 || true
  else
    log "cluster $CLUSTER_NAME + registry $REG_NAME left running for diagnostics (--keep to force on success)"
  fi
  [ "$fails" -eq 0 ] || exit 2
}
trap finish EXIT

# In-script diagnostics on setup failure (runs while the cluster is still
# up, unlike the workflow's post-hoc step): controller logs + pod describe.
# The controller Deployment's name is the chart fullname
# (${RELEASE}-llmsafespaces-controller) — the run-32417391466 iteration
# logged the WRONG name (lss-controller) and captured nothing.
setup_diagnostics() {
  log "setup failed — dumping diagnostics (cluster left running)"
  kubectl -n "$NS" get pods -o wide 2>&1 | sed 's/^/  /' || true
  kubectl -n "$NS" describe deploy -l app.kubernetes.io/name=llmsafespaces 2>&1 | tail -40 || true
  kubectl -n "$NS" logs "deploy/${RELEASE}-llmsafespaces-controller" --tail=60 2>&1 | sed 's/^/  /' || true
  kubectl -n "$NS" get events --sort-by=.lastTimestamp 2>&1 | tail -25 || true
}

# --- Preflight ---------------------------------------------------------------
for bin in docker kind helm kubectl go jq curl; do
  command -v "$bin" >/dev/null 2>&1 || { log "missing required binary: $bin"; exit 1; }
done

# --- Registry + cluster ------------------------------------------------------

log "starting local registry $REG_NAME (host port $REG_PORT)"
if [ "$(docker inspect -f '{{.State.Running}}' "$REG_NAME" 2>/dev/null || true)" != "true" ]; then
  docker run -d --restart=always -p "127.0.0.1:${REG_PORT}:5000" \
    --network bridge --name "$REG_NAME" registry:3 >/dev/null
fi
for i in $(seq 1 30); do
  curl -fs "http://127.0.0.1:${REG_PORT}/v2/" >/dev/null 2>&1 && break
  sleep 1
done
curl -fs "http://127.0.0.1:${REG_PORT}/v2/" >/dev/null || { log "registry did not become ready"; exit 1; }

log "creating kind cluster $CLUSTER_NAME (inline config; certsd path enabled)"
cat <<EOF | kind create cluster --config=-
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
name: ${CLUSTER_NAME}
nodes:
  - role: control-plane
    image: ${NODE_IMAGE}
containerdConfigPatches:
- |-
  [plugins."io.containerd.grpc.v1.cri".registry]
    config_path = "/etc/containerd/certs.d"
EOF

# Alias localhost:$REG_PORT inside the nodes to the registry container
# (localhost is network-namespace local — the canonical kind workaround).
for node in $(kind get nodes --name "$CLUSTER_NAME"); do
  docker exec "$node" mkdir -p "/etc/containerd/certs.d/localhost:${REG_PORT}"
  printf '[host."http://%s:5000"]\n' "$REG_NAME" \
    | docker exec -i "$node" cp /dev/stdin "/etc/containerd/certs.d/localhost:${REG_PORT}/hosts.toml"
done
if [ "$(docker inspect -f='{{json .NetworkSettings.Networks.kind}}' "$REG_NAME")" = "null" ]; then
  docker network connect kind "$REG_NAME"
fi

# --- Images ------------------------------------------------------------------

log "building and pushing images to $REG (agentd, controller, runtime-base, api)"
# AGENTD_SRC_REF (workflow_dispatch input agentd_ref): build ONLY the
# agentd delivery image from another git ref, everything else from this
# checkout. The K15-presence red-run lever: AGENTD_SRC_REF=v0.44.80 (the
# pre-#2688 agentd whose sidecar mode never started the opencode board
# presence publisher) must fail K15-presence-opencode.
AGENTD_CTX=.
if [ -n "${AGENTD_SRC_REF:-}" ]; then
  log "agentd built from ref $AGENTD_SRC_REF (override)"
  git fetch --depth 1 origin "$AGENTD_SRC_REF" \
    || { log "git fetch of agentd ref $AGENTD_SRC_REF failed"; exit 1; }
  AGENTD_CTX="$TMPDIR/agentd-src"
  rm -rf "$AGENTD_CTX"
  git worktree add --detach "$AGENTD_CTX" FETCH_HEAD >/dev/null \
    || { log "git worktree add for agentd ref $AGENTD_SRC_REF failed"; exit 1; }
fi
docker build --network host --build-arg VERSION=ci --build-arg COMMIT_SHA=us2int \
  -f "$AGENTD_CTX/cmd/workspace-agentd/Dockerfile" -t "$REG/llmsafespaces/agentd:ci" "$AGENTD_CTX"
docker build --network host --build-arg VERSION=ci --build-arg COMMIT_SHA=us2int \
  -f controller/Dockerfile -t "$REG/llmsafespaces/controller:ci" .
# runtime-base installs toolchains through mise with GitHub attestation
# checks — unauthenticated GitHub API calls that a shared runner IP can
# exhaust ("API rate limit exceeded", runs 52556315650/52556329403/
# 52563040128 — three retries over 4 minutes all 403'd). After two
# failed builds, fall back to the PUBLISHED catalog base: it is
# content-versioned (design 0053 D5 — every runtimes/base change ships
# with a catalog row bump that publishes exactly that tag), so the
# seed row's tag IS this Dockerfile's content. Loud either way.
RUNTIME_BASE_OK=0
for attempt in 1 2; do
  if docker build --network host --build-arg VERSION=ci --build-arg COMMIT_SHA=us2int \
    -f runtimes/base/Dockerfile -t "$REG/llmsafespaces/runtime-base:ci" .; then
    RUNTIME_BASE_OK=1; break
  fi
  log "runtime-base build attempt $attempt failed (GitHub API rate limit?)"
  [ "$attempt" = 1 ] && sleep 90
done
if [ "$RUNTIME_BASE_OK" != 1 ]; then
  BASE_TAG=$(awk '/^bases:/ {b=1; next} b && /^  - name: bookworm/ {r=1; next} r && /^    tag:/ {gsub(/"/, "", $2); print $2; exit}' \
    api/internal/imagefactory/catalog.seed.yaml)
  [ -n "$BASE_TAG" ] || { log "runtime-base build failed and no catalog base tag found"; exit 1; }
  log "runtime-base: FALLING BACK to the published catalog base ghcr.io/lenaxia/llmsafespaces/base:$BASE_TAG"
  docker pull "ghcr.io/lenaxia/llmsafespaces/base:$BASE_TAG" \
    || { log "runtime-base build failed and the published base pull failed"; exit 1; }
  docker tag "ghcr.io/lenaxia/llmsafespaces/base:$BASE_TAG" "$REG/llmsafespaces/runtime-base:ci"
fi
# The API image serves only K15-presence (installed late, after K15 —
# every earlier check runs controller-lean, unchanged).
docker build --network host --build-arg VERSION=ci --build-arg COMMIT_SHA=us2int \
  -f api/Dockerfile -t "$REG/llmsafespaces/api:ci" .
docker push "$REG/llmsafespaces/agentd:ci" >/dev/null
docker push "$REG/llmsafespaces/controller:ci" >/dev/null
docker push "$REG/llmsafespaces/runtime-base:ci" >/dev/null
docker push "$REG/llmsafespaces/api:ci" >/dev/null
# The chart-MANDATORY opencode + pi delivery artifacts (design 0053
# §4.5/§5.4 — no baked fallback; controller-deployment.yaml refuses to
# render without them). Their absence is why this lane died in SETUP on
# every run since the mandate landed ("controller.opencodeDelivery.image
# is mandatory"); same build as scripts/workspace-lifecycle-skew-e2e.sh.
docker build --network host \
  -f runtimes/opencode/Dockerfile -t "$REG/llmsafespaces/opencode:ci" .
docker build --network host \
  -f runtimes/pi/Dockerfile -t "$REG/llmsafespaces/pi:ci" runtimes/pi
docker push "$REG/llmsafespaces/opencode:ci" >/dev/null
docker push "$REG/llmsafespaces/pi:ci" >/dev/null

# The sidecar requires a digest-pinned reference (controller validation);
# RepoDigests carries the manifest digest the push just registered.
AGENTD_REF=$(docker inspect --format '{{index .RepoDigests 0}}' "$REG/llmsafespaces/agentd:ci")
case "$AGENTD_REF" in
  *@sha256:*) AGENTD_REF="$REG/llmsafespaces/agentd:ci@${AGENTD_REF##*@}" ;;
  *) log "could not determine agentd manifest digest (RepoDigests empty)"; exit 1 ;;
esac
log "agentd reference: $AGENTD_REF"

# Binary sha256 pins (the break-glass path). REQUIRED here: with only the
# image set, the controller resolves pins at startup by querying the
# registry AT THE REFERENCE'S HOSTNAME from INSIDE ITS POD — where
# localhost:5001 does not resolve (the certs.d alias is node-level
# containerd-only) — and exits fatal. Explicit pins skip that lookup
# (controller/main.go: both-or-neither). The kind node is amd64, so the
# amd64 hash is what the entrypoint actually verifies; the arm64 field
# must be non-empty for validation and is inert on this cluster.
# >>> extract-binary-sha (sentinels: executed verbatim by
# scripts/us2_kind_script_test.go under a stubbed docker — keep the
# block self-contained: only CID/BINARY_SHA, $REG, $TMPDIR, log, and
# external commands may be referenced).
# Extract the binary for hashing. The agentd image is FROM scratch with
# NO entrypoint/cmd by design, so `docker create` needs an explicit
# command arg (never started — filesystem access only). Every step is
# explicitly guarded: under set -e an unguarded assignment would exit
# silently before its error message (run 32412056256's silent death).
CID=$(docker create "$REG/llmsafespaces/agentd:ci" no-start 2>/dev/null) \
  || { log "docker create failed for binary extraction"; exit 1; }
docker cp "$CID:/usr/local/bin/workspace-agentd" "$TMPDIR/workspace-agentd" >/dev/null 2>&1 \
  || { docker rm -f "$CID" >/dev/null 2>&1; log "docker cp failed to extract agentd binary"; exit 1; }
docker rm -f "$CID" >/dev/null 2>&1
BINARY_SHA=$(sha256sum "$TMPDIR/workspace-agentd" 2>/dev/null | cut -d' ' -f1) \
  || { log "sha256sum failed on extracted binary"; exit 1; }
[ -n "$BINARY_SHA" ] || { log "could not hash extracted binary"; exit 1; }
log "agentd binary sha256 (amd64): $BINARY_SHA"
# <<< extract-binary-sha

# opencode + pi delivery refs and binary pins (the scripts/
# workspace-lifecycle-skew-e2e.sh block, verbatim shape).
OPENCODE_REF=$(docker inspect --format '{{index .RepoDigests 0}}' "$REG/llmsafespaces/opencode:ci")
case "$OPENCODE_REF" in
  *@sha256:*) OPENCODE_REF="$REG/llmsafespaces/opencode:ci@${OPENCODE_REF##*@}" ;;
  *) log "could not determine opencode manifest digest (RepoDigests empty)"; exit 1 ;;
esac
OC_CID=$(docker create "$REG/llmsafespaces/opencode:ci" no-start 2>/dev/null) \
  || { log "docker create failed for opencode binary extraction"; exit 1; }
docker cp "$OC_CID:/usr/local/bin/opencode" "$TMPDIR/opencode-bin" >/dev/null 2>&1 \
  || { docker rm -f "$OC_CID" >/dev/null 2>&1; log "docker cp failed to extract opencode binary"; exit 1; }
docker rm -f "$OC_CID" >/dev/null 2>&1
OPENCODE_BINARY_SHA=$(sha256sum "$TMPDIR/opencode-bin" 2>/dev/null | cut -d' ' -f1) \
  || { log "sha256sum failed on extracted opencode binary"; exit 1; }
[ -n "$OPENCODE_BINARY_SHA" ] || { log "could not hash extracted opencode binary"; exit 1; }
log "opencode reference: $OPENCODE_REF (binary sha256 $OPENCODE_BINARY_SHA)"
PI_REF=$(docker inspect --format '{{index .RepoDigests 0}}' "$REG/llmsafespaces/pi:ci")
case "$PI_REF" in
  *@sha256:*) PI_REF="$REG/llmsafespaces/pi:ci@${PI_REF##*@}" ;;
  *) log "could not determine pi manifest digest (RepoDigests empty)"; exit 1 ;;
esac
PI_CID=$(docker create "$REG/llmsafespaces/pi:ci" no-start 2>/dev/null) \
  || { log "docker create failed for pi binary extraction"; exit 1; }
docker cp "$PI_CID:/pi" "$TMPDIR/pi-bin" >/dev/null 2>&1 \
  || { docker rm -f "$PI_CID" >/dev/null 2>&1; log "docker cp failed to extract pi binary"; exit 1; }
docker rm -f "$PI_CID" >/dev/null 2>&1
PI_BINARY_SHA=$(sha256sum "$TMPDIR/pi-bin" 2>/dev/null | cut -d' ' -f1) \
  || { log "sha256sum failed on extracted pi binary"; exit 1; }
[ -n "$PI_BINARY_SHA" ] || { log "could not hash extracted pi binary"; exit 1; }
log "pi reference: $PI_REF (binary sha256 $PI_BINARY_SHA)"

# --- Chart + workspace -------------------------------------------------------

# cert-manager first: the controller binary ALWAYS registers its admission
# webhooks (no flag gate — controller/main.go), so webhooks.enabled=false
# merely removes the cert volume and crash-loops the manager on cert load.
# Same manifest/version as e2e-nightly.
log "installing cert-manager (webhook certs are mandatory for the controller)"
kubectl apply -f https://github.com/cert-manager/cert-manager/releases/download/v1.16.0/cert-manager.yaml
kubectl -n cert-manager rollout status deployment/cert-manager --timeout=180s
kubectl -n cert-manager rollout status deployment/cert-manager-webhook --timeout=180s

# Controller-lean: api/mcp off, and NO migrations job — the migrate hook
# runs the API image against postgres, and the reconciler needs neither to
# build pods (the sidecar split is what is under test). Webhooks stay ON
# (see above). externalSecret stays ENABLED (create=true, dummy values):
# the controller Deployment resolves LLMSAFESPACES_INTERNAL_TOKEN from that
# Secret regardless of api.enabled.
log "installing controller-lean chart (api/mcp/migrations off; webhooks on)"
# (US-72.5 flip: relay-only is now the chart default but refuses
# rbac.scope=cluster — this controller-lean harness is not a relay
# surface, so it stays explicitly off. NOTE: no mid-continuation
# comments — see the e2e-nightly helm command's warning.)
# Retried: the chart's seeded RuntimeEnvironment is admission-validated,
# and the ValidatingWebhookConfiguration can register before the
# controller's webhook Service has endpoints ("connection refused",
# run 52207390775). The upgrade is idempotent, so a retry converges.
# The seeded base points at the local registry (allowedImageRegistries
# refuses the ghcr default once the webhook serves).
HELM_OK=0
for attempt in 1 2 3; do
  if helm upgrade --install "$RELEASE" helm \
    -n "$NS" --create-namespace \
    --set api.enabled=false \
    --set mcp.enabled=false \
    --set frontend.enabled=false \
    --set migrations.enabled=false \
    --set rbac.scope=cluster \
    --set relayOnlyKeyDelivery.enabled=false \
    --set "webhooks.allowedImageRegistries[0]=$REG/llmsafespaces/" \
    --set externalSecret.create=true \
    --set "externalSecret.postgresPassword=us2int-pg" \
    --set "externalSecret.redisPassword=us2int-redis" \
    --set controller.image.repository="$REG/llmsafespaces/controller" \
    --set controller.image.tag=ci \
    --set controller.image.pullPolicy=IfNotPresent \
    --set "controller.agentdDelivery.image=${AGENTD_REF}" \
    --set "controller.agentdDelivery.binarySHA256Amd64=${BINARY_SHA}" \
    --set "controller.agentdDelivery.binarySHA256Arm64=${BINARY_SHA}" \
    --set "controller.opencodeDelivery.image=${OPENCODE_REF}" \
    --set "controller.opencodeDelivery.binarySHA256Amd64=${OPENCODE_BINARY_SHA}" \
    --set "controller.opencodeDelivery.binarySHA256Arm64=${OPENCODE_BINARY_SHA}" \
    --set "controller.piDelivery.image=${PI_REF}" \
    --set "controller.piDelivery.binarySHA256Amd64=${PI_BINARY_SHA}" \
    --set "controller.piDelivery.binarySHA256Arm64=${PI_BINARY_SHA}" \
    --set controller.agentdSidecar.enabled=true \
    --set runtimeEnvironments.base.image.repository="$REG/llmsafespaces/runtime-base" \
    --set runtimeEnvironments.base.image.tag=ci \
    --wait --timeout 420s; then
    HELM_OK=1; break
  fi
  log "helm install attempt $attempt failed — retrying in 20s"
  sleep 20
done
[ "$HELM_OK" = 1 ] || { setup_diagnostics; exit 1; }
# #2538 ships an arm64 Workspace default; this kind cluster's nodes are
# amd64, so pin the installed CRD's default to the node arch (else every
# arch-less workspace stays Pending with no node). Pinned by
# local/kind_arch_pin_test.go.
bash hack/kind-pin-workspace-arch.sh

# Webhook bootstrap race: helm --wait covers the Deployment, NOT the
# ValidatingWebhookConfiguration's Service endpoints (and cert-manager's
# cert landing in the pod). Creating the workspace the instant helm
# returns gets "connection refused" from the webhook. Wait for the
# Service to have endpoints, then retry the apply through the window.
WEBHOOK_SVC="${RELEASE}-llmsafespaces-controller-webhook"
log "waiting for webhook endpoints ($WEBHOOK_SVC)"
EPS=""
for i in $(seq 1 60); do
  EPS=$(kubectl -n "$NS" get endpoints "$WEBHOOK_SVC" \
    -o jsonpath='{.subsets[0].addresses[0].ip}' 2>/dev/null || true)
  [ -n "$EPS" ] && break
  sleep 2
done
[ -n "$EPS" ] || { log "webhook service never got endpoints"; setup_diagnostics; exit 1; }

log "creating workspace $WORKSPACE_NAME (retrying through the webhook cert window)"
WS_MANIFEST=$(mktemp)
cat >"$WS_MANIFEST" <<EOF
apiVersion: llmsafespaces.dev/v1
kind: Workspace
metadata:
  name: $WORKSPACE_NAME
spec:
  owner:
    userID: us2-int
  runtime: $REG/llmsafespaces/runtime-base:ci
  storage:
    size: 1Gi
EOF
WS_APPLIED=0
for i in $(seq 1 15); do
  if kubectl -n "$NS" apply -f "$WS_MANIFEST"; then WS_APPLIED=1; break; fi
  log "workspace apply failed (attempt $i) — retrying"
  sleep 4
done
rm -f "$WS_MANIFEST"
[ "$WS_APPLIED" = "1" ] || { log "workspace apply kept failing (webhook unreachable?)"; setup_diagnostics; exit 1; }

POD=""
for i in $(seq 1 60); do
  POD=$(kubectl -n "$NS" get pods -l llmsafespaces.dev/workspace="$WORKSPACE_NAME" \
    -o jsonpath='{.items[0].metadata.name}' 2>/dev/null || true)
  [ -n "$POD" ] && break
  sleep 2
done
[ -n "$POD" ] || { log "workspace pod never appeared"; kubectl -n "$NS" get events --sort-by=.lastTimestamp | tail -20; exit 1; }
log "pod: $POD — waiting Ready (opencode cold boot; startup budget 3min)"
kubectl -n "$NS" wait --for=condition=Ready "pod/$POD" --timeout=300s \
  || { kubectl -n "$NS" describe pod "$POD"; exit 1; }

jq_field() { kubectl -n "$NS" get pod "$POD" -o json | jq -r "$1"; }
socket_json() { # $1: id, $2: method — one Appendix-A round trip from inside the pod
  kubectl -n "$NS" exec "$POD" -c workspace -- bash -c \
    "exec 3<>/dev/tcp/127.0.0.1/4099; printf '{\"v\":1,\"id\":$1,\"method\":\"$2\",\"params\":{}}' >&3; head -c 65536 <&3" 2>/dev/null \
    || echo ""
}
# The server writes ONE JSON reply and closes (control_socket.go: one
# request per connection), so the read ends at EOF; 64 KiB only bounds a
# misbehaving peer. Never cap it near the reply size: a 400-byte cap cut
# the grown `status` reply mid-object, jq failed, and K5 read child_pid 0
# on every run (52202087170: the reply carried "child_pid":32).

# --- K1: native-sidecar start ordering ---------------------------------------
# Step-1 migration: platform-init replaces credential-setup in the chain.
TERM_PINIT=$(jq_field '.status.initContainerStatuses[]? | select(.name=="platform-init") | .state.terminated.finishedAt // .lastState.terminated.finishedAt // empty')
START_SIDECAR=$(jq_field '.status.initContainerStatuses[]? | select(.name=="agentd") | .state.running.startedAt // .state.terminated.startedAt // empty')
START_MAIN=$(jq_field '.status.containerStatuses[0].state.running.startedAt // empty')
# Pod-status timestamps have 1-second granularity: platform-init can
# finish in the SAME second the sidecar starts (native sidecars begin
# immediately after the prior init completes) — a tie is correct, not a
# violation. The load-bearing ordering is sidecar-start ≤ main-start
# (the #857 gate). Parse to epoch and compare with ties allowed.
if [ -n "$TERM_PINIT" ] && [ -n "$START_SIDECAR" ] && [ -n "$START_MAIN" ]; then
  T_CRED=$(date -u -d "$TERM_PINIT" +%s 2>/dev/null || echo 0)
  T_SC=$(date -u -d "$START_SIDECAR" +%s 2>/dev/null || echo 0)
  T_MAIN=$(date -u -d "$START_MAIN" +%s 2>/dev/null || echo 0)
  if [ "$T_CRED" -gt 0 ] && [ "$T_SC" -gt 0 ] && [ "$T_MAIN" -gt 0 ] \
    && [ "$T_CRED" -le "$T_SC" ] && [ "$T_SC" -le "$T_MAIN" ]; then
    pass K1 "platform-init@$TERM_PINIT ≤ sidecar@$START_SIDECAR ≤ main@$START_MAIN"
  else
    fail K1 "ordering: pinit=$TERM_PINIT sidecar=$START_SIDECAR main=$START_MAIN (epoch $T_CRED/$T_SC/$T_MAIN)"
  fi
else
  fail K1 "missing timestamps: pinit=$TERM_PINIT sidecar=$START_SIDECAR main=$START_MAIN"
fi

# --- K9: platform-init is [binary, subcommand] — no shell, pinned image -----
# The 2026-08-25 incident class: platform boot logic executing from the
# runtime image. Post-migration the init container must run the overlay
# binary directly (Command = /agentd/.../workspace-agentd, Args =
# ["init-fs"]) and actually build the US-35.7 symlink farm on the PVC.
PINIT_CMD=$(jq_field '.spec.initContainers[]? | select(.name=="platform-init") | .command[0] // empty')
PINIT_ARG=$(jq_field '.spec.initContainers[]? | select(.name=="platform-init") | .args[0] // empty')
PINIT_IMG=$(jq_field '.spec.initContainers[]? | select(.name=="platform-init") | .image // empty')
LEGACY_INITS=$(jq_field '[.spec.initContainers[]? | select(.name=="credential-setup" or .name=="workspace-dirs")] | length')
SSH_TARGET=$(kubectl -n "$NS" exec "$POD" -c workspace -- readlink /home/sandbox/.ssh 2>/dev/null || echo "")
AUTH_TARGET=$(kubectl -n "$NS" exec "$POD" -c workspace -- readlink /workspace/.local/opencode/auth.json 2>/dev/null || echo "")
if [ "$PINIT_CMD" = "/agentd/usr/local/bin/workspace-agentd" ] && [ "$PINIT_ARG" = "init-fs" ] \
  && printf '%s' "$PINIT_IMG" | grep -q "$REG/llmsafespaces/agentd" \
  && [ "$LEGACY_INITS" = "0" ] \
  && [ "$SSH_TARGET" = "/sandbox-runtime/rt/ssh" ] \
  && [ "$AUTH_TARGET" = "/sandbox-runtime/rt/auth.json" ]; then
  pass K9 "platform-init=[$PINIT_CMD ${PINIT_ARG}] img=pinned; farm .ssh→rt/ssh auth.json→rt/auth.json; legacy inits=0"
else
  fail K9 "cmd=$PINIT_ARG/$PINIT_CMD img=$PINIT_IMG legacy=$LEGACY_INITS ssh→${SSH_TARGET:-none} auth→${AUTH_TARGET:-none}"
fi

# --- K12: main container runs the overlay supervisor directly (step 2) -------
# The baked entrypoint (runtime-image platform logic — the 2026-08-25
# stale-base supply chain) must be bypassed: Command = the overlay
# binary, args = supervise-opencode, and the relocated entrypoint env
# present (OPENCODE_CONFIG points at the US-4b agentd-config mount).
# The #863 verify moved INTO the supervisor (self-hash, exit 81).
MAIN_CMD=$(jq_field '.spec.containers[0].command[0] // empty')
MAIN_ARG=$(jq_field '.spec.containers[0].args[0] // empty')
ENV_CONFIG=$(jq_field '[.spec.containers[0].env[]? | select(.name=="OPENCODE_CONFIG") | .value] | .[0] // empty')
ENV_XDG=$(jq_field '[.spec.containers[0].env[]? | select(.name=="XDG_DATA_HOME") | .value] | .[0] // empty')
ENV_EVT=$(jq_field '[.spec.containers[0].env[]? | select(.name=="OPENCODE_EXPERIMENTAL_EVENT_SYSTEM") | .value] | .[0] // empty')
ENV_PWREF=$(jq_field '[.spec.containers[0].env[]? | select(.name=="OPENCODE_SERVER_PASSWORD") | .valueFrom.secretKeyRef.key] | .[0] // empty')
if [ "$MAIN_CMD" = "/agentd/usr/local/bin/workspace-agentd" ] && [ "$MAIN_ARG" = "supervise-opencode" ] \
  && [ "$ENV_CONFIG" = "/agentd-config/agent-config.json" ] \
  && [ "$ENV_XDG" = "/workspace/.local" ] \
  && [ "$ENV_EVT" = "true" ] && [ "$ENV_PWREF" = "password" ]; then
  pass K12 "main=[overlay supervise-opencode]; env: config/xdg/event/password-ref all present"
else
  fail K12 "cmd=$MAIN_CMD arg=$MAIN_ARG config=$ENV_CONFIG xdg=$ENV_XDG evt=$ENV_EVT pwref=$ENV_PWREF"
fi

# --- K2: #857 stamp present in the config opencode first read ----------------
# US-4b: the config lives on the RO /agentd-config mount in the workspace
# container (the sidecar's writer put it there).
MCP_ENTRY=$(kubectl -n "$NS" exec "$POD" -c workspace -- \
  grep -c 'llmsafespaces' /agentd-config/agent-config.json 2>/dev/null || echo 0)
if [ "$MCP_ENTRY" -ge 1 ]; then
  pass K2 "agent-config.json carries the llmsafespaces MCP entry at first boot"
else
  fail K2 "no llmsafespaces entry in agent-config.json"
fi

# --- K3: cross-uid file modes + US-4b mount topology -------------------------
# Pre-US-4b: agent-config/admin-prompt on /sandbox-runtime (0640 bridge).
# US-4b: agent-config on the RO /agentd-config mount; admin-prompt and
# the whole agentd-secrets volume ABSENT from the workspace container
# (sidecar-only by mount topology, V2); rt dirs group-writable (0770)
# for the uid-2000 reload path (V3 + class-C tool consumption).
MODE_CFG=$(kubectl -n "$NS" exec "$POD" -c workspace -- stat -c %a /agentd-config/agent-config.json 2>/dev/null || echo "?")
MODE_PROMPT=$(kubectl -n "$NS" exec "$POD" -c workspace -- stat -c %a /sandbox-runtime/admin-prompt.md 2>/dev/null || echo "absent")
MODE_PW=$(kubectl -n "$NS" exec "$POD" -c workspace -- stat -c %a /sandbox-cfg/password 2>/dev/null || echo "?")
MODE_RT=$(kubectl -n "$NS" exec "$POD" -c workspace -- stat -c %a /sandbox-runtime/rt 2>/dev/null || echo "?")
SECRETS_VOL=$(kubectl -n "$NS" exec "$POD" -c workspace -- sh -c 'test -d /agentd-secrets && echo present || echo absent' 2>/dev/null || echo absent)
CFG_RO=$(kubectl -n "$NS" exec "$POD" -c workspace -- sh -c 'test -w /agentd-config && echo rw || echo ro' 2>/dev/null || echo "?")
# secrets-env (materialized by the uid-2000 sidecar on the sidecar-only
# agentd-secrets volume) is checked by K3-secrets-env below, from a debug
# container with a shell and the real mount; the workspace container must
# not see the volume at all (SECRETS_VOL above).
if [ "$MODE_CFG" = "640" ] && [ "$MODE_PROMPT" = "absent" ] && [ "$MODE_PW" = "600" ] \
   && [ "$MODE_RT" = "770" ] && [ "$SECRETS_VOL" = "absent" ] && [ "$CFG_RO" = "ro" ]; then
  pass K3 "agent-config=$MODE_CFG(RO mount) admin-prompt=$MODE_PROMPT password=$MODE_PW rt=$MODE_RT agentd-secrets=$SECRETS_VOL (secrets-env: K3-secrets-env)"
else
  fail K3 "agent-config=$MODE_CFG admin-prompt=$MODE_PROMPT password=$MODE_PW rt=$MODE_RT agentd-secrets=$SECRETS_VOL cfg-mount=$CFG_RO (want 640/absent/600/770/absent/ro)"
fi

# --- K4: in-pod control-socket round trip ------------------------------------
HELLO=$(socket_json 7 hello)
if printf '%s' "$HELLO" | grep -q '"supervisor":"supervise-opencode"'; then
  pass K4 "hello over 127.0.0.1:4099 answered: $(printf '%s' "$HELLO" | head -c 80)"
else
  fail K4 "socket hello got: $HELLO"
fi

# --- K16: sidecar resource-pressure reads the WORKSPACE's memory -----------
# The 2026-12-28 canary (0.44.80 sidecar re-flip): the sidecar's board
# pressure reporter was never started, and its local memory seams read
# the SIDECAR's own cgroup (no limit → node meminfo). Proof on a real
# kubelet: the reporter's first-sample log line (memory_source.go /
# board_pressure.go logBoardPressureSourceTransition) names
# source=control_socket and carries the WORKSPACE container's memory.max
# as mem_limit_bytes with a non-zero mem_avail_bytes (a boot-window
# blind line — the supervisor not yet listening — may precede it and is
# skipped; the recovery line carries the numbers); the socket's metrics carry the reclaim credit field; and the misleading
# "memory.current unreadable" boot warning is gone. The reporter samples
# every 30s (first tick at +30s) — bounded wait 120s.
WS_MAX=$(kubectl -n "$NS" exec "$POD" -c workspace -- cat /sys/fs/cgroup/memory.max 2>/dev/null | tr -d '[:space:]' || echo "?")
K16_LINE=""
for i in $(seq 1 24); do
  K16_LINE=$(kubectl -n "$NS" logs "$POD" -c agentd 2>/dev/null \
    | grep '"msg":"board: resource-pressure memory source' | grep '"source":"control_socket"' \
    | grep -v '"mem_source_unavailable":true' | tail -1 || true)
  [ -n "$K16_LINE" ] && break
  sleep 5
done
K16_LIMIT=$(printf '%s' "$K16_LINE" | jq -r '.mem_limit_bytes // 0' 2>/dev/null || echo 0)
K16_AVAIL=$(printf '%s' "$K16_LINE" | jq -r '.mem_avail_bytes // 0' 2>/dev/null || echo 0)
K16_BLIND=$(printf '%s' "$K16_LINE" | jq -r '.mem_source_unavailable // false' 2>/dev/null || echo "?")
K16_METRICS=$(socket_json 16 metrics)
K16_HAS_RECL=$(printf '%s' "$K16_METRICS" | jq -r '.result.cgroup | has("memory_reclaimable_file_bytes")' 2>/dev/null || echo false)
K16_UNREADABLE=$(kubectl -n "$NS" logs "$POD" -c agentd 2>/dev/null | grep -c 'memory.current unreadable' || true)
if [ "$WS_MAX" = "max" ]; then
  # An unlimited workspace container: the single-container fallback
  # (node meminfo) is the documented semantics — real, non-zero memory.
  WS_MAX_OK=$([ "${K16_LIMIT:-0}" -gt 0 ] 2>/dev/null && echo yes || echo no)
else
  WS_MAX_OK=$([ "$K16_LIMIT" = "$WS_MAX" ] && echo yes || echo no)
fi
if [ -n "$K16_LINE" ] && [ "$WS_MAX_OK" = "yes" ] && [ "${K16_AVAIL:-0}" -gt 0 ] 2>/dev/null \
   && [ "$K16_BLIND" = "false" ] && [ "$K16_HAS_RECL" = "true" ] && [ "${K16_UNREADABLE:-0}" -eq 0 ]; then
  pass K16 "sidecar resource-pressure reads the workspace cgroup via the control socket: limit=$K16_LIMIT (workspace memory.max=$WS_MAX) avail=$K16_AVAIL, reclaim field present, no 'memory.current unreadable'"
else
  fail K16 "line=[$(printf '%s' "$K16_LINE" | head -c 300)] limit=$K16_LIMIT ws_max=$WS_MAX avail=$K16_AVAIL blind=$K16_BLIND reclaim_field=$K16_HAS_RECL unreadable_lines=$K16_UNREADABLE"
fi

# --- K5: child crash → respawn + marker --------------------------------------
OLD_CHILD=$(printf '%s' "$(socket_json 8 status)" | jq -r '.result.child_pid // 0' 2>/dev/null || echo 0)
if [ "${OLD_CHILD:-0}" -gt 0 ] 2>/dev/null; then
  kubectl -n "$NS" exec "$POD" -c workspace -- sh -c "kill -9 $OLD_CHILD" >/dev/null 2>&1 || true
  NEW_CHILD=0
  for i in $(seq 1 45); do
    NEW_CHILD=$(printf '%s' "$(socket_json 9 status)" | jq -r '.result.child_pid // 0' 2>/dev/null || echo 0)
    [ "$NEW_CHILD" -gt 0 ] 2>/dev/null && [ "$NEW_CHILD" != "$OLD_CHILD" ] && break
    sleep 2
  done
  MARKER=$(kubectl -n "$NS" exec "$POD" -c workspace -- \
    cat /sandbox-runtime/last-restart-reason.json 2>/dev/null || echo "")
  # The supervisor classifies ANY SIGKILL as potential-OOM (isOOMExit: SIGKILL
  # is what the OOM killer sends — externally-killed and OOM-killed are
  # indistinguishable BY DESIGN). Our kill -9 therefore yields "oom", not
  # "crash"; either marker proves the crash path recorded the restart.
  MARKER_OK=$(printf '%s' "$MARKER" | jq -r '.reason // empty' 2>/dev/null)
  if [ "$NEW_CHILD" -gt 0 ] 2>/dev/null && [ "$NEW_CHILD" != "$OLD_CHILD" ] \
    && { [ "$MARKER_OK" = "crash" ] || [ "$MARKER_OK" = "oom" ]; }; then
    pass K5 "child $OLD_CHILD → $NEW_CHILD respawned; crash marker recorded"
  else
    fail K5 "child $OLD_CHILD → ${NEW_CHILD:-?}; marker: $(printf '%s' "$MARKER" | head -c 80)"
  fi
else
  fail K5 "could not read child pid over the socket: $(socket_json 8 status | head -c 300)"
fi

# --- K6/K7: container-level restart isolation (crictl via the kind node) -----
NODE_CONTAINER=$(docker ps --filter "name=${CLUSTER_NAME}-control-plane" --format '{{.ID}}' | head -1)
[ -n "$NODE_CONTAINER" ] || log "K6/K7: no docker container matched ${CLUSTER_NAME}-control-plane"
CRICTL_BIN=""
if [ -n "$NODE_CONTAINER" ]; then
  CRICTL_BIN=$(docker exec "$NODE_CONTAINER" sh -c \
    'command -v crictl 2>/dev/null || { [ -x /usr/local/bin/crictl ] && echo /usr/local/bin/crictl; }' \
    2>/dev/null | head -1)
  [ -n "$CRICTL_BIN" ] || log "K6/K7: crictl not found on node ${NODE_CONTAINER}"
fi
crictl_cid() { # $1: pod NAME, $2: container name
  # crictl's container podSandboxId is the SANDBOX CONTAINER id — NOT the
  # pod's Kubernetes metadata.uid (run 32430854469: matching by uid found
  # nothing, crictl stop "" no-oped, restartCounts never moved). Resolve
  # the sandbox by pod name first, then the container within it.
  local sbid
  sbid=$(docker exec "$NODE_CONTAINER" "$CRICTL_BIN" pods --name "^$1$" -q 2>/dev/null | head -1)
  [ -n "$sbid" ] || return 1
  docker exec "$NODE_CONTAINER" "$CRICTL_BIN" ps --pod "$sbid" --name "^$2$" -q 2>/dev/null | head -1
}
if [ -n "$NODE_CONTAINER" ] && [ -n "$CRICTL_BIN" ]; then
  # K6: stop the SIDECAR → only it restarts; opencode keeps serving.
  SC_BEFORE=$(jq_field '.status.initContainerStatuses[]? | select(.name=="agentd") | .restartCount // 0')
  MAIN_BEFORE=$(jq_field '.status.containerStatuses[0].restartCount')
  # K11 baseline: the first-boot batch's identity (inode + mtime). The
  # restarted sidecar must keep it (last-good), never rewrite it. Read
  # from the workspace container: the agentd image is FROM scratch (no
  # stat); rt/ is 0770 gid 1000, so uid 1000 can stat inside it.
  BATCH_ID_BEFORE=$(kubectl -n "$NS" exec "$POD" -c workspace -- stat -c '%i %Y' /sandbox-runtime/rt/secrets.json 2>/dev/null || echo "")
  SC_CID=$(crictl_cid "$POD" agentd)
  docker exec "$NODE_CONTAINER" crictl stop --timeout 5 "$SC_CID" >/dev/null 2>&1 || true
  sleep 30
  SC_AFTER=$(jq_field '.status.initContainerStatuses[]? | select(.name=="agentd") | .restartCount // 0')
  MAIN_AFTER=$(jq_field '.status.containerStatuses[0].restartCount')
  OC_UP=$(kubectl -n "$NS" exec "$POD" -c workspace -- bash -c \
    'exec 3<>/dev/tcp/127.0.0.1/4096 && echo up' 2>/dev/null || echo down)
  if [ "$SC_AFTER" -gt "$SC_BEFORE" ] && [ "$MAIN_AFTER" = "$MAIN_BEFORE" ] && [ "$OC_UP" = "up" ]; then
    pass K6 "sidecar restarts ${SC_BEFORE}→${SC_AFTER}; main ${MAIN_BEFORE}→${MAIN_AFTER}; :4096 $OC_UP"
  else
    fail K6 "sidecar ${SC_BEFORE}→${SC_AFTER}; main ${MAIN_BEFORE}→${MAIN_AFTER}; :4096 $OC_UP"
  fi

  # K7: stop the WORKSPACE container → it restarts; the sidecar does NOT.
  SC_BEFORE=$(jq_field '.status.initContainerStatuses[]? | select(.name=="agentd") | .restartCount // 0')
  MAIN_BEFORE=$(jq_field '.status.containerStatuses[0].restartCount')
  MAIN_CID=$(crictl_cid "$POD" workspace)
  docker exec "$NODE_CONTAINER" "$CRICTL_BIN" stop --timeout 5 "$MAIN_CID" >/dev/null 2>&1 || true
  MAIN_AFTER=$MAIN_BEFORE
  for i in $(seq 1 60); do
    MAIN_AFTER=$(jq_field '.status.containerStatuses[0].restartCount')
    [ "$MAIN_AFTER" -gt "$MAIN_BEFORE" ] && break
    sleep 2
  done
  kubectl -n "$NS" wait --for=condition=Ready "pod/$POD" --timeout=300s >/dev/null 2>&1 || true
  SC_AFTER=$(jq_field '.status.initContainerStatuses[]? | select(.name=="agentd") | .restartCount // 0')
  if [ "$MAIN_AFTER" -gt "$MAIN_BEFORE" ] && [ "$SC_AFTER" = "$SC_BEFORE" ]; then
    pass K7 "main restarts ${MAIN_BEFORE}→${MAIN_AFTER}; sidecar ${SC_BEFORE}→${SC_AFTER} (survives)"
  else
    fail K7 "main ${MAIN_BEFORE}→${MAIN_AFTER}; sidecar ${SC_BEFORE}→${SC_AFTER}"
  fi

  # K11: sidecar restart is idempotent for the boot secrets pull.
  # K6 stopped the sidecar once, so restartCount >= 1 and the CURRENT
  # container instance re-ran the boot phase. US-70.2 replaced the old
  # skip-the-API guard with a CONDITIONAL pull on every boot: with a prior
  # batch on disk the restart makes exactly ONE attempt (no retry/backoff
  # loop; TestRunBootstrapCommand_LastGoodBatchSkipsRetry) and, with the
  # API off in this topology, keeps the last-good batch untouched. So:
  #   - current instance: zero retry lines and exactly one outcome line,
  #     which is "keeping last-good batch" or a 304; never a degrade to
  #     empty, never a fresh write;
  #   - the batch file's inode+mtime are unchanged across the restart;
  #   - the previous instance (first boot) shows the bounded retry.
  # A regression here means every sidecar restart hammers a possibly-down
  # API (retry loop) or clobbers the pod's last-good secrets.
  SC_RESTARTS=$(jq_field '.status.initContainerStatuses[]? | select(.name=="agentd") | .restartCount // 0')
  CURR_LOG=$(kubectl -n "$NS" logs "$POD" -c agentd 2>/dev/null | grep '^bootstrap:' || true)
  CURR_RETRY=$(printf '%s\n' "$CURR_LOG" | grep -c '^bootstrap: fetch attempt' || true)
  CURR_OUTCOME=$(printf '%s\n' "$CURR_LOG" | grep -cE '^bootstrap: (fetch failed|secrets unchanged|success|token file)' || true)
  CURR_KEEP=$(printf '%s\n' "$CURR_LOG" | grep -cE 'keeping last-good batch|secrets unchanged \(304\)' || true)
  PREV_BS=$(kubectl -n "$NS" logs "$POD" -c agentd --previous 2>/dev/null | grep -c '^bootstrap:' || true)
  BATCH_ID_AFTER=$(kubectl -n "$NS" exec "$POD" -c workspace -- stat -c '%i %Y' /sandbox-runtime/rt/secrets.json 2>/dev/null || echo "")
  if [ "$SC_RESTARTS" -gt 0 ] 2>/dev/null && [ "${CURR_RETRY:-1}" -eq 0 ] \
    && [ "${CURR_OUTCOME:-0}" -eq 1 ] && [ "${CURR_KEEP:-0}" -eq 1 ] \
    && [ "${PREV_BS:-0}" -ge 1 ] \
    && [ -n "$BATCH_ID_BEFORE" ] && [ "$BATCH_ID_AFTER" = "$BATCH_ID_BEFORE" ]; then
    pass K11 "sidecar restarted ${SC_RESTARTS}x; restart pull: 1 attempt, 0 retries, last-good kept (batch ${BATCH_ID_AFTER} unchanged); first boot=${PREV_BS} lines"
  else
    fail K11 "restarts=$SC_RESTARTS current: retries=${CURR_RETRY:-?} outcomes=${CURR_OUTCOME:-?} keep=${CURR_KEEP:-?} previous=${PREV_BS:-?} batch ${BATCH_ID_BEFORE:-none}→${BATCH_ID_AFTER:-none}; log: $(printf '%s' "$CURR_LOG" | head -c 200)"
  fi
else
  log "SKIP K6/K7 (no docker exec into kind node / crictl unavailable)"
  RESULTS+=("SKIP K6 — crictl unavailable on node" "SKIP K7 — crictl unavailable on node" "SKIP K11 — crictl unavailable on node")
fi

# --- K3-secrets-env: a materialized env secret lands 0640 uid 2000 gid 1000 --
# K3's original secrets-env stat ran in the agentd container. That image is
# FROM scratch (no stat), so it always read "absent", which K3 accepted: the
# check passed without ever looking at the file. Here the file is made to
# exist and is inspected from a container that has a shell AND the real
# mount, then the check proves it can go red:
#   1. an ephemeral debug container (the workspace image, uid 2000/gid 1000,
#      restricted securityContext) mounts the sidecar-only agentd-secrets
#      volume;
#   2. the agentd sidecar's own binary materializes a one-entry env-secret
#      batch (`kubectl exec -c agentd`: the container's env, so the
#      production cross-uid profile and the /agentd-secrets/secrets-env
#      coordinate apply);
#   3. K3-secrets-env: the file must read exactly "640 2000 1000"
#      (absent, any other mode, owner or group fails);
#   4. K3-selftest: a planted 0644 and a removed file must both be
#      rejected by the same predicate, and a re-materialize must be
#      accepted again.
# Runs last on this pod (K8 deletes it next): materialize rewrites the
# pod's materialized state, which no later check on this pod may depend on.
# Every kubectl/jq statement here is guarded: under set -euo pipefail an
# unguarded transient failure would kill the lane before K8 and lose the
# K8–K15 verdicts. Failures surface as K3-* FAIL verdicts instead.
k3_env_verdict() { # $1: "mode uid gid" from stat, or "absent" → ok|bad
  if [ "$1" = "640 2000 1000" ]; then echo ok; else echo bad; fi
}
K3_DBG=k3-probe
K3_ENV=/agentd-secrets/secrets-env
K3_BATCH=/agentd-secrets/k3-probe-batch.json
WS_IMAGE=$(jq_field '.spec.containers[0].image') || WS_IMAGE=""
SC_BIN=$(jq_field '.spec.initContainers[]? | select(.name=="agentd") | .command[0] // empty') || SC_BIN=""
SC_BATCH=$(jq_field '[.spec.initContainers[]? | select(.name=="agentd") | .env[]? | select(.name=="LLMSAFESPACE_BOOTSTRAP_SECRETS_OUT") | .value] | .[0] // empty') || SC_BATCH=""
K3_PATCH=$(jq -nc --arg img "$WS_IMAGE" --arg n "$K3_DBG" '{spec:{ephemeralContainers:[{
  name:$n, image:$img, imagePullPolicy:"IfNotPresent",
  command:["sh","-c","until [ -f /tmp/k3-done ]; do sleep 1; done"],
  volumeMounts:[{name:"agentd-secrets",mountPath:"/agentd-secrets"}],
  securityContext:{runAsUser:2000,runAsGroup:1000,runAsNonRoot:true,
    allowPrivilegeEscalation:false,capabilities:{drop:["ALL"]},
    seccompProfile:{type:"RuntimeDefault"}}}]}}') || K3_PATCH=""
k3_dbg() { kubectl -n "$NS" exec "$POD" -c "$K3_DBG" -- sh -c "$1"; }
k3_dbg_in() { kubectl -n "$NS" exec -i "$POD" -c "$K3_DBG" -- sh -c "$1"; }  # stdin → $1
k3_stat() { k3_dbg "stat -c '%a %u %g' $K3_ENV 2>/dev/null || echo absent" 2>/dev/null || echo absent; }
k3_materialize() { # $1: batch path → exit code of the sidecar's materializer
  local rc=0
  kubectl -n "$NS" exec "$POD" -c agentd -- "$SC_BIN" materialize --from "$1" >/dev/null 2>&1 || rc=$?
  echo "$rc"
}
K3_UP=""
if kubectl -n "$NS" patch pod "$POD" --subresource=ephemeralcontainers --type=strategic -p "$K3_PATCH" >/dev/null 2>&1; then
  for i in $(seq 1 60); do
    K3_UP=$(jq_field ".status.ephemeralContainerStatuses[]? | select(.name==\"$K3_DBG\") | .state.running.startedAt // empty") || K3_UP=""
    [ -n "$K3_UP" ] && break
    sleep 2
  done
fi
if [ -z "$K3_UP" ] || [ -z "$SC_BIN" ]; then
  fail K3-secrets-env "debug container not running (started=${K3_UP:-no}) or sidecar binary unknown (${SC_BIN:-none}): $(jq_field ".status.ephemeralContainerStatuses[]? | select(.name==\"$K3_DBG\") | .state" | tr -d '\n' | head -c 200)"
  fail K3-selftest "no debug container"
else
  printf '%s' '[{"name":"k3-probe","type":"env-secret","plaintext":"k3","metadata":{"var_name":"K3_PROBE"}}]' \
    | k3_dbg_in "cat > $K3_BATCH && chmod 0640 $K3_BATCH" >/dev/null 2>&1 || true
  RC1=$(k3_materialize "$K3_BATCH")
  S1=$(k3_stat)
  if [ "$RC1" = 0 ] && [ "$(k3_env_verdict "$S1")" = ok ]; then
    pass K3-secrets-env "materialized env secret: mode/uid/gid=$S1 (want 640 2000 1000), read from a debug container on the real mount"
  else
    fail K3-secrets-env "materialize rc=$RC1; secrets-env=$S1 (want 640 2000 1000)"
  fi
  # Self-test: the predicate must reject a planted wrong mode and an
  # absent file, and accept the re-materialized file again.
  k3_dbg "chmod 0644 $K3_ENV" >/dev/null 2>&1 || true
  S2=$(k3_stat)
  k3_dbg "rm -f $K3_ENV" >/dev/null 2>&1 || true
  S3=$(k3_stat)
  RC4=$(k3_materialize "$K3_BATCH")
  S4=$(k3_stat)
  log "K3-selftest: planted-0644 → '$S2' $(k3_env_verdict "$S2"); removed → '$S3' $(k3_env_verdict "$S3"); re-materialized (rc=$RC4) → '$S4' $(k3_env_verdict "$S4")"
  if [ "${S2%% *}" = 644 ] && [ "$(k3_env_verdict "$S2")" = bad ] \
    && [ "$S3" = absent ] && [ "$(k3_env_verdict "$S3")" = bad ] \
    && [ "$RC4" = 0 ] && [ "$(k3_env_verdict "$S4")" = ok ]; then
    pass K3-selftest "planted 0644 → '$S2' rejected; removed → rejected; re-materialized → '$S4' accepted"
  else
    fail K3-selftest "planted-0644='$S2' removed='$S3' rematerialized(rc=$RC4)='$S4' (want 644… bad / absent bad / 640 2000 1000 ok)"
  fi
  # Restore the pod's own batch (best effort; K8 deletes the pod next).
  k3_dbg "rm -f $K3_BATCH" >/dev/null 2>&1 || true
  if [ -n "$SC_BATCH" ]; then k3_materialize "$SC_BATCH" >/dev/null || true; fi
  k3_dbg "touch /tmp/k3-done" >/dev/null 2>&1 || true
fi

# --- K8: termination drains within the grace budget ---------------------------
START=$(date +%s)
kubectl -n "$NS" delete "pod/$POD" --wait=true >/dev/null 2>&1
ELAPSED=$(( $(date +%s) - START ))
if [ "$ELAPSED" -le 30 ]; then
  pass K8 "pod delete completed in ${ELAPSED}s (terminationGracePeriod 5s + API overhead)"
else
  fail K8 "pod delete took ${ELAPSED}s"
fi

# --- K10: resumed legacy PVC — planted state replaced, pod boots --------------
# The force-upgrade path: an OLD workspace's PVC carries weeks of pre-
# migration state (real .secrets dir with user-era files, a real-file
# auth.json from pre-US-35.7). The recreated pod must replace the managed
# paths and reach Ready. K8 above deleted the pod — wait for the
# controller's recreation first, then plant as uid 1000 from inside.
POD=""
for i in $(seq 1 60); do
  POD=$(kubectl -n "$NS" get pods -l llmsafespaces.dev/workspace="$WORKSPACE_NAME" \
    -o jsonpath='{.items[0].metadata.name}' 2>/dev/null || true)
  [ -n "$POD" ] && break
  sleep 2
done
if [ -n "$POD" ]; then
  kubectl -n "$NS" wait --for=condition=Ready "pod/$POD" --timeout=300s >/dev/null 2>&1 || true
fi
kubectl -n "$NS" exec "$POD" -c workspace -- mkdir -p /home/sandbox/.secrets/junk >/dev/null 2>&1 || true
kubectl -n "$NS" exec "$POD" -c workspace -- sh -c 'echo legacy > /home/sandbox/.secrets/junk/f' >/dev/null 2>&1 || true
kubectl -n "$NS" exec "$POD" -c workspace -- mkdir -p /workspace/.local/opencode >/dev/null 2>&1 || true
kubectl -n "$NS" exec "$POD" -c workspace -- sh -c 'echo legacy-auth > /workspace/.local/opencode/auth.json' >/dev/null 2>&1 || true
# Pod names are DETERMINISTIC (podName(ws,UID)) — the recreated pod
# carries the same name (kind run 3's K10 spun forever on a name-diff
# that can never differ). Detect recreation via creationTimestamp
# instead: wait for a pod strictly younger than the delete.
OLD_POD="$POD"
DELETE_TS=$(date -u +%Y-%m-%dT%H:%M:%SZ)
kubectl -n "$NS" delete "pod/$POD" --wait=true >/dev/null 2>&1
POD=""
for i in $(seq 1 90); do
  CAND=$(kubectl -n "$NS" get pods -l llmsafespaces.dev/workspace="$WORKSPACE_NAME" \
    -o jsonpath='{.items[0].metadata.name}' 2>/dev/null || true)
  CTS=$(kubectl -n "$NS" get pods -l llmsafespaces.dev/workspace="$WORKSPACE_NAME" \
    -o jsonpath='{.items[0].metadata.creationTimestamp}' 2>/dev/null || true)
  if [ -n "$CAND" ] && [ -n "$CTS" ] && [[ "$CTS" > "$DELETE_TS" ]]; then
    POD="$CAND"; break
  fi
  sleep 2
done
if [ -n "$POD" ] \
  && kubectl -n "$NS" wait --for=condition=Ready "pod/$POD" --timeout=300s >/dev/null 2>&1; then
  NEW_SECRETS=$(kubectl -n "$NS" exec "$POD" -c workspace -- readlink /home/sandbox/.secrets 2>/dev/null || echo "")
  JUNK_GONE=$(kubectl -n "$NS" exec "$POD" -c workspace -- sh -c 'ls /sandbox-runtime/rt/secrets/junk 2>/dev/null || echo gone' 2>/dev/null || echo gone)
  NEW_AUTH=$(kubectl -n "$NS" exec "$POD" -c workspace -- readlink /workspace/.local/opencode/auth.json 2>/dev/null || echo "")
  if [ "$NEW_SECRETS" = "/sandbox-runtime/rt/secrets" ] && [ "$JUNK_GONE" = "gone" ] \
    && [ "$NEW_AUTH" = "/sandbox-runtime/rt/auth.json" ]; then
    pass K10 "recreated pod $POD Ready; planted .secrets/auth.json replaced with farm links; junk wiped"
  else
    fail K10 "secrets→${NEW_SECRETS:-none} junk=$JUNK_GONE auth→${NEW_AUTH:-none}"
  fi
else
  fail K10 "pod did not recreate+Ready after delete (old=$OLD_POD new=${POD:-none})"
fi

# --- K13: the incident class — DEGRADED runtime base boots clean ---------------
# 2026-08-25 regression form: a base whose baked agentd and entrypoints
# are GONE must still boot Ready. Design 0053 S3 made this THE mode (the
# stripped base ships no platform binaries), so K13 is now a tautology
# kept as a canary: if it ever fails again, platform logic has leaked
# back into the base dependency. The rm -f below no-ops on the stripped
# base and remains correct for older bases under test.
log "building degraded runtime base (baked agentd + entrypoints removed)"
DEGRADED_TAG="$REG/llmsafespaces/runtime-base:degraded"
docker build --network host -t "$DEGRADED_TAG" -f - "$TMPDIR" <<EOF
FROM $REG/llmsafespaces/runtime-base:ci
USER root
RUN rm -f /usr/local/bin/workspace-agentd \
           /usr/local/bin/entrypoint-opencode.sh \
           /usr/local/bin/entrypoint-common.sh
USER sandbox
EOF
docker push "$DEGRADED_TAG" >/dev/null

WS2_NAME="$WORKSPACE_NAME-degraded"
kubectl -n "$NS" apply -f - <<EOF
apiVersion: llmsafespaces.dev/v1
kind: Workspace
metadata:
  name: $WS2_NAME
spec:
  owner:
    userID: us2-int
  runtime: $DEGRADED_TAG
  storage:
    size: 1Gi
EOF
POD2=""
for i in $(seq 1 60); do
  POD2=$(kubectl -n "$NS" get pods -l llmsafespaces.dev/workspace="$WS2_NAME" \
    -o jsonpath='{.items[0].metadata.name}' 2>/dev/null || true)
  [ -n "$POD2" ] && break
  sleep 2
done
if [ -n "$POD2" ] && kubectl -n "$NS" wait --for=condition=Ready "pod/$POD2" --timeout=300s >/dev/null 2>&1; then
  BAKED_GONE=$(kubectl -n "$NS" exec "$POD2" -c workspace -- \
    sh -c 'ls /usr/local/bin/workspace-agentd 2>/dev/null || echo gone' 2>/dev/null || echo gone)
  if [ "$BAKED_GONE" = "gone" ]; then
    pass K13 "degraded base (no baked agentd/entrypoints) booted Ready — platform code is base-independent"
  else
    fail K13 "pod Ready but baked agentd present — the degraded build did not degrade (test bug)"
  fi
else
  fail K13 "workspace on degraded base never became Ready (platform code still base-dependent)"
  kubectl -n "$NS" describe pod "$POD2" 2>/dev/null | tail -30 || true
fi

# --- K14: mise toolchains resolve in a NON-interactive shell (real pod) -------
# 2026-08-27 regression: build-time `mise reshim` wrote shims to
# MISE_DATA_DIR which the /workspace PVC mount shadows at runtime — fresh
# PVC ⇒ empty shims dirs ⇒ `command not found` for go/python3/node in
# every non-interactive shell (harness tool shells; the sidecar-mode PID 1
# runs `mise activate` nowhere). Fixed by reshim at supervisor boot
# (ensureMiseShims) + MISE_DATA_DIR (the entrypoint-common legacy leg was
# deleted with the entrypoints, design 0053 S3)
# shims on the image PATH. `kubectl exec ... -- sh -c` IS the
# non-interactive shell of record here — if this passes, the bug class is
# closed in the production topology (sidecar mode, fresh PVC, real kubelet).
WS3_NAME="$WORKSPACE_NAME-shimcheck"
kubectl -n "$NS" apply -f - <<EOF
apiVersion: llmsafespaces.dev/v1
kind: Workspace
metadata:
  name: $WS3_NAME
spec:
  owner:
    userID: us2-int
  runtime: $REG/llmsafespaces/runtime-base:ci
  storage:
    size: 1Gi
EOF
POD3=""
for i in $(seq 1 60); do
  POD3=$(kubectl -n "$NS" get pods -l llmsafespaces.dev/workspace="$WS3_NAME" \
    -o jsonpath='{.items[0].metadata.name}' 2>/dev/null || true)
  [ -n "$POD3" ] && break
  sleep 2
done
if [ -n "$POD3" ] && kubectl -n "$NS" wait --for=condition=Ready "pod/$POD3" --timeout=300s >/dev/null 2>&1; then
  SHIM_OK=$(kubectl -n "$NS" exec "$POD3" -c workspace -- \
    sh -c 'command -v go >/dev/null 2>&1 && command -v python3 >/dev/null 2>&1 && command -v node >/dev/null 2>&1 && echo ok' 2>/dev/null || echo no)
  if [ "$SHIM_OK" = "ok" ]; then
    pass K14 "go/python3/node resolve on PATH in a non-interactive shell (mise shims rebuilt at boot)"
  else
    fail K14 "toolchains unresolvable via sh -c in pod — fresh-PVC shim bug regressed (check ensureMiseShims + image PATH)"
  fi
else
  fail K14 "shimcheck workspace never became Ready"
fi

# --- K15: legacy SINGLE-CONTAINER PVC → sidecar flip (2026-12-27 canary) ----
# K10 above is a sidecar-mode PVC resumed in sidecar mode — it never
# exercised the flip itself. Production's first canary (v0.44.79,
# workspace e845e1d1) failed on exactly this: a PVC created in
# single-container mode carries uid-1000 agentd state (pre-fix writers:
# files 0600, dirs 0750) that the uid-2000 sidecar cannot read or write
# — `open /platform/seq-cursor: permission denied` → authority disabled
# → seam_routing.authority.routed=false (the #2164 chat-blocker class).
# This check: flip the chart OFF, create a workspace, plant the legacy
# state from inside the uid-1000 agentd's own container, flip ON,
# recreate, and assert routed=true, BootReady=True, no EACCES. Then
# flip OFF again (the D6.1 rollback) and assert the single-container
# agentd can still write the PVC the sidecar wrote.
flip_sidecar() {  # $1 = true|false
  # The chart-seeded RuntimeEnvironment "base" defaults to the ghcr base;
  # the install created it before the admission webhook served, but an
  # UPGRADE patch is validated against allowedImageRegistries — point it
  # at the local runtime base the workspaces already use.
  helm upgrade "$RELEASE" helm -n "$NS" --reuse-values \
    --set runtimeEnvironments.base.image.repository="$REG/llmsafespaces/runtime-base" \
    --set runtimeEnvironments.base.image.tag=ci \
    --set controller.agentdSidecar.enabled="$1" --wait --timeout 300s >/dev/null
  kubectl -n "$NS" rollout status "deploy/${RELEASE}-llmsafespaces-controller" --timeout=180s >/dev/null
}
wait_pod_after() {  # $1 = workspace, $2 = ISO timestamp; echoes the new Ready pod
  local cand cts i
  for i in $(seq 1 120); do
    cand=$(kubectl -n "$NS" get pods -l llmsafespaces.dev/workspace="$1" -o jsonpath='{.items[0].metadata.name}' 2>/dev/null || true)
    cts=$(kubectl -n "$NS" get pods -l llmsafespaces.dev/workspace="$1" -o jsonpath='{.items[0].metadata.creationTimestamp}' 2>/dev/null || true)
    if [ -n "$cand" ] && [ -n "$cts" ] && [[ "$cts" > "$2" ]]; then
      kubectl -n "$NS" wait --for=condition=Ready "pod/$cand" --timeout=300s >/dev/null 2>&1 && { echo "$cand"; return 0; }
      return 1
    fi
    sleep 2
  done
  return 1
}
statusz_authority_routed() {  # $1 = pod, $2 = workspace → true|false|unknown
  local tok pf out
  local -a hdr=()
  tok=$(kubectl -n "$NS" get secret "workspace-pw-$2" -o jsonpath='{.data.admin-token}' 2>/dev/null | base64 -d 2>/dev/null || true)
  [ -n "$tok" ] && hdr=(-H "Authorization: Bearer $tok")
  kubectl -n "$NS" port-forward "pod/$1" 14098:4098 >/dev/null 2>&1 &
  pf=$!
  sleep 3
  out=$(curl -fs "${hdr[@]}" http://127.0.0.1:14098/v1/statusz 2>/dev/null \
    | jq -r 'if .seam_routing.authority.routed == null then "unknown" else (.seam_routing.authority.routed | tostring) end' 2>/dev/null || echo unknown)
  kill "$pf" >/dev/null 2>&1 || true
  wait "$pf" 2>/dev/null || true
  echo "${out:-unknown}"
}
WS5_NAME="$WORKSPACE_NAME-legacyflip"
# A flip rolls the controller, and with it the admission webhook's
# endpoints: an apply right behind the flip can hit "failed calling
# webhook … context deadline exceeded" (run 52544117348 died here under
# set -e). Retry through the window, as the first workspace apply does.
apply_retry() {  # manifest on stdin
  local m i
  m=$(mktemp)
  cat >"$m"
  for i in $(seq 1 15); do
    kubectl -n "$NS" apply -f "$m" >/dev/null 2>&1 && { rm -f "$m"; return 0; }
    sleep 4
  done
  kubectl -n "$NS" apply -f "$m" || true
  rm -f "$m"
  return 1
}
flip_sidecar false
apply_retry <<EOF || log "K15: workspace apply kept failing (webhook unreachable?)"
apiVersion: llmsafespaces.dev/v1
kind: Workspace
metadata:
  name: $WS5_NAME
spec:
  owner:
    userID: us2-int
  runtime: $REG/llmsafespaces/runtime-base:ci
  storage:
    size: 1Gi
EOF
POD5=$(wait_pod_after "$WS5_NAME" "1970-01-01T00:00:00Z" || true)
if [ -z "$POD5" ]; then
  fail K15 "single-container workspace never became Ready"
else
  # Single-container mode: agentd runs in the workspace container (uid
  # 1000) with /platform + /exchange mounted — plant its state exactly as
  # the pre-fix writers left it.
  kubectl -n "$NS" exec "$POD5" -c workspace -- sh -c '
    umask 077
    mkdir -p /platform/pi-delivery && chmod 750 /platform /platform/pi-delivery
    [ -s /platform/seq-cursor ] || printf "5\n" > /platform/seq-cursor
    printf "{}\n" > /platform/session-subscriptions.json
    printf "{}\n" > /platform/pi-delivery/legacy.jsonl
    printf "{}\n" >> /exchange/.opencode-board-advances
    printf "{}\n" >> /exchange/.opencode-board-workers
    chmod 600 /platform/seq-cursor /platform/session-subscriptions.json /platform/pi-delivery/legacy.jsonl \
      /exchange/.opencode-board-advances /exchange/.opencode-board-workers' >/dev/null 2>&1 || true
  LEGACY_LS=$(kubectl -n "$NS" exec "$POD5" -c workspace -- ls -ln /platform 2>/dev/null | tr '\n' ' ' || true)
  log "K15 legacy layout: $LEGACY_LS"

  flip_sidecar true
  TS=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  kubectl -n "$NS" delete "pod/$POD5" --wait=true >/dev/null 2>&1
  POD5=$(wait_pod_after "$WS5_NAME" "$TS" || true)
  if [ -z "$POD5" ]; then
    fail K15 "flipped pod did not recreate+Ready"
  else
    IS_SIDECAR=$(kubectl -n "$NS" get pod "$POD5" -o json | jq -r '[.spec.initContainers[] | select(.name=="agentd" and .restartPolicy=="Always")] | length')
    sleep 10  # let the authority construct and the first stamps land
    EACCES=$(kubectl -n "$NS" logs "$POD5" -c agentd 2>/dev/null \
      | grep -E 'permission denied.*(/platform|/exchange)|authority construction failed|mkdir /tmp' | head -5 || true)
    ROUTED=$(statusz_authority_routed "$POD5" "$WS5_NAME")
    BOOT=$(kubectl -n "$NS" get workspace "$WS5_NAME" -o jsonpath='{.status.conditions[?(@.type=="BootReady")].status}' 2>/dev/null || true)
    MIGRATE_LOG=$(kubectl -n "$NS" logs "$POD5" -c platform-init 2>/dev/null | grep 'state modes' | tr '\n' ' ' || true)
    if [ "$IS_SIDECAR" = "1" ] && [ -z "$EACCES" ] && [ "$ROUTED" = "true" ] && [ "$BOOT" = "True" ]; then
      pass K15 "legacy single-container PVC flipped to sidecar: authority.routed=true, BootReady=True, no EACCES ($MIGRATE_LOG)"
    else
      fail K15 "sidecar=$IS_SIDECAR routed=$ROUTED BootReady=${BOOT:-unset} eacces=[${EACCES}] migrate=[$MIGRATE_LOG]"
    fi

    # D6.1 rollback: the sidecar wrote this PVC; the uid-1000 agentd must
    # write it again after the flag flips back off.
    flip_sidecar false
    TS=$(date -u +%Y-%m-%dT%H:%M:%SZ)
    kubectl -n "$NS" delete "pod/$POD5" --wait=true >/dev/null 2>&1
    POD5=$(wait_pod_after "$WS5_NAME" "$TS" || true)
    if [ -z "$POD5" ]; then
      fail K15-rollback "rolled-back pod did not recreate+Ready"
    else
      sleep 10
      RB_EACCES=$(kubectl -n "$NS" logs "$POD5" -c workspace 2>/dev/null \
        | grep -E 'permission denied.*(/platform|/exchange)|authority construction failed' | head -5 || true)
      RB_WRITE=$(kubectl -n "$NS" exec "$POD5" -c workspace -- sh -c 'for f in /platform /platform/seq-cursor /exchange/.opencode-board-advances; do [ -w "$f" ] || { echo "ro:$f"; exit 0; }; done; echo ok' 2>/dev/null || echo exec-failed)
      if [ -z "$RB_EACCES" ] && [ "$RB_WRITE" = "ok" ]; then
        pass K15-rollback "single-container agentd can write the sidecar-era PVC after rollback"
      else
        fail K15-rollback "write=$RB_WRITE eacces=[${RB_EACCES}]"
      fi
    fi
    flip_sidecar true
  fi
fi

# --- K15-pi: pi sidecar config seam routes under fs.protected_symlinks -------
# The 0.44.80 re-flip (tsk-scenic-factory-loses, workspace 57d76dfa):
# a pi pod booted fine but statusz reported seam_routing.config
# routed=false, "torn render: auth.json mcp.json models.json
# settings.json", every target matching its receipt. /pi-agent is the
# world-writable sticky emptyDir and its entries are symlinks owned by
# the uid-1000 supervisor (#2348); with fs.protected_symlinks=1 the
# kernel refuses the uid-2000 sidecar the follow, and the landed check
# read through the links. This leg runs the real kubelet + kernel shape:
# a pi workspace (sidecar mode) whose links are uid 1000 on a node with
# protected_symlinks=1 must report the config seam routed. The models
# seam and providers_configured are recorded and asserted to their
# documented shapes for a pi workspace with NO model chosen (this lane
# has no API: no workspace default, no provider-Default): models
# unrouted with the no-source reason (expected — nothing to route), and
# providers_configured=0 (observed-in-use: no sessions yet; the
# controller's #2219 pi gate never reads it).
statusz_json() {  # $1 = pod, $2 = workspace → the statusz body (or empty)
  local tok pf out
  local -a hdr=()
  tok=$(kubectl -n "$NS" get secret "workspace-pw-$2" -o jsonpath='{.data.admin-token}' 2>/dev/null | base64 -d 2>/dev/null || true)
  [ -n "$tok" ] && hdr=(-H "Authorization: Bearer $tok")
  kubectl -n "$NS" port-forward "pod/$1" 14099:4098 >/dev/null 2>&1 &
  pf=$!
  sleep 3
  out=$(curl -fs "${hdr[@]}" http://127.0.0.1:14099/v1/statusz 2>/dev/null || true)
  kill "$pf" >/dev/null 2>&1 || true
  wait "$pf" 2>/dev/null || true
  printf '%s' "$out"
}
# K15-pi verdict predicate (pure — pinned by the script test): $1 =
# statusz body, $2 = node protected_symlinks, $3 = link owner uid.
k15pi_verdict() {
  local body=$1 psym=$2 owner=$3 croute cdetail mdetail pc
  croute=$(printf '%s' "$body" | jq -r 'if .seam_routing.config.routed == null then "unknown" else (.seam_routing.config.routed | tostring) end' 2>/dev/null || echo unknown)
  cdetail=$(printf '%s' "$body" | jq -r '.seam_routing.config.detail // ""' 2>/dev/null || true)
  mdetail=$(printf '%s' "$body" | jq -r '.seam_routing.models.detail // ""' 2>/dev/null || true)
  pc=$(printf '%s' "$body" | jq -r '.providers_configured // 0' 2>/dev/null || echo "?")
  if [ "$psym" != 1 ] || [ "$owner" != 1000 ]; then
    echo "bad:precondition protected_symlinks=$psym link-owner=$owner (want 1 / 1000 — the canary's shape)"
  elif [ "$croute" != true ] || [[ "$cdetail" == *torn* ]]; then
    echo "bad:config routed=$croute detail=[$cdetail]"
  elif [[ "$mdetail" != *"no model source"* ]] && [[ "$mdetail" != "model source routed"* ]]; then
    echo "bad:models detail=[$mdetail] (want the documented no-source reason or routed)"
  elif [[ "$mdetail" == *"no model source"* ]] && [ "$pc" != 0 ]; then
    echo "bad:providers_configured=$pc with no model source and no sessions (want 0)"
  else
    echo "ok:config=[$cdetail] models=[$mdetail] providers_configured=$pc"
  fi
}
WS6_NAME="$WORKSPACE_NAME-pi"
flip_sidecar true  # idempotent: K15's early-exit arms leave the chart in either mode
apply_retry <<EOF || log "K15-pi: workspace apply kept failing (webhook unreachable?)"
apiVersion: llmsafespaces.dev/v1
kind: Workspace
metadata:
  name: $WS6_NAME
spec:
  owner:
    userID: us2-int
  runtime: $REG/llmsafespaces/runtime-base:ci
  harness: pi
  storage:
    size: 1Gi
EOF
POD6=$(wait_pod_after "$WS6_NAME" "1970-01-01T00:00:00Z" || true)
if [ -z "$POD6" ]; then
  fail K15-pi "pi sidecar workspace never became Ready"
else
  sleep 15  # the supervisor's link pass + the first harness poll
  PSYM=$(docker exec "${NODE_CONTAINER:-${CLUSTER_NAME}-control-plane}" cat /proc/sys/fs/protected_symlinks 2>/dev/null || echo "?")
  LINK_OWNER=$(kubectl -n "$NS" exec "$POD6" -c workspace -- stat -c '%u' /pi-agent/models.json 2>/dev/null || echo "?")
  LINKS=$(kubectl -n "$NS" exec "$POD6" -c workspace -- ls -ln /pi-agent 2>/dev/null | tr '\n' ' ' || true)
  log "K15-pi node fs.protected_symlinks=$PSYM; /pi-agent: $LINKS"
  BODY=""
  for i in $(seq 1 6); do
    BODY=$(statusz_json "$POD6" "$WS6_NAME")
    [ "$(printf '%s' "$BODY" | jq -r '.seam_routing.config.routed // false' 2>/dev/null)" = true ] && break
    sleep 5
  done
  V=$(k15pi_verdict "$BODY" "$PSYM" "$LINK_OWNER")
  if [[ "$V" == ok:* ]]; then
    pass K15-pi "pi sidecar config seam routed under fs.protected_symlinks=1 (uid-1000 links): ${V#ok:}"
  else
    fail K15-pi "${V#bad:}; statusz=$(printf '%s' "$BODY" | jq -c '{seam_routing, config_landed, providers_configured}' 2>/dev/null | head -c 600)"
  fi
fi

# --- K15-presence: board presence + a live claim's lease, post-flip ----------
# The 2026-12-29 P0 (#2688): after the 0.44.80 re-flip, opencode
# workspaces in agentd SIDECAR mode published NO board presence
# (sidecar_mode.go armed reseed + the watchdog but never
# startBoardPresencePublisher; single-container main.go and the pi
# sidecar did). The API's watchdog saw every such channel go stale and
# froze the claims, the board reaped leases, stories failed on strikes —
# while pod Ready, BootReady and authority.routed (K15 above) all stayed
# green. This check closes that gap end to end against a REAL API +
# postgres (installed here, after every controller-lean check ran):
#   1. a fresh SIDECAR workspace per harness (opencode, pi), with a
#      pre-flip channel row seeded — the shape production had: the
#      single-container era HAD beaten, so a silent sidecar goes STALE
#      (→ the watchdog's channel_down freeze), not "never published";
#   2. presence: the API received POST /internal/v1/automation/board/
#      presence from THAT pod — presence_channels.agentd_instance names
#      the pod, the beat lands within ~2 publish intervals (30s beat),
#      and it is still advancing one interval later;
#   3. lease: a real story is claimed on the workspace (the user
#      surface's start = claim + spawn) with a short lease; past its
#      expiry the claim must have RENEWED through the ladder (nudge →
#      worker heartbeat, answered here on the worker's own automation
#      route) — same token, still in_progress, lease moved forward — and
#      NO presence_freeze (source channel_down) audit row exists.
# Red run: agentd built from v0.44.80 (workflow input agentd_ref) fails
# K15-presence-opencode on both halves; K15-presence-pi stays green
# (the pi leg always started its publisher) and guards the other leg.
PRES_API_PORT="${PRES_API_PORT:-18480}"
PRES_LEASE_SECONDS="${PRES_LEASE_SECONDS:-120}"
PRES_BEAT_SECONDS=30
PRES_PG_PWD="us2int-pg"
PRES_USER="us2presence"
PRES_PASSWORD="us2-presence-pw-2026"
PRES_PF=""
pres_pg() {  # $1 = SQL → one scalar/row set (tA)
  kubectl -n "$NS" exec deploy/postgres -- env PGPASSWORD="$PRES_PG_PWD" \
    psql -U llmsafespaces -d llmsafespaces -tA -v ON_ERROR_STOP=1 -c "$1" 2>/dev/null || true
}
pres_api() {  # $1 = method, $2 = path, [$3 = json body] → body (user JWT)
  curl -sm 30 -X "$1" "http://127.0.0.1:${PRES_API_PORT}$2" \
    -H "Authorization: Bearer ${PRES_JWT:-}" -H "Content-Type: application/json" \
    ${3:+-d "$3"} 2>/dev/null || true
}
pres_api_up() {
  [ -n "$PRES_PF" ] && { kill "$PRES_PF" >/dev/null 2>&1 || true; wait "$PRES_PF" 2>/dev/null || true; }
  kubectl -n "$NS" port-forward "svc/${RELEASE}-llmsafespaces-api" "${PRES_API_PORT}:8080" >/dev/null 2>&1 &
  PRES_PF=$!
  local i
  for i in $(seq 1 20); do
    curl -sfm 2 "http://127.0.0.1:${PRES_API_PORT}/livez" >/dev/null 2>&1 && return 0
    sleep 1
  done
  return 1
}
pres_ts() { date -u -d "$1" +%s 2>/dev/null || echo 0; }

# k15_presence_check <check-name> <workspace-uuid> <harness> <lease-mode>
#   lease-mode renew:  the expired lease must be RENEWED by the ladder
#                      (a live worker — opencode reaches a free model);
#   lease-mode ladder: the expired lease must reach the LADDER at all
#                      (any decision on worker evidence) instead of the
#                      channel_down freeze — pi reaches no model in this
#                      lane (its free models ride the inference relay,
#                      absent here), so its charter turn fails honestly
#                      and the ladder reclaims on that evidence (run
#                      52587766792: "pi command prompt failed: No API key
#                      found"). The freeze-vs-ladder split is the part
#                      a stale pi channel would break.
k15_presence_check() {
  local name="$1" ws="$2" harness="$3" lease_mode="$4" pod ready_ts ch inst beat beat2 i
  local proj epic task claim tok lease0 sa_tok hb nudged=0 hb_ok=0 row stage tok_now lease_now freezes
  # DB row first (the automation seam resolves the workspace in postgres),
  # then the pre-flip channel row (FK → workspaces), then the CR.
  pres_pg "INSERT INTO workspaces (id, name, user_id, namespace, runtime, storage_size)
           VALUES ('$ws', '$name', '$PRES_OWNER', '$NS', '$REG/llmsafespaces/runtime-base:ci', '1Gi')
           ON CONFLICT (id) DO NOTHING" >/dev/null
  pres_pg "INSERT INTO presence_channels (workspace_id, last_beat_at, agentd_instance, sessions_published)
           VALUES ('$ws', now(), 'pre-flip-single-container', 0)
           ON CONFLICT (workspace_id) DO UPDATE SET last_beat_at=now(), agentd_instance=EXCLUDED.agentd_instance" >/dev/null
  apply_retry <<EOF || true
apiVersion: llmsafespaces.dev/v1
kind: Workspace
metadata:
  name: $ws
spec:
  owner:
    userID: $PRES_OWNER
  harness: $harness
  runtime: $REG/llmsafespaces/runtime-base:ci
  storage:
    size: 1Gi
EOF
  pod=$(wait_pod_after "$ws" "1970-01-01T00:00:00Z" || true)
  if [ -z "$pod" ]; then
    fail "$name" "$harness sidecar workspace never became Ready"
    kubectl -n "$NS" describe pod -l llmsafespaces.dev/workspace="$ws" 2>/dev/null | tail -30 || true
    return 0
  fi
  if [ "$(kubectl -n "$NS" get pod "$pod" -o json | jq -r '[.spec.initContainers[] | select(.name=="agentd" and .restartPolicy=="Always")] | length')" != "1" ]; then
    fail "$name" "pod $pod is not in sidecar mode (the check would prove nothing)"
    return 0
  fi
  ready_ts=$(date -u +%s)

  # --- (2) presence: a beat from THIS pod within ~2 publish intervals.
  inst=""; beat=""
  for i in $(seq 1 $(( (2 * PRES_BEAT_SECONDS + 30) / 5 ))); do
    ch=$(pres_pg "SELECT coalesce(agentd_instance,''), extract(epoch from last_beat_at)::bigint FROM presence_channels WHERE workspace_id='$ws'")
    inst=${ch%%|*}; beat=${ch##*|}
    [ "$inst" = "$pod" ] && break
    sleep 5
  done
  local pres_ok=0 pres_detail
  if [ "$inst" = "$pod" ]; then
    local seen_after=$(( $(date -u +%s) - ready_ts ))
    sleep $(( PRES_BEAT_SECONDS + 10 ))
    beat2=$(pres_pg "SELECT extract(epoch from last_beat_at)::bigint FROM presence_channels WHERE workspace_id='$ws' AND agentd_instance='$pod'")
    if [ -n "$beat2" ] && [ "$beat2" -gt "${beat:-0}" ] 2>/dev/null; then
      pres_ok=1
      pres_detail="presence POSTs from $pod reached the API (seen ${seen_after}s after Ready) and kept beating (${beat}→${beat2})"
    else
      pres_detail="first beat from $pod landed (${beat}) but the channel stopped advancing (now ${beat2:-gone})"
    fi
  else
    pres_detail="NO presence POST from $pod reached the API within $(( 2 * PRES_BEAT_SECONDS + 30 ))s of Ready (channel instance='${inst:-none}', last_beat=${beat:-none}) — the #2688 class"
    kubectl -n "$NS" logs "$pod" -c agentd 2>/dev/null | grep -i 'presence' | tail -5 | sed 's/^/  agentd: /' || true
  fi

  # --- (3) lease: a real claim on this workspace renews, never freezes.
  proj=$(pres_api POST /api/v1/me/projects "{\"name\":\"k15-presence-$harness\",\"targetWorkspaceId\":\"$ws\",\"workerSlots\":1}" | jq -r '.project.id // .id // empty' 2>/dev/null || true)
  epic=""; task=""; claim=""
  [ -n "$proj" ] && epic=$(pres_api POST "/api/v1/me/projects/$proj/epics" '{"title":"K15 presence","outcome":"a live claim on a sidecar pod renews"}' | jq -r '.epic.id // .id // empty' 2>/dev/null || true)
  [ -n "$epic" ] && task=$(pres_api POST "/api/v1/me/epics/$epic/tasks" '{"title":"K15 presence probe","description":"Lease probe for the kind lane (no code to write). Run the shell command `sleep 240` once, then stop. Do NOT move this story or change it.","acceptanceCriteria":[{"text":"lease renews"}]}' | jq -r '.task.id // .id // empty' 2>/dev/null || true)
  [ -n "$task" ] && claim=$(pres_api POST "/api/v1/me/tasks/$task/start" '{}')
  tok=$(printf '%s' "$claim" | jq -r '.claim_token // empty' 2>/dev/null || true)
  if [ -z "$tok" ]; then
    fail "$name" "$pres_detail; lease: no claim minted (project=${proj:-none} epic=${epic:-none} task=${task:-none} start=$(printf '%s' "$claim" | head -c 200))"
    return 0
  fi
  lease0=$(pres_pg "SELECT extract(epoch from lease_expires_at)::bigint FROM tasks WHERE id='$task'")
  # The worker's own response channel: the workspace SA's token (what
  # the pod's agentd presents) answering the ladder's nudge.
  sa_tok=$(kubectl -n "$NS" create token "workspace-$ws" --audience=llmsafespace-api --duration=1h 2>/dev/null || true)
  # Window: the lease, plus the ladder's sweep + nudge latency. The
  # ladder renews a due claim on a LIVE channel in one of two ways: a
  # deferral (action 'defer' — live-worker evidence, e.g. the published
  # presence row says mid-turn; the lane's opencode reaches a free
  # model, so a real worker usually runs — run 52573822406) or a nudge the worker answers (no model
  # reachable — the heartbeat below is the worker's own response
  # channel). A STALE channel never reaches the ladder: the watchdog
  # freezes the claim (presence_freeze, source channel_down) instead.
  local defers=0 bad decided=0
  for i in $(seq 1 $(( (PRES_LEASE_SECONDS + 300) / 10 ))); do
    row=$(pres_pg "SELECT stage, coalesce(claim_token::text,''), (nudge_id IS NOT NULL), extract(epoch from lease_expires_at)::bigint FROM tasks WHERE id='$task'")
    IFS='|' read -r stage tok_now nudged lease_now <<<"$row" || true
    if [ "$nudged" = "t" ] && [ "$hb_ok" = 0 ]; then
      hb=$(curl -sm 20 -X POST "http://127.0.0.1:${PRES_API_PORT}/internal/v1/automation/board/tasks/heartbeat?workspaceID=$ws" \
        -H "Authorization: Bearer $sa_tok" -H "Content-Type: application/json" \
        -d "{\"taskId\":\"$task\",\"claimToken\":\"$tok\"}" 2>/dev/null || true)
      [ "$(printf '%s' "$hb" | jq -r '.extended // false' 2>/dev/null)" = "true" ] && hb_ok=1
      log "$name: nudge answered with the worker heartbeat: $(printf '%s' "$hb" | head -c 160)"
    fi
    defers=$(pres_pg "SELECT count(*) FROM board_events WHERE item_id='$task' AND action='defer'")
    [ "${defers:-0}" -gt 0 ] 2>/dev/null && break
    [ "$hb_ok" = 1 ] && break
    if [ "$lease_mode" = ladder ]; then
      decided=$(pres_pg "SELECT count(*) FROM board_events WHERE item_id='$task' AND action IN ('defer','nudge','reclaim','wedge','presence_freeze')")
      [ "${decided:-0}" -gt 0 ] 2>/dev/null && break
    fi
    [ "$stage" != "in_progress" ] && break
    sleep 10
  done
  freezes=$(pres_pg "SELECT count(*) FROM board_events WHERE item_id='$task' AND (action='presence_freeze' OR payload->>'source'='channel_down')")
  bad=$(pres_pg "SELECT count(*) FROM board_events WHERE item_id='$task' AND action IN ('reclaim','wedge')")
  local events
  events=$(pres_pg "SELECT string_agg(action, ',' ORDER BY created_at) FROM board_events WHERE item_id='$task'")
  local lease_ok=0 lease_detail via=""
  [ "${defers:-0}" -gt 0 ] 2>/dev/null && via="ladder deferral (source $(pres_pg "SELECT string_agg(DISTINCT payload->>'source', ',') FROM board_events WHERE item_id='$task' AND action='defer'"))"
  [ "$hb_ok" = 1 ] && via="${via:+$via + }nudge answered by the worker heartbeat"
  # The spawn's own assignee stamp also re-arms the lease, so "lease
  # moved" alone would prove nothing — the renewal must be a LADDER
  # decision on the expired lease.
  decided=$(pres_pg "SELECT count(*) FROM board_events WHERE item_id='$task' AND action IN ('defer','nudge','reclaim','wedge')")
  if [ "$lease_mode" = renew ] && [ -n "$via" ] && [ "${freezes:-1}" = "0" ] && [ "${bad:-1}" = "0" ]; then
    lease_ok=1
    lease_detail="the claim's expired lease renewed via $via, 0 channel_down freezes, 0 reclaim/wedge [events: ${events}]"
  elif [ "$lease_mode" = ladder ] && [ "${decided:-0}" -gt 0 ] 2>/dev/null && [ "${freezes:-1}" = "0" ]; then
    lease_ok=1
    lease_detail="the claim's expired lease reached the ladder on worker evidence (${via:-no renewal arm: the worker reaches no model here}), 0 channel_down freezes [events: ${events}]"
  else
    lease_detail="claim NOT renewed by the ladder: stage=${stage:-?} lease ${lease0:-?}→${lease_now:-?} defers=${defers:-?} nudge_answered=${hb_ok} channel_down_freezes=${freezes:-?} reclaim/wedge=${bad:-?} [events: ${events:-none}]"
  fi
  if [ "$pres_ok" = 1 ] && [ "$lease_ok" = 1 ]; then
    pass "$name" "$pres_detail; $lease_detail"
  else
    fail "$name" "$pres_detail; $lease_detail"
    pres_pg "SELECT action, payload::text FROM board_events WHERE item_id='$task' ORDER BY created_at" \
      | cut -c1-400 | sed 's/^/  event: /' || true
    pres_pg "SELECT stage, coalesce(assignee_session,''), coalesce(wait_reason,'') FROM tasks WHERE id='$task'" \
      | sed 's/^/  task: /' || true
    kubectl -n "$NS" logs "deploy/${RELEASE}-llmsafespaces-api" 2>/dev/null \
      | grep -E "$task|$ws" | grep -v 'board/presence' | tail -25 | cut -c1-600 | sed 's/^/  api: /' || true
    kubectl -n "$NS" logs "$pod" -c agentd 2>/dev/null | grep -iE 'spawn|session|nudge|error' | tail -15 | cut -c1-400 | sed 's/^/  agentd: /' || true
  fi
}

log "K15-presence: installing postgres + the API (late — every check above ran controller-lean)"
# The single kind node has no CPU left for postgres + the API + two more
# workspaces while K1–K15-pi's six workspaces still run (run 52573822406:
# the pi pod sat in FailedScheduling "Insufficient cpu"). Their checks
# are done — release them.
kubectl -n "$NS" delete workspace "$WORKSPACE_NAME" "$WS2_NAME" "$WS3_NAME" "$WS5_NAME" "$WS6_NAME" \
  --ignore-not-found --wait=false >/dev/null 2>&1 || true
for i in $(seq 1 60); do
  [ -z "$(kubectl -n "$NS" get pods -l llmsafespaces.dev/workspace -o name 2>/dev/null)" ] && break
  sleep 3
done
PRES_SETUP=""
# local/postgres-redis.yaml reads its passwords from a Secret named
# llmsafespaces-credentials (the e2e-nightly release name); this lane's
# release is "lss", whose chart Secret is lss-llmsafespaces-credentials
# (run 52544103544: postgres sat in CreateContainerConfigError). Mint the
# alias with the SAME passwords the chart (and so the API) carries.
kubectl -n "$NS" create secret generic llmsafespaces-credentials \
  --from-literal=postgres-password="$PRES_PG_PWD" --from-literal=redis-password=us2int-redis \
  --dry-run=client -o yaml | kubectl apply -f - >/dev/null 2>&1 || PRES_SETUP="credentials alias secret failed"
[ -z "$PRES_SETUP" ] && { kubectl -n "$NS" apply -f local/postgres-redis.yaml >/dev/null 2>&1 || PRES_SETUP="postgres/valkey apply failed"; }
if [ -z "$PRES_SETUP" ]; then
  kubectl -n "$NS" rollout status deployment/postgres --timeout=180s >/dev/null 2>&1 || PRES_SETUP="postgres never rolled out"
  kubectl -n "$NS" rollout status deployment/valkey --timeout=180s >/dev/null 2>&1 || PRES_SETUP="${PRES_SETUP:-valkey never rolled out}"
fi
if [ -z "$PRES_SETUP" ]; then
  # api.config.logging.development=true: the harness reaches the user
  # surface over a plain-HTTP port-forward, which production's
  # RequireHTTPS answers with a redirect (run 52567642934) — the
  # e2e-nightly install's own posture.
  helm upgrade "$RELEASE" helm -n "$NS" --reuse-values \
    --set api.enabled=true \
    --set migrations.enabled=true \
    --set api.image.repository="$REG/llmsafespaces/api" \
    --set api.image.tag=ci \
    --set api.image.pullPolicy=IfNotPresent \
    --set postgresql.host=postgres \
    --set postgresql.port=5432 \
    --set redis.host=redis-master \
    --set redis.port=6379 \
    --set board.leaseSeconds="$PRES_LEASE_SECONDS" \
    --set api.config.logging.development=true \
    --set runtimeEnvironments.base.image.repository="$REG/llmsafespaces/runtime-base" \
    --set runtimeEnvironments.base.image.tag=ci \
    --set controller.agentdSidecar.enabled=true \
    --wait --timeout 420s >"$TMPDIR/pres-helm.log" 2>&1 \
    || { PRES_SETUP="helm upgrade enabling the API failed: $(tail -c 400 "$TMPDIR/pres-helm.log" | tr '\n' ' ')"; }
fi
[ -z "$PRES_SETUP" ] && { pres_api_up || PRES_SETUP="API /livez unreachable"; }
if [ -z "$PRES_SETUP" ]; then
  PRES_REG=$(curl -sm 15 -X POST "http://127.0.0.1:${PRES_API_PORT}/api/v1/auth/register" -H "Content-Type: application/json" \
    -d "{\"username\":\"$PRES_USER\",\"email\":\"$PRES_USER@example.test\",\"password\":\"$PRES_PASSWORD\"}" 2>&1 || true)
  PRES_JWT=$(curl -sm 15 -X POST "http://127.0.0.1:${PRES_API_PORT}/api/v1/auth/login" -H "Content-Type: application/json" \
    -d "{\"email\":\"$PRES_USER@example.test\",\"password\":\"$PRES_PASSWORD\"}" 2>/dev/null | jq -r '.token // empty' 2>/dev/null || true)
  PRES_OWNER=$(pres_api GET /api/v1/auth/me | jq -r '.user.id // .id // empty' 2>/dev/null || true)
  [ -n "$PRES_JWT" ] && [ -n "$PRES_OWNER" ] || PRES_SETUP="harness user register/login failed (register: $(printf '%s' "$PRES_REG" | head -c 200); jwt=${PRES_JWT:+set} owner=${PRES_OWNER:-none})"
fi
if [ -n "$PRES_SETUP" ]; then
  fail K15-presence-opencode "setup: $PRES_SETUP"
  fail K15-presence-pi "setup: $PRES_SETUP"
  kubectl -n "$NS" get pods -o wide 2>&1 | sed 's/^/  /' || true
  kubectl -n "$NS" describe pod -l app=postgres 2>&1 | tail -25 | sed 's/^/  pg: /' || true
  kubectl -n "$NS" get events --sort-by=.lastTimestamp 2>&1 | tail -20 | sed 's/^/  ev: /' || true
  kubectl -n "$NS" logs "deploy/${RELEASE}-llmsafespaces-api" --tail=40 2>&1 | sed 's/^/  api: /' || true
else
  k15_presence_check K15-presence-opencode "e2e015a0-0000-4000-8000-000000000001" opencode renew
  kubectl -n "$NS" delete workspace "e2e015a0-0000-4000-8000-000000000001" --ignore-not-found --wait=false >/dev/null 2>&1 || true
  for i in $(seq 1 40); do
    [ -z "$(kubectl -n "$NS" get pods -l llmsafespaces.dev/workspace=e2e015a0-0000-4000-8000-000000000001 -o name 2>/dev/null)" ] && break
    sleep 3
  done
  k15_presence_check K15-presence-pi "e2e015a0-0000-4000-8000-000000000002" pi ladder
  kubectl -n "$NS" logs "deploy/${RELEASE}-llmsafespaces-api" 2>/dev/null \
    | grep -iE 'channel down|presence' | tail -10 | sed 's/^/  api: /' || true
  kill "$PRES_PF" >/dev/null 2>&1 || true
fi

log "all checks executed"
