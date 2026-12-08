# Worklog: #2226 — pi file-class secret delivery (SSH keys + git-credentials to the uid-1000 home)

**Date:** 2026-12-07
**Session:** Implementation for issue #2226 (task tsk-atomic-brochure-sings, epic #2164 — pi S2/S3 platform-side integration).
**Status:** Complete

---

## Objective

Issue #2226. On pi-harness workspaces the sidecar's materializer STAGES file-class
credentials (ssh keys + config, git-credentials, secret-files) but nothing ever
delivers them to the uid-1000 home: `~/.ssh` (the init-fs symlink to
`/sandbox-runtime/rt/ssh`) stays empty, `~/.git-credentials` dangles as a symlink
to a target nobody writes, SSH authentication fails — while `secrets_resync`
reports converged (a permanent silent degrade; live investigation in pi
workspace 08d4585f).

Root cause: the opencode supervisor owns file-class delivery
(`refreshFiles → filesPuller → delivery.apply`); the pi supervisor explicitly
opted OUT (`piSupervisorProc.RefreshFiles` returned the empty pair — "the
ConfigWriter handles it") but the pi ConfigWriter only handles PROVIDER-class
credentials (models.json, auth, relay, MCP).

**Deliverable:** a uid-1000 file puller at spawn + credential reload (same
applier as opencode's path), with honest rev/typed-reason reporting.

## Design

### The shared core — `pullAndApplySpawnFiles` (spawn_files_pull.go)

One pull+apply pass extracted from opencode's `managedProcAdapter.refreshFiles`
so BOTH harness supervisors use the same code path: pull the staged manifest
(`/v1/spawn-files`, §D1 Basic credential), apply it through `fileDelivery.apply`
(the uid-owned applier with the ledger-scoped reset), and return a typed
outcome — `(rev, anchor, reason, err, applyFailed)`: the terminal revision over
what THIS process applied (anchored served prefix + self-computed hash, I4),
or the typed degrade reason with the last-good delivered set kept. Callers own
state, transition logging, and locking. `managedProcAdapter.refreshFiles` now
delegates (byte-for-byte behavior; the log-string pair and state transitions
preserved via `applyFailed`).

### The pi twin — `piSupervisor` (pi_supervisor.go)

- **Fields**: `filesPuller`, `delivery`, `pullCtx` (the supervisor lifetime
  context, set in `runSupervisePiCommand` before the control socket serves —
  no write/read race), plus the `filesMu`-guarded last-good state
  (`filesRev`, `servedFilesRevAnchor`, `filesReason`).
- **Three delivery points** (issue sketch items 1–3):
  1. *Boot ordering*: `run()` calls `sup.refreshFiles()` before the
     boot-attach loop — the consuming-uid deliver at boot, before any child
     and before the socket can report state.
  2. *At child spawn*: `piSpawnConfig.beforeSpawn func()` runs before EVERY
     child build in `supervisedPiChild.supervise()` (each generation: first
     attach, crash respawn, watchdog restart) — the preSpawn translation,
     executed outside the loop's mutex (bounded I/O must not block
     restart/state readers; the loop re-checks `stopRequested` under the lock
     so a stop landing during the pull returns instead of spawning).
  3. *Credential-change reload*: the sidecar's existing calls
     (the boot-race heal loop + the file-class batch leg of
     `applySecretsOutcome`) already reach `refresh_files` on the pi control
     socket — they now land on a real implementation.
- **Honest state** (issue sketch item 2): `piSupervisorProc.RefreshFiles`
  returns the applied rev or the typed reason — never the silent empty pair;
  `SpawnEnvState` reports `files_rev`/`spawn_files_reason`/`Degraded` (env
  family stays unclaimed: pi children take provider credentials from the
  agent-dir files, never a spawn-env delta). A pull failure logs the
  reason TRANSITION and latches the reason; the next pass heals.
- `Restart` stays the honest `(false, false)`: provider-class changes apply
  through the ConfigWriter seam, file-class changes need no restart (children
  read files at tool-invocation time).

### What deliberately did NOT change

- The opencode spawn/env contract on pi (`SetSpawnEnv` still accepted-not-
  injected; `SpawnEnvState`'s env fields stay zero — mixed-fleet decode
  "unreported", never a delivered revision).
- The delivery roots/ledger/mode contracts — inherited verbatim from the
  shared applier (revocation = ledger−manifest; user-owned files in the same
  dirs survive).

## Verification

- **Born-red + mutation-verified** (`pi_spawn_files_2226_test.go`): with the
  pull disabled (the pre-fix behavior injected), 5 of 6 pins fail —
  `TestPiRefreshFiles_DeliversSSHKeyAndGitCredentials` (THE acceptance pin:
  the real delivery topology — init-fs symlink farm + fake `/v1/spawn-files`
  mux — asserts `~/.ssh/id_ed25519` and the `~/.git-credentials` target
  exist with 0600 modes after spawn, config.d materializes, bytes are the
  staged canonical bytes, and RefreshFiles reports the anchored rev),
  `..._RevocationHealsThroughTheSymlink` (empty manifest revokes exactly the
  delivered set; user-owned known_hosts survives; the symlink itself is
  untouched), `..._ReportsTypedDegradeNotSilentEmpty` and
  `..._NoCredentialIsTypedNotSilent` (the silent-degrade fix),
  `TestNewPiSupervisorFromEnv_WiresFileDelivery` (construction seam). The
  sixth (`TestPiChildSpawn_RunsBeforeSpawnHookEveryGeneration`, the
  before-spawn hook across generations against the re-exec'd fake pi child)
  counts hook invocations by design — the construction pin covers its
  wiring.
- `go build`, `go vet`, `gofmt -l` clean; `golangci-lint` on the changed
  package: zero findings in changed files (two remaining findings are
  pre-existing in #2222's files at HEAD under the local 2.13.1 linter).
- Full `cmd/workspace-agentd` suite: green except
  `TestSupervisePiSubprocess_{GracefulShutdown,RepeatSignalExitsAtOnce}` —
  a PRE-EXISTING environment collision (verified failing on the base commit
  with my changes stashed): the exec-level test's supervise-pi binds the
  default control socket 127.0.0.1:4099, which this pod's REAL supervisor
  (PID 1) holds. Not a regression; the tests pass in CI where 4099 is free.

## Incident note — the shared-tree stash race (23:20 UTC)

Mid-verification, a concurrent session (the #2227 worker) and this session
crossed `git stash push/pop` operations on the shared `.git` stash stack: my
WIP was consumed by their pop (recovered: they re-stashed it with a rescue
message and a byte backup at `/tmp/opencode/2226-rescue/`; I had also
exported a patch). Work continued in an isolated `git worktree`
(`/tmp/opencode/2226-tree`), the rescued stash entry was dropped after the
commit landed, and the shared tree was left at their HEAD. Lesson recorded:
no `git stash` on a shared `.git` while multiple sessions are live — commit
to the branch (or worktree) instead.
