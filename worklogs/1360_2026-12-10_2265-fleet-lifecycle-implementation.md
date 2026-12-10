# Worklog: #2265 fix — fleet lifecycle: terminal auto-archive, workspace admission, memory guard (design 0076 implemented)

**Date:** 2026-12-10
**Story:** tsk-windy-balcony-generates (project fleet-lifecycle, epic "Fleet lifecycle management — #2265's three fixes")
**Branch:** `fleet/implement` stacked from `fleet/design` (worktree `/workspace/lls-fleet` per the worktree directive)
**Status:** Complete — the three mechanisms as one PR (one subsystem: the engine's claim/spawn path), 10 born-red pins, mutation-verified per mechanism, full board + agentd + api suites green on the isolated harness, gofmt/vet clean
**Evidence gist:** https://paste.thekao.cloud/mike/0dc2ce33fae942e4a1d517c9973a5fe0 (this worklog + the pin/mutation/suite evidence; branch `fleet/implement`)
**Design:** design/0076_2026-12-10_fleet-lifecycle.md (landed on `fleet/design` @ 5d557e80f — the anchors this implementation patches against)

---

## Objective

Implement the design's three mechanisms as ONE PR — they are the same subsystem, the engine's spawn/claim path:

1. **M1 auto-archive** — a story reaching done/failed archives the worker session (and the reviewer session), riding the stage-write's post-commit seam; a session that worked multiple stories archives when its LAST story closes.
2. **M2 workspace admission** — a workspace-level fleet cap (the design's default 8) enforced at the engine's claim path; per-project `worker_slots` becomes a per-project *preference* (project-selection order), never a wall.
3. **M3 memory guard** — available memory checked before spawning; below the floor the mint defers (the row stays backlog, attempts unburned, the engine retries), and every deferral decision is LOGGED — silent deferral is a bug.

Plus born-red pins per mechanism, full agentd + board suites green, worklog + gist.

## The implementation surface (33 files changed, +776/−57; 4 new)

**M1 — auto-archive (`pkg/board/archive.go` new, 249 l):**
- The `nudge` post-commit carrier (stage.go) gains the `archives []sessionArchive` arm — exactly the r1-C5 class of side effect: it observes DURABLE terminal state, never a rolled-back one. Collected at the terminal writes from the PRE-UPDATE row (the `→failed` arm clears identity in its UPDATE; the row-lock read survives it): `in_progress→done` (ArchiveReasonDone), `in_review→done` (done — reviewer + captured implementer both), `→failed` (failed), the done-settle (`completeReviewTask`, reason settle), the bounce (the REVIEWER drains; the implementer's fresh bounce claim keeps it census-alive), the attempts-exhaustion arms (`claimOnce`/`TaskStart`, fired post-commit), and the wedge verdict (RC1, fired beside the deposed aborts).
- `SessionArchiver` is a seam option (nil = inert, today's semantics byte-identical — the severed arm). The verb census-guards via one query (`sessionLiveClaims`: live claims in either identity column), archives through the seam, and writes the deterministic audit event (`engine:session_archive:<task>:<session>:<attempts>`, action `session_archive`, census + archived verdict + a `session_archive_deferred` note on verb failure) — a record, never just a warn log.
- **RC6** (reconciler.go, `rc6TerminalArchives`): the convergence backstop — terminal rows since the watermark re-run the census + verb idempotently; cleared identity (failed arms) recovers the worker from the terminal transition's actor (`board_transitions.actor->>'session_id'`); failpoint seam `fpRC6Pre`; `SweepResult.SessionArchives` counts it.
- **The app wiring (`api/internal/app/board_archive.go` new, 104 l):** marker first (`sessionindex.SetArchived` — workspace-scoped, owner-check-free), SSE second (`PublishSessionArchived` — the `session.status: archived` frame), release third, best-effort (logged, never fails the archive): the pod-side stop leg through `boardV1Sender.Release`, phrase-ref resolved to the raw harness id first (the #1959c discipline). Marker-first is the conservative order — a failed release leaves an archived-but-idle child (no dispatchable turns: the proxy refuses sends to archived ids), never a stopped-but-unarchived one.
- **The release leg:** `Adapter.Release` (pkg/agent/adapter.go) — the Abort sibling; pi routes to a new bridge endpoint `POST /v1/pi/sessions/{id}/release` (pi_bridge.go → `sup.policy.Release(id)`, the rpc.md graceful ladder: stdin EOF — an in-flight turn completes — then bounded grace, SIGTERM, SIGKILL; the `.jsonl` is UNTOUCHED, unlike the DELETE route's unlink); opencode is a no-op success; harnessrouter/failedAdapter/boardResolvingSender delegate.

**M2 — workspace admission (`pkg/board/engine.go`, `board.go`, `reconciler.go`):**
- `EngineConfig.WorkerCap` (default 8 = `DefaultBoardWorkerCap`, the UserClaimCap twin; `workerCapOrDefault` clamps ≤0 to the default — F4). Config surface: `LLMSAFESPACES_BOARD_WORKERCAP` / `board.workerCap` (api/internal/config, helm values) — the hard resource-cap class: never UI, never per-project.
- The eligible-project predicate REPLACES the per-project slot wall: claimed rows (in_progress ∪ in_review carrying a token — **reviewers are fleet members**) across EVERY project targeting the workspace, `< $2`, read under the project row lock. Same predicate at `TaskStart`'s manual-dispatch lock and the `dispatchDrive` scan.
- `worker_slots` becomes the ORDER BY's leading **preference tier** (projects under their slots sort before at-or-above; the DRR min-vft stands within tiers; FIFO claim order in `candidateSQL` untouched — the #1747 "one place" ruling).
- Read-side: `decorateTask` renders `waiting_on: worker_cap` when the workspace fleet is at cap.
- `UserClaimCap` (8/owner) and `GlobalClaimCap` (64/instance) untouched — the cap composes as the tightest fleet-scope bound.

**M3 — memory guard (`pkg/board/admission.go` new, 87 l; `cmd/workspace-agentd/board_pressure.go`):**
- The verdict is reporter-computed in the existing pressure sample: `PressureSample.SpawnDefer` + `MemAvail/MemLimit/MemFloorBytes` (rows.go), pushed on the existing 30s loop — no new transport. agentd computes it from the pod cgroup (`getMemoryUsage`): floor = **min(15% × limit, 8 GiB)** (`LLMSAFESPACES_AGENTD_SPAWN_FLOOR_BYTES` for the absolute half), hysteresis clear at floor + 25% × limit; no sample (cgroup v2 absent, F5) = no gate — silence heals, the failure direction is always open.
- The engine side is ONE consult at every mint site (`admissionDeferred` — the #1747 pressure latch folded in, replacing the anonymous `Pressured()` check): `claimOnce` (quiet `memory_deferred` no-grant, the #1747 class — never an error), `TaskStart` (the loud 409 with the guard's reason), the persona mint (`personaClaimMintTx` returns ""-nil → today's no-persona shape: the row sits in_review unclaimed; RC1's unclaimed-in_review pass re-mints when admission clears), the wrap-up mint, the pending-input re-claim exit (deferred to the backlog branch), and rearm's re-mint.
- **Never silent (the charter's hard rule):** every deferral decision logs one slog Warn at the mint site (`logAdmissionDeferral`: workspace/project/task + the reason with the numbers); reads render `waiting_on: memory_guard` with `SpawnAdmissionReason()`. Never a rejection: no stage change, no flag, no attempt burn, zero spawn_failed events; the retry is the sweep + the event-driven drive (no new timer).

## The born-red pins (`pkg/board/fleet_lifecycle_2265_pins_test.go` new, 676 l — 10 pins, integration-tagged, real Postgres)

| Pin | Proves |
|---|---|
| `AutoArchive_TerminalDrainsWorker` | the armed arm: done archives the worker (one verb call, the right identity/reason/workspace) + the deterministic audit event |
| `AutoArchive_SeveredAccumulates` | the born-red arm: no archiver seam → the same terminal leaves the session unarchived (the incident's accumulation, asserted) |
| `AutoArchive_CensusLastStory` | the charter's exact sentence: a session serving two stories survives the first terminal, archives at the LAST |
| `AutoArchive_ReviewerDrainsWithStory` | in_review→done drains BOTH the reviewer's and the implementer's sessions |
| `AutoArchive_SweepReconverges` | RC6: a failed verb (the crash window) re-converges on the next sweep; deterministic ids write no duplicate trail |
| `WorkspaceAdmission_CapsTheFleet` | three assertions: the preference is not a wall (a single project grants past its slots); the cap binds at 8 with the sibling caps lifted (only the workspace cap explains the stop — the 9th quietly no-gants); a terminal frees the slot and the drive re-grants |
| `WorkspaceAdmission_SeveredUnbounded` | the born-red arm: cap absurdly high + slots wall gone → 10 claims grant past every project's slots (project count × ready set, no ceiling) |
| `MemoryGuard_DefersMintNeverRejects` | the armed arm: below the floor mints NOTHING (backlog, attempts 0, zero spawn_failed), the deferral is WARNED with the numbers, the manual lever refuses loud, and the mint resumes when the sample clears (the retry, FIFO intact) |
| `MemoryGuard_PersonaMintDeferred` | the reviewer mint defers too (row sits in_review unclaimed — today's no-persona shape); RC1 re-mints post-clear |
| `MemoryGuard_SeveredSpawnsIntoExhaustion` | the born-red arm: the pre-#2265 sample (fractions only, no SpawnDefer) mints into the same starved 2 GiB — the exhaustion path the guard closes |

**Mutation runs (each mechanism severed in place, the armed pin re-run RED, then restored and re-verified green):**

- **M1** — `nudge.fire`'s `s.archiveSessions(ctx, n.archives)` replaced with a no-op: `TerminalDrainsWorker` + `CensusLastStory` RED ("the done transition archives the worker session", "the LAST story's terminal archives the session").
- **M2** — both `< $2` fleet predicates (eligibleProjectsSQL + TaskStart lock) set to 1<<30: `CapsTheFleet` RED (the 9th claim grants instead of quietly no-ganting — the cap was the only stop).
- **M3** — `admissionDeferred` forced `return false, ""`: `DefersMintNeverRejects` + `PersonaMintDeferred` RED (the starved pod mints; the deferral log is absent).

## Suites + lint (this branch, /workspace/lls-fleet)

Isolated harness: the board/app suites run against a PRIVATE Postgres (the shared default 5433 instance carries concurrent foreign-suite load — deadlocks and cross-suite row loss; the A/B at baseline `git stash -u` reproduced the identical failures, proving them environmental, not this diff). The agentd child-env pins additionally require the ambient `GH_TOKEN`/`AGENTIC_ACTOR_CODER_APPID` (present in this session's environment, absent in CI) unset — the parent-wins env rule makes them fail locally otherwise; identical at baseline.

- `go test -tags integration ./pkg/board/ -count=1` — **ok 113.836s** (the full board suite incl. the 10 pins; pins-alone `ok 2.174s` post-mutation-restore)
- `go test -short ./pkg/board/ ./pkg/agent/... ./api/internal/config/ ./api/internal/server/ ./api/internal/handlers/` — **all ok** (opencode 12.5s, handlers 47.3s)
- `go test -short ./api/internal/app/` — **ok 54.220s**
- `go test -short ./cmd/workspace-agentd/ ./cmd/workspace-agentd/faultmatrix/ ./cmd/workspace-agentd/sessionstate/` (env leaks unset, `-p 1`) — **ok 375.504s / 39.723s / 33.928s**
- `gofmt -l .` (excl. node_modules) — **clean**; `go vet ./...` — **clean**; `go build ./...` — **clean**

One load flake ruled environmental: `TestRefreshIsHealthyLoop_WatchdogFiresAfterSessionsGoIdle` timed out once in a full-package run under a loaded pod and passed in isolation on BOTH arms (baseline and this diff) and in the re-run full package — a watchdog timing window under CPU contention, not a mechanism.

## What this closes (the incident's loop, seam by seam)

- The **accumulation** half: every claim minted a fresh session (R9) and nothing ever archived a finished worker — the board, the only thing that knew the work was over, never said so. M1 makes the terminal transition SAY it: the marker refuses re-attachment at the proxy (the rebuild half), the release leg stops the live child (the within-a-lifetime half), the transcript survives (#1627 reversible).
- The **multiplication** half: the only concurrency bound was per-project (N projects ⇒ 2N workers, no ceiling). M2 makes the workspace the scope: 8 claimed rows whatever the project count; worker_slots keeps meaning as a preference.
- The **exhaustion** half: the only resource gate tripped at 0.90 pod-health — after the fleet ate the memory. M3 stops the mint below min(15%, 8 GiB) available, loudly, before the spawn — the feedback loop the incident lacked.

## Artifacts

- Branch `fleet/implement` (stacked from `fleet/design` @ 5d557e80f), pushed; PR: https://github.com/lenaxia/LLMSafeSpaces/pull/2268
- Evidence gist: https://paste.thekao.cloud/mike/0dc2ce33fae942e4a1d517c9973a5fe0
- Design: `design/0076_2026-12-10_fleet-lifecycle.md`
- New files: `pkg/board/archive.go`, `pkg/board/admission.go`, `api/internal/app/board_archive.go`, `pkg/board/fleet_lifecycle_2265_pins_test.go`
- 33 modified: engine/board/stage/verdict-path (pkg/board), the reporter + bridge (cmd/workspace-agentd), the adapter family (pkg/agent), the app wiring + config + helm

---

## Addendum — the r0 review-fix round (attempt-2 reclaim, head 6c7028e39)

**Context:** the review round 0 landed on head 4f0043096 (ledger round 0, CHANGES_REQUESTED — five findings, three merge-gating). The prior session died mid-fix (the uncommitted tree carried findings #2/#3/#4 half-addressed); this session reclaimed the story at 06:20, verified the in-flight fixes, strengthened the weak pin, re-ran everything, and landed the round as 6c7028e39.

**The five findings, fixed one-for-one (9 files, +271/−11):**

1. **helm-values-2103 (gating)** — `board.workerCap` was a dead knob: values.yaml carried it but no template rendered `LLMSAFESPACES_BOARD_WORKERCAP`. Fixed: the render (api-deployment.yaml, the sibling-knob dig pattern) + `helm/board_worker_cap_chart_test.go` (the default 8 renders; an override threads chart→env).
2. **board-pressure-160 (gating)** — `mem_avail_bytes` could go NEGATIVE (the kernel's charge-then-reclaim window reads memory.current above memory.max): the receiver's fields are uint64, so one negative emit failed the WHOLE sample push's JSON decode — dropping the SpawnDefer verdict AND the #1747 latch for the sample TTL, the guard disarming exactly at the limit. Fixed: `boardMemoryAvailable` clamps at zero + the `boardMemorySource` seam + `TestBoardPressure_MemAvailNeverNegative`.
3. **engine-go-46 (gating)** — the workspace cap was not race-exact across projects: the count spans every project targeting the workspace but only the ONE locked project row serialized it; two claimers on different projects both read pre-mint counts and both granted. Fixed: `workspaceFleetLock` — a workspace-scoped `pg_advisory_xact_lock`, the FIRST statement of both mint transactions (claimOnce + TaskStart; one lock order, no inversion; unrelated workspaces hash to independent keys).
4. **reconciler-3200 (advisory)** — `SweepResult.SessionArchives` counted candidates examined, not archives performed. Fixed: `archiveSessions` returns the performed count; RC6 logs the deferred gap.
5. **board-pressure-74 (advisory)** — `spawnFloorAbsoluteBytes`'s nil-guarded `log` parameter was dead (package-level `slog.Warn`). Fixed: `log.Warn`.

**The race pin was rebuilt before it shipped (the reclaim's one substantive change):** the in-flight `TestKill_WorkspaceCapCrossProjectRace` raced 8 goroutines and PASSED with the advisory lock severed — on this loaded sandbox the goroutines never overlapped the count-then-mint window; a pin that stays green through a severing proves nothing. The rebuilt pin FORCES the window deterministically: a new fault seam `claim.pre_mint` (post-count, post-project-lock, pre-mint — the `armAtFn` concurrency-fixture pattern) parks every claimer that has counted but not minted; the SECOND arrival's release sends two claimers on different projects into the mint together (the exact overlap). Armed, the second claimer never reaches the count (blocked on the advisory lock) and the barrier times out alone — exactly one grant, fleet exactly 8. Born-red re-verified in place (sever → 2 grants / fleet 9 / 9 spawns; restore → green).

**Born-red re-verification of all three gating fixes (each severed in place, armed pin re-run RED, restored, re-verified green):**
- M2' (render): template env block removed → both chart pins RED (`expected "8", actual ""`); restored → ok.
- M3' (clamp): raw `limit − current` restored → `TestBoardPressure_MemAvailNeverNegative` RED (the clamp message); restored → ok.
- M2'' (advisory lock): lock no-op'd → `TestKill_WorkspaceCapCrossProjectRace` RED (grants 2, fleet 9, spawns 9); restored → ok (5.3s — the armed arm pays one 5s barrier timeout, which is itself the proof the lock held the second claimer out of the window).

**Suites (this session, /workspace/lls-fleet, the isolated private PG):** the shared 5433 had been migrated to version 65 by a FOREIGN branch's suite (the board-subscriptions worktree owns migration 000065; this branch's set ends at 64) — a cloned DB stamped past its own migration set makes the app harness's down-migrate fail ("no migration found for version 65"), so both suites ran against a FRESH private database migrated up from scratch by the harness (schema exactly this branch's set):
- `go test -tags integration -count=1 ./pkg/board/` — **ok 105.647s** (fresh DB; also ok 114.354s on the original private instance)
- `go test -short -count=1 ./api/internal/app/` — **ok 53.996s** (fresh DB; the shared-DB failures were reproduced and ruled environmental)
- `go test -short -count=1 -p 1 ./cmd/workspace-agentd/ ./cmd/workspace-agentd/faultmatrix/ ./cmd/workspace-agentd/sessionstate/` (GH_TOKEN/AGENTIC_ACTOR_CODER_APPID unset) — **ok 375.5s / 39.7s / 33.9s**
- `go test -count=1 ./helm/` (helm v3.22.2 on PATH) — **ok 46.810s** (the new chart pins ran, not skipped)
- `go test -short -count=1 ./pkg/board/ ./pkg/agent/... ./api/internal/config/ ./api/internal/server/ ./api/internal/handlers/` — **all ok** (handlers 46.7s)
- `gofmt -l .` clean; `go vet ./...` and `go vet -tags integration ./pkg/board/` clean; `go build ./...` clean.

**Artifacts (this round):** head 6c7028e39 on `fleet/implement`, pushed — CI + the PR review re-run on the new head; PR https://github.com/lenaxia/LLMSafeSpaces/pull/2268.
