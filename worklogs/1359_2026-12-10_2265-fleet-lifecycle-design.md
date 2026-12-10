# Worklog: #2265 fleet lifecycle design — auto-archive, workspace admission, memory guard

**Date:** 2026-12-10
**Story:** tsk-crystal-nutmeg-thirsts (project fleet-lifecycle, epic "Fleet lifecycle management — #2265's three fixes")
**Branch:** `fleet/design` (worktree `/workspace/lls-fleet`, from origin/main @ 2aaaebb41)
**Status:** Complete — the design doc landed (design/0076), all three mechanisms as one architecture with the seams anchored to code; the implementation story's charter verified against those anchors
**Evidence gist:** https://paste.thekao.cloud/mike/afd78cf72e7546a381990d6adbfdeff1 (design 0076 + this worklog; branch `fleet/design` — minted at `e09c092fd`, amended to `1f25c7bbf` to splice this gist link into the worklog, docs-only diff)

---

## Objective

Read #2265 (the 94-process / 37 GB pi-child fleet on a 128 GB pod, the watchdog restart cycle) and design the three fixes as ONE coherent architecture: terminal auto-archive, workspace-level worker admission, and a memory-aware spawn guard — a design doc in `design/` with the seams identified and the interactions with the existing machinery (DRR, lease ladder, event emission) documented. The implementation story (`tsk-windy-balcony-generates`) patches from the design's findings.

## What was read (the design's evidence base)

The engine's whole claim/spawn/terminal path was walked end-to-end before a single ruling was made:

- **The claim/spawn path:** `eligibleProjectsSQL`/`candidateSQL`/`claimOnce` (`pkg/board/engine.go:31-48, 289-333`) — the per-project `worker_slots` predicate (default 2, `pkg/board/config.go:73`), the DRR predicates, the #1747 quiet gates (pressure / suspension / UserClaimCap 8 / GlobalClaimCap 64 at `engine.go:378-403`); `spawnAfter`/`spawnSync` (`engine.go:570-660`); the production spawner (`api/internal/app/board_spawner.go:244` — pod activation + agentd charter dispatch + the #1966 on-create retention prune).
- **The terminal path:** `moveStageTx`'s enumerated arms and the `nudge` post-commit carrier (`pkg/board/stage.go:116-419`), the verdict flow (`pkg/board/verdict.go:197-215`), the done-settle + deposed-reviewer aborts (`stage.go:536-556`, `review.go`), `failed`/rearm (`rearm.go`).
- **The drive:** the event-driven consumer + reconciler `dispatchDrive` (`api/internal/app/app.go:1888-1905`, `pkg/board/reconciler.go:1843-1920`).
- **The pressure machinery that already exists:** `ReportResourcePressure`/`ActivePressure` (TTL 2m, `pkg/board/pause.go:291-312`), `PressureSample` (`rows.go:634-645`), agentd's reporter (`cmd/workspace-agentd/board_pressure.go` — cgroup v2 fractions, hysteresis 0.90/0.80, 30 s push to `POST /automation/.../resource-pressure`), the sysmetrics source (`sysmetrics.go:17-56`), the separate US-44.5 monitor (`memory_pressure.go`, 0.85), the controller's MemoryPressure condition (condition-only, no restart).
- **The session lifecycle:** platform archive (`sessionindex.Service.SetArchived` — workspace-scoped; `workspace_service.SetSessionArchived` — the owner-checked user surface, "the agent itself is untouched"), the SSE `session.status` frame (`proxy_lifecycle.go:204-222`), the proxy's archived-send refusal (`proxy_archived.go`), pi process-per-session (`pkg/agent/pi/adapter.go:26`, `transport.go:48-56` attach-spawns-or-resumes), the per-session policy's `Release` + the graceful EOF-first ladder (`pi_policy.go:472-484`, `pi_rpc.go:569`), opencode's single-server model.
- **The terminal-entity auto-unsubscribe (0071):** `session_notifier.go:1490-1536` — the archived-set pull marks ids gone; the notifier prunes subscription rows lazily. Zero changes needed — the design's M1 feeds it.
- **The #1966 retainer** (`board_worker_retention.go`): cap 50, hard-delete, grace 1h, refuses `Archived` rows — demoted to last-resort belt.

## The design (design/0076_2026-12-10_fleet-lifecycle.md)

One control loop over one quantity — the live worker fleet of one workspace pod:

1. **M1 auto-archive** bounds the *accumulated* set. Trigger: the stage-write's post-commit `nudge` carrier (`archives` arm — MoveStage and the verdict path both ride it) + a new RC6 reconciler phase as the idempotent backstop. NOT the event emission (a projection, never a mutation carrier) and NOT agentd (no board authority). Selection: `assignee_session`/`implementer_session`/deposed reviewers, gated by a **live-claim census** (one EXISTS over `tasks`) — the "same session worked multiple stories" case archives at its LAST story's close by construction. Verb: the workspace-scoped `sessionindex.SetArchived` + `PublishSessionArchived` + a `session_archive` audit event (deterministic engine id). **The incident-exposing finding: the platform archive marker alone does not stop a live pi child** ("the agent itself is untouched") — the design adds a `Release` verb on the agent-runtime seam → the pi bridge's `policy.Release` (EOF-first ladder, turn-safe), no-op on opencode. Subscriptions' auto-unsubscribe consumes with zero changes.
2. **M2 workspace admission** bounds the *concurrent* set. A count predicate in `eligibleProjectsSQL` (claimed rows in `in_progress`+`in_review` across the workspace's projects — reviewers counted; a minted claim counts from the mint, bounding the spawn storm) replacing the per-project hard cap; `worker_slots` becomes the ORDER BY's preference tier (soft). DRR composes orthogonally: at-cap no claims mint so no deficit advances — fairness preserved over time. Default **8**, justified four ways (UserClaimCap's same 8 — the fleet-side twin; the incident's own 4×2 arithmetic; memory math against the 64 GiB default workspace cap at ~1-2 GiB working sets; the 8-concurrent-turn contention envelope).
3. **M3 memory guard** makes admission resource-aware. The reporter-computed `SpawnDefer` verdict in the existing `PressureSample` (cgroup v2 `memory.current`/`memory.max`, meminfo fallback — the pod's truth, not agentd's RSS); threshold **headroom floor = min(15% × limit, 8 GiB)** with hysteresis (the 8 GiB is the issue's number; the 15% scaling keeps small pods from total starvation — an 8 Gi floor on a 2 Gi pod is a brick, not a breaker); behavior **pre-mint quiet no-mint at every claim-mint site** (row stays backlog, attempts never burn, the drive's 30 s sweep + event pokes are the retry) — a deferral is NEVER a rejection, and every deferral is Warn-logged + surfaced as `waiting_on: memory_guard` (the charter's "silent deferral is a bug").

§6 is the interaction table (DRR, lease ladder, event emission, spawn machinery, retention, #2124, suspension, watchdog, subscriptions, bulk ops); §7 failure modes with the safe directions (every memory-path failure lapses OPEN — silence heals); §8 the born-red pins the implementation story demands; §10 the charter→anchor mapping.

## Charter verification (the story's acceptance criteria vs the code)

- "The board's stage-write already emits events — the archive rides the same seam" → the `nudge` post-commit carrier at `stage.go:399-437` is that seam, and `eventWriter` (`events.go:23-114`) is the audit surface the `session_archive` event rides. Verified both paths (MoveStage `stage.go:48-105`, verdict `verdict.go:197-215`) fire `pendingNudge.fire` post-commit.
- "the story stays in backlog; the engine retries" → verified the only structurally-honest defer point is pre-mint: `claimOnce`'s quiet-gate class (`engine.go:85-97`) returns no-grant without touching the row, and the drive re-scans every sweep (`reconciler.go:1843+`) + pokes on `→done` (`stage.go:89-91`). Post-mint, an unspawned claim burns an attempt through the ladder — that is the rejection-in-disguise the design rules out.
- "Per-project worker_slots becomes a per-project priority (not a hard cap)" → verified the predicate's two possible homes (WHERE vs ORDER BY in `eligibleProjectsSQL`) and that DRR's min-vft ordering and FIFO claim order (#1747's "one place" ruling in `candidateSQL`) are untouched by the move.
- "born-red pins for each" → §8 defines one pin per mechanism, each against an anchor the walk verified.

## What did NOT land (deliberately)

- No code changes: this is the design story; `tsk-windy-balcony-generates` implements. The Affects list in the doc names the exact files the implementation touches.
- No new transport/endpoint/loop for the guard: the sample field + the existing 30 s push + the existing 2 m TTL carry it.
- No archive on `pending_input`/typed waits (not terminal), no user-session archive (census keys on board-written identity columns only), no CPU/disk admission dimensions (v1: memory — the incident's dimension).

## Files

- `design/0076_2026-12-10_fleet-lifecycle.md` — the design (new, 349 lines).

## Verification

- Every `file.go:line` citation in the doc was audited against the tree at 2aaaebb41 (the drift-prone ones fixed: the failed arm is `stage.go:361-378`, the persona mint `stage.go:216-241`, the claim mint `engine.go:289-333`, the cap comments `board.go:185-191`).
- No builds/tests: docs-only diff (`git diff --stat` = 1 file). `gofmt`/`vet` N/A.

---

## Addendum (attempt 2): the review-death reclaim — 2026-12-10 01:38Z

**What happened:** the first review round died mid-flight. The reviewer dispatch (a fresh persona claim on the in_review row, spawned 00:51:16, degraded persona-less — the A8 one-shot fallback, the charter's implementer-style trailer) conducted the full review — all five criteria verified, 40+ anchors spot-checked, zero drift — and its session **died at 00:59:07 while composing the final verdict report**, before any board write. The claim lapse was detected at 01:36:18 (failure ledger +1, the row's only failure entry — a session death, not a work failure), and the board re-dispatched the review claim to a fresh session (this one, `ember-toybox-dines`, holding token `c82fa4a5`).

**The reclaim re-verification (this session, 01:38–01:43Z):** every load-bearing claim re-checked independently, not inherited from the dead reviewer's transcript:

- The deliverable: `design/0076` read in full at `1f25c7bbf` — all three mechanisms as one loop (M1 accumulated-set bound, M2 concurrent-set bound, M3 resource-aware admission), §6 interaction table (DRR, lease ladder, event emission, spawn machinery, retention, #2124, suspension, watchdog, subscriptions, bulk), §7 failure modes, §8 born-red pins, §10 charter→anchor mapping, §12 settled open questions.
- The gist: HTTP 200, 163 KB — the full design doc + this worklog.
- The implementation story charter (`tsk-windy-balcony-generates`, stage backlog, blocked on this story): its eight charter sentences map onto §10's anchor rows one-for-one (verified against the board's live charter text, 01:41Z).
- Fresh anchor spot-checks (~25, the load-bearing set): the `nudge` post-commit carrier and the failed arm's identity clearing (`stage.go:361-419`), the verdict path's post-commit fire + `pokeDrive` (`verdict.go:197-215`), `SetArchived` (`sessionindex/service.go:334-338`), `PublishSessionArchived` (`proxy_lifecycle.go:204-222`), `rejectIfArchived` (`proxy_archived.go:56-82`), the notifier prune (`session_notifier.go:1490-1493`), the retainer's Archived refusal (`board_worker_retention.go:105-110`), the pi `Release` ladder (`pi_policy.go:472-486`), `eligibleProjectsSQL`'s per-project slot predicate (`engine.go:31-48`), `DefaultBoardWorkerSlots`/`UserClaimCap`/`GlobalClaimCap` (`config.go:73`, `board.go:185-238`), `ConcurrencyCounts` (`pause.go:333-346`), the pressure gate + quiet no-grant class (`engine.go:85-97`, `388-396`), `ActivePressure`/TTL (`pause.go:291-312`), `PressureSample` (`rows.go:634-645`), the reporter's cgroup-v2 source + 0.90/0.80 hysteresis (`sysmetrics.go:17-40`, `board_pressure.go:23-38`), the drive scan (`reconciler.go:1843-1862`), the pressure endpoint (`router.go:1419`), `maxWorkspaceMemoryMi: 65536` (`helm/values.yaml:1371`). **Zero drift.**

**The verdict:** criteria 0–4 marked met on the live claim; APPROVE recorded with the gist as the evidence URL — the review the first round died holding, re-derived rather than assumed.
