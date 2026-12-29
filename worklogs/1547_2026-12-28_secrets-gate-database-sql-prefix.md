# Worklog: secrets-integration path gate — `database/sql/...` prefix

**Date:** 2026-12-28
**Session:** orchestrator (rational-abbey-wiggles), workspace 091fa3f6
**Status:** Complete (PR open)

## Objective
Make `main` green again on `TestSecretsIntegrationPathGate_EveryPGStoreHandlerRunsTheLane`.

## Work Completed
- `hack/secrets-integration-paths.sh`: `pg_import_re` matched only the exact import `"database/sql"`, but the drift test
  (`tests/ghaworkflows/secrets_integration_paths_test.go`, `pgPkgs`) treats `database/sql` as a prefix. #2580 added
  `api/internal/handlers/admin_workspace_defaults_test.go`, which imports `database/sql/driver` (sqlmock). That's a
  semantic merge race with #2599, which added the drift test; each was green alone. The script now matches
  `"database/sql(/[^"]*)?"`, the same prefix semantics as the test.

## Key Decisions
- Widen the script (run the lane more often) rather than narrow the test. A false "run" costs CI minutes; a false
  "skip" hides a PG-store regression.

## Blockers
None.

## Tests Run
- `go test ./tests/ghaworkflows/ -count=1`: ok (it failed on origin/main before the change).
- `echo api/internal/handlers/admin_workspace_defaults_test.go | bash hack/secrets-integration-paths.sh` → `true`.

## Next Steps
Merge once it's approved with CI green.

## Files Modified
- `hack/secrets-integration-paths.sh`
- `CHANGELOG.md`
- `worklogs/1547_2026-12-28_secrets-gate-database-sql-prefix.md`
