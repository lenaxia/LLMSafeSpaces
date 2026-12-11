# Worklog: The board-subscription design — entities, event grammar, idempotent wake delivery

**Date:** 2026-12-09
**Task:** tsk-pallid-pheasant-wounds (epic "Board-level subscriptions", project `prj-inky-nickel-cheers`)
**Branch:** `board-sub/design` (stacked from `board-sub/identity-seam` @ `63cc61c21`, the #2258 seam)
**Status:** Complete — design doc `design/0076_2026-12-09_board-entity-subscriptions.md` landed; the three downstream stories' charters verified against the code anchors and patched from the findings.
**Evidence gist:** https://paste.thekao.cloud/mike/0bbe563c06654087992308f07c322f9d

---

## Objective

Design the subscription model for board entities (story/epic/project): entities with
subscribe/unsubscribe/list mirroring the session-watch registry, an event grammar,
idempotent delivery on the #2152 outbox pattern (the #2257 lesson is non-negotiable),
lifecycle rules (terminal auto-unsubscribe, cycle prevention, dead-subscriber policy),
and the MCP + REST dual surface. Deliverable: the design doc + the story set patched
from findings.

## Investigation — the anchors the design sits on (all verified in the worktree)

1. **The session-watch registry to mirror (design 0071):** the registry shape
   (`SubscriptionRow{Broadcaster, Subscriber, Events, CreatedAt}` —
   `cmd/workspace-agentd/session_notifier_store.go`), the guards (cycle DFS, subtask
   exclusion both sides, cap 32, idempotent re-subscribe), the wake compose/delivery
   (`session_notifier_delivery.go` — agentmessage-v1 sentinel, mode `"notify"`,
   detached V1 `POST /session/{id}/message`), and `list_subscriptions`'s
   caller-outbound-edges shape.
2. **The event source:** every board mutation commits a `board_events` row via
   `eventWriter` (`pkg/board/events.go`) and fires `publishCommitted(Event)` POST-commit
   — with requestId idempotency at the source (a replay never re-publishes). The
   `EventPublisher` seam is installed at `api/internal/app/app.go:1954`
   (`boardBusPublisherOrV1` — bus-first or v1, both postures cross it). The bus already
   carries the vocabulary topic `task.{id}.stage_changed` with the stable event id in
   the payload (`board_bus.go` `publishStageChanged`, `eventbus.TaskStagePayload`) —
   but the bus is env-gated, so the design hooks the publisher chain instead: no new
   consumer group, works in both postures.
3. **The #2152 ask-notification outbox (the pattern to reuse):**
   `api/internal/services/asknotify/asknotify.go` +
   `api/internal/app/ask_notify_worker.go` on branch
   `feat/2152-ask-notification-outbox` (`381e24ced`, **NOT merged into main** —
   verified `git merge-base --is-ancestor` → NOT-MERGED). Pattern captured: Redis HASH
   per workspace, Lua single-insert mint deduped on the stable key across ALL statuses
   ("a terminal record blocks re-mint"), ChannelState ledger (attempts/delivered/acked/
   nextAttemptAt), at-least-once worker with backoff 1m×2 cap 15m, MaxAttempts 10,
   TTL 24h+6h slack with LOUD expiry, dash-prefix sibling keys to dodge the SCAN,
   atomic multi-replica transitions. **The design reuses the pattern, not the package**
   (it lives on an unmerged branch) — stated explicitly in §7.
4. **#2257's lesson:** the incident (10× redelivery of one message, 2026-12-09) —
   "no client-supplied dedup key honored at the enqueue/agentd boundary"; the ask:
   "a retry that lands after a successful turn must no-op, not create a sibling".
   Checked `pkg/session` `SendOpts` — no id/dedup field exists today, confirming the
   gap. The design's §7.1 specifies the boundary dedup key at the seam (scoped to the
   wake path) + the consumer-side belt (the wake names its event id).
5. **The delivery vehicle from the API:** `board_worker_comms.go`
   (`boardV1Sender`/`deliverBoardTextV1` — detached V1 `POST /session/:id/message`,
   queue-at-turn-boundary, phrase→raw resolution) — the same route the HALT/RESUME/
   DEPOSED directives ride; the wake composes with `agentMessageSentinelLine`
   (`board_liveness.go:407`, the shared composer).
6. **The event grammar's rows:** task `move_stage` (every transition; the row's payload
   carries `from_stage`/`resulting_stage`); epic `epic_pause`/`epic_activate`/
   `epic_archive`/`epic_unarchive` (`service.go:826-896`); project `pause_project`/
   `resume_project`/`archive_project`/`unarchive_project` (`service.go:639-644`,
   `pause.go:125-131`). The flips: epic drained = the `wrapup.go` drain predicate
   (`NOT EXISTS non-done stories`); epic completed = the wrap-up verdict PASS
   (`UPDATE epics SET status='completed'`, payload flag `epic_completed`).
7. **The identity seam (#2258, the stacking base):** `mcp_caller_identity.go` stamps
   `lsp_injected_session` at the MCP choke point (header-bearing/pi) beside the
   opencode origin plugin; the stamp set is `boardStampSetTools`
   (`strict_board_args.go`) ↔ `INJECTED_SESSION_TOOLS` (plugin) in lockstep
   (`TestStrictBoardArgs_PluginSetParity`, `TestMCPBoard_ManagerInjectionSupply`).
   New tools must join BOTH sets. The manager dispatch path
   (`dispatchBoardManagerTool` → `boardManagerSession` → internal automation seam with
   `sessionId` on the wire) is the MCP→REST pattern the new tools ride.
8. **The dual surface:** REST board routes (`/api/v1/me/board|projects|epics|tasks`
   groups, router.go:2416+) + the internal automation twins
   (`/internal/v1/automation/board`, router.go:1375+). Migrations live in
   `api/migrations/` (next: 000065). The fake-bus harness = `miniredis` + the real
   `eventbus` (`board_bus_test.go`); the fake pi child = `pi_fake_test.go`;
   `TestBoardBusPublisher_StageChangedHonesty` exists at `board_bus_test.go:498`.

## Design decisions (the doc's §2, compressed)

- **API-side placement** (not agentd-local like 0071): the event source and the
  outbox pattern are both API-side; the subscriber is reachable from the API over the
  directive V1 route. Nothing new runs in agentd.
- **Unified verb pair** (`subscribe_board`/`unsubscribe_board`, entity-typed) — one
  grammar, one registry, mirrors subscribe_session's shape; `list_subscriptions`
  extended with a `board` section (agentd merges the local session registry with one
  internal-seam consult).
- **Registry in Postgres** (migration 000065, the board's store class) **+ outbox in
  Redis** (the asknotify class). Matcher at the publisher chain: bounded hand-off,
  drop-loud on overflow, indexed edge read (no-subscriber = one miss, no enqueue).
- **Idempotency:** mint deduped on `{subscriber}:{eventID}` (stable id = the
  board_events row id; derived flips get deterministic `flip:{trigger}:…` ids) +
  the boundary dedup key at the session-message admission (#2257's remediation,
  scoped) + self-describing advisory wakes.
- **Lifecycle:** terminal transition wakes AND removes the edges; cycle prevention =
  self-actor suppression + subtask exclusion + terminalization + the 60/h rate bound
  (the 0071 DFS does not transfer — the graph is bipartite, wakes fire no events);
  dead-subscriber policy = WAIT while alive (the queue-at-turn-boundary is the wait),
  DROP loudly on proof (404/reaped: record terminal + the subscriber's edges dropped),
  bounded retry for the ambiguous window.

## The story-set patch (the deliverable's second half)

Re-verified the three downstream charters against the anchors and patched each with
the design's resolutions (file-based patch via `board_update_story`):

- `tsk-junior-mint-speeds` (backend): named the real wiring point (app.go:1954's
  publisher chain, not a bus consumer), the asknotify pattern's unmerged-branch
  posture (pattern, not import), the matcher's drop-loud overflow posture, the
  boundary dedup key seam, and the derived-flip latches.
- `tsk-dapper-council-supports` (surfaces): named the three MCP files (declaration in
  `mcp_server.go`, dispatch in `board_manager_tools.go`, the automation leg in
  `mcp_tools.go`), the unified-verb decision (§9), the stamp-set lockstep both legs,
  the REST group + internal twins + SDK regen.
- `tsk-florid-flatboat-squeals` (e2e): named the wake's exact sentinel shape (§6) and
  the existing harness anchors (miniredis+eventbus, `pi_fake_test.go`), the boundary
  dedup as the redelivery simulation point.

## Verification

- Design doc anchors: every file/line/function cited above was grepped/read in the
  worktree at `board-sub/identity-seam` (see the gist's anchor log).
- `git merge-base --is-ancestor origin/feat/2152-ask-notification-outbox origin/main`
  → NOT-MERGED (the pattern-reference posture in §7 is the honest one).
- Doc-only change: no build/test surface touched; `gofmt`/lint not applicable to
  `design/` (repolint conventions followed — numbered file, NNNN worklog).

## Follow-ups (not this story's scope)

- #2257's own remediation for the general user-message path (the dedup key at the
  message-queue admission) — this design specifies the seam for the WAKE path only.
- The #2152 branch's merge will not conflict with this design (different services;
  the pattern citation updates to a package reference if/when it lands).
