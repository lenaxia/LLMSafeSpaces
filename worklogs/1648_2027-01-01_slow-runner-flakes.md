# Slow-runner flakes in cmd/workspace-agentd (tsk-rainy-cliff-masks, PR #2803)

Date: 2027-01-01 · Branch: fix/slow-runner-flakes · Base: origin/main 6d5668b33 · Test-only change.

## Objective

Three tests passed on GitHub-hosted runners but failed on the slower self-hosted proof runs. They were one of the gates before CI moves to the EKS runners.

1. `TestSuperviseOpencode_OpenCodeOverlayMatch_SpawnsOverlayNotPath`: failed after 17.15 s, then `WARNING: DATA RACE` in `os/exec.(*Cmd).Wait` (run 53134006901).
2. `TestMCPCompact_PiHarness_FastCommandsKeepProbeBudget`: failed in 0.08 s (same job).
3. `TestProcVitalsGatherer_RefusedAfterBootGraceIsHung`: a latent port-reuse bug (run 53134374307).

## Root causes

1. **Overlay test.** Its shutdown deadline was 10 s, but the supervisor's shutdown waits up to `shutdownFlushWait` (also 10 s) for the writeback flush. On a busy disk the test timed out. `t.Fatal` then ran the cleanup, which called `cmd.Wait()` while the test's shutdown goroutine was still waiting on the same process: two concurrent `Wait` calls, which is a race inside os/exec. I reproduced it locally by loading the disk with `dd`. The old binary failed 2 of 3 runs with the same message and three race reports.
2. **Pi probe-budget test.** The CI failure was `TempDir RemoveAll cleanup: directory not empty`, not the budget assertion. The budget is already injected (80 ms), and the fake holds its answer for at least 400 ms, so the check holds on any runner speed. The real bug was that `piSeamFixture` never stopped the fake pi children it spawned. A child still booting or answering wrote into the fixture while the temp dir was being removed.
3. **Refused-port tests.** These bind `127.0.0.1:0`, close the listener, and then expect a dial to be refused. Any process on the host can take the freed ephemeral port in between.
4. **Watchdog boot-window test (found by the stress runs).** `TestWatchdogRespawnBootWindow_NeverKills_RealSubprocess` sent exactly ten ticks and expected ten failures. On a slow runner the 40 ms boot probe can time out before the fake's one healthy answer is served. That answer then lands on a later tick and resets the count (log: `1, healthy, 1..9`).

## Fixes (test files only)

1. `startSupervisorProcess` (opencode_overlay_test.go) makes one goroutine the only caller of `cmd.Wait`; every other wait reads its done channel. `waitFor` fails as soon as the supervisor exits. The 90 s bound only catches a hang. The pi overlay test uses the same helper.
2. `piSeamFixture` registers `sup.policy.Shutdown` so it runs after `srv.Close` and before `t.TempDir`'s RemoveAll.
3. `refusedTCPAddr` / `refusedTCPPort` (refused_addr_test.go) keep the port bound by a raw socket that never calls `listen(2)`. Connections get a RST (ECONNREFUSED). `SO_REUSEADDR` is not set, so no other socket can bind the port. The helper checks that a dial is refused. **31 tests** use it: every site in the package that dials a port it just freed, whether it closes a `net.Listen` listener, closes an `httptest` server, or dials a `freeTCPPort` nothing binds (two tests, now `refusedTCPPort`). The six `TestSocketVitals_*` refused-port tests go through `vitalsFixture.refuseAgentPort`, which closes the stand-in listener and points the gatherer at a `refusedTCPAddr`. `freeTCPPort` itself is not changed: its other callers hand the port to a subprocess that binds it. The 44 `127.0.0.1:1` sites are left alone: that is a fixed privileged port that nothing binds, not the bind-close race.
4. The watchdog test keeps ticking until ten failures are recorded. Every extra tick still falls inside the frozen boot grace, so the never-kill assertion only gets stronger.
5. **Sidecar integration harness (found by the ×100 stress runs).** `buildSidecarDeps` starts the upload-staging sweeper with `context.Background()` when the staging dir's parent exists. `/sandbox-runtime` exists in a dev workspace but not on a CI runner. The leaked goroutine outlives the test; after 10 minutes its real ticker fires and reads `agentdNow` while a later `manualClock` test's cleanup writes it, and `-race` flags it. The harness now sets `LLMSAFESPACES_UPLOADS_STAGING_PATH` to a directory that doesn't exist (the CI-runner condition), so the sweeper never starts.

## Validation

All runs use the `-race` test binary. "Starved" = `taskset -c 0,1` plus 6 busy loops on those CPUs, with `GOMAXPROCS=2`.

| Test | -race ×100 | GOMAXPROCS=2 ×100 | starved ×100 |
|---|---|---|---|
| overlay | 100/100, 0 races | 100/100 | 100/100 |
| pi probe budget | 100/100 | 100/100 | 100/100 |
| refused-after-grace | 100/100 | 100/100 | 100/100 |
| watchdog boot window (after fix) | 100/100 | 100/100 | 100/100 |
| refused-port sweep (31 tests) | see PR #2803 | | |

Refused-after-grace was also run ×1000 while the full package ran in parallel: 1000/1000. The full package's own failures (`TestSupervisePiSubprocess_*`: port 4099 is held by this workspace's agentd; `TestPiRefreshEnv_AppliesDeltaToChildEnv`: depends on the environment it inherits) fail the same way on unmodified main here.

## Sibling

`tsk-acidic-shanty-tasks` (`TestBoardBusPublisher_OverflowFallsBack`, api/internal/app) shares no helper. The common cause is a short wall-clock bound that a slow runner overruns. I sent a note to that worker.
