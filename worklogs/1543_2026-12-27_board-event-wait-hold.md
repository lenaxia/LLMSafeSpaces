# Worklog: Board — an active typed event-wait no longer escalates stuck_turn

**Date:** 2026-12-27 (review round 1: 2026-12-28)
**Session:** Story tsk-turbid-toybox-tramps — an active `board_wait{waitOn:event}` must suppress lapse, wedge and stuck_turn, bounded by a documented max-wait that still escalates.
**Status:** Complete (PR #2611 open; the orchestrator merges on approval)

---

## Objective

`tsk-suave-textile-paints` (coverage S2) pushed `4772863c2` and declared `board_wait`, event `ci_green(2579)`. CI had 13 checks pending in a saturated runner queue. The reconciler raised `stuck_turn` twice anyway (`reconciler:stuckturn:002a08af-…`, 18:12 and 21:28), reason "tool activity but no board advance for … (the 4h0m0s advance-lapse bound)". `tsk-scenic-whistle-mines` (S4) got the same escalation while waiting on merges. Each escalation froze the row and paged the owner, even though the worker had followed the protocol. Goal: an active, non-expired event-wait suppresses lapse/wedge/stuck_turn; a bound still escalates; spec first in `SprintBoard.tla`.

---

## Work Completed

### Root cause (file:line at `fec864f71`)

- `pkg/board/wait.go:23-24` (pre-fix header): "The ladder does NOT freeze an event-wait (§3: event-waits are full ladder citizens)". This was by design (claim-wait LLD §3), and it was pinned by `TestPin_EventWait_StaysLadderCitizen`.
- `pkg/board/reconciler.go:838` (the victims scan): `WHERE t.stage='in_progress' AND NOT t.pending_input`. An event-wait keeps `pending_input=false`, so every lease lapse of a waiting row entered the ladder. Nothing in the scan read `wait_on`.
- `pkg/board/reconciler.go:815-816`: `progressLapsed := last_progress_at < now() − HeartbeatLapseThreshold`. The wait declaration never writes the progress clock, so the clock kept aging through the wait. The #2573 pressure credit (`pressure_hold.go` `pressureProgressCredit`) covers pressured time only.
- v3 graph: `pkg/board/ladder_v3.go:607-635` (`decideV3`, the F4 rule). After the lapse nudge, the worker's tool activity answered the sentinel (`toolAnswered`) while `v.progressLapsed` was true, so the row was escalated stuck_turn with `composeStuckTurnWaitReason` (`ladder_v3.go:78-82`) — the incident's reason, word for word.
- v2 graph: `pkg/board/session_activity.go:208-235` (`vetoWedgeOnSessionActivity`, #2554). The wedge verdict was deferred until `busy_renews` reached `boardBusyRenewCap` (`reconciler.go:505`), then escalated stuck_turn.
- #2573 composition: `applyPressureHold` (`reconciler.go:981`) runs before the ladder but only shelters pressured workspaces, so an unpressured waiting row went straight to the ladder.

### The hold (`pkg/board/event_wait_hold.go`, new)

`applyEventWaitHold` runs inside the sweep transaction after the suspension/channel-down freezes and after the backpressure hold. A lease-due victim with an ACTIVE event-wait is renewed in place (`freezeLeaseSQL`), writes one `event_wait_hold` audit row per lapse, emits an S4 Renewed event with `source=event_wait`, increments `board_event_wait_holds_total{outcome="held"}`, and is removed from the victim set — it never reaches the lapse arm, sentinel, wedge, #2554 veto, or stuck_turn arms.

### The bound

`EngineConfig.EventWaitMax`, default `EventWaitMaxDefault` = 24h (≤0 clamps to the default). Age = the latest `wait_declared` audit row, judged server-side in the scan's `now()` (LATERAL join). A missing declaration row counts as expired. Past the bound the next lease-due sweep escalates the owner question (`pending_input=true`, `pending_origin=stuck_turn`, `wait_on='user'`, a "wait expired" reason naming prose, condition, age and bound), claim held, audited `wait_expired_escalation` + `wait_cleared{cleared:wait_expired}`.

### TLA+ (`spec/tla/SprintBoard.tla`, spec first)

New constants `MaxWait`, `EventWaitHold`, `EventWaitBounded`; variables `waitUntil`, `escalated`; actions `DeclareEventWait`, `EventFires`, `StuckTurn`, `WaitExpire`, `OwnerResolve`; `Sheltered(s)` conjunct on `Cleared`/`Wedge`/`StuckTurn`. Checks: `EventWaitWellFormed`, `NoEscalationWhileWaitingOnEvent`, `EventWaitExpiryEscalates`, `EventWaitAgingResumes`. Negatives `NEG_EventWaitNoHold` (→ `NoEscalationWhileWaitingOnEvent`; trace claim, tick, tick, declare, Wedge) and `NEG_EventWaitUnbounded` (→ `EventWaitExpiryEscalates`) are in `negatives.tsv`.

### Review round 1 (2026-12-28)

- **EW-F** (`TestPin_EWF_EventWaitDeclarationRowAbsent_EscalatesUnmeasured`): declare, DELETE the `wait_declared` row, expire, sweep → one `wait_expired_escalation`, reason contains "unmeasured time", zero `event_wait_hold`. Born red against the mutation `wd.since IS NULL OR …` → `wd.since IS NOT NULL AND …`.
- **EW-G** (`TestPin_EWG_EventWaitUnderPressure_PressureHoldsThenExpiryEscalates`): pressurize (BP-B pattern), declare, age the wait past `EventWaitMax`, sweep → one `pressure_hold`, zero `event_wait_hold` / `wait_expired_escalation`, row not pending; relieve, sweep → the wait-expired escalation fires on the first unpressured sweep. Born red against the mutation moving the event-wait hold ahead of `applyPressureHold`.
- CI Board-suite filter widened to `TestPin_EW[A-G]_`.
- This worklog restructured under the README-LLM skeleton.

---

## Key Decisions

- **Hold before the ladder, not a credit on the progress clock.** Crediting waited time would still let the sentinel/veto paths fire on other signals; removing the victim from the ladder set is the only way all three arms (lapse, wedge, stuck_turn) are suppressed by construction.
- **24h default bound.** The condition grammar has no deadline; 24h covers saturated-CI and merge-queue waits (incident: ~4h) with margin, while a forgotten wait still pages the owner within a day. Configurable via `EventWaitMax`.
- **Missing declaration row = expired.** An unmeasurable wait must never be an unbounded one (pinned by EW-F).
- **Expiry escalates the owner question, holding the claim.** The worker did nothing wrong; a wedge/strike/re-pool would punish protocol compliance.
- **Pressure hold wins.** It runs first; the wait bound is wall-clock and not credited for pressured time, so an expiry during a pressure episode escalates on the first unpressured sweep (pinned by EW-G).
- **Paused / identity-less rows keep `ladderLapseReason`; dead sessions are still reaped** by phantom reap and resume reconcile, which ignore `wait_on`.

---

## Blockers

None. (PR approval and CI are external events.)

---

## Tests Run

- `make tla` — LANE PASS; MC_SprintBoard 193,089 distinct states (98,769 before), depth 30, 99,086 pruned; `models.tsv` bounds raised deliberately to 251,000 / 200,000; both new NEG configs fail as pinned.
- `go test -tags integration ./pkg/board/` on local PG 16.4 with all 71 migrations — ok (161s).
- `-testify.m TestPin_EW` — EW-A…EW-G pass; EW-A/B/C/D born red against a hold-less stub, EW-F/EW-G born red against the targeted mutations above; EW-E (non-waiting row) passes both before and after.
- `go build ./...`, gofmt, `go vet ./pkg/board/` — clean.
- `tests/harness/questioncallback` integration — pass.
- Pre-existing, unrelated: several `cmd/workspace-agentd` MCP tests fail identically on pristine `origin/main` in this sandbox (the live workspace env leaks into fixtures).

---

## Next Steps

- Orchestrator: merge PR #2611 once the bot review approves and CI is green.
- After deploy, confirm on a live event-waiting row that `board_events` shows `event_wait_hold` rows per lapse and no `stuck_turn_escalation` (query by `action IN ('event_wait_hold','wait_expired_escalation')`).

---

## Files Modified

- `.github/workflows/ci.yml`
- `CHANGELOG.md`
- `cmd/workspace-agentd/mcp_server.go`
- `pkg/board/board.go`
- `pkg/board/event_wait_hold.go` (new)
- `pkg/board/event_wait_hold_integration_test.go` (new)
- `pkg/board/event_wait_hold_unit_test.go` (new)
- `pkg/board/reconciler.go`
- `pkg/board/wait.go`
- `pkg/board/wait_integration_test.go`
- `reports/specs/claim-wait-lifecycle-high-level-design.md`
- `reports/specs/claim-wait-lifecycle-low-level-design.md`
- `spec/tla/MC_SprintBoard.cfg`
- `spec/tla/NEG_EventWaitNoHold.cfg` (new)
- `spec/tla/NEG_EventWaitUnbounded.cfg` (new)
- `spec/tla/README.md`
- `spec/tla/SprintBoard.tla`
- `spec/tla/models.tsv`
- `spec/tla/negatives.tsv`
- `tests/harness/questioncallback/suite_test.go`
- `worklogs/1543_2026-12-27_board-event-wait-hold.md`
