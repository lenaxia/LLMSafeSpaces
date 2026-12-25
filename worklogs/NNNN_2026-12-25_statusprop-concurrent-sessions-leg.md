# Worklog: the status-propagation suite's completion leg — the landed suite verified against the charter, the concurrent-sessions edge closed (tsk-torrid-poncho-verifies)

**Date:** 2026-12-25
**Session:** the charter owner's verification leg for `HarnessStatusPropagationEdges` (the B3 completing suite): the salvage handoff verified (it pointed at ANOTHER lane's work — nothing to salvage for this story), the landed suite audited against the four acceptance criteria first-hand, the one charter gap found and closed (the concurrent-sessions edge), born-red A/B on the incident class, the records landed.
**Status:** Complete

---

## Objective

tsk-torrid-poncho-verifies charters the `HarnessStatusPropagationEdges` suite: "A suite (agentd seam, both legs) parametrized over lifecycle edges: spawn, session restore, claim re-drive, harness upgrade mid-session, concurrent sessions", asserting (1) the platform's session-status view matches the harness's actual state at every sampled point, (2) no phantom claims/sessions post-edge, (3) busy/settled truth propagates within the bounded window, (4) the edge's documented recovery holds — ONE implementation over the harness handle (the owner's 2026-12-16 architecture directive), the lifecycle translation living in the adapters.

---

## Work Completed

### 1. The salvage handoff, verified — it points at ANOTHER lane's work

The charter's salvage pointer named branch `fix/e2e-nightly-gh-403-and-health-probe`, PR #2520, head `84ded73b76e4`. Verified first-hand before inheriting anything:

- `git ls-remote origin` carries that branch at exactly the recorded head — the pointer's bytes are honest.
- PR #2520's own body cites "Refs #2519, the board row **tsk-heavy-tourist-ambles**" and its six files (runtimes/base/Dockerfile, the e2e-nightly workflow, local/test.sh, the 12-25 e2e worklog) are the nightly-infra lane's — NOTHING in it touches `tests/harness/`, `pkg/agent/`, or any status-propagation surface.
- No branch, PR, or worklog anywhere names this task's suite work (searched: `git ls-remote` over all remote heads, `gh pr list --search`, `git log --all --grep torrid-poncho`, the worklogs tree).

**Disposition:** the salvage record is a mislabeled pointer (the deposition captured another lane's branch), not unlanded work for this story. Inheriting it would mean nothing; restarting cold would mean redoing what IS already landed — see the next finding. The verification itself is this worklog's record.

### 2. The suite IS landed — the prior legs' history, audited against the four acceptance criteria

`tests/harness/statusprop/` (4,500 lines, package doc = the suite's map) is on origin/main, landed and shakeout-fixed across the REV-2 legs this story's contract named: #2410 (REV-2 implemented — the four tier-2/3 suites), #2412 (the live shakeout), #2413 (statusprop's 8 real-LLM cells — the truth-plane discipline), #2417 (coverage closure incl. the real-failure reproducer), #2424 (the pi shakeout's F1-F4 — the matrix cap handling via the per-leg fleet janitor). The contract (docs/harness-behavior-contract.md §2 B3, §6) assigns THIS suite to THIS story — the landed work is the story's deliverable, built by the REV-2 implementation legs; the charter owner's remaining duty is the verification leg + any gap.

Audited every criterion against the in-tree head (every citation verified, not assumed):

1. **Status-truth matrix, spawn/restore/restart/re-claim/upgrade × busy/settled/failed** — `driver.go` runs 15 cells (5 edges × 3 phases) as ONE implementation over the `HarnessHandle` (the abstract interface; ZERO per-harness assertions — governance rule 7 honored); every cell asserts the platform truth (`TruthView` over the REAL sessionstate authority) against the harness's actual phase within the cell's bounded window, with the D9 one-answer discipline (`assertOneBusyAnswer`) and record-vs-alive never conflated. VERIFIED.
2. **No phantom claims/sessions post-edge** — the restore edge's `assertNeverBusyAcrossWindow` sampler (a reap NEVER produces a phantom busy, design-0050 class), the re-claim edge's lapsed-claim arms (a lapsed claim never resurrects; the ledger stays complete), the upgrade edge's honest orphan fold. VERIFIED.
3. **Propagation window bounded and asserted per edge** — `window.go`'s contract-owned windows (`spawn.at_rest`, `busy.propagate`, `settle.propagate`, `failure.typed`, `death.convergence`, `upgrade.reseed`, `claim.convergence`, `reap.fold`), typed `WindowBreach` dumps, and the born-red window-mechanics pin (a never-propagating wedged-busy shape MUST breach). VERIFIED.
4. **Parametrized across both harness legs** — the fake matrix runs for EVERY registry harness (`registeredFlaggedHarnesses` → `agent.KnownHarnesses`; a third harness joins by registering + declaring flags, zero changes); the real arm resolves `STATUSPROP_HARNESS` through the ONE registry's adapter seam (`agent.NewAdapterForType`); an unknown harness fails LOUD (#2222 gap 1). VERIFIED. Runs: mocked per-PR (tier-1 battery's statusprop line, `-short`) + real-LLM tier-2/3 (nightly workflow + the release gate, `LLM_*` credential pattern, budget-capped per #2387). VERIFIED.

### 3. The one charter gap — the concurrent-sessions edge — closed

The charter's edge list has SIX edges; the landed matrix covers five. "Concurrent sessions" existed nowhere in the suite (grep: no concurrency leg in `tests/harness/statusprop/`; the per-leg sessions run sequentially and release at leg end). The 2026-12-14 ledger-pollution class is precisely a cross-session shape (the ssereconnect lane's "constant entry id replayed a FAILED row" is the same class at the DELIVERY plane) — the truth-plane pin for it was missing.

**`tests/harness/statusprop/concurrent.go` (NEW)** — the charter's sixth edge as a dedicated leg beside the matrix (the matrix stays 15 cells: B3's edge×phase contract; concurrency is the rows' ISOLATION contract on top — the same ONE implementation, over the handle, zero harness vocabulary):

- `awaitPair` — the two-row sampler: both sessions' truths sampled back-to-back per cadence tick, the universal per-pair invariants enforced immediately (D9 one-answer per view; the identity rule — a truth row answering under another session's identity IS the bleed shape), the caller's per-leg invariant (immediate, never window-eligible), the `want` window-bounded with a typed `pairBreach` carrying BOTH rows' sampled tail.
- The leg's arms: spawn ×2 (BOTH rows at rest — the spawn arm holds per session), both-live (two turns in flight; both rows busy at one sampled point, each for its OWN session), cross-phase (A settled while B live: vA.NotBusy at EVERY pair — B's activity never manufactures phantom busy on A's row — and one sampled point carries B busy + A not-busy simultaneously), both-settled, the per-session turn-ledger arm (where the surface can count: A==1, B==2 — the ledger is each session's OWN), the transcript oracle (exactly-once per session, ZERO cross-session entries — the pod-wide replay class's durable witness), release ×2 (no phantom busy across the fold window on EITHER row).
- Wired at both tiers: tier-1 `TestHarnessStatusPropagationEdges_ConcurrentSessions` in `edges_test.go` (every registry harness, `-short`, the per-PR battery's existing statusprop line picks it up); tier-2/3 a `t.Run("concurrent", …)` subtest in `TestHarnessStatusPropagationEdges_RealLLM` over the real handle — budget-accounted (`budget.CheckLeg`/`Record`) and janitor-deferred (legFleetJanitor) exactly like every matrix leg.
- `EdgeConcurrent` added to the vocabulary (`vocab.go`) with the class citation; `doc.go` and `tests/harness/README.md`'s suite row updated (the charter's sixth edge named where the suite's map lives). The contract doc is NOT touched — its B3 row is the spec story's artifact (REV 3 open as PR #2397); this suite-level extension is recorded here and in the suite's own map instead, avoiding a cross-lane edit conflict.

### 4. Born-red A/B (the incident class reddens a pin)

Two scratch mutations of the fake (both reverted byte-identical after the proof; nothing armed landed):

- **Mutation A — the cross-row bleed** (a truth row answers busy when ANY sibling session's fold is busy — the pod-wide-ledger pollution shape at the truth read): `TestHarnessStatusPropagationEdges_ConcurrentSessions` reddens on BOTH harnesses at exactly the cross-phase invariant ("the cross-row invariant broke at a sampled pair — A[… busy=true …] B[… busy=true …] (the defect is live NOW, not pending)").
- **Mutation B — the transcript replay** (every session's transcript carries every session's prompts — the pod-wide ledger's durable-witness shape): reddens on BOTH harnesses at exactly the transcript oracle ("A carries B's first prompt ZERO times — got 1, want 0 (the cross-session replay class reddens here)").

---

## Key Decisions

- **Dedicated leg, not a 16th matrix cell.** The concurrent edge has no phase axis of its own (it drives two sessions in DIFFERENT phases simultaneously); forcing it into edge×phase would break the matrix's contract shape and the `require.Len(15)` pins. The suite's existing idiom for such legs is `NoPhantomBusyAfterReap`/`GenerationOrphanFold` — followed.
- **No capability flag gates the leg.** Concurrent sessions are UNIVERSAL at the interface (every registered harness drives per-session truth rows keyed by Spawn's SessionRef) — a flag would fabricate a capability difference that does not exist (§1.3's flags are differences, not conveniences).
- **The contract doc left to its own lane.** The B3 row is the spec story's (PR #2397 open); the suite's map (`doc.go`) + the suite-home README carry the sixth edge. A cross-lane doc edit would collide with the open REV 3 review.
- **The salvage pointer consumed as verified-stale.** Board governance treats the pointer as "the starting point for verification, never verified truth" — verified, found pointing at another lane, recorded here; the actual landed state (#2410 lineage) is the story's work.

---

## Blockers

None.

---

## Tests Run

- `go vet ./tests/harness/statusprop/...` — clean.
- `go test -short -count=1 -run TestHarnessStatusPropagationEdges_ConcurrentSessions -v ./tests/harness/statusprop/` — PASS over both registry harnesses (opencode, pi), the leg's arms logged per harness.
- `go test -short -count=1 ./tests/harness/...` — ALL suites green (statusprop 92s incl. the new leg; compaction, longchain, questioncallback, restartmidwork, sendsettle, ssereconnect, stubrelay, localspawn all `ok`).
- Born-red A/B as above — each mutation reddens exactly its class's arm on both harnesses; both reverted.
- The real-LLM tier-2/3 arm rides the nightly lane (`make harness-behavior-tier2` / `.github/workflows/harness-behavior-nightly.yml`) — credential-gated locally; the `t.Run("concurrent")` subtest shares the matrix's budget and gate plumbing (verified by construction: the same `BudgetFromEnv`/`timeoutCtx`/janitor path the 15 matrix legs run).

---

## Next Steps

- PR open → the review lane → APPROVED (never self-merge). The board row moves to in_review with this worklog + the PR as evidence; the four acceptance criteria's verification evidence is §2 here (each criterion with its in-tree citations) plus the new leg's born-red A/B.
- If the reviewer wants the sixth edge in the contract doc's B3 row rather than the suite's map, hand the wording to the spec story's lane (PR #2397) — the suite-side record here is the source.

---

## Files Modified

- `tests/harness/statusprop/concurrent.go` (NEW) — the concurrent-sessions leg: `awaitPair`, `pairBreach`, `cellConcurrentIsolation`, `countEntries`.
- `tests/harness/statusprop/edges_test.go` — `TestHarnessStatusPropagationEdges_ConcurrentSessions` (tier-1, every registry harness).
- `tests/harness/statusprop/real_test.go` — the real arm's `t.Run("concurrent")` subtest (budget- + janitor-accounted).
- `tests/harness/statusprop/vocab.go` — `EdgeConcurrent` + the class citation.
- `tests/harness/statusprop/doc.go` — the suite map names the sixth edge.
- `tests/harness/README.md` — the statusprop row carries the concurrent leg.
- `CHANGELOG.md` — [Unreleased] Added entry.
- `COORDINATE.md` — the task row.
- `worklogs/NNNN_2026-12-25_statusprop-concurrent-sessions-leg.md` (NEW — this file).
