# 0078 — Cross-workspace board visibility & adoption: the user-scope listing flag + the orphan adoption verb

**Status:** Design (2026-12-13) — the deep-dive verdict + spec the #2309 implementation stories build against.
**Date:** 2026-12-13
**Issues:** #2309 (the requirement — user-scoped board listing + adopt orphaned projects) ·
#1747 (the structural binding ruling — amended narrowly by this design, §6) ·
design 0067 (the task board's original architecture) · design 0077 (#2307 — the
resolved-config-with-source vocabulary §8 stays consistent with).
**Affects (design-only here; the gated stories implement):** `pkg/board/{reads.go,store.go,service.go,rows.go,events.go}` ·
`api/internal/handlers/{board.go,board_automation_manager.go}` + `api/internal/server/router.go` ·
`cmd/workspace-agentd/{mcp_server.go,board_manager_tools.go,strict_board_args.go}` ·
`pkg/mcp/board_tools.go` · `sdks/openapi.yaml` + `sdks/typescript` · `docs/api/mcp.md` ·
`frontend/src/{api/board.ts,pages/BoardPage.tsx}`. **No DB migration. No controller change. No TLA+ change.**

---

## 0. VERDICT: BUILDABLE WITH CONSTRAINTS

The feature is buildable, with materially less machinery than the issue's grounding section anticipated:

- **No DB migration is required.** The orphan mechanism already exists and is stable: workspaces soft-delete
  (`workspaces.deleted_at`, `api/migrations/000001_initial_schema.up.sql:676`), so `projects.target_workspace_id`
  (migration `000036_task_board.up.sql:16`, FK at :31–35 with **no ON DELETE action**) never dangles — the
  referenced row survives forever. Provenance and the orphan marker are **read-edge derivations** (a LEFT JOIN on
  the existing PK), the audit rides the existing `board_events` table, and `idx_workspaces_deleted`
  (`000001:1436`) already serves the orphan scan.
- **Adoption is one transactional UPDATE** — `projects.target_workspace_id` is an ordinary mutable FK column; the
  engine's every claim-scan predicate keys on it (`pkg/board/engine.go:37-56`), so a rebind alone re-homes the
  whole project into the adopting workspace's claim pool, slot arithmetic, and cooldowns. No engine changes.
- **One premise in the issue is stale and the design corrects it (§2):** the user REST surface (`/api/v1/me/projects`)
  and the UI (`BoardPage.tsx:158` → `boardApi.listProjects()`) are **already user-scoped across workspaces** —
  orphans already render there today, unmarked. The genuinely workspace-scoped surfaces are the in-workspace
  agent seam (the `board_list` MCP tool family + the pod-automation REST routes). The flag lands on the agent
  seam; the REST/UI surfaces need provenance + the orphan marker + the adopt action, not a scope flag.

**The constraints (C1–C4), each enforced by a born-red pin (§9):**

- **C1 — the #1747 amendment closes a live loophole, it does not just add a path.** The structural-binding refusal
  is agent-surface-only today: `pkg/board/service.go:624-627` lets the **user REST surface retarget a LIVE project
  cross-workspace** (any target workspace the user owns, target-ownership check that does not even filter
  `deleted_at`). The amendment makes adoption the single legal retarget path, orphan-only, on every surface —
  the user-surface retarget in `UpdateProject` is closed in the same change that adds `AdoptProject`.
- **C2 — adoption refuses while a claim is live.** Workspace deletion does not clear board claim state
  (`DeleteWorkspace` touches no board rows — `api/internal/services/workspace/workspace_service.go:851-874`); the
  global reconciler lapses expired leases without a workspace predicate (`pkg/board/reconciler.go:1062`), so stale
  claims self-heal, but adoption refuses **unexpired** claims (`GuardClaimLive`, rows named) and force-clears
  **expired** ones in the adoption transaction (provably dead: the source pod is gone, the claim cannot renew —
  clear without failure-marking, attempts preserved).
- **C3 — provenance is derived, never denormalized.** `target_workspace_name` and the orphan marker render at the
  read edge (the `decorateProject` backpressure precedent, `pkg/board/rows.go:44-48`); no snapshot columns, no
  sync machinery, always current.
- **C4 — the adoption guard is transactional with row locks.** `SELECT … FOR UPDATE` on the project row and the
  source workspace row inside the adoption transaction makes the deleted-check and the rebind atomic against the
  only concurrent writer (`MarkWorkspaceDeleted`'s UPDATE); deletion is one-way (no path clears `deleted_at` —
  verified by grep across `api/`), so a locked "deleted" reading can never flip live (§4).

---

## 1. Q1 — Storage reality check

**Schema (migration `000036_task_board.up.sql`):**

| Entity | Workspace binding | Cascade on workspace deletion |
|---|---|---|
| `projects` (000036:9–27) | `target_workspace_id uuid` (:16), FK `projects_target_workspace_id_fkey` → `workspaces(id)` (:31–35), **no ON DELETE action** | Workspace DELETE would be **refused by Postgres** while any project references it — but the deletion path never hard-deletes (below), so the refusal never fires |
| `epics` (000036:44–72) | none (project-bound: `project_id` FK ON DELETE CASCADE) | n/a |
| `tasks` (000036:78–137) | none (project+epic composite FK anchor) | n/a |
| `board_dependencies` / `board_transitions` / `board_events` / `board_subscriptions` | none (task/project-keyed) | n/a |

**The workspace deletion path — why orphans exist and are the ONLY outcome:**

1. `Service.DeleteWorkspace` (`api/internal/services/workspace/workspace_service.go:850-874`): `verifyOwner` →
   **delete the Workspace CRD** (`wsClient.Delete`, the controller finalizer tears down pod/PVC) →
   `s.markDeleted(ctx, workspaceID)` (:874).
2. `markDeleted` (:222-241) is a fire-and-forget goroutine calling `db.MarkWorkspaceDeleted`
   (`api/internal/services/database/database.go:651-690`): **one UPDATE** —
   `UPDATE workspaces SET deleted_at = NOW() … WHERE id = $1 AND deleted_at IS NULL` — plus a bindings purge, in
   one transaction.
3. **No board interaction anywhere in the path.** `projects`, `epics`, `tasks` rows are untouched. The FK stays
   satisfied because the workspace row survives the soft delete. **The operator report is CONFIRMED:** a deleted
   workspace's projects survive, still owned (`projects.user_id` is a plain text column, the owner's id —
   000036:14), reachable only through owner-keyed reads (`pkg/board/reads.go:393-397`:
   `SELECT … FROM projects WHERE user_id=$1`).
4. **One-way:** nothing in `api/` ever writes `deleted_at = NULL` on `workspaces` (grep: the only writer is
   `MarkWorkspaceDeleted`; no restore/undelete path exists). An orphan's `target_workspace_id` can therefore
   never be satisfied again — new workspaces mint new UUIDs (`workspaces.id DEFAULT gen_random_uuid()`,
   `000001:667`). Adoption is the only route back to a claimable board.

**Workspace states, precisely (the board must not conflate them):**

| State | DB row (`workspaces`) | CRD | Board effect today |
|---|---|---|---|
| active | `deleted_at IS NULL` | exists, running | claims spawn normally |
| suspended | `deleted_at IS NULL` | exists, pod deleted / PVC retained | claims FROZEN by the SuspendSource consult (`pkg/board/suspend.go:86-96` ← `api/internal/app/board_suspend_source.go` CRD-phase feed); **the workspace still exists** |
| deleted (orphan source) | `deleted_at NOT NULL` | gone | rows unreachable from every workspace-keyed engine predicate; owner-keyed reads still list the project |

## 2. Q2 — Listing scope: where each surface scope-resolves, and the flag's shape

**The surface map (measured, not assumed):**

| Surface | Entry point | Scope resolution | Orphans visible today? |
|---|---|---|---|
| In-workspace MCP `board_list` | `cmd/workspace-agentd/mcp_server.go:154-165` → `board_manager_tools.go:537` → `client.BoardManagerListTasks` → `POST /internal/v1/automation/board/projects/:id/tasks` (`api/internal/server/router.go:1387`) → `PodAutomationHandler.BoardManagerListTasks` (`api/internal/handlers/board_automation_manager.go:710-748`) → `Service.ListTasksInWorkspace` (`pkg/board/reads.go:1163-1172`) → `resolveProjectInWorkspace` (:1175-1191): `WHERE target_workspace_id = $1::uuid` | **workspace** (the pod's SA-resolved identity; `requireManagerAction`, `pkg/board/service.go:427-435`) | no — foreign project = plain 404 |
| Pod-automation REST twins | same routes (above) | **workspace** | no |
| User REST `/api/v1/me/projects` | `api/internal/server/router.go:2449-2462` → `BoardHandler.ListProjects` (`api/internal/handlers/board.go:210-221`) → `Service.ListProjects` (`pkg/board/reads.go:393-408`): `WHERE user_id=$1` | **user** (R7) | **yes — already listed**, unmarked |
| User REST per-item (`/me/projects/:id`, tasks, epics) | `ownerProject` (`board.go:153-165`) → `store.resolveProject` (`pkg/board/store.go:193-210`): `WHERE id=$1 AND user_id=$2` | **user** | yes — readable (the read perimeter never discloses foreign rows: plain 404) |
| External MCP `board_list_projects` | `pkg/mcp/board_tools.go:76-80` → the `/me` routes | **user** | yes — already listed |
| UI `BoardPage` | `frontend/src/pages/BoardPage.tsx:158` → `boardApi.listProjects()` (`frontend/src/api/board.ts:327`, GET `/me/projects`); target-workspace names render from `workspacesApi.list()` (:515-520) — a deleted workspace's name is **absent from that list**, so orphan rows render with unknown provenance | **user** | yes — but provenance renders blank |

**The stale-premise correction:** the issue's "board UI / REST reads resolve strictly against the CURRENT
workspace" holds only for the agent seam. The user REST/UI/external-MCP surfaces are user-scoped already —
the actual REST/UI gaps are (a) no provenance/orphan marker, (b) no adopt action. This correction reshapes the
acceptance pins' *location* (the byte-identical default pin lands on the agent seam, where the workspace-scoped
default actually lives) without changing any pin's substance.

**Decision — the flag shape: `scope: "workspace" | "user"` on a NEW agent-seam tool `board_list_projects`.**

- **A new tool, not an overload of `board_list`.** `board_list` is a *tasks* projection (per-project stage/claim/
  lease columns + ready set, `board_automation_manager.go:710-748`); folding a project listing into it would make
  one tool answer two incompatible row shapes. The external MCP surface already carries the name
  `board_list_projects` (`pkg/mcp/board_tools.go:76`) — the agent seam gains the same verb, making the two MCP
  surfaces' vocabularies converge instead of diverging.
- **`scope` is a closed enum string**, not a boolean — house style (`board_get_config`'s `tier: user|project`,
  `board_wait`'s `waitOn: user|event`, the `stage`/`failed` enums on `board_list`): booleans have no room to grow
  and read badly at the call site. `"workspace"` (default) = the caller's workspace's unarchived projects;
  `"user"` = ALL the caller's unarchived projects across workspaces.
- **"Unarchived" = `status='active'`** on both arms (the issue's wording; archived boards are reversible storage,
  their resurrection is `board_project_unarchive`, not a listing concern). The default arm is a NEW tool — today's
  agent-seam behavior is unchanged by construction, and the regression pin pins the default arm's response shape
  byte-for-byte anyway (§9 pin 1).
- **Pagination: none, deliberately.** Every board list surface today is whole-result (`board_list` = one
  project's every task; `ListProjects` = every project; `board_health` = the whole snapshot) and the row count is
  human-bounded (projects are created by the owner, one workspace selector click each). Adding pagination here
  would make the agent seam's only project listing the first paginated board read, with no consumer able to drive
  it. Revisit under the #1837 bulk-cap discipline if a fleet-scale caller ever appears.
- **Provenance columns (additive on the shared `Project` DTO, `pkg/board/rows.go:22-51`):**
  - `target_workspace_name string` — read-edge derivation: `LEFT JOIN workspaces w ON w.id = p.target_workspace_id`
    (the row survives soft-delete, so the name renders even for orphans; empty only if the row were hard-missing,
    which the FK makes impossible for orphans and `CreateProject`'s existence check — `service.go:543-549` — makes
    impossible at mint).
  - `target_workspace_orphaned bool` — `w.id IS NULL OR w.deleted_at IS NOT NULL`, computed in the same join.
    One boolean is the whole orphan marker; the suspended nuance stays in the existing `backpressure` note
    (informational class, `pkg/board/board.go:544`).
  - Rendered on EVERY surface that serializes `Project` (the DTO is shared): the new agent-seam tool, the
    `/me/projects` REST list + `GetProject`, the external MCP tool, the UI. The UI swaps its
    `workspacesApi.list()`-derived name for the row's own `target_workspace_name` and renders an "orphaned"
    badge + the adopt affordance (§5) when `target_workspace_orphaned`.
- **The no-cross-user-leak guarantee:** the `scope:"user"` query filters `WHERE user_id = $actor AND status='active'`
  (`idx_projects_user_status` (000036:38) serves it — `user_id` is the leading column). On the agent seam the
  actor's user id is the SA-resolved owner from `PodAutomationHandler.resolve` (the #2258-adjacent seam:
  TokenReview → workspace row → owner), never a client-supplied argument; on the user REST surface it is the JWT
  subject (`board.go:134-141`). Another user's projects are structurally absent from the result — not filtered
  client-side. **Pin: seed user A + user B projects; A's `scope:"user"` listing returns exactly A's rows; B's
  orphan is invisible to A on the listing AND a plain 404 on a direct adopt (§9 pins 2–3).**

**Engine-level signature (the ONE new read):**

```go
// ListProjectsByUser lists the owner's unarchived projects across every
// workspace (scope arm "user"); ListProjectsWorkspace lists the one
// workspace's (scope arm "workspace" — the agent seam's default arm).
// Both derive provenance (target_workspace_name, target_workspace_orphaned)
// via the same LEFT JOIN; the decorateProject hook renders them.
func (s *Service) ListProjectsForScope(ctx context.Context, actor Actor, scope string) ([]Project, error)
```

(`ListProjects(ctx, userID)` stays byte-identical for the REST list; the new method wraps it for the `user` arm
and adds the workspace arm — the DTO gains the two derived fields, rendered by `decorateProject` everywhere.)

## 3. Q3 — Workspace existence check + the TOCTOU closure

**Existence resolves from the `workspaces` DB row** — not the CRD, not Redis:

- `deleted_at IS NULL` ⇔ exists (active or suspended — suspension is CRD-phase truth consulted separately by the
  claim choke point, `pkg/board/suspend.go:86-96`; the DB row does not move on suspension).
- `deleted_at IS NOT NULL` ⇔ deleted — the adoptable-source state.

This is the same resolution `CreateProject`'s target check already uses
(`SELECT user_id FROM workspaces WHERE id=$1`, `pkg/board/service.go:543-549`) and the user-surface retarget check
(:624-627) — minus their missing `deleted_at` filter, which is exactly constraint C1's loophole shape (a retarget
into a deleted workspace is legal today).

**The states the adoption guard distinguishes (loud, actionable, distinct messages):**

1. Source row has `deleted_at IS NULL` → refuse `workspace_binding`: *"the source workspace still exists — live
   projects are not adoptable; adoption is for orphans whose source workspace is deleted (ruling #1747 amended
   2026-12-13)"*. If the CRD reports the workspace SUSPENDED (the SuspendSource consult), the message names it:
   a suspended workspace exists — activate or delete it first. (Suspension is advisory flavor on the same
   refusal — the guard's predicate stays the DB row; the CRD-phase consult is best-effort, mirror the
   `workspaceSuspended` nil-inert hygiene.)
2. Source row deleted → adoptable. Proceed to the transaction below.
3. Destination (user surface: body `target_workspace_id`; agent seam: the pod's resolved workspace) must be a
   LIVE workspace owned by the caller: `SELECT user_id, deleted_at FROM workspaces WHERE id=$dest` →
   `user_id = actor.UserID AND deleted_at IS NULL`, else `workspace_binding` ("destination must be a live
   workspace you own").

**TOCTOU closure — the transaction:**

```sql
BEGIN;
-- Lock the project row (also the claim-liveness check's anchor).
SELECT … FROM projects WHERE id = $project AND user_id = $actor FOR UPDATE;
-- Lock the SOURCE workspace row: serializes against MarkWorkspaceDeleted's
-- UPDATE (the only writer of deleted_at) — check and rebind are atomic
-- with respect to concurrent deletion, in EITHER order.
SELECT user_id, deleted_at FROM workspaces WHERE id = projects.target_workspace_id FOR UPDATE;
-- Guard: source deleted_at IS NOT NULL (the C2 claim check rides the same tx).
-- Lock the DESTINATION workspace row; guard live + owned.
SELECT user_id, deleted_at FROM workspaces WHERE id = $dest FOR UPDATE;
UPDATE projects SET target_workspace_id = $dest, updated_at = now() WHERE id = $project;
-- C2: force-clear EXPIRED claims (see §7); refuse UNEXPIRED (pre-checked).
INSERT INTO board_events … action='adopt_project' …;
COMMIT;
```

- **Deleted-between-check-and-rebind (the adoptable direction):** impossible to get wrong — if we read
  `deleted_at NOT NULL` under `FOR UPDATE`, `MarkWorkspaceDeleted`'s `UPDATE … WHERE deleted_at IS NULL` either
  ran before us (we see the row) or blocks behind our lock and is a no-op match-wise after commit; and nothing
  ever clears `deleted_at` (§1) so the locked "deleted" reading cannot flip live.
- **Deleted-after-a-live-refusal (the refusal direction):** a workspace deleted between the guard's live-reading
  and the caller's next attempt just makes the retry succeed — a false refusal is retry-safe, never a corruption
  vector. No lock gymnastics needed for it.
- **Concurrent resurrection:** no such path exists (§1, verified) — the row lock is the belt that also guards
  against one being added later; the guard pin fails loudly if any writer of `deleted_at = NULL` appears
  (§9 pin 6 names the mutation).
- **The project row lock** additionally serializes concurrent adopt-vs-adopt and adopt-vs-update on the same
  project (double-adoption is the idempotency key's job — §6 — the row lock is the race's backstop).

## 4. Q4 — The #1747 amendment surface and the retarget path

**Where the binding is enforced today (grep-complete):**

| Site | Surface | Behavior |
|---|---|---|
| `requireAgentWorkspaceTarget` (`pkg/board/service.go:437-448`, called at :530) | agent (create) | target must equal the pod's workspace |
| `requireManagerAction` (:427-435) | agent (every manager row action) | the pod manages only its own workspace's board |
| `UpdateProject` retarget branch (:619-627) | agent: refuse · **user: ALLOW** (any target the user owns — no `deleted_at` filter, live or deleted) | the loophole C1 closes |
| Storage | none | `projects_target_workspace_id_fkey` is a plain FK — no binding constraint |

**Decision — a NEW dedicated verb, `board_adopt_project`; `board_update_project` never retargets again:**

- **Audit semantics:** adoption is a *state-changing rebind with a before/after pair* — it deserves its own
  `board_events` action (`adopt_project`, payload `{from_workspace_id, to_workspace_id}`) that an operator can
  query and a ruling can cite. Overloading `update_project` would bury rebinding inside a rename-and-tags event.
- **Payload shape:** adoption's payload is closed (project addressing + destination + `request_id`);
  `update_project`'s is open-fielded. The house's file-only-payload machinery (`board_validate_file`) exists for
  *large document payloads* (story/epic/import-plan/config bodies); adoption's two scalar fields ride the wire
  body exactly like `board_create_project`'s (`board_automation_manager.go:88-119`) — **no `board_validate_file`
  op** (Q8's "if payload-bearing": it is not file-bearing).
- **Tool-description voice:** the amendment text lives in the adoption tool's description ("the ONE legal
  workspace-retarget path — orphan-only — ruling #1747 amended 2026-12-13, issue #2309"), where every
  ruling-carrying guard lives in this codebase (the `requireAgentWorkspaceTarget` detail-string discipline,
  `service.go:445-447`).
- **One enforcement point:** `UpdateProject`'s user-surface retarget branch is DELETED (agent refusal stays); the
  guard pin (§9 pin 9) fails if any path other than `AdoptProject` writes `projects.target_workspace_id` to a
  different value.

**Shapes:**

```
Engine:    Service.AdoptProject(ctx, actor Actor, projectID, destWorkspaceID, requestID string) (*Project, error)
REST user: POST /api/v1/me/projects/:id/adopt   {target_workspace_id, request_id?} → 200 Project (with provenance)
Agent seam: POST /internal/v1/automation/board/projects/:id/adopt   {request_id?}
            — destination STAMPED from the pod identity (the BoardCreateProject stamping discipline,
            board_automation_manager.go:108: req.TargetWorkspaceID = ws), never client-supplied
External MCP: tool board_adopt_project — args: project_id (required), target_workspace_id (required),
            request_id (optional) → the /me route (no ambient workspace on the owner surface)
Agentd MCP: tool board_adopt_project — args: projectId (required), requestId (optional) → the pod seam
```

**Audit event model** (the existing `eventWriter` discipline — `pkg/board/events.go`, the
`(project_id, id)` PK replay): action `adopt_project`, itemKind `project`, actor as resolved, payload
`{"from_workspace_id": "<old>", "to_workspace_id": "<new>", "cleared_claims": <n>}`; `request_id` idempotency —
a replayed id hits the PK and the engine returns the original outcome (200-with-original, the
`board_events` invariant 4 shape, 000036 §6 header).

## 5. Q5 — Ownership + security

- **Caller identity rides the seam, never the wire:** agent seam = `PodAutomationHandler.resolve` (SA token →
  TokenReview → the workspace row → its owner); user surfaces = the JWT subject (`board.go:134-141`). Neither
  surface accepts a user-id argument.
- **Foreign orphans are INVISIBLE, not merely refused:** `AdoptProject` resolves through
  `store.resolveProject(actor.UserID, …)` (`pkg/board/store.go:193-210`) — a foreign row renders the same plain
  404 a miss renders (the `ownerProject` perimeter discipline, `board.go:153-165`: "never disclosed, never
  suggested across the boundary"). No existence leak, no did-you-mean across users.
- **The user-scope listing never leaks:** the `user_id` predicate is the query's FIRST filter (§2); no client
  switch can widen it (the scope enum selects between two owner-keyed queries, both bound to the actor's id).
- **The destination workspace is owned + live** (§3 case 3) — adoption cannot inject a project into a workspace
  the caller does not own, and cannot adopt INTO a deleted workspace (no point; loud refusal).
- **Born-red pins for each refusal:** live-source refusal (§9 pin 4), foreign-project 404 (pin 3), foreign
  destination (pin 5's second arm), suspended-source distinct message (pin 4's second arm).

## 6. Q6 — Engine interactions after adoption

- **Claim-then-spawn:** `eligibleProjectsSQL` (`pkg/board/engine.go:37-56`) keys every predicate on
  `p.target_workspace_id = $1::uuid`; `claimOnce` (`engine.go:423-439`) binds the claiming workspace. Post-rebind,
  the project's epics/stories join the ADOPTING workspace's candidate pool with zero engine changes — the first
  claim into the adopted board is the proof pin (§9 pin 5's second arm).
- **Worker-slot budgets:** the project budget (`projects.worker_slots`, 000036:17) is a project column — carries
  verbatim. The workspace fleet cap counts claims across the workspace's projects
  (`eligibleProjectsSQL`'s count subquery, engine.go:37-56) — the adopted project's claims now count against the
  ADOPTING workspace's cap, which is correct (its pods do the work). `workspaceFleetLock`
  (`engine.go:418-421`, the per-workspace advisory xact lock) serializes the adopted project's claims inside the
  adopting workspace's mint window — the one lock order holds (fleet lock before any row lock, both mint sites).
- **Cooldowns:** `tasks.cooldown_until` and `projects.slot_cooldown_until` are plain timestamps — they carry and
  keep throttling in the adopting workspace. Correct: an orphan that was mid-backoff should not lose its backoff.
- **In-flight state — PROVEN from the deletion path (not assumed):** `DeleteWorkspace`
  (`workspace_service.go:851-874`) deletes the CRD, soft-deletes the DB row, and **touches no board rows**;
  workers are pod-local sessions, so every claim's worker died with the pod; the reconciler's lapse sweep is
  GLOBAL (`reconciler.go:1062` — `WHERE id=$1 AND stage='in_progress' AND (lease_expires_at IS NULL OR
  lease_expires_at < now())`, no workspace predicate anywhere in the Sweep), so expired claims self-heal within a
  sweep cadence. Adoption therefore: **refuses UNexpired claims** (`claim_token IS NOT NULL AND
  lease_expires_at > now()` — `GuardClaimLive`, the rows named, the delete_epic precedent's guard vocabulary) and
  **force-clears EXPIRED ones in the adoption tx** (`claim_token=NULL, assignee_session=NULL, stage→'backlog'`,
  attempts UNCHANGED, no failure overlay — the S5 depose philosophy: the workspace's deletion is not the
  worker's failure). The wedge window is bounded by the lease TTL and exists only for a project deleted
  mid-claim.
- **Pending waits / typed event-waits:** story-keyed platform conditions (`board_wait`'s closed grammar) —
  project-scoped rows keyed by `project_id`; unchanged by the rebind. `pending_input` rows keep stage + origin;
  their exits (manager moves, the pending-input re-claim) resolve per-surface and work in the adopting workspace
  post-rebind (the re-claim consult rides `admissionDeferredForProject`, which re-reads the row's CURRENT
  target workspace inside the tx — `pkg/board/admission.go:73-88` — so post-adoption claims consult the
  adopting workspace's drives, the desired direction).
- **Subscriptions (design 0076, migration 000065):** rows keyed `(entity_id, subscriber)` + `project_id` —
  project-bound, carried automatically. The subscribers were sessions of the deleted pod — dead ids; the
  dead-subscriber sweep (000065 header) prunes them; the Redis wake keys (`boardsubwake:{ws}`) are
  workspace-scoped and TTL'd — stale keys are inert. New subscriptions in the adopting workspace wake normally.
- **`board_sweeps` watermark:** global scope-keyed — unaffected. **`due_mark` scans** (`pkg/board/due_mark.go:108`)
  key on the row's CURRENT target workspace — post-adoption the adopting workspace's scan picks the project up;
  nothing dangles.

## 7. Q7 — Config provenance on adoption

**Decision: EVERYTHING carries; NOTHING resets.**

- Project-scoped overrides live in `board_project_config_overrides` keyed `(project_id, key)`
  (`api/migrations/000042_board_config.up.sql:60-76`; the 000049 stagePersonas and 000056 wrapUpReviewer
  grow-the-vocabulary CHECK swaps) — **project-bound rows, not workspace-bound**. Adoption does not touch the
  table; the overrides ride the project id unchanged.
- The user-tier defaults (`board_config_defaults`, keyed `(user_id, key)`, 000042:50-57) resolve against the
  OWNER, who is unchanged — identical defaults in any workspace.
- stagePersonas values are ROLE REFERENCES (instance-level role ids, validated at set time per the 2026-10-29
  owner ruling) — workspace-independent; carry safely. `reviewColumn`, `autoAssignReviewer`, `wrapUpReviewer`,
  `defaultWorkerSlots` (project column) — all carry.
- **Justification:** config is project-property-shaped, not workspace-property-shaped; resetting would silently
  change review routing for a project whose `reviewColumn`/personas were deliberately tuned — a behavior change
  the owner never asked for. This is the same source-anchored thinking #2307's design 0077 §1.6 rules for
  resolved config: every override keeps its provenance and its effect; adoption re-homes the *binding*, not the
  *identity*.

## 8. Q8 — Parity

| Surface | Change | Pin |
|---|---|---|
| agentd MCP | `board_list_projects` (new; `scope` enum) + `board_adopt_project` (new) — registry `cmd/workspace-agentd/mcp_server.go` (boardManagerTools + the name allowlist ~:1443-1470), dispatch `cmd/workspace-agentd/board_manager_tools.go:528-570`, strict-args `cmd/workspace-agentd/strict_board_args.go:125` | dispatch + strict-args tests (the mcp_server_test.go family) |
| pod-automation REST | `GET …/board/projects?scope=user|workspace` (the listing twin) + `POST …/board/projects/:id/adopt` — `api/internal/server/router.go:1381-1450` + `board_automation_manager.go` | handlers seam tests (`board_automation_test.go` family) |
| User REST | `POST /api/v1/me/projects/:id/adopt` + additive `Project` fields — `router.go:2449-2462` + `board.go` | handlers tests + OpenAPI contract |
| External MCP | `board_adopt_project` tool; `board_list_projects` args unchanged (already user-scoped), response gains provenance fields — `pkg/mcp/board_tools.go` | `pkg/mcp/board_tools_test.go` |
| OpenAPI | `/me/projects/{id}/adopt` path + `BoardProject` schema fields (`target_workspace_name`, `target_workspace_orphaned`) + `BoardAdoptProjectRequest` — `sdks/openapi.yaml`; **`TestOpenAPIRouterContract` allowlist row** (`api/internal/server/router_openapi_contract_test.go`); `make openapi-validate` | the contract test + CI |
| TS SDK | `adoptBoardProject` method + `BoardProject` fields — `sdks/typescript/src/client.ts`; `make sdk-check` | sdk-contract CI |
| docs | `docs/api/mcp.md`: the owner-surface table gains `board_adopt_project`; the agent-surface section gains `board_list_projects` + `board_adopt_project` (house voice); **the #1747 amendment text** (§6 below) recorded beside the existing #1747 references | docs review |
| TLA+ | `spec/tla/SprintBoard.tla` (217 lines) models tasks/stages/claims/dependencies — **zero workspace or project-binding vocabulary** (grep: no `workspace` hit). Modeling impact: none for the core state machine; adoption is a binding rewrite OUTSIDE the modeled state space. Scoped out with this rationale; a future fleet/slots round would add `Adopt(project, ws')` as a binding-rewrite transition. | n/a (stated here) |
| UI | provenance render + orphan badge + adopt affordance (calls the REST route) — `frontend/src/pages/BoardPage.tsx`, `frontend/src/api/board.ts` | vitest pins |

## 9. The test plan — every #2309 born-red pin, mapped to its concrete home

| # | Issue pin | Test location | Born-red evidence |
|---|---|---|---|
| 1 | board_list default byte-identical (workspace-scoped) | `pkg/board` integration (the PG harness family, `harness_test.go` pattern): the default arm's response shape (project fields + rows) pinned before/after; `api/internal/handlers` `board_list_health_seam_test.go` family for the seam | pin RED under any default-arm shape mutation |
| 2 | opt-in flag: all of the user's unarchived projects across workspaces incl. orphans + provenance | `pkg/board` integration: seed A-ws1 (live), A-ws2 (live), A-ws3 (deleted → orphan), B-ws4; `ListProjectsForScope(user)` returns exactly A's three with `target_workspace_orphaned` true on ws3's row + names; `scope=workspace` returns one | RED pre-implementation (the method does not exist — compile-red first, then shape pins) |
| 3 | no cross-USER leak | same harness: user B's rows absent from A's `scope=user` result; foreign orphan adopt → plain 404 (the resolveProject perimeter), no did-you-mean | RED under a mutation that drops the `user_id` predicate |
| 4 | adoption refused while source exists (live + suspended arms) | `pkg/board` integration: adopt with source `deleted_at IS NULL` → `GuardWorkspaceBinding` + the actionable detail; suspended-source arm asserts the distinct message | RED pre-implementation |
| 5 | adoption allowed for orphans; epics/stories claimable in the adopting workspace | `pkg/board` integration: seed orphan with backlog story → `AdoptProject` → `claimOnce` serving the adopting workspace; slot/cooldown columns carried; `board_events` carries `adopt_project` with from/to + `cleared_claims`; idempotent replay (same request_id) returns the original outcome | RED pre-implementation |
| 6 | TOCTOU closed | `pkg/board` integration: the FOR UPDATE tx shape pinned by a concurrent-writer test (a `MarkWorkspaceDeleted` racing the adopt — the interleaving asserted: adopt-after-delete succeeds, delete-during-adopt blocks/no-ops); the guard pin naming `deleted_at = NULL` as the mutation that must stay absent | RED under a resurrection-path mutation (none exists — the pin is the tripwire) |
| 7 | audit event: before/after + actor | pin 5's event assertions + `board_events` replay pin | RED pre-implementation |
| 8 | MCP + REST + OpenAPI + TS SDK parity; docs | `api/internal/handlers/board_parity_test.go`: a new `adopt_project` parity row (REST + external MCP + agent columns, the matrix's shape) + `TestOpenAPIRouterContract` allowlist row + `make openapi-validate` + `make sdk-check` + docs review | RED pre-implementation (parity matrix requires the row) |
| 9 | #1747 amendment: adoption is the ONE legal retarget path | `pkg/board` service test + handlers pin: user-surface `UpdateProject` with a changed `targetWorkspaceId` → `workspace_binding` refusal on EVERY surface (the C1 closure); agent-surface pin already exists — extend `pkg/board/1747_kill_test.go`; a scan pin asserts no other writer of `projects.target_workspace_id` outside `AdoptProject` + `CreateProject` | RED pre-closure (the user surface retargets today — the pin documents the loophole's death) |

## 10. What does NOT change

- The engine's claim/lease/fairness machinery — every predicate keys on the row's current
  `target_workspace_id`; adoption re-homes by writing that column.
- `board_list` (tasks projection), `board_health`, search, SSE, the verdict/wrap-up/wait families — untouched.
- The workspace deletion path itself — orphans are a legitimate state this design makes *visible and
  recoverable*, not a bug to prevent at deletion time (blocking workspace deletion on live boards would couple
  two lifecycles the owner deliberately kept independent).
- Ruling #1747's agent-surface guards (`requireManagerAction`, `requireAgentWorkspaceTarget`) — unchanged; the
  amendment adds exactly one legal retarget path and closes the user-surface one.

## 11. The ruling #1747 amendment text (for docs + the tool description)

> **#1747, amended 2026-12-13 (issue #2309, design 0078):** a project's target workspace is bound structurally;
> no surface may retarget it — with exactly ONE exception: **adoption**. `board_adopt_project` rebinds a project
> whose source workspace is DELETED (`workspaces.deleted_at` set) into a live workspace the caller owns,
> transactionally (the existence check and the rebind share one transaction; the project and workspace rows are
> locked), audited (`adopt_project` event carrying from/to workspace ids), and idempotent by `request_id`. A
> project whose source workspace still exists — active or suspended — is NOT adoptable: adoption of a live
> board would be a cross-workspace hijack. The pre-amendment user-surface retarget in `board_update_project`
> is closed by this amendment; `board_update_project` refuses workspace retargeting on every surface.

## 12. The story split (the three gated stories, patched in place)

1. **listflag** (`tsk-gilded-yacht-hauls`): §2's `ListProjectsForScope` + the provenance derivations (DTO +
   `decorateProject`), the agent-seam `board_list_projects` tool + the pod-automation GET twin, the REST/UI
   provenance fields, pins 1–3.
2. **adoption** (`tsk-atomic-magnet-rambles`): §3–§7's `AdoptProject` (the transactional guard, C1's retarget
   closure, C2's claim posture), the three route surfaces + external-MCP tool, the audit event, the UI adopt
   affordance, pins 4–7 + 9.
3. **parity** (`tsk-crimson-larkspur-rockets`): §8's parity row + OpenAPI/TS-SDK/docs + the #1747 amendment text,
   pin 8 + the docs story's born-red sweep.
