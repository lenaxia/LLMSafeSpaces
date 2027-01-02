# Worklog: Delete the dead parallel auth/validation middleware

**Date:** 2026-12-31
**Session:** tsk-arctic-cipher-notices (weekly code dive 2026-12-31): remove the unwired `api/internal/middleware` auth/validation stack that the package README told contributors to use
**Status:** Complete

---

## Objective

`api/internal/middleware/auth.go` (`AuthMiddleware`, `AuthConfig`,
`DefaultAuthConfig`, `AuthorizationMiddleware`, `RequirePermissions`,
`shouldSkipAuth`, `extractToken`, `authMethodForToken`) and
`validation.go` (`ValidationMiddleware`, `ValidateRequest`,
`ValidationConfig`, `DefaultValidationConfig`, the custom validators and
`getValidationErrorMessage`) had no production callers. The README
documented them as the way to protect routes. Delete them, point the
README at the live stack, and pin the names in repolint.

---

## Work Completed

### Deletion
- Deleted `auth.go`, `auth_method_test.go`, `validation.go`,
  `validation_nohtml_test.go`, `tests/auth_test.go` and
  `tests/validation_test.go`.
- `tests/auth_rbac_test.go` → `tests/org_permission_matrix_test.go`. The
  `RequirePermissions` / `AuthorizationMiddleware` cases were dropped.
  `TestRBAC_OrgPermissionMatrix`, which exercises the live
  `OrgMemberGuard` / `OrgAdminGuard`, was kept.
- `handlers/binding_errors.go`: dropped the "keep in sync with
  getValidationErrorMessage" duplication note. `bindingErrorMessage` is now
  the only message table.

### README
- `middleware/README.md`: the Authentication section now documents
  `services.GetAuth().AuthMiddleware()` / `OptionalAuthMiddleware()`
  (in `services/auth/auth.go`), including the context keys they set and
  how they fail. A new Authorization Guards table covers `AdminGuard`,
  `OrgMemberGuard`, `OrgAdminGuard`, `FeatureGuard` and
  `WorkspaceAccessMiddleware`. The Validation section now says that
  handlers bind with `ShouldBindJSON` and `binding_errors.go`. The chain
  example no longer calls `middleware.AuthMiddleware`.
- `tests/README.md` and `MISSINGTESTS.md` no longer point at the deleted
  files.

### Repolint
- `pkg/repolint/deleted_symbols.go`: added `deletedSymbolPatterns`,
  word-boundary regex pins that can be limited to a path. The existing
  substring list could not hold `AuthMiddleware` or `extractToken`,
  because the live auth service has `(*Service).AuthMiddleware` and
  `(*Service).extractToken`, and `pkg/types` has its own `AuthConfig`. So
  `func AuthMiddleware(`, `type AuthConfig` and `extractToken` are pinned
  only under `api/internal/middleware`, `middleware.AuthMiddleware` /
  `middleware.AuthConfig` are pinned as qualified references, and the
  unique names are pinned as bare words. A union prefilter keeps it to one
  regex pass per file.

---

## Key Decisions

- The whole of `validation.go` went, not just the exported functions. The
  `nohtml` / `alphanum_space` / `iso8601` validators were registered only
  on that file's private `validator` instance, which only the dead
  functions used. Gin binding never saw them, so the `nohtml` tests were
  pinning code that never ran in production.
- `authMethodForToken` went too. Only the dead `AuthMiddleware` used it.
  The live path records `auth_attempts_total` only from password login,
  and that has not changed.

---

## Blockers

None.

---

## Tests Run

- `go build ./...`, `go vet ./api/... ./pkg/repolint/... ./cmd/repolint/...`: pass.
- `go test ./api/internal/middleware/... ./api/internal/handlers/`: pass.
- `go test ./pkg/repolint/ -run DeletedSymbols`: pass, including the new
  `TestDeletedSymbolsCheck_DeadAuthValidationMiddleware` (re-adds flagged,
  live service methods and the `pkg/types` type clean) and
  `TestDeletedSymbolsCheck_APITree`.
- `make repolint`: all checks pass. With `auth.go` restored from main, it
  exits 1 and lists the re-added symbols.

---

## Next Steps

None for this story. CI and review are next.

---

## Files Modified

- `CHANGELOG.md`
- `api/internal/handlers/binding_errors.go`
- `api/internal/middleware/MISSINGTESTS.md`
- `api/internal/middleware/README.md`
- `api/internal/middleware/auth.go` (deleted)
- `api/internal/middleware/auth_method_test.go` (deleted)
- `api/internal/middleware/validation.go` (deleted)
- `api/internal/middleware/validation_nohtml_test.go` (deleted)
- `api/internal/middleware/tests/README.md`
- `api/internal/middleware/tests/auth_test.go` (deleted)
- `api/internal/middleware/tests/validation_test.go` (deleted)
- `api/internal/middleware/tests/auth_rbac_test.go` → `tests/org_permission_matrix_test.go`
- `pkg/repolint/deleted_symbols.go`
- `pkg/repolint/deleted_symbols_test.go`
- `worklogs/NNNN_2026-12-31_delete-dead-auth-validation-middleware.md`
