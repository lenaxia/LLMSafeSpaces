# 0076 — Fleet lifecycle: terminal auto-archive, workspace admission, memory guard

**Status:** Proposed (the design for #2265's three fixes; the implementation story `tsk-windy-balcony-generates` patches from this document).
**Date:** 2026-12-10
**Issues:** #2265 (the 94-process fleet incident) · #1747 (the backpressure family this builds on: pressure gate, claim caps, suspension freeze) · #1966 (worker-session retention — the last-resort belt this design fronts) · #2124 (failed-fire/dead-claim — the spawn-death discipline the archive must not disturb) · design 0067 (the board engine), 0071 (session idle-subscriptions — terminal-entity auto-unsubscribe), 0072 (workspace event bus), 0073 (lease ladder v3).
**Affects (implementation surface):** `pkg/board/{engine,stage,verdict,rows,board,reconciler,pause,service}.go` · `cmd/workspace-agentd/{board_pressure,pi_bridge,pi_policy,sysmetrics,mcp_tools}.go` · `api/internal/app/{app,board_spawner,board_worker_retention}.go` · `api/internal/services/sessionindex/service.go` · `api/internal/handlers/proxy_lifecycle.go` · `pkg/agent/{agent.go, pi/adapter.go, opencode/adapter.go}` · config knobs in `api/internal/config/config.go` + `pkg/board/config.go`.

---

## 1. The incident, restated against the code

#2265's loop, with the seams that produced it:

1. **Every claim mints a FRESH session** (ruling R9): `claimOnce` grants (`pkg/board/engine.go:289-333` — the mint UPDATE) → `spawnAfter`/`spawnSync` (`engine.go:570-660`) → the app's `newBoardSpawner` (`api/internal/app/board_spawner.go:244`) activates the pod and dispatches the charter — one new worker session per claim episode. For pi-class workspaces that is **one new `pi --mode rpc` child process per session** (`pkg/agent/pi/adapter.go:26` — process-per-session; `pkg/agent/pi/transport.go:48-56` — attach spawns-or-resumes).
2. **Nothing ever archives a finished worker.** The archive verb exists (`sessionindex.Service.SetArchived`, `api/internal/services/sessionindex/service.go:334`; the agentd `session_archive` MCP tool's platform half) but it is only ever caller-initiated — a worker or a human must invoke it. The board, which is the *only* thing that knows a worker's work is over, never does.
3. **The only concurrency bound is per-project** (`eligibleProjectsSQL`, `pkg/board/engine.go:31-48`: `count(in_progress) < p.worker_slots`, default 2 — `DefaultBoardWorkerSlots`, `pkg/board/config.go:73`). N active projects ⇒ 2N concurrent workers, no ceiling. The instance-level `GlobalClaimCap` (64, `pkg/board/board.go:191`, default at `board.go:239`) counts *the whole database*, not the pod whose memory the fleet eats.
4. **The only resource-aware gate trips too late.** `claimOnce` already refuses quietly into a pressured workspace (`engine.go:392-394`, the #1747 pressure gate; `ActivePressure`/`ReportResourcePressure`, `pkg/board/pause.go:291-312`; TTL 2m). The sample comes from agentd's reporter (`cmd/workspace-agentd/board_pressure.go`: cgroup v2 usage fractions, hysteresis enter **0.90** / exit 0.80, pushed every 30s to `POST /automation/.../resource-pressure`, `api/internal/server/router.go:1419`). At 0.90 of a 128 GiB pod ~12.8 GiB are free *after* the fleet has already eaten 115 GiB — and in the incident the health watchdog fired long before that. The gate is a pod-health signal, not a spawn-admission signal.
5. **The pod restart is not a cure.** All pi children die; the board's in-flight stories fail; `rearm` re-pools them (`pkg/board/rearm.go`); the engine spawns a *new* wave; the persisted session store (`/workspace/pi-sessions`, `pi_supervisor.go:71-74`) keeps every prior session and any send to a non-archived session id re-attaches it as a live child (`transport.Session` — attach spawns-or-resumes). The set of re-attachable processes is exactly the non-archived set: **archived ids are refused at the API proxy before any adapter call** (`rejectIfArchived`, `api/internal/handlers/proxy_archived.go:56-82`, typed 409 `session_archived`), so they are never re-attached.

The architectural gap is a missing feedback loop: the board engine optimizes claim throughput with zero awareness of (a) the sessions it has already finished with, (b) the fleet size it is committing the pod to, (c) the memory those commitments cost. This design closes the loop with three mechanisms that are one subsystem — the engine's claim/spawn path — plus the one pod-side leg the loop needs to actually shrink a live fleet.

## 2. The architecture: one loop, three mechanisms

```
                       ┌──────────────────────────────────────────────────┐
                       │  board engine (API process; pkg/board)           │
 claim mint ── M2 ─────▶ claimOnce / TaskStart / persona mint / rearm      │
 (workspace cap)        │   ├─ M3 consult: admission deferred? (memory)   │
                        │   └─ grant → spawnAfter → spawner (app layer)   │
                        │                                             ▲   │
                        │ terminal stage-write (done/failed)            │   │ spawn
                        │   └─ M1 post-commit: session-archive hook     │   │ (new child)
                        │        + reconciler sweep backstop (RC6)       │   │
                        └──────────────┬──────────────────────────────────┘   │
                                       │ archive verb (in-process)            │
                                       ▼                                      │
 session index (platform DB): SetArchived ──▶ SSE session.status (archived) ──┤
                                       │                                      │
                                       ▼                                      ▼
                        agentd (pod): archived-set fetch, subscription    pi bridge: RELEASE
                        prune (0071 auto-unsubscribe)                     (stop child, keep
                                                                   transcript) — fleet shrinks
                                   ▲
                                   │ pressure sample every 30s
                     memory guard verdict (reporter-computed, hysteresis)
```

The three mechanisms are one control loop over the same quantity — **the live worker fleet of one workspace pod**:

- **M1 (auto-archive)** bounds the *accumulated* set: terminal stories drain their sessions out of the re-attachable pool and stop the live child.
- **M2 (workspace admission)** bounds the *concurrent* set: one cap per target workspace, replacing per-project `worker_slots` as the hard limit.
- **M3 (memory guard)** makes admission *resource-aware*: below a memory headroom floor, no new claim mints — the story waits, never fails.

Invariants the loop maintains (each pinned born-red in the implementation story):

- **I1 (drain):** every session that carried a board claim and holds no live claim is archived within one interaction (or one sweep) of the claim's terminal transition.
- **I2 (ceiling):** concurrent claimed rows per target workspace ≤ `Board.WorkerCap` (default 8, §5) regardless of project count.
- **I3 (headroom):** no claim mints into a workspace whose reported memory headroom is below the admission floor; the row stays backlog-ready and the drive retries (sweep cadence + event pokes). The story is never rejected, attempts never burn.

The existing caps stay as belts beneath/around: `UserClaimCap` (8/owner) and `GlobalClaimCap` (64/instance) remain untouched; the #1966 worker-session retention hard cap (50/workspace, on-create prune) remains the destructive last resort behind the now-primary archive path.

## 3. M1 — Auto-archive: terminal stories drain their sessions

### 3.1 Where the trigger lives (the ruling)

**The trigger lives in the engine's stage-write post-commit, with the reconciler sweep as the convergence backstop — not the event emission, not agentd.**

- **The event bus (design 0072 / `proxyHandler.BoardEventPublisher`) is a projection, not a mutation carrier.** Its discipline is persist-then-publish with an SSE reseed belt for dropped frames; riding it for a state change (the platform archive write) would invert the discipline — a dropped projection frame must never mean an unarchived session. The board event for the archive is *emitted from* the archive write, never the reverse.
- **agentd has no board authority.** It cannot know which story a session served or whether the story is terminal; the board owns `tasks.stage` and the claim ledger. agentd stays a session/process manager and *executes* archive side effects it is told about (§3.5).
- **The engine's stage-write is where the terminal fact commits** (`moveStageTx`, `pkg/board/stage.go:116-398`) — and its post-commit carrier already exists: the `nudge` struct (`stage.go:399-419`) fires `events` publication, `pokeProjects` drive pokes, `deposed` worker aborts, and spawns strictly AFTER commit (r1-C5: "a token handed out for a mint that rolled back would strand a worker holding a dead claim"). The archive is exactly this class of side effect: it must observe the durable terminal state, never a rolled-back one.

Concretely: the `nudge` carrier gains an `archives []sessionArchive` arm (each: workspace, session id, task short id, reason). `MoveStage` (`stage.go:48-105`) and the verdict path (`pkg/board/verdict.go:197-215` — approve→done rides `moveStageTx` inside the verdict's eventWriter, and fires `pendingNudge.fire` post-commit) both land terminal transitions through this carrier; **every writer that calls `moveStageTx` with a terminal target gets the hook for free**. Non-interactive terminal writers (the reconciler's reclaim/wedge verdicts, bulk moves, `TaskStart`'s exhaustion arm — `engine.go:230-275`) are covered by the sweep backstop (§3.4).

### 3.2 Session-selection: which sessions, and when

The candidates at a terminal transition (`cur` = the pre-update row read under the row lock, so identity columns are available even where the transition clears them — the `→failed` arm clears `assignee_session`/`implementer_session` in its UPDATE, `stage.go:361-378`):

| Transition | Candidates (in order) | Why |
|---|---|---|
| `in_progress → done` | `cur.assignee_session` (the worker) | the worker that did the work and moved the row |
| `in_review → done` (approve verdict or manager move) | `cur.assignee_session` (the reviewer persona's stamped session) **and** `cur.implementer_session` (captured at the forward exit, `stage.go:201-207`/`222`/`239`) | the review ended *and* the work ended — both sessions are finished with this story |
| `in_progress/in_review → failed` | `cur.assignee_session`, `cur.implementer_session` | terminal for the attempt episode; rearm mints a *fresh* worker (R9) |
| done-settle (`doneCascade` → `completeReviewTasks`) | the settled review rows' own candidates ride the recursive settle — each settled row is itself a `→done` and its `nudge.archives` accumulate; the **deposed** reviewers (S8, `settle.deposed`) are appended too | a review task completing with its subject ends the reviewer's claim; the S8 abort already fires post-commit — the archive joins it |
| wrap-up row `→ done` | the wrap-up reviewer's session (the row's `assignee_session`) | same rule, different `kind` — §7 rows are tasks too |

**The one-session-many-stories guard (the selection's core rule): a candidate is archived only when it holds NO other live claim.** The census is one query at archive time:

```sql
SELECT EXISTS (
  SELECT 1 FROM tasks
  WHERE stage IN ('in_progress','in_review')
    AND claim_token IS NOT NULL
    AND (assignee_session = $1 OR implementer_session = $1)
)  -- plus the in-flight spawn-stamp window: rows minted but not yet stamped
```

Rationale and edge cases:

- **R9 makes the common case 1 session ↔ 1 story** (fresh spawn per claim), but the guard must hold for every legal shape: the #1959 bounce re-dispatches the ORIGINAL implementer's session (same story, no new session); a worker session can act as manager on other rows (manager-grade verbs are open to any in-workspace session); a paused-and-resumed worker keeps its claim across episodes. The census is the invariant, not the cardinality assumption.
- **A session that worked multiple stories archives when its LAST story closes** — exactly the implementation story's charter sentence: with the census guard, the first `n-1` terminal transitions are no-ops (census finds a live claim) and the last one archives. No per-session bookkeeping is needed; `tasks` IS the bookkeeping.
- **The mint-before-stamp window:** a freshly granted row has a `claim_token` but `assignee_session` is still NULL (the async spawn stamps it, `spawnSync` → `writeAssigneeStamp`). The census therefore also counts **in-flight minted rows for the session's story-set** is impossible by construction (the stamp has not landed), so the residual race is: session S archived on story A's terminal while a *just-minted* claim for story B is about to stamp S. This cannot happen through the engine (B's spawn is a fresh session), and the belt for any exotic path is the unarchive verb + the S8-style abort the stamp guard already owns (`spawnSync` aborts a just-spawned session whose claim lost the race — the symmetric posture). The design deliberately does NOT block on this; the sweep's idempotent re-convergence (§3.4) makes an over-eager archive self-healing (see §7 failure F3).
- **`pending_input` is not terminal.** A flagged row keeps its real stage and its claim (000050); a worker awaiting a human answer is never archived. The typed `board_wait` event-wait likewise keeps the ladder running — no archive while `wait_on` is set. The hook fires on `done`/`failed` targets only.

### 3.3 The archive verb (the engine's seam)

The board package stays ownership-agnostic (§4.7 design 0067 — it never reads the owner column) and pool-bound. The archive lands through a **seam option**, like every other cross-domain effect it owns:

```go
// pkg/board — the seam (nil = inert, today's semantics byte-identical)
type SessionArchiver func(ctx context.Context, workspaceID, sessionID, taskShortID, reason string) error
func WithSessionArchiver(a SessionArchiver) Option
```

The **app wiring** (`api/internal/app/app.go`, beside `WithWorkerSpawner`) implements it in-process — the API and the session index share the platform DB:

1. **`sessionIndexSvc.SetArchived(ctx, workspaceID, sessionID, true)`** (`api/internal/services/sessionindex/service.go:334-336`) — the workspace-scoped, owner-check-free primitive (the owner-checked `workspace_service.SetSessionArchived` is the *user* surface; the engine has no user, and `verifyOwner` would violate ownership-agnosticism). Idempotent: archiving an archived row is a no-op — this is what makes the sweep re-runnable.
2. **`proxyHandler.PublishSessionArchived(workspaceID, sessionID, true)`** (`api/internal/handlers/proxy_lifecycle.go:204-222`) — the `session.status: archived` SSE frame on the workspace + user streams, the #1627/#786 pattern ("publishing after persistence means subscribers never see a state the DB does not hold").
3. **The pod-side release leg** (§3.5) — stop the live child for pi-class harnesses.
4. **A board audit event** with a deterministic id (`engine:session_archive:<task>:<session>:<episode-attempts>`, the `engineEventID` pattern, `engine.go:338-340`) and action `session_archive`, carrying `{session_id, task_short_id, reason, census: n_live_claims}` — the audit trail answers "why is this worker gone" with a row, the #2124 discipline ("a record, never just a warn log"). Best-effort like every projection: an event failure logs, never fails the archive.

The hook itself is **best-effort, detached, and ordered after the settle's own deliveries**: it runs after `nudge.events` publication and the deposed aborts (a session being aborted must not also be mid-delivery). A failure logs loudly (slog Warn + a `session_archive_deferred` note in the event payload) and leaves the row for the sweep — the same posture as the #1966 prune ("any failure logs and the spawn's outcome is untouched") and the stamp write's retrying posture. The stage transition NEVER fails or waits on the archive: a story's terminal state and the fleet's hygiene are causally ordered but not transactionally coupled.

### 3.4 The reconciler sweep backstop (RC6)

The hook covers the interactive paths; the sweep covers every writer and every crash. A new phase — **RC6 terminal-archive** — runs after RC4 in `Sweep` (`pkg/board/reconciler.go`):

- Scan: tasks with `stage IN ('done','failed')` whose `updated_at > watermark` (the same event-watermark scoping RC2/RC4 use — every pass converges only what is new).
- For each, resolve the row's `assignee_session`/`implementer_session` *as persisted* (terminal rows keep identity for audit — the done arms retain both columns; the failed arm's cleared identity is recovered from the terminal transition's `board_events` row, whose `move_stage` payload and audit snapshot carry the actor/session context — the same recovery the #1836 delete events' snapshots provide).
- Apply the census guard and the archive verb — idempotent end-to-end (SetArchived no-ops; the event ids are deterministic; `ON CONFLICT DO NOTHING`).
- Deterministic phase transaction, failpoint seam (`fpArchivePre`, the kill-test pattern), never fails the sweep for a hygiene row (the spawn-fire scan's posture).

This is the same architecture as every reconciler phase: the hook is the low-latency path, the sweep is the truth. A crash between the stage commit and the hook converges on the next sweep (≤30s); a crash mid-sweep replays idempotently.

### 3.5 The pod-side release leg (the seam the incident exposes)

**Archiving the platform marker alone does not shrink a live fleet.** The #1627 contract is explicit: "archived sessions are read-only at the API proxy layer… **The agent itself is untouched**" (`workspace_service.go:2195-2199`). For opencode-class workspaces that is fine — one multi-session HTTP server, sessions are records, archiving removes them from listings and claims. For **pi-class** workspaces the session IS a process: the live child stays until the next pod restart unless something stops it. This is the gap between "#2265's biggest win" as written and the actual mechanism: without a stop leg, auto-archive only prevents the *rebuild* half of the restart cycle, not the accumulation-within-a-pod-lifetime half.

The leg: a **`Release` verb on the agent runtime seam**, wired exactly like the existing worker-directive seams ("both on the pkg/agent adapter's session routes — no new transport", `app.go:1808-1813`):

- `AgentRuntime` (`pkg/agent/agent.go:82`, the `Abort` sibling at `adapter.go:96`) gains `Release(ctx, userID, workspaceID, sessionID) error`.
- **pi adapter:** routes to a new bridge endpoint `DELETE`-shaped-but-persisting — `POST /session/{id}/release` on the pi bridge (`cmd/workspace-agentd/pi_bridge.go`), which calls `sup.policy.Release(id)` (`pi_policy.go:472-484`). **The persisted `.jsonl` is untouched** (unlike `handleSessionRemove`, which unlinks the file). The stop is the rpc.md **graceful ladder** (`pi_rpc.go:569`, `supervisedPiChild.stop`): stdin EOF first — "pi disposes the runtime and WAITS FOR PENDING WORK (an in-flight turn) before exiting" — then bounded grace, SIGTERM, SIGKILL. **Turn-safety is structural**: a worker that moved its story to done but is still finishing its turn completes that turn before the child exits; the release never interrupts live work (the abort verb remains the interrupt seam, used only where the design already uses it).
- **opencode adapter:** no-op success — nothing to stop; the archive marker already removes the session from every active surface.
- The app-side archiver (§3.3 step 3) calls it best-effort through the existing password-provider + pod-IP resolution (the `DeleteSessionAuthorized` shape, `api/internal/workflows/engine.go:1513-1560`, minus the deletion legs — no origin/carrier marks, no propagate, no unlink).

Ordering inside the archiver: **marker first, release second.** If the release fails, the state is safe (archived-but-live child: no new turns can be *dispatched* to it — sends to archived ids are refused at the proxy; the child idles until the ladder's next owner — pod restart or a retried release from the sweep, which re-runs the whole verb idempotently). If the marker fails, no release happens — never a live-but-unarchived child that was just stopped (that would strand a resumable session the platform still thinks is active — actually harmless, since the transcript persists and attach re-spawns on demand; but marker-first is the conservative order and costs nothing).

### 3.6 Reviewer sessions

Reviewer sessions are **not a special case** — they are claims, and the rule is uniform: *a session with no live claim, that got its claim from a board row now terminal, archives.* The mechanics:

- A persona-bearing `→in_review` mint stamps the reviewer's session into `assignee_session` (`personaClaimMintTx` at `stage.go:225` + the guarded spawn-stamp — the same lifecycle as any worker, `stage.go:216-241`). On approve→done the row's `assignee_session` (reviewer) and `implementer_session` (worker) are both candidates (§3.2).
- On a **fail verdict** the row bounces to `in_progress` with a FRESH claim for the original implementer (`bounceTx`, `stage.go:652+`) — the reviewer's claim ended (its session's work on this story is over) while the implementer's continues. The bounce's `nudge` therefore archives the reviewer's session (census: no other live claim) and does NOT archive the implementer's (census: the fresh bounce claim). The #1959 re-dispatch target is resolved and re-delivered before any archive decision for it — the bounce path's own ordering (redispatch arm returns before the spawn arm, `stage.go:430-437`).
- The **wrap-up reviewer** (§7 rows): the wrap-up row's terminal close (`board_record_wrapup_verdict` pass) is a `→done` stage-write; the same hook covers it.
- A reviewer session that also holds an implementer claim elsewhere (an agent reviewing one story while implementing another — legal under the manager-grant repeal) survives via the census. One rule, zero special cases.

### 3.7 Interaction with the subscriptions' auto-unsubscribe (0071)

The subscriptions' terminal-entity pattern — "broadcaster archived/deleted → rows dropped lazily" (`design/0071 §4`; `cmd/workspace-agentd/session_notifier.go:1490-1493` `pruneSessions(IsGone)`; the archived detection at `session_notifier.go:1536`) — is the downstream consumer of this design, and it needs **zero changes**:

- The platform archive lands in the session index; agentd's `fetchArchivedSessionSet` (`mcp_tools.go:1284-1304`, the ~15s freshness-gated pull of `GET /internal/v1/session-archived`) feeds `harnessSessionFacts.Load`, which marks archived ids `gone` (sticky) and the notifier prunes their subscription rows. The worker-archive thereby also cleans the wake-up graph: no notification will ever be delivered *to* an archived worker, and no manager stays subscribed to a broadcaster whose rows are pruned.
- The SSE `session.status: archived` frame (§3.3 step 2) is what makes the prune converge in every open tab, not just on the agentd pull cadence — the #786 user-stream rationale.
- The reverse direction is also closed: an archived session **cannot receive board directives** (the proxy's `rejectIfArchived` guards `/message`, `/queue`, question/permission replies — `proxy_archived.go:31-40`). That is why the archive verb must fire only on the no-live-claim census (§3.2): any later directive the board would owe that session (a nudge, a halt/resume, a re-dispatch) becomes undeliverable. The census guarantees the board owes it nothing: no live claim ⇒ no ladder rung, no typed wait, no pending re-dispatch can name it.

The subscriptions design's own in-flight delivery (the outbox, §6 of 0071) tolerates the archive the same way it tolerates any broadcaster death: the delivery is at-least-once with a loud drop — and a notification to a busy *subscriber* queues server-side; the subscriber here is a manager, not the archived worker.

### 3.8 What the archive does NOT do

- **No deletion.** The transcript, the verdict chain evidence, the `board_events` audit trail — all survive. The #1966 retainer (hard delete, oldest-first, 50 cap, 1h grace) remains the destruction path, and it now runs behind the archive: its `ListWorkerSessions` listing already refuses `Archived` rows (`board_worker_retention.go:105-108` — "the user's deliberate retirement outranks retention"), so archived workers leave the retention candidate set entirely. Retention becomes what it was ruled to be: the last resort for *unarchived* strays, not the routine.
- **No mid-flight archive of a live claimant.** The census is the guard; the lease ladder owns live claimants (reclaim → deposed-abort → the row's own terminal transition archives the session afterward via the hook/sweep).
- **No user-session archive.** Only sessions that held board claims (the census keys on `assignee_session`/`implementer_session` columns, which only board writes populate). A user's own chat sessions are never touched by the engine.

## 4. M2 — Workspace admission: one cap per fleet

### 4.1 The mechanism

**The admission check lives in the engine's claim path — the same SQL arbitration as today, re-scoped from per-project to per-workspace.** The engine is SQL + spawner with no in-memory scheduler state (design 0067 §4.4: "any API replica can run it and Postgres arbitrates every race") — the cap is therefore a **count predicate in the eligible-project query**, read under the project row lock exactly like today's slot count:

```sql
-- eligibleProjectsSQL: the per-project hard slot predicate is REPLACED by
AND (SELECT count(*) FROM tasks tw
     JOIN projects pw ON pw.id = tw.project_id
     WHERE pw.target_workspace_id = p.target_workspace_id
       AND tw.stage IN ('in_progress','in_review')
       AND tw.claim_token IS NOT NULL) < $workspace_cap
```

Design decisions inside that predicate:

- **The count is *claimed rows*, not sessions.** R9 guarantees one session per claim (the stamp is the spawn's own guarded write), so claimed rows are the session fleet 1:1 at steady state; counting claims (a) needs no cross-database join to the session index, (b) counts the in-flight async spawn window too (a minted claim is a committed fleet slot even before its session stamps — the cap must bound the spawn storm, not just the stamped set), and (c) is the exact shape of the existing caps (`UserClaimCap`/`GlobalClaimCap` count in_progress rows — `ConcurrencyCounts`, `pkg/board/pause.go:333-346`).
- **`stage IN ('in_progress','in_review') AND claim_token IS NOT NULL`** — the fleet includes **reviewers** (an in_review persona claim is a spawned session eating pod memory exactly like an implementer's; the incident counted "reviewer sessions add more"). A token-less in_review row (manual review flow, no persona configured) claims nothing and spawns nothing — not counted.
- **Every mint site enforces it, not just `ClaimNext`:** `TaskStart`'s slots re-lock query (`engine.go:207-215` — the manual dispatch's per-project lock gains the workspace count with the same FOR UPDATE shape), the `dispatchDrive` workspace scan (`reconciler.go:1853-1862`), and `DriveProject` (the count terminates the loop via `ClaimNext`'s quiet no-grant, `engine.go:809-838`). The quiet-gate class is the #1747 backpressure discipline: **over-cap is NEVER an error at the claim path** — the row stays ready, the sweep re-drives, reads surface the note (§4.4).
- **Config surface:** one platform knob (`LLMSAFESPACES_BOARD_WORKERCAP`, `cfg.Board.WorkerCap` → `EngineConfig.WorkerCap`), the same class as `LLMSAFESPACES_BOARD_USERCLAIMCAP` — "NEVER user-facing UI, NEVER per-project" for the *hard* cap (the config comment at `api/internal/config/config.go:304-311` stays true: hard resource caps are deploy knobs; only the per-project *preference* stays project data).

### 4.2 `worker_slots` becomes a preference, not a cap

Per the implementation story's charter: per-project `worker_slots` (default 2) is re-purposed as a **per-project concurrency preference** — the DRR-internal fairness input — while the workspace cap is the real limit. Mechanically:

- The per-project count predicate (`count(in_progress) < p.worker_slots`) **leaves the eligibility WHERE** (it was the hard cap; that role moves to the workspace predicate).
- It **enters the project ORDER BY** as the leading preference tier: projects whose claimed-rows count is *below* their `worker_slots` sort before projects at-or-above theirs; within each tier, today's `min(vft)` DRR ordering stands. A project configured for 2 workers gets its 2 before a sibling configured for 1 gets its 3rd — the project owner's dial still means something, it just no longer builds a wall the workspace cap overrides anyway.

This keeps the #1747 final ruling intact — claim ORDER (which story within a project) stays FIFO-by-creation in `candidateSQL`, untouched; the ruling's "one place" comment remains true. What changes is *project selection* order, which was always the DRR/fairness surface ("engine-internal EPIC fairness, not an ordering lever").

> **Superseded (owner ruling 2026-12-13, tsk-fragrant-textile-loses):** `worker_slots` is a claim-time HARD gate again, beside the workspace cap — `pkg/board/slots.go` holds the one occupancy arithmetic and every story-claim mint site.
>
> **Ruling 2026-12-29 (tsk-salted-hurdle-covers) — the fail-verdict bounce is exempt from the slot gate.** A reviewer's fail verdict (`RecordVerdict`, in_review → in_progress) is the *continuation of an already-admitted story*, not a new admission: the story held a slot through in_progress, and the reviewer's claim is converted into the implementer's claim (fleet-neutral — the reviewer was already a workspace-fleet member). The overshoot is bounded by the in_review rows (at most one per story), and every gated mint (the drive, TaskStart, the pending resume, the drift re-entry, the manager-surface bounce) still counts the bounce claims, so the project drains back under its cap as stories complete. board_health's slot panel reports `verdict_bounces` per project and states its invariant over the gated claims (`in_use − verdict_bounces ≤ worker_slots`). The incident: the gated bounce was refused as a 200 `applied=false` outcome, nothing held the idle reviewer's claim while it "waited for a slot", the stale-lease reaper took it with a strike, and fresh reviewers re-failed the story up to the attempts cap (tsk-dual-snorkel-covers: 4 reaps in 23 minutes). The same change rules that **a refused verdict transition never costs a strike** (any code — the paused bounce, the Done-guard approve, a raced stage): the reaper arms end an *answered* reviewer claim without a failure increment (`pkg/board/verdict_refusal.go`), the verdict response states the refusal and the next step, and `board_health.verdict_loops` surfaces a row whose verdicts keep landing refused. Modeled in `spec/tla/SprintBoard.tla` (born-red: `NEG_VerdictBounceGated`, `NEG_RefusedVerdictStrike`).
>
> **Superseded 2026-12-30 (owner decision, tsk-torrid-pulley-types) — a fail verdict re-queues to backlog.** The bounce exemption above is removed: a fail verdict ends the reviewer's claim and moves the story in_review → backlog in the verdict's own transaction. Nothing is minted, so nothing is gated or exempt, and `verdict_bounces` is gone from the slot panel (its invariant is `in_use ≤ worker_slots` again, with no exception). The re-queued story is picked ahead of never-started backlog in its project (`requeued_at`, FIFO, an ordering key inside `candidateSQL`, not a priority field), through every normal gate; its claim resumes the previous implementer's session when that session is not provably gone, consumes no attempt, and the per-story review-round cap (`board.reviewRoundCap`, default 5) ends the loop with a failed/escalated story. RC2's closed-unmerged drift re-entry re-queues the same way. The no-strike rule for refused verdicts stands. See `pkg/board/requeue.go`.

### 4.3 The DRR interaction

The DRR arbitrates **fairness between epics** (`e3.deficit < e3.quantum`, quantum default 1; project selection by `min(vft)` — `engine.go:31-48`); the workspace cap arbitrates **resources across the whole fleet**. They are orthogonal dimensions that compose at one query:

- Below cap: nothing changes for DRR — deficits advance per claim, at-quota epics block, the rollover resets (`resetDeficits`/`atQuotaCandidatesExist`, `engine.go:540-565`) fire exactly as today (the `project_empty`/`none` rollovers in `ClaimNext` are untouched).
- At cap: the eligible-project query returns no project (`FOR UPDATE … SKIP LOCKED` finds nothing), `ClaimNext` answers `ErrNoCandidate`, the drive ends its loop quietly. **The DRR counters do not advance while capped** (no claims mint) — correct: deficit is work-served accounting, and no work is being served. When a slot frees (a terminal transition → `pokeDrive` fires, `stage.go:89-91`), the next claim resumes from the DRR's own state — the least-served epic wins the freed slot. The cap therefore *serializes* DRR rounds rather than distorting them: fairness is preserved over time, throughput bounded per pod.
- The preference tier (§4.2) slots between: at-cap → nothing; below-cap → under-slots projects first (the preference), then DRR's min-vft within tiers.

### 4.4 The default cap: 8, and why

`Board.WorkerCap` **default 8**. Four independent lines of evidence:

1. **The existing per-owner precedent is the same number.** `UserClaimCap = 8` (`pkg/board/board.go:185-188`, default `board.go:238`, #1747 round 3 — "bounds concurrently in_progress tasks PER USER; over-cap is NEVER an error") — and in the overwhelmingly common single-owner workspace, the owner's in-progress rows ARE the workspace's fleet. The workspace cap is that cap's fleet-side twin; diverging defaults would mean the lower one is always the real bound and the other is dead config.
2. **The incident's own arithmetic.** 4 concurrent projects × 2 slots = 8 workers — the load the operator *configured for* and that ran fine (the 94-process catastrophe was accumulation, not concurrency). A cap of 8 admits exactly that legitimate concurrency while closing the proliferation path (10 active projects would today imply 20 concurrent workers — a 2.5× overshoot of what the pod demonstrated it sustains).
3. **Memory math against the platform's own workspace ceiling.** The default workspace memory cap is 64 GiB (`maxWorkspaceMemoryMi: 65536`, `helm/values.yaml` G4). The incident measured ~400 MiB RSS per idle pi child (37 GB / 94) with working turns an order heavier. 8 workers × ~1-2 GiB working set ≈ 8-16 GiB + the manager/API overhead — comfortably inside 64 GiB, tight-but-safe with M3 as the pressure valve on smaller pods. A cap of 16 would push the same pod past 24 GiB of pure fleet before any guard trips.
4. **Contention, not just memory.** Each live worker turn is a streaming LLM call with tool I/O through one pod's harness bridge; the pod's own health semantics surface busy-age per child but never auto-kill (the D6 rule — "the API escalates to the owner, never executes"). 8 concurrent turn-streams is the proven envelope (the incident ran 8 without harness-level failure; the failures were memory-driven).

Small-pod safety is explicitly NOT the cap's job — that is M3's (a 2 GiB pod defers spawns at the memory floor long before 8 workers). The cap is the *structural* ceiling; the guard is the *resource* ceiling; retention is the *destructive* backstop. Three layers, one number each: 8, headroom-floor (§5), 50.

### 4.5 Relation to the existing caps

`UserClaimCap` (8/owner) and `GlobalClaimCap` (64/instance) are **kept unchanged** — they bound different scopes (owner; whole-database-instance) with different failure modes (a single owner's sprawl; a many-workspace instance's sprawl). The workspace cap composes with them as the tightest relevant scope for fleet memory: a claim must pass all three. The suspension freeze (`workspaceSuspended`) and the pressure gate stay exactly where they are (the freeze's spawn belt in `spawnSync`, `engine.go:632-655`).

## 5. M3 — Memory guard: admission-aware spawn deferral

### 5.1 The posture: a circuit breaker on the mint, never a rejection

The charter is explicit on both ends: *"before spawning a worker, check available memory"* and *"defer the spawn, retry later — never reject the story."* The only place in the machinery where "defer" is structurally honest is **before the claim mints** — after the mint, an unspawned claim burns its attempt through the lease ladder (a spawn failure heals by lapse, R9's design: "a spawn that never returns heals by ordinary lease lapse"), which is a rejection wearing a timeout. Therefore:

**The memory guard is a quiet no-mint at every claim-mint site — the #1747 pressure gate's exact shape, made memory-specific and logged.** The row stays `backlog`, unclaimed, attempts unchanged; the drive retries on its own cadence (the 30s reconciler sweep re-scans; every terminal transition and unblock pokes the event-driven drive — `pokeDrive` after `→done`, `stage.go:89-91`). Nothing about the story changes; only its start waits.

Mint sites (the same list as M2's): `claimOnce` (the pressure consult sits there today, `engine.go:392-394` — the guard replaces the anonymous `Pressured()` check with the admission-aware consult), `TaskStart` (its loud `GuardBackpressure` arm, `engine.go:182-184`, gains the same reason string), the `→in_review` persona mint (`personaClaimMintTx` — a memory-starved pod must not mint reviewer claims either; a skipped persona mint degrades to today's no-persona shape: the row sits in_review unclaimed, the reconciler's unclaimed-in_review pass re-mints when memory frees — the §7 carve-out's own convergence path), `exitPendingReclaim`'s re-claim, the wrap-up mint, and `rearm`'s in_review re-mint (a re-arm into a starved pod quietly waits — attempts already reset, nothing burns).

### 5.2 The check: what, where computed

**The check is the reporter-computed memory-admission verdict in the existing pressure sample — cgroup v2 first, /proc/meminfo fallback, agentd-side, pushed over the existing seam.** This is the r1 #1747 posture verbatim ("thresholds + hysteresis are the reporter's") and it reuses every existing piece:

- **The sample source:** `getMemoryUsage` (`cmd/workspace-agentd/sysmetrics.go:17-56`) reads `/sys/fs/cgroup/memory.current` / `memory.max` (the pod's own cgroup — the fleet's actual container), falling back to `MemTotal`/`MemAvailable`. cgroup v2 is a documented hard requirement (worklog 371 H4: on v1 hosts the read fails, is logged once at Warn, and the monitor no-ops — the guard inherits the honest degradation: **no sample = no guard = no deferral**; silence heals, `ActivePressure`'s TTL rule).
- **Why cgroup-relative, not the agentd's own RSS:** the fleet's cost is the *pod's* memory (all children + the harness + caches), not any one process's. The agentd's RSS is blind to the 94 children it supervises. `memory.current` of the pod cgroup IS the fleet's footprint — one number, already read, already shipped.
- **The verdict lives in the sample:** `PressureSample` (`pkg/board/rows.go:634-642`) gains `SpawnDefer bool` (and the raw `MemAvailBytes`/`MemLimitBytes` for the note's rendering). agentd computes it with the thresholds below and pushes it on the existing 30s loop (`boardPressureLoop` → `POST /automation/…/resource-pressure` → `ReportResourcePressure` → the in-memory map with the 2m TTL). No new transport, no new endpoint, no new loop — the guard is a field and a consult.

### 5.3 The threshold: a headroom floor that scales

The existing 0.90-enter pressure latch answers "is the pod unhealthy" — it stays as-is (it feeds the informational note and the `WorkspaceConditionMemoryPressure` mirror). The guard answers a different question — "is there room for one more worker" — and needs a different number:

**The admission floor is `min(15% of the cgroup limit, 8 GiB)` of *available* memory, with hysteresis.**

- **8 GiB absolute** — the issue's own suggested threshold ("If below a threshold (e.g., 8GB), defer the spawn"), which against the measured ~400 MiB idle / ~1-2 GiB working footprint per worker is 4-20× one worker's cost: enough headroom that a spawn admitted at the floor cannot itself push the pod over (the guard's whole point — never mint work you cannot host).
- **…but never more than 15% of the limit** — the floor must scale DOWN for small pods, or it inverts from a circuit breaker into a brick: an 8 GiB floor on a 2 GiB workspace pod defers *forever* (total starvation, the failure mode worse than the disease). At 15%: a 2 GiB pod defers below 307 MiB available (≈ one worker — honest); an 8 GiB pod below 1.2 GiB; a 64 GiB pod below 8 GiB (the 15% and the absolute meet at ~53 GiB — every pod at or above the platform's default workspace cap gets exactly the issue's 8 GiB).
- **Hysteresis** (the boardPressureState pattern, `board_pressure.go:30-46`): defer latches when available < floor; clear only when available ≥ floor + 25% of the limit (the 0.90/0.80 gap's shape). A latched guard does not flap on the boundary; a clearing one means real headroom returned, not a freed page cache blip. The 30s push cadence + 2m TTL bound both directions' latency: worst case a spawn waits ~one sample; worst case a freed pod waits ~one sample.
- **Memory only, for v1.** CPU and disk stay in the pressure note but do not gate admission (the incident is memory; CPU saturation slows turns, it does not kill the pod; widening the guard's dimensions is a follow-up with its own evidence bar).

### 5.4 The deferral behavior: loud deferral, quiet story

- **At the mint site:** the consult (`s.admissionDeferred(ctx, workspaceID)`) answers `(deferred, reason)`; deferred → return the quiet no-grant (`"memory_deferred"` alongside today's `"pressured"`/`"capped"`/`"suspended"` class in `ClaimNext`'s switch, `engine.go:85-97`) and — **this is the charter's hard requirement — log it**: one slog Warn per deferral decision at the mint site (`task stayed backlog: memory guard (avail 2.1GiB < floor 8GiB), retry on next drive` — the task/project/workspace and the numbers). The #1747 quiet-gate family was silent by design (reads carried the note); the guard's charter explicitly rejects that here ("silent deferral is a bug") because a deferral is a *scheduling decision the operator must be able to see in the logs* when they ask "why is my board idle".
- **On reads:** the waiting note — `decorateTask`'s backpressure surface (`pause.go:357-379`) already renders the sample summary; the guard's reason renders as `waiting_on: memory_guard` with the numbers when the row's workspace sample carries `SpawnDefer` (the `concurrency_limit` note's exact pattern). The board UI's ready-set hint stays honest: the row is ready, the workspace is not.
- **Retry-later:** no new timer. The reconciler's `dispatchDrive` re-scans every 30s; the event-driven drive pokes on every unblock/terminal transition; the sample refreshes every 30s. When memory frees, the next drive pass mints — FIFO claim order preserved (the row was never claimed, never cooled down, never attempt-burned). The deferral's worst-case staleness is one sweep; its best case is the next poke. **The story's state machine is untouched: no stage, no flag, no overlay — the guard lives entirely in the claim path.**
- **A deferral is never escalated, never terminal.** Unlike attempts exhaustion (→ failed) or the ask-loop orbit (→ pending_input), an unadmittable story just waits. If memory never frees, the operator sees it in board_health's backpressure section and the logs — a resource problem is an operator decision, not a story failure (the D6 rule applied to scheduling: the engine defers, it never executes a judgment about the work's worth).

### 5.5 Why not the alternatives

- **`/proc/meminfo` alone:** the node's free memory, not the pod's — a 128 GiB node with a 2 GiB pod would report 100 GiB available while the pod OOMs. The cgroup limit is the honest container truth; meminfo is only the fallback when cgroup v2 is absent (deployments documented as misconfigured for exactly this class of feature).
- **The agentd's RSS:** blind to the supervised fleet (the 94 children); a supervisor that watches only itself repeats the incident.
- **A pre-spawn check inside the spawner (post-mint):** the wrong side of the mint — it converts "defer" into "spawn failed" (the #2124 failed-fire record + lease-lapse attempt burn), i.e., a rejection with extra steps. The one legitimate post-mint belt stays: the *suspension* freeze's spawn belt in `spawnSync` (never deliver into a suspended workspace) — different problem, different layer, unchanged.
- **The controller's health watchdog as the guard:** it fires after the damage and treats it with the restart that recreates it — the incident's own loop. The guard's job is to keep the watchdog's input (`memory.current` ≈ 0.9+) from ever being reached by board-driven growth.

## 6. Interactions with the existing machinery (the seams, identified)

| Machinery | Interaction | Contract |
|---|---|---|
| **DRR** (`eligibleProjectsSQL` min-vft + `deficit<quantum`; `resetDeficits`) | M2 composes: the workspace predicate in the WHERE, the worker_slots preference as the ORDER BY's leading tier; at-cap ⇒ no project locks ⇒ no deficit advance — fairness state preserved, not distorted | §4.3; claim ORDER (FIFO in `candidateSQL`) untouched (#1747 final ruling) |
| **Lease ladder v3** (0073: nudge → ordinal → verdict; RC1 reclaims; presence due-marks) | untouched by all three. M1 archives only census-clean sessions (no live claim ⇒ no ladder rung can name them); M2/M3 gate *before* the mint so no claim ever ladders because of admission | an in-flight claimant is never archived (census), never re-counted (it already holds the slot) |
| **Event emission** (§4.6 persist-then-publish; board_events idempotency; 0072 bus) | M1 *emits* `session_archive` audit events from the archive write (deterministic engine ids) and publishes `session.status: archived` via the proxy's established path; it never *consumes* the SSE/bus projection as a trigger (§3.1 ruling) | the archive write is the source; the projections are downstream |
| **Spawn machinery** (`newBoardSpawner`: EnsureActive + agentd charter dispatch; A8 degrade; origin marks) | unchanged. The guard sits upstream of the mint (the spawner is never asked to spawn work that was never granted); the release leg (§3.5) is a new sibling verb on the same adapter family, not a spawner change | a spawn that mints is a committed fleet slot (M2 counts it from the mint) |
| **#1966 worker retention** (cap 50, hard delete, 1h grace) | demoted to last-resort: archived rows already exit its candidate listing (`board_worker_retention.go:105-108`); with M1 draining terminally, the retainer's on-create prune should rarely fire — it remains the belt for strays (unclaimed worker sessions, crash windows) | destructive vs reversible stays the split: M1 archive / retention delete |
| **#2124 failed-fire + dead-claim escape** (`spawnFireScan`, `AssigneeDeathSource`, DeadClaimGrace 5m) | untouched. The guard prevents *starvation-driven* spawn churn, which is a failed-fire *cause* the scan currently attributes to the provider; archived sessions answer `SessionRecordGone` provably-dead — the escape's evidence class already handles archived-as-gone correctly (archive ≠ delete: the record exists, marked) | a minted-then-guarded claim cannot exist (guard is pre-mint) |
| **Suspension freeze** (`workspaceSuspended`; the spawnSync belt) | composes: suspension ⇒ quiet no-grant before the guard is even consulted (today's order stands); a suspended workspace's sample goes stale (TTL) and the guard lapses open — correct, the freeze owns that state | one freeze, unchanged |
| **Health watchdog** (controller `ConsecutiveHealthFailures` → restart; `WorkspaceConditionMemoryPressure`) | M3's whole purpose is to keep the watchdog unfired: the 0.90 pressure *condition* still mirrors (visibility), but board-driven growth now stops at the 15%/8 GiB floor | the feedback loop the incident lacked: resource state → admission control |
| **Subscriptions (0071)** | zero code change; the archived-set pull + SSE frame drive the notifier's lazy prune (§3.7) | terminal-entity auto-unsubscribe consumes; M1 produces |
| **`session_metadata`/listings** | archived workers vanish from the default listings (the #1937 `ArchivedVisibility` machinery already renders this); single-id lookups still resolve (history viewable — the #1627 contract) | read-only, by design |
| **Bulk ops** (`board_move_stage_bulk`, delete) | bulk terminal moves fire the same post-commit hook per item (each item is a full `MoveStage`); story deletion keeps its own abort path — deleted rows leave no terminal transition, so their workers archive via the census on their *other* claims, or age out via retention | partial-failure semantics unchanged |

## 7. Failure modes and the safe directions

- **F1 — the archive verb fails (index write, SSE, or release leg):** best-effort at every layer; the stage transition never fails; the sweep re-converges (idempotent verb, deterministic event). Worst case: an unarchived live-but-idle child until the next sweep or pod restart — today's status quo, never worse.
- **F2 — the release leg kills a session with pending work:** structurally impossible: the rpc.md ladder is EOF-first and waits for the in-flight turn (§3.5); the census additionally guarantees no board claim is live. The belt: the transcript persists; attach-on-demand re-spawns if the platform ever needs the session again (unarchive + send).
- **F3 — a wrongly-archived session (census raced an exotic path):** the unarchive verb (the #1627 reversible contract — `SetArchived(…, false)` + `session.status: unarchived`) restores sends instantly; the sweep's census re-runs idempotently and never *re*-archives a session that holds a live claim (the census is the guard on both entry and re-entry).
- **F4 — the cap is misconfigured (0 / negative / absurd):** clamp at use to the default 8 (the `DeadClaimGrace`/`PressureSampleTTL` precedent — "a misconfigured zero must not mint phantom fires"). A too-low cap throttles throughput visibly (waiting_on notes); a too-high cap degrades to M3 + retention — the layers are independently safe.
- **F5 — cgroup v2 absent (the v1-host misconfiguration):** the sample's memory fields read nothing; `SpawnDefer` computes false; the guard is inert (no sample = no gate); the one-time Warn surfaces the deployment gap (memory_pressure.go's warnOnce posture). The cap and archive still hold — only the resource dimension lapses open, exactly like the existing pressure machinery lapses.
- **F6 — the pressure push loop dies (agentd restart, network):** the 2m TTL expires the sample; `ActivePressure` returns nil; the guard opens (silence heals — the #1747 TTL rule). M2/M1 are unaffected. The failure direction is always *open* (spawn), never *stuck-closed* (starvation), because a closed guard is a stalled board and an open one is a memory risk the watchdog still backstops — the asymmetry the incident taught.
- **F7 — API replicas disagree (the in-memory pressure map is per-replica):** the sample map is per-Service-instance today and stays so: a replica without a fresh sample does not gate (open), one with a fresh gated sample gates (closed). Within one sample TTL the board converges to the gated behavior on the replicas that heard; the pod is one, its memory is one, and the claim is arbitrable by Postgres — a transient double-grant at the floor's edge is bounded by the cap (M2) and heals through the ladder. (The bus fan-out of pressure samples is a follow-up if replica skew ever shows; not this design's scope.)

## 8. Born-red pins (the implementation story's contract)

1. **Auto-archive pin:** with the hook severed, a story driven to done leaves its worker session unarchived in the session index and its child live — the pin asserts the index marker (and, for a pi fixture, the bridge's release call) after the terminal transition; the census pin asserts a multi-story session survives its first terminal and archives at its last.
2. **Admission pin:** with the workspace predicate removed, N projects × worker_slots grant 2N concurrent claims in one workspace — the pin asserts the 9th claim quietly no-gants at cap 8 while an 8th from a *different* project under its slots preference still grants (the DRR/preference composition).
3. **Memory-guard pin:** with the consult removed, a pressured-sample workspace mints claims freely — the pin asserts the no-mint at the floor (row stays backlog, attempts unchanged, the Warn logged), and the post-floor clear admits on the next drive (the retry). The "never a rejection" pin: zero `spawn_failed` events, zero attempt increments across a deferral episode.

## 9. Defaults and config surface (one table)

| Knob | Default | Env | Class |
|---|---|---|---|
| `Board.WorkerCap` | 8 | `LLMSAFESPACES_BOARD_WORKERCAP` | platform-deploy (never UI, never per-project — the hard cap) |
| `projects.worker_slots` | 2 (unchanged) | — (project data) | re-purposed: per-project preference tier (soft) |
| `boardPressureMemoryAdmissionFloor` | `min(15% × limit, 8 GiB)` | `LLMSAFESPACES_AGENTD_SPAWN_FLOOR_BYTES` (absolute half; the fraction is code) | agentd reporter-side |
| `boardPressureAdmissionClear` | floor + 25% × limit | — | hysteresis exit |
| pressure enter/exit (pod-health note) | 0.90 / 0.80 (unchanged) | — | unchanged #1747 values |
| `PressureSampleTTL` | 2m (unchanged) | — | unchanged |
| `UserClaimCap` / `GlobalClaimCap` | 8 / 64 (unchanged) | — | unchanged belts |
| #1966 `WorkerSessionCap` / grace | 50 / 1h (unchanged) | — | demoted to last-resort belt |

## 10. Implementation mapping — the story charter vs the code anchors

The implementation story (`tsk-windy-balcony-generates`, one PR, the three mechanisms as one subsystem) verifies against this code:

| Charter sentence | Anchor(s) |
|---|---|
| "archive the worker session (and the reviewer session)" | §3.2 table; `stage.go:116-398` (`moveStageTx` terminal arms), `verdict.go:197-215`, `personaClaimMintTx` (`stage.go:216-241`) — the reviewer's session is the in_review row's `assignee_session` |
| "The board's stage-write already emits events — the archive rides the same seam" | the `nudge` post-commit carrier (`stage.go:399-419`) + `eventWriter` (`events.go:23-114`) — the `archives` arm and the `session_archive` audit event ride both |
| "Sessions that worked multiple stories archive when their LAST story closes" | the live-claim census (§3.2) — one EXISTS query over `tasks`, no new state |
| "a workspace-level cap (the design's default) enforced at the engine's claim path" | `eligibleProjectsSQL` (`engine.go:31-48`) + `TaskStart` lock (`engine.go:207-215`) + `dispatchDrive` scan (`reconciler.go:1853-1862`) |
| "Per-project worker_slots becomes a per-project priority (not a hard cap)" | §4.2 — the count predicate leaves the WHERE, enters the ORDER BY |
| "Below threshold → defer the spawn (the story stays in backlog; the engine retries)" | §5.1 — pre-mint quiet no-grant at `claimOnce`/`TaskStart`/persona/rearm mints; the drive's sweep+poke retry loop (`reconciler.go:1843+`, `pokeDrive`) |
| "The guard logs its decision — silent deferral is a bug" | §5.4 — slog Warn at the mint site + `waiting_on: memory_guard` note via `decorateTask` (`pause.go:357-379`) |
| "Born-red pins for each" | §8 |
| "Full agentd + board suites green" | the seams are options-shaped (`WithSessionArchiver`, sample field, config knob): nil/inert keeps today's semantics byte-identical — the existing suites pin that, the new pins pin the armed behavior |

## 11. What does NOT change

- The stage machine's enumerated transitions, the Done guard, the bounce, rearm, pending_input flag semantics (000050), the verdict core.
- The lease ladder (0073), the presence store, the due-mark lane, RC1-RC5.
- DRR semantics (epic deficit/quantum, FIFO claim order, the #1747 "one place" ruling).
- The #1966 retainer's existence and thresholds (its input set shrinks naturally).
- The subscriptions notifier (0071) — consumer only.
- The suspension freeze, the S8 deposed aborts, the #2124 spawn-death records.
- The user-facing session archive/unarchive contract (#1627: read-only, reversible, history viewable) — the engine becomes one more caller of it, with the census as its safety argument.

## 12. Open questions, settled in-design

| Question | Ruling |
|---|---|
| Archive on `failed` too, or only `done`? | Both — `failed` is terminal for the attempt episode; rearm mints a fresh worker (R9). A re-armed story's *new* worker is a new session; the failed one's context is preserved in the verdict chain + transcript if a human unarchives. |
| Archive the wrap-up reviewer? | Yes — it is a claim on a task row (§7 rows); the same rule. The epic's ack/re-drain mints fresh reviewers per wrap-up round. |
| Count reviewers in the cap? | Yes — claimed in_review rows are fleet members (§4.1); unclaimed (manual-review) rows are not. |
| Does the guard consider CPU/disk? | v1: memory only (§5.3). The note still renders all dimensions; admission gates on memory. |
| Replica skew on the pressure map? | Accepted for v1 (F7); the safe direction is open, the cap still arbitrates, Postgres still serializes claims. Bus fan-out is a follow-up with evidence. |
| Should the archive stop the child on opencode pods? | No-op verb (§3.5) — the single-server harness owns its sessions; the marker suffices. The verb exists so callers need not branch on harness class. |
