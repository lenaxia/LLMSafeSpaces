# NNNN — canary: s-secret-audit waits for the async audit writer

## Symptom

PR #2603 (head `a9d9c043f`, image-factory only), job 161415027308
(attempt 1 of run 52174495479), step "Python canaries":

```
PASS create-for-audit: no error
PASS get-audit: no error
PASS get-audit: entries non-nil
FAIL get-audit: entry for created secret present
```

The rerun (attempt 2) passed. The last 60 `ci.yml` runs on main had no
failed canary job, so this is a rare timing flake, not a regression.

## Root cause: the audit log is eventually consistent by design

- `api/internal/app/app.go:652` wraps the pg secret store in
  `secrets.NewAsyncAuditLogger(pgStore, 4096, log)`, and `:670` hands
  that wrapper to `NewSecretService`.
- `pkg/secrets/secret_service.go:123` (`CreateSecret`) calls
  `s.audit(... "create" ...)`, which ends in `s.store.LogAudit` (`:576`).
- `pkg/secrets/pg_secret_store.go:583-690`: `AsyncAuditLogger.LogAudit`
  only enqueues onto a buffered channel. A background goroutine (`run()`)
  does the `INSERT` later. The create request returns before the row
  exists.
- `GET /api/v1/secrets/audit` (`api/internal/handlers/secrets.go:493`)
  reads `secret_audit_log` directly
  (`PgSecretStore.QueryAudit`, `pg_secret_store.go:516`).

Ruled out:
- **Pagination/order.** The query is `ORDER BY timestamp DESC LIMIT 100`,
  scoped to the user, so a fresh entry is at the top of the first page.
- **Product bug.** `create` always emits an entry, and the same run's Go
  and TypeScript canaries found it.

The Go twin already had a retry loop that said "AsyncAuditLogger writes
entries asynchronously". The Python and TypeScript twins read once,
straight after create, so they raced the writer.

## Fix

- Python and TypeScript canaries now poll with a bounded wait (10s
  deadline, 250ms interval) for the entry matching the created secret.
  The Go twin's fixed 5×500ms loop uses the same deadline. The assertion
  is kept. On timeout it fails with `not visible within 10s`.
- `docs/api/rest.md` and `sdks/openapi.yaml` now say the audit log is
  eventually consistent, return newest-first, and are capped at 100
  entries.

## Verification

Tested against a local fake API that persists the audit entry after a
random 0–1.5s delay:

- old Python: 20/20 runs fail; new Python: 0/30 fail
- old TypeScript: 10/10 fail; new TypeScript: 0/30 fail
- new Go: 0/30 fail
- writer delayed 60s: Python, Go and TypeScript all FAIL at about 10s, so
  the assertion is still live
