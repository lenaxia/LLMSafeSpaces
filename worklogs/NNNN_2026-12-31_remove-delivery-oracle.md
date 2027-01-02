# Worklog: remove the text-scan delivery oracle and dead 1.x adapter wrappers (PR 2)

Story `tsk-obscure-recital-prosper`, PR 2 (stacked on PR 1, the delivery
switches). With the outbox delivering only through the agentd ledger, the
transcript oracle and the store-explicit 1.x/2.x adapter wrappers had no
consumer; `deadcode` reported most of them unreachable.

## What changed

- `agent.Adapter` loses `VerifyDelivery`. Deleted with it: opencode's
  `verifydelivery.go` + `verifyclient.go`, pi's `VerifyDelivery`,
  `verifyScan`, `entryTimestampFloor`, `verifyClockSkew`, and the
  harness-router / systemnotices / test-fake pass-throughs.
- `outbox`: `Verifier`, `Verdict*`, `SetVerifier`, `Ambiguous`,
  `AmbiguousError`, `VerifyDelay`, `VerifyBackoff`, `MaxVerifyBackoff`,
  `MaxVerifyAttempts`, `verifyBackoffFor` and the ambiguous branch.
  `verifyOne` keeps the one path the nil-verifier wiring already ran: back
  to pending with the attempt counted. The `verifying` status, Recover's
  requeue and the unverifiable sweep stay (persisted state; harmless).
- opencode: `AdapterV1`/`NewAdapterV1`, `AdapterV2`/`NewAdapterV2`,
  `getHistoryV1`, `getHistoryV2Store`, and the unreachable `Dialect`
  methods (`Session{Create,List,Message,PromptAsync,Abort,Get}Path`,
  `IsSession{Idle,Busy}`).
- Tests: oracle-only rows deleted (opencode `verifydelivery_test.go`,
  `verifyclient_test.go`, the `*VerifyDelivery*` arms and pin-gate rows, pi
  `TestContract_VerifyDelivery_*` / `TestVerifyScan*`, the outbox ambiguity
  and verifier rows and the ambiguity storm). Kept and adapted: the Recover
  race row (a plain successful delivery), the both-copies claim row, the
  V2-history rows (`newV2StoreReader`), and a new
  `TestVerifying_ReturnsToRetryWithAttemptCounted`. The five real-binary
  harness legs use `localspawn.PromptCount` (count == 1, stronger than the
  oracle's "present").
- B8's battery pin (`docs/harness-behavior-pins.json`, Makefile) moves to
  `TestAdapterV2Arms_GetHistory_Paged`.
- Docs: the stale 1.18.x pin mentions in the release checklist, the
  runtime-environments page and the helm values example now name 2.5.1.

## Deadcode

`deadcode -test=false ./api/... ./pkg/... ./cmd/...` against the base:
every symbol the story names is gone (isAmbiguous, getHistoryV1,
getHistoryV2Store, AdapterV1/V2 and their methods, the eight Dialect
entries, verifyDeliveryV1/V2StoreResolved), and nothing new appears.

## What remains of 1.x

The adapter's per-pod generation dispatch still carries V1 arms (history
via `historyFromV1Store`, the V1 count walk, the V1 dialect routes for
asks), agentd's boot generation latch, the CI frozen-1.18.35 leg and the
1.18 fixtures. They are reachable (the probe still classifies a non-JSON
`/api/info` as 1.x), so collapsing them is its own change.
