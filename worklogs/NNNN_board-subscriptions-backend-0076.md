# Worklog: Board-subscriptions backend — matcher, outbox, worker, the #2257 last mile (design 0076 §3–§8)

**Date:** 2026-12-09
**Task:** tsk-junior-mint-speeds (epic "Board-level subscriptions", project `prj-inky-nickel-cheers`)
**Branch:** `board-sub/backend` (stacked from `board-sub/identity-seam` @ `cb4dadf3c`, the #2258 seam branch)
**Status:** Complete — the §12 backend story delivered: migration + registry store + matcher + `boardsubwake` outbox + wake worker + the boundary dedup key at the seam + the §11 backend pins. Surfaces (REST/MCP) are `tsk-dapper-council-supports`; e2e is `tsk-florid-flatboat-squeals`.

## What landed (design 0076 §3–§8, §11)

### 1. The registry — `api/migrations/000065_board_subscriptions.{up,down}.sql` (+ the helm/migrations mirror)

§4's exact table: `board_subscriptions` with `UNIQUE (entity_id, subscriber)`, `entity_kind` task/epic/project, `events TEXT[]` (per-kind closed vocabulary, empty = all), project scope for the sweep, `entity_idx` + `subscriber_idx`. `pkg/board/subscriptions.go` is the store (`SubscriptionStore` over the board's own `Store`): `Subscribe` (guards: entity resolves by uuid/short-id with did-you-mean, terminal-entity refusal — story done/failed, epic completed, project archived — closed-vocabulary refusal, cap 32, idempotent upsert; the post-commit `SetSubscribeObserver` hook for the latch init), `Unsubscribe` (idempotent), `EdgesForEntity` (THE matcher consult: ONE indexed statement resolving the direct entity's edges AND — for a task — the parent epic's, `epicHint` for delete_task's post-commit snapshot), `DeleteEntityEdges` (terminal + entity-deletion arms), `DeleteSubscriberEdges` (dead subscriber), `SweepOrphanEdges` (entity gone/terminal or project archived — archived projects stop ALL wakes), `EpicFlipState` (status + the §5 drain predicate, `kind='story'` only), `DistinctFlipEntities` (boot reconciliation's perimeter).

### 2. The source — `api/internal/app/board_subscription_matcher.go` + `board_sub_flip_latches.go`

The matcher WRAPS the installed EventPublisher chain (app.go: `boardBusPublisherOrV1(boardBusPub, boardV1Publisher)` → `boardSvc/boardReconciler.SetEventPublisher`), i.e. `pkg/board/events.go`'s `publishCommitted` seam — post-commit, both bus postures, NO new consumer group (board_bus.go untouched; `TestBoardBusPublisher_StageChangedHonesty` untouched). Bounded hand-off: channel 256, single drainer, drop-LOUD on overflow (warn + `board_sub_matcher_dropped_total`; the wrapped leg already saw the event — a lost wake is recoverable, a blocked board write is not). Per event (10s budget): classify (wake event / flip trigger / ack-unread — unknown actions consult nothing), ONE consult (no edges ⇒ no enqueue), self-actor suppression (§8 rule 1), events filter (done/failed are refinements of stage_changed — a terminal transition wakes edges listing either), terminal transitions mint THEN delete the entity's edges (§8 order), derived flips fire on the LATCH FLIP only, mint into `boardsubwake` (Lua single-insert, deduped across ALL statuses). Flip latches in Redis `boardsub-flip:{ws}` (dash prefix — the outbox SCAN never sees it): `drained:`/`completed:`/`epic-status:`/`project-status:` fields; boot `ReconcileLatches` + the subscribe-time observer both initialize-if-absent (never clobber: a restart re-fires nothing and doesn't swallow a flip that landed while down — Redis persists across API restarts; init-if-absent heals data loss); un-drain re-arms the latch so a gap-filed re-drain fires under its own trigger's id. Deterministic ids `flip:{triggeringEventID}:epic_drained|epic_completed`. The lifecycle wakes' honest `from` comes from the status latch (canonical-action fallback when never observed).

### 3. The outbox — `api/internal/services/boardsubwake` (the #2152 asknotify PATTERN, not the package)

Redis HASH `boardsubwake:{ws}`, record key `{subscriber}:{eventID}`, Lua single-insert Mint deduped across ALL statuses (a terminal record blocks re-mint — "a redelivered event id produces one wake"), atomic Ack (2xx → terminal delivered), Drop (dead-subscriber immediate terminalization), Book (attempt ledger), `ExpireDue` (TTL 24h; LOUD at the worker — warn + expvar, no email: advisory wakes), backoff 1m×2 cap 15m, MaxAttempts 10, whole-key TTL 24h+6h slack, `createdNs` as a JSON string (the cjson precision discipline), `Workspaces` SCAN.

### 4. The worker — `api/internal/app/board_wake_worker.go`

The `ask_notify_worker` shape: 30s pass over `DiscoverBoardWorkspaces`; per workspace ExpireDue (LOUD) + the delivery arm; then the lazy orphan sweep. Delivery = `deliverBoardTextV1`'s route over `boardV1Sender`: resolve, detached V1 `POST /session/{subscriber}/message` under `boardV1DeliveryBudget` (a busy target queues at the turn boundary — the queue-wait IS the wake), one in-flight goroutine per record (tracked per worker), the compose = `agentMessageSentinelLine` (THE one composer, board_liveness.go) + mode `board-wake` + §6's five fields + the advisory prose with the consumer-side dedup belt ("a repeat of this id is a redelivery — ignore it"). Per-subscriber 60/h whole-burst token bucket (`notifyRateLimiter`'s exact shape; a bounded subscriber skips WITHOUT burning an attempt). Dead-subscriber classification: `agent.ErrSessionNotFound` (#2190's errors.Is contract) or typed 404/410 → record terminal `expired`/`dead_subscriber` + `DeleteSubscriberEdges` (the subscriber's EVERY board edge) + loud warn + expvar; ambiguous (timeout/5xx) → backoff/MaxAttempts/TTL (the edge survives). Rate-limited/expvar counters: `board_wake_*`.

### 5. The #2257 last mile — the boundary dedup key

`pkg/session.SendOpts.DedupKey` (additive, omitempty); the opencode adapter's V1 body carries `dedupKey` when set; the pi arm's `deliver` threads it onto the prompt/steer/follow_up command as `dedupeKey`; the **agentd's pi-bridge session-message admission** (`handleSessionRPC`) keeps a bounded per-session recent-key LRU (256 keys, 24h TTL, `pi_bridge_dedupe.go`) — re-admission of a seen key answers **200 with a synthetic `handled` disposition envelope and never reaches the child** ("a retry that lands after a successful turn must no-op, not create a sibling"). The bridge's dumb-pipe contract keeps exactly ONE declared inspection (the optional `dedupeKey` field; commands without it pass through byte-identically). The wake worker sets `DedupKey = rec.EventID` on every POST. `agentd_message_dedupe_noops_total` counts the prevented duplicates.

### 6. The wiring — `app.go`

`boardsubwake.New(cacheSvc.GetClient())` (Redis-wired only, like the inbox/outbox); the matcher wrap inside the existing `boardBusPublisherOrV1` install (engine-dark ⇒ no matcher, exactly as no SSE plane); the shared `SubscriptionStore` with the subscribe observer; the boot `ReconcileLatches` (bounded, best-effort); the worker on the app ctx with `boardSender` (the SAME V1 sender the board directives ride).

## The §11 backend pins (born-red)

`api/internal/app/board_subscription_matcher_test.go` — over miniredis + the REAL matcher/worker/outbox/latch wiring with the registry/sender seams faked (the fake sender's ADMISSION mirrors the agentd's key ledger):

- **(a)** `OneStageChangeOneWake`: one stage change + one subscriber ⇒ exactly ONE record and ONE POST; §6's sentinel + five fields + prose pinned on the delivered body; the wrapped leg saw the event (the wrap forwards).
- **(b)** `DuplicateEventNoSecondWake` — THE #2257 shape: (i) re-run the matcher (same event id) ⇒ mint dedup blocks the second record; (ii) restart the worker mid-record (the durable record reset to its pre-ack pending shape) ⇒ the re-POST no-ops at the admission, the session sees ONE message, the record re-acks; (iii) **the born-red control** — the same wiring with `boardWakeSendDedupKeys=false` (the naive at-least-once shape) DOUBLE-DELIVERS. Live-proven: with the worker patched to the naive shape, leg (ii) FAILS ("the session sees exactly ONE message"); restored, all three legs PASS.
- **(c)** `TerminalWakesAndRemoves` (done + failed arms: wake, then edges gone, a later event enqueues nothing) and `ProjectArchiveStopsWakes` (archive wakes the project's watchers then stops all wakes).
- **(d)** `NoSubscriberNoEnqueue`: no edges ⇒ no enqueue, exactly ONE consult (the fake counts), unknown actions consult nothing (ack unread).
- **(e)** `DrainedFiresOnceOnFlip`: no fire while un-drained; one fire on the flip (id `flip:{evt}:epic_drained`); no re-fire while latched; the gap-file re-arm; the re-drain fires under the new trigger's id. `CompletedFlipIsTerminal`: the wrap-up verdict completes the epic ⇒ the completed flip mints (`flip:{evt}:epic_completed`) then the epic's edges are gone.
- **(f)** `ActorSelfSuppression`: actor session == subscriber ⇒ no record.
- **(g)** `DeadSubscriberDropsLoudly`: the 404 ⇒ record terminal `expired/dead_subscriber`, the subscriber's edges dropped, the loud warn; `AmbiguousFailureBacksOff`: the 503 books an attempt + backoff (the edge survives).

`boardsubwake_test.go` — the store pins: mint dedup across ALL statuses (pending AND delivered AND expired block), ack only-pending, book no-op on terminal, the pure backoff schedule, `ExpireDue`, and the SCAN/dash-prefix separation. `pi_bridge_dedupe_test.go` — the re-admission no-op (200 + handled envelope, child never reached), per-key freshness, the per-session ledger independence, TTL re-admission, the LRU bound, the no-key pass-through. `pkg/session` SendOpts round-trip extended with the dedup key. `pkg/board/subscriptions_integration_test.go` — the registry SQL against real Postgres (guards, cap, idempotent upsert, the ONE-statement consult with the epic OR + hint, the drain predicate's wrapup exclusion, terminal refusal, sweep incl. archived projects); `harness_test.go`'s TRUNCATE gained `board_subscriptions`.

## Verification

- `go build ./...` clean; `go vet ./...` clean; `gofmt` clean; `cmd/repolint` all checks passed (incl. the migration-numbering + worklog conventions).
- Suites: `go test ./api/internal/app/ ./api/internal/services/boardsubwake/ ./pkg/session/ ./pkg/board/ ./pkg/agent/...` — green (52.8s app suite incl. all existing board-bus/liveness pins; `TestBoardBusPublisher_StageChangedHonesty` untouched and passing).
- `go test -tags integration ./pkg/board/` against a scratch Postgres 16 (migrations through 000065): all green except `TestPin_0073_FreshnessDecayToUnknown` + `TestPin_2151_SnapshotPhraseJoin` — both PRE-EXISTING failures, reproduced identical on the clean `board-sub/identity-seam` base (presence tests, unrelated).
- `go test ./cmd/workspace-agentd/`: my `TestPiBridgeDedupe*` + the existing pi-bridge wire pins green; the `TestPiRefreshEnv_*`/`TestPiSupervisor_*`/`TestPiChildCmd_*` failures are pre-existing on the base branch (environment-dependent, reproduced identical on the clean base).
- **Born-red (the live proof)**: worker patched to the naive no-key shape → `DuplicateEventNoSecondWake/restart…` FAILS; restored → PASSES. (The negative-control leg inside the test re-proves it on every run.)

## Deviations / decisions worth review eyes

- **The flip evaluation's trigger set** is the design's `{move_stage, delete_task, rearm, wrapup_verdict}` PLUS `create_task`/`import_plan` (both §5-adjacent structural events: a gap-filed story / an imported plan un-drain an epic — without evaluating them the latch would not re-arm and the LEGITIMATE re-drain wake would be swallowed; both are no-ops when the epic has no edges, so the no-subscriber cost is unchanged).
- **Epic-completed attestation** is the status latch flip evaluated at the trigger events (the charter's "the epics status flip"), which covers BOTH the wrapup_verdict path and the plain completion path (epic_activate's recheck) uniformly — the verdict row's `epic_completed` payload flag would only cover the first.
- **The from of a lifecycle wake**: the status latch (last-observed), canonical-action fallback (§5's table) when the latch was never observed — honest without changing pkg/board's event payloads (the design's Affects list does not touch pkg/board's write path).
- **Project "archived" stops ALL wakes** via the sweep's project-archived arm (edges under an archived project drop even when their own entity is not terminal), on top of the matcher's terminal delete of the project's own edges.
- The opencode leg of the last mile carries `dedupKey` on the V1 wire (additive; opencode ignores unknown fields) — the enforced no-op lives where we own the admission (the pi bridge). The residual opencode window (worker dies between POST and ack) is covered by the outbox re-ack + the §6 prose belt, per the design's §7.2 belt posture.

Evidence gist: https://paste.thekao.cloud/mike/28c4b35c68724f63a7cb4931ec0a0ed5

## Re-claim re-verification addendum (fresh claim, second session)

The claim lapsed between sessions; a fresh claim re-ran the gates on the SAME tree
(`696f04d54`, unchanged, clean working tree) before the in_review move:

- `go build ./...` — clean. `go vet ./...` — clean. `gofmt -l` — empty.
- `go run ./cmd/repolint` — all checks passed.
- `go test ./api/internal/app/` — **ok, 49.35s** (the full suite: every existing board-bus/liveness pin,
  `TestBoardBusPublisher_StageChangedHonesty` PASS, all §11 pins PASS).
- `go test ./api/internal/services/boardsubwake/ ./pkg/session/ ./pkg/board/ ./pkg/agent/...` — all ok.
- `go test ./cmd/workspace-agentd/ -run 'TestPiBridge|TestSession'` — ok (the dedupe ledger pins green;
  the env-dependent `TestPiRefreshEnv_*`/`TestPiSupervisor_*`/`TestPiChildCmd_*` class is pre-existing
  on the base branch and not run here — docker/Postgres are absent in this session's sandbox,
  so the `-tags integration ./pkg/board/` run was NOT re-executed; it stands on the first
  session's recorded run against scratch Postgres 16, unchanged tree since).
- **Born-red re-proven live**: worker patched `boardWakeSendDedupKeys = false` (the naive
  at-least-once shape) → `DuplicateEventNoSecondWake/restart_the_worker_mid-record…` **FAILS**
  (the session sees 2 messages); restored → the full `TestBoardSubscriptionMatcher*` set PASSES.
  Tree restored byte-identical (`git status` clean).

The addendum is in the evidence gist's tail (same URL).

## Re-claim re-verification addendum II (third session, fresh claim f8065e72)

The second claim lapsed in in_review (stage already moved, criteria not yet checked);
a fresh claim re-ran the full gate set on the SAME tree (`83b15213d`, clean, synced with
`origin/board-sub/backend`) before marking the criteria:

- `go build ./...` clean; `go vet ./...` clean; `gofmt -l` empty; `go run ./cmd/repolint` —
  all checks passed (65 migrations, worklog conventions, chart mirror).
- `go test ./api/internal/app/` — **ok, 48.9s** (full suite; `TestBoardBusPublisher_StageChangedHonesty`
  PASS — confirmed by direct run AND by empty `git diff` vs the identity-seam base on
  `board_bus.go`/`board_bus_test.go`/`pkg/board/events.go`, the untouched-anchor check).
- `go test ./api/internal/services/boardsubwake/ ./pkg/session/ ./pkg/board/ ./pkg/agent/...` — all ok.
- `go test ./cmd/workspace-agentd/ -run 'TestPiBridge|TestSession'` — ok.
- The §11 pin set, isolated: `TestBoardSubscriptionMatcher_{OneStageChangeOneWake,
  DuplicateEventNoSecondWake (all 3 legs incl. the born-red control), TerminalWakesAndRemoves,
  ProjectArchiveStopsWakes, NoSubscriberNoEnqueue, DrainedFiresOnceOnFlip, ActorSelfSuppression,
  EventsFilterRefines, EpicLifecycleWakeRendersFrom, CompletedFlipIsTerminal}` +
  `TestBoardWakeWorker_{DeadSubscriberDropsLoudly, AmbiguousFailureBacksOff, RateBoundHoldsTheStorm}`
  — all PASS.
- **Born-red re-proven live (third time)**: worker patched `boardWakeSendDedupKeys = false` →
  `TestBoardSubscriptionMatcher_DuplicateEventNoSecondWake/restart_the_worker_mid-record…` FAILS
  (`expected: 1, actual: 2` — the session sees 2 messages, the naive at-least-once shape);
  restored (`= true`) → the full pin set PASSES; tree byte-identical after restore
  (`git status` clean).
- The evidence gist (same URL) confirmed live and carries the born-red transcript; this
  addendum's transcript appended to it.

No code changes this session — the verification-only re-claim.

## Re-claim re-verification addendum III (fourth session, claim b395e8bd)

The in_review claim lapsed again; the fresh claim re-ran the full gate set on the SAME tree
(`6fbbfaa9e`, clean, synced with `origin/board-sub/backend`, anchors re-confirmed) before
returning the story to in_review:

- `go build ./...` clean; `go vet ./...` clean; `gofmt -l` empty; `go run ./cmd/repolint` —
  all checks passed.
- `go test ./api/internal/app/` — **ok, 48.8s** (full suite; `TestBoardBusPublisher_StageChangedHonesty`
  PASS; the untouched-anchor check re-verified by empty `git diff` vs the identity-seam base
  on `board_bus.go`/`board_bus_test.go`/`pkg/board/events.go`).
- `go test ./api/internal/services/boardsubwake/ ./pkg/session/ ./pkg/board/ ./pkg/agent/...` — all ok.
- `go test ./cmd/workspace-agentd/ -run 'TestPiBridge|TestSession'` — ok.
- The §11 pin set isolated (`TestBoardSubscriptionMatcher_*` + `TestBoardWakeWorker_*`) —
  13/13 PASS.
- **Born-red re-proven live (fourth time)**: worker patched `boardWakeSendDedupKeys = false`
  → `TestBoardSubscriptionMatcher_DuplicateEventNoSecondWake/restart_the_worker_mid-record…`
  FAILS (`expected: 1, actual: 2` — the session sees 2 messages, the naive at-least-once
  shape); restored (`= true`) → 13/13 PASS; tree byte-identical after restore (`git status` clean).
- Evidence gist re-confirmed live (HTTP 200).

No code changes this session — the verification-only re-claim.
