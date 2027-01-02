# Worklog: a refused verdict never costs a strike — the fail-verdict bounce is slot-gate exempt

**Date:** 2026-12-29
**Session:** Board task `tsk-salted-hurdle-covers` (found on 091fa3f6, v0.44.82; second instance `tsk-wooden-nutmeg-stencils`).
**Status:** Complete (PR open; CI pending)

---

## Objective

`tsk-dual-snorkel-covers` took 4 reaps in 23 minutes (failure_count 1→4): each reviewer recorded `verdict=fail`, the API answered 200, the task did not bounce, the reviewer idled, and the stale-lease reaper (`rcResumeReconcile`) took the claim with a strike. Root cause: `RecordVerdict` runs `moveStageTx(in_review → in_progress)`, and the bounce re-claim passed the slot gate (`storyClaimGateTx`). On a project at `worker_slots` the refusal (`GuardBackpressure`) was recorded as an outcome (`applied=false`), and nothing held the reviewer's claim while it waited for a slot. The approve path had the same problem: `tsk-wooden-nutmeg-stencils` escalated at failure_count 5 because one criterion was never checked off and the Done guard refused every approve.

## Work Completed

- **The ruling (`pkg/board/stage.go` bounce arm, `slots.go`, design 0076 §4.2):** the fail-verdict bounce skips `storyClaimGateTx`. It continues an already-admitted story, and the reviewer claim converts into the implementer's claim (fleet-neutral). `moveStageTx` gains `verdictBounce`, which only `RecordVerdict` sets. The paused refusal is kept.
- **The manager-surface bounce stays gated.** It is a synchronous 409 to a live caller that retries on its own, and no reviewer claim waits on it to be reaped. Keeping the exemption on the verdict channel alone also keeps every overshoot claim attributable to an applied fail verdict, which is what the health panel's marker keys on.
- **Slot panel:** `HealthProjectSlots.verdict_bounces` counts the exempt claims. The marker is the applied `review_verdict` event at the claim's `stage_entered_at`; both are written in one transaction, so they share the transaction clock. `slotGateCondition` checks `in_use − verdict_bounces ≤ worker_slots`.
- **Refusal audit (`verdict_refusal.go` header):** after the fix, a valid verdict can still be refused as `fail→task_paused`, `fail/approve→stage_transition` (a raced writer), `approve→task_paused`, or `approve→done_guard`. `claim_token` refuses before any record is written (a 409). Every recorded refusal leaves an idle reviewer behind, which is the reaped-for-a-strike shape.
- **The fix picked:** end the answered reviewer claim **without a failure increment**. Re-firing the bounce was rejected because it cannot help a Done-guard approve, and a paused row would refuse the re-fire too. A refused verdict's event stores `claimRef = sha256(live claim token)` (computed in SQL; the token never reaches the event plane). Under the row lock, `verdictAnsweredTx` checks for it in all three reaper arms that can strike an in_review claim: the resume reconcile, the phantom reap and the persona lapse. An answered claim keeps its failure overlay, gets reason `verdict_answered`, and keeps the arm's cooldown, which damps a re-arm loop. The claim stays live until the reaper would fire, so a reviewer acting on the refusal still holds its token. No migration was needed: `000074` is contended by two open PRs.
- **The reviewer sees the refusal:** `Verdict.refusalReason` and `Verdict.nextStep` are persisted and returned on replay. Both handlers add a top-level `notice` (`VerdictNotice`). For done_guard, the next step names the unmet criteria and the `setCriteriaMet` call with the claim token, or says to post fail. Updated texts: the agentd and pkg/mcp tool descriptions, both reviewer role prompts, the spawner's in_review persona trailer (which reaches installs whose seeded role is never re-seeded), and the happy-path pattern doc.
- **Loop signal:** `board_health.verdict_loops` lists in_review rows with ≥2 refused verdicts since review entry. An applied verdict always leaves in_review, so these refusals are consecutive. `board_verdict_transition_refusals_total{verdict,code}` and `board_verdict_answered_releases_total` count refusals and answered releases.
- **TLA+ (`FailureAccounting.tla`, the failure-counter owner):** a review-stage extension (`ToReview`, `RefuseVerdict`, `Bounce`, `PersonaLapse`, `ResumeReap`, `ReviewerRearm`; `PhantomReap` takes in_review claims) composes the answered gate; `AccountingSanity` restated over every claim episode (`failures <= attempts + verdictMints`); `AnsweredNeverStrikes`, born-red `NEG_AnsweredStrike` (Claim → ToReview → RefuseVerdict → ResumeReap). 4,156 distinct.
- **TLA+ (`SprintBoard.tla`):** added `failures`, `answered`, the claim's `bounce` field, `BounceSlotExempt` and `RefusedVerdictNoStrike`. `Fail` is split into `FailTerminus`, `FailBounce` (the verdict mints the implementer claim) and `FailRefused`. Added `ApproveRefused` and `ReviewerReap`. New properties: `ValidFailNeverCostsAStrike`, `RefusedVerdictNeverCostsAStrike`, `FailVerdictNeverRefused` and `BounceOvershootBounded`. `SlotSanity` is restated over the gated claims. Born-red: `NEG_VerdictBounceGated` (trace: … → FailRefused(2) → ReviewerReap(2), failures 0→1, still in_review) and `NEG_RefusedVerdictStrike` (ApproveRefused → ReviewerReap).

## Key Decisions

- The exemption is scoped to `RecordVerdict` and does not cover every in_review → in_progress move. See the manager-surface reasoning above.
- An answered claim is ended without a strike rather than held. The reviewer is done, and holding the claim would park a dead claim on the fleet.
- The model's `FailBounce` consumes an attempt, which keeps the cap arm reachable as it was in the old `Reclaim` routing. Production keeps attempts unchanged. This is documented in the README.

## Tests Run

- PG (local PG 15, migrated to 000073), `TestBoardSuite` + `TestBoardSuiteConstrainedPool`:
  - `TestVerdictBounce_FailAtSlotCapBouncesWithoutStrike`: at the cap the bounce applies (in_progress, fresh implementer token, failure_count 0, attempts unchanged); in_use 2/1, verdict_bounces 1, SlotGate OK; normal dispatch stays gated (no candidate, still none after the holder completes); the project drains, and the next claim mints through the gate.
  - `TestVerdictBounce_PausedStillRefusesAndCostsNoStrike`: refused:task_paused with the notice; the resume reconcile reaps the answered reviewer with no strike (`verdict_answered`); the unanswered control in the same sweep takes failure_count 1.
  - `TestVerdictApprove_UnmetCriterionCostsNoStrike`: refused:done_guard names criterion 1 and `setCriteriaMet`; the persona lapse costs no strike; the re-armed reviewer's second refusal fires `verdict_loops` (count 2); `setCriteriaMet` followed by approve reaches done.
  - `TestVerdictRefusal_PhantomReapCostsNoStrike`.
  - Born-red: with the exemption and the answered check reverted, all four fail on their pinned assertion (`got refused:backpressure`, the strike assertions).
- The full `go test -tags integration ./pkg/board/...` passes (300 s).
- Unit tests pass for `pkg/board`, `pkg/mcp`, `api/internal/handlers`, `api/internal/app`, `spec/tla` and `cmd/workspace-agentd`. The agentd pi tests hang in this sandbox and were skipped locally; CI runs them.
- `spec/tla/run-tlc-lane.sh` passes: MC_SprintBoard has 474,765 distinct states (pruned 329,100), and all 14 NEGs fail as pinned.
- `golangci-lint` reports 0 issues.
