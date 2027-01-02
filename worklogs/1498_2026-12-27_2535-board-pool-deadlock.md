# Board pool deadlock in ladder nudges — `deliverLadderNudges`/`stampLadderNudgeTx` double-acquired the board pool from inside a held transaction (#2535)

**Date:** 2026-12-27
**Issue:** [#2535](https://github.com/lenaxia/LLMSafeSpaces/issues/2535)
**Branch:** fix/board-pool-deadlock-2535 (worktree /workspace/.worktrees/fix-board-pool-deadlock-2535, off origin/main @ f19eac6fc)

## The mechanism

`pkg/board/reconciler.go`'s `deliverLadderNudges` fans out one goroutine per lapsed
victim (bounded by `boardNudgeDeliveryConcurrency`, a constant 8). Each goroutine
calls `stampLadderNudgeTx`, which does `s.store.pool.Begin(ctx)` — acquiring and
holding ONE connection from the board's `*pgxpool.Pool` for the whole stamp
transaction. While that connection is held, it calls `nudgeOrdinalAnchorTx`, which
(when `LadderV3` is armed) calls `s.ladderV3Active(ctx, workspaceID)` →
`s.presence.ChannelState(ctx, ...)` → `s.presence.pool.QueryRow(...)` — a SECOND
acquire from the identical pool (`service.go`'s `NewService` wires both `store` and
`presence` over the one `boardPool` from `app.go`).

`api/internal/app/app.go`'s board pool never set `MaxConns`, so it ran at
pgxpool's default (`max(4, runtime.NumCPU())`). With N concurrent nudge deliveries
≥ MaxConns, every goroutine holds slot 1 of the pool waiting on slot 2, and no
goroutine can ever release slot 1 to free a slot 2 for anyone else — full pool
exhaustion, no deadline on the acquire (`pool.Begin`/`pool.QueryRow` block on an
unbounded `ctx`), so `deliverLadderNudges`'s `wg.Wait()` — and the whole `Sweep`
call it is embedded in — hangs forever. Every other board route sharing the pool
(reads, other sweeps, API handlers) hangs behind it. Restarting the API only
re-wedges on the next sweep with lapsed victims. The live mitigation was ops-prod
PR #22 (`board.ladderV3: false`), which should be reverted once this ships and
deploys (not done by this change — out of scope, a separate ops action).

The same bug independently exists in THREE other places inside the board engine,
all reached from the SAME pool:

1. **`stampQuietWakeTx`** (`pkg/board/quiet_wake.go`, `dispatchQuietWakes`'s
   per-candidate goroutines) — calls the exact same `nudgeOrdinalAnchorTx`, so it
   shares the primary bug byte-for-byte.
2. **`rc1Reclaims`'s main sweep transaction** (`pkg/board/reconciler.go`) — opens
   `tx, err := s.store.pool.Begin(ctx)` at the top of the function and, while that
   transaction is still open (before its own `Commit`), calls
   `s.stalePresenceChannels(ctx, victims)` and `s.ladderV3Partition(ctx, victims)`
   — both of which read through `s.q()`/`s.presence.pool`, a second acquire from
   the pool the function's own `Begin()` already holds a connection on. This one
   is not bounded by `boardNudgeDeliveryConcurrency` at all: a single sweep with a
   pool at `MaxConns=1` could self-deadlock on this path alone.

## Born-red reproduction

`pkg/board/nudge_pool_deadlock_2535_integration_test.go` (new, `//go:build
integration`, follows the `BoardSuite` harness conventions in
`harness_test.go`/`ladder_v3_pins_test.go`): builds its own `*pgxpool.Pool` with
`MaxConns=3` (below `boardNudgeDeliveryConcurrency=8`, matching the brief's cited
2–4 range), seeds 6 claimed tasks with lapsed leases and no `session_presence` row
for their assignees (so `decideVictimV3` falls through every `row != nil` arm to
the quiet nudge path — the "never published" shape, the most ordinary trigger),
arms `LadderV3` and a fresh `presence_channels` row for the workspace, then runs
one `Reconciler.Sweep` under a 20s context.

- **Pre-fix:** hangs the full 20s; the sweep's own context deadline is what
  finally kills it (every goroutine's `Begin()`/`QueryRow` sits blocked with zero
  progress, confirmed via the `nudge stamp tx failed … context deadline exceeded`
  WARN lines on all 6 victims). Test fails naming the deadlock.
- **Post-fix:** completes in ~0.28–0.4s.
- **Sanity check:** the identical test with `MaxConns=20` (well above the victim
  count) passes in 0.39s even on PRE-fix code — proving the failure is
  specifically about pool exhaustion from the double-acquire, not some other bug
  in the harness or seeding.

Local Postgres for this sandbox: a dedicated `postgres:16` container on
`localhost:5433`, `llmsafespaces_test`, migrations applied directly via `psql`
(no network access to the Go module proxy to install `golang-migrate`'s CLI, so
all 69 `up.sql` files were applied in numeric order instead — content-equivalent
to what `migrate up` does).

## The fix

**Primary (the brief's preferred option):** evaluate `ladderV3Active` through the
caller's own transaction instead of a fresh pool acquire, everywhere it is called
from inside a held board-pool transaction. Added a `Queryer`-accepting form of
every presence-reading function on this path, using the package's existing
`Queryer`/`poolQ`/`txQ` abstraction (`store.go`) rather than inventing a new one.

Two already had an external pool-bound caller (two tests calling
`store.ChannelState` directly, and `stage.go`'s `taskLadderV3Active` calling
`ladderV3Active`) and so KEEP a thin pool-bound wrapper beside the new `Q` form:

- `PresenceStore.ChannelState` → thin wrapper over new `ChannelStateQ(ctx, q
  Queryer, ...)`.
- `(*Service).ladderV3Active` → thin wrapper over new `ladderV3ActiveQ(ctx, q
  Queryer, ...)`.
- `PresenceStore.RowForAssignee` → thin wrapper over new `RowForAssigneeQ(ctx,
  q Queryer, ...)` (added in the review-round-0 fix below).

Three had NO external caller once their one internal call site switched to
passing `txQ{tx}`, so they were RENAMED to their `Q` form outright rather than
kept as dead pool-bound wrappers (`golangci-lint`'s `unused` check caught the
first attempt at keeping them — see "Review round 0" below):

- `ladderV3Partition` → renamed to `ladderV3PartitionQ(ctx, q Queryer, ...)`.
- `presenceConsult` → renamed to `presenceConsultQ(ctx, q Queryer, ...)` (also
  fixed `presencePhraseFor`'s call inside the row loop, which was still
  reaching for `s.q()` instead of the passed-in `q`).
- `stalePresenceChannels` → renamed to `stalePresenceChannelsQ(ctx, q Queryer,
  ...)`.

Call sites updated to pass `txQ{tx}` instead of letting the callee fall back to
`s.q()`/the pool:

- `nudgeOrdinalAnchorTx` (shared by `stampLadderNudgeTx` AND `stampQuietWakeTx` —
  one change fixes both reported-mechanism instances).
- `rc1Reclaims`'s two calls (`stalePresenceChannelsQ`, `ladderV3PartitionQ`),
  closing the third instance found in the audit.
- `decideVictimV2`'s call to `busyBeltRowVeto` (closing the fourth instance,
  found in review round 0 — see below).

`taskLadderV3Active` (stage.go, the `Heartbeat` handler) was audited and left
calling the pool-bound `ladderV3Active`: `Heartbeat` never opens a `pgx.Tx`
anywhere in its body, so there is no held connection to conflict with.

## Defense in depth

1. **Bounded concurrency, explicit about the pool it bounds against:**
   `EngineConfig.NudgeDeliveryConcurrency` (new, `<=0` clamps to the existing
   `boardNudgeDeliveryConcurrency` constant — unset changes nothing for any
   current deployment). Both `deliverLadderNudges` and `dispatchQuietWakes` now
   size their semaphore from `nudgeDeliveryConcurrencyOrDefault()` instead of the
   bare constant, so a deployment with a smaller board-pool `MaxConns` can cap
   concurrent connection holds below it explicitly.
2. **Acquire deadline:** `EngineConfig.NudgeAcquireTimeout` (new, `<=0` clamps to
   15s). `stampLadderNudgeTx` and `stampQuietWakeTx` now wrap their whole stamp
   (acquire through commit) in `context.WithTimeout(ctx,
   nudgeAcquireTimeoutOrDefault())`, so board-pool exhaustion from ANY future
   cause — not just this issue's specific double-acquire — fails loudly via the
   existing WARN log lines and lapses the row to the next sweep, instead of
   hanging the goroutine (and transitively the whole sweep's `wg.Wait()`)
   forever.
3. **`MaxConns` set explicitly:** `app.go`'s board pool construction now sets
   `boardCfg.MaxConns = 16` with a comment explaining the choice (comfortably
   above the 8-wide default delivery concurrency, with headroom for the engine's
   other concurrent board-pool users), rather than leaving the real concurrency
   ceiling an accident of the host's `NumCPU`. Left `NudgeDeliveryConcurrency`/
   `NudgeAcquireTimeout` unwired from `boardEngineConfigOf`/the config loader —
   their safe defaults need no wiring to take effect, and adding a new loader
   surface for them felt like scope creep beyond "consider setting MaxConns, with
   a comment" from the brief.

## Verification

- `gofmt -l` clean on every touched file and the whole repo.
- `go build ./...` clean.
- `go vet ./...` and `go vet -tags integration ./pkg/board/...` clean.
- `go test ./pkg/board/...` (unit tier, no PG needed): green, 4.7s.
- `go test -tags integration ./pkg/board/...` against the local PG (full
  `BoardSuite` + every PG-gated pin family, including the new deadlock test):
  green, ~146s.
- CI's exact Board-suite (PG) steps replicated locally, all green: the named
  pin-family filter (`TestGenerationUnhealthy|TestPin_RP_|TestPin_PI_|TestPin_QW|
  TestPin_IndexSweep|TestPin_RegisteredClaim|TestPin_PhraseForm|TestSlotGate_`),
  the questioncallback lifecycle suite, the live-truth hub pins
  (`TestHubLiveAssignees`), the AC8 chaos chain (`TestGenerationChaos`), the
  session-warm integration pins.
- `go test ./api/...` (unit tier): green except `TestRollbackDrill_UnderLoad`
  (`api/internal/services/outbox`), which fails only when the FULL `api/...`
  suite runs under heavy concurrent host load and passes instantly in isolation
  on both this branch and pristine `origin/main` — confirmed pre-existing,
  load-sensitive, unrelated to anything this change touches (no `pkg/board`,
  pgxpool, or connection-pool code in that package).
- Full CI-matching race suite, `go test -timeout 1500s -race -count=1 ./...`:
  **green across the entire repository, zero failures, zero data races**
  (`pkg/board` 9.7s). This is the strongest signal that the `tx`-threading
  introduced here has no synchronization bugs.

## Review round 0 (AI reviewer, head `352fd3a91`): CHANGES_REQUESTED

Four findings, all verified correct against the code and fixed:

1. **correctness — a fourth live instance, missed by the original audit.**
   `busyBeltRowVeto` (`decideVictimV2`'s busy-belt veto, reached from inside
   `rc1Reclaims`' own open sweep transaction — `Begin` near the top of the
   function, `Commit` after the decision loop) called the pool-bound
   `PresenceStore.RowForAssignee`, a second (or third, for a phrase-form
   assignee — it also calls `LookupSessionIDByPhrase`) acquire from the SAME
   pool. This path is LIVE on the *default*, currently-deployed posture
   (`board.ladderV3: false`, ops-prod PR #22's mitigation): with `LadderV3`
   off, every victim takes `decideVictimV2`, and any victim whose advisory busy
   map says busy reaches this call — unlike the other three instances, this one
   needs no concurrency at all to deadlock: a single-threaded sweep with
   `MaxConns=1` self-deadlocks on its own `Begin()` plus this one acquire.
   Fixed the same way as the others: `RowForAssigneeQ(ctx, q Queryer, ...)`,
   `busyBeltRowVeto` and `decideVictimV2` both gained a `Queryer` parameter,
   `rc1Reclaims`' call now passes `txQ{tx}`.
2. **test-integrity — the born-red pin covered only the ladder-nudge lane.**
   Reverting `rc1Reclaims`' two `txQ{tx}` call sites, or re-breaking
   `stampQuietWakeTx` specifically, would have passed the whole committed
   suite (the original pin's `MaxConns=3` pool had headroom during the sweep
   transaction itself, and the quiet-wake lane was never exercised against a
   constrained pool). Added two more pins to the same suite:
   `TestPin_2535_RC1ReclaimsBusyBeltVeto_PoolExhaustion` (a single advisory-busy
   v2 victim against a dedicated `MaxConns=1` pool — deterministic with zero
   concurrency, exactly finding 1's shape) and
   `TestPin_2535_QuietWakePoolExhaustion` (the nudge-lane pin's mirror, driving
   `dispatchQuietWakes` directly). Verified each pin is independently
   discriminating by reverting each of the three fix directions in isolation
   and confirming exactly the matching pin (and only that one) goes red:
   reverting `busyBeltRowVeto`'s `Queryer` threading reddens only the new
   RC1Reclaims pin (20s timeout); reverting `nudgeOrdinalAnchorTx`'s `txQ{tx}`
   reddens both the original nudge-lane pin AND the new quiet-wake pin (they
   share that function), while the RC1Reclaims pin stays green.
3. **docs-truth — "every pool-bound original is now a thin wrapper" was false
   for three of the five functions.** `ladderV3Partition`, `presenceConsult`,
   and `stalePresenceChannels` had no external caller left once their one
   internal call site switched to the `Q` form, so they were RENAMED outright
   (and `golangci-lint`'s `unused` check caught the first draft, which had kept
   them as genuinely dead wrappers — see the next commit's message). Only
   `ChannelState`, `ladderV3Active`, and the new `RowForAssignee` are real thin
   wrappers, because each keeps an external pool-bound caller. Corrected the
   wording above (and in the PR body) to say which functions were renamed vs.
   which kept a wrapper.
4. **style — botched comment merges.** `ladderV3PartitionQ` and
   `stalePresenceChannelsQ` had retained the deleted non-`Q` function's stale
   doc text ("NEVER call this from code already holding a board-pool
   transaction" — the exact opposite of what the `Q` form is for) followed by
   a duplicated re-description; `presenceConsultQ` duplicated its paragraph
   verbatim. Deleted the stale/duplicated text, left one correct `Q`-form doc
   comment per function.

Local verification after the round-0 fixes: `gofmt`/`go build`/`go vet` (unit +
integration tags) clean; `go test ./pkg/board/...` (unit) green; `go test -tags
integration ./pkg/board/...` against the local PG green (now covering all 5
pins); full CI-matching race suite green across the whole repo again.

## Scope notes

- Ops-prod PR #22 (`board.ladderV3: false`) is the live mitigation and should be
  reverted once this ships and deploys. Not done here — a separate, deliberate
  ops action per the brief.
- `app.go`'s `secretsPool` (the sibling pgxpool, same file) was NOT touched: it
  has no analogous double-acquire pattern anywhere in the codebase (grepped for
  every `s.presence`/`ladderV3*` caller — all are board-pool-specific), so
  widening this fix to it would be unrelated scope.
