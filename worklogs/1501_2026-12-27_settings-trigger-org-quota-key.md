# Worklog: Restore org trigger creation; guard undeclared setting keys

**Date:** 2026-12-27
**Session:** Settings-audit story S1 (findings F1, F17): `triggers.maxPerOrg` schema key, key-literal walker, registry/schema parity
**Status:** Complete

---

## Objective

Settings-audit `00-summary.md` §4 S1:

1. `triggers.maxPerOrg` is read by `TriggersHandler.checkQuota` (`api/internal/handlers/triggers.go:1496-1500`) but is not in the schema, so `InstanceService.get` returns `unknown instance setting key` and every `POST /api/v1/orgs/:id/triggers` returns 500 (F1, P0).
2. Nothing checks that keys read by callers exist in the schema (the root cause of F1 and #946), and the `KnownKeys` registry had drifted from the schema: it carried a phantom `rateLimiting.defaultWindow`, had 12 wrong defaults, and was missing 7 keys (F17).

---

## Work Completed

### Assumptions (Rule 7), each validated

| # | Assumption | Validation |
|---|---|---|
| A1 | In production, the org triggers handler's quota checker is the real `*settings.InstanceService`, not a mock. | `api/internal/app/app.go:422` (`instanceSettings := settings.NewInstanceService`), `:749` (`NewOrgTriggersHandler(wfStore, instanceSettings, …)`). |
| A2 | `InstanceService.get` rejects keys missing from the schema index, and an unset declared key resolves to the schema default. | `pkg/settings/instance_service.go:238-240` (rejection) and `:259` (`return def.Default`). Born-red run: main returns 500 for org create (below). |
| A3 | `POST /api/v1/orgs/:id/triggers` reaches `OrgCreate` → `checkQuota(…, WorkflowOwnerOrg, …)`. | `api/internal/server/router.go:2649`; `triggers.go:488-494`. |
| A4 | Changing registry defaults changes no runtime behaviour. `Key.Default()` is consumed only for the `devPreview.*` keys, whose defaults are unchanged. | `grep -rn '\.Default()' --include=*.go` outside `pkg/settings` → only `api/internal/app/dev_preview_wiring.go:26-47` (devPreview keys). |
| A5 | `KnownKeys`/`IsKnown` have no production caller, so the old comment "PUT /admin/settings validates against this set" was false. | `grep -rn 'KnownKeys\|IsKnown('` → only `registry.go` and tests. The comment is rewritten. |
| A6 | A new schema key needs no DB migration. | A2: an unset key resolves to `def.Default`. No stored rows are read for absent keys. |
| A7 | The admin UI picks up the new key with no frontend change. | `04-ux.md` "Schema keys with no UI control": SettingsForm renders every schema key, and the `Triggers` category already exists. A `SchemaVersion` bump (17 → 18) refreshes the cache. |
| A8 | `rateLimiting.defaultWindow` in `api/internal/config/config.go:136`, `README-LLM.md:2294` and `docs/api/authentication.md:123` is the separate env/Helm config knob, not the settings-registry key. It is out of scope for S1 (the F15 env-plumbing removal belongs to S6). | Read `config.go:136` (`mapstructure:"defaultWindow"` on the env config struct). None of those reference `settings.KeyRateLimitingDefaultWindow`. |
| A9 | Only 2-argument `Get{Bool,Int,String,Strings}(ctx, key)` calls are instance-settings reads. `UserService` getters take 3 arguments, and gin `Context.GetString` takes 1. | The walker's synthetic fixture covers the 3-argument `UserService` case. On the real tree the walker found 0 unresolved arguments and 0 false positives after the fix. |

### Changes

- `pkg/settings/schema.go`:
  - Added `triggers.maxPerOrg` (TypeInt, Default 100, Min 0 = unlimited, Max 100000, Category Triggers). The shape mirrors `workflows.maxPerOrg`.
  - Bumped `SchemaVersion` 17 → 18, with a history comment.
- `pkg/settings/registry.go`:
  - Removed `KeyRateLimitingDefaultWindow`.
  - Added `KeyTriggersMaxPerOrg`, plus the 7 typed keys that were missing (`credentials.autoProvision`, `credentials.bedrockEnabled`, `email.provider/sesRegion/fromAddress/baseUrl`, `mcp.allowOrgAdminServers`).
  - Realigned 12 drifted defaults with the schema: `workspace.defaultSecurityLevel`, `defaultResources.cpu/memory`, `autoSuspend.enabled/idleTimeoutMinutes`, `defaultMaxActiveSessions`, `maxActiveWorkspacesPerUser`, `auth.lockoutAttempts/lockoutDurationMinutes`, `instance.name`, `rateLimiting.enabled/windowMinutes`.
  - Rewrote the false `KnownKeys` doc comment.
- Canary twins: `EXPECTED_SCHEMA_VERSION` / `expectedSchemaVersion` set to 18 in the go, python and typescript `s-user-settings` scenarios.
- `api/internal/handlers/triggers.go`: **no change needed**. Once the key is declared, the read succeeds.

### Tests (all written before the fix and born red on main)

- `api/internal/handlers/triggers_org_quota_test.go` (new): `OrgCreate` behind the `/api/v1/orgs/:id/triggers` route shape, using a **real `settings.InstanceService`** over an in-memory store. The older quota tests used `mockQuotaChecker`, which returns 0 for any key, and that is why F1 went unnoticed. Cases:
  - the default cap allows a create (201);
  - cap = 2: two 201s, then a 409 with `"trigger limit reached (2/2)"`;
  - the cap is counted per org;
  - 0 means unlimited;
  - `triggers.maxPerUser` does not gate the org path;
  - -1 is rejected by the Min bound (a valid write is proved first, so the rejection is not an unknown-key rejection);
  - a settings-store failure is still a 500, and no trigger is created.
- `pkg/settings/schema_test.go`:
  - `TestInstanceSettingReaders_AllKeysInSchema`: an AST walker over every non-test `.go` file outside `pkg/settings`. It resolves each 2-argument getter's key from a string literal, `settings.KeyX.Name()`, in-function assignments, package consts, or function parameters via same-package call sites. Any key argument it cannot resolve fails the test. Non-vacuity checks cover each resolution form and require at least 30 reads.
  - `TestInstanceSettingReaders_WalkerDetectsPhantoms`: a synthetic fixture shows each form is resolved, phantoms are reported, 3-argument user reads are ignored, and 2 unresolvable forms are flagged.
  - `TestInstanceSetting_TriggersMaxPerOrg`: the key's shape and bounds.
  - `TestRegistry_DefaultsMatchSchema`: bidirectional key-set and default parity, plus section parity.
  - `TestRegistry_NoDefaultWindowPhantom`.

---

## Key Decisions

- **Default 100 for `triggers.maxPerOrg`.** This follows the audit's suggestion (`03 §5 #1`) and keeps the same org:user ratio as workflows (200:50 → 100:20 ≈ 5×). Before this, org trigger creation was impossible, so any finite default loosens the effective policy. Admins can set 0 for unlimited.
- **Keep `KnownKeys` and enforce parity, rather than deleting it.** The typed keys are used across API packages (`settings.KeyX.Name()`) and give compile-time key safety. The AC allows either option. Bidirectional parity makes "complete registry" true and testable.
- **The walker is a `go test`, not a repolint check.** It lives next to `InstanceSettingIndex()` in `pkg/settings` (the scope the summary names), so it runs in every `pkg/settings` test run without new repolint wiring. An unresolvable key argument is a failure, not a skip, so a new indirection form has to be taught to the walker rather than slipping past it.

---

## Blockers

None.

---

## Tests Run

Toolchain: image Go `/usr/local/share/mise/installs/go/1.26.6` with `GOTOOLCHAIN=go1.26.12+auto` → go1.26.12 linux/arm64 (the pod is aarch64; the persistent x86-64 mise Go 1.26.12 cannot execute here). `GOWORK=off`.

- Born red (production changes stashed, tests on main code):
  - `go test -count=1 ./pkg/settings/` → FAIL:
    - `TriggersMaxPerOrg` missing;
    - walker: `api/internal/handlers/triggers.go:1500 reads instance setting "triggers.maxPerOrg", which is not in InstanceSettings()`;
    - parity: the phantom key, 12 default mismatches and 7 missing typed keys;
    - `NoDefaultWindowPhantom`.
  - `go test -run TestOrgTrigger ./api/internal/handlers/` → FAIL, `expected: 201 actual: 500` (5 tests).
- Green after the fix:
  - `./pkg/settings/` ok;
  - `./api/internal/handlers/` (whole package) ok, 328 s;
  - `./api/internal/middleware/` ok; `./pkg/workflows/` ok;
  - `./api/internal/app/ -run 'DevPreview|Settings|Bedrock'` ok;
  - `./pkg/repolint/ -run TestCanary_SchemaVersion_TwinParity` ok;
  - `make repolint`: all checks passed;
  - `go vet` on the go canary scenario ok.
- Environment note: on the first full handlers run, 10 `pod_bootstrap` E2E tests failed with `link: mapping output file failed: no space left on device`. The shared `/sandbox-cache/gotmp` tmpfs was 98% full from other lanes. With `GOTMPDIR` set to a private directory they pass. This is unrelated to this change.

---

## Next Steps

- S6 (separate story) extends this walker the other way: every `InstanceSettings()` key must have a non-test reader. It also removes the shadowed `rateLimiting`/lockout env plumbing, including the env-config `rateLimiting.defaultWindow` (A8).

---

## Files Modified

- `pkg/settings/schema.go`
- `pkg/settings/registry.go`
- `pkg/settings/schema_test.go`
- `api/internal/handlers/triggers_org_quota_test.go` (new)
- `sdks/canary/go/scenarios/s-user-settings/main.go`
- `sdks/canary/python/scenarios/s_user_settings.py`
- `sdks/canary/typescript/scenarios/s-user-settings.ts`
- `CHANGELOG.md` ([Unreleased] → Fixed)
- `worklogs/1501_2026-12-27_settings-trigger-org-quota-key.md` (this file; created as an `NNNN_` sentinel, renumbered by the post-rewrite hook on the rebase onto `origin/main` @ `27fb9e4c4`)
