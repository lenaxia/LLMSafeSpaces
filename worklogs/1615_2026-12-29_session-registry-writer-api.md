# Worklog: one session-registry writer API (session anti-entropy ID1)

Story `tsk-wooden-nutmeg-stencils`. Design: `session-antientropy/02-consolidation-design.md`
§1.1 rows 1, 2, 3, 9, 10, 13 and §5 ID1; root cause `01-root-cause.md` §1.3, §2 N2/N4,
§5 S6/S7. Absorbs S6 (`tsk-granite-rudder-refrains`) and the birth half of S7
(`tsk-valued-pagoda-reprints`). Stacked on S4 (#2706, the durable tombstone).

## The defect

Thirteen writers could create a `session_index` row, and almost none of them knew
whether the harness held the session:

- `Register` → `EnsureSessionRegistered` from `PUT /seen`, `PUT /title`, the busy
  snapshot, the usagestream translation, the delivery and adapter post-success
  paths, the title/parent bridge, the count walks and the board gap sweep;
- the six `execWithMintedPhrase` upserts (message, title, context-used, message
  count, parent, last-seen), each an `INSERT … ON CONFLICT DO UPDATE` that birthed
  the row when it was missing.

So a stale `/seen` URL or a foreign-harness id minted a permanent row (N4 — the birth
class of the 55 hex rows), and a subagent row was born by whichever event saw it first,
with `parent_session_id NULL`, counting as top-level until a `SESSION_UPDATED` or the
24 h parent backfill linked it (N2). The reconcile reap was `DeleteSessionTree`, a hard
delete: a harness-side death the reconciler confirmed left no death record at all.

## The change

**The registry** is `sessionindex.Service` plus its two DB statements:

| Verb | What it does |
|---|---|
| `Create(ws, id, SessionBirth)` | The only row birth. `SessionBirth.Evidence` is required (`created` — the caller holds the harness create response; `pod` — the pod's agentd reported it; `listed` — the harness list; `probed` — a by-id probe); none answers `ErrNoExistenceEvidence` before any write. The birth INSERT carries `parent_session_id` and the S4 tombstone gate in one statement; an existing parentless row gets the birth's parent. `Origin` and `FireID` ride the birth (metric label / log) until ID2 and ID5 put them on the row. |
| `Observe(ws, id)` | Update-only identity read: the existing row's phrase (a NULL one is filled in place), never a new row. An unknown id is queued for the adopter and answers `""`. |
| field writers | `UpsertTitle`, `UpsertParent`, `UpsertContextUsed`, `UpdateLastSeen`, `RebuildMessageCount`, the `RecordMessage` drain: each one `UPDATE … WHERE … AND NOT EXISTS (tombstone)`. Zero rows → `ErrSessionTombstoned` or `ErrSessionUnknown` (`observeMiss`), and an unknown id is queued for the adopter with the observation's hint (title, parent). |
| adopter | `adopter.go`. A bounded queue (256), coalesced per id for 30 s, one worker. It probes the harness by id (`ProxyHandler.SessionProbe` — the #1850 `GetSession`: found = live, typed not-found = gone, everything else indeterminate) and only on live calls `Create(probed, parent from the harness)` and writes the harness title. `Adopt` is the synchronous form for the board sweep. |
| `Reap(ws, id)` | The reconciler's state transition: `TombstoneSessionRow` writes the durable tombstone for exactly that id and removes its row in one statement, then evicts the LRU. Used by the pass's probe-confirmed reap and the read-path `reapSessionIfGone`. |
| `TombstoneSession` | The user/agent delete (S4, unchanged). |

**Call sites.** Creators: `POST /sessions/new` (`created`), the board spawner
(`created`, origin `worker`), the routine engine's `indexPreservedSession` (`created`,
origin `routine`, the fire id), the pod `POST /internal/v1/session-register` (`pod`; it
first probes by id for the parent — the pod's emission arm registers subagents too — and
answers 404 for a session the harness has lost), and the 24 h parent backfill (`listed`,
with the parent; ID4 replaces it). Observers: everything else. The board's #2470 gap
sweep now calls `Adopt`: a claimed session gets a row only if the harness holds it.

`grep` after the change (non-test code):

```
EnsureSessionRegistered( callers:  api/internal/services/sessionindex/service.go:245 (Create)
execWithMintedPhrase:              (deleted)
sessionIndex.Register / Register:  (removed from every interface)
```

## Decisions

- **The adopter instead of "observations just fail".** With update-only observations
  and no adopter, every session the platform did not create itself (opencode `task`
  subagents, sessions started in the TUI) would have lost its row until ID4. The
  event-driven adopter keeps them, now existence-checked and with the parent at birth,
  which is S7's birth half. ID4 adds the list-driven half inside the pass.
- **The board sweep adopts synchronously.** The sweep runs right before the phantom
  reap verdict; an async queue would let the same pass depose a live worker whose
  spawner registration had failed. `Adopt` keeps the #2470 repair for live sessions and
  removes the blind re-mint (`TestPin_IndexSweepNeverMintsForASessionTheHarnessLacks`).
- **`Reap` tombstones the probed id only, not the tree.** The verdict is about one id.
  A tree tombstone would permanently refuse a child that is still live; a child's row
  gets its own probe. (The user delete still tombstones the tree, S4.)
- **Kept-for-operator rows are not tombstoned here.** They are confirmed gone but carry
  history; S5 (#2709) gives them the `orphaned` state, which is their death record and
  what RT2 must read beside the tombstone. Tombstoning them would remove the history
  S5 surfaces.
- **The Observe legs keep their `Upsert*` names** (the mocks and ~20 fakes key on them);
  every doc comment and the interface say update-only.

## TLA+ (protocol changed, so the instance changed first)

`SessionIndexReconcile.tla`: new knob `ReapTombstones`; the definitive-gone reap sets
`tomb`; new invariant `ReapedTombstoned` (every row the reconciler reaped on its own
verdict carries a tombstone — the obligation behind `AE_SessionRuntime`'s
`ExternalAuthDelete = FALSE`); new `NEG_ReapWithoutTombstone`. The writer actions are
unchanged and now over-approximate the code: `MessageEvent` stands for the adopter's
probe-then-`Create` landing late, and `ArbitraryMint` for the legacy rows the removed
writers left (it is what keeps `NEG_ProbeIndeterminateForever` meaningful).

TLC 1.8.0, vendored jar, one worker:

| Config | Result |
|---|---|
| `MC_SessionIndexReconcile` | no error — `TypeOK`, `NoLiveReap`, `TombNeverLive`, `ReapedTombstoned`, `EventuallyConverges`, `QuotaCountsOnlyReal`, `DeleteTombstones`; **357,732 distinct**, depth 24 (was 369,044: a reaped id is now tombstoned, so its late re-mint is gone) |
| `NEG_ReapWithoutTombstone` (new) | rc 12, `ReapedTombstoned` violated |
| `NEG_ListOnlyReap` | rc 12, `NoLiveReap` |
| `NEG_ProbeIndeterminateForever` | rc 13, `EventuallyConverges` |
| `NEG_SidebarOnlyTrigger` | rc 13, `EventuallyConverges` |
| `NEG_DeleteWithoutTombstone` | rc 13, `DeleteTombstones` |

For #2628 (the `AntiEntropy` identity instance): carry `ReapTombstones` and
`ReapedTombstoned`; the identity reap is now a tombstoning `Remove`.

## Evidence

Real Postgres 16, `api/internal/handlers/session_registry_id1_integration_test.go`
(secrets-integration lane, `TestIntegrationID1_`):

1. `ObserversNeverBirthARow` — `PUT /seen` and `PUT /title` (404), the busy snapshot
   (row degrades flagged), the usagestream context frame, translation and
   `SESSION_UPDATED` bridge, and the message drain, each on a 32-hex foreign id, a lost
   `ses_` id and a tombstoned id: **0 rows**; the adopter probed both unknown ids and the
   harness answered gone.
2. `SubagentBornWithParentIsNeverTopLevel` — a direct `Create(parent)` and an adopted
   child (its first observation was a message): the top-level count stays 1 throughout,
   both rows nest under the parent.
3. `ReconcilerConfirmedHarnessDeleteLeavesTombstone` — sessions deleted inside the
   harness: two passes then the probe → a `session_tombstones` row; the read-path reap
   too; every later `Create`/`Observe`/field write is refused.

Mutation checks (each turns the named test red): `Reap` → `DeleteSessionTree` (3);
the birth drops the parent (2); `Observe` → `EnsureSessionRegistered` (1); last-seen
back to an INSERT upsert (1).

Also: database `TestIntegration_ObservationLegsNeverBirthARow` (each leg, real PG) and
the sqlmock pins in `session_index_phrase_birth_test.go`; registry unit tests
(`adopter_test.go`); pod register pins; board sweep pins (real PG);
workspace `/seen` / `/title` pins.

## §1.3 SQL

**Operator-pending** (orchestrator ruling, 2026-12-29). The query is
`/workspace/session-antientropy/id1-sql13.sql`: the 01-root-cause.md §1.3 query for
workspace `091fa3f6` (the non-`^ses` rows plus the 12 `ses_` ghost ids), plus a second
SELECT on `session_tombstones`. Nobody can run it now: the prod DB is RDS with no psql in
any pod, and the second SELECT needs migration 000073 (`session_tombstones`), which ships
in 0.44.83. It runs after 0.44.83 is deployed; the orchestrator collects the result
through the cluster side.
