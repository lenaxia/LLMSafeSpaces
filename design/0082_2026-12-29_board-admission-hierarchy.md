# Board admission: one controller over a quota hierarchy (owner → workspace → project → epic), weighted fair share, bottleneck-derived caps

**Status:** design, revised (2026-12-29) after the cluster-side review ("approve with changes";
the review response is §13). No implementation in this PR. Proposed by the cluster-side reviewer
at the owner's request for "an architecturally robust fix, not a bigger number".
**Incident:** v0.44.82, 2026-12-29. Release-blocking story `tsk-insular-teapot-tasks` sat ready
for 40+ min in a new 1-slot project at 0/1 slots, held by the per-user claim cap. The same cap
starved `tsk-valued-echo-blooms` in workspace aacdc929 (1 of 5 project slots used).
**Related:**
- board story `tsk-salted-hurdle-covers` (exempt the verdict bounce from the slot gate);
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
  project → epic. Each part of the tree that has ready work gets at least one seat. A freed seat
  goes to whoever is furthest below their fair share. Running workers are never stopped to make
  room; the existing workspace quota eviction stays exactly as you ruled on 12-21.
- **Release-blockers.** `task_start` from the human surface may use one reserved seat above your
  cap. This is now part of the incident fix: with fair share alone, a release-blocker could still
  plausibly wait 30-90 min.
- **Pause** (proposed): pause stops the worker's current turn, keeps its session and releases the
  seat at once. Resume puts it back in line through the controller and continues the same
  session.
- **What the cap should be.** Not a fixed count. Each limit should come from the thing that
  actually runs out: model spend, CI runners, pod pressure, provider rate limits. Keep 12 until
  fair share ships; 32 becomes a runaway fuse only once the CI limit exists.
- **What the incident needs:** S1 (say who holds the seats), S2 (one controller), S3 (fair
  share) and S4a (the human reserve). Everything else can be cut (§11). Your open decisions,
  each with a proposed answer, are in §12.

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

### 1.4 The verdict bounce (same family)

- A reviewer's fail verdict (in_review → in_progress, `pkg/board/stage.go:494-557`) mints a story
  claim through `storyClaimGateTx` (`stage.go:529-537`).
- In a full project it is refused loudly with `GuardBackpressure` ("the bounce re-claim refuses
  until a story completes"). The reviewer retries, the retries count as strikes, and reviewers
  loop.
- `tsk-salted-hurdle-covers` exempts the bounce from the slot gate.
- The owner cap already exempts it (`service.go:1931-1934`: "A bounce continues a story that was
  already admitted"). The slot gate does not, so the two caps disagree about the same mint.
- **CODE:** there is no bounce-count or review-round cap anywhere in `pkg/board`, so nothing
  bounds how many times one story can come back this way (§4.2).

### 1.5 A paused in_progress row keeps its seat and its lease (VERIFIED)

- **VERIFIED, MEASURED** (live, cluster-side reviewer, 2026-12-29 13:11 PT).
  `tsk-mild-signal-types` and `tsk-valued-scroll-notices` were paused, still held **live leases
  that kept renewing**, kept heartbeating, and kept their seats. A paused row does **not**
  reliably lapse within 45 min.
- **CODE, occupancy.** `slotOccupancyWhere` (`slots.go:162-165`) has no `paused` term, and neither
  do `fleetOccupancyWhere` (`slots.go:170-173`) nor the owner census.
- **CODE, the stated contract.** Pause says "LAPSE, not freeze": "a paused row takes NO nudge
  and NO renewal … A long pause lapses naturally at its next expiry sweep" (`pause.go:14-20`). The
  ladder honours this: in rc1Reclaims, `ladderLapseReason` routes a paused victim straight to the
  reclaim write (`reconciler.go:1080-1092`, `:3274-3282`).
- **CODE, but the pass runs lease writers before that skip, and two of them have no pause term.**
  RC1's victims are lapsed in_progress rows (`reconciler.go:869-870`). In order:

| Order | Writer | Pause term? | Reachable by a paused row? |
|---|---|---|---|
| 1 | Suspension freeze `freezeLeaseSQL` (`reconciler.go:911-922`, SQL `suspend.go:118-121`) | **none** | **yes**, in a suspended workspace: renewed by a full lease on every lapse, indefinitely |
| 2 | Channel-down freeze (`reconciler.go:964-972`) | `AND NOT paused` (task flag only) | no for a task pause; **yes** for an epic or project pause |
| 3 | Pressure hold `applyPressureHold` (`reconciler.go:1014`, write `pressure_hold.go:113-120`) | **none** | **yes**, while the workspace's board backpressure state is held: renewed on every lapse, indefinitely |
| 4 | Event-wait hold (`reconciler.go:1030`; `event_wait_hold.go:175-177` skips on `ladderLapseReason`) | via the lapse reason | no |
| 5 | Ladder arms: renew `applyRenewTx` (`reconciler.go:1205`, write `:3321-3328`); R4 deferral and the busy belt `applyLadderDeferTx` (only caller `reconciler.go:1288`, write `ladder_v3.go:833-836`); nudge stamp (`reconciler.go:3422`, write `:3543-3546`) | none in the SQL | no: they are decided after the `reconciler.go:1080` skip |
| 6 | Heartbeat response arm (`stage.go:1353-1365`) | none | **at most once**: it needs `nudge_id IS NOT NULL`, which on a paused row can only be a sentinel armed before the pause, and a renewing response clears it |
| — | Spawn stamp (`stamp.go:203-205`); pending retraction (`stage.go:639`); pendingCoupling resume (`reconciler.go:2649-2652`) | none | mint-time or pending-only, not a paused-row path |

  - **UNCONFIRMED, the live renewer.** Per code, only writers 1 and 3 can renew a task-paused row
    repeatedly. Writer 2 can do so too for an epic or project pause. The busy-belt caller the
    reviewer names is the `applyLadderDeferTx` site at `reconciler.go:1288` (`busyOnly=true`),
    which runs after the pause skip, so it is not a candidate.
  - Which writer actually fired for the two rows is not confirmed. Their `board_events` would show
    it (`ActionPressureHold`, `pressure_hold.go:127-129`, or the freeze's event). Both rows have
    since been resumed (board read, 2026-12-29).
  - S2b's first step is to read those events and pin the writer with a born-red test.
- **The design's answer** (§4.7) does not depend on which writer it was:
  - every lease-renewal write gains the **effective-pause** term the reconciler already computes
    (`t.paused OR p.paused OR e.status='paused'`, `reconciler.go:831`; the same predicate as
    `effectivePausedTx`, `stage.go:1530-1542`);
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
    reuses only its `session_origins.origin='worker'` marker, for spend measurement (§5.2.1).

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
- **G6.** Limits are derived from the bottlenecks they protect (§5), not chosen as counts.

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
| M4 | `bounceTx` (fail verdict, in_review → in_progress) | `stage.go:1117-1146` | project gate, refused loudly (`stage.go:529-537`) | `continuation` (§4.2 bounds); the dead-implementer fallback (`stage.go:538-553`) is `admitted` |
| M5 | `rc2Drift` re-entry (in_review → in_progress, reconciler) | `reconciler.go:2985-3000` | project gate, skip this sweep | `continuation` (§4.2 bounds) |
| M6 | **new:** resume of a paused claimed row | `ResumeTask`/project/epic resume (`pause.go:86`, `:131`) | none today (the lease just continues) | `admitted` (re-admission); denied ⇒ queued, session kept (§4.7) |
| R1 | `personaClaimMintTx` (reviewer at review entry, wrap-up) | `persona.go:359-389` | spawn admission only (`persona.go:368`) | unchanged: fleet member, not a story seat |
| R2 | `rc1PersonaClaims` re-arm | `reconciler.go:1959` | spawn admission | unchanged |

- The `slots.go:113-140` enforcement list (sites 1-5) matches M1-M5.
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
instance          capacity C_I  = GlobalClaimCap (64), a fuse; §5.5 derives it later
└─ owner          capacity C_O  = owner cap (12 live); §5: min(fuse 32, spend, CI)
   └─ workspace   story seats: share of C_O; physical gates: WorkerCap fleet (with eviction),
   │              spawn admission, suspension
      └─ project  capacity C_P  = worker_slots (unchanged); CI pool membership (§5.3)
         └─ epic  existing DRR (deficit < quantum, min vft): unchanged
            └─ story  FIFO (engine.go:92): unchanged, except queued resumes first (§4.7)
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
  bind every class, including continuations (§4.2).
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
| `admitted` | M1, M2, M3, M6, M4's fresh-spawn fallback | yes | yes | yes |
| `continuation` | M4 (bounce to the live implementer), M5 | **no**, within the bound below | **yes** | yes |
| `reserve` | M2 and M3 from the human surface, when the owner level is full (§4.5) | against the reserve only | yes | yes |
| `queued` | M6 when re-admission is denied (§4.7) | n/a: holds **no** seat | n/a | **no** |

- **`NULL` means `admitted`.** Rows minted by binaries older than this change, or by a writer the
  migration missed, count as admitted: the safe direction.
- A lint lists every writer of `claim_token` and fails if one does not also set `claim_admission`,
  the same shape as #2577's `txacquire` lint (`797c92674`). S2 ships it.

**Continuations: why, and the bound.**

*Why ungated.*
- The story was admitted when its implementer claim was minted. It gave up only the
  implementer's seat at review entry (`slots.go:28-31`).
- Gating the return loops reviewers into strikes (§1.4) and strands a reviewed story with its
  implementer idle (`service.go:1931-1934`).

*The rules (the reviewer's must-fix 6):*
1. **Continuations bypass count caps only.** They never bypass the physical gates: spawn
   admission (`admission.go:62`), suspension, project cooldown.
   - When a physical gate blocks, the verdict still commits. The row stays in_review with the
     reviewer's claim ended and is marked `continuation_pending_at`.
   - The drive mints pending continuations ahead of new admissions once the gate opens. The
     reviewer gets no strike.
2. **The dead-implementer fallback is `admitted`.** When the implementer is provably gone
   (`stage.go:538-553`), the bounce falls back to a **fresh spawn**. That is new work, so it
   passes the controller. If denied, the row is marked `continuation_pending_at` as in rule 1 and
   waits for a seat like any admission.
3. **At most one continuation per story per admission.** A new column
   `tasks.continuation_credit boolean` is set `true` by every `admitted`/`reserve` mint and
   consumed by the first continuation. A second bounce after that is gated as `admitted`.
   pkg/board has no bounce or round cap (§1.4), so without this a single story could loop
   ungated forever.
4. **The aggregate bound at every level L:** `in_use(L) ≤ 2 · cap(L)`. A continuation that would
   cross this waits as in rule 1.
   - Since admissions gate on `in_use < cap` over **all** classes (§4.4.4), every seat above
     `cap(L)` is a continuation.
   - Each continuation needs an unconsumed credit, so overshoot ≤ min(credit-holding in_review
     stories under L, cap(L)).
   - Overshoot only drains: nothing new is admitted at L until `in_use(L) < cap(L)`.

*The health invariant.* It moves from `in_use ≤ worker_slots` (`slotGateCondition`,
`slots.go:210-224`) to:

- `admitted_in_use ≤ worker_slots`, where admitted_in_use counts the `admitted` and `reserve`
  classes, plus
- `in_use ≤ 2 · worker_slots`.

`continuation_in_use` is reported next to them. "Impossible by construction" still holds for the
classes the gate controls.

**Why the pending exit (M3) is a re-admission.**

- The park returned its seat to the pool (`slots.go:36-42`), and a park can last days. Treating
  every resume as a continuation would let an unbounded number of returning parks overshoot.
- It keeps today's graceful degrade: if refused, the flag still clears and the row parks ready
  (`stage.go:676-689`).
- **Behaviour change:** M3 now also respects the owner level, which it skips today. A
  human-answered question that then waits at the cap would be a visible regression, so an M3 exit
  from the **human surface** may use the reserve (§4.5; proposed answer 3, §12).

### 4.3 Data model and migrations

**Migration `0000NN_board_admission` (S2):**

```sql
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS claim_admission text
  CHECK (claim_admission IN ('admitted','continuation','reserve','queued'));
-- NULL reads as 'admitted' everywhere (old binaries, missed writers — the safe direction).
-- Set at every mint (M1-M6), cleared wherever claim_token is cleared; the claim_token-writer
-- lint (§4.2) enforces the pairing.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS continuation_credit boolean NOT NULL DEFAULT false;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS continuation_pending_at timestamptz;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS admission_queued_at timestamptz;  -- M6 denied (§4.7)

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
  today's census counts. `continuation_credit` defaults to `false`, so an in_review row that
  existed before the migration bounces as a gated admission once. That is the conservative
  direction, and S2's PG suite pins it.
- **Down-migration:** drops the columns and the table. Old binaries ignore them.

**Deferred migrations.** S4b: `tasks.priority_class`. S5b: `board_admission_limits` (scope_kind,
scope_id, max_seats, weight, reserve, updated_by, updated_at; a project's cap stays
`worker_slots`). The shapes are as in the first revision of this doc; neither is in the incident
cut.

**The single census (G1).**

- One owner-scoped query per decision. Grouped per (workspace, project), it returns:
  - `in_use` and `admitted_in_use` by class;
  - `ready`: the `candidateSQL` predicate as a count, plus queued resumes and pending
    continuations;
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

- Bypass mints (M2, M3, M6, continuations) do not go through `pick` and can take seats in
  between.
- So the bound holds in pick-driven handoffs, and the wall-clock bound needs a bounded bypass rate.
  §8.1 models the bypass budget explicitly.

#### 4.4.4 The admission decision

```
Admit(tx, owner, class, origin, target):      # target = project (M1 via pick; M2/M3/M6 given)
  acquire_owner_lock(tx, owner, origin)        # §4.6: try-lock for the drive,
                                               #   lock_timeout for HTTP callers
  K ← census(tx, owner)                        # one query, §4.3
  if K.instance_in_use ≥ C_I: return Deny(instance, holders)
  for lvl in [owner, workspace(target), target]:
     if K.in_use(lvl) ≥ cap(lvl):              # ALL classes: overshoot drains
        if class = reserve ∧ lvl = owner ∧ K.reserve_in_use(owner) < reserve(owner): continue
        return Deny(lvl, holders(lvl))
  if not physical_ok_recheck(target.workspace): # the chosen workspace only, cached sample (§4.6)
     return Deny(<the gate>, …)
  if origin = drive ∧ pick(owner, X) ≠ target:  # belt: the drive asked pick() first
     return Deny(fair_share, next = pick(owner, X))
  convert_reserve(tx, owner, K)                 # §4.5
  stamp last_admitted_at(owner, workspace, project)
  return Allow(class)
```

- **Gate and invariant are deliberately different (must-fix 5).**
  - The gate compares `in_use` over **all** classes, so continuation overshoot drains: nothing new
    is admitted at a level until it is back under its cap.
  - The invariant constrains only the `admitted` and `reserve` classes (§4.2).
- **Manual and re-admission skip the fair-share belt.** M2 is an explicit owner decision; M3 and
  M6 return a story the owner already admitted. All three obey every cap.

**The drive is owner-keyed:**

```
DriveOwner(owner):                       # replaces per-workspace ClaimNext loops
  X ← ∅
  for n < 64:
    tx ← begin
    if not pg_try_advisory_xact_lock(owner_key): mark_dirty(owner); rollback; return  # §4.6
    K ← census(tx, owner)
    p ← pick(owner, X) over K (cached physical verdicts)
    if p = ⊥: commit; break
    physical_ok_recheck(p.workspace) or (X ← X ∪ projects(p.workspace); rollback; continue)
    workspace_lock(tx, p.workspace)
    r ← claimInProject(tx, p, K)        # evict-if-fleet-full (single census, SKIP LOCKED victim),
                                        # candidateSQL, escalation, grant with
                                        # claim_admission='admitted', continuation_credit=true, DRR
    if r = project_empty: X ← X ∪ {p}; rollback; continue
    commit; spawnAfter                  # unchanged: spawn after commit (engine.go:723-725)
```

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

**S4a: a 1-seat owner reserve, human surface only. In the incident cut.**

- **Who may use it.** M2 (`task_start`) and M3 (the pending exit), only when `actor.Surface` is
  the human REST/UI surface. Workers delegate as the owner (R7) and must not spend it.
- **When.** Only when the owner level is full. Every other cap still binds: project
  `worker_slots`, the physical gates, instance.
- **Size.** `reserve(owner)`, default 1.
- **A reserve seat counts against `C_O`.** `in_use(owner)` includes it, so while it is held the
  owner is at `C_O + 1` and nothing new is admitted until `in_use(owner) < C_O` again.
- **Conversion, so the reserve frees again.** In every admission transaction, under the owner
  lock (`convert_reserve` in §4.4.4), while `reserve_in_use(owner) > 0` and `in_use(owner) − 1 <
  C_O`:
  - the oldest `reserve` row becomes `admitted` (`UPDATE … SET claim_admission='admitted'`);
  - an audit event `reserve_converted` is written.

  The same conversion runs in the sweep, so it happens even without admissions.
- **Not a priority field.** No ordering lever is added, and #1747's "No priority field"
  (`engine.go:74-77`) stands (proposed answer 7). The reserve is a surface-based admission class
  on a story the human already named.
- **Quota eviction.** The eviction picks the oldest live worker (`quota_evict.go:41-54`). S4a adds
  `claim_admission = 'reserve'` as a "last" sort key, ahead of the existing pending-last key.
  Reserve workers are evicted last, not exempt, so the eviction stays total.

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
then the chosen workspace's existing lock: **owner → workspace**, then rows `SKIP LOCKED` only.

**Why one owner lock is correct.**

- Every level the incident and G1-G3 need lies inside one owner's subtree (§3).
- One owner lock makes census-then-mint atomic for the whole decision. That closes §1.3.1 and
  §1.3.2.

**What the first revision got wrong** (reviewer must-fix 4, all confirmed from code):

1. **The eviction blocks on rows under the advisory lock**, which deadlocks against the gated
   mints (§1.3.5). Fix: the victim select becomes `… FOR UPDATE OF t SKIP LOCKED LIMIT 1`, and a
   locked victim is skipped in favour of the next oldest.
   - If every victim is locked, the eviction is skipped this pass and the mint proceeds only if
     the fleet has room. Otherwise it returns `fleet_busy` and the project joins `X` (§4.4.2).
   - Belt: a 40P01 in an admission transaction is retried once, then left to the sweep.
2. **The lock was held across slow consults.** Today `admissionDeferred` can run the CRD memory
   probe for up to 2 s (`crdMemoryProbeBudget`, `admission.go:78-88`) while holding the workspace
   lock. Under an owner lock covering N workspaces, that would be up to N × 2 s.
   - Fix: **eligibility is computed from cached verdicts outside the lock.** That means the
     pressure sample, the suspension snapshot (`suspendSnapshot`) and the CRD-probe result, which
     is probed before the transaction and cached for one sweep.
   - Under the lock, only the **chosen** workspace is re-checked, and only against the cached
     sample. The lock is held for the census, the re-check and the mint, with no network I/O.
3. **On a single-owner instance, the owner lock is effectively an instance lock across both
   replicas.** That is accepted: decisions are short once item 2 holds. But no caller may *wait*
   on it unboundedly:
   - **Drive callers** (event drive, sweep) use `pg_try_advisory_xact_lock`. On failure they mark
     the owner dirty and return. The holder re-runs `pick` before releasing, so a concurrent
     release's seat is served by the holder's loop.
     - The narrow window is a release that commits after the holder's last `pick` = ⊥ and whose
       try-lock fails. It is covered by a one-shot re-poke after 1 s and, as the final backstop,
       the 30 s sweep.
   - **HTTP callers** (M2, M3, M6, inside a request) use the blocking lock with `SET LOCAL
     lock_timeout = '2s'`. On SQLSTATE 55P03 they return a retryable 409 ("admission busy — retry").
     **UNCONFIRMED here**, to be pinned by a test: that `lock_timeout` bounds
     `pg_advisory_xact_lock` waits.
4. **The pool.** The board pool is `MaxConns = 16` (`api/internal/app/app.go:1814-1830`, the
   #2535 fix).
   - Every waiter holds a connection while it waits, and HTTP waiters are otherwise unbounded. That
     can starve the renewal plane and cause mass lease lapse, the #2535 shape.
   - Fix: try-lock for drives (no waiting); `lock_timeout` for HTTP; and a per-replica semaphore of
     **2** concurrent HTTP admission waiters (beyond it: the same retryable 409 without touching
     the pool).
   - Worst case: 2 replicas × (1 drive + 2 HTTP) = 6 connections on admission, under the 16 shared
     with the renewal plane.

**Lock order.** owner → workspace → rows (`SKIP LOCKED` only, including the eviction victim).

- M3 and M6 hold their task row first, then take owner → workspace. This is safe because no
  advisory holder now blocks on any row (item 1).
- M4 and M5 take no admission lock. They read the census without it and accept the bounded
  transient overshoot (§4.2).

**The instance level stays a fuse, deliberately not exact.**

- Admissions of different owners do not share a lock, so `GlobalClaimCap` can be overshot by at
  most (number of owners admitting concurrently − 1). That is no worse than today's (concurrent
  workspaces − 1).
- **Scope flag:** exact instance admission and fair share across owners are deferred (no evidence
  of cross-owner contention).

**Alternatives rejected.**

- *SERIALIZABLE census:* predicate reads span all of an owner's rows, so expect frequent 40001
  retries in the hot path. The board is READ COMMITTED with advisory locks everywhere
  (`engine.go:449-461`).
- *A seat-ledger table:* a second source of truth, which reopens #2636's drift class.
- *An instance-wide lock:* exact, but it serializes all tenants.

### 4.7 Interactions

**Leases.**

- A lapsed lease never occupies (`slots.go:43-47`).
- All comparisons use the database `now()`, fixed per transaction.
- The controller mints leases exactly as today. **Every lease-renewal write gains the
  effective-pause term and the `queued` term** (below). That narrows design 0073's writer set and
  adds no writer.

**pending_input.** Unchanged: a park releases its seat (`slots.go:36-42`). The exit is a
re-admission (M3, §4.2) and may use the human reserve.

**Pause = suspend** (proposed answer 1, §12):

1. **At pause:**
   - set the flag (task, epic or project; effective pause as at `reconciler.go:831`);
   - deliver HALT as today (`pause.go:72`, `:168`);
   - **abort the in-flight turn** through the existing abort seam `WorkerAborter`
     (`pkg/board/ids.go:308-314`, "Rides the existing interrupt seam … the V1 session abort";
     installed at `api/internal/app/app.go:2170`).

   The abort interrupts the turn. It does **not** archive the session; **UNCONFIRMED** that the
   production aborter never archives, and S2b pins it.
2. **The seat releases at once:** `seatHeldWhere` excludes effectively paused rows (§4.3).
   - *Residual:* if the abort delivery fails, the worker may run uncounted until a retry lands.
     The sweep re-sends the abort to paused rows whose presence shows `mid_turn` (design 0073
     §3), and a metric counts abort failures.
   - Forward stage writes are refused while paused (`pause.go:11-12`), so the story cannot advance
     meanwhile.
3. **While paused, the row is parked like a pending_input park**, not left to lapse:
   - excluded from RC1's victim scan (add the effective-pause term beside `NOT t.pending_input`
     at `reconciler.go:869`);
   - and from **every** lease-renewal write (§1.5's table: `freezeLeaseSQL`, the pressure hold,
     the channel-down freeze, applyRenewTx, applyLadderDeferTx, the nudge stamp and the
     heartbeat response arm all gain the effective-pause term);
   - the claim token and session are kept.

   This replaces pause.go's "LAPSE, not freeze" contract (`pause.go:14-24`), which the live
   evidence showed was not holding anyway (§1.5).
4. **Resume = re-admission through the controller (M6).** Each row of a resumed task, epic or
   project calls `Admit(class=admitted, origin=resume)` **individually**, in FIFO order.
   - **Allowed:** re-arm the lease, set `claim_admission='admitted'`, deliver RESUME to the **same
     session** (`pause.go:109`).
   - **Denied:** the row becomes **queued, with its session kept**:
     - `claim_admission='queued'`, `admission_queued_at=now()`;
     - the paused flag cleared, the claim token kept, the session not archived;
     - no seat held, no lease renewal, not an RC1 victim;
     - `waiting_on` names the holder.

     The drive admits queued rows of a project **ahead of** its backlog FIFO, because they were
     admitted before. On admission, the same allowed path runs.
   - **ResumeProject under contention** therefore admits as many rows as there are seats and
     queues the rest. **None is archived.** The first revision's "release the claim and archive
     the session" would have archived every paused row but the first.
   - **Interaction, INFERRED:** the idle-suspend board veto (#2399, `ce1e7ca2d`) lets pending rows
     veto automatic idle-suspend. Whether paused or queued parks should also veto is a follow-up
     question, not decided here.

**in_review reviewer claims.** Unchanged. They are fleet members, not story seats
(`slots.go:27-35`), and are gated by spawn admission (`persona.go:368`). They count in the fleet
census that triggers the eviction.

**Verdict bounce and drift re-entry.** Continuations within §4.2's four rules. This subsumes
`tsk-salted-hurdle-covers`, which can land first on its own.

**The quota eviction: the owner's ruling preserved, two bugs fixed** (must-fix 3).

- `claimInProject` runs the eviction **only after** `Admit` has allowed the mint. A full fleet
  never makes a workspace ineligible: it makes the mint evict first, exactly as ruled 12-21.
- That fixes §1.3.4 (a): no eviction is followed by `capped` or a deferral, because those are
  decided first.
- The trigger uses the **single census**' fleet count: live lease, not pending, not paused, not
  queued (§4.3). That fixes §1.3.4 (b): no live worker is evicted while the gate's count says the
  fleet has room.
- **Behaviour change:** parked and lapsed sessions no longer count toward the 25. Bounding kept
  worker *sessions* is the #1966 worker retainer's job, not the admission fleet cap's. If the
  owner intended the 25 to include parked sessions, that is a ruling to confirm (§12 item 8).
- The victim select gains `SKIP LOCKED` (§4.6, item 1).

**Other reaps** (RC1 lapse, phantom reap, adoption force-clear): each is a release site and pokes
the owner.

**Spawn admission, suspension and cooldowns.** These are `physical_ok` terms, read from cached
verdicts and re-checked for the chosen workspace. A deferral is still logged at the decision
(`admission.go`, "never silent").

**Draft, paused and inactive epics and projects.** Structural exclusions: `ready = 0` for the
node, so no floor. They still appear in `waiting_reasons` (§4.8).

### 4.8 Observability

**`waiting_on` lists every reason.**

- New `waiting_reasons: [{code, detail}]` on the task read lists **every** gate that currently
  blocks the row, structural (`epic_draft`, …) and capacity together.
- `waiting_on` / `waiting_detail` keep today's single value for wire compatibility.
- New codes:
  - `project_slots` (missing today, §1.6);
  - `fair_share` (names the next recipient);
  - `admission_queued` (a denied resume);
  - `continuation_pending` (a bounce held by a physical gate or the 2× bound);
  - `budget_exhausted` (§5.2.1).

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

## 5. Sizing the limits: bottleneck-derived caps

### 5.1 A flat per-owner count is the wrong control

A seat is not expensive in itself: **REVIEWER**, a worker process is about 0.1 GB. What a seat
consumes is:

- model spend;
- CI throughput;
- pod build and test resources;
- provider rate limits.

"8" (now 12) per owner stands in for all four and fits none of them. Each limit should come from
its bottleneck, and the per-owner count stays only as a **runaway fuse** (32).

### 5.2 Mapping onto the tree

Each bottleneck is attached to the lowest node that contains all its consumers. That node's
capacity is the minimum of its contributions, and fair share (§4.4) divides it. These are
capacities in one tree, **not extra independent flat checks**.

| Bottleneck | Node | Contribution | Exists today? |
|---|---|---|---|
| Model spend | owner | `C_spend` (§5.2.1) | no |
| CI runners for repo R | a **pool** over the projects whose stories are coding stories pushing to R (§5.3) | `C_ci(R)` | no |
| Pod pressure / memory | workspace | `physical_ok` (§5.4) | **yes**, `admission.go` |
| Provider RPM/TPM | instance | `C_rl` (§5.5) | no (fuse 64) |
| Runaway fuse | owner | 32 | replaces 12, **only together with `C_ci`** (proposed answer 6) |

```
C_O = min(32, C_spend)            # C_spend absent ⇒ ∞; until S7a ships, C_O = 12 (live)
pool(R) capacity = C_ci(R)        # divided by alloc() among its member projects
C_I = min(64, C_rl)
```

#### 5.2.1 Spend: a per-owner token budget, enforced as a burn rate

**Unit: tokens, not dollars, until cost data exists** (proposed answer 5).

- `usage_events` stores **tokens** per owner and workspace, with `session_id`/`model_id`
  metadata (`api/internal/handlers/proxy_usagestream.go:149-189`).
- `CostUSD` goes only to `llmsafespaces_inference_cost_dollars_total`, a fleet estimate with no
  owner or workspace label (`api/internal/services/metrics/metrics.go:219-222`, `:236-241`).
- The design therefore builds on the existing per-owner `llm_tokens` quota (metering
  `CheckQuota`, enforced at the API proxy, `api/internal/handlers/proxy.go:482-512`). Its limit
  is the owner's period allowance.

```
C_spend = max(1, floor( allowance_rate / tokens_per_worker_hour ))
allowance_rate = (period_allowance − used_so_far) / hours_left_in_period    # pace-based
```

- **Measured.** `tokens_per_worker_hour` = Σ `llm_tokens` of worker sessions
  (`session_origins.origin='worker'`) ÷ Σ worker claim-hours, over a trailing 7 days.
- **Default when unmeasured or unset:** no allowance configured means no `C_spend` term (fuse
  only).
- **Floor and reason.** `C_spend ≥ 1`. When the pace term is 0 (allowance used up), the owner keeps
  one seat, and `waiting_reasons` carries `budget_exhausted` naming the period and the usage. An
  overspend never freezes the owner at 0 admissions.
  - The hard stop, if the owner wants one, is the existing `llm_tokens` quota at the proxy.
  - **UNVERIFIED:** whether board workers' model calls pass through that proxy gate.
- **Admission-lag overshoot bound.** Admission controls starts, not consumption. At most the
  seats already in flight keep spending:
  `overshoot ≤ in_use(owner) × tokens_per_worker_hour × T_claim`, where `T_claim` is the measured
  mean claim duration.
  - With the reserve held, `in_use(owner)` is at most `C_O + reserve`.
- **Open owner decision** (§12 item 5).
  - The AWS budget alarm `monthlyBudgetUsd` (`lenaxia/llmsafespaces-aws-cdk`,
    `lib/config.ts:281`) defaults to 300 USD.
  - **REVIEWER, UNVERIFIED:** the node cost is about $953/month.
  - The CDK alarm covers the AWS bill. The token allowance is a separate number.

### 5.3 CI: a pool for coding stories per repo

```
C_ci(R) = floor( J_R / (p · m) )
  J_R  = concurrent job capacity available to R (runner concurrency)
  p    = pipeline runs per active coding-story-hour   (pushes / PR updates)
  m    = job-hours per pipeline run                   (Σ job durations of one ci.yml run)
```

- **Scope (should-fix): coding stories only, not the whole owner.**
  - The pool's members are projects whose stories resolve the built-in `implementer-coding` role
    (`pkg/board/builtin_roles.go:84-88`), or an explicit nullable `projects.ci_pool` when roles
    are custom. No such column exists today (`000036_task_board.up.sql:11-26`).
  - Data-analysis and writing stories never enter the pool.
  - The pool's seats are divided among members by `alloc()`. A member is `count_room`-eligible
    only under its pool share, or when the pool has idle seats.
- **Evidence.**
  - **MEASURED** (GitHub Actions API, runs created 2026-12-28T18:00Z to 12-29T10:00Z on
    `lenaxia/LLMSafeSpaces`): 712 runs, up to **95 open at once** at 2026-12-28T22:50Z (run
    level, queued and running together), at an owner cap of 8.
  - Secondary, **UNVERIFIED** (reviewer report): a 57-run queue the same night.
- **Measured inputs.**
  - `J_R`: 81 jobs run on GitHub-hosted `ubuntu-latest` and 3 on self-hosted
    `lenaxia-dind-runner` (`.github/workflows/*.yml`). The hosted concurrent-job limit is the
    account plan's and is still **INFERRED**. **S7a must read it from the plan before sizing.**
  - `p`, `m`: Actions API (`/actions/runs`, `/runs/{id}/jobs`), trailing 7 days, board-worker
    branches.
- **Default when unmeasured:** no pool (today's behaviour).

### 5.4 Pod: the existing dynamic pressure gate (already in place)

- `admissionDeferred` (`pkg/board/admission.go:62`) ORs:
  - the #1747 pressure latch (0.90 enter mark);
  - the memory floor `SpawnDefer`;
  - the debounced board backpressure state (`admission.go:66-69`).
- The CRD memory probe is the backstop for a nil sample (`admission.go:78-88`, 2 s budget).
- **Mapping:** `physical_ok`, read from the cached verdict (§4.6). **Default:** fail-open by
  design. **No new work.**

### 5.5 Instance: derived from provider rate limits

- `C_rl = floor(u · RPM_limit / rpm_per_worker)` (and TPM likewise), with `u = 0.7`.
- **Measured** from `llmsafespaces_inference_requests_total` (`metrics.go:205`), provider config,
  or observed 429s (`relay_router_requests_total{status="429"}`,
  `controller/internal/relay/health.go:79-80`; `board_model_probe_429s_total`,
  `api/internal/app/board_model_probe.go:61`).
- **Default:** 64.
- **Design 0079:** 429s are absorbed at the harness bridge.
- **Scope flag: lacks evidence; defer (S7c).**

### 5.6 Which bottleneck caps first

1. **CI (S7a): real need** (MEASURED queue), after the plan's runner limit is read.
2. **Spend (S7b): real need, blocked on the owner's allowance.** Tokens first.
3. **Pod: done.** It just feeds `physical_ok`.
4. **Rate limits (S7c): defer.**

---

## 6. Edge cases

1. **An owner with one workspace.** The tree degenerates to owner cap → workspace → projects →
   epics. Project order follows fair share in S3 (S2 keeps min-vft). The `P_new` half of the
   incident is still fixed by the project floor.
2. **Many workspaces with no ready work.** No demand, so no floor. Held seats count but earn no
   claim on freed seats.
3. **A cap edit below current in-flight.** No preemption. The level drains, and `waiting_reasons`
   says so. Continuations still land within the 2× bound (§4.2). The quota eviction is unaffected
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
6. **The global instance cap.** A fuse, inexact by at most (concurrent owners − 1) (§4.6).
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
per-pod env, so the 2 replicas never run mixed policies.

| Value | Meaning |
|---|---|
| `legacy` | Today's code paths, byte for byte. claimOnce/TaskStart/stage gates as on main; no owner lock; M3/M4/M5 as today. The only S2 addition active is the `claim_admission` write (inert) |
| `flat` | The controller with flat caps: one census, the owner lock (§1.3.1-2 closed), the eviction after admission on the single census (§1.3.4-5 closed), M4/M5 as bounded continuations, M3 respecting the owner level. **Not** today's behaviour, by design |
| `hierarchical` | `flat` + fair share, floors, round-robin and the human reserve (S3, S4a) |

- **Rollout.**
  - S2 ships the flag defaulting to `legacy`. The owner flips it to `flat` live.
  - S3/S4a add `hierarchical`, default-off for one release, then default-on.
  - `legacy` stays for at least two releases.
- **Rollback caveat.** Rolling back from `flat`/`hierarchical` to `legacy` leaves continuation
  rows that may exceed `worker_slots`.
  - `legacy` uses today's `slotGateCondition` (`slots.go:210-224`), which will flag them as
    violations until they drain.
  - The health panel shows the violation with its class (`continuation`), so a rollback reads as
    expected drain, not a regression. S2's runbook says so.
- **Which cap value.**
  - Code and chart defaults stay `UserClaimCap = 8` (`board.go:400`, `helm/values.yaml:2252`).
  - The **live** value is 12 (ops-prod #46/#47) and stays 12 until S3 ships (proposed answer 6).
  - **Parity claims** in S2's acceptance (decision parity with `legacy`) are measured at the
    **live 12**, on a census corpus recorded from the live board.
  - The incident replay test (§8.2.1) uses **8**, the value at the time.
- **Migration.** S2 adds the columns and table (§4.3). No backfill (`NULL` = `admitted`). The
  down-migration drops them.
- **Pause = suspend (S2b)** ships on its own, in a separate release.

---

## 8. Proof

### 8.1 TLA+: a new `BoardAdmission` model

- **Where.** `spec/tla/BoardAdmission.tla` + `MC_BoardAdmission.cfg`, a `models.tsv` row
  (distinct / max_distinct / max_prunes) and a README row.
- **Not an extension of `SprintBoard.tla`.** That model is per-project, ladder-centric, 193,089
  states. Composition is by contract: `Release` abstracts the seat-release sites SprintBoard
  models.
- **Model** (revised per must-fix 7).
  - 1 owner, 2 workspaces, 3 projects (one at `worker_slots=1`), owner cap 2.
  - Stories are **recycled** (done → ready) so work never runs out and liveness is not vacuous
    from finite work.
  - **Separate actions:**
    - `Census(s)` reads into a per-actor local;
    - `Mint(s)` writes, guarded by holding the owner lock between the two;
    - `Release(seat)` per seat;
    - `Bounce`;
    - `Pause`/`Resume`, with `Queue` on a denied resume;
    - `CapEdit`;
    - `Ready`/`Unready`, modelling the `deficit < quantum` flicker at `engine.go:58`.
  - **Competitors.** `Drive` (pick-driven) and the **unfair bypass competitors** `TaskStart` (M2)
    and `PendingExit` (M3), which take no fairness assumption. Their mints are bounded by a
    budget `B` of bypass mints between two `Drive` admissions (a counter reset by `Drive`).
- **Fairness.**
  - `SF_vars(Drive)`: drive steps that are enabled infinitely often happen. Eligibility flickers,
    so WF is not enough.
  - `∀ seat: WF_vars(Release(seat))`: each held seat eventually releases, per seat, not globally.
  - No fairness on M2/M3.
- **Safety.**
  - `AdmittedWithinCaps`: per level, `admitted_in_use ≤ cap`;
  - `InUseWithinDoubleCap`;
  - `ReserveBounded`;
  - `NoPreemption`: a seat leaves only by `Release`, `Pause` or the quota eviction, and the
    eviction only when the fleet census is at cap;
  - `QueuedHoldsNoSeat`;
  - `OneContinuationPerAdmission`.
- **Action property** `ReserveAdmitsAtCap`: `[][ HumanTaskStart(s) ∧ OwnerFull ∧ ReserveFree ∧
  ProjectHasSlot(s) ⇒ Admitted'(s) ]_vars`.
- **Liveness.**
  - `EventuallyAdmitted`: `∀ s : (□◇Eligible(s)) ⇒ ◇Admitted(s)`, equivalently checked as
    `Ready(s) ~> (Admitted(s) ∨ ¬Eligible(s))` together with the SF assumption.
  - `BounceEventuallyLands`.
  - The K − 1 bound of §4.4.3 is checked as a bounded-handoff invariant over pick-driven
    admissions, with the bypass budget `B`.

**Must-fail negatives** (`negatives.tsv` rows the lane enforces, `run-tlc-lane.sh` failure mode
7). Each row pins the expected counterexample shape, and the lane checks the violated property
and the trace's characteristic step.

| Config | Removes | Must violate | Expected counterexample shape |
|---|---|---|---|
| `NEG_OwnerLockOff` | the owner lock; `Census` and `Mint` interleave freely | `AdmittedWithinCaps` | two `Census` steps of different workspaces at `cap − 1`, then two `Mint`s: `admitted_in_use = cap + 1` |
| `NEG_FlatCaps` | `pick`; workspaces drive in a fixed order, W1 first; W1 has **endless** ready work (recycling) | `EventuallyAdmitted` | a lasso: W1 releases and re-admits forever while W2's story stays eligible |
| `NEG_BounceGated` | M4 passes the count gate | `BounceEventuallyLands` | a lasso with the project full of admitted work, the bounce refused on every attempt |
| `NEG_FloorsNoRoundRobin` | §4.4.3's round-robin (pick by id) | `EventuallyAdmitted` | capacity < active children; the lowest-id zero-holding child wins every handoff; a higher-id one starves |
| `NEG_NoReserve` | the reserve | `ReserveAdmitsAtCap` (an action property: a safety-class violation, **not** liveness) | one step: owner full, a human `TaskStart` with its project slot free, and no admission |

- The first revision's `NEG_NoPriorityReserve` is **reclassified** as `NEG_NoReserve` above (a
  safety/action violation), as the reviewer asked.
- PR #2670 (OPEN) restructures the NEG convention. S6 rebases onto whichever convention is on
  main.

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
6. **Eviction deadlock:** a bounce holds an in_review row that is the oldest eviction victim, while
   a drive evicts. No 40P01, and the drive skips to the next victim. Red on main (§1.3.5).
7. **Floor:** a zero-holding project with ready work is admitted within K − 1 pick-driven handoffs
   when oversubscribed.
8. **Reserve:** at owner cap, a human `task_start` mints `reserve`; a worker-surface `task_start`
   is refused; a second human one is refused; `worker_slots` still binds; the reserve converts to
   `admitted` once `in_use − 1 < C_O`.
9. **Bounce in a full project:** it lands as `continuation`. A second bounce of the same story is
   gated. A bounce under spawn deferral is marked `continuation_pending` and lands when admission
   reopens. Health reports `admitted_in_use ≤ slots` and `in_use ≤ 2·slots`.
10. **Pause = suspend:** the seat frees at pause; the turn is aborted and the session survives; no
    renewal writer touches the row (one case per §1.5 writer); a resume when full queues the row
    with its session kept; ResumeProject on a full project queues all but the admitted ones and
    archives none.
11. **Empty-project exclusion:** a project whose candidate is locked is picked once per drive, not
    64 times.
12. **Policy flag:** both replicas read the same value per decision. `legacy` is byte-identical to
    main on the existing suites.
13. **`waiting_reasons`:** a draft epic plus a full project plus an owner at cap lists all three,
    with holders named.
14. **Constrained pool** (must-fix 4), in the constrained-pool `BoardSuite`
    (`pkg/board/constrained_pool_suite_integration_test.go`, #2579: `MaxConns=2` + the
    double-acquire detector):
    - concurrent drives and HTTP admissions on one owner neither double-acquire nor starve the
      renewal plane;
    - drive callers fail the try-lock cleanly;
    - an HTTP caller past `lock_timeout` gets the retryable 409;
    - no mass lapse under the #2579 8-victim chaos.

---

## 9. Alternatives considered

| Option | For | Against |
|---|---|---|
| **Raise the cap** (8 → 12, done live; or 32) | One-line change | Still oversubscribed; handoff stays drive mechanics; worsens CI oversubscription (§5.3); the next incident is the same at a higher number |
| **Per-workspace caps only** | Removes the cross-workspace coupling | Loses the per-owner spend/CI bound; does nothing for within-workspace fairness |
| **Leave it as is**, improve `waiting_on` | Cheapest (S1) | Starvation and the §1.3 races and bugs remain |
| **Strict priority queue** | Simple | Starves low-priority work (violates G2) |
| **A seat ledger table** | Explicit seats | A second source of truth (#2636's class) |
| **Pause releases the seat but the worker keeps running** (first revision) | Keeps the session | Real concurrency, spend and CI exceed every cap (must-fix 2) |
| **Pause releases only once the worker is confirmed idle** | No abort needed | A busy paused worker holds its seat indefinitely; pause stops meaning "stop" (rejected per proposed answer 1) |
| **This design** | One decision point, starvation-free under stated fairness, races closed, the eviction ruling kept, caps grounded in bottlenecks | More moving parts: the owner lock, the census, the class columns |

---

## 10. Assumptions

| Assumption | Validation |
|---|---|
| Ownership is a tree | `service.go:688-696`; adoption keeps it (design 0078 C1) |
| Every held seat eventually releases (per-seat WF) | Lease lapse plus RC1; paused and queued rows hold no seat, so no renewal can pin a seat while the work is stopped (§4.7) |
| Reviewer claims are not story seats | `slots.go:27-35`, `:137-140` |
| The census is cheap at owner scale | **INFERRED**; EXPLAIN in S2 |
| The abort seam interrupts the turn without archiving the session | `ids.go:308-314`; **UNCONFIRMED** for the production aborter; pinned in S2b |
| `lock_timeout` bounds advisory-lock waits | **UNCONFIRMED**; pinned by §8.2.14 |
| The CI queue is caused by board workers | **INFERRED**; S7a measures it per branch class |

---

## 11. Stories

Ordered; each independently mergeable. **[INCIDENT]** = the incident needs it; **[FOLLOW-UP]** =
useful, can be cut; **[DEFER]** = no real need identified.

**S1: Name the holder; list every reason; starvation alert. [INCIDENT]**

- *Scope:* `waiting_reasons` + `project_slots`; holder naming; metrics; `ready_starved_stories`
  and the alert. No admission change.
- *AC:* §8.2.13; the alert fires in a PG replay of the incident within N + 5 min; `waiting_on`
  stays byte-compatible.

**S2: One admission controller, `flat` policy, behind a per-decision flag. [INCIDENT]**

- *Scope:*
  - `admitctl.go` (`Admit`, `DriveOwner`, `driveOwners`, project → owner);
  - the single census and `seatHeldWhere`;
  - the owner lock with try-lock for drives, `lock_timeout` and the HTTP semaphore;
  - cached physical verdicts;
  - `claimInProject` with the eviction after admission, `SKIP LOCKED` victims, the single-census
    trigger;
  - `claim_admission` (+ lint), `continuation_credit`, `continuation_pending_at`;
  - M4/M5 continuations under §4.2's rules (subsumes `tsk-salted-hurdle-covers`);
  - M3 respecting the owner level;
  - empty-project exclusion;
  - the `board.admissionPolicy` setting (`legacy` default, `flat`).
- *AC:*
  - §8.2.2-6, 9, 11, 12, 14 red → green;
  - all existing slot-gate and fleet suites pass under `legacy` unchanged;
  - `TestKill_SourceLevelOwnershipPins` holds;
  - decision parity with `legacy` at the live cap 12 on a recorded corpus, except the listed
    differences.

**S2b: Pause = suspend; resume re-admits; queued resumes. [INCIDENT-ADJACENT, VERIFIED live
need]**

- *Scope:*
  - first, read the two rows' `board_events` and pin the live renewer (§1.5);
  - the effective-pause term on every renewal writer and on RC1's victim scan;
  - the abort at pause;
  - `seatHeldWhere`'s pause term;
  - M6 with `queued` rows and admission ahead of backlog;
  - ResumeProject per row.
- *AC:* §8.2.10.
- Needed: the live seat hold is VERIFIED (§1.5). It did not cause this incident.

**S3: Weighted fair-share floors and handoff (`hierarchical`). [INCIDENT]**

- *Scope:* `alloc`, `pick`, round-robin, `board_admission_last`, default weights, `fair_share`.
- *AC:* §8.2.1 (the S3 half), §8.2.7; a one-workspace owner sees decisions identical to `flat` on
  single-project corpora.

**S4a: The 1-seat human reserve (M2 and M3, human surface only). [INCIDENT]**

- *Scope:* the `reserve` class; the surface check; conversion; the eviction "last" key; the
  `board.ownerReserve` setting.
- *AC:* §8.2.1 (the reserve half), §8.2.8.
- Why it is in the cut: with S3 alone a release-blocker plausibly waits 30-90 min (§4.4.6).
  `worker_slots` still binds when the story's project is full.

**S4b: The automatic `release_blocking` class. [DEFER]**

- *Reason:* S4a covers the need. It would amend #1747 (proposed answer 7: keep #1747).

**S5a: Caps as instance settings, live-editable and audited. [FOLLOW-UP]**

- *Scope:* §4.9 (the policy flag itself ships in S2).
- *AC:* an admin edit takes effect on the next decision; an audit row is written; lowering below
  in-flight drains with no eviction.

**S5b: Per-owner/per-workspace overrides and weights. [DEFER]**

**S6: The TLA+ `BoardAdmission` model and negatives. [FOLLOW-UP, recommended alongside S3]**

- *Scope:* §8.1.
- *AC:* `MC_BoardAdmission` passes; all five NEGs fail on their named property with the pinned
  trace shape; `models.tsv`, `negatives.tsv` and the README are updated.

**S7a: The CI pool `C_ci` for coding stories, plus the fuse 12 → 32. [FOLLOW-UP, real need]**

- *Scope:* read the plan's hosted-runner limit first; measure `p` and `m`; the pool; raise the
  owner count to the 32 fuse in the same change.
- *AC:* the measured numbers are recorded in the PR; the overnight queue depth falls under replayed
  load.

**S7b: The token-budget burn rate `C_spend`. [FOLLOW-UP, blocked on the owner's allowance]**

- *Scope:* §5.2.1 on `llm_tokens`, the floor of 1, `budget_exhausted`.
- *AC:* the cap follows a synthetic budget's pace and never drops below 1.

**S7c: The rate-limit-derived `C_rl`. [DEFER]** No evidence.

**Not a story [DEFER]:** exact instance admission and cross-owner fair share.

**Minimum cut for the incident:** S1 → S2 → S3 + S4a. Recommended next: S2b (VERIFIED live need),
S6, S7a.

---

## 12. Open owner decisions

The answers below are **PROPOSED**: the orchestrator's recommendations, pending owner
confirmation.

1. **Pause. PROPOSED: suspend.** Pause stops the worker's in-flight turn (the session is kept, not
   archived) and releases the seat at once. Resume re-admits through the controller and continues
   the same session. Idle-confirmed release is rejected, because a busy paused worker would hold
   its seat indefinitely and pause would stop meaning "stop" (§4.7).
2. **Reserve. PROPOSED: yes,** in the incident cut, from the human surface only, 1 seat (§4.5,
   S4a).
3. **M3 human-answered pending exits. PROPOSED: yes,** they may use the reserve (§4.2).
4. **Continuations. PROPOSED: confirm** that continuations obey the physical gates and that the
   fresh-spawn fallback counts as `admitted` (§4.2 rules 1-2).
5. **Spend. PROPOSED:** a per-owner token budget (the `llm_tokens` quota), not dollars, until cost
   data exists. Default allowance: none (no spend cap) until the owner sets one; a 1-seat floor;
   a `budget_exhausted` reason (§5.2.1). Separately, whether to raise the AWS `monthlyBudgetUsd`
   (300) toward the reported ~$953/month node cost (REVIEWER, unverified).
6. **Caps. PROPOSED:** keep 12 until S3 ships. Raise to the 32 fuse only together with `C_ci`
   (S7a) (§5.2).
7. **#1747 (no priority field). PROPOSED: keep it.** The reserve is a surface-based admission
   class, not a per-story priority field, so #1747 stands. The deferred S4b is what would amend
   it (§4.5).
8. **Quota eviction census** (raised by this revision, no proposal yet). Should the 25-worker
   quota count only seat-holding claims (this design, matching the gate), or also parked and
   queued sessions (today's eviction census)? The design assumes the former and leaves session
   retention to the #1966 retainer (§4.7).

---

## 13. Review response (cluster-side review, "approve with changes")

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
