# Worklog: agent-side activity sources for the idle auto-suspend

Task `tsk-visioned-toybox-restricts`. Incident: workspace 091fa3f6 was
idle-suspended at 2026-12-29 07:33Z (`idleTimeoutSeconds=3600`) while the
orchestrator was merging and tagging a release. The suspend killed the
in-pod release scripts.

## Problem

The idle clock (`llmsafespaces.dev/last-activity-at`) is fed only by the
user-proxy path. The orchestrator worked through MCP tools and shell, so
the clock aged. The board veto counted nothing because the board was
parked, and pending counts exclude paused rows by design. No session was
mid-turn at the moment the statusz mirror was read.

## Decision

The controller's existing board consult (`/api/v1/internal/workspaces/:id/board-pending`)
also carries an `activity` member (`pkg/board/idle_activity.go`):

- `lastActivityAt`: the newest of `session_presence.last_frame_at` (agentd's
  harness frames for every session, including tool-call parts; clamped to
  `now()`) and live-claim `last_heartbeat_at`/`last_progress_at`. If it is
  younger than the idle timeout, the controller treats the workspace as
  active. This is a clock reset, not a deferral: an orchestrator running for
  days is not cut by the 24h deferral ceiling. The timeout is the bound.
- `liveClaims` / `declaredWaits` in any pause state: a new deferral reason
  `BoardClaimsHeld`, bounded by the max-age like every other deferral.

The API also records `last-activity-at` on authenticated
`/internal/v1/automation/*` calls (the MCP board/trigger/workflow tools),
excluding agentd's timer-driven routes (presence, resource-pressure,
generation-health). Without that exclusion every running pod would stay
awake. Last assistant activity is covered by the presence frames: every
assistant message/part event stamps `last_frame_at`.

Order in the consult: activity hold, busy session, source unavailable,
pending work, then claims held. Busy sessions still defer (#2594). The board
is now consulted before the busy check, because activity outranks bounded
deferrals.

## Evidence

- Controller (`idle_suspend_agent_activity_test.go`): an orchestrator-only
  workspace (stale proxy clock, parked board, fresh frame) stays Active with
  no condition, including past an aged deferral. An abandoned one (frame older
  than the timeout) suspends. Parked claims defer with `BoardClaimsHeld` and
  suspend once past the max-age. An old API with no `activity` member keeps
  today's behavior.
- API: endpoint wire shape and 500 on activity failure
  (`internal_board_pending_test.go`). Tool calls record activity; telemetry
  routes and rejected callers do not (`pod_automation_activity_test.go`).
- PG (`pkg/board/idle_activity_integration_test.go`): newest frame per
  workspace with future-skew clamp; parked live claims and waits counted, with
  archived projects and dead claims excluded.
