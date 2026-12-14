#!/usr/bin/env bash
# scripts/capture-demo-assets.sh — issue #2305 Phase 0: the demo GIF +
# stills (the repo's visual thesis: prompt → agent works → suspend →
# resume → it remembers).
#
# What this script is NOT: a live-cluster capture. Docker/kind/kubectl
# are not needed (and are not checked for). The capture drives the
# repo's own frontend (React 19 + Vite dev server) with Playwright the
# way frontend/tests/e2e/ drives it, with the API stubbed at the browser
# boundary (frontend/tests/e2e/demo-capture.spec.ts, the
# queue-resend.spec.ts route-mock precedent). The UI is the product;
# the data is illustrative — docs/assets/README.md states this next to
# the assets.
#
# Phases:
#   Phase 0 — prerequisites (node/npm/npx, ffmpeg, curl)
#   Phase 1 — frontend dependencies (npm ci when node_modules is absent)
#   Phase 2 — the capture: one Playwright run (demo-capture.spec.ts at
#             human pace, video on) via frontend/playwright.capture.config.ts
#   Phase 3 — locate the recorded video, auto-trim the blank dev-server
#             cold-start lead (uniform-frame detection), convert to GIF
#             (two-pass palette)
#   Phase 4 — verify the contract and print the summary
#
# Environment (all optional):
#   BASE_URL      - capture an ALREADY-RUNNING deployment instead of
#                   starting the dev stack. The capture config attaches
#                   to this origin (no webServer is started, the Vite
#                   dev server never launches). The API stubs live in
#                   the spec (browser-bound route interception), so the
#                   capture works against any deployment of the
#                   frontend. Example:
#                     BASE_URL=https://demo.example.com \
#                       bash scripts/capture-demo-assets.sh
#   CAPTURE_PORT  - the dev-server port for the no-BASE_URL path
#                   (default 5199 — deliberately off the e2e suite's
#                   5173 so a capture never latches onto a sibling
#                   worktree's e2e server; see playwright.capture
#                   .config.ts)
#   ASSETS_DIR    - where the assets land (default docs/assets)
#   GIF_FPS       - GIF frame rate (default 12)
#   GIF_WIDTH     - GIF width cap (default 1280; the recording is
#                   1280x800, so this is a safeguard, not a rescale)
#   VIDEO_IN      - re-encode an EXISTING Playwright recording
#                   (path to a video.webm) instead of capturing: skips
#                   the prerequisites/dependency/capture phases and
#                   the stills verification (the stills come from a
#                   capture run). This is the iteration knob —
#                   re-deriving the GIF from a recording while tuning
#                   GIF_FPS/GIF_WIDTH, without a 4-minute re-capture.
#
# Outputs (in ASSETS_DIR, default docs/assets/):
#   demo.gif          the 20-30s loop: chat exchange → suspend → resume
#                     → history intact (palette-based two-pass, <8MB)
#   demo-chat.png     still: the assistant streaming its reply
#   demo-suspended.png still: mid-turn suspend, the banner and the
#                     frozen conversation on screen
#   demo-resumed.png  still: the resumed session — both turns of
#                     history, the completed reply
#
# The stills are written by the spec itself (DEMO_STILLS_DIR) at the
# exact beats the spec asserts; the GIF is converted here from the
# Playwright video recording.
set -Eeuo pipefail

# -----------------------------------------------------------------------------
# Configuration
# -----------------------------------------------------------------------------
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
FRONTEND_DIR="${REPO_ROOT}/frontend"

BASE_URL="${BASE_URL:-}"
CAPTURE_PORT="${CAPTURE_PORT:-5199}"
ASSETS_DIR="${ASSETS_DIR:-${REPO_ROOT}/docs/assets}"
GIF_FPS="${GIF_FPS:-12}"
GIF_WIDTH="${GIF_WIDTH:-1280}"
VIDEO_IN="${VIDEO_IN:-}"

# The output contract: docs/assets/demo.gif + the three stills.
GIF_OUT="${ASSETS_DIR}/demo.gif"
STILL_CHAT="${ASSETS_DIR}/demo-chat.png"
STILL_SUSPENDED="${ASSETS_DIR}/demo-suspended.png"
STILL_RESUMED="${ASSETS_DIR}/demo-resumed.png"

# Playwright's capture output (relative to frontend/ — the capture
# config's outputDir). Cleaned before the run so exactly one video
# exists afterwards.
CAPTURE_OUT_DIR="${FRONTEND_DIR}/test-results/demo-capture"

# GIF bounds (the README embed contract): width <= GIF_WIDTH (1280),
# size < 8MB, duration 20-30s (the spec's pace() calls are deterministic;
# assertion settle time is the only variance, so the window is generous
# but BOUNDED — a broken capture must die loudly, not ship a 90s GIF).
MAX_GIF_BYTES=$((8 * 1024 * 1024))
MIN_GIF_SECONDS=18
MAX_GIF_SECONDS=35

# Uniform-frame detection for the blank-lead trim: a frame counts as
# blank when >=98% of its pixels sit within 32 luma levels of one
# uniform color (negate + blackframe — white stays white-agnostic: a
# dark-mode app blanks just as detectably). The dev server's cold-start
# compile renders uniform frames until React first paints.
BLANK_AMOUNT=98
BLANK_THRESHOLD=32

# A trim may only fire when the leading uniform run leaves at least
# this much content behind (the spec's deterministic pacing gives
# ~22-26s of actions; the observed worst-case cold-compile lead is 61s
# over ~22s of content). Deliberately below MIN_GIF_SECONDS: a run
# that leaves 15-17s is still a LEADING run (trim it), and the Phase-4
# duration floor — not the trim decision — gives the final verdict.
MIN_CONTENT_SECONDS=15

RED="${CI:+}"; BOLD=""; CYAN=""; GREEN=""; YELLOW=""; RESET=""
if [ -t 1 ] || [ -n "${CI:-}" ]; then
    BOLD=$'\033[1m'; CYAN=$'\033[36m'; GREEN=$'\033[32m'
    YELLOW=$'\033[33m'; RED=$'\033[31m'; RESET=$'\033[0m'
fi

log()  { printf '%s==>%s %s\n' "${CYAN}${BOLD}" "${RESET}" "$*"; }
ok()   { printf '%s ✓%s %s\n' "${GREEN}" "${RESET}" "$*"; }
warn() { printf '%s !%s %s\n' "${YELLOW}" "${RESET}" "$*" >&2; }
die()  { printf '%s ✗%s %s\n' "${RED}${BOLD}" "${RESET}" "$*" >&2; exit 1; }

# -----------------------------------------------------------------------------
# Phase 0 — prerequisites
# -----------------------------------------------------------------------------
if [ -n "${VIDEO_IN}" ]; then
    log "VIDEO_IN set — re-encoding the existing recording ${VIDEO_IN} (no capture run; the stills are not re-verified — they come from a capture)"
    for cmd in ffmpeg ffprobe; do
        if ! command -v "$cmd" >/dev/null 2>&1; then
            die "prerequisite '${cmd}' not found in PATH — the re-encode needs it"
        fi
    done
    [ -f "${VIDEO_IN}" ] || die "VIDEO_IN (${VIDEO_IN}) is not a file — pass the path to a Playwright recording (video.webm)"
    mkdir -p "${ASSETS_DIR}"
else
    log "Phase 0/4 — prerequisite checks"
    for cmd in node npm npx ffmpeg ffprobe curl; do
        if ! command -v "$cmd" >/dev/null 2>&1; then
            die "prerequisite '${cmd}' not found in PATH — the capture needs it"
        fi
    done
    ok "node $(node --version), ffmpeg $(ffmpeg -version 2>/dev/null | head -1 | awk '{print $3}')"

    mkdir -p "${ASSETS_DIR}"

    if [ -n "${BASE_URL}" ]; then
        log "BASE_URL set — capturing the already-running deployment at ${BASE_URL}"
        log "  (no dev stack is started; playwright.capture.config.ts attaches to the origin)"
        if ! curl -fsS --max-time 10 -o /dev/null "${BASE_URL}"; then
            die "BASE_URL (${BASE_URL}) is not reachable — start the deployment first, or unset BASE_URL to let this script start the dev stack"
        fi
        ok "BASE_URL reachable"
    else
        log "BASE_URL unset — this script starts the dev stack (Vite dev server on :${CAPTURE_PORT})"
    fi
fi

# -----------------------------------------------------------------------------
# Phase 1 — frontend dependencies (capture mode only; VIDEO_IN
# re-encodes an existing recording and needs none of this)
# -----------------------------------------------------------------------------
if [ -z "${VIDEO_IN}" ]; then
    log "Phase 1/4 — frontend dependencies"
    if [ ! -d "${FRONTEND_DIR}/node_modules" ]; then
        log "  frontend/node_modules absent — npm ci (first run; the capture needs Playwright)"
        (cd "${FRONTEND_DIR}" && npm ci) || die "npm ci failed — the capture cannot run without frontend dependencies"
    else
        log "  frontend/node_modules present — skipping npm ci"
    fi

    # Playwright's browser: a no-op when the cache already holds the
    # pinned chromium (the same install CI's e2e lanes run).
    (cd "${FRONTEND_DIR}" && npx playwright install chromium) \
        || die "playwright browser install failed — 'npx playwright install chromium' (run from frontend/) is required"
fi

# -----------------------------------------------------------------------------
# Phase 2 — the capture run (capture mode only)
# -----------------------------------------------------------------------------
if [ -z "${VIDEO_IN}" ]; then
    log "Phase 2/4 — the capture (demo-capture.spec.ts at human pace, video on)"
    rm -rf "${CAPTURE_OUT_DIR}"

    # DEMO_CAPTURE=1 switches the spec to human-paced typing + the stills;
    # DEMO_STILLS_DIR is where the spec writes them; BASE_URL (when set)
    # is honored by playwright.capture.config.ts (no webServer — the run
    # attaches to the deployment). CAPTURE_PORT only matters without
    # BASE_URL (the dev server's port).
    (
        cd "${FRONTEND_DIR}" \
        && DEMO_CAPTURE=1 \
           DEMO_STILLS_DIR="${ASSETS_DIR}" \
           CAPTURE_PORT="${CAPTURE_PORT}" \
           BASE_URL="${BASE_URL}" \
           npx playwright test -c playwright.capture.config.ts
    ) || die "the Playwright capture run failed — see the output above (the spec is frontend/tests/e2e/demo-capture.spec.ts)"

    ok "capture run passed"
fi

# -----------------------------------------------------------------------------
# Phase 3 — video → GIF (trim the blank lead, two-pass palette)
# -----------------------------------------------------------------------------
log "Phase 3/4 — video → GIF (palette-based two-pass)"

# Playwright writes the video into a per-test directory under the
# outputDir; the dir was cleaned before the run, so the newest (only)
# video.webm is this run's recording. VIDEO_IN short-circuits all of
# that: the given recording is re-encoded as-is.
if [ -n "${VIDEO_IN}" ]; then
    VIDEO="${VIDEO_IN}"
else
    VIDEO="$(find "${CAPTURE_OUT_DIR}" -name 'video.webm' -printf '%T@ %p\n' 2>/dev/null | sort -n | tail -1 | cut -d' ' -f2-)"
    [ -n "${VIDEO}" ] && [ -f "${VIDEO}" ] || die "no video.webm under ${CAPTURE_OUT_DIR} — the capture did not record (video: 'on' is playwright.capture.config.ts's contract)"
fi
log "  recorded: ${VIDEO}"

# The blank-lead trim. The dev server compiles on first load: the video
# opens with uniform frames (the unpainted page) until React first
# renders. Detect the LAST uniform frame; the GIF starts after it. A
# warm server (or BASE_URL against a deployed frontend) may paint
# immediately — then no frame is uniform and no trim happens.
UNIFORM_LOG="$(mktemp)"
trap 'rm -f "${UNIFORM_LOG}" "${REPO_ROOT}/frontend/.demo-palette.png"' EXIT
ffmpeg -hide_banner -loglevel info -i "${VIDEO}" \
    -vf "negate,blackframe=amount=${BLANK_AMOUNT}:threshold=${BLANK_THRESHOLD}" \
    -an -f null - 2>&1 | grep -o 'frame:[0-9]* pblack:[0-9]* pts:[0-9]* t:[0-9.]*' > "${UNIFORM_LOG}" || true

TOTAL_SECONDS="$(ffprobe -v error -show_entries format=duration -of csv=p=0 "${VIDEO}")"
START=0
UNIFORM_COUNT="$(wc -l < "${UNIFORM_LOG}")"
if [ "${UNIFORM_COUNT}" -gt 0 ]; then
    LAST_UNIFORM_T="$(tail -1 "${UNIFORM_LOG}" | grep -o 't:[0-9.]*' | cut -d: -f2)"
    # ALL-BLANK FIRST (the order is the contract): a recording whose
    # uniform run reaches the end never painted — die loudly, never
    # convert a blank GIF that would pass every Phase-4 budget gate.
    if awk -v last="${LAST_UNIFORM_T}" -v total="${TOTAL_SECONDS}" \
        'BEGIN { exit !(last >= total - 0.5) }'; then
        die "the recording has no content frames (uniform to ${LAST_UNIFORM_T}s of ${TOTAL_SECONDS}s) — the capture never painted the app"
    fi
    # Trim when a LEADING uniform run leaves the demo's minimum content
    # behind. The documented worst case is a ~61s cold-compile lead over
    # ~22s of content (2/3 of the recording — a half-of-video guard
    # would reject exactly the shape the trim exists for); late uniform
    # frames (content first) never leave min-content and are left alone.
    if awk -v last="${LAST_UNIFORM_T}" -v total="${TOTAL_SECONDS}" -v min="${MIN_CONTENT_SECONDS}" \
        'BEGIN { exit !(total - last >= min) }'; then
        START="${LAST_UNIFORM_T}"
        log "  trimming the blank cold-start lead: starting at ${START}s (${UNIFORM_COUNT} uniform frames)"
    else
        warn "uniform frames leave only $(awk -v total="${TOTAL_SECONDS}" -v last="${LAST_UNIFORM_T}" 'BEGIN { printf "%.1f", total - last }')s of content (< ${MIN_CONTENT_SECONDS}s) — not trimming; the Phase-4 duration gate arbitrates"
        START=0
    fi
else
    log "  no uniform lead detected (warm start) — no trim"
fi

# Two-pass palette conversion (the ffmpeg idiom): pass 1 derives an
# optimal 256-color palette (stats_mode=diff — the palette budget goes
# to the MOVING pixels); pass 2 maps every frame onto it (ordered
# bayer dither, scale 4 — GIF-friendly on flat UIs). fps is dropped to
# ${GIF_FPS} (the recording is 25fps; 12 is the size/duration sweet
# spot) and width capped at ${GIF_WIDTH}.
PALETTE="${REPO_ROOT}/frontend/.demo-palette.png"
ffmpeg -y -hide_banner -loglevel error -ss "${START}" -i "${VIDEO}" \
    -vf "fps=${GIF_FPS},scale=${GIF_WIDTH}:-1:flags=lanczos,palettegen=stats_mode=diff" \
    "${PALETTE}" || die "palette pass failed (ffmpeg palettegen)"
ffmpeg -y -hide_banner -loglevel error -ss "${START}" -i "${VIDEO}" -i "${PALETTE}" \
    -filter_complex "fps=${GIF_FPS},scale=${GIF_WIDTH}:-1:flags=lanczos[x];[x][1:v]paletteuse=dither=bayer:bayer_scale=4" \
    "${GIF_OUT}" || die "GIF pass failed (ffmpeg paletteuse)"
rm -f "${PALETTE}"

# -----------------------------------------------------------------------------
# Phase 4 — verify the contract
# -----------------------------------------------------------------------------
log "Phase 4/4 — verifying the output contract"

[ -s "${GIF_OUT}" ] || die "demo.gif was not written (${GIF_OUT})"
if [ -z "${VIDEO_IN}" ]; then
    for still in "${STILL_CHAT}" "${STILL_SUSPENDED}" "${STILL_RESUMED}"; do
        [ -s "${still}" ] || die "still $(basename "${still}") was not written (${still}) — DEMO_STILLS_DIR is the spec's stills contract"
    done
    ok "demo.gif + 3 stills present in ${ASSETS_DIR}"
else
    ok "demo.gif present in ${ASSETS_DIR} (VIDEO_IN re-encode: the stills are not re-verified)"
fi

GIF_BYTES="$(stat -c '%s' "${GIF_OUT}")"
GIF_SECONDS="$(ffprobe -v error -show_entries format=duration -of csv=p=0 "${GIF_OUT}")"
GIF_WIDTH_ACTUAL="$(ffprobe -v error -select_streams v:0 -show_entries stream=width -of csv=p=0 "${GIF_OUT}")"

if [ "${GIF_BYTES}" -ge "${MAX_GIF_BYTES}" ]; then
    die "demo.gif is $((GIF_BYTES / 1024 / 1024))MB — over the ${MAX_GIF_BYTES}B README-embed budget (tune GIF_FPS down or GIF_WIDTH)"
fi
if awk -v s="${GIF_SECONDS}" -v lo="${MIN_GIF_SECONDS}" 'BEGIN { exit !(s < lo) }'; then
    die "demo.gif is ${GIF_SECONDS}s — under the ${MIN_GIF_SECONDS}s floor (the spec's pace() calls add up to ~20s; something raced)"
fi
if awk -v s="${GIF_SECONDS}" -v hi="${MAX_GIF_SECONDS}" 'BEGIN { exit !(s > hi) }'; then
    die "demo.gif is ${GIF_SECONDS}s — over the ${MAX_GIF_SECONDS}s ceiling (the blank-lead trim or the spec's pacing drifted)"
fi
if [ "${GIF_WIDTH_ACTUAL}" -gt "${GIF_WIDTH}" ]; then
    die "demo.gif is ${GIF_WIDTH_ACTUAL}px wide — over the ${GIF_WIDTH}px cap"
fi

ok "$(printf 'demo.gif: %s, %.1fs, %sx%s (budget: <8MB, 20-30s, <=%spx)' \
    "$(numfmt --to=iec "${GIF_BYTES}" 2>/dev/null || echo "${GIF_BYTES}B")" \
    "${GIF_SECONDS}" "${GIF_WIDTH_ACTUAL}" \
    "$(ffprobe -v error -select_streams v:0 -show_entries stream=height -of csv=p=0 "${GIF_OUT}")" \
    "${GIF_WIDTH}")"

log "done — assets in ${ASSETS_DIR}:"
log "  demo.gif           the thesis loop: chat → suspend → resume → it remembers"
log "  demo-chat.png      the agent streaming its reply (mid-turn)"
log "  demo-suspended.png the suspend banner over the frozen conversation"
log "  demo-resumed.png   the resumed session, history intact"
log "manifest + reproduction: docs/assets/README.md"
