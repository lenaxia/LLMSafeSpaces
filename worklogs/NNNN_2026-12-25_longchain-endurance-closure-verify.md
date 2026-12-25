# Worklog: tsk-glassy-sitar-snorts — the B4 longchain endurance suite's closure verification

**Date:** 2026-12-25
**Session:** Re-drive closure leg for the HarnessLongchainEndurance suite (tsk-glassy-sitar-snorts): the suite landed on main 2026-12-18 through the #2410 REV-2 lineage, but the task never reached in_review (no task worklog, no COORDINATE row, board criteria unmet). This leg verifies all five acceptance criteria FIRST-HAND against the landed suite and lands the closure records. Test-verification + docs only — no suite code changed.
**Status:** Complete

---

## Objective

Close tsk-glassy-sitar-snorts honestly. The board charter (2026-12-16) demanded a real-LLM endurance suite: ≥200 agent turns + ≥100 tool calls per harness leg, end-condition met, status truth at every sampled point, settle-or-typed per turn (#2313), bounded wall-time with a no-progress timeout that FAILS loudly with a diagnostic dump, a complete per-turn ledger, a 20-turn mocked smoke variant for per-PR, and born-red against the 2026-12-14 stall class. The owner's 2026-12-16 ARCHITECTURE DIRECTIVE requires ONE implementation parameterized by the harness handle — no per-leg test bodies.

The suite itself landed on main on 2026-12-18 (`1bc9dd990` "test(harness): longchain — the B4 endurance suite (tier 2/3)", carried through PR #2410/#2412/#2413/#2417's review rounds). This task's own closure process never ran: no worklog, no COORDINATE row, board criteria still `met: false`. This leg supplies the missing verification evidence and closure records — it does NOT re-implement or re-litigate landed, reviewed work.

---

## Work Completed

### 1. The re-drive's worktree (the charter's prerequisite, absent at claim time)

`/workspace/wt-harness-longchain` did not exist at claim time; the branch `test/harness-longchain-endurance` did (at the stale `13092dc89`). The worktree was checked out from that branch and rebased onto fresh origin/main (`b8544d7fa`, 223 commits gained) — the charter's "fetch/rebase inside the worktree if main moved" clause. All work executed inside the worktree; `/workspace/llmsafespaces` untouched.

### 2. The landed suite inventoried (13 files, 3,458 lines, all verified in-tree)

- `chain.go` — the ONE chain driver: per-turn loop (budget admission → pre-send status truth → no-progress-bounded Send → settle-or-typed → token charge → post-settle status truth → the process.model edge), segmented runs (`RunSegment` = one nightly segment; `RunToCompletion` loops segments for the mocked lane), the end-condition evaluated over the WHOLE carried ledger only at N.
- `ledger.go` — the per-turn ledger: contiguous 1..N, every started turn resolved settled-or-failed-typed or stays UNRESOLVED (the halt is recorded, never swallowed — IC-0), `SaveCarried`/`LoadCarriedLedger` carry partial progress across segments; a corrupt/half carried ledger refuses to resume typed.
- `budget.go` — the #2387 posted caps (50 turns / 200K combined tokens / 30 min wall per harness per nightly run) with loud `CapExceededError` breaches naming cap + run + partial ledger; the parameterized `NoProgress`/`StatusWindow` bounds; the `LONGCHAIN_WINDOW_SCALE` knob (malformed = loud panic, never a silent default).
- `errors.go` — the typed vocabulary: `NoProgressError`, `StatusTruthError` (B3's latched-busy wedge, IC-4), `LedgerLossError` (five loss kinds), `CapExceededError`, `ErrUnknownHarness` (a handle outside the ONE registry fails typed BEFORE any turn drives), `ErrCarriedLedger`.
- `dump.go` — the diagnostic dump (reason, cap, run, chain, harness + §1.3 witnesses, budget, ledger state + tail + last events) written BEFORE every loud failure returns; a green chain writes none.
- `flags.go` — the §1.3 capability bindings read from the registry vocabulary (`process.model`: pi=child_per_session, opencode=multi_session_server; `witness.settle`: agent_settled / sync_response); unknown handle = typed.
- `fakeharness.go` — the tier-1 interface-level scripted double (no wire shapes, no adapter translation — the adapters' domain untouched): the two process.model witness shapes, the born-red injectors (`StallTurn` IC-2, `LatchBusyAfterTurn` IC-4, `LossTurn` IC-0, `FailTurns` B2, `ToolsPerTurn` density), the bounded event ring + starvation watchdog witness.
- `longchain_suite_test.go` — the named legs (Tier1Mocked / Tier1Smoke / RealLLM / DeclaredFlags binding pins / SegmentationGeometry).
- `driver_pins_test.go` — the mechanics pins (23 test functions, both handles each, credential-free).
- `realfail_stubrelay_test.go` — the REAL-stall arm: the real opencode binary + the scripted stub relay whose stream hangs (the 2026-12-14 IC-2 class reproduced at the real provider boundary), the no-progress machinery asserted against the REAL failure.
- `realllm.go` / `realllm_test.go` — the loud credential gate (LLM_* per local/test.sh + the endpoint env, each missing flag naming itself) and the handle-selected adapter construction (the only concrete-import site, test-file boundary per Epic 65 US-65.6).
- `doc.go` — the package charter: the ONE-implementation rule, the #2387 reconciliation, the skip discipline, the dump contract.

### 3. First-hand test evidence (all commands run in the worktree)

- `go test -count=1 -short -timeout 600s ./tests/harness/longchain/` → **ok 1.850s** (the per-PR shape; re-run 1.844s).
- The named-leg verbose run (`-run 'TestHarnessLongchainEndurance|TestLedger|TestNoProgress|TestStatusTruth|TestNoLoss|TestTypedFailure|TestBudget|TestCarriedLedger|TestEndCondition|TestDump|TestUnknownHarness|TestRealLLM|TestSegmentationGeometry|TestPostedCaps|TestDeclaredFlags' ./tests/harness/longchain/`): the selector matches **28 top-level test functions**, each driving BOTH handles as subtests (opencode + pi). Reproduced exactly at this head: **without** a harness binary provisioned — **26 top-level PASS + 2 loud SKIPs** (`TestHarnessLongchainEndurance_RealLLM` naming `LLM_BASE_URL`; `TestHarnessLongchainEndurance_RealStallStubRelay` naming the binary gate); **with** the Dockerfile-pinned binary (`OPENCODE_BINARY=/tmp/oc-251/opencode`) — **27 top-level PASS + 1 loud SKIP** (`TestHarnessLongchainEndurance_RealLLM` only; the stub-relay arm ran GREEN). The named legs include:
  - `TestHarnessLongchainEndurance_Tier1Mocked` — **200 turns, ≥100 tool calls (200), `VerdictComplete`, `ReachedFinalTurn` + `EndConditionMet` both true, ledger `Complete()` clean, contiguity 1..200 asserted** — BOTH handles; per-handle process.model witnesses: pi drove ONE mid-chain release (turn 100) with exactly 1 respawn; opencode zero releases/respawns, zero starvation false-fires, event ring bounded.
  - `TestHarnessLongchainEndurance_Tier1Smoke` — the 20-turn / ≥10-tool-call smoke, both handles, `VerdictComplete`.
  - `TestNoProgress_TimeoutFiresWithDump` — injected stall at turn 57 fires the window; typed `NoProgressError` (run, window, turn index, ledger tail); dump CONTENT asserted (`reason=no_progress`, `cap=no_progress`, run id, harness, ledger tail's last row reads IN FLIGHT, last events non-empty, 57 started / 56 resolved) — both handles.
  - `TestLedger_InjectedHaltStaysUnaccounted` — the stalled turn stays UNRESOLVED in the ledger; `Complete()` names it (`LossUnresolvedTurn`, "turn 57").
  - `TestStatusTruth_LatchedBusyFailsLoudly` — IC-4 at chain depth: the wedge fails the chain mid-chain typed + dumped (post_settle busy beyond the window).
  - `TestNoLoss_TranscriptLossFailsLoudly` — IC-0: the settled-but-lost turn diverges the transcript count (399 vs 400) and the end-condition catches it loud; `TestNoLoss_ToolDensityShortfallFailsLoudly` and `TestNoLoss_HistoryWalkReconcilesToolTotal` (the #1481/#754 count-oracle rule at depth).
  - `TestTypedFailure_ChainEndsTyped` / `_ChainContinuesWhenConfigured` — B2 at depth: the verbatim provider reason rides the ledger row; with continuation the ledger stays COMPLETE (199 settled + 1 failed-typed = every turn accounted).
  - `TestBudget_TurnCapBreachesLoudly` / `_TokenCapBreachesLoudly` / `_WallCapBreachesLoudly` / `TestPostedCaps_PinTheDecision` — the loud #2387 exceed semantics + the posted numbers pinned (50 / 200K / 30 min).
  - `TestCarriedLedger_ResumeAcrossSegments` — four separate driver instances (the nightly shape) drive ONE chain to 200 via the carried ledger; partial verdicts carry "NOT a pass of B4"; only the final segment evaluates the end-condition.
  - `TestCarriedLedger_CorruptFailsLoud` / `_StalledLedgerNeverResumes` — no silent resume into a corrupt or half-ledger (typed `ErrCarriedLedger`, the halt named).
  - `TestRealLLM_SkipDisciplineNamesTheFlag` — each missing credential NAMES itself; a full credential set with no endpoint names the endpoint env.
  - `TestUnknownHarness_FailsTypedBeforeAnyTurn`, `TestDump_GreenChainWritesNoDump`, `TestEndCondition_NoToolChainCompletes` (+ its born-red twin: the same no-tool chain under the default bound types `LossToolDensity` red).
- `make harness-behavior-tier1` → **the full per-PR battery GREEN end-to-end** (longchain, compaction, statusprop, ssereconnect, sendsettle, stubrelay wire pins, the B7–B13 pin families) — the credential-free lane CI runs per PR.
- `go vet ./tests/harness/longchain/` clean; `gofmt -l tests/harness/longchain/` empty.

### 4. The REAL-stall arm run first-hand (the real-provider born-red evidence)

The arm's only prerequisite is the real harness binary; none was present in the sandbox, so a binary was provisioned by release download with `OPENCODE_BINARY` exported. **Provenance, precisely**: the FIRST run (the evidence captured in §6's read of the nightly and quoted through this leg's first submission) rode `tests/harness/localspawn`'s own download pin — `opencodeVersionPin = "2.4.5"` (localspawn.go:98) — which has DRIFTED from the Dockerfile's pin since #2491 (2026-12-24): `runtimes/opencode/Dockerfile:82` now reads `ARG OPENCODE_VERSION=2.5.1`, and the nightly derives its download version by grepping that line (harness-behavior-nightly.yml:74). The arm was therefore RE-RUN at the Dockerfile pin — `opencode v2.5.1` downloaded to `/tmp/oc-251/opencode`, `OPENCODE_BINARY` exported, and the spawn log asserted the fleet identity first-hand (`localspawn: opencode healthy: generation2=true version=2.5.1`). The recorded evidence below is the 2.5.1 run. `TestHarnessLongchainEndurance_RealStallStubRelay` ran **GREEN at both versions** (2.4.5 and 2.5.1): the REAL opencode harness spawned, its provider pointed at the in-process stub relay scripted to open the stream and hang (dead air — no deltas, no done, no close), and the documented recovery asserted against the REAL failure: the no-progress window expired on the genuinely-hung turn, the run FAILED typed (`NoProgressError`, window + turn index + ledger tail), the dump named `cap=no_progress` + the run + the unresolved-halt ledger state, the stalled turn stayed UNRESOLVED, and the transcript held the prompt EXACTLY ONCE (B1b — no silent re-drive). The stub's call log carried the real stall's pattern: ONE stream call, then silence — the harness never detects the dead stream; the platform's window is the recovery (the 2026-12-14 class, caught). The localspawn-vs-Dockerfile pin drift (2.4.5 vs 2.5.1) is recorded here as an observation for the suites' owning lane — this docs/closure lane does not touch test code.

### 5. Born-red A/B at the suite level (the mutation, first-hand — scratch-only, never committed)

The sharpest question: does the suite actually REdden if the no-progress detection disappears, or do the pins pass vacuously? The mutation (`chain.go`, scratch copy reverted immediately after, `git diff --stat` verified clean): the `turnCtx.DeadlineExceeded` no-progress branch disabled, so a stalled Send falls through to the generic typed-failure path. Result, both handles:

- `TestLedger_InjectedHaltStaysUnaccounted` **RED** — the stalled turn misfiled as `failed_typed` (outcome empty → `failed_typed`, `EndedAt` set, `Complete()` passing where it must fail): the halt's CLASS is swallowed into an ordinary provider failure.
- `TestNoProgress_TimeoutFiresWithDump` **RED** — no `NoProgressError` in the error chain (the dump + the cap/run/window diagnosis never produced).

That is precisely the 2026-12-14 invisibility class the charter names ("mid-chain halts invisible to every test"): a stall that LOOKS like any other failure. The suite catches the detection's absence — born-red confirmed. Restored → both pins GREEN re-verified. The permanent injectors (`StallTurn`/`LatchBusyAfterTurn`/`LossTurn`/`FailTurns`) keep the class shapes executing on every run.

### 6. The real-LLM nightly evidence (the lane this sandbox cannot run)

No LLM_* credentials in the sandbox — the real-LLM leg SKIPped loudly naming `LLM_BASE_URL` (the §5-rule-5 discipline, verified not passed). The nightly lane's evidence was read from CI first-hand:

- Run **51572587158** (2026-12-24, `Harness Behavior Nightly (tier 2)`, SUCCESS): `TestHarnessLongchainEndurance_RealLLM` **PASS 87.96s** — the opencode subtest **DROVE a real-LLM segment (86.92s)** via the LOCAL-SPAWN mode (the spawned harness's provider config from the LLM_* secrets; `model=*** baseURL=***` redacted in the log); the pi subtest SKIPped loudly naming the mode (the local mode boots the opencode harness; the pi seam is the supervise-pi bridge — pod mode serves it). `TestHarnessLongchainEndurance_RealStallStubRelay` PASS 26.32s in the same run. Tier1Mocked + Tier1Smoke both handles PASS.
- The nightly has run green daily 2026-12-20 → 2026-12-24 (runs 50610181994, 50791114048, 51040176921, 51317510370, 51572587158).

### 7. The acceptance-criteria reconciliation (recorded, not re-litigated)

Criterion 1's charter text ("≥200 turns + ≥100 tool calls per harness leg against a real LLM") was written 2026-12-16. The **#2387 posted decision (2026-12-17, the owner delegate's tier-2 budget caps)** — which post-dates the charter and was approved through the #2410 review rounds — reconciles it explicitly: 50 turns / 200K tokens / 30 min wall per harness per nightly run, and "200+ turns rides tier-1's mocked endurance lane instead". The landed suite implements exactly that reconciliation (doc.go):

- The ≥200-turn + ≥100-tool-call DEPTH witness rides tier-1's mocked lane — first-hand green (200/200/100+, both handles, `VerdictComplete`).
- The real-LLM legs run SEGMENTED under the posted caps with the cumulative per-turn ledger carrying partial progress; `partial_carried` is typed and LOUD and is NEVER a pass of B4; the end-condition evaluates over the whole carried ledger only when it reaches N; the carried ledger refuses corrupt/half resumes typed.
- Known operating boundary recorded honestly: the nightly's artifact upload is `if: failure()` only, so on green nights the carried ledger does not persist across runs — each nightly drives a fresh 50-turn real-LLM segment green (five consecutive green nights are the executed evidence); a cross-night 200-turn real-LLM completion would need a cross-run ledger restore step in the workflow. Recorded as the lane's current shape (the posted decision's segmented discipline), not a suite defect.

Criteria 2–5 are met as written (no reconciliation needed): the no-progress timeout + dump (content-asserted, and against the REAL hung harness), the ledger completeness machinery (contiguity, unresolved-naming, transcript reconciliation, carried-ledger resume discipline), the 20-turn mocked smoke in the per-PR tier-1 lane, and the born-red evidence (the first-hand mutation A/B + the permanent injectors + the real-stall arm).

---

## Key Decisions

- **Verify-and-close, not re-implement.** The suite is main's content via the approved #2410 lineage; every criterion is satisfied by it. Re-implementing would duplicate landed, reviewed work; the closure leg's job is the missing evidence + records.
- **The mutation A/B stays scratch-only** (never committed) per the #2416 born-red discipline — the D4 lane's recorded precedent; the injectors carry the class shapes permanently.
- **The CHANGELOG entry documents the closure verification** (the evidence now attached to the suite), distinct from #2410's existing Added entry (the suite's landing) — no duplication.
- **Criterion 1 recorded through the posted reconciliation**, with the nightly's per-night segment shape (no cross-run carried-ledger restore) named as a known operating boundary for the reviewer to weigh — not silently papered over.

---

## Blockers

None.

---

## Tests Run

- `go test -count=1 -short -timeout 600s ./tests/harness/longchain/` → ok (1.844s / 1.850s, two runs).
- `go test -count=1 -timeout 900s -v -run '<the 28-matching selector>' ./tests/harness/longchain/` → 26 top-level PASS + 2 loud SKIPs with no harness binary present (RealLLM naming `LLM_BASE_URL`; RealStallStubRelay naming the binary gate); 27 top-level PASS + 1 loud SKIP (the credential gate only) with the pinned binary provisioned; both handles' subtests PASS under every non-skipping leg.
- `OPENCODE_BINARY=/tmp/oc-251/opencode go test -count=1 -timeout 600s -v -run 'TestHarnessLongchainEndurance_RealStallStubRelay' ./tests/harness/longchain/` → PASS at the Dockerfile pin (the spawn log asserts `generation2=true version=2.5.1`; the real stall caught: typed NoProgressError + content-asserted dump + one-call-then-silence provider log + the prompt exactly once). An earlier first capture of the same arm also ran GREEN at localspawn's download pin (opencode 2.4.5 — §4's provenance note); the recorded evidence is the 2.5.1 run.
- `go test -count=1 -timeout 300s -run 'TestNoProgress_TimeoutFiresWithDump|TestLedger_InjectedHaltStaysUnaccounted' ./tests/harness/longchain/` under the no-progress mutation → RED (both handles, both tests) — the born-red leg; restored → GREEN.
- `make harness-behavior-tier1` → the full per-PR battery GREEN.
- `go vet ./tests/harness/longchain/` clean; `gofmt -l tests/harness/longchain/` empty.
- CI read: `gh run view 51572587158 --log` (the 2026-12-24 nightly) — RealLLM PASS 87.96s (opencode leg drove 86.92s), RealStallStubRelay PASS 26.32s, Tier1Mocked + Tier1Smoke both handles PASS.

---

## Next Steps

- This branch carries the closure records (worklog NNNN_ sentinel, CHANGELOG [Unreleased], COORDINATE.md row) → push → PR → the review lane → hand off at APPROVED (never self-merge).
- Board: move tsk-glassy-sitar-snorts to in_review with the evidence summary.
- If the reviewer wants the cross-night 200-turn real-LLM completion executable, the follow-up is a nightly-workflow ledger-restore step (download the carried artifact on green too, resume from it) — recorded here as the known boundary, deliberately out of this closure leg's scope.

---

## Files Modified

- `worklogs/NNNN_2026-12-25_longchain-endurance-closure-verify.md` (NEW — this file)
- `CHANGELOG.md` ([Unreleased] → the closure-verification entry)
- `COORDINATE.md` (the tsk-glassy-sitar-snorts closure row)

No test code, no runtime code, no suite files changed by this leg (`git diff --stat` on the branch: these three files only).
