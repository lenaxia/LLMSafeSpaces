# Worklog: Stop and Force Stop kill a wedged pi child

**Date:** 2026-12-31
**Session:** tsk-ember-pelican-supports. Owner report: "Hitting stop or force stop on a pi session doesn't seem to actually work."
**Status:** Complete (PR open, waiting on CI and review)

---

## Objective

Make Stop and Force Stop work on a pi session whose child does not answer its RPC channel. A Stop
whose cooperative abort does not complete within a bound kills the child. Force Stop and the admin
force-abort kill it at once. Queued messages survive, and auto-resume does not restart the stopped
turn. Every stop's response says what it did. Stops refused or latched at the admission lock are
logged and counted.

## Findings

- **Stop** (`pkg/agent/pi/adapter.go` `Abort` → `abortAndDrain`) ran clear_queue → abort →
  clear_queue as RPCs to the child. A child blocked in a tool call never answers them, and nothing
  escalated.
- **Admin force-abort** (`api/internal/handlers/admin_session.go`) only cleared the API's
  active-session marker. agentd's projection, the bridge aggregator and the child were untouched.
- **The UI's "Force Stop"** was the same unconditional `/abort` as a plain Stop.
- **Cluster trace (9e2704ef, 2026-12-31 00:17 PT):** the eight Stops were conditional and were
  refused at the admission lock (502 after 3.02 s). #2746's latch fixes that case. This change adds
  the logging and counting for it.
- **The bridge's graceful ladder (`Release`) is the wrong tool here.** On stdin EOF, pi waits for
  pending work, which is the very turn being stopped.

## Work completed

1. `pkg/agent/pi/abort_escalate.go`: `AbortEscalating(ctx, …, force)` and `ChildKiller` (an
   optional Transport capability, implemented by the loopback and pod transports through
   `POST /v1/pi/sessions/{id}/kill`).
   - The cooperative abort plus an idle check (the bridge aggregator's busy verdict off
     `/v1/pi/status`, never an RPC to the child) run under `WithStopEscalation` (default
     10 s; env `LLMSAFESPACES_PI_STOP_ESCALATE_SECONDS`).
   - On an unanswered or still-streaming turn, the child is killed and the drained queue is
     re-queued into the fresh child. Pause-mode aborts do not re-queue.
   - Attach failures, session-gone errors and a caller cancel are not escalated.
   - `Abort` delegates to `AbortEscalating`.
2. `cmd/workspace-agentd/pi_kill.go`: `processPerSessionPolicy.Kill` and `singleProcessPolicy.Kill`.
   - The ladder is SIGTERM, a 2 s grace, then SIGKILL. The `/proc` descendants are collected before
     the first signal and SIGKILLed; pid start times guard against pid reuse.
   - The child leaves the policy with Release's bookkeeping, so the epoch is remembered and the
     dedupe ledger resets for the next generation.
   - `piStateAggregator.ApplyKilled` folds `agent_settled{aborted,killed}` and fans it out. The
     waiting Send returns, the pump folds the session idle, `/v1/pi/status` goes idle and the queue
     count resets.
3. `pi_bridge.go`: the `/kill` route. After a kill, a held row's re-drive of a key the stop
   drained must not reach the fresh child ahead of the stop's re-queue: the fresh generation's
   empty ledger let both copies through (a duplicate, 2 times in 8 `-race` runs). This branch first
   guarded it with a kill-only check (`drainedAwaitingRestore`). Main's #2775 then landed the general
   guard (`drainedAwaitingRequeue`: any drained key, any generation, until the restore grace), which
   covers the kill case, so the kill-only guard was dropped in the rebase (review round 5).
   `pi_bridge_kill_dedupe_test.go` pins main's guard across a kill.
4. ABI: `InterruptAction.force` and `InterruptResult.outcome` (`InterruptOutcome`:
   ABORTED/KILLED), field 2 beside #2771's `latched`. Both additions are additive; buf lint is clean and the Go and TS code
   was regenerated.
5. sessionstate:
   - `stop_outcome.go` counts every stop by outcome. On KILLED, `settleKilledTurn` publishes an
     ordered IDLE for a pump that missed the bridge's settle.
   - The lock refusal or latch is logged with session, reason and lock wait.
   - `latchUserStop` answers LATCHED.
   - `fireLatchedAbort` handles a KILLED outcome the same way.
   - An admin interrupt now holds off auto-resume (`holdsAutoResume`). It still does not latch.
6. Metric `agentd_stop_requests_total{outcome}` (`sessionstate_metrics.go`, documented in
   `docs/operator/monitoring.md`).
7. API:
   - `AbortSession` forwards `force`. It answers 204 (aborted) or 202 `{latched}` (#2771's
     contract), plus 200 `{outcome: killed, detail}` when the agent process was killed.
   - `ForceAbortSession` sends agentd a forced ADMIN interrupt, then clears the marker. If agentd is
     unreachable or errors, it clears the marker only and reports `outcome: marker_only` with the
     reason.
   - `sdks/openapi.yaml` and the router contract test are updated.
8. Frontend: Force Stop in the chat header and the sidebar sends `{force: true}`.
9. opencode parity: no kill. One opencode process serves every session, and its HTTP abort is not
   blocked by a running tool. Force is answered with the normal abort, and the result says ABORTED.
   A wedged opencode process belongs to the process-wide restart (#2045 canary, #2761 watchdog).
10. #2761 watchdog coordination: its ladder interrupts through the actor, so its interrupt step
    already escalates to this kill. Its supervised-restart step stays as the last resort for a
    bridge that cannot kill.

## Tests

- `pkg/agent/pi/abort_escalate_test.go` covers:
  - a child that ignores abort is killed within the bound and the queue is carried over;
  - a child that ignores every RPC is killed;
  - a turn still streaming after its abort is killed;
  - a healthy child is not killed;
  - force skips the abort;
  - a forced stop on a wedged child bounds its drain;
  - a kill failure restores the queue;
  - a transport without a kill keeps the old error;
  - a caller cancel does not kill;
  - a pause-mode kill does not re-queue.
- `cmd/workspace-agentd/pi_stop_escalate_test.go` runs the production sidecar wiring against real
  fake-pi processes (new `.wedge-on-<cmd>` and `.sleeper` knobs):
  - Stop on a child that ignores abort: killed after the 1 s bound, outcome KILLED, a second boot,
    the queue delivered in order exactly once, UserStopHold true, and the metric counted;
  - a child that ignores every RPC: held rows re-prompt the fresh child;
  - Force Stop: killed at once, no abort sent, the queue delivered;
  - wedged in a tool call: the tool process is killed, the waiting send returns, and the projection
    and `/v1/pi/status` show idle;
  - a healthy child is aborted, not killed;
  - `/kill` is idempotent.
- `sessionstate/stop_outcome_test.go`: KILLED settles the turn and holds off resume; the
  applied/failed/latched/refused/stale counts; a latched stop's kill.
- `api/internal/handlers/admin_session_force_test.go`: a kill through agentd, agentd stopping a
  session with no marker, the unreachable-agentd fallback, the agentd-error fallback, and the 404
  when neither has anything to stop. `proxy_sessions_act_test.go` covers force forwarding and the
  outcome reports.

## Review round 3

- Rebased on main; `mcp_seam_pi_test.go` takes main's #2777 time-bomb fix (this PR's hunk dropped).
- The first idle check was a `get_state` to the child. When a child dies right after answering
  the abort, that call waited for the respawn, so held rows' re-drives reached the fresh child
  ahead of the re-queue, and `TestPiAbort_ChildRestartBetweenDrainAndRequeue` duplicated a message
  4 times in 8 runs (main: 0 in 8). The check now reads the aggregator's busy verdict
  (`SessionBusyReader`, `GET /v1/pi/status`) and runs between the abort and the second drain. That
  test passes 8 of 8, and the stop suite passes 3x under `-race`. New pin
  `TestPiStop_AbortAnsweredTurnStillBusy_KilledAtBound`: the abort is answered, the turn stays
  busy, and the child is killed at the bound with no `get_state` sent to the child.

## Review round 4 (rebase over #2771)

- Main's #2771 (tsk-basic-abbey-rambles) landed its own Stop contract on the same path:
  `InterruptResult.latched = 1`, 204 for an executed stop, 202 `{latched}`, and a Stop outcome
  banner in the chat. I kept that contract and added this story's pieces to it:
  - `outcome` is field 2 and `INTERRUPT_OUTCOME_LATCHED` is dropped (latched has its own field);
  - the abort answers 200 `{outcome: killed, detail}` only for a kill, so main's hurl contract
    (the 204 with `Prefer`) and main's 204 handler tests stand unchanged. The `sdks/tests`
    200-outcome commit is dropped, along with my edits to the five 204 assertions;
  - the banner gets a `killed` outcome. `runStop({force})` (the banner's and the kebab's Force
    stop) now sends `{force: true}`, and a forced stop is never re-sent as a second stop. Main's
    two banner tests now expect `{force: true}`, and a new test pins the killed banner.
- Full frontend suite passes (119 files). Backend: handlers, server, pi, abi, sessionstate, and
  the stop suite 2x under `-race`.

## Review round 5 (rebase over #2775)

- Main's #2775 (tsk-savvy-leopard-supports) fixed the same drained-key race with a general guard,
  `drainedAwaitingRequeue`, which any generation and any drain honor. This branch's kill-only guard
  (`drainedAwaitingRestore`, `noteKilled`, `killedAt`) duplicated it and was dropped.
  `pi_bridge_kill_dedupe_test.go` now asserts against main's guard. The drain-without-kill case is
  main's own pin (HeldDrainRePromptsInANewGeneration), so it was removed here.
- The r3 idle-check change (aggregator busy verdict, no child RPC) stays: it keeps the re-queue
  back to back with the drain.
- Verified: the stop/abort/dedupe/queued-window suite passes 2x under `-race`;
  `TestPiAbort_ChildRestartBetweenDrainAndRequeue`, the stop kill pin and the force-stop pin pass
  6 of 6; the pi, sessionstate and handlers packages pass.

## Residual

- The stop memory (UserStopHold) is in memory. If the sidecar restarts within the 30 min resume
  freshness window of a killed stop, the turn-resume scan can see the killed tail as an infra loss.
  On pi a cooperative abort leaves a durable `stopReason: aborted` marker; a kill leaves none. The
  in-process memo settles the tail for the life of the sidecar. A durable kill marker is a possible
  follow-up.
- If the kill lands before pi persisted the stopped prompt's user entry, the ledger re-drive sends
  that prompt again. In that case it never became a turn.
