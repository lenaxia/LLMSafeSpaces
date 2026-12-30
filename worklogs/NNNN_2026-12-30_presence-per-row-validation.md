# Worklog: presence rows validate individually; boot rows always carry turnStartedAt

**Date:** 2026-12-30
**Session:** tsk-salted-shanty-stencils
**Status:** Complete (PR open).

---

## Objective

On the 12:51 PT restart of workspace aacdc929, seven consecutive
`POST /internal/v1/automation/board/presence` calls answered 400
`mid_turn/suspended_ask rows require turnStartedAt`. One bad row refused
the whole 50-row chunk, so the workspace had no presence from 12:51:47
to 12:54:02, which probably fed the post-restart reap of a live worker.

## Root cause

`seedLocked` projects the store's pending asks onto the reseeded record,
but never marks it busy. After the boot re-derivation cleared the
unknown window, `derivePresenceState` answered `suspended_ask` and
`presenceRowLocked` only filled `turnStartedAt` from `busySince` — zero
here. The writer validated the whole batch before writing anything.

## Work completed

- agentd (`sessionstate`):
  - `PresenceTail.openTurnStart()` — the open turn's start from the tail
    (the newest user prompt after the last `idle` record, else the oldest
    timestamped record after it).
  - `applyTailLocked` stores it on the record (`storeTurnStart`) whenever
    the tail is open; it is cleared when the presence settles idle.
  - `presenceRowLocked` uses `busySince`, else `storeTurnStart`, and with
    neither publishes `unknown` (the boot rule's state) — it never builds
    a row the writer refuses.
- agentd publisher: logs each row the platform refused while the rest of
  the chunk landed, and returns `sessionstate.PresencePartialError`
  (refused indexes). `publishPass` commits bookkeeping only for landed
  rows; refused rows lose their published-state so they re-send next
  tick, refused dead reaps re-queue, and `PresenceRowsRefused` counts
  them (review round 1).
- API (`pkg/board/presence.go`): `UpsertPresenceRows` validates per row,
  writes the valid rows plus the beat (`sessions_published` = applied
  rows) and returns `Rejected` (index, sessionId, error). A publication
  whose rows are all refused writes nothing and stays a wire-drift 400.
  `UpsertPresence` is kept as the single-error view. The batch cap stays
  a whole-publication refusal.
- Endpoint: 200 `{published, rejected, workspaceId}`; 400 carries
  `rejected` too.

## Tests

- `TestPresenceBoot_InterruptedTurnUnderAskCarriesTheStoreTurnStart` and
  `TestPresenceBoot_AskWithNoTurnClockPublishesUnknownNotARefusedRow`
  (born red against main: `turnStartedAt <nil>` and `suspended_ask`).
- `TestPublishPass_RefusedRowStaysDirty`, `TestPublishPass_RefusedReapReQueues`
  (red on the round-0 loop), `TestPlatformPresenceSink_RejectedRowsAreAPartialOutcome`,
  `TestPlatformPresenceSink_NoRejectionsIsPlainSuccess`.
- `TestPin_PresenceRowsValidateIndividually` (board suite, both pools).
- `TestIntegrationBoardPresencePublish_OneBadRowNeverBlacksOutTheChunk`.
- Existing pins unchanged and green, including the wire-vocabulary,
  error-map and batch-cap pins; full `pkg/board` integration suite green
  against a local Postgres 16.
