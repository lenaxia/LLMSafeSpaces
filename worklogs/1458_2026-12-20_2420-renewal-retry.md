# Worklog: #2420 item 2 — the liveness-renewal plane's bounded retry/backoff; exhaustion DEFERS loudly, the consult failure is typed (task tsk-tranquil-sleeper-sweeps)

Epic "#2420 Platform stability residual gap — the six open classes closed at the
root", item **2 — Liveness-renewal plane failures (the #2043/#2128 class)**.
Design `design/0080_2026-12-19_2420-stability-residual-classes.md` §1.2 (the
mechanism), §2 (the file map), §3.2 (the pin map), §5 lane R (the acceptance
criteria). Lane key `liveness-renewal`, worktree
`/workspace/wt-2420-liveness-renewal`, branch `fix/2420-liveness-renewal`.

## The salvage handoff (inherited, verified — not restarted)

A prior attempt was deposed holding pushed work. The handoff pointer named
branch `fix/2420-liveness-renewal` @ `1295f565593e` — verified first-hand:

- the worktree existed at exactly that head, tree clean, **not pushed** (no
  remote branch, no PR — the "pushed work" in the pointer was the local head);
- the branch carried two commits off origin/main @ `3af7a40d4`: the
  COORDINATE.md claim (`19d979a3c`) and the fix commit (`1295f5655`) — the
  latter complete per the design's file map: the per-write savepoint guard
  (`renewalWriteRetry`) over both renewal-plane writes, the consult FAILURE
  typing (`AssigneeObservation.Degraded` + the engine's `consult_degraded`
  defer posture, bounded by the #2043 lapse arm and the #2128 fresh-due-mark
  arm), the whole-sweep abort counter, the full S4 vocabulary end-to-end
  (`lease.{task}.deferred` topic + payload → API sink arm → agentd WARN), and
  the four born-red pins (`TestPin_RP_*` × 4, PG-gated);
- **inherited, not redone**: every artifact of `1295f5655` was verified
  against the design checklist (all four §3.2 pins present and named exactly;
  the compile-time EngineConfig posture, no `api/internal/config` knob — the
  §4.2 serialization rule respected) and re-proven green on this session's own
  PG before any further work.

## The collision (recorded for the lane's honesty — an unattributed git-surgery pass hit this worktree mid-verification)

While this session was running the born-red mutant proof, an UNATTRIBUTED
session performed git surgery in this same worktree (the reflog is the
evidence):

- `09:12:00` — a `git rebase origin/main` (start → two picks → finish)
  producing `5bdb08f50`: the fix commit **faithfully rebased** onto current
  origin/main @ `4015dd2f4` (verified content-identical on all 11 fix files —
  `git diff 1295f5655 5bdb08f50 -- <the fix's file set>` is EMPTY);
- `09:12:40` — `git reset HEAD~1`, dropping the good rebased commit from the
  branch and leaving its content as index/worktree residue;
- between `09:13` and `09:16` — files staged that included THIS SESSION's
  in-flight MUTANT edits (the staged `board.go` carried this session's
  `MUTANT-C` marker verbatim), `reconciler.go` restored to the fix-less main
  version, `board_liveness.go` left unstaged-modified.

The writer has been silent since; no process was observed in the worktree. The
residue contained **zero unique content** (every byte of it is a subset of
`5bdb08f50` or of this session's reproducible mutant edits), so the worktree
was restored with `git reset --hard` to the rebased verified commit:

- `backup/2420-liveness-renewal-verified` = `1295f5655` (the handoff head,
  pinned until the PR merges);
- `backup/2420-liveness-renewal-rebased` = `5bdb08f50` (what the branch now
  is: the verified fix on current main).

Every subsequent result in this worklog is measured on `5bdb08f50`.

## Delivered (inherited commit's shape, re-verified)

### Seam 1 — the per-write savepoint guard (the whole-sweep abort is gone)

`pkg/board/reconciler.go` — `renewalWriteRetry`: each `applyRenewTx` /
`applyLadderDeferTx` attempt runs in its own SAVEPOINT (pgx nested tx); a
fault rolls back to it (the outer sweep transaction keeps every other
victim's work, the FOR UPDATE locks stay held), ticks
`board_renewal_write_retries_total{op}`, backs off
(`RenewalWriteRetryBackoff`, clamped ≤1s — the sweep holds row locks, so the
pause is a bounded micro-pause, never a lock-holding storm), re-attempts up to
`RenewalWriteAttempts` (clamped [1..8], default 3 — the compile-time-default
posture, the #2043 v1 precedent: NO `api/internal/config` knob). Exhaustion is
LOUD: `board_renewal_write_exhausted_total{op}` + the operator warn, and the
caller DEFERS the victim (`holdVictimDeferred` — held: no write, no nudge, no
wedge, no attempt burn; re-decided next sweep with evidence re-consulted). The
pre-fix shape (`return 0, rerr` on both the renew and the defer arm) is what
discarded every decision in the pass on one faulted write.

### Seam 2 — the consult FAILURE is typed, never evidence-absence

`pkg/board/liveness.go` — `AssigneeObservation.Degraded`: a transport fault is
an ERROR, distinct from an honest unknown-session absence (unknown ≠ error ≠
quiet; the #2047 fail-toward-silence boundary unchanged, asserted by the pin).
The hub's degraded arm (`api/internal/app/board_liveness.go`) answers the
typed fact. The engine (`pkg/board/reconciler.go` `decideVictimV2`) routes
`o.Degraded && !v.progressLapsed && !v.dueMarkFresh` to the
`consult_degraded` defer posture (the R4 defer write lands on the STORE plane
— not the faulted one — lease held in place, the nudge slot survives, no
sentinel, no wedge, no attempt burn), BOUNDED by the worker-anchored arms: a
#2043 progress-lapsed worker still takes its quiet arms, a #2128
fresh-due-mark park still gets its nudge this sweep, and the
heartbeat-response arm keeps its row-side authority ahead of the fault.

### The observability arms

- `board_ladder_sweep_aborts_total` — the residual whole-sweep abort surface
  (the scan, the commit, the non-renewal arms' writes, ctx death) is COUNTED;
  pre-fix it was a bare log line (`#2100-R4` rate-bound precedent).
- `board_assignee_consult_degraded_total` — the fault counted unconditionally
  (the liveness seam's own "the degraded state must be VISIBLE" duty),
  including rows the worker-anchored arms still outrank.
- the S4 vocabulary completes end-to-end: `lease.{task}.deferred` topic +
  payload (`pkg/eventbus`), the API sink's deferred arm
  (`api/internal/app/board_lease_events.go`), and agentd's lease consumer
  WARN (`cmd/workspace-agentd/workspace_eventbus.go` — the reclaimed-arm's
  loudness discipline; the default-ack pre-fix would have dropped it unseen).
- the CI run filter (`board-generation-suite`) now carries the four pins.

## Born-red evidence (the mutation proof, first-hand this session)

The pins drive faults through the fix's own kill-test seams
(`rc1.renew_write` / `rc1.defer_write` failpoints + the S8 `rc1.precommit`
seam). The born-red proof restores the PRE-FIX SHAPES as mutations (the seams
keep firing; the propagation loses every post-fix arm) — local Postgres 16.4
on the harness DSN, all 141 migrations applied, `-tags integration`:

| mutation | the pre-fix shape restored | pin that must redden | observed RED (first assert that failed) |
|---|---|---|---|
| M-A | the renew write propagates its fault straight up (`return 0, rerr` — no guard, no savepoint, no hold) | RP-1 | "no renewal landed — the budget exhausted before any attempt succeeded" |
| M-A2 | the defer write propagates the same way | RP-1 leg 2 (the consult-degraded victim's defer-write exhaustion) | same leg-2 asserts |
| M-B | the consult-degraded defer posture deleted (`case false && o.Degraded …`) — a degraded consult falls through to the no-evidence rung | RP-2 | "a faulted consult never asks the worker a question it cannot measure the answer to" (the nudge fired: expected 0 nudges, got 1) |
| M-C | the ≤1s backoff clamp deleted (the raw configured pause rides through) | RP-3 leg 2 | "the 5s-configured backoff walked like a ≤1s one" + "the retry actually backed off between attempts" |
| M-D | `board_ladder_sweep_aborts_total` never incremented | RP-4 | "the whole-sweep abort is COUNTED" (delta 0) |

**Run 1 (mutations A+A2+B+D armed): all four pins RED**
(`--- FAIL: TestBoardSuite/TestPin_RP_ConsultFailureNeverReadsAsQuiet`,
`TestPin_RP_RenewalWriteFailureDefersNotWedges`,
`TestPin_RP_RetryBackoffBounded`,
`TestPin_RP_SweepAbortCounterObservable`) — each at exactly the silent-drop
assert named above, nothing else.

An earlier mutant variant (guard call-sites replaced wholesale, which bypassed
the fault seam so the renew SUCCEEDED where the pin armed a fault) also
reddened all four, but the red was attribution-ambiguous for RP-1 (it failed
on "a renewal landed" rather than on the drop shape) — discarded in favor of
the seam-firing variant above, which is the honest pre-fix shape: the fault
fires, the plane drops it, the sweep dies quietly.

**Run 2 (mutations restored to the fix): all four pins GREEN**
(`ok github.com/lenaxia/llmsafespaces/pkg/board` — RP-1 3.3s-class suite run;
re-run on `5bdb08f50`: 5.4s).

The pins' own doc comments carry the born-red rationale per pin (RP-1..RP-4,
design 0080 §3.2 verbatim mapping).

## Gates

- `go build ./pkg/board/ ./api/... ./cmd/workspace-agentd/` — OK.
- `go test ./pkg/board/` (unit) — ok.
- `go test -tags integration -count=1 ./pkg/board/` (the FULL battery — every
  1813/1747/1959/2124/persona/ladder pin) — see the battery line below.
- `golangci-lint run` on the touched packages — see the lint line below.
- the RP pins on the rebased tree — ok 5.384s.

Appended (the salvage-resume session, first-hand on `0eb9d16f8` + the lint
directive):

- `go build ./pkg/board/ ./api/... ./cmd/workspace-agentd/` — OK.
- `go test ./pkg/board/` (unit) — `ok ... 4.904s`.
- `golangci-lint run pkg/board/...` — **0 issues** after the funlen directive.
  CI's first Lint run (job `156157578372`, CI run `50607974945`) FAILED on
  exactly one new-from-baseline finding:
  `pkg/board/reconciler.go:706:19: Function 'rc1Reclaims' is too long
  (351 > 350) (funlen)` — the renewal guard's seams pushed the ONE
  transactional decide+write sweep a single line over the funlen cap. The fix
  is the directive (`//nolint:funlen`) with the structural rationale: the RC1
  pass is ONE transactional decide+write sweep — the ladder's decision rungs
  and the renewal plane's write arms share the transaction's lock scope;
  decomposing it would scatter the decide/write correspondence the class-2
  guard depends on. House-precedented (`app.go:194`, `mcp_server.go:474` —
  the same "decomposition would scatter X" posture). No code line moved.
- the born-red pins' green-on-this-tree evidence: **CI's Board suite (PG) job
  (CI run `50607974945`, job `156157982011`, job name carries
  "renewal-retry pins") — SUCCESS** on the pushed head `0eb9d16f8`; a local PG
  re-run was not possible this session (no Postgres on the harness — the
  prior session's local 16.4 is not present), and the nolint is comment-only,
  so the tree's runtime shape is byte-identical to the CI-green head. The
  born-red mutation proof (Run 1 RED / Run 2 GREEN, the table above) stands
  first-hand from the prior session.
- COORDINATE.md claim re-verified intact (the base-ref refresh landed in the
  docs commit; the claim row's status "PR open, handing to review" matches
  the lane's true state: PR #2434 open, CI finishing, never self-merge).

## The honest census

- The fix's shape is the prior attempt's (inherited, verified, re-proven) —
  this session's work: the verification, the born-red mutant proof, the
  collision recovery, the CHANGELOG/worklog/PR pipeline, the gates.
- What is deliberately NOT here: no `api/internal/config` knob (the design's
  serialization rule — the compile-time posture only), no agentd-side renewal
  retry (the renewal plane is the board's sweep, not the worker's heartbeat —
  the worker's heartbeat-renew path re-consults on the NEXT sweep by the hold
  posture's own definition; the design's file map governs and it maps
  `pkg/board`).
