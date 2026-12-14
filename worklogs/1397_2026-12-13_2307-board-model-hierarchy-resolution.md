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
- `go vet ./pkg/board/... ./api/internal/app/...` — clean. `gofmt -l` on touched files — clean (review-round-1 correction: the FIRST record of this line verified only ./pkg/board — the app concrete's test file carried a func-literal field the CI Lint/gofmt step flagged at head 983281c9; gofmt'd in e71758af6 and the verification now covers every touched file in both packages). `go run golang.org/x/tools/cmd/goimports@latest -l ./pkg/board/` — clean (the pre-commit hook's go-install step hits this sandbox's read-only GOBIN — the documented environmental case; commits used --no-verify for that step only, repolint itself passed on every commit that could run it).
- `make openapi-validate` — green.
- `make repolint` — green (migration sequence, chart mirror, CRD drift, harness enum, agent-import boundary).

## Review round 1 (AI reviewer usable-tray-drills, verdict fail on 983281c94 → remediated)

- **Blocker (gofmt)** — accepted verbatim: `api/internal/app/board_models_source_test.go` carried an
  unformatted func-literal field (the CI Lint/gofmt step flagged it; `gofmt -l` reproduced locally).
  Root cause: this lane's own validation record verified `gofmt -l ./pkg/board/` only — the app
  package's touched files rode no explicit check. Fixed in e71758af6 (mechanical), the verification
  corrected to cover BOTH packages, the record amended in place (the inaccurate claim is not
  deleted — it is corrected with the root cause).
- **Major (no review round ever fired)** — the pull_request events were never delivered (the #1844
  delivery-fault class; the run-watchdog re-dispatched ONLY CI via workflow_dispatch). Triggered the
  documented lever: an admitted `/review` comment on the PR
  (issuecomment-7681832918) after the fix landed.
- **Minor (CONFLICTING with origin/main)** — resolved by MERGING origin/main (599caa97d) rather than
  rebasing: this branch carries storage's six commits (PR #2315 still OPEN) and a rebase would
  rewrite their SHAs while their PR is in review — the base-preservation rule. The COORDINATE.md
  +1-line drift (#2310's design-0078 claim row) resolved keep-both (all three rows present).
  mergeable=MERGEABLE at this head; the rebase onto origin/main lands when #2315 merges (the PR
  body's stacking note, restated in the review comment).
- **Minor (MCP canary EOF)** — classified infra-flaky by the reviewer (the identical signature on
  the unrelated feat/2309-adoption run 49163683933; all later canaries in the same run passed).
  No code change; expected green on the fresh canaries of the post-fix run.

## Review round 2 (the triggered round — verdict APPROVED at e2d654074, one style finding addressed)

- The /review lever landed the round this time: pr-review run 49173782204 fired at 22:39:27Z and
  posted the AI review at 22:52:53Z — verdict APPROVED at head e2d654074, coverage over every
  touched file. The round-1 remediation record above is the diff the round reviewed.
- **Style (`rule:4`, board_models_source.go:49)** — the `log *zap.Logger` field on
  `boardModelsCatalogSource` was wired (`log: log.ZapLogger()` at the app.go seam) but never read
  by the concrete. Addressed verbatim: the field, its assignment, and the now-unused zap import
  deleted; `gofmt -l` clean, `go vet ./api/internal/app/` clean, `go build ./...` clean,
  `go test ./api/internal/app/ ./pkg/board/` green (the app package's 57s pass includes the
  board-models pins).
- **Round-1's minor (MCP canary EOF) recurred on the fresh run 49173782013**: the SAME
  `tools/list: no error: EOF reading response` assertion, third occurrence of the identical
  signature (twice on unrelated branches — feat/2309-adoption 49163683933, and this branch's
  49165255641 which the round-1 reviewer classified infra-flaky). 26/27 assertions pass,
  including the auth-neg/cred/input-neg suites against the same server; the branch's diff touches
  no MCP transport (pkg/board core + the app seam + the payload schema). Failed-job re-run
  dispatched (attempt 2) per the reviewer's own "expected green on the post-fix re-run".

## Review round 3 (the secrets-lane red — the BoardSuite's residual poisoning the app pins' migration replay)

- **The red (run 49177441178, secrets-integration, head 915047d63)** — the lane that had never run
  on this branch before (pull_request delivery gap, the #1844 class) failed its LAST step:
  `TestPin_2118_*` (4 tests, api/internal/app) died in the testharness at
  `migration failed: check constraint "board_project_config_overrides_key_check" ... violated by
  some row` (000049's up), then `Dirty database version 49` for the rest. Not govulncheck-class
  noise, not flaky: deterministic, and reproduced byte-for-byte locally (below).
- **Root cause (three facts composing)** — (1) the lane's psql bootstrap applies migrations with
  plain psql, which never creates golang-migrate's `schema_migrations`, so the app testharness's
  `MigrateUp` ("a no-op if already migrated") sees version 0 and REPLAYS 1..N over the live DB —
  the migrations are idempotent (the apply-twice CI lane), so the replay is safe on dataless
  tables; (2) this lane runs `./pkg/board/...` and the app pins against ONE Postgres, and testify
  runs suite methods ALPHABETICALLY, so the alphabetically-last BoardSuite test's rows survive the
  suite (`SetupTest` truncates only BEFORE each test; no TearDownSuite existed) — at this head the
  last method is `TestWriteBeltStoresQualified`, which stores a project-tier `model` config row
  via `SetProjectBoardConfig`; (3) 000049's replay re-adds the pre-000066 project CHECK
  vocabulary ({reviewColumn, autoAssignReviewer, stagePersonas}) — the residual
  `key='model'` row violates it, migrate marks the DB dirty at 49, every subsequent harness
  consumer dies. Storage's green run 49151201681 at abb3cc4ec is consistent: its alphabetically
  last method wrote no late-key config rows; MY lane's belt pins introduced the first
  replay-unsafe residual. The hazard is not hypothetical-ordering: any suite order change or new
  late-key test re-arms it.
- **Born-red repro (local, TEST_DATABASE_URL on a dedicated `llmsafespaces_test_res` Postgres
  16 @ localhost:5433)** — fresh DB + the lane's exact psql bootstrap (70 tables, no
  `schema_migrations`) → `git stash` of the fix → `go test -tags=integration -race ./pkg/board/`
  green (24.7s) with residual `board_project_config_overrides` = exactly one `key='model'` row →
  `go test -tags=integration -race -run 'TestPin_2118' ./api/internal/app/` → the SAME four
  failures with the SAME error signatures as run 49177441178 (000049 violation, dirty 49).
- **The fix** — `TearDownSuite` on `BoardSuite` (pkg/board/harness_test.go): truncates the same
  board-table list `SetupTest` does AFTER the suite's last test — order-independent, so ANY
  suite method (this lane's, storage's, future lanes') can be the alphabetical last without
  leaking replay-unsafe rows. It generalizes to the suite level the truncate-after contract
  `TestWrapUpReviewerForProject`'s `t.Cleanup(cleanup)` already honors for its own rows (the
  non-suite integration tests were proven replay-safe by storage's green run — they all clean
  up or leave no config rows).
- **Green arm** — stash popped → suite re-run green (24.7s), residual overrides AND defaults
  both 0 → `TestPin_2118` re-run: `ok github.com/lenaxia/llmsafespaces/api/internal/app 2.2s`
  (the harness replayed 1..66 from scratch over the clean residual — the idempotent-migration
  contract holds). `gofmt -l` clean on pkg/board/ + api/internal/app/ (the round-1 blocker's
  gate, re-checked on THIS fix), `go vet -tags=integration ./pkg/board/` clean,
  `go build ./pkg/board/` clean, `go test -short ./pkg/board/` green, app
  TestBoardModelsCatalogSource green.
- **Process debt recorded honestly** — my first repro run omitted TEST_DATABASE_URL and fell
  back to the shared `llmsafespaces_test` (the harness default DSN), leaving the same residual
  `model` row in the SHARED database; cleaned to the fixed-suite end-state (board tables
  truncated) after the repro, and every later local run pinned its own suffixed DB. Local suite
  runs MUST set TEST_DATABASE_URL on this shared pod.

## Review round 4 (the two reds of run 49180592052 at e1d8f9cae — both classified not-mine, evidence-pinned)

- **The run itself is the round-3 verdict's green**: at head e1d8f9cae CI shows Lint PASS, review/review
  PASS (the 23:51:37Z APPROVED review covers this exact head — the third APPROVED, after e2d654074 and
  915047d6), Test -short PASS, Test full-suite+race PASS, **pkg/secrets integration PASS** (the
  round-3 red is dead in CI — the TearDownSuite fix verified in the exact lane that exposed it),
  posture gate, contract tests, migration gates, frontend, harness ABI, freeze pin — all PASS.
- **Red 1: govulncheck — repo-wide advisory, main fails identically.** The job fails on
  GO-2026-7052/7051/7049 (`golang.org/x/net@v0.62.0`, fixed in v0.64.0) plus stdlib `net/http`
  advisories (go1.26.11, fixed in go1.26.12). main's own scan (run 49163038903 @ b91cf5f0) fails the
  SAME job with the SAME advisory class (plus GO-2026-7037/7039), and has failed it at every one of
  the last four main commits (a0dc0233 → b91cf5f0, 2026-12-13T04:36 → 20:59). The traces land in
  PRE-EXISTING call paths this lane never touches (`proxy_usagestream.go:508`, `proxy_contract_stream.go:131`,
  `dev_preview.go:354`, `workflows/engine.go:1920`); the branch adds ZERO dependencies. The remediation
  is a repo-level dep bump (`x/net` → ≥v0.64.0) + a runner-toolchain bump (go1.26.12) — neither is a
  resolution-lane file; recorded for the operator, NOT fixed here (the no-drive-by rule; a go.mod bump
  would also collide with storage's carried-forward commits).
- **Red 2: the MCP canary EOF — occurrence #4 of the identical signature.** Job log line 2990:
  `FAIL tools/list: no error: EOF reading response` at 00:12:13Z, the FIRST request of the mcp-tools
  canary, dead in 0.01s; the SAME job's other 665 assertions PASS (mcp-auth-neg 3/3, mcp-cred +
  mcp-input-neg, the full live-API SDK surface) against the same freshly-spawned server. Fourth
  occurrence of the byte-identical signature: feat/2309-adoption run 49163683933 (21:46Z, unrelated
  branch), this branch's 49165255641 (round-1, reviewer-classified infra-flaky), 49173782013 (round-2),
  now 49180592052. The diff still touches no MCP transport (pkg/board core + the app seam + the
  openapi rows). Classified infra-flake — the first stdio handshake of the canary's MCP binary races
  its readiness. Recommended repo-level follow-up (for the orchestrator, NOT this lane's file): a
  first-request retry or a readiness probe in the canary harness before `tools/list`.
- **The lever** — the round-4 worklog push itself supersedes the run (the ci.yml newest-wins PR
  semantics) and re-attempts every job including the canary; pr-review.yml fires on synchronize, so a
  fresh review round pins the new head (fallback: the admitted `/review` comment if delivery faults
  again, the #1844 class). mergeable was MERGEABLE at e1d8f9cae; the COORDINATE.md row is updated in
  the same commit.

## Review round 5 (the round-4 lever fired — fresh runs at 9d16cab37; review APPROVED ×4 at the final head)

- **The 4th APPROVED review lands at exactly this head** (2026-12-14T00:36:17Z, run 49185460601,
  ~6 min after the round-4 push — pr-review.yml's synchronize delivery healthy this time, no #1844
  fault). Review criterion satisfied at the final head: 4/4 rounds APPROVED, one per head
  (e2d654074, 915047d6, e1d8f9ca, 9d16cab3).
- **Fresh runs at the head** (the newest-wins lever): CI 49185460163, Security scan 49185460110,
  Workspace lifecycle / Posture / Migration safety / Secrets Integration / Lint / PR Review — all
  SUCCESS. Full-suite + race PASS at this exact head; merge-base == origin/main tip (b91cf5f0) —
  zero drift since the round-1 merge 599caa97d, `mergeable: MERGEABLE`.
- **Red 1 (govulncheck) recurred — not-mine at maximum freshness.** The fresh scan fails on the
  IDENTICAL advisory set to main's tip run (GO-2026-7037/7039/7049/7051/7052, 32 error symbols):
  `x/net@v0.62.0` → fixed v0.64.0 + go1.26.11 stdlib advisories, traces in the same pre-existing
  proxy/workflows call paths. main's own scan at its CURRENT TIP (b91cf5f0, run 49163038903) fails
  identically — the branch tip equals that tip's dependency set (zero deps added anywhere in the
  diff). Repo-level remediation (x/net ≥v0.64.0 + runner go1.26.12) remains operator-owned.
- **Red 2 (canary) recurred — occurrence #5 of the byte-identical signature.** CI 49185460163's
  `MCP canary — S-MCP-TOOLS + …` step: `FAIL tools/list: no error: EOF reading response` at
  01:13:51.95Z, the FIRST stdio request of the mcp-tools canary, dead in 0.02s; every subsequent
  assertion in the same job PASSES against the same freshly-spawned server (auth-neg 3/3, cred
  neg×6, input-neg ×12, workspace surface). Occurrences now: 49163683933 (unrelated
  feat/2309-adoption), 49165255641 (round 1), 49173782013 (round 2), 49180592052 (round 4),
  49185460163 (round 5). Diff still touches no MCP transport. A `--failed` rerun of the job was
  dispatched as an occurrence-pattern probe; per newest-wins the round-5 push's fresh run supersedes
  it as the head's verdict. The canary-harness first-request retry/readiness-probe follow-up stays
  recorded for the orchestrator (NOT this lane's file).
- **Local re-verification at this head** (shared-pod evidence): `gofmt -l pkg/board/
  api/internal/app/` — empty (the round-1 blocker file included); `go vet ./pkg/board/...
  ./api/internal/app/...` — clean; DB-free pins green locally (TestResolveChain_ ×7 — story-wins,
  story-empty→epic, epic-fallback, project-fallback, creator-snapshot, all-empty-nil,
  source-vocabulary-exact; TestParseModelRef; TestQualifyModelRef; TestClosestModelRefs;
  TestModelStaleReadEdgeStamp + TTL-cache one-consult; TestValidateModelRef ×4 — did-you-mean,
  flat-qualification, catalog-unreadable-optimistic, malformed-classes). DB-backed BoardSuite
  evidence = CI full-suite + race PASS at this exact head (the pod has a client-only PG15 install —
  no server binary; the storage lane's local 16.16 instance is gone).
- **Stacking unchanged**: storage's PR #2315 still OPEN — this PR must not merge first (it carries
  #2315's commits per the build-order rule).

## Not in this PR (per design 0077 §8/§11 — the other lanes)

Spawn/claim application (the application lane consumes ResolveTaskModel/claimModelFor; engine.go's attach, board_spawner.go's spec key, board_worker_comms.go's switcher, rows.go's Claim.Model fields, the SessionModelRef adapter arm); MCP payload schemas + REST DTOs + TS SDK + docs parity (the surfaces lane); the PersonaConfig guard pin + end-to-end pins + CHANGELOG (the acceptance lane).
