# Worklog: #2155 — the inbox zombie fix: harness-side ask resolutions terminalize the inbox record (the (?) indicator that survives refreshes)

**Date:** 2026-12-08
**Session:** tsk-hilly-crown-upholds (board: Agent DX / Board reliability round 3 — lease ladder v3, epic "sensor consolidation"). Issue #2155 — the D4 validated finding of the state-truth audit.
**Status:** Complete (pending review/merge)

---

## Objective

Kill the live-reported defect: sessions show a (?) pending-question indicator in the frontend even when they have no pending questions, persisting across multiple browser refreshes. Root cause (D4): when a worker's permission ask is resolved by the HARNESS — the #2127 ten-minute deny bound, the turn-end/lease-diff cleanup, the agentd-side Act answer — the resolution never terminalized the API's inbox record. The record stayed `pending` in redis for the full 24h TTL and every browser SSE reconnect re-presented it through `emitInboxOnlyRecords` as a whileAway ask, so the frontend re-added the (?) (the two audit cases: tropical-lobster-rushes, thematic-sodium-folds — both deny-bounded during the flaky provider period, never terminalized).

## The path the resolution event already walks (verified before writing anything)

The three harness-side resolution paths all converge on ONE wire shape before this fix — the premise the fix rests on:

1. **The deny bound** (`enforcePermissionAskBound`, sessionstate/reconcile.go): past the bound it forwards `answer_question{reply:"reject"}` through `actAnswer`; the harness folds `INPUT_RESOLVED` (or a 404 resolves by absence through `resolveByAbsence`, which folds it directly).
2. **The turn-end cleanup** (the lease diff, `diffSessionLease`/`diffSessionResolveOnly`): an ask absent from live truth folds `INPUT_RESOLVED`.
3. **The agentd-side Act answer** (`actAnswer`): the harness's own `INPUT_RESOLVED` lands on agentd's ingest.

Every fold goes through `applyLocked` → `fanoutLocked` — a seq'd frame on the subscriber stream, which is what the API's usagestream consumer drinks (consumer.go:1019 `emitInputResolved` → `usageBridge.InputResolvedWithInternal`). **The event reaches the API today.** The bug is that the bridge consumed it as an SSE publication ONLY — connected tabs cleared their pill, while the inbox record (minted at ask-presentation time by `recordInboxAsk`, #1313) was never touched. The next reconnect re-presented it: the zombie.

## Work completed

- `api/internal/handlers/proxy_inbox.go` — `terminalizeAskOnBridgeResolution` (the #2155 fix proper): resolves the inbox record as `answered` for the resolution's ask id. **Id-space correctness (the detail the naive fix misses):** the record is keyed by the ask's OWN session id — the nested `InputRequest.SessionId`, which agentd's `wireEvent` never translates (it translates only the frame id) — so on refreshed pods the record is HARNESS-keyed while the resolution frame carries the PHRASE on the wire with the harness id additive as `internal_session_id`. The terminalize resolves BOTH keys (each a no-op on an absent record); a missed key is exactly the zombie this issue ends.
- `api/internal/handlers/proxy_usagestream.go` — `InputResolvedWithInternal` calls the terminalize BEFORE the user-broker guard (the inbox clear must not depend on the broker being present).
- **The #1310 supersession** (proxy_inbox_test.go): `TestInbox_InputResolved_KeepsRecordPending` → `TestInbox_InputResolved_TerminalizesRecord`. The 2025-era keep-pending pin ("only the reply routes know the user actually answered; a timed-out ask must STILL re-present") is the design that manufactured the zombies — every deny-bounded/turn-end/Act resolution re-presented as whileAway for 24h. The bridge event carries no answer-kind distinction; the resolution is the harness's authoritative "this ask's lifecycle ended". (Cross-checked: the #2152 outbox branch independently reached the same supersession and the AI review of PR #2225 validated it against the issues — "the #2155/#1310 supersession checks out".)
- **Born-red pins** (api/internal/handlers/inbox_zombie_2155_test.go — all five born RED on the pre-fix tree, verified by running them before the fix):
  - `TestInbox_Zombie_DenyBoundResolution_TerminalizesAndDoesNotRepresent` — the deny-bound shape (worker permission ask; resolution via the bridge; NO human answer anywhere): record terminal + the next snapshot flight (empty live set) publishes NO agent.question/agent.permission — the (?) does not reappear on reconnect.
  - `TestInbox_Zombie_TurnEndCleanup_TerminalizesAndDoesNotRepresent` — the turn-end shape in the refreshed-pod id spaces: record keyed by the harness id, resolution frame phrase-keyed with the additive internal id (the exact `emitInputResolved` shape) — the terminalize must find the harness-keyed record. Plus the no-re-present leg.
  - `TestInbox_Zombie_ActAnswer_Terminalizes` — the agentd-side Act answer leg (question kind).
  - `TestInbox_Zombie_TerminalizedByBridge_LateHumanAnswerStillIdempotent` — duplicate resolution events stay terminal (the resolveScript's terminal guard; the replay ring re-delivering is harmless).
- **The agentd wire pin** (sessionstate/permission_ask_bound_wire_2155_test.go, born green — a regression guard): `TestPin_2155_DenyBoundResolution_LandsInputResolvedOnStream` — the deny bound's resolution PUBLISHES `INPUT_RESOLVED` on the subscriber stream (the wire the API consumes), not merely clearing the projection. The #1722 incident class is exactly a state transition that mutated silently with no publication; this pin holds the deny bound to the ordered-publication bar so a future refactor cannot re-silent it (which would strand the API-side terminalization — the fix consumes THIS frame).

## Evidence

- Born-red: `go test ./api/internal/handlers/ -run 'TestInbox_Zombie'` on the pre-fix tree — all five pins fail on the inbox assertions (the records stay pending after the bridge resolution; the reconnect leg never gets to pass because the terminalize assertion fails first).
- Green post-fix: full `./api/internal/handlers` (90s), `./cmd/workspace-agentd/sessionstate` (35s), `./api/internal/services/inbox`, `./api/internal/services/usagestream` — all pass; `make fmt-check` clean; `go build ./...` and `go vet ./api/... ./cmd/...` clean.

## The two live sessions (acceptance criterion 3)

No backfill: the two zombie records (tropical-lobster-rushes, thematic-sodium-folds) were recorded while their asks were live during the flaky provider period and are never refreshed again — `emitInboxOnlyRecords` only reads, and the snapshot's recovering write (`recordInboxAskFromSession`) re-records only LIVE asks. The key TTL (24h from the last record) expires on its own; the criterion clears after deploy + TTL expiry. The fix's job is that no new zombie is ever minted.

## Relationship to #2152 (PR #2225, open, changes-requested)

PR #2225 wired an equivalent inbox terminalization as "#2155's first dependency" — but its `terminalizeAskOnBridgeResolution(ctx, ws, sessionID, askID)` resolves only the WIRE session id: on refreshed pods that is the PHRASE, which misses the harness-keyed inbox record (the id-space analysis above; their pins use one id for both record and resolve, so the hole is unpinned there). This PR is the standalone #2155 fix on main with the dual-key resolve and the born-red pin set. When #2152 rebases: adopt this dual-key terminalize (same function name, one added parameter — `internalSessionID` — plus the wire id) and keep their `notifyAskResolved` leg on top of it; their `TestInbox_InputResolved_TerminalizesRecord` rename is already present here, so that hunk collapses.

## Honest record

- The distinction between "deny bound" and "turn-end cleanup" is AGENTD-side (which fold produced the frame); at the API bridge both arrive as the same `InputResolved` wire shape. The pins are honest about this: the deny-bound pin drives the bridge with the exact shape the deny bound's fold produces (no answer anywhere), the agentd-side wire pin guards that the deny bound actually publishes, and the API-side pins own the consumption. A single cross-binary E2E (authority → abiclient → consumer → handler) would be stronger but duplicates the composition both halves already pin; the repo's established pin discipline (the #1817 phrase pins, the #1722 publish pins) splits the same way.
- The `answered` terminal status is semantically loose for deny-bounded asks (no human answered); `dismissed` would be equally loose. Terminal-ness — never re-presenting — is the invariant that matters, and `answered` matches what the #2152 branch chose (keeping the two implementations reconcilable).
- The walk-away UX that #1310's pin protected (a user-chat question the user missed re-presenting after the turn dies) is now TTL-bounded instead of indefinite: a genuinely-missed ask stops re-presenting when its key expires. The audit's D4 finding and the #2152 review both sign off on this trade; the outbox (#2152) is the durable-delivery answer for the missed-ask case.
