# Worklog — the recovery banner that never ended: one-page tail + timestamp ordinals

Lane: `tsk-windy-magnet-pearls`. Owner report 2026-12-29: workspace 091fa3f6
showed "This workspace is recovering from a fault — session states are
syncing (1 remaining)" for a day.

## Root cause (file:line on main b79b85b41)

1. `cmd/workspace-agentd/sessionstate/authority.go:936-937` — every reseed
   sets `presenceRederive=true` and the row to `unknown`.
2. `cmd/workspace-agentd/sessionstate/presence.go:255-257` — while the flag
   is set the row derives `unknown`; live frames never clear it.
3. `cmd/workspace-agentd/sessionstate/presence_loop.go:236-301`
   (`rederivePass`) clears it only when `SessionEventCounts` succeeds,
   retrying every 15 s forever.
4. `cmd/workspace-agentd/sessionstate_wiring.go:315-337`
   (`SessionEventCounts`) walked the WHOLE history at
   `messageEvidencePageSize=50 × messageEvidencePageBudget=40` (L522-523):
   a hard 2000-message ceiling (its doc comment said 500/page — stale).
   Past it: "page budget exhausted — count unproven" → unknown forever.
5. `api/internal/server/router.go:1612-1615` counted ANY unknown row
   published in the last 10 minutes — the ~60 s re-publish kept it fresh.

The stuck session was the orchestrator's own (`ses_d517bb4a7ffe…`, ~2950
messages) — live, not a ghost.

## Fix

- `sessionstate/presence_ordinal.go`: the Lamport rule
  `new = max(prev+1, ts_ms)` on every live event and on the boot
  derivation; `PresenceTailReader` (newest ≤10 messages, metadata only);
  `NormalizeStoreTimestamp` (s / ms / µs / ns / RFC3339); the durable
  high-water mark `presence-ordinals.json`.
- `sessionstate/presence_loop.go` `rederivePass`: one tail read per
  session (8 walkers, batch 128); read errors keep `unknown` with
  exponential backoff and degrade after 5 failures; 404 reaps; an open
  tail turn with no live owner ends as interrupted; a store-attested owner
  folds busy.
- `sessionstate_presence_tail.go`: the V1 (newest-N ascending, one GET, no
  cursor), 2.x (newest-N descending, `{"order":"desc"}` cursor) and pi
  (file scan) tail readers.
- `api/internal/server/router.go`: banner rows must have
  `state_since > now() - 15 min`.
- `pkg/board/ladder_v3.go`: the R3 reaction rung compares motion (`!=`),
  so an ordinal reset (rollback, lost high-water) never reads as silence.
- `spec/tla/PresenceOrdinal.tla` + `NEG_OrdinalPlainMax`,
  `NEG_OrdinalDecreasesOnRestart`, `NEG_IdleOnReadError`.

## Consumer audit (reaction_seq / turn_seq)

| Consumer | Use | Needs totals? |
|---|---|---|
| `pkg/board/ladder_v3.go:612` R3 reaction rung | live value vs the stamp-time anchor | No — motion only (now `!=`) |
| `pkg/board/reconciler.go:3461` / `quiet_wake.go:293` anchor stamp | reads the value, stores it | No |
| `api/internal/handlers/proxy_presence_watcher.go:307,348` | `turn_seq` as an SSE idempotency key; the diff keys on state | No |
| `pkg/board/presence.go:237` | non-negative validation | No (ms fits bigint) |
| frontend `fold.ts` / ChatPage `ifTurnSeq` | `SessionTurnSeq` = `rec.turnID`, a different ordinal | Unaffected |
| `spec/tla/TurnLifecycle.tla` `seq` | the turnID admission ordinal | Unaffected |
| sessionstate TLA+ | no presence model existed | New `PresenceOrdinal.tla` |
