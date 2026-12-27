# Board backpressure: one state, every surface, and the lease clock freezes (2026-12-27)

Story: tsk-vivid-inn-pearls (epic: Board wedge detector: don't kill active workers). Sibling: PR #2554 (#2553, the session-activity wedge veto).

## Incident

Owner ask: "we need a way to indicate back pressure". On 2026-12-27 three actively working stories were wedge-failed during sustained 100% CPU / 98% memory pressure, while 12 ready stories sat unclaimed. The guard already computed the answer (`decorateTask`'s `waiting_on=memory_guard` + `backpressure` note), but only a caller reading one task could see it. Orchestrator finding at 07:45: the guard said "available 4.5 GiB below the spawn-admission floor 2.4 GiB" for 17+ minutes. That was the hysteresis band (release at floor + 25% × limit = 6.4 GiB), and the reported "available" counted page cache as used.

## What changed

1. **One state** (`pkg/board/pressure_state.go`). The raw input is the spawn-admission guard itself (`rawAdmissionDeferred` → `sampleAdmissionVerdict`, factored out of `admissionDeferred` and shared with it; the CRD stale-sample backstop is included). On top of it there is a time debounce only: a 60s start dwell, and a 2m clear dwell plus a 5m minimum episode (`EngineConfig.PressureStartDwell/ClearDwell/MinActive`). No thresholds are duplicated, because the value hysteresis stays in agentd. The state is folded in on every sample push and on every reconciler sweep, so a silent reporter clears. While active, `admissionDeferred` keeps deferring through the clear dwell, so the banner's "claims are gated" is true for the whole episode.
2. **Surfaces.** `Project.pressure` appears on every project read and on `board_list` (also top-level `pressure`). `Health.backpressure` (`{active, workspaces[]}`) appears on both health perimeters. The per-task `waiting_on`/`backpressure` fields stay; a CPU-latch-only deferral now reads `waiting_on=backpressure` instead of an unexplained idle row.
3. **Events.** `backpressure_started` / `backpressure_cleared` are written as one board-event row per non-archived project that targets the workspace (item_kind project, with deterministic ids per episode) and published after commit. The subscription matcher delivers them to the project's own watchers. They are local and filterable (an advisory, not an exception), and they are in the project admission vocabulary, the MCP `subscribe_board` description, the openapi spec, and the orchestrator role prompt. Metrics: `board_backpressure_active_workspaces` (gauge), `board_backpressure_transitions_total{transition}`, and `board_backpressure_progress_credits_total`.
4. **Liveness** (`pkg/board/pressure_hold.go`). This is its own small arm, run in `rc1Reclaims` after the suspension and channel-down freezes and before the ladder:
   - **the hold**: a lease-due victim in a workspace under active backpressure is renewed in place (`freezeLeaseSQL`, `source=backpressure`, one `pressure_hold` audit row per lapse) and never reaches nudge or wedge. Reviewer (persona) claims get the same hold. Each episode is bounded by `PressureHoldMax` (6h).
   - **the progress-clock freeze**: for every other victim, the heartbeat-lapse arm's age leaves out the pressured overlap since `last_progress_at`, taken from the tracker's episode history. The column is never written (the #2043 two-clock rule). Once the pressure clears, the clock ages normally again from where it stopped.
5. **The shared hub.** `app.go` built two Services: the API one, where agentd's samples land, and the reconciler's. The reconciler's Service never saw a sample. Both now share one `PressureHub` (`board.WithPressureHub`) and the CRD backstop.
6. **The memory guard.**
   - (a) `SpawnAdmissionReason` now covers both bands. Below the floor it says "available X below the floor F"; in the recovering band it says "recovering — available X, admission reopens above Y". The reporter sends `mem_reopen_bytes`, computed in one place (`spawnAdmissionReopen`).
   - (b) agentd's `boardMemoryAvailable` was `limit − memory.current`. It is now `limit − (memory.current − (inactive_file + active_file))`, which equals limit − (anon + shmem + kernel/other). Shmem stays used because it sits on the anon LRUs and the pods are swapless; using the two file LRUs instead of `file` excludes it by construction. Kernel memory, including `slab_reclaimable`, stays used, which is the conservative direction. On the incident fixture this gives 12.1 GiB instead of 4.2 GiB, so the latched guard releases. The #1747 memory latch uses the same working-set measure. The 2.4 GiB floor is unchanged.

## Coordination with PR #2554

#2554 merged while this was in flight. This branch was rebased onto it: the mechanism stays its own small arm, and the code needed no changes. The hold runs before the ladder, so held victims never reach `vetoWedgeOnSessionActivity`. The credit corrects `progressLapsed` before the arms and the veto read it.

## TLA+

The model is composed on top of #2554's IC-WL:
- `Cleared(s) == Lapsed(s) /\ ~working[s] /\ ~pressured`;
- `Wedge(s)` is gated on `~pressured`;
- `StuckIsWedgeable` assumes `~pressured`;
- `pressured`, `PressureStart`/`PressureClear`, and the mint gates are added.

New checks: `NoMintUnderPressure`, `NoLapseUnderPressure`, `NoWedgeUnderPressure`, `PressureAgingResumes`. Born-red results:
- M8 violates `NoLapseUnderPressure`;
- M9 violates `PressureAgingResumes`;
- M10 violates `NoMintUnderPressure`;
- M11 (drop `~pressured` from `Wedge`) violates `NoWedgeUnderPressure`.

98,769 distinct states. `make tla`: LANE PASS.

## Tests

- Hermetic tests (`pressure_state_unit_test.go`) cover:
  - the reason text in both bands;
  - the shared verdict;
  - the debounce: start dwell, no flapping, minimum episode;
  - the credit across closed and open episodes;
  - the rendered state and the metrics;
  - the admission fold;
  - silence-heals;
  - the hold bound;
  - the ladder freeze: the incident timeline is not lapsed, and aging resumes after the clear.
- PG tests (`pressure_integration_test.go`, added to the CI BoardSuite lane):
  - BP-A: events per project, published, with one state on project, list and both health perimeters;
  - BP-B: a lease lapsed under backpressure with progress 2h stale and the worker busy is held rather than nudged or wedged. After the clear, the 2043 lapse nudge lands. Born-red: with the hold removed, the test fails;
  - BP-C: the shared hub;
  - BP-D: `waiting_on` and the truthful note.
  - BP-D2 (review r0): the clear-dwell arm. With the guard reopened but the debounced state still active, a ready row reads `waiting_on=backpressure` with the "backpressure clearing" note. Born-red: with the arm disabled, the test fails.
  - BP-E (review r0): a lapsed reviewer (persona) claim under pressure is held. The lease is renewed in place, the claim kept, there's no reclaim and no failure accounting, one `pressure_hold` audit row is written (the persona hold now writes the same audit row as the implementer hold), and the S4 projection has `source=backpressure`. After the clear, the ordinary `persona_lapse` reclaim runs. Born-red: with the held branch disabled, the test fails.
- Matcher delivery tests (`board_backpressure_wake_test.go`).
- agentd incident-fixture tests (`board_pressure_reclaim_test.go`).
- Frontend tests (`Backpressure.test.tsx`): the badge, the banner and the indicator.
