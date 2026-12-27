# Worklog: Board backpressure — one state, every surface, and the lease clock freezes

**Date:** 2026-12-27
**Session:** Story tsk-vivid-inn-pearls (epic: Board wedge detector: don't kill active workers), PR #2573 — make the spawn-admission guard's backpressure visible on every board surface, and hold in-flight leases while it is active. Sibling: PR #2554 (#2553, the session-activity wedge veto). Includes review rounds r0 and r1.
**Status:** Complete

---

## Objective

The owner asked for "a way to indicate back pressure". On 2026-12-27 three stories that were actively working were wedge-failed during sustained 100% CPU / 98% memory pressure, while 12 ready stories sat unclaimed. The guard already computed the answer (`decorateTask`'s `waiting_on=memory_guard` + `backpressure` note), but only a caller reading one task could see it. Orchestrator finding at 07:45: the guard said "available 4.5 GiB below the spawn-admission floor 2.4 GiB" for 17+ minutes. That was the hysteresis band (release at floor + 25% × limit = 6.4 GiB), and the reported "available" counted page cache as used.

Goal: one debounced backpressure state derived from the guard, shown on every surface (project, list, health, events, task rows), with leases held and the progress clock frozen while it is active, and a truthful memory-guard reason text.

---

## Work Completed

### One state (`pkg/board/pressure_state.go`)

- The raw input is the spawn-admission guard itself (`rawAdmissionDeferred` → `sampleAdmissionVerdict`, factored out of `admissionDeferred` and shared with it; the CRD stale-sample backstop is included).
- On top of it there is a time debounce only: a 60s start dwell, and a 2m clear dwell plus a 5m minimum episode (`EngineConfig.PressureStartDwell/ClearDwell/MinActive`).
- The state is folded in on every sample push and on every reconciler sweep, so a silent reporter clears. While active, `admissionDeferred` keeps deferring through the clear dwell, so the banner's "claims are gated" is true for the whole episode.

### Surfaces

- `Project.pressure` appears on every project read and on `board_list` (also top-level `pressure`).
- `Health.backpressure` (`{active, workspaces[]}`) appears on both health perimeters.
- The per-task `waiting_on`/`backpressure` fields stay; a CPU-latch-only deferral now reads `waiting_on=backpressure` instead of an unexplained idle row.

### Events and metrics

- `backpressure_started` / `backpressure_cleared` are written as one board-event row per non-archived project that targets the workspace (item_kind project, deterministic ids per episode) and published after commit. The subscription matcher delivers them to the project's own watchers.
- They are local and filterable (an advisory, not an exception), and they are in the project admission vocabulary, the MCP `subscribe_board` description, the openapi spec, and the orchestrator role prompt.
- Metrics: `board_backpressure_active_workspaces` (gauge), `board_backpressure_transitions_total{transition}`, `board_backpressure_progress_credits_total`.

### Liveness (`pkg/board/pressure_hold.go`)

Its own small arm, run in `rc1Reclaims` after the suspension and channel-down freezes and before the ladder:

- **The hold**: a lease-due victim in a workspace under active backpressure is renewed in place (`freezeLeaseSQL`, `source=backpressure`, one `pressure_hold` audit row per lapse) and never reaches nudge or wedge. Reviewer (persona) claims get the same hold. Each episode is bounded by `PressureHoldMax` (6h).
- **The progress-clock freeze**: for every other victim, the heartbeat-lapse arm's age leaves out the pressured overlap since `last_progress_at`, taken from the tracker's episode history. The column is never written (the #2043 two-clock rule). Once the pressure clears, the clock ages normally again from where it stopped.

### The shared hub (`api/internal/app/app.go`)

`app.go` built two Services: the API one, where agentd's samples land, and the reconciler's. The reconciler's Service never saw a sample. Both now share one `PressureHub` (`board.WithPressureHub`) and the CRD backstop.

### The memory guard (`cmd/workspace-agentd/board_pressure.go`)

- `SpawnAdmissionReason` now covers both bands. Below the floor it says "available X below the floor F"; in the recovering band it says "recovering — available X, admission reopens above Y". The reporter sends `mem_reopen_bytes`, computed in one place (`spawnAdmissionReopen`).
- agentd's `boardMemoryAvailable` was `limit − memory.current`. It is now `limit − (memory.current − (inactive_file + active_file))`, i.e. limit − (anon + shmem + kernel/other). On the incident fixture this gives 12.1 GiB instead of 4.2 GiB, so the latched guard releases. The #1747 memory latch uses the same working-set measure. The 2.4 GiB floor is unchanged.

### TLA+ (`spec/tla/SprintBoard.tla`)

Composed on top of #2554's IC-WL:

- `Cleared(s) == Lapsed(s) /\ ~working[s] /\ ~pressured`;
- `Wedge(s)` is gated on `~pressured`;
- `StuckIsWedgeable` assumes `~pressured`;
- `pressured`, `PressureStart`/`PressureClear`, and the mint gates are added.

New checks: `NoMintUnderPressure`, `NoLapseUnderPressure`, `NoWedgeUnderPressure`, `PressureAgingResumes`. Born-red: M8 violates `NoLapseUnderPressure`; M9 violates `PressureAgingResumes`; M10 violates `NoMintUnderPressure`; M11 (drop `~pressured` from `Wedge`) violates `NoWedgeUnderPressure`. 98,769 distinct states.

### Review r0

- The persona hold now writes the same `pressure_hold` audit row as the implementer hold.
- Pins BP-D2 (the clear-dwell `waiting_on`) and BP-E (the persona hold) added; CHANGELOG lists all three metrics; `Backpressure.tsx` hook binding fixed (rules-of-hooks gate).

### Review r1 (after the rebase onto main)

- **bp-clearing-note-truth** (`pkg/board/pause.go`): the debounced-state arm of the task read said "backpressure clearing" whenever the state was active and no per-task note was set. That included a TTL'd sample with the raw verdict still TRUE from the CRD stale-sample backstop, where the guard is actively deferring. The arm is now `decorateTaskPressure` (factored out of `decorateTask`, DB-free) and picks the wording from the snapshot's raw verdict: "backpressure clearing (active since …)" only when raw is false; otherwise "backpressure active (guard deferring, sample stale; active since …): <reasons>".
- `pkg/board/service.go`: the `pressureHubRef` field comment no longer names the removed `pressureMu`.
- This worklog was restructured to the README-LLM.md template.

---

## Key Decisions

- **Time debounce only, no duplicated thresholds.** Value hysteresis stays in agentd; the board only debounces the guard's own verdict in time. One source of truth means the board state can't disagree with what admission actually does.
- **Admission folds the debounced state.** While the episode is active (including the clear dwell), admission keeps deferring, so every surface that says "gated" is true.
- **Hold as its own arm before the ladder.** This is coordinated with #2554, which merged while this was in flight. The branch was rebased onto it and the code needed no changes: held victims never reach `vetoWedgeOnSessionActivity`, and the credit corrects `progressLapsed` before the arms and the veto read it.
- **Never write `last_progress_at`.** The freeze is computed from the episode history at read time (the #2043 two-clock rule).
- **Shmem counts as used.** It sits on the anon LRUs and the pods are swapless; using the two file LRUs instead of `file` excludes it by construction. Kernel memory, including `slab_reclaimable`, stays used (the conservative direction).
- **Note wording follows the live verdict (r1).** "Clearing" is only claimed when the guard reads open. With a stale sample and the CRD backstop still deferring, the note says the guard is deferring and carries the backstop's reason.

---

## Blockers

None.

---

## Tests Run

- Hermetic (`pkg/board/pressure_state_unit_test.go`, `go test -short ./pkg/board/`): the reason text in both bands; the shared verdict; the debounce (start dwell, no flapping, minimum episode); the credit across closed and open episodes; the rendered state and metrics; the admission fold; silence-heals; the hold bound; the ladder freeze (the incident timeline is not lapsed, aging resumes after the clear).
- r1: `TestDecorateTaskPressure_StaleSampleRawTrueIsNotClearing` — a TTL'd sample with raw=true must not say "clearing"; after raw goes false inside the clear dwell it does. Born-red: with the wording forced to "clearing" (the pre-fix behavior) the pin fails on all three note assertions.
- PG (`pkg/board/pressure_integration_test.go`, in the CI BoardSuite lane; no local Postgres in this workspace, so CI provides the evidence):
  - BP-A: events per project, published; one state on project, list and both health perimeters.
  - BP-B: a lease lapsed under backpressure with progress 2h stale and the worker busy is held, not nudged or wedged; after the clear the 2043 lapse nudge lands. Born-red with the hold removed.
  - BP-C: the shared hub.
  - BP-D: `waiting_on` and the truthful note.
  - BP-D2 (r0): the clear-dwell arm. With the guard reopened but the debounced state active, a ready row reads `waiting_on=backpressure` with the "backpressure clearing" note. Born-red with the arm disabled.
  - BP-E (r0): a lapsed reviewer (persona) claim under pressure is held (lease renewed in place, claim kept, no reclaim, no failure accounting, one `pressure_hold` audit row, S4 projection `source=backpressure`); after the clear the ordinary `persona_lapse` reclaim runs. Born-red with the held branch disabled.
- Matcher delivery (`api/internal/app/board_backpressure_wake_test.go`).
- agentd incident fixture (`cmd/workspace-agentd/board_pressure_reclaim_test.go`).
- Frontend (`frontend/src/components/board/Backpressure.test.tsx`): the badge, the banner and the indicator.
- `make tla`: LANE PASS.
- `golangci-lint run ./pkg/board/...`.

---

## Next Steps

- After merge: watch `board_backpressure_active_workspaces` and `board_backpressure_transitions_total` on the next pressure episode, and confirm that no in-flight story is wedge-failed while `Health.backpressure.active` is true.
- If an episode reaches `PressureHoldMax` (6h), look at the `pressure_hold` audit rows for that workspace before tuning the bound.

---

## Files Modified

- `.github/workflows/ci.yml`
- `CHANGELOG.md`
- `api/internal/app/app.go`
- `api/internal/app/board_backpressure_wake_test.go`
- `api/internal/app/board_subscription_matcher.go`
- `api/internal/handlers/board_automation_manager.go`
- `cmd/workspace-agentd/board_pressure.go`
- `cmd/workspace-agentd/board_pressure_reclaim_test.go`
- `cmd/workspace-agentd/board_pressure_test.go`
- `cmd/workspace-agentd/mcp_server.go`
- `frontend/src/api/board.ts`
- `frontend/src/components/board/Backpressure.test.tsx`
- `frontend/src/components/board/Backpressure.tsx`
- `frontend/src/components/board/StoryCard.tsx`
- `frontend/src/components/layout/Sidebar.tsx`
- `frontend/src/pages/BoardPage.tsx`
- `pkg/board/admission.go`
- `pkg/board/admission_probe_test.go`
- `pkg/board/board.go`
- `pkg/board/orchestrator_role_prompt.md`
- `pkg/board/pause.go`
- `pkg/board/pressure_hold.go`
- `pkg/board/pressure_integration_test.go`
- `pkg/board/pressure_state.go`
- `pkg/board/pressure_state_unit_test.go`
- `pkg/board/reads.go`
- `pkg/board/reconciler.go`
- `pkg/board/rows.go`
- `pkg/board/service.go`
- `pkg/board/subscriptions.go`
- `sdks/openapi.yaml`
- `spec/tla/MC_SprintBoard.cfg`
- `spec/tla/README.md`
- `spec/tla/SprintBoard.tla`
- `spec/tla/models.tsv`
- `worklogs/NNNN_2026-12-27_board-backpressure-surface-and-hold.md`
