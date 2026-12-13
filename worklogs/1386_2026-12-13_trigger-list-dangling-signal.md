# Worklog 1385 — trigger_list surfaces the dangling-workflow signal (workflowDeleted) (tsk-fragrant-elephant-puzzles)

**Worker**: pi agent (task tsk-fragrant-elephant-puzzles, claim 56ef764c)
**Worktree**: /workspace/lls-follow-2 — branch `adis/dangling-signal` (from origin/main @ f2d1d4d6c)
**Story**: tsk-fragrant-elephant-puzzles — "trigger_list renders dangling workflow targets with no signal — surface the orphan state"
**Background**: PR #2295 (tsk-thematic-verdict-wiggles) fixed the orphaned-workflow DELIVERY path (descriptive 410 + the failed fire row) and left this reported-not-fixed residue.

## Root cause (verified in code; the repro is PR #2295's own class)

`triggers.workflow_id` is FK `ON DELETE SET NULL` (api/migrations/000020_trigger_routine_fields.up.sql).
Deleting a workflow a trigger still references silently converts the workflow-mode trigger
into a targetless row: `workflow_id` NULL (the FK cleared it), `workspace_id` NULL (create
refuses `workflowId`+`workspaceId` together), no routine payload (the #2295 boundary gates
refuse `prompt`/`agent`/`scriptPath`/`scriptHandler` on workflow targets — post-gate rows
cannot carry both shapes).

Every existing signal speaks only at DELIVERY time: the receiver answers the descriptive
410 + mints the failed fire row (PR #2295), the cron and drain paths mint
`trigger_has_no_target` fires (engine.go #1440 / #1473 gap 1). `trigger_list` — the
surface an owner checks FIRST — rendered the row as a normal trigger. A quiet trigger
that never fires showed nothing anywhere until the first fire.

Repro (born-red on main, `api/internal/handlers/trigger_list_dangling_test.go`): seed
workflow+trigger, delete the workflow (the store row shape: `workflow_id` NULL'd),
`GET /api/v1/me/triggers` — no signal anywhere in the entry.

## The fix (api/internal/handlers/triggers.go + pkg/types/workflows.go)

`TriggerResponse.workflowDeleted` (bool, `omitempty` — absent on every healthy row),
computed in `triggerRowToResponse` — the one projection every surface (list, get,
create, update) already shares — via `triggerWorkflowDeleted(r)`:

```go
r.WorkflowID == nil && r.WorkspaceID == nil && !triggerCarriesRoutinePayload(r)
```

the same sound classification the receiver applies at delivery time. The single
GET surface carries it too (same projection), so an owner inspecting one row sees
the state, not just the list reader.

## The recorded decision: read-time, not a delete-time record

- **Read-time from the row's own shape.** The FK ON DELETE SET NULL already IS the
  delete-time record: the NULLed `workflow_id` is the fact the projection needs, so
  the signal is derived at read time with **zero extra reads** — no LEFT JOIN (a set
  `workflow_id` is FK-anchored to a live row and never needs re-resolution), no cached
  flag to drift, no migration. Always current by construction.
- **The delete-time record alternative (a schema change — e.g. a `workflow_deleted_at`
  column written at delete time)** was considered and rejected for this story: it adds
  a migration + a write path for information the FK already encodes, and it can drift
  (a backfill or a missed write silently de-synchronizes the flag from the FK truth).
  If read cost ever matters (it does not here — the check is three nil/empty
  comparisons on columns already read), a delete-time record is the follow-up.
- **Specificity (the contrast pin):** the payload-bearing targetless row — the
  genuinely-routine/legacy AMBIGUOUS union arm from #2295 — is deliberately NOT
  flagged: the row cannot self-classify (routine whose workspace went missing, or
  legacy pre-gate orphan-with-prompt), and the signal stays specific to the
  workflow-target-lost shape. Healthy rows (a surviving `workflow_id`, or a
  `workspace_id`) are never flagged.

## Surfaces that document the field

- **MCP `trigger_list`** (pkg/mcp/workflow_tools.go): the tool description documents
  `workflowDeleted` — the tool text is what an agent greps; the drift pins in
  `pkg/mcp/server_test.go` require it. The tool output is a pass-through of the API
  response, so the field flows with no second change site.
- **OpenAPI `Trigger` schema** (sdks/openapi.yaml) and the **TS SDK** `TriggerResponse`
  interface (sdks/typescript/src/client.ts): the optional field with the same
  read-time/dangling explanation.
- **docs/api/mcp.md**: the trigger_list row documents the flag (the repolint
  docs↔registry parity test keeps the tool table honest).

## Tests (born-red on main, green with the fix)

`api/internal/handlers/trigger_list_dangling_test.go`:

- `TestTriggerList_OrphanedWorkflowTarget_SurfacesWorkflowDeleted` — the live-repro
  shape: the orphan entry carries `workflowDeleted: true`; the healthy workflow-mode
  and routine entries carry NO key (absent, never a bare false). Red on main (the key
  was absent on the orphan row).
- `TestTriggerGet_OrphanedWorkflowTarget_SurfacesWorkflowDeleted` — the single-row
  view surfaces the same signal (same projection). Red on main.
- `TestTriggerList_UnionArmRoutineShape_NotFlagged` — the contrast pin
  (acceptance criterion): the payload-bearing targetless row over prompt/agent/
  scriptPath/scriptHandler/legacy-orphan variants is NEVER flagged.
- `pkg/mcp/server_test.go` — the trigger_list description drift pins (the field name
  + the detection guidance must stay in the tool text).

## Verification

- `go test ./api/internal/handlers/ ./pkg/mcp/ ./pkg/types/ ./pkg/workflows/` — green.
- `make fmt-check` — clean; `golangci-lint` (v2.13.1, the CI pin) on the touched
  packages — 0 issues; the full-repo run — 0 issues.
- The existing trigger suites (create/update/list/get/delete, the #2295 receiver
  orphan suite) are untouched and green — the projection change is additive.

## Round 1 — review remediation (finding fire-410-cron-claim, docs-truth, advisory)

The AI reviewer approved round 0 with one advisory: the new doc text said "every
fire of it fails with 410", but the flag covers orphans of ALL source types and
410 exists only on the WEBHOOK receiver path — a cron/schedule-source orphan
fires through the engine and mints a failed `trigger_has_no_target` fire row
(engine.go #1440 / #1473), no 410 anywhere. Remediated by rewording the four
doc surfaces (pkg/mcp/workflow_tools.go, docs/api/mcp.md, sdks/openapi.yaml,
sdks/typescript/src/client.ts) to the per-source vocabulary — "every fire fails:
a webhook delivery answers 410 Gone, a cron/schedule fire mints a failed
`trigger_has_no_target` fire row" — and extending the drift pin
(`assert.NotContains ... "fails with 410"` + the `trigger_has_no_target`
assertion) so the flattening cannot regress.
