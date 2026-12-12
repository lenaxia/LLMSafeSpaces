# Worklog 1381 — orphaned-workflow webhook delivery: descriptive 410 + the failed fire row (tsk-thematic-verdict-wiggles)

**Worker**: adis-orphan-fixes (platform session sober-steeple-seizes)
**Worktree**: /workspace/lls-adis-3 — branch `adis/orphan-delivery` (from origin/main @ ea8accab6)
**Story**: tsk-thematic-verdict-wiggles — "P2: delivery to a trigger whose workflow was deleted fails with a misclassified 500 and leaves no audit row"
**Evidence pack**: /workspace/automation-exercise/ERROR-MESSAGES.md item 2, REPORT.md §C bug 3 (2026-12-12 live exercise)

## Root cause (verified in code, live-reproduced by the exercise)

`triggers.workflow_id` is FK `ON DELETE SET NULL` (api/migrations/000020_trigger_routine_fields.up.sql:21).
Deleting a workflow a webhook trigger still references therefore silently converts the
workflow-mode trigger into a TARGETLESS ROUTINE row by delivery time:

- `workflow_id` → NULL (the FK cleared it),
- `workspace_id` was never set (create refuses `workflowId`+`workspaceId` together; the
  pod-automation seam stamps only routine triggers),
- no routine payload (script is refused for workflow targets; the prompt belongs to the
  routine leg).

The receiver's fire section then falls into the routine branch, whose guard
`trigger.WorkspaceID == nil || *trigger.WorkspaceID == ""` answers

```json
500 {"error":"routine trigger missing workspaceId"}
```

— a message that misclassifies a workflow-mode trigger as a routine — and returns
BEFORE any fire row is minted, so `trigger_fires` shows no trace of the failed delivery.
The receiver's workflow-branch `GetWorkflow` error arm (the "loud missing-workflow path")
is unreachable for this class precisely because the FK already nulled the reference; it
answered the same bare `500 {"error":"target workflow not found"}` with no audit row for
the residue/race shape.

The scheduler and drain paths already mint failed `trigger_has_no_target` fire rows for
exactly this state (api/internal/workflows/engine.go:964 and :1645, hint naming the FK):
the webhook receiver was the only blind door.

## The fix (api/internal/handlers/webhook_receiver.go)

Two arms share one exit, `rejectOrphanedWorkflowDelivery`:

1. **The FK-nulled orphan** (workflow_id NULL, workspace_id NULL, no routine payload —
   `triggerCarriesRoutinePayload` is the classifier): the live-repro shape. The id is
   unrecoverable at delivery time (the FK cleared the trigger reference; the run cascade
   removed the history), so the message and the fire row name the missing target class.
2. **The dangling reference** (workflow_id survives, the store lookup misses — store
   lag/residue): the exact target is named, `target workflow <id> no longer exists`.

Both mint the fire row first — `status=failed`, terminal at mint,
`actionResult={"reason":"target_workflow_missing","workflowId":…(when known),"hint":…}`,
`action_type` mirroring the trigger's shape at fire time (`routine` for the targetless
row — the #1440 cron guard's vocabulary; `run_workflow` while the reference survives) —
then answer **410 Gone** (`{"error":"target workflow [id] no longer exists; delete or
retarget the trigger"}`).

- **Why 410, not 404**: the workflow existed and was deliberately deleted; "Gone" is the
  precise permanent semantic, 404 would read never-existed, and the receiver's own 404s
  mean hook-not-found. A 4xx also tells GitHub-style senders to stop (no retry storm).
- **The genuinely-routine targetless case** (a payload-bearing routine trigger whose
  workspace went missing — workspace_id is FK SET NULL too) keeps its own clear error,
  `500 {"error":"routine trigger missing workspaceId"}`, byte-identical: the
  misclassification ran exactly the other way, so the routine error stays routine.
- **Non-NotFound `GetWorkflow` errors** stay the platform's problem, not the fire's
  (#1473): `500 {"error":"failed to resolve target workflow"}`, no audit row, no
  accounting — the same ErrNotFound/infra split the scheduler's fireWorkflowTarget
  applies to the same lookup.
- **Stay armed (the recorded decision)**: no `IncrementTriggerFailures`, no
  `DisableTrigger` on this class — the deletion is a platform-state problem, not the
  trigger's health; failures stay visible in the audit, and the 410 already stops
  senders. The cron-sourced twin still accounts toward auto-disable (#1440: a cron has
  no external sender to stop — the circuit IS the stop); a deliberate per-source
  asymmetry.

## Tests (born-red at the branch tip, green with the fix)

`api/internal/handlers/webhook_receiver_orphan_test.go`:

- `TestWebhookReceiver_OrphanedWorkflowTarget` — the class-level table: the FK-nulled
  orphan (the live-repro shape) and the dangling-reference miss. Red on main for both
  rows (orphan: `500 {"error":"routine trigger missing workspaceId"}`, zero fire rows;
  dangling: `500 {"error":"target workflow not found"}`, zero fire rows) — the exact
  live-repro signature. Pins: 410, message naming the missing target, the failed fire
  row with the typed reason (+ the id when the reference survives), CompletedAt set, no
  minted run, and the stay-armed posture (failure count 0, never disabled).
- `TestWebhookReceiver_RoutineMissingWorkspace_KeepsOwnError` — the contrast class:
  500 + its own message, NOT the workflow message, no fire row (unchanged behavior).
- `TestWebhookReceiver_OrphanedTriggerWithPayloadStaysRoutine` — guards the classifier
  seam from the other side (a script-bearing targetless row stays routine).
- `TestWebhookReceiver_OrphanedWorkflowTriggerMessageShape` — the exact wire vocabulary.

Existing receiver suite untouched and green (valid-signature delivery, disabled-trigger
absorption + the auth-ordering pin, concurrent-run, body-mode mapping/validation/
auto-disable, envelope-static merge, non-JSON fallback, invalid-schema failed fire).

## Gates

- `go test ./api/internal/handlers/... ./api/internal/workflows/...` green (112.5s /
  87.6s); full `go test ./api/...` green.
- `make fmt-check` clean.
- Blast radius: exactly `api/internal/handlers/webhook_receiver.go` (+ its new test
  file, CHANGELOG, worklog, COORDINATE row). No engine/store/schema changes — the
  cron/drain paths already handle the targetless state; only the receiver door was
  blind.

## Reported-not-fixed (adjacent, out of scope)

- The FK SET NULL design itself means the trigger keeps no record of WHICH workflow it
  lost (the audit hint names the class, not the id; the run cascade removed the
  history). Surfacing dangling targets in `trigger_list` (the ledger's suggestion) is
  the natural follow-up — not in this story's scope.
- The genuinely-routine targetless delivery (workspace deleted under a routine trigger)
  still has no fire row — its own audit gap, deliberately untouched here (the story
  scopes the routine case to "keeps its own clear error").
- The disabled-trigger absorption (6b) runs before target resolution: a disabled
  orphaned trigger answers 202/skip rather than 410 — correct per the #1834
  absorption discipline; noted so the asymmetry is a documented choice.

## Round 1 — review remediation (finding orphan-dead-payload-misclassified)

The round-0 review (head b8502eaf, verdict CHANGES_REQUESTED) probe-verified a
false premise in the orphan-vs-routine classifier: create/update stored
`prompt`/`agent`/`scriptPath` on workflow targets unconditionally (only the
inline #1812 `script` object was refused), so a workflow-mode trigger created
with a prompt became an **orphan-with-payload** after the FK SET NULL'd
workflow_id — and its delivery fell into the routine branch: the same
misclassified 500 and zero fire rows, for an API-permitted shape.

### The remediation (the reviewer's prescription)

1. **Create gate** (triggers.go, beside the #1812 script gate):
   `workflowId` + any of prompt/agent/scriptPath → 400
   `prompt/agent/scriptPath require a routine target — a workflow-mode
   trigger's DAG carries its own nodes and never runs the routine leg; drop
   them or use workspaceId`.
2. **Update gate** (`validateUpdateRoutinePayloadConflict`, the
   `validateUpdateScriptConflict` analog, on the POST-PATCH MERGED view):
   a patch that would leave the payload on a workflow target 400s in either
   direction — payload onto a DAG target, or retargeting a payload-bearing
   routine to a DAG (the message carries the update-path remedy: clear them
   or drop the workflowId patch). The gate fires ONLY on patches that touch
   the payload or the workflow target — an unrelated patch (enable flip,
   rename) on a legacy orphan-with-payload row never re-validates stored
   state (the #1442/#1467 stay-editable discipline; pinned in
   `TestTriggerUpdate_StoredTargetNotRevalidated`'s legacy-zombie fixture,
   which now doubles as the discipline's pin for this class). The
   payload-CLEARING patch is the repair path; retarget+clear in one patch
   migrates a payload-bearing routine to a DAG.
3. **Receiver: the ambiguous class** (`rejectTargetlessTriggerDelivery`):
   a payload-BEARING targetless row cannot self-classify (genuine routine
   missing workspace — its workspace_id FK is ON DELETE SET NULL too — or a
   legacy pre-gate orphan whose dead prompt survived). It takes the union
   exit: 410 with the honest message (`trigger has no target — the workflow
   it referenced was deleted or its workspace is gone; delete or retarget
   the trigger`) and the failed fire row carrying the ENGINE's own
   vocabulary for exactly that row (`reason: trigger_has_no_target`, hint
   `workflow deleted (FK set null) or routine missing workspace_id` —
   #1440/#1473 audit parity). Stay armed (same decision, same rationale).
   The retired arm: the pre-fix 500 `routine trigger missing workspaceId`
   no longer exists on the receiver — every targetless row answers 410 and
   mints its audit row (the genuine-routine case moves from an un-audited
   500 to the audited union 410; pinned distinct from the workflow-class
   message).

### Round-1 pins

- `TestWebhookReceiver_OrphanWithDeadPrompt_ReviewRound1` — the finding's
  probe shape: 410 + failed fire row, never the routine 500, never zero rows.
- `TestWebhookReceiver_TargetlessWithPayload_UnionClass` — prompt/scriptPath/
  agent variants: the union message, the engine-vocabulary fire row,
  distinctness from the workflow class, stay-armed, no run.
- `TestTriggerCreate_WorkflowTargetRefusesRoutinePayload` — create gate
  (prompt/agent/scriptPath alone and combined) + the two happy paths
  (workflow target without payload; routine target with payload) proven
  not over-blocked.
- `TestTriggerUpdate_WorkflowTargetPayloadConflict` (+ `_Message`) — update
  gate both directions, the clear-payload repair path, the unrelated-patch
  exemption, the routine-target payload patch unaffected.

### Pre-existing fixture adjustments (contracts unchanged, commented in place)

The boundary gates change real API behavior, and four pre-existing test
fixtures rode the pre-gate shape incidentally:
- `TestTriggerUpdate_WorkflowTargetContract` — seed rows drop the incidental
  `Prompt: "p"` (this test pins the #1519 workflow-existence arms); the
  de-opt subtest's prompt-rename vehicle on a ghost row becomes the
  prompt-CLEARING repair (its #1442 intent — non-mapping patches on stored
  ghosts stay editable — is preserved and the repair path gained a pin).
- `TestTriggerUpdate_TargetPresenceGuard` — the DAG fixture drops its
  incidental prompt; the workspace→workflow swap subtest migrates by
  retarget+clear in one patch (the swap contract it pins is untouched).
- `TestTriggerUpdate_NonexistentWorkflow_Named400` /
  `TestTriggerUpdate_CrossOwnerWorkflow_Named400` — the payload gate sits
  before the existence arm (the #1812 analog placement), so the retarget
  fixtures drop their incidental prompt; the pinned contracts (the named
  400s) are unchanged.
- `TestPodAutomation_TriggerUpdateWorkflowTargetGating` — the final retarget
  step migrates by retarget+clear (the automation-surface gating contract
  is unchanged; the migration path gained a live pin through the seam).

### Gates

`go test ./api/internal/handlers/... ./api/internal/workflows/...` green;
`make fmt-check` clean. The SDK Contract Tests red on round-0's head
(run 48945467787) was a runner-side Maven Central HTTP 429
(`Could not transfer artifact ... maven-resources-plugin ... HTTP Status:
429`) — a network failure in a lane this Go-only diff cannot reach;
expected to pass on the re-run. govulncheck GO-2026-7052 is the known
environmental red on every run (the queued Go/x-net bump story).

### Round-1 Lint remediation

The Lint lane reddened twice on the remediation head:
1. worklog-number uniqueness — the merged #2297's ledger sweep had taken 1380;
   this worklog renumbered to 1381.
2. gocyclo (the repo ceiling is 65; main's create/update sat at exactly 65):
   the round-1 gates pushed both to 69. Extracted per the repo's own
   precedent ("Extracted from update() — the function exceeded the repo's
   gocyclo ceiling", validateUpdateScriptConflict):
   - create: `validateCreateRoutinePayloadRules` — the #1812 script gate +
     the round-1 payload gate, moved verbatim into one helper;
   - update: `needsStoredRow` — the fetch-row decision (sourceConfig/enabled/
     target/memory-capture/script/payload terms) extracted verbatim.
   Post-extraction: create 64, update 62. Behavior identical (the gates and
   the fetch condition moved, not changed).
