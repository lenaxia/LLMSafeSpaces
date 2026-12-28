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

**Merge order:** #2660 first, then this PR rebased onto it. Without
#2660's filter, the new default would offer pi unbuildable on a
single-container controller.

## What changed

1. **Default.** `harness.enabled` defaults to `["opencode", "pi"]`
   (registry and schema; schema version 23; canary twins).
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
   accepts #2660's `buildable` field when it is present (`buildable !=
   false`).
   - Must-fail demo (#2648): breaking the pi overlay path
     (`piBinaryRelPath = "/pi-broken"`) turned the lane red at P1 with
     `PiOverlayMissing`.

## Follow-up after #2660 merges

- Rebase this PR onto #2660.
- Tighten P0 to `buildable == true`.
- #2660 renders the unbuildable reason only in the admin Harnesses
  control. If the first-session picker should show it too, add that from
  the catalog's `unbuildableReason`.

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
