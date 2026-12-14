# 0076 — Board-entity subscriptions: story/epic/project watch edges + idempotent wake delivery

**Status:** Design (2026-12-09) — the spec the epic's implementation stories build against
(`tsk-junior-mint-speeds` backend, `tsk-dapper-council-supports` surfaces,
`tsk-florid-flatboat-squeals` e2e). Anchors verified against `board-sub/identity-seam`
@ `63cc61c21` (stacked from `origin/main` @ `4bcd7ee6d` — the #2258 seam branch; the
seam is a precondition of this design: pi sessions could not subscribe before it).
**Date:** 2026-12-09
**Issues:** #2258 (the harness-neutral caller identity — the subscriber edge rides it) ·
#2257 (the redelivery storm — idempotent delivery is non-negotiable, its lesson quoted in §7) ·
#2152 (the ask-notification outbox — the delivery pattern this design reuses) ·
design 0071 (session idle-subscriptions — the registry shape mirrored) ·
design 0072 (the workspace event bus — the vocabulary topics already carry stage changes)
**Affects:** `api/internal/app/{app.go,board_subscription_matcher.go (NEW),board_wake_worker.go (NEW),board_bus.go}` ·
`api/internal/services/{asknotify (the pattern reference, unmerged branch),boardsubwake (NEW)}` ·
`api/internal/handlers/board_subscriptions.go (NEW)` + `api/internal/server/router.go` ·
`api/migrations/000065_board_subscriptions.up.sql (NEW)` ·
`cmd/workspace-agentd/{mcp_server.go,mcp_tools.go,board_manager_tools.go,strict_board_args.go}` ·
`runtimes/opencode/plugins/llmsafespaces-origin.js` · `sdks/` (regen). No sessionstate, controller, or frontend changes.

---

## 1. The problem

Design 0071 gave sessions a push primitive for *sessions*: `subscribe_session` wakes a
manager when a watched worker's turn completes. Nothing wakes a session when a **board
entity** moves: a manager that delegated a story (`board_move_stage` by the spawned
worker), an orchestrator waiting on an epic's drain, a coordinator watching a project's
pause state — all of them poll `board_list` / `board_health`. The board *has* the events
(every mutation writes a `board_events` row and, when the bus is armed, publishes
`task.{id}.stage_changed` — board_bus.go's vocabulary topic), and it *has* a delivery
vehicle into sessions (the V1 `POST /session/:id/message` seam the directives and
session-wakes ride) — but nothing connects the two, and nothing connects them
**idempotently**, which #2257 just proved is the difference between a feature and an
incident: a single user message was redelivered ten times because the retry path had no
dedup key. A wake fan-out built without that lesson would multiply the same class across
every subscriber of every story.

The charter: entities (story/epic/project) with subscribe/unsubscribe/list mirroring the
session-watch registry; an event grammar; idempotent delivery via the #2152 outbox
pattern; lifecycle rules; MCP + REST parity.

## 2. The settled assessments

- **API-side or agentd-side? → API-side.** The session notifier (0071) lives in
  `cmd/workspace-agentd` because its event source (the sessionstate authority) and its
  delivery target (the seam POST) are both pod-local. Board subscriptions invert both:
  the event source is the `board_events` commit plane in the API (the
  `EventPublisher` seam every committed row crosses — `pkg/board/events.go:113`,
  `publishCommitted`), and the subscriber can be any session in the target workspace,
  reachable from the API over the same V1 route the board directives use
  (`api/internal/app/board_worker_comms.go` — `boardV1Sender`/`deliverBoardTextV1`).
  The API is also where the ask-notification outbox (#2152) lives — the delivery
  pattern this design is required to reuse. **Nothing new runs in agentd**: the
  existing `workspace_eventbus.go` consumer groups stay untouched.

- **Unified verb or per-entity tools? → ONE verb pair, entity-typed.**
  `subscribe_board {entity, entityId, events?}` / `unsubscribe_board {entity, entityId}`
  / `list_subscriptions` (extended). Mirrors `subscribe_session`'s shape (one subscribe
  verb, one address param, one closed event vocabulary); the grammar, registry, lifecycle,
  and delivery are shared across the three kinds; the MCP tool list does not grow three
  near-identical entries. The wire enum is the REST vocabulary (`task|epic|project` —
  the board's established wire term for story is *task*); the MCP layer accepts `story`
  (canonical, matching the `board_*_story` tool family) and `task` (the REST mirror),
  case-insensitive — everything else is a loud refusal.

- **Registry in Postgres, outbox in Redis.** The edges are board-adjacent relational
  state: REST-surfaced (the SDK models them), lifecycle-tied to entities, listed
  alongside session edges — the board's own store class (`api/migrations`, the
  `board_events`/`tasks` family). The pending wakes are transient delivery state with
  retry/ack/TTL semantics — exactly the #2152 asknotify class
  (`asknotify:{ws}` Redis HASH + Lua transitions). Splitting the stores matches both
  precedents instead of bending either.

- **Event source: the publisher chain, not a bus consumer.** The bus
  (`task.{id}.stage_changed` etc.) is env-gated (design 0072 §3 — unarmed by default),
  and a new consumer group would be new delivery machinery. The `EventPublisher` seam
  fires post-commit for **every** committed row in **both** postures
  (`boardBusPublisherOrV1` — app.go:1954 installs whichever leg is armed; the matcher
  wraps the installed leg), and the idempotency discipline at the source is already
  exactly-once per logical action (a replayed `requestId` never re-publishes —
  events.go's fast-path/race branches). The matcher observes that seam. **No new
  consumer group is created.**

## 3. Architecture

```
board write (eventWriter: BEGIN → effect → INSERT board_events → COMMIT)
    │ publishCommitted(Event) — post-commit, writer's goroutine, must be fast
    ▼
EventPublisher (app.go:1954 — bus-first or v1, whichever is installed)
    │ wrapped by:
    ▼
boardSubscriptionMatcher (NEW, api/internal/app) — hand-off channel (256, drop-loud on
    overflow — a lost wake is recoverable, a blocked board write is not)
    │ single drainer goroutine:
    │   1. resolve edges: indexed read board_subscriptions WHERE entity_id=…
    │      OR (task events) the parent epic's AND containing project's edges,
    │      OR (epic events) the containing project's edges
    │      (the exception propagation + the epic terminal's project arm,
    │      2026-12-13 amendment — §5)
    │      (no edges → no-op — the no-subscriber cost is one indexed miss)
    │   2. actor==subscriber → skip (self-wake suppression, §8)
    │   3. derived flips (epic completed): latch per epic in
    │      boardsub-flip:{ws} (Redis, dash-prefix discipline) — fire on the flip only
    │   4. terminal transitions: mint the wake, then DELETE the entity's OWN edges
    │      (containing edges survive — they watch the entity, not the story)
    │   5. mint: boardsubwake.Mint (Redis Lua single-insert, deduped on
    │      subscriber:eventID — the asknotify shape: one wake per transition
    │      for a multi-edge session)
    ▼
boardsubwake:{ws}  (NEW, api/internal/services/boardsubwake — the #2152 pattern)
    HASH: record key "{subscriber}:{eventID}" → {status pending, attempts, …}
    ▼
boardWakeWorker (NEW, api/internal/app — the ask_notify_worker shape, 30s pass)
    per pending record due for attempt:
      compose wake (agentmessage-v1 sentinel, mode "board-wake" + §6 fields)
      deliverBoardTextV1-style DETACHED V1 POST /session/{subscriber}/message
        (boardV1Sender — the directive route; busy targets queue at the turn
         boundary: the queue-wait IS the wait)
      2xx → ack (terminal delivered)   404/dead → §8's dead-subscriber drop
      timeout/5xx → backoff (1m ×2, cap 15m, MaxAttempts 10, TTL 24h LOUD)
    per-subscriber token bucket 60/h (the notifyRateLimiter shape — §8's bound)
    ▼
subscriber session's thread — the wake lands as the next turn's message
```

## 4. The registry (entities, guards, shape)

`board_subscriptions` (migration `000065_board_subscriptions.up.sql`):

```sql
CREATE TABLE board_subscriptions (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id    UUID NOT NULL,              -- the entity's project (scope + sweep)
    entity_kind   TEXT NOT NULL,              -- 'task' | 'epic' | 'project' (REST wire terms)
    entity_id     UUID NOT NULL,              -- canonical UUID (short ids resolve at admission)
    subscriber    TEXT NOT NULL,              -- canonical harness session id (raw; phrases render at read)
    events        TEXT[] NOT NULL,            -- per-kind closed vocabulary (§5), default = all
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (entity_id, subscriber)
);
CREATE INDEX board_subscriptions_entity_idx   ON board_subscriptions (entity_id);
CREATE INDEX board_subscriptions_subscriber_idx ON board_subscriptions (subscriber);
```

The row mirrors 0071's `SubscriptionRow` shape (broadcaster→entity, subscriber,
events set, created_at; phrases never stored — the addressing surface resolves them).
Subscriber identity is the caller's session resolved by the **#2258 seam**:
`lsp_injected_session` (stamped by the opencode origin plugin *or* the MCP choke
point's `X-LLS-Caller-Session` derivation — `mcp_caller_identity.go`), consumed with
the subscription tools' existing posture (`resolveSubscriptionCaller`:
injected-only, #1849 — refuse an unattested origin, never guess). The new tools join
`boardStampSetTools` (`strict_board_args.go`) and the plugin's
`INJECTED_SESSION_TOOLS` in lockstep (the `TestStrictBoardArgs_PluginSetParity` and
`TestMCPBoard_ManagerInjectionSupply` pins keep the two legs from drifting).

**Registration guards** (0071 §4 mirrored, adapted to the bipartite graph):

| Guard | Rule |
|---|---|
| Entity exists | the id resolves (short id phrase/UUID, the #1663 near-miss machinery → did-you-mean); a foreign-workspace entity is a 404 (workspace-scoped like every manager tool) |
| Subscriber alive | the caller session resolves in the pod's workspace (the injected identity is already verified at the choke point) |
| Subtask exclusion | a subtask-session caller is refused LOUDLY (0071 §7: subtasks return synchronously to their parent and never take wake-up turns) |
| Terminal entity | subscribing to a terminalized entity (story done/failed, epic completed, project archived) refuses with the terminal reason — there is nothing left to watch |
| Cap | ≤ 32 subscribers per entity (0071's storm backstop, mirrored) |
| Idempotence | re-subscribe updates the `events` set and returns the same row (upsert on the unique key) |

## 5. The event grammar

Two event classes, one stable-id discipline:

**(a) ROW events** — committed `board_events` rows the matcher sees through the
publisher. The stable event id is the row's id (`Event.ID` = the writer's
`requestId`/UUID) — free, already carried on every surface (bus payload `eventID`,
SSE frames).

| Entity | Action (row `action`) | Wake `from → to` |
|---|---|---|
| story (task) | `move_stage` (every transition — the engine's enumerated stage grammar, `pkg/board/stage.go`) | `from_stage → resulting_stage` (the row's own payload — the exact fields `publishStageChanged` parses); **`done` and `failed` are the terminal arms** |
| epic | `epic_pause` / `epic_activate` (paused→active is the resume) / `epic_archive` / `epic_unarchive` (`pkg/board/service.go:826-896`) | the epic's status transition (e.g. `active → paused`) |
| project | `pause_project` / `resume_project` / `archive_project` / `unarchive_project` (`pkg/board/service.go:639-644`, `pause.go:125-131`) | `active → paused`, `paused → active`, `active → archived`, `archived → active` |

**(b) FLIP events** — derived at the matcher (no committed row of their own):

| Flip | Derivation | Deterministic id |
|---|---|---|
| epic drained | evaluated (latch tracked) on any terminal/structural event touching the epic's stories (`move_stage`, `delete_task`, `rearm`) — the drain predicate `wrapup.go` runs in-transaction. **RETIRED as a wake (2026-12-13):** drained is progress — the wrap-up machinery owns convergence, and the completed terminal carries the human-relevant moment. The latch stays (the completed flip's state input). | (no wake minted) |
| epic **completed** | the epic's `status` flip to `completed` (the wrap-up verdict PASS — `wrapup.go`'s `UPDATE epics SET status='completed'`, attested by the `wrapup_verdict` row's `epic_completed` payload flag — or the plain completion path when wrap-up review is disabled). TERMINAL — and the ONE terminal visible above its own edge: it wakes the epic's subscribers AND the containing project's subscribers (the acceptance contract's explicit rule). | `flip:{triggeringEventID}:epic_completed` |

Flip latches persist in Redis (`boardsub-flip:{ws}`, the dash-prefix discipline so the
outbox SCAN never sees it — the `asknotify-digest:{ws}` precedent) and reconcile at
boot from the entities' current state (a restart must not re-fire an old flip, nor
swallow a flip that landed while down — the 0071 §4 latch/watermark posture).

**The `events` narrowing filter over the ONE wake set** (default = all). The
wake-set vocabulary — one set across kinds, the replacement of the retired
per-kind closed vocabularies:

- `failed`, `question`, `gaps` — the EXCEPTION class (propagates upward; never
  excludable by the filter)
- `done`, `completed` — the TERMINAL class (local; filterable)
- `paused`, `resumed`, `archived`, `unarchived` — the INTERFERENCE class (the
  entity's own edge; filterable)

The admission set per kind is what an edge of that kind can actually receive —
exact, not cumulative: story edges admit `failed`/`question`/`done`; epic edges
admit `failed`/`question`/`gaps`/`completed` and the lifecycle interference
names (`paused`/`resumed`/`archived`/`unarchived`) — never `done` (a story's
terminal is the story's own business); project edges admit exactly what epic
edges admit (the epic-completed terminal propagates from contained epics; the
lifecycle interference is the project's own). Anything else in
`events` is a loud refusal (0071's closed-vocabulary discipline) — including
the retired names `stage_changed` and `drained`: progress never wakes.

**The ONE semantics (amended 2026-12-13, the owner design session — the
second amendment, superseding the same day's first).** The original §5 read the
vocabulary per KIND as a wall: project edges fired only on
`paused/resumed/archived/unarchived`, epic edges only on `drained/completed/paused`,
and story events (`stage_changed`, `done`, `failed`) fired only for per-story edges.
On 2026-12-13 that wall produced a 7.5-hour blind spot: an orchestrator holding
`prj-*`/`epc-*` edges received ZERO wakes while four stories under those entities
failed (attempts exhausted) — the owner's verdict was the spec: *"That's not how I
expected the subscription feature to work."* The design session retired the
per-level vocabularies entirely and replaced them with ONE semantics, stated in one
sentence — carried VERBATIM in the `subscribe_board` tool description and here:

> **"Failures and questions wake you wherever they happen; done wakes you only on the thing you subscribed to."**

The single propagation rule replacing the per-level vocabularies:

- **EXCEPTIONS propagate upward through all containing entities.** A story's
  `failed` — the worker self-fail (`move_stage`), the attempts-exhausted/escalated
  termini (`escalate`, `wedge`), the cooldown entry (`depose`) — and a story's
  `question` — pending_input with wait_on=user ONLY (the flag-op, the pendingCoupling
  auto-stage, the ask-loop / stuck-turn / stale-presence / drift-review parks;
  event-waits are worker-domain and never wake) — wake the story's subscribers AND
  the containing epic's AND the containing project's subscribers, each wake
  carrying the STORY's identity (entity kind `task`, its short id, from → to, the
  story event's own event id). An epic's wrap-up verdict `gaps` (the epic asking a
  question) is exception-class too: it wakes the epic's AND the containing
  project's subscribers, carrying the EPIC's identity.
- **TERMINALS are local.** A story's `done` (move_stage, the review verdict's
  pass, the drift-done merge) wakes ONLY the story's direct subscribers — the
  engine already acts on done (dependency unblocking, wrap-up minting); done at
  your own edge is your action point. The epic's `completed` terminal wakes the
  epic's AND the containing project's subscribers (the acceptance contract's
  explicit rule — the one terminal visible above its own edge). A project's
  `completed` (no engine event exists today — projects end by archive; the name
  is reserved in the vocabulary) would wake the project's own subscribers only.
- **INTERFERENCE (rare): pause/resume/archive performed by another session** —
  the entity's own lifecycle events at the entity's own edge (epic and project
  lifecycle rows both; self-suppression keeps your own writes silent).
- **The `events` parameter survives ONLY as a narrowing filter over this set —
  never as a way to opt out of exceptions.** The filter may drop terminals and
  lifecycle interference from your wake set; `failed`/`question`/`gaps` always
  deliver. (A watch narrowed to `done`-only still hears every failure and
  question inside the entity.)
- **Dedupe across overlapping edges:** a session holding a direct story edge AND
  containing-entity edges receives exactly ONE wake per transition — the record
  key is `{subscriber}:{eventID}` (§7), the direct edge's mint runs first and
  wins the key; the containing edges' mints return the dedup counter
  (`board_sub_wake_mint_dupes_total`).
- **Consult shape:** the matcher's ONE indexed read resolves the direct entity's
  edges, (task events) the parent epic's edges AND the containing project's
  edges, and (epic events) the containing project's edges off the epic row —
  `EdgesForEntity`, one statement, the arms inert where they cannot resolve.
- **Edges survive the story's terminal sweep:** a story's `done`/`failed` deletes
  the STORY's edges only; the containing epic's/project's edges remain (they
  watch the entity, not the story), so the next story's transition wakes again.

**What never wakes (the recorded exclusion rationale):** `stage_changed` generally and
`in_review` entries (progress — the auto-reviewer owns in_review; the worker handoff
arrives as a message; a reviewer wedge exhausts into `failed`, covered by the exception
class), new-story filings (progress), event-wait declarations (`wait_declared` — worker
domain), the epic's `drained` flip (progress — the wrap-up machinery owns convergence;
the completed terminal carries the human-relevant moment), re-arms, reclaims, nudges
and spawn-death records (the lease ladder converges them automatically), entity
*creation*, dependency edges, criteria flags, wrap-up row mints, and stamps. Unknown
future actions on known entities are ACKED UNREAD by the matcher (the lease consumer's
vocabulary-is-a-convention posture), never a refusal.

## 6. The wake shape

The message the subscriber's session receives — one body, two layers (the
directive/nudge discipline: `agentMessageSentinelLine`, `board_liveness.go:407`):

```
<!-- lsp:agent-message-v1 {"mode":"board-wake","entity":"task","entityId":"tsk-crimson-finch-blooms",
      "from":"in_progress","to":"failed","actor":{"kind":"user","session":"solvent-inn-snorts"},
      "eventId":"0193…"} -->
BOARD WAKE: task tsk-crimson-finch-blooms moved in_progress → failed (by solvent-inn-snorts).
No reply required unless you want to act on it. Event id: 0193… (a repeat of this id is a redelivery — ignore it).
```

- The sentinel is the additive v1 grammar (unknown-mode/unknown-key parsers degrade to
  plain provenance — every v1 extension rides this); `mode: "board-wake"` joins
  `notify` (session wakes) and `board-directive` (worker directives).
- The typed payload carries exactly the charter's five fields: **entity**
  (kind + id — the short id, the agent-facing address), **from**, **to**, **actor**
  (the row's actor `{kind, session}` — `actorViewOf`'s JSON, the same attribution the
  SSE plane renders), **event id** (the stable id — the consumer-side dedup belt).
- The prose line is the whole message for grammar-ignorant harnesses, and states the
  advisory contract plainly (0071's wording posture: "No reply required…").
- Delivery vehicle: `deliverBoardTextV1`'s shape — detached V1
  `POST /session/{subscriber}/message` over `boardV1Sender` (the adapter's V1 leg; the
  subscriber is stored as the canonical raw id, so `ResolveSessionRef` passes through).
  A busy subscriber queues server-side at its turn boundary — **the queued delivery IS
  the wake-up**; no timeout is layered on the queue-wait (the `boardV1DeliveryBudget`
  30m goroutine bound is the only cap).

## 7. Idempotent delivery (#2257's lesson — non-negotiable)

**The lesson, quoted from the incident:** a single send became ten deliveries because
"the send path … lost or mis-processed the ack, and its retry created a NEW send each
time — no client-supplied dedup key honored at the enqueue boundary." The ask:
"Delivery retries must be idempotent: a stable message id (or client dedup key)
checked at the enqueue/agentd boundary — a retry that lands after a successful turn
must no-op, not create a sibling." This design treats that as a hard requirement, not
a nicety.

**The reused pattern (the #2152 ask-notification outbox —
`api/internal/services/asknotify/asknotify.go` +
`api/internal/app/ask_notify_worker.go`, branch `feat/2152-ask-notification-outbox`,
commit `381e24ced` — unmerged at design time; the PATTERN is reused, the package is
not imported):**

- **Durable mint, atomic, deduped.** One Redis HASH per workspace
  (`boardsubwake:{ws}`), record key `"{subscriber}:{eventID}"`, minted by a Lua
  single-insert: a record that exists in ANY status blocks re-mint (asknotify's
  "duplicate emissions are single-insert … a terminal record blocks re-mint, which is
  what makes 'duplicate emissions produce one notification' hold past resolution").
  A redelivered intent — the matcher seeing the same event twice (restart, bus replay,
  a future consumer), the drainer re-running, a multi-replica race — finds the record
  and no-ops. **This is the redelivered-wake no-op.**
- **At-least-once delivery worker with observable state.** The `ask_notify_worker`
  shape: a 30s pass over every board workspace (`DiscoverBoardWorkspaces` — the SSE
  join's existing read), per record a `ChannelState` ledger (attempts, delivered,
  acked, nextAttemptAt, lastError), backoff `1m × 2^(n-1)` cap 15m, `MaxAttempts` 10,
  `TTL 24h + KeySlack 6h` whole-key expiry. Mutations are atomic Lua transitions —
  multi-replica workers may double-attempt but cannot double-book a terminal state.
- **Ack clears; TTL expiry is LOUD** (never a silent drop — the #1844 class): an
  expired record WARNs and ticks expvar (`board_wake_*` counters on `/debug/vars`,
  the boardBusClient's visibility posture). Advisory wakes do NOT take asknotify's
  email/board-event escalation (asks are human-blocking; wakes are advisory — 0071:
  "a lost wake-up is the failure that matters, so verify critical outcomes via
  board_list"). The edge SURVIVES expiry (the next event may deliver fine); only the
  provably-dead subscriber drops its edges (§8).

**The exactly-once argument.** Source: post-commit publish is exactly-once per logical
action (the requestId idempotency already in `eventWriter`). Queue: at-least-once
everywhere downstream (worker retries, restarts, replica races). Consumer: the mint
dedups on the stable event id — `at-least-once queue + idempotent consumer =
exactly-once effect`, per the charter. The remaining window is the LAST MILE: the
worker dies between a successful POST and the ack — the record stays pending, the next
pass re-POSTs, and the session would see the wake twice. Closing it:

1. **The boundary dedup key (the #2257 remediation, scoped to this seam).** The wake
   POST carries the stable event id as the send's client dedup key (a new optional
   field on the seam's send contract — `SendOpts.DedupKey` / the V1 body's
   `dedupKey`). The agentd's session-message admission keeps a bounded per-session
   recent-key ledger (LRU, ~256 keys, TTL'd) and **re-admission of a seen key
   returns 200 and enqueues nothing** — "a retry that lands after a successful turn
   must no-op, not create a sibling." One field + one bounded ledger at the existing
   admission seam — not new delivery machinery; the general user-message path is
   #2257's own story, not this one's.
2. **The consumer-side belt.** The wake body names the event id and says what a repeat
   means (the §6 prose). A duplicate that slips any seam is self-describing and
   ignorable.

Together: the outbox makes wake *creation* exactly-once; the boundary key makes the
retry *landing* a no-op; the advisory semantics make any residual duplicate benign.

## 8. Lifecycle

**Terminal entity → auto-unsubscribe.** At mint time, a terminal transition (story
`move_stage` → `done|failed`; epic flip → `completed`; project → `archive_project`)
does both, in order: **mints the terminal wake for every edge** (the terminal event
is the most interesting one — the subscriber must hear it), **then deletes the
entity's edges** (`DELETE FROM board_subscriptions WHERE entity_id = …`). The wake
and the removal are one matcher pass; a redelivered terminal event finds no edges
(the mint dedup also holds) and no-ops. Entity **deletion** drops edges WITHOUT a
wake (0071's "archived/deleted → rows dropped lazily" — a delete has no `to`), and a
lazy sweep in the worker's pass drops orphaned edges (entity gone or already
terminal) so the registry cannot accumulate litter.

**Watch-cycle prevention — the 0071 rules, and why the DFS does not transfer.** The
session design refuses watch cycles by DFS because its wake graph is
session→session: A watches B, B watches A, and each settle notifies the next — an
infinite loop with **zero writes**. The board graph is **bipartite**: edges run
session→entity only, and a wake is a *message* that fires no board event by itself —
no cycle can close without a deliberate board write in every wake-turn. The rules
that make this airtight:

1. **Self-actor suppression (the direct-echo killer).** A transition whose actor
   session IS the subscriber never wakes that subscriber — you know your own write.
   The worker that moved the story it watches gets no echo; the manager moving a
   story it watches gets none either. This kills the 1-cycle outright and is the
   0071 suppression discipline's analog (already-informed ⇒ no wake).
2. **Subtask exclusion (both directions, 0071 §7).** Subtask sessions cannot
   subscribe (loud refusal); they never take wake-up turns.
3. **Terminalization bounds every chain.** Every edge dies when its entity
   terminalizes; the stage grammar is a DAG toward `done`/`failed` — any wake chain
   is finite in events even if every woken session writes.
4. **The rate bound (the livelock killer).** Per-subscriber token bucket 60/h
   burst-60 (`notifyRateLimiter`'s exact shape) at the worker. A mutual loop (A wakes
   on story X, A's wake-turn moves story Y, B wakes on Y, B moves X, …) requires two
   sessions to write on every wake forever; the buckets amortize it to ≤1 wake/min
   per subscriber — visible, bounded, and throttled to noise, exactly the storm
   posture 0071 states ("the exclusions and the cycle refusal are the primary
   defenses; this bound makes the worst fan-out finite").
5. **The 0071 cycle DFS is NOT reimplemented** — there is no session→session edge to
   close a cycle with. Stated here so a reviewer does not ask for it.

**Lease-dead subscriber: the wake WAITS while the subscriber exists, DROPS when it
provably cannot land.** Picked and justified:

- *Busy subscriber* → **wait**: the V1 POST queues server-side at the turn boundary;
   the queue-wait is the feature, not a failure (0071's ruling 4 posture verbatim).
   No retry machinery is spent on a live session.
- *Provably dead subscriber* (the session is archived/reaped — the POST 4xx's, or the
   phrase/id resolves to no live session) → **drop, loudly**: the record terminalizes
   `expired` immediately (no backoff burn into a void — that is #2152's
   TTL-against-a-wall class), the subscriber's **every** board edge drops (a dead
   session takes no wake-up turns ever again; keeping its edges mints forever-doomed
   records), a WARN + expvar records the loss. The 0071 mirror: it drops edges for a
   dead *broadcaster* lazily; this design drops them for a dead *subscriber*
   eagerly-at-proof because the proof arrives on the delivery path itself.
- *Ambiguous* (timeout, 5xx, pod restarting) → **bounded wait**: backoff/MaxAttempts/
   TTL (§7) — the honest middle. The edge survives: the next event may deliver.
- Justification, compressed: **wait is only meaningful for a session that can
  eventually receive; drop-with-proof is the honest answer for one that cannot** —
  and unbounded retry into a dead target is precisely the #2257/#2152 failure shape
  this design exists to prevent.

## 9. Surfaces (MCP + REST — the board's established dual surface)

**REST (api/internal/handlers/board_subscriptions.go + router.go, the
`/api/v1/me/board` group — the board-wide family, entity-agnostic routes):**

| Route | Shape |
|---|---|
| `POST /api/v1/me/board/subscriptions` | body `{entity: "task"\|"epic"\|"project", entityId, events?, sessionId?}` — `sessionId` is the subscriber (phrase or raw, resolved via the session_index consult, #1816); the project scope resolves from the entity (the `boardBusScope` read). Returns the edge row (phrases rendered). |
| `GET /api/v1/me/board/subscriptions[?sessionId=…]` | omitted → every edge the caller's boards carry (the user-level view, R7); with `sessionId` → that session's outbound edges. |
| `DELETE /api/v1/me/board/subscriptions/:subId` | idempotent; absent → `200 {"status":"not_subscribed"}` (the unsubscribe_session contract). |

The SDK shapes ride the OpenAPI generation — **the TS ABI stub freshness gate must
stay green; regenerate `sdks/` when the surface lands** (the downstream story's
criterion, restated as this design's requirement).

**Internal automation seam twins** (the pod-identity routes the agentd MCP tools
speak — `router.go`'s `/internal/v1/automation/board` group, SA token + `sessionId`
query param, the `BoardManagerListTasks` wire shape):
`GET/POST /internal/v1/automation/board/subscriptions`,
`DELETE /internal/v1/automation/board/subscriptions/:subId`.

**MCP (cmd/workspace-agentd — the manager-tool family's house patterns):**

| Tool | Contract |
|---|---|
| `subscribe_board` | `{entity: "story"\|"task"\|"epic"\|"project" (case-insensitive; story/task → wire `task`), entityId (short id phrase/UUID — the #1663 near-miss machinery), events? (the ONE wake-set vocabulary, a narrowing filter that never excludes exceptions)}`. Identity: `lsp_injected_session` via `resolveSubscriptionCaller`'s posture (injected-only, #1849) — **the #2258 seam supplies it on every harness** (the choke-point stamp for pi, the origin plugin for opencode; the tool joins `boardStampSetTools` + `INJECTED_SESSION_TOOLS` in lockstep). Dispatch rides `dispatchBoardManagerTool`'s path (audit-attributed identity, verbatim wire body, `sessionId` on the wire). Guards §4. Response: the edge row, phrase-rendered. |
| `unsubscribe_board` | `{entity, entityId}`; idempotent, `{"status":"not_subscribed"}` on absence. |
| `list_subscriptions` | **EXTENDED, unchanged name**: no args → the caller's session watches **and** board edges — the agentd-local session registry (`subscriptionRowsFor`) MERGED with one internal-seam consult for the caller's board edges; the response gains a `board: [...]` section beside the session rows (each row: entity kind, short id, events, created_at). With `sessionId`: that session's merged view. |

**Not built (v1 non-goals):** tag/bulk subscription (0071's ID-only ruling, same
reason — no tag surface exists); the event-bus `topics` form for board patterns
(0072's "arbitrary pattern subscription is a future tool" refusal stands — the
grammar here is entity edges, not patterns); frontend UI (the SSE board plane already
live-updates humans); email/webhook channels (the asknotify channels are for
human-blocking asks; wakes are in-session).

## 10. What does NOT change

- `sessionstate` sealed, the 5-op ABI frozen — nothing in `cmd/workspace-agentd`'s
  event consumers changes (the matcher is API-side; the existing
  `workspace_eventbus.go` groups are untouched).
- `subscribe_session`/`unsubscribe_session` semantics byte-identical; only
  `list_subscriptions`'s response grows the `board` section (additive).
- The board engine's write path: the matcher is a post-commit observer behind a
  bounded hand-off — engine-dark deployments (no EventPublisher installed) get no
  matcher, exactly as they get no SSE plane.
- The V1 session-message route and the message-queue v2 path are unchanged except the
  optional `dedupKey` field (§7.1) — additive, ignored by callers that omit it.
- `send_message`, board tool semantics, lease ladder, wrap-up engine: untouched.

## 11. Tests (the born-red pins the stories carry)

- **Backend (`tsk-junior-mint-speeds`):** over `miniredis` + the real `eventbus`
  (the `board_bus_test.go` harness) and the real matcher wiring: (a) one stage change
  + one subscriber ⇒ exactly ONE wake record and ONE POST (the fake sender counts);
  (b) **the #2257 shape simulated** — the same event delivered twice (re-run the
  matcher, restart the worker mid-record) ⇒ no second POST (the mint dedup + the
  boundary key); (c) a terminal transition wakes AND removes the edge (a later event
  on the same entity enqueues nothing); (d) no subscriber ⇒ no enqueue, and the
  matcher's consult is one indexed miss; (e) epic drained fires once on the flip and
  not again while latched; (f) actor==subscriber ⇒ no record; (g) the dead-subscriber
  404 ⇒ record terminal + edges dropped + the loud warn; (h) the 2026-12-13
  class-level wake pin (`TestBoardSubscriptionMatcher_WakeClasses`) —
  parametrized over the entity nesting (story in epic in project) and the event
  classes: every story FAILURE and QUESTION transition wakes the story's, the
  containing epic's, and the containing project's subscribers exactly once (each
  wake carrying the story's identity), deduped against direct edges (a multi-edge
  session receives ONE wake); story `done` wakes ONLY direct story subscribers;
  the epic's completed terminal wakes the epic's AND the project's subscribers;
  the wrap-up `gaps` verdict wakes the epic's AND the project's subscribers with
  the epic's identity; the `events` filter narrows terminals but never excludes
  exceptions; stage_changed wakes nobody. Born-red: (b) fails against an
  at-least-once implementation without the dedup key (the #2257 reproduction in
  miniature); (h) fails against the pre-amendment code — containing-entity
  subscribers receive nothing (and questions wake nobody at all).
- **Surfaces (`tsk-dapper-council-supports`):** MCP handler pins over the real
  `mcpHandler` surface (the `mcp_session_subscriptions_test.go` family): subscribe
  arms an edge (visible in the extended `list_subscriptions`), unsubscribe removes
  it, invalid ids refuse loudly with did-you-mean, subtask callers refused, the
  identity posture pins from a pi-shaped header-bearing connection (the
  `mcp_session_mesh_pi_test.go` shape). REST contract tests (the
  `board_bulk_rest_test.go` family) + the TS stub freshness gate.
- **E2E (`tsk-florid-flatboat-squeals`):** the full flow on the integration harness —
  a pi session (the `pi_fake_test.go` child) subscribes to a story; a worker moves
  the stage; the pi session's thread receives exactly one wake whose sentinel matches
  §6's shape; a simulated redelivery no-ops. The opencode parity leg runs the same
  flow byte-identically.

## 12. The story split

| Story | Scope | This doc's sections |
|---|---|---|
| `tsk-junior-mint-speeds` (backend) | migration + registry service + matcher + `boardsubwake` outbox + worker + the boundary dedup key at the seam + the §11 backend pins | §3–§8 |
| `tsk-dapper-council-supports` (surfaces) | REST routes + internal seam twins + MCP tools + the stamp-set lockstep + SDK regen + the §11 surface pins | §4, §9 |
| `tsk-florid-flatboat-squeals` (e2e) | the §11 integration pin + the live-workspace verification note | §6, §7, §11 |

The stories' charters were re-verified against the anchors above and patched from this
doc's findings (the patch is part of this design story's deliverable — see the worklog).
