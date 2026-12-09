# Worklog: the delivery-core extraction — pkg/agentd/delivery (tsk-atomic-leopard-mines)

**Date:** 2026-12-08
**Related:** #2252 (the extraction epic) · design 0075 (the spec — `design/0075_2026-12-08_harness-neutral-delivery.md`, gist `https://paste.thekao.cloud/mike/9f6d924a779e419f862a3ad380441786`) · #2245 (r0–r4) · #2226 · #1165 · design 0057 (US-70.1) · design 0051 §D1
**Task:** tsk-atomic-leopard-mines (delivery-core-extraction board, "Extract the uid-1000 delivery core (behavior byte-identical)")
**Branch:** `delivery-core/extract`, stacked from `delivery-core/design` @ 232e78525 (the design gate's approved head)

---

## What this lane did

Created **`pkg/agentd/delivery`** — the harness-neutral secret-delivery core per design 0075 §4 — and moved the shared machinery into it, landing one-line forwarding shims in `cmd/workspace-agentd` so every existing pin family compiles and runs **byte-for-byte untouched**. The supervisors still own their own wiring (their state fields, hooks, and call sites are unchanged — migration is the next stories); the component lands with its own unit pins exercising the embedding contract directly.

### What moved (cmd → pkg/agentd/delivery), each a verbatim rename:

| Symbol (cmd name) | delivery name | Site |
|---|---|---|
| `spawnEnvResponse` / `spawnFilesResponse` / `spawnFileEntry` (wire shapes, exported fields) | `EnvResponse` / `FilesResponse` / `FileEntry` | `delivery.go` — type aliases in cmd keep the names |
| `spawnEnvStateReport` (the status report) | `StateReport` | `delivery.go` — alias keeps the name |
| `spawnEnvReason*` (4) + `spawnFilesReason*` (5) consts | `ReasonEnv*` / `ReasonFiles*` | `delivery.go` — string values frozen (wire vocabulary) |
| `errBadDeliveryPath` sentinel | `ErrBadDeliveryPath` | `delivery.go` — ONE instance across the seam (`var errBadDeliveryPath = delivery.ErrBadDeliveryPath` in cmd; `errors.Is` identity preserved for the pins) |
| `spawnEnvPullBound`/`Attempt`/`RetryGap` + the 4 env-var consts | `PullBound`/`PullAttempt`/`PullRetryGap` + `Pull*EnvVar`/`CredentialEnvVar` | `pull.go` |
| `spawnEnvPullAddr`, `supervisorSpawnCredential` (the §D1 seam) | `SpawnEnvPullAddr`, `SupervisorSpawnCredential` | `pull.go` |
| `spawnPullBudgets` (fail-open budget resolution) | `PullBudgets` | `pull.go` |
| `spawnDeltaRev`, `spawnFilesRev` | `SpawnDeltaRev`, `SpawnFilesRev` | `rev.go` |
| `anchoredSpawnRev`, `anchoredPrefix` | `AnchoredSpawnRev`, `AnchoredPrefix` | `rev.go` |
| `effectiveDelta`, `parentPlusDelta` (parent-wins merge) | `EffectiveDelta`, `ParentPlusDelta` | `merge.go` |
| `spawnFilesOutcome` (exported fields now) + `pullAndApplySpawnFiles` (the one-pass files chain) | `FilesOutcome` + `PullAndApplyFiles` | `files.go` |
| the state machine (pi's `refreshEnv`/`currentSpawnEnvFor`/`setSpawnEnv` + OC's `preSpawn` env half + both `refreshFiles` latch bodies + the report) | `Core` with `AtBoot`/`BeforeChildSpawn`/`OnResync`/`EnvProvider`/`SetSpawnEnv`/`StateReport`/`SnapshotDelta`/`CredentialGatePeek` | `core.go` |

### What deliberately did NOT move (single implementations, sidecar-side or pinned by unexported access — see the divergence below):

- the concrete puller client (`spawnEnvPuller` struct, `newSpawnEnvPuller`/`newSpawnFilesPuller`, `pullBounded`/`pullFilesBounded`) and the concrete applier (`fileDelivery` struct, `apply`, ledger, roots, `fileDeliveryFromEnv`, `atomicWriteAny`) — **the pins construct and mutate these through package-internal fields** (`p.bound = …`, `fileDelivery{roots: …}`, `d.apply(…)`), so their definitions stay in package main;
- the sidecar endpoints (`spawnEnvHandler`, `spawnFilesHandler`, `loadStagedFiles`, `stagingDirPath`), the anchor FILE machinery (`revAnchor` read/write/remove, `setRevAnchorAfterApply`) — design 0075 §2: single implementations, no duplication to extract;
- the supervisors' own wiring (all of it — this story).

## The finding: design §4.1's type-alias mechanism cannot hold for the two concrete types

Design 0075 §4.1 says cmd keeps "the `spawnEnvPuller`/`fileDelivery` types as aliases". A Go type alias to a struct defined in another package does NOT re-export its unexported fields: the pin families set `p.bound`, `p.attempt`, `p.retryGap` on `*spawnEnvPuller` (spawn_env_pull_test.go:141–144, pi_spawn_files_2226_test.go:127–128, spawn_env_pull_adapter_test.go:36–37, rev_anchor_test.go:235–236, …) and construct `fileDelivery{roots: …, ledgerPath: …, sshDir: …}` (spawn_files_apply_test.go:25, pi_spawn_files_2226_test.go:98, cross_uid_boot_matrix_test.go:133, ssh_belt_delivery_test.go:55, rev_anchor_test.go:293) — cross-package unexported field access is a compile error, whatever the alias. **The pins-stay-green-unmodified constraint outranks the mechanism**, so the extraction adapts it mechanically:

- the two concrete struct definitions stay in package main (they are the *harness-side* concrete client/applier);
- the core reaches them through three narrow exported seams — `EnvPuller`/`FilesPuller`/`Applier` interfaces — which `*spawnEnvPuller` and `fileDelivery` satisfy via **one-line exported method forwards** added in `delivery_shims.go` (`PullBounded`, `PullFilesBounded`, `Apply`) calling the existing unexported methods. This is the same one-line-forwarding mechanism §4.1 prescribed, applied to methods instead of type aliases. **Consequence for the next stories:** `Config{EnvPuller: p, FilesPuller: p, Delivery: d}` composes from the existing constructors unchanged; the design's `Config` field types `*Puller`/`FileDelivery` are realized as the interface seams (`EnvPuller`/`FilesPuller`/`Applier` — nil disables the family, exactly the design's zero-value contract).
- likewise the design's `PullersFromEnv()`/`FileDeliveryFromEnv()` delivery constructors cannot exist in the package (they construct cmd-side concrete types). The extracted *construction wiring* is the §D1 pair itself — `SpawnEnvPullAddr()` + `SupervisorSpawnCredential()` — which the cmd constructors now call through the shims; the per-harness construction call sites (`newSpawnFilesPuller(spawnEnvPullAddr(), supervisorSpawnCredential())`) are the supervisors' own wiring this story, per the plan.

**No pin was touched to accommodate any of this** — `git status` on the branch shows zero modified `*_test.go` files; the diff is 7 production files (pure deletions of moved code + 2 five-token field renames) + `delivery_shims.go` + the new package.

### The one production-code touch beyond deletions

`spawnFilesOutcome` moved as `delivery.FilesOutcome` with exported fields (`Rev`/`Anchor`/`Reason`/`Err`/`ApplyFailed`), so the two supervisors' `refreshFiles` bodies read `out.Rev`/`out.Anchor`/… instead of `out.rev`/`out.anchor`/… — the mechanical consequence of the move (no pin references the type; behavior byte-identical: the bodies are otherwise unchanged, and the chain behind them is a rename-only move, machine-verified — see Evidence).

## The core's own pins (the embedding contract, `pkg/agentd/delivery/core_test.go`)

- **Hooks fire in order:** `TestCore_BeforeChildSpawn_PullsFilesThenEnv` (files-then-env, every generation — §5.1's ruling), `TestCore_AtBoot_IsTheBootFilesPassOnly` (boot = files pass only, the r1 docs-truth), `TestCore_OnResync_RepullsAppliesAndReports` (the refresh_files path: re-pull + re-apply, anchored rev + typed reason).
- **State snapshot reflects pulls/pushes/degrades:** success stores delta + anchor-prefix-only (`TestCore_EnvPull_SuccessStoresDeltaAndAnchorPrefixOnly`); skewed served rev never trusted (`_LegacyServedRevYieldsBareDerivedRev`); empty delta is revocation, quiet, and the revocation build records the derived EMPTY rev (`_EmptyDeltaIsRevocation` — r3/I12); failure keeps last-good + latches the typed reason, transition log fires only on reason change (`_FailureKeepsLastGoodAndLatchesTypedReason`); the provider's parent-wins (`_ParentWinsConflict`), boundary drop before the rev computation (`_BoundaryDropKeysExcludedFromPairsAndRev` — r4), unconditional rev recompute (`_RevRecomputedUnconditionally`), no-build-no-claim (`_NoBuildNoSpawnClaim` — r2/I4); the push slot serves at the next build, fabricates no rev, and the pull supersedes (`TestCore_SetSpawnEnv_…`); the report's disjunction (`TestCore_StateReport_Disjunction`); the gate peek (`TestCore_CredentialGatePeek`); nil pullers disable families (`TestCore_NilPullersDisableFamilies`); the bad-path apply refusal maps to `spawn_files_bad_path` with the delivery wording (`TestCore_FilesApplyRefusalIsBadPath`).
- **The embedding probe:** `TestFakeHarness_EmbeddingContract` — a fake supervisor embedding the core, implementing exactly the ONE harness-specific line (the provider pairs appended after the parent block), driving boot → spawn generations → revocation → push-under-degrade end-to-end: files apply through the applier seam, effective pairs land in the child env, the derived revs/degrades surface through `StateReport`.

## Behavior-preservation evidence

- **The pins' own testimony:** full `go test ./cmd/workspace-agentd/...` matches the pre-change baseline EXACTLY — the only failures are the two known-unrelated pre-existing `TestSupervisePiSubprocess` sandbox-signal failures (`GracefulShutdown`, `RepeatSignalExitsAtOnce`), failing identically on the design-branch base before any change. `faultmatrix` + `sessionstate` subpackages green. `go test ./pkg/agentd/...` green (now including the new delivery package). Targeted `-race` over the concurrency + spawn-env/files pin families green; the delivery package green under `-race`.
- **Zero pin files modified:** `git status` — only `pi_supervisor.go`, `rev_anchor.go`, `spawn_env_consumer.go`, `spawn_env_pull.go`, `spawn_files_apply.go`, `spawn_files_pull.go`, `supervise_opencode.go` (moves + renames) + the two new trees.
- **Machine-verified move:** every moved function diffed against the design-branch original after rename normalization — `SpawnDeltaRev`, `SpawnFilesRev`, `AnchoredSpawnRev`, `AnchoredPrefix`, `EffectiveDelta`, `ParentPlusDelta`, `PullBudgets`, `SpawnEnvPullAddr`, `SupervisorSpawnCredential` are RENAME-ONLY; `PullAndApplyFiles` differs from `pullAndApplySpawnFiles` only in the seam signature and field/call renames (same pull → apply → `errors.Is(ErrBadDeliveryPath)` mapping → anchored composition). The reason-code string values, JSON tags, and the sentinel's message/identity are unchanged (the wire pins assert them and stay green).
- **The Core is new, unwired surface:** no production caller yet (the supervisors keep their wiring by design); its semantics are the merged arms' bodies — pi's `refreshEnv`/`currentSpawnEnvFor`/`setSpawnEnv` composition with `BoundaryDropKeys` generalized from the pi literal, both arms' `refreshFiles` latch bodies, OC's `preSpawn` env half, the report disjunction — pinned by the core's own unit pins above.
- `gofmt -l` clean over `pkg/agentd` + `cmd/workspace-agentd`; `go vet` clean over both trees; `go build` clean.
- Log-seam note for the next stories: the core's `Config.LogWarn func(msg, reason string, err error)` is the transition-log seam; the core emits the unprefixed opencode wording — the pi migration wires its `"pi "` prefix at the seam (an intent-preserving adaptation to record in that story's worklog).

## Evidence

- Branch `delivery-core/extract` (stacked from `delivery-core/design` @ 232e78525), this worklog, `CHANGELOG.md` ([Unreleased]), `COORDINATE.md`.
- Evidence gist: https://paste.thekao.cloud/mike/090f13b9c3234bc3bfdb03fc8bbe93cf (unlisted; created 2026-12-08T18:19:06Z — the gate transcripts: baseline-vs-post-change suite parity, the zero-pin-file git attestation, the machine-verified rename-only move audit, the 17 embedding-contract pins, gofmt/vet/race) — also reported on the board task as the review evidence.
