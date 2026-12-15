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
