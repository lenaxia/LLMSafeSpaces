# Worklog: Session anti-entropy S5 — kept-for-operator rows surfaced, purgeable, and out of the quota after confirmation

**Date:** 2026-12-29
**Session:** Board task tsk-wayward-spangle-loses (session anti-entropy root cause, story S5, TRW; H3)
**Status:** Complete (PR open, awaiting review)

---

## Objective

`/workspace/session-antientropy/01-root-cause.md` §5 S5 (H3, inventory row 11):

- `GET /workspaces/:id/sessions/orphaned`: the rows the probe confirms gone
  that have history; a sidebar "Orphaned (n)" group; a purge API and a
  one-click purge;
- `CountTopLevelSessions` excludes rows confirmed absent for at least N passes.

Before this, `DefaultReapGuard` refused every history-bearing row, so the
pass answered `kept_for_operator` on every pass, forever. The only outputs
were a metric and an aggregated Warn. Nothing listed the rows, nothing purged
them, and the quota counted them: the 11 Dec-26 subagent rows of workspace
`091fa3f6` were 11 of its 74/75. The pass never probed a kept row either, so
"gone at the harness" was never actually confirmed for them.

## The model first (spec/tla/SessionIndexReconcile.tla)

The fixed model already surfaced a kept row on the probe's definitive gone
verdict and never re-probed a decided row (F1). S5 makes two things explicit
and adds one defense with its counterexample:

- `QuotaCounted(s) == Counted(s) /\ ~(SurfaceKept /\ surfaced[s])` is the
  quota count; `QuotaCountsOnlyReal` becomes `<>[](QuotaCounted(s) => Live(s))`.
  Under `SurfaceKept` this is logically the old `Counted => Live \/ surfaced`,
  now stated as the exclusion the code performs.
- New knob `ProbeKept` (TRUE in the fixed protocol): a kept row is surfaced
  only on the probe's definitive verdict. FALSE surfaces it on the list miss
  alone (a new `Process` arm).
- New invariant `NoLiveOrphaned == \A s : surfaced[s] => ~Live(s)` (criterion 3).
- New `NEG_OrphanWithoutProbe.cfg` (`ProbeKept = FALSE`) fails with exactly
  `NoLiveOrphaned`: `HarnessCreate(a)` → `ToggleVis(a)` → `MessageEvent(a)` →
  pass 1 miss → pass 2 surfaces the live list-invisible session.

The code needs N = 2 definitive verdicts on distinct passes before it surfaces
a row. The intermediate pass leaves the row counted and unsurfaced, so the
model's surface-on-first-verdict over-approximates it. The new arm is guarded
by `~ProbeKept`, so the fixed model's state space is unchanged.

TLC 1.8.0 (vendored jar), local:

| Config | Result |
|---|---|
| `MC_SessionIndexReconcile` | PASS, **369,044 distinct** (1,821,971 generated) after the rebase onto S4, which is S4's count, unchanged by S5 (pre-S4 it was 368,784, also unchanged); `models.tsv` untouched. After the merge onto ID1 (#2714): **357,732 distinct** (1,776,915 generated), ID1's count, again unchanged by S5 |
| `NEG_OrphanWithoutProbe` (new) | rc 12, `Invariant NoLiveOrphaned is violated` |
| `NEG_ListOnlyReap` | rc 12, `NoLiveReap` |
| `NEG_ProbeIndeterminateForever` | rc 13, `EventuallyConverges` |
| `NEG_SidebarOnlyTrigger` | rc 13, `EventuallyConverges` |
| `NEG_DeleteWithoutTombstone` | rc 13, `DeleteTombstones` |

`negatives.tsv` gains the row; the README documents the knob, the invariant,
the NEG trace and `OperatorPurge` ↔ code.

## Work completed

### Schema (migration 000077)
`session_index.orphan_confirmations integer NOT NULL DEFAULT 0` and
`orphaned_at timestamptz`. The down migration drops both; the next pass
re-derives them.

### DB (`api/internal/services/database/session_orphans.go`)
- `RecordSessionOrphanConfirmation(ws, sid, threshold)`: `+1`, stamps
  `orphaned_at` (first stamp kept) at the threshold, returns whether the row
  is orphaned. A missing or death-marked row is a no-op.
- `ClearSessionOrphan`, `ListSessionOrphanState`, `ListOrphanedSessions` (the
  listing's shape, oldest confirmation first).
- `CountTopLevelSessions` adds `AND orphaned_at IS NULL`. A row with fewer
  than N confirmations still counts.
- These are behind an optional `interfaces.SessionOrphanStore`, so neither
  `DatabaseService` nor `SessionIndexService` grows (and nor do their ~20
  test fakes). `sessionindex.Service` delegates to it, or answers
  `ErrOrphanStoreUnavailable`. A handler whose index lacks the store keeps the
  pre-S5 behavior.

### The pass (`reconcileOrphans`, `api/internal/handlers/proxy_session_orphans.go`)
It runs after the kept classification, using the pass's list snapshot:
- rows with orphan bookkeeping that the harness lists again are cleared;
- each history-bearing `kept_for_operator` row that is not yet orphaned gets
  the #1850 by-ID probe:
  - **alive** clears the row and resets its miss counter (`orphan_vetoed_live`);
  - **definitive not-found** records a confirmation (`orphan_confirmed`; at
    N = 2 `orphaned`);
  - **indeterminate** changes nothing (`orphan_probe_deferred`);
- an orphaned row is decided and is never re-probed by the pass
  (`orphan_decided`, F1).

Count-zero rows never reach this leg: they are the reap class, where S1
applies. Carrier-marked rows are reaped, not kept.

### The surfaces
- `GET /workspaces/:id/sessions/orphaned` returns `{sessions, count}`. It
  re-probes each row at read time (bounded: 200 rows, 10 s). A row that
  answers alive is cleared and left out, so criterion 3 holds at the surface
  even if a session comes back after it was orphaned.
- `POST /workspaces/:id/sessions/orphaned/purge` takes an optional
  `{sessionIds: [phrase|harness id]}`; with no body it purges every orphaned
  row. It re-probes each row and purges only on the definitive not-found
  verdict, through `HardDeleteSession` (where the 2.x tagged 404 is the
  idempotent success, followed by the tombstone, death mark, tree delete and
  SSE deleted event). It answers `{purged, skipped[{id, reason}], remaining}`.
  The skip reasons are `not_orphaned | live | probe_indeterminate |
  delete_failed`. A live session is never deleted. A malformed body is a 400,
  never a purge-all.
- OpenAPI documents both paths plus `SessionListItem.orphanedAt`
  (`TestOpenAPIRouterContract` is green).
- Sidebar: an "Orphaned (n)" group, collapsed by default, fed by its own
  `["session-orphans", ws]` cache. It is deliberately not under
  `["sessions", ws]`, for the SessionQuotaStrip reason. Orphaned rows leave
  the main list and the Archived group. The group's one-click **Purge**
  posts the purge-all and then refetches the orphans, the sessions and the
  quota. A failed purge shows an error instead of being swallowed.

## Acceptance criteria — evidence

1. **The 11-row snapshot shows up in the orphaned list and purges to 0.**
   - `TestS5_ElevenRowSnapshot_OrphanedListedQuotaEightPurgedToZero`
     (handlers): the 8 live + 11 history rows go through the production pass
     and the real `opencode.Client` 2.x seam replaying the recorded 2.5.1 wire.
     After pass 3 the orphaned list is exactly the 11. The no-body HTTP purge
     answers `purged` = the 11, `remaining: 0`, and GET then answers
     `count: 0`. Every one of the 11 rows has its death mark, row delete and
     tombstone, and the 8 live rows are untouched.
   - `TestIntegrationS5_ElevenRowSnapshot_PassListQuotaPurge` (handlers,
     `-tags integration`): the same flow on the real `sessionindex.Service`
     and Postgres. Only the 8 live rows remain.
   - `TestS5_FullSnapshot_OnlyTheHistoryRowsAreOrphaned`: with the 55 hex rows
     added, exactly the 11 are orphaned.
2. **The quota counts 8 after confirmation.**
   - The same tests: 19 before, still 19 after a single confirmation, 8 after
     N.
   - `TestIntegration_SessionOrphans_QuotaExcludesConfirmedRowsOnly`
     (database, real PG): 19 → 19 after one confirmation → 8 after two; a
     clear brings the row back to 9.
   - `TestCountTopLevelSessions_ExcludesOrphanedRows` pins the predicate.
   - In the full 74-row snapshot the 55 hex rows are S1's: the count is 8 + 55
     until S1 lands.
3. **A live list-invisible session is never listed as orphaned.**
   - `TestS5_LiveListInvisible_NeverOrphaned`, plus its integration twin: a
     history row the list omits but the probe finds alive stays unlisted over
     10 passes, with no confirmation left behind, and it stays counted.
   - `TestS5_ConfirmedOnceThenLive_ClearedNeverOrphaned`: one confirmation,
     then alive, and the confirmation is cleared.
   - `TestS5_OrphanedThenLive_ReadAndPurgeExcludeIt`: an orphaned row that
     comes back alive is left out by the read re-check and skipped (`live`)
     by the purge, never deleted.
   - `TestS5_IndeterminateProbe_NeverConfirms`.
   - Purge contract (review r0): `TestS5_Purge_ByPhrase` (a minted orphan
     purged by phrase, with the probe and the delete on the harness id),
     `TestS5_Purge_DeleteFailed_ReportedSkippedRowStaysOrphaned` and
     `TestS5_Purge_ProbeIndeterminate_SkippedNeverDeleted` (a sessionless 2xx
     and a transport error). Each one is born red under its mutation: the
     phrase key dropped, a delete error treated as success, a purge on an
     indeterminate probe.
   - TLC: `NoLiveOrphaned` holds in MC; `NEG_OrphanWithoutProbe` is red.
   - Mutation check (local, reverted): when the alive and indeterminate arms
     are made to confirm, the three criterion-3 tests go red.

Local runs:
- `go test` on handlers (the `S5_|Reconcile|SessionIndex|DeleteSession|Quota|SessionGone`
  subsets), server, sessionindex, database, `pkg/types`, `spec/tla`;
- the `-tags integration` database, handlers and migrations runs against a
  local PG 16;
- `golangci-lint --new-from-rev=origin/main` reports 0 issues;
- vitest on `src/components/layout/` (177 tests);
- `npm run typecheck` and eslint;
- `repolint -numbering-only`.

## Notes for the merge
- Rebased onto S4 (#2706, merged): the migration is renumbered to 000074
  (S4 took 000073), then to 000076 (#2730's board_fail_requeue took 000074, #2748's users_sessions_revoked_at took 000075), then to 000077 (#2779 moves presence_harness_generation off the duplicate 000074 to 000076). `CountTopLevelSessions` carries both exclusions: S4's
  tombstone `NOT EXISTS` and S5's `orphaned_at IS NULL`. The model carries
  S4's `TombNeverLive` and `DeleteEffectsFault` alongside S5's `ProbeKept`
  arm; the MC count is S4's 369,044 and S5 leaves it unchanged.
- Merged onto ID1 (#2714): `ProbeKept`/`NoLiveOrphaned` sit beside ID1's
  `ReapTombstones`/`ReapedTombstoned`; the MC count is ID1's 357,732,
  unchanged by S5, and all six SessionIndexReconcile NEGs stay red.
- Merged onto #2628 (SessionIndexReconcile is an AntiEntropy instance):
  the orphan gate is now the generic `ProbeKept` knob of `AntiEntropy.tla`
  (with `QuotaCounted` and `NoLiveOrphaned`), TRUE in every config; only
  `NEG_OrphanWithoutProbe` flips it. MC_SessionIndexReconcile stays at
  357,732; the three AE planes are unchanged.
- `CountTopLevelSessions` is also edited by S8 (#2625, the origin exclusion).
  The two predicates compose with AND.
- The consolidation branch (`tla/anti-entropy-planes`) re-expresses this
  model. `ProbeKept`, `QuotaCounted` and `NoLiveOrphaned` need to carry over
  into its identity instance.
