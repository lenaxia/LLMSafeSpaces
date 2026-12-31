# Worklog: board claim-release fragments + AdoptProject's full release

**Date:** 2026-12-31
**Session:** Board task `tsk-solvent-hammer-upholds` (weekly code dive 2026-12-31).
**Status:** Complete (PR open; CI pending)

---

## Objective

`claim_token=NULL` was spelled inline in 25 UPDATEs across `pkg/board`, each clearing a slightly different column set, and nothing said which differences were intended. The worst case was AdoptProject's C2 force-clear (`service.go`), which only cleared `stage, claim_token, assignee_session`. Its live-claim guard also checked only `stage='in_progress'`, so a live in_review reviewer claim was not refused.

## Work Completed

- **`pkg/board/claim_release.go`**: three fragments, with the variant choice written down:
  - `claimEndSQL`: token, lease, `claim_persona`, `claim_incremented_attempts`, nudge ladder (`nudge_id`, `nudged_at`, `last_heartbeat_at`, `busy_renews`, `no_advance_renews`), typed wait (`wait_on`, `wait_reason`). Identity kept. Used for forward exits to in_review and done, and for the unclaimed in_review convergence.
  - `claimReleaseKeepImplementerSQL`: adds `assignee_session=NULL`. Used for reviewer lapses, phantom/quota/resume reaps and the requeue (which then sets `implementer_session=$4` itself).
  - `claimReleaseSQL`: also clears `implementer_session`. Used for backlog requeues, failure terminals, rearm, salvage and adoption.
- **Every site converted**: depose, generation_health, phantom_reap, quota_evict, rearm, reconciler (×6), requeue (×2), resume_reconcile, review, salvage, service (adopt), stage (×7, including `updateStageTx`, which now takes the release fragment as an explicit parameter instead of appending its own nudge/wait clear), wrapup.
- **AdoptProject**: the guard covers `stage IN ('in_progress','in_review')`. Expired in_progress claims become backlog with `claimReleaseSQL` and `stage_entered_at=now()`. Expired in_review claims clear in place with `claimReleaseKeepImplementerSQL`, and the reconciler's unclaimed in_review pass re-mints the reviewer. `cleared_claims` counts both. pending_input rows are excluded, because their token is kept by design (000050) and the manager exits own them. The old write would have moved them to backlog with `pending_input` still true.
- **Static pin** `TestScan_ClaimClearsUseReleaseFragments`: fails on a raw `claim_token=NULL` or `lease_expires_at=NULL` in any non-test `pkg/board/*.go` file except `claim_release.go`. `TestClaimReleaseFragments_Columns` pins each fragment's column set.

## Assumptions validated

- Adding the nudge-ladder and wait columns to sites that lacked them (throttle requeue at stage.go, RC done at reconciler.go, salvage, rearm) changes nothing a later claim can see. Every mint resets them: `engine.go` claim mint (`nudge_id=NULL … busy_renews=0, no_advance_renews=0`, wait cleared), `personaClaimSQL`, `bounceTx`, `exitPendingReclaim`.
- `attempts = attempts - CASE WHEN claim_incremented_attempts …` alongside `claim_incremented_attempts=false` in one SET reads the old value (Postgres UPDATE semantics), so the throttle and breaker rollbacks are unchanged. Covered by the existing PG suite.
- No column is assigned twice in any statement. Postgres refuses duplicates, and the full PG suite would fail on one.

## Tests Run

- `go test ./pkg/board/...`: pass.
- PG 15 (local, migrated to 000074), `go test -tags integration ./pkg/board/...`: see the PR body.
  - New `TestAdopt_ExpiredClaimReleasesEveryClaimColumn`, `TestAdopt_LiveReviewerClaimRefused` and `TestAdopt_ExpiredReviewerClaimClearedInPlace` fail against the old `service.go` and pass with the fix.
- Mutation: a raw `claim_token=NULL` put back into service.go fails the scan, with file and line named.
- No `spec/tla` change, so the SprintBoard TLA lane is unaffected (it triggers on `spec/tla/**` and runs nightly).
- Review round 1: added `TestAdopt_PendingInputRowCarriesThrough`, which pins the pending_input carve-out. An expired flagged row keeps its stage, token, flag and user-wait, and `cleared_claims==0`. Mutation: dropping `AND NOT pending_input` from the in_progress clear makes it fail.

## Key Decisions

- **Three fragments, not two.** The task proposed `claimReleaseSQL` plus a keep-implementer variant. Forward exits (→in_review, →done) also need a variant that keeps *both* identities (in_review captures `implementer_session=assignee_session`, done keeps both as the archive record), so `claimEndSQL` is the shared base and the other two build on it.
- **`updateStageTx` takes the release fragment as a parameter.** Every caller now has to choose a variant explicitly instead of getting a hidden append.
- **Adoption's in_review clear keeps the row in in_review.** Moving a dead reviewer claim to backlog would drop review progress. The reconciler's unclaimed in_review pass already re-mints the reviewer.
- **pending_input rows are excluded from adoption's clear.** A human wait keeps its token by design (000050), and the manager moves are its only exits.
- **The scan allowlist is `claim_release.go` alone.** Test files are excluded because fixtures legitimately seed raw column states.

## Blockers

None.

## Next Steps

- Orchestrator merges PR #2753 once it is approved and CI is green.

## Files Modified

- `pkg/board/claim_release.go` (new), `pkg/board/claim_release_scan_test.go` (new)
- `pkg/board/{depose,generation_health,phantom_reap,quota_evict,rearm,reconciler,requeue,resume_reconcile,review,salvage,service,stage,wrapup}.go`
- `pkg/board/adopt_integration_test.go`
- `CHANGELOG.md`
