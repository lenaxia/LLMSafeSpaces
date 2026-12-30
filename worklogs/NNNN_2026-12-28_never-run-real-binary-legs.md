# Worklog: wire the never-run real-binary integration legs into origin-plugin-pin

**Date:** 2026-12-28
**Session:** Board task `tsk-candid-cliff-stencils` (coverage audit S6, gap 5; `test-audit/01-matrix.md` §2.3).
**Status:** Complete (PR open)

## Objective
Give the real-opencode `//go:build integration` tests that no workflow `go test -run` selector matched a CI lane, so they run on every PR.

## Work Completed
`ci.yml` job `origin-plugin-pin` gains four steps. All of them use `-v`, so each test's PASS appears in the log by name:
- V1 wire (raw `POST /session`, `GET /event`) against the frozen 1.18.35 floor, the same one the #1722 repro uses: `TestLoopbackL2_*` (9), the `TestOpencode_*` endpoint and SSE-envelope shape pins (3), and `TestIntegration1732_*` (2).
- 2.x wire against the Dockerfile pin, gated on `PIN_IS_2X` like the other 2.x legs: the `TestIntegrationV2_*` severance auto-resume rows (2).
- No binary, ungated: `TestWaitForHealthy_*` (3), `TestWedgeRetryCreate_*` (3) and `TestWaitForPortFree`.
- The `pkg/mcpserver` `TestE2E_*` tests (4), which run `opencode mcp list` against HTTP, SSE and stdio servers, on the frozen V1 floor (1.18.35). CI run 52299121965 (job 161810713399) showed they fail at the 2.5.1 pin: `mcp list` rejects `--log-level INFO`, and with a valid level it still prints "No MCP servers configured" for a config `opencode debug config` shows as loaded. Locally all four pass on 1.18.35 and fail on 2.5.1. The 2.x MCP config contract is covered at the pin by `TestMCPToolsReachModel`.

## Key Decisions
- The fake-fast readiness and wedge-retry pins get their own ungated step (review round 0). If they shared the `PIN_IS_2X` gate, a 1.x pin would silently unselect them again.
- The V1-wire legs ride the frozen V1 floor, not the Dockerfile pin, because they speak the V1 routes. They retire with the mixed-fleet window, together with the #1722 leg.

- The V1-wire step uses `-skip` for `TestLoopbackL2_BusyMessageDeliversAtBoundary` and `TestLoopbackL2_DirectiveDeliversAtBoundaryWithParts`. On 1.18.35 both fail with "turn one never completed", 2 of 2 attempts (run 52328153011, jobs 161882811921 and 161957548131), while the other 7 L2 tests pass. They passed on 1.18.10 and 1.18.15. A real-binary behaviour finding is not something a coverage PR should hide or "fix" in the test, so it is tracked in #2679 and the S6 guard (#2668) allowlists the two tests with that reference.

## Follow-up: the `TestIntegration1732_RollClassifiedLossAutoResumes` 25m hang (tsk-slick-moonlight-mows)
Both CI attempts (run 52459836742) hung in this row until the 25m package timeout. The `Failed to drain Session … stream ended without finish_reason` lines just before it come from the 2.x `TestIntegrationV2_*` rows, which passed: that is the 2.x binary's expected classification of a severed stream. The #1732 rows run on the 1.18.35 floor.

**Root cause: the test rig, not the product.** Reproduced locally on 1.18.35 (arm64) with a wire tap:
- The cut turn ends `finish: "unknown"` after the binary's one internal retry, and the supervisor fires its single re-prompt about 40ms later. That is the #1732 contract holding.
- V1's `POST /session/:id/message` answers only when the session loop goes idle. The re-prompt joins the same loop, so the user's POST returns after the resumed turn, not after the cut one.
- The rig called that POST synchronously (`turn_resume_1732_integration_test.go:176`, the old `prompt("say something")` with `http.Client{Timeout: 0}` at :167) and healed the provider only after it returned (:181-183). The resume was cut forever and the POST never answered. That is a deadlock inside the test. Its own timing comment ("healed the moment the FIRST cut is served") described a contract the code never implemented.

**Fix (test only):**
- The mock heals on the first request that carries `TurnResumeText`: the roll is over by the time the supervisor re-prompts.
- The user's send runs in the background and is awaited at the end.
- Every HTTP call in both #1732 rows rides a 2-minute `test1732Budget` context.
- The abort row's handler now records request bodies. Its "never auto-resumes" assertion read `mock.requests()`, which nothing populated, so that check could not fail.
- The CI step's package timeout drops from 1500s to 600s.

**Evidence (local, 1.18.35):**
- Both rows PASS (5.9s and 6.8s).
- Mutation, supervisor unwired: the row goes red in 40s ("never auto-resumed").
- Mutation, heal removed: the row goes red in 41s, not 25m.

## Blockers
None for this PR. #2679 tracks the 1.18.35 boundary-delivery failure.

## Tests Run
- Locally, without `OPENCODE_BINARY`: `go test -tags=integration -v -run 'TestWaitForHealthy_|TestWedgeRetryCreate_|TestWaitForPortFree' ./pkg/agent/opencode/` gives 7 PASS.
- The real-binary legs need the pinned binaries. The CI `origin-plugin-pin` job is the evidence; see the PR body.

## Next Steps
The S6 guard PR (#2668, `tests/ghaworkflows/integration_selection_test.go`) lists these tests as pending this PR. Drop those `pendingSelection` entries once both PRs have merged.

## Files Modified
- `.github/workflows/ci.yml`
- `worklogs/NNNN_2026-12-28_never-run-real-binary-legs.md`
