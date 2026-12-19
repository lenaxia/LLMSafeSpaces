# Worklog: the 0.44.47 models incident — the pi config links owned by the wrong uid (fs.protected_symlinks)

**Date:** 2026-12-14
**Session:** ws b7e9c337 surging-lavender-feels (the live report) / issue #2348
**Status:** Complete (branch `fix/pi-models-symlink-delivery` from `origin/main` @ 6f1f3695b)

---

## Objective

Issue #2348: every pi-harness workspace lost its model dropdown at the v0.44.47 roll ("could not load models", `models: []` from the platform API, the session's default model unresolvable). Diagnosed live, fixed, pinned, rolled out.

## The incident (live-verified, not guessed)

- `GET /api/v1/workspaces/{id}/models → 200 {"models":[]}` — the pi bridge's own `get_available_models` answers empty; the api relays it faithfully.
- A fresh pi child spawned as uid 1000 prints the exact failure: `models.json error: EACCES: permission denied, open '/pi-agent/models.json'` + `Warning: No models available.`
- The config is COMPLETE: models.json carries thekaocloud (the relay API key + 7 models) + opencode-relay (33 free models); settings.json carries the default `thekaocloud/glm-5.3-flash`. The failure is purely the read path through `/pi-agent`'s symlinks.
- `get_state` on the live session: `model: {id: unknown, provider: unknown, ...}` — the unresolvable default, the sends' failure mode.

## Root cause — the kernel rule the symlink design missed

`/pi-agent` is the emptyDir default: world-writable + sticky (1777, root-owned). Linux's `fs.protected_symlinks` (default-on sysctl hardening) denies every uid except the dir owner (root) or the LINK's owner from following a symlink there — whatever the target's group bits. #2331 created the links as the uid-2000 sidecar; the pi agent runs as uid 1000 → EACCES on every read through them. Verified empirically on the pod: a symlink I create in /tmp to the same target reads fine; the sidecar's links EACCES; the direct target path reads fine. (Before .47 the sidecar wrote real files, group-readable — the harness read them fine.)

Second latent defect in the same seam: the pi writer's `loadExisting*` read through the HARNESS paths — a writer construction that cannot follow the links (or before the links exist) seeds EMPTY sources, and the boot stamp's Apply would wipe the rendered config (the empty-seed wipe class).

## The fix

1. **Link ownership → the uid-1000 supervisor** (`configdelivery.Store.DeferLinkCreation`): the uid-2000 sidecar's store defers — it renders targets, quarantines residue, self-cleans its own stale links, and NEVER creates a link; the supervisor's store creates and owns the links. The supervisor's boot step (`runSupervisePiCommand`, before any child spawns) constructs the runtime writer — whose store-ensure creates the links as its own uid (the follower's) — then seeds from the targets and stamps.
2. **The writer's read coordinate → the TARGET in farm mode** (`Store.ReadPath`): the five `loadExisting*` accessors route through it — writer seeding never depends on link followability; the empty-seed wipe class is gone (pinned: the farm-mode writer with NO links seeds + round-trips the live config).
3. **The target dir 0750 → 2770+setgid** (umask-proofed with an explicit chmod — the quarantine dir's own lesson): BOTH render sides write (the sidecar at boot, the uid-1000 runtime re-renders).
4. **The foreign-link class is loud**: a link pointing at our target but owned by another uid records `agent.ConfigConflictForeignLink` (typed, healthz + the CRD surface) — the sticky dir makes it unresolvable in-process; silence would hide a repeat.
5. **Controller wiring**: the main container gains the same `LLMSAFESPACES_AGENT_CONFIG_TARGET_DIR` env (the link-owning side); both wiring comments rewritten to the ownership rule.

## The pins

- `TestStore_DeferredLinkCreation_NeverCreatesLinks` — the sidecar shape creates NO links (born-red on the 0.44.47 tree: the store's ensure created them).
- `TestStore_DeferredLinkCreation_SelfCleansOwnStaleLinks` — pre-fix residue owned by the deferred side is removed so the supervisor recreates it.
- `TestStore_Ensure_ForeignLinkRecordsLoudConflict` — the foreign-owner branch (via the `currentUID` seam; the kernel rule itself was verified live): every foreign link surfaces loudly, is never unlinked by the non-owner.
- `TestStore_EnsureFarm_CreatesLinksAndTargetDir` (updated) — 2770+setgid, and the follower-side property: the link owner READS THROUGH its own link inside a sticky world-writable dir (the incident's exact read shape, in-kernel).
- `TestNewPiConfigWriter_LinkOwnershipByMode` — the agentd wiring: sidecar mode defers, supervisor mode creates + follows (readable through the link).
- `TestConfigWriter_LoadExisting_SeedsFromTargetsInFarmMode` — the ReadPath routing: no links, sources still seed from the targets, the Apply round-trip preserves the live config (the empty-seed wipe pinned red).

## Validation

- `go test ./pkg/agent/configdelivery/ ./pkg/agent/pi/ ./cmd/workspace-agentd/` green; the full `./pkg/... ./controller/... ./api/...` sweep green (one known load-timing flake in `TestRollbackDrill_UnderLoad`, passes isolated, untouched by this change).
- `golangci-lint run --timeout 10m` — 0 issues.
- Live-probe evidence for every claim: the EACCES reproduction, the complete config contents, the kernel rule's empirical discrimination (own-link vs foreign-link vs direct), the api's faithful `models: []` relay.

## Rollout

PR → review → merge → release v0.44.48 → GitOps bump → live verification: the pi pod's `get_available_models` non-empty, the workspace's models dropdown populated, the session's default model resolved.

## Review round 0 (CHANGES_REQUESTED → fixed, 5 findings: 1 security, 2 correctness, 1 robustness, 1 test-integrity) + the CI red

- **CI red (mine)**: the boot step's password read exited fail-closed BEFORE the missing-binary ladder's own check — `TestSupervisePiSubprocess_MissingBinaryFailsLoudly` got the password FATAL instead of "not found". The step became LINKS-ONLY (`newPiConfigWriter` — no Apply, no password) and finally `ensurePiSupervisorConfigLinks` (a bare store pass).
- **`target-dir-groupwrite-tamper` (security)**: 2770 granted the uid-1000 agent unlink/replace on the credential-bearing targets, and the tamper self-persists through the target-side seeding. REVERTED to 0750 — ONE render uid (the sidecar's); the supervisor's boot pass is LINKS-ONLY by design (its stamp was a redundant duplicate of the sidecar's startup-probe-gated render). Pinned: `TestSupervisorBootEnsure_DoesNotWriteTargets` (byte-identical targets + mtimes) + the 0750 assertions restored.
- **`target-dir-chmod-false-conflict` (correctness)**: the unconditional chmod records 5 false `write_failed` conflicts per supervisor pass (a non-owner's chmod EPERMs even on a correct dir). Fixed: stat-first — the chmod fires only on a real mode mismatch (the umask lesson). Pinned: `TestStore_Ensure_ChmodSkippedWhenModeAlreadyCorrect`.
- **`foreign-link-surface-missing` (correctness)**: the claimed healthz/CRD surface did not exist (the supervisor's store was boot-local). Fixed: the full legacyScrub-mirror chain — the `supervisorLinkConflicts` global → the control socket's `status` (`config_link_conflicts`) → `controlClient`'s decode → `supervisorStatusStore.linkConflicts` → `applySidecarStatusMirrors` → `agentConfigConflictSnapshotFor` (merged with the writer's reporter set — one `configConflicts` field, both topologies, the same CRD mirror). Pinned: `TestForeignLinkConflict_SurfacesOnHealthz`.
- **`deferred-ensure-no-link-enforcement` (robustness)**: the per-batch-apply re-check had silently lost its enforcement legs. Fixed: the deferred pass RECORDS (never acts — the sticky dir forbids it) the hijack shapes: a real entry at a link path (the residue class), a link pointing elsewhere (the hijack class). The steady-state foreign-owned correct links stay silent (they ARE the supervisor's). Pinned: `TestDeferredEnsure_RecordsMidlifeLinkHijack`.
- **`controller-main-env-unpinned` (test-integrity)**: the main-container env (the link-owning side's arming) is now pinned — `TestPiMainContainer_ArmsAgentConfigTargetDir` + the opencode negative cell.

## r2 — the live .49 verification's finding: the pi lock-file write (the /tmp discipline)

The live .49 pod proved the link-ownership fix (uid-1000-owned links, the read through them works, the env wired) but the catalog stayed empty at a NEW layer: pi's availability refresh mkdir's `<config>.lock` directories BESIDE the RESOLVED config (the target dir) — the r1 round's 0750 target dir denied the write ("Availability refresh: EACCES: mkdir auth.json.lock → No models available"), live-verified on the pod and confirmed by a writable-copy control (a fresh pi child in a 0770 config dir boots clean).

The r1 review's tamper finding offered two spellings — "keep 0750 or add sticky". The lock requirement selects the second: **0o770 + setgid + sticky — the /tmp discipline**. Both create classes work (the side's renders; the harness's own lock machinery), and the sticky bit keeps the review's integrity: the harness uid can create locks but can NEVER unlink or rename the side's render targets — the credential-bearing files stay un-swapable (the tamper class stays closed; the swap denial is the kernel's sticky contract, the same rule that protects /tmp). The stat-first chmod check now compares the sticky/setgid bits too (a dir that lost its sticky bit is a tamper-swap opening and is re-armed). Pinned: the lock creation beside the targets (the .49 pod's exact failure), the armed discipline bits, the re-arm on degradation.
