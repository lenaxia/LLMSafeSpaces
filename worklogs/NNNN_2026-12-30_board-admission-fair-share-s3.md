# Worklog: Design 0082 S3, weighted fair-share floors and the seat handoff (`hierarchical`)

**Date:** 2026-12-30
**Session:** Implement design 0082 §11 S3 (`tsk-lacy-bloom-snorts`): `alloc`, `pick`, round-robin
when floors oversubscribe, `board_admission_last`, default weights, the `fair_share` waiting
reason, and the `hierarchical` value of `board.admissionPolicy`. Worktree `/workspace/wt-0082-s3`,
branch `feat/0082-s3-fair-share`, stacked on S2 (`feat/0082-s2-admission-controller`, #2723).
**Status:** PR open; CI pending.

---

## Objective

Under `hierarchical`, the owner drive hands a freed seat to the child furthest below its share at
every level (owner → workspace → project), every child with ready work gets a floor seat, and
oversubscribed floors take turns. `legacy` stays the default; `flat` is unchanged.

## Work Completed

- **Migration 000078** `board_admission_last` (node_kind, node_id, last_admitted_at): the
  round-robin cursor (§4.3). S2 shipped migration 000077 (renumbered from 000074) without it, so it lands here.
- **`pkg/board/admitctl_share.go`**:
  - `allocShares`: §4.4.1 weighted max-min with floors (moved from `admitctl.go`, unchanged).
  - `shareTree`: one decision's shares from the single census. Default weights (§4.1):
    workspace 1, project `worker_slots`. A workspace's capacity is its owner-level share (one
    seat when the owner level is oversubscribed).
  - `pick`: §4.4.2, the eligible child with the lowest `in_use / share`, then the oldest
    `last_admitted_at`, then id. §4.4.3 when oversubscribed: zero-holding children first, then
    the oldest stamp.
  - `unfair`: §4.4.4's narrow belt on the same tree. `unfairSibling` (agent `task_start`, S2) is
    now a thin wrapper, so it behaves as before.
  - `stampLastAdmittedTx`: upserts owner, workspace and project under the owner lock. The drive
    stamps after a grant or regrant, so an escalation never moves the cursor. The other admitting
    sites stamp in `admitTx` inside the caller's transaction.
  - `sortOwnersByLastAdmitted`: the sweep's owner order (§4.4.5 backstop).
  - `fairShareWaiting`: the read edge's `fair_share` reason.
- **`admitctl.go`**: the `hierarchical` policy value (`flatAdmission` is true for it), and
  `driveOwnerStep` uses `pickHierarchicalTx` instead of `pickProjectSQL`'s min-vft order. The
  eligible set is the same predicate as S2's pick (`pickEligibleSQL`), and the chosen project's
  row lock is `SKIP LOCKED` (a locked project joins X).
- **`pause.go` `decorateTask`**: under `hierarchical`, a ready row whose owner is at its cap and
  whose workspace or project is at or over its share while an eligible sibling is below reads
  `waiting_on=fair_share`. The detail is the cap detail plus the belt's sentence naming the next
  recipient. `legacy` and `flat` reads are byte-unchanged. When S1 (`waiting_reasons`, #2721)
  lands, the same code joins that list.
- **Settings**: the `board.admissionPolicy` enum gains `hierarchical` (default still `legacy`),
  schema v26, canary twins.

## Tests

- `admitctl_share_test.go` (pure): policy parse; alloc (the §4.4.6 example, oversubscription,
  weights, no floor without demand); the §4.4.6 handoff on the tree; round-robin ordering;
  5000 random censuses where `pick` never chooses a target `unfair` refuses. That is §8.1's
  `NoOverShareWhileSiblingBelow` for pick-driven admissions, which S6 models.
- `admitctl_share_0082_integration_test.go` (PG):
  - **§8.2.1 (S3 half)** `TestAdmit0082_01_IncidentReplayFairShareHandoff`: cap 8. The first
    freed seat in W1 goes to W2, and the next goes to P_new's release-blocker.
  - **§8.2.7** `TestAdmit0082_07_OversubscribedFloorRoundRobin`: cap 2, three workspaces. No
    workspace holds zero seats for more than K − 1 = 2 pick-driven handoffs, and all three are
    served.
  - `TestAdmit0082_S3_FairShareWaitingReason`: `fair_share` under `hierarchical`,
    `concurrency_limit` under `flat`.
  - `TestAdmit0082_S3_SingleProjectParityWithFlat`: every project of the recorded corpus, seeded
    alone, at caps 1/2/4/12 and 0/1/3 released seats. The decision sequence is identical under
    `flat` and `hierarchical`.
- Red → green: §8.2.1 and §8.2.7 fail under `BOARD_0082_S3_POLICY=legacy` and `=flat` (the
  releasing workspace takes the seat back), and pass under `hierarchical`.

## Review round 0 (at `6802d06be`)

- **fairshare-waiting-per-row-census:** the `fair_share` answer is now resolved once per call in
  the read's shared `modelBatch` (`modelBatch.fairShare`), so a list runs one owner census, not
  one per ready row. Pinned: `TestAdmit0082_S3_FairShareWaitingReason` lists five ready rows and
  asserts exactly one census (red with the per-row call).
- **admit-tx-stamp-unpinned:** `TestAdmit0082_S3_CursorStampedAtEveryAdmission` pins that agent
  `task_start`, human `task_start` and the M3 pending exit each advance the owner, workspace and
  project cursors under `hierarchical`, and that `flat` writes none (red with `admitTx`'s stamp
  removed).
