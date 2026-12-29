# Worklog: #2596 — an OOM kill mid-turn leaves the session busy forever, the turn vanishes, /status counts no restart

**Date:** 2026-12-28
**Session:** Board task tsk-hazel-diagram-kicks (implementation, PR #2627), salvaged by tsk-tangible-woodland-stencils (review r1)
**Status:** Complete (review r1 findings addressed; awaiting re-review)

---

## Objective

Coverage S4's journey J3 (#2584, `local/s4-failure-journeys-e2e.sh`, kind
stack) OOM-kills the workspace container mid-turn. kubelet's
`memory.oom.group` kills the whole container (supervisor and opencode); the
agentd sidecar survives. Afterwards the session read `busy` forever, the
user's turn disappeared, and the status page showed 0 restarts. Fix it so
the cut turn ends with a typed outcome, busy clears, the user sees what
happened, and the restart is counted. Update the TurnLifecycle model first
if the lifecycle changes, with a must-fail negative for "busy survives a
restart".

## Work Completed

### Reproduction

- Real binary (opencode 2.5.1, the Dockerfile pin), new arm
  `tests/harness/ssereconnect/oom_mid_turn_2596_test.go`: async prompt, the
  stub relay holds the provider call open, SIGKILL, second harness over the
  same state root. Before the fix `GetSession` and `ListSessions` read
  `busy`, and the transcript was only the user's prompt (no assistant
  record, no error). This matches J3.
- Probed by hand on 2.5.1 after the kill and respawn: the row keeps
  `time.busy` with no `time.idle`; `GET /api/session/active` is `{}`;
  `POST /api/session/:id/interrupt` answers `{"interrupted":false}` and
  does not repair the row. A finished 2.x turn always ends with an `idle`
  record in the message store; the killed turn has none.

### Root causes

1. **API session projection.** `pkg/agent/opencode/adapter_v2.go:112`
   (`sessionFromInfoV2`) derives busy from the row's durable stamps
   (`time.busy > time.idle`). A process killed mid-turn never writes
   `time.idle`, and the revived harness never repairs it, so the session
   reads busy forever. The live registry (`/api/session/active`) was not
   consulted on this path.
2. **The turn never ends.** Nothing produces a terminal outcome for a
   text-only turn whose process died. The #1342 read-time repair
   (`pkg/agent/opencode/adapter.go` `repairOrphanedRunningTools`) closes
   only running tool parts, and agentd's orphan fold
   (`cmd/workspace-agentd/sessionstate/authority.go`
   `captureOrphanedPartsLocked`) is also tool-only. TurnLifecycle.tla's
   `Reconcile` says the cut turn ends `aborted_system`.
3. **The restart is invisible to agentd.**
   `cmd/workspace-agentd/generation_signal.go` (`observe`, the documented
   KNOWN MISS) keyed generations on (child PID, in-process restart epoch).
   The container restart takes the supervisor with it: the epoch is 0
   again and the early spawn reproduces the PID, so no boundary fired (no
   reseed, no orphan sweep, no tracker reset).
4. **Restart counter source.** The supervisor's counters are in-process
   and die with the container. `cmd/workspace-agentd/supervisor_status.go`
   (`crashRestartTracker.observe`) rebased a decrease silently and, for the
   common 0 → 0 case, saw nothing. The controller ignored
   `lastState.terminated.reason=OOMKilled` while the pod stayed Running.

### Fix

- **TurnLifecycle.tla first.** New `RestartSignal` constant. `"boot_id"`
  (every lane cfg; the state space is unchanged, 141,689 distinct) observes
  every restart. `"pid_epoch"` lets a restart go unobserved.
  `NEG_RestartUnobserved.cfg` ("busy survives a restart") must fail
  `NoStuckBusy`; its trace is Prompt → unobserved Restart → BUSY forever
  with no outcome. Machine-pinned in `negatives.tsv`.
- **`pkg/agent/opencode`.** `settleDeadBusyV2`: a busy row the registry
  does not list reads idle (strict: a registry failure keeps the row), on
  get and list. In the history, `v2OpenTurn` + `interruptedTurnV2` (open
  tail, and the row's busy stamp proven dead, see review r1 below) →
  `session.AttachInterruptedTurn`, which ends the turn with
  `Error{aborted_system, InterruptedTurnReason}`, marking a partial
  assistant record or appending one with a stable id. The frontend already
  renders `aborted_system` ("Interrupted by a platform restart").
- **agentd.** The supervisor serves `supervisor_boot_id` (random per
  process) on the control-socket status. `generationSignal.observeBoot`
  includes it, so the container restart opens a generation (the existing
  reseed, orphan sweep and tracker reset run). `supervisorBootTracker`
  records one `container_restart` in the restart log, so `agentRestarts`
  increments, and rebases the crash tracker.
- **controller.** `refineContainerRestart` rewrites a `container_restart`
  to `oom` (with kubelet's exit code and restart count) when the workspace
  container's last termination is `OOMKilled`. The AgentRestarted
  condition and the chat banner then say the agent ran out of memory.

### Review r1 (PR #2627, head 60b8ae522): both findings fixed

1. **robustness (`adapter_v2.go:218`, the completion-ordering assumption).**
   Probed on the pinned 2.5.1 binary, two ways:
   - *Source.* The 2.5.1 bundle's run coordinator (the `SessionExecution`
     layer behind `GET /api/session/active`, whose handler serves the
     coordinator's map keys as `{"type":"running"}`) inserts the session
     into its map BEFORE `started` publishes `session.execution.started`,
     whose projector writes `time_busy`. It removes the session only in an
     exit finalizer chained AFTER the one that runs `settled`, which
     publishes succeeded/failed/interrupted; that projector writes the idle
     record and `time_idle`. So the end stamp lands before the removal, and
     the registry entry lands before the busy stamp.
   - *Execution.* New real-binary arm
     `tests/harness/ssereconnect/normal_completion_2596_test.go`
     (`TestNormalCompletion_NeverMarkedAbortedSystem_2596`): 12 normal turns
     (instant and paced streams). A probe hammers the r1-era read pair
     (registry, then row) with a follow-up registry read to classify hits,
     the new bracketed sequence, and the production `GetHistory`. Three
     runs on 2.5.1:

     | run | pair samples | absent + busy | start race | end window | bracketed verdicts | GetHistory reads | aborted_system served |
     |---|---|---|---|---|---|---|---|
     | 1 (r1 code) | 1038 | 6 | 6 | 0 | 0 / 1038 | 815 | 0 |
     | 2 (r1 code) | 1075 | 3 | 3 | 0 | 0 / 1075 | 855 | 0 |
     | 3 (fixed code) | 1040 | 4 | 4 | 0 | 0 / 1039 | 763 | 0 |

   The turn-end window the reviewer named does not exist on 2.5.1: 0 end
   windows in about 3,150 samples, which matches the source. The probe did
   find a window in the r1 read order at the turn START. A turn that starts
   between the registry read and the row read looks dead: registry absent,
   then row busy, with a busy stamp about 165 ms newer than the previous
   idle stamp, and the session listed on the very next read. The r1
   `interruptedTurnV2` performs exactly that pair. Production `GetHistory`
   did not serve it in about 2,400 reads (its transcript read comes first),
   but nothing in the code ruled it out.

   Fix: `interruptedTurnV2` now brackets the registry read with two row
   reads (row → registry → row). It answers "interrupted" only when both
   row reads carry the same busy stamp, the row reads busy, and the
   registry omits the session between them. Given the two orderings above,
   a turn that ended between the reads shows `time.idle` in the second row
   read, and a turn that started between them re-stamps `time.busy`. Only a
   dead turn passes. Unit-pinned in
   `pkg/agent/opencode/interrupted_turn_2596_test.go`:
   `TestGetHistoryV2_TurnStartBetweenReadsNotMarked_2596` (the probed start
   race), `..._RestampedBusyNotMarked_2596`,
   `..._TurnEndBetweenReadsNotMarked_2596` and
   `..._SameStampBothSidesMarked_2596`. All four are red on the r1
   `interruptedTurnV2` and green on the fix. The two wire-order pins
   (`TestAdapterV2Arms_GetHistoryPage`, `TestAdapterV2Arms_GetHistory_Paged`)
   now expect the row read first (an idle row stops there, with no registry
   read).
2. **style (worklog format).** This entry was restructured into the
   mandated template.

## Key Decisions

- **The live registry is the busy truth on 2.x.** The row stamps are
  durable and outlive the process; `/api/session/active` is per-process
  ("sessions whose agent is running right now in this server process").
- **Read-time repair, not a store write.** The platform does not write
  into opencode's store; the cut turn is marked at read time with a stable
  id, so every read serves the same record.
- **Bracketed read instead of a stamp-age grace (review r1).** The
  reviewer suggested skipping the marking while the busy stamp is
  seconds-young. The bracket needs no clock or threshold: it is decided by
  the harness's own write ordering, which was verified in source and by
  execution. A grace would also leave a turn that starts and dies inside
  the grace unmarked until the grace expires.
- **Boot id over PID/epoch.** A per-process random id is the only signal
  that survives the PID reuse of a container restart.

### Assumptions (Rule 7)

- *2.x ordering at turn start and turn end* (registry insert before
  `time_busy`; `time_idle` before registry removal). Validated by the 2.5.1
  bundle source and by `TestNormalCompletion_NeverMarkedAbortedSystem_2596`
  (0 end windows; the start-ordering witness is the `listed + idle`
  samples, 3 to 6 per run). The arm runs in the harness-behavior nightly
  against the Dockerfile pin, so a harness bump that reverses either
  ordering turns it red.
- *A killed harness never repairs the row on respawn.* Validated live on
  2.5.1 (see Reproduction) and by the OOM arm.

## Blockers

None.

## Tests Run

- `go test ./pkg/agent/opencode/ ./pkg/session/ -count=1`: ok.
- Born-red: with the r1 `adapter_v2.go` restored, the four new
  `interrupted_turn_2596` pins fail; with the fix restored, they pass.
- `OPENCODE_BINARY=<2.5.1> go test ./tests/harness/ssereconnect/ -run 2596 -count=1 -v`:
  `TestNormalCompletion_NeverMarkedAbortedSystem_2596` PASS (16.9 s),
  `TestOOMKillMidTurn_TurnEndsAbortedSystem_2596` PASS (14.0 s).
- `make tla`: green (the lane cfgs plus `NEG_RestartUnobserved` failing
  `NoStuckBusy` as pinned).
- Re-run on 2.5.1 (salvage, after the r1 fix): ordering arm PASS, 991 pair
  samples, 4 turn-start straddles, 0 end windows, 0 bracketed verdicts,
  696 GetHistory reads, 0 aborted_system served; OOM arm PASS.
- `go test ./spec/tla/`: ok after the README negatives row was reshaped to
  the `` `NEG_x` | `Property` `` form `TestNegativesTSV_RealTablePinsDocumentedProperties`
  requires (CI caught the `(TurnLifecycle)` parenthetical breaking it).
- From the original lane: the controller health tests over a real Pod
  object, the agentd control-socket integration test for the boot-id
  poller, and the OOM arm born red before the fix.

## Next Steps

- The interrupted marker is a read-time repair. Once the user sends the
  next turn, the store's tail closes and the marker is no longer served:
  the old prompt then reads as a turn with no reply. A durable record would
  need agentd to persist the outcome (design 0081 §3B).
- The model's `InfraResume` (#1732 auto-resume of a turn cut by a restart)
  is not wired for container restarts. Re-prompting after an OOM could
  re-OOM, so the user decides (the frontend hint says to send "continue").
- V1 (1.x) pods are unaffected: their status is the live `/session/status`.

## Files Modified

- `pkg/agent/opencode/adapter_v2.go`, `pkg/agent/opencode/adapter.go`: dead-busy settle and the interrupted-turn marking (bracketed read).
- `pkg/agent/opencode/interrupted_turn_2596_test.go`, `adapter_v2_arms_test.go`, `adapter_v2_remaining_test.go`: unit pins.
- `pkg/session/turnfailure.go`, `turnfailure_test.go`: `AttachInterruptedTurn`.
- `cmd/workspace-agentd/control_socket.go`, `control_client.go`, `generation_signal.go`, `restart_reason.go`, `supervisor_status.go`, `container_restart_2596_test.go`: boot id, generation boundary, restart count.
- `controller/internal/workspace/health.go`, `health_container_restart_2596_test.go`: OOMKilled attribution.
- `frontend/src/api/types.ts`, `frontend/src/components/chat/AgentRestartBanner.tsx`: the `oom` reason.
- `spec/tla/TurnLifecycle.tla`, `MC_/Design_/PR3_TurnLifecycle.cfg`, `NEG_RestartUnobserved.cfg`, `negatives.tsv`, `README.md`: the model and its negative.
- `tests/harness/ssereconnect/oom_mid_turn_2596_test.go`, `normal_completion_2596_test.go`: real-binary arms.
- `CHANGELOG.md`.
