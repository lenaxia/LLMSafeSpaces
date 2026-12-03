# Worklog: #2118 — turn-end frames lost while the usagestream gate is closed: the claim-scoped ungated turn-end lane

**Issue:** [#2118](https://github.com/lenaxia/LLMSafeSpaces/issues/2118) (filed from the #2100 root-cause finding, prod DB+API logs 2026-11-20/22)
**Branch:** `fix/2118-board-turn-end-lane` (off `origin/main` @ ef8f7a85f, rebased onto eb784d6f1 pre-push)
**Worktree:** `/tmp/opencode/2118-board-lane-wt` (isolated, the repo's lane convention)
**Findings comment (process: before any PR):** issues/2118#issuecomment-7389048812

## What this lane is

The #2100 event-path acceleration's remaining delivery hole. The due-mark
path shipped in #2061/#2064/#2065 assumed the turn-end event reaches the
API's fold; #2118 proved the assumption false in board-only topologies:

- Emission: `EVENT_TYPE_BOARD_TURN_END` at the harness-attested settle fold
  (`cmd/workspace-agentd/sessionstate/board_turn_end.go:49/:92`, ungated under
  transport v2) — one site, structurally enforced (anti-#2040).
- Subscription: the API's ONLY consumer is the busy-gated usagestream
  singleton (`api/internal/app/app.go:1939` installs the observer chain;
  `consumer.go:743` fires it per frame). The gate is armed exclusively by
  user-activity triggers: user SSE (`proxy_stream.go:71`), proxy-routed
  adapter writes (`proxy_adapter_crosscutting.go:160`), outbox deliveries
  (`proxy_lifecycle.go:475`), the 60s re-arm pass
  (`proxy_state_reconciler.go:155`).
- A board worker drives its session pod-locally — its autonomous turns
  traverse none of those. Once board-only: the gate drops after
  `DefaultIdleDrop=30s` all-idle (`consumer.go:190`), and every (re)open arms
  a FRESH client — snapshot-first — because "the fold (and its cursor) is
  in-memory: it dies with the gate" (`consumer.go:264`). The pod's ring may
  retain the frames, but the ring only serves cursor-holders, and the
  reseed/snapshot paths apply through plain `applyLocked`, which can never
  re-publish a due-mark-eligible event. **Unrecoverable by construction.**

Incident shape (from the issue): worker parked 22:44:10; the 22:44:48 fold
(the workspace's OTHER session) proves a gate existed but was cursorless;
zero nudges for 46+ minutes; a silent renewal; first sentinel at the expiry
boundary. `ConsumeTurnEnd`'s guarded UPDATE (`pkg/board/due_mark.go:137/:162`)
never ran.

## The fix decision (the issue named two mechanisms; a third was evaluated)

- **agentd→API push — rejected.** Works gate-independently, but duplicates
  the delivery fold (push + stream converge on the same watermark), adds a
  new authenticated internal endpoint + TokenReview surface, and re-implements
  delivery durability the pod's ABI ring already provides. The defect is not
  durability — it is that the only subscriber's LIFETIME is user-activity-scoped.
- **Store-side park detector — rejected.** Without pod consults it collapses
  into the sweep's own wall-clock semantics ("idle for a while" IS the lease
  window; no acceleration remains). With per-claim consults it re-derives
  busy-truth the authority already publishes as events, and cannot carry the
  turn window (`TurnStartedAt`) the v2 store-side advance derivation keys on.
- **Claim-scoped lane — landed.** The subscription set is the claim registry's
  own live answer; the lifetime is the CLAIM's, not an activity window. At the
  settle instant the claim exists by construction, so the lane is connected.

## What landed

1. **`api/internal/services/usagestream/lane.go`** — the Lane: per-workspace
   ungated subscriptions driven by `LaneConfig.Workspaces`; reconcile on a
   ~10s cadence (default; fail-open on query errors); run loop = the busy
   consumer's minus the idle watchdog, the bridge/billing/consult legs, and
   the gate semantics (frames route to `OnFrame` only). Client reuse across
   stream retries (design 0069 posture) keeps the fold+cursor alive for the
   claim's lifetime — the "cursor dies with the gate" mechanism closed
   structurally. Loud-once resolve warns (a suspended-with-claims workspace
   retries forever; it must not log forever). expvar:
   `board_turn_end_lanes{,_opened_total,_closed_total}` +
   `board_turn_end_lane_{set,resolve}_errors_total`.
2. **`api/internal/app/board_turn_end_lane.go`** — `boardClaimWorkspaces`:
   the production claim-set query (the due-mark's own predicate:
   in_progress + claim_token + not paused + not pending; Suspending/Suspended
   skipped via `newBoardSuspendSource` over the watcher's phase cache).
3. **`api/internal/handlers/proxy_usagestream.go`** — `UsageStreamLaneSeeds()`:
   one pod-resolution seam (`agentdEndpoint`) + one client factory shared by
   both consumers.
4. **`api/internal/app/app.go`** — the wiring: the composite observer
   (`chainFrameObservers(hub, turnEnds)`) is hoisted, installed on the
   proxy's `SetFrameObserver` AND passed to the lane; the lane runs on the
   app context.
5. **AC3** (`consumer.go` + `board_due_mark.go`): `ClearDerivedBusy` —
   every ACCEPTED fold invalidates the gate's derived-busy latch under both
   identity keys (`SetBusyLatchClear`, late-bound). The snapshot re-seed on
   reconnect (already pinned: `TestReconnectReconcilesDerivedTruth`,
   `TestInStreamReseedReconcilesDerivedTruth`) stays the other belt.
6. **AC4** (`pkg/board/service.go`, `rows.go`, `reads.go`, `board_due_mark.go`):
   `TurnEndFoldQuery(workspaceID, refs) (time.Time, bool)` — the fold source
   is claim-scoped (per-(workspace, ref) stamps, both identity keys,
   FIFO-bounded); `healthEventChannel` scans the perimeter's live claims and
   marks `degraded` iff SOME claim's channel is stale-or-never-folded
   (`stale_claims`, `claims_unattributed` new fields).

## Verification

- **Born-red, verified on pre-fix main** (scratch worktree at `origin/main`,
  the same board-only scenario, no lane): 700ms of park — no fold, no
  due-mark, lease stays armed (4 consecutive green runs of the negative
  scenario; the scenario code is the pin's hole leg byte-for-byte).
- **The pins** (`api/internal/app/board_2118_pins_test.go`): the board-only
  shape end-to-end (real Postgres, real engine + reconciler + production
  nudger, the lane wired over the PRODUCTION claim-set closure and a fake pod
  ABI stream; NO usagestream consumer in the rig — gate closed by
  construction): lane discovers the workspace → the turn-end lands the fold
  (`board_turn_end_events_folded_total` +1) → the due-mark collapses the
  lease within the sweep bound → the FIRST sweep nudges (park→nudge ≤ 2
  sweeps). The hole leg pins the negative. AC3: both-keys latch clear,
  watermark-idempotent. AC4: two-claims-one-workspace masking shape.
- **CI:** a dedicated `secrets-integration.yml` step runs `TestPin_2118*`
  with -race against the PG service (ci.yml's -short job has no Postgres).
- **Local:** `go test ./api/... ./pkg/...` green; `pkg/board -tags=integration`
  full suite green (62s, real PG); usagestream suite -race green; `make
  fmt-check` clean; `go vet` clean.

## Non-goals honored

No drive-by refactors; no sweep-backstop semantics change (R5); no
`NudgeMeasureWindow`/`LeaseDuration` tuning; the emission site untouched
(anti-#2040); billing/bridge/consults untouched (the lane adds zero billing
legs). The pi topology's turn-end journal (never consumed by anything —
`pi_board_turnend.go` journals, no reader exists) is a KNOWN sibling gap
recorded in the issue, not addressed here: the pi leg's emission never
reaches the ABI stream at all, so the lane alone cannot carry it (the
journal-reader bridge belongs to the #1906-transport family).

## Coordination

Adjacent to the #2127 permission-stalls lane (its app.go diff is additive
spawnOpts — mine composes over the same wiring block; trivial union) and
the landed #2130/#2134 lanes (rebased clean). My pkg/board touches are
reads/service/rows (health seam) — the #2129/#2130 reconciler/liveness
changes merged without conflict.
