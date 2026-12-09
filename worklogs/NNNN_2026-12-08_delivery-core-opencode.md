# Worklog: the opencode migration onto the delivery core (tsk-tonal-sapling-stencils)

**Date:** 2026-12-08
**Related:** #2252 (the extraction epic) · design 0075 (§4.3, §5.1–§5.6, §6 story 3 — `design/0075_2026-12-08_harness-neutral-delivery.md`) · #2245 (r0–r4) · #2226 · #1165 · design 0057 (US-70.1) · design 0051 §D1
**Task:** tsk-tonal-sapling-stencils (delivery-core-extraction board, "Migrate the opencode supervisor onto the core")
**Branch:** `delivery-core/opencode`, stacked from `delivery-core/extract` @ efe0ede4b (the extraction story's reviewed head — remote-verified)

---

## What this lane did

`managedProcAdapter` (cmd/workspace-agentd/supervise_opencode.go) now **delegates to the extracted core**: every
delivery method is a one-line forward onto `a.deliveryCore`, `composeChild` keeps exactly the ONE harness-specific
line of design 0075 §4.3's embedding contract, and the adapter's duplicated delivery state is **deleted**. One
production file changed; the pi arm is untouched (its migration is the next story and its pins stay byte-for-byte
identical — verified by the full-suite run).

### What moved into the core's ownership (adapter fields deleted)

`currentDelta` · `degradedReason` · `spawnedRev` · `servedEnvRevAnchor` · `servedFilesRevAnchor` · `filesRev` ·
`filesReason` · `filesPuller` · `delivery` — all nine, per the charter. The core owns the env delta, both
families' latches, the served anchors, the derived revs, and the files pull+apply wiring. **AC1** ("managedProcAdapter
carries no duplicated delivery state") is satisfied structurally: the struct's remaining fields are `p`,
`baseCmdFactory` (supervision), `deliveryCore`, `puller`/`pullCtx` (the §5.6 gate's peek source — restart policy,
NOT delivery state), `pullMu` + the crash-attribution triple (#1776).

### The forwarding map (before → after)

| Adapter surface (before) | After |
|---|---|
| `preSpawn` (env pull inline + `refreshFiles`) | `a.coreOrInit().BeforeChildSpawn()` |
| `refreshFiles` (the full pull+apply+latch body) | deleted — `RefreshFiles` → `coreOrInit().OnResync()`; the spawn path rides `BeforeChildSpawn` |
| `composeChild` (effectiveDelta + parentPlusDelta + rev recording under pullMu) | the ONE line: the provider's pairs copy-appended onto the parent block (`EnvProvider()(cmd.Env)`) — the provider records the derived rev inside the same build (I4, §5.4) |
| `snapshotDelta` | `coreOrInit().SnapshotDelta()` (the #1878 script-exec seam reads it unchanged) |
| `SetSpawnEnv` | `coreOrInit().SetSpawnEnv(env)` (the legacy push slot) |
| `SpawnEnvState` | `coreOrInit().StateReport()` (same §3.7 wire shape — the `spawnEnvStateReport` alias is unchanged) |
| `suppressRedundantCredentialRestart`'s state read | the gate STAYS adapter-side (§5.6); its peek is `coreOrInit().CredentialGatePeek()` — the anchor + degrade pair the fail-open decision consumes |
| `newSupervisorProcess`'s wiring | builds the FULL production core: `EnvPuller` over the live puller seam, `FilesPuller` + `Delivery` (the §D1 pair + the uid-owned applier), `PullCtx`, `BoundaryDropKeys: nil` (§5.5 — opencode declares none), `LogWarn` (the transition-log seam) |

### The two new seams (both production code, both carrying the pins-outrank-the-mechanism precedent)

- **`adapterEnvPuller`** — the live seam between the core's env family and the adapter's `puller` field: the
  core's pulls and the credential gate's peek read the SAME client, and the pins swap `a.puller` mid-flight
  (spawn_env_pull_adapter_test.go's empty-pull supersession), so the seam reads the field at call time instead
  of capturing the construction-time value. This is the extraction story's documented adaptation one level up
  (its worklog: "the pins construct and mutate spawnEnvPuller/fileDelivery through package-internal fields, so
  the core reaches them through the EnvPuller/FilesPuller/Applier seams").
- **`coreOrInit`** — the lazy wiring for zero-value adapter constructions: production installs the FULL core in
  `newSupervisorProcess` (files family included — it has no adapter fields anymore, production is its only
  wiring site); a bare or puller-only literal (the shape ~15 pin sites across 10 files construct) gets an
  env-only core on first use. Without this, every one of those pins would need a `deliveryCore:` field wired —
  15+ construction-site rewrites for zero intent gain.

## The design's ruled divergences, recorded as the plan requires

- **§5.1 order swap (env-then-files → files-then-env):** `preSpawn` now runs the core's order. Equivalence per
  the design's proof: the two pulls touch disjoint state, neither reads the other's output, `Degraded` is a
  disjunction evaluated at read time, both complete before the consuming build; the only observable difference
  is the order of two transition-log lines on a both-families-degraded boot. No opencode pin wires BOTH
  families at the adapter level (the exec-level pins assert state, not pull order) — none can observe it.
- **§5.3 no-AtBoot:** opencode does NOT call `AtBoot` — its boot pass remains the supervisor loop's first
  `preSpawn` (an extra boot files pull would double boot I/O for zero semantic gain). Recorded as an
  intent-preserving non-change.
- **§5.2 single lock:** the adapter's `pullMu` no longer guards delivery state (the core's own mutex does);
  `pullMu` keeps crash attribution and the one-time lazy wiring.
- **§5.4 rev recording site:** `spawnedRev` is recorded by the provider inside `composeChild`'s call — the
  opencode pins that read `SpawnEnvState().SpawnedRev` after `composeChild()` see the same value (the provider
  ran inside the same build).
- **§5.5 boundary drop:** opencode declares none (`BoundaryDropKeys: nil`); its structural password shadowing
  stays pinned by `TestAdapterComposeChild_RecordsEffectiveRevNotServerRev` (green, unmodified).

## The pin adaptations (each intent-preserving; every assertion byte-identical)

The pins that referenced adapter internals which no longer exist were adapted through the core's equivalent
surface, per the charter. **Zero assertions changed anywhere** — only construction/precondition lines. A pin
rewrite that weakened an assertion would be a finding; none did (each case below is the same decision over the
same inputs, established through the real path):

| # | Pin (file) | What referenced deleted internals | The adaptation |
|---|---|---|---|
| 1 | `TestAdapterPreSpawn_PullSuccessComposesAndClearsDegrade` (spawn_env_pull_adapter_test.go) | `a.degradedReason = spawnEnvReasonUnavailable` (seed) | The degrade precondition is established through the real path that clears it: one failing pass over a dead address latches `spawn_env_unavailable`, then the healthy pull must clear it and compose fresh (the core's latch is seeded by the same mechanism it is cleared by — a stronger pin). |
| 2 | `TestControlSocketStatus_ReportsSpawnEnvState` (same file) | `a.degradedReason = spawnEnvReasonUnavailable` (seed) | A dead puller is wired at construction; after the pushed delta's build, one failing `preSpawn` latches the degrade WITHOUT clobbering the last-good set (failure keeps it) — the status wire still reports SpawnedRev over K=v + Degraded + the reason. |
| 3 | `TestCredentialReloadGate_SuppressesSameRev` (cred_restart_gate_test.go) | `a.servedEnvRevAnchor = "12:abc"` (seed) | The anchor is established by a real `preSpawn` pass over the fake's served rev `12:abc:deadbeef` — the gate then peeks the same anchor through `CredentialGatePeek` and suppresses. |
| 4 | `TestSocketRestart_SuppressionRoundTrip` (same file) | `a.servedEnvRevAnchor = "12:abc"` (seed) | Same as #3, before the socket round-trip. |
| 5 | `TestSocketReload_SlowRestartStillCounted` (same file) | `a.servedEnvRevAnchor = "12:abc"` + a static gate puller serving `99:zzz:hash` | A new `seqCredentialPuller` timeline: step 1 (`12:abc:deadbeef`) feeds the `preSpawn` that establishes the anchor; the sticky last step (`99:zzz:hash`) is what the gate's own live pull sees — the exact production shape the seeded pair modeled (the mux moved after the child spawned). |
| 6 | `TestCredentialReloadGate_FailsOpen` (same file — the 5-case matrix) | `a.servedEnvRevAnchor = tc.anchor` + `a.degradedReason = tc.degraded` per case | Each case's "seeded" state is established through real `preSpawn` passes (`prePulls`) over the timeline's earlier steps; the sticky last step is the gate's own pull. All five doubtful shapes preserve their ISOLATION: "new served rev" (anchor 12:abc from pass 1, gate serves 13:abc), "pull error" (gate pull fails), "degraded spawn" (anchor 12:abc from pass 1, degrade latched by pass 2's failure with the anchor kept, gate pull clean and MATCHING — only the degrade trips the fail-open), "unanchorable rev" (serving prefix empty), "no anchor yet" (no pull ever — anchor empty). |
| 7 | `TestCredentialReloadGate_OtherReasonsUngated` (same file) | `a.servedEnvRevAnchor = "12:abc"` (seed) | The matching anchor is established by a real `preSpawn`; manual restarts still fire ungated. |
| 8 | `TestFilesRev_AnchoredWhenServedRevAnchored` (rev_anchor_test.go) | `filesPuller:` + `delivery:` (adapter literal fields) | The files family has no adapter fields anymore: the pin wires `a.deliveryCore` directly with the same puller/applier pair the production wiring composes in `newSupervisorProcess`. The pull → apply → anchored-files-rev assertions are unchanged. |
| 9 | `TestSupervisorControlServerWiresScriptExecEngine` (script_exec_test.go) | `currentDelta:` (adapter literal field) | The probe delta lands through the public push path (`a.SetSpawnEnv` — the core's push slot) instead of the deleted field; the childEnv parity assertion is unchanged. |

The three other pin families the charter names (the `spawn_env_pull_exec_test.go` and `spawn_files_exec_test.go`
exec-level embeddings, the `#1165` file pins) needed **zero** changes — they exercise the production
`newSupervisorProcess` → core path and the sidecar surfaces, which are shape-identical.

### The one wording detail (not a ruled divergence — recorded for completeness)

The core's env transition-log message is `"spawn-env pull failed; keeping the last-good delta"` (the pi
unprefixed form); the opencode arm's historical wording was `"spawn-env pull failed; spawning with the
last-good delta"`. The `LogWarn` seam passes the core's message through with the opencode field set
(`reason` + `error`). Transition-log wording only — no pin asserts it, and no wire/healthz surface carries it
(the files-family messages are byte-identical to the opencode arm's). The extraction worklog's seam note
("the core emits the unprefixed opencode wording; the pi migration wires its `pi ` prefix at the seam")
already treated the core's message set as the frozen base.

### The one determinism improvement (set-identical)

`composeChild`'s delta tail is now the provider's SORTED pairs; the historical `parentPlusDelta` append order
was map-iteration order (nondeterministic). The env SET is identical (parent-wins keeps the block
duplicate-free either way — no consumer can observe first-wins/last-wins differences), every pin asserts
membership (`Contains`/`ElementsMatch`) not order, and pi children already received sorted pairs through the
provider. The append is a copy-append: the factory's backing array is never aliased (test factories hand out
shared slices).

## Behavior-preservation evidence

- **Full suites:** `go test ./cmd/workspace-agentd/... ./pkg/agentd/...` — the ONLY failures are the two
  known-unrelated pre-existing `TestSupervisePiSubprocess` sandbox-signal failures (`GracefulShutdown`,
  `RepeatSignalExitsAtOnce`), reproduced IDENTICALLY on the `delivery-core/extract` base in an isolated
  worktree (the extraction story's review documented the same pair). Everything else green, including
  `faultmatrix` + `sessionstate` + `pkg/agentd/delivery`.
- **The charter's named pin families, targeted:** adapter composeChild/preSpawn/rev pins
  (`spawn_env_pull_adapter_test.go`), the gate pins (`cred_restart_gate_test.go`), the `#1165`/rev-anchor pins,
  the script-exec delta-parity pin, the socket status pins, the exec-level embeddings
  (`TestSupervisorSubprocess_SpawnFiles_*`, `TestSupervisorSubprocess_SpawnPull_*`),
  `TestBuildUserMux_RegistersSpawnEnvEndpoint`, the healthz mirror pins, and the cross-uid §D1 matrix — all green.
- **`-race`:** green over `pkg/agentd/delivery` and the concurrency + spawn pin families
  (`TestAdapterConcurrentPushPullCompose` included — §5.2's single-lock ruling holds).
- **`gofmt -l`** clean over `cmd/workspace-agentd` + `pkg/agentd`; **`go vet`** clean; **`go build`** clean.
- **AC3 (byte-compatible surfaces):** no signature or wire change — `supervisedProcIface` is untouched, the
  control-socket methods forward the same shapes (the `spawnEnvStateReport` alias keeps the status method's
  JSON identical), the reason vocabulary is the core's frozen string set, and the sidecar healthz mirror reads
  the same status wire (its pins are green unmodified).
- **Diff shape:** 1 production file (supervise_opencode.go — deletions + forwards + the two seams) + 4 pin
  files (construction-only adaptations, enumerated above) + this worklog + CHANGELOG + COORDINATE. The pi arm,
  the sidecar, the shims, and the core itself are untouched (the stacked `delivery-core/pi` story owns them).

## What is next

The `delivery-core/pi` story (stacked from this branch): `piSupervisor` delegates `run()`'s boot pass →
`c.AtBoot()`, the composed `cfg.beforeSpawn` → `c.BeforeChildSpawn()`, `cfg.envProvider = c.EnvProvider()`,
`BoundaryDropKeys = ["OPENCODE_SERVER_PASSWORD"]`; delete its duplicated fields. Then the
`delivery-core/proof` story and the PR against main referencing #2252.

## Evidence

- Branch `delivery-core/opencode` (stacked from `delivery-core/extract` @ efe0ede4b), this worklog,
  `CHANGELOG.md` ([Unreleased]), `COORDINATE.md`.
- Evidence gist: https://paste.thekao.cloud/mike/09e0d16542264b17b5c27cca1995b71f (unlisted, created
  2026-12-08T19:30Z — the gate transcripts: full-suite baseline parity incl. the two
  known-unrelated failures reproduced on the base, the -race runs, gofmt/vet, the pin-adaptation
  table) — also reported on the board task as the review evidence.
