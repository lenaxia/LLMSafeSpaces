# Worklog: Fix pi bridge wire contract — the bridge stripped the response envelope (pi session-create "unknown error")

**Date:** 2026-12-05
**Session:** Diagnosed and fixed the persistent `session_create_failed (pi command get_state failed: unknown error)` after #2150 and #2161
**Status:** Complete

---

## Objective

The user still received `internal_error: session_create_failed (pi command get_state failed: unknown error)` on a freshly created pi workspace (`08d4585f`) after both earlier fixes shipped (v0.44.24). Diagnose and fix per repo rules (TDD, adversarial review).

---

## Work Completed

### Diagnosis

- The new pod's bridge answered `get_state` with HTTP 200 — but the body was the response's **bare data object** (`{"model":...}`), not the envelope.
- The API-side transport (`pkg/agent/pi/transport.go`, `call()` → `piCallResult{Success, Error, Data}`) decodes the **full envelope**. A bare data object unmarshals cleanly (unknown fields ignored) into `{Success:false, Error:""}` — hitting the `piCallError` "unknown error" placeholder. Every command on every pi pod has always failed this way through the adapter; earlier manual verification only proved the bridge answered 200, not that the adapter's decode succeeded.
- The intended wire contract is unambiguous: the recorded driftgate fixture (`pkg/agent/pi/testdata/get_state_response.json`) and the podtransport test's fake bridge (`podtransport_test.go:96`) both carry the full envelope `{"type":"response","id","command","success","data"}`.
- Root cause: `piChild.Call` (agentd side) CONSUMES the envelope (enforces success, returns `resp.record.Data`), and the bridge's `handleSessionRPC`/`handleControlRPC` wrote that bare data member to the wire — violating the S4 dumb-pipe contract the API side was built and tested against. No agentd-side test pinned the bridge's wire shape, which is how the divergence shipped.

### Fix

- `piChild.call(ctx, cmd, raw)` — `Call` (envelope-consuming, for internal consumers: state polling, policy tests) and new **`CallRaw`** (returns the child's response record verbatim — the complete envelope line — carrying the success verdict and error text across the wire).
- `piSessionHandle` interface + `supervisedPiChild` gain `CallRaw`; both bridge RPC handlers use it. The bridge now passes the child's exact response bytes through — a true dumb pipe.
- API side unchanged: transport and fixtures already encode the envelope contract.

### Regression pin (TDD — verified red first)

`TestPiBridgeRPCReturnsFullResponseEnvelope` (`pi_bridge_wire_test.go`): drives the real bridge handler (real per-session policy + the scripted fake pi child) through create → `get_state` and asserts the HTTP body is the full envelope (`type=response`, `command`, `success:true`, non-empty `data`). Red pre-fix (bare data, `type:""`), green post-fix.

---

## Key Decisions

- Fix at the bridge/handle layer (`CallRaw`) rather than making the API transport tolerate bare payloads: the fixtures + podtransport tests define the envelope as the wire contract; widening the decoder would bless a second shape and leave the driftgate fixtures meaningless.
- `Call` stays envelope-consuming for agentd-internal consumers (state aggregator polls want errors as Go errors, not envelope bytes).

## Assumptions (stated and validated)

1. The envelope is the wire contract. **Validated:** driftgate fixture, `podtransport_test.go:96`, and the fake pi child's own output shape (`piFakeRespond` emits the full envelope).
2. The 500 predates config state. **Validated:** manual pi runs answered `get_state` success with an empty agent dir — the failure was decode-side, not config-side (my earlier attribution of get_state to missing models.json was wrong; the config gap blocks CHAT, not session create).
3. No other consumer of the bridge's 200 body. **Validated:** the API's `SessionClient.Call` is the only consumer; its fixtures pin the envelope.

## Known separate findings (not addressed here)

- **Harness-lookup staleness on first session create** (live 16:25:48): a session create ~3s after workspace creation resolved the harness as opencode (stale cache) → 34s of opencode-adapter 404s (`POST /session` against the pi bridge) before the lookup converged. Needs a live-read/await-sync on fresh workspaces.
- **The boot-time config chain writes the opencode file on pi pods** (round-4, design-agreed): `runMaterializeCommand`'s write stage + `pre_boot_relay.go:282` hardcode the opencode writer — providers/model/relay land in `/agentd-config/agent-config.json`, `/pi-agent` stays empty (pi boots with `model: unknown`; chat send will fail). Correct design per the `AgentConfigWriter` seam: one harness-keyed writer factory at boot construction, all call sites hold the interface; relay model list sourced from the relay fleet (not the opencode HTTP probe). Interim user-side unblock: rotate/re-save a workspace credential → revision bump → resync applies through the pi writer.
- The pi sidecar's `/sandbox-cfg/password` permission-denied (platform MCP entry stamped disabled) — from worklog 1318.

---

## Blockers

None.

## Tests Run

- `go test ./cmd/workspace-agentd/ -run TestPiBridgeRPCReturnsFullResponseEnvelope` — red pre-fix, green post-fix.
- `go test ./cmd/workspace-agentd/ -run 'Pi' -timeout 300s` — ok (39s, process-level corpus).
- `go test ./pkg/agent/pi/` — ok; `go build ./...`, `golangci-lint run cmd/workspace-agentd/...` — clean (after moving the unrelated untracked WIP `sessionstate/busy_age_test.go` out of the tree; restored, not committed).

## Next Steps

- PR → AI review → merge → release 0.44.25 → ops-prod bump → verify session create 2xx on the user's new pi workspace (`08d4585f`).
- Round 4: the boot-chain harness branch per the seam design.
