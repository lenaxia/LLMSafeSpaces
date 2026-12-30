# Worklog: secrets-integration path gate covers the MCP handler, pkg/mcp, pkg/types and every PG-store handler

**Date:** 2026-12-27
**Session:** Board task `tsk-bronze-cyclone-triumphs` (coverage audit S10, gap 9; `test-audit/01-matrix.md` §2.3).
**Status:** Complete

---

## Objective

`secrets-integration.yml` skipped its whole suite on a PR that touched only `api/internal/handlers/mcp_servers.go`, `pkg/mcp/` or `pkg/types/`. Those are the #2562 surfaces (MCP auto-apply scope), and their integration coverage is `MCPStoreIntegrationSuite` in `pkg/secrets`. The same was true of any handler that calls a PG store without being on the hand-written list.

## Work Completed

- The inline `grep -qE` filter moved to `hack/secrets-integration-paths.sh`. It reads the changed-file list on stdin and prints `true`/`false`.
  - Rule 1: the previous static prefixes, plus `^api/internal/handlers/mcp`, `^pkg/mcp/`, `^pkg/types/` and the script itself.
  - Rule 2: a changed `api/internal/handlers/*.go` that still exists and imports a PG-backed store package this lane tests (`pkg/secrets`, `pkg/board`, `pkg/workflows`, `services/{database,passkey,sessionindex,usagestream}`, `imagefactory/buildsvc`), `pgx/v5` or `database/sql`. About 50 of 114 handler files match today. The rule reads file content, so a new PG-store handler is covered without editing a list.
  - An empty diff still prints `true`.
- `MCPStoreIntegrationSuite` runs in its own verbose step (`-v -run '^TestMCPStoreIntegrationSuite$'`), and the `./pkg/secrets/...` package step skips it. It still runs exactly once, and its subtests are now visible by name in the log.

## Key Decisions

- The rules moved from an inline regex into a script, so a Go test can execute them (the `hack/nightly-red-tracker.sh` pattern).
- "Any handler that calls a PG store" is decided from the file's imports at diff time, not from a hand-written list. A list would go stale on the next new handler.
- The MCP suite is split out with `-run`/`-skip` instead of adding `-v` to the whole `pkg/secrets` run. Its subtests appear by name, and the rest of the log stays quiet.

## Blockers

None.

## Tests Run

- `go test -count=1 -run SecretsIntegration ./tests/ghaworkflows/` passes. It covers:
  - the decision table;
  - the go/parser drift guard over every PG-store handler;
  - the workflow wiring.
- The old inline regex (from `origin/main`) does not match `api/internal/handlers/mcp_servers.go`, so the lane used to skip.
- CI on throwaway PR #2600, which is this branch plus a comment-only edit to `mcp_servers.go`. Its gate input excludes this PR's own files.
  - Detect job 161304992677 logs `run — api/internal/handlers/mcp_servers.go (static prefix)`.
  - Integration job 161308319352 runs `TestMCPStoreIntegrationSuite` with 13 named subtests, all PASS.

## Next Steps

- Close #2600 once this merges.

## Files Modified

- `.github/workflows/secrets-integration.yml`: the detect step calls the script, and a new verbose MCP suite step is added; the package step skips the MCP suite.
- `hack/secrets-integration-paths.sh` (new)
- `tests/ghaworkflows/secrets_integration_paths_test.go` (new)
- `CHANGELOG.md`
- this worklog
