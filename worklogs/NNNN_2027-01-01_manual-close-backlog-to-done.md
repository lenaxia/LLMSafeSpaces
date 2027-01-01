# Worklog: the manual close — backlog (or paused) → done for work that landed outside the board

**Date:** 2027-01-01
**Session:** Board task `tsk-outland-dune-sweeps` (owner report, thread 149).
**Status:** Complete (PR open; CI pending)

## Objective

Acting on the owner's answer, the agent could not move stories whose work had
already merged outside the board: `moveStageTx` had no exit from backlog except
`task_start`, the pause gate refused every forward write, and backlog → done fell
to the "not enumerated" refusal.

## Work Completed

- `pkg/board/manual_close.go` (new): `manualCloseTx`. Source shapes: backlog
  (paused or not), or a paused in_progress / in_review row when a reason is
  given on a non-worker surface. Walls: the worker surface, any token-bearing
  write, and the claim holder's own session (raw id or resolved phrase, on the
  held transaction) refuse with `manager_surface_only`; wrap-up rows refuse;
  flagged rows never reach the arm. A missing reason is `invalid_input`; the
  reason is capped at 2000 characters and the PR reference at 512.
- The write: `updateStageTx` to done, clearing the claim columns (a no-op on a
  backlog row), `requeued_at` and `is_blocked`; archive candidates only when the
  row held a claim; `doneCascade` (dependents, epic completion, review settle).
  The `move_stage` event payload carries `manual_close`, `close_reason`,
  `pr_ref`, `released_claim`; the transition's evidence is the PR ref (or
  `evidenceUrl`).
- `pkg/board/stage.go`: the `{backlog, done}` table row; the manual
  classification sits before the pause gate and bypasses the claim-token guard;
  `MoveStageWith` + `MoveStageOptions` (MoveStage delegates, so the 200+ existing
  call sites are unchanged).
- Surfaces: REST and pod-manager handlers bind `reason` / `prRef`
  (`boardManager.MoveStageWith`); agentd's `board_move_stage` schema and
  description; the platform MCP's `reason` / `pr_ref` (variadic
  `BoardManualClose` on the client); OpenAPI, Go SDK and TS SDK request types.
  The bulk move is unchanged (it carries no reason, so a bulk backlog → done
  refuses with `invalid_input`).
- TLA+: `ManualClose(s)` on `SprintBoard.tla` with the `closed` audit variable,
  gated by `ManualCloseEnabled` (FALSE on every existing config) and
  `ManualCloseReleasesOnlyHeld` (the NEG knob). `DoneGuard` admits the audited
  close; `ActiveClaimNeverTaken` admits the human close; `Blocked` reads a done
  row as unblocked. New `ClosedIsDone` and `ManualCloseReleasesOnlyWhatItHolds`.
  New `MC_SprintBoardClose` (2 stories, 2,354,343 distinct, 984,390 pruned,
  timeouts row 1200 s) and born-red `NEG_ManualCloseReleasesUnheld`.

## Key Decisions

- The in-flight shape is reached only with a reason from a non-worker surface,
  so every existing answer (task_paused, claim_token) is unchanged without one.
- A blocked story may be closed (the human's call); the close clears its
  `is_blocked`.
- The model leaves pause out and lets every in-flight row close — an
  over-approximation, sound for the safety properties it checks.

## Tests Run

- PG 16 (local, migrated), `TestBoardSuite` + `TestBoardSuiteConstrainedPool`:
  the new `TestManualClose_*` pins (owner close audited + dependents unblock;
  manager allowed / worker refused / reason required; paused backlog; paused
  in-flight — holder refused, claim + slot released; flagged rows refuse;
  blocked story closes unblocked), the updated `TestKill_StageMachineGuards`
  rows and `TestBulk_PreCheckBoundaryDelegatesAuthority`.
- `api/internal/handlers` (REST + pod manager thread the fields), `pkg/mcp`
  (the tool threads `reason` / `pr_ref`), `cmd/workspace-agentd`, `spec/tla`.
- TLC: `MC_SprintBoardClose` clean; `NEG_ManualCloseReleasesUnheld` violates
  exactly `ManualCloseReleasesOnlyWhatItHolds` (EngineClaim → ManualClose(2)).
