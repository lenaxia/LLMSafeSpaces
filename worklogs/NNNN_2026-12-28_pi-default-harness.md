# Worklog: pi supported by default, only deliverable harnesses offered, plus a pi end-to-end CI lane

Task `tsk-crimson-tanker-endures`. Owner directive 2026-12-28: "I want pi
harnesses supported. They should be supported by default."

## Scope

- #2660 (cluster thread 220) was rescoped. It now owns only the
  controller's `PodBuildFailed` condition, park-not-loop, and the
  `sessions/new` 422 `workspace_pod_build_failed`. Its body hands "not
  offering an unbuildable harness" (catalog, picker, create/bind 422) back
  to this story.
- So this PR carries the deliverability filter again. It no longer depends
  on #2660, and the two can merge in either order. They do not touch the
  same functions: this PR adds no code to `harness_delivery.go` or
  `phase_creating.go`.

## What changed

1. **Default.** `harness.enabled` defaults to `["opencode", "pi"]`
   (registry and schema; schema version 23; canary twins).
   - An explicitly stored value is never rewritten. That includes
     `["opencode"]` written to withdraw pi, which is the prod state today.
   - The one exception is a row that still holds the old default and has
     never been written since its insert (`updated_at = created_at`). It
     is upgraded by `SupersededDefaults` plus
     `UpgradeUntouchedInstanceSetting`, pinned against real Postgres in
     `api/migrations/instance_settings_seed_upgrade_test.go`.
2. **Only deliverable harnesses are offered.**
   - **Channel (no new one).** This uses the existing helm-values →
     API-ConfigMap path that the explicit workspace limits use
     (`webhooks.maxWorkspace*` → `workspace.max*`). The chart renders
     `workspace.harnessDelivery {reported, agentdSidecar, overlayImages}`
     from the same values as the controller's `--agentd-sidecar` and
     `--{opencode,pi}-image` args.
   - **Why not a controller-published ConfigMap.** That was an earlier
     #2660 revision. It added a runnable, RBAC on both roles and a new
     runtime channel. The task says not to add a channel when one exists.
     Both readers take their values from one chart render, so they cannot
     disagree.
   - **One rule.** `pkg/types.HarnessUndeliverableReason` is the only
     deliverability rule. `controller/internal/workspace/harness_delivery_parity_test.go`
     pins it to the controller's pod-build refusal (`validateWorkspaceHarness`):
     same verdict and same words for every harness × topology × image.
     The API and the controller therefore cannot drift on the rule.
   - **Fail closed on load.** An API config file without the block gets
     the controller's flag defaults: images present (mandatory at
     controller startup) and sidecar off. pi is then withheld, never
     offered unbuildable. Only a zero-value `Config` (unit fixtures) is
     "not reported".
   - **API.**
     - `EnabledHarnesses` and `HarnessCatalog.enabled` drop an
       undeliverable harness.
     - Catalog entries carry `buildable`, `unbuildableReason`, and
       `withheld` (listed in `harness.enabled` but not offered).
     - `validateHarnessForBind` covers create with a harness,
       `PUT /harness` and the first-session bind. It returns
       **422 `harness_not_deliverable`** (`apierrors.NewHarnessNotDeliverableError`)
       before the enabled check and before any CRD write.
     - opencode is exempt. Its pin is boot-mandatory.
   - **UI and MCP.**
     - The first-session picker reads the catalog and names each withheld
       harness with its reason.
     - The admin Harnesses control shows "Unavailable: <reason>" and
       cannot turn an undeliverable harness on.
     - The MCP `harness_list` and `harness_enabled_set` tools add a note
       naming a withheld harness.
     - The openapi and `docs/api/{rest,mcp}.md` are updated.
   - **TLA+.** `spec/tla/HarnessOffer.tla` (241 distinct, clean) with
     `NEG_HarnessOfferNoDeliverability.cfg`, the pre-fix API that must keep
     failing `NoOfferedButUnbuildable`. Both were re-run locally on this
     branch.
3. **The pi e2e lane.** `.github/workflows/pi-e2e.yml` with
   `local/pi-restart-e2e.sh`. Rows P0–P6:
   - P0: the default offer, with no settings seeding. It checks
     `buildable == true`, not withheld, and that the API ConfigMap reports
     the sidecar topology with the pi overlay, which proves the channel is
     live and not failing open.
   - P1: create pi on the sidecar topology.
   - P2: a mock-upstream credential and model.
   - P3: turn 1.
   - P4: pod restart (new UID).
   - P5: the session is still listed, with its history.
   - P6: turn 2 on the same session.

   The lane runs on PRs that touch pi or harness delivery, and nightly.
   - Must-fail demo (#2648): breaking the pi overlay path
     (`piBinaryRelPath = "/pi-broken"`) turned the lane red at P1 with
     `PiOverlayMissing` (run 52245496557).

## Tests (local, targeted)

- `go test ./api/internal/services/workspace -run 'Harness|Deliver'`: pass.
  - Must-fail, mutation A (create/bind check removed): the three 422 tests
    fail.
  - Must-fail, mutation B (offer filter removed): the catalog test fails.
- `go test ./controller/internal/workspace -run 'TestHarnessDeliverability|TestValidateWorkspaceHarness'`: pass.
- `go test ./api/internal/config ./api/internal/server -run Harness ./pkg/mcp -run Harness ./local -run PiRestart`: pass.
- `go test ./helm`: the full package passes, including the new
  `TestWorkspace_HarnessDelivery_MirrorsControllerValues`.
- `sdks/validate`: pass.
- vitest on HarnessPickerDialog and HarnessesControl: 25 of 25 pass.
  `tsc --noEmit` and eslint are clean.
- TLC: `MC_HarnessOffer` has no error at 241 distinct states.
  `NEG_HarnessOfferNoDeliverability` violates `NoOfferedButUnbuildable`
  as expected.
- `cmd/workspace-agentd` has 3 to 4 failures (`TestMCPCreateSession_PiHarness_RoundTrip`
  and others). They fail the same way on the base without this change in
  this sandbox, so they are environment failures and not caused by it.
