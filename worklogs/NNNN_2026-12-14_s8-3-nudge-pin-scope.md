# Worklog: The TestPin_S8_3 'nudged-but-undecided' timing flake — the DB-wide nudge count scoped to its own seeded task, the fakeNudger/fakeAborter countFor audit, and the documented repro lever

**Date:** 2026-12-14
**Session:** tsk-sappy-council-endures (board: platform-defects-1213, epic: live-observed platform defects 2026-12-13)
**Status:** Complete — mechanism reproduced locally under the documented lever, all fakeNudger consumers with subtest-exposed DB-wide counts scoped, suite green locally, CI watch recorded below

---

## Objective

The **pkg/secrets integration (Postgres + Redis)** workflow (Secrets Integration) went intermittently red on main: run **49248286005** @ current main **78f9a8217** (2026-12-14 08:52Z), job **151511803024**, step "Run -tags=integration kill-tests for pkg/board":

```
--- FAIL: TestBoardSuite/TestPin_S8_3_LiveClaimNeverAborted/nudged-but-undecided claim: never aborted (0.04s)
    reclaim_abort_pins_test.go:333: Error: Not equal: expected: 1, actual: 2
```

Deliverables: prove it is a timing flake (not a regression), fix the pin honestly, audit the sibling DB-wide count assertions, and record the provenance so the lane's failure history stays traceable.

## Provenance (the traceability record)

### This flake

| Run | Commit | When (UTC) | Outcome |
|---|---|---|---|
| **49245579064** | **0ce710c04** | 08:35Z | Secrets Integration GREEN |
| **49248286005** | **78f9a8217** | 08:52Z | Secrets Integration RED — S8-3 'nudged-but-undecided', expected 1 actual 2 |

`78f9a8217` is **byte-identical Go code** to `0ce710c04`: the three commits between them (`cc11c0cc8` chart appVersion, `50ac2b90d` repolint worklog numbers, `78f9a8217` CHANGELOG de-dupe) touch only CHANGELOG/chart/repolint files — `git diff 0ce710c04..78f9a8217 -- '*.go'` is empty. Same code, different outcome ⇒ timing flake, not a regression.

### The lane's earlier independent reds in the same window (NOT this flake — kept for traceability)

- **04:04Z–06:08Z reds** (runs 49209738333, 49210219944, 49212111107, 49219275662, 49224711271): `TestSubscriptions_ConsultResolvesEpicEdgesForTaskEvents` — the **#2311** (`f9a299bd1`, hierarchical fan-out) born-red consult pin, never passable as written; fixed by **e33620b6d** (the delete_task arm consulted AFTER the edge drop and never deleted the task row).
- **08:03Z/08:07Z reds** (runs 49240557732, 49241116397): `[build failed] api/internal/app/app.go:2050:13: no new variables on left side of :=` — the **#2328** (`0bd95e7fd`) merge residue; fixed by **822112fc8** (the release-gate vet).
- **08:52Z red** (49248286005): THIS flake.

All three classes are independent of the mustJSON typecheck clash (tsk-mild-yoke-reviews) — that clash lived in the CI Lint/Origin-pin lanes and was deduped by 379e5a580 + 395149bf5.

## Root cause (mechanism, code-verified — with one triage correction)

The pin asserts `s.Equal(1, nudger.count())` at reclaim_abort_pins_test.go:333 after ONE rc1-faulted sweep. The production code is correct — one sweep, one nudge per victim, stamp-guarded:

- `fakeNudger.Send` (lease_pins_test.go:95-107) records EVERY nudge the reconciler delivers; there is exactly ONE delivery call site — **`deliverLadderNudges` (pkg/board/reconciler.go:2907)** — and the sweep's victim scan (**`rc1Reclaims`, reconciler.go:560-595**) selects EVERY lapsed `in_progress` row in the DATABASE (`WHERE t.stage='in_progress' AND NOT t.pending_input AND (t.lease_expires_at IS NULL OR t.lease_expires_at < now()) FOR UPDATE OF t SKIP LOCKED`), not just the subtest's task. The count is DB-wide.

**Triage correction (the residual-risk record):** the charter triage attributed the leftover rows to cross-test leakage ("the suite truncates board tables ONLY at suite setup and teardown"). In fact the BoardSuite **already truncates before EVERY test method** (`SetupTest`'s TRUNCATE — harness_test.go:312 on this branch, :291 at the flake's main); the TRUNCATE the triage cited at ":291" IS the per-test truncate. TearDownSuite only re-empties after the last test for the shared-DB migration-replay contract. Cross-test leakage is therefore impossible. The real vector is **INTRA-METHOD subtest leakage**: TestPin_S8_3's three `s.Run` subtests share one DB, the harness cfg runs a **200 ms** `LeaseDuration` and **200 ms** `NudgeMeasureWindow` (harness_test.go, "short for expiry tests"), and each subtest leaves its row in `in_progress` with a wall-clock-stamped lease/measure window. On a loaded runner the inter-subtest gap exceeds 200 ms and the earlier subtests' rows lapse:

1. Subtest 1 ("moving worker") renews `s8-moving` in real wall-clock time (lease = now()+200 ms per round).
2. Subtest 2 ("heartbeat response") sweeps: `s8-response` is nudged (count 1 ✓ — line 299 passed at 08:52Z), and by its second sweep `s8-moving` has lapsed → nudged into the SAME `fakeNudger` (mark set, measure window 200 ms).
3. Subtest 3 ("nudged-but-undecided") sweeps: victims = `s8-nudged` (the pin's subject) **plus** the lapsed leftovers. `s8-response`'s heartbeat-renewed lease has elapsed → nudged; `s8-moving` is nudge-marked past its measure window → the wedge rung (abort + FAILED). The DB-wide `nudger.count()` reads 2+ (CI observed exactly **expected 1, actual 2**), and the DB-wide `aborter.count()` (line 335) is exposed the same way.

## The fix (scope the pin to its own episode)

New scoped helpers + every exact-count assertion in the two charter-named files moved onto them:

- **`fakeNudger.countFor(taskID)`** (lease_pins_test.go): counts deliveries whose `Payload.TaskID == taskID` — the honest pin of "this episode nudges exactly once" is its OWN task's sentinel count.
- **`fakeAborter.countFor(taskID)`** (harness_test.go): counts aborts recorded for one task (calls are `taskID+"/"+assignee`; UUID ids cannot prefix-collide).

Scoped sites (28):

| File | Sites | Scope |
|---|---|---|
| reclaim_abort_pins_test.go | S8-1 :157, S8-2 :227, S8-3 :299/:333, S8-13(v3) :1008 | `nudger.countFor(task.ID)` |
| reclaim_abort_pins_test.go | S8-3 subtests :276/:309/:335 | `aborter.countFor(task.ID)` |
| lease_pins_test.go | Lease2 :298/:321, Lease3 :355, Lease4 :429/:444, Lease5 :475, Lease9 :654/:669/:688/:712, Lease10 :741, Lease12 :826/:850/:869/:896/:935/:987, FlaggedRows :1050, ReclaimClearsEpisodeSlots :1148/:1180 | `nudger.countFor(task.ID)` |

The multi-episode pins keep their semantics exactly (Lease9's "renewed silence opens a NEW episode" is now `countFor(task)==2`; ReclaimClears' fresh-epoch nudge likewise) — scoping changes what counts, not what the pin claims.

## The sibling audit (criterion 2: every remaining fakeNudger consumer, scoped or why safe)

The residual exposure rule: a DB-wide count can only be polluted by rows that (a) survive `SetupTest`'s per-method truncate ⇒ they must originate **inside the same test method** ⇒ only methods WITH `s.Run` subtests are exposed, and (b) reach a nudge/verdict arm during a LATER subtest's sweep. Audited outcome:

| Consumer | Test shape | Verdict |
|---|---|---|
| lease_pins_test.go Lease4/Lease9/Lease12 (subtest-bearing) | exact counts in later subtests with leftover rows | **scoped** (this fix) |
| lease_pins_test.go Lease1/2/3/5/6/7/8/10/11, LeaseLadder_NudgeDeliveryFailure/FlaggedRows/HeartbeatInSendWindow/ReclaimClears, ClaimPredicates | single-flow methods (no `s.Run`) | **safe by construction** — per-method truncate ⇒ the sweeps see only the method's own seeds |
| lease_pins_test.go :546 `s.aborter.count()` (Lease7) + `sentPayload(0)` indexing (Lease2) | single-flow | **safe by construction** (same rule) |
| reclaim_abort_pins_test.go S8-1/S8-2/S8-4/S8-5/S8-5b/S8-6/S8-7…S8-14 aborter/`countEvents` counts | single-flow, or first-subtest (S8-6 arm 1) | **safe by construction** — nothing precedes them within the method after the truncate; S8-3 (the only subtest-bearing method with later-subtest exact counts besides S8-6's safe arms) is scoped |
| S8-3 subtest 1's `s.T().Fatalf`-on-nudge recon func (:266) | FIRST subtest of its method | **safe by construction** — after `SetupTest`'s truncate the DB holds only subtest 1's own seeds when it runs (s.Run order is declaration order) |
| busy_ttl_integration_test.go :246, due_mark_2065 :88/:116/:293 (2065C's subtests carry NO nudger counts), due_mark_2128 :141/:171/:197/:217/:252, evidence_core_2100 :198/:222/:251 | single-flow methods | **safe by construction** (same rule) |

No consumer was left silently unscoped: every `nudger.count()`/`aborter.count()` site in pkg/board is either `countFor`-scoped by this fix or single-flow/first-subtest safe by construction.

## The documented repro lever, demonstrated (deterministic, both directions)

A temporary (uncommitted) BoardSuite test replicated S8-3 subtest 3's exact shape **plus the lever**: a deliberately-left expired leftover row (mark-less, alive-quiet holder, `expireLease`), then the pin's single rc1-faulted sweep:

- **Pre-fix shape (DB-wide assertions):** `expected: 1, actual: 2` at the nudger count (the EXACT 08:52Z CI signature) and `expected: 0, actual: 1` at the aborter count after the follow-up sweep wedged the leftover — RED, deterministic, no sleep needed.
- **Post-fix shape (`countFor` assertions, same lever, same tree):** GREEN — `countFor(task)==1`, `countFor(task)==0` aborts, the subject stays `in_progress`, and the leftover visibly wedged (`StageFailed`) — the ladder's correct per-row convergence, no longer misattributed to the pin's subject.

Full suite local verification (go1.26.11, `TEST_DATABASE_URL` → local PG 5433, migrated schema): `go test -tags=integration -count=1 -race -timeout 300s ./pkg/board/` — **ok, 168.9s** (with the demo file still present). `gofmt -l`, `go vet -tags=integration`, `go build` — all clean.

## CI verification (criterion 1: ≥3 consecutive green post-fix Secrets Integration runs)

Secrets Integration runs the identical `go test -timeout 300s -race -tags=integration -count=1 ./pkg/board/...` step for PRs touching pkg/board and supports `workflow_dispatch` on the branch (dispatch bypasses the changes gate and always runs the full suite — the #1844 lever). Three consecutive post-fix runs on the fix head:

1. **Run TBD-1** (PR synchronize) @ `<fix-sha>` — PENDING
2. **Run TBD-2** (workflow_dispatch, same SHA) — PENDING
3. **Run TBD-3** (workflow_dispatch, same SHA) — PENDING

(Filled in below once the runs land — the branch's worklog rides this commit; the run URLs are the criterion-1 evidence.)
