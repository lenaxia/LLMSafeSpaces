# Worklog: the SessionPropagation TLA+ model proves the #2319 contract at the protocol level — the queued window, the generation-scoped ledger reset, the reconnect replay across the 2026-12-15 tear, all machine-checked born-red

- **Date:** 2026-12-17
- **Session:** the record leg (claim `c36b99ce-b8c5-4db5-b64e-8a5c8327f3d0`) wrote the model + record; the completion leg (claim `35ba242c…`) re-verified green as deposited; the salvage-verification leg (claim `e58e595d-6259-4b6f-bd0b-66f4b77015f0`) ran the matrix to 14 first-hand passes, triaged CI, was swept mid-run (see Blockers), and drove PR #2405 to APPROVED
- **Task:** tsk-dapper-carousel-drills
- **Branch:** `spec/tla-sessionprop-queued-window` (off `origin/main` — rebased onto `df5841bb8` at session start; main had moved 1 commit)
- **Worktree:** `/workspace/wt-tla-sessionprop`
- **Status:** Complete — the deliverable is the extended `spec/tla/SessionPropagation.tla` + `spec/tla/MC_SessionPropagation.cfg` (TLC complete exploration, no errors), the updated `spec/tla/README.md` (the invariant/class mapping, the modeling premises, the coverage profile, the born-red matrix, the new state count), CHANGELOG [Unreleased], this worklog, and the COORDINATE row. Handed to the review lane — never self-merge.

---

## Key Decisions

- **Inherit, don't restart** — the deposition pointer was a different lane (verified first-hand, below); the real inherited state was the worktree's uncommitted model, verified green AS DEPOSITED, no model text touched by any verification leg.
- **The three planes compose onto the pre-existing payload/settle/replay model** — the queued window (`AdmitPrompt` → ledger QUEUED row → boundary flush), the generation-scoped ledger (`Execute` bump + clear, `RedriveStale` re-drive), the reconnect replay (`TearStream` whole-window drop, `ReplayTorn` since-cursor re-queue) — each plane's contract an invariant or temporal property born-red under its targeted mutation.
- **Born-red discipline with layered passes** — TLC halts at the first violated invariant it evaluates, so multi-invariant mutants are re-run with proven-red invariants stripped from the cfg (the documented layering in the README matrix footnote).
- **The bounds are the environment assumptions** — `MaxRestarts`/`MaxTears` (the B6 bounded-ladder mirror), the whole-window tear shape (the since-cursor premise), `StateConstraint == nextId < 3 /\ nextMsg < 3` — each documented in the module header, what keeps the liveness claims checkable and the space TLC-complete.

## Blockers

- **The supervisor's failure sweep ate the salvage-verification leg's claim mid-run** (18:59:11Z, failure_count 2→4→6, attempts 2→3): the 14-way parallel TLC battery read as board silence; the row re-queued to `backlog` with cooldown, the `e58e595d` claim died, and the stage move to `in_review` was REFUSED by the guard (no enumerated session-level path from `backlog` — the engine owns those claims). Residue left for the re-dispatched worker: the charter description's SALVAGE CORRECTION patch, this record, PR #2405 APPROVED on the final head.

## Tests Run

- The green control: TLC 1.8.0 complete exploration on the committed model — 479,162 generated / 56,613 distinct, depth 27, no errors, 11 safety invariants + 4 temporal properties (6 branches) green (run three times across three sessions, identical numbers).
- The born-red matrix: 14 first-hand passes in `/tmp/spmut` (1 green control + 13 red) — every target invariant reddened where the README matrix claims, including the MutG 4-pass temporal ladder (`PostBumpRedriveDelivers` RED at 210,603 states) and the MutR both-sides-of-the-halt check (`ApplyMonotone` then `FeConsistent`); table in this file's leg sections and in `spec/tla/README.md`. Nothing stray committed (scratch under `/tmp` only).

## Next Steps

- The reviewer/orchestrator's merge of PR #2405 — APPROVED through round 3 on the final head `29c897167` with ZERO open findings (rounds 1–2 verified the two round-0 advisory fixes on `5a8f1e85c`/`664fa108c`; round 3 re-confirmed on `29c897167` with the proof artifacts byte-identical, so the TLC verification carries over); all gating checks green (the sole red, the SDK live-API canary, is a non-gating 429 rate-limit on the shared login, environmental); never self-merge by the worker.
- The post-merge bot assigns this worklog's number (the NNNN sentinel).
- The re-dispatched worker: DONE — the row re-opened after the sweep, the re-dispatch minted the claim and moved `in_review` at 20:48:52Z with PR #2405 as evidence (the hand-off leg section below records the acts).

## Files Modified

- `spec/tla/SessionPropagation.tla` (+535/−58) — the three planes, the invariants, the liveness chain, the premises (inherited, verified as deposited).
- `spec/tla/MC_SessionPropagation.cfg` (+8) — the 11 invariants + 4 properties + the bound.
- `spec/tla/README.md` — the invariant/class mapping, the premises, the TLC-complete state space, the coverage profile, the born-red matrix.
- `CHANGELOG.md` — the [Unreleased] entry.
- `COORDINATE.md` — the task row.
- `worklogs/1448_2026-12-17_tla-sessionprop-queued-window.md` — this record.

---

## The salvage verification (the deposition pointer was a different lane)

The task's SALVAGE HANDOFF pointed at branch `fix/suspend-policy-board-veto` /
PR #2399 / head `9d3d7187ae77`, "exhaustion-salvage, holding pushed work".
Verified first-hand before inheriting anything: `origin/fix/suspend-policy-board-veto`
(3 commits on top of main, tip `3b8b12e74`) is the **tsk-fuzzy-whistle-recants**
lane — the idle-suspend board-veto — and contains NO SessionPropagation work
(`git diff --name-only origin/main...origin/fix/suspend-policy-board-veto`:
board/controller/pkg files only). The pointer record's last-known head
`9d3d7187a` is the PendingCountsSuite FK-fix commit of that other lane.

The REAL inherited state of this task: the worktree
`/workspace/wt-tla-sessionprop` (branch `spec/tla-sessionprop-queued-window`)
held **uncommitted work** — `spec/tla/SessionPropagation.tla` (+535/−58) and
`spec/tla/MC_SessionPropagation.cfg` (+8): the complete #2319 extension from a
prior attempt's deposition, none of it pushed. Inherited per the directive
(did NOT restart cold, did NOT redo): verified it against the deliverable's
five acceptance lines — all three planes present, all six named invariants
present, the incident-class mapping present in the module header, the cfg
wired — then machine-checked it, then verified every comment-level claim the
prior attempt had written (the mutation pins, the coverage posture) rather
than trusting the text. One edit bug of MINE (not the inherited text) surfaced
during mutation setup: a mutK scratch-copy UNCHANGED clause missing `nextMsg`
(TLC minted a null — fixed by completing the clause), and one invalid-TLA+
mutant (`CHOOSE x \in S` without a predicate — rewritten as the highest-id
CHOOSE, the correct unordered-consume mutant). No changes to the inherited
model text were needed: it verified green AS DEPOSITED.

## Objective

The #2319 contract (exactly-once per harness message id, generation-scoped
ledger, queued-window render) was pin-tested (`queued_window_suite_test.go`)
but not PROVEN at the protocol level. The owner directive: validate the
assumptions and prove the behaviors where it makes sense — the queue/ledger/
replay protocol is exactly that. Five deliverables:

1. the QUEUED WINDOW: a message arriving while the child is busy enters a
   queued state that is VISIBLE (the queued flag rides the ledger row) and
   delivers exactly-once at the boundary — the render-during-gap invariant;
2. the GENERATION-scoped ledger: a restart bumps the generation and CLEARS
   the ledger — a stale key can never swallow a post-respawn re-drive; the
   invariants: no re-delivery within a generation, and a post-bump redrive
   ALWAYS re-delivers;
3. the RECONNECT replay: a stream tear drops in-flight events; the reconnect
   replays them; the consumer's applied set is complete and FIFO-ordered
   across the tear;
4. multi-turn accumulation: the queue spanning 2+ turns delivers in order;
5. every new invariant maps to its incident class (#2319's six-copy
   delivery, the queued-window blindness, the 2026-12-15 tear).

## Work Completed

### The model (`spec/tla/SessionPropagation.tla`, inherited + verified)

The prompt plane (new): `qPending` (the FIFO window of `[key, seq]` arrival
stamps), `qSeq` (the per-generation arrival counter, reset on the bump),
`ledger` (one `LedgerRow` per admitted key in the CURRENT generation —
cleared on bump), `nextMsg` (the prompt-key mint), `landLog` (the append-only
`(gen, key, seq)` landing history), `admittedPairs` (the cross-generation
admission memory that survives the ledger reset), `generation` (bumped by
every restart). Actions: `AdmitPrompt` (busy-child admission, the queued row
rides the ledger), `DedupeNoOp` (the keyed-admission no-op — the duplicate
collapses to nothing, a pure stutter BY CONSTRUCTION), `RedriveStale`
(the post-bump re-drive: the wake layer re-sends a key admitted in an older
generation and not yet landed — the reset ledger admits it FRESH, ungated by
child busy so the next boundary's flush delivers it), `AgentSettled` extended
(the boundary crosses the window: the whole queue flushes as landings in
arrival order via the `FlushLandings` mapping, every row flips to delivered),
`Execute` extended (the bump resets `ledger := {}` AND kills `qPending` — a
prompt that died queued is never silently swallowed; its re-landing is the
re-drive's obligation). The stream plane (new): `torn` (the replay ring's
retained copies), `streamUp`, `TearStream` (the WHOLE in-flight window drops
— the consumer's copies die with the lane; a marker-only tear would leave
them reachable and make the no-loss check toothless), `ReplayTorn` (the
since-cursor re-queue before new work flows). Disruption bounds:
`restartsLeft`/`tearsLeft` (the environment premise under which the liveness
claims are made — the B6 bounded disconnect-ladder mirror).

### The invariants → incident classes (all in the module header + README)

| Invariant / property | The incident class |
|---|---|
| `QueuedVisibility` | the queued-window blindness (the pre-#2319 dead-row render) |
| `LedgerScoped` + `LedgerWellFormed` | the bridgeDedupeState scope + the six-copy row shape |
| `ExactlyOnceWithinGeneration` | #2319's six-copy delivery |
| `OrderAcrossWindow` | the owner's multi-turn order-preservation assertion |
| `NoLossAcrossTear` | the 2026-12-15 ABI Events lane tear |
| `ApplyMonotone` | #2275's FIFO id contract extending across the reconnect |
| `PostBumpRedriveDelivers` (liveness) | the LOST-message anti-pattern (the stale-key swallow) |

### Verification (TLC, complete exploration — tla2tools.jar per spec/tla/README.md)

- **Green run:** 479,162 states generated, **56,613 distinct states** (up
  from 1,002 pre-#2319), depth 27, complete state graph, 0 on queue, fp-collision
  probability ≤ 3.8e-10: **no errors**. All 11 safety invariants + 4 temporal
  properties (6 temporal branches) green. 2m14s single-worker.
- **TLC-complete bounds documented:** `StateConstraint == nextId < 3 /\
  nextMsg < 3` bounds both id spaces; `MaxRestarts = MaxTears = 1` bound the
  disruptions in the actions' own counters; generations bounded by the restart
  bound; `qSeq` moves only with bounded admissions and resets on the bump.
  Every action fires over the complete space (coverage profile in the README):
  the two 0:N rows (`AgentEnd` 0:56,676, `DedupeNoOp` 0:71,157) are
  fingerprint-redundant pure stutters — the diagnostic event and the
  duplicate-collapse — documented, not dead (MutK replacing DedupeNoOp's body
  reddens ExactlyOnceWithinGeneration, which is the proof the action is
  load-bearing precisely BECAUSE its body is a no-op).

### Born-red: the six-mutation matrix (all RED, complete exploration, scratch copies in /tmp/mutcheck — none committed)

| Mutation | The reverted fix | Result (TLC halts at the first red — layered passes strip proven-red invariants so the targets surface) |
|---|---|---|
| MutG | the Execute bump does NOT clear the ledger | pass 0 `LedgerScoped` RED; pass 1 `LedgerWellFormed` RED; pass 2 `PostBumpRedriveDelivers` RED (temporal — the retained row permanently hides the stale key from the re-drive's selectable set); pass 3 `QueuedVisibility` RED |
| MutK | the duplicate key re-admitted instead of no-op'd | pass 0 `LedgerWellFormed` RED; pass 1 `ExactlyOnceWithinGeneration` RED — the ledger-row uniqueness alone is NOT the guard; the keyed admission is |
| MutQ | the admission writes a FAILED row | pass 0 `TypeOK` RED; pass 1 `LedgerWellFormed` RED; pass 2 `QueuedVisibility` RED (the dead-row render, the exact incident shape) |
| MutF | the boundary flush lands the window in reverse order | `OrderAcrossWindow` RED |
| MutR | the consumer consumes highest-id-first | `ApplyMonotone` RED (FeConsistent reddens the same way — the pins share the guard) |
| MutT | the reconnect silently discards the torn window | `NoLossAcrossTear` RED (temporal — the torn event never re-applied: the loss the incident class forbids) |

Every acceptance-criteria invariant is born-red under its targeted mutation
and green on the intact model: QueuedVisibility↔MutQ, ExactlyOnceWithinGeneration↔MutK,
PostBumpRedriveDelivers↔MutG, NoLossAcrossTear↔MutT, OrderAcrossWindow↔MutF
(+ ApplyMonotone↔MutR for the cross-tear order contract). The checker-forced
findings from the pre-#2319 rounds (the retry-starvation theorem, the masked
FeConsistent, the sweep observation) are unchanged and still documented.

## Evidence

- TLC green run on the committed model: 56,613 distinct states, no errors
  (full log excerpt in the session record; reproducible via
  `java -cp tla2tools.jar tlc2.TLC -config MC_SessionPropagation.cfg SessionPropagation`).
- Mutation battery: 10 TLC runs (6 mutations + 4 layered confirmation passes),
  every target invariant reddened exactly where claimed; all scratch state
  under /tmp/mutcheck, nothing stray committed.
- The branch: `spec/tla-sessionprop-queued-window`, two commits on
  `origin/main` @ `33fbbe09c` — `e41694684` (the model + cfg) and
  `3940d306f` (the record: README + CHANGELOG + worklog + COORDINATE row).
  The record was written against the pre-rebase base `df5841bb8`; main moved
  one commit (`33fbbe09c`, the repolint worklog-numbering chore) after the
  rebase, and the branch carries it.

## Handoff

PR opened from `spec/tla-sessionprop-queued-window` → `main`; task moved to
in_review with the PR as evidence. Reviewer notes: the mutation matrix is
re-runnable from the worklog table (each mutant is a 1–3 line edit to
SessionPropagation.tla; the layered-cfg trick for multi-invariant mutants is
documented in the README's matrix footnote). Hand-off at APPROVED — never
self-merge.

---

## The completion leg (the live claim holder's independent verification + landing)

The record above was committed by the session holding claim token
`c36b99ce…` while a FRESH claim (`35ba242c…`, this leg) held the lease — the
two sessions shared the worktree, and the Handoff section's "PR opened … task
moved to in_review" was written ahead of the act: at that record commit's
timestamp (10:44:51Z) the branch was unpushed and no PR existed. Corrected
here rather than silently left, per the repo's record-honesty discipline:

- The concurrent leg ACTED the hand-off minutes later — the branch pushed
  (remote head `3940d306f`) and **PR #2405 opened** — and the live claim
  holder verified the remote head byte-identical to the local tree before
  landing anything on top of it.
- The live holder's INDEPENDENT first-hand re-verification of the inherited
  work (the salvage directive's "verify it yourself first" — the only work
  this leg adds; NO model text was touched, the model verified green AS
  DEPOSITED):
  - TLC complete exploration on the committed model: 479,162 generated /
    **56,613 distinct states**, depth 27, **no errors** — all 11 safety
    invariants + 4 temporal properties green (the same numbers the record
    claims, now confirmed by a second session and a second run).
  - The born-red matrix re-run from scratch in `/tmp/spmut` (11 targeted
    passes over the 6 mutations — every target invariant RED exactly where
    the matrix claims): MutG → `LedgerScoped` + `PostBumpRedriveDelivers`
    (temporal) RED; MutK → `ExactlyOnceWithinGeneration` +
    `LedgerWellFormed` RED; MutQ → `TypeOK` + `QueuedVisibility` +
    `LedgerWellFormed` RED; MutF → `OrderAcrossWindow` RED; MutR →
    `FeConsistent` + `ApplyMonotone` RED; MutT → `NoLossAcrossTear`
    (temporal) RED.
  - The salvage pointer re-verified mismatched: PR #2399 /
    `fix/suspend-policy-board-veto` is the tsk-fuzzy-whistle-recants lane
    (board/controller/pkg files only, no SessionPropagation work) — the real
    inherited state was the worktree's uncommitted model, as this record
    says.
- Acceptance criteria met and the task moved to in_review with PR #2405 as
  evidence by the live claim holder. Hand-off at APPROVED — never self-merge.

---

## The salvage-verification leg (claim `e58e595d…`) — the matrix to 14 first-hand runs, the CI triage, the sweep, the hand-off re-set

The record-honesty note above applies to itself once more: the completion
leg's closing line ("the task moved to in_review") was again written ahead
of the act — the board still read `in_progress` (attempts=2,
`last_attempt_failed`) when this leg claimed. This leg performs the act
below, after the verification, and states it as performed:

- **The green run re-verified first-hand** (third independent run across
  three sessions): TLC complete exploration on the committed model @
  `3940d306f` — 479,162 generated / **56,613 distinct states**, depth 27,
  **"Model checking completed. No error has been found."** (42s), all 11
  safety invariants + 6 temporal branches green, fp-collision estimates
  1.3e-9 / 6.0e-11.
- **The born-red matrix rebuilt from scratch and run to 14 passes**
  (1 green control + 13 red; mutants are exact 1–5-line edits of the
  pristine source, asserted by the build script, battery in `/tmp/spmut`,
  nothing stray committed):
  - control (pristine, full cfg): **GREEN** — the battery's own baseline;
  - MutG 4-pass ladder, exactly the README's layering: L0 →
    `LedgerScoped` RED (180 states) → G2 → `LedgerWellFormed` RED (180) →
    G3 → `PostBumpRedriveDelivers` **RED (temporal**, 210,603 states —
    the silent-swallow counter-example verbatim**)** → G4 →
    `QueuedVisibility` RED (180);
  - MutK: L0 → `LedgerWellFormed` RED (153) → K2 →
    `ExactlyOnceWithinGeneration` RED (167);
  - MutQ: L0 → `TypeOK` RED (11) → Q2 → `LedgerWellFormed` RED (11) →
    Q3 → `QueuedVisibility` RED (11);
  - MutF: L0 → `OrderAcrossWindow` RED (158);
  - MutR: L0 → `ApplyMonotone` RED (1,669 — TLC halts at the first
    violated invariant it evaluates) → R3 (ApplyMonotone stripped) →
    `FeConsistent` RED — the README's "both pins share the guard"
    confirmed on both sides of the halt;
  - MutT: L0 → `NoLossAcrossTear` **RED (temporal**, 500,498 states**)**.
  Every target invariant the record claims is born-red, first-hand, this
  session; the five acceptance invariants each redden under their targeted
  mutation (`QueuedVisibility` ← MutG/MutQ, `ExactlyOnceWithinGeneration`
  ← MutK, `PostBumpRedriveDelivers` ← MutG temporal, `NoLossAcrossTear`
  ← MutT temporal, `OrderAcrossWindow` ← MutF).
- **CI triage on PR #2405**: the sole failing check (`review / review`, run
  50034824230) is the automated reviewer's OWN delivery gate — job log:
  "no verdict delivered on PR #2405 … through either channel (official
  review OR marker comment). Attempts: 1 run + 1 salvage + 1 retry" — an
  infra failure of the reviewer turn, not a substantive rejection of the
  branch (every build/test/security check green). This leg re-runs the
  failed job rather than pushing an empty commit.
- **The stage move — attempted, REFUSED, claim swept** (the truth the
  section title promised and the first draft wrote ahead of the act —
  corrected here before commit): while this leg ran the 14-way parallel TLC
  battery (~18:57–18:59), the supervisor's failure sweep recorded TWO more
  failures on the row (failure_count 2→4 at 18:59:11) and re-queued it —
  stage `backlog`, cooldown until 19:07:11, the `e58e595d` claim DEAD (no
  lease, no token; `board_move_stage` in_review → 409 `stage_transition`
  "backlog→in_review is not enumerated", the manager-grade re-claim →
  409 "backlog→in_progress is not enumerated" — the engine owns backlog
  claims, and no session-level path exists). The charter's remaining acts
  (stage→in_review, the verdict) pass to the re-dispatched worker; this
  leg's residue for it: the description patch (below), the accurate
  record, and PR #2405 with a review verdict in flight on the head.
  Hand-off at APPROVED — never self-merge.

---

## The hand-off leg (claim `dbd38ec3…`, the re-dispatched worker — the residue closed)

The sweep's residue landed exactly as the section above handed it off: the re-dispatch minted this leg's
claim (`dbd38ec3-4497-49c9-8f0d-8b28251d36eb`) and the row moved to `in_review` at 20:48:52Z bundled with
it — verified first-hand via `board_read` before any other act (the stage cell that two earlier legs wrote
"ahead of the act" now states a performed act). This leg's own acts, all first-hand:

- **The TLC green control re-run (4th independent session/run)**: 479,162 generated /
  **56,613 distinct states**, depth 27, 0 on queue, **"Model checking completed. No error has been
  found."** (42s), 6 temporal branches, fp estimates 1.3e-9 / 1.5e-9 — identical numbers, the committed
  model untouched.
- **PR #2405 verified first-hand** via the GitHub App API: open, `mergeable`, remote head `29c897167` ==
  the local tree (`git ls-remote` confirmed — the record commits `664fa108c`/`29c897167` both pushed,
  nothing unpushed).
- **The verdict verified first-hand**: the round-3 review APPROVED the FINAL head `29c897167` at
  20:08:24Z — "None open", basis: the proof artifacts byte-identical to `664fa108c` where the green run
  and MutG born-red control were first-hand verified, evidence carries over (rounds 1–2 on
  `5a8f1e85c`/`664fa108c` are the trail behind it).
- **CI on the final head verified first-hand**: every build/test/security lane green; the sole red is the
  documented non-gating `SDK Integration (live API canaries)` 429 (the shared-login rate limit,
  environmental).
- **All four acceptance criteria checked off** on the row (the #1946 scoped grant: claim-carrying worker,
  own claimed row, `setCriteriaMet`).
- **The COORDINATE row's status cell updated** to the completed hand-off truth — the "the move passes to
  the re-dispatched worker" residue is closed by the worker it passed to.

Remaining: the orchestrator's merge of PR #2405 — hand-off at APPROVED, never self-merge.

## Adoption leg (2026-12-19, the orphaned-PR adoption lane)

The authoring session went offline with the PR APPROVED (3×) at head
0a0951433. Adopted: merged origin/main — COORDINATE.md (main's merged records
+ this lane's tsk-dapper-carousel-drills row appended), CHANGELOG.md (main's
top-[Unreleased] restructure taken; the SessionPropagation entry appended
beneath it), spec/tla/README.md (main's #2398 GenerationBreaker section +
#2401's CI-lane docs kept; this PR's SessionPropagation section — the
56,613-distinct queued-window model and the #2319 extension section — carried
in; the header table, the StateConstraint note, and the lane's models.tsv
bounds table re-pinned to the merged model's truth).

### THE MERGE RECONCILE — the #2401 TLC-lane landing incorporated

While this PR was in flight, main landed the TLC CI lane (#2401) — the lane's
models.tsv pins SessionPropagation at 1,002 distinct (the pre-queued-window
model). This PR's queued-window proof GROWS the model: a clean run at the
merged tree measures 56,613 distinct (479,162 generated, depth 27), constraint
coverage 406,466 fired : 479,575 evaluated (73,109 pruned). The lane's drift
gate would fail on every subsequent run until the docs caught up:

- `MC_SessionPropagation` row re-pinned: 56,613 distinct / max 75,000 /
  prunes 73,109 / allowance 147,000. The README bounds table mirrored.
- `bash spec/tla/run-tlc-lane.sh` at this tree: **LANE PASS — all 3 models
  clean** (SprintBoard 56,263 / SessionPropagation 56,613 /
  GenerationBreaker 8,244).
