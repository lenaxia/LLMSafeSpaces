# Worklog NNNN — the #2307 board model hierarchy's SURFACES lane (tsk-claret-spangle-leaves)

**Worker**: opencode agent (GLM-5.3, task tsk-claret-spangle-leaves, claim token 1e4510b9-c43b-4079-92ba-5baab522792e)
**Worktree**: /workspace/wt-2307-surfaces — branch `feat/2307-surfaces`
**Story**: the SURFACES lane of the #2307 board model hierarchy epic (design 0077 §7 + §2.2/§2.4 wire fields + §4's board_validate_file slice + §1.5 R5 + §9 pins 1–2 parity arms + 13–14).
**Base**: origin/feat/2307-resolution @ 7e69bbfb4 (resolution's commits carried forward — they carry storage's; PRs #2315/#2324 were still in review at start, both AI-APPROVED). This PR must not merge before #2315/#2324; it rebases onto origin/main after they land (merge-not-rebase base preservation once pushed, never force-push).

## What landed (design 0077 §7.2 — the parity consumer of storage + resolution)

- **MCP payload schemas** (`cmd/workspace-agentd/board_payload_schema.go`): the create-task / update-task-patch / create-epic / update-epic-patch op schemas gain `model` (string, minLength 1, maxLength `board.ModelRefMax` — the SCHEMA check only, per §4's zero-wire contract; the catalog-dependent validation stays the API service belt's). set_config's `model` key was already landed by the storage lane's gate-demanded touch (ConfigKeyModel mirrors `board.BoardConfigOverride`); this lane adds the **tier-scope advisory** (the defaultWorkerSlots mirror: "model is a PROJECT-level key — it refuses at tier=user", a warning, never a block). DRIVE-BY (§7.2): the stale coupling comment at the header named a phantom `BoardTaskBody`/`BoardPlanTaskBody` mirror — corrected to the real `BoardStoryBody`/`BoardPlanStoryBody` (pkg/mcp/client.go:1188/1209).
- **External MCP DTOs** (`pkg/mcp/client.go`): `BoardStoryBody`/`BoardEpicBody` gain `Model *string` — pointer-presence: nil omits the key (untouched), `""` rides as the CLEAR spelling (the clear semantics ride TaskInput/EpicInput platform-side), a value sets it. **Surfaces** (`pkg/mcp/board_tools.go`): a presence-aware `stringPtrArg` decoder (the `stringSlicePtrArg` r2 precedent); `board_create_epic`/`board_create_story` gain the `model` tool arg and pass it through; `board_update_item` admits `model` for the epic and task kinds (the kind-scoped `allowed` gates; a project-kind `model` arg is the kind-mismatch error, never a silent drop) and passes it through; the `board_read` tool description documents the R5 render (resolvedModel + source vocabulary + model_stale — the agent sees which level drives the model BEFORE claiming).
- **REST write DTOs** (`api/internal/handlers/board.go`): `boardTaskRequest` (bound at create + update) and `boardEpicRequest` (both sites) gain `Model *string` (`json:"model,omitempty"`), bound into `board.TaskInput.Model` / `board.EpicInput.Model` at all four write sites — the tri-state lands intact (an explicit `""` binds as a present pointer = clear; absent = nil = unchanged). `boardProjectRequest` gains NOTHING (design §2.3: the creator snapshot is not an input — pinned reflectively: no model-shaped key may ever appear on it).
- **OpenAPI** (`sdks/openapi.yaml`): BoardTaskCreateRequest/BoardTaskUpdateRequest/BoardEpicCreateRequest/BoardEpicUpdateRequest gain `model` (maxLength 256, the PATCH tri-state spelled out); `BoardConfig` (the effective row) gains `model` (override-or-creator-snapshot per §7.3); `BoardConfigOverrideProject` (the project PUT body) gains `model` + the pre-existing `wrapUpReviewer` drift fixed (the key was settable on both tiers but spec'd nowhere — Rule 5 drive-by while owning the file); the USER-tier `BoardConfigOverride` description documents the model refusal (project-only, the defaultWorkerSlots asymmetry mirrored); the project-config GET description documents the effective model rendering. `make openapi-validate` green.
- **TS SDK** (`sdks/typescript/src/types.ts`): `BoardModelRef` + `BoardResolvedModel` interfaces; `BoardTask` gains model/resolvedModel/model_stale; `BoardEpic` gains model/resolvedModel; `BoardProject` gains creator_model_ref; the four request interfaces gain `model`. **`tsconfig.json` now typechecks the three maintained test suites** (client/input-requests/session-contract; `live-integration.test.ts` stays excluded — it predates this lane needing @types/node and a live server, its pre-existing non-typechecked state untouched) — WITHOUT this, the round-trip pins are runtime-only and a dropped request field reddens nothing (the excess-property check was dead). Round-trip pins in `client.test.ts` (§9 pin 14).
- **docs/api/mcp.md**: the `board_read` row documents the model hierarchy render; `board_create_epic`/`board_create_story` rows gain `model` (qualified preferred; flat ids normalize via the workspace catalog at set time); `board_update_item`'s kind fields gain `model`; the board-config section gains the model key (PROJECT tier only, the user tier refuses it with the design's wording, the resolution-chain spell-out, `board_get_config`'s project_override|creator_snapshot sources).
- **agentd registry descriptions** (`cmd/workspace-agentd/mcp_server.go`): board_read (the R5 render), board_get_config (the §7.3 source vocabulary for the model key), board_set_config (the tier rules + configFile key list), board_create_epic/board_update_epic/board_create_story/board_update_story (the payload key lists + the tri-state + the retroactivity semantics). The ToolDescriptionGuidance pins extended same-commit (board_read's model-render phrases, board_set_config's model vocabulary, board_update_story's clear arm) — the "if you change a description, change this test in the same commit" discipline.

## Born-red evidence (Rule 0)

**Family 1 — the DTO-mirror parity gate** (the design's coupling made executable): `Model *string` landed on `BoardStoryBody`/`BoardEpicBody` FIRST; `TestBoardPayloadSchema_DTOParity` ran RED on all four ops (`.bornred_dtoparity.txt`, 4 failures):

```
op create_task: schema properties must mirror the platform DTO minus the DECLARED exclusions …
    []string{"title", "description", "model", ...} vs []string{... "outcome", "requestId", "tags", "title"}   ← model missing from the schema side
(op update_task_patch, create_epic, update_epic_patch: identical class)
```

**Family 2 — the agentd payload-schema pins**: `TestBoardValidate_ModelFieldPins` (8 arms) ran RED before the schemas gained the key — the four admit arms `additionalProperties`-refused `model`, the cap/empty arms had no key to violate (the absent-arm and the zero-wire contrast arm were green by design).

**Family 3 — the REST binding pins**: `TestBoardREST_ModelFieldBinds` ran RED before the DTO fields existed — `epic create binds a value` / `epic update binds the clear spelling` / `story create binds a value` / `story update binds value and clear arms` all nil-deref'd the expectation (`.bornred_rest.txt`, 4 failures; the omitted-stays-nil arms green by design).

**Family 4 — the OpenAPI request-schema drift pin**: `TestBoardParity_RequestSchemaParity` (new, in board_parity_test.go — the grid's schema-row arm) ran RED before the spec edits (`.bornred_openapi.txt`): BoardTaskCreateRequest lacked `model`, BoardEpicCreateRequest lacked `model`, the effective `BoardConfig` lacked `model` (the project-override/user-tier tier pins were green-by-design on both sides).

**Family 5 — the TS SDK type gate**: born-red by construction — the round-trip pins reference `BoardResolvedModel`/`model`/`model_stale`/`creator_model_ref`, which did not exist in types.ts at write time (tsc red, src-side). POST-landing mutation verification (below) proves the pin's teeth.

## Mutation verification (adversarial self-review, Rule 11)

- **TS SDK drift pin teeth**: removed `model` from `BoardTaskCreateRequest` (file-copy mutation) → `npx tsc --noEmit` RED with `TS2353: Object literal may only specify known properties, and 'model' does not exist in type 'BoardTaskCreateRequest'` at client.test.ts:905 (exactly 1 error); restored → green. Under the OLD tsconfig (tests excluded) the SAME mutation passed tsc silently — the pin was dead weight without the tsconfig change; this is why the include list grew.
- **agentd payload schema**: the DTOParity gate IS the mutation net — adding `Model *string` to the DTO mirrors without the schema reddened 4 ops (Family 1); removing the schema key again re-reddens the same gate (the reflection is bidirectional).

## Assumptions + validation (Rule 7)

1. **The agentd wire passthrough carries `model` untouched** — ASSUMED per the charter ("the wire passthrough already carries the body verbatim"); VALIDATED by reading `boardManagerWireCall` (board_manager_tools.go:533): every CRUD arm passes `wire` (boardWireBody's verbatim merge) to the client method; the platform binds it. No agentd routing change needed; the payload schemas are the only gate.
2. **`board_read`'s worker-view wire already renders resolvedModel** — ASSUMED (the resolution lane's decorate pass); VALIDATED: `GetTaskInWorkspace` (pkg/board/service.go:1589) runs `s.decorateTask` before returning; the registry description documents what the wire carries.
3. **The plan (import_plan) nodes do NOT gain `model`** — the design §4 names only "the create/update-patch ops"; the DTOParity arm for plan nodes mirrors `board.PlanTaskInput`, which storage did not extend. VALIDATED: `TestBoardPayloadSchema_DTOParity/plan task node mirrors PlanTaskInput` stays green without touching import_plan.
4. **`wrapUpReviewer` missing from the OpenAPI config schemas is pre-existing drift** — VALIDATED: `git log -S wrapUpReviewer -- sdks/openapi.yaml` shows the key landed in the Go struct (the both-tiers set path) without the spec rows; the fix is additive, CI `make openapi-validate` + the router contract unaffected.
5. **The TS SDK `setCriteriaMet` object-form drift is pre-existing and NOT this lane's** — the openapi schema carries `integer|object`; the SDK type carries `number` (the consumer-used shape). Left alone; recorded here so the next SDK pass knows it is known.

## Gates run (all green unless classified)

- `go test ./pkg/mcp/` — ok (2.2s, incl. the new TestBoardTools_ModelPassthrough).
- `go test ./api/internal/handlers/` — ok (92s FULL suite, incl. the new binding + parity pins).
- `go test -run "TestBoardPayloadSchema|TestBoardValidate|TestMCPHandler_ToolDescriptionGuidance|TestBoardManager|TestStrictBoardArgs|TestBoardWire" ./cmd/workspace-agentd/` — ok.
- `go test -run "TestOpenAPISchemaParity|TestOpenAPIRouterContract" ./api/internal/server/` — ok (the read-model parity the upstream lanes landed stays green with my spec edits).
- `make openapi-validate` — green; `sdks/validate` suite — ok; `TestOpenAPIRouterContract` — ok.
- `make fmt-check` — exit 0; `gofmt -l` — clean; `go vet` on all four touched packages — clean.
- TS SDK: `npx tsc --noEmit` — green (now incl. the three maintained suites); `npm test` — 92/92.
- golangci-lint: NOT INSTALLED in this sandbox (the `go install` path is network-blocked here); `go vet` + `gofmt` clean on every touched package; the CI lint gate (v2.13.1) runs on the PR.
- FULL agentd suite — 8 failures, ALL the documented pre-existing environment class: `TestPiRefreshEnv_*` (6, the env-sensitivity class) + `TestSupervisePiSubprocess_*` (2, the sandbox class) — the identical set three prior lanes classified byte-identically on clean main (tsk-rugged-porcupine-seizes, tsk-meek-pelican-reviews, tsk-primal-vignette-covers worklog records); none of the touched families (board payload schema, validate, guidance, manager tools, wire) fail.

## Out of scope (per charter — recorded, not touched)

- Resolution semantics + the app concrete (the resolution lane's, carried forward); application points (the application lane's); the frontend model badge (§12 documented follow-up); CHANGELOG's #2307 block (the acceptance lane owns it); the Go SDK (sdks/go/board.go) — the design's §7.2/§11 name TS only; the Go SDK compiles (its CI gate is build+test, not field parity) but does not carry the model fields — flagged here as a known gap for a future SDK pass, not silently ignored.
