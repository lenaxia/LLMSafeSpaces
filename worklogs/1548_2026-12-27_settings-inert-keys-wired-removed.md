# Worklog: Settings S6 — inert instance settings wired or removed

**Date:** 2026-12-27
**Session:** Board task tsk-silver-glacier-orders — settings audit story S6 (F12, F13, F14, F15, F16), branch `fix/settings-inert`
**Status:** Complete (PR open, awaiting automated review)

---

## Objective

Every Tier-2 instance setting must do what it says. Per `settings-audit/00-summary.md` §4 S6, with the evidence in 03-instance-admin §1/§4/§5 and 05-env-config §1e/§3/§4:

1. A test that asserts every Tier-2 key has a non-test reader (extends S1's AST walker). Wire `workflows.workspaceActivationTimeoutSec` and `triggers.webhookRateLimitPerSec` in place of the hard-coded values. Delete or bind `credentials.autoProvision` and `workspace.defaultSecurityLevel`, with a migration that removes their stored rows.
2. `email.*` render read-only ("Managed by Helm" / "Not configured") and PUT returns 409. Remove the false restart comment.
3. Restart-only keys carry `RequiresRestart` with a UI badge. `rateLimiting.defaultLimit` says "per second per API replica". The shadowed env/Helm rate-limit and lockout plumbing is deleted or wired.

---

## Work Completed

### Assumptions (Rule 7) and how each was validated

| # | Assumption | Validation |
|---|---|---|
| A1 | The reader walker from S1 sees every `Get{Bool,Int,String,Strings}(ctx, key)` call outside `pkg/settings` | `pkg/settings/schema_test.go:752` (S1). The first run of the new test listed 12 unread keys, including `workspace.defaultStorage{Size,Class}`. Those are read through the typed getters in `instance_service.go`, so the walk was extended to typed getters (`typedGetterKeys`). |
| A2 | `email.*` DB values are never read | `app.go:177-191`: `newEmailMailer` reads `cfg.Email`. A grep for the key literals finds only the `SetHelmOverrides` write. Same result as audit spot-check 10. |
| A3 | `credentials.autoProvision` has no reader | grep: schema and registry only (audit spot-check 11) |
| A4 | `workspace.defaultSecurityLevel` only reaches a metric label | `controller/internal/workspace/phase_active.go:98-298` uses it only as `secLevel` metric labels. The CRD defaults `securityLevel: standard` (`helm/crds/workspace.yaml:48-51`). |
| A5 | Node output being uncapped is a prior design decision | `pkg/types/workflows.go:160-167` and worklog 1380 (ledger 7b): "script outputs are uncapped by design — 3MB verified live". So `workflows.maxNodeOutputBytes` is **deleted**, not wired. Wiring a 1 MiB default would break live workflows. |
| A6 | The DB already allows status and error code `timed_out` | `api/migrations/000016_triggers_workflows.up.sql:224-231` CHECK constraints. The UI renders `timed_out` (`RunDetailPage.tsx:20`, `WorkflowsPage.tsx:262`). The OpenAPI status enum has it (`sdks/openapi.yaml:12726`). |
| A7 | Rate-limit and lockout env/config values never apply while settings are readable | `instance_service.go` `get()` returns the schema default with a nil error, and `rate_limit.go:63-78` / `auth.go:116-133` overwrite from the settings. The audit's §2.4 resolution agrees. |
| A8 | No deploy (Flux) overrides `api.config.rateLimiting` | `grep -rn rateLimiting deploy/` → empty |
| A9 | Migration 000071 is taken | `#2576` merged `000071_image_factory_provider`. This change uses 000072 and was rebased onto `9051c978a`. |
| A10 | Five-field cron has 60s resolution, so the 60s default floor admits every valid schedule | `pkg/workflows/schedule.go:26`. `TestTriggerCreate_CronMinInterval_DefaultAllowsEveryMinute` checks it. |

### Changes

- **`pkg/settings`**
  - `SettingDef.RequiresRestart`, set on `credentials.bedrockEnabled` and `devPreview.{enabled,maxResponseBytes,maxConnsPerWorkspace}`. Each description now says "Takes effect after an API restart".
  - `email.*` are statically `ReadOnly`. `Set` refuses them with `ErrReadOnly` (→ 409) even without `SetHelmOverrides`. `Seed` skips statically read-only keys.
  - Removed `credentials.autoProvision`, `workspace.defaultSecurityLevel` and `workflows.maxNodeOutputBytes` from the schema and the registry.
  - Rewrote the descriptions of `rateLimiting.defaultLimit` and `windowMinutes`, and of the wired workflows/triggers keys.
  - Deleted the false email restart comment. `SchemaVersion` 20 → 21 (23 after rebasing over #2548, which took 21, and #2580 (S2), which took 22), with the canary twins (go/python/ts) updated to match.
- **Engine** (`api/internal/workflows/engine.go`)
  - New `EngineSettings` seam on `Reconciler` and `Scheduler`.
  - `workspaceActivationTimeout` replaces the three `120*time.Second` sites. It falls back to 120s when the seam is nil, the read fails, or the value is ≤0.
  - `maxRunDuration` bounds node dispatch with a `dispatchCtx` deadline. Store writes keep the parent ctx, so the terminal bookkeeping still lands. A run past the deadline ends via `timeoutRun`: status `timed_out`, code `timed_out`, the same fire-mirror and trigger-failure accounting as `failRun`, refactored into `endRunUnsuccessfully`.
  - A nil seam means no deadline, which keeps embedded and test reconcilers unchanged. A read error uses the 3600s schema default.
  - `RunErrorCodeTimedOut` is back in the vocabulary, and the ledger 7b test was amended. `output_oversize` stays removed.
- **Handlers**
  - `TriggersHandler.cronFloorViolation` runs on create, and on update only when `sourceConfig` is supplied. It uses `wf.MinCronGap`, which samples 1000 consecutive fires. A settings fault falls back to the 60s default.
  - `WebhookReceiverHandler.SetRateChecker(rc, settings)` reads `triggers.webhookRateLimitPerSec` per delivery, with burst = 2× rate. Nil or fault → 10/20.
- **app.go**
  - Wires `Settings: instanceSettings` into both engine literals and passes `instanceSettings` to the webhook receiver.
  - The email projection is now unconditional.
  - Deleted the `cfg.RateLimiting` override block.
- **Config/auth**
  - Deleted `Config.RateLimiting`, `Auth.Lockout*` and their env reads.
  - `lockoutConfig` falls back to the typed-key schema defaults.
  - Auth tests now enable lockout through a real `InstanceService`.
- **Workspace service:** the security level is no longer stamped at create or refresh.
- **Helm:** removed the `api.config.rateLimiting` values and the configmap block, plus a render pin. Migration 000072 is mirrored into `helm/migrations/`.
- **Migration 000072:** deletes the stored rows for the 3 removed keys and the 4 `email.*` keys. The down migration is a no-op (it restores nothing; rationale in the file). There is also a populated pin `migration_000072_populated_test.go` (integration tag).
- **Frontend:**
  - `SettingDef.requiresRestart`.
  - `SettingsForm` shows a "Restart required" badge, and shows "Not configured" for an empty read-only string.
  - The `BedrockStatusPanel` warning now says an API restart applies the setting.
- **Docs:** updated `README-LLM.md` (config table), `docs/api/authentication.md`, `docs/operator/configuration.md`, `docs/reference/helm-values.md` and `helm/README.md`, plus the CHANGELOG.

### Review round 0 (CHANGES_REQUESTED on `574268e36`)

- **test-integrity (rule:14)**: the 000072 populated pin had no executor. Fixed by adding a step to `ci.yml` `board-generation-suite` (the PG job that already provisions Postgres). It runs `go test -tags integration -v -run TestMigration000072 ./api/migrations/` with `TEST_DATABASE_URL` pointing at the job's service, and it greps for the PASS line so that a silent skip cannot count as green (the #2411 landed-pin-rides-executed-lane pattern).
- Frontend lane red on `574268e36`: `ChatPage.composer-history.test.tsx` ("Unable to find … placeholder Type a message..."). This is unrelated to this diff, which touches no chat files. It passes locally (3/3). I treated it as a CI-load flake.

---

## Key Decisions

- **`workflows.maxRunDurationSec` wired, not deleted.** Run status `timed_out` already existed end to end (A6), and the setting's contract is a hard deadline. This is a **behavior change**: runs longer than 3600s used to run unbounded and now time out. It is called out in the CHANGELOG and the PR. The deadline bounds dispatch only, not activation, which has its own timeout.
- **`workflows.maxNodeOutputBytes` deleted.** This follows the earlier design ruling (A5). Wiring it would fail live >1 MiB outputs.
- **`triggers.cronMinIntervalSec` checked at write time only.** Existing triggers are not re-validated, so a later floor raise does not break running schedules. It is documented in the description.
- **Webhook burst = 2× rate.** There is no burst setting, and 2× keeps the historical 10/20 shape.
- **Email: Helm-only projection rather than building the mailer from settings.** This is the audit's recommended option (03 §4, 05 D5). The S6 AC carve-out in the reader test (statically ReadOnly keys) is itself pinned: each such key must appear in a non-test `SetHelmOverrides` map literal.
- **Rate-limit and lockout plumbing deleted rather than turned into Helm overrides.** The chart never rendered lockout, and the rate-limit `limits` map had no reader at all.

---

## Blockers

None. Note on tooling: this pod is arm64. I used the image Go from mise (`go1.26.12 linux/arm64`, `/workspace/.local/share/mise/installs/go/1.26.12`) and the arm64 golangci-lint 2.13.1 from mise (`/workspace/.local/share/mise/installs/golangci-lint/2.13.1/…-linux-arm64`). The x86-64 toolchain under `/workspace/.local/toolchains/` cannot execute here. The shared `/sandbox-cache/go-build` tmpfs (4 GiB) was full, so builds used a private `GOCACHE=/tmp/opencode/gocache-inert`.

---

## Tests Run

Before every go/vitest run I read `memory.current`. It stayed at about 10–14.7e9 throughout, but more than 80% of that was page cache (`file`). Anon plus shmem stayed about 1.4–5.6e9. I proceeded with targeted packages, `-p 1`/`-p 2`, never `./...`. This is a judgment call, flagged here.

- Born red:
  - `TestInstanceSettings_EveryKeyHasAReader` failed on unmodified code, listing 12 keys.
  - On a scratch worktree at `origin/main` (`9051c978a`) with only the new tests copied in:
    - `TestAdminSettings_EmailPut409_EvenWhenHelmUnset` and `TestAdminSettingsSchema_ServesReadOnlyAndRequiresRestart` FAIL.
    - `TestWorkflowEngine_SettingsWired`, `TestWebhookReceiver_RateSettingsWired` and `TestEmailSettings_ProjectedUnconditionally` FAIL, with messages.
    - `TestAPIConfig_NoShadowedRateLimitingBlock` FAIL.
  - The engine, trigger and webhook pins failed to compile on base (missing `Settings` / `MinCronGap` / the new `SetRateChecker` arity).
  - Vitest: 3 new tests failed before the implementation.
- Green on the branch:
  - `go test ./pkg/settings/ ./pkg/types/ ./pkg/workflows/ ./api/internal/workflows/ ./api/migrations/` → ok.
  - `./api/internal/handlers/` (full, 151s) → ok.
  - `./api/internal/app/` (full, 51s) → ok.
  - `./api/internal/services/auth/ ./api/internal/config/ ./api/internal/middleware/ ./api/internal/services/workspace/` → ok.
  - `./helm/` (targeted) → ok.
  - `./pkg/repolint/ -run Canary` → ok.
- `golangci-lint run` on all touched Go packages → 0 issues. `helm lint` → 0 failed.
- `npx tsc --noEmit` clean. `vitest run src/components/settings/ src/pages/AdminSettingsPage*` → 255 passed.
- **Not run:** `migration_000072_populated_test.go` (integration tag; needs `TEST_DATABASE_URL`, and this pod has no Postgres server binary). It compiles (`go vet -tags integration ./api/migrations/`). No CI lane runs the populated migration pins either.

---

## Next Steps

- Drive the PR through automated review to APPROVED. Then stop; the orchestrator merges.
- Follow-ups outside S6:
  - A settings-change hook so `credentials.bedrockEnabled` and `devPreview.*` apply live (03 §3.2).
  - Derive `credentials.bedrockEnabled` from `bedrock.invokeRoleArn` (05 D3).

---

## Files Modified

- `pkg/settings/schema.go`, `registry.go`, `instance_service.go`, `seed.go`; tests: `schema_readers_test.go` (new), `schema_test.go`, `seed_test.go`, `comprehensive_test.go`, `helm_precedence_test.go`, `normalize_test.go`
- `pkg/types/workflows.go`, `workflows_ledger_deadcodes_test.go`
- `pkg/workflows/schedule.go`
- `api/internal/workflows/engine.go`, `engine_settings_test.go` (new)
- `api/internal/handlers/triggers.go`, `webhook_receiver.go`; tests: `triggers_settings_wiring_test.go` (new), `settings_email_readonly_test.go` (new), `webhook_receiver_test.go`, `workflows_test.go`, `settings_integration_test.go`
- `api/internal/app/app.go`, `settings_inert_wiring_test.go` (new)
- `api/internal/config/config.go`
- `api/internal/services/auth/auth.go`, `auth_test.go`, `auth_settings_test.go`
- `api/internal/services/workspace/workspace_service.go`, `workspace_defaults_test.go`, `workspace_refresh_test.go`
- `api/migrations/000072_settings_inert_keys_cleanup.{up,down}.sql`, `migration_000072_populated_test.go`; `helm/migrations/000072_*` (mirror)
- `helm/values.yaml`, `helm/templates/configmap-api.yaml`, `helm/chart_test.go`, `helm/README.md`
- `frontend/src/api/settings.ts`, `frontend/src/components/settings/SettingsForm.tsx`, `SettingsForm.test.tsx`, `BedrockStatusPanel.tsx`, `BedrockStatusPanel.test.tsx`
- `sdks/canary/{go/scenarios/s-user-settings/main.go,python/scenarios/s_user_settings.py,typescript/scenarios/s-user-settings.ts}`
- `README-LLM.md`, `CHANGELOG.md`, `docs/api/authentication.md`, `docs/operator/configuration.md`, `docs/reference/helm-values.md`
- `worklogs/1548_2026-12-27_settings-inert-keys-wired-removed.md`
