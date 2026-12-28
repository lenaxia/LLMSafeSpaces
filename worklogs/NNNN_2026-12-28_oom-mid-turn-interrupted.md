# Worklog — #2596: an OOM kill mid-turn leaves the session busy forever, the turn vanishes, /status counts no restart

Lane: `tsk-hazel-diagram-kicks`. Found by coverage S4's J3 (#2584,
`local/s4-failure-journeys-e2e.sh`) on the kind stack: the workspace
container is OOM-killed mid-turn (kubelet `memory.oom.group` kills the whole
container, supervisor and opencode with it; the agentd sidecar survives).

## Reproduction

- Real binary (opencode 2.5.1, the Dockerfile pin), new arm
  `tests/harness/ssereconnect/oom_mid_turn_2596_test.go`: async prompt, the
  stub relay holds the provider call open, SIGKILL, second harness over the
  same state root. Before the fix: `GetSession` and `ListSessions` read
  `busy`, and the transcript was only the user's prompt (no assistant
  record, no error). That is J3's observation exactly.
- Probed by hand on 2.5.1 after the kill and respawn: the row keeps
  `time.busy` with no `time.idle`; `GET /api/session/active` is `{}`;
  `POST /api/session/:id/interrupt` answers `{"interrupted":false}` and
  does not repair the row. A finished 2.x turn always ends with an `idle`
  record in the message store; the killed turn has none.

## Root causes

1. **API session projection** — `pkg/agent/opencode/adapter_v2.go:112`
   (`sessionFromInfoV2`) derives busy from the row's durable stamps
   (`time.busy > time.idle`). A process killed mid-turn never writes
   `time.idle`, and the revived harness never repairs it, so the session
   reads busy forever. The live registry (`/api/session/active`) was not
   consulted on this path.
2. **The turn never ends** — nothing produces a terminal outcome for a
   text-only turn whose process died. The #1342 read-time repair
   (`pkg/agent/opencode/adapter.go` `repairOrphanedRunningTools`) closes
   only running *tool* parts, and agentd's orphan fold
   (`cmd/workspace-agentd/sessionstate/authority.go`
   `captureOrphanedPartsLocked`) is also tool-only. TurnLifecycle.tla's
   `Reconcile` says the cut turn ends `aborted_system`.
3. **The restart is invisible to agentd** —
   `cmd/workspace-agentd/generation_signal.go` (`observe`, the documented
   KNOWN MISS) keyed generations on (child PID, in-process restart epoch).
   The container restart takes the supervisor with it: the epoch is 0
   again and the early spawn reproduces the PID, so no boundary fired (no
   reseed, no orphan sweep, no tracker reset).
4. **Restart counter source** — the supervisor's counters are in-process
   and die with the container; `cmd/workspace-agentd/supervisor_status.go`
   (`crashRestartTracker.observe`) rebased a decrease silently and, for the
   common 0 → 0 case, saw nothing. The controller ignores
   `lastState.terminated.reason=OOMKilled` while the pod stays Running.

## Fix

- TurnLifecycle.tla first: `RestartSignal` constant. `"boot_id"` (every
  lane cfg; the state space is unchanged, 141,689 distinct) observes every
  restart. `"pid_epoch"` lets a restart go unobserved.
  `NEG_RestartUnobserved.cfg` ("busy survives a restart") must fail
  `NoStuckBusy`; its trace is Prompt → unobserved Restart → BUSY forever
  with no outcome. `make tla` green.
- `pkg/agent/opencode`: `settleDeadBusyV2` (a busy row the registry does
  not list reads idle; strict, so a registry failure keeps the row) on get
  and list. In the history, `v2OpenTurn` + `interruptedTurnV2` (open tail,
  registry absent, row still busy) → `session.AttachInterruptedTurn`, which
  ends the turn with `Error{aborted_system, InterruptedTurnReason}`, marking
  a partial assistant record or appending one with a stable id. The
  frontend already renders `aborted_system` ("Interrupted by a platform
  restart").
- agentd: the supervisor serves `supervisor_boot_id` (random per process)
  on the control-socket status. `generationSignal.observeBoot` includes it,
  so the container restart opens a generation (the existing reseed, orphan
  sweep and tracker reset run). `supervisorBootTracker` records one
  `container_restart` in the restart log, so `agentRestarts` increments,
  and rebases the crash tracker.
- controller: `refineContainerRestart` rewrites a `container_restart` to
  `oom` (with kubelet's exit code and restart count) when the workspace
  container's last termination is `OOMKilled`. The AgentRestarted condition
  and the chat banner then say the agent ran out of memory.

## Known limits (follow-ups)

- The interrupted marker is a read-time repair. Once the user sends the
  next turn, the store's tail closes and the marker is no longer served:
  the old prompt then reads as a turn with no reply. A durable record would
  need agentd to persist the outcome (design 0081 §3B).
- The model's `InfraResume` (#1732 auto-resume of a turn cut by a restart)
  is not wired for container restarts. Re-prompting after an OOM could
  re-OOM, so the user decides (the frontend hint says to send "continue").
- V1 (1.x) pods are unaffected: their status is the live `/session/status`.
