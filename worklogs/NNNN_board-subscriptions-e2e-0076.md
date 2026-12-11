# Worklog: Board-subscriptions E2E — the two-process acceptance pin (design 0076, the #2258 + #2257 + the feature in one flow)

**Date:** 2026-12-10
**Task:** tsk-florid-flatboat-squeals (epic "Board-level subscriptions", project `prj-inky-nickel-cheers`)
**Branch:** `board-sub/e2e` (stacked from `board-sub/mcp` @ `bd98384e2`, worktree `/workspace/lls-board-sub`)
**Status:** Complete — the charter's acceptance pin landed as ONE integration-tagged test spanning both halves of the feature as REAL processes: a pi session subscribes to a story; a worker moves the story's stage; the pi session's next turn carries EXACTLY ONE wake message — and a simulated redelivery of the same wake no-ops at the agentd session-message admission. Backend is `tsk-junior-mint-speeds`, surfaces are `tsk-dapper-council-supports`.

## The shape (why two processes — and why this is one test, not a mirror)

Go's internal-package rule splits this pin across a boundary nothing can bridge in one process: the real backend (the matcher, the `boardsubwake` outbox, the wake worker, `composeBoardWake` — `api/internal/{app,services}`) is importable ONLY from within `api/`, and the real agentd arm (the MCP surface with the #2258 `X-LLS-Caller-Session` seam, the pi bridge's session-message admission carrying the #2257 boundary dedup ledger — `cmd/workspace-agentd` package main) is importable from nowhere. Any single-process shape would have to mirror one half — and a mirror of the admission ledger would pin nothing (the fake would trivially no-op).

So the e2e runs BOTH sides as real processes joined over the two HTTP seams they share in production:

- **`api/internal/app/board_sub_wake_e2e_integration_test.go`** — the PARENT: the full backend exactly as `app.go` wires it, in miniature — `testharness.New` (real Postgres via `TEST_DATABASE_URL`, migrations, fresh miniredis), the seeded platform rows (owner / workspace / `session_index` rows with registered phrases), the REAL `board.Service` + the ONE shared `board.SubscriptionStore`, the bus-ARMED publisher chain (`newBoardBusClient` over miniredis + `newBoardScopeCache` + the v1 leg a spy — `board_bus_test.go`'s harness posture, the charter's anchor #2), the REAL matcher WRAPPING that chain, the REAL `boardsubwake` outbox + flip latches, the REAL wake worker with the REAL `boardResolvingSender` → the REAL pi adapter, and the REAL `PodAutomationHandler` automation routes (the pod SA identity via the k8s fake's TokenReview — the `board_manager_e2e` posture; everything below the identity tier is production) over the real engine + registry.
- **`cmd/workspace-agentd/board_sub_wake_child_test.go`** — the CHILD, spawned by the parent (`go test -c` + exec, `E2E_BOARD_WAKE=1` server mode, skipped in every other run): the REAL `mcpHandler` over real HTTP (Basic auth, the envelope parse, the full tools/call dispatch), the REAL pi bridge (`newPiBridge` — per-session spawn-or-resume, `handleSessionRPC`'s dedupeKey ledger), and the scripted pi fixture child (`pi_fake_test.go`'s `TestPiFakeProcess` re-exec — the charter's anchor #1; the child's sessions pre-seeded in the bridge's SessionDir so the #2258 caller-identity probe resolves them).
- **The seams**: the subscribe leg is the parent's MCP client POST (the exact JSON-RPC + `X-LLS-Caller-Session` header shape a pi child's MCP client is) → the child's real dispatch → the parent's REAL automation routes → the real registry; the wake leg is the REAL `move_stage` (the worker route, claim-token-guarded, session-attributed) → `publishCommitted` → the matcher → the outbox → the worker's pass → the REAL pi adapter → `pi.NewLoopbackTransport` (the production in-pod arm; its `bridgeSessionClient` is the very machinery the API-side PodTransport drives) → the child's bridge `/v1/pi/sessions/{id}/rpc` → the admission's dedupeKey ledger → the fake pi child → the persisted transcript, which the parent reads directly off the shared fixture dir.

**The one stubbed seam, stated honestly:** the pod-IP/fixed-port RESOLUTION leg of the API-side transport. A shared host cannot bind the harness port 4096 — this sandbox's own agentd (PID 1, `supervise-pi`) holds the wildcard — and a fixed-port bind would collide with any sibling test process (this host runs other projects' workers). The parent therefore drives the child's bridge through `pi.NewLoopbackTransport` — the same-package, same-`bridgeSessionClient` construction — so the PROTOCOL leg (the one #2257's dedup key threads) stays production code end to end; only the URL resolution differs.

## The five pinned legs

1. **THE #2258 LEG** — a pi session (header-bearing connection, the harness that couldn't even subscribe before the seam) calls `subscribe_board` through the REAL MCP surface: `status: subscribed`, the story spelling mapped to the wire enum, the RESOLVED pi session id as the wire's `sessionId` (`attributed_session`), the phrase-rendered subscriber, the registry row armed under the canonical raw id, and the extended `list_subscriptions` answering its board section on the same header-derived identity.
2. **THE WAKE (§6, exactly one)** — the worker (the engine's own `ClaimNext` claim, the move through the REAL worker route with the claim token + the worker's session attribution) moves the story `in_progress → in_review`: the matcher mints exactly ONE record (async drainer, real Postgres consult), the bus leg lands `task.{id}.stage_changed` on the workspace stream with the event id (the v1 point-to-point leg stays retired — the armed posture), the worker's pass delivers through the real adapter chain, and the pi session's transcript carries EXACTLY ONE wake — **the sentinel PARSES** (the first line split, the JSON payload `json.Unmarshal`'d — never substring matching) with exactly the charter's seven fields: `mode: "board-wake"`, `entity: "task"`, `entityId` (the short id), `from`/`to`, `actor: {kind, session}` (the worker's session attribution, live from the committed row), `eventId` (the stable id); the prose line states the advisory contract and names the event id ("a repeat of this id is a redelivery — ignore it"); and `pkg/session/agentmessage.Parse` DEGRADES the wake to plain text (the additive-v1 forward-compat posture — a board-wake is not a provenance origin). The record terminalizes `delivered`.
3. **THE REDELIVERY (§7.1's seam — the #2257 incident in miniature)** — the same wake body with the same stable event id as the send's dedup key, re-POSTed after the successful first delivery: (a) the raw re-POST through the SAME real sender chain — a clean success (the synthetic handled envelope), the child NEVER reached (zero new prompt commands), the transcript still exactly ONE wake; (b) the worker's own last-mile retry (the record reset to its pre-ack pending shape, the next pass re-POSTs at-least-once) — the admission no-ops it, the record re-acks, still ONE wake.
4. **THE PARITY LEG** — the same subscribe from an opencode session (the origin-plugin identity path: `lsp_injected_session` riding the ARGUMENTS, no header) is **byte-identical** (the same platform row through the upsert, the same verbatim pass-through — the tool's text block compares equal), upserts rather than duplicates, and a DISTINCT opencode session's edge arms the same way (its own phrase, its own attributed session).
5. **THE TERMINAL LEG** — the `→ done` move (evidence URL, criteria met) wakes EVERY remaining edge (the pi subscriber gets its second wake with `from: in_review, to: done` and a NEW event id — a different dedup key, correctly admitted; the opencode subscriber gets its first), DELETES the entity's edges (both registries empty), and a replayed move event mints NOTHING (`require.Never` — no edges AND the mint dedup; no third turn for either subscriber).

## Born-red (two A/B legs, each RED then GREEN on restore, through the REAL processes)

- **M2 — the naive at-least-once shape** (`boardWakeSendDedupKeys = false`, #2257's exact defect — the retry creates a sibling): `redelivered_wake_no-ops_at_the_admission` FAILS with `expected: 1, actual: 2` (then 3 on the worker-retry leg) — the session sees the duplicated wakes the boundary key exists to prevent. Restored → green.
- **M1 — the pre-#2258 seam** (`callerSessionDerived` neutered to never stamp): `pi_session_subscribes…` FAILS with the pre-seam refusal VERBATIM — `"no caller identity: the platform could not inject your session ID — the workspace's opencode plugin is absent or outdated (degraded pod). Nothing was subscribed"` — and the whole flow cascades red (no edge, no wake). Restored → green.

## Verification

- `go build ./...` clean; `go vet ./...` + `go vet -tags=integration ./...` clean; `gofmt -l` empty; `go run ./cmd/repolint` — all checks passed.
- `TEST_DATABASE_URL=… go test -tags=integration -count=1 ./api/internal/app/` — **ok, 71.8s** (the full app suite INCLUDING the e2e; every existing board-bus/liveness/matcher pin green). The e2e alone: **ok, ~19-20s** across repeated runs (flake-checked ×3).
- `go test -count=1 ./api/internal/app/` (untagged) — ok, 52.8s (the e2e file is integration-gated, excluded cleanly).
- The cmd/workspace-agentd tagged suite: the `TestPiSessionMesh_SubscribeBoardArmsWatchEdge` anchor + the subscription/identity/mesh families green; the `TestPiRefreshEnv_*`/`TestPiSupervisor_SetSpawnEnvStores`/`TestPiChildCmd_ParentWinsOnDeltaConflict` failures are the environment-dependent pi-subprocess class this sandbox documents — reproduced byte-identically with my files removed (pre-existing; this host IS a live workspace pod, whose own env — `PI_SESSION_FILE`, `WORKSPACE_ID`, … — leaks into those env-assertion tests; they pass on clean CI runners).
- The child test compiles standalone (`go test -c -tags=integration ./cmd/workspace-agentd`) and no-ops without `E2E_BOARD_WAKE=1`.

## The live-workspace verification (for the manager, on merge)

The integration pin proves the flow over the real code and real processes; the LIVE check (merge day, a real workspace) should replay it against the deployed stack, in this shape:

1. From a pi session in a live workspace: `subscribe_board {entity: "story", entityId: "<tsk-…>"}` — expect `status: subscribed` with the session's phrase in `subscriber` (the #2258 leg live).
2. Have the story's worker move the stage (or move it from a manager session) — expect the pi session's NEXT TURN to carry exactly one `BOARD WAKE:` message whose sentinel parses with the seven fields, the actor naming the mover's session, and the prose naming the event id.
3. Verify idempotency live: a duplicate wake can be forced by re-running the story through a terminal→rearm cycle or by watching a worker retry — the transcript must never see a repeat of the SAME event id (and `agentd_message_dedupe_noops_total` should tick if a re-POST is ever admitted).
4. `board_list` / `list_subscriptions` should show the edge armed until the story's terminal move, then gone.

Note it in the wrap-up: the e2e's one stubbed seam is the transport's pod-IP resolution (the live check exercises that leg for real — `pkg/agent/pi`'s PodTransport against the deployed bridge on the harness port).

## Deviations / decisions worth review eyes

- **The two-process harness itself** — the honest answer to the internal-package split (above). The alternative shapes each mirror exactly the half the pin exists to prove: a cmd-side e2e would fake the matcher/compose, an api-side e2e would fake the admission ledger. The spawn cost is one `go test -c` (cached ~5s warm) and the child's own boot (<1s); the child is bounded (stop file + 12m deadline + parent kill at cleanup) and no-ops without its env flag.
- **`pi.NewLoopbackTransport` instead of the API-side PodTransport** — the shared-`bridgeSessionClient` production arm (the in-pod construction); the protocol leg (the dedup-key threading, the envelope decode, the SSE settle wait) is the same code, only the URL resolution differs. Recorded in both files' headers.
- **The board's birth through the REAL manager routes** (project → epic → story → activate, then the engine's `ClaimNext`) — not direct engine calls, so the story's `short_id`, the audit actor, and the event rows are the production shapes the wake renders; the claim is the reconciler's own entry (the spawn half is the parent's worker, per R9's claim-then-spawn split).
- **The opencode parity leg subscribes the SAME session through both identity paths** for the byte-identical comparison (the upsert's same-row response), THEN arms a distinct opencode session for the flow-parity wake. A different-session comparison could never be byte-identical (the response names the subscriber).
- **The replay leg for "a second move enqueues nothing"**: a done story has no legal forward move, so the second move is simulated as the redelivered move event (the same stable id re-fired through the matcher's publisher) — the no-mint path the design's §7 belt actually takes (no edges + the mint dedup). A `rearm`-cycle variant was considered and skipped: rearm exits `failed`, not `done`, a different terminal arm than the charter names.

Evidence gist: https://paste.thekao.cloud/mike/4f86c60ca4eb419f94a0b965981fae28

## Re-claim re-verification addendum (third session, fresh claim e9838c2d)

The in_review claim failed twice (failure_count 2 — the board's re-claim cadence;
last_failure_at 2026-12-10T08:25:18Z, cooldown 08:27:18Z); the fresh claim re-ran the
full gate battery on the SAME tree (`e36edcb11`, clean, synced with
`origin/board-sub/e2e`, no code changes) before returning the story to in_review:

- `go build ./...` clean; `go vet ./...` + `go vet -tags=integration ./...` clean;
  `gofmt -l` empty; `go run ./cmd/repolint` — all checks passed.
- `go test -tags=integration -count=1 ./api/internal/app/` — **ok, 72.030s** (the full
  app suite INCLUDING the e2e; every existing board-bus/liveness/matcher pin green).
- `go test -count=1 ./api/internal/app/` (untagged) — **ok, 52.654s**.
- The e2e isolated: **ok, 18.97s**, green again after each born-red restore (19.15s),
  plus the in-suite pass — ×3 flake posture held.
- The agentd anchor families
  (`TestPiSessionMesh|TestStrictBoardArgs|TestMCPBoard|TestPiBridge|TestBoardManagerTools`)
  — **ok, 5.551s**.
- `go test ./api/internal/services/boardsubwake/ ./pkg/session/ ./pkg/board/ ./pkg/agent/...`
  — all ok.
- The child test compiles standalone (`go test -c -tags=integration ./cmd/workspace-agentd`)
  and no-ops without `E2E_BOARD_WAKE=1` ("no tests to run", PASS).
- **Born-red re-proven live (M2 — #2257's exact defect)**: `boardWakeSendDedupKeys = false`
  (the naive at-least-once shape) → `redelivered_wake_no-ops_at_the_admission` **FAILS**
  with `expected: 1, actual: 2` (then `actual: 3` on the worker's own retry leg);
  `done_wakes_and_removes_the_edge` FAILS downstream. Restored → green.
- **Born-red re-proven live (M1 — the pre-#2258 seam)**: `callerSessionDerived` neutered
  to never stamp → `pi_session_subscribes_through_the_real_MCP_surface` **FAILS** with the
  incident's refusal VERBATIM — "no caller identity: the platform could not inject your
  session ID — the workspace's opencode plugin is absent or outdated (degraded pod).
  Nothing was subscribed; report the missing plugin to the platform" — and the whole flow
  cascades red (no edge, no wake). Restored → green.
- Tree byte-identical after both restores (`git status --porcelain` empty, `git diff` empty).
- The environment-dependent pi-subprocess failure class
  (`TestPiRefreshEnv_*`, `TestPiSupervisor_SetSpawnEnvStores`,
  `TestPiChildCmd_ParentWinsOnDeltaConflict` — 6 tests) reproduced **BYTE-IDENTICALLY on
  the parent commit `bd98384e2`** (temp worktree, same failure list): pre-existing on this
  live-workspace-pod host (its own env — `PI_SESSION_FILE`, `WORKSPACE_ID`, … — leaks into
  those env-assertion tests), not this story's — this story's commit is test-files-only +
  docs (1268 insertions, 0 deletions; no production file touched).
- Postgres for this run: the localhost:5433 instance (the testharness default DSN,
  `llmsafespaces_test` db) — migrations current; evidence gist re-confirmed live and
  this addendum's transcript appended to it (same URL).

No code changes this session — the verification-only re-claim. The live-workspace
verification note for the manager (above) stands unchanged.
