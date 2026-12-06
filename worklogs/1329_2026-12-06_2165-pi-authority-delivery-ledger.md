# Worklog: #2164 scope 1 — the pi session-state authority + delivery ledger (the chat blocker, #2165)

Branch `fix/2165-pi-authority-delivery-ledger` (isolated worktree `/workspace/pi-authority-2165`).
Parent #2164 (epic "pi S2/S3 platform-side integration — the chat works end-to-end"), story
tsk-turbid-scroll-refrains. The adversarial design review (early-tram-mines, on #2164) amended
this charter; its findings are cited below as [Am. N].

## The defect

`sidecar_mode.go`'s pi branch skipped `deps.stateAuthority` entirely (the "nil-safe by design"
comment — in practice silently-absent surfaces). Consequences, per the #2164 evidence table:

- `server.go:611` never mounts `HarnessABIService` on the pi pod's user mux → the outbox
  terminus's `POST /llmsafespaces.abi.v1.HarnessABIService/Deliver` 404'd → **a pi workspace's
  first chat message sat `pending` in the queue forever**.
- The usage stream (same mount, the Events op) died with `unimplemented: HTTP status 404`
  every ~2s.
- Three adjacent wrong-harness dispatches (review §1 items 15/B/D): `deps.interrupter` was
  constructed from the opencode actor unconditionally (relay-kill/resync-apply interrupts
  404'd at the bridge), the 0071 notifier bus got a nil authority (no wake source on pi),
  and the presence fold derived rows from the harness-status store (a second view of the
  same JSONL records).

## The fix — the AgentConfigWriter ruling applied to the authority seam

The sessionstate authority is dialect-free machinery with injected seams
(EventParser/StoreReader/Admitter/Actor — `sessionstate/authority.go`). The opencode
implementations lived in `sessionstate_wiring.go`; **`sessionstate_pi_wiring.go` is their pi
twin**, constructed at the ONE harness-selection point the sidecar boot already has
(`wirePiSidecarAuthority`, called from sidecar_mode.go's pi branch):

- **Parser** — `pi.EventTranslator` (NEW, exported in `pkg/agent/pi/client_events.go`: the
  stateful per-session record→contract-events translator Stream runs per subscription,
  lifted to process scope) + the wiring layer's `contractEventToABI` over the shared
  session→ABI converters. One ABI event per record; the settle contract (agent_start busy,
  agent_settled idle — agent_end never settles) is the piStateAggregator's own pinned
  discipline, re-derived at the parser. The compaction pair collapses to its MESSAGE_END.
- **Store** — the bridge surface: `ListSessions` (the file scan — the dir IS the list, works
  while pi is down) seeds statuses with LiveBusy folded from the injected harness-status
  snapshot (the SAME closure `setSeamPiBusyStatuses` reads — one busy source); `MessagePresence`
  answers from the persisted transcript (pi's durable ENTRY ids are the message ids); `SessionEventCounts`
  (the PresenceRederiver) counts tool parts + assistant messages off the same transcript;
  `PendingInputs` is the §1.5 authoritative empty (pi has no ask surface).
- **Admitter** — the pi adapter's `Send` (set model → prompt → settle wait → authoritative
  final message), returning the durable entry id for promotion correlation. **Pi has no
  keyed upsert**, so admission idempotence across the crash/timeout window rides the
  text-scan oracle (`piNewestUserEntryForText` — the adapter's SendAsync correlation
  discipline, read-side): a re-drive whose user message already landed resolves the
  existing entry WITHOUT a second prompt. Promotion on pi is store-evidence-driven (the
  #1311 reconcile arm: admitted + entry-id present → promoted) — the projection's stream
  events carry pseudo ids by pi's own wire nature (ids exist only on persisted entries),
  so the ledger's message-id arm rests and the evidence arm is the correlation path.
- **Actor** — the pi adapter's typed verbs: Interrupt is the abort dance (clear_queue →
  abort → requeue, the queued-input-survives contract), plus CreateSession/Send/Delete/
  Rename/SwitchModel. ANSWER_QUESTION / SWITCH_AGENT / COMPACT carry the typed
  not-supported (no pi surface — §1.5; pi compacts automatically).

Everything durable is the authority's OWN machinery, inherited verbatim: the WAL delivery
ledger on the platform/ PVC subPath (fsync-before-ack, I9), (entryID, attempt) dedupe (I5),
boot replay (`ReplayUnresolvedDeliveries` — called by the existing
`startStateAuthorityReseed` after the first reseed, now firing on pi), the durable seq
cursor, per-session single-flight, the reconcile cadence (the watchdog loop now runs on
pi — `sidecarAuthority != nil` gates it, no branch change needed).

**The event source** (`runPiEventPump`): opencode's sidecar feeds Ingest off the SSE
tracker; a pi pod's children speak per-session JSONL through the bridge, so the pump
subscribes one SSE per session-dir row (bounded 256, resubscribing on stream death) and
feeds the records to Ingest with the session id injected (`pi.InjectSessionID`/`RecordSessionID`
— the documented transport annotation, exported). The pump is the SOLE Ingest feeder on a
pi pod — [Am. 2c]'s single projection.

**The mount needed no server.go change of substance**: `deps.stateAuthority != nil` mounts
the generated connect handler (plus a new optional `deps.stateAuthorityGate` wrap — below).
`wireSidecarNotifierBus` takes `sidecarAuthority` — non-nil on pi now, which is [Am. 2b]'s
whole wiring change: the notifier's Stream/Snapshot wire to the authority, and its
FactsPull/Deliver legs already route through scope 5's harness-keyed `seamClientWithPassword`
(pi arm: `SessionSend` → the bridge's prompt).

## The binding amendments

- **[Am. 2a]** `deps.interrupter` is re-pointed through the pi authority's actor
  (`newPiSessionInterrupter` — the same seam shape as the opencode leg's, harness-correct).
  Pin: `TestPiInterrupterInterruptsPiTurn` — the interrupter completes against the pi
  surface, the child's command log shows clear_queue+abort (the pre-fix opencode actor
  404'd at the bridge's /v1/pi/*-only mux), and the aborted settle clears the fold's busy.
  The wiring-level mutation anchor (`TestPiSidecarWiringIsBornRed`) pins that the wired
  interrupter no longer POSTs opencode's `/session/:id/abort` shape.
- **[Am. 2b]** the 0071 surface's wake delivers on pi wiring. Pin:
  `TestPiNotifierWakeDelivers` — a subscription registered through the production
  `wireSidecarNotifierBus`, a busy→idle transition through the REAL fold path (Ingest →
  fanout → Run), and the settle notification DELIVERED to the subscriber's session
  through the pi seam arm (the subscriber child's prompt in the fixture command log).
- **[Am. 2c]** the presence fold's source is named and single: with the authority mounted,
  `piSidecarLoops` runs the authority's own presence publisher
  (`piPresencePublisherStart` — the authority's fold IS the ordered stream's projection);
  the harness-status-store derivation (`runPiPresencePublisher`) is the authority-ABSENT
  degraded fallback only, never a second live view. Rows stay diagnostic-class
  (`PresenceHarness "pi"` — the review's "no posture change" ruling; the class constant
  is now named in the sessionstate package beside `PresenceHarnessOpencode`).
  Pin: `TestPiPresenceFoldSourceIsAuthority` — rows published from the authority's fold
  (harness "pi"), with no poller snapshot in play (the pre-fix store-derived path
  publishes nothing without one).
- **[Am. 12]** mounted-but-degraded is LOUD: `piStoreHealth` tracks the store reader's
  viability (degraded = last read failed, none succeeded since; fresh boot is unknown,
  not degraded); `authorityDegradedGate` wraps the mounted ABI surface (installed via
  `deps.stateAuthorityGate`) answering a typed 503 `{"code":"unavailable", …}` while
  degraded, and the pi statusz handler appends the warning line
  (`deps.stateAuthorityWarning` → StatuszResponse.Warnings). Never the silent-absence
  404 class. Pins: `TestPiAuthorityDegradedGateTyped503` + `TestPiAuthorityHealthyGatePassthrough`.

## Acceptance evidence (the born-red pins — `sessionstate_pi_wiring_test.go`)

All pins ride the REAL path: the production `wirePiSidecarAuthority` construction over the
REAL bridge (`newPiBridge` + the per-session policy + the scripted pi fixture binary —
`pi_fake_test.go`'s TestHelperProcess pattern), the fake's file-driven knobs standing in
for the persisted session truth.

- **AC1 (the chat blocker)** — `TestPiDeliverLandsInLedgerAndQueueDrains`: Deliver lands
  (200, `LEDGER_STATE_LEDGERED`), admission drives through the bridge (prompt → settle),
  the store evidence promotes the row (one Reseed pass — the #1311 arm), and
  `InFlightDeliveries()` reaches 0 (the M4 flip-gate drain). Pre-fix: the Deliver POST
  404'd — the "Hi pending forever" case. Companion pins:
  `TestPiDeliverDedupeByEntryAttempt` (the I5 (entryID, attempt) dedupe — no second prompt),
  `TestPiAuthorityMountsOnUserMux` (the mount-level fix).
- **AC2 (the usage stream + WAL discipline)** — `TestPiUsageStreamMountsAndStreams`: the
  Events op answers the snapshot frame then LIVE frames for pump-ingested records (the
  pre-fix pod answered 404 every ~2s). `TestPiLedgerBootReplayRestoresInFlight`: a delivery
  ledgered but un-admitted when agentd died mid-settle-wait is replayed by the next boot's
  reseed (`ReplayUnresolvedDeliveries` re-drives admission; the row completes). The
  AdmitterTimeout injectability is the `piAdmitterTimeoutBudget` package var (the #1315
  discipline — the pin drives the hung-turn window without wall-clock waits).
- **AC3 (gates)** — `make fmt-check` clean, `go build ./...` clean, `go vet` clean, the
  full `cmd/workspace-agentd` + `pkg/agent/pi` suites green.

Born-red verification (mutation, the house discipline): each wiring line's red mode is
exercisable by deleting it — `TestPiSidecarWiringIsBornRed` documents the four mutations
(the mount assignment, the interrupter re-point, the gate, the warning) and the per-pin
assertions redden against each.

## Deliberately out of scope (the review's own scoping)

- The 18 MCP seam sites (scope 5, #2175 — LANDED; the notifier's seam legs now ride it).
- Models routing (scope 2, #2166) and the boot config chain (scope 3, #2167 — LANDED).
- The supervisor's turn-end journal (`pi_board_turnend.go`) stays as-is: it is a DIFFERENT
  artifact surface (the cross-process /exchange file journal) from the authority's
  stream-side EVENT_TYPE_BOARD_TURN_END emission (the opencode leg's
  applyHarnessEventLocked twin) — two artifact surfaces, not a double emission onto one.
- Session-index harness label hardcoding (review Am. 11, notes-class, filed on the parent).

## Review round 1 (CHANGES_REQUESTED) — remediated

The AI reviewer (PR #2184, head 2e7dc140c) found four issues; all remediated:

1. **pi-text-scan-oracle (correctness, merge-gating)** — the admitter's text-scan
   pre-check was windowless: a distinct outbox entry carrying identical text resolved
   onto an older delivery's durable user entry and was acknowledged without a second
   turn — silent message loss. Fix: the `sessionstate.Admitter` seam now carries `since`
   (the delivery row's ledger stamp — the driver passes `rec.UpdatedAt`; keyed dialects
   may ignore it, the interface doc says which and why); the pi oracle windows by
   `since - 2m` (the `verifyClockSkew` discipline). Born-red pins:
   `TestPiDeliverDuplicateTextNewEntryPromptsSecondTurn` (two same-text entries ⇒ two
   prompts, both rows drain) + `TestPiAdmitterWindowIdempotenceReDrive` (the in-window
   re-drive resolves idempotently — no re-prompt; an out-of-window row prompts).
2. **pi-event-pump-attach-spawn (robustness, merge-gating)** — the pump's
   `t.Session(...)`+`Events` attached a ~79 MiB pi child per persisted session row (the
   dir only shrinks via delete; nothing reaps attached children). Fix: the bridge's
   events endpoint gained `?attach=0` (the pump's signature; API-side consumers keep the
   attaching default unchanged) and the pump now speaks the SSE contract directly
   (its own GET + `data: ` line parse) — no attach, no Transport dependency. Records
   reach the armed feed exactly when a turn runs (the admission path's own attach
   feeds the hub). Born-red pin: `TestPiEventPumpDoesNotSpawnIdleChildren` (planted
   rows ⇒ no `.boot` files; a prompt still feeds the fold).
3. **sidecar-pi-doc-dup (style)** — the `wirePiSidecarAuthority` doc block was
   duplicated mid-sentence with contradictory return contracts; one accurate contract
   kept.
4. **eventtranslator-concurrency-doc (style)** — the exported `EventTranslator`
   claimed full concurrent safety; the mutex guards only the map lookup. The doc now
   states the real guarantee: concurrent across DISTINCT sessions, same-session
   records serialized (the pump's own discipline).

The reviewer also confirmed the core fix sound ("the authority mounting over the real
bridge with the inherited ledger machinery and the four amendments wired — remains
sound") and classified the Trivy red as a pre-existing frontend lockfile CVE (path
untouched by this Go-only diff).

## Review round 2 (CHANGES_REQUESTED, narrowed) — remediated

Two merge-gating findings; both remediated at the r2 head:

1. **pi-text-scan-oracle (still-open, narrowed)** — the r1 window anchored on the
   ATTEMPT row's Deliver-arrival stamp widened backward 2m: a same-text repeat
   delivered within that window absorbed onto the prior entry (silent loss at the
   common chat cadence). Fix: the floor is now ENTRY-scoped — `deliveryLedger.
   entrySince(entryID)`, the entry's FIRST ledger stamp (every attempt's own write
   lands after it; an older delivery's write lands before it), with a seconds-scale
   skew (`piAdmitOracleSkew` 5s — agentd's sidecar ledger clock and pi's main-
   container entry timestamps share one kernel clock; the 2m API-plane skew was the
   wrong plane's constant). The driver passes the entry-scoped stamp through the
   Admitter seam (the attempt row's stamp as fallback when no row is found).
2. **pi-dup-text-pin-vacuous (test-integrity)** — the duplicate-text pin was born-
   GREEN: the fake's prompt handler never wrote the delivered text into the
   get_entries surface, so the pre-check missed regardless of windowing. Fix: the
   fake persists the prompt's text as a NOW-stamped user entry (real-pi's "the run
   starts by persisting the user entry" shape — `piFakePersistUserEntry`), and the
   pin ages the prior entry past the window (`piAuthAgeUserEntries`, the reachable
   sequential cadence — the outbox's per-session delivery lock serializes A before
   B posts). MUTATION-VERIFIED at this head: reverting `piNewestUserEntryForText`
   to the windowless scan redds BOTH `TestPiDeliverDuplicateTextNewEntryPromptsSecondTurn`
   (1 prompt, not 2) and `TestPiAdmitterWindowIdempotenceReDrive` — the Deliver-path
   window is pinned.

The reviewer's FIXED verdicts carried forward: the no-attach pump
(?attach=0 + the pump's own SSE client — `TestPiEventPumpDoesNotSpawnIdleChildren`)
and both comment-truth fixes.
