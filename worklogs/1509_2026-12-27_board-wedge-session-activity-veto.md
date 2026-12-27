# Board wedge verdict: veto on session activity (2026-12-27 incident)

Issue: #2553

## Incident

Three stories were failed by the reconciler's wedge verdict while their workers were still running tool calls on a CPU-starved pod (2 cores at 100%, memory at 98%; one golangci-lint package run took about 12 minutes). Two of them were claimed at 04:14:28 and wedged at 05:55:28. The third was claimed at 04:18:28 and wedged at 05:59:58, with its PR already pushed.

## Signal and threshold (step 1). Line numbers are from main at b539e79d4

- `pkg/board/reconciler.go:804`: `progressLapsed = last_progress_at < now() - HeartbeatLapseThreshold`. The threshold is 90m by default (`pkg/board/board.go:357`). `last_progress_at` is written only by the claim mint and stage transitions (`stage.go:640`). Tool activity and heartbeats do not write it.
- `reconciler.go:1530` (the v2 #2043 lapse arm) sets Busy/Moved/EventsAfterNudge to false. `ladder_v3.go:779` (the v3 belt) refuses on `!v.progressLapsed`.
- Quiet arms → nudge → `NudgeMeasureWindow` (10m) expires unanswered, because the worker is mid-turn and cannot see the sentinel → `ladderWedge` (`reconciler.go:1669/1735`, and `ladder_v3.go` decideV3) → `reconciler.go:1271` writes failed with `failure_count+1`, then abort and archive.
- The timing matches the incident: 04:14:28 + 45m lease (busy-belt deferral) → 05:44:28 (progress lapsed, nudge) → +10m → wedge at 05:55:28.

## Assumptions, each validated

1. Board progress is written only at mint and stage transitions. Validated by grepping `last_progress_at\s*=` across pkg/board: engine.go:370/647, persona.go:333, stage.go:640/1120/1155, reconciler.go:2920.
2. The workers were executing at the moment of the kill. Validated with session_read on both sessions: shell tool calls ran until 05:55:2x, and the error was "Command interrupted".
3. The production liveness hub is wired as the AssigneeQuietSource. Validated at `api/internal/app/app.go:2007` (`board.WithQuietSource(boardLivenessHub)`). Its QuietSeconds is the time since the last MESSAGE_*/PART_* frame (`board_liveness.go:182`). BusySeconds is set only while derived-busy is true.
4. The incident's verdict took a path on which tool activity was invisible: v2, or the v3 no-row/non-authority floor. If an authority row with advancing reaction_seq had existed, the row would have been escalated rather than wedged (decideV3 F4 rule), and both workers ran tool calls after the nudge. Board events are not readable from the worker surface, so the exact graph is inferred from the timing and the code. The fix covers both graphs.

## Fix (step 2)

`pkg/board/session_activity.go`: a post-decision veto that both ladder graphs share, wired in rc1Reclaims after decideVictimV3/V2. A `ladderWedge` verdict is re-checked against:
- a worker-activity frame inside `SessionActivityWindow` (10m), taken from the hub quiet clock or the presence row's `last_frame_at`;
- derived-busy (a tool call in flight) with frame silence inside `SessionBusyQuietBound` (60m). A published idle authority row overrides this, following the #2132 rule.

If the session is active and below the busy cap, the row is deferred with `session_active`: renewed in place, audited, sentinel kept, `busy_renews` incremented. At the busy cap or the #2044 no-advance cap, the row is escalated to `stuck_turn`, an owner question that keeps the claim. An active session is never wedged.

The wedge verdict still applies to a session that is idle (no frame inside the window and not busy), has a busy bit latched past the bound, has a dead presence row, is unknown or deleted, or has no source available.

## Strike accounting (step 3)

The wedge goes straight to failed and bypasses the AttemptsCap ladder. With this fix it no longer fires on executing sessions. Lapse reclaims caused by pressure, such as the 04:13 wave, still count toward `failure_count`. Excluding them needs a pressure classification recorded at reclaim time, and none exists today. This is filed as follow-up in #2553 and is not changed here.

## TLA+ (step 4)

SprintBoard gains `working`, `WorkerActivity`, `Wedge`, and a deferral in `Tick` for claims whose session is working. New checks: invariants `WorkingNeedsLiveSession` and `StuckIsWedgeable`, and transition properties `NoWedgeWhileWorking` and `ActiveClaimNeverTaken`.
- Mutation M6 (drop `~working` from `Wedge`) violates `NoWedgeWhileWorking`.
- Mutation M7 (`Tick` clears working claims) violates `ActiveClaimNeverTaken`.
- 65,861 distinct states. models.tsv and README are updated. `make tla` passes.

## Tests (step 5)

- `session_activity_unit_test.go` (hermetic):
  - the incident regression on v2 and on the v3 floor (progress stale 100m, frame 5m ago → not wedged);
  - mid-tool-call busy;
  - a genuinely idle session (30m, not busy) is still wedged;
  - stuck shapes: latched busy, dead row, unknown, no source;
  - at-cap escalation;
  - non-wedge decisions are left untouched;
  - classifier edge cases.
- `session_activity_integration_test.go` (CI PG lane): the full sweep, both for the active session (not wedged, defer audited, no strike, no abort) and for the idle session (wedged).
  - 20261227-A also asserts, in the store, `busy_renews==1` and the defer payload (`source=session_active`, the activity evidence).
  - 20261227-C (review r0, seeded): `busy_renews=3` (the depose pin's seeding pattern) → the vetoed verdict escalates to `stuck_turn`. The row stays in_progress with the claim held, no wedge, no strike, no abort, and no further defer.
  - 20261227-D (review r0, driven): no hand-set counters. Real sweeps over an executing-but-never-progressing session move `busy_renews` 0 → 1 → 2 → 3 (exactly 3 `session_active` defers), and then `stuck_turn` lands with the claim held. Mutation check: removing the `+1` from the defer write fails A and D (`trail [0]`, the hold never ends).
- Existing-behavior pin: heartbeat_lapse_2043 2043-B, where with no quiet source a lapsed, unanswered row is still wedged.
