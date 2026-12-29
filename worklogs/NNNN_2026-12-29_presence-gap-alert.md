# Worklog: presence-gap metric, alert and board_health state (#2688)

Task `tsk-swarthy-shovel-snorts`. Follow-up to the 2026-12-29 P0: after
the 0.44.80 sidecar re-flip, sidecar-mode opencode workspaces published no
board presence (fixed in 0.44.81). The API watchdog froze every claim and
logged `channel down — claims frozen`, but nothing alerted; the first
signal was the 2h `stale_presence` escalation.

## Change

- `api/internal/app/board_presence_gap.go`: `presenceGapTracker`, a
  per-workspace state machine (untracked / ok / down) fed once per
  watchdog pass. Gauges `llmsafespaces_board_presence_channel_down`,
  `..._last_beat_age_seconds` and `..._live_claims`, labelled by
  `workspace_id`. Series exist only for workspaces with a channel row and
  live claims, and are deleted when either goes away. Live claims means
  `in_progress` with a claim token, including paused and pending_input
  rows, so the signal holds after the 2h escalation.
- The watchdog's `channelDownArm` runs one grouped count query per pass
  and feeds the tracker. It only observes: a failed count logs and skips,
  and the freeze/escalation writes are untouched. Down entry is logged
  once (warn) and exit once (info).
- `LLMSafeSpacesBoardPresenceChannelDown` (warning, `for: 5m`,
  `max by (workspace_id)` so API replicas don't duplicate).
- `board_health.presence_channel`: `state` + `since` on the line,
  `state` per workspace entry.

## Tests

- `TestPresenceGapTracker_*`: transitions, the stale bound, no-claims is
  not down, series deletion, re-entry.
- `TestPresenceLineState_2688`: the line verdict.
- PG pins (CI): watchdog pass flips the gauge; health line state/since.
- promtool: fires at 6m, not at 4m; one alert per workspace across two
  replicas; a 3m blip never fires; it resolves after recovery.

## Review r0 (bot, request-changes)

- Failure paths: the live-claim count is now a seam
  (`countLiveClaims`). Channel-read and count failures tick
  `llmsafespaces_board_presence_gap_observe_failures_total{stage}`, and
  the new `LLMSafeSpacesBoardPresenceGapBlind` alert (warning,
  `increase[5m] > 0` held 10m, so a single blip can't fire) pages on it.
  `TestObserveGap_CountFailureHoldsGauges` pins it: gauges and tracker
  hold, the counter ticks, a warn is logged, and recovery refreshes.
- Wording: paused and escalated claims aren't frozen by the arm. The
  gauge help and alert text now say in-flight claims are frozen and
  paused/escalated ones are held.
- The tracker no longer keeps its own stale bound. `observe` takes the
  watchdog's `cfg.channelStaleAfter` (`TestObserveGap_UsesWatchdogStaleBound`).
- Renamed the shadowing `now` string.

## Review r1

- `TestChannelDownArm_ChannelReadFailureCounted`: with a dead-DSN pool,
  the arm's channel read fails, ticks `{stage="channel_read"}` (not
  `claim_count`), logs a warn, and leaves the gauges and tracker as they
  were.
- CHANGELOG: removed the last unqualified "claims are frozen" wording.
