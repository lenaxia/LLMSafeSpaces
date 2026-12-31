# Board admission: one controller over a quota hierarchy (owner → workspace → project → epic), weighted fair share

**Status:** design, reviewed (2026-12-29; four review rounds, responses in §13; the owner simplification of 2026-12-30, fail verdicts re-queue to backlog, is §13.7). **Owner decision
2026-12-30:** questions 1-4 and 7-9 DECIDED as proposed. Questions 5 (spend), 6 (cap sizing) and
10 (per-handoff agent cap) are removed together with their scope (§12, §13.6).
No implementation in this PR. Proposed by the cluster-side reviewer at the owner's request for
"an architecturally robust fix, not a bigger number".
**Incident:** v0.44.82, 2026-12-29. Release-blocking story `tsk-insular-teapot-tasks` sat ready
for 40+ min in a new 1-slot project at 0/1 slots, held by the per-user claim cap. The same cap
starved `tsk-valued-echo-blooms` in workspace aacdc929 (1 of 5 project slots used).
**Related:**
- board story `tsk-salted-hurdle-covers` (exempt the verdict bounce from the slot gate, #2720);
  superseded by `tsk-torrid-pulley-types` (owner decision 2026-12-30: a fail verdict re-queues the
  story to backlog instead of bouncing it; §13.7);
- #2636 (`f1d5c8a5f`, the 2026-12-28 census fix, prior art);
- #2625 (OPEN, the session quota's own "flat count" fix, on its own path, §1.7);
- `lenaxia/llmsafespaces-ops-prod` #46/#47 (live user cap 8 → 12, 2026-12-29);
- design 0076 (fleet cap, memory guard);
- design 0079 (provider-429 relay contingency).

**Companions (compose, never contradict):** `design/0067_2026-10-15_task-board.md` (board
semantics of record), `design/0076_2026-12-10_fleet-lifecycle.md` (§4 fleet cap, §5 spawn
admission), the `pkg/board/slots.go` header (the slot-gate ruling of 2026-12-13), the owner's
2026-12-21 quota-eviction ruling (`pkg/board/quota_evict.go:6-12`).
**Code anchors verified against `5d1fa57aa` (origin/main, re-fetched 2026-12-29 for this
revision; main has not moved).**
**Claim grades:**
- **CODE**: verified in-tree, file:line;
- **MEASURED**: observed, with the source named;
- **REVIEWER**: reported by the cluster-side reviewer and not re-checked here;
- **INFERRED**: reasoning, marked as such;
- **UNCONFIRMED**: a mechanism the reviewer cites that this doc could not confirm from code.

> **Numbering note.** "design 0081" is already cited in code and in `spec/tla/` for the
> server-authoritative turn lifecycle (`spec/tla/TurnLifecycle.tla:3`,
> `pkg/agent/opencode/translate.go:1058`, worklogs 1502/1504/1516), but no
> `design/0081_*` file exists on main. To avoid the collision, this doc is numbered **0082**
> (owner decision, 2026-12-29). Its PR was first opened as 0081.

---

## Summary for the owner

- **What went wrong.** Four separate caps decide whether a story may start: project slots,
  workspace fleet (25), per-user (8 at the time, 12 live since ops-prod #46) and instance (64).
  Nothing shares seats out between your workspaces. A freed seat mostly goes straight back to the
  workspace that released it. One workspace held 7 of your 8 seats while a brand-new project in
  it, and a project in another workspace, waited.
- **The fix.** One admission decision, made in one place, over the tree owner → workspace →
  project → epic, under the existing instance cap. Each part of the tree that has ready work gets at least one seat. A freed seat
  goes to whoever is furthest below their fair share. Running workers are never stopped to make
  room; the existing workspace quota eviction stays exactly as you ruled on 12-21.
- **Release-blockers.** `task_start` from the human surface may use one reserved seat above your
  cap. This is now part of the incident fix: with fair share alone, a release-blocker could still
  plausibly wait 30-90 min.
- **Pause** (decided): pause stops the worker's current turn, keeps its session and releases the
  seat at once. Resume puts it back in line through the controller and continues the same
  session. For pi workers this needs a small abort fix first (§4.7).
- **Two hidden bypasses.** Today a parked story can take its seat back with no cap check, when
  its question is answered or when the worker retracts its own wait. Both now go through the
  controller (§1.5, §4.2).
- **A failed review re-queues the story** (your decision, 2026-12-30). A reviewer's fail verdict,
  and a PR closed without merging, put the story back in the backlog, ahead of never-started
  stories in its project. It then starts like any other story, through every cap, so no
  special "continuation" seats or overshoot are needed for it. A story stops after 5 failed
  review rounds and waits for a human (§13.7).
- **The caps stay settings.** The per-owner claim cap stays an operator setting at its live
  value (12), next to the existing workspace, project and instance caps. The controller enforces
  whatever is configured; it does not derive caps. Caps based on spend or CI are out of scope
  (§5).
- **What the incident needs:** S1 (say who holds the seats), S2 (one controller), S3 (fair
  share) and S4a (the human reserve). Everything else can be cut (§11). Your decisions are
  recorded in §12.

---

## 1. Problem

### 1.1 The incident (2026-12-29, v0.44.82)

- **REVIEWER.** `tsk-insular-teapot-tasks` (release-blocking) was ready in backlog for 40+ min in
  a new project with `worker_slots=1` and 0/1 in use, with no backpressure and no cooldown.
- **Cause, CODE + REVIEWER.** The per-user cap `LLMSAFESPACES_BOARD_USERCLAIMCAP`
  (`helm/templates/api-deployment.yaml:260-261`, `api/internal/config/config.go:1143`), checked
  at `pkg/board/engine.go:555-557`.
  - The census `claimCapCensusSQL` (`pkg/board/service.go:1939-1943`) counts every row matching
    `slotOccupancyWhere` (`pkg/board/slots.go:162-165`) in **every** project whose
    `projects.user_id` is the owner.
  - Live at the time: 7 claims in workspace 091fa3f6 plus 1 in aacdc929 = 8/8.
- **Cap values, MEASURED.** The live cap was 8 during the incident. It is **12** since
  `lenaxia/llmsafespaces-ops-prod` #46 ("board.userClaimCap 8 -> 12 … owner decision 2026-12-29")
  and #47 (a duplicate-key fix), both merged. The code and chart default is still 8
  (`pkg/board/board.go:400`, `helm/values.yaml:2252`). §7 says which value each default and
  parity claim refers to.
- **Read edge, CODE.** The only `concurrency_limit` source is `concurrencyWaiting`
  (`pkg/board/pause.go:374-386`). It names the counts (`8 of cap 8, counted across all the
  owner's workspaces`) but not who holds them.
- **Second victim, REVIEWER.** aacdc929's `tsk-valued-echo-blooms` waited at 1 of 5 project slots
  for the same reason.
- **Timing, CODE.** The default `LeaseDuration` is 45 min (`pkg/board/board.go:393`).

### 1.2 Four flat caps, nothing allocating between them

| Cap | Scope | Counted by | Enforced at | Default |
|---|---|---|---|---|
| `projects.worker_slots` | project, story claims | `slotOccupancyWhere` (`slots.go:162`) | `eligibleProjectsSQL` (`engine.go:47-50`), TaskStart (`engine.go:256-259`), `storyClaimGateTx` (`slots.go:193-204`) | 2 (`000036_task_board.up.sql:17`) |
| `WorkerCap` | workspace fleet (stories + reviewers) | `fleetOccupancyWhere` (`slots.go:170-173`) for the gate; a **different** count for the eviction (`quota_evict.go:69-74`, §1.3.4) | `engine.go:51-55`, `engine.go:260-264`; quota eviction (`engine.go:492`) | 25 (`board.go:402`, `:540`) |
| `UserClaimCap` | owner, all workspaces | `claimCapCensusSQL` (`service.go:1939`) | claimOnce (`engine.go:555`), TaskStart pre-flight (`engine.go:220-222`) | 8 in code (`board.go:400`); 12 live |
| `GlobalClaimCap` | instance | same census, second column | same sites | 64 (`board.go:401`) |

Each check is a yes/no against its own count. The project slots across one owner's workspaces
add up to more than the owner cap, so the owner cap is oversubscribed, and **which project gets a
freed seat is decided by drive mechanics**, not by policy. In order of impact:

1. **The event-driven drive returns the seat to the workspace that released it (CODE, the
   dominant effect).**
   - The release sites poke their **own** project: on `→done` (`stage.go:90-91`) and through
     `nudge.pokeProjects` (`stage.go:795-796`), among others.
   - The consumer runs `DriveProject` (`api/internal/app/app.go:2411`). `DriveProject` resolves
     that project's workspace (`engine.go:1082-1085`) and calls `ClaimNext` for **that workspace
     only** (`engine.go:1088`), looping until fairness serves a sibling project or nothing is
     claimable (`engine.go:1087-1101`).
   - So the freed seat is re-taken inside the releasing workspace within milliseconds. Another
     workspace only competes on the 30 s sweep, after the seat is already gone.
   - There are **13** non-test `pokeDrive` call sites (`depose.go:290`, `engine.go:318`, `:591`,
     `pause.go:110`, `plan.go:247`, `rearm.go:88`, `reconciler.go:2917`, `service.go:1395`,
     `:1544`, `:1883`, `stage.go:91`, `:796`, `verdict.go:214`). All are project-keyed.
2. **The sweep visits workspaces in an unspecified order (CODE).**
   - `dispatchDrive` (`pkg/board/reconciler.go:2352`) lists workspaces with
     `SELECT DISTINCT p.target_workspace_id` and no `ORDER BY` (`reconciler.go:2367`).
   - It then claims up to `maxClaimsPerSweep = 64` (`reconciler.go:2411`) workspace by workspace.
   - **INFERRED:** the planner's order tends to stay the same from sweep to sweep.
   - This affects only the sweep, which is the backstop. Item 1 decides most handoffs.
3. **Within a workspace (CODE).**
   - Projects are ordered by their epics' minimum `vft` (`engine.go:63-69`), which is the epic DRR.
   - Stories are FIFO by `created_at` (`engine.go:92`; "CLAIM ORDER LIVES HERE — THE ONE PLACE
     (#1747 final ruling) … No priority field", `engine.go:74-79`).
4. **No priority and no reserve exist.** The manual lever `task_start` is refused at the user cap
   with a 409: `GuardConcurrency` (`engine.go:220-222`), mapped to `StatusConflict` by the default
   arm of `api/internal/handlers/board_automation.go:350-357`.

### 1.3 Races and bugs in today's checks (CODE)

1. **The owner cap is not atomic across workspaces.**
   - claimOnce takes only the **workspace** advisory lock (`engine.go:462-465`, `:478`) before
     reading the owner census (`engine.go:538`).
   - Two drives for two workspaces of the same owner can both read 7/8 and both mint, which gives
     9/8.
   - **This happens in practice.** The API runs 2 replicas (`helm/values.yaml:29`). Each replica
     runs its own sweep and its own event-driven drive, and the reconciler arbitrates multiple
     replicas "without leader election" (`reconciler.go:3222`).
2. **TaskStart's owner-cap check is unlocked, even within one workspace.**
   - The census at `engine.go:220` runs before `Begin` (`engine.go:231`) and before the workspace
     lock (`engine.go:241`).
   - The under-lock re-check (`engine.go:252-265`) covers only the fleet and project predicates,
     **not** the owner or instance caps.
   - A concurrent claimOnce in the *same* workspace can take the last owner seat between the
     check and the mint.
3. **The census comment is false.** It claims the census "can briefly exceed the cap, never grow
   past it through admission" (`service.go:1937-1938`). Items 1 and 2 are admission paths that
   grow it past the cap.
4. **The quota eviction runs before the owner-cap gate and on a different count.**
   - In claimOnce the eviction (`engine.go:492`) runs before `eligibleProjectsSQL` (`:498`), spawn
     admission (`:542`), suspension (`:552`) and the owner/instance gate (`:555`). So it can evict
     a worker and then return `capped`, `memory_deferred` or `suspended` without minting. A worker
     is evicted and nothing takes its place.
   - Its census (`quota_evict.go:69-74`) counts every row with a `claim_token` in
     in_progress/in_review. It has **no** lease-liveness term and **no** `pending_input` term,
     unlike the gate's `fleetOccupancyWhere` (`slots.go:170-173`).
   - So with 20 live claims plus 5 parked or lapsed ones, the eviction sees 25 ≥ 25 and evicts a
     live worker, although the gate sees 20 < 25.
5. **The eviction write can deadlock against the gated mints.**
   - The eviction `UPDATE` (`quota_evict.go:95-104`) is a blocking row write taken **while
     holding** the workspace advisory lock. The victim select (`quota_evict.go:43-52`) has no
     `FOR UPDATE … SKIP LOCKED`.
   - `storyClaimGateTx` callers (bounce, pending exit, drift re-entry) hold their task row
     **first** and then take the same advisory lock (`slots.go:145-147`). The victim set includes
     in_review rows with a reviewer claim (`quota_evict.go:48`), which is exactly the row a bounce
     holds.
   - Cycle: claimOnce holds the advisory lock and waits on the row; the bounce holds the row and
     waits on the advisory lock. PostgreSQL resolves this with SQLSTATE 40P01, aborting one side.
   - So the `slots.go:142-147` claim that "advisory holders never BLOCK on rows" is false for the
     eviction.
   - **Since the owner simplification (§13.7)** the fail verdict and the drift re-entry no longer
     call `storyClaimGateTx`: they re-queue to backlog and take no advisory lock. The manager
     bounce (a drag or a token-less `board_move_stage`) and the pending exit still do, so the
     cycle remains for them; §4.6's `SKIP LOCKED` rule still closes it.

### 1.4 The verdict bounce (same family)

> **Superseded by the owner simplification (2026-12-30, `tsk-torrid-pulley-types`, §13.7).** A
> fail verdict now ends the reviewer's claim and re-queues the story **to backlog**
> (`pkg/board/requeue.go`). It mints nothing, so there is no gate to refuse it and nothing to
> exempt; #2720's slot-gate exemption is removed. The next claim is an ordinary backlog claim
> (M1/M2) through every gate. The bullets below record the state at `5d1fa57aa`/`cdc88597e`.

- A reviewer's fail verdict (in_review → in_progress, `pkg/board/stage.go:494-557`) mints a story
  claim through `storyClaimGateTx` (`stage.go:529-537`).
- In a full project it is refused loudly with `GuardBackpressure` ("the bounce re-claim refuses
  until a story completes"). The reviewer retries, the retries count as strikes, and reviewers
  loop.
- `tsk-salted-hurdle-covers` exempts the bounce from the slot gate.
- The owner cap already exempts it (`service.go:1931-1934`: "A bounce continues a story that was
  already admitted"). The slot gate does not, so the two caps disagree about the same mint.
- **CODE:** there is no bounce-count or review-round cap anywhere in `pkg/board`, so nothing
  bounds how many times one story can come back this way (§4.2). *(Closed by §13.7: a per-story
  review-round cap, `EngineConfig.ReviewRoundCap`, default 5; the round that reaches it lands
  the story `failed` with `pending_origin='escalated'`, "review-round cap reached".)*

### 1.5 A paused in_progress row keeps its seat and its lease (VERIFIED)

- **VERIFIED, MEASURED** (live, cluster-side reviewer, 2026-12-29 13:11 PT).
  `tsk-mild-signal-types` and `tsk-valued-scroll-notices` were paused, still held live leases
  (to 13:55 PT), kept heartbeating, and kept their seats.
- **PINNED: the leases came from a pause race, not from a paused row being renewed.** Each row
  was renewed by RC1's **event-wait hold** a few seconds *before* it was paused, and the fresh
  45 min lease then held the seat while the row sat paused, because occupancy has no pause term
  (next bullet). See "The renewer, pinned" below the table.
- **CODE, occupancy.** `slotOccupancyWhere` (`slots.go:162-165`) has no `paused` term, and neither
  do `fleetOccupancyWhere` (`slots.go:170-173`) nor the owner census.
- **CODE, the stated contract.** Pause says "LAPSE, not freeze": "a paused row takes NO nudge
  and NO renewal … A long pause lapses naturally at its next expiry sweep" (`pause.go:14-20`).
  - The ladder honours this: in rc1Reclaims, `ladderLapseReason` routes a paused victim straight
    to the reclaim write (`reconciler.go:1078-1092`, `:3274-3282`).
  - Pause does **not** clear `pending_input`: `PauseTask` writes only `paused=true`
    (`pause.go:57`).
- **CODE, the full writer table.** Several lease writers run outside or before that skip, and
  some are not lease *renewals* at all but **seat acquisitions** out of a park. RC1's victims are
  lapsed in_progress rows (`reconciler.go:869-870`). Confirmed by the second re-review: the skip
  precedes rows 5 and 6, and row 6 renews at most once.

| # | Writer | Pause term? | Reachable by a paused row? | Event it leaves |
|---|---|---|---|---|
| 1 | Suspension freeze `freezeLeaseSQL` (`reconciler.go:911-922`, SQL `suspend.go:118-121`) | **none** | **yes**, in a suspended workspace: a full lease on every lapse, indefinitely | none (silent; S4 projection only) |
| 2 | Channel-down freeze, reconciler (`reconciler.go:964-972`) | `AND NOT paused` (task flag only) | no for a task pause; **yes** for an epic or project pause | `presence_freeze` (`reconciler.go:987`) |
| 3 | **Lane-1 watchdog `freezeWorkspaceClaims`** (`api/internal/app/board_presence_watchdog.go:262-265`) | `AND NOT paused` (task flag only) | no for a task pause; **yes** for an epic or project pause | `presence_freeze` (`board_presence_watchdog.go:275`) |
| 4 | Pressure hold `applyPressureHold` (`reconciler.go:1014`, write `pressure_hold.go:113-120`) | **none** | **yes**, while the workspace's board backpressure state is held: on every lapse, indefinitely | `pressure_hold` (`pressure_hold.go:127-129`) |
| 5 | **Event-wait hold `applyEventWaitHold`: the pinned live writer** (call `reconciler.go:1030`; write `freezeLeaseSQL` at `event_wait_hold.go:187`, a full `LeaseDuration` of 45 min; bounded per wait by `EventWaitMax`, `board.go:372-384`, `EventWaitMaxDefault` via `event_wait_hold.go:119-124`) | decision-time only: `event_wait_hold.go:176` skips a victim when `ladderLapseReason(v) != ""`, and `ladderLapseReason` returns `PausedLapse` for the scan-time effective pause (`reconciler.go:831`, `:3274-3277`). **The write (`freezeLeaseSQL`) has no pause term** | **not by code while paused** (below); **yes in the pause race**: an unpaused row renewed at the sweep instant and paused seconds later keeps a fresh 45 min lease and its seat | `event_wait_hold`, id `reconciler:eventwaithold:<task>:<episode>` (`event_wait_hold.go:105-106`, `:194-196`) |
| 6 | Ladder arms: renew `applyRenewTx` (`reconciler.go:1205`, write `:3321-3328`); R4 deferral and the busy belt `applyLadderDeferTx` (only caller `reconciler.go:1288`, write `ladder_v3.go:833-836`); nudge stamp (`reconciler.go:3422`, write `:3543-3546`) | none in the SQL | no: decided after the `reconciler.go:1078` skip | — |
| 7 | Heartbeat response arm (`stage.go:1353-1365`) | none | **at most once**: needs `nudge_id IS NOT NULL`, which on a paused row is only a pre-pause sentinel, and a renewing response clears it | — |
| 8 | **Pending-coupling resume** (stage query `reconciler.go:2461-2463`, stage write `:2535-2538`; resume query `:2572-2574`, resume write `:2649-2652`) | **none** | **yes, repeatedly.** A paused worker that asks a question is staged `pending_input` (the seat frees, `slots.go:36-42`); when the ask resolves, the resume **re-arms the lease and re-occupies the seat**. Pause leaves `pending_input` alone, so this repeats every ask cycle, bounded only by `AskEpisodeCap` (`board.go:70-78`) | `resume`, id `reconciler:resume:<id>` (`reconciler.go:2659`) |
| 9 | **Worker retraction** (case `stage.go:606-654`, write `:636-643`; eligibility `retractionEligible`, `stage.go:212-230`) | **none** | **yes**: the setter (agent surface, live token) clears its own flag; the write re-arms the lease and re-occupies the seat | `pending_input_flag` with `retracted=true` (`stage.go:650-651`) |
| — | Spawn stamp (`stamp.go:203-205`) | none | mint-time only | — |

- **Rows 8 and 9 are ungated seat acquisitions, not just renewals.** A park frees the seat
  (`slots.go:36-42`; the `NOT pending_input` terms at `slots.go:165`, `:173`). Both exits
  re-occupy it with **no** project, owner or fleet check. They bypass every cap today, paused or
  not. §3 lists them as mint sites M7 and M8, and §4.2/§4.7 route them through `Admit`.
- **The renewer, pinned** (cluster side, read-only: Loki logs of the old API pod plus saved
  13:12 PT reads). **Confidence: pinned by log timing; the event rows were not read.**
  - **Both rows had `wait_on='event'`:** `tsk-valued-scroll-notices` since 11:12:30 PT
    (`ci_green(2668)`), `tsk-mild-signal-types` since 13:07:44 PT (`ci_green(2713)`).
  - **Timeline** (PT, 2026-12-29):

| Time | Event |
|---|---|
| 13:10:11.26 | `valued` renewed to 13:55:11.26 at the RC1 sweep instant (sweep reported reclaims=1, resumes=0). It was **not yet paused** |
| 13:10:32.7 | the orchestrator paused `valued` |
| 13:10:35.8 | `mild` was resumed. The resume turn ended, and the due-mark (`due_mark.go:162-170`, guarded by `NOT t.paused` at `:168`) set its lease to `now()` |
| 13:10:41.26 | `mild` renewed to 13:55:41.26 at the RC1 sweep, **while unpaused** |
| 13:10:44.0 | `mild` re-paused |

  - **Ruled out:**
    - row 1, suspension freeze (pod Running);
    - rows 2-3, `presence_freeze` (agentd up; the watchdog is a separate goroutine, and the renewals
      match the sweep to the sub-second);
    - row 4, pressure hold (no pressure posts; `pressure:null`);
    - row 6, the ladder (event-wait victims leave the set before the ladder);
    - row 8, the coupling (resumes=0).
  - **To confirm from the rows**, a user-auth `GET /api/v1/me/tasks/:id/events`
    (`api/internal/server/router.go:2692`, `:2695`) for both tasks should show `event_wait_hold`
    at 21:10:11Z and 21:10:41Z.
  - **MF-A reconciled.** The first revision named rows 8 and 9 (the coupling resume and the worker
    retraction) as the leading candidates. **They were not the live renewer here.** They are
    still real ungated seat acquisitions (§1.5 table, §3 M7/M8), and the MF-A fixes stay.
  - **Observability gap (REVIEWER).** VictoriaMetrics does not scrape the API, so
    `board_lease_renewals_total` (`ladder_metrics.go:22`) was not observable and the pin had to
    come from logs.
    - The chart does ship an API ServiceMonitor (`helm/templates/servicemonitor.yaml:1-6`,
      gated on `monitoring.enabled` and `monitoring.serviceMonitors.enabled`,
      `helm/values.yaml:1881-1885`).
    - Why it is not scraped live (values off in ops-prod, or the VictoriaMetrics operator not
      converting ServiceMonitors) is not determined here.
    - S1 closes it (§11).
- **The event-wait hold and paused rows: what the code does, and the latent risk.**
  - **Per code, a row that is paused at scan time is not renewed by the hold.**
    - RC1 locks its victims `FOR UPDATE OF t SKIP LOCKED` (`reconciler.go:869-871`). That locks
      **only the task row**, so:
      - a **task-level** pause cannot land between the scan and the write (`PauseTask`'s
        `UPDATE` waits on the row lock);
      - a **project- or epic-level** pause **can** land in that window, since its `UPDATE` hits
        `projects`/`epics`, which are not locked (should-fix 5). The hold can then renew such a
        row once, at that sweep.
    - The scan-time effective pause routes the victim to the reclaim through
      `ladderLapseReason` (`event_wait_hold.go:176`).
    - So "a paused in_progress row with an active event-wait is renewed every 45 min for up to
      24 h" is **not reachable per code for a task-level pause**. For a project or epic pause it
      is reachable at most once per pause, in the race window; the next sweep sees the pause.
      The doc records the narrowed disagreement.
  - **The rule still does not hold at write time.** `freezeLeaseSQL` (`suspend.go:118-121`) has no
    pause term. It is shared by:
    - the suspension freeze (`reconciler.go:922`, row 1: **no** decision-time pause check, so a
      paused row in a suspended workspace **is** renewed indefinitely);
    - the pressure hold (`pressure_hold.go:120`, row 4: same);
    - the event-wait hold (`event_wait_hold.go:187`, row 5: decision-time check only);
    - the in_review persona freeze (`reconciler.go:2015`, whose lapse scan "ran UNLOCKED",
      `reconciler.go:2011-2013`).
  - **S2b fixes this so the design rule holds:** the in_progress callers' SQL gains the
    effective-pause and `queued` terms, and every caller gains them in its decision, as for every
    other in_progress ∧ claim_token writer (§4.7). That also closes #2100-R3 for rows 1 and 4.
    - `freezeLeaseSQL` is **split** (should-fix 4) so the in_review persona freeze stays
      unchanged (§4.7).
  - **The pause race itself is closed by §4.7**, not by any renewal guard. Under pause = suspend,
    a pause releases the seat at once whatever lease the row holds, so a renewal that lands just
    before a pause no longer keeps a paused row's seat.
- **The design's answer** (§4.7) covers both the pinned race and the latent paths:
  - every in_progress ∧ claim_token writer (renewals including `freezeLeaseSQL` and all four of
    its callers, **and** the two park exits) gains the
    **effective-pause** term the reconciler already computes (`t.paused OR p.paused OR
    e.status='paused'`, `reconciler.go:831`; the same predicate as `effectivePausedTx`,
    `stage.go:1530-1542`) and the `queued` term;
  - rows 8 and 9 go through `Admit`;
  - a paused row releases its seat at once.

### 1.6 `waiting_on` names only the first reason

- **CODE.** `taskWaitingGate` (`pause.go:418-444`) returns the first structural gate that
  matches (project inactive or paused, then the epic gates including `epic_draft`, then the
  cooldowns). `decorateTask` (`pause.go:479-490`) then sets **one** cap code.
- A story in a draft epic, in a full project, under an owner at cap shows only `epic_draft`. The
  draft-epic gate is separate and intended; the problem is the read edge hiding the other
  reasons.
- **CODE.** There is no `project_slots` waiting code at all. A ready story in a full project
  reads with an empty `waiting_on` unless an owner or fleet cap also binds (`pause.go:483-490`).

### 1.7 Prior art in the same class

- **#2636 (`f1d5c8a5f`, 2026-12-28).** The 12-27/28 aacdc929 stall: the pre-#2636 census counted
  every `stage='in_progress'` row, including `pending_input` parks that RC1 never reclaims, so
  parks held 4 of 8 seats forever (`service.go:1920-1929`). Fixed by counting live claims only,
  and `waiting_on` now names the real structural gate.
  - **Same class:** a flat count that does not model what actually occupies capacity.
  - Today's incident is the next layer: the count is right, but nothing allocates the seats.
- **#2625 (OPEN). Not covered by this design; it lands on its own path.**
  - `CountTopLevelSessions` counts top-level `session_index` rows **per workspace**
    (`WHERE workspace_id = $1 AND parent_session_id IS NULL …`,
    `api/internal/services/database/database.go:1169-1179`), not per user.
  - Parent-less board workers therefore fill a workspace's top-level session quota. #2625 adds a
    `NOT EXISTS (session_origins … origin IN ('worker','routine','workflow'))` exclusion.
  - It is the same class of mistake (a flat count blind to what it is counting). This design
    takes nothing from it.

---

## 2. Goals and non-goals

**Goals**

- **G1.** One admission decision point that every story-claim mint site calls. **One census**,
  shared by the gate, the eviction, the panel and the read edge, and one lock scope.
- **G2.** No starvation under the fairness the implementation actually provides (§8.1). A story
  that stays eligible is eventually admitted, provided every held seat eventually releases.
- **G3.** Freed seats are handed off by policy (furthest below share), not by drive mechanics.
- **G4.** Every refusal names the binding level and the holders.
- **G5.** Behaviour-compatible defaults, plus a flag whose `legacy` value is today's behaviour,
  byte for byte (§7).

**Non-goals**

- **No new preemption.** A running worker is never stopped to make room.
  - The owner's 2026-12-21 workspace quota eviction (`quota_evict.go:6-12`: "dispatch NEVER
    blocked — at the cap the dispatch EVICTS the oldest surplus worker") is **preserved**.
  - It moves to run only after the admission decision, on the single census (§4.7).
- **No change to `worker_slots`' meaning.** It stays the project's hard dial on story claims
  (`slots.go:14-20`). It becomes one level of the tree, and its value is the project's default
  weight.
- **No new cross-workspace features.** No new visibility, adoption or org quota.
- No change to spawn admission or the memory guard's verdicts (`pkg/board/admission.go`). The
  controller consults the cached verdict (§4.6).

---

## 3. Current state: claim-mint sites (CODE)

| # | Site | Mint | Gates today | Class under this design |
|---|---|---|---|---|
| M1 | `claimOnce` (drive, every re-arm wave) | `engine.go:644-661` | fleet + project (`engine.go:39-70`), spawn admission (`:542`), suspension (`:552`), owner/instance (`:555`) | `admitted` |
| M2 | `TaskStart` (manual) | `engine.go:369` | owner/instance pre-flight, unlocked (`:220`); fleet + project under lock (`:252-265`) | `admitted`; `reserve` from the human surface at cap |
| M3 | `exitPendingReclaim` (pending_input human exit → in_progress) | `stage.go:1149-1182` | spawn admission (`stage.go:678`), project gate (`:686`); owner cap **not** consulted (`service.go:1931`) | `admitted` (re-admission); `reserve` from the human surface at cap |
| M4 | *(removed, §13.7)* fail verdict: was `bounceTx` (in_review → in_progress) | none: `verdictRequeueTx` (`requeue.go:88`) ends the reviewer claim and re-queues to backlog, minting nothing | n/a (nothing to gate) | **not a mint site.** The next claim is M1/M2, `admitted`; implementer affinity is a preference, never a wait |
| M5 | *(removed, §13.7)* `rc2Drift` closed-unmerged re-entry: was in_review → in_progress | none: `requeueStoryTx` (`reconciler.go:3005`) re-queues to backlog the same way | n/a | **not a mint site.** As M4 |
| M6 | **new:** resume of a paused claimed row | `ResumeTask`/project/epic resume (`pause.go:86`, `:131`) | none today (the lease just continues) | `admitted` (re-admission); denied ⇒ queued, session kept (§4.7) |
| M7 | **new:** pending-coupling resume (worker-origin ask resolved; §1.5 row 8) | `reconciler.go:2649-2652` | **none**: re-arms the lease and re-occupies the seat a park freed | `continuation`, accounted, never refused (§4.2) |
| M8 | **new:** worker retraction of its own flag (§1.5 row 9) | `stage.go:636-643` (case `:606`, eligibility `:212-230`) | **none** | `admitted` (re-admission), count caps only; denied ⇒ queued, with a non-retryable "end your turn" and the pause-mode abort (§4.2) |
| R1 | `personaClaimMintTx` (reviewer at review entry, wrap-up) | `persona.go:359-389` | spawn admission only (`persona.go:368`) | unchanged: fleet member, not a story seat |
| R2 | `rc1PersonaClaims` re-arm | `reconciler.go:1959` | spawn admission | unchanged |

- **Lapse renewals re-occupy a seat too.** RC1's victims are rows whose lease already lapsed
  (`reconciler.go:869-870`), and a lapsed lease does not occupy (`slots.go:43-47`). So every
  renewal of a victim re-occupies a seat the lapse had freed, for at most one sweep interval:
  the suspension freeze, the pressure hold, the **event-wait hold** (the pinned live writer,
  §1.5) and the ladder arms.
  - These are **extensions of an admitted claim**, not new admissions. They keep the row's class,
    count in the census, and are not routed through `Admit`.
  - They do get the effective-pause and `queued` terms (§4.7), so none can extend a paused or
    queued row's seat.
- The `slots.go:113-140` enforcement list (sites 1-5) matched M1-M5. **Since §13.7** sites 4-5
  are no longer fail-verdict or drift mints: site 4 is only the **manager-surface bounce** (a drag
  or a token-less `board_move_stage` in_review → in_progress, `stage.go:498`), which stays gated
  and refuses loudly to its live caller; under this design it is an `admitted` mint (a
  re-admission, like M3). Site 5 mints nothing. **M7 and M8 are not on
  it:** they were never recognised as mint sites, because they re-occupy a seat without minting
  a token. They are seat acquisitions all the same (§1.5).
- Reviewer mints count only toward the workspace fleet (`slots.go:24-35`, `:137-140`), and that
  stays true.

**Seat-release sites** (where a handoff must be triggered):

- terminal (done/failed);
- the forward exit in_progress → in_review (the implementer's claim ends, `slots.go:28-31`);
- the RC1 lapse reclaim (`reconciler.go:808`);
- the pending_input park (`slots.go:36-42`);
- the phantom reap (`slots.go:73-84`);
- the quota eviction (`quota_evict.go:96-104`);
- adoption force-clear (design 0078 C2);
- the requeue (fail verdict, drift re-entry; §13.7): it ends the reviewer's claim (a fleet seat)
  and makes a story ready, so it pokes the drive (`requeue.go`, `pokeProjects`);
- **new:** pause (§4.7).

Today 13 call sites feed `pokeDrive(projectID)` (`engine.go:1113-1121`; list in §1.2). The drive
queue is project-keyed.

**Ownership pin, CODE.** `engine.go` and `reconciler.go` must not contain `user_id`
(`pkg/board/service_kill_test.go:527-533`, "ownership-agnostic by construction"). The owner-keyed
census lives in `service.go` (`inFlightCountsForProject`, `service.go:1961`). The controller keeps
that split (§4.4.5).

**Ownership model, CODE.** At project creation, the target workspace must belong to the project
owner (`service.go:688-696`, `workspaces.user_id == actor.UserID`). Adoption (design 0078) keeps
that rule. So the board's ownership is a tree: owner → workspace → project → epic.

---

## 4. Design

### 4.1 The tree and its capacities

```
instance          capacity C_I  = GlobalClaimCap (64), the existing global cap (configured)
└─ owner          capacity C_O  = UserClaimCap, the configured per-owner claim cap (12 live)
   └─ workspace   story seats: share of C_O; physical gates: WorkerCap fleet (with eviction),
   │              spawn admission, suspension
      └─ project  capacity C_P  = worker_slots (unchanged)
         └─ epic  existing DRR (deficit < quantum, min vft): unchanged
            └─ story  FIFO (engine.go:92), except queued resumes first (§4.7) and re-queued
                      stories ahead of never-started ones (§13.7; an ordering key, not a priority)
```

- **Key.** The owner is `projects.user_id`, the board owner (R7), never `workspaces.org_id`
  (§6.5).
- **The workspace fleet cap is not an eligibility bar.** `WorkerCap` counts reviewers too
  (`fleetOccupancyWhere`), and the owner's 2026-12-21 ruling makes a full fleet **evict, never
  block** (`quota_evict.go:6-12`).
  - So `pick` treats a full-fleet workspace as eligible.
  - When `pick` chooses it, the mint first evicts the oldest surplus worker, exactly as claimOnce
    does today, but **after** the admission decision (§4.7, closing §1.3.4).
  - Story-seat fair share divides `C_O` among workspaces. The fleet cap bounds the workspace's
    total pods, not its story share.
- **Physical gates** (spawn admission, suspension, project cooldown) are eligibility terms. They
  bind every class that spawns or delivers (M7, the one continuation, does neither; §4.2).
- **The epic level reuses the existing DRR unchanged** (`DRRQuantum`, `board.go:237-239`;
  counters `engine.go:680-684`; rollovers `engine.go:733-760`).
  - Epic DRR measures **throughput** (claims served), which is right for ordering sibling epics
    inside one project, where seats are already decided.
  - The upper levels need **concurrency** fairness (seats held now). Their shares are therefore
    computed from the live census at each decision, not from counters. Nothing drifts, and no
    rollover resets are needed.

**Weights.**

- workspace: default 1;
- project: default `worker_slots`;
- epic: unchanged (`quantum`).

Weights other than the defaults need limits-as-data (S5b). S3 works with the defaults alone.

### 4.2 Seat classes

Each story claim carries one class in a new column `tasks.claim_admission`.

| Class | Minted by | Gated by count caps? | Gated by physical gates? | Counts toward `in_use`? |
|---|---|---|---|---|
| `admitted` | M1, M2, M3, M6, M8, the manager bounce (§3); a re-queued story's next claim is an ordinary M1/M2 | yes | yes | yes |
| `continuation` | M7 (coupling resume) **only** (§13.7: M4/M5 left the class) | **no** (accounting-only, below) | n/a (it spawns and delivers nothing) | yes |
| `reserve` | M2 and M3 when a human acted, with the owner level full (§4.5) | against the reserve only | yes | yes |
| `queued` | M6 or M8 when re-admission is denied (§4.7) | n/a: holds **no** seat | n/a | **no** |

- **`NULL` means `admitted`.** Rows minted by binaries older than this change, or by a writer the
  migration missed, count as admitted: the safe direction.
- A lint lists every writer of `claim_token` and fails if one does not also set
  `claim_admission`, the same shape as #2577's `txacquire` lint (`797c92674`). It also fails any
  `UPDATE … WHERE stage='in_progress' … claim_token …` that lacks the effective-pause and
  `queued` terms (§4.7). S2 ships it.

**The requeue (formerly M4/M5; owner simplification 2026-12-30, §13.7).**

A reviewer's fail verdict and RC2's closed-unmerged drift re-entry no longer return the story to
in_progress. Both **re-queue it to backlog** (`pkg/board/requeue.go`, `requeueStoryTx`):

- **Nothing is minted.** The reviewer's claim ends in the verdict's own transaction (the drift
  arm deposes it). So there is no gate to refuse, nothing to exempt, and no overshoot. #2720's
  slot-gate exemption is removed. A refused verdict still costs no strike, and the verdict tool
  still tells the reviewer why a transition was refused (`verdict_refusal.go`).
- **The next claim is an ordinary backlog claim** (M1 through the drive, or M2), class
  `admitted`, through every count cap and physical gate: project slots, owner and instance caps,
  the fleet (with the 12-21 eviction), spawn admission, suspension. It goes through `Admit` like
  any backlog story and gets **no reserve unless a human acts** (a human `task_start`, §4.5).
- **Ordering, not priority.** `candidateSQL` (`engine.go:91-101`) orders the project's ready set
  by `(requeued_at IS NULL), COALESCE(requeued_at, created_at), id`: re-queued stories first,
  FIFO among them, then never-started stories in creation order. It is an ordering key inside
  one project's candidate selection, set only by the engine. It is **not** a priority field, and
  #1747 / §12 item 7 stand. Cross-project fair share (`pick`, §4.4.2) is unchanged; a requeue
  never moves a project ahead of another.
- **The loop is bounded by a per-story review-round cap** (`EngineConfig.ReviewRoundCap`, helm
  `board.reviewRoundCap`, default 5). Each requeue increments `tasks.review_rounds`. The fail
  verdict (or drift re-entry) that reaches the cap lands the story `failed` with
  `pending_origin='escalated'` and an `escalate` event saying "review-round cap reached",
  instead of re-queuing. `rearm` resets the count. The cap is also why the ordering cannot
  starve never-started stories (`spec/tla/RequeueFairness.tla` checks both directions).
- **Accounting.** A requeue is not a failure: `failure_count` and the #1813 overlay are
  untouched. Its next claim consumes **no attempt** (`claim_incremented_attempts=false`), so a
  review round is attempts-neutral, as the bounce was. The review-round cap, not the attempts
  cap, bounds review loops.
- **Implementer affinity is a preference, never a wait.** The row keeps `implementer_session`.
  The next claim resumes that session (stamped in the mint and re-dispatched with the verdict
  chain, latest fail findings first) unless it is provably gone: death mark, archive marker,
  tombstone (the #1966 retainer's reap) or the live-truth seam reporting it gone. Otherwise, or
  if the re-dispatch fails, the claim spawns fresh, the normal path. This **replaces the
  dead-implementer fallback** (`stage.go:538-553` at `cdc88597e`), which is deleted: a fresh
  spawn is no longer a special case.
- **The implementer is idle before its seat is handed on.** If the implementer's turn is still
  running when the fail verdict lands (positive mid-turn evidence), the verdict applies the
  pause-mode abort (abort, then HALT; on pi the drained steering is not re-queued) before the
  row moves to backlog, so no worker runs unseated.

**Continuations: M7 only.**

*Why ungated.*
- **M7 (the coupling resume) is the one continuation.** It mirrors a harness
  fact: a human answered the worker's question, and the worker's turn proceeds **whatever the
  board decides**. Refusing it would not stop the worker; it would only make the board stop
  counting a running worker, the same undercount as a paused-but-running worker (§4.7). So M7 is
  **accounted, never refused**:
  - it takes the seat back in the census;
  - it never waits (it cannot);
  - **its bound is per claim, not concurrent (should-fix 1).**
    - `AskEpisodeCap` (default **3**, `AskEpisodeCapDefault`, `presence.go:103`; config
      `board.go:70-78`) counts ask-resolution cycles **per session** and resets with each new
      session.
    - It is enforced only when the ask-episode seam returns a count for the session
      (`askEpisodeBudgetExhausted`, `reconciler.go:2687-2697`: no seam or no presence row ⇒ not
      exhausted). Whether pi publishes `ask_episodes` is **UNCONFIRMED**.
    - So it bounds how often one claim loops, not how many M7 resumes land at once.
  - **The real concurrent overshoot is P:** the number of coupling parks that are answered while
    their level is at cap. P is unbounded by count but **human-paced**, since each one is a human
    answering a question.
  - **Made visible:** gauge `llmsafespaces_board_coupling_parks{owner}` (parks that would come
    back as M7) and counter `continuation_overshoot_total{level}`.

  The alternative, coupling parks keeping their seat (amending `slots.go:36-42` ruling (a) for
  worker-origin asks), is owner decision 9.

*The bounds.* With M4/M5 gone there is no continuation that waits, so the former rules 1-3
(physical gates for continuations, `continuation_pending_at`, the dead-implementer fallback, one
`continuation_credit` per admission) are deleted. What remains of rule 4 is the bound per level:

4. **The aggregate bound, per level.** Every admission gates on `in_use < cap` over all classes
   (§4.4.4), so the only seats above a cap are the reserve and M7:

| Level | Worst case of `in_use` (all classes) | Why |
|---|---|---|
| project | `worker_slots` (M7's P reported separately) | no class mints past the dial; the former `2 · worker_slots` existed only to let a bounce land in a full project |
| owner | `C_O + reserve + P` (live: 12 + 1 + P = **13 + P**) | the reserve is the human seat (§4.5); P is M7 |
| instance | `C_I + P` | the existing global cap |
| workspace fleet | **no slack** | the fleet is a physical cap. Every mint at a full fleet triggers the 12-21 eviction (§4.7), and the sweep's surplus eviction counts M7 (MF-D) |

   - **The reserve counts inside the owner bound:** it is the `reserve` term.
   - Overshoot only drains: nothing new is admitted at a level until `in_use < cap` again.
   - M7 counts in `in_use`. A coupling resume above a cap is recorded
     (`continuation_overshoot_total{level}`).
   - **M7 at a full fleet** takes the seat anyway (it cannot wait). `rcQuotaEvictions` then
     evicts the oldest seat-holding worker on its next pass, about one sweep (30 s) later, per the
     12-21 ruling. That worker is usually unrelated to the parked story. This is stated, not
     avoided.

*Why M5, M7 and M8 are not simpler too.* M5 is gone (it re-queues). M7 cannot become a requeue:
the worker's turn is already running when the human answers, so the board can only account for
it (re-queuing would leave a running worker unseated). M8 is unchanged: it is already a
re-admission, and its denial already queues the row with the session kept; the requeue does not
apply because the worker is mid-turn on a live claim.

*The health invariant.* It stays `in_use ≤ worker_slots` (`slotGateCondition`, `slots.go`; the
#2720 `verdict_bounces` allowance is removed with the exemption), stated as:

- `admitted_in_use ≤ worker_slots`, where admitted_in_use counts the `admitted` and `reserve`
  classes, plus
- `in_use ≤ worker_slots`, except for M7 overshoot, which is reported separately.

`continuation_in_use` (M7 only) is reported next to them.

**Re-admissions: M3, M6 and M8.**

- **M3 (the pending exit through the manager/REST surface).** The park returned its seat
  (`slots.go:36-42`), and a park can last days. It keeps today's graceful degrade: if refused,
  the flag still clears and the row parks ready (`stage.go:676-689`). **Behaviour change:** M3
  now also respects the owner level. When a human acted, it may use the reserve (§4.5).
- **M8 (the worker retraction, `stage.go:606-654`).** Worker-initiated (agent surface). M7 and M8
  are disjoint: `retractionEligible` refuses coupling-composed reasons (`stage.go:221-223`).
  - **Checks: count caps and physical gates only, no fairness belt.** M8 reclaims the seat its
    own park released, so a fairness denial would only strand a worker that is mid-turn.
  - **Denied (a cap binds):** the worker is mid-turn, so a retryable refusal would leave it
    running unseated, the case M7's rationale forbids. Instead:
    - the retraction returns a **non-retryable** `GuardBackpressure`: "queued: end your turn; a
      RESUME follows", naming the holder;
    - the pause-mode abort (§4.7) stops the in-flight turn, holding any pi queue;
    - the row becomes **queued**. It stays parked (`pending_input` still set, so RC1 and every
      renewal already skip it) **and** `claim_admission='queued'`, with `admission_queued_at`
      as its FIFO key. The claim token and session are kept.
  - **The drive's admission of a queued parked row** is a grant, not a mint: it clears the flag
    (`pending_input=false`, `pending_origin`, `wait_on`, `wait_reason` cleared), sets
    `claim_admission='admitted'`, clears `admission_queued_at`, re-arms the lease, and delivers
    RESUME to the same session. **No new token, attempts unchanged** (§4.4.4, `candidateSQL`).

**The queued state: one representation.** `claim_admission='queued'` **is** the state.
`admission_queued_at` is only its FIFO timestamp, set exactly when the class is `queued`
(enforced by a `CHECK ((claim_admission = 'queued') = (admission_queued_at IS NOT NULL))`).
There are two entry shapes:

- M6 denied: paused cleared, not parked;
- M8 denied: still parked.

Both are seat-free, and the census, RC1 and every writer key on `claim_admission='queued'`.
- **M6 (resume of a paused row):** §4.7.

### 4.3 Data model and migrations

**Migration `0000NN_board_admission` (S2):**

```sql
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS claim_admission text
  CHECK (claim_admission IN ('admitted','continuation','reserve','queued'));
-- NULL reads as 'admitted' everywhere (old binaries, missed writers — the safe direction).
-- Set at every mint and park exit (M1-M8), cleared wherever claim_token is cleared; the
-- claim_token-writer lint (§4.2) enforces the pairing.
-- (§13.7: no continuation_credit / continuation_pending_at — M7, the one continuation, never
-- waits and needs no credit. The requeue's requeued_at / review_rounds ship in 000074.)
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS admission_queued_at timestamptz;  -- FIFO key of the queued state
ALTER TABLE tasks ADD CONSTRAINT tasks_admission_queued_ck
  CHECK ((claim_admission = 'queued') = (admission_queued_at IS NOT NULL));      -- one representation

CREATE TABLE IF NOT EXISTS board_admission_last (
  node_kind  text NOT NULL CHECK (node_kind IN ('owner','workspace','project')),
  node_id    text NOT NULL,
  last_admitted_at timestamptz NOT NULL,
  PRIMARY KEY (node_kind, node_id)
);
-- The round-robin cursor for oversubscribed floors (§4.4.3); upserted in the admission
-- transaction under the owner lock. Losing it degrades to id order, never wrong.
```

- **Backfill:** none. Existing live claims read `NULL` = `admitted`, which is exactly what
  today's census counts.
- **Down-migration:** drops the columns and the table. Old binaries ignore them.

**Deferred migrations.** S4b: `tasks.priority_class`. S5b: `board_admission_limits` (scope_kind,
scope_id, max_seats, weight, reserve, updated_by, updated_at; a project's cap stays
`worker_slots`). The shapes are as in the first revision of this doc; neither is in the incident
cut.

**The single census (G1).**

- One owner-scoped query per decision. Grouped per (workspace, project), it returns:
  - `in_use` and `admitted_in_use` by class;
  - `ready`: the `candidateSQL` predicate as a count (re-queued stories included), plus queued
    resumes;
  - `fleet_in_use`.
- **One occupancy predicate, `seatHeldWhere`:** today's `slotOccupancyWhere` **AND NOT
  effectively paused AND `claim_admission IS DISTINCT FROM 'queued'`**. Every consumer uses it:
  - the gate;
  - the panel (`slots.go:149-155`);
  - the read edge;
  - the **quota eviction's trigger**, which replaces `quota_evict.go:69-74` (§4.7).
- The fleet count is the same predicate widened to in_review (today's `fleetOccupancyWhere` plus
  the same two terms).
- **INFERRED:** at owner scale (tens of projects) this is cheaper than today's per-project
  subqueries. S2 verifies the plan with EXPLAIN and adds a partial index on `tasks(project_id)
  WHERE stage IN ('in_progress','in_review') AND claim_token IS NOT NULL` if needed.

### 4.4 The algorithm

#### 4.4.1 Shares: weighted max-min with floors

```
demand(n) = 0 if n has no ready work and holds nothing
          = min(cap(n), in_use(n) + ready(n))                 for a project
          = min(cap(n), Σ demand(child))                       otherwise

alloc(C, children):                    # returns share s[c] (real-valued) per child
  A ← {c : demand(c) > 0}              # "active" children
  if A = ∅: return {}
  if C < |A|: return OVERSUBSCRIBED    # floors do not fit, see 4.4.3
  s[c] ← 1 for c ∈ A;  R ← C − |A|     # floor: at least one seat each
  repeat                               # water-filling by weight, capped at demand
    U ← {c ∈ A : s[c] < demand(c)}
    if R ≤ 0 or U = ∅: break
    for c ∈ U: give c min(demand(c) − s[c], R · w(c) / Σ_{u∈U} w(u))
    R ← C − Σ s
  return s
```

**Properties.**

- Every active child gets at least one seat when the floors fit.
- No child gets more than its demand.
- The allocation is work-conserving: spare seats flow to children that still want them.
- Weights matter only among unsatisfied children.

#### 4.4.2 The pick: who gets the next free seat

```
eligible(c, X) = ready(c) > 0 ∧ c ∉ X ∧ physical_ok(c) ∧ count_room(c)
  physical_ok: spawn admission open, not suspended, project not cooled down, not paused, from the
               CACHED verdicts (§4.6); the fleet cap is NOT a term (full fleet ⇒ evict, §4.1)
  count_room:  every count cap on the path from c down to a project with a candidate has
               in_use < cap (all classes)
  X:           projects already found empty in this drive (below)

pick(n, X):                                     # n = owner initially
  if n is a project: return n                   # then epic DRR + FIFO, unchanged
  E ← {c ∈ children(n) : eligible(c, X)}
  if E = ∅: return ⊥
  s ← alloc(capacity(n), children(n))
  if s = OVERSUBSCRIBED:
     Z ← {c ∈ E : in_use(c) = 0}
     c ← argmin_{Z if Z≠∅ else E} (last_admitted_at(c), id(c))   # round-robin, 4.4.3
  else:
     c ← argmin_{E} (in_use(c) / s[c], last_admitted_at(c), id(c))
         # furthest below share first; work-conserving
  return pick(c, X)
```

**Empty-project exclusion (should-fix).** When `candidateSQL`'s `SKIP LOCKED` returns no row
for the picked project (its candidate is locked by a concurrent writer, or raced away), the drive
adds the project to `X` for the rest of that `DriveOwner` call. This replaces today's
`project_empty` deficit reset and retry (`engine.go:116-126`) at the owner level. Without it a
locked project could be picked up to 64 times in one drive. Today's per-project deficit rollover
stays, inside `claimInProject`.

#### 4.4.3 Oversubscribed floors (more active children than seats)

When `capacity(n) < |A|`, the rule is **round-robin over the floor**:

- A freed seat goes to an eligible child holding **zero** seats, choosing the oldest
  `last_admitted_at` (never admitted = −∞, ties by id).
- Only when every eligible child holds at least one seat does the seat go to the oldest
  `last_admitted_at` among all eligible children.
- Admission stamps `last_admitted_at = now()` for the chosen node at every level.

**Bound, and its condition.** With K active children under a parent of capacity C < K, a child
that stays eligible is admitted within K − 1 **pick-driven** handoffs at that parent.

- Bypass mints do not go through `pick` and can take seats in between: M2 human, M3, M6, agent
  `task_start` into under-share targets (MF-1), M8, and M7 (the one continuation). This is
  the same set as §8.1's budget B. A re-queued story's claim is not a bypass: it is an ordinary
  `pick`-driven (or `task_start`) backlog claim (§13.7).
- So the bound holds in pick-driven handoffs, and the wall-clock bound needs a bounded bypass rate.
  §8.1 models the bypass budget explicitly.

#### 4.4.4 The admission decision

```
levels(target) = [instance, owner, project(target)]
                 # NO workspace entry: the workspace has no count cap. Its story share is
                 # enforced by pick(); its fleet cap (WorkerCap) is physical and is met by the
                 # 12-21 eviction inside claimInProject, never by a denial here. Reading
                 # cap(workspace) as WorkerCap would deny on a full fleet and reintroduce the
                 # regression the ruling forbids.
cap(instance) = C_I · cap(owner) = C_O · cap(project) = worker_slots   # all configured values

Admit(tx, owner, class, origin, target):      # target = project (M1 via pick; others given)
  acquire_owner_lock(tx, owner, origin)        # §4.6: try-lock for the drive,
                                               #   lock_timeout for HTTP callers
  K ← census(tx, owner)                        # one query, §4.3
  if class = continuation ∧ origin = coupling: # M7: accounted, never refused (§4.2)
     return Allow(continuation)
  for lvl in levels(target):
     if K.in_use(lvl) ≥ cap(lvl):              # ALL classes: overshoot drains
        if class = reserve ∧ lvl = owner ∧ K.reserve_in_use(owner) < reserve(owner): continue
        return Deny(lvl, holders(lvl))
  if not physical_ok_recheck(target.workspace): # the chosen workspace only, cached sample (§4.6)
     return Deny(<the gate>, …)
  if origin ∈ {drive, agent_task_start} ∧ unfair(target, K):
     return Deny(fair_share, next = pick(owner, X))
  if fleet_full(K, target.workspace) ∧ origin ∈ {human_pending_exit, resume, retraction}:
     workspace_lock(tx, target.workspace)
     evictOldestSeatHolder(tx, target.workspace)   # §4.7: inline, as the drive does; SKIP LOCKED
  convert_reserve(tx, owner, K)                 # §4.5, SKIP LOCKED
  stamp last_admitted_at(owner, workspace, project)
  return Allow(class)

unfair(target, K):                              # MF-1 (third review)
  for each parent n on the path owner → workspace(target) → target, with child c on the path:
     s ← alloc(capacity(n), children(n))
     if K.in_use(c) ≥ s[c] ∧ ∃ sibling d ≠ c : eligible(d, ∅) ∧ K.in_use(d) < s[d]:
        return true                             # c is at/over its share AND someone eligible
  return false                                  #   is below theirs: the seat is theirs
  # When alloc is OVERSUBSCRIBED (§4.4.3), "below share" means in_use(d) = 0.
```

- **Gate and invariant are deliberately different.** The gate compares `in_use` over **all**
  classes, so overshoot drains. The invariant constrains only `admitted` and `reserve` (§4.2).
- **The fair-share belt is narrow (MF-1).** An admission is refused for fairness only when its
  target is **at or over** its share **and** an eligible sibling is **below** its share. It is not
  refused merely for differing from `pick`'s single choice.
  - So agent `task_start` (manager dispatch, R7, which the orchestrator relies on) works into
    any project that is under its share at every level on its path, or whenever no eligible
    sibling is starved, including
    well under the owner cap.
  - The belt applies to the drive (where it is redundant: `pick` never chooses an unfair target)
    and to agent `task_start`.
- **No fairness belt for:**
  - human `task_start`, human M3 and M6, which name or return a story the owner chose;
  - M8, which reclaims the seat its own park released, so it checks count caps only
    (should-fix 2).

  All of them obey every count cap and physical gate.
- **The fleet at these sites (should-fix 3).** M3, M6 and M8 reach `Admit` but never
  `claimInProject`, so `Admit` runs the inline eviction for them when the fleet is full, exactly
  as the drive does (above).
  - **Human `task_start` keeps refusing at a full fleet** (`engine.go:252-265`, fleet predicate
    `:260-264`). **This is intended:** a human dispatching by hand can choose what to stop,
    whereas the drive and the returning sites cannot.

**The drive is owner-keyed, and it calls `Admit`:**

```
DriveOwner(owner):                       # replaces per-workspace ClaimNext loops
  X ← ∅
  for n < 64:
    tx ← begin
    if not pg_try_advisory_xact_lock(owner_key): mark_dirty(owner); rollback; return  # §4.6
    K ← census(tx, owner)
    p ← pick(owner, X) over K (cached physical verdicts)
    if p = ⊥: commit; break
    a ← Admit(tx, owner, class=admitted, origin=drive, target=p)   # lock already held: no-op
    if a = Deny(physical): X ← X ∪ projects(p.workspace); rollback; continue
    if a = Deny(_): rollback; break      # a count cap binds the whole owner subtree
    r ← claimInProject(tx, p, K)
    if r = project_empty: X ← X ∪ {p}; rollback; continue
    if r = escalated: commit; continue   # escalation commits with NO eviction (below)
    commit; spawnAfter                   # unchanged: spawn after commit (engine.go:723-725)

claimInProject(tx, p, K):                # engine.go; takes a project id and the census, never an owner
  workspace_lock(tx, p.workspace)
  q ← queuedSQL(p)      # FIRST: SELECT id, claim_token, assignee_session FROM tasks
                        #   WHERE project_id=$1 AND claim_admission='queued'
                        #     AND claim_token IS NOT NULL AND NOT <effectively paused>
                        #   ORDER BY admission_queued_at, id LIMIT 1 FOR UPDATE SKIP LOCKED
  if q ≠ ∅:
     if fleet_full: evictOldestSeatHolder(tx, p.workspace)
     regrant(q)         # UPDATE … SET claim_admission='admitted', admission_queued_at=NULL,
                        #   pending_input=false, pending_origin=NULL, wait_on=NULL, wait_reason=NULL,
                        #   lease_expires_at=now()+lease, last_progress_at=now()
                        # WHERE id=$1 AND claim_admission='queued' AND claim_token=$2
                        # — NO new token, attempts unchanged; RESUME to q.assignee_session
                        #   post-commit, or the fresh-spawn fallback (counted admitted) if gone
     return granted
  c ← candidateSQL(p)   # backlog FIFO, re-queued rows first (requeued_at key, engine.go:91-101; §13.7)
  if c = ∅: return project_empty
  if ¬c.requeued ∧ c.attempts ≥ AttemptsCap: escalation / salvage-depose arm; return escalated
                        # a re-queued c is exempt: the review-round cap bounds it (§4.2)
  if K.fleet_in_use(p.workspace) ≥ WorkerCap:
     evictOldestSeatHolder(tx, p.workspace)    # 12-21 ruling; SKIP LOCKED; fleet seatHeldWhere
  grant(c, claim_admission='admitted'); DRR counters   # a re-queued c: no attempt, affinity (§4.2)
```

- **Order (MF-E).** Today claimOnce evicts **first** (`engine.go:492`), then picks the candidate
  (`:518`), then gates (`:542-557`), then runs escalation (`:565-632`, which commits at `:581` or
  `:623` without a mint), then grants (`:644-661`). An escalated candidate therefore commits an
  eviction with nothing taking the seat, and the eviction's event and counter are not published
  on that path (the escalation commits pass only `deposeEvt`/`evt`).
- The new order is **Admit → candidate → escalation → evict → grant**, so an eviction only ever
  sits directly before a grant in the same transaction.
- TaskStart's own escalation arm (`engine.go:300-357`) has no eviction and is unchanged.

#### 4.4.5 The seat-free handoff

- Every seat-release site (§3) calls `pokeOwner`. The 13 existing `pokeDrive(projectID)` sites
  keep their signature: the drive consumer maps project → owner and calls `DriveOwner`.
- **Owner iteration and the project → owner mapping live in `pkg/board/admitctl.go`**, beside
  `inFlightCountsForProject`'s owner read (`service.go:1961`). `reconciler.go` and `engine.go`
  stay free of `user_id` (`service_kill_test.go:527-533`).
  - `dispatchDrive` calls `s.driveOwners(ctx)`, defined in `admitctl.go`.
  - `claimInProject` stays in `engine.go` and takes a project id and the census, never an owner.
- **No reservation, no hand-to-hand transfer.** The seat is free in the census, and the next
  decision under the owner lock gives it to `pick`'s answer. Concurrent pokes coalesce on the
  try-lock (§4.6).
- The 30 s sweep iterates owners with demand or a dirty mark, in `last_admitted_at` order, as the
  backstop.

#### 4.4.6 Worked example: the incident under S3 and S4a

Owner cap 8 (the incident's value), equal workspace weights.

- **Setup.** W1 (091fa3f6) holds 7, with ready work including `P_new` (worker_slots 1, holds 0).
  W2 (aacdc929) holds 1 with 1 ready, so its demand is 2.
- **Shares.** `alloc(8, {W1, W2})`: floors 1+1, remaining 6. W2 is capped at its demand of 2, so
  W1's share is 6.
- **First freed seat.** W2's ratio is 1/2 and W1's is at least 6/6, so **W2 gets it**.
- **Next seat freed in W1.** W1 is at 5/6 and W2 at 2/2, so **W1 gets it**. Inside W1, `P_new` (0
  held, floor 1) is furthest below share, so `tsk-insular-teapot-tasks` is admitted.
- **With S3 alone**, the release-blocker waits about two seat frees. **INFERRED**, using the
  reviewer's estimate: plausibly 30-90 min at observed story durations and the 45 min lease.
- **With S4a**, the owner's `task_start` from the UI admits it at once as `reserve`, because
  `P_new` has a free slot. That is why S4a is in the incident cut (§11).
  - If `P_new`'s single slot were full, the reserve would not help: `worker_slots` still binds.

### 4.5 The reserve (S4a) and the priority class (S4b, deferred)

**S4a: a 1-seat owner reserve, for human actions only. In the incident cut.**

- **Who may use it: keyed on who acted** (decided, §12 item 3).
  - M2 (`task_start`) and M3 (the manager/REST pending exit) qualify when the request's actor is
    the user, not a delegated worker (R7): `actor.Kind` user on the REST/UI surface.
  - Workers delegate as the owner and must not spend it.
  - A question answered in the session UI exits through the coupling (M7), which is an accounted
    continuation and never waits at the cap, so it needs no reserve (§12 item 3 states the
    remaining gap if that classification is rejected).
- **When.** Only when the owner level is full. Every other cap still binds: project
  `worker_slots`, the physical gates, instance.
- **Size.** `reserve(owner)`, default 1.
- **A reserve seat counts against `C_O`.** `in_use(owner)` includes it, so while it is held the
  owner is at `C_O + 1` and nothing new is admitted until `in_use(owner) < C_O` again.
- **Conversion, so the reserve frees again.** In every admission transaction, under the owner
  lock (`convert_reserve` in §4.4.4), while `reserve_in_use(owner) > 0` and `in_use(owner) − 1 <
  C_O`:
  - the oldest `reserve` row is selected `FOR UPDATE SKIP LOCKED` and becomes `admitted`. A
    locked row is left for the next decision or the sweep, because a blocking write under the
    advisory lock risks 40P01 (§4.6);
  - an audit event `reserve_converted` is written.

  The same conversion runs in the sweep, so it happens even without admissions.
- **Not a priority field.** No ordering lever is added, and #1747's "No priority field"
  (`engine.go:74-77`) stands (decided, §12 item 7). The reserve is an actor-based admission class on
  a story the human already named.
- **Quota eviction.** The victim predicate is the fleet form of `seatHeldWhere` (§4.7, MF-C). S4a
  adds `claim_admission = 'reserve'` as a "last" sort key. Reserve workers are evicted last, not
  exempt, so the eviction stays total.

**S4b (deferred, would amend #1747): an automatic `release_blocking` class.**

- `tasks.priority_class`, set only through the owner's manager surfaces, never by a worker charter
  token, and audited.
- Semantics:
  - `pick` serves eligible `release_blocking` stories first;
  - they may use the reserve;
  - they sort first in `candidateSQL`;
  - they bypass the epic `deficit < quantum` check, as TaskStart already does
    (`engine.go:149-157`);
  - no preemption, and `worker_slots` still binds.
- **Scope flag:** S4a covers the incident's need. S4b is justified only if release-blockers must
  start unattended.

### 4.6 Concurrency: one advisory lock per owner, held briefly

**Choice.** Each admission takes `hashtextextended('board-owner:' || owner, 0)` as its first lock,
then the chosen workspace's existing lock: **owner → workspace**, then rows.

**Why one owner lock is correct.**

- Every level the incident and G1-G3 need lies inside one owner's subtree (§3).
- One owner lock makes census-then-mint atomic for the whole decision. That closes §1.3.1 and
  §1.3.2.

**Rule: every row access under an advisory lock is `SKIP LOCKED`, never a blocking write to a row
another transaction may hold.** The first revision claimed this was already true. It was not:

- the eviction blocks (§1.3.5);
- the first revision's `convert_reserve` would block too.

Both change:

1. **Eviction.** The victim select becomes `… FOR UPDATE OF t SKIP LOCKED LIMIT 1` over the
   fleet form of `seatHeldWhere` (§4.7). A locked victim is skipped in favour of the next oldest.
   - If every victim is locked, the eviction is skipped this pass. The mint proceeds only if the
     fleet has room; otherwise it returns `fleet_busy` and the project joins `X` (§4.4.2).
2. **`convert_reserve`.** It selects the oldest `reserve` row with `FOR UPDATE SKIP LOCKED` and
   converts it. If that row is locked, conversion waits for the next decision or the sweep. A
   later conversion is harmless: the reserve stays held one decision longer.
3. **Belt.** A 40P01 in an admission transaction is retried once, then left to the sweep.

**Slow consults stay outside the lock.**

- Today `admissionDeferred` can run the CRD memory probe for up to 2 s (`crdMemoryProbeBudget`,
  `admission.go:78-88`) while holding the workspace lock. Under an owner lock covering N
  workspaces, that would be up to N × 2 s.
- **Eligibility is computed from cached verdicts outside the lock:** the pressure sample, the
  suspension snapshot (`suspendSnapshot`), and the CRD-probe result (probed before the
  transaction and cached for one sweep).
- Under the lock, only the **chosen** workspace is re-checked, against the cached sample. The lock
  covers the census, the re-check and the mint, with no network I/O.

**On a single-owner instance, the owner lock is effectively an instance lock across both
replicas.** That is accepted because decisions are short, but no caller may wait on it
unboundedly:

- **Drive callers** (event drive, sweep) use `pg_try_advisory_xact_lock`. On failure they mark the
  owner dirty and return. The holder re-runs `pick` before releasing.
  - The narrow window is a release that commits after the holder's last `pick` = ⊥ and whose
    try-lock fails. It is covered by a one-shot re-poke after 1 s and the 30 s sweep.
- **HTTP callers** (human `task_start`, M3, M6, M8, inside a request) use the blocking lock with
  `SET LOCAL lock_timeout = '2s'`. On SQLSTATE 55P03 (`lock_not_available`) they return a
  retryable 409 ("admission busy — retry").
  - **CONFIRMED:** the PostgreSQL documentation for `lock_timeout` covers any lock acquisition
    wait, "a table, index, row, or other database object", explicit or implicit. Advisory locks
    are lock-manager objects. §8.2.14 keeps a test that pins it.

**The pool, per replica.**

- The board pool is `MaxConns = 16` **per replica** (`api/internal/app/app.go:1814-1831`, the
  #2535 fix; each API pod builds its own pool).
- A waiting transaction holds a connection.
- Worst case per replica:
  - admission ≈ **5** board connections: 1 drive holder, 2 HTTP holders-or-waiters, the sweep's
    own transaction, 1 eviction;
  - nudge delivery up to **8** (`NudgeDeliveryConcurrency`, which defaults to and never exceeds 8,
    `app.go:1817-1826`);
  - total ≈ **13 of 16**, leaving 3 for health reads and the HTTP board reads.
- **The per-replica semaphore counts holders plus waiters (2 total).** A third HTTP admission
  gets the retryable 409 without touching the pool. That keeps the renewal plane out of the #2535
  mass-lapse shape.

**Lock order.** owner → workspace → rows (`SKIP LOCKED` only).

- M3, M6 and M8 hold their task row first, then take owner → workspace. This is safe because no
  advisory holder now blocks on a row.
- M7 takes no admission lock. It reads the census without it and accepts the bounded transient
  overshoot (§4.2). The requeue (fail verdict, drift re-entry) mints nothing and takes no
  admission lock either; its next claim is an ordinary admission under the owner lock.
- The sweep's surplus eviction (`rcQuotaEvictions`) takes the workspace lock per eviction
  (today it takes none: `quota_evict.go:187-196` opens a transaction and calls
  `evictQuotaSurplusOnce`, whose contract says the caller holds it, `quota_evict.go:56-60`).

**The instance level stays the existing global cap, deliberately not exact.**

- Admissions of different owners do not share a lock, so `GlobalClaimCap` can be overshot by at
  most (number of owners admitting concurrently − 1). That is no worse than today.
- **Scope flag:** exact instance admission and cross-owner fair share are deferred.

**Alternatives rejected.**

- *SERIALIZABLE census:* frequent 40001 retries in the hot path; the board is READ COMMITTED with
  advisory locks everywhere (`engine.go:449-461`).
- *A seat-ledger table:* a second source of truth, which reopens #2636's class.
- *An instance-wide lock:* it serializes all tenants.

### 4.7 Interactions

**Leases and every in_progress ∧ claim_token writer.**

- A lapsed lease never occupies (`slots.go:43-47`). All comparisons use the database `now()`,
  fixed per transaction. The controller mints leases exactly as today.
- **Rule:** every write or scan whose predicate is `stage='in_progress' … claim_token …` gains the
  effective-pause term and the `queued` term, unless it is the admission itself. That covers:
  - every renewal writer in §1.5's table: rows 1-7. That includes:
    - **`freezeLeaseSQL`, split (should-fix 4).** Today it is one bare `UPDATE … WHERE id=$1 AND
      stage=$3` (`suspend.go:118-121`), shared by the suspension freeze, the pressure hold and the
      event-wait hold (all `StageInProgress`) **and** the in_review persona freeze
      (`reconciler.go:2015`, `StageInReview`). It splits into:
      - `freezeLeaseInProgressSQL`, for the three in_progress callers, with the terms written as
        subqueries, because the statement has no join:

        ```sql
        UPDATE tasks SET lease_expires_at=now()+make_interval(secs=>$2::float8),
          nudge_id=NULL, nudged_at=NULL, busy_renews=0, no_advance_renews=0, updated_at=now()
        WHERE id=$1 AND stage='in_progress'
          AND NOT paused
          AND claim_admission IS DISTINCT FROM 'queued'
          AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = tasks.project_id AND p.paused)
          AND NOT EXISTS (SELECT 1 FROM epics e WHERE e.id = tasks.epic_id AND e.status = 'paused')
        ```

      - `freezeLeaseInReviewSQL`, today's statement **unchanged**, for the persona freeze. That
        keeps "in_review reviewer claims: unchanged" true. Pausing a story under review is
        outside this design: a reviewer seat is a fleet member, not a story seat.

      **Wiring:** the three in_progress callers (`reconciler.go:922`, `pressure_hold.go:120`,
      `event_wait_hold.go:187`) **drop the `$3` stage argument**, because the new statement
      hardcodes `stage='in_progress'`. The persona freeze keeps passing `StageInReview` to the
      unchanged statement.

      Each in_progress caller also gains the terms in its decision. The event-wait hold already
      skips scan-time-paused victims (`event_wait_hold.go:176`); the suspension freeze and the
      pressure hold do not;
    - the watchdog (`board_presence_watchdog.go:262-265`), whose task-flag-only `NOT paused`
      becomes the effective form;
  - the coupling's **stage** scan and write (`reconciler.go:2461-2463`, `:2535-2538`), so a
    queued or paused row is never staged;
  - the coupling's resume (row 8) and the retraction (row 9), which are also routed through
    `Admit` as M7 and M8 (§4.2);
  - RC1's victim scan (`reconciler.go:869`), beside `NOT t.pending_input`;
  - the ladder's victim scans and the watchdog's freeze scan.

  The §4.2 lint enforces the rule. This narrows design 0073's writer set and adds no writer.

**pending_input.**

- A park releases its seat (`slots.go:36-42`).
- Its exits are now admissions:
  - the manager/REST exit is M3 (re-admission);
  - the coupling resume is M7 (an accounted continuation);
  - the worker retraction is M8 (re-admission through fair share) (§4.2).
- On an **effectively paused** row, M7 clears the flag but neither re-arms the lease nor takes a
  seat; the row stays paused, and M6 handles it on resume.
- On a **queued** row, the coupling does not stage at all (the term above).

**Pause = suspend** (decided, §12 item 1). "Pause stops the worker" holds for opencode by code;
**for pi only once the MF-F abort changes below land**.

1. **At pause, in this order: abort first, then HALT.**
   - **Abort** the in-flight turn through `WorkerAborter` (`pkg/board/ids.go:308-314`; installed
     at `api/internal/app/app.go:2170`), **before** HALT. HALT is delivered detached
     (`pause.go:72`, `:168`). On pi, an abort after HALT would re-queue the HALT itself as a new
     turn (next bullet).
   - **opencode, CONFIRMED by code:** `Abort` calls the V1 `/session/:id/abort`, which "actually
     stops the in-flight turn" and does not archive (`pkg/agent/opencode/adapter.go:612-624`).
     Archiving is a separate seam (`board.WithSessionArchiver`, `app.go:2176-2177`).
   - **pi, OPEN until these changes land:**
     - today's `Abort` drains steering and follow-up messages with `clear_queue` and **re-queues**
       them after the abort (`pi.Adapter.Abort`), so queued input runs as a new turn;
     - it attaches through `transport.Session`, which **spawns the child** if it is not live (the
       `Release` doc, `pi/adapter.go:500-504`).

     The design adds a **pause-mode abort** that drains and **holds** the queue (not re-queued),
     to be re-queued with the RESUME delivery. The storage shape is decided in S2b. The
     pause-mode abort is also **skipped for a non-live session** (the presence feed or session
     index shows no live child), so a pause never spawns a pi child.

     **A held message is never dropped** (tsk-level-seasoning-seizes, 0.44.84; this replaces the
     earlier "if it cannot be held durably, the drained items are dropped with an audit event"):
     - The adapter primitive is `pi.Adapter.AbortHold`. It runs the same clear_queue → abort →
       clear_queue as `Abort` (the second drain collects a message that raced the abort) and
       returns the drained messages in order **without** re-queueing them. The caller owns them
       and hands them back with `pi.Adapter.Requeue` in the RESUME delivery.
     - If the pause path cannot hold them durably, it must `Requeue` them **at once**: they may
       then run behind the HALT turn. A message that runs early is acceptable; a dropped one is
       not.
     - If the abort itself fails, `AbortHold` restores the drained messages itself and holds
       nothing (the run goes on).
     - **The shipped pause-mode abort** (#2730: `agent.WithPauseAbort` on `pi.Adapter.Abort`,
       used by the fail verdict's `haltRunningImplementer`) drains the same way and does not
       re-queue. It holds nothing adapter-side, so an owner message is protected by the agentd
       ledger instead:
       - the ledger row of an outbox message is admitted only once pi persists the user entry;
         while the message sits in pi's queue (or was drained out of it) the row stays LEDGERED
         (held) and the outbox keeps its entry;
       - the pi bridge remembers which dedupe keys a `clear_queue` drained. A drained key that
         nobody re-queues within 30 s (a pause-mode abort, or a failed restore) is released to
         the row's held re-drive, which re-prompts it. A late keyless re-queue of that message
         is then swallowed, so it lands exactly once;
       - so the owner message is delivered to the session after the pause, never dropped. It
         may run on the unseated worker; that is acceptable, a dropped message is not.
       - Drained input with no ledger row (board directives, wakes) is dropped, as #2730
         intends: the board delivers the next turn itself.
     - If the child goes away (reap, crash, release) while a row is held, the row re-prompts the
       new child.
     - *Residual:* `AbortHold` + `Requeue` (a future RESUME-carried hold) and the ledger re-drive
       can both deliver the same outbox message if the RESUME re-queue comes more than 10 minutes after the re-drive (the bridge swallows a late re-queue only that long). That
       is a duplicate, never a loss; S2b should hold only what has no ledger row.
   - Then deliver **HALT** as today.
2. **The seat releases at once:** `seatHeldWhere` excludes effectively paused rows (§4.3).
   - *Residual:* if the abort fails, the worker may run uncounted until a retry lands. The sweep
     re-sends the abort to paused rows whose presence shows `mid_turn` (design 0073 §3), and
     `pause_abort_failures_total` counts failures.
   - Forward stage writes are refused while paused (`pause.go:11-12`).
3. **While paused, the row is parked**, not left to lapse:
   - excluded from RC1's victim scan;
   - excluded from every lease writer, including M7 and M8 (the rule above);
   - claim token and session kept.

   This replaces pause.go's "LAPSE, not freeze" contract (`pause.go:14-24`), which the live
   evidence showed was not holding (§1.5).
4. **Resume = re-admission through the controller (M6).** Each row of a resumed task, epic or
   project calls `Admit(class=admitted, origin=resume)` **individually**, in FIFO order.
   - **Allowed:** re-arm the lease, set `claim_admission='admitted'`, deliver RESUME (plus any
     held pi queue) to the **same session** (`pause.go:109`).
   - **Denied:** the row becomes **queued, with its session kept** (`claim_admission='queued'`
     with its `admission_queued_at` FIFO key; paused flag cleared, claim token kept, session not
     archived).
     The drive admits queued rows of a project **ahead of** its backlog FIFO.
   - **ResumeProject under contention** admits as many rows as there are seats and queues the
     rest. **None is archived.**

**The queued state** (M6 or M8 denied).

- **No stage writes.** Every stage write on a row with `claim_admission='queued'` is refused with
  `GuardStage` ("queued for a seat — RESUME follows"), so a worker that ignores the wait cannot
  advance the story.
- **No seat, no lease, no RC1, no coupling** (the rule above).
- **If the session is gone when the drive admits the row.** For example, the #1966 retainer
  hard-deleted it (`api/internal/app/board_worker_retention.go:4-30`: oldest worker sessions past
  the per-workspace cap, with a 1 h grace floor).
  - The admission falls back to a **fresh spawn**, counted as `admitted`: fresh token, the
    `spawnAfter` path, as a re-queued story's claim does when its implementer is gone (§4.2).
  - Condition (2) of decision 8 (§12) makes the retainer skip sessions any claim row references,
    so this fallback is the belt, not the plan.

**in_review reviewer claims.** Unchanged. They are fleet members, not story seats
(`slots.go:27-35`), and are gated by spawn admission (`persona.go:368`). They count in the fleet
census.

**Verdict bounce and drift re-entry.** Both re-queue the story to backlog (§4.2 "The requeue",
§13.7). They mint nothing; the next claim is an ordinary `admitted` backlog claim. This
supersedes `tsk-salted-hurdle-covers`' slot-gate exemption.

**The quota eviction: the owner's ruling preserved, on the single census.**

- **Placement (MF-E).** `claimInProject` runs the eviction **only after** `Admit` allowed the
  mint, after the escalation check, and immediately before the grant (§4.4.4). A full fleet never
  makes a workspace ineligible; it makes the mint evict first, as ruled 12-21.
- **Sites outside the drive (should-fix 3):**

| Site | At a full fleet |
|---|---|
| M3, M6, M8 | `Admit` runs the **inline** eviction (workspace lock, SKIP LOCKED victim) immediately before their own write, so they never overshoot (§4.4.4) |
| Requeue (fail verdict, drift re-entry) | ends the reviewer's claim (frees a fleet seat) and mints nothing; the re-queued story's next claim evicts like any drive mint |
| M7 | takes the seat anyway; `rcQuotaEvictions` evicts the oldest seat-holder about 30 s later (stated in §4.2) |
| Human `task_start` | **refuses**, as today (`engine.go:252-265`). Intended: a human can choose what to stop |

- **The trigger** is the single census' fleet count: `seatHeldWhere` widened to in_review, so a
  live lease, not pending, not paused, not queued (§4.3). Today's trigger is `quota_evict.go:69-74`.
- **The victim (MF-C).** `oldestQuotaVictim` (`quota_evict.go:41-53`) today has **no** lease,
  pause or queued term and orders by `stage_entered_at`. It evicts paused, queued and lapsed rows
  first, which does not lower the live count and would destroy the queued sessions this section
  keeps.
  - The victim predicate becomes the **fleet form of `seatHeldWhere`**, so only seat-holding claims
    can be victims.
  - Order: `claim_admission='reserve'` last, then today's `pending_input` last (now moot, since
    parked rows are not victims), then `stage_entered_at`, with `FOR UPDATE SKIP LOCKED` (§4.6).
- **The sweep arm (MF-D).** `rcQuotaEvictions` (`quota_evict.go:140-200`: per workspace, the
  surplus above `WorkerCap`, at most 10 per sweep) is defined on the **same** census and the same
  victim predicate, under the workspace lock.
  - Continuations count **hard** at the fleet level: §4.2 rule 4 gives the fleet no slack. So the
    surplus the sweep sees is a real physical overage, and evicting it oldest-first is exactly the
    12-21 ruling.
  - Fleet overage from continuations comes only from M7 (the requeue mints nothing).
- **What the 25 counts** (decided, §12 item 8): seat-holding claims only, on three conditions:
  1. the victim predicate above (MF-C);
  2. the #1966 retainer skips sessions referenced by any claim row (parked, paused, queued);
  3. a per-workspace `llmsafespaces_board_parked_sessions{workspace}` gauge, plus an optional
     soft bound of 2 × WorkerCap claim rows on pi workspaces, where every kept session is a live
     child process.

**Other reaps** (RC1 lapse, phantom reap, adoption force-clear): each is a release site and pokes
the owner.

**Spawn admission, suspension and cooldowns.** These are `physical_ok` terms, read from cached
verdicts and re-checked for the chosen workspace. A deferral is still logged (`admission.go`,
"never silent").

**Draft, paused and inactive epics and projects.** Structural exclusions: `ready = 0`, so no
floor. They still appear in `waiting_reasons` (§4.8).

### 4.8 Observability

**`waiting_on` lists every reason.**

- New `waiting_reasons: [{code, detail}]` on the task read lists **every** gate that currently
  blocks the row, structural (`epic_draft`, …) and capacity together.
- `waiting_on` / `waiting_detail` keep today's single value for wire compatibility.
- New codes:
  - `project_slots` (missing today, §1.6);
  - `fair_share` (names the next recipient);
  - `admission_queued` (a denied resume).
  - (No `continuation_pending`: §13.7. A re-queued story waits as any backlog story does, under
    the existing codes.)

**Holder naming:**

```
owner at 12/12: 091fa3f6 ×9, aacdc929 ×3 (next seat → aacdc929, furthest below share)
project at 1/1: tsk-… (continuation) · workspace fleet 25/25 (next mint evicts the oldest)
```

S1 ships this on today's flat caps.

**Metrics** (the `llmsafespaces_board_` prefix, as `llmsafespaces_board_quota_evictions_total`
uses, `ladder_metrics.go:249`):

| Metric | Type | Labels |
|---|---|---|
| `llmsafespaces_board_claims_in_flight` | gauge | `owner`, `workspace`, `project`, `class` |
| `llmsafespaces_board_admission_wait_seconds` | histogram | `class`, `binding_level` |
| `llmsafespaces_board_admission_denials_total` | counter | `binding_level` |
| `llmsafespaces_board_admission_lock_busy_total` | counter | `caller` (`drive`, `http`) |
| `llmsafespaces_board_pause_abort_failures_total` | counter | — |
| `llmsafespaces_board_continuation_overshoot_total` | counter | `level` (M7 above its §4.2 bound) |
| `llmsafespaces_board_parked_sessions` | gauge | `workspace` (sessions kept by parked, paused and queued rows; §4.7) |
| `llmsafespaces_board_coupling_parks` | gauge | `owner` (worker-origin coupling parks: the P that can return as M7 above a bound; §4.2) |
| `llmsafespaces_board_ready_starved_stories` | gauge | `workspace` |

**Alert `LLMSafeSpacesBoardReadyStoryStarved`** (`helm/templates/prometheus-rules.yaml`):

- `ready_starved_stories > 0` for 5 m.
- The gauge counts ready stories waiting longer than N (default 15 min) **while their own project
  has free slots**. That is the incident's signature.

### 4.9 Limits as data

- **S5a (follow-up).** `board.userClaimCap`, `board.globalClaimCap`, `board.workerCap`,
  `board.ownerReserve` and **`board.admissionPolicy`** become Tier-2 instance settings
  (`pkg/settings/schema.go`; admin UI, validation, seed, audit at
  `pkg/settings/instance_service.go:306`).
  - They are read **per decision**, so both replicas always run the same policy (§7).
  - **Precedence caveat:** helm-managed keys are read-only (`instance_service.go:22`). For DB
    edits to win, the chart stops pinning these envs (`api-deployment.yaml:260-269`), and the env
    becomes the schema default only.
  - `board.admissionPolicy` alone ships in S2 (§7), because the policy flag must not be per-pod
    env.
- **S5b (deferred).** Per-owner and per-workspace overrides and weights. The owner cap is
  admin-only. Oversubscription is shown, not refused. No need is identified on a single-owner
  instance.

---

## 5. Out of scope / possible future work

Bottleneck-derived caps were removed from this design by the owner on 2026-12-30. The
controller enforces the configured caps (instance, owner, workspace fleet, project); it does not
derive them.

- **Spend- or CI-based caps** could be added later, as capacities that the same fair share
  divides, **if** spend or CI overload becomes a demonstrated problem.
- **Data notes for that day:**
  - usage stores **tokens, not dollars** (`usage_events` `llm_tokens`,
    `api/internal/handlers/proxy_usagestream.go:149-189`; `CostUSD` is only an unlabelled fleet
    estimate);
  - the one CI measurement taken: 712 workflow runs from 2026-12-28T18:00Z to 12-29T10:00Z, with
    up to 95 open at once (MEASURED, GitHub Actions API), at an owner cap of 8.

---

## 6. Edge cases

1. **An owner with one workspace.** The tree degenerates to owner cap → workspace → projects →
   epics. Project order follows fair share in S3 (S2 keeps min-vft). The `P_new` half of the
   incident is still fixed by the project floor.
2. **Many workspaces with no ready work.** No demand, so no floor. Held seats count but earn no
   claim on freed seats.
3. **A cap edit below current in-flight.** No preemption. The level drains, and `waiting_reasons`
   says so. M7 still lands (accounted, §4.2 rule 4). The quota eviction is unaffected
   (it is the fleet's, not the owner's).
4. **A workspace deleted mid-claim.**
   - `DeleteWorkspace` touches no board rows (design 0078 C2).
   - The census excludes projects whose workspace has `deleted_at IS NOT NULL` from demand. Their
     held seats count until RC1 or the phantom reap clears them.
   - A delete between decision and spawn leaves a workerless claim that the existing lapse and
     phantom paths heal (`engine.go:723-724`).
   - Gap closed: `dispatchDrive`'s workspace list does not filter `workspaces.deleted_at` today
     (`reconciler.go:2367-2382`).
5. **Org-owned workspaces.**
   - The owner is `projects.user_id` (R7, `000036_task_board.up.sql:3`), never
     `workspaces.org_id` (`000001_initial_schema.up.sql:680`).
   - Project creation requires the workspace's `user_id` to equal the project owner
     (`service.go:688-696`).
   - An org quota node is out of scope.
6. **The global instance cap.** The existing configured cap, inexact by at most (concurrent
   owners − 1) (§4.6).
   Reserve seats count against it.
7. **Clock and lease expiry.** One clock domain, `now()` per transaction. A lease lapsing between
   decisions frees the seat at the next one. `last_admitted_at` uses the same clock.
8. **A long-queued resume.** A queued row holds no seat, so it cannot starve others. It holds a
   session in its pod; bounding kept sessions is the retainer's concern (§4.7).
9. **Policy flipped mid-flight.** Read per decision (§7), so both replicas switch together.
   Rows minted under one policy carry their class into the other (§7).

---

## 7. Migration and rollout

**Flag `board.admissionPolicy`, an instance setting read per admission decision.** It is never a
per-pod env, so the 2 replicas read the same value.

| Value | Meaning |
|---|---|
| `legacy` | **Decision-equivalent** to main: every admit/deny/evict decision is the one main would make. Not byte-identical (below) |
| `flat` | The controller with flat caps: one census, the owner lock, the eviction after admission on the single census, M7 as the one accounted continuation, M3/M8 as re-admissions. **Not** today's behaviour, by design |
| `hierarchical` | `flat` + fair share, floors, round-robin and the human reserve (S3, S4a) |

**What changes even under `legacy`:**

- the `claim_admission` writes at every mint (inert under `legacy`);
- the claim_token-writer lint (build-time);
- the per-decision setting read (one cached read);
- the S2b pause changes, which are **not** policy-gated because they fix a verified bug (§1.5):
  - the effective-pause and `queued` terms on every in_progress ∧ claim_token writer;
  - abort-then-HALT;
  - the pi pause-mode abort.

  S2b ships them in their own release, so a regression is attributable.

**Rollout.**

- S2 ships the flag defaulting to `legacy`. The owner flips it to `flat` live.
- S3/S4a add `hierarchical`, default-off for one release, then default-on.
- `legacy` stays for at least two releases.

**Rollback caveats** (from `flat`/`hierarchical` back to `legacy`):

1. **Continuation overshoot.** M7 rows may exceed `worker_slots`. `legacy` uses today's
   `slotGateCondition` (`slots.go`), which flags them until they drain. The health panel
   shows the class (`continuation`), so a rollback reads as drain, not regression. (The requeue
   is not policy-gated: it shipped before S2, §13.7.)
2. **Queued rows.** `legacy`'s RC1 victim scan has no `queued` term **only if S2b is also rolled
   back**. S2b's terms are not policy-gated, so under `legacy` with S2b, queued rows stay parked.
   - If S2b itself is reverted, RC1 reclaims queued rows on lease lapse: the claim is cleared, the
     row goes to backlog, and the kept session is orphaned for the retainer.
   - The S2b runbook says: drain queued rows (resume them, or let the drive admit them) before
     reverting S2b.
3. **The flip race.** The value is read per decision, so during a flip each replica's in-flight
   decision finishes under the old value. A `legacy` decision takes no owner lock, so it can race
   a concurrent `flat` decision on the other replica.
   - Bound: one decision per replica for the duration of one decision transaction, which is at
     most a one-seat overshoot, the same as today's §1.3.1 race.
   - It drains like any overshoot.

**Which cap value.**

- Code and chart defaults stay `UserClaimCap = 8` (`board.go:400`, `helm/values.yaml:2252`).
- The **live** value is 12 (ops-prod #46/#47). It stays an operator setting: the controller
  enforces the configured value and never derives or changes it (owner decision, 2026-12-30).
  With §4.2 rule 4's owner bound, the live worst case is 13 + P (12 + the 1-seat reserve + P).
- **Parity claims** in S2's acceptance (decision-equivalence with `legacy`) are measured at the
  live 12 on a census corpus recorded from the live board. The incident replay (§8.2.1) uses 8.

**Migration.** S2 adds the columns and table (§4.3). No backfill (`NULL` = `admitted`). The
down-migration drops them.

---

## 8. Proof

### 8.1 TLA+: a new `BoardAdmission` model

- **Where.** `spec/tla/BoardAdmission.tla` + `MC_BoardAdmission.cfg`, a `models.tsv` row
  (distinct / max_distinct / max_prunes) and a README row.
- **Not an extension of `SprintBoard.tla`.** That model is per-project, ladder-centric, 193,089
  states. Composition is by contract: `Release` abstracts the seat-release sites SprintBoard
  models.

**Model.**

- 1 owner, 2 workspaces, 3 projects (one at `worker_slots=1`), owner cap 2, fleet cap 3.
- Stories are **recycled** (done → ready), so liveness is not vacuous from finite work.
- **Separate actions:**
  - `Census(a)` reads into actor a's local;
  - `Mint(a)` writes, guarded by holding the owner lock between the two;
  - `Release(seat)` per seat;
  - `Park`/`Unpark`, for pending_input;
  - `Requeue` (the fail verdict and the drift re-entry, §13.7): in_review → backlog, the
    reviewer's fleet seat released, the story ready again; it mints nothing, so its next
    admission is an ordinary `Drive`/`HumanTaskStart` admission;
  - `Pause`/`Resume` with `Queue`;
  - `Evict`;
  - `EventWaitHold` (renews a lapsed victim with an active event-wait; skips a scan-time-paused
    victim), plus the `SuspendFreeze`/`PressureHold` renewals: the §1.5 rows 1, 4 and 5;
  - `CapEdit`;
  - `Ready`/`Unready`, the `deficit < quantum` flicker at `engine.go:58`.

**Competitors.**

- `Drive`: pick-driven, fair.
- **Unfair competitors**, with no fairness assumption:
  - `HumanTaskStart` (M2 human);
  - `HumanPendingExit` (M3);
  - `Resume` (M6);
  - `CouplingResume` (M7, accounted, never refused);
  - `Retract` (M8, count caps only).
- **Agent `task_start`** (workers delegate as the owner, R7) is modelled with the **narrow**
  fairness belt of §4.4.4 (MF-1): refused only when its target is at or over share while an
  eligible sibling is below.
- **The bypass budget `B`** counts every admission that is not `pick`'s choice:
  - human-initiated: M2 human, M3, M6;
  - **agent `task_start` into a target under its share** (MF-1);
  - M8;
  - **M7, counted in B** (should-fix 1), since its per-claim `AskEpisodeCap` does not bound it
    concurrently. (M4/M5 were in B as one-credit continuations; §13.7 removed them: a requeue is
    not an admission at all, and its next claim is pick-driven.)

  The model bounds these by `B` between two pick-driven admissions.
- **Re-check of the MG liveness argument after MF-1. It still holds, conditionally, and the
  condition is now wider:**
  - **Unconditional (safety, new `NoOverShareWhileSiblingBelow`):** no admission takes a child
    **past** its share (`in_use` after the admission `> s[c]`) while an eligible sibling is below
    its share.
    - An admission at `s[c] − 1` legitimately takes c **to** its share; `unfair()` denies only at
      `in_use ≥ s[c]`, and §8.2.22 expects this.
    - Only M7 (the one continuation), M8 and the human sites can push past a share, and they are
      all in B.
  - **Conditional (liveness):** `EventuallyAdmitted` holds if the number of bypass admissions
    between consecutive pick-driven handoffs is finite.
  - **Why the condition is needed.** Before MF-1, agent `task_start` had a code bound: it could
    only take `pick`'s seat. After MF-1, a manager that dispatches continuously into under-share
    siblings can keep taking freed seats before the drive does. Every seat it takes still goes to
    an under-share child, so no child is starved *by an over-share sibling*, but a specific
    under-share child X can be delayed.
  - Human and M7 bypasses are human-paced. Agent dispatch is not, so in the code this condition
    now rests on manager behaviour.

**Fairness.**

- `SF_vars(Drive)`: eligibility flickers, so WF is not enough.
- `∀ seat: WF_vars(Release(seat))`: per seat, not global.
- `WF_vars(Unpark)` and `WF_vars(Resume)` per parked or paused row: parks and pauses end.
- No fairness on the human competitors.

**Safety.**

- `AdmittedWithinCaps`: per level, `admitted_in_use ≤ cap`;
- `InUseWithinBound`: `in_use ≤ cap` per level, except the reserve (owner) and M7 (§4.2 rule 4,
  simplified by §13.7);
- `ReserveBounded`;
- `NoOverShareWhileSiblingBelow` (MF-1): for every admission that is not M7 (the one
  continuation), not M8, and not a human site (M2 human, M3, M6), `in_use'(c) > s[c]` never holds while
  an eligible sibling d has `in_use(d) < s[d]` (taking c **to** its share is allowed);
- `NoPreemption`: a seat leaves only by `Release`, `Pause`, `Park` or `Evict`, and `Evict` only
  when the fleet census is at cap and only on a seat-holding victim;
- `QueuedHoldsNoSeat`;
- `PausedHoldsNoSeat`, which is the property the pinned pause race breaks under today's occupancy
  predicate (a renewal at the sweep instant, then `Pause`);
- `PausedNeverRenewed`: no renewal action is enabled on an effectively paused row.
- (`OneContinuationPerAdmission` is deleted with `continuation_credit`, §13.7.)

**Action property.** `ReserveAdmitsAtCap`: `[][ HumanTaskStart(s) ∧ OwnerFull ∧ ReserveFree ∧
ProjectHasSlot(s) ⇒ Admitted'(s) ]_vars`.

**Liveness (MF-G).**

- `EventuallyAdmitted`: `∀ s : (□◇Eligible(s)) ⇒ ◇Admitted(s)`, **checked directly** as a TLC
  `PROPERTY`. The first revision's `Ready ~> (Admitted ∨ ¬Eligible)` is dropped: a single
  `Unready` flicker satisfies it.
- (`BounceEventuallyLands` is deleted, §13.7: a re-queued story is an ordinary eligible backlog
  story, so `EventuallyAdmitted` covers it. Its within-project ordering in both directions, a
  re-queued story is re-picked and a never-started one is not starved, is already checked by
  `SprintBoard.tla` and `RequeueFairness.tla` with the born-red `NEG_RequeueNeverRepicked` and
  `NEG_RequeueUncapped`.)
- `QueuedEventuallyAdmitted`: `∀ s : (□◇Eligible(s) ∧ Queued(s)) ⇒ ◇Admitted(s)`.
- The K − 1 bound of §4.4.3 is checked as a bounded-handoff invariant over pick-driven admissions,
  given `B`.

**Must-fail negatives** (`negatives.tsv` rows the lane enforces, `run-tlc-lane.sh` failure mode
7). Each pins the violated property and the trace's characteristic step.

| Config | Removes | Must violate | Expected counterexample shape |
|---|---|---|---|
| `NEG_OwnerLockOff` | the owner lock; `Census` and `Mint` interleave freely | `AdmittedWithinCaps` | two `Census` steps of different workspaces at `cap − 1`, then two `Mint`s: `admitted_in_use = cap + 1` |
| `NEG_FlatCaps` | `pick`; workspaces drive in a fixed order, W1 first; W1 has **endless** ready work (recycling) | `EventuallyAdmitted` | a lasso: W1 releases and re-admits forever while W2's story stays eligible |
| `NEG_FloorsNoRoundRobin` | §4.4.3's round-robin (pick by id) | `EventuallyAdmitted` | capacity < active children; the lowest-id zero-holding child wins every handoff |
| `NEG_NoReserve` | the reserve | `ReserveAdmitsAtCap` (an action property: safety-class) | one step: owner full, a human `TaskStart` with its project slot free, no admission |
| `NEG_ParkExitUngated` | M8 bypasses `Admit` (today's retraction) | `AdmittedWithinCaps` | owner at cap; a row parks, another is admitted into the freed seat, the parked row retracts: `admitted_in_use = cap + 1` |
| `NEG_PauseKeepsSeat` | the pause term in the occupancy predicate (today's `slotOccupancyWhere`) | `PausedHoldsNoSeat` | the pinned live shape (§1.5): `EventWaitHold` renews an unpaused victim, then `Pause`; the paused row still counts in `in_use` |

PR #2670 (OPEN) restructures the NEG convention. S6 rebases onto whichever convention is on main.

### 8.2 PostgreSQL integration tests (born-red per #2416)

1. **Incident replay:** owner cap 8, W1 holds 7 with a new 1-slot project, W2 holds 1. Freeing
   seats admits per §4.4.6; the human `task_start` admits at once as `reserve`. Red on main.
2. **Cross-workspace race:** two drives for two workspaces of one owner at 7/8 behind the
   `claim.pre_mint` failpoint (`engine.go:444`) produce exactly one mint. Red on main (§1.3.1).
3. **TaskStart race, same workspace:** the pre-flight passes, a concurrent claimOnce takes the
   last owner seat, and TaskStart must not mint. Red on main (§1.3.2).
4. **Eviction ordering:** fleet full and owner at cap. The drive neither evicts nor mints. Red on
   main (§1.3.4 a).
5. **Eviction census:** 20 live + 5 parked claims. No eviction. Red on main (§1.3.4 b).
6. **Eviction deadlock:** a manager bounce (or a pending exit) holds an in_review row that is the
   oldest eviction victim, while a drive evicts. No 40P01, and the drive skips to the next
   victim. Red on main (§1.3.5).
7. **Floor:** a zero-holding project with ready work is admitted within K − 1 pick-driven handoffs
   when oversubscribed.
8. **Reserve:** at owner cap, a human `task_start` mints `reserve`; a worker-surface `task_start`
   is refused; a second human one is refused; `worker_slots` still binds; the reserve converts to
   `admitted` once `in_use − 1 < C_O`.
9. *(Removed, §13.7: the bounce-in-a-full-project test existed only for the M4 continuation. Its
   replacement, a fail verdict at the project cap landing in backlog with no overshoot and no
   strike, then picked first when a seat frees and resuming the implementer, ships with
   `tsk-torrid-pulley-types` in `pkg/board/requeue_integration_test.go`. The number is kept so
   later references still point at the same tests.)*
10. **Pause = suspend:** the seat frees at pause; the turn is aborted and the session survives; no
    renewal writer touches the row (one case per §1.5 writer); a resume when full queues the row
    with its session kept; ResumeProject on a full project queues all but the admitted ones and
    archives none.
11. **Empty-project exclusion:** a project whose candidate is locked is picked once per drive, not
    64 times.
12. **Policy flag:** both replicas read the same value per decision. `legacy` is
    decision-equivalent to main on the existing suites (§7 lists what still differs).
13. **`waiting_reasons`:** a draft epic plus a full project plus an owner at cap lists all three,
    with holders named.
14. **Constrained pool** (must-fix 4), in the constrained-pool `BoardSuite`
    (`pkg/board/constrained_pool_suite_integration_test.go`, #2579: `MaxConns=2` + the
    double-acquire detector):
    - concurrent drives and HTTP admissions on one owner neither double-acquire nor starve the
      renewal plane;
    - drive callers fail the try-lock cleanly;
    - an HTTP caller past `lock_timeout` gets the retryable 409;
    - no mass lapse under the #2579 8-victim chaos;
    - `lock_timeout` raises 55P03 on an advisory-lock wait (the CONFIRMED doc behaviour, kept as
      a pin).
15. **Park-exit gating** (MF-A): owner at cap, a row parks (coupling stage) and another is admitted
    into the freed seat.
    - The coupling resume lands as an accounted `continuation`, and `continuation_overshoot_total`
      ticks.
    - A worker retraction in the same state gets the non-retryable "queued: end your turn; a
      RESUME follows". The turn is aborted and the row is queued with its token and session kept.
      The drive later regrants it **without a new token** and delivers RESUME. Red on main (both
      exits re-occupy silently).
16. **Paused rows and every writer** (MF-A/B): an epic-paused row is not renewed by the watchdog
    freeze, and a paused row's resolved ask does not re-arm its lease. Red on main.
17. **Eviction victim and sweep** (MF-C/D): with paused, queued and lapsed rows present, the
    dispatch and sweep evictions pick only seat-holding victims; the sweep's surplus counts
    M7 continuations. Red on main.
18. **Escalation never commits an eviction** (MF-E): fleet full, the candidate at the attempts
    cap. No eviction is committed. Red on main.
19. **Queued state:** a stage write on a queued row is refused; a queued row whose session was
    deleted is admitted as a fresh spawn counted as `admitted`.
20. **Pi pause** (MF-F): the pause-mode abort runs before HALT, holds the drained queue, does not
    re-queue it as a turn, and is skipped for a non-live session (no child spawned). An adapter
    test plus a harness test. A held message is never lost: the adapter primitive's pins are
    `TestAbortHold_*` (`pkg/agent/pi/abort_requeue_test.go`) and
    `TestPiAbortHold_PauseModeNeverLosesAMessage` (`cmd/workspace-agentd`).
21. **The pinned pause race and `freezeLeaseSQL`.**
    - The race: an event-wait row renewed by the hold at the sweep, then paused. The seat frees at
      the pause (red on main: it is held to the renewed expiry).
    - The latent paths: a paused row in a suspended or pressure-held workspace is not renewed by
      `freezeLeaseSQL` (red on main for both).
22. **Narrow fairness belt** (MF-1): owner well under cap, an agent `task_start` into a project
    that is not `pick`'s choice but is under its share is **admitted**. The same call into a
    project at its share while an eligible sibling is below is refused `fair_share`, naming the
    sibling.
23. **Fleet outside the drive** (should-fix 3): at a full fleet, M3, M6 and M8 evict inline and
    never overshoot; M7 overshoots and the next
    `rcQuotaEvictions` pass removes exactly the surplus; human `task_start` refuses.
24. **`freezeLeaseSQL` split** (should-fix 4): a project-paused in_progress row is not renewed by
    the suspension freeze; an in_review reviewer claim in a suspended workspace still is
    (unchanged).

---

## 9. Alternatives considered

| Option | For | Against |
|---|---|---|
| **Raise the cap** (8 → 12, done live) | One-line change | Still oversubscribed; handoff stays drive mechanics; adds CI load (§5); the next incident is the same at a higher number |
| **Per-workspace caps only** | Removes the cross-workspace coupling | Loses the per-owner bound; does nothing for within-workspace fairness |
| **Leave it as is**, improve `waiting_on` | Cheapest (S1) | Starvation and the §1.3 races and bugs remain |
| **Strict priority queue** | Simple | Starves low-priority work (violates G2) |
| **A seat ledger table** | Explicit seats | A second source of truth (#2636's class) |
| **Pause releases the seat but the worker keeps running** (first revision) | Keeps the session | Real concurrency, spend and CI exceed every cap (must-fix 2) |
| **Pause releases only once the worker is confirmed idle** | No abort needed | A busy paused worker holds its seat indefinitely; pause stops meaning "stop" (rejected; decided §12 item 1) |
| **This design** | One decision point, starvation-free under stated fairness, races closed, the eviction ruling kept, caps stay configured settings | More moving parts: the owner lock, the census, the class columns |

---

## 10. Assumptions

| Assumption | Validation |
|---|---|
| Ownership is a tree | `service.go:688-696`; adoption keeps it (design 0078 C1) |
| Every held seat eventually releases (per-seat WF) | Lease lapse plus RC1; paused and queued rows hold no seat, so no renewal can pin a seat while the work is stopped (§4.7) |
| Reviewer claims are not story seats | `slots.go:27-35`, `:137-140` |
| The census is cheap at owner scale | **INFERRED**; EXPLAIN in S2 |
| The abort seam interrupts the turn without archiving the session | **CONFIRMED for opencode** (`opencode/adapter.go:612-624`; archiving is the separate seam at `app.go:2176-2177`). **OPEN for pi** until MF-F (`pi/adapter.go:479-504`); pinned by §8.2.20 |
| `lock_timeout` bounds advisory-lock waits | **CONFIRMED** (PostgreSQL docs: any lock acquisition wait, SQLSTATE 55P03); kept as a pin in §8.2.14 |
| Bypass admissions are finite between pick-driven handoffs | Covers human bypass mints **and agent dispatch into under-share targets** (MF-1), plus M7/M8. Human ones are human-paced; agent ones rest on manager behaviour. The design rate-limits neither, so liveness is conditional on it (§8.1) |

---

## 11. Stories

Ordered; each independently mergeable. **[INCIDENT]** = the incident needs it; **[FOLLOW-UP]** =
useful, can be cut; **[DEFER]** = no real need identified.

**S1: Name the holder; list every reason; starvation alert. [INCIDENT]**

- *Scope:*
  - `waiting_reasons` + `project_slots`;
  - holder naming;
  - metrics, `ready_starved_stories` and the alert;
  - **make the API's metrics actually scraped in production.** VictoriaMetrics does not scrape the
    API today (REVIEWER; §1.5), so `board_lease_renewals_total` and every metric this design
    adds would be invisible. Either:
    - enable the chart's API ServiceMonitor (`helm/templates/servicemonitor.yaml`) in ops-prod and
      confirm the VictoriaMetrics operator converts it; or
    - add an equivalent VMServiceScrape in the ops repo.

  No admission change.
- *AC:* §8.2.13; the alert fires in a PG replay of the incident within N + 5 min; `waiting_on`
  stays byte-compatible.

**S2: One admission controller, `flat` policy, behind a per-decision flag. [INCIDENT]**

- *Scope:*
  - `admitctl.go` (`Admit`, `DriveOwner`, `driveOwners`, project → owner);
  - the single census and `seatHeldWhere`;
  - the owner lock with try-lock for drives, `lock_timeout` and the HTTP semaphore;
  - cached physical verdicts;
  - `claimInProject` in the order Admit → candidate → escalation → evict → grant, with
    `SKIP LOCKED` victims on the fleet `seatHeldWhere`, the single-census trigger, and
    `rcQuotaEvictions` on the same census under the workspace lock;
  - `claim_admission` (+ lint);
  - (no M4/M5 continuation work: the requeue already shipped, §13.7);
  - M7 (coupling resume) as an accounted continuation, and M8 (retraction) as a re-admission
    with count caps only, denied ⇒ queued with a non-retryable "end your turn" and the
    pause-mode abort; the queued representation and the `queuedSQL`/`regrant` path (§4.2,
    §4.4.4);
  - agent-surface `task_start` through the **narrow** fairness belt (`unfair()`, §4.4.4, MF-1);
  - the inline fleet eviction for M3/M6/M8;
  - M3 respecting the owner level;
  - empty-project exclusion;
  - the `board.admissionPolicy` setting (`legacy` default, `flat`).
- *AC:*
  - §8.2.2-6, 11, 12, 14, 15, 17, 18, 22, 23 red → green;
  - all existing slot-gate and fleet suites pass under `legacy` unchanged (decision-equivalent);
  - `TestKill_SourceLevelOwnershipPins` holds;
  - decision parity with `legacy` at the live cap 12 on a recorded corpus, except the listed
    differences.

**S2b: Pause = suspend; resume re-admits; queued resumes. [INCIDENT-ADJACENT, VERIFIED live
need]**

- *Scope:*
  - the renewer is pinned (§1.5: the event-wait hold, in a pause race). Confirm it with a
    user-auth `GET /api/v1/me/tasks/:id/events` for both rows (`event_wait_hold` at 21:10:11Z and
    21:10:41Z), then write the born-red pin: renew at the sweep, then pause, and the seat must
    free;
  - `freezeLeaseSQL`'s effective-pause and `queued` terms, plus the decision-time pause check in
    the suspension freeze and the pressure hold;
  - the effective-pause and `queued` terms on every in_progress ∧ claim_token writer (§4.7),
    including the watchdog freeze, the coupling's stage and resume, the retraction, and RC1's
    victim scan;
  - abort-then-HALT; the pi pause-mode abort that holds the queue and skips non-live sessions;
  - `seatHeldWhere`'s pause term;
  - M6 with `queued` rows and admission ahead of backlog; stage writes refused while queued; the
    fresh-spawn fallback when the session is gone;
  - ResumeProject per row.
- *AC:* §8.2.10, 16, 19, 20, 21, 24.
- Needed: the live seat hold is VERIFIED (§1.5). It did not cause this incident.

**S3: Weighted fair-share floors and handoff (`hierarchical`). [INCIDENT]**

- *Scope:* `alloc`, `pick`, round-robin, `board_admission_last`, default weights, `fair_share`.
- *AC:* §8.2.1 (the S3 half), §8.2.7; a one-workspace owner sees decisions identical to `flat` on
  single-project corpora.

**S4a: The 1-seat human reserve (M2 and M3 when a human acted). [INCIDENT]**

- *Scope:* the `reserve` class; the actor check (§4.5); `SKIP LOCKED` conversion; the eviction
  "last" key; the `board.ownerReserve` setting.
- *AC:* §8.2.1 (the reserve half), §8.2.8.
- Why it is in the cut: with S3 alone a release-blocker plausibly waits 30-90 min (§4.4.6).
  `worker_slots` still binds when the story's project is full.

**S4b: The automatic `release_blocking` class. [DEFER]**

- *Reason:* S4a covers the need. It would amend #1747 (decided, §12 item 7: keep #1747).

**S5a: Caps as instance settings, live-editable and audited. [FOLLOW-UP]**

- *Scope:* §4.9 (the policy flag itself ships in S2).
- *AC:* an admin edit takes effect on the next decision; an audit row is written; lowering below
  in-flight drains with no eviction.

**S5b: Per-owner/per-workspace overrides and weights. [DEFER]**

**S6: The TLA+ `BoardAdmission` model and negatives. [FOLLOW-UP, recommended alongside S3]**

- *Scope:* §8.1.
- *AC:* `MC_BoardAdmission` passes; all six NEGs fail on their named property with the pinned
  trace shape; `models.tsv`, `negatives.tsv` and the README are updated.

**Not a story [DEFER]:** exact instance admission and cross-owner fair share.

**Minimum cut for the incident:** S1 → S2 → S3 + S4a. Recommended next: S2b (VERIFIED live need),
S6. (The former S7a-c cap-sizing stories were removed by the owner on 2026-12-30.)

---

## 12. Owner decisions

**Owner decision, 2026-12-30.** Items 1-4 and 7-9 are **DECIDED (owner, 2026-12-30)** as
proposed. Items 5 (spend), 6 (cap sizing) and 10 (a per-handoff agent cap) were **removed**,
together with the scope behind them (§5, §13.6). The numbers are kept, with gaps, so every
earlier cross-reference (§13) still points at the same item.

1. **Pause. DECIDED (owner, 2026-12-30): suspend.** Pause stops the worker's in-flight turn (the session is kept, not
   archived) and releases the seat at once. Resume re-admits through the controller and continues
   the same session. Idle-confirmed release is rejected, because a busy paused worker would hold
   its seat indefinitely and pause would stop meaning "stop".
   - **Caveat:** "pause stops" holds for opencode by code today. For pi it holds **only after the
     MF-F changes** (abort before HALT, a pause-mode abort that does not re-queue, no abort of a
     non-live session) (§4.7).
2. **Reserve. DECIDED (owner, 2026-12-30): yes,** in the incident cut, 1 seat, usable only when a **human** acted
   (§4.5).
3. **Human-answered waits. DECIDED (owner, 2026-12-30): the reserve is keyed on WHO
   answered, and the "no gap" claim is narrowed to coupling parks.**
   - *Manager/REST exit (M3):* the actor is the user (`actor.Kind` user on the REST/UI surface,
     not a delegated worker, R7). That is a human, so the reserve is usable.
   - *Coupling parks* (a question the worker's harness raised, answered in the session UI): the
     exit is M7, an accounted continuation that is never refused. **No gap here:** it never waits
     at the cap, so it never needs the reserve.
   - *Worker-declared waits* (`board_wait`, or a worker-set flag answered by a human): the worker
     resumes through **M8 on the agent surface**, so the reserve **cannot** apply. That is a
     remaining gap.
     - Should-fix 2 narrows it: M8 checks count caps only (no fairness belt). On denial it
       queues the row with the session kept and tells the worker "end your turn; a RESUME
       follows", so the story keeps its place instead of losing its session.
   - Detecting a human answer behind an agent-surface M8 would need the answer path to record
     its answerer (an `answered_by` on the ask). Whether that is feasible is **UNCONFIRMED**.
   - *Re-queued stories* (§13.7): a story a fail verdict or a drift re-entry put back in the
     backlog goes through `Admit` like any backlog story. It gets **no reserve unless a human
     acts** (a human `task_start` on it). The worker-declared-wait gap above is **unchanged** by
     the requeue.
4. **Continuations. DECIDED (owner, 2026-12-30), then SIMPLIFIED by the owner the same day
   (§13.7).** The fail-verdict bounce (M4) and the drift re-entry (M5) are no longer
   continuations: both re-queue the story to backlog, and its next claim is an ordinary
   `admitted` claim through every gate. **M7 is the only continuation.** The per-level bounds
   (§4.2 rule 4) simplify to:
   - project: `worker_slots` (no 2×);
   - owner: `C_O + reserve + P` (no +2; live 13 + P);
   - instance: `C_I + P` (no +2);
   - fleet: no slack.

   The original confirmations (M4/M5 obey the physical gates, the fresh-spawn fallback counts as
   `admitted`, the 2× / +2 bounds) are moot: there is nothing left for them to apply to; a
   fresh spawn is now simply the normal path of a re-queued story's claim.

   **M7 is unbounded by count, but human-paced:** each M7 is a human answering a question, so
   every level's worst case is its cap + P (§4.2).
5. *(Removed by the owner, 2026-12-30: spend/token-budget cap.)*
6. *(Removed by the owner, 2026-12-30: bottleneck-derived cap sizing. The per-owner claim cap stays
   an operator setting at its live value, 12; §7.)*
7. **#1747 (no priority field). DECIDED (owner, 2026-12-30): keep it.** The reserve is a surface- and actor-based
   admission class, not a per-story priority field. The deferred S4b is what would amend it
   (§4.5).
8. **What the 25-worker quota counts. DECIDED (owner, 2026-12-30): seat-holding claims only,** on three conditions
   (§4.7):
   1. the eviction victim predicate is the fleet form of `seatHeldWhere` (MF-C);
   2. the #1966 retainer (`board_worker_retention.go:4-30`) skips sessions referenced by any claim
      row;
      **Implemented (2026-12-30, tsk-thematic-cathedral-squeals):** the retainer never deletes a
      session that a non-terminal task (stage not `done`/`failed`) names as `assignee_session`
      or `implementer_session`, in raw-id or phrase form, whatever its age. The listing carries
      the signal (`WorkerSessionRow.ClaimReferenced`) and the pre-delete re-verification
      (`IsWorkerSession`) refuses it too. A shielded session still counts toward the cap. Pinned
      by `TestIntegration_WorkerRetentionNeverDeletesClaimReferencedSession` (PG, 55 sessions
      past a cap of 50). As a second safety net, the phantom reap and the chain check release a
      claim whose session is gone while its declared event-wait is still active (younger than
      EventWaitMax) without a strike (`session_lost_while_waiting`), and re-queue the story;

   3. a per-workspace `parked_sessions` gauge, plus an optional soft bound of 2 × WorkerCap claim
      rows on pi workspaces.
9. **Coupling parks. DECIDED (owner, 2026-12-30): keep `slots.go` ruling (a): coupling parks release their seat.**
   Seat-holding parks would recreate the #2636 stall, where parks held 4 of 8 seats forever.
   - Accepted with:
     - should-fix 1's bound and visibility (worst case bound + P; `coupling_parks{owner}`;
       `continuation_overshoot_total{level}`);
     - should-fix 3's statement (M7 at a full fleet causes a sweep eviction about 30 s later).
   - **Revisit trigger:** if `continuation_overshoot_total{level="owner"}` is ever non-zero,
     consider a short seat-hold window (about 10 min) for coupling parks. Within it the seat stays
     held for a fast answer; after it the seat releases as today.
10. *(Removed by the owner, 2026-12-30: per-handoff agent cap.)*

---

## 13. Review response

### 13.1 First review ("approve with changes", at `08b159894`)

| Point | Where addressed |
|---|---|
| §1.3.2 worse than written; the service.go:1937-1938 comment is false | §1.3.2, §1.3.3 |
| §1.2 the event-driven return comes first; the sweep ORDER BY is secondary | §1.2 items 1-2 |
| 2 replicas make the overshoot real | §1.3.1 (`values.yaml:29`, `reconciler.go:3222`) |
| 13 pokeDrive sites, not 15 | §1.2 item 1, §3 (re-counted: 13) |
| MF1 §1.5 VERIFIED + mechanism | §1.5: the writer table; heartbeat ≤ 1 renewal; applyRenewTx/applyLadderDeferTx/busy belt run after the pause skip, so they are not candidates; suspension freeze and pressure hold are the repeatable renewers; the live one is UNCONFIRMED (S2b reads `board_events`); the pause term goes on every renewal writer (§4.7) |
| MF2 §4.7 pause suspends; a denied resume is queued, never archived | §4.7 pause = suspend; M6 `queued`; ResumeProject per row; §4.2 class table |
| MF3 the eviction ruling preserved; the two eviction bugs | §1.3.4, §4.1, §4.4.4 `DriveOwner`, §4.7 quota eviction, §4.3 single census |
| MF4 lock argument: deadlock, probe under lock, effective instance lock, pool | §1.3.5, §4.6 items 1-4, §8.2.6 and §8.2.14 |
| MF5 gate on all classes, invariant on admitted | §4.4.4 and §4.2 |
| MF6 continuation bounds | §4.2 rules 1-4 |
| MF7 TLA+ fairness | §8.1: SF(Drive), per-seat WF(Release), bypass budget B, recycling, separate Census/Mint, unfair M2/M3, the flicker-safe property |
| MF8 negatives | §8.1 table: NEG_OwnerLockOff added; NEG_FlatCaps with endless W1 work; NEG_NoPriorityReserve reclassified as the action-property NEG_NoReserve; shapes pinned |
| MF9 S4a in the incident cut | §11 (S1 → S2 → S3 + S4a), §4.4.6, §4.5 |
| SF §7 `legacy` value, rollback, per-decision flag | §7 |
| SF the empty-project exclusion | §4.4.2 |
| SF M3 may use the reserve | §4.2, §4.5 |
| SF NULL = admitted + a claim_token-writer lint | §4.2, §4.3 |
| SF owner iteration in admitctl.go | §4.4.5 |
| SF #2625 is per workspace and separate | §1.7 |
| SF tokens not dollars; floor; budget_exhausted; overshoot bound | §5.2.1 |
| SF C_ci for coding stories only; runner limit still INFERRED | §5.3 |
| SF live cap 12; which value parity uses | §1.1, §7 |
| SF reserve counts against C_O and converts | §4.5 |
| Owner questions 1-7 written as PROPOSED | §12 items 1-7 (item 8 is new, raised by this revision) |

**Disagreements:** none on substance. Two refinements:

- **MF1's candidate list.** Code places applyRenewTx, applyLadderDeferTx and its busy-belt caller
  after the pause skip (`reconciler.go:1080`), so they cannot be the live renewer. The repeatable
  renewers with no pause term are the suspension freeze and the pressure hold. The doc says this
  rather than asserting the reviewer's candidates, and still adds the pause term to every writer
  as asked.
- **MF3 (b).** Moving the eviction onto the single census changes what the 25 counts (parked
  sessions no longer count). That is raised as owner decision 8, not silently assumed.

### 13.2 Second re-review (at `a2a27ffa8`; doc edits only, no re-architecture)

All anchors were re-verified against origin/main `5d1fa57aa` (re-fetched; unchanged). Where the
review's line numbers differed slightly from main, the doc cites main's.

| Point | Where addressed |
|---|---|
| Renewer narrowing judged correct | §1.5 notes the confirmation; the skip is cited as `reconciler.go:1078-1092` |
| **MF-A** coupling resume and worker retraction are ungated seat acquisitions | §1.5 rows 8-9 (stage query `reconciler.go:2461-2463`, resume query `:2572-2574`, write `:2649-2652`; retraction `stage.go:606-654`, eligibility `:212-230`); §3 M7/M8; §4.2 (M7 = accounted continuation, M8 = re-admission through fair share, denied ⇒ queued); §4.4.4; §4.7 (pause and `queued` terms, items 3-4); §8.1 competitors; NEG_ParkExitUngated; §8.2.15; owner decision 9 |
| **MF-B** the watchdog `freezeWorkspaceClaims` | §1.5 row 3 (`board_presence_watchdog.go:262-265`, `presence_freeze` at `:275`); §4.7 rule |
| **MF-C** `oldestQuotaVictim` predicate | §4.7 quota eviction (victim = fleet `seatHeldWhere`, `quota_evict.go:41-53`); §4.5; §8.2.17 |
| **MF-D** the sweep `rcQuotaEvictions` vs continuations | §4.2 rule 4 (no slack at the fleet; continuations count hard); §4.7 (same census and victim predicate, under the workspace lock, `quota_evict.go:140-200`); §4.6 lock order |
| **MF-E** evict before the grant; DriveOwner calls Admit; cap(workspace) | §4.4.4: `levels()` has no workspace entry (WorkerCap is physical, met by eviction); `DriveOwner` calls `Admit`; `claimInProject` order Admit → candidate → escalation → evict → grant; today's escalation commits at `engine.go:581`/`:623` after the eviction at `:492`; §8.2.18 |
| **MF-F** pi abort re-queues; HALT first; Abort spawns | §4.7 pause item 1 (abort then HALT; pause-mode abort holds the queue; skip non-live sessions; `pi/adapter.go:479-504`); §12 item 1 caveat; §8.2.20 |
| **MF-G** liveness property; budget B; agent task_start; competitors | §8.1: `□◇Eligible ⇒ ◇Admitted` checked directly; agent task_start through the fair-share belt (§4.4.4), so B covers human bypasses only, and liveness is stated conditional on them; M6, M7, M8 added as competitors |
| SF1 the queued state | §4.7 "The queued state": stage writes refused; fresh-spawn fallback counted `admitted`; the `queued` term on every in_progress ∧ claim_token writer, including the coupling stage at `reconciler.go:2461` |
| SF2 `convert_reserve` SKIP LOCKED; text; pool per replica; semaphore | §4.5, §4.6 (the rule is now stated as a requirement, not a fact); `MaxConns` 16 per replica, ≈13 of 16 worst case; semaphore = holders + waiters = 2 |
| SF3 §7 "decision-equivalent", what changes under legacy, rollback, flip race | §7 |
| SF4 per-level bounds; reserve inside the owner bound | §4.2 rule 4 table; §12 items 4 and 6 |
| SF5 `lock_timeout` | §4.6 CONFIRMED (PostgreSQL docs); test kept (§8.2.14); §10 |
| SF6 opencode abort never archives | §4.7 item 1 CONFIRMED (`opencode/adapter.go:612-624`; archiver `app.go:2176-2177`); pi OPEN; §10 |
| The renewer pin | §1.5: the event → writer mapping as S2b's first step, no result yet; MF-A's exits named as the leading candidates |
| A3 conflict | §12 item 3 revised: keyed on who acted; detection for M3; the session-UI answer resolved by M7's classification; the gap stated if that is rejected |
| A6 vs SF4 | §5.2 formula comment aligned (12 through S3; the 32 fuse only with S7a); §12 item 6 |
| A1 | §12 item 1 caveat (pi needs MF-F) |
| Q8 PROPOSED with three conditions | §12 item 8; §4.7 |

**Disagreements:** none. One design choice is a judgement call the owner may overturn: **M7 is
classified as an accounted continuation, not a gated re-admission.** The reason is that the
harness turn proceeds whatever the board decides, so a refusal would only undercount. The
alternative (coupling parks keep their seat) is owner decision 9.

### 13.3 The renewer pin (cluster side, after `c6d312a0b`)

Anchors re-verified against origin/main `5d1fa57aa` (re-fetched; unchanged).

| Point | Where addressed |
|---|---|
| The pin: the event-wait hold, in a pause race | §1.5: the opening bullets are corrected ("kept renewing" → renewed seconds before the pause); "The renewer, pinned" gives the timeline, what was ruled out, and the confidence ("pinned by log timing; event rows not read"); the user-auth `GET /api/v1/me/tasks/:id/events` confirmation (`router.go:2692-2695`) is in S2b |
| The event-wait hold in the §1.5 table | row 5 rewritten as the pinned writer (`event_wait_hold.go:187` write, event `event_wait_hold` / `reconciler:eventwaithold:<task>:<episode>`, `:105-106`, `:194-196`) |
| The latent bug: `freezeLeaseSQL` has no pause guard | §1.5 "The event-wait hold and paused rows"; §4.7 rule (`freezeLeaseSQL` + all four callers); S2b scope; §8.2.21 |
| The event-wait hold in §3 | §3 "Lapse renewals re-occupy a seat too": an extension of an admitted claim, not an admission; it gets the pause and `queued` terms |
| The event-wait hold in §8.1 | the `EventWaitHold` action; `PausedNeverRenewed`; new `NEG_PauseKeepsSeat` (the pinned live shape) |
| MF-A reconciled | §1.5: rows 8-9 were not the live renewer; the MF-A fixes stay |
| API not scraped; `board_lease_renewals_total` unobservable | §1.5 observability gap; S1 scope (enable the chart's API ServiceMonitor in ops-prod, or a VMServiceScrape) |

**Disagreement, recorded rather than asserted.** "`applyEventWaitHold` doesn't check `v.paused`"
is not what main does: `event_wait_hold.go:176` skips any victim with a non-empty
`ladderLapseReason`, which is `PausedLapse` for the scan-time effective pause
(`reconciler.go:3274-3277`), and RC1's victim rows are locked `FOR UPDATE` (`reconciler.go:871`).
So "a paused event-wait row is renewed every 45 min for up to 24 h" is not reachable per code
**for a task-level pause**. A project- or epic-level pause can land between scan and write,
because `FOR UPDATE OF t` locks only the task row. So for those the hold can renew once per
pause, at the racing sweep (narrowed per the third review's should-fix 5; §1.5).

The fix is kept anyway. The write-time guard is missing on `freezeLeaseSQL`, and two of its
callers (the suspension freeze and the pressure hold) have no decision-time pause check at all,
which **does** reach the 45-min-per-lapse, indefinite renewal the reviewer describes.

### 13.4 Third review ("approve with small changes", at `e5a8f881a`)

MF-A–G, should-fix 1-6 and the event-wait hold were accepted, and M7 and M8 are confirmed
disjoint (`stage.go:221-223`). Anchors were re-verified against origin/main `5d1fa57aa`
(re-fetched; unchanged).

| Point | Where addressed |
|---|---|
| **MF-1** the fairness belt refuses every non-pick agent dispatch | §4.4.4: `unfair()` denies only when the target is at or over its share **and** an eligible sibling is below its share; the belt applies to the drive and agent `task_start`; M8 has no belt. §8.1 re-checks MG: the new unconditional safety `NoOverShareWhileSiblingBelow`; liveness still holds but is conditional on finitely many bypasses between pick-driven handoffs, now including agent dispatch into under-share targets (not human-paced); an optional one-per-handoff agent cap is flagged, not adopted. Test §8.2.22 |
| SF1 M7's bound is per claim, not concurrent | §4.2: `AskEpisodeCap` default 3 (`presence.go:103`), per session, enforced only with a seam count (`reconciler.go:2687-2697`); pi `ask_episodes` UNCONFIRMED; the overshoot is P; worst cases owner 15 + P, CI `C_ci` + 1 + P, instance `C_I` + 2 + P; gauge `coupling_parks{owner}` (§4.8); M7 counted in B (§8.1); §12 items 4 and 6 |
| SF2 M8 denial | §4.2: count caps only; a non-retryable "queued: end your turn; a RESUME follows" plus the pause-mode abort; one representation (`claim_admission='queued'`, with `admission_queued_at` as its FIFO key under a CHECK, §4.3); §4.4.4 `queuedSQL` picks queued rows first, and `regrant` clears the flag with no new token; §3 M8 row; test §8.2.15 |
| SF3 fleet outside the drive | §4.4.4 (inline eviction in `Admit` for M3/M6/M8); §4.2 rule 1 (the fleet is a physical gate for M5) and the M7 statement (a sweep eviction about 30 s later); §4.7 table; human `task_start` refusal at a full fleet stated as intended (`engine.go:252-265`); test §8.2.23 |
| SF4 `freezeLeaseSQL` vs the in_review persona freeze | §1.5 and §4.7: split into `freezeLeaseInProgressSQL` (effective pause via `NOT EXISTS` over projects and epics, plus the `queued` term) and `freezeLeaseInReviewSQL` (unchanged, `reconciler.go:2015`); test §8.2.24 |
| SF5 `FOR UPDATE OF t` locks only the task row | §1.5 and §13.3 narrowed: a task-level pause cannot race; a project or epic pause can, renewing at most once; the conclusion stands |
| A3 | §12 item 3: "no gap" only for coupling parks; worker-declared waits answered by a human go through M8 on the agent surface (no reserve), narrowed by SF2; answerer detection UNCONFIRMED |
| A6 | §12 item 6: worst case 15 + P |
| A4 | §12 item 4: "M7 is unbounded by count, but human-paced" |
| Q9 | §12 item 9: keep ruling (a) (seat-holding parks would recreate the #2636 stall), with SF1's bound and gauge, SF3's statement, and a revisit (a ~10-min seat-hold window) if `continuation_overshoot_total{level="owner"}` is non-zero |

**Disagreements:** none.

### 13.5 Final check (at `6949547ef`)

| Point | Where addressed |
|---|---|
| Blocking 1: `NoOverShareWhileSiblingBelow` said "to or past" | §8.1 prose and property: "past its share" (`in_use'` `> s[c]`); taking c *to* its share is allowed, consistent with `unfair()` and §8.2.22 |
| Blocking 2: M8 missing from the exclusions | §8.1 prose ("continuations, M7, M8 and the human sites") and the property's exclusion list |
| Wiring note: `$3` dropped | §4.7 `freezeLeaseSQL` split: the three in_progress callers drop `$3`; the persona freeze keeps `StageInReview` |
| §10 assumption | widened to all bypass admissions, including agent dispatch into under-share targets |
| §4.4.2 bypass list | now matches §8.1's B (agent `task_start`, M7, M8 added) |
| §4.4.4 "under its share" | "under its share at every level on its path" |
| §8.1 optional cap without a §12 item | §12 item 10 (Q10): PROPOSED no; revisit if a manager's dispatch is observed delaying an under-share project |

### 13.6 Owner decision (2026-12-30)

Earlier rows in §13.1-13.5 that point at removed scope are kept as the review record. That
covers rows citing:

- §5's subsections or §12 items 5, 6 and 10;
- stories S7a-c;
- `C_ci` or the CI pool;
- the 32 fuse;
- `budget_exhausted` or the spend floor;
- the per-handoff agent cap (the "optional one-per-handoff" cap in §13.4's MF-1 row).

| Decision | Where applied |
|---|---|
| Q1-Q4, Q7-Q9 accepted as proposed | §12 items marked DECIDED (owner, 2026-12-30); in-text "proposed answer N" references now read "decided, §12 item N" |
| Q5 spend removed | the §5 spend sizing, the `budget_exhausted` reason (§4.8) and story S7b are deleted |
| Q6 cap sizing removed | the §5 bottleneck sizing, the 32 fuse, the C_ci CI pool (no longer a level in §4.1 or `levels()` in §4.4.4, and no longer a row in §4.2 rule 4), the instance rate-limit cap, and stories S7a and S7c are deleted. The per-owner cap stays an operator setting at 12 (§7); the controller enforces configured caps and does not derive them |
| Q10 removed | §12 item 10 and the §8.1 "optional tightening" bullet are deleted; the §8.1 liveness condition (bypasses finite) is kept |
| What was kept | §5 is a short "Out of scope / possible future work" note (spend- or CI-based caps only if demonstrated; tokens, not dollars; the 712-run / 95-open CI measurement) |
| What was simplified | the hierarchy is instance (existing global cap) → owner (configured claim cap) → workspace → project → epic; the M7 worst cases are owner 15 + P and instance `C_I` + 2 + P; G6 is removed; the summary, §9 and §10 are updated |

### 13.7 Owner simplification: a fail verdict re-queues to backlog (2026-12-30, `tsk-torrid-pulley-types`)

**Owner:** "why doesn't it go back to the backlog? It'd be picked up almost immediately again
since it has no blockers, and we can even prioritize requeued stories. That would simplify that
whole case away." The cluster-side review's six required additions were adopted with it. The
change ships in the same PR as this edit; the S2 story rebases onto it.

| Change | Where applied |
|---|---|
| A fail verdict ends the reviewer's claim and moves the story in_review → **backlog** (`requeue.go`, `verdictRequeueTx`); the latest fail findings lead the next worker's charter (`RenderVerdictChain`) | §1.4 (superseded note); §3 M4 row; §4.2 "The requeue"; §4.7 |
| RC2's closed-unmerged re-entry re-queues the same way (same key, cap, affinity) | §3 M5 row; §4.2; §4.7 fleet table |
| #2720's slot-gate exemption removed; no-strike for refused verdicts and the refusal reporting kept | §1.4; §3 (`slots.go` enforcement list); §4.2 health invariant (`verdict_bounces` allowance gone) |
| Requeue ordering is a within-project key in `candidateSQL`, `(requeued_at IS NULL), COALESCE(requeued_at, created_at), id`; not a priority field (#1747, §12 item 7 stand); `pick` unchanged | §4.1 tree; §4.2; §4.4.4 `claimInProject` |
| Per-story review-round cap (`ReviewRoundCap`, default 5); at the cap the story lands `failed`, `pending_origin='escalated'`, "review-round cap reached" | §1.4; §4.2 |
| A requeue is not a failure (no `failure_count`); its next claim consumes no attempt; the review-round cap bounds review loops | §4.2 "Accounting" |
| Affinity: resume `implementer_session` unless provably gone, otherwise a fresh spawn (`admitted`); never a wait. The dead-implementer fallback (`stage.go:538-553`) is deleted | §4.2; §4.7 queued-state fallback wording |
| A running implementer turn gets the pause-mode abort (abort, then HALT) before the row moves | §4.2 |
| A requeued story goes through `Admit` like any backlog story, with no reserve unless a human acts; Q3's worker-declared-wait gap unchanged | §4.2; §12 item 3 |
| **M4 and M5 leave the continuation class; M7 is the only continuation** | §3; §4.2 class table and rules; §4.4.3 bypass list; §4.4.4; §4.6 lock order; §4.7; §7; §12 item 4 |
| Bounds simplify: project = `worker_slots` (no 2×), owner = `C_O + reserve + P` (no +2; live 13 + P), instance = `C_I + P` | §4.2 rule 4; §7 cap value; §12 item 4 |
| Deleted with M4/M5: rules 1-3 of §4.2, `continuation_credit`, `continuation_pending_at`, the `continuation_pending` waiting code | §4.2; §4.3; §4.8 |
| §8.1: `Bounce`/`DriftReentry` → `Requeue`; M4/M5 out of budget B; `OneContinuationPerAdmission`, `BounceEventuallyLands` and `NEG_BounceGated` deleted (six NEGs remain) | §8.1; §11 S6 |
| §8.2: test 9 removed (number kept; its replacement ships with this change); tests 6, 17, 23 reworded | §8.2; §11 S2 AC |
| TLA+: `SprintBoard.tla`'s fail transition is in_review → backlog (`FailRequeue`, `RoundCapTerminus`), with `RequeuePriority`, `RequeuedEventuallyRepicked` and born-red `NEG_RequeueNeverRepicked`; `RequeueFairness.tla` checks both directions (a re-queued story is re-picked; a never-started one is not starved), born-red `NEG_RequeueUncapped` | §8.1 liveness note; `spec/tla/README.md` |

**Why M7 and M8 do not simplify too.** M7 cannot be a requeue: when a human answers the
worker's question, the worker's turn is already running, so the board can only account for it.
M8 is already a re-admission whose denial queues the row with its session kept. Neither changes.

Earlier rows in §13.1-13.6 that cite M4/M5 continuations, `continuation_credit`,
`continuation_pending`, `NEG_BounceGated`, the 2× project bound or the 15 + P owner worst case
are kept as the review record.
