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
