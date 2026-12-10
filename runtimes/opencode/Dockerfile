# Copyright (C) 2026 Michael Kao
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# Standalone opencode image — design 0053 §4.2 (Artifact 2, S1).
#
# The second image-volume delivery artifact: the controller pins it by
# digest into every workspace pod, and the supervisor verifies the binary
# sha256 against per-arch pins before spawn (exit 83/84). It contains
# ONLY the opencode binary — no distro, no shell. The workspace base is
# the OS; this image is the validated, independently-rolled-back agent
# coordinate (design 0053 §5: independent rollback, cadence, auditable
# validation).
#
# Binary path inside the image MUST match the controller's
# opencodeBinaryRelPath (/usr/local/bin/opencode) — the pod env pin
# LLMSAFESPACES_OPENCODE_BINARY is /opencode + that path once mounted.
#
# Per-arch binary sha256s are stamped onto the image index as OCI
# annotations (dev.llmsafespaces/opencode.sha256-{amd64,arm64}) by the
# same CI job family that stamps agentd's; the controller resolves them
# at startup (controller/internal/workspace/opencode_pins.go).
#
# NOTE (amended #1469; design 0053 §4.2): the artifact's BINARY
# integrity contract is unchanged — ONE executable, one per-arch
# sha256, verified by the supervisor before spawn. Alongside the
# binary the artifact carries NON-executable platform files, each
# digest-pinned by the image digest itself (the #1416 CA-bundle
# precedent): the first-party opencode plugins under /plugins. Plugins
# are version-coupled to the binary by necessity — their hook contract
# (tool.execute.before) is a harness-internal surface, so shipping a
# plugin facing a different harness risks silent no-op instead of loud
# failure. The CI origin-plugin-pin freeze job gates that coupling on
# every bump. Never add a second EXECUTABLE; plugins are data consumed
# by the pinned binary itself.

# Override to use a different release: --build-arg OPENCODE_VERSION=<version>
# Pinned to 2.4.5 (Dec 2026) — RE-ADVANCED from the 1.18.35 rollback
# (2026-12-09, the #2255 forward port complete). 0.44.34 pinned 2.4.5
# with the API-side consumer port incomplete and rolled back within
# hours (0.44.35): the raw session-create in
# api/internal/services/workspace/workspace_service.go POSTed the V1
# route (deleted in 2.x → 405 → `session_create_failed` on every new
# chat), and the pkg/agent/opencode Adapter's V1 GETs answered the 2.x
# web-app HTML catch-all (every old chat read as session-gone at the
# by-ID resolve and died re-creating). The #2255 lane closed the class:
# the generation pin in resolveWorkspaceClient (construction-time
# dispatch-by-generation, fail-closed), the Adapter's five verbs onto
# the dual-stack arms, and the raw create behind the seam
# (EnsureSession delegates to the Adapter). The pin cannot outrun the
# port — pkg/agent/opencode/pin_gate_test.go arms at any 2.x pin and
# fails unless the API-side surface (create, by-ID resolve, list,
# history, sync send) passes against a 2.x server plus the structural
# no-raw-V1-wire scan; the gate is green at THIS pin (the bump
# workflow's PRs run CI, so a pin that outruns the port cannot merge
# again). The 1.18.35 rollback pin is retired, not deleted: the V1
# arms stay byte-identical in-tree (the construction-time generation
# pin dispatches V1 when the supervisor verifies a 1.x binary — the
# mixed-fleet posture for deployments that have not rolled yet).
# opencode 2 remains a ground-up rewrite of the HTTP surface (the V1
# route group DELETED — /session, /event, /question, /permission,
# /session/status, /session/:id/message, /session/:id/summarize,
# /session/:id/abort, /provider, /config/providers, /global/config,
# /auth/:id, /instance/dispose; the SSE envelope moved the event
# payload from `properties` to `data`; the taxonomy went 35 → 102 map
# entries). The 2.x port spike, spec pin, wire decoders, and the
# agentd dual-stack seam are the live platform surface at this pin.
# Lineage: 1.18.35 (Nov 2026) was a TERMINAL 1.x pin — the 1.x line
# ended at v1.19.6 (2026-11-17, zero fixes after), and v1.19.5 had
# already merged GET /provider + GET /config/providers into
# /api/provider + /api/model (instant HTTP 499, empty body; the
# 2026-11-20 production emergency revert, PR #2083). 1.18.16–.18
# remain known-bad windows (the broken v1-format session-DB migration,
# fixed in v1.18.19 by upstream #42444). 2.4.5 is validated by
# local/opencode-binary-contract-v2.sh (the 2.x contract script,
# live-validated PASS) + the CI origin-plugin freeze job's 2.x legs
# (LEG 4/5 — armed at this 2.x pin; the plugin-carrying freeze legs run
# against this same binary, retiring the 1.18.x session-create wedge
# #2251). v1 session volumes: 2.x carries a first-class V1Migration
# plus GET/POST /api/experimental/migration/v1 — validated against a
# copy of a real 1.18.35 session volume in the port spike before any
# pod rolls.
ARG OPENCODE_VERSION=2.4.5

FROM --platform=$BUILDPLATFORM debian:bookworm-slim@sha256:88200866dfff7ea7f5cbcb6ec7c8a701889efe6fe859fe64d6990e4b07ea4171 AS fetch

ARG TARGETARCH
ARG OPENCODE_VERSION

# bookworm-slim ships neither curl nor CA bundles — both are needed for
# the TLS fetch (the pre-S3 base installed them in its apt block).
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl \
    && rm -rf /var/lib/apt/lists/*

# SECURITY NOTE (unchanged from the pre-S3 base install): upstream does
# not publish .sha256 or signature files for release assets. Transport
# integrity relies on TLS to github.com plus curl's --fail flag
# rejecting non-2xx responses. For SLSA-grade verification, the correct
# path is `cosign verify-blob`, but anomalyco/opencode does not
# currently publish Sigstore attestations.
# Track upstream: https://github.com/anomalyco/opencode/issues/?q=cosign
RUN set -eux; \
    case "${TARGETARCH}" in \
        amd64) OC_ARCH=x64 ;; \
        arm64) OC_ARCH=arm64 ;; \
        *) echo "unsupported TARGETARCH=${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    curl --fail --show-error --location --retry 5 --retry-delay 3 --retry-all-errors \
        "https://github.com/anomalyco/opencode/releases/download/v${OPENCODE_VERSION}/opencode-linux-${OC_ARCH}.tar.gz" \
        -o /tmp/opencode.tar.gz; \
    mkdir -p /out; \
    tar -xzf /tmp/opencode.tar.gz -C /out opencode; \
    chmod 0755 /out/opencode; \
    sha256sum /out/opencode

FROM scratch

COPY --from=fetch --chmod=755 /out/opencode /usr/local/bin/opencode

# Platform first-party plugins (design 0053 §4.2, #1465): the
# origin-injection plugin hooks tool.execute.before and stamps the
# calling session's ID onto llmsafespaces send_message calls. Mounted
# read-only with the image volume at /opencode/plugins; referenced by
# file:// from agent-config.json (injectPlatformAgentConfig). Data,
# not executables — see the NOTE above.
# A DIRECTORY since the 2.4.5 pin (#2255): opencode 2.x's loader takes
# directory entries only (a file:// .js entry logs "configured plugin
# path must be a directory" and silently never loads — live-probed);
# index.js is the loader's default entry name for a bare directory.
# 755, NOT 644: BuildKit applies --chmod to implicitly created parent
# directories as well as the copied entries — a 644 here strips the
# traversal bit from the auto-created /plugins (and the plugin's own
# directory) and uid 1000 (opencode's runtime uid) cannot traverse it,
# so the plugin's file:// import fails SILENTLY (live incident
# 2026-09-19: every send_message degraded to self-declared origin).
# The plugin is data; the x bit on it is harmless. Pinned by
# pkg/repolint/opencode_plugins_mode_test.go.
COPY --chmod=755 runtimes/opencode/plugins/llmsafespaces-origin /plugins/llmsafespaces-origin

# Not a runnable image by itself (no entrypoint) — it is consumed only as
# an image volume mounted read-only at /opencode in workspace pods.
