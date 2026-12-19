# Worklog: The TLC model-checking CI lane — the TLA+ models stop being manual

**Date:** 2026-12-17
**Session:** tsk-tonal-cyclone-thirsts — a CI lane that runs every `MC_*.cfg` with a pinned tla2tools, per-PR on `spec/tla/**` + nightly on all models, with the state-space bounds machine-enforced
**Status:** Complete (handed off at in_review — never self-merge)

---

## Objective

The two TLA+ models (`SprintBoard`, `SessionPropagation` — spec/tla/README.md) were machine-checked MANUALLY (`java -cp tla2tools.jar …`). A model that is not checked in CI rots silently: nothing reddens when an edit breaks an invariant or blows the bounded state space. Deliverables: (1) a workflow/CI job that downloads tla2tools.jar pinned and runs ALL `MC_*.cfg` checks, failing loudly on any invariant violation or state-space overflow; (2) per-PR trigger on `spec/tla/**` + nightly on all models; (3) the state-space bounds documented AND enforced; (4) spec/tla/README.md documents the CI lane + the current state counts.

---

## Work Completed

### The salvage verification (the deposit pointer is wrong — the real state was the local worktree)

The task's salvage handoff pointed at branch `fix/suspend-policy-board-veto` @ `3b8b12e74269`, PR #2399, "last known state: exhaustion-salvage". Verified FIRST-HAND, not trusted: that branch/PR is ANOTHER task's work (tsk-fuzzy-whistle-recants — the idle-suspend board-pending veto, Go code: `pkg/board/pending_counts.go`, `controller/internal/workspace/idle_suspend_veto.go`, …; PR #2399 titled "fix(workspace): the idle-suspend policy consults the board"). It contains NOTHING of this lane. The REAL salvage for this task was the local worktree `/workspace/wt-tla-ci` on branch `ci/tla-model-checking-lane`: one WIP commit (`45c564413`, rebased to `f0bdeeac8`) with the workflow, the lane script, the bounds TSV, the make target, the .gitignore line — plus two UNSTAGED corrections from the prior attempt's own TLC run: the `MC_SprintBoard` row's distinct count 1520 → 30103 (the prior attempt's first TSV guess was wrong; a real run found 30,103, which spec/tla/README.md's table already documented) and the lane script's cwd fix (TLC resolves `-config` and module paths against its cwd, so the run must happen where the scratch copies live). Both corrections were kept and verified by re-running the lane. Nothing was redone cold; the inherited state was verified, completed, and pushed.

### The lane (inherited from the salvage, verified and completed)

- `.github/workflows/tla-model-checking.yml` — trigger: `pull_request` on `spec/tla/**` + the workflow file, `schedule` nightly (cron `23 2 * * *`, slotted away from the envtest/mutation `0 4`, security-scan `0 6`, e2e-nightly `17 9` lanes), `workflow_dispatch`; PR runs cancel superseded ones, scheduled runs run to completion (the backstop); `permissions: contents: read`; TLC logs upload as artifacts `if: always()` with `if-no-files-found: error` (a violation's trace is attached to the red run, not lost in the console). Action versions match the repo's dominant pins (`actions/checkout@v6`, `setup-java@v4` temurin 21, `upload-artifact@v7`).
- `spec/tla/run-tlc-lane.sh` — the ONE check CI runs and `make tla` runs locally. Jar: tla2tools **v1.8.0 pinned** by a committed sha256 (`b6cd3c35…`), downloaded from the tlaplus release, verified before use — a repainted release asset cannot inject a checker. Every failure mode is loud (the script header enumerates them): TLC nonzero exit; missing "No error has been found."; unparseable summary — **TLC 1.8.0 exits 0 on some config errors, so the output is parsed, never the rc alone**; distinct-state drift vs the documented count; the hard max-distinct bound exceeded; silent mass-pruning over the allowance (the CONSTRAINT's coverage `fires:evals` ⇒ pruned candidates — a bound that MASKS the state space makes the exploration silently incomplete, the exact rot class this lane exists to kill); a cfg without a `CONSTRAINT` (unbounded model); and the closed-set cross-check (every `MC_*.cfg` ⇔ a `models.tsv` row ⇔ a module; a new unbounded model or a stale row dies before any check runs).
- `spec/tla/models.tsv` — the state-space bounds table: per model the CURRENT distinct count (docs drift = red), the hard `max_distinct` (~30% headroom), the `max_prunes` allowance (~2× current); the header documents each column and what raising one means (a deliberate, reviewed diff).
- `Makefile` — `make tla` target (in the main target list), pointing at the same script CI runs.
- `.gitignore` — `spec/tla/out/` (the lane's logs/scratch; the jar and the old `states/`/`mutations/` dirs were already ignored).

### The docs

- `spec/tla/README.md` — new "The CI lane" section right after the run-them block: the lane's triggers, the pin, every loud failure mode, `make tla`, and the models.tsv contract (drift = update the TSV row AND the README table in the same PR). The state-count table (30,103 / 1,002) was already present and correct — it is the doc mirror of models.tsv.
- Root `README.md` — new "TLA+ model checking" subsection under Development (the CI lane, the bounds, `make tla`, pointer to spec/tla/README.md). The root README previously had no TLA mention at all.
- `CHANGELOG.md` — [Unreleased] entry.

## Session-2 leg (2026-12-17 ~07:35Z) — the lane verified in CI on its own PR

- **PR #2401 opened** (branch `ci/tla-model-checking-lane`, head `3da4ca1a4`, rebased onto origin/main @ `df5841bb8`) — https://github.com/lenaxia/LLMSafeSpaces/pull/2401. The workflow's paths filter includes `.github/workflows/tla-model-checking.yml` itself, so the PR's own CI run exercises the lane end-to-end.
- **The TLC lane GREEN in CI, first-hand** (run 49998870625, job 154120030755, 22s): checkout → setup-java (temurin 21) → `spec/tla/run-tlc-lane.sh` → upload-artifact. The job log shows the lane's full contract executing in CI: `[set] 2 model(s) in models.tsv, 2 MC_*.cfg file(s) — matched`, `[jar] sha256 verified`, both models clean with the same counts as the local run (30,103 / 1,002 distinct, prunes 12,678 / 914 within allowances), `LANE PASS`; the `tlc-outputs` artifact step green.
- **The rest of the matrix on that head** (run set 49998870—): 18 checks completed, zero failures — Lint, Frontend (unit+typecheck+e2e), Board suite (PG), Harness ABI, Trivy, govulncheck, Gitleaks, Origin freeze pin, review / review, all build arms — with only the two Go test lanes (Test -short, Test full race) still pending at the time of this record; the record push re-rolls the full matrix onto the final head.
- **Board observation (honesty note):** mid-session (07:27:27Z) the story was re-armed (fresh claim `4ae8ea47…`, attempts 3) and moved in_progress → in_review by a session not resolvable in the index (`4de7f7b1…`, not this worker's `88399699…`) — this worker's charter claim (`ff683470…`) 409s `claim_token` on heartbeat, so no further board writes from here; the row is already in the correct handoff state and the criteria flags are left for the wrap-up reviewer per the house division. The evidence lives in PR #2401's body (deliverable → evidence mapping) and this worklog.

---

## Key Decisions

1. **A bounds TSV + a parsing lane script, not just a workflow grep** — the deliverable's "state-space bounds enforced" means machine-enforced: the lane parses TLC's summary line and coverage line and fails on drift/bound-exceeded/mass-pruning. A workflow that only checks "TLC exited 0" would rot the same way the manual run did (TLC 1.8.0 exits 0 on some config errors — output parsing is load-bearing, verified in the script's comments).
2. **The drift check is exact, the bound is a bound** — `distinct` must EQUAL the documented count (any model change is a docs-change PR by construction) while `max_distinct` gives ~30% headroom for the "did the model blow up" tripwire. Two different questions, two different columns.
3. **The prune allowance** — a `StateConstraint` prunes candidates silently; the coverage `fires:evals` line makes the pruning observable, and a max allowance (~2× current) fails the lane when the bound starts masking the space (silently incomplete exploration). This is the check the SessionPropagation README already knew about (the `feconsistent-masked` finding: a CONSTRAINT can hide violations) — here it watches the constraint itself.
4. **Nightly slot `23 2 * * *`** — away from the documented neighbors (envtest/mutation `0 4`, security-scan `0 6`, e2e-nightly `17 9`).
5. **The salvage pointer was verified, not inherited blind** — the deposit's branch/PR reference pointed at a sibling task's lane; the actual salvage (the local WIP + the unstaged run-derived corrections) was identified from the worktree itself and carried forward. Recorded here so the wrap-up reviewer does not have to re-derive it.

## Session-3 leg (2026-12-17 ~08:05Z) — the review's CHANGES_REQUESTED dispositioned

- **Review round 1 delivered** (github-actions, 2026-12-17T07:29:37Z, head `3da4ca1a4`): CHANGES_REQUESTED with FIVE findings, ALL raised by the reviewer — (1) correctness `rc-negation-dead-check` at `run-tlc-lane.sh:99`: `rc=$?` inside `if ! (…); then` captures the NEGATED status (always 0 in the then-branch), so failure mode 1's rc diagnostic (12/151/124) was dead code; (2) robustness `tsv-malformed-number-silent-skip` at `:124`: a malformed models.tsv numeric column made the bounds checks silently skip; (3) test-integrity `lane-script-unpinned`: the lane's failure semantics had zero tests, with the fix_cost PRESCRIBING `spec/tla/lane_script_test.go` on the `local/us70_harness_script_test.go` stub-TLC pattern; (4)+(5) the worklog advisories (the hand-picked `1432_` vs the `NNNN_` sentinel gate). **Verified first-hand**: `if ! (exit 12); then rc=$?` → rc=0; `(exit 12) || rc=$?` → rc=12.
- **The re-armed session's fixes, inherited and verified — IMPLEMENTED from round 1's findings, not found independently** (the round-5 ledger's `round1-review-misattributed` correction, fixed forward in the session-5 leg: the session implemented the reviewer's findings ~4 minutes after delivery — the fix at 07:33:48Z against the 07:29:37Z verdict — it did not find them): the story's re-armed session (`4de7f7b1…`, attempt 3) applied round 1's fixes DIRECTLY in this worktree — the OR-capture rc fix (`|| rc=$?`, `-e`-safe), the loud integer validation of the three TSV columns (a malformed value like `'40O0'` made `[ x -gt y ]` error rc 2 and the `if` silently SKIP that model's bounds check while the lane printed PASS; now dies loudly — round 1's robustness finding), and the 469-line stub-TLC pin suite (`spec/tla/lane_script_test.go`, package tla_test: fake `java` on PATH, dummy jar with a real digest — never a network or JVM touch; every failure mode pinned incl. THE rc-negation regression, the closed set, malformed TSV numbers, and the models.tsv↔README state-count contract pinned statically — round 1's test-integrity finding with the prescribed file). The session then became unresolvable in the session index (dead post-edit); this session verified the inherited work (gofmt/vet clean; suite `ok 1.055s`; **born-red A/B: the rc-negation pin RED on the pre-fix script — TLC exited 124 and the lane printed "LANE PASS", the exact silent-rot hole — GREEN post-fix**; real lane PASS 30,103/1,002 within bounds) and committed it (`87c89ea9e`).
- **The review-bot infra note**: the round-1 run on the record head first FAILED with "no verdict delivered … Attempts: 1 run + 1 salvage + 1 retry" — its prompt injection carried `{"error":"malformed ledger in bot review: unknown finding field(s): (… ) >\"$out\" 2>&1 \|\| rc"}` (the ledger reconciler choking on shell fragments from the diff); `gh run rerun --failed` and the retry delivered the verdict (round 2 on head `6fe4f1f4e` repeated the finding, still-open, byte-identical script).
- **SDK Integration (live API canaries) red, classified first-hand** (job 154138252233): `FAIL create-ws: no error: llmsafespaces: 429 login failed` — the sibling-documented live-canary 429 rate-limit class (tsk-fuzzy-whistle-recants' session-4 classification, PR #2399); this delta touches no auth path. Not re-rolled here; the lane's own matrix (TLC + the Go test lanes + Lint + Frontend + Board-PG + Trivy + govulncheck + Gitleaks + ABI + builds) is green first-hand on every head so far.
- The disposition rides head `87c89ea9e` (fix + pin suite) — the full matrix and review round 3 re-trigger on it.

## Session-4 leg (2026-12-17 ~10:50Z) — the salvage re-verified, the approvals recorded, the handoff completed

- **Round-3 verdict recorded** (github-actions, 2026-12-17T08:16:56Z, head `ef33d415d`): APPROVED — all three merge-gating findings verified FIXED first-hand by the reviewer (the OR-capture rc handling born-red A/B'd, the TSV integer validation, the 469-line pin suite run green), with only the worklog-rename advisory pair still open.
- **The advisory pair settled by the rename** (`87445ae78`, 08:22:05Z): the worklog moved to the `NNNN_` sentinel form — the pre-commit prefix gate accepts the artifact, the COORDINATE row's reference matches, and no stale `1432_` reference survives (reviewer-verified next round).
- **Round-4 verdict — the terminal approval** (github-actions, 2026-12-17T08:45:09Z, head `87445ae78`): APPROVED, zero open findings. PR #2401 rides OPEN/APPROVED at this head — never self-merge (owner directive).
- **The TLC lane green at the final head** (run 50009455969, pull_request on `87445ae78`, SUCCESS; the full CI run 50009455886 success). The one red job — SDK Integration (live API canaries), job 154166234508 at 08:44:28Z — re-classified at THIS head first-hand: `FAIL create-ws: no error: llmsafespaces: 429 login failed`, the same documented live-canary 429 rate-limit class; the job is `continue-on-error: true` in ci.yml (non-blocking by design — run-level conclusion stays success), and this delta touches no auth path.
- **The pin suite re-run green first-hand on the final tree** (`go test ./spec/tla/ -count=1` → ok 0.550s; `bash -n` clean; the worktree clean and byte-identical to origin/ci/tla-model-checking-lane @ `87445ae78`).
- **The salvage pointer re-verified stale (again)**: the deposit named `fix/suspend-policy-board-veto` @ `88ad005ed273` / PR #2399 — the SAME wrong pointer session-1 already debunked; verified again first-hand (the branch belongs to tsk-fuzzy-whistle-recants and has since advanced to `dcf4178f1`, still Go workspace code, no TLA content). The real inherited state was this branch at its APPROVED head; nothing redone cold.
- **Board honesty note**: the row carries failure_count 2 (last_failure_at 10:42:11Z) — the board's record of the prior sessions' post-approval attempts; their outcome is auditable as a no-op: NO commit landed on the branch between the 08:45 approval and the 10:42 failures (origin head unchanged at `87445ae78`, worktree clean), so the failures left no artifact. This session re-claimed at 10:44:13Z (fresh charter claim, `1d810c8f…`) — a verification-and-handoff leg, no deliverable content changed. Main moved 2 since the branch base (`7935adf54` harness tier-1, `33fbbe09c` repolint numbering) — PR #2401 remains MERGEABLE per GitHub, so no rebase (a rebase would invalidate the round-4 approval for zero content benefit). This close-out record rides as the session-4 leg; the stage moves in_progress → in_review on it (evidence = PR #2401 APPROVED at `87445ae78` + the round-5 re-review this record triggers).

---

## Blockers

None. The lane is verified locally end-to-end; the PR rides the standard CI matrix.

---

## Tests Run

- `spec/tla/run-tlc-lane.sh` (the full lane, post-rebase on origin/main @ `df5841bb8`) — **LANE PASS, 12s wall**: jar sha256 verified; set cross-check `2 model(s) in models.tsv, 2 MC_*.cfg file(s) — matched`; `MC_SprintBoard`: TLC v1.8.0, 80,718 states generated, **30,103 distinct** (expected 30103, bound 40000), constraint coverage admitted 75,204 / evaluated 87,882 (pruned 12,678 ≤ allowance 26,000), "Model checking completed. No error has been found."; `MC_SessionPropagation`: **1,002 distinct** (expected 1002, bound 1400), coverage 5,962 / 6,876 (pruned 914 ≤ 1,800), clean. Both prior-attempt logs (spec/tla/out/*.tlc.log, 2026-12-17 05:05Z) agree with the re-run on the rebased tree.
- No Go/TS code changed — the lane is shell + YAML + docs; the repo's test suites are not affected.

---

## Next Steps

- The PR (branch `ci/tla-model-checking-lane`) goes through review; the workflow's own first PR run validates the lane in CI (paths filter includes `.github/workflows/tla-model-checking.yml`, so the lane runs on this PR itself).
- Hand off at APPROVED — never self-merge (owner directive).
- Follow-on (not this story): when PR #2398's GenerationBreaker model merges, its `MC_*.cfg` arrives with a bounds row in the same PR (the closed-set check enforces exactly that); if the nightly ever reds on main without a PR (jar release repaint → sha256 mismatch, or a model drift from an un-modeled merge), the lane's artifact upload carries the full TLC log for diagnosis.

---

## Session-5 leg (2026-12-17 ~13:05Z) — the rebase + the round-5 re-review APPROVED, the misattribution advisory fixed forward

- **The review-lane machinery failure on the session-4 head**: the round-5 run (`review / review`, run 50035626193, created 10:50:46Z on `e9a88fe31`) FAILED at its own `Verify review submitted` step — the reviewer ran but delivered NO verdict (the same machinery class the sibling row PR #2373 recorded: verdicts lost despite completed runs, cured by re-triggering on a fresh head). With main moved 2 (`7935adf54` harness tier-1, `33fbbe09c` repolint numbering), the rebase satisfied the owner directive's "rebase if main moved" AND re-triggered the review lane — one push, both problems.
- **The rebase, clean**: 6 commits replayed to `72be48082` on origin/main @ `33fbbe09c`; no conflicts (the Makefile targets land in different regions). The post-rewrite hook auto-renumbered the worklog `NNNN_` → `1435` and STAGED it — **reverted first-hand**: the pre-commit `run_worklog_prefix_gate` rejects any ADDED worklog not matching `^NNNN_` (the gate is per-commit; committing 1435_ would red), and the post-merge bot owns the numbering (the same convention main's own `chore(repolint): assign worklog numbers [skip ci]` commits follow). Tree restored to the sentinel form, clean.
- **Round-5 verdict — APPROVED** (github-actions, 2026-12-17T12:58:41Z, head `72be48082`, ledger `verdict: approve`): ZERO open merge-gating findings. The reviewer re-proved the lane LIVE on this exact tree: a real `make tla` run — LANE PASS, the jar sha256 verified against the actual tla2tools v1.8.0 release asset, `MC_SprintBoard` 30,103 distinct (prunes 12,678 ≤ 26,000), `MC_SessionPropagation` 1,002 distinct (prunes 914 ≤ 1,800) — every documented number reproducing; the branch delta from the round-4-approved head proven byte-identical for the lane script, pin suite, models.tsv, and READMEs; the session-3/4 record claims truth-checked one by one (the recorded run conclusions, the continue-on-error SDK-canary classification at ci.yml:884, the merge-base, the `NNNN_` rename).
- **One advisory finding, `round1-review-misattributed` (docs-truth) — FIXED FORWARD in this leg**: the session-3 bullets above claimed round 1 raised ONE correctness finding and credited the TSV hole and the pin suite to the re-armed session; the round-1 review the same leg cites enumerated FIVE findings including exactly those two (`tsv-malformed-number-silent-skip`, `lane-script-unpinned` — with the fix file and test names prescribed). The bullets now credit round 1 with all five; the session implemented them, it did not find them. No code impact — the institutional record now describes the review it quotes.
- The pin suite re-run green on the rebased tree first-hand (`go test ./spec/tla/ -count=1` → ok; `bash -n` clean; both Makefile targets coexist with main's `harness-behavior-tier1`). The stage moves in_progress → in_review on this leg (evidence = PR #2401, round-5 APPROVED at `72be48082` + this record's push re-triggering the final round).

---

## Files Modified

- `.github/workflows/tla-model-checking.yml` (NEW — inherited WIP, verified)
- `spec/tla/run-tlc-lane.sh` (NEW — inherited WIP + the cwd fix, verified)
- `spec/tla/models.tsv` (NEW — inherited WIP + the corrected 30103 row)
- `Makefile` (+7 — the `tla` target)
- `.gitignore` (+1 — `spec/tla/out/`)
- `spec/tla/README.md` (the CI lane section)
- `README.md` (the Development "TLA+ model checking" subsection)
- `CHANGELOG.md` ([Unreleased] entry)
- `COORDINATE.md` (this task's row)
- `worklogs/NNNN_2026-12-17_tla-ci-lane.md` (NEW — this file; the NNNN_ sentinel per the pre-commit gate — the post-merge bot assigns the real number)

---

## Session-6 leg (2026-12-17 ~14:50Z) — the round-6 APPROVED recorded, the row-misattribution advisory fixed forward, the close-out

- **Round-6 verdict — APPROVED** (github-actions, 2026-12-17T13:15:04Z, head `9acb3b4ea`, ledger `verdict: approve`, PR #2401 `reviewDecision: APPROVED`): ZERO open merge-gating findings. The reviewer re-verified first-hand at the exact head: the three merge-gating fixes arrive byte-identical (the OR-capture rc handling `run-tlc-lane.sh:100-103`, the loud models.tsv integer validation `:186-190`, the 469-line pin suite 14 tests), ran the suite live (`go test ./spec/tla/ -count=1` → ok 0.652s, `bash -n` clean), and truth-checked every session-5 claim against reality (run 50035626193's no-verdict machinery failure, the two main commits, the clean 6-commit rebase, the round-5 APPROVE record).
- **One new advisory, `coordinate-row-round1-misattribution` (docs-truth) — FIXED FORWARD in this leg**: the COORDINATE row's own session-3 text still read "ONE correctness finding … a second hole it found" — the exact claims the round-5 review adjudicated false — while the same row's session-5 leg stated the correction; the row self-contradicted and the misdescription survived in the longest-lived coordination record (the worklog's session-3 leg was rewritten in the session-5 push, the row's mirrored text was not). The row's session-3 text now mirrors the corrected worklog leg: round 1 raised FIVE findings (the rc-negation correctness, the TSV hole, the PRESCRIBED pin suite, the two worklog advisories), and the re-armed session implemented the reviewer's findings ~4 min after delivery — it did not find them.
- **The deposit's salvage pointer re-verified stale (third time)**: `fix/suspend-policy-board-veto` @ `913878c305ae` / PR #2399 — first-hand again: the PR is titled "fix(workspace): the idle-suspend policy consults the board … (tsk-fuzzy-whistle-recants)", the branch head matches the pointer byte-for-byte, no TLA content. Inherited state was this branch's own pushed head all along.
- **CI at `9acb3b4ea`** (all first-hand via `gh pr checks 2401`): the TLC lane job "TLC — all MC_*.cfg models" PASS 24s (run 50059358392, the third consecutive green TLC run on the branch: 50035625531 → 50056408252 → 50059358392); the full matrix 35 pass / 10 skip / 1 fail — the one fail is SDK Integration (live API canaries), job 154340560772, `FAIL create-ws: … 429 login failed`, the documented continue-on-error non-blocking class (run-level conclusion stays success; this delta touches no auth path).
- **Local re-proof at the push head**: `go test ./spec/tla/ -count=1` → ok; `bash -n` clean; main tip = merge-base = `33fbbe09c` (branch cleanly based on main tip, no rebase). The stage stands in_review (entered 14:38:29Z, all four acceptance criteria met) — this leg is the close-out record riding the fix-forward push; hand off at APPROVED, never self-merge.

## Session-7 leg (2026-12-17 ~16:55Z) — the round-7 APPROVED at the exact pushed head recorded, the re-claim close-out

- **The re-claim context**: this session re-claimed the row at 16:46:56Z (fresh charter claim `076c88fa…`; the board reset the stage to in_progress on the re-claim — the session-6 leg's "stage stands in_review (entered 14:38:29Z)" was the pre-reset truth) — a verification-and-close-out leg, NO deliverable delta (the worktree clean and byte-identical to origin/ci/tla-model-checking-lane @ `4ac5d73f3`).
- **Round-7 verdict — the terminal approval AT THE PUSHED HEAD** (github-actions, 2026-12-17T14:55:51Z, head `4ac5d73f3`, ledger `verdict: approve`, lane full, PR #2401 `reviewDecision: APPROVED`): ZERO open findings — all seven findings marked FIXED by the reviewer (the three merge-gating fixes byte-identical since the round-3-approved head, the pin suite run green first-hand at the exact head ok 0.731s, the round-1-misattribution and round-6 COORDINATE-row advisories verified fixed forward), "No new findings" (the session-6 record claims truth-checked live: the round-6 APPROVE record, the third stale-salvage verification, TLC run 50059358392 on `9acb3b4ea`, merge-base = main tip = `33fbbe09c`) — "Approving: zero open findings." This leg RECORDS the round-7 verdict the session-6 push triggered — the worklog's last leg predated its delivery.
- **CI at `4ac5d73f3` first-hand** (`gh pr checks 2401`): the TLC lane job "TLC — all MC_*.cfg models" PASS 24s (run 50080355807, job 154399116415 — the FOURTH consecutive green TLC run on the branch: 50035625531 → 50056408252 → 50059358392 → 50080355807); the full matrix green (Lint, Frontend, Board suite PG, Trivy, govulncheck, Gitleaks, coverage delta, both Go test lanes, review lane PASS 6m49s, all builds); the one red = SDK Integration (live API canaries), job 154414554120, the documented continue-on-error non-blocking 429 class (run-level conclusion stays success; this delta touches no auth path).
- **Local re-proof at the exact head** (this session, first-hand): a real `make tla` — LANE PASS 17s wall: jar sha256 verified (tla2tools v1.8.0); set cross-check `2 model(s) in models.tsv, 2 MC_*.cfg file(s) — matched`; `MC_SprintBoard` TLC v1.8.0, 80,718 states generated, **30,103 distinct** (expected 30103, bound 40000), coverage admitted 75,204 / evaluated 87,882 (pruned 12,678 ≤ allowance 26,000), "No error has been found."; `MC_SessionPropagation` 6,849 generated, **1,002 distinct** (expected 1002, bound 1400), coverage 5,962 / 6,876 (pruned 914 ≤ 1,800), clean — every documented count reproducing. The pin suite `go test ./spec/tla/ -count=1` → ok 0.593s; `bash -n` clean.
- **The PR stands** (first-hand): OPEN, MERGEABLE, head `4ac5d73f3` = origin/ci/tla-model-checking-lane = this worktree, main tip = merge-base = `33fbbe09c` (no rebase). All four acceptance criteria met on the row. The stage moves in_progress → in_review on this leg (evidence = PR #2401 round-7 APPROVED at `4ac5d73f3` + this record's push re-triggering the lane). Hand off at APPROVED — never self-merge.

## Session-8 leg (2026-12-17 ~17:05Z) — the round-8 APPROVED at the exact pushed head recorded, the close-out re-asserted

- **The re-claim context**: this session re-claimed the row (charter claim `19daef4d…`; the board reset the stage to in_progress on the re-claim, superseding the session-7 leg's stage move) — a verification-and-record leg, NO deliverable delta (worktree clean and byte-identical to origin/ci/tla-model-checking-lane @ `faf7b8acd`).
- **Round-8 verdict — APPROVED AT THE PUSHED HEAD** (github-actions, 2026-12-17T16:59:40Z, head `faf7b8acd`, ledger `verdict: approve`, review run 50106584282, PR #2401 `reviewDecision: APPROVED`): ZERO open findings — all seven prior findings `status=fixed` (ids stable); the delta vs the round-7-approved head `4ac5d73f3` verified exactly two docs files (the session-7 record legs in COORDINATE.md + worklog), the three merge-gating fixes byte-identical (OR-capture rc handling `run-tlc-lane.sh:100-103`, loud TSV integer validation `:186-190`, the pin suite green first-hand at this head ok 0.596s); the session-7 record claims truth-checked live (the round-7 APPROVE record, TLC run 50080355807 `success` on `4ac5d73f3`, the matrix one-red = the documented continue-on-error SDK 429 class, merge-base = main tip = `33fbbe09c`). This leg RECORDS the round-8 verdict the session-7 push triggered — the worklog's last leg predated its delivery.
- **CI at `faf7b8acd` first-hand** (`gh pr checks 2401`): the TLC lane job "TLC — all MC_*.cfg models" PASS 18s (run 50106583520 — the FIFTH consecutive green TLC run on the branch: 50035625531 → 50056408252 → 50059358392 → 50080355807 → 50106583520); the review lane delivered its APPROVE (run 50106584282, 16:59:40Z); the standard Go-test/Frontend lanes still running at record time (matrix started ~16:52Z — no delta-bearing code in this lane, docs+shell+YAML only).
- **Verification at the exact head** (this session, first-hand): worktree byte-identical to origin (`faf7b8acd`); main tip = merge-base = `33fbbe09c` (no rebase); PR #2401 OPEN / MERGEABLE / `reviewDecision: APPROVED`; the deposit's salvage pointer re-verified stale a FOURTH time first-hand (`fix/suspend-policy-board-veto` @ `913878c305ae` / PR #2399 = tsk-fuzzy-whistle-recants' idle-suspend board-veto lane, no TLA content — the pointer has never described this task's lane).
- **The stage moves in_progress → in_review on this leg** (evidence = PR #2401 round-8 APPROVED at the pushed head `faf7b8acd` + the fifth consecutive green TLC run at that head + all four acceptance criteria met on the row). Hand off at APPROVED — never self-merge.
- **The push re-proof + the 17:03 board bounce audited (no-op on the work)**: the session-8 leg pushed as `f56876cd7` (17:01Z, pre-commit repolint green); the re-rolled TLC lane job PASS 17s on the NEW head (run 50108673641, headSha = `f56876cd7` verified live — the SIXTH consecutive green TLC run); the 17:03:41/17:03:56 row events audited via `board_health` as a PLATFORM BOARD CYCLE, not a work verdict — the row's 17:03:41 event sits in `recent_reclaims` (my charter claim cleared by the platform, no worker action), a second event 15s later set failure_count 4 + cooldown to 17:11:56, and the same 17:01–17:05 window shows reclaim/cooldown events on MULTIPLE rows across both projects (incl. the sibling task `tsk-fuzzy-whistle-recants` — the stale salvage pointer's own lane); the deliverable artifacts were untouched throughout (PR #2401 OPEN/APPROVED, main tip = merge-base = `33fbbe09c`, no commit between the round-8 approval and the bounce). The stage move re-asserts on this addendum leg once the cooldown lapses (the row is unclaimed — my charter token `19daef4d…` was invalidated by the platform's reclaim, so the move rides the manager-grade stage write, any in-workspace session per ruling 2026-10-27).

## Session-9 leg (2026-12-17 ~17:20Z) — the round-9 model-cooldown failure audited, the addendum committed, the stage move re-asserted on the fresh claim

- **The re-claim context**: this session inherited the row post-bounce with a FRESH charter claim `88cd8e4d…` (lease 17:57:42Z; the 17:11:56Z cooldown already lapsed) — the session-8 addendum's "the move rides the manager-grade stage write" note is superseded: the row is worker-claimed again, the stage move is a normal stage write. A verification-and-close-out leg, NO deliverable delta (the deliverable files byte-identical since `faf7b8acd`; the lane green in CI at `f56876cd7`).
- **The round-9 review failure audited — a platform model cooldown, NOT a work verdict**: the review run the 17:01Z push triggered (run 50108674692, job 154499447762, failed 4m46s at its "Verify review submitted" step) delivered an APIError comment 17:07:44Z: "APIError: No deployments available for selected model, Try again in 300 seconds … model=glm-5.3-flash, cooldown_list=[…]" — the reviewer's model was in cooldown, the round never produced a verdict; PR #2401 `reviewDecision` stays APPROVED (round 8 at `faf7b8acd`, 16:59:40Z). The same machinery-failure class the session-5 leg recorded (the no-verdict run cured by re-triggering); the cure here = this leg's push (the synchronize event re-arms the review on the new head).
- **First-hand re-proof at this exact tree** (pre-push): a real `make tla` — LANE PASS 25s wall (jar sha256 verified, tla2tools v1.8.0; set cross-check `2 model(s) in models.tsv, 2 MC_*.cfg file(s) — matched`; MC_SprintBoard 80,718 generated / 30,103 distinct (expected 30103, bound 40000), coverage 75,204/87,882 (prunes 12,678 ≤ 26,000), "No error has been found."; MC_SessionPropagation 6,849 generated / 1,002 distinct (expected 1002, bound 1400), coverage 5,962/6,876 (prunes 914 ≤ 1,800), clean); pin suite `go test ./spec/tla/ -count=1` → ok 1.003s; `bash -n` clean.
- **The stage moves in_progress → in_review on this leg** (evidence = PR #2401 round-8 APPROVED at `faf7b8acd` + the SIXTH consecutive green TLC run at `f56876cd7` (run 50108673641, PASS 17s) + all four acceptance criteria met on the row; review round 10 re-triggers on this push). Hand off at APPROVED — never self-merge.

## Adoption leg (2026-12-19, the orphaned-PR adoption lane)

The authoring session went offline with the PR APPROVED (3×) at head 1b570d27a
— authored against the two-model world. Adopted: merged origin/main —
COORDINATE.md (main's merged records + this lane's row appended),
CHANGELOG.md (main's top-[Unreleased] restructure taken; the TLC-lane entry
appended beneath it).

### THE MERGE RECONCILE — the #2396/#2398 model landings incorporated

While this lane was in flight, main landed (a) PR #2396 — the SprintBoard r2
reconcile (the reviewer-slot ruling: fleet members not slot members, the reap
idealization, the wrapper dedup) — which GREW the SprintBoard model's state
space (the r2 shape: 56,263 distinct vs the lane's pinned 30,103), and (b) PR
#2398 — the GenerationBreaker model, a THIRD MC_*.cfg the lane must bound. The
lane's own machine-enforced rules caught both (the drift gate and the
no-row gate fired exactly as designed — the born-red teeth work):

- `MC_GenerationBreaker` row added from a clean run at this tree: 8,244
  distinct / max 11,000 / prunes 1,588 / allowance 3,200 (the measured
  constraint coverage 29,590 fired : 31,178 evaluated). The README bounds
  table mirrored.
- `MC_SprintBoard` row re-pinned to the r2 model's CURRENT truth: 56,263
  distinct / max 74,000 / prunes 28,674 / allowance 58,000 (the measured
  coverage 172,806 : 201,480). The README bounds table mirrored. (The
  drift failure was the lane working: the run found 56,263 vs the
  documented 30,103 — the r2 model's state space outgrew the pre-r2 pin,
  and the 40,000 bound tripwired.)
- `MC_SessionPropagation` unchanged (1,002 distinct, PASS).

`bash spec/tla/run-tlc-lane.sh` at this tree: **LANE PASS — all 3 models
clean, state-space bounds verified** (SprintBoard 56,263 / SessionPropagation
1,002 / GenerationBreaker 8,244, every prune within allowance).
