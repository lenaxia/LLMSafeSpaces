# Worklog: Board-subscriptions SURFACES — design 0076 §9 (MCP + REST parity)

**Date:** 2026-12-09 → 2026-12-10
**Task:** tsk-dapper-council-supports (epic "Board-level subscriptions", project `prj-inky-nickel-cheers`)
**Branch:** `board-sub/mcp` (stacked from `board-sub/backend` @ `0bb6e9b8c` + the design commit `fb53880c2`, worktree `/workspace/lls-board-sub`)
**Status:** Complete — design 0076 §9 (§4's surfaced guards): the unified MCP verb pair + the extended listing + the REST surface + the internal automation twins + the OpenAPI regen + the §11 surface pins. Backend (§3–§8) is `tsk-junior-mint-speeds`; e2e is `tsk-florid-flatboat-squeals`.

## What landed (design 0076 §9, §4's surfaced arms)

### 1. The store's surfaced arms — `pkg/board/subscriptions.go` (+`sub_sessions.go`)

The backend story's store grew the SURFACE perimeter arms (the matcher/worker keep the zero-scope global posture):
- `SubscriptionScope{UserID|WorkspaceID}` — the surfaced perimeter: the /me surface (R7, the caller's boards) or the pod's workspace (the internal seam). Zero scope = the matcher's posture.
- `ResolveSubscribeEntity` — entity resolution + the perimeter in ONE read: a foreign entity renders the SAME plain 404 a miss renders (never disclosed, never suggested across the boundary), and returns `SubscribeEntityInfo` (kind/uuid/short id/project/workspace/terminal) — the entity resolves EXACTLY ONCE per admission, and its workspace scopes the subscriber consult (the #1816 discipline).
- `SubscribeEntity` — admission onto the resolved entity (terminal refusal, closed vocabulary, cap 32, idempotent upsert — §4's table, unchanged semantics, the facts pre-read).
- `SubscriptionsOfScoped` / `SubscriptionsForUser` — the surfaced lists (ONE statement with per-kind LEFT JOIN short-id rendering, no per-row consults; oldest first, deterministic).
- `UnsubscribeScoped` (entity-addressed, idempotent miss) / `DeleteSubscriptionScoped` (row id, idempotent miss — absent or foreign ⇒ false, never an error: the perimeter's write-side rule mirrors the read side).
- `sub_sessions.go`: `ResolveSubscriberSession` — the ONE session_index consult for the surfaced arms (phrase or raw → canonical id, liveness 404 + did-you-mean from the workspace's own sessions, the §4.6 subtask exclusion, dead rows as absent) + `RenderSubscriberPhrases` (the read-side raw→phrase render with the #1817/#1921 degrade posture) + `GuardSubscriberSubtask`.

### 2. MCP — the manager-tool house pattern, THREE files (cmd/workspace-agentd)

- **Declarations** (`mcp_server.go`): `subscribe_board` / `unsubscribe_board` in `boardManagerTools()` beside the manager set — the declaration discipline stated plainly (what for/what NOT for, the loud-refusal list: unknown entity + did-you-mean, TERMINAL, subtask, vocabulary, cap 32, missing identity; idempotence notes; the ADVISORY at-least-once semantics with the dedup-belt wording; the queue-wait-is-the-wake). The UNIFIED schema: `entity` enum `story|task|epic|project` (BOTH spellings advertised), `entityId` (short id phrase/UUID), optional `events`. NOT three per-entity tools. `list_subscriptions`' description EXTENDED (the board section, both families) — name unchanged, response additive.
- **Dispatch** (`board_manager_tools.go`): `dispatchBoardSubscriptionTool` — the manager family's wire discipline (verbatim `boardWireBody` body, one wire call, the resolved session riding the wire) with the subscription identity posture: the CALLER is the SUBSCRIBER. The story/task→`task` mapping runs pre-wire (`boardSubscriptionEntity`, case-insensitive); the event vocabulary fast-fails locally (`boardSubscriptionEvents`, zero seam traffic on a bad name); the stray-*File refusal rides (small-scalar tools); §4.6's subtask exclusion runs at the agentd over the harness lineage (the platform's session_index consult re-runs it — belt and suspenders).
- **Automation leg** (`mcp_tools.go`): `mcpAutomation` resolves the caller FIRST (`resolveSubscriptionCaller`, injected-only #1849 — ahead of automationDeps, the loudest diagnosis; a wrong guess registers a wrong durable edge) and dispatches the pair; `mcpListSubscriptions` EXTENDED — `subscriptionRowsFor` (the local session registry) merged with ONE internal-seam consult (`boardSubscriptionRowsFor`, pod SA token, sessionId on the query, 30s bound) rendering the `board: [...]` section (entity kind, the agent-facing short id, project, events, created_at); a failed consult degrades LOUDLY (`board_warning` names the refusal; the session half still answers — the missing half is never silent).
- **Client** (`pkg/agent/opencode/loopback.go`): `BoardSubscribe` (boardManagerPost — workspaceID + the resolved sessionId stamped on the wire body), `BoardUnsubscribe` (the entity-addressed DELETE on the query, the BoardRemoveDependency shape), `BoardListSubscriptions` (the consult, the BoardManagerListTasks wire shape).

### 3. Identity — the #2258 seam, in lockstep

`subscribe_board`/`unsubscribe_board` joined `boardStampSetTools` (`strict_board_args.go`) AND the plugin's `INJECTED_SESSION_TOOLS` (`runtimes/opencode/plugins/llmsafespaces-origin.js`) together — the parity pins (`TestStrictBoardArgs_PluginSetParity`, `TestMCPBoard_ManagerInjectionSupply`) are generative (set↔set equality and registry↔set coverage), so the pair is covered by construction and the two legs cannot drift.

### 4. REST parity — `api/internal/handlers/board_subscriptions.go` (NEW) + `router.go`

- `POST /api/v1/me/board/subscriptions` `{entity, entityId, events?, sessionId}` — `sessionId` (REQUIRED — the subscriber is a session; a REST caller is a human, not a wake target) resolves phrase/raw via the session_index consult scoped to the ENTITY's workspace; the wire enum is `task|epic|project` (a REST "story" is a loud refusal naming the wire term, never a silent coercion); §4's guards render through `renderBoardError` (the frontend's guard vocabulary); the response is the phrase-rendered row.
- `GET /api/v1/me/board/subscriptions[?sessionId=]` — omitted = every edge the caller's boards carry (the user-level view, R7); with `sessionId` = that session's outbound edges (the phrase resolves across the caller's boards' distinct workspaces, the first hit wins); rows render short ids + subscriber phrases (ONE consult per distinct workspace).
- `DELETE /api/v1/me/board/subscriptions/:subId` — idempotent (`{"status":"not_subscribed"}` on absence/foreign, the unsubscribe_session contract).
- **The internal automation twins** (`board_automation_subscriptions.go` + the `/internal/v1/automation/board` group): POST/GET on the collection (the GET is the extended listing's consult; sessionId rides the body/query, `boardSessionID`), the entity-addressed DELETE (unsubscribe_board's ONE wire call — entity + entityId + subscriber on the query), and the row-id twin. Same guards, same rendering, the POD's workspace perimeter. `SetBoardSubscriptions` installs the shared registry + the board-pool prober on BOTH handlers (nil = 503 unwired, the presence-store posture); app.go hoists the ONE shared `boardSubRegistry` so the matcher, the wake machinery, and every surfaced admission ride the same subscribe-time latch observer.

### 5. The SDK — `sdks/openapi.yaml` (+ the frontend guard vocabulary)

The three routes + `BoardSubscription`/`BoardSubscriptionList`/`BoardSubscriptionCreateRequest` schemas; `sdk-check` gates green (openapi validate, the spec's own structural tests, `TestOpenAPIRouterContract` spec↔router parity both directions). The TS ABI stub freshness gate is untouched by construction (proto-based `pkg/abi` — this story changes no schema; `frontend/src/abi` clean). The frontend's `boardErrorCodes.json` + `boardRules.ts` gained the four surfaced guard codes (`entity_terminal`, `subscription_cap`, `subscription_kind`, `subscriber_subtask`) — the guard-code parity discipline.

### 6. The §11 surface pins

**Agentd** (`mcp_board_subscriptions_test.go`, 11 tests, all through the REAL `mcpHandler` surface):
- catalog shape (the unified pair, annotations, the loud-refusal prose, BOTH spellings in the enum, the board-section listing contract);
- the wire discipline + entity mapping (story/STORY/Task→`task`, epic, project verbatim; entityId verbatim; the RESOLVED caller as `sessionId` on the wire; workspaceID stamped; the injected stamp never rides the platform wire);
- events verbatim / absent-when-omitted / bad-name loud pre-wire with zero platform traffic;
- `#1849` no-identity refusal AHEAD of the automation deps;
- subtask caller refused (lineage over the seam, zero platform traffic);
- the closed entity set + required-args refusals;
- the platform near-miss passthrough (the #1663 did-you-mean body surfaces verbatim at the tool layer);
- unsubscribe wire discipline + the idempotent `not_subscribed` contract;
- the extended listing: BOTH families merged (session registry + ONE consult, sessionId on the query, events never null), the LOUD degradation (board_warning, session half answers), and the named-target form (the consult addresses the NAMED session).
- `mcp_session_mesh_pi_test.go` + `TestPiSessionMesh_SubscribeBoardArmsWatchEdge`: the identity posture pin from a REAL pi-shaped header-bearing connection (the production pi wiring fixture + the fake platform seam) — a pi session subscribes, the wire carries its resolved id as the subscriber with the story→task mapping, the extended listing answers its board section.
- Parity/scan coverage: the REST+automation twins' representative pins in `board_rest_test.go`/`board_automation_test.go`/`board_parity_test.go` (the tool-matrix scan covers the subscription trio BY NAME — they are not board_-prefixed, §2's ruling, and `quotedBoardNames` was extended so the construction guarantee covers them) + `board_guard_codes_parity_test.go` (the four new guard codes join the frontend vocabulary scan).

**REST** (`board_subscriptions_rest_test.go`, 9 tests over the real router + a guard-faithful registry fake): subscribe-arms-and-list-shows (phrase-rendered, canonical-keyed), idempotent upsert (same row, updated events), the §4 guards (near-miss did-you-mean, plain 404 on UUID miss, the foreign-entity perimeter never disclosing, terminal, cap 32, closed vocabulary, the wire-term story refusal, subtask session, unknown session), unsubscribe-by-row-id idempotence, list scoping (session-addressed vs the user-level view), the 503 unwired posture, the automation twins (sessionId riding the wire, the entity-addressed DELETE, guard parity with the user surface).

## Verification

- `go build ./...` clean; `go vet ./...` clean; `gofmt -l` empty; `go run ./cmd/repolint` — all checks passed.
- Suites: `api/internal/handlers` (92.4s, the full board REST family incl. the new contract pins) — ok; `api/internal/app` (48.8s) — ok; `pkg/board` + `pkg/agent/...` — ok; `cmd/workspace-agentd` — the new pin families + all subscription/identity/mesh families ok; the full agentd suite's remaining failures are the environment-dependent pi-subprocess class (`TestPiRefreshEnv_*`, `TestPiSupervisor_SetSpawnEnvStores`, `TestPiChildCmd_ParentWinsOnDeltaConflict`, `TestSupervisePiSubprocess_*`) — reproduced byte-identically on the CLEAN HEAD `fb53880c2` in a separate worktree (pre-existing, sandbox-only, the class the backend story documented).
- SDK gates: `sdks/validate` main + tests green; `TestOpenAPIRouterContract` green (spec↔router parity both directions); the TS ABI stub tree untouched (no proto change — the CI abi freshness diff is clean by construction).
- **Mutation-verified (three A/B legs, each RED then GREEN on restore)**:
  - M1 — the identity resolution ahead of the wire neutered → `TestSubscribeBoard_WireDisciplineAndEntityMapping` + `TestPiSessionMesh_SubscribeBoardArmsWatchEdge` RED (the no-caller-identity refusal fires);
  - M2 — the merged board section neutered → `TestListSubscriptions_BoardSectionMergesBothFamilies` + `...WhenTargetNamed` RED;
  - M3 — the subtask guard neutered → `TestSubscribeBoard_SubtaskCallerRefused` RED.
  All restored — the families are green on the exact head.

## Deviations / decisions worth review eyes

- **The internal seam's entity-addressed DELETE** (design §9's table lists only the `:subId` twin): unsubscribe_board's contract is `{entity, entityId}` — the entity-addressed DELETE is its ONE wire call (the BoardRemoveDependency shape, the task charter's own wording), and the `:subId` twin lands beside it for the user-surface's REST parity. Both are contract-pinned.
- **A REST "story" refuses loudly** (naming the wire term `task`) instead of silently coercing — the design's §2 mapping is an MCP-layer ruling; the REST enum stays the board's wire vocabulary, and the refusal teaches. `subscription_kind` is the guard code.
- **`sessionId` is REQUIRED on the REST POST** (the design's table marks it optional): a wake edge lands in a SESSION's thread as its next turn — a REST caller is a user, and a human is not a wake target; the omitted case has no honest subscriber. The error says exactly that.
- **The phrase consult for GET ?sessionId=** resolves across the caller's boards' DISTINCT workspaces (a user's boards may target several) — the first hit wins, a ref no board workspace knows is a 404 with did-you-mean; the row rendering groups the SAME distinct set (one consult per workspace, bounded).
- The agentd's board consult is 30s-bounded and LOUD on failure (never a silent empty section) — the merged view's missing half is diagnosable from the response alone (`board_warning`).

Evidence gist: https://paste.thekao.cloud/mike/4aff752564a8430f9570b38d6492e9fe

## Re-claim re-verification addendum (second session, claim 86b23e74 — the in_review re-claim)

The implementer session (`crimson-mosaic-blooms`) landed `42ff0ee6d` and moved the story to
in_review at 04:36Z; that review claim's lease lapsed at 05:21Z (the dispatch went silent —
board_health's recent_reclaims row). The fresh claim (this session, spawned 05:22Z) re-ran
the full gate set on the SAME tree (`42ff0ee6d`, clean, synced with `origin/board-sub/mcp`)
before closing the review:

- `go build ./...` clean; `go vet ./cmd/workspace-agentd/ ./api/internal/handlers/` clean;
  `gofmt -l` empty; `go run ./cmd/repolint` — all checks passed.
- `go test ./cmd/workspace-agentd/ -run 'TestSubscribeBoard|TestUnsubscribeBoard|TestListSubscriptions|TestMCPBoard|TestStrictBoardArgs|TestPiSessionMesh'` — **ok (5.5s)**: the unified-pair wire/identity/vocabulary pins, the subtask guard, the #1663 near-miss passthrough, the extended-listing merge + loud degradation, the pi-mesh identity pin, the generative parity pins.
- `go test ./api/internal/handlers/` — **ok, 95.4s** (full suite; the 9 subscription contract pins green: arms-and-list-shows, idempotent upsert, the §4 guard battery, cap 32, idempotent DELETE, list scoping, the 503 unwired posture, the automation twins + guard parity).
- `go test ./api/internal/app/` — **ok, 53.0s** (full suite).
- `go test ./pkg/board/ ./pkg/agent/...` — ok (the loopback client methods' home).
- SDK gates: `make openapi-validate` ✓ valid; `go test ./sdks/validate/` ok (spec structural
  tests); `go test ./api/internal/server/ -run TestOpenAPIRouterContract` ok (spec↔router
  parity both directions).
- TS ABI stub freshness: `git diff 42ff0ee6d~1 42ff0ee6d -- frontend/src/abi pkg/abi` is EMPTY
  (no proto change — the CI abi freshness diff is clean by construction) and the working tree
  is clean.
- Evidence gist re-confirmed live: `https://paste.thekao.cloud/mike/4aff752564a8430f9570b38d6492e9fe`
  (HTTP 200, title/description match, public).

No code changes this session — the verification-only re-claim. The review closes → done with
the gist as evidence; the e2e story (`tsk-florid-flatboat-squeals`, blocked on this one) is
the epic's last open row.
