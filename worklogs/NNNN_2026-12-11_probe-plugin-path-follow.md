# Worklog: the #1530 probe follows the plugin's 2.4.5 directory move

**Date:** 2026-12-11
**Session:** operator remediation — the freeze-pin CI lane was red on every main run since the 2.4.5 re-advance; this session found the drift, fixed the probe, and verified both plugin arms load.
**Status:** Complete

---

## Objective

Make the "Origin plugin freeze pin" CI lane green again: it failed on
every main CI run since the opencode 2.4.5 re-advance (#2255, 9a106cac4)
with `ERR_MODULE_NOT_FOUND: runtimes/opencode/plugins/llmsafespaces-origin.js`
— the probe script still imported the plugin's pre-2.4.5 single-file path
while the re-advance moved the artifact to a plugin DIRECTORY
(`llmsafespaces-origin/index.js`, opencode 2.x loads directory entries
only) and rewrote it as a dual-generation artifact.

## Work Completed

- Root-caused the red lane: `scripts/1530-arg-mutation-probe.mjs` line 57
  imported the removed single-file path; the freeze-pin workflow lane
  (`ci.yml:746`) runs the probe on every PR.
- Supplied the host module the plugin imports: `@opencode/plugin` is
  host-provided (the opencode loader intercepts the import; no
  node_modules). The probe now registers a resolve hook
  (`scripts/1530-plugin-resolve-hook.mjs`) mapping exactly that bare
  specifier to a passthrough stub (`scripts/1530-plugin-host-stub.mjs`,
  `Plugin.define` = identity) — the host's loader interception,
  replicated under plain node.
- Reworked the probe to exercise BOTH generation arms, as their hosts
  dispatch them: the V2 arm (the pinned 2.4.5 — `setup(ctx)` registers
  through `ctx.tool.hook("execute.before", event => …)`, driven with the
  one-mutable-event shape `{tool, sessionID, input: args}`) and the V1
  arm (the mixed-fleet rollback floor — `server()`'s 1.x hooks object,
  driven with `(input, output)`). Every leg (A1–A4) runs on both arms.
- Guarded the harness itself: exactly one V2 `execute.before` hook and a
  callable V1 hook are asserted at startup (a silent plugin-shape drift
  fails the probe loudly).

## Key Decisions

- The resolve-hook stub over alternatives (deleting the probe, or
  importing the V1 arm only): the probe's whole value is exercising the
  REAL plugin code the host runs; the stub reproduces the one thing the
  host guarantees (the `@opencode/plugin` module) and nothing else.
- Both arms in the A-legs (not just the pinned V2): the stamp is one
  implementation but the dispatch surface is two; the mixed-fleet window
  keeps the V1 floor real until it retires.

## Tests Run

- `node scripts/1530-arg-mutation-probe.mjs 2000` — all legs clean on
  both arms (A1 2000/2000, A2 500/500, A3 501/501, A4 1000/1000 ×2),
  exit 0. Before the fix: `ERR_MODULE_NOT_FOUND` (exit 1) — born-red by
  the lane's own history.
- `node --check` on all three touched scripts.

## Blockers

None.

## Files Modified

- `scripts/1530-arg-mutation-probe.mjs` — new plugin path, both arms,
  startup shape guards, header docs.
- `scripts/1530-plugin-resolve-hook.mjs` — new: the module-resolution
  hook standing in for the opencode host's loader interception.
- `scripts/1530-plugin-host-stub.mjs` — new: the passthrough
  `@opencode/plugin` stub.
