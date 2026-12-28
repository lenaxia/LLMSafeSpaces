# Worklog: wire the never-run real-binary integration legs into origin-plugin-pin

**Date:** 2026-12-28
**Session:** Board task `tsk-candid-cliff-stencils` (coverage audit S6, gap 5; `test-audit/01-matrix.md` §2.3).
**Status:** Complete (pending CI evidence)

## Finding

`//go:build integration` tests in `pkg/agent/opencode`, `pkg/mcpserver` and `cmd/workspace-agentd` that boot the real opencode binary matched no `go test -run` selector in any workflow, so they never ran in CI:

- V1 wire (raw `POST /session`, `GET /event`): `TestLoopbackL2_*` (9), `TestOpencode_*` endpoint/SSE-envelope shape pins (3), `TestIntegration1732_*` roll-classified-loss auto-resume (2).
- 2.x wire: `TestIntegrationV2_*` severance auto-resume rows (2); `pkg/mcpserver` `TestE2E_*` (`opencode mcp list` over HTTP/SSE/stdio servers, 4).
- No binary needed: `TestWaitForHealthy_*` (3), `TestWedgeRetryCreate_*` and `TestWaitForPortFree` (4).

## Change

`ci.yml` `origin-plugin-pin` gains three steps (all `-v`, so each test's PASS is in the log):

- the V1-wire legs against the frozen 1.18.35 floor the #1722 repro already uses;
- the 2.x severance rows and the fake-fast harness pins against the Dockerfile pin (gated on `PIN_IS_2X` like the other 2.x legs);
- the `pkg/mcpserver` e2e against the Dockerfile pin.

The guard that keeps this from recurring (`tests/ghaworkflows/integration_selection_test.go`) lands separately in the S6 guard PR; it lists these tests as pending this PR.
