# Worklog: split CredentialsStaged into CredentialsStaged + CredentialsDelivered

**Date:** 2027-01-01
**Session:** worker, task tsk-noble-geyser-pricks
**Status:** PR open

## Objective
Owner decision 2026-12-31: split the status flag. The API's `ReportRelayBatchOutcome` wrote `CredentialsStaged=False/<relay degrade reason>`; the controller's staging pass sets `True/CredentialsStaged` on every successful pass (`staging.go:445`). The code-dive (C4) inferred that the degrade is erased within one reconcile.

## Reproduction (main @ 279c5e016)
An envtest test on main: stage (True), write the API's exact degrade shape onto `CredentialsStaged` through the status subresource, re-get and run the controller's staging pass, read the stored object.

```
--- FAIL: TestEnvtestRelayStaging_FlapRepro_Main
    expected: "False"  actual: "True"   (the API's degrade must survive one controller reconcile)
    expected: "relay_fallback_delivery"  actual: "CredentialsStaged"
```

Confirmed: the degrade is lost on the first reconcile. The mechanism is kept as `TestEnvtestRelayStaging_ForeignStagedWriteIsReasserted`.

## Work Completed
- `pkg/apis/llmsafespaces/v1`: `WorkspaceConditionCredentialsDelivered`, `ReasonCredentialsDelivered`, and `SetCredentialsDeliveredCondition` / `CredentialsDeliveredMessage` (shared by the API writer and the controller tests, so the tests drive the real write).
- API: `ReportRelayBatchOutcome` writes only `CredentialsDelivered` (`credentials_staged.go` → `credentials_delivered.go`). Unchanged writes are skipped.
- Controller: no code change. Its pass and change detection never touched other condition types; now pinned.
- Readers: status DTO `relayCredentials.{staged,delivered}` (pkg/types, OpenAPI, Go/TS SDKs); chat `HealthBanner`; MCP `workspace_status` description; alert descriptions (+ promtool test); runbook `relay-only-flip.md`; CRD `conditions[].type` description (helm + flux mirror); designs 0058 §4.6 and 0061 §6 (amendment); e2e scripts `us72-m2-fallback-e2e.sh`, `us61-migration-recovery-e2e.sh` and their pins; nightly workflow comment.

## Key Decisions
- The upsert lives in the CRD package so the API and the controller tests share one implementation.
- `CredentialsDelivered` is a last-batch fact: absent until a pod's first batch, survives suspend, overwritten by the next pod's batch.
- `relay_fallback_delivery` stays `False` on Delivered: the relay did not deliver, even though raw keys did (migration mode). The UI names the fallback rather than saying AI calls fail.

## Relay-only notes (for tsk-claret-octave-upholds)
- With the raw-key fallback deleted, `relay_fallback_delivery` disappears: Delivered's only False reason is `relay_staging_not_ready`. Remove the banner's fallback branch, the `RelayFallbackDeliveryActive` alert and the e2e fallback rows with it.
- The W15 gate (`relayFlagAware` / `RelayOnlyEnabled()` in `pod_bootstrap.go`) goes away: the hook always writes, so `CredentialsDelivered` is present on every workspace after its first batch. The "conditions freeze on flag-off" runbook note goes too.
- Gap worth a follow-up: Delivered is batch-level (the degrade is handoff absent/unreadable). A per-provider shortfall (a token expired at batch time, an empty token, a mint failure the staged message counts) still reads `True`. Once relay-only is the only path, consider a `False/partial` reason or a per-provider count in the message.

## Tests Run
- `go test ./controller/internal/workspace/ -tags envtest -run TestEnvtestRelayStaging` (KUBEBUILDER_ASSETS 1.31.0): ok — ForeignStagedWriteIsReasserted, DeliveredDegradePersistsAcrossReconciles (both reasons: 3 steady-state passes, a status-writing pass, a failing pass, recovery), ConditionsMatrix.
- `go test ./controller/... ./pkg/apis/... ./pkg/types/... ./pkg/secrets/... ./pkg/mcp/ ./api/internal/services/workspace/ ./api/internal/handlers/ ./local/ ./helm/` (promtool 3.4.1): ok.
- `npx vitest run src/components/chat/HealthBanner.test.tsx`: 20 passed; `tsc --noEmit` clean.
- `golangci-lint run` on the touched Go packages: 0 issues.
