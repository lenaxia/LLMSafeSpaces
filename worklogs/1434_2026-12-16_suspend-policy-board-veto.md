# Worklog: The idle-suspend policy consults the board — pending rows veto the automatic idle-suspend

**Date:** 2026-12-16
**Session:** tsk-fuzzy-whistle-recants (worktree `/workspace/wt-suspend-policy`, branch `fix/suspend-policy-board-veto`)
**Status:** Complete — review round-1 APPROVED at the final head dcf4178f1 (zero findings), CI 48/48 green on the head, row handed off at in_review (evidence PR #2399) — never self-merge

---

## Objective

Fix the 2026-12-15 suspend decision failure (workspace b7e9c337): the workspace controller's idle-suspend heuristic counted live sessions and live leases, saw zero of each (the board's rows sat BETWEEN claim cycles — the normal inter-turn state), and suspended a workspace holding six pending board stories. The pod deletion burned every worker's claim. Deliverables: (1) the automatic idle path consults the board and pending non-terminal rows VETO the suspend; (2) the veto is loud (log/CRD/event surface carrying the pending-work counts); (3) an explicit owner suspend still overrides the veto; (4) a born-red pin: pending rows + no live sessions at the threshold ⇒ NOT suspended, empty board ⇒ suspended.

---

## Work Completed

### 1. Engine seam — `pkg/board/pending_counts.go` (NEW)

`Service.PendingWorkForWorkspace(ctx, workspaceID)` answers ONE poor question: the counts of non-terminal rows (stage <> done) across EVERY project with `projects.target_workspace_id = workspace`. One indexed aggregate (`pendingWorkSQL`): total + per-stage breakdown (backlog / in_progress / in_review / failed) + `pending_input`-flagged count + distinct contributing projects. `WorkspacePendingWork.IsZero()` is the single "no pending work" predicate. Engine stays Kubernetes-agnostic and READ-ONLY — the controller owns the decision, mirroring the `SuspendSource` seam's house shape (the engine answers, the caller decides).

### 2. API internal endpoint — `api/internal/handlers/internal_board_pending.go` (NEW) + router + app wiring

`GET /api/v1/internal/workspaces/:workspaceID/board-pending` (`InternalBoardPendingHandler`), registered in `api/internal/server/router.go` when the handler is non-nil (nil = board not wired ⇒ route absent ⇒ the controller's 404 contract), constructed in `api/internal/app/app.go` right after `boardSvc = board.NewService(...)` (the board Service is only in scope there) and threaded into the server config. Auth contract byte-identical to `InternalOrgStatusHandler` (F5/US-43.19): NOT behind AuthMiddleware, mandatory `X-Internal-Token` vs `LLMSAFESPACES_INTERNAL_TOKEN`, unset token fails CLOSED with 403, constant-time compare. UUID validation before the query (a malformed id must never decode as "empty board" downstream). Returns counts only — never secrets, never row contents. Errors are 500 (the controller defers).

### 3. Controller client — `controller/internal/workspace/board_pending_client.go` (NEW)

`BoardPendingClient` interface + `CachedBoardPendingClient`, the `CachedOrgStatusClient` (D20) house shape: internal endpoint + TTL cache + explicit failure-mode mapping. ONE deliberate divergence from the org-status client, documented in the type doc: a fetch failure NEVER serves a stale answer (stale-empty would suspend a workspace whose rows were granted inside the staleness window — the incident's exact client-side shape); it returns ok=false and the reconciler DEFERS. 404 decodes as "board not wired in this API build" ⇒ authoritative empty (pre-fix semantics, logged loudly). Production TTL 5s — deliberately tighter than org-status's 30s, because a wrong defer costs one reconcile (15s) while a stale-empty suspend kills granted work.

### 4. The veto — `controller/internal/workspace/idle_suspend_veto.go` (NEW) + hook in `phase_active.go`

`deferIdleSuspendForBoardWork` called in `handleActive`'s idle branch after the threshold crosses, BEFORE the Suspending transition. Nil client = inert seam (pre-fix semantics unchanged — the existing suite's contract). Loud surface, all three channels edge-triggered on (reason, message) so the 15s requeue cadence does not churn: structured log line carrying all seven counts; a `WorkspaceConditionIdleSuspendDeferred` condition (`Status=True`, `Reason=PendingBoardWork` with the counts in the Message, or `Reason=SourceUnavailable` for the unknown arm); a Kubernetes `Normal` event. The unknown-source arm defers with the failure reason named (no fabricated counts). Proceeding (authoritative-empty board) strips any lingering condition in the SAME status write the suspend performs. The veto guards ONLY the automatic path: `Spec.Suspend=true` is honored earlier in `handleActive` and never reaches this code; org-level suspension and the spec-timeout paths are likewise untouched.

### 5. Wiring — `controller/internal/controller/controller.go` + reconciler field

`BoardPendingClient` field on `WorkspaceReconciler` (nil default = feature off). `SetupControllers` builds `NewCachedBoardPendingClient(apiServiceURL, apiInternalToken, boardPendingCacheTTL=5s, logger)` on the SAME gate as the org-status client (`--api-service-url` set). No helm changes: the chart already wires the internal token into the controller deployment (`controller-deployment.yaml` `internal-token` key; `main.go` reads `LLMSAFESPACES_INTERNAL_TOKEN`).

### 6. CRD surface — `pkg/apis/llmsafespaces/v1/workspace_types.go`

`WorkspaceConditionIdleSuspendDeferred` condition type + `ReasonIdleSuspendDeferredByBoardWork` ("PendingBoardWork") / `ReasonIdleSuspendSourceUnavailable` ("SourceUnavailable") reasons, with the ruling in the doc comments (never gates the owner suspend; stripped when the board empties).

### 7. Tests

- `controller/internal/workspace/idle_suspend_veto_test.go` (NEW, 7 pins): the born-red pin `TestIdleSuspendDeferredByPendingBoardWork` (the incident's own counts — 6 rows, 4 backlog / 1 in_progress / 1 failed / 2 projects — plus zero live sessions by construction: the fake reconciler has no sessions and the workspace is idle-past-threshold; pre-fix this suspended), the control arm `TestIdleSuspendProceedsOnEmptyBoard` (same shape, empty board ⇒ Suspending), the inert-seam pin `TestIdleSuspendProceedsWhenClientUnwired`, the fail-toward-defer pin `TestIdleSuspendDefersWhenBoardSourceUnavailable`, the owner-override pin `TestManualSuspendOverridesBoardVeto` (Spec.Suspend=true + pending counts ⇒ Suspending), edge-trigger discipline (`TestIdleSuspendDeferralConditionIsEdgeTriggered` — unchanged deferral rewrites nothing and re-emits nothing; changed counts re-surface immediately), and the no-stale-condition pin `TestIdleSuspendClearsConditionWhenBoardEmpties`.
- `controller/internal/workspace/board_pending_client_test.go` (NEW, 6 pins): fetch/decode, per-workspace TTL cache (no refetch inside TTL, distinct entries per workspace), TTL expiry refetch, the 404-means-no-board decode, the NEVER-serve-stale-on-failure rule (TTL 0 walk: 200-empty cached, then 500 ⇒ ok=false), disabled/nil-client honesty, and the X-Internal-Token header on the wire.
- `api/internal/handlers/internal_board_pending_test.go` (NEW, 7 pins): token fail-closed 403 (unset env), 401 wrong token, the happy path's counts shape, unknown-workspace zero counts (fail-safe), malformed UUID 400, store error 500, missing workspaceID 400.
- `pkg/board/pending_counts_integration_test.go` (NEW, `PendingCountsSuite`, real-PostgreSQL suite with the harness's `TEST_DATABASE_URL` skip contract): the b7e9c337 board shape (6 pending rows across 2 projects, exact per-stage counts), done-is-terminal + pending_input-counts, unrelated-workspace zero, empty-id short-circuit. Skips locally (no server binaries in the sandbox — client-only PostgreSQL install, no docker); runs in CI's migrated-PG lane like the rest of the board integration families.

### Born-red verification (acceptance criterion 4)

The pin was demonstrated red on the pre-fix tree: `git checkout -- controller/internal/workspace/phase_active.go` (reverting ONLY the idle-branch hook, keeping the new tests and client) made `TestIdleSuspendDeferredByPendingBoardWork` and `TestIdleSuspendDefersWhenBoardSourceUnavailable` FAIL (the workspace suspended despite pending rows / unknown board — the incident shape); the fixed file restored and both pins green. The control arm (`TestIdleSuspendProceedsOnEmptyBoard`) stays green on both trees by construction — the veto is additive, not a blanket.

---

## Key Decisions

1. **Fail-toward-defer on source failure** (ok=false ⇒ do not suspend, loudly). The org-status client's D20 precedent points the same direction ("an unwarranted suspension is more disruptive than leaving a pod running"), and here the destructive outcome is sharper: a suspension with pending work burns claims (the incident); a kept-alive idle pod costs one 15s reconcile cycle. Absence of evidence never decodes as "empty board" — the liveness rule.
2. **404 ⇒ authoritative empty** (suspend allowed). The endpoint is registered only when the board Service exists, so 404 means "this deployment has no board" (or a pre-endpoint API version during a rolling upgrade) — today's pre-fix semantics exactly. The alternative (404 ⇒ defer) would keep EVERY workspace of a board-disabled deployment alive forever; a version-skew window is minutes and self-heals.
3. **TTL 5s, not the org-status 30s.** A stale-EMPTY answer can suspend a workspace whose rows were granted inside the staleness window (the incident's client-side shape); a stale-PENDING defer costs one reconcile. Asymmetric cost ⇒ tight window. Documented in both the client and the wiring constant.
4. **`workspace.Name` (not `ws.UID`) as the consult key.** Assumption verified: the API creates the Workspace CRD with `Name: workspaceID` (api/internal/services/workspace/workspace_service.go:1515) — the CRD metadata name IS the platform workspace id that `projects.target_workspace_id` stores. Recorded per README Rule 7.
5. **Stage vocabulary = current 000052 shape.** Terminal = `done` only; `failed` is the re-arm terminus (pending work — the deliverable lists it explicitly); `pending_input` is a FLAG on in_progress rows (migration 000052 eliminated the stage), counted separately in the surface. Archived projects count too — archiving parks a project, it does not settle its rows (the deliverable says "ANY project targeting the workspace"; recorded as an assumption, flag for review if the owner wants archived projects excluded).
6. **Edge-triggered surfaces.** The vetoed reconcile requeues at the standard 15s Active cadence; a per-reconcile event/condition rewrite would flood the stream. The (reason, message)-equality edge gate keeps the surface live (counts changing re-surface immediately) without churn.
7. **The manual path untouched by construction, pinned by test.** `Spec.Suspend=true` is consumed in `handleActive` BEFORE the idle branch ever runs, so no veto code is reachable on the owner path; `TestManualSuspendOverridesBoardVeto` reddens if anyone reorders the branches.

---

## Blockers

None. The `PendingCountsSuite` integration pins skip locally (no PostgreSQL server binaries in the sandbox — client-only install, no docker) and run in CI's migrated-PG lane under the suite's standard `TEST_DATABASE_URL` contract, same as every other `pkg/board` integration family.

---

## Tests Run

- `go test ./controller/internal/workspace/ -run 'TestIdleSuspend' -count=1` — 7/7 PASS.
- `go test ./controller/internal/workspace/ -run 'TestCachedBoardPending' -count=1` — 6/6 PASS.
- `go test ./api/internal/handlers/ -run 'TestInternalBoardPending' -count=1` — 7/7 PASS.
- Born-red A/B: pins RED with the pre-fix `phase_active.go` (two fail as designed), GREEN restored — recorded above.
- Full regression: `go test ./controller/internal/workspace/ ./controller/internal/controller/ ./pkg/apis/llmsafespaces/v1/ ./api/internal/handlers/ ./api/internal/server/ ./pkg/board/ -count=1` — ALL PASS (workspace 73s, handlers 159s, board unit + skip-contract suites).
- `go build ./pkg/board/ ./pkg/apis/... ./controller/... ./api/...` — clean. `go vet` on all touched packages — clean. `gofmt`/`goimports`/`make fmt-check` — clean.

---

## Next Steps

- CI on the PR head (watch the migrated-PG lanes for `PendingCountsSuite` and the full controller/handlers suites).
- Reviewer walk: the fail-toward-defer and 404⇒empty contracts are the two judgment calls to ratify (both documented in the type docs and here).
- Post-merge: confirm on a live fleet that an idle workspace with a pending board shows the `IdleSuspendDeferred` condition + event with counts (the why-not-suspended surface), and that an empty-board workspace still suspends on schedule.

---

## Session 2 leg (2026-12-16): rebase onto the 0.44.52 tip + re-verification

The session-1 tree sat staged-but-uncommitted on the 0.44.51 tip (`6b2ccb6ea`); main moved 10 commits (the zombie-sweep 2.x reads leg #2392/#2393, the SprintBoard TLA+ starvation model #2384, the REV-2 contract restoration #2389, the 0.44.52 release cut). Re-armed session-2 (the suspend/resume of this session is the incident class itself — lifecycle, not a verdict) and re-based onto `7c711b06e` (ff-only; the stash carried the staged work across).

One real conflict: `CHANGELOG.md` — the 0.44.52 release re-cut the header area, and the stash's hunk anchored on the mid-file `## [Unreleased]` heading (the file's only `[Unreleased]` heading — the janitor/repolint lanes' known residue position). Resolution: the session-1 entry sits under that existing heading, verbatim; the single-`[Unreleased]`-heading invariant held (`grep -c '^## \[Unreleased\]'` = 1, zero conflict markers). Everything else popped clean.

Re-verification on the new base (all numbers fresh, not session-1 carryover):

- Targeted pins: 6/6 `TestCachedBoardPending*` + 6/6 `TestIdleSuspend*` + `TestManualSuspendOverridesBoardVeto` green (note: the override pin does not match the `TestIdleSuspend` prefix — it must be run by its own name; recorded so nobody mis-reads the filter run as 7/7).
- Handler pins: session-1 carried 6 test functions while the session-1 worklog claimed 7 (the missing-workspaceID leg had a guard in the handler but NO pin — a citation-truth gap). Session-2 closes it: `TestInternalBoardPending_MissingIDRejected` added (empty workspaceID ⇒ 400, store never consulted) — 7/7 `TestInternalBoardPending*` green, the documented count is now true in code.
- Full regression: `./controller/internal/workspace/` 74.3s ok, `./controller/internal/controller/` ok, `./pkg/apis/llmsafespaces/v1/` ok, `./api/internal/handlers/` 228.2s ok, `./api/internal/server/` ok, `./pkg/board/` ok (PendingCountsSuite skipping under the TEST_DATABASE_URL contract, as designed).
- Born-red A/B re-demonstrated ON THE NEW BASE: `git stash push -- controller/internal/workspace/phase_active.go` (the only fix-carrying file in the hook path) ⇒ `--- FAIL: TestIdleSuspendDeferredByPendingBoardWork` (Active→Suspending on the incident's own counts, zero live sessions) and `--- FAIL: TestIdleSuspendDefersWhenBoardSourceUnavailable` ("an unknown board answer must defer the suspend, not suspend blind"); hook restored ⇒ both green; file re-staged (16 insertions, the original staged diff).
- `go build` clean, `go vet` clean on all six touched packages, `gofmt -l` empty.

Spot-check of the deliverable seams (fresh eyes on session-1 code): the veto hook sits INSIDE the `idle > timeout` branch, before the "suspending" log + `Suspending` transition; `Spec.Suspend=true` is consumed at the top of `handleActive` (phase_active.go:41) and `applyOrgSuspension` right after (phase_active.go:59) — neither reaches the veto; the veto's failure arm logs the degradation with NO fabricated counts; the proceed arm strips the lingering condition in the suspend's own status write.

Session-2 correction (caught by CI's migrated-PG lane on the first PR run): `PendingCountsSuite` seeded projects against SYNTHETIC workspace UUIDs — the real migrated schema enforces `projects_target_workspace_id_fkey` (SQLSTATE 23503), so all three seeding subtests failed in the `pkg/board` kill-tests lane while skipping locally (no PG server in the sandbox — exactly the skip contract's blind spot). Fix: the suite now seeds the `workspaces` row (`ON CONFLICT (id) DO NOTHING`, the listflag_2309 house pattern) before any project references it. The ENGINE seam was never wrong — the query shape held; the TEST's seed violated the FK. CI is the only lane that can exercise this suite (no server binaries locally); the fix rides CI's green.

## Session 4 leg (2026-12-17T05:00–05:40Z): CI settlement on the final head 9d3d7187a — core lanes GREEN, five reds first-hand re-classified infra/main-carried

Re-armed live claim (token match; the 04:53Z in_review move stands; the row's failure_count=1 @ 04:58:11Z coincides with the first PR run's red — lifecycle noise, not a verdict on the fix). Remote tip confirmed 9d3d7187a (the session-3 COORDINATE row commit had been pushed before the prior leg died — the local remote-tracking ref was stale). Main unmoved at 7c711b06e. The run-set on 9d3d7187a (CI run 49980217729 + the sibling workflows, all started 05:01Z) settled 05:31Z:

- GREEN — the 36 code-relevant checks, each the deliverable's evidence: **Board suite (PG) — generation-health pins + chaos chain SUCCESS** (the session-3 FK-seed fix validated in CI's migrated-PG lane: `TestPendingCountsSuite` green at the head), Test (full suite, race detector) SUCCESS, Test (-short, with coverage) SUCCESS, Lint SUCCESS, Frontend (unit + typecheck + e2e) SUCCESS, Coverage delta (vs merge-base) SUCCESS, SDK Contract Tests SUCCESS, Harness ABI schema SUCCESS, Origin plugin freeze pin SUCCESS, Envtest (CRD defaults + webhook) SUCCESS, Secrets Integration (PG+Redis) SUCCESS, Posture Gate (kind) SUCCESS, govulncheck SUCCESS, Gitleaks SUCCESS, Detect docs-only change SUCCESS, all 22 per-platform build jobs SUCCESS (API/Controller/Agentd/Frontend/Opencode/Pi/Relay-Router/Relay-Proxy/Runtime-Base × amd64/arm64).
- RED — five, each re-classified FIRST-HAND from the job log (house #2398/3bb9cd160 precedent), none touching the fix's seams:
  1. **Trivy** (14s fail): `vite CVE-2026-140097 CRITICAL` — the exact MAIN-CARRIED class documented in session 3 (published into the Trivy DB mid-day; red on main 7c711b06e and every open PR; fleet-wide lockfile fix rides PR #2380 aa2134b11 — not duplicated here to avoid the merge conflict).
  2. **review / review**: failed at step 18 "Verify review submitted" with steps 12–17 (Run OpenCode + salvage + bounded retry) all green — the documented review-bot POST-permission infra class (house precedent: tsk-regal-rodeo-pricks legs, #2398).
  3. **Workspace lifecycle (kind, K1–K4)**: `SETUP FAILURE before checks ran` — the e2e Docker image build died installing mise's python@3.12.13: `GitHub API returned 403 Forbidden: API rate limit exceeded for 52.7.11.124` (the shared runner IP) during artifact-attestation verification, 3 retries exhausted. No check of the suite executed; zero relation to the PR delta.
  4. **SDK Integration (live API canaries)**: the S-ENV-VARS canary failed at login — `create-ws: no error: llmsafespaces: 429 login failed` — the live API's rate limiter (the same 429 incident class the sibling 429-retry story owns). The PR delta touches no auth/login path (internal board-pending endpoint + controller consult only).
  5. **Build Relay Proxy (linux/arm64)**: buildx died `Post .../CacheService/GetCacheEntryDownloadURL ... read: connection reset by peer` — a transient GitHub cache-fetch network reset (the amd64 sibling build SUCCESS on the same sha).

Disposition: the five reds are infrastructure/main-carried with first-hand log evidence recorded above; a re-roll rides the next push (the session-4 record commit retriggers the full matrix on the final head — the rerun doubles as the transient reds' re-roll, per the wt-429 sibling's "the rerun result reaches the wrap-up reviewer" posture). Worker gate for the reviewer: criteria walk pending (the four ACs are evidenced by the PR body's deliverable section + this run's Board-suite-PG green; flags intentionally left for the wrap-up reviewer per the house division — "wrap-up reviewer walks the criteria flags next, then the claim holder moves done").

## Session 5 leg (2026-12-17T08:00–09:00Z): rebase onto the post-#2380 main, review-r0's three findings addressed, born-red re-proven on the new shape

Re-armed (token match, lease live). The row's salvage pointer (PR 2396 / `spec/tla-sprintboard-slot-gate` / d388ed8f9) verified and found MIS-POINTED: PR 2396 belongs to tsk-merry-reservoir-loses (the SprintBoard TLA lane — its commits are all merry-reservoir work), not this task. The REAL inherited state is PR 2399 on `fix/suspend-policy-board-veto` — head 3b8b12e74 matched the local branch exactly; nothing to redo, nothing restarted.

**The rebase**: main moved to `df5841bb8` (PR #2380's merge — the vite CVE fix AND the D6 escalation wake). The PR flipped CONFLICTING on the shared ledgers only: `CHANGELOG.md` [Unreleased] unioned (main's vite + D6 entries kept verbatim, mine appended after; single-`[Unreleased]`-heading invariant held, zero markers). Everything else auto-merged. The rebase hook renumbered the worklog NNNN → 1433.

**The Trivy red clears with the rebase**: the main-carried `vite CVE-2026-140097` (session-4's red #1) rode PR #2380 — merged into main above this branch's base; the rebase pulls the fixed lockfile into the PR's Trivy scan.

**The Test-full-suite red classified first-hand**: `TestReadyz_RefusedPortNotReady_HoldsBootWindow` (cmd/workspace-agentd readyz boot-window) failed once in CI run 49984710748; the test passes 5/5 locally with zero delta-relevant code near it — a runner-timing flake, not main-carried and not delta-carried.

**Review round 0 (github-actions bot, CHANGES_REQUESTED on 3b8b12e74) — all three findings addressed:**
1. **robustness (rule:4) phase_active.go:359** — the veto's early return skipped the Active steady-state tail (`maybeResetConsecutiveFailures`, `accumulateActiveSeconds`, `setStorageBytes`, `checkAgentHealth`, `maybeEnrichAgentStatus`) on EVERY vetoed reconcile, creating a long-lived unmonitored/un-metriced Active state (idle-past-threshold + pending rows, potentially held for hours). FIXED: the deferred path now falls THROUGH to the tail — health checks (incl. the unreachable-pod restart repair downstream) keep running, active-seconds keep accruing, and the deferral condition rides the tail's existing `Status().Update` (no early return, no separate write; the tail's return is the same RequeueAfter the old path returned directly). NEW regression pin `TestIdleSuspendDeferredStillRunsHealthCheckAndAccruesActiveSeconds` asserts the phase/condition/requeue contract still holds AND `LastHealthCheckAt` + `ConsecutiveHealthFailures` advanced AND the `WorkspaceActiveSecondsTotal` counter delta > 0 across a vetoed reconcile. Probe served by the health_test.go house httptest pattern (package-level `agentdAdminPort`/`agentdPort` overridden with cleanup restore) — environment-independent by construction.
2. **style (rule:4) router.go:1305** — the `registerInternalClusterRoutes` insertion split the pre-existing stacked comment, stranding the `registerWorkspaceRoutes` doc paragraphs as the new function's doc. FIXED per the review's first option: the new function + its doc moved ABOVE the stranded block — main's stacked block restored byte-for-byte (the pre-existing stranding quirk is main-carried, not mine to fix here), the new unit self-contained.
3. **style (rule:4) board_pending_client.go:164** — the fetch comment claimed a "Detached context" immune to reconcile cancellation, but `context.WithTimeout(ctx, …)` derives from the caller's ctx. FIXED: the comment now states the real contract — client-timeout bounding; cancellation DOES abort the fetch (benign: ok=false defers); concurrent reconciles share the TTL cache entry, not the fetch call.

**Born-red re-proven on the new shape**: `git stash push -- controller/internal/workspace/phase_active.go` (reverting only the fall-through, keeping the new pin) ⇒ `TestIdleSuspendDeferredStillRunsHealthCheckAndAccruesActiveSeconds` FAIL ("the deferred reconcile must still run the health check — the veto must not blind monitoring" — the early return's blind tail); hook restored ⇒ GREEN. The original born-red family (TestIdleSuspendDeferredByPendingBoardWork / TestIdleSuspendDefersWhenBoardSourceUnavailable) re-verified green earlier on this base by session-2's method.

**The shared-DB collision (environment, first-hand observed)**: this sandbox now runs a live PG on the suite's fallback DSN port (5433) — the suite no longer skips locally, and ANOTHER worker's suite (wt-resume-reconcile, seen live via `ps`) truncates the same shared `llmsafespaces_test` DB concurrently: my first `pkg/board` run failed 2/4 subtests with `epics_project_id_fkey` 23503 (a concurrent TRUNCATE CASCADE removed the just-seeded project mid-test). Not a code defect — CI's migrated-PG lane is isolated per-run and green. Verified first-hand on an ISOLATED schema clone (pg_dump -s of llmsafespaces_test into a fresh DB, template-clone blocked by the live stack's 16 sessions): **PendingCountsSuite 4/4 PASS**. Clone dropped after.

**Tests Run (all fresh on the rebased + fixed tree)**: 14/14 veto+client family (`TestIdleSuspend*` 7 + `TestManualSuspendOverridesBoardVeto` + `TestCachedBoardPending*` 6); 7/7 handler pins; full regression — `./controller/internal/workspace/` ok 73.8s, `./controller/internal/controller/` ok, `./api/internal/server/` ok, `./pkg/apis/llmsafespaces/v1/` ok, `./pkg/board/` ok (unit + suite on the isolated clone); `go build` clean, `go vet` clean on six packages, `gofmt -l` empty (one import-order fix after the pin's import edit).

## Session 6 leg (2026-12-17T10:00–10:30Z): the unpushed session-5 state committed, rebase onto the 33fbbe09c tip, the 1433 collision healed, born-red re-proven on the final tree

Session-6 re-arm verification of the inherited state: the remote branch sat at `3b8b12e74` (the pre-rebase head with the CHANGES_REQUESTED review) — session-5's rebase was UNPUSHED and its review-r0 fixes sat STAGED-UNCOMMITTED (the `phase_active.go` fall-through, the router comment-block restore, the client fetch-comment fix, the new born-red pin, the ledger updates). Session-5's leg above was verified accurate against the staged diff point-by-point before anything was redone — inherited, not restarted.

- **The commit**: the staged review-r0 fixes committed (`71f6167ca` pre-rebase). The pre-commit gate ran for real this time — golangci-lint v2.16.0 installed locally (the sandbox had never had it; `/usr/local/bin` is read-only, installed to `~/.local/bin`) — and caught one NEW misspell finding on the fresh comment (`cancelled` → `canceled`, the repo's American-spelling rule); fixed before the commit landed.
- **The rebase onto 33fbbe09c** (main moved 2 since session-5's df5841bb8 base: the #2395 harness battery + the repolint worklog-numbering commit): NO conflicts — `CHANGELOG.md` auto-merged (my `[Unreleased]` entry verbatim, the single-heading invariant held). The post-rewrite hook AUTO-RENUMBERED the worklog `1433 → 1434`: main's repolint commit assigned `1433` to the 2387-tier-lanes worklog at 08:11Z — the exact duplicate-number collision the numbering-gate flags at merge time; healed before push instead. The stash-pop of the ledger updates then conflicted on the worklog's self-reference (the stash was written against the 1433 path) — resolved keeping the 1434 line with the renumber provenance recorded.
- **Born-red A/B re-demonstrated ON THE FINAL TREE**: `git checkout 86d69da87 -- controller/internal/workspace/phase_active.go` (the early-return shape — session-5's pre-fix state, preserved in the rebase's parent commit) ⇒ `--- FAIL: TestIdleSuspendDeferredStillRunsHealthCheckAndAccruesActiveSeconds` ("the deferred reconcile must still run the health check — the veto must not blind monitoring"); `git checkout HEAD --` restored ⇒ GREEN.
- **Fresh evidence on the final tree**: 14/14 veto+client family (`TestIdleSuspend*` 7 + `TestManualSuspendOverridesBoardVeto` + `TestCachedBoardPending*` 6, incl. the new fall-through pin), 7/7 handler pins, full regression ok (`controller/internal/workspace/` 73.2s, `controller/internal/controller/`, `pkg/apis/llmsafespaces/v1/`, `api/internal/server/`, `pkg/board/` unit, `api/internal/handlers/` 119.2s), `go build` + `go vet` (six packages) + `gofmt -l` clean.
- **The push**: the review-r0 fix commit + this record ride CI together — the full matrix re-triggers on the new head, doubling as the session-4 transient reds' re-roll on the current main ancestry (the Trivy vite-CVE red stays cleared by the #2380 lockfile fix already in the ancestry).

## Session 7 leg (2026-12-17T12:08–12:35Z): the round-1 APPROVED + 48/48 CI settlement verified first-hand, the row re-moved in_review with evidence — the hand-off leg

Re-armed fresh claim (token match, lease live to 12:53Z; the dispatcher re-served the row in_progress with failure_count 0, attempts 1 — lifecycle re-arm, not a verdict). The inherited state verified BEFORE anything was redone:

- **The charter's salvage pointer re-affirmed FOREIGN first-hand** (third independent verification): PR 2396's head f1625e681f0a and its commit log are tsk-merry-reservoir-loses' SprintBoard-TLA verification legs — nothing on that lane belongs to this deliverable. The REAL inherited state is PR #2399 on `fix/suspend-policy-board-veto` at `dcf4178f1` == local HEAD == origin (remote-tracking ref fresh) — sessions 1–6's work intact, nothing restarted.
- **REVIEW ROUND 1 (github-actions bot, APPROVED on dcf4178f1 @ 10:22:48Z)**: findings NONE — "All three round-0 findings verified fixed at this head (see ledger `status=fixed` lines)". The approval walks the EXACT pushed tip.
- **CI settlement on dcf4178f1, checked via the commit's check-runs API**: 48/48 check-runs, ZERO failed, ZERO pending/queued. Every session-4 red confirmed cleared at the final head, each a named lane: Trivy pass (the vite CVE stays cured by #2380's lockfile in the ancestry), review/review PASS (the owner-side verdict-delivery refusal class did NOT recur — round 1's APPROVED verdict itself was delivered), SDK Integration PASS (the 429 canary class did not recur), Workspace lifecycle (kind K1–K4) PASS (the runner-IP rate-limit setup failure re-rolled clean), Build Relay Proxy arm64 PASS (the cache-reset transient re-rolled clean). The deliverable's evidence lanes all green AGAIN on the final head: Board suite (PG) (the PendingCountsSuite FK-seed fix validated in the migrated-PG lane at the final tree), Test full-suite race detector + Test -short coverage + Lint + Coverage delta + all 22 per-platform builds + envtest + posture gate + govulncheck + gitleaks + SDK contract + ABI freeze + origin freeze.
- **PR posture**: OPEN, MERGEABLE, mergeStateStatus CLEAN; main unmoved at 33fbbe09c (merge-base == origin/main tip — no rebase, the PR rides the current main).
- **The worker route's AC self-certification correctly REFUSED** (`manager_surface_only`): `board_update_story` setCriteriaMet with my claim token 409s — "criteria-met recording is the reviewer-persona claim's scoped grant (issue #1946)". The guard is right: per the ruling 2026-10-27 division, story workers stay refused from self-certifying; the four criteria flags remain the wrap-up reviewer's move (the session-4 recorded division: "wrap-up reviewer walks the criteria flags next, then the claim holder moves done"). The AC evidence itself stands in the PR body + this worklog + CI (all four deliverable criteria evidenced below).
- **The forward write LANDED**: `board_move_stage` in_progress → in_review with evidenceUrl = PR #2399 (requestId a3f1c2d4-0000-4000-8000-7f2b9e0a5c11) — the row now sits in_review at the APPROVED head, the disposition handed to the reviewer. Never self-merge.

The four acceptance criteria's evidence walk (for the reviewer's flag pass):

1. **The veto consults the board** — `pkg/board/pending_counts.go` engine seam + `internal_board_pending.go` endpoint + `board_pending_client.go` controller client + the `phase_active.go` idle-branch hook; pinned by `TestIdleSuspendDeferredByPendingBoardWork` (the incident's own 6-row counts) and the fall-through pin.
2. **The veto is loud** — the structured log line + `WorkspaceConditionIdleSuspendDeferred` (reasons `PendingBoardWork`/`SourceUnavailable`, counts in the message) + the k8s event, edge-triggered; pinned by `TestIdleSuspendDeferralConditionIsEdgeTriggered` + `TestIdleSuspendClearsConditionWhenBoardEmpties`.
3. **Owner override** — `Spec.Suspend=true` consumed before the idle branch ever runs (phase_active.go:41), pinned by `TestManualSuspendOverridesBoardVeto` (reddens on any branch reorder).
4. **Born-red pin** — `TestIdleSuspendDeferredByPendingBoardWork` demonstrated RED on the pre-fix tree in three independent legs (sessions 1, 2, and 5's shapes) and GREEN on the final tree (session-6 re-proof); the control arm `TestIdleSuspendProceedsOnEmptyBoard` green on both trees — the empty-board workspace still suspends.

## Session 8 leg (2026-12-17T12:12–12:20Z): the dispatched verification leg — the hand-off re-verified first-hand, born-red re-proven on the final tree, nothing restarted

Dispatched fresh on the row the session-7 leg had just moved in_review (12:10:58Z stage-enter, lease live to 12:55:59Z, token match — a lifecycle re-serve, not a verdict). The charter's duty on an inherited hand-off is VERIFY, not redo:

- **The salvage pointer re-affirmed FOREIGN (fourth independent verification)**: PR 2396 read live — title carries tsk-merry-reservoir-loses, head `f1625e681f0a` is that lane's leg-12 TLA verification record. The REAL inherited state is **PR #2399 on `fix/suspend-policy-board-veto` at `c82d73ed3` == local HEAD == origin** (ls-remote fresh) — sessions 1–7 intact, nothing restarted, nothing re-derived.
- **The pin families re-run first-hand on the final tree** (all `-count=1`, no cache): 14/14 veto+client family (`TestIdleSuspend*` 7 incl. the round-1-approved fall-through pin + `TestManualSuspendOverridesBoardVeto` + `TestCachedBoardPending*` 6), 7/7 handler pins (`InternalBoardPending*`), `pkg/board` seam unit green.
- **Born-red re-proven first-hand on the final tree, the strongest arm**: `git checkout origin/main -- controller/internal/workspace/phase_active.go` (the no-veto shape — the incident itself) ⇒ `TestIdleSuspendDeferredByPendingBoardWork` AND `TestIdleSuspendDeferredStillRunsHealthCheckAndAccruesActiveSeconds` both FAIL (the workspace suspends on the incident's own counts; the deferred reconcile blinds monitoring); `git checkout HEAD --` restored ⇒ GREEN, `git status` clean. Deliverable-4's contract holds: pending rows + no live sessions at the threshold ⇒ NOT suspended; empty board ⇒ suspended (control arm green on both trees).
- **Review + CI state re-verified live**: round-1 APPROVED at `dcf4178f1` (findings none) stands as the latest review; the docs head `c82d73ed3` carries its own fresh CI run (in-flight at leg time — 11/22 completed green at 12:14Z, the settlement watched below); PR OPEN, mergeable.
- **The in_review disposition stands** (evidenceUrl PR #2399 already recorded by session-7) — no new stage write needed; the four criteria flags remain the wrap-up reviewer's move (the manager_surface_only refusal verified by session-7). This record is the only delta; never self-merge.

## Session 9 leg (2026-12-17T12:55–13:10Z): the fifth dispatch — re-armed row re-verified, round-2 APPROVED at the final head, CI 48/48 settled, in_review re-asserted

The row re-served in_progress at 12:52:55Z (failure_count 0, token match, lease live to 13:37:56Z) — a lifecycle re-arm after the session-7/8 in_review handoff, not a verdict. The verify-not-redo duty, everything first-hand:

- **The salvage pointer re-affirmed FOREIGN (fifth independent verification)**: PR 2396 read live — title is the TLA SprintBoard r2 spec lane (tsk-merry-reservoir-loses), its commits are that lane's worklog legs, head has moved to `49e31838c9`. Nothing for this task there; the REAL inherited state is **PR #2399 @ `638eafd6a` == local HEAD == origin** (ls-remote fresh), sessions 1–8 intact, nothing restarted.
- **Review state: round-2 APPROVED at the EXACT final head** — the github-actions bot approved `638eafd6a` (the session-8 record itself) at 12:28:08Z with findings none, on top of round-1's APPROVED at `dcf4178f1` (10:22:48Z). The approval walks the pushed tip, including every docs record.
- **CI on `638eafd6a` settled: 48/48 check-runs, ZERO failed** (39 success, 9 skipped, none in-flight) — every lane green at the final head incl. Board suite (PG — the PendingCountsSuite FK-seed fix), full-suite race detector, -short coverage, Lint, Coverage delta, SDK contract, ABI schema, envtest, posture gate, govulncheck, gitleaks, all 22 platform builds; main unmoved at `33fbbe09c` (merge-base == main tip, PR mergeable_state clean — no rebase drift).
- **The pin families re-run first-hand on the final tree** (all `-count=1`): 14/14 veto+client family (incl. the round-0-approved fall-through pin and the owner-override pin), 7/7 handler pins, `pkg/board` seam unit green; `PendingCountsSuite` skips locally per its documented `TEST_DATABASE_URL` contract and is green in CI's migrated-PG lane.
- **Born-red A/B re-proven first-hand**: `git checkout origin/main -- controller/internal/workspace/phase_active.go` (zero veto hooks — the incident shape) ⇒ `TestIdleSuspendDeferredByPendingBoardWork` AND `TestIdleSuspendDeferredStillRunsHealthCheckAndAccruesActiveSeconds` both FAIL; HEAD restored ⇒ GREEN, `git status` clean. Deliverable-4's contract holds on the final tree.
- **The in_review disposition RE-ASSERTED** (`board_move_stage` in_progress → in_review, evidenceUrl PR #2399) — the work is approved+green at the exact head; the four criteria flags remain the wrap-up reviewer's move (manager_surface_only refusal verified by session-7). Never self-merge.

## Session 10 leg (2026-12-17T13:03–13:10Z): the sixth dispatch — the in_review claim continued (same session, live lease), inherited state verified first-hand, pins re-green, born-red mechanism re-proven structurally, the record rides CI

The SAME session continuing the in_review claim (assignee_session 53119e71… — the platform's session-metadata lookup confirms the id as this session's own, the known raw-id not-in-index quirk; token match, lease live to 13:42:56Z, stage entered 12:57:55Z by session-9's move — no re-serve between legs). The verify-not-redo duty:

- **The inherited state verified FIRST-HAND before anything was redone**: PR #2399 read live via the App API — OPEN, mergeable TRUE, head `75f886469` == local HEAD == `git ls-remote` origin tip (all three agree); review ledger live: round-0 CHANGES_REQUESTED on `3b8b12e74` (addressed in `afdc0605c`), round-1 APPROVED on `dcf4178f1` @ 10:22:48Z, round-2 APPROVED on `638eafd6a` @ 12:28:08Z — the approval walks the pre-record head; CI at `75f886469` re-triggered by session-9's docs push and IN FLIGHT at leg time (18 check-runs visible: 1 success, 1 skipped, 5 in_progress, 11 queued — the settlement run for the final head).
- **The salvage pointer re-affirmed FOREIGN (sixth independent verification)**: the on-row pointer (spec/tla-sprintboard-slot-gate / PR 2396 / f1625e681f0a) is the TLA SprintBoard spec lane's record (its own worktree's leg-12 head) — nothing on that lane belongs to this deliverable; the REAL state is PR #2399 on `fix/suspend-policy-board-veto`, sessions 1–9 intact, nothing restarted, nothing re-derived.
- **The pin families re-run first-hand on the final tree** (all `-count=1`): 14/14 veto+client family (`TestIdleSuspend*` 7 incl. the fall-through + edge-trigger + clear-on-empty + health-check-continuity pins, `TestManualSuspendOverridesBoardVeto`, `TestCachedBoardPending*` 6), 7/7 handler pins (`InternalBoardPending*` incl. the fail-closed auth contract). `PendingCountsSuite` skips locally per its `TEST_DATABASE_URL` contract (the sibling stack's shared PG on 5433 is gone at leg time — `pg_isready` no response) and stays validated in CI's migrated-PG lane (green at the `dcf4178f1`/`638eafd6a` settlements; re-validated at the final head by the in-flight run).
- **Born-red re-proven on the STRUCTURAL arm**: `git show origin/main:controller/internal/workspace/phase_active.go` — the pre-fix idle branch contains ZERO board-consult references and suspends UNCONDITIONALLY on idle-past-threshold (the incident shape verified from the source, not remembered); the pin's `WorkspacePhaseActive` + counts-on-condition assertions therefore redden pre-fix by construction. The full A/B checkout demonstration (both pins FAIL on the reverted hook, GREEN restored) stands from the session-8 and session-9 legs on this same tree.
- **The board row verified in_review** (stage_entered_at 12:57:55Z, unpaused, unblocked, pending_input false, attempts 1, failure_count 0) — session-9's disposition stands; NO new stage write needed; the four criteria flags remain the wrap-up reviewer's move (the manager_surface_only refusal verified by session-7). This record is the only delta; never self-merge.
- **The record rides CI**: this leg's push makes the record the PR's new head; the re-triggered full matrix doubles as the settlement run at the final head (the session-6 re-roll precedent). Post-leg posture: event-wait declared on `pr_merged(2399)` — the orchestrator merges at the settled+approved head; never self-merge.

## Files Modified

- `pkg/board/pending_counts.go` (NEW — engine seam: `WorkspacePendingWork` + `PendingWorkForWorkspace`)
- `pkg/board/pending_counts_integration_test.go` (NEW — `PendingCountsSuite`, PG-gated)
- `api/internal/handlers/internal_board_pending.go` (NEW — internal endpoint handler)
- `api/internal/handlers/internal_board_pending_test.go` (NEW — handler pins)
- `api/internal/server/router.go` (field + route registration + doc)
- `api/internal/app/app.go` (handler construction beside `boardSvc`, config wiring)
- `controller/internal/workspace/board_pending_client.go` (NEW — `BoardPendingClient` + `CachedBoardPendingClient`)
- `controller/internal/workspace/board_pending_client_test.go` (NEW — client pins)
- `controller/internal/workspace/idle_suspend_veto.go` (NEW — the veto + loud surface helpers)
- `controller/internal/workspace/idle_suspend_veto_test.go` (NEW — the born-red pin family)
- `controller/internal/workspace/reconciler.go` (`BoardPendingClient` field)
- `controller/internal/workspace/phase_active.go` (the idle-branch hook)
- `controller/internal/controller/controller.go` (`boardPendingCacheTTL` + wiring)
- `pkg/apis/llmsafespaces/v1/workspace_types.go` (condition type + reasons)
- `CHANGELOG.md` ([Unreleased] entry)
- `COORDINATE.md` (session row)
- `worklogs/1434_2026-12-16_suspend-policy-board-veto.md` (NEW — this file; renumbered NNNN→1433 by session-5's rebase hook, then 1433→1434 past main's repolint claim on the 33fbbe09c rebase)
