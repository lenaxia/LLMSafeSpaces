# Lease reclaim aborts the deposed session (owner ruling 2026-10-30, S8)

Branch: `s8-reclaim-abort` (worktree `/tmp/opencode/s8-reclaim-abort`, off
`origin/main` @ `a345b8101`). Task `tsk-salted-poncho-snorts`, epic
"Liveness and observation: every claim observable, every lapse visible".

## §1 The ruling and the incident

Owner ruling (2026-10-30, verbatim): "When a lease is reclaimed, an abort
should be sent to the session just to ensure it does stop."

The incident's shape: healthy workers mid-marathon turns, lapsed at exactly
45:00 while still generating. Lease expiry freed the ROW (the claim drops,
the row re-enters the pool) but never told the old SESSION to stop in any
way it cannot ignore. The old worker kept running after reclaim — two
workers on one row, wasted quota, racing pushes. The 409 claim_token the
old worker would get only appears on its NEXT board WRITE; a session
mid-generation may not see it for a very long time.

The abort primitive already existed (`abort_session` semantics: cut the
in-flight generation, history preserved) and the engine already held the
seam (`WorkerAborter` — delete's in-flight abort, the spawn-stamp guard).
It was simply not wired to reclaim.

## §2 What landed (pkg/board/reconciler.go)

Every reconciler pass that definitively ENDS a claim now aborts the
deposed holder and audit-logs the deposal:

- **RC1 wall-clock reclaim** (dead-evidence, no-seam, delivery-failure
  fallback — the incident's path): abort after the reclaim transaction
  commits.
- **RC1 wedge verdict**: the verdict terminates the claim (failed +
  escalated); "believed silent" is not "stopped" — a wedged generation
  may still be holding pod resources. Aborted like any deposal.
- **Persona lapse pass** (in_review, both arms — persona-kept and
  config-removed): the reviewer's claim ends; the reviewer session is
  aborted post-commit of its own lapse transaction. The pass's SELECT now
  reads `assignee_session` (it didn't before — the identity was cleared
  but never consumed).

### The mechanics

- `deposeTx` — in the SAME transaction as the reclaim: a `reclaim_abort`
  board event (deterministic id `reconciler:reclaim-abort:<task>:<episode>`,
  the episode keyed like the reclaim's own id) with payload `{session,
  reclaim_event}` — S7's trail: WHICH session, WHEN (created_at), WHICH
  reclaim ended it. Returns the post-commit delivery entry.
- `abortDeposed` / `abortDeposedWorkers` — the delivery: post-commit,
  best-effort (the 409 arbitration stays the authority; this is the
  belt), bounded-concurrent at 8 (the nudge-batch bound; a mass lapse
  reclaims N sessions in ONE sweep), completing before the phase returns
  so pins observe a settled batch.

### The guards (criterion 2)

- **Post-commit ONLY** — a pre-commit abort could cut a session whose
  reclaim then rolls back: an abort of a LIVE claim. (delete.go's r2
  ordering rule, adopted.)
- **RowsAffected>0 under the expiry predicate** — the abort fires only
  when THIS sweep's guarded UPDATE ended the claim. A live/renewed claim
  renews/holds and never reaches the deposal. Renewals and nudges never
  touch the abort.
- **Idempotent** — a re-sweep finds the row no longer a candidate (no
  second abort); a deterministic-id replay (concurrent twin writer) is
  detected in `deposeTx` (recordEventTx's ON-CONFLICT no-op) and delivers
  nothing; the aborter itself is abort-idempotent (an already-stopped
  session is a harmless no-op).
- **Names the OLD holder by captured identity** — never a re-read of the
  row, which by delivery time may already name a fresh claimant (fresh
  sessions are spawner-minted per claim, R9 — the captured id can never
  be the new holder).

### What deliberately does NOT abort

Worker-initiated claim endings — the throttle self-report (the worker is
alive and exiting by its own action), the →in_review forward move and the
verdict settle (the writer's own successful write proves it alive), the
bounce mint (the reviewer superseded its own claim), rearm of a failed
row (claim already dead), `exitPendingReclaim` (ALREADY aborts via
`nudge.abortAssignee`). Platform-initiated endings abort; self-initiated
endings don't need to. The MANAGER-initiated class is itemized, not
umbrella'd: the S5 depose (`board_depose_story`, depose.go) ends a lapsed
claim with NO abort BY DESIGN — it notifies through the DEPOSED
turn-boundary directive (durable, delivered at the old holder's next
turn boundary) rather than cutting the in-flight generation, exactly the
HALT/RESUME family's semantics (rows.go: "a halt finishes the thought,
then stops; it is NOT an abort"); delete remains its own aborting path
(WorkerAborter, delete.go).

## §3 Transport (criterion 3)

Production rides the existing `WorkerAborter` seam — `newBoardAborter`
(api/internal/app/board_worker_comms.go): phrase-resolve then the V1
session abort POST. It was ALREADY installed on the reconciler (spawnOpts
feeds both the service and `NewReconciler`, app.go) — no wiring change
needed, only the call. NO dependency on the S4 bus (or any bus): the
v1-fallback requirement holds by construction; pinned by the nil-seam
degradation arm (S8-4: a reconciler with NO aborter still reclaims
byte-for-byte, writes no audit row).

## §4 Tests (pkg/board/reclaim_abort_pins_test.go, PG integration)

All positive pins born-RED (verified by reverting reconciler.go+ids.go:
S8-1/2/5 fail without the feature; S8-3/4 are guard pins, green on
absence, red only on over-abort):

- **S8-1** `TestPin_S8_1_ReclaimAbortsDeposedSession` — dead-evidence
  reclaim: exactly one abort naming the OLD session; AT ABORT TIME the
  row is already backlog with the token gone (post-commit ordering,
  observed from inside the abort hook); the audit triple (session /
  reclaim pointer that RESOLVES to the reclaim event / timestamp);
  duplicate sweep idempotent; a fresh epoch's lapse aborts the FRESH
  holder (unique-mint spawner — the suite default reuses task-keyed ids,
  which cannot discriminate holders).
- **S8-2** `TestPin_S8_2_WedgeVerdictAbortsDeposedSession` — the verdict
  path; the audit pointer names the WEDGE event; a nudged (still-claimed)
  row aborts nobody.
- **S8-3** `TestPin_S8_3_LiveClaimNeverAborted` — three arms: moving
  worker across 3 expiries, heartbeat-response renewal, and
  nudged-but-undecided: zero aborts, zero audit rows, at every rung.
- **S8-4** `TestPin_S8_4_NoSeamStillReclaims` — nil-seam degradation.
- **S8-5** `TestPin_S8_5_PersonaLapseAbortsReviewer` — the in_review
  twin: the REVIEWER session is aborted (never the long-gone
  implementer), audit pointer resolves to the persona lapse's reclaim
  event.

## §5 Verification

- `go test -tags=integration ./pkg/board/` — full PG suite green (42.4s),
  including every pre-existing lease pin (1–12) and the persona suites
  (the new aborts ride their sweeps without disturbing a single count).
- `go build ./...`; `go vet` (incl. `-tags=integration` on pkg/board);
  `make fmt-check` green; `golangci-lint run ./pkg/board/...` 0 issues;
  `-short ./api/internal/app ./api/internal/handlers ./pkg/mcp` green.
- Local PG for the suite: the pod's shared instance at
  `127.0.0.1:5433/llmsafespaces_test` (migrated schema).

## §6 Interplay (the epic's map)

- **S5 (DEPOSED)** is the orchestrator-initiated salvage handoff; THIS is
  the platform-automatic stop. Together: reclaim → old worker verifiably
  stopped (S8) + new worker inherits the salvage pointer (S5).
- **S7** (the observation trail) consumes the `reclaim_abort` events:
  which session, when, which reclaim.
- The abort is belt-and-suspenders on top of expiry + the 409
  arbitration: those remain the authority; this makes the stop enforced
  rather than assumed.

## §7 Review round 1 (REQUEST CHANGES on c5afc0013) — round 2

Two blocking findings, both addressed:

**Finding 1 (tests gate)** — the persona config-removed arm's deposal
had no pin. → `TestPin_S8_5b_PersonaConfigClearedAbortsReviewer`: the
reviewer claim mints, the config is REMOVED mid-flight (the project
override set to the empty map — the {}-owns-the-mapping semantics), the
lapse takes the persona_cleared branch, and the pin asserts the abort +
the audit pointer resolving to the config-cleared reclaim. Verified
born-RED against exactly the indicted mutation (`ok = false` on that
branch's deposeTx result reddens S8-5b and nothing else).

**Finding 2 (false invariant)** — "EVERY reconciler pass that
definitively ends a claim aborts" was falsified by RC2 drift-done,
closed-unmerged re-entry, and completeReviewTasks. The invariant is now
TRUE for every PLATFORM-initiated ending (the wiring, not the wording):

- **RC2 drift-done** (merged PR + criteria met): the in_review row's
  live claim ends by external truth — the reviewer deposed on the
  pre-write task snapshot, aborted post-commit; the settle's
  anchored-review depositions ride the same collection.
- **RC2 closed-unmerged re-entry**: the fresh mint supersedes the
  in_review claim — the OLD reviewer deposed on the PRE-mint snapshot,
  aborted post-commit BEFORE the fresh spawn.
- **completeReviewTask** (the #1832 settle, both call sites — the
  done-settle and the drift-done settle): an anchored review task
  holding a live claim is deposed by its SUBJECT's completion —
  platform-initiated, not the reviewer's own write. completeReviewTasks
  now accumulates into a settleOut collector (events + pokes + deposed)
  threaded to the commit owner: the done-settle rides the post-commit
  nudge (new `deposed` field, fired before the spawn arms), the
  drift-done delivers directly.
- `deposeTaskTx` — the Task-shaped twin of deposeTx: gated on a LIVE
  claim (claim_token non-empty — an unclaimed row's assignee is a corpse
  reference, not a deposable holder), episode keyed on the row's own
  lease expiry (claim-token fallback for the degenerate lease-less
  claim).

The honest EXCLUSION list (unchanged, now precise): worker/HUMAN-initiated
endings never abort — the throttle self-report, the forward moves and
the reviewer's own verdict (the writer's own successful write proves it
alive), the bounce mint, rearm of claim-less failed rows, and
manager-initiated stage moves — ITEMIZED: the S5 depose path
(`board_depose_story`) ends a lapsed claim with no abort BY EXPLICIT
DESIGN (the DEPOSED directive is its notifying seam — turn-boundary,
like HALT; never an abort, depose.go's own header), while delete remains
its own aborting path (delete.go's post-commit WorkerAborter).
S8 is the platform-AUTOMATIC stop for platform-initiated claim endings;
S5 is the manager's directive lever — the designed pair, not an omission.

**Non-blocking gaps, also addressed** (S8-6, S8-7):
- the N>1 batch leg — one sweep deposing both holders aborts both
  (ElementsMatch — the batch is concurrent, order-free);
- the aborter-error branch — a refusing aborter (dead pod) degrades to
  the warn; the reclaim, the audit row, and the sweep all stand;
- the rollback-guard negative pin — a new `rc1.precommit` failpoint
  faults between the deposal recording and the commit: NO abort, NO
  events, the row untouched; the next sweep converges with exactly one
  abort (the post-commit-only guard, made mechanical).

Rebased onto main (1a2819a2f) — S5's lease-event observation plane and
S4's event projections landed in the same hunks; both kept (the emit
loops and the aborts are independent post-commit effects).

§8 pins: S8-1..S8-10 (S8-5 split into 5/5b). Full pkg/board PG suite
green post-round-2 (47–63s); build; make fmt-check; golangci-lint 0;
mutation checks: deposeTaskTx-neuter reddens 8/9/10; the config-removed
`ok = false` reddens 5b.

## §9 Review round 3 (blocker: the drift-done capture point) — round 4

**The finding**: the drift-done deposal asserted an OUT-of-transaction
snapshot's identity while the done UPDATE carried only the stage
predicate — a claim replaced in the read→write window (the drift
consult itself) would have the deposal name the OLD holder for a claim
the row no longer held.

**The fix (the reviewer's option a, applied to BOTH RC2 sites)**:
- drift-done UPDATE gains a claim-identity predicate: the exact
  snapshot token when the snapshot held a live claim, `claim_token IS
  NULL` when it held none. A raced re-claim/bounce misses
  (RowsAffected=0): this sweep converges nothing, deposes nobody, and
  the next sweep's FRESH snapshot converges (the real racing writer —
  a verdict bounce — leaves a move_stage event, so the event-fed RC2
  scan re-sees the row).
- the closed-unmerged re-entry mint gains the same predicate on BOTH of
  its arms (round 4 closed the gap: the exact snapshot token when the
  snapshot held a live claim, `claim_token IS NULL` when it held none —
  drift-done's discipline verbatim), and its post-commit spawn now gates
  on `affected` — a miss must not spawn a phantom worker for a token
  that never landed (the guarded stamp would abort it as stillborn).
  The NO-IDENTITY backlog landing (the `else` arm) stays stage-only BY
  #1946's pinned design, NOT an omission: its target class is the
  zombie-token row (claim held, assignee gone) whose DESIGNED landing
  KEEPS the token (the 1946 pin's explicit retention semantics — the
  round-4 reviewer's "unreachable today" analysis missed this one
  reachable, pinned shape); no live-claim race survives it (every claim
  mint moves the stage, so the stage predicate is the live-claim guard
  there), and S8 needs no arm on it — `deposeTaskTx` is assignee-gated,
  so no session is abortable on that branch.
- completeReviewTask needs no guard: its candidates are read INSIDE the
  caller's transaction under FOR UPDATE (reviewCandidates) — the
  snapshot IS the capture point there. The RC1/persona passes read
  under the lock or behind the expiry predicate — capture-point by
  construction (why the review named only RC2).

**Pins (born-RED verified by removing the predicate → S8-11 red)**:
- S8-11 drift-done raced: the s8RacingDrift fixture lands a fresh claim
  mid-sweep (the drift consult is the read→write window,
  deterministically) — sweep 1 converges NOTHING, deposes nobody, no
  events; sweep 2 (fresh snapshot + the racing writer's move_stage
  event re-feeding the scan) converges and deposes the claim the row
  ACTUALLY holds (`sess-raced`, never the stale reviewer).
- S8-12 the re-entry twin: same race; additionally no phantom spawn on
  the miss (spawn count frozen), and sweep 2's convergence spawns the
  fresh worker exactly once.

Gates: full pkg/board PG suite green (53s); build; make fmt-check;
golangci-lint 0.

## §10 Review round 4 — the rebase onto the 0073 partition + both residual findings

**The rebase** (main moved ~1.9k lines in pkg/board since the cut: the
0073 v2/v3 victim partition, the #2128 due-mark belt, the #2129
post-commit nudge pass, the wrap-up mint drain, the suspension and
channel-down freezes):

- **reconciler.go's S8 helpers landed positionally** — main grew
  `decideVictimV2` exactly where the helpers sat; the resolution keeps
  both (the helpers, the deposal wiring, and the partition's decision
  graph are disjoint).
- **review.go is a real union**: main threaded a `*nudge` through the
  settle (a wrap-up minted by the drift-done drain rides its spawn
  post-commit), this PR threaded a `*settleOut` (events + pokes +
  deposed claimants). The merged signatures carry BOTH
  (`completeReviewTasks(ctx, tx, subject, evidence, visited, n, out)`);
  the stage.go doneCascade appends `settle.*` into the nudge (which
  fires `abortDeposedWorkers(n.deposed)` before its spawn arms, stage.go
  §S8), and the drift-done path fires the wrap nudge then its own
  subject/settle aborts post-commit.
- **The re-entry mint's UPDATE unions** main's column resets
  (`busy_renews=0, no_advance_renews=0, wait_on=NULL, wait_reason=NULL`)
  under the round-3 claim predicate.

**The partition re-derivation** (the relevance audit's ask): the
claim-ending arms are the SHARED write half — `case ladderWedge` and
the fall-through wall-clock reclaim — and BOTH v2 and v3 decisions
funnel into them (`decideVictimV3`'s `v3DecideReclaim`/
`v3DecideWedge` set the same decision kinds the arms dispatch on);
`applyLadderEscalateTx` parks the row WITH the claim held (no abort
there by design — the escalation is not a claim ending); renew/defer/
nudge end nothing. The S8 deposal rides the two arms wherever the
graph partitions. **Pin S8-13** (new, this round) drives the v3 graph
end-to-end: the coverage gate armed (`LadderV3=true` + a fresh channel
beat) and a DEAD authority row for the holder → `v3DecideReclaim` →
the shared arm → abort POST-COMMIT (row already backlog at abort
time), the audit triple resolves, a duplicate sweep is an idempotent
no-op. Mutation-verified BOTH ways: `LadderV3=false` reddens it (the
v2 graph takes the nudge path, no reclaim lands — the pin genuinely
exercises the v3 consult) and the reclaim arm's deposeTx-neuter
reddens it alongside S8-1 (the abort is the pin's subject).

**Finding 1 (the tokenless arms)**: the MINT's tokenless arm gains
`claim_token IS NULL` (drift-done's discipline — §9 updated above).
The no-identity BACKLOG landing stays stage-only BY #1946's pinned
design: the landing's target class (zombie token, no assignee) KEEPS
its token — the 1946 pin `TestCriteriaMet_1946_ClosedUnmergedDriftClearsProvenance` branch 2 is exactly the reachable shape the round-4
"unreachable today" analysis missed, and the literal NULL arm breaks
it (verified: the predicate refusal reddens that pin). The record now
states the asymmetry and its reason instead of asserting a predicate
the code must not have.

**Finding 2 (the S5-depose itemization)**: §2 and §7 now itemize the
S5 depose path in the exclusion list — the DEPOSED directive
(turn-boundary, the HALT/RESUME family) is its notifying seam, never
an abort; delete stays its own aborting path.

Gates: full pkg/board PG integration suite green (17.1s, all 14 S8
pins incl. S8-13 + every pre-existing lease/persona/kill/1946 pin);
`go build ./...`; `make fmt-check`; go vet. Never self-merge —
iterating with the AI reviewer until APPROVED.

## §11 Review round 5 — the inventory gap: the nudge-delivery-failure fallback

**The finding** (the round-5 reviewer's, a genuine gap every prior
inventory pass missed — the site predates this PR, present at
merge-base): `reclaimFailedNudgeTx` (reconciler.go, the
`deliverLadderNudges` fallback when the sentinel POST itself fails) is
a platform-initiated claim ending — the guarded UPDATE clears the
claim, lands the row backlog with the #1813 overlay, and writes the
`reclaim` event (reason `nudge_delivery_failed`) — and it wired NO
deposal. A transient 5xx/timeout on the sentinel (agentd mid-restart)
can belong to an alive-but-slow worker — the incident's exact shape —
and "believed undeliverable" was recorded exactly as the wedge
verdict's "believed silent" had been: no abort, no `reclaim_abort` row.

**The fix**: `deposeTx` now rides the fallback's transaction after the
reclaim event is recorded (the audit row's pointer resolves to the
fallback's own `reconciler:reclaim:<task>:<episode>` deterministic id),
the delivery fires POST-COMMIT after `commitPublishing` (the
`fpNudgeReclaimCommit` failpoint sits between: a faulted commit rolls
the deposal back with everything else — the rollback guard holds,
aborting nobody), and the abort names the victim scan's captured
identity (`pn.v.assignee`, guard (d)). `abortDeposed` gained the
zero-entry guard (a no-identity fallback delivers nothing — the same
honest degradation as every other arm).

**Pin S8-14** (born-RED verified — the deposal-sink mutation reddens
it, expected 1 abort / actual 0): an observed-quiet live session whose
sentinel delivery fails → exactly ONE abort of the pre-lapse holder,
POST-COMMIT (the row is already backlog at abort time), the audit
triple resolves to the fallback's reclaim event, and a re-sweep of the
backlog row is an idempotent no-op.

Gates: full pkg/board PG integration suite green, `go build ./...`,
`go vet`, `make fmt-check`. Never self-merge — iterating with the AI
reviewer until APPROVED.

## §12 The second rebase (#2203's wedge-arm user-wait guards)

Main moved again under the APPROVED head (the #2203 lane: the wedge
arm respects declared user-waits — four write-belt guards + the
reserved wait prefix). Rebased (positional CHANGELOG/COORDINATE
conflicts only; reconciler.go auto-merged). The composition is the
designed one: the #2203 guards sit at the DECISION/scan level — a row
holding a declared wait never reaches the wedge verdict, so no S8
deposal fires for it (the wait holds the claim; nothing ends); a
non-waiting row wedges exactly as before and its deposal rides the
verdict transaction unchanged. Verified: the full pkg/board PG suite
green on the second rebase — all 15 S8 pins AND #2203's wait-freeze
pin family (the two features' pins compose).
