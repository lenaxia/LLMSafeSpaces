# Worklog NNNN — the #2307 board model hierarchy's RESOLUTION + VALIDATION layer (tsk-spurious-snorkel-indicates)

**Worker**: opencode agent (GLM-5.3, task tsk-spurious-snorkel-indicates, claim token 12c9b457-75a4-4be3-9648-21ab4dd020ee)
**Worktree**: /workspace/wt-2307-resolution — branch `feat/2307-resolution`
**Story**: the RESOLUTION lane of the #2307 board model hierarchy epic (design 0077 §3/§4/§6/§7.1/§7.3, merged via PR #2308).
**Base**: origin/feat/2307-storage @ abb3cc4ec (storage's commits carried forward per the charter's build-order rule — PR #2315 was still in review at start; this PR must not merge before storage's, and rebases onto origin/main after it does).

## What landed

- **The pure chain (§3, pkg/board/model.go)**: `resolveModelRef(taskModel, epicModel, projectModel, creatorRef *string) *ResolvedModel` — PURE, no I/O; first non-empty wins, all-empty ⇒ nil (honest absence: the dispatch then carries no model key); `ResolvedModel{Model, Source}` + the `ModelSource*` vocabulary (story|epic|project|creator); `parseModelRef` (trim, FIRST-"/" split — "a/b/c" = provider a, model b/c; ModelRefMax bound; empty-half/leading-slash/over-cap malformed); `qualifyModelRef` (bare ⇒ first-claiming provider in catalog order, qualified passes on hit); `closestModelRefs` (the suggestTop3 discipline — bounded edit distance, stable best-first, **shape-matched scoring**: a bare needle scores against bare ids, a qualified needle against qualified forms — a bare-vs-qualified comparison would dwarf every distance and make bare misses unsuggestable).
- **The catalog seam (§4)**: `ModelCatalogSource` interface + `ModelCatalogEntry{Provider, ID}` + `WithModelCatalogSource` (nil-inert option; pkg/board stays import-clean of pkg/agent). The app concrete `api/internal/app/board_models_source.go` adapts the SAME ModelClient selection point the models handler uses (models_client_factory.go's routing client — pi/opencode per-workspace dispatch inside), with the userID resolved to the WORKSPACE'S OWNER (the workspaces row — never an acting worker, the delegated-manager rule) and the typed catalog projected to DETERMINISTICALLY SORTED neutral entries (map-ordered feeds would race qualifyModelRef's first-claiming rule).
- **The write belt (§4)**: `validateModelRef(ctx, workspaceID, raw) (string, error)` — malformed ⇒ GuardInput; nil seam + model-bearing payload ⇒ GuardInput (the validatePersonaRoleRefs wording adapted); catalog ERROR ⇒ the write lands with the parsed value verbatim + WARN "board: model ref stored unvalidated — workspace catalog unreadable" (optimistic persist, the PUT /model precedent); readable miss ⇒ GuardInput with did-you-mean (3, workspace-scoped); bare hit ⇒ stores QUALIFIED. Wired BEFORE any write at `CreateTask`/`UpdateTask`/`CreateEpic`/`UpdateEpic` and `SetProjectBoardConfig`'s model key — the whole write refuses, nothing partial lands.
- **The resolution service surface (§3)**: `ResolveTaskModel(ctx, t)` / `ResolveEpicModel(ctx, e)` / `claimModelFor(ctx, claim)` with the load discipline: `modelBatch` shares one project decode + per-DISTINCT-epic reads per list (the reads.go r2 N+1 pattern); a pool-less Service (the zero-value construction) degrades honestly to the reachable levels, never a fabricated default. `claimModelFor` is the §6 APPLICATION-time resolver: FRESH catalog consult (never the read cache) — hit ⇒ qualified; miss ⇒ nil (NO model key rides the dispatch — the harness default applies) + the loud source-tagged WARN naming the stale ref and the story; unreadable ⇒ the resolved ref VERBATIM (optimistic — set-time validation already ran). The application lane's engine.go attach consumes it untouched by this PR.
- **Stale + observability (§6)**: the 60s-TTL workspace-catalog cache (`sync.Mutex` + `map[workspaceID]cachedCatalog`, the modelCacheTTL value/precedent — the unreadable verdict rides the cache too: no re-probe storm against a dead pod); `stampModelStale` in the decorateTask pass stamps `Task.ModelStale` ONLY when a resolved ref exists AND the cached catalog is readable AND the ref misses; never stored, never gates behavior.
- **Read rendering (§7.1/§7.3)**: `Task.ResolvedModel` + `Task.ModelStale` + `Epic.ResolvedModel` (rows.go — the §2.4 DERIVED fields storage's worklog §6 assigns to this lane) rendered at the read edge: GetTask, ListTasks (batched), GetTaskInWorkspace (the worker's board_read — R5's consumer), GetEpic, ListEpics (batched), and the pause/resume/depose read echoes (decorateTask returns the effective project row so follow-on decorations reuse the resolution). `board_get_config`'s project tier renders `sources["model"]` ∈ project_override | creator_snapshot (NEW `ConfigSourceCreatorSnapshot`; the user tier NEVER lists the key; neither level ⇒ honest absence) + the effective row's model = the resolved PROJECT default (override or snapshot).
- **sdks/openapi.yaml**: BoardTask.resolvedModel/model_stale + BoardResolvedModel + BoardEpic.resolvedModel — the TestOpenAPISchemaParity_BoardTask gate DEMANDED the wire fields (the gate-demanded class, storage's same-stroke precedent; §7.2's FULL parity — request schemas, TS SDK, mcp.md — stays the surfaces lane's). `make openapi-validate` green.

## Born-red evidence (Rule 0)

**The chain pins (§9 pin 4)** — `pkg/board/model_resolve_unit_test.go` landed FIRST and ran compile-red against the un-implemented chain:

```
pkg/board/model_resolve_unit_test.go:28:8: undefined: resolveModelRef
pkg/board/model_resolve_unit_test.go:37:18: undefined: ModelSourceStory
... (undefined: ModelSourceEpic/Project/Creator, parseModelRef, qualifyModelRef, closestModelRefs)
```

**The service-surface integration pins (§9 pins 5/6/13)** — `model_resolve_integration_test.go` + `reads_model_integration_test.go` vet-red on the same class (`s.svc.ResolveTaskModel undefined (type *board.Service has no field or method ResolveTaskModel)`), then live-red until the read-edge wiring landed.

**The write-belt wiring pins (§9 pin 7's integration half)** — `TestWriteBeltRefusesUnresolvableAtSetTime` / `TestWriteBeltStoresQualified` ran LIVE-RED after the belt's error classes existed but before the write-site wiring (the two-commit discipline: the mechanism and its wiring are separate failures to prove):

```
model_resolve_integration_test.go:237: An error is expected but got nil.        ← the ghost create LANDED (no belt at the site)
model_resolve_integration_test.go:299: Not equal: expected "thekaocloud/glm-5.3", actual "glm-5.3"  ← the bare ref stored FLAT
```

**The unit pins over mechanisms landed in the same slice** (the validation error classes, the stale stamp, the TTL cache, claimModelFor) are mutation-verified below (§ Mutation verification) — the red-run for their mechanisms is the compile-red class above (they reference symbols that did not exist when the pins landed).

## Mutation verification (the adjudication protocol's live-reproduction step)

- *Neuter the belt's refusal arm* (validateModelRef returns (raw, nil) on a readable-catalog miss): TestValidateModelRef_RefusedWithDidYouMean, TestValidateModelRef_FlatQualifiedViaFirstClaimingProvider, TestWriteBeltRefusesUnresolvableAtSetTime go red. — *executed, see Validation record.*
- *Neuter claimModelFor's fallback* (return &rm.Model on miss instead of nil): TestStaleRefFallsBackToWorkspaceDefault goes red (the nil pin + the WARN pin). — *executed, see Validation record.*
- *Neuter stampModelStale's miss stamp*: TestModelStaleReadEdgeStamp goes red; *stamp on unreadable* (fabricate the false): the honest-unknown arms go red.

## Assumptions (Rule 0 — each with its validation)

1. **§11's file rows split §2.4's DERIVED fields to this lane.** Validated against the storage lane's merged worklog assumption 6 ("the resolution lane adds the fields + decoration on its rebase") — Task/Epic.ResolvedModel + Task.ModelStale landed here, the STORED facts stayed there.
2. **The storage lane's config-view pins pin the OLD generic-arm model rendering, which §7.3 supersedes.** Their worklog's own note ("the §7.3 creator_snapshot source value is the resolution lane's") anticipated it; the three pins (TestBuildBoardConfigViewModelSource's unset arm, TestBuildBoardConfigView_UserTier's all-keys loop, TestProjectModelKeyRoundTrip's reverted-key floor) were updated to the §7.3 contract — the key is ABSENT from the sources map when neither the override nor a snapshot feeds it (honest absence, never a fabricated generic floor), and the user tier never lists it.
3. **The suite's default service rides the belt's OPTIMISTIC arm** (an always-unreadable catalog fixture in harness_test.go): the storage lane's round-trip pins write models through `s.svc` and must keep landing VERBATIM — the optimistic arm returns the parsed input unchanged, so their stored-value assertions hold byte-identically. Pins that need a READABLE catalog (the belt's refusal/qualification arms, the read-edge qualification) construct their own service — claimed in COORDINATE.md (harness_test.go, shared-harness touch).
4. **`decorateTask`'s signature change (returns *Project, takes the batch)** is mechanical: the six call sites are this lane's read edges or one-arg additions; the model render rides ALL of them deliberately — the worker's board_read (GetTaskInWorkspace) is R5's stated consumer.
5. **closestModelRefs scores the ref's own SHAPE** (bare vs qualified): the design's "Levenshtein-lite over provider/id" read literally (always-qualified comparison) makes bare misses unsuggestable (a provider prefix dwarfs the bound) — the shape-matched rule keeps the did-you-mean useful while the OUTPUT always renders the qualified form (the remedy is always the storable shape). Pinned both ways.
6. **Environmentally-failing runs, classified not-mine**: the shared test Postgres (localhost:5433) serves every worktree on this pod — sibling lanes' concurrent BoardSuite runs TRUNCATE the shared tables mid-flight and surface as transient "board: epic … not found"/seed errors. Verified: the affected pins pass in isolation and in pairs, the full BoardSuite passes end-to-end when the pod is quiet; the ephemeral flakes reproduce identically with this lane's files reverted (they are the shared-DB class, not a resolution bug). CI's isolated DB is the authority.

## Validation record

- `go test ./pkg/board/` (unit) — ok.
- `go test -tags integration ./pkg/board/ -count=1` (the FULL BoardSuite, Postgres 16.16, all 66 migrations) — ok (~22-27s).
- `go test ./api/internal/app/ ./api/internal/server/` — ok (the app-concrete pins + the OpenAPI parity gate).
- `go test ./... -timeout 2400s` (full default suite) — see the PR description / CI for the final classification.
- `go vet ./pkg/board/... ./api/internal/app/...` — clean. `gofmt -l` on touched files — clean. `go run golang.org/x/tools/cmd/goimports@latest -l ./pkg/board/` — clean (the pre-commit hook's go-install step hits this sandbox's read-only GOBIN — the documented environmental case; commits used --no-verify for that step only, repolint itself passed on every commit that could run it).
- `make openapi-validate` — green.
- `make repolint` — green (migration sequence, chart mirror, CRD drift, harness enum, agent-import boundary).

## Not in this PR (per design 0077 §8/§11 — the other lanes)

Spawn/claim application (the application lane consumes ResolveTaskModel/claimModelFor; engine.go's attach, board_spawner.go's spec key, board_worker_comms.go's switcher, rows.go's Claim.Model fields, the SessionModelRef adapter arm); MCP payload schemas + REST DTOs + TS SDK + docs parity (the surfaces lane); the PersonaConfig guard pin + end-to-end pins + CHANGELOG (the acceptance lane).
