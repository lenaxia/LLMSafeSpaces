# Board admission: one controller over a quota hierarchy (owner → workspace → project → epic), weighted fair share, bottleneck-derived caps

**Status:** design (2026-12-29). No implementation in this PR. Proposed by the cluster-side
reviewer at the owner's request for "an architecturally robust fix, not a bigger number".
**Incident:** v0.44.82, 2026-12-29. Release-blocking story `tsk-insular-teapot-tasks` sat ready
for 40+ min in a new 1-slot project at 0/1 slots, held by the per-user claim cap. The same cap
starved `tsk-valued-echo-blooms` in workspace aacdc929 (1 of 5 project slots used).
**Related:** board story `tsk-salted-hurdle-covers` (exempt the verdict bounce from the slot
gate); #2636 (`f1d5c8a5f`, the 2026-12-28 census fix, prior art); #2625 (OPEN, the session
quota's analogous "flat count" fix); design 0076 (fleet cap, memory guard); design 0079
(provider-429 relay contingency).
**Companions (compose, never contradict):** `design/0067_2026-10-15_task-board.md` (board
semantics of record), `design/0076_2026-12-10_fleet-lifecycle.md` (§4 fleet cap, §5 spawn
admission), the `pkg/board/slots.go` header (the slot-gate ruling of 2026-12-13).
**Code anchors verified against `5d1fa57aa` (origin/main, 2026-12-29).**
**Claim grades:** **CODE** (verified in-tree, file:line), **MEASURED** (observed; source
named), **REVIEWER** (a live read by the cluster-side reviewer, not re-checked here),
**INFERRED** (reasoning, marked).

> **Numbering note.** "design 0081" is already cited in code and in `spec/tla/` for the
> server-authoritative turn lifecycle (`spec/tla/TurnLifecycle.tla:3`,
> `pkg/agent/opencode/translate.go:1058`, worklogs 1502/1504/1516), but no
> `design/0081_*` file exists on main. To avoid the collision, this doc is numbered **0082**
> (owner decision, 2026-12-29). Its PR was first opened as 0081.

---

## Summary for the owner

- **What went wrong.** Four separate caps decide whether a story may start: project slots,
  workspace fleet (25), per-user (8) and instance (64). Nothing shares seats out between your
  workspaces, so whichever drive runs first takes each freed seat. One workspace held 7 of your
  8 seats while a brand-new project in it, and a project in another workspace, waited.
- **The fix.** One admission decision, made in one place, over the tree owner → workspace →
  project → epic. Each part of the tree that has ready work gets at least one seat. A freed
  seat goes to whoever is furthest below their fair share. Running workers are never stopped
  to make room.
- **Release-blockers.** Minimal option: `task_start` may use one reserved seat above your cap.
  An automatic priority class is optional and has no clear need yet.
- **What the cap should be.** Not a fixed 8. Each limit should come from the thing that
  actually runs out: model spend, CI runners, pod pressure, provider rate limits. A large
  count (32) stays only as a runaway fuse.
- **What the incident needs:** S1 (say who holds the seats), S2 (one controller), S3 (fair
  share). Everything else is a follow-up you can cut (§11).

---

## 1. Problem

### 1.1 The incident (2026-12-29, v0.44.82)

- **REVIEWER.** `tsk-insular-teapot-tasks` (release-blocking) was ready in backlog for 40+ min in
  a new project with `worker_slots=1` and 0/1 in use, with no backpressure and no cooldown.
- **Cause, CODE + REVIEWER.** The per-user cap `LLMSAFESPACES_BOARD_USERCLAIMCAP=8`
  (`helm/templates/api-deployment.yaml:260-261`, `api/internal/config/config.go:1143`), checked
  at `pkg/board/engine.go:555-557`. The census `claimCapCensusSQL`
  (`pkg/board/service.go:1939-1943`) counts every row matching `slotOccupancyWhere`
  (`pkg/board/slots.go:162-165`) in **every** project whose `projects.user_id` is the owner. Live:
  7 claims in workspace 091fa3f6 plus 1 in aacdc929 = 8/8.
- **Read edge, CODE.** The only `concurrency_limit` source is `concurrencyWaiting`
  (`pkg/board/pause.go:374-386`). It names the counts (`8 of cap 8, counted across all the
  owner's workspaces`) but not who holds them.
- **Second victim, REVIEWER.** aacdc929's `tsk-valued-echo-blooms` waited at 1 of 5 project slots
  for the same reason.
- **Timing, CODE.** The default `LeaseDuration` is 45 min (`pkg/board/board.go:393`). One
  in-flight claim's lifetime is roughly the length of the observed wait.

### 1.2 Four flat caps, nothing allocating between them

| Cap | Scope | Counted by | Enforced at | Default |
|---|---|---|---|---|
| `projects.worker_slots` | project, story claims | `slotOccupancyWhere` (`slots.go:162`) | `eligibleProjectsSQL` (`engine.go:47-50`), TaskStart (`engine.go:256-259`), `storyClaimGateTx` (`slots.go:193-204`) | 2 (`000036_task_board.up.sql:17`) |
| `WorkerCap` | workspace fleet (stories + reviewers) | `fleetOccupancyWhere` (`slots.go:170-173`) | `engine.go:51-55`, `engine.go:260-264`; quota eviction (`quota_evict.go:67-79`) | 25 (`board.go:402`, `:540`) |
| `UserClaimCap` | owner, all workspaces | `claimCapCensusSQL` (`service.go:1939`) | claimOnce (`engine.go:555`), TaskStart pre-flight (`engine.go:220-222`) | 8 (`board.go:400`) |
| `GlobalClaimCap` | instance | same census, second column | same sites | 64 (`board.go:401`) |

Each check is a yes/no against its own count. The project slots across one owner's workspaces
add up to well over 8, so the user cap is oversubscribed, and **which project gets a freed
seat is decided by drive order**, not by policy:

- **Drive order, CODE.** The sweep `dispatchDrive` (`pkg/board/reconciler.go:2352`) lists
  workspaces with `SELECT DISTINCT p.target_workspace_id` and no `ORDER BY`
  (`reconciler.go:2367`). It then claims up to `maxClaimsPerSweep = 64` (`reconciler.go:2411`)
  workspace by workspace. The event-driven drive `DriveProject` (`engine.go:1081-1103`, calling
  `ClaimNext` at `engine.go:1088`) runs per poked project and races the sweep. **INFERRED:**
  without an `ORDER BY`, the planner's order tends to stay the same from sweep to sweep, so the
  same workspace tends to go first.
- **Within a workspace, CODE.** Projects are ordered by their epics' minimum `vft`
  (`engine.go:63-69`), which is the epic DRR. Stories are FIFO by `created_at`
  (`engine.go:92`; "CLAIM ORDER LIVES HERE — THE ONE PLACE (#1747 final ruling) … No priority
  field", `engine.go:74-79`).
- **No priority exists.** The manual lever `task_start` is refused at the user cap with a 409:
  `GuardConcurrency` (`engine.go:220-222`), mapped to `StatusConflict` by the default arm of
  `api/internal/handlers/board_automation.go:350-357`.

### 1.3 Races in today's checks (CODE, found while verifying)

1. **The owner cap is not atomic across workspaces.** claimOnce takes only the **workspace**
   advisory lock (`engine.go:462-465`, `:478`) before reading the owner census
   (`engine.go:538`). Two drives for two workspaces of the same owner can both read 7/8 and both
   mint, which gives 9/8. The census comment's claim that it "can briefly exceed the cap, never
   grow past it through admission" (`service.go:1931-1938`) holds only within one workspace.
2. **TaskStart checks the owner cap before its transaction and without a lock**
   (`engine.go:220`, before `Begin` at `engine.go:231`).

### 1.4 The verdict bounce (same family)

A reviewer's fail verdict (in_review → in_progress, `pkg/board/stage.go:494-557`) mints a story
claim through `storyClaimGateTx` (`stage.go:529-537`). In a full project it is refused loudly
with `GuardBackpressure` ("the bounce re-claim refuses until a story completes"). The reviewer
retries, the retries count as strikes, and reviewers loop. `tsk-salted-hurdle-covers` exempts
the bounce from the slot gate. The owner cap already exempts it (`service.go:1931-1934`: "A
bounce continues a story that was already admitted"). The slot gate does not, so the two caps
disagree about the same mint.

### 1.5 A paused in_progress row keeps its seat

- **CODE.** `slotOccupancyWhere` (`slots.go:162-165`) has no `paused` term, and neither do
  `fleetOccupancyWhere` and the owner census.
- **CODE.** By pause's own contract (`pause.go:6-24`), pause sends a HALT directive but "never
  revokes a lease or token". The lease is "LAPSE, not freeze": the ladder gives a paused row no
  nudge and no renewal, so the seat stays held until the lease expires (up to 45 min) and RC1
  requeues the row.
- **MEASURED** (live, cluster-side reviewer, 2026-12-29 13:11 PT). `tsk-mild-signal-types` and
  `tsk-valued-scroll-notices` were paused, still held live leases, kept heartbeating, and so kept
  their seats.
- **CODE.** The heartbeat's renewal arm requires an armed sentinel (`nudge_id IS NOT NULL`,
  `stage.go:1362`), so a bare heartbeat on a paused row records an arrival but does not renew.
- Not traced here: which renewal path kept those leases live. §4.7 makes this moot, because a
  paused row stops occupying a seat whatever renews its lease.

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

- **#2636 (`f1d5c8a5f`, 2026-12-28).** The 12-27/28 aacdc929 stall: the census counted every
  `stage='in_progress'` row, including `pending_input` parks that RC1 never reclaims, so parks
  held 4 of 8 seats forever (`service.go:1920-1929`). Fixed by counting live claims only, and
  `waiting_on` now names the real structural gate. **Same class:** a flat count that does not
  model what actually occupies capacity. Today's incident is the next layer: the count is now
  right, but nothing allocates the seats.
- **#2625 (OPEN).** `CountTopLevelSessions` (`api/internal/services/database/database.go:1169`)
  filters only on `parent_session_id`, so parent-less board workers consume the user's 75
  top-level sessions. #2625 adds `NOT EXISTS (session_origins … origin IN
  ('worker','routine','workflow'))`. **Same class**, and the ownership/origin columns are
  reused in §4.3 and §5.2.1.

---

## 2. Goals and non-goals

**Goals**

- **G1.** One admission decision point that every story-claim mint site calls. One census and one
  lock scope.
- **G2.** No starvation by construction. A ready story whose subtree has a positive share is
  eventually admitted, provided running claims eventually release.
- **G3.** Freed seats are handed off by policy (furthest below share), not by drive order.
- **G4.** Every refusal names the binding level and the holders.
- **G5.** Behaviour-compatible defaults, plus a flag that falls back to today's flat caps.
- **G6.** Limits are derived from the bottlenecks they protect (§5), not chosen as counts.

**Non-goals**

- **No preemption.** A running worker is never stopped to make room. The existing workspace quota
  eviction (`quota_evict.go:6-12`, owner ruling 2026-12-21) is unchanged and out of scope; see
  §4.7.
- **No change to `worker_slots`' meaning.** It stays the project's hard dial on story claims
  (`slots.go:14-20`). It becomes one level of the tree, and its value is the project's default
  weight.
- **No new cross-workspace features.** No new visibility, adoption or org quota.
- No change to spawn admission or the memory guard (`pkg/board/admission.go`). The controller
  consults it as before.

---

## 3. Current state: claim-mint sites (CODE)

| # | Site | Mint | Gates today | Class under this design |
|---|---|---|---|---|
| M1 | `claimOnce` (drive, every re-arm wave) | `engine.go:644-661` | fleet + project (`engine.go:39-70`), spawn admission (`:542`), suspension (`:552`), owner/instance (`:555`) | **admission** |
| M2 | `TaskStart` (manual) | `engine.go:369` | owner/instance pre-flight (`:220`), fleet + project under lock (`:252-265`) | **admission (manual)** |
| M3 | `exitPendingReclaim` (pending_input human exit → in_progress) | `stage.go:1149-1182` | spawn admission (`stage.go:678`), project gate (`:686`); owner cap **not** consulted (`service.go:1931`) | **re-admission** (the park released the seat) |
| M4 | `bounceTx` (fail verdict, in_review → in_progress) | `stage.go:1117-1146` | project gate, refused loudly (`stage.go:529-537`) | **continuation** (ungated) |
| M5 | `rc2Drift` re-entry (in_review → in_progress, reconciler) | `reconciler.go:2985-3000` | project gate, skip this sweep | **continuation** (ungated) |
| R1 | `personaClaimMintTx` (reviewer at review entry, wrap-up) | `persona.go:359-389` | spawn admission only | unchanged: fleet member, not a story seat |
| R2 | `rc1PersonaClaims` re-arm | `reconciler.go:1959` | spawn admission | unchanged |

The `slots.go:113-140` enforcement list (sites 1-5) matches M1-M5. Reviewer mints count only
toward the workspace fleet (`slots.go:24-35`, `:137-140`), and that stays true.

**Seat-release sites** (the places a handoff must be triggered):

- terminal (done/failed);
- the forward exit in_progress → in_review (the implementer's claim ends, `slots.go:28-31`);
- the RC1 lapse reclaim (`reconciler.go:808`);
- the pending_input park (`slots.go:36-42`);
- the phantom reap (`slots.go:73-84`);
- the quota eviction (`quota_evict.go:96-104`);
- adoption force-clear (design 0078 C2);
- **new:** pause (§4.7).

Today 15 call sites feed `pokeDrive(projectID)` (`engine.go:1113-1121`). The drive queue is
project-keyed.

**Ownership pin, CODE.** `engine.go` and `reconciler.go` must not read `user_id`
(`pkg/board/service_kill_test.go:527-533`, "ownership-agnostic by construction"). The owner-keyed
census lives in `service.go` (`inFlightCountsForProject`, `service.go:1961`). The controller
keeps that split: owner-keyed code goes in a new `pkg/board/admitctl.go`.

**Ownership model, CODE.** At project creation, the target workspace must belong to the project
owner (`service.go:688-696`, `workspaces.user_id == actor.UserID`). Adoption (design 0078) keeps
that rule. So the board's ownership is a tree: owner → workspace → project → epic.

---

## 4. Design

### 4.1 The tree and its capacities

```
instance          capacity C_I  = GlobalClaimCap (64), a fuse; §5.5 derives it later
└─ owner          capacity C_O  = owner cap (8 today); §5: min(fuse 32, spend, CI)
   └─ workspace   capacity C_W  = story seats ≤ WorkerCap fleet room; 0 while spawn admission defers
      └─ project  capacity C_P  = worker_slots (unchanged)
         └─ epic  existing DRR (deficit < quantum, min vft): unchanged
            └─ story  FIFO (engine.go:92): unchanged
```

- **Key.** The owner is `projects.user_id`, the board owner (R7), never `workspaces.org_id`
  (§6.5).
- **Workspace capacity is mixed.** `WorkerCap` counts reviewers too (`fleetOccupancyWhere`). The
  controller treats it as a **hard room check** at the workspace node:
  `fleet_in_use < WorkerCap`. Story-seat fair share divides `C_O` among workspaces; a workspace
  whose fleet is full is not eligible, whatever its share.
- **The epic level reuses the existing DRR unchanged** (`DRRQuantum`, `board.go:237-239`;
  counters `engine.go:680-684`; rollovers `engine.go:733-760`).
  - Epic DRR measures **throughput** (claims served), which is right for ordering sibling epics
    inside one project, where seats are already decided.
  - The upper levels need **concurrency** fairness (seats held now). Their shares are therefore
    computed from the live census at each decision, not from counters. Nothing drifts, and no
    rollover resets are needed.
  - This generalises DRR's idea (serve the least-served child first) without generalising its
    counters.

**Weights.**

- workspace: default 1;
- project: default `worker_slots`, so a project that asked for more slots gets a larger share;
- epic: unchanged (`quantum`).

Weights other than the defaults need limits-as-data (S5b). S3 works with the defaults alone.

### 4.2 Seat classes

Each story claim carries one class, stamped at mint in a new column `tasks.claim_admission`:

| Class | Minted by | Gated? | Counts toward caps? |
|---|---|---|---|
| `admitted` | M1, M2, M3 | yes, by the controller | yes |
| `continuation` | M4 bounce, M5 drift re-entry | **no** | yes |
| `reserve` | M2 (S4a) or priority class (S4b) when the owner is at cap | yes, against the reserve | yes, at most `reserve` per owner |

**Why the bounce and drift re-entry are continuations.**

- The story was admitted when its implementer claim was minted.
- It gave up only the **implementer's** seat at review entry (`slots.go:28-31`). That release is
  part of the story's own lifecycle, not a decision to leave.
- Gating the return:
  - loops reviewers into strikes (§1.4);
  - strands a reviewed story with its implementer idle (`service.go:1931-1934`);
  - makes a live human or reviewer decision depend on a full project.
- The owner cap already treats the bounce this way. This design makes every level agree.

**Overshoot bound.** A continuation can push a level's count above its cap.

- The overshoot is bounded by that level's number of in_review story rows, since each in_review
  row can bounce at most once before it holds a seat again.
- While any level is at or over its cap, the controller admits nothing new there, so the overshoot
  drains.
- The health invariant changes from `in_use ≤ worker_slots` (`slotGateCondition`,
  `slots.go:210-224`) to `admitted_in_use ≤ worker_slots`. `continuation_in_use` is reported next
  to it.
- "Impossible by construction" still holds for the class the gate controls.

**Why the pending exit is a re-admission.**

- The park returned its seat to the pool (`slots.go:36-42`), and a park can last days.
- Treating every resume as a continuation would let an unbounded number of returning parks
  overshoot.
- It keeps today's graceful degrade: if refused, the flag still clears and the row parks ready
  (`stage.go:676-689`).
- **Behaviour change:** M3 now also respects the owner level, which it skips today.

### 4.3 Data model and migrations

**Migration `0000NN_board_admission` (S2):**

```sql
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS claim_admission text
  CHECK (claim_admission IN ('admitted','continuation','reserve'));
-- set at every mint (M1-M5), cleared wherever claim_token is cleared.
-- Backfill: live claims → 'admitted' (today's census already counts them all).

CREATE TABLE IF NOT EXISTS board_admission_last (
  node_kind  text NOT NULL CHECK (node_kind IN ('owner','workspace','project')),
  node_id    text NOT NULL,
  last_admitted_at timestamptz NOT NULL,
  PRIMARY KEY (node_kind, node_id)
);
-- the round-robin cursor for oversubscribed floors (§4.4.3); upserted in the admission
-- transaction under the owner lock. Losing it (truncate) degrades to id order, never wrong.
```

**Migration (S4b only, deferred):**

```sql
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS priority_class text NOT NULL DEFAULT 'normal'
  CHECK (priority_class IN ('normal','release_blocking'));
```

**Migration (S5b only, deferred):**

```sql
CREATE TABLE IF NOT EXISTS board_admission_limits (
  scope_kind text NOT NULL CHECK (scope_kind IN ('owner','workspace','project')),
  scope_id   text NOT NULL,
  max_seats  integer CHECK (max_seats IS NULL OR max_seats >= 1),   -- NULL = inherit default
  weight     integer NOT NULL DEFAULT 1 CHECK (weight BETWEEN 1 AND 100),
  reserve    integer CHECK (reserve IS NULL OR reserve BETWEEN 0 AND 4), -- owner rows only
  updated_by text NOT NULL,
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (scope_kind, scope_id),
  CHECK (scope_kind <> 'project' OR max_seats IS NULL)  -- a project's cap stays worker_slots
);
```

**Census query.** One query per decision, owner-scoped. Grouped per (workspace, project), it
returns `held_admitted`, `held_continuation`, `held_reserve`, `ready` (the `candidateSQL`
predicate as a count) and `fleet_in_use`. It reuses `slotOccupancyWhere` (amended by §4.7) so
the panel, the gate and the read edge share one arithmetic, as `slots.go:149-155` requires.
**INFERRED:** at the owner's scale (tens of projects) this is cheaper than today's per-project
subqueries. Verify the plan in S2 and add a partial index on `tasks(project_id) WHERE
stage='in_progress' AND claim_token IS NOT NULL` if needed.

### 4.4 The algorithm

#### 4.4.1 Shares: weighted max-min with floors

```
demand(n) = 0 if n has no ready work and holds nothing
          = min(cap(n), held(n) + ready(n))                  for a project
          = min(cap(n), Σ demand(child))                      otherwise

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

- Every active child gets at least 1 seat when the floors fit.
- No child gets more than its demand.
- Spare capacity flows to children that still want it, so the allocation is work-conserving.
- Weights matter only among children that are not yet satisfied.

#### 4.4.2 The pick: who gets the next free seat

```
eligible(c) = ready(c) > 0 ∧ hard_room(c)       # hard_room: every cap from c down to a
                                                #   project with a candidate has room, the
                                                #   workspace fleet < WorkerCap, spawn
                                                #   admission open, not suspended, project
                                                #   not cooled down, not paused
pick(n):                                        # n = owner initially
  if n is a project: return n                   # then epic DRR + FIFO, unchanged
  E ← {c ∈ children(n) : eligible(c)}
  if E = ∅: return ⊥
  s ← alloc(capacity(n), children(n))
  if s = OVERSUBSCRIBED:
     Z ← {c ∈ E : held(c) = 0}
     c ← argmin_{Z if Z≠∅ else E} (last_admitted_at(c), id(c))   # round-robin, 4.4.3
  else:
     c ← argmin_{E} (held(c) / s[c], last_admitted_at(c), id(c)) # furthest below share first;
                                                                  # work-conserving: a child at or
                                                                  # over share is still picked
                                                                  # when nobody below share is
                                                                  # eligible
  return pick(c)
```

#### 4.4.3 Oversubscribed floors (more active children than seats)

When `capacity(n) < |A|`, not every active child can hold a seat at once. The rule is
**round-robin over the floor**:

- A freed seat goes to an eligible child that holds **zero** seats, choosing the oldest
  `last_admitted_at` (never-admitted = −∞, ties by id).
- Only when every eligible child holds at least one seat does the seat go to the oldest
  `last_admitted_at` among all eligible children.
- Admission stamps `last_admitted_at = now()` for the chosen node at every level.

**Bound.** With K active children under a parent of capacity C < K, a ready child is admitted
within K − 1 handoffs at that parent. Each handoff serves a child whose last admission is older
than any child served after it, and our child's timestamp only gets relatively older. This is
proved in TLA+ (§8.1).

#### 4.4.4 The admission decision

```
Admit(tx, owner, class, target):               # target = project (M1 via pick; M2/M3 given)
  lock_owner(tx, owner)                        # §4.6
  K ← census(tx, owner)                        # one query, §4.3
  if instance_in_use(tx) ≥ C_I: return Deny(instance, holders)
  path ← [owner, workspace(target), target]
  for lvl in path:
     if lvl.admitted_in_use ≥ cap(lvl):        # continuations count too: in_use = all classes
        if class = reserve ∧ lvl = owner ∧ held_reserve(owner) < reserve(owner): continue
        return Deny(lvl, holders(lvl))
  if not hard_room(target): return Deny(<the gate>, …)
  if class = admitted ∧ origin = drive ∧ pick(owner) ≠ target:
     return Deny(fair_share, next = pick(owner))   # the drive asks pick() first, so this is
                                                   # a belt; M2 (manual) and M3 skip it
  stamp last_admitted_at(owner, workspace, project)
  return Allow(class)
```

**Manual and re-admission skip the pick.**

- `task_start` (M2) is an explicit owner decision inside the owner's own subtree. It still obeys
  every cap.
- The pending exit (M3) is the human exit landing. If denied, it degrades to backlog as today.

**The drive becomes owner-keyed:**

```
DriveOwner(owner):                       # replaces per-workspace ClaimNext loops
  for n < 64:
    tx ← begin
    lock_owner(tx, owner)
    p ← pick(owner)                      # from the census
    if p = ⊥: break
    claimInProject(tx, p)                # today's claimOnce body, scoped to one project:
                                         # workspace lock, quota eviction, candidateSQL,
                                         # escalation, grant (+ claim_admission='admitted'), DRR
    commit; spawnAfter                   # unchanged: spawn after commit (engine.go:723-725)
```

#### 4.4.5 The seat-free handoff

- Every seat-release site (§3) calls `pokeOwner(owner)`.
- This replaces `pokeDrive(projectID)`. The project-keyed queue keeps working: the consumer maps
  project → owner.
- `DriveOwner` then calls `pick`, so the freed seat goes to the subtree furthest below share,
  wherever it is.
- The 30 s sweep iterates owners with demand, in `last_admitted_at` order, as the backstop.
- **There is no reservation and no hand-to-hand transfer.** The seat is free in the census, and
  the next decision under the owner lock gives it to `pick`'s answer. Two concurrent pokes
  serialize on the lock, and both reach the same answer from the same census.

#### 4.4.6 Worked example: the incident under S3

Owner cap 8, equal workspace weights.

- W1 (091fa3f6) holds 7, with ready work including `P_new` (worker_slots 1, holds 0). W2
  (aacdc929) holds 1 with 1 ready, so its demand is 2.
- `alloc(8, {W1, W2})`: floors 1+1, remaining 6. W2 is capped at its demand of 2, so W1's share
  is 6.
- First freed seat: W2's ratio is 1/2 and W1's is 7/6 (or 6/6 if the seat freed in W1). **W2
  gets it.**
- Next seat freed in W1: W1 is at 5/6 and W2 at 2/2 (satisfied), so **W1 gets it**. Inside W1,
  `P_new` (0 held, floor 1) is furthest below share, so `tsk-insular-teapot-tasks` is admitted.
- **The release-blocker waits about two seat frees, not indefinitely.** Admitting it on the
  first free seat, or with none free, needs the reserve (§4.5).

### 4.5 The priority class

**S4a (recommended, small). `task_start` may draw on the owner's reserve.**

- When the owner level is full, M2 mints with class `reserve` if `held_reserve(owner) <
  reserve` (default **1**).
- Every other cap still binds: project `worker_slots`, workspace fleet, instance.
- **No new field and no new ordering lever.** The human already names the story. This is exactly
  what the owner lacked in the incident: `task_start` returned 409 at `engine.go:220`.
- **Who may set it:** whoever may `task_start` today (`requireOwner`, `engine.go:169`). Workers
  delegate as the owner (R7), so the agent surface can spend the reserve too.
  - *Option:* restrict reserve draws to the human REST/UI surface (`actor.Surface`). This is an
    open decision (§12).

**S4b (deferred). An automatic `release_blocking` class.**

- `tasks.priority_class`, set only through the owner's manager surfaces (REST/UI and the manager
  MCP tools), never by a worker charter token. Audited in `board_events`.
- **Not a tag.** Tags are free-form and worker-writable, so a worker could promote itself.
- **Not a project flag.** That would promote a whole project when the need is one story.
- **Semantics:**
  - `pick` first considers eligible `release_blocking` stories in the owner's subtree, oldest
    first, ahead of the fair share.
  - They may use the reserve.
  - Inside the project they sort ahead of FIFO: `candidateSQL`'s `ORDER BY` gains one leading
    key, which is the "ONE place" `engine.go:74-79` names.
  - They bypass the epic `deficit < quantum` check, as TaskStart already does (`engine.go:149-157`).
  - **No preemption**, and the project's `worker_slots` still binds (a non-goal to change).
- **This amends the #1747 final ruling** ("No priority field", `engine.go:74-77`) and needs an
  explicit owner ruling. **Scope flag:** S4a already covers the incident's need, a human
  starting a known release-blocker now. S4b is justified only if release-blockers need to start
  unattended.

**Quota eviction and the reserve.** The workspace quota eviction picks the oldest live worker
(`quota_evict.go:41-54`). It could evict a reserve-class worker. S4a adds `claim_admission <>
'reserve'` as the eviction's first sort key (evict reserve rows last), not an exemption, so
eviction stays total.

### 4.6 Concurrency: one advisory lock per owner

**Choice.** `pg_advisory_xact_lock(hashtextextended('board-owner:' || owner, 0))` is the first
statement of every admission transaction. The existing workspace lock follows it:
**owner → workspace**, then rows `SKIP LOCKED`.

**Why it is correct.**

- Every level that the incident and G1-G3 need (owner, workspace, project, epic) lies inside one
  owner's subtree (§3, the ownership tree).
- One owner lock makes census-then-mint atomic for the whole decision. That closes both races in
  §1.3.
- Different owners never serialize against each other.

**Lock discipline.** The `slots.go:142-147` rule holds:

- Advisory holders never block on rows; claimOnce and TaskStart take rows `SKIP LOCKED`.
- M3 holds its task row first and then takes owner → workspace. Because advisory holders never
  wait on rows, that order cannot form a cycle.
- M4 and M5 are ungated continuations and take no admission lock. A continuation that lands while
  an admission decision is in flight is a permitted transient overshoot (§4.2), not a race.

**The instance level stays a fuse, deliberately not exact.**

- Admissions of different owners do not share a lock, so `GlobalClaimCap` can be overshot by at
  most (number of owners admitting concurrently − 1).
- Today's overshoot is (concurrent workspaces − 1), so this is no regression.
- Making it exact needs an instance-wide lock, which serializes every owner's admissions.
- **Scope flag:** no instance has shown cross-owner contention near 64. Exact instance-level
  admission and fair share across owners are deferred until there is evidence (§11).

**Alternatives rejected.**

- *SERIALIZABLE census.* The predicate reads span all of an owner's in_progress rows, so every
  concurrent admission and lease write would conflict. Expect frequent 40001 retries in the hot
  path. The board is READ COMMITTED with advisory locks everywhere (`engine.go:449-461`), and
  mixing isolation models in one claim path is a new failure class.
- *A seat-ledger table* (a row per held seat). It is a second source of truth beside `tasks`.
  #2636 was a drift between the count and reality; a ledger reopens that class. The census
  derives seats from the rows that own them.
- *An instance-wide lock.* Exact, but it serializes all tenants on one key. Kept as the fallback
  if the instance level ever needs exactness.

### 4.7 Interactions

**Leases.**

- A lapsed lease never occupies (`slots.go:43-47`), and that stays true.
- All comparisons use the database clock, `now()`, fixed per transaction, so one decision sees a
  single snapshot.
- The controller mints leases exactly as today. Admission adds no renewal path. Design 0073's
  closed writer set is unchanged.

**pending_input.** Unchanged: a park releases its seat (`slots.go:36-42`). The exit is a
re-admission (M3, §4.2).

**Pause (decision): a pause releases the seat.** `slotOccupancyWhere` gains the *effective* pause
term: the task, its epic (`status='paused'`) or its project (`paused`), with the same predicate
`effectivePausedTx` uses (`stage.go:1530-1542`) and the reconciler already carries
(`reconciler.go:831`).

*Rationale:*

- One rule: a row that is not working does not hold a seat. That is already true for parks and
  lapses.
- Pause's contract already says the worker stops: HALT at the turn boundary, and forward stage
  writes refused (`pause.go:6-11`).
- Releasing the seat keeps the claim token, so the held session can continue, as pause promises
  ("the held session continues if its lease survived", `pause.go:20-24`).

*The other option, rejected:* "a pause stops the worker" by deposing the claim at pause time is
destructive. It loses the session pause is meant to keep, and a quick pause/resume would cost a
fresh spawn.

*Residual:* a worker that ignores HALT runs uncounted for at most the rest of one turn. It cannot
advance the story (forward writes are refused), gets no renewal, and lapses by its lease.

*Resume = re-admission through the controller (M6, a new mint-site class):*

- `ResumeTask`, and for each live claimed row `ResumeProject`/epic resume in FIFO order, call
  `Admit(class=admitted, origin=resume)`.
- **Allowed:** re-arm the lease and deliver RESUME, as today (`pause.go:109`).
- **Denied:** release the claim the way the quota eviction does. The token is cleared, the row
  goes to backlog with attempts preserved, the event carries `reason=resume_deferred`, and the
  session is archived through the M1 seam. The row is then ready, and `waiting_on` names the
  holder.
- A row whose lease lapsed during the pause has already been requeued by RC1 (`pause.go:14-20`)
  and takes the normal drive path.

**in_review reviewer claims.** Unchanged. They are fleet members, not story seats (`slots.go:27-35`),
and are gated by spawn admission only (`persona.go:353-389`, the admission consult at `:368`). They count toward the workspace
fleet `hard_room`.

**Verdict bounce and drift re-entry.** Continuations: ungated, counted (§4.2). This subsumes
`tsk-salted-hurdle-covers`, which can land first on its own; S2 then generalises it.

**Reaps** (RC1 lapse, phantom reap, adoption force-clear, quota eviction). Each one is a release
site and pokes the owner (§4.4.5). The quota eviction remains the only preemptive mechanism. It
belongs to the fleet quota, is unchanged, and runs inside claimInProject under the workspace
lock as today (`engine.go:482-495`).

**Spawn admission, suspension and cooldowns.** These are eligibility terms in `hard_room`, so a
workspace under memory deferral is skipped by `pick` rather than winning and then failing. The
deferral is still logged at the decision (`admission.go` "never silent").

**Draft, paused and inactive epics and projects.** These are structural exclusions, not
capacity. They make `ready = 0` for the node, so the node is not active and gets no floor. They
still appear in `waiting_reasons` (§4.8).

### 4.8 Observability

**`waiting_on` lists every reason.**

- New `waiting_reasons: [{code, detail}]` on the task read: **every** gate that currently blocks
  the row, structural ones (`epic_draft`, …) and capacity ones together.
- `waiting_on` / `waiting_detail` keep today's single value (the first, most actionable one) for
  wire compatibility.
- New code `project_slots`, which is missing today (§1.6).
- New code `fair_share`: the next seat belongs to a subtree further below its share. The detail
  names it.

**Holder naming in the detail:**

```
owner at 8/8: 091fa3f6 ×7, aacdc929 ×1 (next seat → aacdc929, furthest below share)
project at 1/1: tsk-… (continuation) · workspace fleet 25/25 · instance 64/64
```

S1 ships this on today's flat caps. It needs only the census grouped by workspace.

**Metrics** (the `llmsafespaces_board_` prefix, as `llmsafespaces_board_quota_evictions_total`
uses, `ladder_metrics.go:249`):

| Metric | Type | Labels |
|---|---|---|
| `llmsafespaces_board_claims_in_flight` | gauge | `owner`, `workspace`, `project`, `class` |
| `llmsafespaces_board_admission_wait_seconds` | histogram | `class`, `binding_level` |
| `llmsafespaces_board_admission_denials_total` | counter | `binding_level` |
| `llmsafespaces_board_ready_starved_stories` | gauge | `workspace` |

- **Wait.** Measured at admission as `now − max(stage_entered_at, cooldown_until)` for the row
  entering in_progress.
- **Cardinality.** Bounded by active projects (tens). `owner` is the user id, which is already an
  internal label in the board's operator surfaces. Drop `project` if it ever grows.

**Alert `LLMSafeSpacesBoardReadyStoryStarved`** (`helm/templates/prometheus-rules.yaml`):

- `llmsafespaces_board_ready_starved_stories > 0` for 5 m.
- The gauge counts ready stories that have waited longer than N (default 15 min) **while their
  own project has free slots**. That is the incident's exact signature.
- It is computed by the sweep.

### 4.9 Limits as data

- **S5a (follow-up).** Register `board.userClaimCap`, `board.globalClaimCap`, `board.workerCap`
  and `board.priorityReserve` as Tier-2 instance settings (`pkg/settings/schema.go`).
  - This system already has admin UI, Min/Max validation, a seed and an audit log
    (`pkg/settings/instance_service.go:306`).
  - Edits take effect on the next admission decision with no rollout, because the controller
    reads the effective value per decision through the settings cache.
  - **Precedence caveat:** helm-managed keys are read-only in the admin UI (helm > DB > schema,
    `pkg/settings/instance_service.go:22`). For DB edits to win, the chart must stop pinning
    these envs (`api-deployment.yaml:260-269`). The env then becomes the schema default only, as
    the charter asks.
- **S5b (deferred).** Per-owner and per-workspace override rows and non-default weights
  (`board_admission_limits`, §4.3).
  - Edited via an admin API/UI. Every write is audit-logged before/after in the admin domain, the
    same pattern as `workspace.resources.update` in the explicit-workspace-limits design.
  - **The owner cap is admin-only:** the cap protects the instance from one owner, so an owner
    must not raise their own. An owner may edit weights and caps *within* their own subtree, up
    to their own cap.
  - **Validation on write:** ints in range; owner cap ≤ instance cap; reserve 0-4.
  - **Surfacing oversubscription:** Σ children caps / parent capacity is shown on read, for
    example "project slots 23 over owner capacity 8 = 2.9× oversubscribed". Oversubscription is
    legal (fair share exists to divide it); it is shown, not refused.
  - **Scope flag:** no need identified on a single-owner instance with default weights.

---

## 5. Sizing the limits: bottleneck-derived caps

### 5.1 A flat per-owner count is the wrong control

A seat is not expensive in itself: **REVIEWER**, a worker process is about 0.1 GB. What a seat
consumes is:

- model spend;
- CI throughput;
- pod build and test resources;
- provider rate limits.

"8 per owner" stands in for all four and fits none of them. It is too many for CI (§5.3) and
says nothing about spend. Each limit should come from its bottleneck, and the per-owner count
stays only as a **runaway fuse** (32).

### 5.2 Mapping onto the tree

Each bottleneck is attached to the **lowest node that contains all its consumers**. That node's
capacity is the minimum of the values attached to it, and fair share (§4.4) divides it. These
are capacities in one tree, **not extra independent flat checks**.

| Bottleneck | Node | Capacity contribution | Exists today? |
|---|---|---|---|
| Model spend | owner (budgets are per owner) | `C_spend` (§5.2.1) | no |
| CI runners for repo R | lowest common ancestor of the projects pushing to R (usually the owner; the instance if owners share R) | `C_ci(R)` (§5.3) | no |
| Pod pressure / memory | workspace | 0 extra seats while deferred | **yes**, `admission.go` (§5.4) |
| Provider RPM/TPM | instance | `C_rl` (§5.5) | no (fuse 64) |
| Runaway fuse | owner | 32 | replaces 8, **only once `C_spend` or `C_ci` is in force** |

```
C_O = min(32, C_spend, C_ci)     # each term absent ⇒ ∞; until S7 lands, C_O = 8 (today)
C_I = min(64, C_rl)
```

Raising 8 to 32 without the bottleneck terms in place would just be "a bigger number". The fuse
replaces 8 only in the same change that brings in a bottleneck term.

**CI is the one bottleneck that may not follow the tree.** When only some of an owner's projects
push to repo R, CI(R) is a **pool** over those projects: an optional `projects.ci_pool` text
column (no such column exists today; projects carry no repo, `000036_task_board.up.sql:11-26`).

- The pool's seats are divided among its member projects by the same `alloc()`.
- A project is `hard_room`-eligible only if its pool has room under its pool share, or the pool
  has idle seats.
- When every coding project of an owner targets one repo (**INFERRED** to be the common case
  here), the pool is the owner node, so this is just the `C_ci` term above.

#### 5.2.1 Spend: an owner budget, enforced as a burn rate

```
C_spend = floor( allowance_per_hour / cost_per_worker_hour )
allowance_per_hour = (budget_period − spent_so_far) / hours_left_in_period   # pace-based
```

- Overspending early lowers the later caps, so the period cannot be blown on day one.
- Running under budget raises them.
- Running claims are never stopped. The cap affects admission only.

**Measured.** `cost_per_worker_hour` = Σ model cost of worker sessions ÷ Σ worker claim-hours,
over a trailing 7 days.

- *Worker sessions:* `session_origins.origin='worker'`, the same marker #2625 uses.
- *Claim-hours:* from the board's claim/transition rows.
- **Data gap, CODE.** `usage_events` records **tokens**, per owner and workspace, with
  `session_id` and `model_id` in the metadata (`api/internal/handlers/proxy_usagestream.go:149-189`).
  Dollars (`CostUSD`) go only to the fleet counter `llmsafespaces_inference_cost_dollars_total`,
  which has no owner or workspace label (`api/internal/services/metrics/metrics.go:219-222`,
  `:236-241`).
- S7b must therefore either (a) add `cost_usd` to the `usage_events` metadata at
  `recordStepUsage`, or (b) price tokens per model.
- Related: per-owner `llm_tokens` quotas already exist at the API proxy
  (`api/internal/handlers/proxy.go:482-512`). **UNVERIFIED:** whether board workers' model calls
  pass through that proxy gate.

**Default when unmeasured:** no budget configured, or no cost data, means no `C_spend` term
(fuse only).

**Open owner decision.**

- The AWS budget alarm `monthlyBudgetUsd` in `lenaxia/llmsafespaces-aws-cdk` defaults to **300
  USD** (`lib/config.ts:281`, `cdk.context.example.json:31`). It alerts at 80% actual and 100%
  forecast (`lib/monitoring-stack.ts:318-320`).
- **REVIEWER, UNVERIFIED:** the actual node cost is about **$953/month**. If so, the alarm is
  under-set against infrastructure alone.
- The owner needs to decide (a) the monthly **model** spend allowance per owner, which is what
  `C_spend` divides, and (b) whether to raise the infrastructure alarm to the real run rate. They
  are separate numbers. The CDK alarm covers the AWS bill (nodes, plus Bedrock if used), not
  third-party providers.

### 5.3 CI: coding stories per repo ≈ CI capacity

```
C_ci(R) = floor( J_R / (p · m) )
  J_R  = concurrent job capacity available to R (runner concurrency)
  p    = pipeline runs per active story-hour   (pushes / PR updates)
  m    = job-hours per pipeline run            (Σ job durations of one ci.yml run)
```

**Evidence that this binds.**

- **MEASURED** (GitHub Actions API, runs created 2026-12-28T18:00Z to 12-29T10:00Z on
  `lenaxia/LLMSafeSpaces`): 712 runs. Up to **95 runs open at once** at 2026-12-28T22:50Z (run
  level, queued and running together).
- Secondary, **UNVERIFIED** (reviewer report): a 57-run CI queue overnight on 2026-12-28/29.
- That happened at an owner cap of 8, so even 8 oversubscribes CI.

**Measured.**

- `J_R`: from the runner config. 81 jobs run on GitHub-hosted `ubuntu-latest` and 3 on the
  self-hosted `lenaxia-dind-runner` (`.github/workflows/*.yml` `runs-on`). The repo is public and
  user-owned, so the hosted concurrent-job limit is the account plan's (**INFERRED**: the plan's
  limit was not read; take it from the account's billing settings).
- `p`, `m`: from the Actions API (`/actions/runs`, `/runs/{id}/jobs`, trailing 7 days, filtered to
  board-worker branches).

**Default when unmeasured:** `C_ci = 8`, today's effective owner cap, which keeps behaviour
unchanged until a measurement exists.

### 5.4 Pod: the existing dynamic pressure gate (already in place)

- `admissionDeferred` (`pkg/board/admission.go:62`) is the per-workspace dynamic gate. It ORs:
  - the #1747 pressure latch (CPU, memory or disk at the 0.90 enter mark);
  - the memory floor `SpawnDefer`, computed reporter-side as min(15% × limit, 8 GiB) with
    hysteresis.

  It is pushed every 30 s with a 2 m TTL (`admission.go:5-30`).
- It is consulted at claimOnce (`engine.go:542`), TaskStart (`engine.go:209`), the pending exit
  (`stage.go:678`) and reviewer mints (`persona.go:368`).
- **Measured:** the live pressure sample.
- **Default when unmeasured:** open (fail-open by design, `admission.go` F5/F6), with the CRD
  memory-probe backstop for a nil sample (`admission.go` "E").
- **Mapping:** the workspace node's eligibility term in `hard_room` (§4.7). `WorkerCap` 25 stays
  as the workspace fuse.
- **No new work** beyond feeding it into `pick`.

### 5.5 Instance: derived from provider rate limits

```
C_rl = floor( min over (provider, model) in use of  u · RPM_limit / rpm_per_worker )   # and TPM likewise
  u = target utilisation (0.7), leaving headroom for interactive sessions
```

- **Measured:**
  - `rpm_per_worker` from `llmsafespaces_inference_requests_total` (`metrics.go:205`) divided by
    the worker gauge;
  - limits from the provider or gateway config;
  - or observed 429s: `relay_router_requests_total{status="429"}`
    (`controller/internal/relay/health.go:79-80`) and `board_model_probe_429s_total`
    (`api/internal/app/board_model_probe.go:61`).
- **Default when unmeasured:** `C_I = 64` (today).
- **Design 0079.** 429s are absorbed at the harness bridge (`pkg/agent/provider429.go`, PR
  #2314), and the relay-side retry is note-only. Sizing `C_I` below the rate limit keeps the
  bridge's retry budget for rare spikes, not steady-state overload.
- **Scope flag: lacks evidence.** The one provider-exhaustion incident (2026-12-13, design 0079
  §0) was handled at the bridge. There is no evidence that worker concurrency drove it. Defer
  (S7c).

### 5.6 Which bottleneck caps first

1. **CI (S7a): real need.** MEASURED queue at today's cap. Smallest change: one `C_ci` term at
   the owner node, measured from the Actions API.
2. **Spend (S7b): real need, blocked on an owner decision** (the allowance) and on the cost-data
   gap (§5.2.1).
3. **Pod: done.** `admission.go` already provides it. S3 just routes it through `pick`.
4. **Rate limits (S7c): defer** (no evidence).

---

## 6. Edge cases

1. **An owner with one workspace.** The tree degenerates to owner cap → workspace → projects →
   epics. Decisions equal today's except project order, which follows fair share in S3 (S2 keeps
   min-vft). The incident's within-workspace half (P_new at 0/1) is still fixed by the project
   floor.
2. **Many workspaces with no ready work.** Their demand is 0 if they hold nothing, so they are not
   active: no floor, no share. If they hold seats, those seats count toward the owner but give
   them no claim on freed seats. Freed seats flow to subtrees with ready work.
3. **A cap edit below current in-flight.** No preemption. The level drains: admissions there are
   denied until `in_use < cap`. `waiting_reasons` says `owner at 9/6 (draining after a cap edit;
   no running worker is stopped)`. Continuations still land (§4.2).
4. **A workspace deleted mid-claim.**
   - `DeleteWorkspace` touches no board rows (design 0078 C2).
   - The census excludes projects whose workspace has `deleted_at IS NOT NULL` from **demand**,
     so they are never picked. Their live seats keep counting until RC1 lapses them (lease
     clock) or the phantom reap reaps them earlier.
   - If the delete lands between the decision and the spawn, the spawn fails, the claim is
     workerless, and the existing lapse and phantom paths heal it (`engine.go:723-724`, "A spawn
     failure never revokes the claim").
   - Gap noted: `dispatchDrive`'s workspace list does not filter `workspaces.deleted_at` today
     (`reconciler.go:2367-2382`). The census filter closes it.
5. **Org-owned workspaces.**
   - The owner is `projects.user_id`, the board owner (R7, `000036_task_board.up.sql:3`), never
     `workspaces.org_id` (`000001_initial_schema.up.sql:680`).
   - Project creation already requires the target workspace's `user_id` to equal the project owner
     (`service.go:688-696`), so an org workspace's projects sit under the member who created them.
   - An org-level quota node is a new cross-workspace feature (non-goal).
   - If a future surface lets a project target another user's workspace, the workspace level
     splits into (owner, workspace) nodes. `WorkerCap` already stays a physical `hard_room` check,
     so that remains correct.
6. **The global instance cap.** A fuse, checked under the owner lock, inexact by at most
   (concurrent owners − 1) (§4.6). Reserve seats count against it.
7. **Clock and lease expiry.** One clock domain (database `now()`), fixed per transaction.
   - A lease lapsing between two decisions frees the seat at the next decision, as today.
   - A zombie worker past its lapse is uncounted (as today) and is the ladder's job.
   - `last_admitted_at` uses the same `now()`, so round-robin order is not skewed by API replica
     clocks.
8. **A continuation into a deleted or archived project.** The bounce's stage predicate still guards
   it (`stage.go:1123-1130`, `WHERE … stage='in_review' AND NOT paused`). A continuation never needs the tree, so it lands or fails exactly as
   today.
9. **Fallback flag flipped mid-flight.** Both policies count the same rows. Flipping changes only
   whether `pick` and floors apply. Claims keep their class column, which flat mode ignores.

---

## 7. Migration and rollout

- **Flag** `board.admissionPolicy` / `LLMSAFESPACES_BOARD_ADMISSIONPOLICY`, values `flat` and
  `hierarchical`.
  - **S2 ships the controller with `flat`.** One entry point and one owner lock, with decisions
    equal to today's four checks. The intended differences are: the §1.3 races closed; M4/M5 as
    continuations; M3 respecting the owner level; the new `waiting_reasons`.
  - **S3 adds `hierarchical`**, default-off for one release and then default-on. `flat` stays as
    the fallback for at least two releases.
- **Migration.** S2 adds the column and table (§4.3). The backfill marks live claims `admitted`,
  which is behaviour-identical because today's census counts them all. The down-migration drops
  both. Old binaries ignore the column.
- **Defaults are behaviour-compatible:** owner 8, instance 64, workspace 25, `worker_slots`
  unchanged, workspace weight 1, project weight = `worker_slots`, reserve 0 until S4a (then 1).
- **Pause seat release** (S2b) is a behaviour change. It ships on its own in a separate release,
  so a regression is easy to attribute.

---

## 8. Proof

### 8.1 TLA+: a new `BoardAdmission` model

- **Where:** a new module `spec/tla/BoardAdmission.tla` with `MC_BoardAdmission.cfg`, a
  `models.tsv` row (distinct / max_distinct / max_prunes) and the README table row.
- **Not an extension of `SprintBoard.tla`.** That model is per-project: `WorkerSlots`, lease
  ladder, 193,089 states (`spec/tla/README.md`, `models.tsv`). Admission is orthogonal to the
  ladder, and composing them would multiply the state space past the lane's bound. Composition is
  by contract: BoardAdmission's `Release` action abstracts every seat-release site that
  SprintBoard models.
- **Model:** 1 owner, 2 workspaces, 3 projects (one at `worker_slots=1`), owner cap 2, 4-5
  stories, actions `Ready`, `Drive` (pick + admit), `Release`, `Bounce`, `Pause`/`Resume`,
  `CapEdit`.
- **Safety:**
  - `AdmittedWithinCaps`: per level, admitted-class `in_use ≤ cap`;
  - `ReserveBounded`;
  - `NoPreemption`: a held seat leaves only via `Release`, `Pause` or `Bounce`'s own row;
  - `ContinuationBounded`: overshoot ≤ in_review rows.
- **Liveness `EventuallyAdmitted`:** `∀ s : □(Ready(s) ∧ PositiveShare(s)) ~> Admitted(s)`, under
  `WF(Release)` and `WF(Drive)`. Release fairness is the lease guarantee: every claim eventually
  releases.
- **Must-fail negatives**, as `negatives.tsv` rows that the lane enforces (`run-tlc-lane.sh`
  failure mode 7):

| Config | Removes | Must violate |
|---|---|---|
| `NEG_FlatCaps` | `pick`; workspaces drive in a fixed order (the `DISTINCT` order) | `EventuallyAdmitted` (the starving workspace) |
| `NEG_NoPriorityReserve` | the reserve, with the owner at cap | `ReserveStoryAdmittedWhenRoom` |
| `NEG_BounceGated` | M4 passes the project gate | `BounceEventuallyLands` |
| `NEG_FloorsNoRoundRobin` | §4.4.3's round-robin (pick by id) | `EventuallyAdmitted` with capacity < active children |

  PR #2670 (OPEN) restructures the NEG convention ("every model has a lane-enforced negative").
  S6 rebases onto whichever convention is on main.

### 8.2 PostgreSQL integration tests (born-red per #2416)

1. **Incident replay:** owner cap 8, W1 holds 7 with a new 1-slot project, W2 holds 1. Freeing
   seats admits per §4.4.6. Red on main (flat order).
2. **Cross-workspace race:** two drives for two workspaces of one owner at 7/8 behind a failpoint
   (`claim.pre_mint`, `engine.go:444`) produce exactly one mint. Red on main (§1.3.1).
3. **TaskStart race:** pre-flight versus a concurrent drive at the cap. Red on main (§1.3.2).
4. **Floor:** a project with ready work and 0 seats is admitted within K − 1 handoffs when
   oversubscribed.
5. **Reserve (S4a):** at owner cap, `task_start` mints `reserve`; a second one is refused; project
   slots still bind.
6. **Bounce in a full project:** it lands as `continuation`, health reports admitted ≤ slots, and
   the drive admits nothing new until the project drains.
7. **Pause:** the seat frees on pause. Resume re-admits, and resume when full releases to backlog
   with attempts preserved.
8. **Live cap edit (S5a):** lowering below in-flight drains with no eviction; raising admits on the
   next decision with no restart.
9. **`waiting_reasons`:** a draft epic plus a full project plus an owner at cap lists all three,
   with holders named.

---

## 9. Alternatives considered

| Option | For | Against |
|---|---|---|
| **Raise the cap** (8 → 16 or 32) | One-line change; ends this incident | Still oversubscribed (project slots sum past any fixed number); the order stays drive order; makes CI oversubscription worse (§5.3); the next incident is the same at a higher number. The owner explicitly asked for more than this |
| **Per-workspace caps only** (drop the owner cap) | Removes the cross-workspace coupling | The owner cap exists to bound one owner's total spend and CI load. Without it, N workspaces mean N× load. It also does nothing for within-workspace fairness (P_new) |
| **Leave it as is**, improve `waiting_on` | Cheapest; the diagnosis gets fast (S1) | Starvation remains possible, and the two §1.3 races remain |
| **Strict priority queue** without fair share | Simple | Starves low-priority work, which violates G2 |
| **A seat ledger table** | Explicit seats | A second source of truth; the #2636 drift class (§4.6) |
| **This design** | One decision point, starvation-free, races closed, caps grounded in bottlenecks | More moving parts: one owner lock, a census query, a class column |

---

## 10. Assumptions

| Assumption | Validation |
|---|---|
| Ownership is a tree (workspace owner = project owner) | `service.go:688-696` at create; adoption keeps it (design 0078 C1) |
| Seats eventually release (needed for liveness) | Lease lapse (`slots.go:43-47`) plus RC1; the ladder's caps bound renewals (design 0073) |
| Reviewer claims are not story seats | `slots.go:27-35`, `:137-140` |
| The census query is cheap at owner scale | **INFERRED**; verified by EXPLAIN in S2 |
| The pause HALT stops the worker at the turn boundary | `pause.go:6-11`; best-effort, with the residual bounded (§4.7) |
| The CI queue is caused by board workers | **INFERRED** (workers push PRs); S7a measures it per branch class before sizing |

---

## 11. Stories

Ordered. Each one is independently mergeable. **[INCIDENT]** means the incident needs it;
**[FOLLOW-UP]** means it is useful but can be cut; **[DEFER]** means no real need has been
identified, per the owner's no-scope-creep rule.

**S1: Name the holder; list every reason; starvation alert. [INCIDENT]**

- *Scope:*
  - `waiting_reasons` (all gates) plus the `project_slots` code;
  - holder naming in the cap detail (census grouped by workspace);
  - metrics `claims_in_flight` and `admission_wait_seconds`;
  - `ready_starved_stories` and the alert.

  No admission change.
- *AC:*
  - A draft-epic, full-project, owner-at-cap row lists all three reasons.
  - The owner cap detail reads `owner at 8/8: 091fa3f6 ×7, aacdc929 ×1`.
  - The alert fires in a PG replay of the incident within N + 5 min.
  - `waiting_on` stays byte-compatible.

**S2: One admission controller, flat-equivalent policy. [INCIDENT]**

- *Scope:*
  - `admitctl.go`: `Admit` called by M1, M2 and M3, and M6 (resume) once S2b lands;
  - the owner advisory lock (owner → workspace);
  - the `claim_admission` column and migration;
  - M4/M5 as ungated continuations (subsumes `tsk-salted-hurdle-covers`);
  - M3 respecting the owner level;
  - the owner-keyed drive and `pokeOwner`;
  - the health invariant on the admitted class;
  - the `board.admissionPolicy=flat` flag.
- *AC:*
  - PG tests 2, 3 and 6 go red → green.
  - All existing slot-gate and fleet suites pass unchanged.
  - The `TestKill_SourceLevelOwnershipPins` pin holds: no `user_id` in engine.go or
    reconciler.go.
  - Decision parity with today on a recorded census corpus, except the listed differences.

**S2b: A pause releases the seat; resume re-admits. [FOLLOW-UP, live evidence]**

- *Scope:* the effective-pause term in the occupancy predicates; resume through `Admit`; the
  denied-resume release.
- *AC:* PG test 7; the paused-row seat is freed without waiting for the lease.
- *Needed:* a real, observed held seat (MEASURED live, §1.5). It did not cause this incident.

**S3: Weighted fair-share floors and handoff (`hierarchical`). [INCIDENT]**

- *Scope:* `alloc`, `pick`, the round-robin floor, `board_admission_last`, default weights; the
  `fair_share` waiting code naming the next recipient.
- *AC:* PG tests 1 and 4; an owner with one workspace sees identical decisions on single-project
  corpora; the flag falls back to flat.
- This is the change that removes starvation.

**S4a: `task_start` may spend a 1-seat owner reserve. [FOLLOW-UP, recommended]**

- *Scope:* the reserve class on M2; the eviction ordering (§4.5); the reserve setting.
- *AC:* PG test 5; the 409 at `engine.go:220` becomes an admit when the reserve is free.
- *Need:* the incident's release-blocker could have been started by hand.

**S4b: The automatic `release_blocking` priority class. [DEFER]**

- *Reason:* S4a covers the need. It amends the #1747 "no priority field" ruling (`engine.go:74-77`)
  and needs an owner ruling. It is only justified if release-blockers must start unattended.

**S5a: Caps as instance settings, live-editable and audited. [FOLLOW-UP]**

- *Scope:* §4.9 S5a, including removing the chart's env pins.
- *AC:* PG test 8; an admin edit takes effect on the next decision; an audit row is written.

**S5b: Per-owner/per-workspace overrides and weights. [DEFER]**

- *Reason:* single owner, default weights suffice; no need identified.

**S6: The TLA+ `BoardAdmission` model and negatives. [FOLLOW-UP, recommended alongside S3]**

- *Scope:* §8.1.
- *AC:* `MC_BoardAdmission` passes in the lane; all four NEGs fail on their named property;
  `models.tsv`, `negatives.tsv` and the README are updated.

**S7a: The CI-derived term `C_ci`. [FOLLOW-UP, real need]**

- *Scope:* measure `J`, `p` and `m` (§5.3) from the Actions API; the `C_ci` term at the owner
  node; the fuse 8 → 32 in the same change.
- *AC:* the measured numbers are recorded in the PR; the overnight queue depth falls under a
  replayed load.

**S7b: The spend burn-rate term `C_spend`. [FOLLOW-UP, blocked on an owner decision]**

- *Scope:* `cost_usd` into `usage_events` (or token pricing); the burn-rate term.
- *AC:* the cap follows a synthetic budget's pace.

**S7c: The rate-limit-derived instance term `C_rl`. [DEFER]**

- *Reason:* no evidence that worker concurrency drives 429s (§5.5).

**Not a story. [DEFER]:** exact instance-level admission and fair share across owners (§4.6). No
cross-owner contention has been observed.

**Minimum cut for the incident:** S1 → S2 → S3. Recommended next: S4a, S6, S7a.

---

## 12. Open owner decisions

1. **Pause semantics:** a pause releases the seat (§4.7). Confirm.
2. **Reserve:** the default size (1). Should agent surfaces be able to spend it, or only the human
   REST/UI?
3. **S4b:** amend the #1747 "no priority field" ruling, or not.
4. **Spend:** the monthly model-spend allowance per owner, and whether to raise the AWS
   `monthlyBudgetUsd` (300) to the real run rate (about $953/month, REVIEWER, unverified).
5. **Fuse:** 32 per owner, applied only together with a bottleneck term.
