# Worklog: pi supported by default — offer only what the controller can build

Task `tsk-crimson-tanker-endures`. Owner directive 2026-12-28: "I want pi
harnesses supported. They should be supported by default."

## The failure being retired

Before this change, pi was opt-in. `harness.enabled` defaulted to
`["opencode"]`. When pi was enabled on a single-container controller, the
API offered it and accepted the bind. The controller then refused the pod
build: `validateWorkspaceHarness` requires the agentd sidecar topology,
because `supervise-pi` is a PID-1 supervisor. The workspace stayed bound for
life to a harness nobody could build ("offered but unbuildable").

## What changed

1. **Default.** `harness.enabled` now defaults to `["opencode", "pi"]`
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
2. **Offer only deliverable harnesses.**
   - Channel: the API ConfigMap's new `harnessDelivery` block. The chart
     renders it from the same values the controller's flags come from
     (`controller.{opencode,pi}Delivery.image`,
     `controller.agentdSidecar.enabled`). This follows the
     `workspace.maxCPUMillicores` precedent: one chart value with two
     consumers. No new channel.
   - `HarnessDeliveryConfig.Undeliverable()` mirrors the controller's
     pod-build rule.
   - `EnabledHarnesses` (`harnessOptions`) and the catalog's `enabled` list
     are now enabled ∩ deliverable. Catalog entries carry `deliverable` and
     `unavailableReason`. Workspace reads carry `harnessUnavailable`.
   - Every bind entrance (create, PUT /harness, first session) refuses an
     undeliverable harness with the typed 422 `harness_not_deliverable`
     naming the reason, before any write.
   - Frontend: the admin Harnesses control marks the harness "Unavailable"
     with the reason. The first-session picker renders the reason, and it
     opens even when only one harness is offered, so the withheld harness
     is not silently skipped. The MCP `harness_list` and
     `harness_enabled_set` tools (platform and agentd twins) name it in
     their `note`.
3. **The pi e2e lane.** `.github/workflows/pi-e2e.yml` with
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
   touch pi or harness delivery, and nightly. It has a red tracker.
4. **TLA+.** `spec/tla/HarnessOffer.tla` covers the offer and bind across
   the API and the controller. `NEG_HarnessOfferNoDeliverability.cfg` (the
   pre-fix API) must keep failing `NoOfferedButUnbuildable`.

## Decisions

- **Undeliverability before enablement:** when a harness is both disabled
  and undeliverable, the refusal names the infrastructure cause.
- **Unconfigured API means pi is withheld.** With no `harnessDelivery`
  block, the API uses the controller's defaults: images present (they are
  mandatory at startup), sidecar off. A misconfigured API therefore
  withholds pi rather than offering it unbuildable.
- **The picker opens when a harness is withheld.** It opens even when only
  one harness is offered, so the reason is visible to the user. This costs
  one extra click per workspace, once (bind-once), and only until the
  sidecar topology is the only topology (`tsk-claret-octave-upholds`).
- **Not changed** (per the charter): the sidecar flag and the
  single-container path; the ops-prod values.
