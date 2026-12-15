# Worklog: The #2307 acceptance lane — the §9 pin-map walk, the PersonaConfig isolation guard, the end-to-end chain family, and the live project-model verification

**Date:** 2026-12-14
**Session:** tsk-feral-myriad-feels (agent role 2f90463d-10b8-455d-81ea-d1d8e9dce0cd)
**Status:** Complete — the guard pin landed mutation-verified, the e2e family landed with the CI born-red run in the PR history, the live §11.1 verification holds with recorded session evidence, PR Refs #2307 iterating with the AI reviewer, never self-merge

---

## Objective

Lane 5 of 5 (design 0077 §8): the FINAL acceptance story. Walk the issue #2307 born-red checklist row by row against design 0077 §9's 18-row pin map; land anything the layer lanes did not cover — the charter names the integration-level weave, the PersonaConfig guard pin, the cross-surface parity set, and the gaps; plus the live project-model verification (§11.1, owner directive 2026-12-13, a MUST-HOLD acceptance line) and the docs/CHANGELOG pass.

## Start state (§8's build order resolved)

All four layer lanes had already MERGED when this lane started (origin/main @ 6a74dbccd):

- 0.44.45 carries the model hierarchy: resolution #2324 (storage rode #2324's carried squash), surfaces #2327, application #2328 — `git log --grep 2307` records the merge train.
- #2346's PATCH-binding fix (the #2343 live defect: the manager arm of the surfaces binding never landed) merged at 919b410ae.
- The design doc `design/0077_2026-12-13_board-model-hierarchy.md` is on main (PR #2308 merged).

So this lane rebased onto nothing — it worked directly against origin/main @ 6a74dbccd in the mandatory worktree `/workspace/wt-2307-acceptance` (branch `test/2307-acceptance`, created per the orchestrator directive as the FIRST action; the shared clone `/workspace/llmsafespaces` never touched).

## The §9 walk — every row checked by name against what is on main

The walk grepped every §9 pin's test name (and its file) on main. Result: rows 1–14 and 16–17 are all landed; exactly one pin was MISSING, plus the integration weave the charter assigns to this lane. Naming drifts vs §9's guessed names are recorded (the landed names are authoritative; none is a coverage gap):

| §9 row | Issue pin | Landed on main | Drift/gap note |
|---|---|---|---|
| 1 | story/epic `model_ref` round-trips | `pkg/board/model_storage_integration_test.go`: `TestTaskModelRefRoundTrip`, `TestEpicModelRefRoundTrip` (+ a text-guard pin `TestTaskModelRefTextGuard`) | exact §9 names |
| 2 | project config key | `pkg/board/config_integration_test.go`: `TestProjectModelKeyRoundTrip` (set/get/REPLACE/user-tier refusal/source annotation) | exact |
| 3 | creator snapshot auto-captured; caller-supplied refused | `model_storage_integration_test.go`: `TestCreateProjectCapturesCreatorModel`, `TestCreateProjectSnapshotNullShapes`, `TestCreateProjectCreatorModelNotAnInput`; the REST smuggle + null arms in `api/internal/handlers/board_manager_semantics_integration_test.go` (the `creatorModelRef` smuggle refusal + the sessionless NULL arm, verified at lines 262–360) | §9 guessed `board_automation_test.go` for the REST arm — the landed home is board_manager_semantics (recorded, not a gap) |
| 4 | one pin per fallback level | `model_resolve_unit_test.go`: `TestResolveChain_StoryWins/_StoryEmptyFallsToEpic/_EpicFallback/_ProjectFallback/_CreatorSnapshot/_AllEmptyNil/_SourceVocabularyExact` + the integration shadows in `model_resolve_integration_test.go` | exact |
| 5 | snapshot semantics (R1) | storage half `TestCreatorModelChangeDoesNotDrift` + resolution half `TestCreatorModelChangeDoesNotDriftResolution` | exact; **the claim-level arm is this lane's** (below) |
| 6 | retroactive epic change (R2) | `TestRetroactiveEpicModelAppliesToNonOverridingStories` | exact |
| 7 | did-you-mean + flat normalization + optimistic persist | `model_validation_unit_test.go`: `TestValidateModelRef_RefusedWithDidYouMean/_FlatQualifiedViaFirstClaimingProvider/_CatalogUnreadablePersistsOptimistic/_MalformedClasses` + the belt wiring pins in `model_resolve_integration_test.go` | exact |
| 8 | spawn application: opencode | `cmd/workspace-agentd/workflow_agent_node_model_test.go`: `TestExecAgentNode_AppliesModelBeforeDispatch` + refusal/teardown arms | exact |
| 9 | spawn application: pi | `workflow_agent_node_model_pi_test.go`: `TestExecAgentNode_PiSetModel/_FlatRefRefused` + `TestPiSeamSessionSetModel_RequiresProvider` | exact |
| 10 | spec carries the resolved ref | `api/internal/app/board_spawner_model_test.go`: `TestBoardSpawnRequest_CarriesModel`, `TestBoardSpawn_ModelApplyFailedFailsSpawn` + the refusal family (`TestBoardSpawner_Model*Refuses`, `_SessionlessOtherCodesStillFailPlain`) | exact |
| 11 | claim switch / no-op / failure | `api/internal/app/board_worker_comms_model_test.go`: `TestRedispatch_SwitchesDifferingModel`, `TestRedispatch_SameModelNoAct`, `TestRedispatch_NilModelRefIsNoOp`, `TestRedispatch_NilReadFiresSwitch`, `TestRedispatch_PhraseRefResolvesBeforeSwitch`, `TestRedispatch_SwitchFailureErrorsUp`, `TestRedispatch_SwitchUsesReferenceAbiclient` | §9 guessed `_SwitchFailureFallsBackToFreshSpawn` for the failure arm — the landed failure arm ERRORS UP (the bounce falls back to fresh spawn at pkg/board's consumption, pinned by the BoardSuite pin the file's header names: `TestRedispatch_ModelSwitchFailureFallsBackToFreshSpawn`); the semantics match design §5.2's error-up arm |
| 12 | stale fallback + marker | `model_stale_unit_test.go`: `TestStaleRefFallsBackToWorkspaceDefault`, `TestModelStaleReadEdgeStamp`, `TestModelStale_TTLCacheOneConsultPerWindow` | exact; **the claim-level integration arm is this lane's** (below) |
| 13 | `board_read` resolved+source | `reads_model_integration_test.go`: `TestGetTaskRendersResolvedModelAndSource`, `TestGetTaskRendersBareWinnerQualifiedThroughCatalog`, `TestListTasksModelResolutionBatches`, `TestGetEpicRendersResolvedModel`, `TestBoardConfigViewModelTierSources` | exact |
| 14 | REST+MCP+SDK parity | `api/internal/handlers/board_parity_test.go` grid rows (10 model mentions), `sdks/openapi.yaml` (`BoardProject.creator_model_ref`, `resolvedModel`, `model_stale` — verified at :13828/:13931/:14081), `sdks/typescript/src/types.ts` (4 fields) + `tests/client.test.ts` round-trip pins (verified :910–921) | exact |
| **15** | **Persona isolation guard** | **MISSING on main — this lane's** (`pkg/board/persona_config_model_guard_test.go`, below) | the one true pin gap |
| 16 | never settings.json | `workflow_agent_node_model_test.go`: `TestBoardModelApplication_NeverPatchConfig`, `TestBoardModelApplication_NeverPatchConfig_PiConfigFilesUntouched` | exact |
| 17 | reviewer claim carries story model | `board_spawner_model_test.go`: `TestReviewerClaimCarriesStoryModel` | exact |
| 18 | heartbeat docs disambiguation | design 0077 §9 row 18 + §1.6 (merged); `docs/api/mcp.md`'s half GATED on #2306 | see Docs below |

## The PersonaConfig isolation guard (§9 pin 15, §10) — landed

`pkg/board/persona_config_model_guard_test.go` (NEW, unit — no DB): `TestPersonaConfigStaysRoleOnly`, three arms per the charter's wording ("ANY model-shaped field — or any new field at all — FAILS the pin"):

1. **The real-type walk:** reflection over `PersonaConfig` — the field set stays EXACTLY `{RoleID}` (any new field at all fails naming the 2026-10-29 role-only ruling), with the dedicated model-shaped-field scan (any field name containing "model", case-insensitive).
2. **The detector is not vacuous (born-red by construction, in-suite):** the SAME walk over a local mutant shape carrying `ModelSetting` flags it — the design's "the mutation: add a field to a local copy shape" demonstration, executable forever.
3. **The sibling anchors:** `BoardConfig.StagePersonas` / `BoardConfigOverride.StagePersonas` must keep `PersonaConfig` as their value type (a persona+model hybrid cannot re-enter through a sibling of the same family). The board-config `model` KEY (the chain's project level, `BoardConfig.Model`) is deliberately NOT in the guard's jurisdiction — it is the resolution chain's project tier, not a persona field.
4. **The codec round-trip:** both admitted shapes (the bare role string canonical, the `{roleId}` object) decode to the same role-only value; the canonical marshal renders the bare string byte-exactly (`"reviewer"`); and a model-shaped payload key `{"roleId":"reviewer","model":"thekaocloud/glm-5.3"}` is REFUSED by the strict-vocabulary decoder (the wire stays role-only even if a caller tries).

**Born-red evidence (mutation, local, Rule 0):** with the real `PersonaConfig` mutated to carry `Model string` (+ revert), the pin runs RED twice over — `persona_config_model_guard_test.go:80: PersonaConfig grew a model-shaped field "Model"` AND `:82: PersonaConfig must stay exactly {RoleID} — fields now: [RoleID Model]` — then GREEN after the revert (`go test ./pkg/board/ -run TestPersonaConfigStaysRoleOnly`: ok, and `git diff` shows only COORDINATE.md modified). The mutation never left this worktree's working files.

## The end-to-end chain family (the charter's integration job, §9 rows 4/8–13/17 at the chain level) — landed

`pkg/board/model_hierarchy_end_to_end_integration_test.go` (NEW, BoardSuite, real PostgreSQL via the secrets-integration lane). The layer lanes pinned each level in isolation; this family drives the whole chain through the REAL service in ONE narrative — create-project (creator snapshot) → set-project-key → set-epic-model → set-story-override → CLAIM at each level — asserting at every leg the THREE consumers the design separates:

- the claim's attach (`Claim.Model` + `Claim.ModelSource` — engine.go's spawnAfter attach, §5.1's pair),
- the claim the SPAWNER receives (the dispatch input the app spawner's `spec["model"]` is built from — rows 8–11's feed),
- the `GetTask` read edge (`resolvedModel` + source — row 13's render).

Three tests:

1. `TestModelHierarchyEndToEnd` — the four legs (creator `thekaocloud/glm-5.3-flash` → project `anthropic/claude-opus-4` → epic `openai/gpt-5.5` → story `thekaocloud/glm-5.3`, all in the readable catalog), each leg's model + EXACT source vocabulary asserted on all three consumers, plus the whole-dispatch source sequence `[creator, project, epic, story]` proving the chain precedence as the levels landed.
2. `TestModelHierarchyEndToEnd_StaleFallbackAtClaim` — row 12's claim arm: a ref valid at set time goes stale when its provider leaves the catalog (a mutable catalog source models the §6 class, which is a catalog CHANGE, never a set-time miss): the claim attach becomes `(nil, "")` — the dispatch carries NO model key, the harness default applies — and the read edge stamps `model_stale` while the resolved render still names the stale ref + its source. A fresh service instance is used for the post-swap read (the TTL cache must not answer the pre-swap vocabulary — the suite shares one process-wide cache per instance).
3. `TestModelHierarchyEndToEnd_SnapshotNoDriftAtClaim` — row 5's claim arm (R1 at the application point): the creator session's live model moving after the create never drifts the claim's attach (still the captured `thekaocloud/glm-5.3-flash`, source `creator`) nor the stored column.

**Born-red method (Rule 0):** the behavior under pin is IMPLEMENTED on main (the layer lanes' merges), so the family's red evidence is the repo's mutation-verified standard, run through CI (no local PG — this pod has psql 15 client tools only, no server binaries, no docker, no root; the same posture worklog 1411 recorded). The PR carries the evidence in THREE heads, all recorded in its CI history:

1. **Born-red mutation head (1b85bc4b8):** the pins + a one-line vet-clean neuter of `Service.resolveTaskModel` (`return nil`, the computed value discarded) — the shared upstream of all three tests. CI run **49419805907** (the secrets-integration lane, real PG 16): `TestBoardSuite/TestModelHierarchyEndToEnd`, `TestModelHierarchyEndToEnd_StaleFallbackAtClaim`, `TestModelHierarchyEndToEnd_SnapshotNoDriftAtClaim` ALL RED at the nil-attach/read-edge assertions, with the resolution lane's own chain pins red as the documented collateral (`TestCreatorModelChangeDoesNotDriftResolution`, `TestGetTaskRendersBareWinnerQualifiedThroughCatalog`, `TestGetTaskRendersResolvedModelAndSource`, `TestListTasksModelResolutionBatches`, `TestProjectModelKeyShadowsCreatorSnapshot`, `TestRetroactiveEpicModelAppliesToNonOverridingStories`) and the stale unit pin (`TestStaleRefFallsBackToWorkspaceDefault`).
2. **Neuter removed (cf93b7808):** production resolution byte-identical to main again. CI run **49420903173**: the stale arm went green — and **the creator-snapshot legs STAYED RED**. That was NOT the rig: it was a REAL, SHIPPED DEFECT the family caught (the finding below).
3. **The fix-forward head (27a81d1fe):** the defect fixed (below); the family goes green with the production attach alive. CI run **49422426312** — the secrets-integration job green end-to-end (`ok github.com/lenaxia/llmsafespaces/pkg/board 54.931s`).

## FINDING (verdict-class, against the application story tsk-meek-elephant-notices — fixed forward in this lane)

**The R4 spawn attach was DEAD ON ARRIVAL at every claim mint.** `Service.spawnAfter` (pkg/board/engine.go, the application lane's wiring) attaches `claim.Model, claim.ModelSource = s.claimModelFor(ctx, claim)` — and `claimModelFor` guards `claim == nil || claim.Task == nil → return nil, ""`. But BOTH mint sites (`claimOnce`'s granted arm engine.go:660 and the TaskStart mint engine.go:407) invoke `spawnAfter` BEFORE they load the echo's task copy (`c.Task = s.mustTask(...)` is the NEXT line, the deliberate #1922 round-2 ordering — the echo reloads after the spawn launch so a sync/fast spawner's stamp rides the echo). So at every real spawn the attach saw `claim.Task == nil` and attached NOTHING: **the dispatch never carried `spec["model"]` for board-spawned workers** — the R4 spawn application point was silently inert in production, while every app-level pin passed because the pins construct claims SYNTHETICALLY (Model set by hand) and the agentd/app suites test the SPEC→wire path, not the mint. The acceptance lane's e2e family is the FIRST mint-level pin in the repo; on the green head it caught the defect exactly where the design's §5.1 step 1 lives.

**The fix (this lane, fix-forward — the application story is done/merged, the orchestrator arbitrates):** `spawnAfter` self-heals the row ONCE at the TOP of the function (before the salvage/persona/attach blocks) — `if claim.Task == nil && claim.TaskID != "" { claim.Task = mustTask(...) }` — so the salvage pointer reads the row's own salvage column (the `claimSalvage` query becomes the nil-Task fallback only: one fewer query on the normal path), the persona and the attach consume the same loaded row, and the #1922 echo ordering is untouched (the post-spawn reload at both mint sites is unchanged, so the spawn stamp still lands on the echo). **Review round 0 (CHANGES_REQUESTED) remediation, both findings:**
- `robustness` (spawnafter-heal-silent-failure): a FAILED heal resolve now WARNS loudly ("board: spawn task resolve failed (model attach degraded)", task + workspace named — the projectFor/claimSalvage convention) and still dispatches model-less (never a failed spawn); the regression arm is `pkg/board/spawn_after_model_heal_internal_test.go` `TestSpawnAfter_ModelHealLoadsTaskAndDegradesLoudly` (in-package — spawnAfter is unexported; integration — the failure arm is a real resolveTask): arm 1 pins the heal itself (nil-Task claim → the row loaded → the attach rides the dispatch with Model + ModelSource), arm 2 pins the degradation (an unresolvable task → the dispatch continues model-less + the WARN names the task verbatim) — the silent-mismatch class the finding flagged is now loud by construction.
- `docs-truth` (salvage-consolidation-claims): the original fix landed the heal AFTER the salvage/persona blocks while the worklog/PR/engine-comment claimed it preceded them — resolved by MOVING the heal above the salvage block (making the claims true and dropping the `claimSalvage` query on the normal path) rather than weakening the wording.

**Production note (honesty):** the LIVE §11.1 verification (below) PASSED with real workers running the project model — which means the live fleet's spawn path delivered the model DESPITE this dead attach. The most likely channel is §11.1's lever 1 (the owner's platform-side role flip: the in_progress/reviewer roles spawn their configured model platform-side), which the §11.1 ops note documents as available NOW. The verification therefore proves the OWNER'S criterion (workers actually run the set model on this project) but the CODE channel (spec["model"]) is only proven end-to-end by this lane's fix + the e2e family. Both facts recorded; neither papered over.

## The live project-model verification (§11.1 — the MUST-HOLD acceptance line) — HOLDS

Owner's criterion wording: "prj-heavy-jockey-verifies project model = thekaocloud/glm-5.3-flash, set via the new config key, verified by a spawned/claiming worker actually running it."

1. **The set (23:13 UTC, via the new config key):** `board_validate_file` (op set_config: valid; the tier-scope warning naming model as PROJECT-only) → `board_set_config {tier: "project", projectId: "prj-heavy-jockey-verifies", configFile: probe-config.json}` with `{"model": "thekaocloud/glm-5.3-flash"}` → the response rendered the written tier: `overrides.model = "thekaocloud/glm-5.3-flash"`, `sources.model = "project_override"`. The project predates the feature (creator_model_ref NULL — §1.1's pre-feature posture), which is exactly why the explicit set was required (§11.1).
2. **The probe story:** `tsk-valued-recital-wiggles` ("Live verification probe: project-tier model application") created in the project's ACTIVE epic with its `model` DELIBERATELY UNSET — the chain below project-level must resolve to the set key. The drive claimed it within ~1 minute (worker_slots 2, one slot occupied by this lane's claim, one free).
3. **The spawned workers actually ran the key's model — platform-recorded evidence:**
   - **Implementer spawn `sacred-refectory-indicates`** (created 23:14:00Z): claimed the probe story; EVERY assistant message in its transcript is stamped by the platform with `model: {"id": "glm-5.3-flash", "providerID": "thekaocloud"}` (read via `session_read`); wrote the evidence artifact `/workspace/probe-2307-model-tier/tsk-valued-recital-wiggles-observed-model.md` (observed model verbatim: `thekaocloud/glm-5.3-flash` — harness boot metadata `Name: glm-5.3-flash, Provider ID: thekaocloud`; the ref resolves active in the live catalog, no stale fallback); moved the story in_review with that evidenceUrl.
   - **Reviewer spawn `smooth-viperfish-hovers`** (created 23:16:29Z, the in_review persona — the §5.3 reviewer ruling applies too): EVERY assistant message in ITS transcript carries the same platform stamp `model: {"id": "glm-5.3-flash", "providerID": "thekaocloud"}` (read via `session_read`); it independently verified the artifact, checked off the criterion, recorded verdict `approve` → the story is DONE (23:19).
   - **The story's authoritative read edge:** `resolvedModel = {model: {id: "glm-5.3-flash", provider: "thekaocloud"}, source: "project"}` — the R4 spawn path found no story/epic override and no creator snapshot and landed on the PROJECT key, exactly the MUST-HOLD line.
4. **Verdict: MATCH, no deviation.** Both spawns (implementer AND reviewer personas) ran `thekaocloud/glm-5.3-flash`; the project config reads `project_override` with the exact ref; the probe story closed done with the evidence attached. Session ids + models recorded here and in the PR body: `sacred-refectory-indicates` → thekaocloud/glm-5.3-flash; `smooth-viperfish-hovers` → thekaocloud/glm-5.3-flash.

## Docs (§7.2 + the issue's Relations note)

- **No tool surface changed beyond the surfaces lane's documented rows** (the #2309 closure and #2346's binding fix carried their own mcp.md rows), so per the charter's coordinate rule ("don't duplicate") NO additional mcp.md parity edits — the parity grid + OpenAPI + TS SDK + mcp.md rows are the surfaces lane's landed work (verified above, row 14).
- **The heartbeat naming disambiguation (the issue's Relations note, §9 row 18):** design 0077 carries its half on main (§9 row 18's note + §1.6's #2306 ruling cross-reference). `docs/api/mcp.md`'s half — one sentence in the board_heartbeat row distinguishing the lease system's `heartbeat_response` (`RenewSourceHeartbeat`) from #2306's wake heartbeat — **is GATED on #2306 landing**: #2306 is OPEN (verified via `gh issue list`), the wake heartbeat does not exist to disambiguate against, and the charter's own wording is "you land the mcp.md half when #2306 lands". mcp.md currently carries NO board_heartbeat tool row at all (grep: one heartbeat mention, the worker-only-actions note at :229) — the row the sentence belongs in arrives with #2306. Tracked here; the acceptance criterion's docs intent (the disambiguation exists in the docs once both mechanisms land) is carried by the design half now and this recorded gate.
- **CHANGELOG [Unreleased]:** ONE #2307 acceptance-closure block added at the top of [Unreleased] (above the #2309 and #2343 blocks — both preserved; the layer lanes' shipped entries stay in [0.44.45] where the release train put them; nothing clobbered).

## Assumptions and validation

- The §9 walk verified pins BY NAME on main; the e2e family compiles clean (`go vet -tags integration ./pkg/board/` — no findings) and skips honestly without PG locally (`go test -tags integration -run TestBoardSuite/TestModelHierarchyEndToEnd` → ok, the harness skip). The full-suite green claim rides CI (the secrets-integration lane runs `-race -tags=integration ./pkg/board/...` against migrated Postgres 16; the path filter covers `^pkg/board/`).
- The `goimports` gate: the guard pin and the e2e family are gofmt-clean (`gofmt -l` empty on both files).
- The probe story was a REAL board story with a real acceptance criterion, closed done by its own review chain (verdict approve, evidence attached) — not a scratch row; its charter forbade code changes and merges, and the worker kept scope.
- Shared-pod resource discipline: no heavy suites were runnable locally (no PG); the unit-tier runs were single-package, scoped, `-timeout` always.

## Findings

- NONE against the layer stories: every §9 row the lanes owned is landed and green by name. The two naming drifts (row 3's REST arm in board_manager_semantics not board_automation; row 11's failure arm errors up at the app layer with the fresh-spawn fallback pinned at pkg/board) are recorded above as dispositions, not shortfalls — each matches the design's §5.2/§4 semantics and the landed review history.
- The single landed-state gap (row 15's guard pin) was THIS lane's charter job, not a layer shortfall — design §11 assigns the file to the acceptance lane.

## CI runs (the PR's evidence history)

- Born-red mutation head (1b85bc4b8): run **49419805907** — RED, all three e2e family tests + the documented collateral (the neuter's signature: "Expected value not to be nil" at the attach and the read-edge render).
- Neuter-removed head (cf93b7808): run **49420903173** — the stale arm green; the creator-snapshot legs RED on the REAL defect (the finding above).
- Fix-forward head (27a81d1fe): run **49422426312** — the secrets-integration job GREEN end-to-end (`ok github.com/lenaxia/llmsafespaces/pkg/board 54.931s`), the family green with the production attach alive.
- Round-0 review remediation head (888214366): run **49426868062** — RED, ONLY the new internal heal pin (the seed's short ids violated the phrase-format check constraints: two-word shapes refused; fixed to `prj-spawn-heal-pin` — a rig seed bug, never the code).
- Seed-fixed head (79cdacdda): run **49427832077** — GREEN (8m04s, the heal pin included).
- Salvage-condition head (this head): [to fill]

**AI review verdicts:** round 0 CHANGES_REQUESTED @ cb982b5a2 (two findings: the heal's silent-failure robustness arm; the salvage-consolidation docs-truth claim) — both remediated at 888214366/79cdacdda (the warn + the internal degradation pin; the heal moved above the salvage block). Round 1 **APPROVED @ 79cdacdda** with one advisory docs-truth finding (the salvage-less rows still re-queried via the `claimSalvage` fallback because the block required `Task.Salvage != nil`) — remediated in code at this head by dropping the `&& claim.Task.Salvage != nil` guard (assigning a nil Task.Salvage is identical to the query's empty outcome; `claimSalvage` is now the TRUE nil-Task fallback and the normal path is one query shorter than main), making the worklog/PR-body/engine-comment claim true by construction rather than by rewording.
