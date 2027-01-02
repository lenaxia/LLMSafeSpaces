# Worklog: sidecar flip on legacy single-container PVCs — sharedmode rule + allowlisted repair (#2620, #2672)

Task: make the design-0051 agentd sidecar work on workspaces whose PVC
was created in single-container mode (the first sidecar canary,
v0.44.79 / workspace e845e1d1, 2026-12-27, failed with
`seam_routing.authority.routed=false`), and fix the other sidecar-mode
defects the canary surfaced. Orchestrator thread 149; worker thread 224.

## Root causes (verified in code and on the cluster, read-only)

1. Every agentd PVC-state writer created files 0600 / dirs 0750 (seq
   cursor, delivery WAL, pi-delivery, session subscriptions, the
   exchange/ board tails). fsGroupChangePolicy is OnRootMismatch, so
   kubelet never adds group bits: a PVC written by one mode's uid is
   unusable to the other's. e845e1d1's PVC: `/platform` 2750, every file
   0600 1000:1000. `init-fs --platform-subpath=only` only ran MkdirAll.
2. The sidecar had no writable /tmp, so the authority's degraded
   fallback (`os.TempDir()`) died on EROFS — module disabled, not degraded.
3. BootReady was set only on Creating's not-Ready fallthrough, which
   persists no status; the Running+Ready branch returned before it and
   handleActive never called it.
4. The pi materialize chain read `/sandbox-cfg/password` (0600 uid 1000
   by design) directly, bypassing #2169's `AGENTD_SIDECAR_PASSWORD`
   fallback.
5. Why K10 missed it: the L3 kind lane had died in SETUP on every run
   since design 0053 made `opencodeDelivery.image` mandatory; K10 itself
   ran only in sidecar mode and asserted pod Ready.

## Delivered

- #2620 (5b00a1693): `pkg/agentd/sharedmode` (writers born 0660/0770,
  umask-proof; temps replaced, not truncated); init-fs repair of the
  entries the running uid owns, in both modes (uid-1000 platform-init →
  uid-2000 platform-dirs, both modes, before the sidecar); sidecar
  private Memory /tmp; BootReady persisted on Creating→Active and Active;
  pi MCP password via the env fallback; the PVC restart marker routed
  through sharedmode; kind harness revived (opencode/pi delivery pins,
  install retry) and K15 added (single-container PVC → flip → recreate →
  `authority.routed=true`, BootReady=True, no EACCES; then rollback).
  K15 fails on main exactly like the canary and passes with the fix.
- #2672 (this PR, orchestrator guardrail): the repair touches an exact
  allowlist only (`PlatformState`, `ExchangeState`); everything else is
  refused untouched, unlisted dirs are not entered, credential-shaped
  names are refused even if listed. Cross-uid boot-matrix row
  `TestCrossUIDBootMatrix_SharedModeNeverTouchesCredentialPlane` pins
  that no credential-plane path changes mode across all four init-fs
  legs (including the rollback of a sidecar-created PVC), and that the
  refusal signal is emitted (platform names logged; exchange count only).

## platform/ content audit

No credential material: seq cursor, delivery-WAL rows (message text),
pi delivery keys, the subscription registry, the restart marker (secret
NAMES only), and — added after main merged #2563 into the branch —
the durable asks store `pending-asks.json` (InputRequest questions and
permission requests plus pending answers; the ABI has no secret-input
kind). Review round 1 caught that the allowlist predated #2563: the
file would have been refused on every boot and lost across a flip. It
is now listed, its writer uses sharedmode, the planted legacy tree
carries it, and `sessionstate.TestPlatformFilesOnSharedModeAllowlist`
guards future drift for that package's platform/ files. The credential plane (`/sandbox-cfg/password`,
`/sandbox-cfg/admin-token`, `rt/secrets.json` + `rt/*` outputs,
`/agentd-secrets`, relay mint key) is tmpfs/env, never PVC.

## Open (not in scope)

- Kind L3 K5 (child-pid parse) and K11 (restart guard) fail on main too;
  a separate worker owns them (K11 is a re-flip precondition).
- Not released; the re-flip is scheduled by the orchestrator after #2672.
