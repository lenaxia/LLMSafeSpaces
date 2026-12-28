# Worklog: pi supported by default, plus a pi end-to-end CI lane

Task `tsk-crimson-tanker-endures`. Owner directive 2026-12-28: "I want pi
harnesses supported. They should be supported by default."

## Scope (orchestrator ruling 2026-12-28, #2647 vs #2660)

#2660 (cluster thread 220) owns "never offer, enable, create with or bind
a harness the controller cannot build". It uses the controller-published
`llmsafespaces-controller-harnesses` ConfigMap and one 422 code,
`workspace_harness_unbuildable`. The controller is the authority on what
it can build; a helm-rendered copy in the API ConfigMap would be a second
mirror that can drift.

This PR's first revision carried its own deliverability channel (an API
ConfigMap `harnessDelivery` block, `harness_not_deliverable`, a
`HarnessOffer` TLA+ model, and picker/admin UI). That revision was
dropped. It is preserved on branch `pi-default-harness-full`. This PR
keeps only the following.

**Merge order:** this branch is stacked on #2660 (`fix/unbuildable-harness`
is merged into it), so it can never land without #2660's filter. If #2660
merges first the stack collapses to this PR's own commits; if this PR is
merged first it carries #2660 with it. Either way the new default never
ships without the filter.

## What changed

1. **Default.** `harness.enabled` defaults to `["opencode", "pi"]`
   (registry and schema; schema version 24 (rebased over S6's 23); canary twins).
   - Existing instances: `settings.Seed` materializes defaults as stored
     rows, so on an existing database the old default cannot be told apart
     from an operator's value by content alone.
   - `SupersededDefaults` plus `UpgradeUntouchedInstanceSetting` upgrade
     only a row that still holds the old default **and** has never been
     written since its insert (`updated_at = created_at`). Every admin PUT
     is an UPDATE, and `trg_instance_settings_updated_at` stamps it.
   - An explicitly stored value is never rewritten. That includes
     `["opencode"]` written to withdraw pi, which is the prod state today.
   - Pinned against real Postgres in
     `api/migrations/instance_settings_seed_upgrade_test.go`. It runs in
     ci.yml's PG job.
2. **The pi e2e lane.** `.github/workflows/pi-e2e.yml` with
   `local/pi-restart-e2e.sh`. Rows P0–P6:
   - the default offer, with no settings seeding;
   - create pi on the sidecar topology;
   - a mock-upstream credential and model;
   - turn 1;
   - pod restart (new UID);
   - the session is still listed, with its history;
   - turn 2 on the same session.

   Setup is the e2e-nightly setup prefix, copied verbatim and drift-pinned
   by `tests/ghaworkflows/pi_e2e_lane_test.go`. The lane runs on PRs that
   touch pi or harness delivery, and nightly. It has a red tracker. P0
   requires the catalog's `buildable == true` for pi and the
   controller-published `llmsafespaces-controller-harnesses` verdict
   `pi.buildable == true` (the API fails open without that ConfigMap, so
   the catalog alone could hide a dead channel).
   - Must-fail demo (#2648): breaking the pi overlay path
     (`piBinaryRelPath = "/pi-broken"`) turned the lane red at P1 with
     `PiOverlayMissing`.

## Attempt 7 (2026-12-28 12:00Z): stacked on #2660

- The previous head (4420bf726) re-added a second deliverability channel
  (API-ConfigMap `harnessDelivery`, `harness_not_deliverable`). #2660's
  bd3c2abcd restored its full filter scope with the single code
  `workspace_harness_unbuildable`, so that commit is dropped (kept on
  branch `backup/pi-default-harness-4420bf7` locally) and this PR is
  rebuilt as main + #2660 + this story's commits.
- Schema version 24 (main's S6 took 23); canary twins follow.
- P0 tightened to `buildable == true` plus the controller verdict
  ConfigMap.

## Attempt 6 (2026-12-28 09:30Z): picker reason
- Per the orchestrator's #2647/#2660 ruling, this PR owns "the frontend reason if missing". #2660 renders the reason only in the admin HarnessesControl.
- `HarnessPickerDialog` now reads the catalog (best-effort react-query, only while open) and lists every enabled harness with `buildable === false` that isn't in the offer, with the controller's reason (`harness-picker-unavailable-<id>`).
- `frontend/src/api/harnesses.ts` gains `buildable?`/`unbuildableReason?` with the same text as #2660's hunk, so the two merge cleanly in either order. An older API that omits the field counts as buildable.
- Tests: `HarnessPickerDialog.test.tsx` adds 4 cases. Must-fail check: with `unavailableHarnesses` forced to `[]`, 2 of them fail; restored, all 14 pass.

## Attempt 7 (2026-12-28 11:10Z): rebased onto #2660; picker note fixed
- Rebased onto `fix/unbuildable-harness` (#2660), so the buildability filter, the published verdict ConfigMap and the 422 `workspace_harness_unbuildable` at create/bind/enable are underneath this PR. Merge order is unchanged: #2660 first.
- **Defect found in attempt 6's picker hunk:** #2660's catalog reports an unbuildable harness `enabled: false` (`Enabled` is the offer set after the filter). So the picker's `enabled && buildable === false` filter could never match, and the note never rendered against the real API. The tests passed only because their fixture used `enabled: true, buildable: false`, a shape the API never sends.
- Fix: the catalog entry gains `withheld` (`harness.enabled` lists it, but it was dropped because it is unbuildable). The picker filters on `withheld && buildable === false`. An unbuildable harness that is not listed gets no note, so a prod-style stored `["opencode"]` shows nothing. Tests: `TestHarnessCatalog_MarksAndHidesUnbuildable` (withheld true), `TestHarnessCatalog_UnlistedUnbuildableNotWithheld`, and the picker fixture now uses the real API shape. Must-fail: putting back the `h.enabled &&` filter fails 2 of the 14 picker tests.
- P0 is tightened to `buildable == true`. It also checks that the controller published `pi.buildable == true` in `llmsafespaces-controller-harnesses`, because the API fails open when the verdicts are missing.
- Docs: `docs/api/rest.md` records the channel choice (the ConfigMap that #2660 publishes) and the 422.

## Attempt 8 (2026-12-28 12:20Z): review of cc0819d6a addressed; withheld re-applied
- The v2 rebuild onto #2660's bd3c2abcd (head 000cc6c7a) had lost attempt 7's `withheld` fix (6be3079f4, on the staging branch only), so the picker note was dead against the real API shape again. Cherry-picked it back. `TestHarnessCatalog_*Withheld*` and the 14 picker tests pass.
- **Boot ordering (review, rule 2):** `app.go` ran `instanceSettings.Start()` (which loads the 60s cache) *before* `settings.Seed`. On the upgrade boot that served the stale `["opencode"]`, and binds are permanent. Added `settings.SeedThenLoad`, which runs Seed and then Start; Start always reads the store, so it also replaces any lazy pre-seed read. Pin: `TestSeedThenLoad_CacheSeesUpgradedDefault`. Must-fail: swapping the order inside SeedThenLoad fails it with `[opencode]`.
- **ExecuteSmoke (review, rule 14):** `TestPiRestartE2EScript_ExecuteSmoke` runs the real `pi-restart-e2e.sh` under the shared shims. It has three cases:
  - green traversal P0–P6 to the final verdict line;
  - a controller publishing pi unbuildable dies at P0;
  - a pod that keeps its UID dies at P4.

  New shim arms are gated on `SMOKE_PI_RESTART_STATE`, so they are inert for every other script. The markers are overridable via env for the shims. There is also a row in `TestHarnessExecuteSmoke_RepoWide` (unarmed, it is pinned to the P0 depth). Must-fail: renaming `send_turn` at P6 fails the green case with `command not found`.
- Removed two TLC trace artifacts that were committed by accident (`spec/tla/HarnessOffer_TTrace_*`).

## Attempt 9 (2026-12-28, tsk-early-piano-triumphs): rebased onto main after #2660 merged
- Rebased the six #2647 commits onto origin/main (`9208d5710` #2660 and later) with `git rebase --onto origin/main d41789b64`. #2660's own commits (e2fc2015d, bd3c2abcd and the merge) drop out, so the diff no longer carries the ConfigMap, the controller publisher, PodBuildFailed, the 422 or the RBAC. What is left: the `[opencode, pi]` default plus the untouched-seed-row upgrade, the pi e2e lane, the picker's `withheld` note, and the HarnessOffer TLA model. The bot-numbered worklogs are no longer renamed (review r2's style finding).
- **Review r2 (rule 14):** the ExecuteSmoke inherited an ambient `MODEL`. `piRestartSmokeEnv` now pins every `${VAR:-default}` knob the script reads (MODEL, SLUG, WS_NAME, MOCK_NAME, PORTFWD_PORT, RUNTIME_REF/RUNTIME_IMAGE_REF, the timeouts). It is green with `MODEL=openai-compatible/default SLUG=bogus` exported.
- **Boot-order wiring pin:** `TestBoot_SettingsSeedThenLoadWiring` (api/internal/app) is a source scan checking that app.go boots through `settings.SeedThenLoad` and never calls `instanceSettings.Start()` or `settings.Seed` directly. Must-fail: against main's app.go (Start, then Seed) it fails.
