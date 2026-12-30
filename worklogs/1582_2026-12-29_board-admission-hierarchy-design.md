# Worklog: Design 0082, a hierarchical admission controller for board claims

**Date:** 2026-12-29 (owner decision applied 2026-12-30)
**Session:** Write and iterate design 0082 (PR #2715) for the v0.44.82 starvation incident:
release-blocking story `tsk-insular-teapot-tasks` sat at 0/1 project slots because the per-user
claim cap was full across the owner's workspaces. Worktree `/workspace/wt-admission-design`,
branch `design/0081-board-admission-hierarchy` (named before the renumbering), from origin/main
`5d1fa57aa`.
**Status:** Complete. The design is reviewed (four cluster-side rounds) with the owner decision of
2026-12-30 applied. Awaiting owner sign-off on the PR; not merged.

---

## Objective

Write a reviewable design (no implementation) that replaces four independent flat claim caps
with one admission controller over owner → workspace → project → epic. Every file:line cited had
to be verified against origin/main.

---

## Work Completed

### The design doc

- `design/0082_2026-12-29_board-admission-hierarchy.md` covers:
  - **current state** (§1-§3): verified code anchors, the M1-M8 mint and park-exit sites, two
    cap races, two quota-eviction bugs, and an eviction/advisory-lock deadlock;
  - **design** (§4): the single census, weighted max-min fair share with floors, the four seat
    classes (`admitted`, `continuation`, `reserve`, `queued`), the per-owner advisory lock,
    pause = suspend, and the preserved 12-21 quota eviction;
  - **edge cases** (§6) and **rollout** (§7): a per-decision `board.admissionPolicy` setting with
    `legacy` / `flat` / `hierarchical`;
  - **proof** (§8): a TLA+ `BoardAdmission` model with seven lane-enforced negatives, plus 24 PG
    tests;
  - **stories** (§11): the incident cut S1 → S2 → S3 + S4a;
  - **owner decisions** (§12) and the **review response** (§13.1-13.6).
- Renumbered from 0081 to 0082: "design 0081" is already cited in code and in
  `spec/tla/TurnLifecycle.tla` for the turn-lifecycle note.

### Review rounds (§13)

- **Round 1:**
  - pause = suspend, with a queued resume that keeps its session;
  - the eviction ruling preserved on the single census;
  - the lock and pool fixes;
  - continuation bounds;
  - TLA+ fairness;
  - the reserve moved into the incident cut.
- **Round 2:**
  - the two ungated park exits (the coupling resume, M7, and the worker retraction, M8);
  - the watchdog lease writer;
  - the eviction victim and sweep;
  - the `claimInProject` order;
  - the pi pause-mode abort;
  - liveness checked directly.
- **Renewer pin (cluster side, from logs):** the live paused-row leases came from RC1's event-wait
  hold renewing each row seconds before it was paused (a pause race). That led to the
  `freezeLeaseSQL` pause/queued terms.
- **Round 3:**
  - the narrow fair-share belt;
  - M7's concurrent bound (owner worst case 15 + P);
  - M8 queue-on-denial with one queued representation;
  - the fleet outside the drive;
  - the `freezeLeaseSQL` split.
- **Final check:** `NoOverShareWhileSiblingBelow` became "past its share" and excludes M8.
- **Owner decision (2026-12-30):**
  - Q1-Q4 and Q7-Q9 decided as proposed;
  - Q5 (spend cap), Q6 (bottleneck-derived cap sizing, the 32 fuse, the CI pool, the rate-limit
    cap, stories S7a-c) and Q10 (a per-handoff agent cap) removed with their scope;
  - §5 cut down to a short out-of-scope note.

---

## Key Decisions

- **The controller enforces the configured caps; it does not derive them** (owner, 2026-12-30).
  The per-owner claim cap stays an operator setting, live at 12 (ops-prod #46/#47).
- **One per-owner advisory lock, not SERIALIZABLE and not a seat ledger.** Every level the
  incident needs lies inside one owner's subtree. A ledger would reopen #2636's count-drift class.
- **Pause = suspend:** the turn is aborted, the session kept, the seat released at once. The
  alternative (release the seat but let the worker run) would let real concurrency exceed every
  cap.
- **The coupling resume (M7) is an accounted continuation, never refused.** The harness turn
  proceeds whatever the board decides, so a refusal would only undercount.
- **The 12-21 quota eviction is preserved.** A full fleet makes the mint evict; it never makes a
  workspace ineligible.

---

## Assumptions (Rule 7)

Recorded in the doc's §10, each stated and validated or marked:

- **CONFIRMED:** `lock_timeout` covers advisory-lock waits (PostgreSQL documentation).
- **CONFIRMED:** the opencode abort does not archive the session.
- **OPEN:** the pi abort, until the pause-mode abort lands.
- **INFERRED:** the census cost at owner scale.
- **Conditional:** liveness holds if bypass admissions between pick-driven handoffs are finite.

---

## Blockers

None. Owner sign-off on PR #2715 is the next gate.

---

## Tests Run

None. This is a docs-only design PR. Verification was by reading code against origin/main
`5d1fa57aa`:

- `grep` and `sed` reads of every cited file:line;
- GitHub Actions API run counts for the CI measurement (712 runs, up to 95 open at once,
  2026-12-28T18:00Z to 12-29T10:00Z);
- the PostgreSQL `lock_timeout` documentation.

The gitleaks and repolint pre-commit hooks passed on every commit.

---

## Next Steps

- After sign-off, file the stories in §11, in order:
  1. **S1:** `waiting_reasons` plus holder naming, the metrics and alert, and making the API's
     metrics scraped in production.
  2. **S2:** `pkg/board/admitctl.go` with `Admit`, `DriveOwner`, the single census and
     `seatHeldWhere`, the owner lock, `claimInProject` in the order Admit → candidate →
     escalation → evict → grant, and the `claim_admission` columns plus the claim_token-writer
     lint.
  3. **S3:** `alloc`, `pick` and the round-robin floor.
  4. **S4a:** the 1-seat human reserve.
- Each story pins its §8.2 tests born-red first (#2416).

---

## Files Modified

- `design/0082_2026-12-29_board-admission-hierarchy.md` (new)
- `worklogs/1582_2026-12-29_board-admission-hierarchy-design.md` (new; this file)
