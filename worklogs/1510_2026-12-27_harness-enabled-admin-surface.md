# Worklog: Harness enablement — admin UI, PUT validation, observable fallback, MCP tools

**Date:** 2026-12-27
**Session:** tsk-torrid-sapling-kicks. On llmsafespaces-ops-prod pi is fully delivered (`controller.piDelivery` pinned) but never offered, because the only way to enable it was a hand-issued `PUT /api/v1/admin/settings/harness.enabled`.
**Status:** Complete (PR open, review pending)

---

## Objective

Make the instance harness offer (`harness.enabled`) settable and visible from the platform-admin UI and from MCP (platform server + in-workspace agent), reject bad values at write time, make the read-failure fallback observable, and decide on a Helm seed.

## Work Completed

1. **PUT validation (`pkg/settings`).** `SettingDef.Enum` now also bounds every element of a `strings` setting, and the new `SettingDef.Locked` lists always-present values. `harness.enabled` carries `Enum = agent.HarnessTypeNames()` (the registry) and `Locked = [opencode]`. `Normalize` trims, de-duplicates, unions the locked values in and orders by the registry. Unknown elements are kept so that `Validate` rejects them, naming every rejected value and the valid ones. The generic admin PUT already ran `Normalize`+`Validate` per key, so the check landed there. The PUT 400 also carries `validValues`, and a 200 echoes the stored (normalized) value. Before this, unknown ids were stored and then silently dropped on read. Schema version 17 → 18 as first written; after the rebases over #2549 (which took 18 for `triggers.maxPerOrg`) and #2570 (S7, which took 19 removing the dead notify toggles) it is 19 → 20, with the canary twins bumped to 20.
2. **Catalog + observable fallback (`api/internal/services/workspace`).** `EnabledHarnesses` and the new `HarnessCatalog` share one computation. A settings read failure still degrades to opencode-only, but now it also ticks `llmsafespaces_harness_enabled_read_fallback_total` (alert `LLMSafeSpacesHarnessEnabledReadFallback`, warning, `increase[5m]` held 10m — the window is shorter than `for`, so a single blip cannot fire) and the catalog carries `fallback` / `fallbackReason`.
3. **Routes (`api/internal/handlers/harnesses.go`).** `GET /api/v1/harnesses` serves any authenticated user. `GET /internal/v1/harnesses` and `PUT /internal/v1/harnesses/enabled` use pod identity (TokenReview, SA ↔ workspace). The PUT also requires the pod's owner to be a non-suspended platform admin, and returns 403 otherwise. The write goes through the same `InstanceService.Set` as the admin PUT. `harness_no_switch_pin_test.go` admits these three instance-level routes by name, since none of them addresses a workspace binding.
4. **Admin UI.** `HarnessesControl` sits on the platform-admin Settings page and replaces the free-text tag list for this key. It lists every registry harness, shows opencode as "Always on" with its switch disabled, and lets the admin toggle the others. Save sends the full list through the existing admin PUT, then the control re-reads the catalog and shows the effective list. It also shows the fallback warning and notes that bound workspaces are unaffected.
5. **MCP.** `pkg/mcp` gains `harness_list` and `harness_enabled_set`. The set tool takes the full list, keeps opencode, rejects unknown ids against the server's catalog, writes via `PUT /api/v1/admin/settings/harness.enabled`, and returns the effective catalog. The in-workspace agent MCP surface is not served from `pkg/mcp`: agentd hand-rolls its catalog (`cmd/workspace-agentd/mcp_server.go`). Both tools were therefore added there too (`mcp_harness_tools.go`, over the internal routes), with descriptions pinned equal to the platform server's.

## Key Decisions

- **"Existing workspaces keep their harness" was checked in code before the UI claims it.** `harness_binding.go`: the enabled set is read only by `validateHarnessForBind`, which runs only on born-unbound workspaces (`BindWorkspaceHarness` / `resolveSessionHarness` unbound arms) and at create. The bound arms return before any enablement check ("bound workspaces ignore enablement changes"), and the controller never reads the setting. Not-yet-bound workspaces do see the change, and the UI says so.
- **Non-admin 403 on the platform MCP server.** `AdminGuard` answers non-admins with 404, which hides the route. `HTTPClient.SetEnabledHarnesses` maps a 404/403 from that one known-key route to `ErrPlatformAdminRequired` ("API error 403 … requires the platform admin role"). AdminGuard was not changed, because that would alter every admin route's posture. The Bedrock tools' doc claims a 403 that is really this 404. That gap is noted here and not fixed in this PR.
- **Helm seed: rejected.** Three reasons:
  1. The boot-time `settings.Seed` (app.go) already inserts the schema default for every missing key on every start. So after the first boot `harness.enabled` always has a row, and a "seed when the DB has no value" Helm key would be a no-op on every existing install, including llmsafespaces-ops-prod.
  2. `instance_settings` has no provenance column, so a seeded `["opencode"]` cannot be told apart from an admin-chosen `["opencode"]`. "Never overwrite an admin value" therefore can't be implemented without a schema migration.
  3. The precedence model has exactly two layers: a Helm override (`SetHelmOverrides`, read-only, wins over the DB; used for email and the storage class) and the DB. A seed-only third layer is new semantics for a single key.
  Operators who want Helm-owned enablement can use the existing override pattern (read-only, with a "Managed by Helm" badge in the new control). Everyone else uses the UI or `harness_enabled_set`.

## Verification

- Born-red, A/B checked first-hand (reverted, not committed): making `validateStringsVocabulary` a no-op turns 6 pins red across `pkg/settings`, `handlers` and the `server` integration test. Removing the `countHarnessEnabledReadFallback()` call turns `TestHarnessCatalog_ReadFailureIsObservable` red. The settings tests failed to compile before `SettingDef.Locked` existed.
- `go test` is green for `pkg/settings`, `pkg/mcp`, `pkg/repolint`, `api/internal/{handlers,server,services/workspace,app}` and `helm` (with helm 3.19.5 on PATH).
- In `cmd/workspace-agentd`, every new test and the tools/list / auth-gate pins pass. The only failures are `TestMCPCreateSession_PiHarness_RoundTrip` and `TestMCPRenameSession_PiHarness_RoundTrip`, and they also fail on pristine main on this host (the known pi-subprocess dev-host family).
- golangci-lint v2.13.1 reports 0 issues on the touched trees. `NewRouter`'s funlen and `callMCPTool`'s gocyclo budgets are kept by using helpers.
- Frontend: vitest shows 273 files / 3045 tests green, `tsc -b` is clean, and eslint is clean on the touched files.

## Files

pkg/settings/{schema,validate,normalize}.go (+harness_enabled_test.go), pkg/types/workspace.go, api/internal/services/workspace/{harness_binding,bind_metrics}.go (+harness_catalog_test.go), api/internal/handlers/{harnesses,settings}.go (+harnesses_test.go), api/internal/server/router.go (+harnesses_integration_test.go, router_openapi_contract_test.go, harness_no_switch_pin_test.go), api/internal/app/app.go, pkg/mcp/{client,server,harness_tools}.go (+tests), cmd/workspace-agentd/{mcp_server,mcp_harness_tools}.go (+test), helm/templates/prometheus-rules.yaml, helm/chart_test.go, sdks/openapi.yaml, sdks/canary/*, docs/api/{mcp,rest}.md, frontend/src/{api/harnesses.ts,api/settings.ts,components/platform-admin/HarnessesControl.tsx(+test),pages/AdminSettingsPage.tsx(+test)}.
