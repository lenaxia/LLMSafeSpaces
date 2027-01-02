# Worklog: Board user claim cap counts live claims only; waiting_on names the real gate

**Date:** 2026-12-28
**Session:** Diagnose why workspace aacdc929's board stopped dispatching (every ready story read `concurrency_limit` while its project showed 0 of 1 slots in use) and fix the accounting and the misleading reason.
**Status:** Complete

---

## Objective

Workspace aacdc929 (owner e8116c27) dispatched nothing on v0.44.79. Every unstarted story, including stories in draft and paused epics, read `waiting_on=concurrency_limit`. Find the gate, fix the capacity accounting, and make the read name the gate that actually holds each row.

## Findings (validated)

1. **The per-user cap census counted every `stage='in_progress'` row.** `inFlightCountsForProject` (service.go) and `concurrencyFor` (pause.go) each had a copy of the census, and neither applied `slotOccupancyWhere` (slots.go), the predicate the project slot gate and board_health's `in_use` use. A `pending_input` park keeps its real stage (000050), and the lease-lapse reclaim skips parked rows by design, so a frozen park holds a cap seat forever.
   - Evidence, prod DB at 2026-12-28 04:45 UTC: the owner's census was 10 against `USERCLAIMCAP=8`. 6 of those rows had live leases. The other 4 were three `stuck_turn` parks on workspace 091fa3f6 (leases lapsed at 20:17, 21:28, and 03:52 UTC) and one `provider_unhealthy` park (task 922cefa3) on an archived project whose workspace da0af9fd was soft-deleted on 2026-12-23.
   - aacdc929's only project (acedd5bd) was active and unpaused, had no slot cooldown, had 0 of 1 slots occupied, and had 3 ready stories in an active epic. The user cap was the only gate.
2. **The read decorated rows the claim predicates exclude.** `decorateTask` consulted the caps for any unblocked, unpaused backlog row, whatever its epic or project state. A row in a draft or paused epic, or in a paused project, therefore read `concurrency_limit`.
   - Its cooldown test was also inverted: `CooldownUntil == nil || CooldownUntil.After(now)` treated a row still inside its retry cooldown as ready.

## Changes

- `claimCapCensusSQL` + `claimCapCensus` (service.go): one census for both the choke point and the read edge, built from `slotOccupancyWhere` for both the owner and the instance counts.
- `taskWaitingGate` (pause.go): mirrors the structural arms of `eligibleProjectsSQL` and `candidateSQL`. A ready-looking row reads `project_inactive`, `project_paused`, `epic_draft`, `epic_paused`, `epic_inactive`, `cooldown`, or `slot_cooldown`. The caps, fleet, and pressure arms are consulted only for a row that is claimable now.
- `Task.WaitingDetail` (`waiting_detail`): the numbers behind the code, e.g. "per-user claim cap: 8 live claims of cap 8 (counted across all the owner's workspaces)". task_start's `concurrency_limit` refusal carries the same detail.
- `modelBatch.epicStatus`: one epic status read per distinct epic per call.
- Frontend: StoryCard badges for the new codes; the concurrency badge's title carries `waiting_detail`.

## Decision: review-bounce and pending-exit re-claims keep bypassing the cap

The cap gates admission of new work (the drive's mint and task_start). A bounce re-claim continues a story that was already admitted, and refusing it would strand a reviewed story with its implementer idle. These re-claims are counted once minted, so the drive admits nothing new until the census drops below the cap. The census can exceed the cap (10 of 8 was observed). Admission can also overshoot transiently: the cap is consult-then-mint and serialized only per workspace, so admissions for one owner in two workspaces, or task_start racing the drive, can both pass it. This race predates this change. Both points are documented at `claimCapCensusSQL`.

## Assumptions and validation

- `slotOccupancyWhere`'s columns are unambiguous in a `tasks ⋈ projects` join. Validated: projects has no `stage`, `claim_token`, `lease_expires_at`, or `pending_input` column (the existing comment at slots.go plus `\d projects` on prod).
- A lapsed but unreclaimed lease should not hold a seat. Validated: the slot gate already treats it as free, and the reconciler reclaims non-parked lapses every sweep (reconciler.go lease-due scan).
- Engine and reconciler files must not read `user_id`. Validated: the census stays in service.go (TestKill_SourceLevelOwnershipPins).

## Tests

- `TestClaimCap_ParkedAndLapsedRowsDoNotHoldSeats` (integration): with cap 2, workspace A holds one park and one lapsed lease, and a ready story in workspace B is claimed. Pre-fix: ErrNoCandidate.
- `TestWaitingOn_NamesDraftAndPausedEpicsNotTheCap` (integration): with the cap saturated, draft and paused epic rows read `epic_draft`/`epic_paused` on both the single read and the list read.
- `TestTaskWaitingGate_NamesTheStructuralGate`, `TestConcurrencyWaiting_NamesTheCapAndItsNumbers`, `TestClaimCapCensus_UsesTheSlotOccupancyPredicate` (unit).
- Backpressure.test.tsx: the gate badge and the concurrency badge's title.

## Existing pin that leaned on the bug

`TestKill_WorkspaceCapCrossProjectRace` failed on the first CI run: 3 grants instead of 1, and a fleet of 10 instead of 8. The suite's lease is 200ms, and the pin's racers wait up to 5s at the pre-mint barrier, so the pre-filled claims lapse mid-race and the lease-aware fleet gate frees their seats. The pin had passed only because the per-user cap counted those lapsed rows and stopped the overshoot at 8. The pin now runs with a 1h lease, so the fleet gate answers over claims that are actually live. The two new integration tests use a 1h lease for the same reason.

## Operational follow-up

- Bridge applied in llmsafespaces-ops-prod: `board.userClaimCap` 8 → 11 (TEMPORARY). **Revert to 8 once this fix is deployed.**
- The 3 stuck_turn parks on 091fa3f6 were left in place: they are that workspace's own human-exit decisions.
- Task 922cefa3 (deleted workspace da0af9fd) was released to backlog with one transaction mirroring the manager pending-exit backlog branch (board_transitions id 505).

## Set aside for the owner

- The board can't record a story completed outside it (story 19 in aacdc929 merged as PR #2 but still reads backlog). Open question: is a "mark done with external evidence" manager route a real need? Today the only path is claim → in_review → done, which requires a board worker. Not built.
- Cross-workspace fairness under one shared per-user cap: a busy workspace can refill every freed seat before a quieter workspace's sweep runs. Not changed.
