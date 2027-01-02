#!/usr/bin/env bash
# Copyright (C) 2026 Michael Kao
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# The outbox park drill (design 0055 US-69.13's admin endpoints).
# Companion to docs/runbooks/outbox-park.md (ordered procedure,
# verification and alert triage live there; this is the committed
# mechanical half).
#
#   preflight <workspaceId> [--park]   GET in-flight count; non-zero
#                                      exit if >0 unless --park given
#   inflight <workspaceId>             print the raw ledger_in_flight
#   park <workspaceId> <reason>        hold in-flight outbox entries
#                                      (mode_transition; no auto-retry)
#   unpark <workspaceId>               re-arm the parks to pending
#
# Env: API_BASE (default http://127.0.0.1:8080), ADMIN_TOKEN (required).

set -euo pipefail

API_BASE="${API_BASE:-http://127.0.0.1:8080}"
ADMIN_TOKEN="${ADMIN_TOKEN:?ADMIN_TOKEN (admin bearer) is required}"

ok() { printf '\033[32m[outbox-park] ok\033[0m — %s\n' "$*"; }
warn() { printf '\033[33m[outbox-park] warn\033[0m — %s\n' "$*" >&2; }
die() { printf '\033[31m[outbox-park] FAIL\033[0m — %s\n' "$*" >&2; exit 1; }

usage() {
    cat <<'EOF'
usage: local/outbox-park.sh <command> [args]
  preflight <workspaceId> [--park]   check in-flight ledger deliveries
  inflight <workspaceId>            print the raw ledger_in_flight count
  park <workspaceId> <reason>        park in-flight outbox entries
  unpark <workspaceId>               re-arm parked entries
env: API_BASE ADMIN_TOKEN
see: docs/runbooks/outbox-park.md
EOF
}

admin_get() { curl -sfm 15 -H "Authorization: Bearer ${ADMIN_TOKEN}" "${API_BASE}${1}"; }

admin_post() { # path json
    curl -sfm 15 -X POST -H "Authorization: Bearer ${ADMIN_TOKEN}" \
        -H 'Content-Type: application/json' -d "$2" "${API_BASE}${1}"
}

inflight_count() { # workspaceId -> number
    local body
    body=$(admin_get "/api/v1/admin/authority/inflight/$1") \
        || die "in-flight read failed for $1 (API unreachable / auth rejected)"
    jq -r '.inFlight' <<<"$body"
}

do_preflight() { # workspaceId allow-park
    local n
    n=$(inflight_count "$1")
    if [ "$n" = "0" ]; then
        ok "preflight $1: ledger_in_flight=0 — nothing in flight"
    elif [ "$2" = "1" ]; then
        warn "preflight $1: ledger_in_flight=${n} — park first: $0 park $1 <reason>"
    else
        die "preflight $1: ledger_in_flight=${n} (drain or park first; --park to acknowledge)"
    fi
}

do_park() { # workspaceId reason
    local body
    body=$(admin_post /api/v1/admin/authority/park \
        "{\"workspaceId\":\"$1\",\"reason\":\"$2\"}") || die "park failed for $1 (outbox unreachable?)"
    ok "parked $1: $(jq -c . <<<"$body") (entries held visible; no auto-retry)"
}

do_unpark() { # workspaceId
    local body
    body=$(admin_post /api/v1/admin/authority/unpark \
        "{\"workspaceId\":\"$1\",\"reason\":\"unpark\"}") || die "unpark failed for $1"
    ok "unparked $1: $(jq -c . <<<"$body") (mode_transition parks re-armed to pending)"
}

[ $# -ge 1 ] || { usage >&2; exit 2; }
cmd="$1"
shift
case "$cmd" in
preflight)
    [ $# -ge 1 ] || { usage >&2; die "preflight needs <workspaceId>"; }
    do_preflight "$1" "$([ "${2:-}" = "--park" ] && echo 1 || echo 0)"
    ;;
inflight)
    [ $# -ge 1 ] || { usage >&2; die "inflight needs <workspaceId>"; }
    ok "inflight $1: ledger_in_flight=$(inflight_count "$1")"
    ;;
park)
    [ $# -ge 2 ] || { usage >&2; die "park needs <workspaceId> <reason>"; }
    do_park "$1" "$2"
    ;;
unpark)
    [ $# -ge 1 ] || { usage >&2; die "unpark needs <workspaceId>"; }
    do_unpark "$1"
    ;;
*)
    usage >&2
    die "unknown command: $cmd"
    ;;
esac
