# Worklog: Authz hardening — automation workspace targets (P0) + board foreign-id 404

**Date:** 2026-12-28
**Session:** tsk-rested-welder-drills — the findings the coverage S5 authz matrix (PR #2644) recorded in NOTE cells
**Status:** Complete

---

## Objective

1. Trigger and workflow bodies that name a workspace must be checked for ownership when they are created or updated, using the same check the fire path uses (404 for a foreign target).
2. Board routes must answer a foreign project/epic/task id with 404, not 403.

---

## Work Completed

### Story premise corrected: there was no fire-time check (P0)

The story assumed that a foreign target was "refused at fire time (#1440)". That is not true on main. #1440 is the guard for triggers that have no target at all. Nothing on the fire path checked ownership:
- `Scheduler.executeRoutine`, which both the cron route and the webhook/pending drain call, activated `trigger.WorkspaceID` and dispatched to it.
- `Reconciler.executeRun` activated `run.WorkspaceID` without a check.
- The engine never read `trigger.OwnerID` except to look up the workflow.

So a user could store a trigger with `workspaceId` set to another user's workspace UUID, or a workflow with that `targetWorkspaceId`, or call `POST /me/workflows/:id/runs` with that `workspaceId`. The prompt or script then ran in the victim's pod. The only mitigation was that workspace UUIDs are hard to guess. The trigger `targetWorkspaceId` field already had an ownership check (#1729), but its sibling field `workspaceId` writes the same column and skipped that check. I reported this to the orchestrator, who rated it P0 and approved the plan below.

### Fix: one shared check, used at write time and at fire time

- `api/internal/workflows/target_authz.go`: `AuthorizeWorkspaceTarget(ctx, chk, ownerType, ownerID, workspaceID)`.
  - User owner: the workspace service's `CheckOwnership`, the same rule every `/workspaces/:id` route uses (creator who is still an org member, or org admin).
  - Org owner: the workspace must belong to that org.
  - It returns one of: not found, forbidden, or an infrastructure fault. A fault never counts as a denial.
- Handlers (`triggers.go`, `workflows.go`):
  - Trigger `workspaceId` and `targetWorkspaceId` on create, and `workspaceId` on update.
  - Workflow `targetWorkspaceId` on create and update.
  - The run `workspaceId` override.
  - Missing and foreign targets get the same response: `404 {"error":"target workspace not found"}`. On org routes the acting user must also pass the check (the #1729 r1 actor rule).
- Engine: `Scheduler.TargetAuthz` and `Reconciler.TargetAuthz`.
  - A forbidden target records a failed fire or run with reason `target_workspace_forbidden`, never activates the workspace, and counts toward auto-disable.
  - A missing workspace fails closed with reason `target_workspace_not_found` (review note 1 on #2650). The one exception is a workflow run with `on_missing=create`, which falls through to the existing recovery: that path provisions a fresh workspace for the workflow's own owner and never runs in the stored id.
  - A fault fails closed.
- `app.go` wires `*workspace.Service` into both handlers and both engine loops, and `New()` calls `apiwf.RequireTargetAuthz` so boot fails if either engine loses the wiring (review note 2). `workflow_target_authz_wiring_test.go` pins both literals and the assertion.

### Board: a foreign id gets the miss 404

- `requireOwner` now returns `NotFoundError{item, caller's ref}` with no suggestions. That is exactly what an unscoped miss returns. Before, it returned `GuardError{authz}`, which renders as 403. All 26 call sites pass the kind and ref that the caller addressed.
- Three checks used to answer before the owner check and leaked state about a foreign row:
  - `EpicActivate`: the inactive-dependency 409.
  - `TaskStart`: the wrap-up kind 400.
  - `addDependency`: a foreign prerequisite in the body got the cross-workspace 409. It now gets the miss 404 for that ref. Edges across the same owner's workspaces keep the R4a 409.
- REST read perimeter (`ownerProject`, `ownedThrough`): a foreign row used to render `{"error":"board: project not found"}`, which differs from a real miss and names the project rather than the epic or task the caller asked for. It now renders the miss body for the item and ref the caller addressed.
- Claim-token paths are unchanged. Engine paths never call `requireOwner`, and a worker's actor is its own workspace's owner.

---

## Key Decisions

- **A missing target now returns 404 instead of 400** on the wired paths. If missing returned 400 and foreign returned 404, the status code would tell a caller whether the workspace exists. A UUID-form foreign `targetWorkspaceId` also changes from 403 to 404, for the same reason.
- **Org automations must target their org's workspaces.** At fire time there is no acting user, only the owner, so the write-time check has to use the same owner rule. Otherwise a row could pass at write time and then be refused at fire time.
- **Run failures reuse error code `workspace_unavailable`**, with `target_workspace_forbidden` in the message. Adding a new error code would require a migration of the `error_code` CHECK constraint plus changes to the SDK and ABI enums.
- **A nil checker skips the check** in both the handlers (they fall back to the existence check) and the engine. Many existing test fixtures build these types without a checker. Production wiring always sets it.

---

## Blockers

None. The authz matrix cells are updated after #2644 merges, as the story requires.

---

## Tests Run

- `go test ./api/internal/workflows/ -count=1`: ok. New tests: `TestAuthorizeWorkspaceTarget_Matrix`, plus cron, drain, reconciler, fault and control tests in `target_authz_test.go`.
- Red check: with both engine guard calls disabled, `TestScheduler_CronRoutine_ForeignTargetRefused` and `TestScheduler_DrainRoutine_ForeignTargetRefused` fail with fire status `"delivered"` (the foreign row executed). `TestReconciler_ForeignTargetRunRefused` fails with "expected failed, got succeeded". With the guards restored, they pass.
- Review follow-up: `TestScheduler_Routine_MissingTargetFailsClosed` and `TestReconciler_MissingTargetWithoutCreatePolicyFailsClosed` fail with the not-found arm reverted (`a missing target must not reach activation, got [ws-ghost]`; `expected failed, got succeeded`) and pass with it restored. `TestRequireTargetAuthz` and `TestWorkflowEngine_TargetAuthzWired` pass. Full `go test ./api/internal/workflows/`: ok.
- `go test ./api/internal/handlers/ -run 'Trigger|Workflow|PodAutomation|Automation|CrossWS|Phrase|1729|1757|Webhook|Board'`: ok. The 6 new handler tests in `automation_target_authz_test.go` pass. With the handler denial disabled, all 6 fail.
- The four #1729 tests that pinned 403 for a UUID-form foreign target now pin 404.
- `go test ./pkg/board/` (unit) and `go test ./pkg/mcp/ -run BoardTools`: ok.
- PG integration on a local postgres 16 with migrations applied: `go test -tags integration ./pkg/board/` and `TestIntegrationBoardForeignIDs404` (results in the PR).

---

## Next Steps

- After #2644 merges, update the `testdata/authz_matrix.tsv` cells for the board epic/task routes and the trigger/workflow routes to point at the new tests.

---

## Files Modified

- `api/internal/workflows/target_authz.go` (new), `target_authz_test.go` (new), `engine.go`
- `api/internal/handlers/triggers.go`, `workflows.go`, `board.go`, `automation_target_authz_test.go` (new), `board_foreign_404_integration_test.go` (new), `pod_automation_cross_workspace_1729_test.go`, `board_parity_test.go`
- `api/internal/app/app.go`
- `pkg/board/service.go`, `engine.go`, `bulk.go`, `config.go`, `criteria_met.go`, `delete.go`, `pause.go`, `plan.go`, `rearm.go`, `stage.go`, `verdict.go`, `wait.go`, `wrapup.go`, `depose_integration_test.go`
- `pkg/mcp/board_tools_test.go`
- `.github/workflows/ci.yml` (Board suite lane runs the new REST foreign-id test)
- `CHANGELOG.md`
