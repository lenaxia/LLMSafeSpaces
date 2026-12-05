# Worklog: #2151 lane 7 — harness-store zombie repair: the orphan sweep learns to write

Task `tsk-tender-nutmeg-loses` (epic: Board reliability round 3 — lease
ladder v3 implementation, sensor consolidation; lane 7, option-independent).
Design 0073 extension per issue #2151's Option 5 lane table; phase-1 state
audit finding D2.

## The gap (D2, restated with the evidence that made it a lane)

The durable part rows in the opencode harness store (`opencode.db`, `part`
table) are written when a tool starts and only settled by the tool's own
end. When the harness process dies mid-tool (OOM, crash, operator restart —
the #1342 incident class), nothing ever writes terminal state:

- The #1342 orphan sweep folds synthetic aborts into the agentd
  PROJECTION only (`sessionstate.Reseed` → `captureOrphanedPartsLocked`,
  authority.go) — the store row is never touched.
- agentd restart's interrupt-before-restart fails under a wedged harness
  (live log: "session-aware restart: interrupt failed ... restart
  proceeds") — so the harness's own graceful-abort write path is not
  reliable either.
- The #1342 read-time repair (`pkg/agent/opencode/adapter.go`
  `repairOrphanedRunningTools`) fixes only the SERVED page, in memory, at
  read time — no store write (deliberate: the API proxy is
  request-scoped).

Consequence: every store reader renders the part as running forever — the
phantom-spinner class (transcript render, `/session/:id/message` pages,
`session_read`, the message-evidence walks). This pod's fresh audit query
at task start: **70 tool parts in running state older than 1 hour across
56 distinct sessions, oldest started 2026-10-26 (39 days)** — and the live
registry confirmed every one of those sessions idle. (The store is 808 MB,
88k part rows, 254 sessions; the DB carries the backlog, not memory.)

## The write path (wire-verified before design)

The harness's own HTTP API IS the store's write path:
`PATCH /session/{sid}/message/{mid}/part/{pid}` (operationId
`part.update`) validates a full Part body, updates the durable row, AND
publishes `message.part.updated` — which agentd's SSE consumer translates
and the projection folds as the terminal PART_END. Live-verified on the
pinned 1.18.35 before any code was written: a PATCH with the
ToolStateError union member (`status/error/input/time{start,end}`) lands
in `part.data`, advances `time_updated`, and appends an event row. So the
sweep writes through the harness's own API — never a side-channel DB
write, and live subscribers converge for free.

## What shipped (branch fix/2151-lane7-harness-store-zombie-repair)

- **`cmd/workspace-agentd/harness_zombie_sweep.go`** — the zombie repair:
  a bounded sweep that settles stuck-running tool parts the live registry
  proves turnless, writing terminal state back through the part-update
  API. Wakes: boot pass (the reseed ladder's retry-until-reachable
  cadence), every harness generation boundary (`triggerHarnessZombieSweep`
  from both topologies' child-start hooks — a harness restart is when
  zombies are born), and a 6h interval ticker — holding #2151's "zombies
  repaired at boot + ≤24h" contract with a 4x margin.
  - STRICT semantics (the #1310 lesson, write-path edition): the registry
    is read FIRST and any fetch error aborts the whole sweep; the
    write-path vocabulary (`reachedTurnlessVerdict`) is deliberately
    stricter than the tracker's `registrySaysBusy` floor — only an
    explicit `idle` entry or registry ABSENCE proves turnless;
    busy/retry/error/compacting and unknown (wire-drift) values are
    conservatively live. A skipped session costs one interval; a false
    abort costs a live turn.
  - Age belt: only running tool parts older than 1h are candidates (past
    the #1342 incident's 30m+ bash class; also the
    check-then-write-race bound: a turn that started after the registry
    read cannot own an hour-old running part).
  - Stale-snapshot guard: every candidate is re-read (its owning message)
    immediately before the write; the PATCH body is built from the FRESH
    read — a part that already reached terminal state is never
    downgraded. The terminal reason is `session.ToolAbortReasonHarnessRestart`
    ("harness restart") — one vocabulary across all three repair surfaces
    (projection sweep, adapter read-time repair, store sweep).
  - Bounds: pages of 50 messages × 100 pages per session, 250 writes per
    sweep, a 10-minute whole-sweep deadline, session-list enumeration
    that grows its limit until a partial page proves completeness (the
    live wire caps `GET /session` at 100 rows SILENTLY — see the catch
    below), and a trigger debounce (1 sweep per minute under a
    crashlooping harness; the held wake still fires).
  - Metrics: `llmsafespaces_harness_zombie_sweeps_total{reason,outcome}`
    and `llmsafespaces_harness_zombie_parts_total{disposition}` (settled
    / reread_conflict / patch_failed / young).
- **`OpenCodeClient.PatchSessionPart`** (`client.go`) — the PATCH verb at
  the client seam (basic auth, status-code error wrapping, the
  ResumeTurn posture).
- **Wiring** — `main.go` (single-container: loop start + child-start
  trigger) and `sidecar_mode.go` (sidecar: same pair). The sweep depends
  only on the OpenCodeClient — not on the projection — so it runs in both
  topologies regardless of authority state.

## The catch the live run found (silent session-list cap)

The first live evidence run repaired 25 of 70 and reported "0 remaining" —
the count helper agreed, the SQL audit did not (45 remained). Root cause:
`GET /session`'s default page is 100 rows with NO cursor and NO total, and
the zombie backlog concentrates in OLD sessions, which the
most-recently-updated sort pushes past the cap. The sweep's enumeration
(`listAllSessions`) now starts at 500 and doubles the limit until a
partial page proves completeness (capped at 10k, loud at the cap). This is
exactly the #2133-class lesson: verify every tool result against the
durable truth, not the API's own echo.

## Born-red demonstration (P-D2)

`TestZombieSweepSettlesIdleZombie_NeverTouchesLiveTurn` is the P-D2 pin.
Red demonstrated against the pre-lane-7 world by stubbing
`PatchSessionPart` to a no-op (the exact delta lane 7 adds — the store
write-back):

- RED: `actual: "running"`, patch count 0 — the part never settles; the
  buried-zombie pin fails identically.
- GREEN (write restored): settles to `error`/"harness restart", one
  write, input/metadata preserved verbatim, start preserved, end stamped;
  the busy-registry session's running part NEVER written (still running).

Full pin battery (`harness_zombie_sweep_test.go`, fake harness serving
the five wire routes — list, status registry, message pages with
X-Next-Cursor/before pagination, single-message re-read, PATCH): registry
unread → zero writes (both abort legs); young part untouched; reread
conflict untouched; PATCH refusal counted and sweep completes; buried
zombie across a page boundary found; the write-path vocabulary
table-driven both unit and end-to-end; PATCH body shape (union-member
discipline: the running state's title is dropped, metadata preserved);
write-budget bound; the loop's wake machine (boot unprompted, generation
trigger, debounce holds-then-fires, interval tick via the manualClock
seam); the boot-retry ladder (unreachable → repairs once the harness
answers).

## Live backlog repaired by the landed change (the PR's evidence)

`TestZombieSweepLivePod` (env-gated `LLMSAFESPACES_ZOMBIE_SWEEP_LIVE=1`,
skips in CI) runs the LANDED sweep once against the live harness on this
pod, counting with the audit's semantics (aged running parts across all
sessions, no registry filter). Runs on the final head:

- Before: 70 aged running tool parts across 56 sessions (task-start
  audit; 26 remained at the final run's start after the interrupted
  earlier runs of the same code had already settled 44).
- After: **0** aged running tool parts. The only running parts left on
  the pod are the in-flight tools of registry-busy sessions (live turns —
  untouched by contract). The store now carries 70 rows with
  `state.error = "harness restart"`.

## Verification

- `make fmt-check` clean, `go build ./...` clean, `go vet ./...` clean.
- `go test ./cmd/workspace-agentd/ -run TestZombieSweep -count=1` green
  (13 tests + the live-gated skip).
- Full-repo `-short` suite re-run on the final head (background; PR body
  records the result).

## Residuals (deliberate)

- Registry `"error"` sessions are skipped (conservative vocabulary); their
  renders still get the read-time repair. Lane 6 (busy-vocabulary
  unification) owns the vocabulary's future; my pin documents the
  write-path stance.
- Page-budget exhaustion (sessions > 5000 messages) leaves the deep tail
  to the read-time repair — bounded by design, loud in the log.
- The µs-scale TOCTOU between the single-message re-read and the PATCH
  has no live-turn victim (the age belt + registry proof bound it); the
  stronger guarantee would need conditional updates the harness API does
  not offer.
