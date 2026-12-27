# Worklog: secrets-integration path gate covers the MCP handler, pkg/mcp, pkg/types and every PG-store handler

**Date:** 2026-12-27
**Session:** Board task `tsk-bronze-cyclone-triumphs` (coverage audit S10, gap 9; `test-audit/01-matrix.md` §2.3).
**Status:** Complete

---

## Objective

`secrets-integration.yml` skipped its whole suite on a PR that touched only `api/internal/handlers/mcp_servers.go`, `pkg/mcp/` or `pkg/types/`. Those are the #2562 surfaces (MCP auto-apply scope), and their integration coverage is `MCPStoreIntegrationSuite` in `pkg/secrets`. The same was true of any handler that calls a PG store without being on the hand-written list.

## Change

- The inline `grep -qE` filter moved to `hack/secrets-integration-paths.sh`. It reads the changed-file list on stdin and prints `true`/`false`.
  - Rule 1: the previous static prefixes, plus `^api/internal/handlers/mcp`, `^pkg/mcp/`, `^pkg/types/` and the script itself.
  - Rule 2: a changed `api/internal/handlers/*.go` that still exists and imports a PG-backed store package this lane tests (`pkg/secrets`, `pkg/board`, `pkg/workflows`, `services/{database,passkey,sessionindex,usagestream}`, `imagefactory/buildsvc`), `pgx/v5` or `database/sql`. About 50 of 114 handler files match today. The rule reads file content, so a new PG-store handler is covered without editing a list.
  - An empty diff still prints `true`.
- `MCPStoreIntegrationSuite` runs in its own verbose step (`-v -run '^TestMCPStoreIntegrationSuite$'`), and the `./pkg/secrets/...` package step skips it. It still runs exactly once, and its subtests are now visible by name in the log.

## Verification

- `tests/ghaworkflows/secrets_integration_paths_test.go` runs the script:
  - a decision table: the MCP handler alone, `pkg/mcp`, `pkg/types`, import-only handlers → `true`; docs, frontend, a handler with no PG store, a deleted handler → `false`;
  - every handler whose imports (parsed with `go/parser`, independently of the script's grep) include a PG-store package → `true`;
  - the workflow pipes into the script and has the verbose MCP step plus the `-skip`.
- Evidence for "a PR touching only `mcp_servers.go` runs the suite": a throwaway PR with a one-line comment change to that file only (linked from the PR).
