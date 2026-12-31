# Worklog: one MCP server name charset, enforced at the boundary (#2759)

Story `tsk-crystal-bloom-refrains`. Fixes #2759.

## The problem

An MCP server named `LiteLLM` passed the API (`types.ValidMCPServerName`,
`[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}`) and the DB CHECK (000012). agentd's
materializer then skipped it, because `validation.ValidateSecretName` only
accepts lowercase. The skip showed up only in the init-container log, with
no audit row.

## What changed

- **API:** `types.ValidMCPServerName` and its separate regex are gone.
  Create and update call `validateMCPServerName`, which is
  `validation.ValidateSecretName` plus the existing 63-character limit. An
  invalid name gets a 400 that names the allowed charset.
- **Migration 000077:**
  - Lowercases each mixed-case name that does not collide with another name
    in the same `(owner_type, owner_id)` scope.
  - Leaves each colliding row unchanged and reports it with one
    `RAISE WARNING` line (id, scope, name, conflicting ids). It ends with a
    `RAISE NOTICE` summary.
  - Replaces `mcp_servers_name_check` with `^[a-z0-9_][a-z0-9._-]{0,62}$`.
    The constraint is added `NOT VALID` and is `VALIDATE`d only when no
    leftover rows remain.
  - Down restores the 000012 CHECK as `NOT VALID`. The lowercasing is not
    reverted.
- **Builder:** `buildMCPEntries` runs the same `ValidateSecretName` gate
  before it decrypts anything. A server that fails it is skipped with an
  `mcp_name_invalid` audit row, which mirrors `mcp_decrypt_failed`.

## Tests

- `api/internal/handlers`: the charset table, plus admin create and org
  update each returning a 400 for `LiteLLM`.
- `pkg/secrets`: `TestBuildWorkspaceBatch_InvalidMCPName_SkippedWithAudit`.
- `api/migrations` (integration, against PG):
  - `TestMigration000077_Backfill`: lowercasing, collisions left and
    reported, the CHECK left NOT VALID and enforced on new writes, and the
    down migration.
  - `TestMigration000077_CleanValidates`: with no collisions the CHECK is
    validated.
  - Both run in a new CI step in `board-generation-suite`.
