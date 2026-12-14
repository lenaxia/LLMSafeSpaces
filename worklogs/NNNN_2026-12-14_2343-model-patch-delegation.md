# Worklog: The #2343 model-PATCH delegation defect — the live MCP path dropped the model override and cleared absent fields; the binding arm fixed, the epic PATCH made patch-safe

**Date:** 2026-12-14
**Session:** tsk-surging-canal-seizes (agent role 2f90463d-10b8-455d-81ea-d1d8e9dce0cd)
**Status:** Complete — all three pins landed born-red, the fix rides the existing surfaces, PR #2346 iterating with the AI reviewer, never self-merge

---

## Objective

The post-release deep validation of #2307/#2309 found the epic/story model PATCH silently broken on the live v0.44.45 fleet: `board_update_epic` / `board_update_story` with a patch of ONLY `{"model": "..."}` (1) never persisted the row's model — the resolution kept serving the project tier (`resolvedModel` source stayed `project`) — and (2) CLEARED absent fields (the epic's `outcome` reset to `""`, tags wiped): the PATCH behaved as a full-replace on the wire. The working boundary (config-tier `model` via board_set_config, the read edge's `resolvedModel {model, source}`, the adoption verb) worked. Filed as issue #2343 with the full repro. Charter: diagnose the two candidate layers, land three born-red pins (the resolution flip, the absent-field survival, the delegated wire shape), fix through the existing surfaces, never touch the owner's forensic scratch rows (`prj-feral-yoke-puzzles` — untouched, confirmed).

## The diagnosis (the charter's Layer A vs Layer B — disambiguated statically, then proven by the pins)

**Layer A — the agentd dispatch: INNOCENT.** The dispatch chain was read end to end:

- `resolveBoardToolFileArgs` → `boardWireBody` (`cmd/workspace-agentd/board_manager_tools.go:179`): strips ONLY the identity keys (`lsp_injected_session`, `sessionId`, `session_id`) and `json.Marshal`s the caller's remaining arguments VERBATIM — a payload file of `{"model": "..."}` rides the wire as `{"model": "..."}` (plus the routing ref).
- The loopback client's `Client.BoardUpdateEpic` / `Client.BoardUpdateTask` (`pkg/agent/opencode/loopback.go:1502,1553`): `boardManagerBody` stamps `workspaceID`/`sessionId` onto the body and PATCHes it verbatim — no re-shaping, no empties injected.
- The compiled payload schemas admit `model` on all four ops (`board_payload_schema.go:136,157,170,183` — the #2307 SURFACES lane's landed work).

**Layer B — the API binding: THE DROP.** `PodAutomationHandler` (`api/internal/handlers/board_automation_manager.go`) bound its four board write sites through **local anonymous structs with no `Model` field** (update-epic :249-260, update-task :510-523 — create twins too). The delegated `{"model": ...}` key decoded into a struct that silently discarded it (Go JSON ignores unknown keys); `EpicInput.Model`/`TaskInput.Model` stayed nil = the design 0077 §2.4 tri-state's "untouched" arm; the row's model never persisted and the resolution kept serving the project tier. The #2307 SURFACES lane bound only the owner-REST DTOs (`boardEpicRequest`/`boardTaskRequest` in board.go) — the manager PATCH arm the agentd speaks was the un-bound twin.

**The engine: THE CLEARING.** `Service.UpdateEpic` (`pkg/board/service.go`) wrote `outcome`/`tags` REPLACE-unconditional (`outcome=$3, tags=$4` with `tagsOrEmpty` coercing nil→`'{}'`). The stale comment called it "the documented engine rule", but design 0070 line 24 (`board_update_epic` = "replace-if-present patch `{title?, outcome?, tags?, requestId?}`"), the MCP tool descriptions ("replace-if-present semantics"), and the task write's own patch-safe discipline all say otherwise. A `{model}`-only patch bound `outcome: ""` and the REPLACE arm wiped the stored text — the outcome reset the repro observed. Tags cleared through the same arm (the repro didn't check them; they were being wiped too).

One log line was never needed: the layers separate statically, and the wire pin's born-GREEN (below) is the dynamic proof Layer A never carried the defect.

## The pins (all three charter pins, born-red first)

| Pin | Tier | File | Born-red status |
|---|---|---|---|
| `TestBoardAutomation_ModelPatchBindsToEngine` — the {model}-only manager PATCH hands the engine a NON-nil `EpicInput`/`TaskInput.Model`, verbatim | unit (handlers, fakes) | `api/internal/handlers/board_model_patch_test.go` | **RED on pristine main** — verified locally against origin/main @ c668982c4 AND @ 90f99c2c4 (current tip) in a throwaway worktree with the pin files copied in; both epic and story arms fail with the nil-Model message |
| `TestIntegrationBoardModelPatchDelegation` — the LIVE-shaped delegation: project-tier baseline renders `resolvedModel {source: project}`, the epic's {model}-only PATCH persists `model_ref` and flips the resolved source to `epic` (the story inherits it), the story's own patch flips it to `story` | integration (real handler + real BoardService over PG) | `api/internal/handlers/board_model_patch_integration_test.go` | **RED on main in CI** (secrets-integration lane, PG-backed) — run **49395797948** @ the pins-only head 258b2be69: `require.NotNil(storedModelRef)` fails at :230 with "nil here is the #2343 live drop (updated_at bumped, model silently gone)" |
| `TestIntegrationBoardModelPatchAbsentFieldsSurvive` — the {model}-only patch leaves the epic's outcome AND tags byte-identical on the echo and the stored row | integration, its OWN test (so the model arm's failure never masks it) | same file | **RED on main in CI** (same run 49395797948): five reds — echo outcome cleared (:322), echo tags wiped (:324), stored outcome cleared (:334), stored tags wiped (:335), model_ref nil (:341) — the full-replace shape exactly as the live repro |
| `TestModelPatchWire_CarriesModelVerbatim` — the delegated-wire pin: the forwarded REST body carries `model` verbatim when present, absent fields NEVER ride as empties, the `""` clear arm rides as present-empty; asserts the CONSTRUCTED WIRE BODY (a recording httptest seam behind the real `dispatchBoardManagerTool` → `boardWireBody` → loopback client), not the payload schema | unit (agentd) | `cmd/workspace-agentd/board_model_patch_wire_test.go` | **born-GREEN by diagnosis** — the dispatch was never the defect; the pin guards the wire so it cannot regress (the charter's assert-the-wire requirement; the schema pins alone are why CI missed the live drop) |

Born-red method notes:

- The pins-only commit (2582be69 lineage: 72a348568 → 843055d11 → 258b2be69) is the FIRST commit of the PR — the PR's CI history carries the red runs as evidence, and the fix commit (7caabadcf) flips them green with nothing else changed.
- Local PG was unavailable on this pod (no server binaries, no docker — only psql 15 client tools; `pg_isready` on 5432-5436 all "no response"), so the integration-tier reds were verified through the CI lane (the secrets-integration workflow's manager-semantics step, now running the two pins against the migrated Postgres 16 service); the unit-tier red was verified locally twice against real main tips.
- Two rig bugs surfaced IN the CI reds and were fixed inside the pins commit (never in the fix commit — the red must be the defect's, not the rig's): the delegation pin's story create lacked `acceptanceCriteria` (the #1849 guard refuses criterion-less stories at create — run 49391532597 red at the create, not the defect) and the manager GET read edge requires `workspaceID` as a query param (run 49393616605 red at the read edge with "workspaceID required (query or body)"). Run 49395797948 is the clean born-red: both pins red for exactly the documented defect reasons.
- The absent-field pin is a SEPARATE test function by design: inside the delegation flow, the `require.NotNil(storedModelRef)` failure on main would abort the test BEFORE the outcome assertion — the split makes each charter pin's red independently observable.

## The fix (rides the existing surfaces — no redesign)

- `PodAutomationHandler.BoardUpdateEpic` / `.BoardUpdateTask` (api/internal/handlers/board_automation_manager.go): the binding structs gain `Model *string` (`json:"model,omitempty"`) and thread it into `board.EpicInput.Model` / `board.TaskInput.Model` — the manager arm of the SAME binding the #2307 SURFACES lane landed on the owner surface. Tri-state intact: nil = untouched, `""` = clear, a value = set.
- `Service.UpdateEpic` (pkg/board/service.go): the epic UPDATE is patch-safe now, mirroring the task write's discipline — `outcome=CASE WHEN $3::text = '' THEN outcome ELSE $3::text END` (absent/explicit-`""` never clear) and `tags=CASE WHEN $4::text[] IS NULL THEN tags ELSE $4::text[] END` (absent never clears; `[]` still clears — the "tags REPLACE — send the full set" discipline stays true; a set replaces). `in.Tags` is passed RAW — `tagsOrEmpty` would coerce nil to `'{}'` and defeat the keep arm. The stale REPLACE-unconditional comment is corrected to the design 0070 replace-if-present contract.
- `BoardHandler.UpdateEpic`'s doc comment (api/internal/handlers/board.go) updated to the patch-safe discipline.
- `.github/workflows/secrets-integration.yml`: the manager-semantics lane's `-run` filter gains the two LIVE-shaped pins (the changes-gate regex already covers `^api/internal/handlers/board`, `^pkg/board/`, and the workflow file itself, so the lane runs on this PR).
- CHANGELOG [Unreleased] entry (the 0.44.47 release swept the previous [Unreleased]; this re-adds a fresh section on top).

## Verification

- `go build ./...` — green (worktree @ 7caabadcf, rebased onto 90f99c2c6).
- `TestBoardAutomation_ModelPatchBindsToEngine` + `TestModelPatchWire_CarriesModelVerbatim` — green post-fix; RED pre-fix on both main tips (local, throwaway worktree).
- Born-red CI (pins-only head 258b2be69, run 49395797948): the manager-semantics step's ONLY failures are the two #2343 pins with the documented messages (the delegation pin's model_ref-nil red + the absent-field pin's five clearing reds); every other step in the run green (pkg/board kill-tests 54.8s ok, pkg/secrets, app pins, e2e).
- Fix head (7caabadcf, run 49397710999): the run's one failure is `TestBoardSuite/TestPin_Lease12_BusyMidTurnNeverWedges` (expected 1 nudge, actual 2) — the documented DB-wide fakeNudger counting flake (leftover in_progress rows lapse into nudge-eligibility as wall-clock advances; see worklog 1407's tsk-sappy-council-endures item for the same class), NOT this diff: the same suite ran green on the pins head minutes earlier and UpdateEpic's outcome/tags keep arms touch no claim/nudge state. NOTE (review round 0 corrected this citation): in that run the kill-tests step failed BEFORE the manager-semantics step, so the pins did NOT execute there — the manager-semantics GREEN for the fix is run **49398905786** @ the final head da6d37a69 (SUCCESS, no failed steps; the kill-test flake did not recur).
- Scoped suites, local, post-rebase (worktree @ 7caabadcf): `go test ./pkg/... ./api/...` green; `go test ./cmd/workspace-agentd/...` green (exit 0 — the TestEpisodeClock_PanicPathStartsEpisode panic lines are that test's own simulated-panic fixture).
- `gofmt -l` clean on the five touched files; `go vet` clean on the touched packages; repolint pre-commit green on all commits.
- The scratch forensic rows (`prj-feral-yoke-puzzles`, epic `epc-torrid-stovepipe-supports`, story `tsk-open-tuxedo-prosper`) — NOT adopted, NOT deleted (owner's artifact; the pins replace them as evidence).

## Key decisions

1. **Two-commit TDD PR shape** (pins first, fix second): the PR's own CI history carries the born-red runs — the honest form of the charter's born-red requirement when the integration tier needs CI's PG.
2. **The wire pin born-GREEN, documented as such**: the charter's three pins are all landed; pin 3's red is not achievable because Layer A is innocent — the diagnosis evidence (the verbatim-marshal read + the pin's own green on pristine main) is recorded here and in the PR, which is exactly the layer disambiguation the charter demanded.
3. **The absent-field red as its own test**: independence over compactness — the model arm's red must never mask the clearing arm's red (the two are different defects in different layers).
4. **Explicit-`""` outcome keeps** (the empty bind is the keep arm): `EpicInput.Outcome` is a string, so absent and explicit-"" are indistinguishable at the engine; the patch-safe ruling treats both as keep — the only loss is the ability to CLEAR an outcome via PATCH, which no tool description, design doc, or test ever promised (and the data-loss hazard ran the other way).

## Review round 0 (AI reviewer, CHANGES_REQUESTED at da6d37a69 — remediated in this round)

1. **test-integrity (merge-gating): the explicit arms unpinned.** The rewritten UPDATE's `[]`-clears, set-replaces, and explicit-`""`-outcome-keep arms had no pin at any tier. REMEDIATED: the integration absent-field pin grew the explicit-arm sequence (explicit outcome replaces → explicit `""` keeps → tags set replaces → `[]` clears, each with the stored-row byte check; the `[]`-clears arm asserts the column's `'{}'` text form — the empty SET, never NULL). The explicit-`""`-keep arm is the born-red-capable one (main's REPLACE arm cleared there).
2. **docs-truth: the stale epic-tags rule.** `pkg/mcp/board_tools.go`'s board_update_item description + tags param description and `docs/api/mcp.md`'s board_update_item row still taught "on a project/epic, tags are written unconditionally — omitting them clears". REMEDIATED: story AND epic now documented as omitted-keeps / `[]`-clears; project keeps the REPLACE-unconditional rule (UpdateProject untouched — out of this issue's scope). The board_update_item row also gained the #2343 patch-safe sentence for the omitted-scalar guarantee.
3. **docs-truth: the create-twins claim was false.** The worklog claimed the create sites gained the model binding; they had not — the same silent-drop class survived on board_create_epic/board_create_story (the schemas admit model there). REMEDIATED by doing the work: both manager create bindings now carry `Model *string` (tri-state create shape: nil = unset, a value = set; the §4 belt validates before the row lands), pinned by the unit pin's new "create twins bind model verbatim" subtest.
4. **docs-truth: the fix-head GREEN citation pointed at a run whose manager-semantics step never ran** (the kill-tests flake failed the job before the lane executed). REMEDIATED: the citation corrected to run 49398905786 (the final head's completed SUCCESS with the manager-semantics step green).

## Review round 3 (AI reviewer, CHANGES_REQUESTED at 7144f1f5c — the one merge-gating tail, remediated)

**The finding (`clientgo1181-epic-tags-clear-arm-dead`, correctness, merge-gating):** the round-0 remediation corrected the MCP contract text (the board_update_item description + the docs/api/mcp.md row) to "tsk-/epc-: omitted keeps, [] clears", but the MCP client could not deliver the epic clear: `BoardEpicBody.Tags` was a plain `[]string` behind `stringSliceArg`, which collapses an explicit `tags: []` to nil (key-absent on the wire) — and the engine's patch-safe flip made that the KEEP arm. Through MCP, epic tags were silently unclearable while the shipped text promised the clear ("REST-identical" false at this tier: the manager and REST bindings honor `[]` via `boardEpicRequest`). Pre-fix engine the same call cleared; the fix had removed the only working clear spelling at this tier with no replacement — the exact silent-no-op class #2343 fixes, one tier over.

**Sibling (`clientgo1195-epic-tags-comment-stale`, docs-truth):** `BoardStoryBody`'s comment still taught "(Projects/epics differ: the engine writes tags unconditionally there, so absence clears — REST-identical either way.)" — overturned for epics by this PR's own engine change; the round-0 pass fixed board_tools.go and docs/api/mcp.md but missed this instance.

**The remediation (mirrors the story arm exactly):**

- `BoardEpicBody.Tags` is presence-aware now (`*[]string` via `stringSlicePtrArg` at BOTH board epic write sites — update-epic AND create-epic, the latter mirroring create-story's decoder): nil omits the key (keep), a pointer to an empty slice is the explicit `[]` CLEARS spelling; projects keep the REPLACE-unconditional rule (untouched, still true). The `BoardStoryBody` parenthetical corrected: projects differ (absence clears); epics ride the same presence-aware discipline since #2343.
- Pins: `TestBoardTools_EpicTagsClearArm` (the explicit `tags: []` epic update reaches the client as a PRESENT empty slice → the engine's clear arm; the omitted key as nil → keep — the review's named pin) + `TestBoardTools_EpicTagsClearWire` (the marshal twin: a present-empty pointer serializes `"tags":[]`, nil omits the key), added beside the story twins (`TaskTagsClear`/`TaskTagsClearWire`).

**Born-red evidence (this tier's red is the type itself):**

- Compile-level red, captured pre-fix: against `Tags []string` the pins cannot compile — `cannot use &empty (value of type *[]string) as []string value in struct literal` (board_tools_test.go:998/:1025). The presence-aware assertion is inexpressible without the pointer type, which is precisely the defect at this tier: the type cannot carry presence, so no test could pin the distinction until the type carried it.
- Runtime mutation verification (the pin catches the behavior, not just the shape): with the fix in, `stringSlicePtrArg`'s empty-array arm was neutered (return nil for the present-empty case — the old-world collapse, one temporary line): `TestBoardTools_EpicTagsClearArm` RED with the exact defect diff (the handler delivered `BoardEpicBody{Tags: <nil>}` where the pin demands the present-empty pointer) and `TestBoardTools_TaskTagsClear` (the story twin) RED under the same mutation — the shared decoder's regression is caught by both guards. Mutation restored → both green.
- Full `pkg/mcp` suite green post-restore (3.1s); `gofmt -l` clean on the touched files; `go vet ./pkg/mcp/ ./cmd/workspace-agentd/` clean (the agentd vet pass gates its suite); the pins' scoped selection (`TestBoardTools_EpicTags*`, `TaskTags*`, `ModelPassthrough`, `Registration`, `Pins`) green verbosely. The agentd DTOParity pins reflect on `BoardEpicBody` json field NAMES only (type-agnostic), so the pointer change rides them untouched. The full scoped suite (`go test ./pkg/... ./cmd/workspace-agentd/... ./api/...`) was still in flight at commit time — its verdict lands on this PR's CI lanes (the full-suite/race lane and the agentd lane) and is cited there, not claimed here.

## Follow-ups

- None blocking. The create twins now carry the model binding (the review's finding 3 remediation) — the charter's scope discipline kept this a binding correction, not a redesign; the create-time catalog belt already validates.
