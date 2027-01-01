# Worklog: Restart drain bounded by session progress, not just time

**Date:** 2026-12-30
**Session:** Board task `tsk-atomic-lantern-rushes` (PR #2744): a plain workspace restart stalled up to 60 min behind 'busy' sessions that made no progress.
**Status:** Complete

---

## Objective

2026-12-30 12:51 PT, workspace aacdc929: a restart-generation bump sat
behind 'busy' sessions that made no progress, up to `drainStallBound=60m`.
The controller's progress signal was coarse (busy-set churn / ContextUsed,
one change per completed model step), so a wedged turn and a long silent
tool call looked the same and both got the full hour. Only refresh-compute
sets force. Goal: bound the drain by per-session progress (a no-progress
window) plus a wall-clock cap, and log why each drain ended.

---

## Work Completed

### agentd statusz `activity_ages` (opencode + pi)

- For each rendered-busy session, the seconds since the harness last did
  WORK for it (new tracker `lastWorkAt` / pi `lastWorkAt`: parts, tool
  calls/results, messages, step usage), or since the turn began
  (`busySince`) when that is newer. -1 means busy with neither stamp.
- Lifecycle frames (session.status including repeated busy/retry,
  session.execution.*, session.updated/created/renamed/idle/error; pi
  agent_start/end/settled, auto_retry_*, session_info_changed) stamp
  liveness (`lastEventAt`, #1342 unchanged) but not `lastWorkAt`.
  `busySince` stamps only on the not-busy → busy transition, so a harness
  re-emitting status for a wedged turn (d8bed486 class) cannot reset the
  clock or hold the drain to the cap.
- Presence-ordinal advances ride the same events (tool parts, turn ends),
  so this covers "new message, tool call, or ordinal advance".
- Busy source: `activity_ages` is computed over statusz's rendered
  `Sessions[].Status`, i.e. after the sessionstate authority overlay
  (`busyTruth`) through the lane-6 vocabulary. An authority-unbusied
  (stale) session has no entry and cannot hold the drain. MCP
  `session_metadata` and the presence row use the same lane-6 vocabulary
  but read the raw harness registry with no overlay, so they can briefly
  disagree with the drain.

### Controller drain (`session_drain.go`)

- The no-progress window (default 5m, `--session-drain-no-progress-window`)
  opens at the last observed activity, so a session already silent past the
  window is cut on the first poll. Fresh activity (beyond a 1s truncation
  slack) advances it; -1 is not progress.
- The wall-clock cap (`--session-drain-max-wait`, default 60m) bounds
  progressing turns. A pre-field agentd (no `activity_ages`) keeps the
  coarse signal with the cap as its stall bound, never worse than before.
- One Info log per drain end, outcome `all_idle | no_progress | timeout |
  failed_open`; the SessionDrainForced event names the outcome.
- Flags are validated positive at startup; Helm `controller.sessionDrain*`
  renders nothing by default.
- Cut turns: the deletion is the usual graceful SIGTERM; the replacement
  pod's boot replay (`turn_resume_boot_replay.go`, marker arm + sweep arm)
  re-drives them.

### Review fixes (42ba7b76e review)

- `fresh-turn-cut-on-stale-cross-turn-work`: a just-begun turn read as
  silent against the previous turn's last work (busy transitions stamp
  liveness only), so the first-poll anchor opened the window already
  expired. `activityAges` (and the pi snapshot) now fall back to
  `busySince` when it is newer than `lastWorkAt`.
- `usage-message-work-arms-untested`: the nested usage arm's and the flat
  message-level arm's `noteWork` calls were shadowed by the generic
  nested stamp and the trailing sessionID arm, so reverting them could not
  fail any test. Removed the duplicates (one stamp site per frame shape)
  and added `TestActivityAges_WorkArms`, which fails if any remaining site
  stops stamping (checked by mutating each).
- Reworded the "same busy truth as session_metadata" claim (CHANGELOG,
  `session_drain.go`, `server.go`); the `WorkspaceLifecycle.tla` elision
  note now names `SessionDrainBounds`.

---

## Key Decisions

- The no-progress window keys on WORK, not liveness: a harness can emit
  status churn for a dead turn indefinitely.
- The turn start counts as the start of the work window (agentd side, not
  controller side): agentd owns the per-session busy-since, and the
  controller keeps no busy notion of its own.
- Legacy agentd falls back to the cap rather than the short window: the
  coarse signal cannot see a long silent tool call, so the short window
  would cut healthy turns.
- The drain is not TLA-modeled: it only delays and is bounded; the
  `WorkspaceLifecycle.tla` elision note records that.

---

## Blockers

None.

---

## Tests Run

- `controller/internal/workspace/session_drain_progress_test.go`: stuck
  busy → proceeds after the window (not before); already-silent → proceeds
  on first poll; a fresh turn is not cut on the first poll but is cut once
  silent past the window; -1 → cut after the window; progressing turn →
  waits through the whole cap, then `timeout`; a re-observed event is not
  progress; configurable window/cap; legacy pod not cut by the short
  window; log outcome pins.
- `cmd/workspace-agentd/statusz_activity_ages_test.go`: the real statusz
  handler with a busy-truth overlay; pi snapshot parity (including a fresh
  turn after stale work); lifecycle churn does not advance the work clock
  or reopen a turn's window; a fresh turn opens its window at the busy
  transition; every usage/message frame shape stamps work.
- `controller/main_sessiondrain_test.go`, `helm/session_drain_chart_test.go`.
- `go build ./...`; `go test ./cmd/workspace-agentd/ -run
  'Activity|Tracker|Statusz|Drain' -count=1`; `go test
  ./controller/internal/workspace/ -count=1`; `go test ./spec/tla/`: ok.
- Pre-existing, unrelated local failures (fail on main too, sandbox env):
  `pkg/agentd/sharedmode` setgid-mode pins, `TestSupervisePiSubprocess_*`,
  `TestPiRefreshEnv_AppliesDeltaToChildEnv`.

---

## Next Steps

- After rollout, watch the controller's "session drain ended" log lines for
  the `no_progress` / `timeout` mix; if healthy long tool calls get cut,
  raise `controller.sessionDrainNoProgressWindow` rather than the cap.

---

## Files Modified

- `cmd/workspace-agentd/session_tracker.go`, `pi_state.go`, `server.go`,
  `harness_driver.go`, `statusz_activity_ages_test.go` (new)
- `pkg/agentd/types.go`
- `controller/internal/workspace/session_drain.go`, `reconciler.go`,
  `phase_suspend.go`, `session_drain_test.go`,
  `session_drain_progress_test.go` (new)
- `controller/main.go`, `controller/main_sessiondrain_test.go` (new),
  `controller/internal/controller/controller.go`,
  `controller/internal/controller/eventbuswiring/eventbus_wiring_envtest_test.go`,
  `controller/internal/controller/setup_wiring_envtest_test.go`
- `helm/values.yaml`, `helm/templates/controller-deployment.yaml`,
  `helm/session_drain_chart_test.go` (new)
- `docs/operator/agentd-delivery.md`, `spec/tla/WorkspaceLifecycle.tla`,
  `CHANGELOG.md`, this worklog
