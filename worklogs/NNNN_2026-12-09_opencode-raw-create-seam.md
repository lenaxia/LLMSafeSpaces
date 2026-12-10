# Worklog: the raw create behind the seam — workspace_service's EnsureSession

**Date:** 2026-12-09
**Session:** tsk-rich-toybox-reviews (the opencode-2x-port lane, story 3 of 4 — #2255's API-side completion)
**Status:** Complete (branch `port/raw-create-seam` @ ab9cf38d8 stacked from `port/adapter-v2` @ 2a4464912; the pin re-advance — story 4 — stacks from this)

---

## Objective

`api/internal/services/workspace/workspace_service.go`'s EnsureSession opencode arm raw-POSTed the deleted V1 `/session` route — the 0.44.34 incident's literal (`:1940`, `http://%s:%d/session` → 405 → `session_create_failed` on every new chat) — and kept its own raw `/mcp` MCP-wait poll (`:2388`). Both move behind the Adapter's CreateSession (the seam story 2 made generation-correct): the service constructs no pod URLs, knows no opencode wire fact, and the pin gate's scan arm covers api/internal/services — the postmortem's blind spot — with born-red proof.

## The gap (verified, not guessed)

- The structural scan's doctored-pin drill (story 2's §5) measured exactly two hits on this tree: `workspace_service.go:1940` (`/session`) and `:2388` (`/mcp`). The final story's pin advance would have armed the gate onto a red tree.
- The postmortem's root-cause #3: the port's LEG 1 "exhaustive" consumer scan covers three pod-side dirs (`pkg/agent/opencode`, `cmd/workspace-agentd`, `api/internal/handlers`) — `api/internal/services` was never declared, so the dir's raw URLs were invisible to the route-table inventory. (The pin gate's structural arm walks the WHOLE tree, seam dirs excepted — it does cover the dir; the born-red drill is the proof.)
- The MCP-wait (`waitForMCPServers`, the #1312 first-turn tooling fix) is opencode-pod knowledge living in the API service — a Rule 12 containment violation independent of the incident, and the second raw URL.

## The design

### The create — ONE seam call, both harnesses

```go
if s.agentAdapter == nil {
    return nil, apierrors.NewInternalError("agent_adapter_unavailable", ...)
}
ses, cerr := s.agentAdapter.CreateSession(ctx, userID, workspaceID, "")
```

The pi/opencode branch collapses: the harness router dispatches to the bound harness's adapter (pi: the pod bridge; opencode: `AdapterV1` → the shared `Adapter.CreateSession` → generation dispatch). `createSessionOnWorkspace` is deleted — its secret read, port default, URL build, POST, and decode all live behind the resolve the adapter already owns. A nil adapter fails closed (`agent_adapter_unavailable`, the old `pi_session_create_unavailable` made harness-neutral — nothing pins the old code). The error mapping stays the pi arm's shape: adapter failure → `session_create_failed` wrapping the seam's verdict. `Config.OpencodePort` is deleted (the port is the seam's fact — `agentd.AgentPort`); `waitForWorkspaceActive` keeps its Active+PodIP precondition (the resolve needs the IP in the CRD) but no longer returns it.

### The MCP wait — into the seam (`pkg/agent/opencode/adapter_mcpwait.go`, new)

"That raw call moves behind the Adapter's CreateSession" — the raw create's WHOLE flow, not just the POST: the #1312 wait now rides `Adapter.CreateSession` (one call site, before the generation dispatch — both arms covered). Containment (Rule 12): the route, the auth, and the status shapes are opencode's business.

| Property | V1 (1.x pods) | V2 (2.x pods) |
|---|---|---|
| Route | `GET /mcp` | `GET /api/mcp` (the spec's mcp.list) |
| Shape | flat map `{name: {status}}` | `{location, data: [{name, status: {status}}]}` |
| Ready | every server `"connected"` (empty map NOT ready — the legacy predicate, bug-for-bug: the platform always stages its own server) | every server `"connected"` (same posture; pending/failed/disabled/needs_auth keep polling under the budget) |

Posture preserved from the service wait: 10s budget, 500ms spacing, 2s per-poll bound, best-effort — a miss logs (the seam's logger now) and PROCEEDS to the create (degraded > hung). One deliberate delta, documented in the file: a **404 on the status route proceeds immediately** — the route is absent from the booted binary and polling it cannot conjure it. Real binaries serve their generation's route from boot, so production never hits the fast path; it keeps test fakes that model only the create route fast (one poll, no 10s burn). Every other non-200 shape and decode failure keep the legacy bounded poll.

### The gate — the scan extended

- **Verified, not assumed**: the pin gate's structural arm walks the ENTIRE repo tree (seam dirs + dot trees excepted) — `api/internal/services` was already inside its coverage. The born-red drill is the verification: the pre-change tree + this story's gate flags exactly `:1940` and `:2388`.
- **The extension that IS this story's**: the structural arm now ALSO arms under `OPENCODE_PIN_GATE_FAKE_2X=1` (the same early-exercise posture as the five behavioral arms — the prior story deliberately left it pin-only because its remaining hit was this story's seam). The fake-2.x gate server gained `/api/mcp` (all-connected).
- **The LEG 1 blind spot closed**: `port_regression_test.go`'s `scanDirs` — the "pod-side 3" — gains `../../../api/internal/services`. The dir's historical raw URLs were Sprintf-embedded (invisible to the literal-starts-with-`/` scanner even when the dir is scanned — that form is the structural arm's catch); the extension table-checks any FUTURE literal V1 route in the services tree like every other declared consumer.
- The fake 2.x server's create arm now exercises the wait's happy path (`GET /api/mcp` → all-connected → one poll) before `POST /api/session`.

## Work completed

- `api/internal/services/workspace/workspace_service.go`: the unified seam create; `createSessionOnWorkspace` + `waitForMCPServers` deleted; `Config.OpencodePort` deleted; `waitForWorkspaceActive` returns error only; `agentAdapter` field comment and the `agentd`-side stale doc reference updated.
- `pkg/agent/opencode/adapter_mcpwait.go` (new): the generation-dispatched bounded wait + the pure per-generation predicates + the proceed-anyway warn.
- `pkg/agent/opencode/adapter.go`: `CreateSession` calls the wait before the dispatch (one call site, both arms).
- `pkg/agent/opencode/pin_gate_test.go`: the structural arm's fake-2x arming + doc updates + the fake server's `/api/mcp` route.
- `pkg/agent/opencode/port_regression_test.go`: LEG 1 `scanDirs` += `api/internal/services` (the postmortem's blind spot), with the honest note about the Sprintf form.
- Tests: `adapter_mcpwait_test.go` (new — the wait's pins), `workspace_ensure_session_test.go` (reworked onto the fake-adapter delegation + a REAL-adapter wire pin), wire pins updated for the wait's one poll, the 8 `OpencodePort` test-literal cleanups.

## The pins

| Pin | What it holds |
|---|---|
| `TestEnsureSession_OpenCodeArm_DelegatesThroughAdapter` | the opencode arm delegates: exactly ONE `CreateSession("user-1", "ws-1", "")` on the agent adapter; the response is the adapter's session view; the fixture carries no `workspace-pw` secret — a resurrected raw path cannot satisfy it |
| `TestEnsureSession_OpenCodeArm_WireIsTheSeams` | the REAL opencode Adapter over a fake 1.x pod: the service-level create wire is `GET /api/info` (probe) + `GET /mcp` (the moved wait) + `POST /session`, Basic auth throughout — the legacy wire plus the seam's one resolve probe |
| `TestEnsureSession_AdapterUnwired_FailsClosed` / `..._CreateFailure_MapsSessionCreateFailed` | the nil-seam verdict and the create-error mapping (the incident's own error code) |
| `TestMCPReadyV1/V2_Predicate` | the per-generation ready predicates, preserved from the service's wait (empty = not ready; non-connected = keep polling; bad body = decode error) |
| `TestWaitForMCPServers_GenerationRoutes_OnePollReady` | 1.x polls `/mcp`, 2.x polls `/api/mcp`, one poll when ready |
| `TestWaitForMCPServers_RouteAbsent_ProceedsImmediately` | the 404 fast-proceed — exactly one poll, no bounded retry on an absent route |
| `TestWaitForMCPServers_NeverReady_TimesOut` / `..._ContextCanceled` | the budget-bounded timeout and the ctx exit |
| `TestCreateSession_MCPRaceMiss_StillCreates` | a never-ready wait logs and proceeds — the create still succeeds (degraded > hung) |
| `TestAdapterV1Path_ByteIdentical` (updated) | the rollback wire per verb, the create sequence now including the wait's single `/mcp` poll — the legacy service wire, now the seam's |
| `TestRuntimePinCannotOutrunRawServiceWire` (extended) | the structural scan, armed at a 2.x pin OR fake-2.x; zero raw V1 pod URLs outside the seam on this tree |
| `TestPortRouteMappingExhaustive` (LEG 1, extended) | `api/internal/services` is a declared scan dir — the postmortem's blind spot |

## TDD / mutation evidence

| Tree | Result |
|---|---|
| Pre-change (worktree @ 2a4464912 + HEAD's pin_gate_test.go, fake-2x mode) | the structural arm **FAILS** exactly on `workspace_service.go:1940` (`http://%s:%d/session` — the incident's raw POST) and `:2388` (`http://%s:%d/mcp`) — born-red, zero false positives (§4 of the gist) |
| HEAD (ab9cf38d8), fake-2x mode | the five behavioral arms AND the structural scan **PASS** (§2) |
| HEAD, doctored pin 2.4.5 (scratch worktree, never committed) | the gate ARMS on the real predicate and both arms **PASS** — the final story's precondition proven (§5) |
| HEAD, full suites | `go test ./pkg/agent/opencode/` green (18.7s) + `-race -short` green (25.4s); `go test ./api/...` 43 packages green; `go vet` (both tag sets) clean; gofmt clean (§6) |

## Adversarial self-review

- **Why fold the wait INTO CreateSession instead of a separate adapter verb?** The wait is intrinsic to a fresh opencode pod's create — its purpose is the first turn AFTER create; any create consumer benefits and no future caller can forget it. A separate verb on the neutral `agent.Adapter` would put opencode-specific vocabulary on a harness-neutral interface (worse containment) and leave the wait forgettable. The blast radius was measured before choosing: the only ROUTED production consumer of opencode `Adapter.CreateSession` is this very service path (the proxy handler's CreateSession is unrouted — verified in `registerProxyRoutes`; agentd's in-pod create uses its own contained wire; the MCP client's create rides `POST /workspaces/:id/sessions/new` → EnsureSession). No routed-consumer behavior changed except the intended one.
- **Is the create wire change a rollback risk?** The V1 create sequence gains exactly one bounded GET (`/mcp`) before the POST — the same poll the service's raw path made; plus the resolve probe story 1 added. The byte-identity pin is updated to the new truth and documents WHY (the wait moved, not changed). The V2 arms' pin gains the `/api/mcp` poll. On a real pod both polls answer in milliseconds (all-connected).
- **Does the 404 fast-proceed weaken the wait?** It fires only when the status route is absent from the booted binary — a shape real 1.x/2.x binaries never produce (they serve `/mcp` / `/api/mcp` from boot; the generation dispatch picks the right one). Every other shape (5xx, decode failure, non-connected statuses) keeps the legacy bounded poll. The wait's failure mode is unchanged: proceed-anyway after the budget.
- **Error-code drift?** The opencode arm's failures now surface as `session_create_failed` (the pi arm's shape, wrapping the seam's verdict) instead of the raw path's `workspace_password_failed`/`session_request_failed`/`session_decode_failed`. All are 500 internal_error on the wire; no test or frontend pins the old codes (verified by grep). The worklog records the mapping change.
- **Is the empty-map-pending 10s-burn preserved deliberately?** Yes — bug-for-bug on V1 (the rollback state's behavior must not move), same posture on V2. The platform always stages its own MCP server, so an empty map/list means "still booting" in practice; the timeout-proceed bounds the worst case.
- **Could the harness router dispatch surprise the service?** No: `resolveSessionHarness` settles the bind BEFORE the create (the router reads the same bound harness), and disabled/unknown harnesses were rejected at 422 earlier. The unbound-then-bound flow is unchanged.
- **Does the LEG 1 extension have teeth?** For LITERAL routes, yes — a future `"/provider"`-style literal in the services tree now fails the table check. For Sprintf-embedded URLs it deliberately does not (the scanner's design); that form is the pin gate's structural arm, which walks everything. The comment at the scan dirs says both, so nobody mistakes the closure's scope.
- **Born-red honesty:** the drill copies ONLY this story's gate file onto the pre-change tree — the extension (fake-2x arming) is what makes the raw POST fail the scan before the pin advances. Under the real 1.18.35 pin both trees log "disarmed" (§1) — by PR #2256's design; the final story's pin advance is what makes the verdict merge-blocking for everyone.

## Evidence

- Evidence gist (unlisted): https://paste.thekao.cloud/mike/e69474672e3a4175b37cf8a70655c558
- §1 the default (disarmed) gate; §2 the fake-2x gate at HEAD (five arms + the structural scan); §3 the wait's pins + the wire pins + the service's delegation pins; §4 born-red on the pre-change tree; §5 the doctored 2.4.5-pin drill at HEAD; §6 the full suites + race + vet + fmt.
- Branch `port/raw-create-seam` (ab9cf38d8) stacked from `port/adapter-v2` (2a4464912), pushed to origin.
