# EngineClaim ≡ Reclaim — the one claiming code path (#2245's class dies by construction)

Branch: `tla-impl/claim-unify` (worktree `/workspace/lls-tla-impl-cu`, off
`origin/main` @ `4bcd7ee6d`; the charter's named worktree path
`/workspace/lls-tla-impl` is held by the upload-parity lane's worktree, so
this lane's worktree takes the `-cu` suffix — the BRANCH is the charter's
deliverable). Task `tsk-remote-ritual-mines`, epic "TLA model implications —
the architectural findings formal analysis proved", project `tla-implications`.

## §1 The model's proof (spec/tla/SprintBoard.tla)

The model carries two actions that are structurally identical:

- `EngineClaim` — `Ready(s)`: backlog, unblocked, `cooldown ≤ now`,
  `IsNoClaim`, and the grant mints `[holder |-> w, token |-> nextToken+1,
  role |-> "implementer", expiry |-> now+LeaseTime]` with
  `attempts' = attempts + 1`.
- `Reclaim` — `stage[s] = "in_progress"`, `IsNoClaim(claim[s])`,
  `BlockedReclaim(s) == ~Blocked(s)`, `cooldown[s] ≤ now`, and the grant
  mints the IDENTICAL claim record with `UNCHANGED attempts`.

The Reclaim action's own comment states the equivalence: "the engine
re-claims bounced stories just like backlog ones… the story returns to
in_progress with no claim, and the next EngineClaim picks it up." Two
actions, one grant shape, one guard family (unclaimed, unblocked,
non-cooling) — the ONLY textual differences are the from-stage and the
attempts increment (EngineClaim's fresh-story ledger vs Reclaim's
iteration-inside-the-verdict-chain ledger, the #1832 semantics).

The production code violated the proof: the engine's claim-then-spawn
(`claimOnce`) served the backlog ready set only, while the FAIL-bounce exit
(`moveStageTx`'s `in_review → in_progress` arm) carried its OWN mint
(`bounceTx`: its own token/lease statement, its own guard set, its own
delivery). Two claim paths, two guard lists to keep in lockstep — and the
bounce side historically missed guards the engine side had. That is the
exact class #2245 was (a second, thinner re-implementation of a
first-class mechanism drifting from it).

## §2 What landed — the one claiming path

### pkg/board/engine.go — the unified claim predicate

- `eligibleProjectsSQL`, `candidateSQL`, and `atQuotaCandidatesExist` all
  read the SAME predicate now: `stage IN ('backlog','in_progress') AND
  claim_token IS NULL` (plus the existing unblocked / unpaused /
  not-pending-input / non-cooling guards). A bounced row — in_progress,
  unclaimed, the model's Reclaim shape — is served by the SAME sweep, in
  the SAME FIFO order (creation order — one ready set, one order; the
  `ORDER BY` vft subquery widened identically).
- `claimOnce`'s grant statement mints the claim for both arms; the
  arm-specific differences ride the one statement, keyed on the row's
  FROM-stage (`candidateSQL` now selects it):
  - **attempts** — `attempts + (CASE WHEN t.stage='backlog' THEN 1 ELSE 0
    END)` and `claim_incremented_attempts=(t.stage='backlog')`: the model's
    EngineClaim increments, Reclaim leaves UNCHANGED. The throttle rollback
    stays inert on re-claims (it only decrements flags it minted).
  - **the stage transition row** — backlog→in_progress only on the fresh
    arm; a re-claim's row is already in_progress (a self-transition row
    would be a stage the machine never enumerated).
  - **the audit action** — `'claim'` (attempts-keyed id) on the fresh arm;
    `'reclaim'` (nanotime-keyed id, the personaClaimEventTx discipline for
    attempts-stable claims) on the re-claim arm.
  - **the assignee stamp** — NULL at mint on the fresh arm (identity minted
    at SPAWN, ruling R9); the re-claim arm stamps the RECORDED implementer
    IN the mint (#1959's never-token-less shape — no async stamp awaited).
  - **the delivery** — `spawnAfter` on the fresh arm; `redispatchBounce`
    (the original implementer's live session, #1959 fallbacks intact) on
    the re-claim arm with a recorded implementer.
- The escalation gate (`attempts >= AttemptsCap`) arms the FRESH arm only:
  the model's Reclaim carries no attempts guard (a bounce is an iteration
  inside the verdict chain, never an attempt — #1832); the escalation
  (with the salvage-prefer terminal consult) lands on the story's next
  FRESH serving — a requeue/rearm through backlog → claim.
- **Slot and cap counting is claim-based everywhere** the in-flight
  definition matters: `eligibleProjectsSQL`'s slot subquery,
  `TaskStart`'s manual-dispatch slot check, `inFlightCountsForProject`
  (the #1747 concurrency caps' choke point), and `concurrencyFor` (the
  waiting_on census). An in_progress row with NO claim (a bounce awaiting
  the sweep) holds no worker slot and no cap space — a stage-based count
  would let a bounced row eat its own slot at `worker_slots=1` (self
  starvation) and park its owner at `UserClaimCap=1`. A live claim_token
  IS an in-flight worker.

### pkg/board/stage.go — the bounce exit is the model's Fail action, nothing more

- `moveStageTx`'s `in_review → in_progress` arm now calls `bounceClearTx`:
  stage → in_progress, the claim DIES (token, lease, assignee, persona —
  the whole record), the captured `implementer_session` survives (the
  re-claim's #1959 re-dispatch input), the attempt ledger untouched. It
  mints NOTHING and delivers NOTHING — `bounceTx` (the second mint) and
  `bounceImplementer` are deleted.
- The post-commit arm is a nudge: `engineDrive: projectID` →
  `DriveProject` in this request's wake (the reconciler sweep and the
  drive queue remain the backstops; a failed drive logs and the row stays
  visible and claimable — never parked). The paused-row refusal stays
  (#1747: no re-entry while paused; the engine's candidacy gate skips a
  paused row anyway).

### pkg/mcp/board_tools.go

`board_record_verdict`'s tool description updated: fail → in_progress
rides the bounce (claim cleared, the engine's ONE claiming path re-claims
it, attempts unchanged) — the MCP tool contract's stated semantics track
the implementation.

## §3 The pin families

New: `pkg/board/claim_unify_integration_test.go` (5 tests) —

- `TestClaimUnify_EngineServesBouncedRow` — THE unification pin: the
  engine serves an in_progress unclaimed row (fresh token, attempts
  untouched, no stage transition, the 'reclaim' audit row, the #1959
  re-dispatch to the recorded implementer, no fresh spawn).
- `TestClaimUnify_BounceExitClearsAndEngineReclaims` — the exit's whole
  behavior end-to-end through a real verdict: claim cleared, the engine
  re-claims in the same request's wake, a NEW token, the recorded
  implementer stamped and re-dispatched, the DRR unit consumed, the
  'reclaim' audit row.
- `TestClaimUnify_UnclaimedRowHoldsNoSlotOrCap` — the claim-based counts
  (no self-starvation at worker_slots=1; no phantom cap space at
  UserClaimCap=1; FIFO over the unified ready set).
- `TestClaimUnify_BounceAtCapStillReclaims` — the escalation gate arms the
  fresh arm only (the model's Reclaim carries no attempts guard).
- `TestClaimUnify_FreshBacklogClaimUnchanged` — the fresh-story arm is
  byte-identical to the pre-unification grant (attempts+1, flag=true,
  'claim' audit row, backlog→in_progress transition row).

Born-RED on the pre-unification tree (verified: `git stash` → 3 of 5
red — `EngineServesBouncedRow`, `BounceExitClearsAndEngineReclaims`,
`UnclaimedRowHoldsNoSlotOrCap`; the other two pin unchanged contracts by
design): the backlog-only ready set starved the bounced row, the exit's
separate mint never consumed the DRR unit or recorded a claim-path event,
and every count was stage-based.

Existing families: the `bounce_1959_*` pins (the CONTRACT — re-dispatch to
the original implementer, the dead-original fallbacks, the round-2
implementer recapture, the phrase resolution) pass GREEN UNCHANGED, as
does the full `pkg/board` integration suite and the `#1959c` production
wiring pins in `api/internal/app` (TestIntegrationBoardPhraseBounce-
ProductionWiring / TestIntegrationBoardPhraseLookupBinding) — they pin the
contract, not the code path, which is the point.

## §4 Scope — what was deliberately NOT unified

The stage machine keeps its vocabulary (backlog and in_progress remain
distinct stages — display/semantics; the transition table is untouched).
Other claim-minting verbs are DIFFERENT actions in the model, not
EngineClaim≡Reclaim twins, and keep their own guards:

- `TaskStart` (manual dispatch) — the user-driven verb; its own slot
  arbitration under the project row lock (aligned to claim-based counting,
  nothing else).
- Reviewer persona claims (`persona.go`, `reconciler.go:~1814`) — the
  model's `ReviewerClaim`, a different role on in_review rows.
- `exitPendingReclaim` (000050, the pending_input flag-clear) — a
  fresh-judgment exit that RESETS the ledger (attempts=0, failure_count=0);
  no model action corresponds (the model has no pending_input).
- The reconciler's PR-drift closed-unmerged re-claim (S8-hardened
  capture-point guard) — the drift twin, out of this charter's scope.

## §5 Evidence

- Full `pkg/board` integration suite (574 methods, `-tags=integration`,
  PG 16.4): **565 pass, 2 fail — the SAME two that fail on origin/main's
  CI** (Secrets Integration run 48410109646, job "Run -tags=integration
  kill-tests for pkg/board": `TestPin_0073_FreshnessDecayToUnknown` +
  `TestPin_2151_SnapshotPhraseJoin`, both the presence store's
  NULL-`si.short_id`-into-`string` scan — files this change does not
  touch; reproduced locally on the pristine `4bcd7ee6d` checkout). ZERO
  new failures.
- `go test ./pkg/mcp/` green; `api/internal/app` board + phrase-bounce
  wiring + lease-liveness families green; `api/internal/handlers` green
  (unit and `-tags=integration`); `go build ./...`, `go vet`, `gofmt`
  clean.

## §6 Environment notes

- Integration suite against a throwaway PG 16.4 (`/tmp/pgdist` binaries,
  `LD_LIBRARY_PATH=/tmp/pglibs/usr/lib/x86_64-linux-gnu`, data at
  `/tmp/pgdata`, port 5433), fresh DB `llmsafespaces_cu` migrated to the
  tree's head (v64) via `go run /tmp/migrator/main.go` — the sibling
  board-sub lane's migration 65 does not ride this tree's suite. The pod
  infra interrupts killed the shared cluster twice mid-run (silent death,
  no OOM in the cgroup) — restarted detached (`setsid`) each time; the
  suite that produced §5's numbers ran to completion on the restarted
  cluster.
- The charter's worktree path `/workspace/lls-tla-impl` is occupied by
  the upload-parity lane (`tla-impl/upload-parity`); this lane's worktree
  is `/workspace/lls-tla-impl-cu` on the charter's branch
  `tla-impl/claim-unify` off `origin/main`.
