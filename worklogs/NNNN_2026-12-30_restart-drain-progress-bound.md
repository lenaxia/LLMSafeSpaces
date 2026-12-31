# Restart drain bounded by progress (tsk-atomic-lantern-rushes)

## Incident

2026-12-30 12:51 PT, workspace aacdc929: a restart-generation bump sat
behind 'busy' sessions that made no progress, up to `drainStallBound=60m`.
The controller's progress signal was coarse (busy-set churn / ContextUsed —
one change per completed model step), so a wedged turn and a long silent
tool call looked the same and both got the full hour. Only refresh-compute
sets force.

## Change

- agentd statusz `activity_ages` (opencode + pi): per rendered-busy session,
  seconds since the harness last carried WORK for it (new tracker
  `lastWorkAt` / pi `lastWorkAt`: parts, tool calls/results, messages, step
  usage); -1 = busy with no work stamp. Review fix: lifecycle frames
  (session.status incl. repeated busy/retry, session.execution.*,
  session.updated/created/renamed/idle/error; pi agent_start/end/settled,
  auto_retry_*, session_info_changed) stamp liveness (`lastEventAt`, #1342
  unchanged) but NOT `lastWorkAt`, and there is no busy-mark fallback — a
  harness re-emitting status for a wedged turn (d8bed486 class) cannot hold
  the drain to the cap. Presence-ordinal advances ride the same events (tool parts, turn
  ends), so this subsumes "new message, tool call, or ordinal advance".
- **Busy source**: the drain reads rendered `Sessions[].Status`, computed
  after the sessionstate authority overlay (`busyTruth`) through the lane-6
  vocabulary — the same truth MCP `session_metadata` and the presence row
  use. `activity_ages` is computed over that rendered busy set, so an
  authority-unbusied (stale) session has no entry and cannot hold the drain.
- Controller drain (`session_drain.go`): the no-progress window (default 5m,
  `--session-drain-no-progress-window`) opens at the last observed activity
  (an already-silent session is cut on the first poll); fresh activity
  (beyond a 1s truncation slack) advances it; -1 is not progress. The
  wall-clock cap (`--session-drain-max-wait`, default 60m) bounds
  progressing turns. Pre-field agentd (no `activity_ages`) keeps the coarse
  signal with the cap as its stall bound — never worse than before.
- One Info log per drain end: outcome `all_idle | no_progress | timeout |
  failed_open`; the SessionDrainForced event names the outcome.
- Flags validated positive at startup; Helm `controller.sessionDrain*`
  render nothing by default.

Cut turns: the deletion is the usual graceful SIGTERM; the replacement
pod's boot replay (`turn_resume_boot_replay.go`, marker arm + sweep arm)
re-drives them.

## Tests

- `controller/internal/workspace/session_drain_progress_test.go`: stuck busy
  → proceeds after the window (not before); already-silent → proceeds on
  first poll; -1 → cut after the window; progressing turn → waits through
  the whole cap, then `timeout`; re-observed event is not progress;
  configurable window/cap; legacy pod not cut by the short window; log
  outcome pins.
- `cmd/workspace-agentd/statusz_activity_ages_test.go`: real statusz
  handler with a busy-truth overlay; pi snapshot parity; lifecycle churn
  (repeated status busy/retry, session.updated, execution.started, nested
  shapes; pi agent/retry events) does not advance the work clock while a
  part/tool frame does.
- `controller/main_sessiondrain_test.go`, `helm/session_drain_chart_test.go`.

Pre-existing, unrelated local failures (fail on main too, sandbox env):
`pkg/agentd/sharedmode` setgid-mode pins, `TestSupervisePiSubprocess_*`,
`TestPiRefreshEnv_AppliesDeltaToChildEnv`.
