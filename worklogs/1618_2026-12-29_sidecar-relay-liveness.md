# Worklog: sidecar relay liveness through the shared loop table

**Date:** 2026-12-29
**Session:** worker, task tsk-savvy-javelin-recants
**Status:** PR open

## Objective
Sidecar agentd never started `startRelayLiveness` (the #2694 inventory's GAP row), so sidecar healthz and the Workspace CRD carried no relay liveness. Start it in sidecar mode through the shared authority-loop table, with the degraded semantics defined for relay present / absent / intentionally off.

## Work Completed
- `authority_loops.go`: a `relay_liveness` row (no skip, no authority dependency) and a `relayLiveness` starter (`startRelayLiveness`). `startAuthorityLoops` takes `authorityLoopInputs{authority, client, relayLiveness, wg}`; a nil monitor skips the row.
- `main.go`: the monitor (and the US-72.6 boot scrub that feeds its hook) is built before the table call instead of after deps; the inline `startRelayLiveness` call is gone.
- `sidecar_mode.go`: `deps.relayLiveness = newRelayLivenessMonitor(bootstrapSecretsOutFromEnv(), nil)` before the table and `wireHTTPServers`. No first-Present scrub hook: the sidecar's `/workspace` is read-only and the supervisor already runs the scrub (mirrored through `applySidecarStatusMirrors`).
- Inventory: the `startRelayLiveness` GAP row is removed; the `startAuthorityLoops` row names relay liveness. Parity guard: the `startRelayLiveness` KNOWN GAP exception is removed, and the walker now expands `startAuthorityLoops` row by row (skip maps resolved per topology), which also reconciles #2694 with #2695 (main's walker expected the pre-#2694 `sidecarAuthorityLoopStarters`).
- K15 (kind, non-gating): `K15-relay` asserts the flipped sidecar pod's healthz is healthy and carries `relay` with `present=false` and no degrade (run 52591075013 showed the slice right but the controller had not written AgentHealthy 3s after Ready, so the check reads healthz directly).

## Key Decisions
- Semantics: relay-only off ⇒ `present=false`, no warning, no degrade. Relay-only on ⇒ reachability + degrade code (warning + SecretsDelivery reason). Healthy/Ready never flip on relay state. The pod can't tell "off" from "on with a migration-mode raw batch"; the controller's lineage conjunct owns that.
- Single-container: the legacy scrub now runs slightly earlier in boot (before the credential gate and boot replay) because the monitor must exist when the table runs. The scrub is idempotent file I/O on residue files.

## Tests Run
- `go test ./cmd/workspace-agentd/ -run 'TestTopologyLoop|TestCheckTopologyLoopParity|TestStartupInventory|TestStartAuthorityLoops|TestAuthorityLoop|TestProductionAuthorityLoopStarters|TestSidecarRelayLiveness|TestRelayLiveness|TestRelayEmission|TestSidecar|Healthz'`: ok.
- `go test ./controller/internal/workspace/ -run 'TestCheckAgentHealth_Relay|TestRelayLineage'`: ok.
- `go test ./scripts/ -run TestUS2KindScript`: ok.
- Red mode: skipping the relay row for both sidecar topologies fails the table, sidecar end-to-end and parity tests.

## Files Modified
- `cmd/workspace-agentd/{authority_loops.go,main.go,sidecar_mode.go}`
- `cmd/workspace-agentd/{authority_loops_test.go,authority_loops_inventory_test.go,topology_loop_parity_test.go,sidecar_relay_liveness_test.go}`
- `controller/internal/workspace/relay_liveness_mirror_test.go`
- `scripts/us2-kind-integration.sh`, `scripts/us2_kind_script_test.go`
- `CHANGELOG.md`
