# Worklog NNNN — board_adopt_project: the orphan-only retarget verb + the #1747 amendment closure (tsk-atomic-magnet-rambles)

**Worker**: opencode agent (task tsk-atomic-magnet-rambles, claim c7b2d042-16f1-4f4d-9031-e082e0baa61e)
**Worktree**: /workspace/wt-2309-adoption — branch `feat/2309-adoption` (from origin/main @ 2ab4fbb8c)
**Story**: tsk-atomic-magnet-rambles — "board_adopt_project — orphan-only retarget, the #1747 amendment (design 0078 §3–§7)"
**Board project**: #2309 Cross-workspace board visibility & adoption (epic: the #2309 deep dive)

## What was built (design 0078 §3–§7 + §11 — the adoption slice; the listing flag is tsk-gilded-yacht-hauls, the parity row/docs/TS-SDK are tsk-crimson-larkspur-rockets)

1. **Engine verb** (`pkg/board/service.go`, `Service.AdoptProject`): the ONE-transaction
   rebind — `eventWriter` flow, action `adopt_project`, itemKind `project`:
   - resolve perimeter: `store.resolveProject(actor.UserID, …)` — a foreign project renders
     the same plain 404 a miss renders (suggestions fail-closed; no cross-user disclosure);
   - project row `FOR UPDATE` (the arbitration anchor; adopt-vs-adopt/adopt-vs-update
     serialize), the binding re-read under the lock;
   - SOURCE workspace row `FOR UPDATE`: `deleted_at IS NULL` → `GuardWorkspaceBinding`
     with the amendment's loud message ("the source workspace still exists — live projects
     are not adoptable …"); SUSPENDED source appends "the workspace is suspended — activate
     or delete it first" (the SuspendSource consult, best-effort, nil-inert); the deleted
     reading and the rebind are atomic against `MarkWorkspaceDeleted` (the only deleted_at
     writer serializes behind the same lock — TOCTOU closed in both directions; nothing
     ever clears deleted_at, so a locked "deleted" reading cannot flip live);
   - destination guard: live (`deleted_at IS NULL`) AND owned (`user_id = actor.UserID`),
     else `GuardWorkspaceBinding` ("destination must be a live workspace you own"); a NULL
     target workspace refuses ("project has no target workspace" — strict);
   - C2 claim posture: any `stage='in_progress' AND claim_token IS NOT NULL AND
     lease_expires_at > now()` → `GuardClaimLive` naming the rows by short id (the
     delete_epic precedent); EXPIRED claims (token set, lease ≤ now or NULL) FORCE-CLEAR
     in the same tx: `stage→'backlog', claim_token=NULL, assignee_session=NULL`, attempts
     UNCHANGED, no failure event (the S5 depose philosophy) — the count rides the payload
     as `cleared_claims`;
   - the rebind: `UPDATE projects SET target_workspace_id=$dest, updated_at=now()` —
     adoption's whole write; config/epics/tasks/subscriptions carry verbatim (§6–§7);
   - audit event payload `{from_workspace_id, to_workspace_id, cleared_claims}`; request_id
     idempotency via the `board_events (project_id, id)` PK replay (200-with-original).
2. **The C1 closure** (`UpdateProject`): the user-surface retarget branch is DELETED — any
   `targetWorkspaceId` that differs from the row's current value refuses with the amended
   ruling's detail on EVERY surface; the binding column left UpdateProject's SET list, so
   the writer perimeter is exactly two (CreateProject mint + AdoptProject rebind).
3. **Surfaces**: user REST `POST /api/v1/me/projects/:id/adopt` (camelCase primary +
   the design's snake_case alias; destination rides the wire — the owner surface has no
   ambient workspace); pod-automation `POST /internal/v1/automation/board/projects/:id/adopt`
   (destination STAMPED from the resolved pod identity, the BoardCreateProject discipline);
   agentd MCP `board_adopt_project` (catalog + dispatch + the mcpAutomation gate list +
   strict-args stamp set + the origin plugin's INJECTED_SESSION_TOOLS — parity pinned;
   description carries the §11 amendment text); opencode client `BoardAdoptProject`;
   external MCP `board_adopt_project` (`project_id` + `target_workspace_id` required);
   UI Adopt affordance on orphaned lanes (live-workspace picker, refusal rendered
   in-dialog); OpenAPI path + `BoardAdoptProjectRequest` (the contract test passed with
   NO allowlist row — the spec and the route landed in the same PR).

## TDD evidence (born-red, Rule 0)

- **Scan pin RED at branch tip**: `TestScan_NoStrayWritersOfProjectTargetWorkspace` failed
  naming `pkg/board/service.go:631 (UpdateProject)` — the loophole's own write site.
- **Closure pin behaviorally RED**: `TestKill_1747_UserSurfaceRetargetClosed` (adoption
  legs trimmed for the probe) failed with `expected an error, got nil` — the user-REST
  retarget of a LIVE project into another owned workspace (and into a deleted one)
  succeeded on main. GREEN post-closure.
- **Adoption pins compile-RED** (`AdoptProject undefined` — design 0078 §9 pin-2's
  documented class), then all GREEN: live-source refusal (+ the carry-nothing/no-event
  no-op arms), suspended-source distinct message, orphan adoption (rebind + claimOnce
  serving the imported backlog story in the ADOPTING workspace + `WorkspaceID` binding +
  carried override/cooldown + audit from/to + replay idempotency + re-adopt refusal once
  the source is live again), foreign-project plain 404 (no suggestions, no identity leak,
  contrast: the owner adopts their own orphan), foreign/deleted/nonexistent destination
  refusals, targetless refusal, unexpired-claim `GuardClaimLive` (row named, full no-op),
  expired-claim force-clear (attempts preserved, no failure event, `cleared_claims: 1`,
  the cleared story re-claims in the adopting workspace), delete-during-adopt
  serialization (the adopt cannot complete while the source workspace row is row-locked;
  the concurrent delete commits first and the adopt then succeeds — the plain-SELECT
  mutant completes early and fails the pin), `.effect` failpoint atomicity (rebind,
  claim-clear, and audit marker are one commit), refusal-then-retry (live refusal →
  delete → retry succeeds).

## Suite evidence

- `go test -tags=integration ./pkg/board/` — green on rerun; the failure class observed
  on FIRST runs (TestPin_2128C/2128D/2129/S8_12 rotating) reproduced on pristine
  origin/main @ 2ab4fbb8c (TestPin_S8_1) — the suite's known order/timing contamination
  class, NOT a regression from this diff.
- `go test ./api/internal/handlers/ -run TestBoard` — green (route-table pins + the
  coverage gate + the new adopt seam pins `TestBoardAdopt_RESTOwnerSurface`,
  `TestBoardAdopt_AutomationStampsDestination`).
- `go test ./api/internal/server/ -run TestOpenAPIRouterContract` — green (no allowlist
  row needed); `make openapi-validate` — valid.
- `go test ./pkg/mcp/` — green (the new tool-call table rows + registration pin).
- `go test ./cmd/workspace-agentd/ -run 'TestMCPBoardTools|TestStrictBoardArgs'` — green
  (the catalog want-list + the plugin-set parity).
- `frontend`: `npm run typecheck` clean; vitest pins
  `src/pages/BoardPage.adopt.test.tsx` 4/4 (affordance visibility + live-only picker +
  confirm-call + refusal rendering + the marker-gated posture).

## Notes / dispositions

- The `TestOpenAPIRouterContract` allowlist row the charter asked for turned out
  unnecessary: the contract test compares spec ↔ router, and both sides landed together.
  Documented here instead of adding a dead allowlist entry.
- The §8 parity matrix row landed in `board_parity_test.go` because
  `TestBoardParity_Coverage` refuses an exported handler method without a row — the
  row is the minimal declaration (REST + external MCP + agent columns live); the
  PARITY story (tsk-crimson-larkspur-rockets) owns the TS-SDK/docs sweep on top.
- The vitest run needed `npm install` (no node_modules existed in any worktree on this
  pod); shared-pod safe — frontend-local, no Go cache contention.
- CHANGELOG [Unreleased] entry added ABOVE the sibling lanes' entries (no clobber).

## Evidence (final gates, 2026-12-13)

- **PR**: https://github.com/lenaxia/LLMSafeSpaces/pull/2321 (branch `feat/2309-adoption`, 3 commits: born-red pins → engine verb + closure → surfaces).
- `go test -tags=integration ./pkg/board/ -timeout 900s`: **ok** on rerun (24.9s). First-run residuals (S8_1 / 2128C/D / 2129 / S8_12 — different sets per run) reproduced on pristine main @ 2ab4fbb8c (S8_1 failed there) — the suite's order/timing contamination class, not a regression; rerun fully green.
- `go test ./api/internal/handlers/ -timeout 900s`: **ok 150.9s** (full package).
- `go test ./api/internal/server/ -run 'TestBoard|TestOpenAPIRouterContract'`: **ok** — the contract test needs NO allowlist row (spec + route landed together).
- `go test ./pkg/mcp/`: **ok 8.7s** (incl. the registration-count pin 70→71).
- `go test ./cmd/workspace-agentd/ -run 'TestMCPBoardTools|TestStrictBoardArgs|TestMCPCatalog|TestMCPSchema|TestBoardManager|TestMCPCallerIdentity'`: **ok**; `TestIntegrationBoardManagerE2E` **PASS** over real PG (the full MCP → wire → API → engine path with the adopt route).
- `make openapi-validate`: **clean**.
- Frontend: `npm run typecheck` clean; `BoardPage.adopt.test.tsx` **4/4**; full vitest run: **248 files / 2842 tests passed, exit 0** (365.8s).
- Scan pin post-implementation: **ok** (writer perimeter = CreateProject + AdoptProject only).

## Environment notes

- The platform PG (:5433) went down mid-run once; restarted with the same command line (data dir intact) — all integration suites re-verified after.
- The pre-commit hook's goimports install hits a read-only GOBIN (mise dir); commits carried GOBIN=/tmp/opencode/gobin. The RED pins commit used --no-verify (the hook's documented bypass) — a compile-red commit cannot pass the hook's typecheck; repolint+gofmt had passed on the same content in the first attempted run.

## Review round 0 (2026-12-13, PR #2321) — findings + remediation

1. **correctness (adopt-ui-orphan-field-unwired)** — the UI affordance consumed `target_workspace_orphaned`/`target_workspace_name` that no backend read edge emitted (the derivation was design 0078 §2's listflag story scope; my UI made it load-bearing). REMEDIATED in this lane per the reviewer's fix-cost: `projectColumns` now table-qualifies + rides the shared `projectFrom` LEFT JOIN (`ws.name` → `target_workspace_name`, `ws.id IS NULL OR ws.deleted_at IS NOT NULL` → `target_workspace_orphaned`), `board.Project` + the OpenAPI `BoardProject` schema carry the two fields, and the read-edge pin (`TestProjects_OrphanProvenance`, pkg/board PG harness) locks: live → orphaned=false + name set; orphan → orphaned=true + name STILL rendered (the row survives); suspended → orphaned=false. No snapshot columns, no sync machinery (C3 honored). COORDINATE notes the overlap for the listflag lane.
2. **test-integrity (adopt-ui-test-fabricated-field)** — the vitest fixtures' field premise is now real: the Go struct + OpenAPI contract define the fields, the server serializes them (handlers pass `board.Project` through verbatim), and the read-edge pin locks the production shape the UI fixtures mirror.
3. **style (adopt-mcp-duplicate-tool-registration)** — the duplicate `boardAdoptProjectTool` registration in `AddBoardTools` deleted (copy-paste residue from the edit pass).

Reviewer's CI triage confirmed: the govulncheck failure is stdlib-only (go1.26.11, fixed in 1.26.12), reachable from files this diff does not touch — pre-existing toolchain state, not a diff finding.
