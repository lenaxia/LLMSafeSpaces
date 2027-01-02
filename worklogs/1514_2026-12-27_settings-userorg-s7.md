# Worklog: S7 — user and org settings that don't stick or invert their meaning

**Date:** 2026-12-27
**Session:** Settings audit story S7 (tsk-insular-canal-generates): findings F18, F19, F20, F21 from `settings-audit/00-summary.md`
**Status:** Complete (PR open, awaiting automated review)

---

## Objective

Fix the user/org settings defects S7 covers:
- **F18:** the org "0 = unlimited" limits blocked everything; the MCP default 5 was hidden; `allowed_image_configs` was never enforced.
- **F19:** user preferences (theme, fontSize, compactMode) never loaded from the server, and saving the theme issued two PUTs.
- **F20:** dead user and org controls.
- **F21:** saving the Board config panels wiped `wrapUpReviewer` / project `model`.

---

## Work Completed

### F18 — org limits, MCP default, image restrictions
- `pkg/types/orgs_policy.go`: new `UnlimitedQuota` (-1) and `limitOrUnlimited`. A stored limit ≤ 0 now reads as unlimited for `MaxWorkspaces`, `MaxActive` and `MaxMcpServers`. An unset MCP cap is still `DefaultMaxMcpServersPerWorkspace` (5).
- `api/internal/services/policy/service.go`:
  - `applyPolicyValue` decodes `allowed_image_configs`. Before this it fell through, so `isImageConfigRestricted` always saw nil.
  - `intersect` carries `AllowedImageConfigs` through `intersectLists`.
  - `minInt` was replaced by `minLimit`, so a 0 ("unlimited") never beats a positive cap at the other tier.
- `api/internal/handlers/mcp_servers.go`:
  - `resolveWorkspaceQuota` maps the raw row through `MaxMcpServers()`.
  - `Bind` skips the check when the quota is `UnlimitedQuota`.
- `frontend/src/components/org-admin/OrgSettingsTab.tsx`:
  - The MCP cap shows the effective default 5 when unset. Saving persists what members already get, never 0.
  - Inputs got labels.
  - Default image copy now says "config hash"; names never resolve (`resolveImageFactoryConfig` looks up by hash).
  - The max-active copy no longer claims "run simultaneously"; it is enforced at create only.

### F19 — preferences apply at app load; one PUT
- New `frontend/src/providers/UserSettingsSync.tsx`, mounted inside `AuthProvider` in `App.tsx`. It loads `GET /users/me/settings` into the shared store once per authenticated user id. It replaces the `document.cookie.includes("lsp_session")` gate, which never passed in a browser because the cookie is HttpOnly.
- `ThemeProvider.tsx` now derives theme, fontSize and compactMode from the shared store (`useUserSetting`) and applies them in effects. `lsp-theme` stays as a pre-auth boot mirror. `setTheme` goes through the store, so there is one PUT.
- `UserSettingsTab.tsx`: removed `applySideEffect`. It caused the second theme PUT, and its fontSize/compact writes are now ThemeProvider's job.
- `useUserSettings.ts`: an optimistic write is reconciled when the key's last in-flight write settles (04 U0b). The store then holds the newest value the server accepted, or the pre-write value (or its absence) if none was. That holds even when same-key writes race and both reject (review round 1 on #2570).
- `styles/index.css`: removed the unread `--spacing-scale` variable.

### F20 — dead controls (04 "UI controls with no effect")
| Control | Resolution |
|---|---|
| `notifyOnSessionComplete` / `notifyOnWorkspaceReady` | **Removed** from `UserSettings()`. `SchemaVersion` 18→19 (main took 18 for `triggers.maxPerOrg`, #2549), canary twins updated. `UserService.GetAll` now drops stored keys that aren't in the schema, so orphaned rows don't resurface. |
| Org Image Restrictions (`allowed_image_configs`) | **Wired** (F18 above), with a real-policy create test. |
| Board "Default worker slots" | **Wired**: New Project seeds its slots from `GET /me/board/config` `defaultWorkerSlots` (falls back to 2). The project dialog's "effective … slots" now shows the project's own slots. |
| Board review column off/manual | **Removed** the selects (only `auto` has a consumer, `persona.go`). A stored non-auto value shows a note with "Reset to auto" / "Clear override" and is otherwise carried back unchanged. The backend still accepts the values (API/MCP compatibility). |
| Secrets "LLM Providers" type | **Removed** from the create menu (dropped at `injection.go:167`). It is kept as `legacyOnly` so existing rows stay visible and deletable. The banner points to Provider Keys. The default type is now `env-secret`. The ssh-key `key_type` default is now actually in state, and the stale api-key banner copy is fixed. |
| MCP user "Auto-apply to my workspaces" | **Wired by #2562** (landed on main during this lane). `types.ResolveMCPAutoApplyTarget` fills the owner id and rejects out-of-scope targets; covered by `mcp_autoapply_scope_test.go` and `mcp_store_scope_integration_test.go`. This lane's own `scopedAutoApplyTarget` duplicate was dropped at rebase in favor of main's. |

### F21 — Board config REPLACE wipe
- `pkg/board/config.go`: `BoardConfig.WrapUpReviewerSet`, set by `MergeBoardConfig` when a tier stored the key. This is the same set-ness pattern as `stagePersonasSet`. OpenAPI documents it.
- `BoardDefaultsDialog` carries `wrapUpReviewer` back only when it is set, so the code default is never materialized.
- `ProjectConfigDialog` carries the stored `overrides.wrapUpReviewer` and `overrides.model` back unchanged.

---

## Assumptions (Rule 7) and validation

1. **The session cookie is HttpOnly, so `document.cookie` never shows it.** Verified: `api/internal/server/router.go:1040` `SetCookie(..., true, true)`.
2. **`useAuth().user` is non-null exactly when authenticated.** Verified: `providers/AuthProvider.tsx:23,54` sets it from `/auth/me`. `UserSettingsSync.test.tsx` covers "no fetch before auth".
3. **Nothing reads `notifyOn*`.** Verified: repo grep finds only `schema.go` (and now the tests).
4. **Raw org MCP policy rows are read in `resolveWorkspaceQuota`, not through EffPol.** Verified at `mcp_servers.go:717-746`. Both paths now share `MaxMcpServers()`.
5. **`isImageConfigRestricted` treats an empty list as unrestricted and nil as fail-open.** Verified: `workspace_service.go:1615-1618`. Tests cover the empty list, a listed hash and an unlisted hash.
6. **The project GET `overrides` carries `wrapUpReviewer` / `model` when stored.** Verified: `BoardConfigOverride` JSON tags `omitempty` (`config.go:274,283`).
7. **The user-tier PUT accepts `wrapUpReviewer` and rejects `model`.** Verified: `config.go:549` and the project-only key check. The defaults dialog never sends `model`.
8. **The seeding join matches `target_id = userID` for user rules.** Superseded at rebase: #2562 owns this and pins it in `mcp_store_scope_integration_test.go`.

**Known edge (not a regression):** both REST PUTs re-validate role references (`validatePersonaRoleRefs`, `config.go:906,1134`). A stored `wrapUpReviewer` whose role has since been deleted therefore makes a panel save fail with a 400 that names the key, rendered inline. Before this change the save silently deleted the reference. Stored `stagePersonas` references already behave this way.

---

## Key Decisions

- **0 = unlimited in the accessors, not a UI "unset".** The UI label already promised it, and existing stored 0s are fixed without a migration. The UI shows the MCP default 5 so that saving the form never changes effective behavior.
- **Review column off/manual: remove the controls, keep the data.** Implementing "off" would mean hiding a stage column. Removing the selects follows the AC ("wired or removed"); the stored value is preserved and visible.
- **No `requestAskNotificationPermission` toggle.** Out of S7's AC. The dead toggles were removed instead of being repurposed.

---

## Blockers

None.

---

## Tests Run

Toolchain: image Go 1.26.6 arm64 (`/usr/local/share/mise/installs/go/1.26.6`) with `GOTOOLCHAIN=auto`, which switches to the cached `go1.26.12.linux-arm64` that `go.mod` requires. The persisted `/workspace/.local` Go and golangci-lint binaries are x86-64 and won't run on this arm64 pod. golangci-lint v2.13.1 (the CI pin) was an arm64 build.

- **Born red:** the test files alone, copied onto `origin/main`, failed in every touched area:
  - pkg/types, pkg/settings, pkg/board (build), policy, workspace.
  - handlers: 9 failures (auto-apply scope, bind quota 0, board REST wire).
  - vitest: 24 failures plus the `UserSettingsSync` import.
- **Green on branch:**
  - `go test -timeout 300s ./pkg/types/ ./pkg/settings/ ./pkg/board/`: ok.
  - `go test -timeout 600s ./api/internal/services/policy/ ./api/internal/services/workspace/`: ok.
  - `go test -run 'MCP|Mcp|AutoApply|Bind|OrgCreate|BoardConfig' ./api/internal/handlers/`: ok.
  - `go vet -tags integration` on the touched packages: clean. The PG integration suites skip locally (no `TEST_DATABASE_URL`); CI runs them.
  - `golangci-lint run --new-from-merge-base=origin/main` on the touched packages: clean after fixing one misspelling.
  - `vitest run` on board, settings, org-admin, providers, hooks, Composer, ModelSelector, Sidebar, SettingsPage and App: 1302/1305 passed. The 3 failures were load timeouts on the first test of 3 BoardPage files; those files pass in isolation (59/59).
  - `tsc --noEmit`: clean.
  - `eslint` on the touched files: 0 errors (1 warning, pre-existing).

---

## Next Steps

- Address the automated review findings on the PR until APPROVED. The orchestrator merges.
- Follow-ups out of S7 scope (04's fix list): `requestAskNotificationPermission` has no caller; the MCP tab can't display or remove auto-apply rules (no `listAutoApply` UI, no org DELETE route).

---

## Files Modified

- `README-LLM.md`
- `api/internal/handlers/{mcp_servers.go, mcp_servers_test.go, mcp_bind_quota_test.go (new), board_config_test.go, board_config_integration_test.go}`
- `api/internal/server/router_board_config_integration_test.go`
- `api/internal/services/policy/{service.go, service_test.go}`
- `api/internal/services/workspace/org_policy_wiring_test.go` (new)
- `pkg/types/{orgs_policy.go, orgs_policy_test.go (new), mcp_test.go}`
- `pkg/settings/{schema.go, user_service.go, user_service_test.go}`
- `pkg/board/{config.go, config_test.go}`
- `sdks/openapi.yaml`; `sdks/canary/{go/scenarios/s-user-settings/main.go, python/scenarios/s_user_settings.py, typescript/scenarios/s-user-settings.ts}`
- `frontend/src/App.tsx`
- `frontend/src/providers/{ThemeProvider.tsx, ThemeProvider.test.tsx, UserSettingsSync.tsx (new), UserSettingsSync.test.tsx (new)}`
- `frontend/src/hooks/{useUserSettings.ts, useUserSettings.test.ts}`
- `frontend/src/components/settings/{UserSettingsTab.tsx, UserSettingsTab.test.tsx (new), SecretsTab.tsx, SecretsTab.test.tsx}`
- `frontend/src/components/org-admin/{OrgSettingsTab.tsx, OrgSettingsTab.test.tsx}`
- `frontend/src/components/board/{BoardConfigPanels.tsx, BoardConfigPanels.test.tsx}`
- `frontend/src/api/board.ts`
- `frontend/src/pages/{BoardPage.tsx, BoardPage.validation.test.tsx, boardTestUtils.tsx}`
- `frontend/src/styles/index.css`
- `frontend/tests/e2e/board-config.spec.ts`
- `worklogs/1514_2026-12-27_settings-userorg-s7.md` (this file)
