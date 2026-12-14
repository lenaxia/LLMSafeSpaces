# Worklog: Board subscriptions wake hierarchically — a story's transition wakes its containing epic's and project's subscribers

**Date:** 2026-12-13
**Session:** tsk-salted-musket-pricks (worktree `/workspace/wt-board-sub-hierarchy`, branch `fix/board-subscription-hierarchy`)
**Status:** Complete (PR iterating with the AI reviewer — never self-merged)

---

## Objective

Close the 2026-12-13 seven-and-a-half-hour blind spot. The orchestrator session held project-level and epic-level board subscriptions (`prj-*`/`epc-*` edges). Between 07:35 and 08:48, FOUR stories under those entities failed (attempts exhausted) and the orchestrator received ZERO notifications — exactly one wake arrived all day (an unrelated session-idle ping at 07:06), and the failures were discovered only because the owner asked. Root semantics (per subscribe_board's closed vocabulary): project edges fired only on `paused/resumed/archived/unarchived`; epic edges on `drained/completed/paused`; story events (`stage_changed`, `done`, `failed`) fired only for per-story edges — story events never propagated to containing-epic or containing-project subscribers.

The owner's stated expectation is the spec for the default behavior: *"That's not how I expected the subscription feature to work — subscribing to a project/epic is expected to surface the story-level movements within it."*

Deliverable: hierarchical event propagation — a story stage transition (or terminal event) wakes subscribers of the story's containing epic AND containing project, in addition to direct story subscribers, each wake carrying the story's identity and the event; dedupe is mandatory (a session holding both a story edge and containing edges gets exactly ONE wake per transition, the direct edge winning); docs and tool descriptions state the propagation unambiguously; a class-level born-red pin asserts the contract parametrized over entity nesting and event kinds.

---

## Work Completed

### The consult: one indexed read now resolves the whole containment chain (`pkg/board/subscriptions.go`)

`SubscriptionStore.EdgesForEntity` (the matcher's consult) previously resolved only the direct entity's edges and — for task events — the parent epic's edges (the epicHint path for delete_task's post-commit snapshot). A third arm resolves the containing PROJECT's watch edges off the task row's `project_id`:

```sql
OR (entity_kind = 'project' AND entity_id = (
      SELECT t.project_id FROM tasks t WHERE t.id = $1::uuid))
```

The arm fires only when `$1` is a live task id (a story's containing project) — an epic event or a project event consults direct edges only, exactly as before. The epicHint path (delete_task: the task row is gone post-commit) resolves the epic for the flip evaluation but not the project — correct, because delete_task never wakes (the vocabulary is closed: deletion is not a story event).

### The matcher: the hierarchical fan-out arm (`api/internal/app/board_subscription_matcher.go`)

`handle` partitions the consult's rows into direct edges (`e.EntityID == cls.entityID`), containing edges (everything else — for a task event: the parent epic's and the project's edges), and the epic-kind slice the derived-flip evaluation consumes. The wake arm now builds ONE `wakeMintInput` (the story's identity: kind/id/short id/from/to/event id/actor) and mints in a fixed order:

1. **Direct edges first** (`mintAll` — the §5 events filter and §8 self-actor suppression apply, unchanged): a subscriber holding both a direct edge and containing edges dedupes at the outbox (`{subscriber}:{eventID}` single-insert Lua, deduped across ALL statuses) and the direct edge wins the key.
2. **The containing epic's and project's edges** (`mintPropagation`, new): the SAME story wake — entity context is the story, never a re-broadcast in new vocabulary — gated by §8 self-actor suppression but NOT by the edge's lifecycle events filter (the recorded decision, below). The outbox dedupe keeps any multi-edge subscriber at exactly ONE record per transition; duplicate mints land on the `board_sub_wake_mint_dupes_total` counter.

The mint body was extracted to `mintOne` (shared by `mintAll` and `mintPropagation`) so the two arms cannot drift.

### The design decision (recorded, as the deliverable requires)

**Containing-entity wakes are restricted to the STORY vocabulary (`stage_changed` + the `done`/`failed` refinements), rendered with the story's identity as entity context, and are NOT gated by the containing edge's lifecycle events filter.** The alternative on the table was propagating the "full event set" — rejected twice over:

- **The wake's content:** a containing-entity subscriber receives the story's own wake (entity kind `task`, the story's short id, its from → to, its own event id). No new event kind is minted — the closed vocabulary stays closed at the same nine kinds; the fan-out is *delivery* of an existing story wake to more subscribers, not a new grammar.
- **The filter's scope:** the epic/project filter vocabulary (`paused/resumed/archived/unarchived/drained/completed`) carries no story event name to opt in with, so gating propagation on that filter would make story movements unreachable for any explicitly narrowed edge — and the incident's orchestrator edges could then stay blind. The recorded semantics: **the events list narrows the entity's OWN lifecycle transitions only; story movements within the entity always surface** — an epic/project watch IS a watch of its stories, which is the owner's stated expectation verbatim. Pinned in the `narrowed-lifecycle-filter-still-receives-story-wake` leg (an epic edge listing only `drained` still receives the story wake, carrying the story's event kind, not the filter's terms).

**Scope boundary:** epic→project propagation is NOT in this change. An epic's own lifecycle (paused/completed flips) stays on its direct edges; a project watcher sees an epic's completion through its stories' terminal wakes (every story in a completed epic has hit done, and each done propagates). The boundary is pinned (`epic-own-lifecycle-does-not-propagate-to-project-watchers`) so the fan-out's perimeter stays closed.

### Docs: the semantics stated unambiguously

- **`subscribe_board` MCP description** (`cmd/workspace-agentd/mcp_server.go`): a dedicated HIERARCHICAL FAN-OUT paragraph — an epic/project watch is a watch of its stories; story movements always surface to containing-entity watchers; the wake carries the story's identity and its own event id; the closed vocabulary stays closed; the events list narrows the entity's OWN lifecycle only; a multi-edge session receives exactly ONE wake per transition. A manager reading the description cannot repeat today's blind spot.
- **Design 0076** (`design/0076_2026-12-09_board-entity-subscriptions.md`): §5 carries the dated amendment (the incident, the fan-out, the decision, the dedupe, the scope boundary); §3's drainer diagram names the containing-entity consult; §11's test inventory adds the (h) pin with its born-red clause.

### The class-level born-red pin (`api/internal/app/board_subscription_matcher_test.go`)

`TestBoardSubscriptionMatcher_HierarchicalPropagation` — parametrized over the story vocabulary's event kinds (`stage_changed` from a non-terminal move_stage row, `done`, `failed` from terminal rows) and over the subscriber nesting shapes:

- *containing-epic-and-project-watchers-wake-with-story-identity*: an epic-only watcher and a project-only watcher each wake exactly once per transition; the wake carries the story's identity (event kind, event id, entity kind `task`, canonical id, short id, from/to, workspace); the delivered message renders the §6 story wake (`BOARD WAKE: task tsk-… moved …`); the terminal sweep deletes the STORY's edges only (the containing edges survive).
- *dedupe-multi-edge-subscriber-wakes-exactly-once*: a session holding story + epic + project edges receives exactly ONE record (the direct edge wins) and one delivered POST; a project-only subscriber receives its own — the born-red leg (a containing-only subscriber the pre-fix consult never saw).
- *narrowed-lifecycle-filter-still-receives-story-wake*: an epic edge listing only `drained` and a project edge listing only `archived` both receive the story wake with the story's event kind.
- *propagation-is-per-transition-second-story-wakes-again*: a second story's transition in the same epic/project wakes both watchers again (per-transition, not a once-per-epic latch), carrying THAT story's identity.
- *epic-own-lifecycle-does-not-propagate-to-project-watchers*: the v1 boundary.

The fake matcher DB gained the `taskProject` arm mirroring the SQL (the project resolved off the task row). Born-red verified by stashing the two source files and re-running the pin: every propagation leg fails against the pre-fix code (containing-entity subscribers receive nothing); the boundary leg is green on both sides by design; green after restore.

**Pre-existing pins updated to the propagation era** (their intent preserved, their counts recomputed):

- `TestBoardSubscriptionMatcher_DrainedFiresOnceOnFlip` — the epic watcher now also receives the story vocabulary, so the flip pin counts FLIP-shaped records (`flip:` prefix) specifically; the story wakes ride the same edge beside them and the flip-once/re-arm semantics pin exactly as before.
- `TestBoardSubscriptionMatcher_CompletedFlipIsTerminal` — the late-event leg asserts no FLIP wakes for a stray edge re-added after the epic terminalized (the sweep owns strays; admission refuses re-subscribing to a completed epic), while the stray's story wake is the fan-out's honest consequence.

### The real-SQL consult arm (`pkg/board/subscriptions_integration_test.go`)

`TestSubscriptions_ConsultResolvesEpicEdgesForTaskEvents` extends to a project watcher: one consult for a story event resolves the story's, the parent epic's, AND the containing project's edges; the unwatched sibling consults the epic's and the project's too; the epicHint path and the zero-edge indexed miss are unchanged.

---

## Key Decisions

- **The story vocabulary is the propagation set, filter-independent** (the full rationale above): it makes the incident impossible to repeat for ANY epic/project subscription — default (empty filter) or narrowed — and it is the only semantics expressible at all given the closed epic/project filter vocabularies. Cost: an epic/project watcher cannot opt OUT of story movements while keeping lifecycle events; the events list narrows the entity's own lifecycle only. Recorded as the v1 contract; if an opt-out is ever needed, it is a vocabulary question (a story-name allow/deny on epic/project edges), not a propagation question.
- **No new event kinds.** The propagated wake IS the story's wake. The §6 wake shape is unchanged; a containing subscriber's message names the story, not the epic.
- **Dedupe is structural, not loop-local.** The outbox's `{subscriber}:{eventID}` key already deduped across ALL statuses (the #2257 machinery); the direct-edge-first ordering makes "the direct edge wins" observable (the first mint claims the key) even though the payload is identical either way.
- **The consult stays ONE indexed read.** The project arm is a third subquery in the same statement (the task row's `project_id` — no join through the epic, so an epic-less story shape would resolve too); the no-subscriber cost remains one indexed miss.
- **Terminal sweeps still delete the STORY's edges only.** Containing edges watch the entity, not the story — they survive a story's done/failed and keep waking on the next story's movement (pinned).

---

## Testing

- `go test ./api/internal/app/ -run 'TestBoardSubscriptionMatcher|TestFlipLatch|TestBoardWakeWorker'` — green (includes the new class pin and the two recomputed pins).
- Born-red verification: source changes stashed, pin re-run — all propagation legs RED (30s of Eventually timeouts — containing subscribers receive nothing); stash popped, green.
- Integration-tagged consult pin (`pkg/board` suite, `TEST_DATABASE_URL`) — run in CI's integration lane.
- `make fmt-check`, `go vet`, `golangci-lint` on touched packages — clean (run before push).

---

## Status

- [x] A story stage transition wakes subscribers of its containing epic and project (hierarchical fan-out), each wake carrying the story identity — born-red pin fails on pre-fix code.
- [x] Dedupe: a session holding both a direct story edge and containing-entity edges receives exactly ONE wake per transition (the direct edge wins).
- [x] The subscribe_board tool description and docs state the propagation semantics unambiguously; the closed event vocabulary stays closed (no new event kinds).
- [x] Class-level pin parametrized over entity nesting and event kinds asserts the propagation contract generally.
- [x] PR + worklog + CHANGELOG [Unreleased] + COORDINATE.md row; make fmt-check green; PR iterating with the AI reviewer until APPROVED — never self-merged (hand-off to the orchestrator).
