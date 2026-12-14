# Worklog: Board subscriptions wake hierarchically — a story's transition wakes its containing epic's and project's subscribers

**Date:** 2026-12-13 (re-land on current main 2026-12-14 — see the last section)
**Session:** tsk-salted-musket-pricks (worktree `/workspace/wt-board-sub-hierarchy`, branch `fix/board-subscription-hierarchy`)
**Status:** Amendment-2 rework landed (see "The pre-merge rewrite incident and amendment-2"); re-based onto current main by the inheriting worker; PR #2332 iterating with the AI reviewer — never self-merged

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

## Review round 0 (AI reviewer — remediated; RESTORED — the pre-merge rewrite dropped this section and both of its fixes, re-landed in the amendment-2 tree)

Two test-integrity findings, both fixed:

1. **The hint-path segment modeled delete_task without deleting the task row** (`pkg/board/subscriptions_integration_test.go`): `DeleteEntityEdges` removes only subscription edges, so the consult's project arm still resolved the (alive) task's project and the segment's `NotEqual("project", …)` failed deterministically in the Secrets-Integration CI lane (run 49131966871 — red on the reviewed head). Reworked: the live-row shape is asserted honestly FIRST (after the edge drop, the consult carries the epic's AND the project's edges); then the task row is ACTUALLY deleted via `svc.DeleteTask` (the house convention), and the hint consult pins the invariant — the epic's edges ride the hint alone, the project arm resolves nothing (deletion wakes nobody).
2. **The propagation arm's §8 self-actor suppression had zero coverage** (`TestBoardSubscriptionMatcher_ActorSelfSuppression` pinned only a direct edge): extended with a leg where the acting session holds the containing epic's AND project's edges — both suppress through `mintPropagation` (the §8 rule rides the fan-out exactly as it rides `mintAll`) while a colleague holding the same epic wakes exactly once.

The reviewer independently verified the born-red claim, the `{subscriber}:{eventID}` dedupe against the real `mintScript`, the one-indexed-read consult shape, and the docs' accuracy; the govulncheck lane failure on the round-0 head was pre-existing stdlib drift (go1.26.11 net/http, fixed in 1.26.12), not diff-related.

---

## The pre-merge rewrite incident (2026-12-14 04:04) and amendment-2 (the owner design session's ONE semantics)

PR #2311's head was rewritten to a single squashed commit (committer date 2026-12-14 04:04) and merged at 04:04:53Z; the rewrite silently dropped both round-1 test fixes. The reviewer's post-merge review (04:23:40Z, on the merged head) re-flagged both as still-open — main's integration lane deterministically red (`TestSubscriptions_ConsultResolvesEpicEdgesForTaskEvents`, CI run 49209699656: `Error: Should not be: "project"`), the §8 propagation suppression back to zero coverage — plus a CHANGELOG heading-duplication/marker finding (that half was already repaired on main by the merge-queue-hygiene pass). This tree restores both round-1 fixes verbatim on top of current main.

Amendment-2 is the OWNER DESIGN SESSION's rework of the semantics — the charter's operative deliverable, superseding the same day's first amendment (which the merged #2311 shipped): **one behavior — "Failures and questions wake you wherever they happen; done wakes you only on the thing you subscribed to."** The blanket fan-out (every story event, `stage_changed` included, propagating to containing entities) is retired as shipped semantics; this tree lands the rework:

- **The wake classes (`wakeClassKind` in the matcher):** EXCEPTION (story `failed` — the move_stage terminus, the `escalate` attempts-exhausted terminus, the `wedge` machine verdict, the `depose` cooldown entry; story `question`; epic `gaps`) propagates upward through every containing entity and is NEVER excludable by the events filter; TERMINAL (story `done`, epic `completed`) and INTERFERENCE (paused/resumed/archived/unarchived) are local to the subscribed entity and filterable.
- **The question arm:** `pending_input_flag` with flag=true is a USER-wait — the emitters stamp `wait_on='user'` on every flag-set (stage.go's flag arms, migration 000060's dress); flag=false is the answer (no wake); event-waits never touch the flag (wait.go), so event-wait declarations never wake (worker domain, per the charter's exclusion list). The engine's user-question parks (`pending_stage`, `ask_loop_escalation`, `stuck_turn_escalation`, `stale_presence_escalation`, `drift_review`) are question-class too — every emitter action name was verified against its real emitter (engine.go/reconciler.go/depose.go/stage.go/wait.go/ladder_v3.go/board_presence_watchdog.go/verdict.go), never just the matcher's own spelling.
- **Progress never wakes:** `stage_changed` is RETIRED as a wake event (the shipped fan-out propagated it — progress does not belong in a wake); the epic's `drained` flip stays latch-tracked but wakes nobody; `in_review` entries, new-story filings, event-wait declarations, re-arms/reclaims/nudges stay ACK-UNREAD. The rationale is recorded in the design doc's second amendment and the matcher's classify comment (in_review: the auto-reviewer owns it, the worker handoff arrives as a message, a reviewer wedge exhausts into failed — the exception covers it).
- **Terminals stay local:** a story's `done` wakes ONLY the story's own edges (the engine already acts on done — dependency unblocking, wrap-up minting; done at your own edge is your action point); the epic's `completed` flip is the ONE terminal visible above its own edge — it wakes the epic's AND the containing project's subscribers (the consult gained the EPIC arm: an epic event resolves the containing project's edges off the epic row).
- **The gaps exception:** the epic wrap-up verdict `gaps` (the epic asking a question) is exception-class and propagates — the verdict event lands on the epic's instrument row, so the classifier re-addresses the wake to the EPIC (`askKind`/`askEntityID`).
- **The events parameter survives ONLY as a narrowing filter over the ONE wake set:** one vocabulary across kinds (`failed|question|gaps|done|completed|paused|resumed|archived|unarchived`); the retired names (`stage_changed`, `drained`) refuse loudly on every surface (store guard, REST, MCP); the filter may drop terminals and interference, NEVER exceptions — exceptions bypass the filter by construction (pinned: a done-only-narrowed edge still hears every failure and question). The per-kind admission sets define what an edge of each kind can receive (story: failed/question/done; epic: + gaps + lifecycle; project: + gaps + completed + lifecycle).
- **Dedupe unchanged:** the outbox's `{subscriber}:{eventID}` key keeps a multi-edge session at exactly ONE wake per transition, the direct edge winning.

Docs: the `subscribe_board` MCP description leads with the one-sentence rule VERBATIM and the class list (a manager cannot re-create the blind spot); design 0076 §5 carries the second amendment superseding the first; the OpenAPI `subscribe_board` description carries the same rule.

Pins: `TestBoardSubscriptionMatcher_WakeClasses` (the class-level parametrized pin — nesting shapes × event classes: exceptions wake containing subscribers carrying the story identity and dedupe against direct edges; terminals stay local), `TestBoardSubscriptionMatcher_ProgressNeverWakes` (stage_changed/drained/new-story filings/event-waits wake nobody), `TestBoardSubscriptionMatcher_CompletedFlipWakesEpicAndProject`, the retired-name refusal pins (store/REST/MCP), `TestSubscriptions_ConsultResolvesProjectEdgesForEpicEvents` (the epic→project consult arm, real SQL), and the e2e wake pin `TestBoardSubWakeE2E` (real matcher+outbox+worker+sender chain against the migrated schema) wired into the secrets-integration CI lane.

Born-red verification (this tree): with the two amendment-2 source files stashed, FOUR pins fail against the pre-rework code — `ProgressNeverWakes` (pre-fix wakes on stage_changed), `CompletedFlipWakesEpicAndProject` (pre-fix never reaches project subscribers), `WakeClasses` (the exception/terminal contract), `CompletedFlipIsTerminal` — stash popped, green.

---

## Testing

- Amendment-1 era (historical): the matcher suite green incl. the then-class pin and the two recomputed pins; born-red via stash-rerun (containing subscribers received nothing).
- Amendment-2 tree (current): `go test ./api/internal/app/ -run 'TestBoardSubscriptionMatcher|TestFlipLatch|TestBoardWakeWorker|TestBoardSubWake'` — green; `./pkg/board/`, `./api/internal/handlers/`, `./cmd/workspace-agentd/` subscription/board suites — green; rebuilt onto current main (#2307/#2309/#2321/#2324 bases, the two overlapping files 3-way merged).
- Born-red verification (amendment-2): source changes stashed, pins re-run — `ProgressNeverWakes`, `CompletedFlipWakesEpicAndProject`, `WakeClasses`, `CompletedFlipIsTerminal` RED against the pre-rework code; stash popped, green.
- Integration-tagged consult pins (`pkg/board` suite, `TEST_DATABASE_URL`) and the `TestBoardSubWakeE2E` pin run in CI's secrets-integration lane (the new lane step).

---

## Status (amendment-2 tree)

- [x] A contained story's failed or user-question wakes the story's, the containing epic's, and the containing project's subscribers, each wake carrying the story identity — born-red pin fails on pre-fix code.
- [x] Terminals stay local: story done wakes ONLY direct story subscribers; epic completed wakes epic AND project subscribers.
- [x] The events parameter only narrows the wake set — never excludes exceptions; overlapping edges dedupe to exactly ONE wake per transition.
- [x] Class-level pin parametrized over entity nesting and event classes asserts the propagation contract generally.
- [x] The one-sentence rule appears verbatim in the subscribe_board tool description and docs; the wake-set vocabulary's replacement is documented (retired names refuse loudly).
- [x] PR + worklog + CHANGELOG [Unreleased] + COORDINATE.md row; make fmt-check green; PR iterating with the AI reviewer until APPROVED — never self-merged (hand-off to the orchestrator).

---

## Re-land on current main (the failed attempt's unfinished rebase completed, 2026-12-14 ~09:30)

The prior attempt (failed 09:10, failure overlay on the row) left the worktree mid-rebase of the amendment-2 commit onto main with two unresolved conflicts. This round completed the re-land onto `origin/main` @ 78f9a8217 (past the 0.44.45 release train and the CHANGELOG de-dupe):

- **`pkg/board/subscriptions_integration_test.go` resolved to this tree's version wholesale** — main's only post-base touch of the file was d3895df1c (#2327)'s Rule 5 drive-by fixing the same born-red hint segment; the amendment-2 version supersedes it (same invariant, stricter shape: the live-row consult first, the row actually deleted via the house `svc.DeleteTask` convention, the gone-row invariant, plus the retired-vocabulary guard pins and the epic→project arm test main lacks).
- **CHANGELOG resolved to main's de-duped structure + this story's two `[Unreleased]` entries only** — the conflicted block's bulk was parallel-lane content that already shipped in [0.44.45]/[0.44.44] (the rebase base predated the release-train reorganization); re-inserting it would have resurrected shipped entries as [Unreleased]. The fan-out record entry lands FIRST, the ONE-wake-set entry second (its text reads "superseding the fan-out amendment above").
- Re-verified on the re-landed tree: `go build` clean; matcher suite (`TestBoardSubscriptionMatcher|TestFlipLatch|TestBoardSubWake`) green; `boardsubwake` service suite green; handlers + workspace-agentd subscription suites green; `go vet` clean on all touched packages; `make fmt-check` green; no conflict markers anywhere. The born-red verification stands from the amendment-2 tree (the re-land touched only CHANGELOG + the resolved test file — no pin semantics moved).

---

## Review round 1 (AI reviewer — remediated, 2026-12-14; the review leg died mid-work, this session completed it)

The reviewer's CHANGES_REQUESTED on head `5614aee9c` (2026-12-14T09:50Z, run 49253649796) carried three findings; the remediation session died (flash-model 429s) leaving the fixes uncommitted and one bug of their own — both completed and verified here before push.

**Finding 1 — the completed-terminal's project arm was gated on `len(epicEdges) > 0`** (`board_subscription_matcher.go:868`): an epic with ZERO subscribers inside a watched project never delivered `completed` to the project's subscribers — the orchestrator shape (one project-level watch over everything) the PR exists to fix, and unpinned. Fixed: the flip gate is ANY consult edge (`len(epicEdges) > 0 || len(projectEdges) > 0`); the epic id resolves through `flipEpicID` — an epic-kind event IS the epic, a task event takes the consult's epic edges when they exist, else the gap shape resolves the epic off the row itself via the new `SubscriptionStore.EpicIDOfTask` (one indexed read; ErrNoRows and epic-less rows return empty — nothing to evaluate; a resolution failure is LOUD: the `boardSubHandleFailures` counter plus a Warn, that event's flips dropped). Pinned: `TestBoardSubscriptionMatcher_CompletedFlipReachesProjectWithoutEpicEdges` (zero epic edges, one project edge — the completed still reaches the project's subscriber carrying the EPIC's identity, the project's edges survive).

**Finding 2 — the shipped `subscribe_board` description said a failure drops no edge while the failed arms sweep the story's own edges** (`mcp_server.go:434`, pinned in `TerminalWakesAndRemoves`): two opposite semantics shipped. Fixed: the description now states the real rule — a FAILED story is terminal, its own edge drops after its failure wake while the containing epic's/project's edges survive and keep watching; a QUESTION or a cooldown entry keeps the edge (the story lives on behind its answer and its re-claim). The CHANGELOG's wake-set bullet corrected to the same rule. The OpenAPI `subscribe_board` description never carried the wrong claim (verified) — no change needed there.

**Finding 3 — the `escalate` arm reads payload `stage`, which the two ENGINE exhaustion emitters never send** (`board_subscription_matcher.go:518`): the attempts-exhausted terminus minted from the engine (`TaskStart` re-queue arm and `claimOnce`) lost the from-stage — the wake rendered a wrong origin, contradicting the "verified against the real emitters" claim. Fixed at the EMITTERS (`pkg/board/engine.go`): both engine escalate payloads now carry `"stage": StageBacklog` (the origin — the row failed FROM backlog there; the same convention the reconciler's escalate emitter uses). Pinned: the `WakeClasses` matrix gained the "engine exhaustion terminus (the engine's payload shape)" leg asserting from=backlog.

**The remediation's own bug, caught and fixed before push:** the round-1 work routed the fake matcher DB's map writes through new locking `set*` helpers — but left the OUTER `h.db.mu.Lock()` pairs around six `setEpicState` call sites (a non-reentrant self-deadlock; the tests would hang) and one unlocked `h.db.consults` read (`ProgressNeverWakes`). All seven sites fixed (the outer locks dropped where a locking helper is used; the counter read takes the lock like its siblings). This was the residual of the review leg's death — the `-race` suite on the uncommitted tree would have both deadlocked and raced in CI.

**CI forensics on head `5614aee9c` (run 49253649203/49201/49186), all four failures accounted:** (1) `Test (-short, with coverage)` and (2) `Test (full suite, race detector)` — the SAME `fakeMatcherDB` data race (unlocked `EdgesForEntity` map/counter writes vs the drainer goroutine; `--- FAIL TestBoardSubscriptionMatcher_ProgressNeverWakes` and `TerminalWakesAndRemoves`) — fixed by the locking helpers + the counter-lock completion above; full `./api/internal/app/` suite now green under `-race` locally (52s). (3) `pkg/secrets integration` — `TestSubscriptions_ConsultResolvesProjectEdgesForEpicEvents` deterministically red: `seedEpic(p, "unwatched epic")` passed a NAME where the harness takes a STATUS — `epics_status_check` violation (SQLSTATE 23514); fixed to `seedEpic(p, "active")` with the record comment. (4) `govulncheck` — GO-2026-7052 (net/http/httputil, go1.26.11 stdlib drift, fixed in 1.26.12), pre-existing and NOT diff-related (worklog round 0 recorded the same class); main's Security scan at 13:10 (run 49293825878) is GREEN on the same runner — the drift resolved runner-side; no action on this branch.

**Verification on the completed tree:** `go build` clean; `go vet` clean (app, pkg/board, agentd); full `./api/internal/app/` under `-race` green (52.5s); `./pkg/board/`, handlers subscription suites, agentd MCP suites green; `make fmt-check` green; gofmt clean.

---

## Round-1 remediation, the CI lanes, and the e2e pin's first green (2026-12-14, this session)

The salvage re-arm found the review leg dead mid-remediation: PR #2332 open on `5614aee9c` with the round-1 review CHANGES_REQUESTED (three findings) and FOUR red CI lanes, plus the worktree holding the uncommitted remediation pass. This session completed and pushed it (`666f6cb54`), then took the e2e pin to its first-ever green (`a9833f1ec`).

### The reviewer's three findings — all fixed

1. **The completed flip's project-arm gate** (`board_subscription_matcher.go`): the gate is now ANY consult edge; `flipEpicID` resolves the epic off the row itself via the new `SubscriptionStore.EpicIDOfTask` (empty on gone-row / epic-less task; a resolution failure is loud and drops only that event's flips). Pinned: `TestBoardSubscriptionMatcher_CompletedFlipReachesProjectWithoutEpicEdges`.
2. **The failed edge-drop docs split** (`mcp_server.go`, CHANGELOG): the ONE semantics now stated — a FAILED story is terminal (its own edge drops after its failure wake, the containing entities' edges survive); a question/cooldown entry drops nothing. `sdks/openapi.yaml` never carried the contradictory sentence (verified; no change needed).
3. **The engine exhaustions' lost from-stage** (`pkg/board/engine.go`): both engine escalate emitters stamp `stage: StageBacklog` — the reconciler's convention — so every exhaustion terminus renders its honest from. Pinned by the engine-payload-shape WakeClasses case.

### The four red CI lanes — forensics

- **Test (-short) + Test (full, race)**: the fake matcher DB's maps/counters raced the drainer goroutine. Fixed by mutex-routing everything (`set*` helpers, lock-wrapped counter reads); this also fixed SIX self-deadlock sites where the dead session's first pass wrapped the locking setters in the outer `mu.Lock()`, and one unlocked `consults` read.
- **Secrets Integration**: `seedEpic(p, "unwatched epic")` — the helper's argument is a STATUS; the literal violated `epics_status_check` (`SQLSTATE 23514`, CI run 49253649201). Now seeds a legal status.
- **govulncheck**: pre-existing stdlib drift (GO-2026-7052 et al., go1.26.11 net/http — fixed in 1.26.12); main's latest scan runs green on the updated runner. Not diff-related.

**The dropped-events outage**: the 13:26Z push fired ZERO pull_request workflows while other branches ran — twice. Recovered via the documented levers (`ci: retrigger` empty push; then workflow_dispatch on ci.yml/secrets-integration.yml/security-scan.yml per the #1844 outage lever the workflows themselves document) plus the admitted `/review` comment for the review round.

### The e2e pin's first CI exposure found a REAL hole — the flag event's silent publication

`TestBoardSubWakeE2E` had never run to completion anywhere (every prior CI lane died before reaching the app package). Its first green run exposed a genuine defect the unit pins could not see: **the flag-set arms discarded the `recordEventTx` result**, so the `pending_input_flag` row COMMITTED but was never published — the event plane (matcher + bus) never heard it, the classify never ran, and the subscribed question wake never minted. A parked question woke nobody — precisely the charter's blind-spot class, now caught by the acceptance pin instead of by an owner seven hours later.

Fix (`pkg/board/stage.go`, `wait.go`, `events.go`):
- Both `move_stage`-alias flag arms capture the committed event and ride `postNudge.events` (fired post-commit, §4.6 persist-then-publish).
- The direct `board_wait waitOn='user'` arm — the dominant real-world question path — now threads a collector into `declareWaitTx` and publishes through the `eventWriter`'s new `extra` carrier (same post-commit plane; zero events inert — a replayed deterministic id has no row, no view, publishes nothing).
- Pinned BOTH paths by a new integration suite: `TestFlagEventPublishesPostCommit` (`pkg/board/flag_publish_integration_test.go`).

### The e2e's own flow bugs (never executable before this run)

- The answer leg moved the parked row via the WORKER surface — denied by the `manager_surface_only` guard the flow itself exercises. The exit now rides the MANAGER-grade route (`BoardManagerMoveStage`, #1832 WS2), registered in the harness.
- The re-claim premise assumed the re-claim mint; the claim mints with NO assignee (stamped at spawn; the harness wires no spawner), so the identity-less exit correctly takes the BACKLOG branch (the dead worker is never re-nudged). The test now pins the honest branch and re-claims via `ClaimNext` — the platform's own 000050 contract, end to end.

### Verification

- `TestBoardSubWakeE2E` — **green, all five subtests** (the question wake minted end-to-end for the first time; the redelivery no-op; the done terminal minting for both subscribers, the sweep deleting the edges).
- `TestFlagEventPublishesPostCommit` — green (both emitters publish; `flag=true, origin=worker`).
- Full `./api/internal/app/` green under `-race`; `pkg/board` integration suite (143s) and unit green; handlers + workspace-agentd suites green; `go build`/`go vet`/`gofmt`/`make fmt-check` clean.

---

## Round-2 APPROVED; the merge-forward (2026-12-14, this session, cont.)

The round-2 review on `004eb5131` confirmed the publication-hole fix "correct and well-pinned"; its four findings (the unscoped INTERFERENCE promise — correctness; the PR body's stale edge-drop note and design 0076's admission-set drift — docs-truth; the e2e pin's dead block and double-counted legs — style) were remediated on `7ec05f4b5` and the review round on that head returned **APPROVED, findings: none**.

The SDK canary lane then failed on the merged CI run with `tools/list: EOF reading response` — the exact ErrTooLong-as-EOF class #2337 fixed on main; this branch's re-land base (78f9a8217) predated that fix, and the round-2 description's growth crossed the old cap. **origin/main merged into the branch (`46815e190`)** — bringing #2337's scanner cap — with the CHANGELOG conflict resolved keeping both sides (main's #2305 Added section + this PR's Fixed/Changed entries). The `TestSupervisePiSubprocess*` failures in the local agentd run are the pre-existing known-unrelated class (identical on pristine main).

The govulncheck lane's GO-2026-7052/7051/7049/7039/7037 failures are the runner-side stdlib drift (go1.26.11 per go.mod's toolchain pin — identical on main and this branch; five advisories published mid-day flag both): not diff-related, documented per round 0.

## Corrections (rule 9, append-only — the round-4 review's two docs-truth findings, 2026-12-14)

- **`govulncheck-lane-attribution-stale` (correcting the paragraph above):** the two paragraphs' attribution is wrong about WHERE the 1.26.11 drift lived. The govulncheck lane does NOT scan against go.mod's toolchain — `.github/workflows/security-scan.yml:85` pins `go-version: "1.26.12"` explicitly (the #2337 round-0 fix, with the in-file comment explaining 1.26.11 stays red until modules are scanned with the fixed stdlib). The GO-2026-7052/7051/7049/7039/7037 failures quoted above are the PRE-merge runs' evidence — taken while this branch's ancestry still predated #2337's fixes (toolchain 1.26.11 + x/net v0.62.0). The MERGED tree (this head, past the `46815e190` merge-forward) carries both #2337 fixes: the lane scans with 1.26.12 and go.mod carries `golang.org/x/net v0.64.0` — the lane's failures on this branch's post-merge heads are gone (govulncheck passed on `5f5f3f097`, run 49341247559).
- **`canary-cap-crossing-attribution` (correcting the paragraph above):** "the round-2 description's growth crossed the old cap" is the wrong crossing. #2337's own measurements record the cap crossed at `17110c06c` (#2302, 2026-12-13) on MAIN, with this branch's re-land base `78f9a8217` already at 69,664B — the branch INHERITED the crossing a day before this PR's round-2 description grew it further. The canary failure's root cause on this branch was the inherited cap, not the description's delta alone.
