# Worklog: origin-e2e / origin-plugin under loopback lag — the boot raced opencode's MCP connect (#2621)

**Date:** 2026-12-28
**Session:** Board task tsk-remote-coach-shines (issue #2621, found by the S10 flake lane #2601)
**Status:** Complete (PR #2624; awaiting review)

---

## Objective

The S10 flake lane (#2601, run 52182047509) ran the real-binary legs under
`netlag` (tc netem on `lo`, 100ms ± 50ms, GOMAXPROCS=1, `-count=5`) for the
first time:

- origin-e2e: 61/65 failed on `require.NotEmpty(t, *toolResults)` right after
  `SessionSend` returned (e.g. `mcp_archive_e2e_integration_test.go:262`).
- origin-plugin: 6/15 failed on the 30s `Eventually` for the stub's
  send_message call (`origin_plugin_integration_test.go:373`).

Find the authoritative completion signal each assertion depends on, wait on it
with a bounded wait, loosen no assertion, fix any product bug, and prove the
netlag cells at 0 failures over at least 3 flake-job runs.

---

## Work Completed

### Root cause (confirmed; not the #2566 read-too-early shape)

The read after `SessionSend` is not early. The MCP handler appends to
`toolResults` before it answers `tools/call`, and the turn cannot finish until
that answer arrives. A completed turn with an empty record means the call
never reached the handler.

It never reached it because the turn started before opencode had connected
its MCP server. opencode connects MCP servers asynchronously after
`/api/info` turns ready. The boot helpers synchronised on health, then created
sessions and prompted. Unlagged, the connect wins that race. Under 100ms
per-hop lag the connect handshake (several round trips plus the 2.x
"older protocol" pool fallback; ~2.3s in the CI log) loses it. The model's
`llmsafespaces_*` call then resolves to a tool error, and the turn completes
with text without touching the handler:

    {"error":{"type":"tool.execution","message":"No tool named
    \"llmsafespaces_session_metadata\" is currently available. ..."}}

Reproduced locally on opencode 2.5.1 without root: holding the test MCP
handler's `initialize` answer for 3s gives exactly that tool-result body and
the CI assertion failure.

### The signal and the wait

The authoritative signal is the MCP server reporting `connected` on the
generation's status route (GET `/api/mcp` on 2.x, `/mcp` on 1.x). Production
already closes this race at the session-create boundary
(`Adapter.CreateSession` → `waitForMCPServers`, #1312,
`pkg/agent/opencode/adapter.go:204`, `adapter_mcpwait.go`). The loopback seam
client these legs drive has no such wait.

- `pkg/agent/opencode/integration_harness.go`:
  `(*opencodeServer).WaitMCPConnected(timeout)` fails the test on a miss; its
  verdict is `waitMCPConnectedStrict(c, timeout, spacing) error`, which reuses
  the production poll and predicates (`pollMCPReady` → `mcpReadyV1/V2`).
- Called after boot (30s bound) in:
  - `bootOriginE2E` (`origin_plugin_e2e_integration_test.go`): covers the
    `RealHarnessRealAgentd` / `EmissionDuplicationRecovery*` reads;
  - `bootOriginE2E1627` (`mcp_archive_e2e_integration_test.go`): covers every
    `TestOriginE2E1627_*`, `1816_*`, `1836_*` read (`:262`, `:295`, `:362`,
    `:456`, `:550`, `mcp_phrase_e2e_integration_test.go:58/101/132/168/217`);
  - `bootOriginHarness` (`origin_plugin_integration_test.go`), after the
    wedge-retry so it covers whichever child came up; it precedes the `:373`
    `Eventually`.

### Product

No product bug on the paths these legs cover. The open question from the
first round is resolved: agentd's ABI `CreateSession` 2.x arm
(`cmd/workspace-agentd/sessionstate_wiring.go`, `seamV2().SessionCreate`)
does not run the #1312 wait, but nothing in production sends that action.
`grep -rn "ActionRequest_CreateSession\|CreateSessionAction{" api/ pkg/ cmd/`
outside `_test.go`, `pb.go` and `abitest` finds only the dispatch arms. Every
production create (user sessions, board spawner) goes through
`HarnessRouter.CreateSession` → `opencode.Adapter.CreateSession`, which waits.

---

## Key Decisions

- **Wait on the MCP connect, not on the tool record.** An `Eventually` on
  `toolResults` would never be satisfied: the call never happens once the
  turn has resolved it to "no tool". The connect is the precondition, so the
  boot waits for it.
- **Strict, unlike production.** The production wait is best-effort (it
  proceeds on timeout and on a 404 status route, because a degraded session
  beats a hung one). A leg that asserts on a tool call cannot proceed
  degraded, so the harness wait fails the test on timeout and treats a 404 as
  not ready.
- **Bound 30s.** Unlagged the connect lands in under a second, and in ~2.3s
  under the netlag profile. No assertion changed, no sleep added, no existing
  timeout widened.
- **Review round 1 (#2624, `rule:14`):** the strict wait's unhappy shapes are
  now pinned without a binary. The verdict was split out
  (`waitMCPConnectedStrict`) and the method's `t.Fatalf` is proven in a
  re-executed child test process.

---

## Blockers

None. The netlag profile needs root (tc netem), so the proof runs use the
flake job on the throwaway branch `throwaway/flake-netlag-2621` (this PR
merged with #2601's lane, cut to these two legs × `netlag`, failures gating).

---

## Tests Run

- Pin `TestOriginE2E2621_SlowMCPConnectStillReachesHandler` (delays MCP
  `initialize` 3s): passes with the wait (13.8s). With `WaitMCPConnected`
  removed it fails with the CI signature (`Should NOT be empty, but was []`).
- Local, unlagged, opencode 2.5.1: `-run TestOriginE2E` 14/14 pass;
  `-run TestOriginPlugin` 3/3 pass.
- Strict-wait pins (`go test -tags=integration -run
  TestIntegrationHarness_WaitMCPConnected ./pkg/agent/opencode/`, no binary
  needed): ReadyOnePoll (v1/v2 route), PendingThenConnected,
  NeverConnected_Errors (v1 pending, v2 pending, v2 empty list),
  RouteAbsent_IsFailure (contrasted with production's proceed on the same
  fixture), TimeoutFailsTheTest (child process). All pass. Mutations: treating
  any poll error as ready makes RouteAbsent red; inverting the deadline check
  makes PendingThenConnected, NeverConnected and RouteAbsent red.
  CI runs them in the permission-tier step (`ci.yml`, `-run` pattern extended).
- Netlag proof: 3 flake-job runs, both cells, 0 failures each (origin-e2e
  70/70 = 14 tests × 5; origin-plugin 15/15 = 3 × 5; `netem.stat` confirms
  `delay 100ms 50ms` on `lo`):
  - https://github.com/lenaxia/LLMSafeSpaces/actions/runs/52203636639
  - https://github.com/lenaxia/LLMSafeSpaces/actions/runs/52203639050
  - https://github.com/lenaxia/LLMSafeSpaces/actions/runs/52203650783

---

## Next Steps

- Once #2601 lands, the nightly netlag cells for these two legs should stay
  at 0; a regression of this race shows up there first.

---

## Files Modified

- `pkg/agent/opencode/integration_harness.go`: `WaitMCPConnected`,
  `waitMCPConnectedStrict`.
- `pkg/agent/opencode/integration_harness_mcpwait_test.go`: strict-wait pins (new).
- `pkg/agent/opencode/origin_plugin_integration_test.go`: wait in `bootOriginHarness`.
- `cmd/workspace-agentd/origin_plugin_e2e_integration_test.go`: wait in
  `bootOriginE2E`; `initialize` delay lever for the pin.
- `cmd/workspace-agentd/mcp_archive_e2e_integration_test.go`: wait in
  `bootOriginE2E1627`; the #2621 pin.
- `.github/workflows/ci.yml`: the strict-wait pins join the permission-tier step's `-run`.
- `worklogs/NNNN_2026-12-28_netlag-mcp-connect-race.md`.
