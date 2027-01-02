# Worklog: agentd sidecar mode reads the workspace's memory (not its own cgroup)

**Date:** 2026-12-29
**Session:** tsk-spherical-milestone-folds — the 0.44.80 sidecar re-flip canary
(cluster side, e845e1d1, 2026-12-28): in sidecar mode agentd logged
`cgroup v2 memory.current unreadable` at boot; the memory-pressure monitor,
`workspace_memory_bytes`, OOM-limit detection and the board's memory
spawn-guard (`mem_avail`/`mem_floor` → `spawn_defer`, #2265 M3) were blind.
**Status:** Complete (PR open; orchestrator merges)

## Objective

Make agentd in sidecar mode see the **workspace container's** memory, so the
US-44.5 pressure monitor, `workspace_memory_bytes`, OOM-limit detection and
the board's memory spawn-guard work in the sidecar topology — and make a blind
memory source an explicit, fail-loud state that defers admission instead of
reading as "no pressure".

## Work Completed

### Root cause (file:line on main @ d276c504b)

1. **No board reporter in sidecar mode.** `cmd/workspace-agentd/main.go:122-123`
   dispatches `--sidecar` to `runSidecarCommand` and `os.Exit`s; the #1747
   resource-pressure reporter is started only later at `main.go:190-194`
   (`boardPressureLoop`). The sidecar never started one, so the board got
   **no** samples — and an absent sample reads as OPEN ("silence heals").
2. **The reporter's memory seams read the caller's own cgroup namespace.**
   `board_pressure.go` `boardMemorySource = getMemoryUsage`
   (`sysmetrics.go:17-50`: `/sys/fs/cgroup/memory.current` + `memory.max`)
   and `cgroupReclaimableFileBytes` (`/sys/fs/cgroup/memory.stat`). In the
   sidecar container (uid 2000, own cgroupns) that is the *sidecar's*
   cgroup, which carries no limit (`controller/internal/workspace/agentd_sidecar.go`),
   so `memory.max` = `max` → fallback to the **node's** `/proc/meminfo`: a
   node-sized limit, the guard never defers.
3. **The pressure monitor's misleading warning.** The US-44.5 monitor already
   reads via the control socket in sidecar mode (`sidecar_mode.go`
   `socketOps.pressureMonitor`), but its immediate boot check runs before the
   supervisor listens (the native sidecar starts first); `memory_pressure.go`
   `check()` then logged "cgroup v2 memory.current unreadable" through a
   `warnOnce` — consuming the only warning, so a later persistent socket
   failure was silent.

### Changes


- `cmd/workspace-agentd/memory_source.go` (new): `memoryReading` per topology
  (`local_cgroup` / `control_socket`), explicit `errMemorySourceUnavailable`,
  `agentd_memory_source_available{workspace_id,source}` gauge.
- `board_pressure.go`: the sample is computed from ONE reading; a blind reading
  emits `mem_source_unavailable=true` + `spawn_defer=true` + reason (never "no
  pressure"); transition log lines (first sample, blind↔seeing).
- `sidecar_mode.go`: `startSidecarBoardPressureReporter` over the control socket.
- `memory_pressure.go`: socket source logs transitions (Warn/Info), names the
  socket; statusz `memory_source_unavailable`.
- `socket_metrics.go` / `control_socket.go`: reclaim credit on the wire.
- `pkg/board`: `PressureSample.MemSourceUnavailable` defers admission
  (`MemoryDeferred()`), `BoardPressure.memory_source_unavailable`, counter
  `board_pressure_memory_source_unavailable_samples_total`.
- TLA+: `SprintBoard.tla` `memBlind` + `AdmissionGated` +
  `NoMintWhileMemoryBlind`; must-fail `NEG_BlindSourceAdmits.cfg`
  (`BlindSourceDefers = FALSE`).
- Kind lane K16 (`scripts/us2-kind-integration.sh`): the sidecar's reporter
  line names `source=control_socket` with `mem_limit_bytes` == the workspace
  container's `memory.max`, non-zero `mem_avail_bytes`, reclaim field on the
  socket, zero "memory.current unreadable" lines.
- Review round 1 (#2689 @ f200659c7): the socket-source monitor's `readMax`
  failure / zero-limit path no longer routes through the local-source
  `warnOnce` ("cgroup v2 memory.max unreadable / is zero-unlimited") — the
  transition logger owns socket-source misses, and an unlimited workspace is a
  seeing state, not a cgroup-v2 fault.

## Key Decisions

Options evaluated for how the sidecar reads the workspace's memory:


| Option | Verdict |
|---|---|
| Pod-level cgroup (parent of both containers) | Not visible: the sidecar's cgroupns is rooted at its own container cgroup. Needs a hostPath `/sys/fs/cgroup` (node-wide read surface, extra privilege). Also its `memory.max` is `max` (kubelet sets a pod limit only when every container has one). |
| Workspace container cgroup via the pod hierarchy | Same wall: a sibling cgroup is outside the namespace. |
| shareProcessNamespace + `/proc/<pid>/cgroup` | Path is relative to a cgroupns the sidecar cannot open without the host mount; widens pod isolation. |
| Downward-API `limits.memory` | Limit only, never usage. |
| **Control socket `metrics` (chosen)** | The supervisor runs **in** the workspace container (uid 1000): its own `/sys/fs/cgroup` IS the workspace cgroup. Read-only, already in place, no new privilege/capability, no shared credential plane. Extended additively (A.5) with `memory_reclaimable_file_bytes` so `available = limit − (current − reclaimable_file)` has the single-container semantics. |

- A blind reading **defers** (`spawn_defer=true` alongside
  `mem_source_unavailable=true`), so an engine predating the new field still
  fails safe; it neither sets nor clears the hysteresis latch.

## Blockers

None.

## Tests Run

- `memory_source_test.go`: fake cgroupfs for both topologies (single-container
  own cgroup; sidecar: sidecar's own cgroup unlimited vs workspace cgroup via a
  real control-socket server), unlimited → meminfo fallback, fail-loud arms,
  blind→recovered latch, end-to-end push → engine defers, monitor transitions.
- `pkg/board/pressure_state_unit_test.go`: blind sample defers, metric counts.
- `scripts/us2_kind_script_test.go`: K16 assertions pinned.
- Review round 1 additions: `TestPressureMonitor_SocketSource_TransitionsNotOnce`
  readMax-error + zero-limit arm (no "cgroup v2 memory.max" line);
  `TestMemorySource_BlindThenRecovered_LatchUntouched` latch-held arm
  (pre-latched → blind → recovery between floor and reopen keeps
  `spawn_defer` true). Both verified red against their mutants (guard
  removed; blind sample clears the latch).
- `GOCACHE=/workspace/.cache/go-build GOTMPDIR=/tmp go test ./cmd/workspace-agentd -count=1 -run 'TestMemorySource|TestSidecarReporter|TestPressureMonitor'` — ok.

## Next Steps

- Orchestrator merges once approved with CI green.
- Watch the next sidecar canary for K16's `source=control_socket` reporter
  line and zero cgroup-v2 misattribution lines.

## Files Modified

- `cmd/workspace-agentd/memory_source.go` (new), `memory_source_test.go` (new)
- `cmd/workspace-agentd/board_pressure.go`, `memory_pressure.go`,
  `sidecar_mode.go`, `socket_metrics.go`, `control_socket.go`, `server.go`,
  `sysmetrics.go`
- `pkg/agentd/types.go`; `pkg/board/pause.go`, `pressure_state.go`,
  `pressure_state_unit_test.go`, `rows.go`
- `frontend/src/api/board.ts`; `sdks/openapi.yaml`
- `scripts/us2-kind-integration.sh`, `scripts/us2_kind_script_test.go`,
  `.github/workflows/us2-kind-integration.yml`
- `spec/tla/SprintBoard.tla`, `MC_SprintBoard.cfg`, `NEG_BlindSourceAdmits.cfg`
  (new), `NEG_EventWaitNoHold.cfg`, `NEG_EventWaitUnbounded.cfg`, `README.md`,
  `models.tsv`, `negatives.tsv`
- `worklogs/1601_2026-12-29_sidecar-cgroup-memory-source.md` (this file)
