# Worklog: Board-subscriptions LANDING — the stranded stack rebased onto moved main, born-reds re-proven, ONE PR

**Date:** 2026-12-11
**Task:** the epic's landing lane (epic "Board-level subscriptions", project `prj-inky-nickel-cheers`) — the resumption of the stalled landing worker (session `pitchy-lumber-types`, aborted mid-turn 2026-12-11 05:43 while running the e2e on the freshly rebased head)
**Branch:** `board-sub/landing` (the whole stack: `board-sub/identity-seam` → `board-sub/backend` → `board-sub/mcp` (+ the design commit) → `board-sub/e2e` → the rebase reconciliation, 17 commits, worktree `/workspace/lls-board-sub`)
**Status:** Complete — the stack rebased onto current `origin/main` (v0.44.39 era), every born-red re-proven RED→GREEN live on the rebased head, the full gate battery green, ONE PR opened (#2283). The automated review's rounds 0–1 are remediated (APPROVED carried on two successive heads); the CI-stability round (the first CI exposure of the stacked branches' test suites — they had never run in CI) hardened the three latent races; the verdict on the final head is the merge gate — the operator merges on APPROVED.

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

ONE PR from `board-sub/landing` → `main`, the whole epic in one reviewable diff: design 0076 + the #2258 seam + the backend + the surfaces + the e2e + the rebase reconciliations + this lane's fixes. **Never self-merge — the operator merges on the reviewer's APPROVED.**

## Review round 0 (CHANGES_REQUESTED, 2026-12-11) — remediated on the branch

The automated review's four findings, each addressed with its pin:

- **correctness — the dedupe ledger admitted the key before the forward** (`pi_bridge.go`): a first delivery failing at attach/forward (the child-restart 502 class) poisoned the key for the TTL; the worker's legitimate retry was answered with the synthetic `handled` envelope and the record acked `delivered` with zero wakes landed — the LOST-wake anti-pattern #2257 exists to prevent. Fix: the admit is provisional — **an attach/forward failure un-admits** (`unadmit` on the ledger; a forward that succeeded keeps the key — the at-most-once-per-key contract). Pin: `TestPiBridgeDedupe_RetryAfterAttachFailure` (first POST 502, the retry re-admits and reaches the child, a post-success re-POST still no-ops).
- **robustness — the derived-flip latch was a non-atomic read-modify-write** (matcher.go): two replicas draining near-simultaneous triggers for one drained epic both observed the false latch and minted two distinct flip ids — two wakes for one drain. Fix: **`CASEpic` — one atomic Lua compare-and-set** (the read-compare-write executes as one Redis operation; exactly one caller wins a false→true transition; the loser's trigger mints nothing; the absent-latch leg initializes, no fire). Pin: `TestFlipLatch_CASFireOnceAcrossRacers` (two racers, exactly one win; the re-observation wins nothing; the completed flip is its own transition with the prior status as the honest from).
- **robustness — the subscriber cap was count-then-insert TOCTOU** (subscriptions.go): two concurrent final-slot admissions both read 31 and both inserted. Fix: **the admission (cap + upsert) under a per-entity advisory xact lock in one transaction** (the `replaceBoardConfigDefaults` discipline; the cap sees every committed predecessor; the existing-subscriber upsert never refuses). Pin: `TestSubscriptions_CapConcurrentAdmissions` (cap+8 distinct concurrent subscribers — exactly the cap's worth commit, the overflows are the loud guard, the count never overshoots).
- **docs-truth — this worklog claimed an approval that did not exist** (round 0 opened with zero reviews): the Status and PR paragraphs and the COORDINATE row claimed "driven to review APPROVED" before any review ran. Reworded to the actual state (this section is the record; the verdict lives in the PR thread).

Folded into the same round: the golangci-lint findings on the branch head (ST1021 the FlipEntity comment form; QF1001 the hex-guard De Morgan; the unused `lg` field and the dead `boardSubFlipTriggerActions` draft map — removed), and the `DrainedFiresOnceOnFlip` test race the battery exposed (a trivially-satisfied `recordCount==0` ordered a state mutation before the drainer read it — fixed with the `flipReads` observation counter, deterministic and 6× faster than the sleeps it replaced).

## Deviations / decisions worth review eyes

- **The CHANGELOG `[Unreleased]` restoration** — the rebase's auto-merge is the hazard here: git found a clean textual home for our sections INSIDE the just-released `[0.44.39]`, and no gate catches it (repolint passes either way). A release would have attributed the epic to a shipped version. Flagged here so the reviewer sees the structure is deliberate.
- **The fixture time-bomb fix rides the landing** — it is a test-only change to a file this stack introduced (never on main), so it lands in the PR rather than as a follow-up; the failure shape and the one-line fix are recorded above.
- **No COORDINATE/worklog renumber** — the `NNNN_` sentinels ride the PR (repolint assigns numbers at merge, the `chore(repolint)` train).
- The board story id for this lane is not recorded in the tree (the board tools were unreachable this session); the lane is identified by its branch, its epic, and the predecessor session it resumed.

## Review round 1 (CHANGES_REQUESTED, 2026-12-11) — remediated on the branch

Round 1 re-traced and verified every round-0 fix, then gated on one residual robustness gap in the same subsystem plus two advisory style items:

- **robustness — the lost-wake window on the double-attempt path**: design §7 sanctions multi-replica double-attempts, and the worker's delivery arm had no cross-replica lease — the loser's POST was refused at the admission (the synthetic `handled` envelope, mapped to SUCCESS end-to-end) and acked the record `delivered` while the winner was still mid-forward; if that forward then failed (the child-restart 502 class), the record was terminal and the wake was silently lost with a delivered ack. Fix: the outbox gained a **cross-replica attempt lease** (`ClaimAttempt`/`ReleaseAttempt` — `SET NX EX`, dash-prefixed `boardsubwake-lease:` outside the outbox's scan family, the flip-latch key's discipline): one replica's worker owns a record's POST while the lease holds; every booked outcome releases immediately (the backoff window governs the retry); a crashed holder's lease lapses with the TTL (the delivery budget + slack). Pin (born-red, mutation-verified): `TestBoardWakeWorker_AttemptLeaseSerializesReplicas` — the neutered lease lets B's no-op POST land and ack the record early while A parks mid-forward (RED); restored, B never posts, A's failure books and releases, B's retry delivers EXACTLY ONE wake (GREEN).
- **style — the CHANGELOG's round-0 entry floated without a version parent** (my insertion landed it above `[0.44.39]`): the whole `[Unreleased]` section is hoisted to the top of the file (its pre-rebase position) with the round entries inside — the release train cuts notes from `[Unreleased]`, an orphan would have vanished from them.
- **style — `SetEpic` was dead production code** after the CAS migration (tests seeded with it): removed; the one seeding test uses `InitEpicIfAbsent` (equivalent — the latch was absent).

Verification on the round-1 head: build/vet (both tag sets)/gofmt/repolint clean; the full app suite tagged incl. the two-process e2e **ok 71.8s**; the boardsubwake suite ok; the worker/matcher/flip families 6× green.

## The CI-stability round (post-approval; the stacked branches' first CI exposure)

This PR is the first CI run of every test the stacked lanes wrote — the lanes landed as branches with no PRs of their own. Three latent races surfaced (all CI-runner-timing, none reproducible on the local warm cache at first):

- **`DuplicateEventNoSecondWake`** (both subtests): the test resets the record to its pre-ack pending shape and re-passes IMMEDIATELY after observing the first send land — but the delivery goroutine clears its in-flight mark (and, post-round-1, releases its attempt lease) AFTER the send: a single immediate pass hits that window, skips, and the retry never POSTs (red on CI's coverage runner: `expected: 2, actual: 1` and the born-red control's timeout). Fix: the second pass loops inside the Eventually (a pass that finds the record claimed elsewhere defers to the next tick — the deterministic ordering).
- **`DrainedFiresOnceOnFlip`** (the re-drain leg): the flip-read counter observes the evaluation's START; the re-arm CAS commits after it — a state mutation racing that window lets the next evaluation see the stale `true` latch and skip its own win (1-in-~12 locally, `Condition never satisfied` on the re-drain). Fix: the leg waits for the RE-ARMED latch itself (`drained: false` visible) before flipping the state; 100/100 stress-green.
- **`ReAdmissionNoOps`** (agentd): the fake-pi child outlives the assertions and keeps writing transcript entries into the fixture dir — `t.TempDir`'s RemoveAll races it on the slow runner (`directory not empty`). Fix: `t.Cleanup(sup.policy.Shutdown)` stops the child before the cleanup.

All three are test-only changes; no production code moved in this round. Full untagged app suite 6× green post-fix (52–53s each), the drained pin 100/100, the dedupe family 3×, the tagged app suite incl. the e2e ok 72.1s, the agentd families ok 5.6s, repolint green.
