# 0075 — Harness-neutral secret delivery: the `pkg/agentd/delivery` core

**Status:** Design (2026-12-08) — the spec for the delivery-core extraction epic
(#2252). Anchors verified against `origin/main` `293d42110` (post PR #2246, the
#2245 merge; the #2226 pi twin landed earlier via PR #2236); the branch then
rebased onto `3b9fafe8f` (post #2248/#2249/#2250) — the twelve commits between
those bases touch NO delivery-wiring file, so every anchor below resolves at
both. This doc is the
contract the implementation stories (`tsk-atomic-leopard-mines`,
`tsk-tonal-sapling-stencils`, `tsk-granite-cipher-hovers`,
`tsk-spatial-plaza-feels`) build against; where it diverges from the board plan,
this doc's inventory wins (the stories patch themselves from it — see §6).
**Date:** 2026-12-08
**Issues:** #2252 (the extraction epic) · #2245 (env-class pi delivery — r1–r4) ·
#2226 (file-class pi delivery) · #1165 (the file-class pull, opencode arm) ·
design 0057 (US-70.1 spawn-time pull, I3/I4/I7/I10/I12/I13) · design 0051 §D1
(the §D1 seam: workspace password as the pull credential)
**Affects:** `pkg/agentd/delivery` (NEW — the core + its own pins) ·
`cmd/workspace-agentd/{supervise_opencode.go,pi_supervisor.go,pi_rpc.go,spawn_env_pull.go,spawn_files_pull.go,spawn_files_apply.go,rev_anchor.go,spawn_env_consumer.go}` + every pin family listed in §7. NO behavior change: every pin in `cmd/workspace-agentd` that today pins the delivery semantics must stay green **unmodified** through the whole epic.

---

## 1. The problem

Two supervisors now run the same secret-delivery machinery, twice, by hand:

- **opencode** — `managedProcAdapter` (`cmd/workspace-agentd/supervise_opencode.go`):
  the US-70.1 env pull (preSpawn), the R2b file pull (#1165), the derived-rev
  contract, the degrade latches, the control-socket surface.
- **pi** — `piSupervisor` (`cmd/workspace-agentd/pi_supervisor.go`): the #2226
  file twin + the #2245 env twin, each landed as a hand-translated copy of the
  opencode arm — and each translation needed four review rounds (#2245 r1–r4)
  to recover semantics the copy had silently dropped.

The twins are ~90% identical and the remaining 10% is where the bugs live:
every semantic that "survived" only because one twin's accident of construction
(structurally-shadowed password, one mutex, one process) had to be re-derived
by hand on the other side — and twice the hand re-derivation was wrong (r2: the
served rev trusted as SpawnedRev; r3: the revocation build skipping the rev
recompute). #2252's thesis: extract the shared core into a package so the third
harness **embeds** delivery instead of re-implementing it.

This document inventories both wirings side by side, enumerates every semantic
that must survive byte-identical with its preserving pin, specifies the core's
API and the embedding contract, and rules on the divergences the board plan did
not anticipate (§5 — the plan's migration stories each claim "my harness's
exact ordering"; only one order can exist in the core).

## 2. Side-by-side inventory of the delivery wiring

Legend: **OC** = `cmd/workspace-agentd/supervise_opencode.go` unless another
file is named; **PI** = `cmd/workspace-agentd/pi_supervisor.go` unless another
file is named. Line anchors are at `origin/main` `293d42110`.

| Wiring element | opencode (`managedProcAdapter`) | pi (`piSupervisor` / `piSupervisorProc`) |
|---|---|---|
| Construction seam (puller wiring from env) | `newSupervisorProcess` OC:192 — `puller: newSpawnEnvPuller(spawnEnvPullAddr(), supervisorSpawnCredential())` :200, `filesPuller: newSpawnFilesPuller(...)` :202, `delivery: fileDeliveryFromEnv()` :203 | `newPiSupervisorFromEnv` PI:271 — `filesPuller` :311, `delivery` :312, `envPuller` :315, `pullCtx: context.Background()` :316 (re-pointed at the lifetime ctx at PI:138 BEFORE the socket binds) |
| pull ctx | `pullCtx: ctx` OC:201 (the supervisor lifetime ctx from `signal.NotifyContext`) | `sup.pullCtx = rootCtx` PI:138 (same lifetime-ctx doctrine; a shutdown signal cancels in-flight pull I/O) |
| Per-spawn hook | `preSpawn` OC:441–478, wired as `managedProcess{preSpawn: a.preSpawn}` OC:205; called by the supervisor loop at `managed_process.go:204–207`, OUTSIDE `p.mu`, once per spawn (first boot / restarts / crash recovery) | `cfg.beforeSpawn = func() { sup.refreshFiles(); sup.refreshEnv() }` PI:326–329, invoked by `newPiChild`'s build path for EVERY child build (first attach, crash respawn, watchdog restart) |
| Hook ordering (env vs files) | env pull FIRST (OC:458–475), then `refreshFiles` (OC:476) | files FIRST (PI:327), then env (PI:328) — **divergence, ruled in §5.1** |
| Files pull+apply pass | `refreshFiles` OC:489–512 → `pullAndApplySpawnFiles(a.filesPuller, a.pullCtx, a.delivery)` OC:493 (the SHARED core already) | `refreshFiles` PI:358–381 → `pullAndApplySpawnFiles(sup.filesPuller, sup.pullCtx, sup.delivery)` PI:362 (identical body from the latch onward) |
| Boot files pass | none beyond the first preSpawn (the supervisor loop's first iteration is the boot pass; socket binds after `proc.start()` OC:115) | explicit boot pass `sup.refreshFiles()` PI:634 in `run()` — before any boot-attach child and before the socket can report state; a lost race heals at next child build or the sidecar's refresh_files |
| Env pull pass | inline in `preSpawn` OC:458–475 (`puller.pullBounded`, latch under `pullMu`) | `refreshEnv` PI:393–417 (`envPuller.pullBounded`, latch under `envMu`); sole call site is `beforeSpawn` (r1 docs-truth: NO boot env pass) |
| Child-build env composition | `composeChild` OC:571–584: `effectiveDelta` OC:576 → `cmd.Env = parentPlusDelta(cmd.Env, delta)` OC:577 → `rev := spawnDeltaRev(effective)` OC:579 → `spawnedRev = anchoredSpawnRev(a.servedEnvRevAnchor, rev)` OC:581 | `currentSpawnEnvFor(parent)` PI:430–452 (the provider): `effective := effectiveDelta(parent, sup.envDelta)` PI:439 → `delete(effective, "OPENCODE_SERVER_PASSWORD")` PI:447 → `envRev = anchoredSpawnRev(sup.envAnchor, spawnDeltaRev(effective))` PI:448 → sorted `K=V` pairs; consumed by `piChildCmd` `pi_rpc.go:252–259` (append after the assembled parent block, per-pair password filter :254–256) |
| State fields (env) | `pullMu` OC:295, `puller` :296, `pullCtx` :297, `currentDelta` :298, `degradedReason` :299, `spawnedRev` :300, `servedEnvRevAnchor` :305 | `envMu` PI:248, `envPuller` :247, `envDelta` :249, `envRev` :250, `envReason` :251, `envAnchor` :252 |
| State fields (files) | same `pullMu`: `filesPuller` OC:310, `delivery` :311, `filesRev` :312, `servedFilesRevAnchor` :315, `filesReason` :316 | separate `filesMu` PI:261: `filesPuller` :236, `delivery` :237, `filesRev` :262, `servedFilesRevAnchor` :263, `filesReason` :264 — **divergence, ruled in §5.2** |
| Push path (`spawn_env` over the control socket) | `SetSpawnEnv` OC:429–439: stores the delta as the last-good set under `pullMu`; composes at the next spawn; a later pull supersedes | `piSupervisorProc.SetSpawnEnv` PI:548–555 → `setSpawnEnv` PI:466–470 (same slot, same supersede semantics; push carries no rev, so `envRev` stays the last pull's) |
| `refresh_files` (live reload) | `RefreshFiles` OC:562–569 → `refreshFiles` then return `(filesRev, filesReason)` under `pullMu` | `piSupervisorProc.RefreshFiles` PI:586–590 → same shape under `filesMu` |
| State report (`status`) | `SpawnEnvState` OC:594–603 → `spawnEnvStateReport` OC:262–276 (`SpawnedRev/Degraded/Reason/FilesRev/FilesReason`; `Degraded = degradedReason != "" || filesReason != ""`) | `piSupervisorProc.SpawnEnvState` PI:558–574 (same struct, same disjunction; reads `envMu` then `filesMu` sequentially — never nested) |
| credential_reload rev gate (opencode-only policy) | `Restart` OC:367–394 → `suppressRedundantCredentialRestart` OC:538–558 (peek pull + `servedEnvRevAnchor`/`degradedReason`; fail-open; `RecordRestartSuppressed`) | n/a — `piSupervisorProc.Restart` PI:532–546 answers `(false, false)`: env applies at the NEXT child build, no child restart is warranted |
| Password boundary | structural: the parent env CARRIES `OPENCODE_SERVER_PASSWORD` (`opencodeChildEnv`, `managed_process.go:583–597` — `appendEnvIfAbsent` from `bootAgentPassword`), so parent-wins shadows a user-bound pair out of delivery AND rev; the opencode child legitimately receives the workspace password | explicit: the pi parent env FILTERS it (`pi_rpc.go:236–242`), `piChildCmd` drops provider pairs carrying it (:252–258), and r4 deletes it from the effective delta BEFORE the rev computation (PI:447) — a pi child has no HTTP surface and must never see it |
| Script-exec env seam (opencode-only consumer) | `newSupervisorControlServer` OC:221–225: `parentPlusDelta(opencodeBaseEnv(), adapter.snapshotDelta())` via `snapshotDelta` OC:586–590 | n/a |

Shared machinery BOTH supervisors already call verbatim (no duplication today —
it moves, it does not fork):

| Shared piece | Site |
|---|---|
| env puller + files puller (one client type, two constructors) | `spawn_env_pull.go:211` (`newSpawnEnvPuller`), `spawn_files_pull.go:170` (`newSpawnFilesPuller`); bounded-wait + typed reasons in `pullBounded` / `pullFilesBounded` |
| `pullAndApplySpawnFiles` one-pass core + `spawnFilesOutcome` | `spawn_files_pull.go:265–302` |
| uid-owned applier, ledger, roots, `config.d` home | `spawn_files_apply.go` (`fileDelivery.apply` :160–217, `deliveryLedger` :101–107) |
| derived-rev helpers | `spawn_env_pull.go:118` (`spawnDeltaRev`), `spawn_files_pull.go:91` (`spawnFilesRev`), `rev_anchor.go:87–105` (`anchoredSpawnRev`, `anchoredPrefix`) |
| parent-wins merge | `spawn_env_consumer.go:240` (`effectiveDelta`), `:261` (`parentPlusDelta`) |
| pull address + credential | `spawn_env_pull.go:140` (`spawnEnvPullAddr`), `:151` (`supervisorSpawnCredential` — `OPENCODE_SERVER_PASSWORD` env, the §D1 carve-out) |
| bounded-wait budgets (both pullers share) | `spawn_env_pull.go:63–86` (`spawnPullBudgets` — fail-open env overrides) |

Sidecar-side surfaces that are SINGLE implementations (NOT part of this
extraction — no duplication exists): `/v1/spawn-env` + `/v1/spawn-files`
endpoints (`server.go:650/655`, handlers at `spawn_env_pull.go:163` /
`spawn_files_pull.go:106`), the rev-anchor FILE machinery
(`rev_anchor.go:34–121` — read/write/remove/setRevAnchorAfterApply, the
materializer's W2 apply-guard), and the healthz mirror
(`supervisor_status.go` — the 15s poller, `supervisorStatusStore`,
`spawnEnvHealth` projection; wired by `sidecar_mode.go:585–595`).

## 3. The semantics that must survive byte-identical

Each row names the semantic, where it lives today, and the pin that preserves
it (the pin that must stay green through the extraction — the epic's
acceptance is "pins green UNMODIFIED"; a pin that needs touching is a finding,
not a patch).

### 3.1 Parent-wins conflict resolution (#2245 r1)

A delta key colliding with a parent entry (platform var, static pair) NEVER
shadows the parent — parent wins, the shadowed pair drops from delivery AND
from the derived rev (design 0057 I4; `buildEnvFrom` parity; the blind-append
alternative made the winner consumer-defined: bun/Node last-wins, glibc/Go
first-wins). Both arms resolve through the ONE function `effectiveDelta`
(`spawn_env_consumer.go:240–259`): OC at `composeChild` OC:576 (via
`parentPlusDelta` :577), PI at `currentSpawnEnvFor` PI:439.

Pins: `TestPiChildCmd_ParentWinsOnDeltaConflict` (pi_spawn_env_2245_test.go:217),
`TestAdapterComposeChild_RecordsEffectiveRevNotServerRev` (spawn_env_pull_adapter_test.go:113),
`TestPiRefreshEnv_SkewedServedRevNotTrusted` (pi_spawn_env_2245_test.go:338).

### 3.2 The I4 derived-rev contract (#2245 r2, design 0057 I4)

`SpawnedRev` is TERMINAL VERIFICATION, measured at the child build over the
delta that ACTUALLY lands: `anchoredSpawnRev(anchor, spawnDeltaRev(effective))`
— OC `composeChild` OC:579–581, PI `currentSpawnEnvFor` PI:448. The served
`Rev` is a CLAIM, never truth: the anchor prefix `"<seq>:<manifestHash>"`
is the ONLY segment taken from the served rev (`anchoredPrefix` splits a
3-part rev and yields `""` for a legacy bare hash — `rev_anchor.go:96–104`);
the content hash is ALWAYS recomputed (`spawnDeltaRev` over sorted `k=v` lines,
`spawn_env_pull.go:118–137`). A skewed served rev is ignored; a failed pull
never advances the rev; a push-only state claims no spawn; parent-shadowed keys
drop out of the effective revision. No child build ⇒ no spawn claim (PI's
`envRev` stays the last build's until the next provider call recomputes it —
PI:410–414).

Pins: `TestAdapterComposeChild_RecordsEffectiveRevNotServerRev` (…:113),
`TestPiRefreshEnv_SkewedServedRevNotTrusted` (…:338),
`TestPiRefreshEnv_AppliesDeltaToChildEnv`'s anchored-rev assertion
(…:82–111), `TestSpawnedRev_AnchoredWhenServedRevAnchored` /
`TestSpawnedRev_BareWhenServedRevLegacy` (rev_anchor_test.go:232/252),
`TestAdapterPreSpawn_FailureKeepsLastGoodAndDegrades`'s
rev-describes-the-last-build assertion (…:61).

### 3.3 Revocation-on-empty, I12 + the r3 derived-empty-rev

A SUCCESSFUL pull with an EMPTY delta is a revocation (I12: absence is the
delete) — it becomes the current delta and CLEARS the previous one (OC
preSpawn OC:468–470; PI refreshEnv PI:416); it is the quiet "no secrets bound"
state, NOT a degrade. And the revocation BUILD records the derived EMPTY rev
(r3): the recompute runs UNCONDITIONALLY at every child build —
`composeChild` computes `spawnDeltaRev` even for an empty effective map
(OC:575–581 — note `len(delta) > 0` only guards the env assignment, never the
rev); PI's `currentSpawnEnvFor` moved its early-return to AFTER the rev
computation (PI:439–448 with the r3 comment at :441–446). A stale claim over a
revoked set reads as permanent seq divergence in the convergence chain
(control socket → healthz → CRD `SecretsDelivery.SpawnedRev` → `classify()`).

Pins: `TestAdapterPreSpawn_EmptyPullSupersedesLastGood` (…:94),
`TestPiRefreshEnv_EmptyDeltaIsRevocation` (…:114),
`TestSupervisorSubprocess_SpawnPull_RevocationIsAbsence` (spawn_env_pull_exec_test.go:231).

### 3.4 The OPENCODE_SERVER_PASSWORD boundary drop (#2245 r4)

A user-bound `OPENCODE_SERVER_PASSWORD` pair passes the validation
blocklists and lands in the delta; the pi arm must exclude it from the child
exec boundary AND from the derived rev — counting a pair the child never
received is the over-claim family. pi drops it at THREE layers: the parent env
filter (`pi_rpc.go:236–240`), the per-pair provider filter in `piChildCmd`
(:253–258), and — r4 — `delete(effective, "OPENCODE_SERVER_PASSWORD")` BEFORE
the rev computation (PI:447). The opencode arm needs NO explicit drop: its
parent env carries the password (`managed_process.go:592–597`), so parent-wins
(§3.1) shadows a user-bound pair out of delivery AND rev structurally — and
the opencode child legitimately RECEIVES the workspace password (it has an
HTTP surface to gate). This asymmetry is a harness property, not a core
property: it becomes the core's per-harness `BoundaryDropKeys` (§5.5).

Pins: `TestPiRefreshEnv_PasswordKeyExcludedFromDerivedRev` (…:367),
`TestPiChildCmd_DropsBridgePasswordFromProvider` (…:191),
`TestPiRefreshEnv_AppliesDeltaToChildEnv`'s NotContains (…:104).

### 3.5 The typed degrade latches (design 0057 I10/I13)

A silent degrade is a review-failing defect. Every failure latches a
machine-readable reason from the closed sets and keeps the last-good state
(memory-only, design 0057 I7 — no PVC, no logs of values, no socket read-back):
env family `spawn_env_unavailable|unauthorized|no_credential|bad_response`
(`spawn_env_pull.go:47–55`); files family
`spawn_files_unavailable|unauthorized|no_credential|bad_response|bad_path`
(`spawn_files_pull.go:40–49`). Latch rules both arms share: failure sets
`reason` and KEEPS the last-good delta/delivered set (OC:461–467,
PI:398–406); success clears the reason and commits the fresh state (OC:468–471,
PI:407–416); the transition log fires only ON REASON CHANGE (OC:462–464,
PI:399–403); `applyFailed` distinguishes pull vs apply for the operator signal
(spawn_files_pull.go:265–281). Nil puller disables the family entirely
(OC:458/477, PI:359/394 — the zero-value test construction). First boot with
a dead puller is platform-env-only + LOUD degrade, never a boot block
(never-block-boot extends to never-block-spawn).

Pins: `TestAdapterPreSpawn_FailureKeepsLastGoodAndDegrades` (…:61),
`TestAdapterPreSpawn_FirstBootDeadPullerIsPlatformEnvOnly` (…:76),
`TestPiRefreshEnv_FailureKeepsLastGoodAndDegrades` (…:142),
`TestPiRefreshFiles_ReportsTypedDegradeNotSilentEmpty` /
`TestPiRefreshFiles_NoCredentialIsTypedNotSilent` (pi_spawn_files_2226_test.go:222/246),
`TestSpawnFilesPuller_ReasonCodes` (spawn_files_pull_test.go:143),
`TestSupervisorSubprocess_SpawnPull_DeadMuxLoudNeverBlocks` (…:104) +
`TestSupervisorSubprocess_SpawnFiles_DeadMuxLoud` (spawn_files_exec_test.go:201),
`TestSupervisorSubprocess_SpawnPull_BadCredentialDegrades` (…:273).

### 3.6 The ledgers (spawn-files ledger + rev anchor)

File delivery reset is LEDGER-scoped, never directory-scoped: the previous
apply's ledger minus the current manifest is exactly the stale set
(`spawn_files_apply.go:160–180`); deleting only those entries is what makes
uid-1000-owned user state in the same directories (`known_hosts`, user keys)
survive every reload. The ledger lives at `/sandbox-runtime/spawn-files-ledger.json`
(tmpfs per pod; env override `LLMSAFESPACES_SPAWN_FILES_LEDGER`), is written
atomically with the sorted applied path set + terminal rev, and survives
applier restart. Modes are per-type contracts (`0600` SSH private key /
git-credential), validation refuses paths outside the roots
(`/sandbox-runtime/rt/{ssh,secrets,git-credentials' dir}`; env override
`LLMSAFESPACES_FILE_DELIVERY_ROOTS`) and group/world-writable modes
(`errBadDeliveryPath` → `spawn_files_bad_path` — the whole manifest is
refused). The `config.d` user-fragment home is never a manifest target and is
always created (the Include line resolves from the first delivery on).
The rev ANCHOR (the `<secrets-env>.rev` sibling, `rev_anchor.go:34–70`) is the
served-side identity: `"<seq>:<manifestHash>"` written by the materializer when
the batch carried a delivery revision; the supervisor only ever consumes its
prefix via `anchoredPrefix`.

Pins: `TestFileDelivery_LedgerScopedRevocation` /
`TestFileDelivery_LedgerSurvivesApplierRestart` /
`TestFileDelivery_EmptyManifestRevokesAll` /
`TestFileDelivery_RejectsPathsOutsideRoots` / `TestFileDelivery_RejectsWeakModes` /
`TestFileDelivery_IdempotentReapply` / `TestFileDeliveryFromEnv_DefaultsAndOverrides`
(spawn_files_apply_test.go:70/102/117/130/140/149/160),
`TestPiRefreshFiles_RevocationHealsThroughTheSymlink` (…:175),
`TestSupervisorSubprocess_SpawnFiles_RevocationAndBlastRadius` (spawn_files_exec_test.go:151),
`TestCrossUIDBootMatrix_R2BDeliveryShape` (cross_uid_boot_matrix_test.go:107).

### 3.7 The healthz vocabulary (SpawnEnvState → FilesRev/FilesReason)

The supervisor owns the fact, the sidecar owns the scrape surface: the
control-socket `status` result carries `spawned_rev`, `spawn_env_degraded`,
`spawn_env_reason`, `files_rev`, `spawn_files_reason`
(`control_socket.go:322–358`, from `SpawnEnvState()` :328); the sidecar's 15s
poller (`supervisor_status.go:119–…`, interval `supervisorStatusPollInterval`)
caches the last GOOD poll (a failed poll keeps the previous snapshot — the
supervisor restarting must not flap healthz; nil until the first success:
"no evidence is not a degrade") and projects it into `agentd.SpawnEnvHealth`
{SpawnedRev, Degraded, Reason, FilesRev, FilesDegraded (`FilesReason != ""`),
FilesReason} (supervisor_status.go:66–78) — healthz renders it as the `spawnEnv`
field + the machine-readable warning line. `Degraded` on the report is the
DISJUNCTION of the two families' reasons.

Pins: `TestControlSocketStatus_ReportsSpawnEnvState` (spawn_env_pull_adapter_test.go:149),
`TestSpawnEnvHealth_ProjectsFilesRevAndFilesReason`,
`TestStartSupervisorStatusPoller_MirrorsSupervisorState`,
`TestStartSupervisorStatusPoller_FailedPollKeepsLastSnapshot`,
`TestHealthzHandler_SpawnEnvFieldAndWarning` (supervisor_status_test.go:161/49/80/115).

### 3.8 The control-socket surface (refresh_files, spawn_env push, status)

Protocol v1, closed method set, additive-JSON forward compat (A.1): `spawn_env`
(write-only delta store — A.4 invariant 1: no method returns env values; the
handler validates `env` is a string map, `control_socket.go:392–408`) →
`SetSpawnEnv`; `refresh_files` (`control_socket.go:410–424`) → `RefreshFiles`
returning `{applied: filesRev != "", files_rev, files_state}`; `status`
(:322–358) → `SpawnEnvState`. The sidecar calls refresh_files after a batch
with file-class entries materialized and once after its own boot (the
boot-race heal) — `socketReloadProc.refreshFiles`
(spawn_env_consumer.go:216–231) and `sidecar_mode.go:387`; the credential
reload path rides `Restart("credential_reload", …)` whose rev gate (§3.2
applied to the ANCHOR: clean pull ∧ not degraded ∧ served == spawned) may
suppress the restart and count it.

Pins: `TestControlSocketStatus_ReportsSpawnEnvState` (…:149),
`TestAdapterSetSpawnEnv_StillComposesAtNextSpawn` (…:139),
`TestPiSupervisor_SetSpawnEnvStores` (…:174),
`TestCredentialReloadGate_SuppressesSameRev` / `_FailsOpen` /
`_OtherReasonsUngated` / `_NilPullerRestarts` / `TestSocketRestart_SuppressionRoundTrip`
(cred_restart_gate_test.go:62/245/278/294/101),
`control_socket_test.go:227` (files_rev on refresh_files),
`TestSpawnEnvHandler_*` + `TestSpawnFilesHandler_*` (the served endpoints —
sidecar-side, unchanged) and `TestBuildUserMux_RegistersSpawnEnvEndpoint`.

### 3.9 The #2226 file-class semantics (the pi arm's own pins)

Everything §3.5/§3.6/§3.8 covers, instantiated on the pi wiring: uid-owned
apply by THIS uid-1000 process (ownership by construction — no chown dance
exists to assert), files land with the staged canonical bytes and mode
contracts, `~/.ssh`/`~/.git-credentials` populated pre-fix-never, the
config.d home materializes, revocation heals through the (dangling) symlink,
every child build re-runs the beforeSpawn hook (two generations), and the
newPiSupervisorFromEnv wiring is pinned (a regression dropping the wiring
passed every pin — the exact silent-dead-delivery class #2226 was filed on).

Pins: all six of `pi_spawn_files_2226_test.go` (:111/:175/:222/:246/:264/:291)
+ `TestSupervisorSubprocess_SpawnFiles_OwnershipByConstruction` /
`_NearCapValueDeliversWhole` / `_RefusedBatch_KeepsDeliveredSet`
(spawn_files_exec_test.go:102, spawn_files_size_exec_test.go:34/86).

### 3.10 The #2245 r1–r4 semantic set (complete map)

| Round | Semantic | Sites | Preserving pin |
|---|---|---|---|
| r0 (the feature) | env pull at every child build; live provider closure read per build (policies hold cfg by value — a copy can never serve a stale credential set); push honored; SpawnEnvState claims honestly | PI:393–417, :326–330, :548–574; `pi_rpc.go:252–259` | `TestPiRefreshEnv_AppliesDeltaToChildEnv`, `TestPiChildSpawn_RunsEnvRefreshEveryGeneration` (…:82/:284) |
| r1 | parent-wins conflict contract (§3.1) + the wiring/generation pins + docs-truth (no boot env pass) | PI:439; :311–330 | `TestPiChildCmd_ParentWinsOnDeltaConflict` (…:217), `TestNewPiSupervisorFromEnv_WiresEnvDelivery` (…:256), `TestPiChildSpawn_RunsEnvRefreshEveryGeneration` (…:284) |
| r2 | SpawnedRev derives from the applied delta, never the served claim (I4, §3.2) | PI:439–448 | `TestPiRefreshEnv_SkewedServedRevNotTrusted` (…:338) |
| r3 | the revocation build records the derived empty rev (§3.3) | PI:441–448 | `TestPiRefreshEnv_EmptyDeltaIsRevocation` (…:114) |
| r4 | the password boundary drop mirrors into the derived rev (§3.4) | PI:447, `pi_rpc.go:253–258` | `TestPiRefreshEnv_PasswordKeyExcludedFromDerivedRev` (…:367) |

## 4. The component: `pkg/agentd/delivery`

### 4.1 Shape

One package, no harness imports (it may import `pkg/agentd` and
`pkg/agentd/secrets` only — never `cmd/`), holding the pullers, the applier,
the state machine, and the derived-rev helpers. `cmd/workspace-agentd` keeps
ONE-line forwarding shims for every moved package-level symbol the pins
reference (`effectiveDelta`, `parentPlusDelta`, `spawnDeltaRev`,
`spawnFilesRev`, `anchoredSpawnRev`, `anchoredPrefix`, `newSpawnEnvPuller`,
`newSpawnFilesPuller`, `spawnEnvPullAddr`, `supervisorSpawnCredential`,
`fileDeliveryFromEnv`, `pullAndApplySpawnFiles`, `spawnEnvResponse`,
`spawnFilesResponse`, `spawnFileEntry`, `spawnFilesOutcome`, the reason-code
consts, the `spawnEnvPuller`/`fileDelivery` types as aliases) so the pin
families compile and run **byte-for-byte untouched** — that is the mechanism
behind "pins stay green UNMODIFIED".

### 4.2 Public API

```go
package delivery // pkg/agentd/delivery

// Config is the embedding supervisor's wiring. Zero values disable the
// corresponding family (the zero-value test construction pins).
type Config struct {
    EnvPuller    *Puller       // nil: env family disabled
    FilesPuller  *Puller       // nil: files family disabled
    Delivery     FileDelivery  // roots + ledger + sshDir (FileDeliveryFromEnv)
    PullCtx      context.Context // the supervisor lifetime ctx (a shutdown
                                 // signal cancels in-flight pull I/O)
    // BoundaryDropKeys is the harness's exec-boundary declaration: keys
    // never delivered to the harness's child AND never counted into the
    // derived rev (§3.4). pi: ["OPENCODE_SERVER_PASSWORD"]; opencode: nil
    // (the parent env carries the password; parent-wins handles it).
    BoundaryDropKeys []string
}

func New(cfg Config) *Core

// Constructors moved from cmd (the §D1 seam): both pullers from the env
// overrides + OPENCODE_SERVER_PASSWORD credential, and the delivery roots.
func PullersFromEnv() (env, files *Puller)
func FileDeliveryFromEnv() FileDelivery

// --- the three hooks (the embedding supervisor calls exactly these) ---

// AtBoot is the boot files pass (the #2226 ordering comment: the
// consuming-uid deliver runs at boot — before any boot-attach child spawns
// and before the socket can report state; a lost race heals at the next
// child build or the sidecar's refresh_files). pi calls it from run();
// opencode does NOT (its boot pass is the first BeforeChildSpawn — see §5.3).
func (c *Core) AtBoot()

// BeforeChildSpawn runs BOTH pulls before every child build (first boot,
// restarts, crash recovery, watchdog respawn). Ordering: files, then env
// (§5.1 ruling). A successful pull including an EMPTY delta becomes current
// (I12); a failed pull keeps the last-good state and latches the typed reason.
func (c *Core) BeforeChildSpawn()

// OnResync is the control-socket refresh_files live-reload path: re-pull
// and re-apply the staged manifest WITHOUT touching the child (files land
// on disk; the harness reads them at invocation time). Returns the applied
// set's terminal revision and typed degrade reason.
func (c *Core) OnResync() (filesRev, filesReason string)

// --- the env provider closure (the harness's child-build seam) ---

// EnvProvider returns the closure the harness calls AT CHILD BUILD with the
// assembled parent env: it resolves the effective delta (parent-wins
// §3.1), drops the harness's BoundaryDropKeys (§3.4), records the derived
// rev anchoredSpawnRev(anchor, spawnDeltaRev(effective)) (I4 §3.2 — the
// recompute runs UNCONDITIONALLY, empty is the derived-empty rev, §3.3),
// and returns the effective pairs as sorted "K=V" lines (empty set: nil).
func (c *Core) EnvProvider() func(parent []string) []string

// SetSpawnEnv stores a PUSHED delta (the legacy control-socket push
// contract): it becomes the last-good set, serves at the next child build
// via the provider, and the next BeforeChildSpawn pull re-syncs. The push
// carries no revision — the reported rev stays the last build's, never a
// fabricated one. Memory-only (I7).
func (c *Core) SetSpawnEnv(env map[string]string)

// --- state snapshot accessors (the supervisor's read side) ---

// StateReport is the wire shape (byte-identical to spawnEnvStateReport:
// SpawnedRev/Degraded/Reason/FilesRev/FilesReason; Degraded is the
// disjunction of the two families' latches).
func (c *Core) StateReport() StateReport

// SnapshotDelta returns the live last-good delta (the opencode script-exec
// seam: parentPlusDelta(opencodeBaseEnv(), snapshotDelta()) — #1878).
func (c *Core) SnapshotDelta() map[string]string

// CredentialGatePeek exposes the anchor+degrade pair the opencode
// credential_reload rev gate reads (suppressRedundantCredentialRestart).
// The GATE itself stays in the opencode adapter (harness restart policy);
// the core only owns the state it peeks.
func (c *Core) CredentialGatePeek() (servedAnchor string, degraded bool)
```

The hooks' composition rule inside the core is exactly the bodies that exist
today: `BeforeChildSpawn` = the pi `beforeSpawn` body over shared state;
`OnResync` = the `refreshFiles` body (already the shared
`pullAndApplySpawnFiles` + the latch block both supervisors carry verbatim);
`EnvProvider` = `currentSpawnEnvFor`'s computation (parent-wins, drop, rev,
pairs) with `BoundaryDropKeys` generalized from the pi literal.

### 4.3 The embedding contract (what a supervisor implements)

A supervisor embeds the core and implements exactly ONE harness-specific
line: **where the provider's effective pairs land in the child exec** —

- **opencode**: in `composeChild`, `cmd.Env = parentPlusDelta(cmd.Env, delta)`
  where the provider computed the effective set (the parent env carries
  `OPENCODE_SERVER_PASSWORD` via `opencodeChildEnv`; no drop keys). One line.
- **pi**: in `piChildCmd`, `for _, kv := range cfg.envProvider(cmd.Env) { …
  append, skipping OPENCODE_SERVER_PASSWORD= pairs … }` — the append-after-
  parent-block shape with the belt-and-suspenders per-pair filter
  (`pi_rpc.go:252–259`). One line.
- a third harness: its own child-build site, one line, plus the
  `BoundaryDropKeys` declaration for whatever its child must never receive.

Everything else — pull wiring, the three hooks, the latches, the ledger, the
rev arithmetic, the state report, the control-socket forwarding — is the
core's. The supervisor's `supervisedProcIface` implementation
(`SpawnEnvState/RefreshFiles/SetSpawnEnv`) becomes pure forwarding to
`c.StateReport()/c.OnResync()/c.SetSpawnEnv`; `Restart`/`State`/`ChildVitals`
stay harness-owned (they are supervision policy, not delivery).

## 5. Divergences found (the plan did not anticipate these)

The migration stories each claim their own harness's shape is "preserved
exactly". Three of those claims collide; the rulings below are the spec.

### 5.1 Hook ordering: env-then-files (opencode) vs files-then-env (pi)

`managedProcAdapter.preSpawn` pulls env FIRST (OC:458–476); pi's
`beforeSpawn` runs files FIRST (PI:327–328, "the #2226 ordering is
unchanged"). The core can have exactly one order. **Ruling: files, then env**
(pi's order — the later-landed contract, and the order the #2226 boot-pass
comment already implies). Equivalence proof (why the opencode swap is
intent-preserving, to be recorded in the opencode migration worklog): the two
pulls touch disjoint state (the env family's latch/anchor/delta vs the files
family's latch/anchor/rev); neither reads the other's output; the combined
`Degraded` flag is a disjunction evaluated at read time; both must complete
before the child build that consumes them; the only observable difference is
the ORDER of two log lines on a both-families-degraded boot. No wire, healthz,
rev, or file state can differ.

### 5.2 Locking topology: one mutex (opencode) vs two (pi)

OC guards env+files+crash under `pullMu`; PI splits `envMu`/`filesMu`. The
core owns ONE mutex. Equivalence: both disciplines serialize all writers and
let readers snapshot under the lock; no code path nests the two locks (pi's
`SpawnEnvState` takes them sequentially, PI:563–567); no lock-order deadlock
can arise either way; the socket's status reader and the supervisor goroutine
never contend beyond what exists today. A single lock is strictly more
serialized than either twin — behavior-identical for every pinned interleaving
(`TestAdapterConcurrentPushPullCompose`, spawn_env_pull_test.go:284, stays
green under a single lock by the same argument).

### 5.3 Boot shape: opencode's first preSpawn vs pi's explicit boot files pass

pi runs an explicit `refreshFiles()` at boot (PI:634) with NO env boot pass
(r1 docs-truth); opencode's boot pass is the supervisor loop's first
`preSpawn` (env+files, `managed_process.go:204–207`) — which runs at
`proc.start()`, before the control socket binds (OC:149), so the
"socket can report state only after a first pass" property holds for BOTH.
**Ruling: `AtBoot()` is the pi-shaped boot FILES pass; pi calls it, opencode
does not call it** (opencode's first `BeforeChildSpawn` is its boot pass —
adding an extra AtBoot files pull would double boot I/O for zero semantic
gain; the apply is idempotent, but why pay it). Documented in the opencode
migration worklog as an intent-preserving non-change.

### 5.4 Spawned-rev recording site: composeChild vs provider closure

OC records `spawnedRev` inside `composeChild` (OC:581); PI records `envRev`
inside the provider (PI:448) called by `piChildCmd`. Both are "at child
build, over the effective delta" — the same semantic at different call
depths. In the core the provider owns the recording; the opencode
migration's one line routes `composeChild` through the provider, and the
opencode pins that today read `SpawnEnvState().SpawnedRev` after
`composeChild()` still see the same value (the provider ran inside the
same build).

### 5.5 The password drop: structural (opencode) vs explicit (pi)

See §3.4. The core generalizes the pi literal into `BoundaryDropKeys`;
opencode declares none. `TestPiRefreshEnv_PasswordKeyExcludedFromDerivedRev`
exercises the core's drop path; the opencode arm's structural shadowing stays
pinned by its own family (`TestAdapterComposeChild_RecordsEffectiveRevNotServerRev`).

### 5.6 The credential_reload rev gate stays in the opencode adapter

It is restart POLICY (fail-open suppression, `RecordRestartSuppressed`,
the socket's restartMu interplay), not delivery state. The core exposes
`CredentialGatePeek`; the adapter's `Restart` keeps the gate. Pi's
`Restart` answering `(false, false)` is pi policy and stays pi's.

## 6. Migration order

1. **`delivery-core/design`** (this doc) — the spec + inventory. No code.
2. **`delivery-core/extract`** (stacked from this branch) — create
   `pkg/agentd/delivery`; MOVE the shared machinery (§2's shared table) +
   the state machine into `Core`; land the forwarding shims in
   `cmd/workspace-agentd`; land the core's own unit pins exercising the
   embedding contract directly (hooks fire in order; snapshot reflects
   pulls/pushes/degrades). Supervisors still own their wiring. Gate: every
   existing pin green unmodified; `go test ./cmd/workspace-agentd/...`
   `./pkg/agentd/...` green; gofmt/vet clean. (The two pre-existing
   `TestSupervisePiSubprocess` sandbox-signal failures are known-unrelated.)
3. **`delivery-core/opencode`** (stacked from extract) — `managedProcAdapter`
   delegates: `preSpawn` → `c.BeforeChildSpawn()`, `composeChild` env line →
   the provider, `RefreshFiles/SetSpawnEnv/SpawnEnvState` → forwarding,
   `snapshotDelta` → `c.SnapshotDelta()`, the gate peek →
   `c.CredentialGatePeek()`; delete the adapter's duplicated fields. §5.1's
   order swap and §5.3's no-AtBoot recorded in the worklog. Gate: the
   opencode pin families + `spawn_env_pull_exec_test.go` +
   `spawn_files_exec_test.go` green (intent-preserving adaptations, if any,
   documented per pin).
4. **`delivery-core/pi`** (stacked from opencode) — `piSupervisor` delegates:
   `run()`'s boot pass → `c.AtBoot()`, the composed `cfg.beforeSpawn` hook →
   `c.BeforeChildSpawn()`, `cfg.envProvider = c.EnvProvider()`,
   `piSupervisorProc` forwards, `BoundaryDropKeys =
   ["OPENCODE_SERVER_PASSWORD"]`; delete the duplicated fields. Gate:
   `pi_spawn_files_2226_test.go` + `pi_spawn_env_2245_test.go`
   (every r0–r4 pin) green.
5. **`delivery-core/proof`** (stacked from pi) — the third-harness consumer in
   the core's tests: embeds the core, implements ONLY the one line, asserts
   end-to-end against the fake sidecar mux (files land uid-owned, env pairs
   reach the fake child builds, derived rev/degrades/revocation/push surface
   correctly). This is the regression that would have caught BOTH #2226 and
   #2245 before they shipped. PR against main referencing #2252, iterate with
   the AI reviewer.

## 7. Pin → seam map (after the extraction)

| Pin family (file) | Pin | Seam it exercises post-extraction |
|---|---|---|
| spawn_env_pull_adapter_test.go | TestAdapterPreSpawn_PullSuccessComposesAndClearsDegrade / _FailureKeepsLastGoodAndDegrades / _FirstBootDeadPullerIsPlatformEnvOnly / _EmptyPullSupersedesLastGood | core.BeforeChildSpawn (env latch, I12, last-good) via the adapter's preSpawn forwarding |
| " | TestAdapterComposeChild_RecordsEffectiveRevNotServerRev | core.EnvProvider through composeChild's one line (I4, parent-wins) |
| " | TestAdapterSetSpawnEnv_StillComposesAtNextSpawn | core.SetSpawnEnv + provider |
| " | TestControlSocketStatus_ReportsSpawnEnvState | core.StateReport over the unchanged control-socket status (§3.7 wire) |
| pi_spawn_env_2245_test.go | TestPiRefreshEnv_AppliesDeltaToChildEnv / _EmptyDeltaIsRevocation / _FailureKeepsLastGoodAndDegrades / _SkewedServedRevNotTrusted / _PasswordKeyExcludedFromDerivedRev | core.BeforeChildSpawn + core.EnvProvider with BoundaryDropKeys |
| " | TestPiSupervisor_SetSpawnEnvStores | core.SetSpawnEnv |
| " | TestPiChildCmd_DropsBridgePasswordFromProvider / TestPiChildCmd_ParentWinsOnDeltaConflict | the pi harness's ONE line (piChildCmd) — provider pairs + per-pair filter |
| " | TestNewPiSupervisorFromEnv_WiresEnvDelivery / TestPiChildSpawn_RunsEnvRefreshEveryGeneration | newPiSupervisorFromEnv embedding (construction + hook wiring; generations) |
| pi_spawn_files_2226_test.go | all six (DeliversSSHKey… / RevocationHeals… / ReportsTypedDegrade… / NoCredentialIsTyped… / RunsBeforeSpawnHookEveryGeneration / WiresFileDelivery) | core files family: BeforeChildSpawn + OnResync + FileDelivery.apply, embedded via newPiSupervisorFromEnv |
| spawn_env_pull_test.go | TestSpawnDeltaRev_* / TestSpawnEnvPuller_* / TestSpawnEnvPullAddr_* / TestSpawnPullBudgets_* / TestAdapterConcurrentPushPullCompose | the moved puller + helpers (shims keep the package symbols) |
| spawn_files_pull_test.go | TestSpawnFilesHandler_* (sidecar endpoints — unchanged) / TestSpawnFilesRev_* / TestSpawnFilesPuller_ReasonCodes | served handlers stay cmd-side; puller/rev move |
| spawn_files_apply_test.go | all eight (modes/ledger/revocation/roots/idempotent/from-env) | core.FileDelivery.apply + ledger (moved) |
| spawn_files_exec_test.go + spawn_files_size_exec_test.go | TestSupervisorSubprocess_SpawnFiles_OwnershipByConstruction / _RevocationAndBlastRadius / _DeadMuxLoud / _NearCapValueDeliversWhole / _RefusedBatch_KeepsDeliveredSet | the opencode EMBEDDING end-to-end (newSupervisorProcess → core) |
| spawn_env_pull_exec_test.go | TestSupervisorSubprocess_SpawnPull_FirstSpawnEnvAndRev / _DeadMuxLoudNeverBlocks / _RecoveryAndLastGood / _RevocationIsAbsence / _BadCredentialDegrades; TestBuildUserMux_RegistersSpawnEnvEndpoint | the opencode embedding end-to-end + the unchanged sidecar endpoint |
| rev_anchor_test.go | TestMaterialize_* (W2 guard — sidecar, unchanged) / TestSpawnEnvHandler_AnchoredRevWhenAnchorPresent / TestSpawnFilesHandler_AnchoredRevWhenManifestCarriesRev / TestSpawnedRev_Anchored… / _Bare… / TestFilesRev_Anchored… | core.anchoredSpawnRev/anchoredPrefix (moved) + cmd-side anchor-file machinery (stays) |
| supervisor_status_test.go | TestSpawnEnvHealth_ProjectsFilesRevAndFilesReason / TestStartSupervisorStatusPoller_* / TestHealthzHandler_SpawnEnvFieldAndWarning / TestSpawnEnvWarning_* | the sidecar healthz mirror — UNCHANGED (it reads the control-socket status; the core only feeds it) |
| cred_restart_gate_test.go | TestCredentialReloadGate_* / TestSocketRestart_SuppressionRoundTrip / TestRecordSocketReloadOutcome / TestSocketReload_SlowRestartStillCounted | the opencode adapter's gate over core.CredentialGatePeek + the unchanged socket |
| control_socket_test.go | status/spawn_env/refresh_files method pins (incl. :227 files_rev) | unchanged control_socket.go forwarding to core |
| cross_uid_boot_matrix_test.go | TestCrossUIDBootMatrix_R2BDeliveryShape / _PullEndpointCredentialGate / _SupervisorCredentialEnvReadable | the §D1 seam (both sides: endpoint stays, pullers move) |
| healthz_test.go | the healthz handler wiring over `deps.spawnEnvSnapshot` (server.go:101–105, :1016 — unchanged surfaces fed by the unchanged mirror) | unchanged sidecar surfaces |

**The rule the map encodes:** a pin references only (a) the core's public
API, (b) a one-line shim in package main, (c) the harness's one
harness-specific line, or (d) a surface that never moves. If an extraction
step finds a pin touching anything else, that is a FINDING (drift), reported
against this doc, not a pin rewrite.

## 8. Non-goals / boundaries

- No wire changes: control-protocol v1 method set, JSON field names, reason
  enums, rev formats, healthz fields — all frozen (the mixed-fleet decode
  depends on additive-only changes).
- No sidecar-side moves: `/v1/spawn-env` + `/v1/spawn-files` handlers, the
  rev-anchor file machinery, the healthz mirror/poller — single
  implementations, no duplication to extract.
- No supervision policy moves: Restart semantics, crash attribution
  (#1776), ChildVitals, the credential_reload gate's verdict logic.
- No credential changes: the §D1 seam (workspace password as the pull
  credential, `spawnEnvPullAddr`, `supervisorSpawnCredential`) moves verbatim.
- Do not renumber or move pin files during the extraction stories; the
  stacking discipline (§6) keeps each story's diff reviewable.
