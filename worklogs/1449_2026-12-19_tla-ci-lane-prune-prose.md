# Worklog: The TLC lane README's bounds prose — the carried advisory fixed forward

**Date:** 2026-12-19
**Session:** tsk-tonal-cyclone-thirsts — the TLC model-checking CI lane's post-merge advisory fix (the rounds-10/11 carried `readme-prune-prose-stale`)
**Status:** Complete (handed off at in_review — never self-merge)

---

## Objective

The task's deliverable (the TLC model-checking CI lane) MERGED as PR #2401
(squash `d1abf9587` on main, 2026-12-19 ~13:30Z) with review rounds 10 and 11
APPROVED and zero open merge-gating findings — but both rounds carried one
advisory docs-truth finding, `readme-prune-prose-stale`, unwaived: the
bounds-contract bullet's prose parenthetical in `spec/tla/README.md` still
cited the pre-r2 prune counts ("~2× the current prune count: SprintBoard
12,678, SessionPropagation 914") and omitted GenerationBreaker entirely. The
lane's drift gate checks only the table counts (the machine-enforced
TSV↔README contract), so this prose drift shipped green — the exact hole the
advisory names. This session fixes it forward with MEASURED numbers.

---

## Work Completed

### The salvage pointer verified first-hand (fourth independent verification, still foreign)

The charter's salvage handoff pointed at branch `fix/suspend-policy-board-veto`
@ `913878c305ae`, PR #2399. Verified live, not trusted: PR #2399 is MERGED and
belongs to ANOTHER task (tsk-fuzzy-whistle-recants — the idle-suspend
board-pending veto). It contains nothing of this lane. The real state for this
task: PR #2401 (head `2b1482f9b`, branch `ci/tla-model-checking-lane`) MERGED
via squash `d1abf9587` on main; review rounds 10 (12:49:03Z) and 11 (13:28:05Z)
APPROVED on the reconciled heads; the final CI run on the PR green incl. the
"TLC — all MC_*.cfg models" check. The only open item across all eleven review
rounds = the carried prose advisory.

### The advisory fixed with measured numbers

- Re-measured first-hand at the merged main (branch
  `docs/tla-lane-prune-prose-fix` off origin/main @ `ffe345110`): a real
  `make tla` — **LANE PASS**, jar sha256 verified (tla2tools v1.8.0), all
  three models clean: SprintBoard 192,648 generated / **56,263 distinct** /
  coverage 172,806 : 201,480 (**prunes 28,674** ≤ 58,000); SessionPropagation
  479,162 generated / **56,613 distinct** / coverage 406,466 : 479,575
  (**prunes 73,109** ≤ 147,000); GenerationBreaker 30,133 generated /
  **8,244 distinct** / coverage 29,590 : 31,178 (**prunes 1,588** ≤ 3,200).
- `spec/tla/README.md` — the parenthetical updated to the measured truth:
  "~2× the current prune count: SprintBoard 28,674, SessionPropagation
  73,109, GenerationBreaker 1,588". The prose now matches the table the lane
  enforces (and matches the `models.tsv` allowances, each ~2× the measured
  prune count). No table/TSV change — the counts themselves were already
  current.

---

## Key Decisions

- **Measured numbers, not derived ones** — the parenthetical's numbers are
  taken from the same real run that proves the lane green at this tree, not
  from the allowance arithmetic (147,000 / 2 = 73,500 ≠ the measured
  73,109; the allowance has headroom by design). Writing derived numbers
  would re-create the drift class the advisory names.
- **Fix-forward on a fresh branch off main** — PR #2401 merged via squash, so
  the merged branch cannot carry a follow-up commit without either a
  forbidden force-push (README-LLM.md rule 10) or a history-confusing merge
  of the squash duplicate. A fresh `docs/tla-lane-prune-prose-fix` branch off
  origin/main carries the one-file fix + this worklog + the CHANGELOG/
  COORDINATE legs.

---

## Blockers

None.

---

## Tests Run

- `make tla` (spec/tla/run-tlc-lane.sh, tla2tools v1.8.0 sha256-verified) —
  **LANE PASS: all models clean, state-space bounds verified** (the exact
  counts above; the run log pinned in the PR body).
- `go test ./spec/tla/ -count=1` — ok 0.541s (the 19-function stub-TLC pin
  suite: bash syntax, every failure mode, the closed-set arms, the malformed-
  TSV die, the TSV↔README table contract, the entry-point agreement).
- `bash -n spec/tla/run-tlc-lane.sh` — clean.

---

## Next Steps

- Open the advisory-fix PR; the review lane owns it from in_review.
- The row (tsk-tonal-cyclone-thirsts) moves to in_review with both artifacts:
  the MERGED deliverable PR #2401 (squash `d1abf9587`) and this advisory-fix
  PR. Hand off at APPROVED — never self-merge.

---

## Files Modified

- `spec/tla/README.md` — the bounds-contract parenthetical updated to the
  measured prune counts (SprintBoard 28,674, SessionPropagation 73,109,
  GenerationBreaker 1,588).
- `worklogs/1449_2026-12-19_tla-ci-lane-prune-prose.md` (NEW — this file).
- `CHANGELOG.md` — [Unreleased] Fixed entry for the advisory fix.
- `COORDINATE.md` — the tsk-tonal-cyclone-thirsts row's post-merge leg.
