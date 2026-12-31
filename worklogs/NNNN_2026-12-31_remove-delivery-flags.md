# Worklog: remove the delivery-mode switches (PR 1 of 2)

Story `tsk-obscure-recital-prosper` (owner decision 2026-12-31: remove the
delivery-mode switches and opencode 1.x support, the same principle as the
sidecar/relay-only removal `tsk-claret-octave-upholds`). This PR removes the
two switches; the follow-up PR removes the opencode 1.x code paths.
Base `origin/main` `9fa3ebad9`.

## What changed

- `api/internal/app/app.go` no longer reads `OPENCODE_V2_DELIVERY` or
  `AGENTD_STATE_AUTHORITY`; `ValidateDeliveryFlags` and its boot exit are
  gone. The outbox bounds every deploy ran with (50 s per attempt, 2 min
  lock TTL) are now set unconditionally.
- `ProxyHandler` loses `v2Delivery`/`agentdTerminus` and their setters. Every
  `agentdTerminus.Load()` branch took its "on" arm:
  - `outboxDeliver` is the archived gate plus the agentd ledger deliverer.
    The adapter Send, the V2 SendAsync + promotion-await loop, and the
    `outboxVerify` text-scan oracle (and `deliveryVerifier`,
    `V2PromotionWait`) are deleted; `SetVerifier` is no longer wired.
  - create/send/abort/delete/rename, the question/permission replies, the
    inbox live reject and the auto-approve write through Act only.
  - the ledger probe, usage-stream gate arming, the parked-error sweep and
    the #1732 gate re-arm run unconditionally.
  - `/actions` and `/contract-events` lose the flag-off 501.
- Helm: `api.opencodeV2Delivery`/`api.agentdStateAuthority`, their env
  rendering and the authority-without-V2 render guard are gone. The delivery
  pool workflow drops its two `extraEnv` entries; the reconcile interval moves
  to index 0.
- `docs/runbooks/authority-flip.md` → `docs/runbooks/outbox-park.md` and
  `local/authority-flip.sh` → `local/outbox-park.sh` (park / unpark /
  in-flight only). Config, helm-values, monitoring docs and the OpenAPI
  descriptions no longer describe the flags.
- `pkg/repolint/retired_delivery_flags.go`: fails if any of the four names
  appear outside CHANGELOG.md, `worklogs/`, `design/` and `reports/`; wired
  into `cmd/repolint`'s gin-setmode run beside the deleted-symbols gate.

## Tests

- The handler rows that observed the write path through `mockAdapter`'s
  function fields keep doing so through `bridgeActToMock`
  (`act_bridge_test.go`): a stub Act endpoint that executes each action
  against the handler's current adapter, agentd's actor in miniature. It
  rides an unexported `agentdEndpointOverride` seam (exported for other
  packages as `SetAgentdEndpointForTest`).
- Outbox delivery rows (`proxy_outbox_test.go`, attachments, golden bytes)
  now drive a stub ledger (`admittingLedger`).
- Deleted as flag-off/oracle-only: `proxy_outbox_verify_test.go`,
  `proxy_v2_bridge_test.go`, the `*_FlagOff*` rows, the V1-wire E2E send /
  create / abort / model-forwarding rows, `TestOutbox_RetrySkipsAlreadyDelivered`,
  `TestOutboxDeliver_NonTerminus_*`, the adapter auto-approve rows and the
  `TestFlagMatrix_IllegalComboRejected`/chart delivery-regime rows.
- `go test ./api/... ./helm/ ./local/ ./pkg/repolint/` green locally.

## Deadcode

`deadcode -test=false ./api/... ./pkg/... ./cmd/...` before/after: one new
entry, `outbox.Ambiguous` (only the deleted adapter path wrapped errors with
it). The outbox's verifier seam goes with the oracle's remains in PR 2.

## Ops

talos-ops-prod `kubernetes/apps/llmsafespaces/llmsafespaces/app/helm-release.yaml`
sets both names in `api.extraEnv` (lines 128-147). Harmless after this
merges; the orchestrator removes them there.
