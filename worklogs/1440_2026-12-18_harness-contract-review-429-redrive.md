# Worklog: the harness-behavior contract's 429-redrive leg — the review round's relay-429 death adjudicated, the round-bringer re-push (tsk-robust-kelp-endures)

**Date:** 2026-12-18
**Session:** the re-drive's continuation — claim `592bcb14` (attempt 3), stage `in_progress` after the 03:31:26Z bounce
**Status:** Complete

---

## Objective

The re-drive leg (2026-12-18 ~03:0xZ) had rebased the branch onto origin/main `9591d40d6`, pushed `91c138f5d`, and moved the story to in_review riding PR #2397. Four minutes later the board recorded a failure (03:31:26Z, failure_count 4) and the story returned to `in_progress` under this leg's fresh claim. Objective: adjudicate the failure, restore the review round on the final head, hand off at in_review.

## Work Completed

### 1. The failure adjudicated — the contract's own class 1 fired on the contract's review

PR #2397 state at pickup: OPEN, MERGEABLE, head `91c138f5d`, all three acceptance criteria met, one carried APPROVED (github-actions[bot], 2026-12-17 06:51:41Z at `0a5905af3`) — and the `review / review` check RED at the head (run 50217255271).

The run's log (job 154875935323, pulled via the API) shows the reviewer session died mid-run with **zero output**:

```
2026-12-18T03:31:41Z  responseBody: {"error":{"message":"No deployments available for selected model,
  Try again in 300 seconds. Passed model=glm-5.3-flash. pre-call-checks=True,
  cooldown_list=[2a6ba348…]","code":"429"}}
2026-12-18T03:31:41Z  APIError: No deployments available for selected model …
2026-12-18T03:31:42Z  ##[error]Process completed with exit code 1.
```

- The opencode reviewer's own model (`glm-5.3-flash` via the LiteLLM relay) hit the **provider-capacity 429** — `No deployments available … Try again in 300 seconds`, a relay cooldown. The session produced no review and no comment: `Channel review: no official bot verdict against HEAD`; `Channel comment: no sha-matching verdict marker found`; `No review-shaped comment to salvage`; the bounded retry was gate-skipped (`First pass has lived 1m` — below the structural-failure retry threshold).
- Final job error: `no verdict delivered on PR #2397 against HEAD 91c138f5d… through either channel (official review OR marker comment). Attempts: 1 run + 1 salvage + 1 retry.`
- The board's failure timestamp (03:31:26Z) precedes the job's completion (~03:31:46Z) by ~20 s — the bounce was **not** check adjudication; it is attributed to the same 429 window taking down the re-drive worker's own session (the same relay, the same model family — the class-1 shape live on the worker lane). Both deaths sit inside one 03:27–03:41 relay outage window.

**Classification: the verdict-delivery infra family, 429-subclass — instance #3 on this PR** (d6f4c8b35: no verdict posted; 351b8f8d0: synchronize dropped, zero runs; 91c138f5d: the reviewer's relay-429 death). This is precisely the contract's OWN pinned class 1 (provider-capacity 429s surfacing as empty turns — "flash 'No deployments', relay free-tier", §4.1 row 1) firing on the review lane that gates the contract itself; the doc's failure frame (§0.1) is its live instantiation.

### 2. The lever chosen — the records push as round-bringer

Per the workflow's documented levers (`pr-review.yml` header): `workflow_dispatch` is the #1844 fault-comment arm, NOT a review round (the reusable job is pull_request-only); the round-bringers are a push re-firing `pull_request: synchronize` or an admitted `/review` comment. Chosen: this leg's records push (below) re-fires the synchronize round on the final head — the relay's 300 s cooldown had elapsed by push time; the `/review` fallback (admitted for `agentic-actor-coder[bot]` via ai-comment.yml's exact-login arm) stays in reserve if the fresh round dies the same way.

### 3. Records (no deliverable content change)

- This worklog.
- `COORDINATE.md` row: the REV-3-OPEN status cell gains the 429-redrive leg summary; date bumped to 2026-12-18.
- `docs/harness-behavior-contract.md` UNCHANGED — the deliverable is complete (verified at pickup: 9 behaviors B0–B8 × 2 harnesses × 4 seam levels incl. the L4 render seam; §4.1 all 16 classes; §6 the per-behavior per-tier suite matrix with the #2403 landed-suite citation; the #2385 rev-3 correction applied), the board's acceptance criteria all met.

## Key Decisions

- **Adjudicate from the log, not from the check name.** "Verify review submitted" failed for a delivery reason (the reviewer's model died), not a review reason — the distinction (infra class vs. finding) is what keeps the carried APPROVED's substance authoritative and avoids re-review loops on an empty lane.
- **Do not move to in_review with a red round.** The stage move rides the fresh round's verdict on the final head (the standing posture since the recovery leg); a move on a red check would invite the same bounce this claim was minted to fix.
- **No CHANGELOG entry:** doc content is unchanged this leg; the rev-3 entry already carries it.

## Hand-off posture

Records pushed → the synchronize round fires on the final head → bounded watch (~12 min) for the verdict → `board_move_stage → in_review` (evidenceUrl = PR #2397). If the fresh round dies the same relay death: wait out the 300 s cooldown, then the `/review` comment as the app identity (the documented orchestrator outage fallback, admitted via the exact-login arm) — never a verdict forged by the worker.

**Status: in_progress → in_review on the round's outcome — never self-merge.**
