# Worklog: one busy source for session_list, session_metadata and the controller

**Date:** 2026-12-31
**Session:** secluded-henna-plumbs
**Task:** tsk-fossil-trinket-cheers (epic: Restart robustness)
**Branch:** `fix/busy-single-source` (PR #2758, rebased onto `origin/main`)
**Status:** Complete — agreement test and full agentd/controller suites green locally; PR approved, awaiting CI on the rebased head.

---

## Objective

Found 2026-12-30 restarting workspace aacdc929: session_list implied busy
(`time.busy > time.idle`), session_metadata said `busy:false` for the same
sessions, and the controller's drain counted busy from statusz. Pick one
authoritative busy source, use it in all three, and test that they agree for
idle, busy and interrupted sessions.

## Work Completed

### What was wrong

- **session_list** served the raw harness rows. On 2.x a reader derives busy
  from `time.busy > time.idle`, a durable stamp that a turn killed mid-flight
  never closes (#2596).
- **session_metadata** read the live registry, but the seam's 2.x arm passes
  the presence word through verbatim (`running`) and the lane-6 table did not
  know it, so every live 2.x turn read `busy:false`. The same gap hit the other
  MCP busy sites (compact scheduling, send_message's label, the single-busy
  default).
- **statusz** (the controller's drain snapshot and idle-suspend veto read its
  `Sessions[].Status`) composed tracker ∥ authority ∥ registry floor. The floor
  was add-only, so a stale tracker or authority mark stayed busy after the
  harness stopped running the turn.

### Change

- `cmd/workspace-agentd/busy_source.go`: `sessionLiveBusy` is the verdict —
  the registry entry classified by the lane-6 table, minus the #1574
  pending-ask carve-out. The authority snapshot reaches the MCP tools through
  `setLiveBusyTruth`, installed next to the statusz handler.
- Lane-6 table: `running` is a live turn.
- session_list: each row gets `busy` (or `busy_unknown` when the registry read
  failed), spliced into the row bytes; V1 array and 2.x envelope both handled.
- session_metadata: `busy` is `sessionLiveBusy`.
- statusz: `applyRegistryCeilingLocked` runs after the floor. With a readable
  registry, a busy-rendered session the registry does not list renders idle
  and its tracker mark is settled, unless the tracker saw that turn start
  after the registry read. The floor now calls `sessionLiveBusy` too.
- `pkg/agentd`: `SessionStatusBusy` / `SessionStatusIsBusy`, used by statusz's
  `SessionsActive`, the controller drain snapshot and `busyAgentSessions`.

## Key Decisions

- The authority is the harness live registry (V1 `/session/status`, 2.x
  `/api/session/active`), not the row stamps: the stamps are durable and lie
  after an interrupted turn; the registry is what #2596's bracket already
  trusts.
- The #1672 "add-only floor" ruling is superseded: a readable registry is now
  also a ceiling. Safety: an unreadable registry (error/404/stale past grace)
  leaves the composition untouched, and tracker evidence newer than the cached
  read wins in either direction.
- Fakes that answered `{}` for every route now serve the registry route as 404
  where the test pins the tracker/authority composition on its own (`{}` is a
  readable, empty registry under the new ruling).

## Blockers

None. CI note: `TestPiAbort_ChildRestartBetweenDrainAndRequeue` (from #2745)
fails intermittently under `-coverpkg=./...` instrumentation; reproduced on a
clean `origin/main` checkout (1/10), so it is not caused by this change.

## Tests Run

- `go test ./cmd/workspace-agentd/...` — pass (skipping
  `TestSupervisePiSubprocess_*` / `TestPiRefreshEnv_*`, which fail on main in
  this sandbox too).
- `go test ./controller/internal/workspace/ ./pkg/agentd/` — pass.
- `golangci-lint` on touched packages — 0 issues.
- New: `TestBusySource_SessionListMetadataStatuszAgree` (V1 + 2.x; idle, busy,
  interrupted, user-blocked; asserts session_list = session_metadata = statusz
  = controller count), `TestBusySource_CeilingKeepsATurnNewerThanTheRegistryRead`,
  `TestBusySource_SessionListUnknownWhenRegistryUnreadable`,
  `TestBusyCounts_ReadAgentdVerdict` (controller).
- Mutation check: disabling the ceiling fails the statusz legs for the
  interrupted session; removing `running` fails the 2.x list/metadata legs.

## Next Steps

- On 2.x, session_list's raw body is the `{data, cursor}` envelope, so the
  archived filter and the phrase rewrite (both expect a bare array) pass it
  through unchanged — a separate story.
- The pi-abort re-drive timing flake above — a separate story against #2745.

## Files Modified

- `cmd/workspace-agentd/busy_source.go` (new), `busy_source_test.go` (new)
- `cmd/workspace-agentd/session_tracker.go`, `server.go`, `mcp_server.go`,
  `mcp_tools.go`, `session_status_vocab.go`
- `cmd/workspace-agentd/busy_overlay_test.go`, `busy_settle_1722_test.go`,
  `registry_floor_test.go`, `session_ref_test.go`, `session_status_vocab_test.go`
- `controller/internal/workspace/idle_suspend_veto.go`, `session_drain.go`,
  `busy_source_test.go` (new)
- `pkg/agentd/types.go`
- `CHANGELOG.md`
