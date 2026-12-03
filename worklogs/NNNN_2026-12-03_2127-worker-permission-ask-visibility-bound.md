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

## §5 Gates

- `go test ./cmd/workspace-agentd/sessionstate/` — full suite green
  (26.6s).
- `go test ./api/internal/app/` — full suite green (48.5s).
- `TEST_DATABASE_URL=… go test -tags integration ./pkg/board/` — full
  integration suite green (64.3s).
- `make fmt-check` clean; `go vet` clean on all touched packages;
  golangci-lint rides CI (not installed locally).
- Never self-merge — the orchestrator merges on APPROVED.
