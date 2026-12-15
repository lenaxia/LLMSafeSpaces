# Worklog 1403 — harness-agnostic agent-config apply: symlink delivery, per-file fail-soft, cross-uid quarantine escalation (tsk-leisure-railroad-sings)

**Worker**: pi agent (task tsk-leisure-railroad-sings, claim e5f2dc7b-57cd-467f-ae8e-56e3ec893535)
**Worktree**: /workspace/wt-agentcfg-apply — branch `fix/agent-config-cross-uid-apply` (from origin/main @ 0d575da0d)
**Story**: tsk-leisure-railroad-sings — the 2026-12-13 orchestrator-incident: the secrets-batch apply on a pi workspace failed for ~1h in a retry loop (`pi config writer Apply: render: remove /pi-agent/settings.json: operation not permitted`, secrets.go:1270, resync_secrets.go:184/250).

## Root cause (verified in code)

`/pi-agent` is an emptyDir (Memory) mounted RW in BOTH containers: the sidecar
(uid 2000, the `AgentConfigWriter`'s process) and the workspace container (uid 1000,
the supervisor + the pi children + the user). Kubelet's tmpfs emptyDir mounts come up
world-writable + sticky-bit: **POSIX sticky rules grant unlink/rename of an entry only
to the file owner or the dir owner**. A uid-1000-owned `settings.json` (hand-written
during model triage) was therefore un-replaceable by the uid-2000 sidecar writer —
every `removeIfExists`/`os.Rename` over it failed EPERM.

The writer's render was **batch-atomic**: `renderLocked` returned on the FIRST
per-entry error, `Apply` rolled the sources back, and the batch pipeline 500'd
(`agent-config apply: ...`). One poisoned file starved every other entry — the App
credential key rotation (auth.json) could not materialize while the settings.json
conflict persisted — and the level-triggered resync loop burned an hour with nothing
but a raw EPERM string anywhere. Contrast the opencode leg: `/agentd-config` is
sidecar-RW / workspace-RO ("integrity by mount", US-4b) — contention is structurally
impossible there. The pi leg's flat shared dir was the asymmetry.

## The fix — three layers, one harness-agnostic mechanism

### Layer 1: symlink delivery (`pkg/agent/configdelivery` Store + farm arming)

The platform never writes into a directory the harness user can write. The render
target MOVES to a **sidecar-owned target dir** (`LLMSAFESPACES_AGENT_CONFIG_TARGET_DIR`,
wired by the controller on the pi sidecar to `/sandbox-runtime/agent-config/pi`,
created 0750 — the uid-2000 writer owns it, the pod's shared gid 1000 traverses and
reads, nobody else writes). The harness config paths (`/pi-agent/{models,auth,mcp,settings}.json`,
`APPEND_SYSTEM.md`, the model-resolution marker) become **symlinks to the targets**,
established ONCE at boot (`Ensure` — the sidecar is a native sidecar/init container and
its boot phase runs before the muxes serve, so the #857 stamp-before-read ordering rides
the startup probe) and re-checked per batch apply. **Apply itself writes ONLY the
targets** — never unlinks, renames, or creates inside the user-writable harness dir —
so cross-uid unlink contention is structurally impossible. `fileRemove` removes the
target and leaves the link (readers see ENOENT — absence is the delete).

Boot migration: a pre-existing REAL file at a link path (old flat-layout residue, or a
hostile/hand-written file) is **quarantined + replaced, loudly** — construction order
preserves the user's content contribution: `NewConfigWriter`'s `loadExisting` reads the
real files BEFORE the ensure quarantines them, so a hand-written settings.json's
non-platform keys survive into the first render.

The opencode leg keeps its mount-integrity shape in production (no farm env set), but
the SAME mechanism (`opencode.WithConfigStore`) exists and is exercised by the class
pins — one discipline for any harness; the seam (`AgentConfigWriter.Apply`) is
unchanged, only the render target moves.

### Layer 2: per-file fail-soft with typed, surfaced conflicts

Batch-level atomicity was the wrong granularity. `renderLocked` now applies EVERY
writable entry; a refused/failed entry folds into a typed `agent.ConfigFileConflict`
(closed reason set: `cross_uid_unreplaceable` | `write_failed`) on the store's ledger;
`Apply` returns `*agent.ConfigApplyError` (`errors.Is` → `agent.ErrConfigEntryConflict`)
with restartRequired still truthful for what landed, and the sources are NOT rolled
back on that class (the level-triggered retry must re-render the same intent or the
entry can never converge). The batch pipeline treats the typed error exactly like the
materializer's `ErrPartialFailure`: the other entries' state holds, the response
carries the structured `conflicts` array, the rev anchor stays unset (the retry
converges the conflicted entry — with the escalation available, one retry is the
usual convergence). Silence is pinned red:

- **healthz**: a warning line per conflict (`agent-config conflict: settings.json at
  /pi-agent/settings.json (cross_uid_unreplaceable) — foreign file quarantined to …`)
  + the structured `configConflicts` field; the controller relays the warning lines
  into the AgentHealthy condition message the user sees.
- **CRD**: `Workspace.status.secretsDelivery.configConflicts[]` (file, path — the
  ORIGINAL location of the foreign file —, reason, quarantinedTo), mirrored from the
  healthz scrape alongside the existing SecretsDelivery fields; cleared on
  unreachable-pod like every evidence-bearing field there.

### Layer 3: cross-uid quarantine escalation

On a typed cross-uid conflict the store NEVER self-serves a rename it is not
POSIX-entitled to: it escalates via `agent.ForeignEntryQuarantiner` to the **uid-1000
supervisor side** — the control socket's new `agent_config_quarantine` method (served
by BOTH supervisor arms: `managedProcAdapter`/`piSupervisorProc` →
`quarantineForeignFile`, a same-dir atomic rename into `.agentd-quarantine/`,
ownership and mode preserved, nanosecond-stamped collision-safe name) in sidecar mode;
the same function in-process in single-container mode (agentd IS the uid-1000 side
there). The two uids cooperate instead of deadlocking: the writer never gains
foreign-file rights, the supervisor does the rename, the conflict record surfaces the
pair (original path + quarantine destination), and the entry retry lands the
platform-owned file. At sidecar boot the supervisor is not up yet (the main container
starts after the sidecar answers healthz) — the escalation fails, the conflict is
recorded, and the batch pipeline's ensure-before-Apply retries it once the socket
answers. The direct-rename-first attempt covers the writer's own residue (old-layout
files written by the same uid) and any EPERM/EACCES refusal falls through to the
escalation (the same-uid test process lands here too — that is what makes the
contract unit-testable).

## Files

- `pkg/agent/agentconfig.go` — the seam's new surfaces: `ConfigFileConflict` +
  reason consts, `ErrConfigEntryConflict`/`ConfigApplyError`, optional interfaces
  `ConfigConflictReporter` + `ConfigDeliveryEnsurer`, the `ForeignEntryQuarantiner`
  seam type. `Apply`'s contract is unchanged.
- `pkg/agent/configdelivery/` (NEW) — the Store: farm ensure (link per managed name,
  foreign-entry quarantine with escalation), target writes with the per-entry conflict
  discipline (typed conflict → quarantine → one retry), flat mode (no target dir — the
  single-container/mixed-fleet shape with layers 2+3 as defense in depth), the typed
  conflict ledger (ensure-origin records persist until re-derived; apply-origin records
  clear when the entry re-lands), the shared `AtomicWrite`.
- `pkg/agent/pi/configwriter.go` — `WithConfigStore`; every path routes through the
  store (write = target, read = harness path through the link); per-entry fail-soft in
  `renderLocked` (conflicted receipts mark the manifest → the landed-where-read check
  reports not-landed); `ConfigApplyConflicts`/`EnsureConfigDelivery`; no source
  rollback on the typed-conflict class.
- `pkg/agent/opencode/configwriter.go` — the same integration for its one entry
  (`agent-config.json`); rollback kept for the single-entry shape; the local
  `atomicRenameWrite` replaced by the shared `configdelivery.AtomicWrite`.
- `cmd/workspace-agentd/agent_config_delivery.go` (NEW) — the env knob
  (`LLMSAFESPACES_AGENT_CONFIG_TARGET_DIR`), the escalator resolution (control-socket
  client in sidecar mode; in-process otherwise), the armed constructors
  (`newPiConfigWriter`/`newOpenCodeConfigWriter` — construct, ensure, log loudly),
  `conflictSummary`.
- `cmd/workspace-agentd/config_quarantine.go` (NEW) — the uid-1000 supervisor side's
  `quarantineForeignFile`; wired on both supervisor arms (supervise_opencode.go,
  pi_supervisor.go).
- `cmd/workspace-agentd/control_socket.go`/`control_client.go` — the
  `agent_config_quarantine` method (capability-typed like vitalsProvider — older
  fakes/mixed-fleet binaries answer method_unknown) + `QuarantineAgentConfig` client.
- `cmd/workspace-agentd/secrets.go` — the pipeline: ensure-before-Apply (re-tries
  boot-time conflicts now that the supervisor is up), the typed-conflict branch
  (continue: land, stage, restart; no anchor), `applySecretsOutcome.conflicts`.
- `cmd/workspace-agentd/resync_secrets.go` — the response carries the typed conflicts
  (loud 500 like the materialize-partial precedent, + the structured array).
- `cmd/workspace-agentd/healthz.go`/`server.go` — the conflict snapshot
  (`agentConfigConflictSnapshotFor` off the runtime writer, the
  `agentd.AgentConfigConflict` wire type) + one warning line per conflict.
- `pkg/agentd/types.go` — `AgentConfigConflict` + `HealthzResponse.ConfigConflicts`.
- `pkg/apis/llmsafespaces/v1/workspace_types.go` + zz_generated.deepcopy.go + both CRD
  yamls (helm + deploy/flux, identical) — `SecretsDeliveryStatus.ConfigConflicts[]` /
  `AgentConfigDeliveryConflict`, schema + deepcopy, bound from birth (the repolint
  crd-drift class).
- `controller/internal/workspace/health.go` — the mirror (any evidence-bearing branch
  + a conflicts-only branch, so a conflict surfaces even when spawn-env/relay evidence
  is absent); unreachable-pod clears it with the rest of SecretsDelivery.
- `controller/internal/workspace/agentd_sidecar.go` — the pi sidecar env arming
  (`LLMSAFESPACES_AGENT_CONFIG_TARGET_DIR=/sandbox-runtime/agent-config/pi`).

## Test evidence

Class-level pins, parametrized across BOTH harness writers
(`pkg/agent/agentconfig_crossuid_pin_test.go`):

1. `TestCrossUID_ApplyNeverTouchesUserWritableHarnessDir` — the harness dir chmod
   0555 (the sticky-bit refusal stand-in; root-skipped per the repo convention) and
   Apply still lands — born-red on the flat writers (their writes live in the harness
   dir). Harness entries are exactly the farm links.
2. `TestCrossUID_HostileFileAtLinkPath_QuarantinedAndPlatformFileLands` — the
   escalation is CALLED with the original path, the user's bytes survive at the
   quarantine destination, the typed record carries both ends, and the next pass lands
   the link + the platform render — born-red pre-fix (no escalation, no quarantine, no
   link).
3. `TestCrossUID_ForeignFileNeverBlocksOtherEntries_LoudConflict` — the App-key
   starvation shape: settings.json conflicted, auth.json/models.json land; the conflict
   is surfaced on the reporter with the original path; convergence once the escalation
   becomes available.

Store unit pins (`pkg/agent/configdelivery/configdelivery_test.go`): farm creation
(0750 + links + idempotence), own-residue direct quarantine, hijacked-symlink
replacement, escalation-denied-then-converges, farm target writes under a conflicted
link, flat-mode quarantine-then-retry, flat-mode typed conflict without escalation,
fileRemove removes the target not the link.

Pipeline/surface pins (`cmd/workspace-agentd/agentconfig_crossuid_batch_test.go`):
`TestCrossUIDBatch_AppKeyStarvation` [pi, opencode] — a conflicted entry is a loud
partial 500 with the structured conflicts array while the env-secret entry delivers
and (pi) the App key lands in auth.json; `TestCrossUIDBatch_HealthzWarningLineAndField`
[pi, opencode] — the warning line + the configConflicts field off the real handler
route; the control-socket quarantine round-trip (both procs, the mixed-fleet
method_unknown) + the supervisor-side `quarantineForeignFile` (regular file, symlink
as link, preserved bytes, collision-safe).

Controller pins: `health_config_conflict_test.go` (the CRD mirror, the
conflict-only branch, the no-conflict cleanliness, unreachable-pod clears) and
`agent_config_target_env_test.go` (the pi sidecar env arms the farm; the opencode
sidecar does not).

Existing pins updated to the new doctrine (documented in-place): pi's
`TestApply_FailedStagedMCPApply_RollbackKeepsLeaveAloneContract` (the staged Apply's
other entries now LAND — the incident's demand; the leave-alone contract keeps its
real guard), opencode's `TestApply_WriteFailure_ReturnsErrorNoRestart` (the refused
write is the TYPED conflict, not a raw rename error). Empirical born-red evidence
(the throwaway pre-fix probe, deleted after capture): on pre-fix code the refused
settings.json fails the WHOLE render and auth.json NEVER LANDS — the starvation
verbatim; the class pins are born-red at the interface level (the surfaces they
demand did not exist).

## Test results (this worktree, uid 1000 sandbox)

- `go build ./...` green; `make fmt-check` green; `go vet` green on touched packages.
- `pkg/agent/...`, `pkg/agentd/...`, `pkg/apis/...`, `controller/internal/workspace/`,
  `cmd/workspace-agentd/`: all green EXCEPT the pre-existing sandbox classes, verified
  identical on pristine main (git-stash runs): `TestPiRefreshEnv_*`,
  `TestPiSupervisor_SetSpawnEnvStores`, `TestPiChildCmd_ParentWinsOnDeltaConflict`
  (ambient-env pollution — the sandbox's real GH_TOKEN shadows the tests' env
  assertions), `TestSupervisePiSubprocess_*` (subprocess signal handling in the
  sandboxed TTY-less environment).
- `api/internal/app/`: green in isolation on this branch; the board-timeline pins
  (`TestPin_2100_...`, `TestPin_2118_...`, `TestIntegration_AskNotify_...`) flake
  2-3/8 under repetition in this sandbox — **verified the same flake rate on pristine
  main (2/8 base runs failed with identical messages: "no rows in result set" /
  "board: task … not found")** — pre-existing DB-timing flakiness, untouched by this
  diff (nothing in api/ was modified).

## Review rounds 2–3 (AI reviewer, CHANGES_REQUESTED @ de92f2f9e / 1df4c73a9) — fixed

Round 1's convergence finding verified FIXED by the reviewer's own mutation run; three
new findings, all addressed:

1. **`qdir-symlink-chmod-escapes-harness-dir` (security, sim-validated by the
   reviewer):** MY round-1 fix introduced it — the explicit `os.Chmod(qdir, 0770)`
   FOLLOWS a tenant-planted `.agentd-quarantine` symlink (MkdirAll is a silent no-op
   through it), flipping the planted target (e.g. the sidecar-owned render-target
   dir) to group-rwx 0770 — the tenant's own shared gid — handing it write on the
   platform's agent-config delivery and bypassing the farm's integrity model. FIX:
   `configdelivery.EnsureQuarantineDir` (exported, shared by BOTH escalation sides):
   Lstat the qdir FIRST — absent → MkdirAll 0770 + explicit chmod; a REAL dir →
   best-effort group-write admission; a NON-DIR (symlink/file) → REFUSE loudly
   ("hijacked path — refusing to chmod or write through it"). Both the initial prep
   AND the heal-retry chmod route through it (never through a link). The store's
   refusal lands in the loud write_failed branch (retried every pass until the user
   removes the planted path). Pins born-red verified RED pre-fix / GREEN post:
   `TestQuarantineMove_PlantedQdirSymlink_TargetModeUnchanged` (the move refuses, the
   planted target's mode is untouched, no bytes land inside it),
   `TestStore_EnsureFarm_PlantedQdirSymlink_LoudUnresolvedConflict` (the Ensure path
   records the loud unresolved conflict, the foreign file stays put), and the
   supervisor twin `TestQuarantineForeignFile_PlantedQdirSymlink_Refused`.
2. **`cited-pin-name-mismatch` residue (docs-truth):** one PR-body citation still
   read `TestCrossUIBatch_HealthzWarningLineAndField` — corrected (the worklog's
   citations were already right; the claim now matches the PR body).
3. **`app-auth-sh-undocumented-scope` (style):** the App-auth helper was swept into
   the review-fix commits by `git add -A` — WRONG (it is session tooling, not
   deliverable). Removed from the repo entirely; it lives OUTSIDE the worktree
   (`/home/sandbox/.app-auth.sh`, not shipped). The App-auth mechanism stays
   documented in the continuation record above; no repo file carries it.

Post-fix verification: configdelivery + agentd quarantine/cross-uid pins green
(born-red → green), vet clean; full gates re-run below.

## Review round 1 (AI reviewer, CHANGES_REQUESTED @ 28d1ad6bc) — fixed

Two findings, both addressed:

1. **`quarantine-qdir-uid-blocks-escalation` (correctness, kernel-validated by the
   reviewer in a two-uid container sim):** the store's `quarantineMove` created
   `.agentd-quarantine/` 0750 (sidecar-owned, group r-x — NO group write) before
   escalating, so the uid-1000 supervisor's rename into the sidecar-created dir was
   denied EACCES on every pass — the cross-uid conflict never converged and the resync
   retry loop persisted (the incident's non-convergence, louder). The pins missed it:
   every escalation was faked or same-uid. FIX (both sides of the escalation):
   - `quarantineDirPerm` 0750 → **0770** (group rwx, no world bits) in BOTH
     `pkg/agent/configdelivery` and `cmd/workspace-agentd/config_quarantine.go` —
     the shared gid 1000 admits BOTH uids' renames, whoever created the dir
     (the codebase's own cross-uid convention, agentd_sidecar.go "dirs 0770").
   - Explicit `os.Chmod` after `MkdirAll` — the mkdir perm rides the process umask
     (022 silently degrades 0770 to 0750); best-effort on a foreign-owned dir (the
     refusal surfaces through the rename, never swallowed).
   - Heal-retry: on an `IsReplaceDenied` rename refusal, chmod the qdir once and
     retry (the `.retry` suffix doubles as the collision disambiguator) — heals a
     pre-fix-era 0750 dir this uid owns; a foreign-owned dir heals on its owner's
     pass. `isReplaceDenied` exported as `configdelivery.IsReplaceDenied` (the
     classification is shared by both sides).
   - Pins (born-red, verified RED pre-fix / GREEN post): `TestQuarantineMove_QdirGroupWritable`
     (the store-created qdir is group-rwx, no world bits) and
     `TestQuarantineForeignFile_UnwritablePreExistingQdir` (a pre-existing 0550
     qdir — the reviewer's suggested pin — heals and lands the move). The kind-layer
     dual-uid pin belongs to the e2e lane (no kind in this sandbox); the reviewer's
     own two-uid sim is the kernel-level evidence, the unit pins carry the contract.
2. **`cited-pin-name-mismatch` (docs-truth):** the worklog + PR body cited
   `TestCrossUIBatch_AppKeyStarvation`/`TestCrossUIBatch_HealthzWarningAndField` —
   the actual pins are `TestCrossUIDBatch_AppKeyStarvation` and
   `TestCrossUIDBatch_HealthzWarningLineAndField`. All citations corrected (worklog
   + PR body).

Post-fix verification: pkg/agent/... green; cmd/workspace-agentd full suite green save
the 8 documented pre-existing sandbox classes (skip-listed run ok 480s); fmt-check
green.

## Review round 4 (AI reviewer, CHANGES_REQUESTED @ 028737103) — fixed

All three round-2/3 findings independently mutation-verified FIXED by the reviewer; one
new finding in the same exploit family:

**`qdir-plant-race-between-lstat-and-chmod` (security):** the Lstat guard is a
check-then-act PATH sequence — `os.MkdirAll`'s internal stat and the follow-on chmod
resolve a symlink planted inside the microsecond window, and a refused pass creates
nothing, so a sustained plant loop re-arms the coordinate until it wins (the reviewer's
campaign-economics analysis; win probability on the order of tens of percent per loop).
FIX — fd discipline in `EnsureQuarantineDir`, shared by both escalation sides:
- `O_NOFOLLOW|O_DIRECTORY` open resolves the coordinate ATOMICALLY at the kernel — a
  planted symlink (standing or mid-flight) fails the open and is refused, never chmoded
  or written through (validated empirically in a sandbox probe: `O_CREAT|O_DIRECTORY`
  is EINVAL on Linux, so creation rides `os.Mkdir` + the NOFOLLOW open — a sticky
  parent denies the tenant a post-create swap of our dir, and a pre-create plant loses
  at the open).
- `fchmod` on the held FD (never a path chmod) — 0770 group-write admission, best-effort
  on foreign-owned dirs.
- the entry's rename rides `unix.Renameat(AT_FDCWD, path, dirfd, base)` — the
  destination is addressed by the verified dir fd, not re-resolved through the
  plantable path.
- born-red seam pin `TestEnsureQuarantineDir_PlantedMidFlight_TargetModeUnchanged`:
  the injectable `quarantineRaceHook` (nil in production) swaps the armed dir for a
  planted symlink between arming and rename — born-red verified (pre-fix the rename
  followed the link and the bytes landed in the victim; post-fix the victim's mode is
  untouched and empty, the move landing via the held fd or failing LOUDLY — the
  dead-invariant variant logs the refusal), with the three deterministic planted-symlink
  pins staying green as the first layer.

Post-fix: pkg/agent/... green; cmd/workspace-agentd full suite green (skip-listed
sandbox classes only); vet + fmt-check green; `go mod tidy` no-op (x/sys already
direct).

## Hand-off

PR (this branch) iterating with the AI reviewer; never self-merged — the orchestrator
(session surging-lavender-feels) receives the adjudication packet.

## Re-claim continuation record (2026-12-14, claim a12cf96f-3603-4640-bebd-5d6e1d1a5aed)

The prior attempt (claim e5f2dc7b-…) died after committing but before pushing — the
orchestrator's salvage note ("no salvageable prior work") was stale: commit aa85fb3cd
with the full diff + this worklog was already on the branch. Continuation steps:

- Assumption "the committed state is coherent and green" — validated: `go build ./...`
  green, `make fmt-check` green, all touched packages green except the documented
  pre-existing sandbox classes; re-verified the `TestPiRefreshEnv_*`/
  `TestSupervisePiSubprocess_*` classes fail identically on pristine `0d575da0d`
  (throwaway worktree) — pre-existing, untouched by the diff.
- App identity (Rule 0b): no helper existed; minted RS256 App JWT from
  `/home/sandbox/.secrets/` → installation token (installation 170016003) via the
  GitHub API; the ambient GH_TOKEN PAT never used for git/gh. Note: the installation's
  permission set does not include explicitly-requestable `contents:write`/`pull_requests:write`
  grants — the token must be minted WITHOUT the permissions body (defaults to the
  installation's granted set); first mint attempt 422'd on that.
- origin/main had advanced 20 commits since the branch base (0d575da0d → 77451704c);
  merge-tree clean (0 conflicts) — pushed without rebase.
- **Rebase bounce (orchestrator, 2026-12-14):** main moved further (#2312 model-resolution
  fail-loud contract + the #2307 model hierarchy + 0.44.45) into the same files. Rebased
  onto origin/main @ 50ac2b90d; conflicts composed BOTH intentions:
  - `pkg/agent/pi/configwriter.go` `writeModelResolutionMarker`: main's marker contract
    preserved VERBATIM (the no-source removal gate — only `w.modelCleared` evidences heal;
    the materialize chain owns deliberate removals) with the removal itself routed through
    the store (`RemoveEntry` when the marker rides the farm, `removeIfExists` for an
    overridden out-of-farm path) — the #2312 contract lives INSIDE the store architecture.
  - `pkg/agent/opencode/configwriter.go`: main's `resolveModelLocked` + `availableCatalog`
    survive untouched; the render tail composes the store-routed write
    (`store.WriteEntry`) in place of main's direct `atomicRenameWrite` call; the local
    `atomicRenameWrite` helper is deleted (main's sole call site was the replaced tail;
    the branch replaces the helper with `configdelivery.AtomicWrite` via the store).
  - `pkg/agent/agentconfig.go`: the `errors` import (both sides additive — mine kept).
  - CHANGELOG.md / COORDINATE.md: keep-both (main's [Unreleased] entries + my Fixed
    section; main's board rows + my row). NOTE: main itself carries duplicated
    `## [0.44.45]`/`## [0.44.44]` release headers (pre-existing on origin/main, visible
    at `git show origin/main:CHANGELOG.md`) — left untouched, out of this story's scope.
- Post-rebase verification: `go build ./...` green; `pkg/agent/...` all green (main's
  #2312 marker-contract tests pass against the composed store contract); pkg/agentd +
  apis + controller green; cmd/workspace-agentd green save the SAME 8 documented
  pre-existing sandbox classes (skip-listed run: ok 486s); `make fmt-check` green.
- Branch pushed (App identity); **PR https://github.com/lenaxia/LLMSafeSpaces/pull/2331**
  opened — iterating with the AI reviewer (the `pr-review` workflow, github-actions[bot]
  SHA-stamped verdicts).

## Round-6 response + final rebase (2026-12-14, continuation)

- **Round-6 verdict (reviewer, 12:05Z, head e6d36f617):** all seven prior findings
  verified FIXED by reading code; two NEW lint-gate findings, both verified with a
  targeted `golangci-lint` v2.16.0 run on the head:
  - `qdir-defer-close-errcheck-lint-red` (correctness): the bare `defer qf.Close()` at
    both escalation sides (configdelivery.go:552, config_quarantine.go:74) is
    errcheck-flagged. Fixed with the repo's documented suppression convention
    (`.golangci.yml`: `//nolint:lintername // reason`) — the dir handle carries no
    buffered state, the `Renameat` error is the signal; the explicit-ignore
    `_ = rf.Close()` heal-path form is untouched. Same form as
    `pkg/board/subscriptions.go`'s production defer-closes.
  - `qdir-gosec-g301-mkdir-0770` (correctness): gosec G301 on the 0770
    `os.Mkdir(qdir, quarantineDirPerm)` — the mode is the deliberate round-1
    convergence design (group-rwx admission for the escalation's other uid); a 0750
    mkdir would re-wedge the escalation (the round-1 bug class). Fixed with a justified
    `//nolint:gosec` directive carrying that rationale inline, never a mode change.
- **Final rebase (orchestrator handoff, 2026-12-14):** main advanced past the prior
  rebase base (78f9a8217 → bf1dbe38e, 5 commits — #2336/#2337/#2323 docs + canary +
  worklog lanes; NO pkg/agent overlap, merge-tree clean). The handoff's semantic
  composition (the #2312 marker contract inside the store architecture; the #2307
  `resolveModelLocked` untouched) was landed in the prior rebase onto 78f9a8217 and is
  intact at the new base: `pkg/agent/pi/configwriter.go` keeps the marker contract
  guarded behind `w.modelCleared` inside the `RemoveEntry` store routing;
  `pkg/agent/opencode/configwriter.go` keeps `resolveModelLocked` untouched with the
  store-routed write mechanics composed around it.
- **Post-rebase verification (all green together):** `go build ./...`;
  `pkg/agent` + `pkg/agent/configdelivery` + `pkg/agent/pi` + `pkg/agent/opencode`
  + `controller/internal/workspace` + the cmd/workspace-agentd pin suites
  (`TestCrossUID*`, `TestQuarantine*`, `TestEnsureQuarantineDir*`, `TestHealthz*`,
  `TestAgentConfig*`, `TestApply*`) — mine AND #2312's marker-contract pins
  (`TestApply_ModelResolutionWarningParity` incl. the cleared_model subtest,
  `TestConfigWriter_MarkerDefaultsInsideAgentDir`, `TestModelSelection_FullyQualifiedForm`)
  pass together; `golangci-lint` v2.16.0 → 0 issues on every PR-touched package
  (configdelivery, cmd/workspace-agentd, pkg/agent/..., controller workspace, agentd,
  apis); `gofmt -l` → 0 unformatted (fmt-check green). The injected CI govulncheck
  failure (GO-2026-7051/7052, x/net@v0.62.0 + go1.26.11 stdlib) is the recorded
  pre-existing main-tip condition — the diff touches no go.mod/go.sum.

## Post-merge closure (2026-12-15, claim 75ce286e — the rebase-completion handoff executed)

- **PR #2331 merged**: the AI reviewer APPROVED (2026-12-14T17:00:42Z, round 7 = the
  round-6 response accepted); merged 2026-12-14T17:15:15Z by the orchestrator hand-off
  flow → merge commit `ca9f00a463` onto `bf1dbe38e`. The task row was left `in_progress`
  by the dying prior session; this record is the closure leg.
- **Post-merge verification on current main HEAD (`de1ad63be`, 0.44.50 — my merge plus
  the #2349/#2352 pi-incident fixes landed on top)**, detached checkout in this worktree:
  - `go build` on every PR-touched package tree: OK.
  - `go test ./pkg/agent/ ./pkg/agent/configdelivery/ ./controller/internal/workspace/`:
    green (300s/73s suites) — the both-writer cross-uid pins (`TestStore_*` farm family,
    `TestCrossUID_*`), the #2312 marker-contract pins, and the #2307 hierarchy pins all
    green together on the merged state.
  - `cmd/workspace-agentd` class pins in a clean (CI-like) environment:
    `TestCrossUIDBatch_AppKeyStarvation`, `TestCrossUIDBatch_HealthzWarningLineAndField`,
    `TestQuarantineForeignFile_*`, `TestCrossUIDBootMatrix_*`, the healthz family, and
    `TestMaterializePi_*` / `TestPiRefreshEnv_*` — green.
  - main HEAD CI: `Test (full suite, race detector): success`, `Test (-short, coverage):
    success`, `Lint: success` (the only red is the unrelated npm-publish infra check).
- **Environment artifact found and diagnosed (NOT a code defect — recorded for the next
  worker running the suite on a live workspace host):** running `go test` from a shell
  that inherits the live workspace env poisons two test families:
  1. `LLMSAFESPACES_AGENT_CONFIG_TARGET_DIR=/sandbox-runtime/agent-config/pi` leaks into
     fixtures that don't override it → the farm target resolves to the LIVE uid-2000
     sticky-bit dir → the uid-1000 test process gets the EPERM rename denial — the
     incident class itself, reproduced as test contamination. Clean env → green.
  2. The live `GH_TOKEN`/`LLMSAFESPACES_CALLER_SESSION`/`PI_*` values leak into
     spawn-env assertions (`pi_spawn_env_2245_test.go`) → derived-rev and
     contains/not-contains assertions see real values. Clean env → green.
  3. `TestSupervisePiSubprocess_{GracefulShutdown,RepeatSignalExitsAtOnce}` bind the
     fixed control port 4099, which the LIVE pid-1 `supervise-pi` of this workspace
     holds (`bind: address already in use` is in the test log as the direct cause);
     they are pre-existing, unrelated to this change, and green in CI.
  Clean-env protocol: `env -i` with only HOME/PATH/GOROOT/GOPATH/GOCACHE/GOTMPDIR
  (the CI container has none of the workspace env — hence the merged PR's green runs).
