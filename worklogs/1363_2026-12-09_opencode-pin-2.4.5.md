# Worklog: the pin re-advance — opencode 1.18.35 → 2.4.5, the gate armed green

**Date:** 2026-12-09
**Session:** tsk-valiant-pintail-upholds (the opencode-2x-port lane, story 4 of 4 — THE final move of #2255)
**Status:** Complete (branch `port/pin-2.4.5` @ 9a106cac4 pushed to origin, stacked from `port/raw-create-seam` @ 5bbb5c469; the three wiring stories below it are the lane's stories 1-3)

---

## Objective

The lane's final move, after all arms were green: advance `runtimes/opencode/Dockerfile` ARG OPENCODE_VERSION 1.18.35 → 2.4.5 (the known binary the dormant port targeted). At a 2.x pin `pkg/agent/opencode/pin_gate_test.go` — the class gate born-red at 2.4.5 on the 0.44.34 tree, reproducing the production error shapes — ARMS for everyone (no longer fake-2x drills): its five behavioral arms and the structural no-raw-V1-wire scan are merge-blocking truth. The pin's advance is the payoff of the three stories beneath it: the generation pin in `resolveWorkspaceClient` (story 1, `port/generation-pin` @ 24e5fbbd6), the Adapter's five verbs onto the dual-stack arms (story 2, `port/adapter-v2` @ 2a4464912), and the raw create behind the seam (story 3, `port/raw-create-seam` @ ab9cf38d8).

The move's four gates, all met:

1. **The pin gate** (the acceptance): five arms + structural scan GREEN at the 2.x pin, the gate ARMED not disarmed.
2. **CI's 2.x legs re-armed**: LEG 4 (lifecycle integration) / LEG 5 (binary contract) fire at the 2.x pin (their `PIN_IS_2X` condition — disarmed at the 1.x pin by PR #2256 — is live again), and the Origin plugin freeze pin lane runs against the 2.4.5 binary.
3. **The #2251 wedge retires**: the 1.18.x session-create hang on plugin configs (20-day CI red, content-independent, since 2026-11-20) — the freeze legs now boot the 2.4.5 binary, on which the wedge class never existed (live-verified: the plugin-carrying create answers in milliseconds).
4. **Fixture freshness (#942)**: the pin bump pairs with the fixture refresh — the schema golden + REFRESH.md runbook entry, the no-recapture re-advance entry the runbook demands.

## What the pin advance actually required (the working tree)

The bump is one line, but a 2.x binary is a different runtime. The wiring stories made the API-side consumers generation-correct; this story's verification surface (the freeze lane against the REAL binary) surfaced the load-bearing deltas between "port complete on paper" and "the lane is green on 2.4.5" — each live-probed, each pinned:

### 1. The plugin API rewrite — the origin plugin is PORTED, not just re-pathed

opencode 2.x rewrote the plugin system (the single biggest discovery of the re-advance):

- The 1.x `plugin:` (singular) config key became `plugins:` (plural) DIRECTORY entries. A file:// entry to a `.js` logs `"configured plugin path must be a directory"` and **silently never loads** — the exact no-op class the Dockerfile's version-coupling NOTE exists to prevent. The 1.x-shaped plugin would have loaded NOTHING: every `send_message` would have been refused origin ("no origin — degraded pod"), the silent regression.
- The module contract changed: 1.x "default-export a function returning a hooks object" became `Plugin.define({id, setup(ctx)})` with `ctx.tool.hook("execute.before", event ⇒ …)` — the mutable `event.input` is the arguments object, `event.sessionID` the caller.

The artifact is now the plugin directory `runtimes/opencode/plugins/llmsafespaces-origin/index.js` (the loader's default entry name for a bare directory; `@opencode/plugin` is host-provided — the loader intercepts the import, no node_modules, the same file:// in-place posture). It is the dual V1+V2 entrypoint upstream's own migration guide documents: a 2.x host reads `id`+`setup`, a V1 host (the mixed-fleet floor) calls the `server()` arm — both generations covered by one artifact. `injectPlatformAgentConfig` stamps it under the 2.x-native `plugins` key (`file:///opencode/plugins/llmsafespaces-origin`); user-staged 1.x-singular entries stay under their own key (2.x normalizes that key for user entries). The Dockerfile COPYs the directory; every in-tree consumer of the plugin path follows (`platformPluginPath`, the freeze lanes' boots, the parity tests).

### 2. The permission floor's 2.x twin

opencode 2.x rewrote the permission config: the 1.x `permission` map (per-action pattern maps) became the `permissions` ORDERED rule array (`{action, resource, effect}`, last match wins; the "bash" action renamed "shell"). The V1 key is INERT on 2.x pods — without the twin, the platform's entire credential-plane deny floor would silently not apply. `configwriter.go` now renders BOTH keys from the same merged map in the same sorted order (`PermissionRulesV2`, `pkg/agent/opencode/permissiontiers.go`): every floor entry becomes an `external_directory` rule AND a shell rule (`*<path>*` — 2.x gates the shell action on the command string; allow entries included, so an allow-only boot isn't ruleless), byte-order preserving so V1's findLast precedence and V2's last-match-wins agree by construction.

### 3. The interrupt surface's 2.x arm

`Client.Abort` was V1-only (`POST /session/:id/abort`). 2.x deleted the V1 route group (405) but RESTORED the interrupt as a real route: `POST /api/session/:id/interrupt` (operationId `session.interrupt`, pinned in `openapi-2.4.5.json`). `AbortV2` (client_245.go) + the generation dispatch in `Abort` — 404 keeps the V1 arm's typed not-found verdict (#2190, the #1663 near-miss clause).

### 4. The freeze lane's generation resolution + the 2.x MCP handshake

- The harness (`integration_harness.go`) gained `ResolvedGeneration()` (the `/api/info` body-read probe — the test twin of agentd's #2238 boot latch) and `ResolvedLoopbackClient()` — a bare `NewLoopbackClient` is zero-value V1 (the mixed-fleet posture), which 405s every stateful verb against a 2.x binary (the exact 0.44.34 wire shape, reproduced in a test). The plugin-carrying freeze legs construct their clients through it; the agentd e2e boots latch the process `agentdServerGeneration` the same way the pod wiring does (restored at cleanup so the V1-only #1722 repro never inherits it).
- The 2.x MCP client opens with a `server/discover` version-negotiation probe whose response parser accepts a request, response, or ERROR shape — but refuses `result: null` (a result-less JSON-RPC write marshals `{"jsonrpc","id"}` and the 2.x client drops the whole connection; the 1.x client never probed, so the freeze lane's stub had a dead-code default that only surfaced at the 2.4.5 pin). The stub now mirrors agentd's real `-32601` dispatch exactly.
- 2.x validates tool arguments against the tool's inputSchema BEFORE the call (the 1.x harness passed mismatched keys through): the e2e mock's tool-call args moved to the schema-advertised shapes (`destination`+`message` for send_message, `sessionId` for the session verbs — the #1849 forms).
- Dual-generation transcript scans (V1 bare array vs 2.x `{data:[…]}` typed-union store) in the e2e and permission-tier legs: the sentinel text rides either shape.

## CI posture (`.github/workflows/ci.yml`)

- **LEG 4/5 re-armed**: both 2.x legs' `if: env.PIN_IS_2X == 'true'` is live again (the pin is 2.4.5) — the lifecycle integration and the binary-contract script run against the Dockerfile-pinned binary (the production floor). The disarm comment block is rewritten to state the re-armed truth.
- **The freeze pin lane re-floored**: the plugin-carrying freeze legs (origin plugin, permission tiers, origin e2e) now run against `OPENCODE_BINARY` (the Dockerfile pin) — their clients resolve the server generation from the boot, so they speak the pin's dialect whatever it is. **This retires #2251**: the freeze pin no longer boots a 1.18.x binary with a plugin entry at all.
- **The one remaining V1 leg**: the #1722 abort busy-settle repro keeps the frozen 1.18.35 floor — its repro is written against the raw V1 routes (POST /session, GET /event) by design, and its config carries no plugin, so the #2251 wedge class never applied to it. Retire together with the mixed-fleet window.

## Fixture freshness (#942) — the bump↔refresh pairing

- `pkg/agent/opencode/testdata/opencode-config.schema.json`: refreshed to the 2.x schema (the runbook's `curl -sSL https://opencode.ai/config.json` procedure) — the writer's schema-validation tests (`TestConfigWriter_Rebuild_MatchesOpencodeSchema*`) pin the 2.x-shaped output (the schema's `$defs`-nested Config became the flat 2.x form; the `plugin`→`plugins` key and `permissions` array are validated surfaces now).
- `pkg/agent/opencode/testdata/REFRESH.md`: the runbook entry the gate points at — "The #2255 re-advance (2026-12-09): pin 1.18.35 → 2.4.5, no re-capture": the 2.4.5 golden set (`openapi-2.4.5.json`, `sse_events_2_4_5_live.jsonl`, `sse_events_2_4_5_asks_live.jsonl`) was pinned in-tree at the 0.44.34 bump and never deleted by the rollback, so the re-advance restores the matching fixtures verbatim; the 1.18.35 pair STAYS (the mixed-fleet window's V1 captures; the V1 arms' byte-identical rollback path while any deployment still runs 1.x pods). A future bump OFF the 2.4.5 line (2.4.6+) must re-capture per the pre-merge section AND pass the pin gate.
- The CI fixture-freshness gate (`Opencode bump requires fixture refresh`): main=1.18.35 → head=2.4.5, and `git diff origin/main...HEAD -- pkg/agent/opencode/testdata/` is non-empty (schema + REFRESH.md) — the gate's exact condition, simulated locally and green.
- `local/bootstrap.sh`'s default follows the pin (2.4.5). CHANGELOG: the re-advance entry under Unreleased (the rollout order — the plugin artifact ships in the opencode image, the config-writer key ships in the agentd delivery artifact; roll both in the same release).

## Verification (first-hand, the acceptance evidence)

- The pin gate at the 2.x pin (armed, both tests): five arms + structural scan PASS — §1 of the evidence gist.
- The freeze-pin lane against the REAL 2.4.5 binary (`/tmp/oc-pin/opencode`, v2.4.5): LEG 4 lifecycle (4.8s), origin plugin (6.2s — the #2251 wedge-class retirement proof: create-with-plugin answers in milliseconds, not the 600s/1500s hang), permission tiers (17.8s), origin e2e (39.7s) — all green, §2. The #1722 repro against the frozen 1.18.35 floor — green (§3). LEG 5 binary contract: `RESULT: PASS — the 2.x behavioral contract holds for this binary` (§3).
- Full suites: `go test -race -short ./...` — every package green (the environment's two local flake classes documented and neutralized: the shared test-DB was poisoned at migration v65 by a sibling checkout's board-subscriptions session — reset to v64, both packages then green; the `local` scripts need mise's python3 shim on PATH — green with it). The pi-env tests' poisoned vars: the pod's own `GH_TOKEN` AND `AGENTIC_ACTOR_CODER_APPID` leak into the `os.Environ()`-derived child env (the second var surfaces only after the first is unset — the delta fixture carries this pod's literal appid); both stash-verified to reproduce identically on clean HEAD, neither exists on a CI runner, `pi_spawn_env_2245_test.go` is untouched by the diff; green with both unset (`443.115s`, race, short).
- `golangci-lint run` (20m timeout): 0 issues.
- Evidence gist (unlisted): https://paste.thekao.cloud/mike/3a0ef426e28548a6b5673d3ab822099f
  §1 the pin gate; §2 the real-binary freeze lanes + the #2251 retirement; §3 LEG 5 + the #1722 V1-floor repro; §4 CI legs + the #942 fixture gate simulation; §5 the full suites + race + lint + the flake-class analysis; §6 the branch.

## Adversarial self-review

- **Is this just reverting the rollback commit (dd9879241)?** No — the rollback changed the pin and the gate's comments to 1.x; this change advances the pin with the port COMPLETE beneath it (three stacked stories the 0.44.34 tree never had). The gate's five arms failed born-red on that tree; here they pass armed. The rollback's fixture posture (2.4.5 set stays in-tree) is what makes the re-advance re-capture-free.
- **Could the gate be green for the wrong reason (a fake that matches nothing real)?** The fake speaks the wire shapes the SPIKE verified on the real binary (docs/migration/opencode-2.4.5-port-spike.md): `/api/info` 200-JSON version discriminator, V1 POSTs 405, V1 GETs the HTML catch-all. And the lane's REAL-binary legs (LEG 4, LEG 5, the freeze legs) pin the same routes end-to-end against the actual 2.4.5 binary — the fake and the binary agree, or the lanes disagree loudly.
- **Is the plugin port really load-bearing, or would the old file have worked?** Live-probed twice: the loader's own warn ("configured plugin path must be a directory") on the file entry, and the `Plugin.define` contract (the 1.x hooks object is never invoked by a 2.x host). The freeze lane boots the real binary with exactly the production entry shape and asserts the injected origin on the wire — a load-bearing proof, not a static one.
- **Does moving the freeze legs to the 2.x pin lose V1 coverage?** The V1 arms stay covered where V1 is still the contract: the mixed-fleet rollback path is byte-identical in-tree (`TestAdapterV1Path_ByteIdentical` and the V1 wire pins from stories 1-3), the 1.18.35 fixture pair stays pinned, and the #1722 repro still boots the real 1.18.35 binary. What's retired is the freeze lane's dependence on a 1.18.x binary WITH a plugin entry — the #2251 wedge class, gone by construction.
- **Rollout risk of the plugin artifact change (file → directory)?** The image volume and the config writer must ship together: a new image (directory) with an old agentd writer (file entry) leaves the plugin unloaded — a degraded, ORIGIN-REFUSING pod (loud, never silent data corruption: agentd refuses unattested origins); an old image with a new writer leaves a file:// entry to a directory the 2.x loader accepts but a 1.x binary doesn't (mixed-fleet pods run the V1 `server()` arm — but 1.x pins never see the new writer's `plugins` key reach a 1.x loader... the REFRESH.md rollout-coupling section states the order: roll images and controller/agentd together, the same discipline as the #942 flag move). The CHANGELOG entry records it.
- **The `-short` local runs and the pi-env flake classes**: documented in the evidence gist §5 — neither touches this change's code paths, both reproduce identically on clean HEAD (verified by stash), both neutralized (DB reset / PATH shim / unsetting the two pod-injected env vars) for the green run.
- **What if CI's 2.x legs find something the local runs didn't?** They run the same binaries (the Dockerfile pin fetch in the job) through the same legs I ran locally against `/tmp/oc-pin/opencode` (v2.4.5). The branch is pushed as the PR candidate precisely so the manager can drive it; the lanes' local greens are the pre-merge evidence, CI is the merge gate.

## Evidence

- Evidence gist (unlisted): https://paste.thekao.cloud/mike/3a0ef426e28548a6b5673d3ab822099f
- Branch `port/pin-2.4.5` (9a106cac4) pushed to origin, stacked from `port/raw-create-seam` (5bbb5c469) — the PR candidate the manager drives through review → release → roll.
