# 1379 — Duplicate-name trigger create: descriptive 409 (workflow-side parity)

Story `tsk-mossy-toolbar-recants` (epic: Automation triggers & workflows —
hardening from the 2026-12-12 live exercise; project prj-rainy-crayon-sings).
Branch `adis/dup-create-409` (worktree /workspace/lls-adis-2), based on
origin/main ea8accab6.

## The defect (live-verified 2026-12-12)

Creating a trigger whose name collides with an existing trigger's name (the
owner-scoped unique constraint `triggers_owner_name_uniq UNIQUE (owner_type,
owner_id, name)` from migration 000016) answered
`500 {"error":"failed to create trigger"}` — no reason, no remediation hint,
wrong status class (500 = "our fault" for a client-fixable collision).
Reproduced for BOTH source types (cron, webhook) and BOTH target shapes
(routine, workflow-target). The live evidence: /workspace/automation-exercise/
REPORT.md §Bugs 2 and ERROR-MESSAGES.md item 1. Workflows already answered the
same class correctly: `409 "a workflow with this name or slug already exists"`
(api/internal/handlers/workflows.go:343/487).

## The fix

One seam, one classification, no new read:

- `api/internal/handlers/triggers.go` — the create path classifies the store
  error BEFORE the generic fault response: `isTriggerNameCollision` reads the
  Postgres unique-violation code (SQLSTATE 23505) off the error the insert
  already carries (`errors.As` against the `interface{ SQLState() string }`
  shape — the imagefactory `isUniqueViolation` / pkg/workflows
  `isUniqueViolation` precedent, which tolerates both the *pgconn.PgError
  driver shape and wrapped/legacy shapes). A hit answers
  `409 {"error":"a trigger with this name or slug already exists"}` — the
  workflow handler's vocabulary, per the story contract. No pre-check read
  was added: the insert is the existence check.
- The message says "name or slug" to mirror the workflow side's wording
  exactly (the story's contract); the trigger constraint itself is name-only
  (triggers carry no slug column) — noted here and in the PR so the wording
  is a deliberate vocabulary parity, not a schema claim.
- Because the pod-automation surface (`/internal/v1/automation/triggers` →
  `PodAutomationHandler.TriggerCreate` → `h.triggers.UserCreate`) delegates
  straight into this handler, the MCP `trigger_create` surface (where the
  live repro fired) inherits the 409 with no second change site.

Deliberately NOT in scope (reported, not fixed): the trigger UPDATE path
(rename-to-collision) still 500s opaquely — the workflow update path has its
own 409 arm (workflows.go:487) and a follow-up story can mirror this fix
there; the story's scope is create-only.

## Born-red → green (the evidence)

Test file `api/internal/handlers/triggers_dup_name_409_test.go`, written
FIRST and watched red at the branch tip (commit aa755448e, pre-fix sources):
all four shape rows and the automation pin failed with exactly the live
defect (`expected: 409, actual: 500, body: {"error":"failed to create
trigger"}`); the case-variant pin failed at its byte-equal repeat; the
workflow-side 409 pin PASSED (by design — it is a regression guard, green
before and after).

After the fix (one commit later): all green.

- `TestTriggerCreate_DuplicateName409_AllShapes` — table-driven over all four
  create shapes (cron-routine, webhook-routine, cron-workflow-target,
  webhook-workflow-target): fresh-name create 201 first (the happy path
  pinned inside every row), byte-equal name again → 409 + the parity
  message. The store emulation is a `collisionStore` wrapper over the shared
  `mockTriggerStore` modeling ONLY the real constraint (SQLSTATE-23505
  PgError with `triggers_owner_name_uniq`), so the handler-level rows
  exercise the classification the production store produces.
- `TestTriggerCreate_NameCollision_CaseVariantSucceeds` — the collision is
  case-SENSITIVE today (the name check allows uppercase, the index compares
  byte-equal): "Case-Check" and "case-check" both create (documented
  behavior, NOT changed — the story says so), the byte-equal repeat 409s.
- `TestIsTriggerNameCollision` — the classification unit-tested with
  synthetic constraint-violation errors: 23505 true (raw, wrapped, legacy
  SQLState shape), 23503/23514/42601/plain/nil false.
- `TestWorkflowCreate_DuplicateName409_Unchanged` — the workflow-side 409
  pinned for the first time (it had NO test at all — "stays green" needed a
  guard to be verifiable): green on main, green on the branch.
- `TestPodAutomation_TriggerCreateDuplicateName409` — the live-repro surface
  (the MCP delegation path) carries the 409 and message through unchanged.

## Gates

`go test ./api/internal/handlers/...` green (full package, ~110s);
`go test ./api/... ./pkg/workflows/...` green; `go build ./api/...` clean;
`make fmt-check` clean.
