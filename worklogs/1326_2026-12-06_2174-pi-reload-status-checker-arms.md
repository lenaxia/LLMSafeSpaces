# Worklog: #2174 harness-aware credential reload — pi dispose no-op arm + harness-keyed status-checker arms

**Date:** 2026-12-06
**Session:** Implement #2174 (parent #2164 scope 6): every credential reload of a pi workspace reported 502 dispose_failed although the pi writer's apply had landed, and both reload/drain status-checker factories probed the opencode /session/status shape at the pi bridge (404 → drain burned to full timeout).
**Status:** Complete

---

## Objective

Fix the two #2174 gaps at the seam (the AgentConfigWriter ruling — ONE harness-selection point per seam — applied to the reload and status-probe seams):

1. `cmd/workspace-agentd/agent_reload.go:48` — DisposeInstance unconditionally built an opencode client against `localhost:4096`; on a pi pod that port is the supervise-pi bridge (only `/v1/pi/*`), the dispose 404s, and the handler maps it to 502 `dispose_failed` (the API dispatches here on resync, api/internal/handlers/agent_reload.go:222).
2. `api/internal/app/app.go:1357-1362` — two `agentoc.NewClient` constructions fed `GetSessionStatuses` → opencode `GET /session/status` at `podIP:4096`; on a pi pod that 404s and `WaitUntilIdle` treats read failures as transient, so every drain-mode reload on pi burned to its full timeout.

---

## Work Completed

### Gap 1 — harness-keyed arms in the agentd reload handler

`agentReloadHandler` takes the harness name (wired from `deps.harnessName` at the ONE selection point, server.go `buildUserMux` — "pi" only on a pi sidecar per sidecar_mode.go:222; pi is sidecar-only, controller harness_delivery.go:91; "" everywhere else so the opencode arm is byte-identical on every non-pi wiring). The pi arm is honest no-op success — `200 {"harness":"pi","disposed":false}`, logged — per the recorded `piSupervisorProc.Restart` ruling: pi children read config at spawn, the ConfigWriter Apply IS the credential delivery, so there is no instance cache to dispose and a blanket child restart would cut in-flight turns for nothing. The #848 Basic-auth disruption gate applies to BOTH arms. The opencode arm is unchanged.

### Gap 2 — the status-checker seam, harness-keyed end to end

- `handlers/agent_reload.go`: the factory signature is now `func(harness, podAddr, password string) SessionStatusChecker`; both the single-reload and bulk drain legs pass `harnessOf(ws)` (types.Workspace.Harness, nil/"" = the mixed-fleet opencode encoding).
- `api/internal/app/status_checker_factory.go` (NEW): the ONE selection point — pi → `agentpi.NewStatusClient`, opencode/"" → `agentoc.NewClient` (byte-identical probe shape), any other harness fails CLOSED with a typed error (the #2168 fail-open lesson — never probe a wrong shape).
- The pi arm's truth source is the supervisor's live `harness_status` (the design-0055 busy authority on pi; the state authority is nil on the pi sidecar leg; a per-session `get_state` fan-out was rejected: a busy child queues RPC behind in-flight work). The control socket (127.0.0.1:4099) is unreachable from the API, so the bridge now serves `GET /v1/pi/status` (cmd/workspace-agentd/pi_bridge.go) — one live `HarnessStatus()` per read projected to a session→status map, behind the bridge's existing constant-time workspace-password Basic gate.
- `pkg/agent/pi/statusclient.go` (NEW): the client consuming that route through the same `SessionStatusChecker` shape opencode pods use; read failures surface as errors (a down bridge is NOT drain completion), and a body whose `harness` field is not "pi" fails loud (wrong-harness probe).

---

## Key Decisions

- Pi dispose = no-op success, not a session-aware restart: the restart decision stays with the ConfigWriter `restartRequired` seam contract (pkg/agent/agentconfig.go) — nothing in the pi config chain returns restartRequired=true today; if a future source does, the control-socket restart path is the recorded remedy, not the reload endpoint.
- The bridge status route (not the control socket) is the API-facing truth: explicit arm selection, no shape sniffing, no 404 fallback — a wrong-shaped probe is precisely the failure class this seam exists to prevent.
- Unknown harnesses fail closed at the factory (typed error, zero probes) rather than falling to the opencode arm.
- One honest correction to the issue text (recorded on the issue): the chat-error enrichment itself probes nothing (`EnrichChatErrorBody` reads `GetLastCredentialChangedAt` from the DB) — it funnels users into the reload endpoint whose drain/dispose legs were the broken probes; the fix targets the two factory sites.

---

## Blockers

None.

---

## Tests Run

- Born-red verified under mutants: MUTANT-1 (pi arm neutered → opencode probe) — `TestAgentReloadHandler_PiHarness_NoDisposeProbe_Returns200` FAILS with the exact production 502 `dispose_failed`; MUTANT-2 (factory pi arm removed) — `TestHarnessStatusCheckerFactory_PiHarness_ProbesBridgeOnly` FAILS; MUTANT-3 (handler passes "" instead of `harnessOf(ws)`) — `TestE2E_DrainMode_PiHarness_ProbesBridgeStatusShape` FAILS. All restored, all green.
- `go test ./pkg/agent/pi/ ./api/internal/app/ -count=1` — ok (48.0s for app).
- `go test ./api/internal/handlers/ -count=1` — ok (128s).
- `go test ./cmd/workspace-agentd/ -count=1 -v` — only the two pre-existing environmental `TestSupervisePiSubprocess_*` 60s timeouts (verified FAILING IDENTICALLY on the stashed pre-change base; documented by sibling PR #2179). Note: two non-verbose full-suite runs in this workspace were SIGKILLed at ~35s by the co-tenant memory pressure (1.7-2.5GB free, no swap) — the -v run completed the identical test set; environmental, not this change's delta.
- `make fmt-check` clean; `goimports -l` clean on all touched dirs; `go build ./...` and `go vet` on the touched packages clean.

---

## Next Steps

- PR iterating with the AI reviewer until APPROVED; the orchestrator merges (never self-merge).

---

## Files Modified

- `cmd/workspace-agentd/agent_reload.go` — harness-keyed arms (pi no-op success; opencode byte-identical)
- `cmd/workspace-agentd/server.go` — pass `deps.harnessName` at the reload route
- `cmd/workspace-agentd/pi_bridge.go` — `GET /v1/pi/status` route (live HarnessStatus projection)
- `cmd/workspace-agentd/agent_reload_pi_test.go` (NEW) — pi-arm pins + opencode-arm preservation
- `cmd/workspace-agentd/pi_bridge_status_test.go` (NEW) — bridge route pins (live truth, method gate, auth fail-closed)
- `cmd/workspace-agentd/agent_reload_test.go`, `cmd/workspace-agentd/control_plane_auth_test.go` — call-site updates for the new signature
- `api/internal/handlers/agent_reload.go` — harness-keyed factory signature + `harnessOf` + both drain legs
- `api/internal/handlers/agent_reload_pi_test.go` (NEW) — handler-level pins (single + bulk drain legs, resync contract)
- `api/internal/handlers/agent_reload_e2e_test.go` — factory signature update (opencode parity assertion)
- `api/internal/app/status_checker_factory.go` (NEW) — the ONE selection point
- `api/internal/app/status_checker_factory_test.go` (NEW) — selection-point pins (pi/opencode/unknown fail-closed)
- `api/internal/app/app.go` — wire the factory into both reload handlers
- `pkg/agent/pi/statusclient.go` (NEW) — the pi status-checker arm
- `pkg/agent/pi/statusclient_test.go` (NEW) — client pins (bridge shape, Basic auth, error honesty)
- `CHANGELOG.md`, `COORDINATE.md`, this worklog
