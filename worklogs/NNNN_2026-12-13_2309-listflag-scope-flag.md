# Worklog: board_list_projects — the user-scope listing flag + the read-edge provenance (design 0078 §2)

**Date:** 2026-12-13
**Session:** tsk-gilded-yacht-hauls — #2309 Cross-workspace board visibility & adoption, story 1 of the deep-dive's three-story split (design/0078 §12)
**Status:** Complete

---

## Objective

Build the listing flag + provenance per the FINAL charter (patched by the deep-dive story tsk-punctual-flatboat-refrains per design/0078 §2): the ONE new engine read `Service.ListProjectsForScope` with the closed `workspace|user` scope enum, the read-edge provenance columns (`target_workspace_name`, `target_workspace_orphaned`), the agent-seam `board_list_projects` tool + the pod REST twin, the UI provenance render, the OpenAPI/TS-SDK additive fields, and the charter's born-red pins 1–3. NO adoption here (tsk-atomic-magnet-rambles owns §3–§7); NO parity/docs sweep (tsk-crimson-larkspur-rockets owns §8). Pins 4–9 are the adoption story's.

---

## Work Completed

### Born-red phase (Rule 0 — pins written FIRST, verified RED before any implementation)

Three pin files, all verified RED against the untouched tree:

- **`pkg/board/listflag_2309_integration_test.go`** (the `harness_test.go` PG-suite family, `TEST_DATABASE_URL` — skipped when unreachable, my lane DB `llmsafespaces_test_lf` on the pod PG @127.0.0.1:5433):
  - **PIN 1** `TestPin2309_DefaultArmShapeAndListProjectsUnchanged` — the default (workspace) arm's response shape (rows + every existing field field-for-field + the serialized key-set pinned, WITH the two designed provenance additions and the omitempty discipline asserted: a false orphan marker and absent-target rows stay omitted) AND the untouched `ListProjects(user_id)` all-statuses shape (the archived row is still listed; created_at order; field-for-field). RED pre-implementation on the designed delta (the key-set pin demands `target_workspace_name` where a live workspace exists).
  - **PIN 2** `TestPin2309_UserArm_OrphansAndProvenance` — user A projects in live ws1, live ws2 (two, for the ordering pin), soft-deleted ws3 (`UPDATE workspaces SET deleted_at=now()` — the row SURVIVES, the name still renders), user B's project in B's workspace: `scope=user` returns exactly A's actives across every workspace, the ws3 row carries `orphaned=true` + its name, the ws1/ws2 rows carry `orphaned=false` + names; `scope=workspace` returns exactly ws2's unarchived rows; B's project absent. RED as compile-red (`ListProjectsForScope` + the DTO fields did not exist).
  - **PIN 3** `TestPin2309_NoCrossUserLeak` — B's rows structurally absent from A's user arm AND A's from B's; the workspace arm lists exactly its workspace's rows (the pod resolver owns the owner binding — the workspace arm is workspace-scoped by design, NOT re-validated against the actor's user id; the cross-user guarantee lives on the user arm).
  - `TestPin2309_ScopeRefusal` — the closed enum: `"everything"` and `""` both refuse with `&GuardError{Code: GuardInput, Detail: "scope must be workspace or user"}` (loud, never a silent default-over).
  - **Mutation self-checks (reviewer discipline, run live):** dropping the `user_id` predicate reddened exactly PIN 3 + PIN 2 (PIN 1/ScopeRefusal stayed green — they don't ride the user arm); dropping the arm's `status='active'` predicate reddened exactly PIN 1. Both mutations reverted, suite re-green.
- **`api/internal/handlers/board_manager_list_projects_test.go`** (the `board_automation_test.go` fake-seam family): default arm rides when scope is ABSENT; `scope=user` passes the SA-RESOLVED owner as the actor (`resolveManager` → fixture ws-1→user-7 — never a client-supplied user id, PIN 3's wire half); `scope=bogus` → 400 + `GuardInput` + the engine's message. RED pre-implementation (route missing → 404s; also compile-red on the DTO fields).
- **`cmd/workspace-agentd/mcp_board_list_projects_test.go`** (the `mcp_board_subscriptions_test.go` pattern — the REAL mcpHandler over a fake platform API): the catalog shape (read-only annotations, the closed enum, NO required args, the description stating both arms + ORPHANED + both provenance columns + the "never leaks another user's projects" guarantee); the dispatch wire discipline (GET `/internal/v1/automation/board/projects` with `scope` on the query — the DEFAULT arm stamps `scope=workspace`, `workspaceID` + the caller's RESOLVED session id ride, verbatim passthrough); the stamp-set mirror admission. RED pre-implementation (tool absent from the family; dispatch unknown-tool).

### The engine read (pkg/board)

- **`rows.go`** — `Project` gains `TargetWorkspaceName string` + `TargetWorkspaceOrphaned bool`, both `omitempty`, additive; every Project-serializing surface inherits them and unset rows render byte-identically (the invariant's byte-identical class).
- **`store.go`** — `projectColumns` extended to the provenance-carrying projection: every column now `p.`-qualified, ending with `coalesce(w.name,'') AS target_workspace_name, (w.id IS NULL OR w.deleted_at IS NOT NULL) AS target_workspace_orphaned`; the companion `projectFrom` const (`FROM projects p LEFT JOIN workspaces w ON w.id = p.target_workspace_id`) is the JOIN half every projectColumns query carries. **The derivation is entirely at the read edge — there is NO stored/denormalized marker** (a review blocker per the charter; the only writes to `projects.target_workspace_id` remain `CreateProject` + the adoption story's future `AdoptProject`). `scanProject` scans the two new columns in position order.
- **`reads.go`** — `ListProjectsForScope(ctx, actor, scope)`: the `workspace` arm (`WHERE p.target_workspace_id=$1::uuid AND p.status='active' ORDER BY p.created_at`, empty WorkspaceID refused `GuardInput` — an empty `$1::uuid` would be a pgx error, and the arm is meaningless without the pod-resolved binding) and the `user` arm (`WHERE p.user_id=$1 AND p.status='active' ORDER BY p.created_at` — **`user_id` predicate FIRST**, served by `idx_projects_user_status` (migration 000036:38); empty UserID refused `GuardInput`); `default:` refuses `"scope must be workspace or user"`. The `user` arm is a dedicated query (NOT a wrap-and-filter of `ListProjects`) because the charter's index note only holds for a real SQL predicate. The 6 pre-existing `projectColumns` sites (`resolveProject`'s four branches, `ListProjects`, `resolveProjectInWorkspace`) gained the JOIN mechanically — provenance renders on EVERY Project-serializing surface (design §2: "Rendered on EVERY surface that serializes Project (the DTO is shared)"), while the tasks/ready_set/count bytes of `board_list` are untouched.
- **`pause.go`** — `decorateProject` gained the ctx parameter and the charter's named fallback derivation: the underived signature (`TargetWorkspaceID != "" && name == "" && !orphaned`) triggers one PK lookup with the same expressions the projection computes (`coalesce(name,'')` / `deleted_at IS NOT NULL`; a hard-missing row — impossible per the FK + CreateProject's existence check — renders `orphaned=true`); any already-derived state skips. Every production scan pre-derives through the JOIN, so the fallback fires only on hand-built rows (fakes/tests) — it exists to keep the charter's `projectColumns`/scan **+ decorateProject** both real derivation points, never to add reads on hot paths.
- **`ListProjects(ctx, userID)`** keeps its all-statuses shape and user scoping exactly (design §2's stale-premise correction: the REST `/me/projects` list was already user-scoped — the charter's byte-identical requirement is glossed in both charter and design as the SHAPE; the DTO's additive fields ride it per charter item 4, "the response rows just gain the two derived fields via the shared DTO").

### The seams

- **Pod REST** (`api/internal/handlers/board_automation_manager.go` + `router.go`): `BoardManagerListProjects` — `resolveManager` for the pod identity, `scope` validated like `BoardManagerListTasks`' stage/failed params (400 + `GuardInput` + the engine's exact message; absent → the default `workspace` arm), the actor `managerActor(owner, ws, session)` (SurfaceAgentManager — the SA-resolved owner, never a client-supplied user id), response `{projects, count, scope}`. Route `b.GET("/projects", …)` beside the board_list route (static sibling of `/projects/:id/…`, no gin conflict). The `boardManager` interface + the fake (`board_rest_test.go`) gained the seam method; the parity fixture's route table + the `board_read` matrix row's `agentTools` gained the route/tool (`TestBoardParity_AgentColumn`/`AgentRegistryColumn` + route-table pins enforce both directions).
- **Agent seam** (`cmd/workspace-agentd` + `pkg/agent/opencode/loopback.go`): the catalog entry (annot read-only; the charter's house-voice description verbatim; InputSchema `{scope?: enum[workspace,user], description:"default workspace"}`, no required args); the mcpAutomation name case + the `mcp_tools.go` manager-tools case; the `board_manager_tools.go` dispatch case stamping the default arm ON THE WIRE (`scope` always rides the query — the platform never guesses an implicit arm); the client method `BoardManagerListProjects` (the BoardManagerListTasks GET shape); `boardStampSetTools` + the origin plugin's `INJECTED_SESSION_TOOLS` both gained the name (the bidirectional parity pin `TestStrictBoardArgs_PluginSetParity` locks the mirror).
- **User REST**: `BoardHandler.ListProjects` — ZERO code change (no scope param; the rows gain the fields through the shared DTO+projection).
- **UI** (`frontend/src/api/board.ts`, `frontend/src/pages/BoardPage.tsx`): the type's two fields; the swimlane header renders the row's OWN `target_workspace_name` (the design's surface map: `workspacesApi.list()` never carried deleted workspaces, so orphan names rendered blank — the row-derived name fixes the class) + the `orphaned` badge. **No adopt affordance** — the adoption story's.
- **SDK** (`sdks/openapi.yaml`, `sdks/typescript/src/types.ts`): `BoardProject` += both fields, `readOnly: true` on both in the spec; `make sdk-check` green (spec valid + router parity holds; the internal automation routes are impl-only — the new route needs no spec path row, matching every existing board route).

### Bugs caught during the build (recorded honestly)

- A sed mangled `store.go`'s short-id branch into `WHERE p.lower(short_id)=…` — Postgres parses `p.lower(...)` as a function in schema `p` ("schema \"p\" does not exist"); `TestBoardConfig_ValidationAndAuthz`/`ViewGuards` caught it (they pass on pristine main). Fixed to `lower(p.short_id)`; full pkg/board integration suite green after.
- The first COORDINATE/worklog steps ran after the code — the claim row and this worklog were written as soon as the code was stable, before the PR.

---

## Testing

- **Born-red evidence:** all three pin files RED pre-implementation (compile-red on `ListProjectsForScope`/DTO fields; the handler pins 404-red; the agentd catalog/dispatch pins red on the absent tool), then GREEN post-implementation. Mutation self-checks (above) prove the leak and shape pins bite exactly.
- **Gates run (my lane PG `llmsafespaces_test_lf`; serial, scoped):**
  - `TEST_DATABASE_URL=… go test -tags=integration -count=1 ./pkg/board/` — **ok 20.6s** (full suite incl. the four new pins + every pre-existing suite on the extended projection).
  - `go test ./api/internal/handlers/` — **ok** (124s; incl. the three new seam pins + the parity route-table/matrix pins).
  - `go test ./api/internal/server/ ./pkg/agent/opencode/` — **ok**.
  - `go test ./cmd/workspace-agentd/` — full suite ran twice: the first run FAILED — the failing tests were `TestStrictBoardArgs_PluginSetParity` (before the plugin-file line landed) and my own dispatch pin (before the default-arm stamp), both fixed and green in targeted runs; the second full run's verdict is recorded in the PR evidence (the suite carries the pod's known environmental residuals — the `TestSupervisePiSubprocess` sandbox-signal pair documented by multiple prior lanes, plus the runner-env GH_TOKEN family — reproduced identically on pristine main by those lanes).
  - `gofmt` clean (5 files reformatted, zero semantic moves); `go vet` clean over all touched packages; `make sdk-check` (sdks) green; frontend `typecheck` NOT runnable on this pod (no node_modules in any lane's tree — npm gates ride CI; the TSX edit is a reviewed conditional span + the file's own `Badge` pattern, type-only surface).
- **Shared-pod discipline:** all suites scoped to touched packages, serial, `-timeout` always; the pod PG served per-lane DBs (`llmsafespaces_test_lf` mine; siblings `_s2`/`_s6`).

---

## Decisions & residual concerns

- **The byte-identical invariant's reading (recorded for the reviewer):** design §2 renders provenance "on EVERY surface that serializes Project (the DTO is shared)" and the charter says "additive; every Project-serializing surface inherits them" — so `board_list`'s embedded project row GAINS `target_workspace_name` on live-workspace rows by design (additive, omitempty), while its tasks/ready_set/count are untouched. The byte-identical PIN 1 lands (per §2's own stale-premise correction) on the DEFAULT ARM's response shape — the new tool's workspace arm — pinned key-for-key. The mutation checks confirm the pin guards that shape.
- **The scope default lives at THREE layers by design:** the agentd dispatch stamps `scope=workspace` on the wire (explicit, auditable), the handler defaults an absent query param to `workspace`, and the engine refuses anything else (`GuardInput`) — defense in depth, each layer pinned.
- **The workspace arm does NOT re-validate actor ownership** — it is workspace-scoped by the pod-resolved binding (the #1747 §5 manager-grant repeal: any in-workspace session reads the workspace's boards; the owner binding is the SA resolver's job). PIN 3 documents this honestly; the cross-user guarantee lives on the user arm (user_id-first, index-served).
- **No adoption affordance, no parity row, no docs sweep** — the sibling stories' lanes; the only shared-file overlaps with the adoption lane (tsk-atomic-magnet-rambles) are the agentd catalog/dispatch/strict/plugin files + router.go + loopback.go, all hunk-mapped insertions, no rewrites.
- **Frontend gates ride CI** (no node_modules on this pod) — the typecheck/build will run on the PR; the change is type-additive + one reviewed header block.
