# Worklog: the SprintBoard TLA+ model pins the 2026-12-15 dispatch-starvation classes — the slot gate, the resume-time lease reconcile, the suspend veto, and the dispatch-vs-done impossibility, all machine-checked born-red

- **Date:** 2026-12-16
- **Task:** tsk-merry-reservoir-loses (claim token 29e5f8b1-2fc4-4704-8f7c-ff1e8ac10540)
- **Branch:** `spec/tla-sprintboard-slot-gate` (off `origin/main` @ 2a692dbaa — fetched at session start; main had not moved)
- **Worktree:** `/workspace/wt-tla-sprintboard`
- **Status:** Complete — the deliverable is the extended `spec/tla/SprintBoard.tla` + `spec/tla/MC_SprintBoard.cfg` (TLC 1.8.0, complete exploration, no errors), the updated `spec/tla/README.md` (the invariant/class mapping, the shape findings, the born-red matrix, the new state count), CHANGELOG [Unreleased], this worklog, and the COORDINATE row.

---

## Objective

The 2026-12-15 incident: an 8-hour dispatch starvation — two 24h leases from refresh-killed sessions held both slots, the dispatcher minted zero claims, and the idle-suspend heuristic then fired on the induced idleness. The fix (#2339's slot gate + the resume-reconcile story) needed a PROOF that the class is structurally impossible, not just patched. This story extends the machine-checked SprintBoard model with four deliverables:

1. the SLOT GATE: the `in_use` counter against `worker_slots`, the Claim action gated on `in_use < worker_slots`, the invariants `SlotSanity` (in_use ≤ worker_slots at every state) and `NoClaimWhenFull` (no Claim fires when full);
2. the RESUME-TIME LEASE RECONCILE: a `Resume` action that reaps leases whose holder sessions are gone BEFORE the dispatch resumes, with the starvation-freedom liveness (after any Resume with pending backlog and free slots, a Claim eventually fires, under fairness on the dispatch);
3. the SUSPEND VETO: a `Suspend` action gated on no pending non-terminal rows, with the invariant that a suspend never fires with pending work;
4. the dispatch-vs-done race impossibility: a Claim never mints on a done/failed row (#2339's fix property).

Every new invariant maps to its 2026-12-15 incident class in the module header (the established convention), and the state space stays TLC-complete with the new bound and state count documented.

## Work Completed

### The model extension (`spec/tla/SprintBoard.tla`)

- **New state:** `slotInUse` (the occupancy counter), `suspended` (the workspace is suspended — the engine is down), `suspByHeuristic` (the suspend was the engine's OWN idle-suspend heuristic — the veto's subject), `sessGone` (per-story: the holder session of the story's claim is gone — refresh-killed, the lease outlives it). New constant `WorkerSlots`.
- **The slot gate (IC-SG1):** EVERY mint (EngineClaim, Reclaim, ReviewerClaim — the reviewer mint is a spawned worker and counts against the same slots) is gated on `slotInUse < WorkerSlots` and consumes a slot; EVERY claim clear (ToReview, Approve, both Fail arms, the Tick sweep, the Resume reap) releases one. Every engine action is gated on `~suspended` (the pod is deleted; nothing moves while suspended); the work actions are additionally gated on `~sessGone[s]` (a dead holder session cannot act — the wedge rows freeze).
- **The refresh kill (the wedge premise):** `RefreshKill` is the environment's wholesale session kill — the claim (the 24h lease) SURVIVES the kill, the slot stays counted, and the expiry-based Tick sweep does not observe it. Exactly the incident's premise.
- **The suspend paths (IC-SG3):** `SuspendIdle` (the heuristic) gated on `~PendingRows` (no non-terminal row — the board-state veto); `SuspendExternal` (user pause / maintenance / node drain) has NO board-state gate — it legitimately suspends with pending work, and it is the path that makes the resume-time reconcile REACHABLE with a backlog (the veto'd heuristic can no longer produce a suspend-with-backlog state, so a wedged board escapes only through a deliberate suspend/resume cycle — exactly the production shape).
- **The resume-time lease reconcile (IC-SG2):** `Resume` reaps every `DeadLease` (a live claim whose holder session is gone) BEFORE the dispatch resumes — the reap and the unsuspend are ONE atomic step, so no post-resume state exists where the dispatch is awake over a pre-suspend dead lease.
- **The liveness (IC-SG2):** `ResumeUnstarves` — `[](suspended /\ DispatchableWork /\ SlotsUsableAfterReap => <> LiveFreshClaim)` under WF(Resume) + SF(EngineClaim) + SF(Reclaim). `DispatchableWork` is the dispatch's own surface (Ready ∨ Reclaimable — a ready backlog row or a bounced row it can re-claim); `SlotsUsableAfterReap` is "free now, or held by a dead lease the Resume will reap"; `LiveFreshClaim` (a live claim with an ALIVE holder session) is false exactly on the wedge states, so the property has teeth there (every mint births a session and resets `sessGone`; RefreshKill marks the dead ones). **SF, not WF, on the dispatch mints is load-bearing:** the SuspendExternal/Resume flicker breaks ENABLED's continuity, and weak fairness would let the dispatch refuse every awake window. **The Tick sweep is deliberately UNFAIR:** the wedge sat entirely inside the 24h lease window, and the proof is stronger for not assuming the poll arrives.
- **The transition-safety property (IC-SG4):** `NoClaimOnTerminal == \A s : []( [stage[s] \in {"done","failed"} => claim'[s].token = 0]_vars )` — at every step, a row terminal in the PRE-state carries no token in the POST-state; the only exits from a terminal row are claim-less (Rearm's failed → backlog), never a mint. Checked in the cfg's PROPERTIES section.
- **Module header:** the four incident classes (IC-SG1..IC-SG4) mapped to their invariants at the top of the module, per the convention.

### The config (`spec/tla/MC_SprintBoard.cfg`)

- `WorkerSlots = 1` added; `NS`tories stays 3; `NCrit = 2` kept (the Done-guard shape preserved); `LeaseTime = 2` (the wedge must outlive the sweep's reach inside the horizon); `StateConstraint == now < 3 /\ nextToken < 7` (was `now < 4 /\ nextToken < 8`). The invariant list gains SlotSanity, NoClaimWhenFull, SlotCounterTracksClaims, SuspendVeto; PROPERTIES gains NoClaimOnTerminal (transition safety) and ResumeUnstarves (liveness).

### Verification (TLC 1.8.0, `tla2tools.jar` v1.8.0, complete exploration)

- **All green:** 80,718 states generated, **30,103 distinct states**, depth 29, `Model checking completed. No error has been found.` — all 10 state invariants + both properties, in ~9s. SessionPropagation re-verified untouched (1,002 distinct states, no errors).
- **Every action fires.** Coverage profile (distinct:firings): EngineClaim 352:1,324 · Heartbeat 0:1,887 · ToReview 386:1,887 · ReviewerClaim 435:2,730 · CheckCriterion 1,182:7,200 · AttachEvidence 183:3,600 · Approve 135:450 · Reclaim 603:3,443 · Fail 1,085:3,600 · Rearm 109:192 · Tick 3,472:16,237 · RefreshKill 5,487:10,974 · SuspendIdle 3:3 · SuspendExternal 15,050:16,237 · Resume 1,620:18,117. `Heartbeat`'s 0 is FINGERPRINT-REDUNDANCY, not deadness — a lease renewed to `now + LeaseTime` is indistinguishable from the same claim minted at `now`, so every renewal lands on an already-reachable state; the identical reading holds on the PRE-extension model (0:452 there) — baseline-consistent, documented in the README.
- **Born-red: the six-mutation matrix** (each fix piece reverted in a scratch copy under /tmp, TLC re-run, RED evidence, reverted — none committed):
  - **M1a** gate-revert → `SlotSanity` VIOLATED (two claims oversubscribe the single slot).
  - **M1b** gate-revert → `NoClaimWhenFull` VIOLATED (a mint enabled at a full state). Note `SlotCounterTracksClaims` stays green under M1 — the counter arithmetic is not the gate; the distinction is the evidence that the GATE (not the bookkeeping) is the fix.
  - **M2** reap-revert (`reaped == {}`) → `ResumeUnstarves` VIOLATED, and the counter-example IS THE INCIDENT VERBATIM: Tick → EngineClaim(story 1) → ToReview → ReviewerClaim → CheckCriterion ×2 → AttachEvidence → Approve (story 1 done) → EngineClaim (story 2 claimed, slot full) → **RefreshKill** (session dead, lease survives, slot held) → **SuspendExternal** → **Resume-without-reap** → story 3 ready, zero mints forever. The 8-hour starvation lasso, reproduced.
  - **M3** veto-revert (`~PendingRows` deleted from SuspendIdle) → `SuspendVeto` VIOLATED (the heuristic suspends with pending rows — the induced-idleness firing).
  - **M4** stage-predicate-revert (the ready-set stage predicate deleted — the dispatch's stale read) → `NoClaimOnTerminal` VIOLATED (the dispatch mints on a done row). The STATE-form terminal hygiene stays green under M4 — which is exactly why the pin is a transition property (see the findings below).
  - **M5** counter-drift (ToReview's slot decrement forgotten) → `SlotCounterTracksClaims` VIOLATED (the drift class: the gate starves instead of oversubscribing).

### The findings the checker forced out (documented in `spec/tla/README.md`)

1. **The chain shape made the gate vacuous and the born-red impossible.** The original linear dependency chain (s+1 blocked by s) SERIALIZED claims so totally that at most one claim was ever live — a ready row implied zero live claims, the gate could never bind, and reverting it reddened NOTHING (there was never a third mint to refuse). The dependency shape is now a fan-out (story 1 feeds every other story), which admits two simultaneous claims at `WorkerSlots = 1`: the gate binds (the second mint is refused) and the incident shape (a dead lease holding the slot while a ready row starves) is reachable. `WorkerSlots = 1` (not the incident's literal 2) keeps the space TLC-complete: at 3 stories the maximum simultaneous claim set is 2, so `WorkerSlots = 2` would leave the gate unbindable — the class is the counter-vs-gate discipline, not the constant. The 4-story/WorkerSlots=2 shape (the incident's literal arithmetic) was MEASURED: 947k+ distinct states at depth 24 and climbing — rejected as beyond complete checking (both probe configs and their growth rates recorded in the session transcript).
2. **The state form cannot see the dispatch-vs-done race.** My first NoClaimOnTerminal was a state predicate (`terminal ⇒ no claim`); mutation M4 left it GREEN (the mint atomically moves the settled row to in_progress — no state ever shows a terminal row holding a claim). The violation lives in the STEP — the 2m36s-after-done shape is a transition, not a state. The pin is now the transition property above; the finding is documented in the README's invariant table.
3. **The resume-reap's re-claim path drives `attempts` past `MaxAttempts`.** TypeOK's old `attempts ∈ 0..MaxAttempts` bound was a chain-shape artifact (every re-claim passed through in_review, where the cap arm terminates the row). The reap-re-claim path (claim → dead lease → reap → Reclaim) never passes through in_review, so `attempts` legitimately exceeds the cap between terminations. `attempts` is the CLAIM counter (the r2 ruling — EngineClaim and Reclaim each consume one), so a reap-re-claim consumes an attempt like any other; the cap arm still fires at the next in_review and the ladder is intact. TypeOK now types `attempts` as `Nat`.
4. **TLC correctness details:** `Reclaim`/`ReviewerClaim` are two-arg operators — the ENABLED/fairness forms need module-level existential wrappers (`TheReclaim`, `TheReviewerClaim`), and TLA+ requires definition-before-use (the wrappers live after the action definitions); `[]` over a bare action formula is rejected by SANY ("not of form [A]_v") — the transition property wraps its body as `[...]_vars`.

## Key Decisions

- **Fan-out dependencies + `WorkerSlots = 1`** over the incident's literal `WorkerSlots = 2` at 4 stories: the gate must BIND for the born-red AC to be satisfiable, and complete exploration must stay affordable. Documented as a scoping decision (the class is the discipline, not the constant), with the rejected shape's measurement cited.
- **`SuspendExternal` kept ungated by board state:** the veto is the idle-suspend HEURISTIC's discipline (the incident's firing path), not the platform's. Without the external path the liveness property would be vacuous (the veto'd heuristic can never produce a suspend-with-backlog state) — the external suspend is what makes the resume-time reconcile reachable with a backlog, which is the production shape (workspaces are suspended for many non-board reasons).
- **SF (strong fairness) on the dispatch mints:** the SuspendExternal/Resume flicker makes ENABLED non-continuous; WF would not force the dispatch through any window. The assumption is production-faithful (the reconciler retries dispatch on every cycle) and documented.
- **The Tick sweep left unfair:** the property must not need the expiry poll — the incident sat inside the 24h lease window; the proof is stronger for it.
- **`attempts` typed `Nat` (not `0..MaxAttempts`):** the reap-re-claim path is production-faithful (attempts is the claim counter); the old bound was a shape artifact, not a property.

## Blockers

None. No external dependencies; TLC 1.8.0 downloaded from the TLA+ releases (gitignored at `spec/tla/tla2tools.jar` per the existing hygiene); all runs complete locally in seconds.

## Not done / handed off

- The PR is handed to the review lane at APPROVED — never self-merge (owner directive).
- SessionPropagation.tla deliberately untouched (its 1,002-state profile re-verified green to confirm no cross-model drift).
- The mutation matrix ran from scratch copies under /tmp (gitignored `spec/tla/mutations/` exists as the convention; the copies were not committed) — the matrix is reproducible from the README's mutation table.

## Verification summary

- `java -cp tla2tools.jar tlc2.TLC -config MC_SprintBoard.cfg SprintBoard` → **No error has been found**; 80,718 generated / **30,103 distinct** / 0 left on queue; depth 29. All 10 invariants + 2 properties green.
- `java -cp tla2tools.jar tlc2.TLC -config MC_SessionPropagation.cfg SessionPropagation` → No error (1,002 distinct) — untouched, re-verified.
- The six-mutation born-red matrix → all six RED, each naming its invariant/property (M2's counterexample is the incident trace reproduced above).
- `git fetch origin main` at session start: main @ 2a692dbaa = the branch base; no rebase needed.
