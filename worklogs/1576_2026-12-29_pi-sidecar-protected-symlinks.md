# Worklog: pi sidecar — the `config` seam "torn render" under fs.protected_symlinks

**Date:** 2026-12-29
**Session:** tsk-scenic-factory-loses. The 0.44.80 sidecar re-flip canary (57d76dfa) reported statusz `seam_routing.config` routed=false, "torn render: auth.json mcp.json models.json settings.json", while every target's sha256 matched `.llmsafespaces-render.json`.
**Status:** Complete (PR open; CI-gated)

---

## Root cause (confirmed)

- `/pi-agent` is an in-memory emptyDir (`controller/internal/workspace/agentd_sidecar.go:543-552`,
  `Medium: Memory`): a tmpfs root is created `1777`, and the pod fsGroup 1000
  (`controller/internal/workspace/pod_builder.go:679`) adds setgid, which gives
  `drwxrwsrwt 0:1000`.
- Its entries are symlinks to `/sandbox-runtime/agent-config/pi/*` (target dir env set in
  `agentd_sidecar.go:538`). The **uid-1000 supervisor** creates them: `supervise-pi` boot
  (`cmd/workspace-agentd/pi_supervisor.go:130`), then `ensurePiSupervisorConfigLinks`
  (`cmd/workspace-agentd/agent_config_delivery.go:220-225`), then `pi.EnsureSupervisorLinkFarm`
  (`pkg/agent/pi/configwriter.go:1766`). The uid-2000 sidecar's store defers link creation
  (#2348). A link the sidecar created itself would be one the harness cannot follow.
- With `fs.protected_symlinks=1`, the kernel refuses to follow a symlink in a sticky
  world-writable dir unless the follower owns the link or the dir owner owns it. The uid-2000
  sidecar owns neither, so the open returns `EACCES`.
- Platform-side reads that went through `/pi-agent/*` from the sidecar:
  1. `ConfigLandedWhereRead` read every receipted file with `os.ReadFile(filepath.Join(w.dir, name))`
     (`pkg/agent/pi/configwriter.go:1125` pre-fix). It got `EACCES` on every written file, so all
     four were reported torn. This is the canary's statusz line.
  2. The relay-bypass `auth.json` read (`cmd/workspace-agentd/boot_harness.go` `piAuthJSONPath`
     and the `SkipRelayReport` closure). It silently read nothing, so a personal zen key never
     bypassed the relay.
  3. The model-resolution marker coordinate `piModelWarnPathFromEnv`
     (`cmd/workspace-agentd/us4b_paths.go`), used by the healthz reader and the spawn pre-flight.
     The writer's store lands the marker on the TARGET, but the reader looked through the link.
- Paths that were already safe: the ConfigWriter's `loadExisting` reads (`modelsPath`,
  `authPath`, … use `store.ReadPath`, which is the target in farm mode) and all writes
  (`Store.WriteEntry`/`RemoveEntry` write the target and never unlink inside the agent dir).

## Fix: option (a), agentd addresses the targets

The links serve pi only. agentd never follows them.

- `configdelivery.Store.LinkIntact(name)` checks the link's shape without following it:
  `Lstat` plus `Readlink` must equal `Target(name)`, and in deferred mode the link must not be
  our own (our own link is the one the harness cannot follow).
- `ConfigLandedWhereRead` now does "landed where read" in two parts: the link must be intact,
  and the target's bytes must hash to the receipt. A missing link, a redirected link, a real file
  at the link path, or a tampered target is still torn.
- `piAgentFilePath(name)` (`cmd/workspace-agentd/sidecar_pi.go`) is the target in farm mode and
  the agent-dir path in flat mode. The relay-bypass `auth.json` read and the marker reader use it.

Why not (b) or (c):
- (b) A non-sticky, non-world-writable `/pi-agent` means changing the emptyDir mode or adding an
  init chmod. It also changes who may create entries beside the config, and pi's lock files
  live there.
- (c) Bind-mounted files break the atomic-rename render.

(a) adds no reach. The target dir is already the sidecar's own (2770+sticky, gid 1000), the
same files its ConfigWriter renders. uid 2000 gains no write to the agent's tree, and #2672's
allowlist is untouched.

The seam protocol and supervise-pi's lifecycle are unchanged. The link pass and the
deferred-store cooperation are exactly as before; only the platform-side read coordinate moved.
So no TLA+ model changes.

## `models` seam and `providers_configured=0` (57d76dfa)

- **`models`: "no model source … settings.json carries no default". Expected** for a pi
  workspace with no model chosen. `ModelSourceRouted` reports from the writer's in-memory
  selection, seeded by the boot chain's model leg and by `loadExisting`, which already reads the
  target. The symlink bug does not affect it. It routes once a workspace default or provider
  default exists.
- **`providers_configured=0`: expected.** On a pi pod, `connected` is the set of providers
  observed in use across the supervisor's sessions (`piStatuszResponse`,
  `cmd/workspace-agentd/harness_driver.go`). An idle pod has none. The controller's pi gate
  (#2219) never reads the count. The doc comment there described a "configured default"
  fallback that was never built. The comment is corrected and the behavior is unchanged.

## Tests

- `pkg/agent/pi/configwriter_protected_symlinks_test.go`:
  - The emulation pin: reads through a harness link return `EACCES`, and a complete render is
    still landed. Before the fix every file was torn.
  - Link and target tamper cases are still torn.
  - `TestProtectedSymlinks_RealKernel_SidecarCertifiesLandedRender`: as root, it builds the
    production ownership and re-execs as uid 2000/gid 1000. It asserts the kernel refuses the
    read through the uid-1000 link, then that the sidecar writer renders and certifies the
    render landed. CI's `test-full` job runs it under sudo with
    `LSS_REQUIRE_PROTECTED_SYMLINKS_REPRO=1`, so a skip there is a failure.
- `pkg/agent/configdelivery`: `LinkIntact` shape pins.
- `cmd/workspace-agentd`: `TestPiAgentFilePath_TargetsInFarmMode`.
- K15 kind lane: a new `K15-pi` leg (`scripts/us2-kind-integration.sh`) runs a `harness: pi`
  sidecar workspace. It records the node's `fs.protected_symlinks` and the link owner, and
  asserts statusz `config` routes with no torn render. The leg fails unless the node shows the
  canary's shape (`protected_symlinks=1` and uid-1000 links). It also asserts the documented
  models and `providers_configured` shapes. The predicate is pinned by
  `TestUS2KindScript_K15PiConfigSeamPredicate`.
