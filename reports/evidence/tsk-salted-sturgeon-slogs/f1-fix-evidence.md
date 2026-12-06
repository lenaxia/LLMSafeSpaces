# #2203 — F1 fix evidence: the wait-freeze root cause, born-red verification (Phase 1)

Story `tsk-salted-sturgeon-slogs` (the F1 fix + the re-soak). Branch
`fix/2203-userwait-wedge-freeze`. This record is Phase 1's evidence: the
defect mechanism (pinned to code, matched to the soak's timestamps), the
fix, and the born-red verification. The re-soak's own record lands here
after the fix deploys (Phase 2).

## The defect — the wait never reached the wedge arm intact

Soak input (the first soak's M2 failure, `tsk-pristine-mosaic-puzzles/soak-review.md`):
the row declared `board_wait{waitOn=user}` at 19:25:38Z and hit the wedge
verdict at 20:10:58Z — "reclaimed-as-wedged 45 minutes into a documented
owner-wait".

The 45 minutes identified the writer: the `pendingCoupling` RESUME half's
lease re-arm is exactly `LeaseDuration` (default 2700s). The full chain,
every step pinned to the code that took it:

| Time | Actor | Code | Effect |
|------|-------|------|--------|
| 19:25:38 | the worker | `wait.go declareWaitTx` | `pending_input=true`, `pending_origin='worker'`, `wait_on='user'` — the declared wait |
| ~19:25:50 (next sweep) | the coupling's resume half | `reconciler.go pendingCoupling` resume scan + write | ask registry holds NO asks (a declared wait waits on the OWNER — invisible to the registry) → pre-fix, no reason guard on the exit: the flag/wait_on/wait_reason CLEARED, lease re-armed to ~20:10:50 |
| 19:34:50 | rc1 quiet arms | `decideVictimV2` → `p.send` → `stampLadderNudgeTx` | the row (now unflagged, lease due) is nudged; the stamp's `GREATEST(lease, now()+window)` keeps 20:10:50 |
| 20:10:50→58 | the v2 silence verdict | `decideVictimV2` default arm → `ladderWedge` write | lease lapses; live sentinel, no post-sentinel heartbeat → `stage=failed`, `pending_origin='escalated'`, claim cleared — M2's false wedge |

The victims scan (`NOT t.pending_input`) was never the hole — the wait was
destroyed upstream by a sweep arm that had no business touching it. The
stage half of the coupling carries the declared-reason guard (#2127 r2);
the resume half never got it.

## The fix — four writes, one contract

The contract: **the wait's exit is the advance-or-declare contract** — a
row in a declared user-wait is immune to the wedge clock; the row sits
until the wait resolves or the manager moves it.

1. **Root cause** — the resume write (+ the resume-side F2 ask-loop
   escalation predicate) gains the composer-prefix guard
   (`wait_reason LIKE 'worker session holds%'`): the coupling resumes only
   the parks IT staged. A declared wait and the alias's reason-less flag
   (`wait_reason` NULL) are never the coupling's to clear.
2. **The verdict belt** — the `ladderWedge` write re-checks
   `NOT pending_input` at the verdict site (the charter's literal
   instruction; both graphs share this write).
3. **The nudge arm** — `stampLadderNudgeTx`'s post-commit stamp gains the
   same check (a wait in the scan-to-stamp gap is never overridden by a
   sentinel).
4. **The reclaim half** — `reclaimFailedNudgeTx` gains the same check
   ("no nudge, no reclaim while a human is awaited").

## Born-red verification (local PG harness, zonky PG16 :5433, migrations applied)

Pins in `pkg/board/wait_freeze_2203_test.go`, run on the PRE-FIX tree
first:

- **2203-A** RED: a declared wait over a quiet ask registry — `Resumes=1`,
  the wait destroyed (flag cleared, dress gone).
- **2203-B** RED — the charter's pin: declared user-wait + an EXPIRED
  nudge clock (live unanswered sentinel 10m old, last heartbeat before it,
  lapsed lease) — sweep #1's coupling destroyed the wait, sweep #2 landed
  the wedge: observed `stage=failed`, `pending_input=false`, claim
  cleared, a `resume` event minted. The production chain reproduced
  locally, end to end.
- **2203-D** RED: the alias's reason-less flag auto-resumed (`Resumes=1`).

On the FIXED tree all four pins GREEN, with the control legs proving the
machinery intact: the same row shape MINUS the wait still wedges
(2203-B's control), and the coupling's own ask-park still auto-resumes
when the asks resolve (2203-C, the #2127 contract).

Full battery: `go build ./...`, `go vet ./...`, `make fmt-check` clean;
the FULL pkg/board integration suite green (99.587s).

## Review round r1 (CLOSED) — the discriminator is reserved at the verb

The AI review (CHANGES_REQUESTED at head `c473f4f86`, round 0) found the
one gap that survives adversarial review: the resume guard's prefix
discriminator was FORGEABLE — `validateWaitReason` accepted a declared
reason beginning with the composer's phrasing (`worker session holds…`,
worker-visible on board_health/reads), and the first quiet-registry
sweep would have treated that declared wait as a coupling park and
destroyed it — the #2203 defect class resurrected through one imitable
prose prefix (no adversary required, only an LLM echoing observed
platform phrasing).

Fix: `DeclareWait`/`validateWaitReason` refuses a reason carrying the
platform prefix — the reserved-namespace discipline; the discriminator
stays single-key and unforgeable at the only writer that could forge
it. Pins added: 2203-E (the refusal, both wait classes, the reworded
reason passing) and 2203-F (the F2 ask-loop escalation arm's narrowed
predicate — a declared wait on an exhausted ask-episode budget is
never escalated out of its wait; the coupling's own park still is).
Full suite re-verified green on the r1 tree (79.818s).

(A sibling fix attempt on the issue thread — branch
`opencode/issue2203-20261206223807` — never landed: its push failed
("could not read Username", the run's own error comment); this PR's
round-1 hardening adopts its recorded design choice, the prefix
reservation at the verb.)

## Phase 2 readiness (the re-soak — recorded here, executed post-deploy)

- **Activation method: FORCE ROLL** — the owner's directive, recorded at
  the lane-4 handoff: ONCE, this fleet, only AFTER the fix deploys
  (forceRoll on unfixed code re-fails M2 on the same bug).
- Sequence: v0.44.28 release prep (#2202 pattern) → ops bump (#2950
  pattern) → forceRoll → the window opens on the activated fleet →
  `scripts/soak-review.sh review <start> <end>` (snapshots at both ends,
  `pod-ips.txt` refreshed after the roll).
- The three metrics must be non-vacuous (the first soak's M1/M3 were
  vacuous on zero activation). M2 is the hard gate: zero false-wedge
  escalations, the fix verified in production.
- The v1 retirement re-decides on the re-soak's verdict; the current
  record stands at NO-GO/HOLD. Nothing deletes before a GO.
