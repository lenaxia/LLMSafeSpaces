# Worklog: session-index reconcile probe progress and rotation (session anti-entropy S3, finding F1)

Story `tsk-dual-snorkel-covers` (epic: Session anti-entropy fixes, root-cause
report `01-root-cause.md` §5 S3). PR #2707. Base `origin/main` `b94615c4b`.

## The problem

The #1340 reconcile pass (`runSessionIndexReconciliation`) probed its reap
candidates by ID one at a time. It used the fixed `ListSessionIndex` order
under a 15 s pass deadline, and it re-probed permanently indeterminate rows
on every pass. Under a slow pod the deadline went on the same head rows every
pass, so the tail was never probed. This is H2 in its real form, and the TLC
modeling finding F1 (report §4.3).

## What changed

- `api/internal/handlers/proxy_session_index_probe.go` is the scheduler:
  - **Budget:** at most 64 probes per pass, 8 in flight, inside a 10 s phase.
  - **Order:** the oldest-served candidate goes first: its last probe time,
    or its entry into the candidate set if it was never probed. On a tie a
    never-probed row goes first, then ids in order.
  - **Verdicts:** the pass goroutine applies them one at a time, in rotation
    order.
- **Persisted progress:** `wsstate.ReconcileProbeProgress` holds
  `QueuedAt`, `LastProbedAt`, `Passes` and `Deferrals`, in memory and in
  Redis (TTL 6 h, longer than the 15 min miss TTL so a cadence gap does not
  reset a streak). `InvalidateAll` clears it.
- **Decided rows:** `kept_for_operator` rows never reach the probe. A
  live-vetoed or reaped row leaves the queue.
- **Metrics:**
  - outcomes `reap_probe_budget_deferred` and `reap_deferred_overdue`
    (once per pass per row undecided for K = 10 or more passes);
  - gauges `session_index_reconcile_deferred_rows{workspace_id}` and
    `..._oldest_deferred_passes{workspace_id}`.
- **Alerts:** `LLMSafeSpacesSessionReconcileDeferredOverdue` and
  `LLMSafeSpacesSessionReconcileDeferredReapedFlat`, with promtool scenarios.

## Decisions

- **The TLA+ model is unchanged.** `Process` already picks rows
  nondeterministically and bounds the probes with `ProbeBudget`. A row the
  budget does not reach is the `budget = 0` arm. The scheduler is therefore
  a refinement and not a protocol change, and the note is in
  `spec/tla/README.md`.
- **Live-confirmed rows are not held out of probing for longer than a fresh
  miss streak.** A time-based hold would be a protocol change, and the model
  would have to change first. The FW1 `SkipDecided` work is the place for it.
- **The alerts key on counters, not on the gauges.** The gauges are each
  replica's last observation, while counters add up across replicas.

## Evidence

- `TestReconcileS3_200GhostsSlowProbeConvergeAcrossPasses`: 200 ghosts
  against a 500 ms probe converge in 4 probe passes (12.5 s). Peak in-flight
  probes are ≤ 8.
- `TestReconcileS3_RotationReachesTheTail` is born red: the pre-S3 fixed
  order fails it.
- `TestReconcileS3_OverdueAfterKPasses` and `_BudgetStarvedBacklogAlsoAlerts`
  cover criterion 2.
- TLC 1.8.0 (vendored jar): `MC_SessionIndexReconcile` explores 368,784
  distinct states with no error. The four NEGs fail on their pinned
  properties.

## Review round 1

- **Stale backlog gauges.** The gauges never drained when the index emptied
  (the `len(rows) == 0` early return) or the workspace was suspended or
  deleted. Fix: the empty-index return drains the rotation state and the
  gauges, and `invalidateCaches` withdraws the gauges on every replica.
- **New tests:** `TestReconcileS3_BacklogDrainsWhenIndexEmpties` (born red
  without the fix) and `_BacklogDrainsOnPhaseInvalidation`.
- **Worklog:** this file.

## Notes for later

- S2 (#2705) edits the same pass. S5's orphan leg probes kept rows and
  should share this budget once it lands.
- Local heavy tests: `memory.current` stayed around 14e9, almost all
  reclaimable page cache (about 0.66 GB of process memory). Only targeted
  single-package runs (`-p 1`) were done locally; the full suite runs in CI.
