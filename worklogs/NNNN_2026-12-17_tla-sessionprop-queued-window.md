# Worklog: the SessionPropagation TLA+ model proves the #2319 contract at the protocol level — the queued window, the generation-scoped ledger reset, the reconnect replay across the 2026-12-15 tear, all machine-checked born-red

- **Date:** 2026-12-17
- **Task:** tsk-dapper-carousel-drills (claim token c36b99ce-b8c5-4db5-b64e-8a5c8327f3d0)
- **Branch:** `spec/tla-sessionprop-queued-window` (off `origin/main` — rebased onto `df5841bb8` at session start; main had moved 1 commit)
- **Worktree:** `/workspace/wt-tla-sessionprop`
- **Status:** Complete — the deliverable is the extended `spec/tla/SessionPropagation.tla` + `spec/tla/MC_SessionPropagation.cfg` (TLC complete exploration, no errors), the updated `spec/tla/README.md` (the invariant/class mapping, the modeling premises, the coverage profile, the born-red matrix, the new state count), CHANGELOG [Unreleased], this worklog, and the COORDINATE row. Handed to the review lane — never self-merge.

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
- The branch: `spec/tla-sessionprop-queued-window`, one commit on
  `origin/main` @ `df5841bb8` — the model + cfg + README + CHANGELOG +
  worklog + COORDINATE row.

## Handoff

PR opened from `spec/tla-sessionprop-queued-window` → `main`; task moved to
in_review with the PR as evidence. Reviewer notes: the mutation matrix is
re-runnable from the worklog table (each mutant is a 1–3 line edit to
SessionPropagation.tla; the layered-cfg trick for multi-invariant mutants is
documented in the README's matrix footnote). Hand-off at APPROVED — never
self-merge.
