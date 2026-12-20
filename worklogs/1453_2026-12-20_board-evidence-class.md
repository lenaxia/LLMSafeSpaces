# Worklog: the false-death/false-zero evidence class + the per-episode failure dedup — the 2026-12-20 pickup-starvation storm (PR #2425)

The 2026-12-20 01:34–02:05Z storm: the board minted 64 spawn_failed
events in 30 hours and parked every #2420 story (failure_count=6
against attempts=3) while the workers' turns ran and streamed — the
live proof: ses_d6f790ad's session_index row held **112 messages**
against its `zero_turn_evidence` verdict (first-hand: the pod's
opencode.db shows the charter's user record + 5 streamed assistant
turns; the platform's verdict said zero). PR #2425
(`fix/board-evidence-class`) carries the root-cause fixes. This
worklog records the fixes, the born-red evidence, the AI review
rounds, and the first-hand re-verifications.

## The four root-cause fixes

- **False verdict #1 (zero from unreachability).** `boardTurnEvidence`
  (`api/internal/app/board_turn_evidence.go`) mapped an ABSENT
  session_index row to `(0, nil)` — "never indexed = never turned".
  The index is event-fed and demonstrably incomplete at consult time;
  a lagging row read as a stillborn declaration. Fixed: absent →
  `ErrTurnEvidenceUnknown` — only a PRESENT row can answer
  (message_count 0 is the stillborn trigger, the indexed-but-quiet
  shape).
- **False verdict #2 (death from unreachability).** `boardDeathSource`
  (`api/internal/app/board_death.go`) mapped an ABSENT row to
  `(true, nil)` — provably dead. The storm's verdicts carried
  PHRASE-form assignees (the `session_index.short_id` identity, never
  a `session_id` row) the consult never actually looked up. Fixed:
  absent → `ErrSessionRecordUnknown` — only a soft-deleted row is
  provably gone; the dead-claim escape keeps that arm and a
  genuinely-dead claimant still converges through the lease-lapse
  ladder (unknown is never death — the #2124 contract's own safe
  direction).
- **The scan consulted the wrong identity.** `spawnFireScan`
  (`pkg/board/spawn_fire.go`) consulted `tasks.assignee_session` raw —
  the phrase→raw resolution (stage.go `resolveImplementerRef`, the
  #1959c parity) was never applied to the scan. Fixed: both consults
  run on the resolved id; an unresolved phrase hits the seams'
  honest-unknown arm (skip, never a verdict); the event payload
  carries `consulted_id` (the verdict's own reachability audit).
- **False accounting (the 2× burn).** Four increment arms shared the
  unguarded `failure_count=failure_count+1`; the proven chain — the
  phantom reap clears a live claim whose owner is a registry ghost
  (the row STAYS in_progress with lease NULL) and RC1's lapse arm
  matches `lease IS NULL` the next sweep — counted one claim episode
  TWICE (the live 6-vs-3 shape). Fixed: `failure_episode_gate.go` —
  the four arms that can fire on a row already counted this episode
  compose their accounting through the mint-anchor gate
  (`last_failure_at < COALESCE(last_progress_at, stage_entered_at)`,
  the phantom scan's own mint-age invariant): the episode's FIRST
  failure counts, the requeue always lands, `failure_count ≤ attempts`
  is an invariant. Atomic — the predicate reads the row's own columns
  under the row lock. The census is stated truthfully in the gate's
  header: four further increment sites stay ungated (the resume-reap,
  the wedge's escalation park, the failed terminal, the nudge-failure
  reclaim — the chain's first-writer or terminal arms), named so a
  future clone starts from the census, never an "every arm" overclaim.

## Born-red, first-hand

With the production code reverted, the pins red exactly where the
storm lived — `TestFailureEpisode_PhantomThenRC1CountsOnce` (the
same-episode second count, the storm's 6-vs-3 shape reproduced),
`TestSpawnFireScan_PhraseAssigneeResolvesBeforeConsults` (the
unresolved phrase consult), and the adapters' unknown pins (behavioral
revert: the old mappings answered `(0,nil)`/`(true,nil)` and failed
exactly the never-zero/never-death asserts). All green post-fix: the
FULL pkg/board integration battery (337s, every
1813/1747/1959/2124/persona/ladder pin), the unit suite, the
production-wiring phrase-bounce test, and the composition pin driving
the REAL adapters + the REAL engine + the REAL reconciler sweep (the
phrase-live shape mints NOTHING; the zero-turn true positive still
fires, `consulted_id` in the payload).

## The review rounds (AI reviewer, github-actions[bot])

- **Round 0 (on c2c836bf0, the main-merge head) — CHANGES_REQUESTED,
  5 findings.** One merge-gating correctness, three docs-truth, one
  style. The core fixes verified sound ("unknown-not-death/zero
  adapters, phrase→raw scan resolution, the four gated arms");
  consumers all honor the error contract.
- **Round 0 → round 1 fixes (this round).**
  1. **correctness — the audit channel outran the accounting.** In the
     gate-suppressed dedup path (resume-reap→RC1,
     phantom-reap→depose), the reclaim event and the LeaseEvent
     reported `failures+1` while the gated count did not land — the
     row said 1, the audit said 2: the storm's 2-counts shape
     re-minted in the audit channel, contradicting
     `lease_events.go`'s documented "AFTER the increment" contract.
     VERIFIED born-red first-hand
     (`TestFailureEpisode_AuditChannelReportsTheRealCount` against the
     un-fixed tree: the RC1 suppressed requeue's event reported 2 vs
     the row's 1). FIXED across ALL FOUR gated arms (the reviewer
     named two — RC1's reclaim event + depose's LeaseEvent; the
     persona-lapse and phantom-reap arms carried the identical defect):
     every gated UPDATE now carries `RETURNING failure_count`, and the
     arm's event, LeaseEvent, and log report that returned value — the
     ROW's own post-write count, decided under the same row lock, so
     the audit channel can never outrun the accounting. The wedge's
     escalation park stays `failures+1` — its UPDATE is ungated, the
     count always lands, the +1 is real.
  2. **docs-truth — the "every arm" census overclaim.** The gate
     header and the CHANGELOG claimed every increment arm composes
     through the gate; 4 of 8 sites stay ungated. FIXED: the truthful
     census (four gated arms = the storm's chain; four ungated
     first-writer/terminal arms, named) now lives in
     `failure_episode_gate.go`'s header and the CHANGELOG bullet.
  3. **docs-truth — the "#2420 item 3" misattribution.** design/0080's
     criterion 3 is the litellm auth storm, unaddressed by this diff;
     the storm post-dates that doc and is not one of its numbered
     items. FIXED: the CHANGELOG heading cites the storm's own date,
     no item number.
  4. **docs-truth — the stale stage.go log text.** The unresolved-
     phrase WARN still claimed "the evidence consult's zero drives the
     fallback" — the pre-fix semantics this PR removes (a zero verdict
     from an unresolvable ref). FIXED: the WARN now states the
     post-fix truth (the consults answer unknown on the unresolved
     ref — never a verdict; the bounce's own delivery failure still
     drives the fresh-worker fallback).
  5. **style — the missing worklog.** This file.
- Round 1 verification: both new pin legs GREEN on the fixed tree
  (1.26s suite run); pkg/board unit suite + api/internal/app suite
  green; gofmt/vet clean; pushed to PR #2425 for the round-1 review.

## Evidence discipline

- The born-red runs cited above were executed against reverted or
  un-fixed production code, then re-run green on the fix — the pins
  discriminate.
- The storm's data is first-hand: the failure_count=6/attempts=3 rows,
  ses_d6f790ad's 112-message index row vs its zero_turn_evidence
  verdict.
- Files touched (the PR's surface): `pkg/board/{failure_episode_gate,
  reconciler,depose,phantom_reap,spawn_fire,stage}.go` + tests,
  `api/internal/app/{board_death,board_turn_evidence}.go` + the pins
  test, `CHANGELOG.md`, this worklog.
