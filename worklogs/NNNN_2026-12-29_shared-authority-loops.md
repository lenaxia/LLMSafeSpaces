# Worklog: one authority-loop table for both agentd topologies

**Date:** 2026-12-29
**Session:** worker (regal-railroad-rockets), task tsk-weathered-shanty-sings
**Status:** Complete (PR #2694 open)

## Objective
Prevent a repeat of the #2688 P0, where the sidecar's hand-maintained copy of the startup sequence was missing the board presence publisher. Declare the authority-side loops once for single-container, sidecar-opencode and sidecar-pi, with commented per-topology exceptions, and inventory every other starter.

## Work Completed
- `cmd/workspace-agentd/authority_loops.go`: `authorityLoopTable` (reseed → watchdog → presence publisher → zombie sweep) with `skip` entries per topology, plus `startAuthorityLoops`. Replaces #2688's `armSidecarAuthorityLoops`. Both `main()` and `runSidecarCommand` call it.
- `main.go` now calls the shared `wireSidecarNotifierBus` instead of its inline copy, which had the same body.
- `authority_loops_inventory_test.go`: scans `main()`, `runSidecarCommand` and `buildSidecarDeps` for starters and fails when a starter is added to or dropped from one entry point without a declared inventory row.
- The inventory found three loops that run in single-container mode and nowhere in sidecar mode: `boardPressureLoop`, `startRelayLiveness` and `startBootTurnReplay`. They are declared as GAP rows. Following orchestrator decision A, they are fixed in follow-ups: tsk-spherical-milestone-folds, tsk-savvy-javelin-recants and tsk-acidic-viperfish-reviews.
- Review r1: `TestAuthorityLoopsCallSitesPinned` now pins every `productionAuthorityLoopStarters` field to its real starter, not just the publisher. Dropped the unused `started` return value from `startAuthorityLoops`.

## Key Decisions
- Kept the shared table small, covering only loops that are armed once the authority exists. Ordering-bound starters (boot gates, deps construction, supervisor link) stay inline and are covered by the inventory test, so removing single-container mode (tsk-claret-octave-upholds) is a deletion.
- The GAP loops were not started as-is, because each one needs sidecar-specific work: the cgroup source, the read-only `/workspace`, and restart-marker consumption.

## Blockers
None.

## Tests Run
- `go test -run 'TestStartAuthorityLoops|TestAuthorityLoop|TestProductionAuthorityLoopStarters|TestStartupInventory' ./cmd/workspace-agentd/`: ok.
- Red demo: I swapped each of the five production starters (reseed, watchdog, publisher, zombie sweeper, zombie gate) for a no-op in turn. Each swap made `TestAuthorityLoopsCallSitesPinned` fail. Deleting the sidecar `startAuthorityLoops` call also made it fail.

## Next Steps
The three GAP follow-up stories above.

## Files Modified
- `cmd/workspace-agentd/authority_loops.go`
- `cmd/workspace-agentd/authority_loops_test.go`
- `cmd/workspace-agentd/authority_loops_inventory_test.go`
- `cmd/workspace-agentd/main.go`
- `cmd/workspace-agentd/sidecar_mode.go`
- `cmd/workspace-agentd/sidecar_eventbus.go`
- `cmd/workspace-agentd/sidecar_presence_publisher_test.go` (deleted)
- `CHANGELOG.md`
- `worklogs/NNNN_2026-12-29_shared-authority-loops.md`
