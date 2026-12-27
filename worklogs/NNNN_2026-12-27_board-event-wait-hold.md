# Worklog: Board — an active typed event-wait no longer escalates stuck_turn

**Date:** 2026-12-27
**Session:** Story tsk-turbid-toybox-tramps — an active `board_wait{waitOn:event}` must suppress lapse, wedge and stuck_turn, bounded by a documented max-wait that still escalates.
**Status:** Complete (PR open; the orchestrator merges on approval)

---

## Objective

`tsk-suave-textile-paints` (coverage S2) pushed `4772863c2` and declared `board_wait`, event `ci_green(2579)`. CI had 13 checks pending in a saturated runner queue. The reconciler raised `stuck_turn` twice anyway (`reconciler:stuckturn:002a08af-…`, 18:12 and 21:28), reason "tool activity but no board advance for … (the 4h0m0s advance-lapse bound)". `tsk-scenic-whistle-mines` (S4) got the same escalation while waiting on merges. Each escalation froze the row and paged the owner, even though the worker had followed the protocol.

## Root cause (file:line at `fec864f71`)

- `pkg/board/wait.go:23-24` (pre-fix header): "The ladder does NOT freeze an event-wait (§3: event-waits are full ladder citizens)". This was by design (claim-wait LLD §3), and it was pinned by `TestPin_EventWait_StaysLadderCitizen`.
- `pkg/board/reconciler.go:838` (the victims scan): `WHERE t.stage='in_progress' AND NOT t.pending_input`. An event-wait keeps `pending_input=false`, so every lease lapse of a waiting row entered the ladder. Nothing in the scan read `wait_on`.
- `pkg/board/reconciler.go:815-816`: `progressLapsed := last_progress_at < now() − HeartbeatLapseThreshold`. The wait declaration never writes the progress clock, so the clock kept aging through the wait. No credit was applied either: the #2573 pressure credit (`pressure_hold.go` `pressureProgressCredit`) covers pressured time only.
- v3 graph: `pkg/board/ladder_v3.go:607-635` (`decideV3`, the F4 rule). After the lapse nudge, the worker's tool activity answered the sentinel (`toolAnswered`) while `v.progressLapsed` was true, so the row was escalated stuck_turn with `composeStuckTurnWaitReason` (`ladder_v3.go:78-82`). That is the incident's reason, word for word.
- v2 graph: `pkg/board/session_activity.go:208-235` (`vetoWedgeOnSessionActivity`, #2554). The nudge led to a wedge verdict. The veto deferred it until `busy_renews` reached `boardBusyRenewCap` (`reconciler.go:505`) and then escalated stuck_turn.
- #2573 composition: `applyPressureHold` (`reconciler.go:981`) runs before the ladder. It only shelters pressured workspaces, so an unpressured waiting row went straight to the ladder.

## The fix

- **`pkg/board/event_wait_hold.go` (new).** `applyEventWaitHold` runs inside the sweep transaction after the suspension and channel-down freezes and after the backpressure hold. A lease-due victim with an ACTIVE event-wait is renewed in place (`freezeLeaseSQL`: one lease window, nudge slot cleared, busy/no-advance budgets reset). It writes one `event_wait_hold` audit row per lapse, emits an S4 Renewed event with `source=event_wait`, increments `board_event_wait_holds_total{outcome="held"}`, and is removed from the victim set. It never reaches the lapse arm, the sentinel, the wedge, the #2554 veto, or the stuck_turn arms.
- **The bound.** `EngineConfig.EventWaitMax` defaults to `EventWaitMaxDefault` = 24h; a value ≤0 clamps to the default. The condition grammar has no deadline, so this bound is the deadline. The age comes from the latest `wait_declared` audit row (minted in the same transaction as the `wait_on` write) and is judged server-side in the scan's `now()` (a LATERAL join on `idx_board_events_task_item`). A missing declaration row (aged out) counts as expired: if a wait can't be measured, it can't be unbounded. Past the bound, the next lease-due sweep escalates the owner question: `pending_input=true`, `pending_origin=stuck_turn`, `wait_on='user'`, and a "wait expired" reason naming the declared prose, the condition, the age and the bound. The claim is held: no wedge, no strike, no re-pool. This is audited as `wait_expired_escalation` + `wait_cleared{cleared:wait_expired}`, and counted under outcome `expired` and in `ladder_v3_escalations{origin=stuck_turn}`.
- **What the hold leaves alone.** Paused rows and rows without an identity keep `ladderLapseReason`. Dead sessions are still handled by phantom reap and resume reconcile, which run outside the ladder and ignore `wait_on`. How a wait ends is unchanged: any worker-anchored advance clears it.
- **Composition with #2573.** The pressure hold runs first, so a pressured victim never reaches the wait arm. Both are renew-in-place, so the order only decides which audit row names the hold. The wait bound is wall-clock and is not credited for pressured time. An expiry that falls inside a pressure episode escalates on the first unpressured lease-due sweep.
- **Docs and surfaces.** The claim-wait LLD §3 and HLD carry a dated amendment. The `board_wait` MCP description now tells workers that the lease is held, that they may end their turn, and that the wait is bounded. The `wait.go` header is updated. The design pin is renamed and flipped (`TestPin_EventWait_LeaseHeldNotLaddered`).

## TLA+ (`spec/tla/SprintBoard.tla`, spec first)

- New constants: `MaxWait`, `EventWaitHold`, `EventWaitBounded`. New variables: `waitUntil`, `escalated`. New actions: `DeclareEventWait`, `EventFires`, `StuckTurn`, `WaitExpire`, `OwnerResolve`. `Sheltered(s)` is a conjunct of `Cleared`, `Wedge` and `StuckTurn`.
- New checks: `EventWaitWellFormed` (inv), `NoEscalationWhileWaitingOnEvent` (action property; the quantifier sits inside the box so TLC names it), `EventWaitExpiryEscalates` (inv: the bound still escalates), and `EventWaitAgingResumes` (action).
- `PressureAgingResumes` and `StuckIsWedgeable` antecedents gain `~escalated[s] /\ ~Sheltered(s)`.
- Lane-enforced negatives (`negatives.tsv`):
  - `NEG_EventWaitNoHold` → `NoEscalationWhileWaitingOnEvent`. Trace: claim, tick, tick, declare, **Wedge**.
  - `NEG_EventWaitUnbounded` → `EventWaitExpiryEscalates`.
- `make tla`: MC_SprintBoard has 193,089 distinct states (98,769 before), depth 30, 99,086 pruned. `models.tsv` bounds were raised to 251,000 / 200,000 (a deliberate change). The README table and the IC-EW section are updated.

## Verification (first-hand)

- **Born red.** With the test file compiled against a symbol-only stub (no hold), `TestPin_EWA` (v3, the incident) failed: a sentinel was sent, `pending_input=true` (stuck_turn), and `wait_on` changed from `event` to `user`. `TestPin_EWB` (v2 + the veto) failed the same way. `EWC`/`EWD` (the bound) failed. `EWE` (a non-waiting row) passed.
- **Green.** All 5 `TestPin_EW*` pass. The full `pkg/board` integration suite passes on a fresh local PG 16.4 with all 71 migrations (173.7s). `pkg/board` unit tests pass. `tests/harness/questioncallback` integration passes. `go build ./...` is clean; gofmt and vet are clean.
- **Pre-existing, unrelated.** Several `cmd/workspace-agentd` MCP tests fail identically on pristine `origin/main` in this sandbox: the live workspace env leaks into the fixtures.
