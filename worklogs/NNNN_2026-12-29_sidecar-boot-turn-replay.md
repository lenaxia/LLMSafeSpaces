# Worklog: sidecar mode starts the boot turn replay

**Date:** 2026-12-29
**Session:** worker, task tsk-acidic-viperfish-reviews
**Status:** Complete (PR open)

## Objective
Sidecar mode never ran `startBootTurnReplay` (#2420 item 6), so any pod restart dropped the replay of the turn it cut. #2694's loop inventory declared this as a GAP row. Start it in sidecar mode through the shared loop table, read the restart marker the sidecar can see, and make sure it cannot double-fire with the #1732 turn-resume supervisor or the pi resume supervisor.

## Work Completed
- `authority_loops.go`: a new `boot_turn_replay` row. It is skipped for single-container mode, where `main()` still fires it inline after the credential and SSE-connect gates, and for pi, where `startPiTurnResumeSupervisor` has its own boot leg. `startAuthorityLoops` takes a `bootTurnReplayInputs` (the supervisor, the hint, and a gate to wait on).
- `sidecar_mode.go`: reads and consumes the hint early with `readSidecarBootPendingTurnHint`, before the muxes serve `refresh_workspace`. It holds the opencode leg's `turnResumeSup` and passes it to the row. The gate waits for the SSE subscriber and the boot credential sweep, matching main.go.
- `turn_resume_boot_replay.go`: `readSidecarBootPendingTurnHint` reads the PVC twin (`platform/last-restart-reason.json`) and falls back to the pod-local marker. The pod-local marker is on the `/sandbox-runtime` emptyDir, which dies with the pod. Both copies are consumed. `bootReplayLiveTurns` makes both arms skip sessions the harness is running a turn for.
- The inventory row is now a started row and points at the table row. `TestStartupInventory_TableStarted` pins that link.
- TurnLifecycle.tla: added `AgentdRestart` (the sidecar container restarts while the harness keeps running), `BootReplay`, the `ResumeOnlyCut` invariant, and the constants `MaxAgentdRestarts`, `ReplayLiveGuard` and `SharedLedger`. `MC_TurnLifecycleSidecar.cfg` is in the lane at 199,707 distinct states. `MC_TurnLifecycle` is unchanged at 141,689. Added NEGs `NEG_BootReplayLiveTurn` (ResumeOnlyCut) and `NEG_BootReplayOwnLedger` (NoDoubleResume).
- `topology_loop_parity_test.go` (#2695, merged after #2694 branched): the walker now expands `startAuthorityLoops` into `authorityLoopTable`'s rows per topology, honoring each row's `skip`. Without that, #2694's table hides every row from the guard (stale exceptions for the publisher and zombie sweep, a false one-sided reseed). The red demo now mutates the table row. `startBootTurnReplay`'s exception is `notPi` with the pi boot-leg reason, and `TestTopologyLoopParity_SeesTheBootReplayRow` pins the sidecar leg.
- K15: plants a legacy uid-1000 0600 refresh marker before the flip and asserts that the sidecar logs reading its hint (`K15-boot-replay`).

## Key Decisions
- The protocol did change, in two ways. The sidecar has an agentd-only restart, which the model could not express before. A boot pass on a live harness can also see a just-admitted turn with a dangling tail, and the code had no guard for it (the model's InfraResume already had `~busy`). Both are modeled, and each defense has a negative.
- The sidecar consumes the PVC marker. Nothing else reads it, and leaving it in place would let a sidecar-container restart inside the stale window re-read the hint.
- A failed live-status read fails open (the pre-guard behavior). The `msg_resume_<instruction>` inbox dedupe still applies underneath.
- The sidecar model runs one harness restart, not two. Two gave 450k states and about 7 minutes single-threaded, too close to the lane's 600s guard.

## Tests Run
- `go test -run 'SidecarBootReplay|ReadSidecarBootPendingTurnHint|StartAuthorityLoops|AuthorityLoop|StartupInventory|TestPin_RR_|TestPin_BC_|ProductionAuthorityLoopStarters|TopologyLoop|TestPiTurnResumeWiringPinned' ./cmd/workspace-agentd/`: ok.
- Full `go test -short ./cmd/workspace-agentd/...`: ok except `TestPiRefreshEnv_AppliesDeltaToChildEnv`, which fails on the base branch too, and one flake that passed when re-run 3×.
- Mutations: removing the live-turn guard fails `TestSidecarBootReplay_LiveTurnNeverReplayed`. Skipping the row for sidecar-opencode fails the marker-present, table and inventory tests.
- TLC: `MC_TurnLifecycle` 141,689 and `MC_TurnLifecycleSidecar` 199,707, both clean with 0 prunes. Both NEGs fail with exactly their pinned property. `go test ./spec/tla/` ok.

## Files Modified
- `cmd/workspace-agentd/{authority_loops.go,authority_loops_test.go,authority_loops_inventory_test.go,main.go,sidecar_mode.go,turn_resume_boot_replay.go,turn_resume_boot_replay_test.go,sidecar_boot_turn_replay_test.go,turn_resume_pi_2222_test.go}`
- `spec/tla/{TurnLifecycle.tla,MC_TurnLifecycle.cfg,MC_TurnLifecycleSidecar.cfg,NEG_BootReplayLiveTurn.cfg,NEG_BootReplayOwnLedger.cfg,Design_TurnLifecycle.cfg,PR3_TurnLifecycle.cfg,NEG_RestartUnobserved.cfg,models.tsv,negatives.tsv,README.md}`
- `scripts/us2-kind-integration.sh`, `scripts/us2_kind_script_test.go`, `CHANGELOG.md`
