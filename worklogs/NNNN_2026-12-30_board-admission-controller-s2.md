# Worklog: Design 0082 S2, the board admission controller (`flat` policy)

**Date:** 2026-12-30
**Session:** Implement design 0082 §11 S2 (`tsk-rational-papaya-puzzles`): one admission decision
point that every story-claim mint site calls, behind the per-decision instance setting
`board.admissionPolicy` (`legacy` default, `flat`). Worktree `/workspace/wt-0082-s2`, branch
`feat/0082-s2-admission-controller`, from origin/main `b79b85b41`.
**Status:** PR open; CI pending.

---

## Objective

Ship the S2 scope of design 0082 exactly (§11): `admitctl.go`, the single census and
`seatHeldWhere`, the owner lock (try-lock for drives, `lock_timeout` + the per-replica HTTP
semaphore), cached physical verdicts, `claimInProject` in the order Admit → candidate →
escalation → evict → grant, the seat-class columns and the claim_token-writer lint, M4/M5
continuations, M7/M8, the narrow fairness belt, the inline fleet eviction, M3 at the owner
level, the empty-project exclusion and the policy setting. Legacy stays decision-equivalent.

---

## Work Completed

- **Migration 000079** (`tasks.claim_admission`, `admission_queued_at` + the one-representation
  CHECK).
- **`pkg/board/admitctl.go`**: policy read, owner lock, census, `admitTx` (Admit),
  `allocShares`/`unfairSibling` (the MF-1 belt), `DriveOwner`/`driveOwners`, the mint-site
  adapters (M2/M3/M7/M8). Owner-keyed SQL lives only here
  (`TestKill_SourceLevelOwnershipPins` holds).
- **`engine.go`**: `claimInProject` (queued rows first, then the candidate, escalation without
  eviction, eviction, grant); claimOnce's escalation and grant arms extracted
  (`escalateAtCapTx`, `grantCandidateTx`) and shared, legacy order unchanged.
- **`quota_evict.go`**: the flat victim (fleet `seatHeldWhere`, unpaused, reserve last, `FOR UPDATE
  SKIP LOCKED`) and the flat sweep arm on the same census under the workspace lock.
- **Class bookkeeping at every claim_token writer** (all policies, inert under legacy) and
  `claim_admission_lint_test.go` (pairing rule + a ratchet for the §4.7 pause/queued-term rule,
  whose terms are S2b's).
- **Setting** `board.admissionPolicy` (schema v25, canary twins), wired in `app.go` for both the
  drive service and the reconciler service.
- **Health panel**: under `flat` the slot-gate condition is
  `admitted_in_use − verdict_bounces ≤ worker_slots` (the fail-verdict bounce keeps #2720's
  exemption under both policies), with the M7 overshoot reported beside it (`admitted_in_use`/`continuation_in_use`, omitted under
  legacy).

## Owner simplification (2026-12-30), applied in revision 2

The story description gained two owner rulings after the first push: a fail verdict (M4) and the
closed-unmerged drift re-entry (M5) re-queue to backlog (`tsk-torrid-pulley-types`), the
dead-implementer fallback is removed, and the coupling resume (M7) is the only continuation. So
the revision removes the M4/M5 continuation paths (held bounces, the drive's continuation
lander, the M5 fleet gate), `continuation_credit`/`continuation_pending_at`, the 2× project
bound, and their tests (§8.2.9, the M5 leg of §8.2.23, the verdict-channel semaphore pin); the
verdict bounce and the drift re-entry are main's under both policies.

## Tests

- `admitctl_0082_integration_test.go`: §8.2.2-6, 11, 12, 14, 15, 17, 18, 22, 23, the M3 deny pin and
  `TestAdmit0082_FlatSlotGateHealth` (review round 2: the flat health shape). Each was
  checked red under `legacy` (= main's decisions) and green under `flat`, in both `TestBoardSuite`
  and `TestBoardSuiteConstrainedPool`.
- `admitctl_parity_0082_integration_test.go`: decision parity at the live cap 12 on a corpus
  recorded from the live board (`testdata/admission_parity_corpus_2026-12-30.json`), 30 derived
  states, 201 decisions per policy, identical.
- Full `pkg/board` integration suite under `legacy`: green.
- Audit: the full `TestBoardSuite` under `flat` (`BOARD_ADMISSION_POLICY=flat`, a new harness
  knob): green — every existing pin passes under `flat` too (revision 2).

## Deviations from the doc (noted in the PR)

- §8.2.2 parks the racers on a new `claim.post_census` seam (after the owner census) instead of
  `claim.pre_mint`, which on main sits before the census and so does not reproduce §1.3.1
  deterministically.
- `continuation_overshoot_total` ticks when an M7 lands with a level above its cap (what §8.2.15
  and the decision-9 revisit trigger need); the rule 4 bound would never tick in §8.2.15.
- M8 checks count caps only (§11's wording); §4.2's prose also mentions physical gates.
- The drive's pick stays epic min-vft across the owner's projects (S3 adds fair share), so the
  fairness belt applies to agent `task_start` only.
- M6 (resume re-admission) is S2b: the inline eviction in Admit covers its origin, but no resume
  path calls it yet; §8.2.23 covers M3/M7/M8 and human `task_start` (its M5 leg was removed in
  revision 2).
- The victim predicate excludes effectively paused rows (§8.2.17) although the census pause term
  is S2b's.
- Migration first numbered 000074; renumbered to 000077 (main's next free number) when merging main, which took 000074–000076; renumbered again to 000079 when main took 000077 (session_index_orphaned) and 000078 (workspace_orchestrator).

## Next

- Rebase onto #2720 when it merges: the legacy bounce keeps #2720's verdict exemption; the flat
  bounce keeps the continuation rules.

## Review rounds

- Round 0: verdict-channel admission scope (superseded by revision 2: the verdict bounce no longer
  takes an admission), the lock-wait savepoint (kept for M3/M8), the M3 deny pin, the SprintBoard
  scope note.
- Round 2: the flat health pin above; the `board.admissionPolicy` admin description, the OpenAPI
  `continuation_in_use` description and the seat-class comment's migration number corrected to
  revision 2.
