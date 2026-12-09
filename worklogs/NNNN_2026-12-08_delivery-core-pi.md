# Worklog: the pi migration onto the delivery core (tsk-granite-cipher-hovers)

**Date:** 2026-12-08
**Related:** #2252 (the extraction epic) · design 0075 (§4.3, §5.1–§5.5, §6 story 4 — `design/0075_2026-12-08_harness-neutral-delivery.md`) · #2245 (r0–r4) · #2226 · #1165 · design 0057 (US-70.1) · design 0051 §D1
**Task:** tsk-granite-cipher-hovers (delivery-core-extraction board, "Migrate the pi supervisor onto the core")
**Branch:** `delivery-core/pi`, stacked from `delivery-core/opencode` @ 791590cec (the opencode migration's reviewed head — remote-verified; single tree, serial stories)

---

## What this lane did

`piSupervisor` (cmd/workspace-agentd/pi_supervisor.go) now **delegates to the extracted core**: the
beforeSpawn composition became the core's hook, `cfg.envProvider` routes through the core's provider,
`piSupervisorProc` forwards to the core, and the twelve duplicated delivery fields are **deleted** —
the core owns the state. Both harness arms ride ONE state machine; the extraction epic's last
supervisor-side duplication is gone (the opencode arm migrated one story down, byte-identical pattern).

### What moved into the core's ownership (piSupervisor fields deleted)

`filesPuller` · `delivery` · `envPuller` · `envDelta` · `envRev` · `envReason` · `envAnchor` · `filesMu` ·
`envMu` · `filesRev` · `filesReason` · `servedFilesRevAnchor` — all twelve, per the charter. **AC1**
("piSupervisor carries no duplicated delivery state") is satisfied structurally: the struct's remaining
delivery-adjacent fields are `deliveryCore` (the embedding), `pullCtx` (the lifetime bound — NOT state;
it feeds the core's `Config.PullCtx` and the lazy zero-value wiring, exactly the opencode adapter's
kept-`pullCtx` shape one story down), and `coreMu` (guards the ONE-TIME lazy core wiring, not delivery
state — the state is the core's own mutex's, §5.2's single-lock ruling; pi's historical `envMu`/`filesMu`
pair is deleted with the state it guarded, and no code path ever nested the two).

### The forwarding map (before → after)

| piSupervisor surface (before) | After |
|---|---|
| `refreshFiles` (the full pull+apply+latch+log body) | deleted — `run()`'s boot pass is `coreOrInit().AtBoot()` (§5.3's ruling: pi calls it; opencode does not — its boot pass is the loop's first `BeforeChildSpawn`); the socket's `RefreshFiles` is `coreOrInit().OnResync()` |
| `refreshEnv` (the pull+fold+latch body) | deleted — the spawn path rides `BeforeChildSpawn` (files then env, the #2226 ordering UNCHANGED — pi's historical composed-hook order was already the core's §5.1 ruling, so this arm has NO order swap to record, unlike opencode's) |
| `currentSpawnEnvFor` (effectiveDelta + the r4 password drop + rev recording) | deleted — `cfg.envProvider = core.EnvProvider()`: parent env in, effective pairs out; the provider owns the derived-rev recording (I4, §5.4 — it was already inside the provider in the pi arm, the site the core generalized) and the `BoundaryDropKeys` drop (§5.5) |
| `setSpawnEnv` (the push slot) | deleted — `piSupervisorProc.SetSpawnEnv` → `coreOrInit().SetSpawnEnv(env)` |
| `SpawnEnvState` (envMu+filesMu sequential read, the disjunction) | `coreOrInit().StateReport()` over the unchanged §3.7 wire shape (the `spawnEnvStateReport` alias is untouched — byte-compatible socket + healthz) |
| `RefreshFiles` | `coreOrInit().OnResync()` |
| the composed `cfg.beforeSpawn = func() { sup.refreshFiles(); sup.refreshEnv() }` | `sup.deliveryCore.BeforeChildSpawn` — the core's hook, files-then-env preserved |
| the puller/applier wiring in `newPiSupervisorFromEnv` | the FULL production core: `EnvPuller` + `FilesPuller` (the §D1 pair, same address/credential), `Delivery: fileDeliveryFromEnv()` (the uid-owned applier), `PullCtx: ctx`, `BoundaryDropKeys: ["OPENCODE_SERVER_PASSWORD"]` (§5.5 — pi's declaration; opencode declares none), and the `LogWarn` transition-log seam |
| `piChildCmd`'s provider call + per-pair filter | UNCHANGED — the ONE harness-specific line of §4.3 (where the provider's pairs land in the child exec); its doc comments now describe the embedding |

### The two new seams (both precedented one story down)

- **the `LogWarn` closure** — the core's frozen message set rendered through the supervisor's own
  logger (`sup.log`, the `pi_supervisor` component field) with pi's historical `"pi "` prefix: every
  transition-log line is byte-identical to the pre-migration arm's. Reason-change-only, never the
  steady state — the core owns that contract; the seam only renders.
- **`coreOrInit`** — the lazy wiring for the zero-value constructions the bridge/policy pin suites
  build (~13 sites across 5 files: mcp_seam, pi_bridge_×3, sessionstate, turn_resume — none of them
  touch the delivery surface): a bare literal gets BOTH families disabled, the historical nil-puller
  semantics (a refresh no-ops; the provider renders nothing, never an invented set). Production and
  the pin families install their core at construction, so the lazy path is the belt, never the road —
  the opencode arm's `coreOrInit`, applied to the pi shape.

## The design's ruled equivalences, recorded as the plan requires

- **§5.1 order: NO divergence for pi.** pi's historical composed hook ran files then env — the core's
  exact ruling. Zero observable difference, the one arm of the epic with nothing to record here.
- **§5.2 single lock:** pi's `envMu`/`filesMu` pair is deleted with the state; the core's single mutex
  owns the machine (both disciplines serialize all writers; readers snapshot; no path ever nested the
  two; `SpawnEnvState`'s historical sequential read is the core's one-shot `StateReport`). `coreMu`
  guards only the one-time lazy wiring — it is never held across a pull.
- **§5.3 boot shape PRESERVED:** `run()` calls `coreOrInit().AtBoot()` — the boot FILES pass before any
  boot-attach child and before the socket can report state, no boot env pass (the #2245 r1 docs-truth:
  env applies at child builds only). Pi keeps its distinct boot shape; opencode's no-AtBoot was the
  opencode story's recorded non-change.
- **§5.4 rev-recording site: NO divergence for pi.** The historical arm recorded `envRev` inside the
  provider; the core does the same — the site the design generalized FROM.
- **§5.5 boundary drop:** pi's `delete(effective, "OPENCODE_SERVER_PASSWORD")` became the
  `BoundaryDropKeys: ["OPENCODE_SERVER_PASSWORD"]` declaration (the `supervisorCredentialEnv` const) —
  the r4 contract unchanged: dropped from delivery AND from the derived rev, before the rev
  computation; `piChildCmd`'s per-pair filter stays as the belt-and-suspenders mirror.
- **The pull-ctx binding (one construction-order note):** the historical `sup.pullCtx = rootCtx`
  assignment (post-construction, "before the socket serves") became the constructor parameter —
  `newPiSupervisorFromEnv(ctx, log)` — so the core is BORN wired to the lifetime context
  (`runSupervisePiCommand` creates `rootCtx` before constructing the supervisor, the opencode arm's
  `newSupervisorProcess(rootCtx)` shape). No pulls happen in the old assignment window, and the
  socket-binding race the old comment guarded is now impossible by construction.

## The pin adaptations (each intent-preserving; every assertion byte-identical)

The pin families referenced supervisor internals that no longer exist (the puller/delivery fields, the
private refresh methods, the private push/provider methods). They were adapted through the core's
equivalent public surface, per the design's §7 pin rule ("a pin references only the core's public API,
a one-line shim, the harness's one line, or a surface that never moves"). **Zero assertion
value-changes anywhere** — only construction/precondition/call lines, each documented in place with a
`(design 0075 §4.3 adaptation, intent-preserving)` note and enumerated here:

| # | Pin (file) | What referenced deleted internals | The adaptation |
|---|---|---|---|
| 1 | `newPiSupervisorWithFiles` (pi_spawn_files_2226_test.go helper) | `filesPuller:`/`delivery:`/`pullCtx:` literal fields | The helper wires `sup.deliveryCore` directly with the SAME puller/applier pair the production wiring composes (`rev_anchor_test.go`'s files-pin precedent, one story down). |
| 2 | `TestPiRefreshFiles_DeliversSSHKeyAndGitCredentials` | `sup.refreshFiles()` | The pass rides `sup.deliveryCore.BeforeChildSpawn()` — the child-build hook (the env family is unwired in this pin, so the hook IS the files pull); the socket role is already driven by `proc.RefreshFiles()` in the same pin. The three historical call roles (boot/child-build/socket) are the core's `AtBoot`/`BeforeChildSpawn`/`OnResync` — named in the adapted comment. |
| 3 | `TestPiRefreshFiles_RevocationHealsThroughTheSymlink` | `sup.refreshFiles()` + the mid-flight `sup.filesPuller = p2` swap | The pass rides `BeforeChildSpawn`; the swap became a SCRIPTED SERVING TIMELINE: ONE puller, the mux's manifest+rev RESTAGE between passes (`scriptedSpawnFiles`/`serveSpawnFilesScripted`) — the exact production shape the swap modeled (the platform re-staged the manifest; a puller swap was the pre-core stand-in). Revocation/ledger/user-owned-file assertions unchanged. |
| 4 | `TestPiRefreshFiles_ReportsTypedDegradeNotSilentEmpty` / `TestPiRefreshFiles_NoCredentialIsTypedNotSilent` | helper fields only | No pin-body change (helper adaptation #1 covers them) — the dead-mux/no-credential typed-degrade assertions run unchanged through `proc.RefreshFiles()`. |
| 5 | `TestNewPiSupervisorFromEnv_WiresFileDelivery` | `require.NotNil(sup.filesPuller)` + `require.NotNil(sup.delivery.roots)` + `newPiSupervisorFromEnv(log)` | The construction call gains the ctx param; the two field assertions became the embedding assertion `require.NotNil(sup.deliveryCore)` (the files family's liveness is proven by the pin's own typed-degrade pass — an unwired family would no-op and report healthy; the roots-from-env resolution stays pinned by spawn_files_apply_test.go's from-env family). The `beforeSpawn` NotNil and the degrade assertions are unchanged. |
| 6 | `newPiSupervisorWithEnv` (pi_spawn_env_2245_test.go helper) | `envPuller:`/`pullCtx:` fields + `sup.cfg.envProvider = sup.currentSpawnEnvFor` | The helper wires the core directly (env family + pi's `BoundaryDropKeys` declaration — the production Config shape); `envProvider` is `core.EnvProvider()`. |
| 7 | `TestPiRefreshEnv_AppliesDeltaToChildEnv` / `TestPiRefreshEnv_FailureKeepsLastGoodAndDegrades` / `TestPiRefreshEnv_SkewedServedRevNotTrusted` | `sup.refreshEnv()` (5 sites) | Each pass rides `sup.deliveryCore.BeforeChildSpawn()` — the exact hook production wires as `cfg.beforeSpawn` (the files family is unwired in these pins, so the hook IS the env pull; the core exposes no single-family env pass — the every-child-build hook is the only env refresh path in the embedding). |
| 8 | `TestPiRefreshEnv_EmptyDeltaIsRevocation` | the mid-flight `sup.envPuller = newSpawnEnvPuller(srv2…)` swap + `sup.refreshEnv()` | The swap became the scripted timeline (`scriptedSpawnEnv`/`serveSpawnEnvScripted` — one puller, the served delta+rev restages: `{"GH_TOKEN":…}` @ `39:a` → `{}` @ `40:manifest:claim`); the passes ride `BeforeChildSpawn`. The revocation + derived-empty-rev (r3/I12) assertions are unchanged. |
| 9 | `TestPiChildCmd_ParentWinsOnDeltaConflict` / `TestPiRefreshEnv_PasswordKeyExcludedFromDerivedRev` | `sup.setSpawnEnv(…)` | The push lands through the core's public push slot: `sup.deliveryCore.SetSpawnEnv(…)` — the same slot `piSupervisorProc.SetSpawnEnv` forwards to. Parent-wins and the r4 rev-exclusion assertions unchanged (the helper's `BoundaryDropKeys` declaration is what makes the r4 pin's rev arithmetic hold — the production declaration, not a pin-local copy). |
| 10 | `TestNewPiSupervisorFromEnv_WiresEnvDelivery` | `require.NotNil(sup.envPuller)` + the constructor call | The ctx-param call + the embedding assertion `require.NotNil(sup.deliveryCore)`; the `envProvider` NotNil and the typed-degrade pass (the wiring proof) are unchanged. |
| 11 | `TestPiChildSpawn_RunsEnvRefreshEveryGeneration` | `envPuller:`/`pullCtx:` literal + `sup.cfg.envProvider = sup.currentSpawnEnvFor` + `sup.cfg.beforeSpawn = func() { sup.refreshEnv() }` + 2× `sup.currentSpawnEnvFor(nil)` | The pin wires the core directly (env family + boundary declaration); `cfg.envProvider = core.EnvProvider()`; **the composed closure became the core's hook itself: `cfg.beforeSpawn = sup.deliveryCore.BeforeChildSpawn`** (the embedding contract, verbatim); the two live-delta probes are `sup.deliveryCore.EnvProvider()(nil)`. The generations/pulls counter assertions are unchanged. |
| 12 | `pi_supervisor_test.go` (3 construction sites, NOT a protected family) | `newPiSupervisorFromEnv(log)` | Mechanical ctx-param addition (`context.Background()`) — construction-line only, zero assertion changes, documented in place. |

**Pins untouched (verified by the diff):** `TestPiRefreshFiles_NoCredentialIsTypedNotSilent`'s body,
`TestPiChildSpawn_RunsBeforeSpawnHookEveryGeneration` (no supervisor involved — the beforeSpawn hook
contract pins pi_rpc.go, unchanged), `TestPiChildCmd_DropsBridgePasswordFromProvider` (the static
harness-line pin), `TestPiSupervisor_SetSpawnEnvStores` (pure socket-push path), and the pin-file header
narratives. The `Restart`/`State`/`HarnessStatus` policy surfaces are untouched.

### The one shim deletion (the shims' own documented arc)

`delivery_shims.go`'s header says the migration stories delete the shims as the supervisors delegate:
piSupervisor was `pullAndApplySpawnFiles`' last production caller, so that forward and its
`spawnFilesOutcome` alias are deleted this story (the file-family pins call the core's chain through
their own wiring; `rev_anchor_test.go`'s files pin already used the core's `PullAndApplyFiles`). Every
other shim keeps its pin-family referents.

## Behavior-preservation evidence

- **Full suites:** `go test ./cmd/workspace-agentd/... ./pkg/agentd/...` on the branch — the ONLY
  failures are the two known-unrelated pre-existing `TestSupervisePiSubprocess` sandbox-signal failures
  (`GracefulShutdown`, `RepeatSignalExitsAtOnce`, 60s each), reproduced IDENTICALLY on the
  `delivery-core/opencode` base @ 791590cec in an isolated worktree (/tmp/base-verify). A first full
  run showed two additional one-off failures (`TestMCPSessionDeleteBulk_SelfGuardItemIsolation`,
  `TestSupervisorSubprocess_SpawnPull_RecoveryAndLastGood`) — both pass in isolation on the branch AND
  on re-run under the same full-suite conditions, and neither touches any file this story modified
  (the opencode embedding is untouched); classified as load flakes (the suite runs 565s of parallel
  subprocess timing tests). The re-run's failure set matches the base exactly.
- **The charter's named pin families, targeted:** every #2226 pin (`pi_spawn_files_2226_test.go`, all
  six) and every #2245 r0–r4 pin (`pi_spawn_env_2245_test.go`, all ten) green in one
  `-run` battery; the families also green under `-race`.
- **`-race`:** green over `pkg/agentd/delivery` and the pi spawn/env/files/concurrency pin battery
  (`TestPiRefresh*`, `TestPiChildSpawn*`, `TestPiSupervisor*`, `TestNewPiSupervisor*`,
  `TestPiChildCmd*`, `TestSupervisorSubprocess_SpawnFiles*`, `TestAdapterConcurrentPushPullCompose`) —
  §5.2's single-lock ruling holds for the pi arm's interleavings.
- **`gofmt -l`** clean over `cmd/workspace-agentd` + `pkg/agentd/delivery`; **`go vet`** clean;
  **`go build`** clean.
- **AC3 (byte-compatible surfaces):** no signature or wire change — `supervisedProcIface` untouched,
  `piSupervisorProc.SpawnEnvState` returns the `spawnEnvStateReport` alias (the frozen §3.7 status
  shape), `RefreshFiles` returns the same `(filesRev, filesReason)` pair, the reason vocabulary is the
  core's frozen string set, and the sidecar healthz mirror reads the same status wire (its pins are
  green unmodified). The control socket, the bridge, and the sidecar are untouched.
- **Diff shape:** 1 production file reworked (pi_supervisor.go — deletions + the embedding + the two
  seams) + 2 doc-comment files (pi_rpc.go, pi_policy.go — the spawn-config embedding descriptions) +
  1 shim deletion (delivery_shims.go) + 3 pin files (construction-only adaptations, enumerated above)
  + this worklog + CHANGELOG + COORDINATE. The opencode arm, the sidecar, the core package, and the
  remaining shims are untouched.

## What is next

The `delivery-core/proof` story (stacked from this branch): the third-harness consumer in the core's
own tests — embeds the core, implements ONLY the one line, asserts end-to-end against the fake sidecar
mux (the regression that would have caught both #2226 and #2245 before they shipped). Then the PR
against main referencing #2252, iterating with the AI reviewer.

## Evidence

- Branch `delivery-core/pi` (stacked from `delivery-core/opencode` @ 791590cec), this worklog,
  `CHANGELOG.md` ([Unreleased]), `COORDINATE.md`.
- Evidence gist: https://paste.thekao.cloud/mike/26f58ef9c46b4f49a6f1e6d66f93f7c7
  (unlisted, created 2026-12-08T20:54Z — the gate transcripts: full-suite baseline parity on the base
  worktree, the -race batteries, gofmt/vet, the pin-adaptation table, the flake dispositions) — also
  reported on the board task as the review evidence.
