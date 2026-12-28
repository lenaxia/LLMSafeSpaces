# Worklog: owner-scoped workflow run routes; invitation decline needs the invitee

Lane: `tsk-tinted-pamphlet-refrains`. Fixes two FINDING rows from the coverage S5 authz matrix (#2644).

## Findings, verified before fixing
- `pkg/workflows/store.go` `GetWorkflowRun` is `WHERE id = $1`. Its comment said the run id is an unguessable UUID and that "the caller has already authorized via the workflow's owner scope". On `/me/runs/:runId` nobody had authorized anything.
  - Verified by reading `api/internal/handlers/workflows.go` `GetRun` / `GetRunNodes` / `CancelRun`: none of them read `userID`.
  - `GET` and `GET .../nodes` were unscoped as well. `nodes` never loaded the run at all.
- The same class of bug sat one level up: `listRuns` called `ListWorkflowRuns(workflowID)` without checking that the caller owns the workflow. The `ownerType`/`ownerID` parameters were never used.
- `cancel` is the only `:runId` mutating route. Verified by grepping `router.go` for `runId` and by checking every non-test caller of `GetWorkflowRun` and `UpdateWorkflowRunStatus` (handler, plus `api/internal/workflows/engine.go` acting as the system).
- Invitation `Decline` loaded the invitation by token hash and declined it with no caller check. `Accept` compares `GetUserEmail(caller)` against `inv.Email` (EqualFold).

## Decisions
- **Owner resolution.** `GetWorkflowPolicy(workflowID)` is the existing unscoped owner lookup the engine uses. I added it to the handler's `workflowStore` seam instead of writing a new store query.
- **Org leg = org admin.** The `/orgs/:id/workflows` routes sit behind `OrgAdminGuard`, so an org-owned run is admitted only for `IsOrgAdmin(owner org, caller)`. A plain org member cannot read the org's workflow, so they cannot read or cancel its runs either. With no checker wired, the check fails closed (404).
- **One 404 for every refusal.** Foreign owner, non-admin, missing workflow, missing caller and missing run all return the same body, which hides whether the run exists. This matches the other foreign-resource reads. A checker or store error returns 500 and the run is left untouched.
- **Shared invitee check.** `requireInvitee` is the old Accept block moved into a function, and both Accept and Decline call it. One deliberate tightening: an empty caller email never matches. Before, `EqualFold("", "")` would have matched an invitation with an empty email.
- **Not done:** `email_verified` is not consulted, because Accept does not consult it either. I kept the semantics identical rather than diverging in a security fix.

## Validation
- `go test ./api/internal/handlers/ -run 'TestRunScope|TestWorkflow|TestInvitations|TestOrgWorkflowRoutes|Pod|Automation'`: 276 passed. `go test ./api/internal/server/ -run 'MCP|Router|Workflow|Run'`: ok. `go vet` on handlers, server and app: clean.
- Red-then-green: a throwaway commit reverted both guards, and the four new pins failed (the decline test got `200 {"status":"declined"}` where it expected 403). Restoring the guards made them pass. The CI links are in the PR.

## Follow-up
- Matrix cells: flip the two FINDING rows to PIN rows once #2644 merges (it was open when this work started).
