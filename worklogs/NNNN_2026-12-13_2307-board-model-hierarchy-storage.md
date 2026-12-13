# Worklog NNNN — the #2307 board model hierarchy's STORAGE layer (tsk-spurious-zinc-triumphs)

**Worker**: opencode agent (GLM-5.3, task tsk-spurious-zinc-triumphs, claim token 84e8369c-adfd-46e4-9dd7-4d74cab5279b)
**Worktree**: /workspace/wt-2307-storage — branch `feat/2307-storage` (rebased on origin/main @ 2ab4fbb8c)
**Story**: tsk-spurious-zinc-triumphs — the STORAGE lane of the #2307 board model hierarchy epic (design 0077 §2, merged via PR #2308).
**Attempt note**: this is attempt 2 — attempt 1 was killed by a platform infra event mid-flight (both workspace workers cut ~15:47, reclaimed 15:57); its uncommitted work (~169 messages of implementation) was salvaged in the worktree, committed, and rebased onto fresh main carrying the merged design. Nothing was restarted.

## Assumptions (Rule 0 — each with its validation)

1. **Migration number 000066 is free and sequential.** Verified: `repolint` migration-sequence check passes (66 migrations, max version 66) and golang-migrate applied `66/u board_model_refs` cleanly against Postgres 16.16.
2. **The helm mirror must be byte-identical.** Verified: `cmp` of all four files (api vs helm) reports no differences; `make repolint`'s "chart migrations match api/migrations/" check passes.
3. **`board_config_defaults` (the USER tier) stays untouched.** Verified by the migration text (no statement touches it) + the down migration deletes stored `model` override rows before rebuilding the CHECK without 'model' (a CHECK swap validates existing rows — deleting is what keeps the down executable end-to-end, the 000056 manual-step note improved).
4. **The creator snapshot is NEVER an input.** Verified structurally: `ProjectInput` gains no field (the JSON decoder drops unknown keys, so a smuggled `creatorModelRef` cannot land), and `TestCreateProjectCreatorModelNotAnInput` pins the column stays the CAPTURED value even on a sessioned create over a wired reader.
5. **§11 file map: `cmd/workspace-agentd/board_payload_schema.go` belongs to the SURFACES lane.** Attempt 1 had carried an edit there (the `model` key + a `boardModelRefCap` placeholder); it was DROPPED in the salvage commit — then RESTORED after the full-suite gate proved the drop breaks a contract: `TestBoardPayloadSchema_DTOParity`'s set_config arm mirrors `board.BoardConfigOverride` verbatim (NO declared exclusions), so the struct's new `Model` field REQUIRES the schema `model` key. The file is a §11 cross-lane touch carried under the contract-gate exception, claimed in COORDINATE.md so the surfaces lane merges cleanly (their rebase sees the key already present; `board.ModelRefMax` exported and cap-stamping their schema). Residual risk: none — additive JSON key.
5b. **`sdks/openapi.yaml` — same gate class.** `TestOpenAPISchemaParity_BoardTask` enforces every serialized `board.Task` json field as a spec property; the stored `model` field demanded `BoardTask.model`. Added the sibling declarations for this lane's other serialized fields (`BoardEpic.model`, `BoardProject.creator_model_ref`) in the same stroke; `make openapi-validate` green. §7.2's FULL parity work (resolvedModel schema, request schemas, TS SDK, mcp.md) remains the surfaces lane's.
5c. **Environmentally-failing tests, classified not-mine (throwaway-worktree runs on pristine origin/main @ 2ab4fbb8c):** the pi supervisor suite (`TestPiRefreshEnv_*` ×4, `TestPiSupervisor_SetSpawnEnvStores`, `TestPiChildCmd_ParentWinsOnDeltaConflict`, `TestSupervisePiSubprocess_GracefulShutdown`, `TestSupervisePiSubprocess_RepeatSignalExitsAtOnce`) and `pkg/agent/opencode`'s `TestPermissionTier_BashDeniesOpencodeDataDir` (the sandbox's opencode binary rejects the harness config's `permissions` key) ALL fail byte-identically on main in this sandbox — process-signal/env/permission constraints of the shared pod, zero board-storage surface. CI's clean env is the authority for those packages.
6. **§2.4's derived fields (`ResolvedModel`/`ModelStale`) are NOT storage-lane scope.** The merged design lists them as DERIVED (read edge) and the lane charters split them: the resolution lane adds the fields + decoration on its rebase (§8: "everything else compiles against the new fields but no consumer exists yet"). This PR carries only the stored facts (`model`, `model_ref`, `creator_model_ref`).
7. **`validateModelRefText` admits both qualified and bare-flat forms.** Per design §2.2 ("flat is admitted at the schema level — the catalog-dependent qualification is the service belt's job, §4"). The catalog validation belt is the resolution lane's; nothing here queries a catalog.
8. **Local integration harness parity with CI.** CI pins postgres:16 and applies migrations with golang-migrate; locally provisioned PostgreSQL 16.16.0 (theseus-rs portable binaries, non-root) + `migrate -path api/migrations ... up` (all 66 applied) + `TEST_DATABASE_URL` default DSN. The suite ran FOR REAL (no skips on the new pins).

## Born-red evidence (Rule 0)

The pin set lands in `pkg/board/model_storage_integration_test.go` (NEW, BoardSuite),
`pkg/board/config_integration_test.go` (extended), `pkg/board/config_test.go` (unit),
`pkg/board/wrapup_config_unit_test.go` (vocabulary pin updated), and
`api/internal/handlers/board_manager_semantics_integration_test.go` (§9 pin-3 REST/null wire arm).

RED verified against pristine origin/main (`git worktree add --detach /tmp/opencode/wt-red origin/main`,
pin files copied in, `go test -tags integration ./pkg/board/ -run TestBoardSuite`):

```
pkg/board/config_integration_test.go:714:21: pc.Effective.Model undefined (type board.BoardConfig has no field or method Model)
pkg/board/config_integration_test.go:731:15: undefined: board.ConfigKeyModel
... [build failed]
```

—the new-surface compile-red class (the pins reference `board.ConfigKeyModel`,
`board.WithSessionModelReader`, `TaskInput/EpicInput.Model`, `Task/Epic.Model`,
`Project.CreatorModelRef`, none of which exist on main). The handlers pin rides the same
class (`board.WithSessionModelReader` is its capture wiring).

GREEN after this PR: `go test -tags integration ./pkg/board/` = **ok (20.8s)** — the full
BoardSuite including the seven new pins; `go test -tags integration ./api/internal/handlers/
-run TestIntegrationBoardCreateProjectCreatorModelRestArm -v` = PASS.

## What landed

- **Migration 000066_board_model_refs** (+ byte-identical helm/migrations mirror): nullable
  `tasks.model_ref`, `epics.model_ref`, `projects.creator_model_ref` (no backfill — pre-feature
  rows resolve through the chain's creator-snapshot level with a NULL snapshot, the §1.1 REST-era
  posture); `board_project_config_overrides`' key CHECK grows `'model'`; USER tier untouched.
  Down: stored `model` rows deleted, CHECK rebuilt without it, columns dropped.
- **pkg/board/model.go (NEW)**: the storage slice only — `ModelRef{ID, Provider}` (the ABI JSON
  shape; `String()` = persisted-selection form, split on the FIRST "/"), `ModelRefMax = 256`,
  `SessionModelReader` + `WithSessionModelReader` (nil-inert Service option), `validateModelRefText`
  (non-empty-when-present, trim-aware, ≤ cap). NO resolution machinery.
- **pkg/board/config.go**: `ConfigKeyModel`; `BoardConfig.Model` / `BoardConfigOverride.Model`
  (*string — nil inherits, set replaces, null rejected by the shared pre-check);
  `ValidateBoardConfigKey`'s model arm (the pure schema guard); `BoardConfigKeys()` + the
  unknown-key hint list gain `model`; decode/rows/ValidateOverride arms; `SetUserBoardConfig`
  REFUSES the key with the exact design wording; `buildBoardConfigView`'s `has()` reports
  project-tier set-ness (the §7.3 `creator_snapshot` source value is the resolution lane's).
- **pkg/board/store.go / rows.go**: `taskColumns/epicColumns/projectColumns` grow the columns;
  `scanTask/scanEpic/scanProject` decode NULL-safe into `Task.Model`, `Epic.Model`,
  `Project.CreatorModelRef` (camelCase `model` for Task/Epic per §2.4's #2047 net-new precedent;
  snake_case `creator_model_ref` in the project row-shape family).
- **pkg/board/service.go**: `CreateProject` is the snapshot's ONE writer — sessioned manager-surface
  actor (`SessionID != "" && WorkspaceID != ""`) over a wired reader captures the reader's answer
  (bare flat stores flat); every other shape stores NULL. `INSERT INTO projects/tasks/epics` grow
  the columns (NULL legal); `UpdateTask`/`UpdateEpic` grow the tri-state arm
  (`model_ref=CASE WHEN $n::text IS NULL THEN model_ref ELSE NULLIF($n::text,'') END` —
  nil untouched, "" clears, value sets; the tags discipline). `TaskInput.Model` /
  `EpicInput.Model` *string with the stored-text guard at create+update.
- **pkg/board/plan.go / wrapup.go**: their `INSERT INTO tasks` sites carry `model_ref` (NULL —
  plan-import and wrap-up stories carry no override of their own).
- **Born-red pins** as listed above (set at create / replace / clear / absent-key-untouched at all
  three levels; the raw-column asserts read the stored fact, not just the wire; the null-shape
  matrix: REST shape, nil seam, cold reader, empty-id answer; the no-drift pin; the smuggle pin;
  the user-tier refusal wording pin).

## Validation record

- `go test -tags integration ./pkg/board/` — ok (Postgres 16.16, all 66 migrations; full BoardSuite).
- `go test -tags integration ./api/internal/handlers/ -run TestIntegrationBoardCreateProjectCreatorModelRestArm` — PASS.
- `go test ./...` (full default suite) — see PR description / CI for the final green.
- `go vet ./pkg/board/... ./api/internal/handlers/...` — clean.
- `golangci-lint run ./pkg/board/... ./api/internal/handlers/...` (v2.13.1, the CI pin) — 0 issues.
- `make repolint` — all checks passed (migration sequence, mirror, CRD drift, worklog numbering).
- gofmt / goimports on touched files — clean.

## Review round 2 (AI reviewer, CHANGES_REQUESTED on 5f9726c64 → fixed in 6d3b5a5fb)

- **Major (capture-site cap discipline)** — accepted: the SessionModelReader's answer is
  user-configurable harness naming; the capture site now rides the SAME
  `validateModelRefText` guard as every other model-ref write (all five sites), storing
  NULL on violation — the honest-absence posture, never a create blocker. Pinned: over-cap
  + whitespace reader arms in `TestCreateProjectCapturesCreatorModel`.
- **Minor (typed nullable binds)** — accepted: `creatorModelRef` / `epicModelRef` /
  `taskModelRef` were untyped `any`; now `*string` locals binding NULL correctly (the
  `in.WrapUpReview *bool` discipline) at service.go's three create sites.
- **CI classification (reviewer-confirmed)**: govulncheck fails on pristine main
  (pre-existing, not this PR); the kind/CRD-skew job died in SETUP on a GitHub 403
  rate-limit (infra flake, checks never ran). A fresh full run started on the fix head.
- Re-pushed (no force-push); PR re-entering review.

## Not in this PR (per design 0077 §8/§11 — the other lanes)

Resolution chain + catalog validation + read-edge decoration (resolution lane); claim/spawn
application (application lane); MCP payload schemas, REST DTOs, OpenAPI, TS SDK, docs (surfaces
lane); end-to-end pins + CHANGELOG (acceptance lane).
