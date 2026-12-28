# Worklog: Route × role × scope authorization matrix (coverage S5)

**Date:** 2026-12-28
**Session:** Coverage audit S5 (gap 4) — executable authz matrix over every mutating route, a repolint row-coverage gate, the #2562 MCP auto-apply cells.
**Status:** Complete

---

## Objective

Close audit gap 4 (`01-matrix.md` §5 #4): there was no route × role × scope
authorization matrix, which is how #2562 (cross-tenant MCP auto-apply)
shipped with a test asserting the vulnerable 201. Deliver:

1. a table-driven harness enumerating every mutating route in
   `api/internal/server/router.go` × {anonymous, other-user, org-member,
   org-admin, platform-admin} × {own, other-tenant} with expected outcomes;
2. a repolint check that fails when a mutating route is added without a row;
3. matrix cells seeded from #2562 that redden when its
   `ResolveMCPAutoApplyTarget` scoping is reverted.

(The Playwright 403-UX specs, AC3, ship in a separate PR.)

---

## Work Completed

### Declarative matrix — `api/internal/server/testdata/authz_matrix.tsv`

One row per mutating route (285 today: 278 literal registrations plus the
mutating methods of the pprof `Any` and the webhook-receiver `Handle` loop):
`METHOD  PATH  CLASS  PIN  NOTE`. Classes (closed vocabulary,
`repolint.AuthzClasses`): `public`, `credential`, `authed`,
`handler-admin`, `handler-scoped`, `workspace`, `org-member`, `org-admin`,
`platform-admin`. `public`/`credential` rows must justify themselves;
`handler-scoped` rows (a target the gate cannot see — path id or body
target — scoped inside the handler/store) must name a PIN test that proves
the foreign-target refusal, or carry a ledgered `gap` with the enforcement
location in NOTE.

### Executable cells — `api/internal/server/authz_matrix_test.go`

- `TestAuthzMatrix_Cells`: 285 rows × 5 actors × 2 targets = 2850 cells
  through the PRODUCTION `NewRouter` (every handler wired) with the REAL
  guards: `WorkspaceAccessMiddleware` over a real `*workspace.Service`
  (mock DB returning tenant A/B workspaces), `OrgMemberGuard`/`OrgAdminGuard`
  over a real `OrgsHandler`, `AdminGuard`. Only the identity source is
  faked (`azAuth` sets userID/userRole/sessionID like the production
  AuthMiddleware). Outcome = 401 / 403 / 404(AdminGuard, empty body) /
  unrouted (always a failure) / allow.
- `TestAuthzMatrix_MCPAutoApplyScope`: the #2562 family as 27 cells
  (actor × route tenant × body target → status + whether a rule reached the
  store), real MCP handlers over an in-memory store that deliberately does
  NOT reimplement the PG store backstop.
- `TestAuthzMatrix_StaticInventoryMatchesRuntime`: the repolint resolver's
  inventory == gin's runtime route table (all methods, both directions).
- `TestAuthzMatrix_EveryMutatingRouteHasARow`: runs the gate in-process.

### Gate — `pkg/repolint/authz_matrix.go` (+ `cmd/repolint` wiring)

Static resolver over router.go's AST: Group prefixes followed through
locals (keyed by declaration, not name — router.go reuses `g` in sibling
blocks) and helper-function `*gin.RouterGroup`/`*gin.Engine` params
(call-site binding to a fixpoint); `Any` and `Handle`-over-a-method-range
expanded. Reddens on missing rows, stale rows, malformed rows (unknown
class, duplicate, unjustified public/credential, handler-scoped without
PIN, PIN test not found, class weaker than its mount prefix — e.g. an
`/admin/` route not `platform-admin`), and unresolvable registrations.

---

## Key Decisions

- **Gate-level cells for all routes, handler-level cells for #2562.** Most
  handlers are zero-value stubs in the fixture, so a cell can prove which
  guard stands in front of a route, not the handler's own scope check.
  Handler-level scope is therefore a PIN obligation per row (an existing
  test proving the foreign-target refusal) or a visible, counted `gap`.
- **"own"/"other-tenant" are tenants, not per-actor.** own = tenant A (home
  of org-member/org-admin), other-tenant = tenant B; other-user and
  platform-admin belong to neither, so `other-user × own` is the
  cross-user case. Platform admins are refused on `/workspaces/:id` (no
  platform-admin bypass in `CheckOwnership`) — the matrix records that.
- **Credential routes assert "refuse", not a status.** Their credential is
  the handler's own check (TokenReview, webhook HMAC, callback token); the
  cell asserts no 2xx/3xx for anonymous and for a user JWT.
- **Static gate + runtime fidelity pin** instead of shelling out to
  `go test` from repolint: the pre-commit hook stays fast and the resolver
  cannot silently drift (the runtime-diff test fails first).
- **Memory gate:** `memory.current` sat at ~16–17 GB, but almost all of it
  was reclaimable page cache (`anon` ≈ 0.6–1.1 GB of a 25.7 GB limit). Only
  single-package targeted runs (`-run TestAuthzMatrix`, `-p=2`) were run
  locally; full suites left to CI.

---

## Findings (surfaced by the matrix; not fixed in this PR)

Findings 1 and 3 were fixed by #2649; their rows now PIN its tests
(`TestRunScope_CancelForeignRun_404AndUntouched`,
`TestInvitations_Decline_EmailMismatch_Returns403`). Findings 2 and 4 are
tracked separately (#2650); their rows stay ledgered until it merges.

1. `POST /api/v1/me/runs/:runId/cancel` has no owner check: `GetWorkflowRun`
   is unscoped (`pkg/workflows/store.go:719`, "run IDs are unguessable
   UUIDs"). Any authenticated caller holding a run id can cancel it.
   **Fixed by #2649** (`authorizeRun`, foreign run → 404).
2. Trigger/workflow body workspace targets (`workspaceId`,
   `targetWorkspaceId`) are existence-checked only at create/update
   (`triggers.go:789`, `workflows.go:315,479,692`); cross-owner refusal is
   at fire time by design (#1440).
3. `POST /api/v1/invitations/:token/decline` checks only the token, with no
   caller-email match (unlike Accept) and no state check.
   **Fixed by #2649** (`requireInvitee` + pending-state guard).
4. Board epic/task mutations answer a foreign id with 403 (pkg/board
   `requireOwner`), while project routes answer the existence-hiding 404.
   `EpicActivate` can 409 on a foreign epic before the owner check.

---

## Blockers

None.

---

## Tests Run

- `go test ./api/internal/server/ -run TestAuthzMatrix -count=1` — PASS (2850 cells + 27 MCP cells).
- `go test ./pkg/repolint/ -run 'Authz|StaticRoutes' -count=1` — PASS.
- `repolint -repo .` — all checks pass, including the new authz-matrix gate.
- Sensitivity: commenting out `relayAdmin.Use(middleware.AdminGuard())` and
  idGroup's `WorkspaceAccessMiddleware` reddened 234 cells; reverting
  `types.ResolveMCPAutoApplyTarget` to a pass-through reddened 10 MCP cells
  (including `org-member × user-server → {"targetType":"all"}` → 201).
  Red CI run on the throwaway revert head `46932f95c` (closed draft #2645):
  https://github.com/lenaxia/LLMSafeSpaces/actions/runs/52270927057
  (job https://github.com/lenaxia/LLMSafeSpaces/actions/runs/52270927057/job/161667834843,
  `--- FAIL: TestAuthzMatrix_MCPAutoApplyScope`).
- `golangci-lint run ./pkg/repolint/... ./api/internal/server/...` — clean for the new files.

---

## Next Steps

- Retire the ledgered `gap` rows by adding foreign-id tests per handler
  family (board tasks/epics/projects, prompts, workflows/triggers, secrets,
  provider credentials, passkeys, API keys, image-factory configs).
- Consider a handler-level executable family (like the MCP cells) for the
  board `/me/*` surface once a board store fake exists in the server package.

---

## Files Modified

- `api/internal/server/authz_matrix_test.go` (new)
- `api/internal/server/testdata/authz_matrix.tsv` (new)
- `api/internal/server/router_openapi_contract_test.go` (extract `contractRouterConfig()`)
- `pkg/repolint/authz_matrix.go` (new)
- `pkg/repolint/authz_matrix_test.go` (new)
- `cmd/repolint/main.go` (wire `runAuthzMatrix`)
- `worklogs/NNNN_2026-12-28_authz-route-role-matrix.md` (this file)
