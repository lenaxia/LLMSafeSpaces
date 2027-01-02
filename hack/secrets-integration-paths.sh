#!/usr/bin/env bash
# Copyright (C) 2026 Michael Kao
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# hack/secrets-integration-paths.sh — decide whether a PR's changed files
# can change the outcome of .github/workflows/secrets-integration.yml (the
# Postgres + Redis integration lane). The workflow's `changes` job pipes
# `git diff --name-only origin/main...HEAD` into this script and skips the
# suite only on an explicit "false".
#
# Two rules, either one is enough to run the lane:
#
#  1. Static prefixes: the packages whose -tags=integration suites this
#     lane runs, plus the surfaces whose suites live in one of those
#     packages. Example: the MCP auto-apply handler
#     (api/internal/handlers/mcp_servers.go), pkg/mcp and pkg/types
#     (types.ResolveMCPAutoApplyTarget) are exercised by
#     pkg/secrets' MCPStoreIntegrationSuite. Coverage audit 01-matrix.md
#     §2.3 / gap 9: the #2562 surface changed without running that suite.
#     Likewise api/internal/handlers/invitations.go: its decline
#     invitee check is pinned by the server package's
#     TestIntegrationRouterRunScope over the real PgOrgStore (#2649),
#     but the handler only talks to an interface, so rule 2 misses it.
#
#  2. PG-store handlers: any changed, still-present
#     api/internal/handlers/*.go file that imports a Postgres-backed store
#     package (the stores this lane exercises), pgx, or database/sql. That
#     is computed from the file's content, so a new handler that starts
#     calling a PG store is covered without editing this list.
#
# Usage: git diff --name-only BASE...HEAD | secrets-integration-paths.sh
#   stdout: "true" or "false"; stderr: the file and rule that decided.
#   An empty file list prints "true" (an undetectable diff runs the
#   suite, never skips it).
#   Run from the repository root (rule 2 reads the changed files).
set -euo pipefail

static_re='^api/internal/app/|^pkg/secrets/|^pkg/workflows/|^api/internal/workflows/|^pkg/board/|^api/internal/services/database/|^api/internal/imagefactory/buildsvc/|^api/internal/services/passkey/|^api/internal/services/usagestream/|^api/internal/services/sessionindex/|^api/internal/services/configplanesvc/|^pkg/configplane/|^api/internal/testharness/|^api/internal/handlers/board|^api/internal/handlers/mcp|^pkg/mcp/|^pkg/types/|^api/internal/server/|^api/internal/handlers/proxy_usagestream\.go$|^api/internal/handlers/proxy_handlers\.go$|^api/internal/handlers/invitations\.go$|^api/internal/handlers/pod_session_registry\.go$|^api/internal/handlers/usagestream_phrase_integration_test\.go$|^api/internal/handlers/session_registry_integration_test\.go$|^pkg/shortid/|^pkg/abi/v1/|^cmd/workspace-agentd/mcp_|^cmd/workspace-agentd/board_manager_e2e_integration_test\.go$|^cmd/workspace-agentd/session_ref\.go$|^cmd/workspace-agentd/session_shortids\.go$|^cmd/workspace-agentd/sessionstate_wiring\.go$|^cmd/workspace-agentd/session_warm_integration_test\.go$|^cmd/workspace-agentd/sessionstate/|^pkg/abi/abiclient/|^pkg/agent/opencode/loopback\.go$|^api/migrations/|^cmd/rotate-kek/|^api/internal/services/keyrewrap/|^cmd/migrate-kek/|^go\.mod$|^go\.sum$|^\.github/workflows/secrets-integration\.yml$|^hack/secrets-integration-paths\.sh$'

# The Postgres-backed store packages this lane runs integration suites
# for, plus the raw drivers. A handler importing one of them calls a PG
# store (directly or through that package's store type).
pg_import_re='"github\.com/lenaxia/llmsafespaces/(pkg/(secrets|board|workflows)|api/internal/services/(database|passkey|sessionindex|usagestream)|api/internal/imagefactory/buildsvc)(/[^"]*)?"|"github\.com/jackc/pgx/v5(/[^"]*)?"|"database/sql(/[^"]*)?"'

files=$(cat)
if [[ -z "${files//[[:space:]]/}" ]]; then
    echo true
    exit 0
fi

hit=$(grep -m1 -E "${static_re}" <<<"${files}" || true)
if [[ -n "${hit}" ]]; then
    echo "secrets-integration-paths: run — ${hit} (static prefix)" >&2
    echo true
    exit 0
fi

while IFS= read -r f; do
    [[ "${f}" =~ ^api/internal/handlers/[^/]+\.go$ ]] || continue
    [[ -f "${f}" ]] || continue
    if grep -qE "${pg_import_re}" "${f}"; then
        echo "secrets-integration-paths: run — ${f} (handler imports a PG-backed store)" >&2
        echo true
        exit 0
    fi
done <<<"${files}"

echo "secrets-integration-paths: skip — no changed file can affect this lane" >&2
echo false
