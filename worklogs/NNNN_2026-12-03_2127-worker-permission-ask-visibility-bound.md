# #2127 — worker permission asks made visible + the agentd deny bound

2026-12-03 · branch `fix/2127-worker-permission-stalls` (isolated worktree
`/tmp/opencode/2127-perm-stalls`, the repo's lane convention) · task
tsk-obscure-welder-weeds · epic "Board reliability round 2"

## §1 The incident (live evidence, 2026-12-03)

A board worker's turn suspended 2h55m on an unanswered permission ask:

- **Invisible to the orchestrator** — subscriptions fire on turn END
  only; the worker's turn never ends, so no notification ever lands.
- **Invisible to the board** — the row reads plain `in_progress`; the
  assignee counts busy/quiet; the lease ladder's nudge delivers (the
  V1 POST queues at the turn boundary the ask is holding open), no
  response comes, and the **wedge verdict lands on a live-but-blocked
  worker** — one attempt burned for a worker that was blocked on a
  permission no human ever saw.

The coupling that would have made the ask visible existed in code but
was a dark run: `pkg/board`'s `pendingCoupling` (worker-origin
auto-stage + resolution resume, design 0067 §4.4) requires a
`PendingInputSource` seam, and the comment said it plainly — "dark-run
until Lane 3 wires the internal seam." Lane 3 never happened. `Nil
disables the coupling`: the arm was a no-op in every production build.

## §2 The fix (two halves, one wedge killed)

### Half 1 — the automatic user-wait (API-side visibility)

Wire the pendingCoupling in production:

- **The seam** (`pkg/board/ids.go`): `PendingInputSource` widened to
  `PendingInput(ctx, workspaceID, assigneeSession)` — the coupling
  passes the ROW's workspace (its own `JOIN projects` on
  `target_workspace_id`: the pod that holds the session), and
  `PendingInputState` gains `PendingPermissions`/`PendingQuestions`
  counts that compose the staged row's `wait_reason`.
- **The stage arm** (`pkg/board/reconciler.go`): stages
  `pending_input=true, pending_origin='worker', wait_on='user'` with a
  REASON that names the ask class ("worker session holds an unanswered
  permission ask (waiting on a human)") — the row lands in
  board_health's `Waiting` section (the healthWaiting SELECT is
  `wait_on IS NOT NULL OR pending_input`) and the RC1 victim scan
  (`NOT pending_input`) skips it: a human-awaited worker is never a
  wedge candidate. The counts ride the `pending_stage` audit event.
- **The production source** (`api/internal/app/board_pending_input.go`):
  the harness's LIVE ask registry through the same adapter
  `ListPending` the REST question/permission lists ride (one registry
  read per consult, filtered per-session — the ask entries carry their
  session id), PHRASE-resolved per the #1959c discipline (the platform
  registry lookup every board comms seam rides; raw ids pass through;
  an unresolvable phrase is a CLEAN MISS — the resume arm clears a
  stale flag on a reaped assignee, never an error that pins it). A
  registry-read failure propagates: the coupling treats an error as
  unknown and skips BOTH arms (never an authoritative empty that would
  un-flag a genuinely-waiting row — the #1302 doctrine).
- **The wiring** (`api/internal/app/app.go`):
  `board.WithPendingInputSource(newBoardPendingInputSource(agentAdapter,
  boardPhraseLookupFor(boardPool)))` in `spawnOpts` — the SAME adapter
  + lookup the worker-comms seams ride; the seam feeds both the
  Service and the Reconciler.

Surface latency: the reconciler sweep is 30s; the deny bound is 10m —
the orchestrator/human holds nearly the whole bound to answer.

### Half 2 — the agentd deny bound (the termination)

The sessionstate authority's reconcile pass gains the #2127 arm
(`cmd/workspace-agentd/sessionstate/reconcile.go`):

- **Scope**: `Config.BoardWorkers` (wired to the spawner registry,
  `boardWorkerSessions.isWorker` — the #1966/#2100 append-only JSONL
  registry) answers "was this session spawned as a board worker?";
  USER chat sessions are untouched (a human may take hours — the inbox
  while-away owns that class). PERMISSION kind only: questions are the
  explicit ask-the-user surface with their own lifecycle.
- **The bound**: `Config.PermissionAskBound`, default 10m
  (`PermissionAskBoundDefault`), env
  `LLMSAFESPACES_PERMISSION_ASK_DENY_BOUND` seconds (unset/malformed/
  non-positive ⇒ the default — a broken knob can never widen into a
  zero bound).
- **Age anchor**: `pendingFirstSeen` (per-ask first-fold wall clock),
  stamped IDEMPOTENTLY at the INPUT_REQUEST fold (a lease-diff
  re-appearance keeps the original age), cleared at INPUT_RESOLVED,
  and SEEDED at `seedLocked` — an ask that survived an agentd restart
  is bounded from its seed stamp (the conservative floor: the ask
  already waited the restart gap we cannot measure; never a boot-time
  denial).
- **The deny**: one `answer_question` forward with `reply "reject"` +
  deny-feedback prose naming the anti-stall remedy, through
  `actAnswer` — the #1396 answer carve-out (own 5s budget, NO session
  admission lock, resolve-by-absence on a harness 404: the ask died
  between collection and the POST). The arm runs FIRST in `Reconcile`,
  OUTSIDE `reseedMu` (a harness POST must never hold the reseed
  serialization) and store-independent. A failed forward is warned and
  retried next pass — idempotent per ask.
- **The turn proceeds**: the harness resolves the ask → INPUT_RESOLVED
  on the stream → the projection folds (browsers clear, the API-side
  coupling's resume arm re-arms the row's lease). The worker sees the
  denied tool call carrying the deny message and follows the charter's
  anti-stall rule: declare the user-wait, report, end the turn.
- **Observability**: per-pass `ReconcileStats.PermissionAskDenied`,
  cumulative `Metrics().PermissionAskDenied`, the
  `llmsafespaces_permission_asks_denied_total` counter (the
  `answerBudgetDelta` first-scrape/reset convention, own
  `permissionAskDeniedDelta` helper), and a watchdog log line.

## §3 Pins and the red discipline

- **agentd** (`cmd/workspace-agentd/sessionstate/permission_ask_bound_test.go`,
  8 pins): deny-after-bound (id + reply + message + stat + metric +
  cleared projection) / user-session never denied / question-kind
  untouched / fresh-ask window / 404-resolves-by-absence-counts /
  failed-forward-retried-next-pass / restart-seed stamp / unwired-seam
  inert. The harness is an HONEST ask-registry store
  (`askRegistryStore`): the pass's lease diff (#1310 slice B) reaps
  asks the live registry does not hold, so a pin that projects an ask
  without registering it live measures the DIFF, not the bound (the
  first draft's failures taught exactly that — the pins now model the
  registry, and the 404 pin leaves the ask UNREGISTERED because a 404
  means the harness dropped it).
- **pkg/board** (`pkg/board/pending_coupling_2127_test.go`, 4
  integration pins): auto-stage names the permission class + surfaces
  in `board_health` waiting[] / the question class composes its own
  reason / the consult is workspace-scoped (the project's target —
  pinned through the fake's recorded workspace argument) / no-ask →
  no-stage + no dress.
- **app** (`api/internal/app/board_pending_input_test.go`, 6 pins):
  phrase-resolved + kind-counted + one-read-per-consult / raw-ref
  skips the lookup / unresolvable phrase is a clean miss (no error) /
  registry error propagates / another session's asks never leak / the
  source satisfies the seam.

**Mutation-verified red** (the repo's seam-dependent convention — the
pins cannot compile on main, so the mutation is the honest red):

- **A** — `enforcePermissionAskBound` neutered (`if true { return 0 }`):
  `TestPin_2127_WorkerPermissionAskDeniedAfterBound` FAILS; restored →
  green.
- **B** — the `BoardWorkers` gate forced always-true:
  `TestPin_2127_UserSessionAskNeverDenied` FAILS (a user ask would be
  denied); restored → green.
- **C** — `composePendingWaitReason` neutered (returns ""):
  `TestBoardSuite/TestPin_2127_AutoStageNamesTheAsk` FAILS (the dress
  is the visibility); restored → green.

## §4 Process notes

- The #2133 emission-corruption hit this lane repeatedly: several
  tool-reported-successful edits never reached disk, and one
  fabricated "vanished files" read triggered a false recovery scare
  (the orchestrator verified the disk and the work was intact for the
  committed half). Countermeasure that worked: apply edits + grep
  verify + build + test + `git commit` in ONE bash invocation, and
  verify committed content from `git show` — a corrupted turn then
  costs at most the uncommitted tail. Every gate below was re-run
  post-commit from clean checkouts of the final heads.
- An orchestrator nudge arrived mid-implementation (the ladder's
  sentinel + a manual message — the manual one noting "the ladder
  failed to nudge you"): answered with `board_heartbeat` first, then
  work continued (the anti-stall rule this PR implements, lived).

## §5b Review round 1 (the bounce remediation)

The round-0 review FAILED the row on one blocker + three minors (the
CI AI reviewer's round-0 REQUEST_CHANGES mirrored them). All four
fixed on the same branch/PR:

1. **BLOCKER — the deny arm's forward budget was unbounded**: the arm
   ran before the pass-deadline context with no collective bound — N
   aged asks × 5s answerForwardBudget serial forwards on the SINGLE
   watchdog goroutine (main.go:280) could delay lease convergence for
   every session on the pod — the exact #2127 incident class. Fix: the
   arm derives `context.WithTimeout(ctx, a.reconcileTimeout())` and
   BREAKS at expiry (remaining candidates retry next pass, idempotent
   per ask). Pin `TestPin_2127_DenyArmPassBounded`: a hang actor
   (parks until the caller's deadline) + 3 aged candidates + a 250ms
   pass budget — the pass must complete well under 1.5s.
   **Mutation-D**: the budget removed ⇒ the pin FAILS at **15.01s**
   (3 × 5s serial — the reviewer's scenario exactly); restored ⇒
   0.4s.
2. **minor — the deny-success line logged via `zap.L()`** (a nop
   global in this binary — no ReplaceGlobals): now `a.logger`; the
   watchdog's own outcome line stays the per-pass surface.
3. **minor — the wiring godocs**: my insertion had put
   platformDirFromEnv's doc line atop permissionAskDenyBound's block;
   split and re-attached.
4. **minor — the staged wait_reason was write-once per flag
   episode**: a permission answered while a question rises left
   board_health naming the wrong class. The stage arm's row predicate
   now refreshes (`NOT pending_input OR (pending_origin='worker' AND
   wait_reason IS DISTINCT FROM $2 AND wait_reason LIKE $3)` with $3 =
   the composer's prefix) — worker-origin-only AND
   **coupling-marked-only**: the LIKE keys on the composer-owned
   `pendingWaitReasonPrefix` (single definition in wait.go, shared by
   composer and predicate), so a DECLARED user-wait's worker-authored
   prose is never clobbered — the declared surface stays
   authoritative (a semantic gap the r1 fix closed on its own;
   pinned). Pins: `TestPin_2127_ReasonRefreshesOnClassChange`
   (mutation-E: refresh leg removed ⇒ red) and
   `TestPin_2127_DeclaredReasonNotClobbered` (mutation-F: prefix guard
   removed ⇒ red — the declared reason gets overwritten). A refresh
   mints NO second audit event (the id-keyed `pending_stage` id is
   idempotent; the ROW write is the observable).

Full-suite note: pkg/board's full integration suite reddens
run-to-run on this runner at BOTH c17d4eb8c (the round-0-reviewed
head) and the r1 head — the documented #2129 race family
(TestPin_LeaseLadder_HeartbeatInSendWindowIsNotLost &
order-dependent neighbors), fix PR #2134 open; the round-0 handoff
classified it not-a-finding. Every #2127-family and adjacent family
(DeclareWait / PendingInput / FlaggedRows) pin is green and
deterministic (-count=3).

## §5c Review round 2 (the second bounce's blocker)

Round 1's verdict (a REAL new finding — the round-0 items were
verified fixed by that round):

1. **BLOCKER — event-wait-restage-clobber** (`pkg/board/reconciler.go`):
   the stage arm's row predicate had no `wait_on` guard — its first
   disjunct `NOT pending_input` matches an EVENT-WAIT row
   (`declareEvent` clears the flag to `pending_input=false,
   wait_on='event'`), so a sweep that sees a live ask on the
   assignee's session flips the row to a user-wait and REPLACES the
   declared reason — silently destroying the declared event-wait
   (contradicting wait.go's own "must not re-stage the row out from
   under the event-wait"). Reachable production behavior exactly now
   because this PR wires the coupling live. Fix: `AND wait_on IS
   DISTINCT FROM 'event'` in the stage predicate (NULL/'user'
   unaffected). The reviewer's empirical reproduction armed
   `TestPendingCoupling_IgnoresEventWaits` — the pin is now ARMED
   (a live permission ask on the assignee at sweep time) so the guard
   is locked born-red: **mutation-G** (guard removed) ⇒ the armed pin
   FAILS exactly as the reviewer reproduced; restored ⇒ green.
2. **Rebase onto origin/main** (main gained #2131 + #2134 — both
   lanes touched pkg/board/reconciler.go): rebased; CHANGELOG/
   COORDINATE resolved as lane-row unions; the full pkg/board
   integration suite re-run as the semantic check — green (63.0s).
   Control: plain origin/main green (61.8s). One residual flake
   observation: `TestPin_LeaseLadder_HeartbeatInSendWindowIsNotLost`
   reddened once across three full-suite runs on this runner (5/5 in
   isolation) — the timing-shaped pin of the pre-#2134 flake family;
   #2134's causality fix is IN this tree via the rebase.
3. CI process: Secrets Integration + Security scan (Trivy) to run on
   the new head (they never fired on d284ceb47 — the #1844 push-event
   drop); Trivy is the documented disclosure-driven non-finding
   (frontend dep-bump lane, #2122 precedent); the origin-plugin freeze
   pin flake → `gh run rerun --failed` if it recurs.

## §5 Gates

- `go test ./cmd/workspace-agentd/sessionstate/` — full suite green
  (26.6s).
- `go test ./api/internal/app/` — full suite green (48.5s).
- `TEST_DATABASE_URL=… go test -tags integration ./pkg/board/` — full
  integration suite green (64.3s).
- `make fmt-check` clean; `go vet` clean on all touched packages;
  golangci-lint rides CI (not installed locally).
- Never self-merge — the orchestrator merges on APPROVED.
