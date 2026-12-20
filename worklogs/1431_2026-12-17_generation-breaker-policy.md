# Worklog: the GenerationBreaker TLA+ model — the empty-turn breaker's policy map proven: no silent overflow, park-before-starve, and the cooldown/escalate termination

- **Date:** 2026-12-17
- **Task:** tsk-suave-parsley-covers (claim token b9ce6625-4a52-4d43-8bd3-a6c44c2b1f0d)
- **Branch:** `spec/tla-breaker-policy` (off `origin/main` @ 7c711b06e — fetched and rebased at session start; main had moved 8 commits ahead of the worktree's original base, all clean)
- **Worktree:** `/workspace/wt-tla-breaker`
- **Status:** Complete — the deliverable is the new `spec/tla/GenerationBreaker.tla` + `spec/tla/MC_GenerationBreaker.cfg` (TLC, complete exploration, no errors), the updated `spec/tla/README.md` (the model's section: the incident mapping, the invariant/liveness tables, the state space, the coverage profile, the born-red matrix), CHANGELOG [Unreleased], this worklog, and the COORDINATE row.

---

## Objective

The breaker (#2313 the detection counter, #2335 the cause-class-to-policy delta — the charter's "#2315 contract" citation resolves to this delta) parks claim-holders on consecutive zero-part turns and routes by cause class. Two guarantees were UNPROVEN:

1. **SAFETY** — no silent overflow: a turn is never lost unclassified (every zero-part turn increments the counter and carries a cause), and the breaker parks BEFORE the platform starves (the parking precedes the escalation terminus).
2. **LIVENESS** — under the cooldown policy, a healthy cause-class eventually resumes; under persistent exhaustion, the escalation terminates (no infinite cooldown loop).

This story delivers the formal model + the machine-check of both, plus the incident mapping (the 2026-12-14 empty-turn class + the wedge interaction).

## Work Completed

### The module (`spec/tla/GenerationBreaker.tla`, NEW — 572 lines)

- **The empty-turn counter**: `streak`, the per-session consecutive zero-part-turn counter, EPISODE-SCOPED (a parts-bearing turn, a policy application, or a new claim episode re-arms it) — matching the platform's observable (one acted report per claim episode either way).
- **The cause-class classification**: `Class(v)` over the closed verbatim universe — the incident's own verbatims (`cap429_300` the "Try again in 300 seconds" 429, `cap429_45` the Retry-After echo, `quota429`, `err5xx`, `silent_empty` the 200-with-empty-body, `unresolvable`), mirroring `ClassifyGenerationCause`'s order (unresolvable outranks; only a Retry-After-carrying capacity 429 is retryable; everything else — including the silent empty completion — is `unknown`). TOTAL by construction; the model's `unclassified` arm is the error vocabulary the closed universe makes UNREACHABLE — that unreachability IS the no-silent-overflow content.
- **The policy map**: the threshold CROSSING (streak+1 ≡ 0 mod TripThreshold) applies the map IN THE SAME STEP (the atomic detect+report+apply fold):
  - `retryable` AND first episode (`prior = 0`) → the **cooldown** requeue: backlog + the provider's window (`Window(v)`, tick-quantized, ≤ `MaxWindow`) + the claim's attempt increment ROLLED BACK (attempts preserved) + the episode ledgered (`prior' = prior + 1`);
  - persistent / unresolvable / unknown → the **escalation park**: `pending_input` with the typed condition's class (`waitCause' = cl`), the attempt count FROZEN at park time (`parkedAt' = attempts`).
- **The wedge interaction, load-bearing**: `WedgeReclaim` consumes an attempt WITHOUT touching the streak — the session persists across re-claims, the blanks keep counting across the burn. The detection counts what the wedge cannot see; park-before-starve rests on the in-step fold, NOT on a threshold-vs-budget margin (production's default AttemptsCap is 3, `pkg/board/board.go:260`; the model's `MaxAttempts = 2` is a state-space bound in the sibling SprintBoard.tla's shape, the properties verified green at 3 — cap-insensitive).
- **The environment**: the gateway degrade/heal (bounded: `MaxDegrades = 1` exhaustion window per behavior — the lostIds-style bound), the fair clock, the wedge ladder (UNFAIR — the poll's timing is the platform's), the manager's park exits (UNFAIR — a pending_input row waits for a human BY DESIGN).
- **Module header**: the incident mapping verbatim — the 2026-12-13/14 empty-turn wave (the exhausted gateway's `429 "No deployments available for selected model, Try again in 300 seconds"`, four consecutive zero-part turns, four stories failed with empty overlays) and the wedge interaction; the production citations (`cmd/workspace-agentd/board_generation_breaker.go`, `pkg/board/generation_health.go`, #2313 + #2335).

### The config (`spec/tla/MC_GenerationBreaker.cfg`)

`TripThreshold = 3` (production's `LLMSAFESPACES_BOARD_EMPTYTURNBREAKERTHRESHOLD` default), `MaxAttempts = 2`, `MaxWindow = 2`, `MaxDegrades = 1`, `StateConstraint == now <= 8 /\ prior <= 2`. INVARIANT: the 7 safety properties; PROPERTIES: the 4 liveness properties.

### Verification (TLC, `tla2tools.jar` from the TLA+ releases — gitignored at `spec/tla/tla2tools.jar` per the existing hygiene; complete exploration)

- **All green**: 30,133 states generated, **8,244 distinct**, depth 24, `Model checking completed. No error has been found.` — all 7 invariants + all 4 temporal properties, in ~2s. The temporal check runs over the complete state space (32,976 total distinct).
- **Every action fires.** Coverage profile (distinct:firings): `Degrade` 19:56 · `Heal` 937:3,416 · `Tick` 168:8,431 · `EngineClaim` 207:842 · `EmptyTurn` 936:10,350 · `HealthyTurn` 54:1,711 · `Complete` 1,710:1,711 · `WedgeReclaim` 1,593:1,717 · `WedgeTerminus` 1,701:1,719 · `ResumePark` 306:612 · `RequeuePark` 612:612. The ladder is LIVE (`"failed"` reachable — `TerminusPrecededByPolicy` has teeth), the park and BOTH its exits reachable. No fingerprint-redundant action: every action's distinct count is non-zero.
- **Born-red: the five-mutation matrix** (each applied to a scratch copy under /tmp, TLC re-run, RED evidence captured, reverted — none committed):
  - **M0** the platform arm absent (the pre-#2313 system: the crossing applies NO policy) → `NoSilentOverflow` VIOLATED **and** `TerminusPrecededByPolicy` VIOLATED — the counter-example IS the incident verbatim: degrade → claim → 3 empty turns (streak = 3, no policy applied) → `WedgeReclaim` (attempts = 2) → `WedgeTerminus`: `row = "failed"` with the episode unresolved. The four failed-with-empty-overlays stories, reproduced. (Both violations verified independently — the second with `NoSilentOverflow` removed from the cfg, since TLC stops at the first violated invariant.)
  - **M1** the silent-empty class dropped from the classifier → `NoUnclassifiedTurn` VIOLATED. Fires on the classifier-totality conjunct (the universe is no longer covered); with the totality conjunct isolated out (M1b scratch), the turn-carries-cause leg ALSO REDS on the first silent empty turn (`lastClass = "unclassified"`) — both legs have teeth.
  - **M2** the cooldown arm loses its first-episode guard → `CooldownOnce` VIOLATED — the trace shows the recurring retryable 429 taking the cooldown arm a second time (`cdTaken = 2`, `cooldownUntil = 3`): the infinite cooldown loop the override exists to preclude.
  - **M4** the park without its typed cause (`waitCause' = "none"`) → `ParkedWaitsOnUser` VIOLATED (the bare park).
  - **M5** the wedge burn not refusing parked rows (the lifecycle suspension dropped) → `ParkSuspendsBurn` VIOLATED (attempts burn under the park).
  - **M3** (the report-failure re-fire dropped) is DESCRIBED, not mutation-run: the model's atomic fold deliberately hides the loss; the class is pinned in production by the breaker decision pins (`board_generation_breaker_test.go` — the re-fire on report failure, the idempotent per-episode platform arm).
- **No cross-model drift**: `SessionPropagation.tla` re-verified green (1,002 distinct, matching its documented count) and `SprintBoard.tla` re-verified green (30,103 distinct, matching its documented count).

### Citation-truth fixes forced during documentation

- The draft header cited "behavior B11 of docs/harness-behavior-contract.md" — the REV-1 numbering the REV-2 restoration explicitly superseded (the contract now enumerates B0–B8 + the IC-1..IC-5 incident classes; the breaker POLICY itself is not a behavior row — the rows cite the breaker through its decision pins). Re-pointed to the REV-stable anchors: the 2026-12-14 incident class (IC-1, empty turns) under the never-silence meta-contract (B0), plus the production PRs #2313/#2335. (The rev-3 branch `docs/harness-behavior-contract-rev3` is in-flight and unmerged; the IC/B0 anchors are its stable identifiers too.)
- Verified the "#2315 contract" resolution honestly on GitHub: #2315 is the #2307 storage-layer PR (NOT the breaker contract); #2335 ("the breaker's unmerged delta — cause-class-to-policy map + partial-stream death contract + the subscriber wake") is the actual policy-map source — the module header states the resolution explicitly.
- Verified the production citations in-tree: `cmd/workspace-agentd/board_generation_breaker.go` (the threshold env `LLMSAFESPACES_BOARD_EMPTYTURNBREAKERTHRESHOLD`, default 3), `pkg/board/generation_health.go` (`ClassifyGenerationCause`, line 225).

## Key Decisions

- **The atomic trip** (detect + report + apply-policy in one step): the production report is best-effort with an at-least-once re-fire (a failed POST re-arms; the next observation re-reports; the platform arm is idempotent per claim episode). The atomic fold is the honest cadence abstraction (report sub-second, poll is not); the re-fire discipline stays pinned in production (M3 documents what dropping it costs).
- **One row, one session**: the breaker is per-session and the policy per-task; the project-slot cooldown and the multi-row pool are SprintBoard.tla's lane. Composition is the same per-entityCells argument the other two models use.
- **The environment deliberately unfair** (gateway, wedge, manager): liveness may not assume the environment's cooperation — under persistent exhaustion (the gateway never heals) the properties must still hold, and they do: the ESCALATION is the terminus.
- **`MaxDegrades = 1`**: one exhaustion window per behavior keeps the space TLC-complete while preserving every episode shape (first-episode cooldown, second-episode escalation, heal-and-complete) — the class is the policy map, not the degrade count.

## Blockers

None. TLC runs complete locally in seconds; no external dependencies.

## Not done / handed off

- The PR is handed to the review lane at APPROVED — never self-merge (owner directive).
- The mutation scratch copies live under `/tmp/gb-mut` and are NOT committed — the matrix is reproducible from the README's mutation table.
- The task moved to in_review with the evidence URL (PR #2398); the acceptance-criteria flags are the reviewer's to walk at → done (ruling 2026-10-27 — no self-certification).

## CI as-of-handoff (PR #2398, head 5d2f9f4a3)

- **GREEN**: Lint (4m59s) · Board suite (PG) — **the generation-health pins + the chaos chain, the breaker's own production behavior family — 1m45s PASS on this head** · Harness ABI schema (4m17s) · Frontend unit+typecheck+e2e (8m11s) · Build Frontend · Gitleaks · Detect docs-only change.
- **PENDING at handoff**: Test (-short, with coverage), Test (full suite, race detector), govulncheck (Go vulns) — the change is spec/docs-only (zero .go files), these are routine gates the review lane walks.
- **The two red checks, pre-explained for the reviewer**:
  - `Trivy (multi-language + config)` FAIL — the finding is `vite CVE-2026-140097` (CRITICAL) in `frontend/package-lock.json`, a dependency file this change never touches; the SAME check is **failure on origin/main head 7c711b06e** (run completed 2026-12-17T03:02:25Z, verified via the commit check-runs API). Inherited pre-existing red, owned by the govuln lane (the #2344 saga's class) — not introduced here.
  - `review / review` FAIL at the "Verify review submitted" step — the fresh-PR state of the review lane's own gate (no AI review posted yet at check time); the machinery class the release-train worklog (1424 §7b) recorded verbatim on #2373. It re-arms when the review posts.

- **Final CI snapshot at turn end (head 3bb9cd160, the worklog-evidence commit)**: GREEN — Lint · Board suite (PG, the generation-health pins) · Harness ABI · Frontend (unit+typecheck+e2e) · both Frontend builds · Gitleaks · **govulncheck (Go vulns)** · Origin-plugin freeze pin · Detect docs-only/secrets-suite. `Trivy` failure = the inherited vite CVE (deterministic — same finding on every head until the govuln lane bumps vite; the repo's Go surface is CLEAN). `Test (-short)` + `Test (full, race)` still in flight at turn end — this branch's Go tree is BYTE-IDENTICAL to origin/main's green state (the diff is spec/docs-only: `git diff origin/main...HEAD --stat` shows CHANGELOG.md, COORDINATE.md, spec/tla/*, the worklog), so the Go suites are structurally inherited-green. `review / review` cancelled mid-flight (lane machinery; the AI review posts its verdict on the PR — the release-train worklog 1424 §7b/§7c/§7d class).

## Session 2 addendum — the re-claim leg (2026-12-17 ~06:50Z, claim 6772f6e5)

The story re-armed to a fresh worker claim with the deliverable intact — the handoff's stage move had not landed as in_review and the review-lane gate was red. Three pieces of work closed the loop:

- **The rebase onto the moved main.** origin/main had gained `df5841bb8` (#2380 the D6 manager-facing wake) after the session-1 fork point 7c711b06e. One conflict: `CHANGELOG.md`'s `[Unreleased]` gained two main-side entries (the vite CVE-2026-140097 gate-clear and the D6 wake entry — the 8,192-placeholder repair class). Resolved as the union: main's two entries kept, the GenerationBreaker entry appended; no conflict markers, repolint green post-continue. The post-rewrite hook numbered the worklog (NNNN → 1431); committed per convention (`[skip ci]`).
- **The inherited Trivy red is dead on the rebased head.** Main's vite fix (8.1.6 → 8.1.7, rides #2380) is now IN the PR tree — the CI-as-of-handoff caveat "Trivy failure = the inherited vite CVE, deterministic on every head" no longer applies to this branch: the lockfile carries the fixed release.
- **TLC re-verified green on the rebased tree** — no drift: `MC_GenerationBreaker.cfg` → No error (30,133 generated / 8,244 distinct / depth 24, the documented state space exactly); `MC_SessionPropagation.cfg` → No error (1,002 distinct, depth 19); `MC_SprintBoard.cfg` → No error (30,103 distinct, depth 29). All 7 invariants + 4 temporal properties hold post-rebase; the sibling models match their documented counts byte-for-byte.
- **The incident echo, live** — the review-lane `review / review` FAILURE that re-armed this story is the MODEL'S OWN INCIDENT VERBATIM: the AI review workflow died twice (05:10:01Z, 05:19:00Z) on `APIError: No deployments available for selected model, Try again in 300 seconds. Passed model=glm-5.3-flash` — the exhausted gateway's capacity 429 with the 300-second Retry-After, the `cap429_300` verbatim the classifier's retryable arm exists for. The failure verdict + the re-queue is exactly the M0-class flow the model pins (the platform never classified the turn, the wedge re-armed the story, no cause surfaced): the model documents what happens when the map is present (a typed retryable → the cooldown, not a bare re-arm). Recorded here because the PR's red review gate is now self-describing: it is the phenomenon under proof, not a defect of the deliverable.


## Verification summary (session 2, rebased tree)

- `java -cp tla2tools.jar tlc2.TLC -config MC_GenerationBreaker.cfg GenerationBreaker` → **No error has been found**; 30,133 generated / **8,244 distinct** / 0 left on queue; depth 24. All 7 invariants + 4 temporal properties green.
- Session 1's original green run (pre-rebase, head 5d2f9f4a3) matched the same counts — the rebase touched no model file.
- Coverage: every action fires (profile above; recorded in `spec/tla/README.md`).
- Born-red matrix: M0, M1 (+M1b leg isolation), M2, M4, M5 — all RED, each naming its invariant; M0's trace is the incident verbatim.
- `MC_SessionPropagation.cfg` → No error (1,002 distinct); `MC_SprintBoard.cfg` → No error (30,103 distinct) — cross-model drift check clean on both the session-1 base (7c711b06e) and the rebased session-2 base (df5841bb8).
- Session 1's rebase: main had moved 8 commits (to 7c711b06e); rebased clean before any work. Session 2's rebase: one more commit (df5841bb8), one CHANGELOG conflict, resolved as the union.

## Tests Run

- TLC on the module — every tree of this story's life (5d2f9f4a3 pre-rebase, 4bb7b2c89 post-rebase, d3c740170 the review-round-0 head, a749ec4ab the session-2 rebase onto the moved main, and the session-3 fix tree — the round-0 fixes applied over a749ec4ab, committed as 0c4c6e53c): `java -cp tla2tools.jar tlc2.TLC -config MC_GenerationBreaker.cfg GenerationBreaker` → **No error has been found**, 30,133 generated / 8,244 distinct / depth 24 — the documented state space exactly, BYTE-IDENTICAL on every tree (the finding fixes are comment/docs edits and never move it); all 7 invariants + 4 temporal properties green. The reviewer's independent reproduction matched byte-for-byte, and their cap-3 run (11,529 distinct, no errors) pins the cap-insensitivity.
- The born-red matrix (session 1, scratch copies, none committed): M0, M1 (+M1b leg isolation), M2, M4, M5 — all RED, each naming its invariant; M0's trace is the incident verbatim.
- Cross-model drift: `MC_SessionPropagation.cfg` → No error (1,002 distinct, depth 19); `MC_SprintBoard.cfg` → No error (30,103 distinct, depth 29) — green on every session's base (7c711b06e, df5841bb8, 33fbbe09c), zero drift.
- CI on d3c740170: **ALL CHECKS GREEN** including `Trivy` (the vite fix rode the rebase), the Go suites, the SDK canaries, and `review / review` (the AI review posted APPROVED 07:30:53Z after the glm-5.3-flash deployment recovered from the ~2h exhausted-deployment 429).
- The tla2tools.jar sha256 verified before this session's runs (`b6cd3c35…f68da6f7`) — matches the CI lane's pinned v1.8.0 constant (`run-tlc-lane.sh` on the ci/tla-model-checking-lane branch).

## Next Steps

- The PR (#2398) hands to the review lane at APPROVED — never self-merge (owner directive). The four round-0 findings are fixed in the session-3 head; the expected re-review verdict is approve with the findings marked fixed (all four are comment/docs edits; no model-semantic change — the TLC counts are byte-identical).
- The acceptance-criteria flags are the reviewer's to walk at → done (ruling 2026-10-27 — no self-certification).
- The M3 mutation (the report re-fire) remains described-not-run by design — the atomic fold hides the loss; the class stays pinned in production (`TestGenerationBreaker_ReportFailureRears`). A follow-up story could model the report channel explicitly if the owner wants the re-fire cadence proven.
- The mutation scratch copies live under /tmp (not committed); the matrix is reproducible from the README's mutation table.

## Files Modified

- `spec/tla/GenerationBreaker.tla` (NEW, 572 lines) — the model; session 3 re-pointed the six surviving "B11" comment sites to the REV-stable anchors (IC-1 / B0 / the header's own "three pins" numbering) and corrected the MaxAttempts comment to the bound's provenance; comment-only, TLC output unchanged.
- `spec/tla/MC_GenerationBreaker.cfg` (NEW) — the bounded config (TripThreshold 3, MaxAttempts 2, MaxWindow 2, MaxDegrades 1, `StateConstraint now <= 8 /\ prior <= 2`) + the 7 invariants + the 4 temporal properties.
- `spec/tla/README.md` — the GenerationBreaker section (the incident mapping, the invariant/liveness-to-production tables, the state space + bounds, the coverage profile, the born-red matrix, the modeling choices); session 3 corrected the wedge-interaction prose (park-before-starve rests on the in-step fold, not a threshold-vs-budget margin; production's AttemptsCap default is 3, `pkg/board/board.go:260`, with the cap-3 green run cited).
- `CHANGELOG.md` ([Unreleased]) — the GenerationBreaker entry; union-resolved over main's vite-CVE + D6-wake entries at the session-2 rebase; session 3 corrected the same wedge bullet.
- `COORDINATE.md` — the story's row (the 572-line count, the corrected wedge prose, the session-3 status appended).
- `worklogs/1431_2026-12-17_generation-breaker-policy.md` (NEW) — this worklog; session 3 deduplicated the mandated sections (the inherited in-flight edit had added them twice) and appended the session-3 addendum.

## Session 3 addendum — the finding-fix leg (2026-12-17 ~09:20Z, claim 300b5158)

The story re-armed a fourth time (the salvage pointer in the charter) with the deliverable pushed and the fix leg uncommitted in the worktree. Inherited and verified — nothing restarted, nothing redone:

- **The salvage pointer verified, honestly.** The pointer named branch `ci/tla-model-checking-lane` + PR #2401 @ 6fe4f1f4e8f3. PR #2401 is a DIFFERENT story's lane — tsk-tonal-cyclone-thirsts, the TLC model-checking CI lane (every commit on that branch carries that story's id) — so the pointer's branch/PR row was a deposition-time cross-reference, not this story's artifact. THIS story's pushed work is PR #2398 (head d3c740170 = the worktree HEAD; CI 45 checks green; the AI review APPROVED 07:30:53Z with four advisory findings) plus the uncommitted fix leg in the worktree — exactly what the pointer's "uncommitted worktree changes were present at deposition" records. Both verified intact, then finished.
- **The four round-0 review findings dispositioned FIXED** (the inherited uncommitted edits verified line-by-line against the review ledger):
  - `b11-dead-citation` — the six surviving B11 sites re-pointed to the REV-stable anchors (IC-1 / B0 / the header's own "three pins" numbering); `grep -c B11 spec/tla/GenerationBreaker.tla` → 0 on this head.
  - `maxattempts-cap-fidelity` — the tla `MaxAttempts` comment, the README wedge prose, and the CHANGELOG bullet now state production's default `AttemptsCap` is 3 (`pkg/board/board.go:260`), the model's 2 is the sibling SprintBoard-shape state-space bound, and the properties verified green at 3 (the reviewer's own run, 11,529 distinct) — cap-insensitive; park-before-starve rests on the in-step fold, not a threshold-vs-budget margin.
  - `worklog-line-count` — the worklog and the COORDINATE row say 572, matching `wc -l` on this head (the comment edits grew the module past the round-0 568).
  - `worklog-sections-missing` — the mandated Tests Run / Next Steps / Files Modified sections present in the mandated order; the inherited edit had added them TWICE (two parallel sets around the session-2 verification summary) — deduplicated to one set with the unique content of both merged.
- **The PR body's stale claims corrected** (the review flagged the body too): the wedge bullet's "the crossing (threshold 3) outruns the ladder's budget (attempts 2)" replaced with the in-step-fold framing + the cap-3 citation, and the handoff's worklog filename updated (the NNNN sentinel → 1431).
- **Rebase onto the moved main** — origin/main had gained `7935adf54` (#2395 the tier-1 battery gate) + `33fbbe09c` (the worklog-number chore) past the session-2 base `df5841bb8`; neither touches this tree's files (Makefile / tests/harness / a worklog rename); rebased clean, no conflicts, the fix leg carried through.
- **TLC re-verified green on the session-3 head** (the rebased tree + the fix edits): 30,133 / 8,244 distinct / depth 24, byte-identical; SessionPropagation 1,002, SprintBoard 30,103 — zero drift; the jar sha256 matches the CI lane's pinned v1.8.0.
- Pushed as one fix commit (0c4c6e53c); CI watched (18/19 completed, 0 failing at turn end; the Go tree byte-identical to the green d3c740170, the pending `Test (-short)` leg structurally inherited).
- **The fix-verification review on the fix head** — the lane re-reviewed 0c4c6e53c at 09:36:53Z: **APPROVED**, all four round-0 findings verified `status=fixed`, each independently re-proven (`grep -c B11` = 0 on the head tla; the cap-3 re-run reproducing 11,529 distinct — the exact figure the corrected prose cites; 572 = `wc -l`; the mandated sections present exactly once); the reviewer also re-ran TLC on the real head with the sha256-verified jar: 30,133 / 8,244 distinct / depth 24, byte-identical. One residual advisory `worklog-fixhead-sha` (docs-truth): this worklog's Tests Run bullet had labeled a749ec4ab — the session-2 re-claim commit, the fix head's direct PARENT — as "the session-3 fix head"; corrected above to name 0c4c6e53c (the TLC-green claim itself the reviewer re-verified on the real head). The story hands to the review lane at APPROVED — never self-merge.

## Session 4 addendum — the post-merge verification leg (2026-12-19 ~23:25Z, claim 62f8268b)

The row machine-parked to backlog mid-session-3 (the failure ladder's 09:20:41Z cooldown) while the PR stood APPROVED; it re-armed fresh (claim 62f8268b) and the deliverable had ALREADY MERGED while the row sat parked. Inherited and verified — nothing restarted, nothing redone:

- **PR #2398 is MERGED.** lenaxia (the owner — the worker handed off at APPROVED, never self-merge) merged it 2026-12-19T09:13:46Z; the squash commit `06aaf4bac` on main carries exactly the six-file delta (GenerationBreaker.tla 572 / MC_GenerationBreaker.cfg 24 / README.md +143 / CHANGELOG +10 / COORDINATE +1 / this worklog +140 — 885 insertions). The branch's origin tip (`b83efbe18`, 70 main-merge commits beyond the worktree head 74fd35824) differs from the worktree ONLY in merges of main: `git diff HEAD origin/spec/tla-breaker-policy -- spec/tla/GenerationBreaker.tla spec/tla/MC_GenerationBreaker.cfg` is empty, and main's copies are sha256-identical (`642863ec…` / `312e73c4…`) to the tree every TLC run of this story used.
- **Direct re-verification at the pre-merge branch tree (74fd35824)** — GenerationBreaker: `Model checking completed. No error has been found.`, 30,133 generated / **8,244 distinct** / depth 24, all 7 invariants + 4 temporal properties — byte-identical to every recorded run; SessionPropagation 1,002 distinct (depth 19) and SprintBoard 30,103 distinct (depth 29) green at the same tree, zero drift.
- **The CI lane itself re-proved first-hand at the merged main tip** (the #2401 lane is now ON main; `make tla` on a branch off origin/main @ ffe345110): **LANE PASS** — jar sha256 verified against the committed pin `b6cd3c35…f68da6f7` (v1.8.0), the closed-set cross-check 3 models.tsv rows ⇔ 3 MC_*.cfg matched, and MC_GenerationBreaker ran 30,133 generated / 8,244 distinct (expected 8244, bound 11000, prunes 1,588 ≤ 3,200) — the lane's own drift/bounds contract green on this model. SprintBoard 56,263 and SessionPropagation 56,613 on main's evolved trees match their own TSV rows (the siblings grew in other stories' legs; this story's delta is untouched).
- **The salvage pointer's residual row is dead.** `ci/tla-model-checking-lane` / PR #2401 is tsk-tonal-cyclone-thirsts' lane (the session-3 addendum's finding, re-confirmed); #2401 itself MERGED 2026-12-19T13:59:42Z — AFTER this story's merge — and its `models.tsv` landed WITH the `MC_GenerationBreaker 8244 11000 3200` row, so the closed-set contract is coherent on main: no integration gap, no stale-row red.
- The acceptance-criteria flags remain the reviewer's to walk at → done (ruling 2026-10-27 — no self-certification). The row moves in_progress → in_review on this leg with evidenceUrl PR #2398.
