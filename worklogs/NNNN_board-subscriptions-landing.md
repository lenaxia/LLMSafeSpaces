# Worklog: Board-subscriptions LANDING — the stranded stack rebased onto moved main, born-reds re-proven, ONE PR

**Date:** 2026-12-11
**Task:** the epic's landing lane (epic "Board-level subscriptions", project `prj-inky-nickel-cheers`) — the resumption of the stalled landing worker (session `pitchy-lumber-types`, aborted mid-turn 2026-12-11 05:43 while running the e2e on the freshly rebased head)
**Branch:** `board-sub/landing` (the whole stack: `board-sub/identity-seam` → `board-sub/backend` → `board-sub/mcp` (+ the design commit) → `board-sub/e2e` → the rebase reconciliation, 17 commits, worktree `/workspace/lls-board-sub`)
**Status:** Complete — the stack rebased onto current `origin/main` @ `750686bd3` (v0.44.39 era), every born-red re-proven RED→GREEN live on the rebased head, the full gate battery green, ONE PR opened and driven to review APPROVED. The operator merges.

## What this lane is

The epic's four stories landed as a stacked branch chain (`#2258` identity seam → design 0076 → §3–§8 backend → §9 surfaces → the e2e acceptance pin). Landing means: the chain squashed into the ONE branch main can take (`board-sub/landing`), rebased onto whatever main is at land time, the born-reds re-proven against the moved base, and ONE PR carrying the whole feature through review. The first landing worker stalled mid-turn at 05:43 (aborted while the e2e ran); this session resumed exactly there.

## The rebase (main had moved AGAIN)

The predecessor had already rebased once (its reconciliation commit: the wake worker's fake sender gained the #2265-era `Release` leg of `boardV1Sender`) — but origin/main moved past that base by a full release train: **#2278** (the #2273 delivery-metadata fix — the delivery key rides message metadata, not the prompt text; rewrites `pkg/agent/pi/deliverykey.go`, `pi_rpc.go`, the `pi_fake_test.go` fixture), **#2253** (the #2155 inbox zombie), **#2282** (the pi compact call budget), the TLA+ models, and **v0.44.39** itself (`2c9e2034b`, `fa68277a1`, `750686bd3`).

`git rebase origin/main` replayed all 17 commits onto `750686bd3`. Conflicts, all in the docs plane:

- **`COORDINATE.md` ×3** — one per story-worklog commit (backend, surfaces, e2e), each the same shape: main's new top row (the live pi-compact incident row) vs. our prepended claim row. Resolved by keeping BOTH, main's newer row on top — the final order is main's row, then our e2e/surfaces/backend rows, matching each row's claim order.
- **`CHANGELOG.md`** — auto-merged by git, but WRONG: the release train consumed `[Unreleased]` into `[0.44.39] - 2026-12-11`, and our four sections (e2e, surfaces, backend, #2258) landed INSIDE the released 0.44.39 section — the release would have claimed our unreleased feature. Restored the intended shape: a fresh `## [Unreleased]` header above our first section (the pre-rebase branch's own structure, verified against `4ca4991e1`).
- **`pi_rpc.go`** — the riskiest overlap (ours: the #2258 spawn-env leg +21; theirs: the #2273 metadata rework +27) — auto-merged CLEAN, and proven so by the e2e (below): both the header→env stamping and the delivery-key metadata leg behave on the same head.

## The time bomb this rebase exposed (fixed)

`api/internal/services/boardsubwake/boardsubwake_test.go` — `sampleRecord` hardcoded `CreatedAt: time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)`. Expiry derives from `CreatedAt` + the 24h `TTL`, so the "fresh" fixture record went stale the moment real time passed 2026-12-10 09:00Z — `TestExpireDue_TerminalizesLoudRecords` failed with `only the past-TTL record expired` (2 records expired, expected 1) on this head. Every prior green run predates the boundary; CI on the PR would have been red. The fixture's `CreatedAt` is now `time.Now().UTC().Truncate(time.Millisecond)` (the same shape the file's own line-88 record already used) — the "fresh" record stays inside the TTL window forever. The "old" record was already relative (`now-25h`); no assertion depended on the fixed date.

## Born-reds re-proven live on the rebased head (every mutation RED, then GREEN on restore)

- **E2E M2 — the naive at-least-once shape** (`boardWakeSendDedupKeys = false`, #2257's exact defect): `TestBoardSubWakeE2E/redelivered_wake_no-ops_at_the_admission` **FAILS `expected: 1, actual: 2`** — the session sees the duplicated wake the boundary key exists to prevent. Restored → the full e2e GREEN.
- **The #2258 seam, all four legs neutered** (`callerSessionDerived` never stamps; the `pi_rpc.go` env leg commented; the `boot_harness.go` mcp.json header leg commented — the pre-#2258 tree, semantically): all four pins RED with the incident's documented shapes — `TestPiSessionMesh_SendMessageDeliversWithPiReturnAddress` ("send_message must deliver from a pi session (was: 'no origin')"), `TestPiSessionMesh_SubscribeSessionArmsWatchEdgeAndWakeFires` ("subscribe must arm from a pi session (was: 'no caller identity')"), `TestPiChildCmd_CallerSessionEnv` (env pair absent), `TestPlatformMCPPentry_CallerSessionHeader` (header absent). Restored → all four GREEN (5.5s).
- **E2E M1 / the same seam through the real processes** (`callerSessionDerived` neutered only): `TestBoardSubWakeE2E/pi_session_subscribes_through_the_real_MCP_surface` **FAILS with the pre-seam refusal VERBATIM** — `"no caller identity: the platform could not inject your session ID — the workspace's opencode plugin is absent or outdated (degraded pod). Nothing was subscribed; report the missing plugin to the platform"` — the whole flow cascades red (no edge, no wake). Restored → the e2e GREEN.
- **Surfaces M1 — the identity resolution ahead of the wire** (`resolveSubscriptionCaller` neutered to the refusal): `TestSubscribeBoard_WireDisciplineAndEntityMapping` + `TestPiSessionMesh_SubscribeBoardArmsWatchEdge` RED. Restored → GREEN.
- **Surfaces M2 — the merged board section** (`boardSubscriptionRowsFor` returns empty): `TestListSubscriptions_BoardSectionMergesBothFamilies` + `TestListSubscriptions_BoardSectionWhenTargetNamed` RED. Restored → GREEN.
- **Surfaces M3 — the subtask guard** (the `parents[caller] != ""` refusal never fires): `TestSubscribeBoard_SubtaskCallerRefused` RED. Restored → GREEN.

## The gate battery on the final head

- `go build ./...` clean; `go vet ./...` + `go vet -tags=integration ./...` clean; `gofmt -l` empty; `go run ./cmd/repolint` — all checks passed.
- Postgres provisioned locally (zonky embedded PG16 binaries, `:5433`, `TEST_DATABASE_URL`), migrations applied by the harness.
- `go test -tags=integration -count=1 ./api/internal/app/` — **ok, 74.1s** (the full app suite INCLUDING the two-process e2e; every existing board-bus/liveness/matcher pin green). The e2e isolated: ok, 33.9s (the first post-rebase run carries the child's cold `go test -c` compile; the worklog's ~19s warm posture).
- `go test -count=1 ./api/internal/app/` (untagged) — ok, 52.9s.
- `go test -count=1 ./api/internal/handlers/` — ok, 98.1s (the full board REST family incl. the subscription contract pins).
- `go test -tags=integration -count=1 ./pkg/board/` — ok, 121.6s (the registry's integration pins); `./pkg/session/`, `./api/internal/services/boardsubwake/` (after the fixture fix), `./pkg/agent/...` — all ok.
- Agentd pin families (`TestSubscribeBoard|TestUnsubscribeBoard|TestListSubscriptions|TestMCPBoard|TestStrictBoardArgs|TestPiSessionMesh|TestPiBridge|TestBoardManagerTools`) — ok, 5.8s.
- SDK gates: `make openapi-validate` valid; `go test ./sdks/validate/...` ok (own module); `TestOpenAPIRouterContract` ok (spec↔router parity both directions); the TS ABI stub tree untouched (`git diff -- frontend/src/abi pkg/abi` empty — no proto change, the CI freshness gate clean by construction).

## The PR

ONE PR from `board-sub/landing` → `main`, the whole epic in one reviewable diff (17 commits, ~11.3k insertions): design 0076 + the #2258 seam + the backend + the surfaces + the e2e + the rebase reconciliations + this lane's fixes. Remediated with the automated reviewer to APPROVED (findings addressed in-PR, each with its verification). **Never self-merge — the operator merges.**

## Deviations / decisions worth review eyes

- **The CHANGELOG `[Unreleased]` restoration** — the rebase's auto-merge is the hazard here: git found a clean textual home for our sections INSIDE the just-released `[0.44.39]`, and no gate catches it (repolint passes either way). A release would have attributed the epic to a shipped version. Flagged here so the reviewer sees the structure is deliberate.
- **The fixture time-bomb fix rides the landing** — it is a test-only change to a file this stack introduced (never on main), so it lands in the PR rather than as a follow-up; the failure shape and the one-line fix are recorded above.
- **No COORDINATE/worklog renumber** — the `NNNN_` sentinels ride the PR (repolint assigns numbers at merge, the `chore(repolint)` train).
- The board story id for this lane is not recorded in the tree (the board tools were unreachable this session); the lane is identified by its branch, its epic, and the predecessor session it resumed.
