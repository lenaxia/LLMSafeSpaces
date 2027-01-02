# NNNN — The board pressure gate is loud: health block, manager-lane notices, alert

Task `tsk-orient-rodeo-indicates` (cluster thread 149). On 2027-01-02
workspace 091fa3f6's disk reached 96%. The pressure gate deferred every new
claim mint into it (story claims, re-claims, reviewer spawns) from 00:29 to
05:30 PT. Two VIP stories sat in backlog with free project slots, and the only
place it showed was a `pressure` field in a `board_list` response.

## Why the 2026-12-27 surface missed it

The debounced state worked, and `backpressure_started` rows were written, one
per project. But the matcher delivered them only to PROJECT-level
`subscribe_board` edges, as filterable interference. The orchestrator charter
says "subscribe_board on each epic", so an epic-watching orchestrator never got
a wake. There was also no repeat, and `board_health` carried the state only
inside `backpressure.workspaces[]`.

## What changed

- **`board_health.pressure`** (both perimeters, always present) is a
  top-level headline for the longest-deferring gated workspace. It has
  `active`, `deferring` (the raw guard OR the debounced state, which is what
  admission answers), `since`, `deferring_seconds`, `cpu_pct` / `memory_pct` /
  `disk_pct`, `reasons`, `gated`, `reopen_when`, `top_consumers` and
  `deferring_workspaces`. `BoardPressure` gains `deferring_since`,
  `reopen_when` and `top_consumers[_partial|_at]`.
- **`pressure_notice`** (pkg/board/pressure_notice.go): one event per
  (workspace, episode, phase[, repeat]), recorded under the workspace's anchor
  project (the oldest non-archived one). The ids are deterministic, so
  redelivery and racing replicas converge on the primary key. There are three
  phases:
  - `started`, at the debounced start (about 60s after the gate begins
    deferring);
  - `continuing`, every 30 min counted from activation, at most one per
    window (a long sweep gap collapses into one notice);
  - `lifted`, at the debounced clear.
- **The manager lane** (api/internal/app/board_subscription_matcher.go):
  `pressure_notice` resolves `SubscriptionStore.ManagerLaneEdges(workspace)`,
  which is every project and epic edge in the workspace's non-archived
  projects. It is deduped to one wake per subscriber and ignores the events
  filter. Story edges and other workspaces are not woken. The per-project
  `backpressure_started/_cleared` rows are now acked unread (audit only), so
  nothing wakes twice. New vocabulary: `backpressure_continuing`; epic
  watches may now name the three backpressure events.
- **"Say what to do"**: agentd's sample now carries its hysteresis exit marks
  (`cpu/mem/disk_reopen_below`) and `disk_top_consumers`
  (cmd/workspace-agentd/disk_consumers.go). This is the top 5 entries directly
  under `/workspace` and `/tmp` by allocated bytes. It skips symlinks and other
  filesystems, so only the workspace volume is counted. It runs in one
  background goroutine, only while disk is at or above its exit mark (85%),
  at most once per 10 min, with a 500k-entry and 20s budget (over budget means
  `partial`). The engine caps the list at 5 again, and each path at 256 bytes.
  The notice detail names the reasons, what is gated, `Reopens when: disk below
  85% (now 96%)`, and the consumers.
- **Metrics + alert**: `board_pressure_gate_deferring_seconds{workspace_id}`
  (the deferral age; the series is deleted when the gate opens or the
  workspace leaves the tracker) and `board_pressure_notices_total{phase}`.
  `LLMSafeSpacesBoardPressureGateDeferring` is
  `max by (workspace_id)(…) > 600`, in the api group next to the
  session-index alerts, with a promtool scenario (quiet at 9m, fires at 12m,
  resolves after the lift).
- **Docs**: new embedded `sprint-board-patterns/board-pressure-and-admission.md`
  (source plus embed copy, content-pinned). The orchestrator charter's
  backpressure bullet is updated. CHANGELOG entry added.

## Verification

- `go test ./pkg/board/` — the new hermetic pins in
  pressure_notice_unit_test.go: the health block, one started / repeats never
  closer than 30m / one lifted / a new episode is a new started, the sweep
  path plus the gauge, the clamp, and reopen_when.
- `go test -tags integration -run 'TestBoardSuite/(TestPin_BP[A-F]|TestSubscriptions_)'`
  against Postgres — BP-F: one notice row per episode edge (not one per
  project), the manager-lane read, and the health block on both perimeters.
- `go test ./api/internal/app/ -run 'BoardPressureNotice|BoardBackpressureWake'`
  — an epic-only, done-filtered orchestrator still receives started,
  continuing and lifted exactly once each; one wake per subscriber across
  overlapping edges; story and other-workspace edges are not woken; the
  transition rows are acked unread.
- `go test ./cmd/workspace-agentd/ -run 'DiskConsumers|CarriesReopen|PatternDocs'`.
- `go test ./helm/` with promtool 3.4.1 (TestPromtoolRules). A threshold
  mutation (600→6000) turns the scenario red.
- The CI integration leg's regex now runs `TestPin_BP[A-F]`.

## Out of repo

The orchestrator's disk-guard script now has an emergency tier at 92% or above
that logs what it freed.
