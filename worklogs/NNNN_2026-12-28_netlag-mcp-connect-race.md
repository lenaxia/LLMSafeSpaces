# origin-e2e / origin-plugin under loopback lag: the boot raced opencode's MCP connect (#2621)

## Symptom

The S10 flake lane (#2601, run 52182047509) ran the real-binary legs under
`netlag` (tc netem on `lo`, 100ms ± 50ms, GOMAXPROCS=1, -count=5) for the
first time:

- origin-e2e: 61/65 failed, `require.NotEmpty(t, *toolResults)` right after
  `SessionSend` returned (e.g. `mcp_archive_e2e_integration_test.go:262`).
- origin-plugin: 6/15 failed, the 30s `Eventually` on the stub's
  send_message call (`origin_plugin_integration_test.go:373`).

## Root cause (confirmed, not the #2566 read-too-early shape)

The read after `SessionSend` is not early. The MCP handler appends to
`toolResults` before it answers `tools/call`, and the turn cannot finish until
that answer arrives. A completed turn with an empty record means the call
never reached the handler.

It never reached it because the turn started before opencode had connected
its MCP server. opencode connects MCP servers asynchronously after
`/api/info` turns ready. The boot helpers synchronised on health, then created
sessions and prompted. On an unlagged runner the connect wins that race; under
100ms per-hop lag the connect handshake (several round trips plus the 2.x
"older protocol" pool fallback; ~2.3s in the CI log) loses it. The model's
`llmsafespaces_*` call then resolves to a tool error, and the turn completes
with text without touching the handler:

    {"error":{"type":"tool.execution","message":"No tool named
    \"llmsafespaces_session_metadata\" is currently available. ..."}}

Reproduced locally on opencode 2.5.1 without root: holding the test MCP
handler's `initialize` answer for 3s gives exactly that tool-result body,
plus the CI assertion failure.

## The signal to wait on

It is the MCP server reporting `connected` on the generation's status route
(GET `/api/mcp` on 2.x, `/mcp` on 1.x). Production already closes this race at
the session-create boundary (`Adapter.CreateSession` →
`waitForMCPServers`, #1312, `pkg/agent/opencode/adapter_mcpwait.go`). The
loopback seam client these legs drive has no such wait.

## Fix

- `pkg/agent/opencode/integration_harness.go`: `(*opencodeServer).WaitMCPConnected(timeout)`.
  It uses the production poll and predicates (`pollMCPReady` →
  `mcpReadyV1`/`mcpReadyV2`) and is strict: it fails the test on timeout.
- Called after boot in `bootOriginE2E`, `bootOriginE2E1627` (30s bound) and
  `bootOriginHarness` (after the wedge-retry, so it covers whichever child
  came up).
- No assertion changed; no sleep or timeout widened.
- Pin: `TestOriginE2E2621_SlowMCPConnectStillReachesHandler` delays the MCP
  `initialize` answer by 3s. It passes with the wait. With the wait removed
  it fails with the CI signature (verified locally).

## Not a product bug in these paths

Production's user-facing create goes through `Adapter.CreateSession`, which
waits. Open question for follow-up, not changed here: agentd's ABI
`CreateSession` 2.x arm (`cmd/workspace-agentd/sessionstate_wiring.go`, the
`seamV2().SessionCreate` call) does not run the #1312 wait itself. Whether its
callers wait first was not traced.
