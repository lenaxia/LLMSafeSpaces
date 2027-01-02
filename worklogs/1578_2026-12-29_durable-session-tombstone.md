# Worklog: a durable session tombstone, so deleted sessions are never re-minted (session anti-entropy S4)

Story `tsk-upland-spangle-reviews`. Root-cause report
`session-antientropy/01-root-cause.md`: §2 N1 (resurrection after a done
delete) and N6 (a done delete that leaves a counted row), §5 S4. PR #2706.

## The defect

`PropagateSessionDeleted` stamped `deleted_at` and then hard-deleted the row
(`DeleteSessionTree`), so the mark died with the row. After that, the only
death mark was the wsstate key, which has a 30-minute TTL, and only the
`RecordMessage` drain checked it. `Register` never checked it, and the
register LRU was not evicted on delete.

Once the 30 minutes passed, any row-creating writer re-minted the row:
- a late `RecordMessage`;
- `Register` from `/seen` or `/title`;
- the board gap sweep;
- usagestream;
- the count rebuild.

A re-minted row with history is `kept_for_operator` and counts toward the
75-session quota forever. The #1889 ledger also hands it back its original
phrase. On top of that, the tail logged and swallowed its DB errors, so
`HardDeleteSession` reported done while the row was still counted.

## Decisions

- **A `session_tombstones` table, not retained `deleted_at` rows.** About 50
  readers of `session_index` treat "the row exists" as "the session is live"
  (board presence, death, liveness, phrase reads, the sweep and others).
  Keeping dead rows in the table would have needed an audit of every one of
  them. A separate table contains the change to the writers, the count, the
  listing and the pass. The tombstone records `short_id`, so ID7 can drop the
  phrase ledger later without losing anything.
- **One statement is the commit point.** `TombstoneSessionTree` uses a
  recursive CTE (UNION, so a parent cycle terminates). It tombstones the
  session and its descendants, and the root even when it has no row, and it
  removes their rows in the same statement. A nil error means the tombstone
  is durable, and only then is the delete done. The separate death-mark step
  (`MarkSessionIndexDeleted`) is gone.
- **The writer gate is part of the write.** Every row-creating INSERT is now
  `INSERT … SELECT … WHERE NOT EXISTS (tombstone) ON CONFLICT …`. A refusal
  shows up as zero rows affected plus a tombstone present, and is reported as
  `types.ErrSessionTombstoned`:
  - `Register` returns `""`;
  - the drain counts `drain_skip_tombstoned`;
  - `/seen` and `/title` answer 404.
- **The writer race is handled on the read side and by the pass.** A writer
  whose gate read ran before the tombstone was visible can still insert a
  row. The count and the listing exclude tombstoned ids, and the pass
  hard-cleans those rows first, with no probe and no history guard. The model
  invariant `TombNeverLive` is what makes skipping the probe safe.
- **LRU eviction and the delete clear.** The `deleted` SSE used to depend on
  the LRU surviving the delete so it could stay phrase-keyed. The phrase is
  now captured before `TombstoneSession` evicts the LRU, and passed through
  `translateSessionIDToKnownPhrase`.
- **Engine carrier tails.** When the effects fail, the carrier origin mark is
  kept, so the #1901 reap bypass still converges the row.

## TLA+

I changed the model first:
- a hard-clean branch at the top of `Process`;
- a `DeleteEffectsFault` action (the tail fails, the caller is told it
  failed, nothing is marked done), gated on `Tombstone` so the NEG state
  spaces stay as they were;
- a `TombNeverLive` invariant;
- `DeleteEffectsPartial` re-described as the writer race.

Results:
- `MC_SessionIndexReconcile`: green at **369,044** distinct states (was
  368,784).
- `NEG_DeleteWithoutTombstone`: still fails with exactly `DeleteTombstones`.
- The other three NEG configs still fail with their pinned properties.

PR #2628's identity instance needs the same branch and the same fault
action.

## Evidence

- **Criterion 1** (real PG; the wsstate check answers "expired" and the
  tombstones are backdated 31 minutes):
  - `TestIntegration_S4_LateWritersNeverRecreateADeletedSession` covers the
    drain, `Register` on the same replica (LRU evicted) and on a cold
    replica, `/seen`, `/title`, context-used, the count rebuild, the parent
    bridge and the title upsert;
  - `TestPin_IndexSweepNeverRemintsTombstoned` covers the board sweep.
  - Both fail on the pre-fix code. With the gate neutralised, `Register`
    answered the original phrase, which is the #1889 resurrection. With
    main's sweep, the deleted session was re-registered.
- **Criterion 2:**
  - `TestProxy_DeleteSession_TombstoneFaultIsNotDone` (502) replaces
    `…IndexErrorStillReturns200`, which pinned the N6 bug;
  - `TestS4_PropagateSessionDeleted_TombstoneFaultIsReturned` checks that no
    `deleted` broadcast goes out;
  - `TestTombstoneSessionTree_DBFaultIsError`.
- **The pass:**
  - `TestSessionIndexReconcile_PassHardCleansTombstonedRow` drives the real
    pass, asserts `reaped_tombstoned` and that no probe is spent, and fails
    if the `CleanTombstoned` call is removed (review round 0);
  - `TestIntegration_S4_PassHardCleansTombstonedRows` checks the SQL,
    including adopting legacy death-marked rows as tombstones.
- **Local runs:**
  - the `database` integration suite with `-race` on a fresh PG 16;
  - unit tests for `services/...`, `handlers`, `workflows`, `server`, `app`
    and `pkg/board`;
  - `golangci-lint` on the changed packages and `make repolint`;
  - migration 000073 down, then up again.

## Left for later stories

- A retention GC for tombstones (the lateness bound): ID7.
- Tombstones for the reconciler's own probe-confirmed reaps: ID1, criterion 3.
- `board_death` reading the tombstone: RT2.
