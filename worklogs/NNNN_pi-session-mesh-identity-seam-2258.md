# Worklog: #2258 — the harness-neutral caller-identity seam at the MCP choke point (pi sessions get the session mesh)

**Date:** 2026-12-09
**Task:** tsk-symbolic-trinket-kicks (issue #2258)
**Branch:** `board-sub/identity-seam` (from `origin/main` @ 4bcd7ee6d)
**Status:** Complete — full agentd + api suites run, born-red demonstrated against the pre-fix tree.
**Evidence gist:** https://paste.thekao.cloud/mike/2624127c831141bb8122c1d25fdffeb5

---

## Objective

Issue #2258. `send_message` and `subscribe_session` need to know WHICH session is
calling (the return address / the subscriber edge). That injection rode the
**opencode origin plugin** (`lsp_injected_session` stamped per tool call by
`runtimes/opencode/plugins/llmsafespaces-origin.js`) — structurally absent on pi
pods. From a pi session, the mesh refused:

- `send_message` → `no origin: the platform could not inject your session ID — the workspace's opencode plugin is absent or outdated (degraded pod). Nothing was delivered…`
- `subscribe_session` → `no caller identity: … Nothing was subscribed…`

Pi sessions could create and inspect peers (`create_session` works) but not
message them or subscribe to them — the asymmetry the issue called out (the
pi-parity family of #2245/#2252).

**The mandate:** reroute identity resolution through the seam the board's audit
attribution already uses — the MCP choke point derives the calling session
(connection-scoped), harness-neutral, no plugin dependency. send_message's
return address AND subscribe_session's subscriber edge resolve through it; the
opencode path stays byte-identical.

## Investigation

1. **Where the identity lives today**: every identity consumer reads ONE
   args-level key — `lsp_injected_session` — read in `mcp_server.go`'s dispatch
   (`dispatchSendMessage`, `mcpSubscribeSession`, `mcpCreateSession`,
   `session_metadata`, the delete tools) and in the board tool surface
   (`boardManagerSession` — the audit actor; `board_turn_ledger.go`'s
   `observeToolCall` — the advance stamp at `callMCPTool`'s head). The key is
   stamped ONLY by the opencode plugin (`tool.execute.before`, verified against
   the pinned opencode bundle).
2. **What the choke point can know on pi**: a pi pod runs two agentd processes
   — the sidecar (serves `/v1/mcp` on :4097) and supervise-pi (spawns
   process-per-session `pi --mode rpc --session-id <id>` children in the main
   container). Cross-container `/proc` is structurally unavailable to the
   sidecar (the #1632 watchdog finding), so pid/connection-port correlation is
   out. The one fact that crosses: the supervisor KNOWS each child's session id
   at spawn, and pi's MCP client config supports **`${ENV}` expansion in header
   values** (docs/mcp.md, verified against the pinned binary).
3. **The mechanism, verified live before writing code**: an experiment against
   the real pinned binary (/pi/pi) with a local MCP HTTP server: mcp.json
   headers `"X-Session": "${PI_SESSION_ID_VAR}"` arrive expanded on EVERY
   JSON-RPC request — initialize, notifications/initialized, tools/list, AND
   tools/call (`X-Session: sid-abc123` on all four). Negative finding captured
   too: an **unset OR empty** env var makes pi fail the whole server resolution
   (`Failed to resolve MCP server … header … from environment variable`) — the
   placeholder shape below exists because of that.
4. **The seam, named**: the MCP dispatch choke point (`mcpHandler`'s tools/call
   arm → `callMCPTool`) derives the calling session from the connection and
   stamps it into the args under the SAME `lsp_injected_session` key — the one
   key the board's audit attribution already reads. That is the reroute: the
   identity SOURCE moves to the choke point (which can know it on pi); every
   CONSUMER stays unchanged.

## Design

### The stamp (`cmd/workspace-agentd/mcp_caller_identity.go`)

`injectCallerSession(ctx, password, headerVal, wireName, args)` — called in
`mcpHandler` between `strictBoardArgsCheck` (argument-shape validation first)
and `callMCPTool` (dispatch), so the board advance ledger's choke-point stamp
and every dispatch-level consumer see it exactly as they see the plugin's.

Parity contract with the plugin, by construction:

- **Stamp set**: exactly `boardStampSetTools` (the INJECTED_SESSION_TOOLS
  mirror, lockstep-pinned by `TestStrictBoardArgs_PluginSetParity`), keyed by
  the ORIGINAL wire name — an alias-named call (`board_update_task`) is never
  stamped, exactly like the plugin (board_story_alias.go's window note).
- **Precedence**: the platform stamp OVERWRITES any model-supplied copy
  unconditionally. On a header-bearing connection the derivation is the only
  identity source: a value that fails derivation STRIPS the model-emitted key
  (an unattested origin is refused downstream, never smuggled in as
  "injected") — the #1849 posture holds on both legs.
- **Absence**: no header (the opencode leg — `injectPlatformAgentConfig`'s
  entry deliberately carries none) leaves the args **byte-identical**.
- **Verification before stamping**: format guard (`bridgeSessionIDRe` — the
  id charset; zero wire cost for malformed values), then `SessionExists` over
  the harness-keyed seam client (the by-ID probe immune to the #1452
  list-visibility gap), cached per value with a 30s TTL; a transport error is
  never a stamp and never cached (fail-closed, re-probe next call).
- **Trust posture, stated honestly**: the header is provenance, NOT
  authentication — identical to the plugin's stamp ("the sentinel is
  provenance metadata, NOT a authentication — every session shares the pod
  credential"). Any in-pod process with the workspace password could already
  forge `lsp_injected_session` in tool arguments today; the header moves the
  same platform-authored fact to the layer that can know it on pi, adding no
  new authority.

### The supply (pi leg)

- **`piChildCmd`** (`pi_rpc.go`): every child gets
  `LLMSAFESPACES_CALLER_SESSION=<session-id>` (per-session children) or the
  non-empty placeholder `unattributed.control` (the ephemeral control child,
  the single-process policy's shared child — non-empty because pi fails the
  whole MCP server resolution on unset/empty header env; the placeholder's `.`
  is outside every id charset so the choke point's format guard drops it —
  those pods stay exactly at today's behavior instead of losing their MCP
  surface). Appended after `cfg.Env` (bun/Node last-wins: a fixture/user copy
  can never win) and before the envProvider, whose parent-wins conflict
  resolution sees it in `cmd.Env` and keeps it unoverridable by user secrets.
- **`platformAgentMCPServerEntry`** (`boot_harness.go`, pi-only — opencode's
  entry is untouched): the platform MCP entry gains
  `"X-LLS-Caller-Session": "${LLMSAFESPACES_CALLER_SESSION}"`, rendered into
  every mcp.json apply (the ConfigWriter's platform-entry re-stamp rule), left
  as the literal `${...}` spelling — expansion is the child's, never the
  writer's.

### What rides for free

Because the stamp lands in the args at the same key the plugin uses:
`session_metadata`'s default scope, `create_session`'s subscribe arm, the
delete tools' self-guard, `boardManagerSession`'s audit attribution, and the
board advance ledger's turn-end stamp all work from pi sessions now — the
board's pi-side audit attribution (previously always degraded to the declared
copy or empty) gains the harness-attested path.

## Born-red (demonstrated against the pre-fix tree)

Procedure: `git stash` the four production edits + the new production file,
re-add an inert symbol stub so the pins compile, run, unstash. All four pins
failed loudly:

```
--- FAIL: TestPiSessionMesh_SendMessageDeliversWithPiReturnAddress
    send_message must deliver from a pi session (was: 'no origin')
    BORRED-SEND: Error: no origin: the platform could not inject your session ID —
      the workspace's opencode plugin is absent or outdated (degraded pod).
      Nothing was delivered; report the missing plugin to the platform
--- FAIL: TestPiSessionMesh_SubscribeSessionArmsWatchEdgeAndWakeFires
    subscribe must arm from a pi session (was: 'no caller identity')
    BORRED-SUB: Error: no caller identity: the platform could not inject your
      session ID — the workspace's opencode plugin is absent or outdated
      (degraded pod). Nothing was subscribed; report the missing plugin to the platform
--- FAIL: TestPiChildCmd_CallerSessionEnv        (expected "LLMSAFESPACES_CALLER_SESSION=…" / got "")
--- FAIL: TestPlatformMCPPentry_CallerSessionHeader (expected "${LLMSAFESPACES_CALLER_SESSION}" / got "")
```

## Pins

- `mcp_session_mesh_pi_test.go` — the acceptance pins, REAL pi wiring
  (piAuthorityFixture / piSeamFixture: the real bridge, scripted fixture
  children, AGENTD_HARNESS=pi, the pi seam client) driving the REAL mcpHandler
  HTTP surface with the caller header:
  - `TestPiSessionMesh_SendMessageDeliversWithPiReturnAddress` — the result
    carries `origin: <pi session>, origin_mode: injected`, and the delivered
    message lands on the target child's persisted transcript carrying the
    sentinel `{"fromSession":"<pi session>","mode":"injected"}`.
  - `TestPiSessionMesh_SubscribeSessionArmsWatchEdgeAndWakeFires` — the watch
    edge arms (list_subscriptions, same header-derived identity, shows it),
    and the wake FIRES: agent_start/agent_settled through the authority's fold
    → the settle notification delivers as a prompt on the subscriber's child.
  - `TestPiChildCmd_CallerSessionEnv` / `TestPlatformMCPPentry_CallerSessionHeader`
    — the supply (env pair, placeholder shape, parent-wins; the entry header +
    the rendered mcp.json + the #847 no-password posture).
- `mcp_caller_identity_test.go` — the seam, harness-neutral (fake agent, the
  opencode-shaped seam client): verified-session stamps; no-header
  byte-identity (incl. the plugin-shaped args-carried stamp passing through
  untouched); overwrite-and-strip (the model's copy never survives a
  header-bearing connection); format guard + unknown-id (no probe for
  malformed, exactly one probe for well-formed unknown); stamp-set parity
  (non-stamp-set tools and the alias name untouched); the TTL cache (one probe
  for three calls, re-probe after lapse); full-chain send/subscribe through the
  REAL handler; and `TestMCPHandler_NoHeader_OpencodePathByteIdentical`
  (the opencode leg's success + refusal shapes through the full handler).
- The existing families stay green untouched: the #1849 posture pins
  (`TestMCPSendMessage_NoOriginAtAllRefusesDelivery`,
  `TestMCPSendMessage_InjectionWinsOverDeclared`), the subscription refusals
  (`TestSubscribeSession_NoInjectionRefused` et al.), strict board args, the
  plugin-set parity scan, board manager session, board turn ledger.

## Test runs

- `go build ./...` — clean.
- `go vet ./cmd/workspace-agentd/` — clean.
- New pins `-race` — clean.
- **Full agentd suite** (`go test ./cmd/workspace-agentd/ -count=1`): green
  except 8 failures **reproduced identically on the pre-fix tree** (verified by
  the stash dance) — the 2 known sandbox-signal failures
  (`TestSupervisePiSubprocess_GracefulShutdown/RepeatSignalExitsAtOnce`, the
  class the CHANGELOG already documents as known-unrelated sandbox-signal
  failures) and 6 spawn-env pins broken by THIS sandbox's exported `GH_TOKEN`
  (`TestPiChildCmd_ParentWinsOnDeltaConflict`, `TestPiRefreshEnv_*`,
  `TestPiSupervisor_SetSpawnEnvStores` — parent-wins makes the sandbox's real
  GH_TOKEN win over the test's delta key; no such env in CI).
- **Session-mesh-adjacent packages**: `pkg/agent/pi/...`, `pkg/agentd/...`,
  `pkg/session/...`, `pkg/shortid/...` — all green.
- **api suites touching the session mesh**: `api/internal/handlers/...`
  (92s, green — the proxy/session registry/board automation surfaces) and
  `api/internal/app/...` (47s, green — board worker comms/spawner, the
  platform's worker-message paths).

## Files

- `cmd/workspace-agentd/mcp_caller_identity.go` (new) — the seam: header,
  env/placeholder names, the TTL derivation cache, `injectCallerSession`.
- `cmd/workspace-agentd/mcp_server.go` — one call in the tools/call arm
  (after strict-args validation, before dispatch).
- `cmd/workspace-agentd/pi_rpc.go` — the per-child env in `piChildCmd`.
- `cmd/workspace-agentd/boot_harness.go` — the pi platform MCP entry header.
- `cmd/workspace-agentd/strict_board_args.go` — doc: `boardStampSetTools` now
  has two platform-side consumers.
- `cmd/workspace-agentd/mcp_caller_identity_test.go` (new),
  `cmd/workspace-agentd/mcp_session_mesh_pi_test.go` (new) — the pins.
- `CHANGELOG.md` — [Unreleased] Fixed entry.

## Addendum — re-claim re-verification (2026-12-09 ~08:35 UTC)

The story was reclaimed at 08:11:05 UTC (the prior worker's turn was aborted
mid-suite-run at 07:35 and its lease lapsed) and re-served to a fresh worker
(linear-leopard-greets). The work itself was already committed and pushed; the
fresh claim re-verified everything from a clean state:

- `go build ./...` — clean.
- All 13 identity pins re-run with `-race` — green (both acceptance pins,
  both supply pins, all seam pins, the opencode byte-identity pin).
- **Full agentd suite** (`go test ./cmd/workspace-agentd/ -count=1`, 592s):
  only the 8 documented sandbox-identical failures — 6 spawn-env pins broken
  by this sandbox's exported `GH_TOKEN` (TestPiRefreshEnv_* ×4,
  TestPiSupervisor_SetSpawnEnvStores, TestPiChildCmd_ParentWinsOnDeltaConflict)
  + the 2 known TestSupervisePiSubprocess sandbox-signal failures. Zero
  failures in any session-mesh/identity/caller-seam pin.
- **api suites**: `api/internal/handlers` ok 107.9s, `api/internal/app` ok
  47.3s — green.
- **Born-red re-demonstrated independently** (isolated worktree at 63cc61c21
  with the four production files reverted to 4bcd7ee6d, mcp_caller_identity.go
  removed, inert symbol stub): all four pins fail loudly — the send pin (was:
  'no origin'), the subscribe pin (was: 'no caller identity'),
  TestPiChildCmd_CallerSessionEnv (env pair absent),
  TestPlatformMCPPentry_CallerSessionHeader (header absent).

The evidence gist carries the same addendum:
https://paste.thekao.cloud/mike/2624127c831141bb8122c1d25fdffeb5

## Notes / honest limits

- The single-process policy's shared child cannot be attributed
  connection-side (one child, many sessions — the recorded §1.4 limitation);
  those pods keep today's behavior via the format-guarded placeholder, and
  their MCP surface is NOT regressed (the reason the placeholder is non-empty).
- The degraded-leg error texts still name the opencode plugin ("absent or
  outdated (degraded pod)") — deliberately unchanged: the opencode path's
  byte-identity pin includes those exact texts (asserted by
  `TestMCPSendMessage_NoOriginAtAllRefusesDelivery` and the subscription
  refusal pins), and on pi the error is now near-unreachable (every
  per-session child sends the header; a failing derivation means the harness
  is unreachable, which fails every tool anyway).
- `lsp_injected_session` on a pi pod is now the choke point's stamp — the
  model-facing contract is unchanged (the schema never advertised the key; the
  plugin's overwrite semantics are preserved; strict mode's stamp-set admission
  sees the same key on the same tool set).
