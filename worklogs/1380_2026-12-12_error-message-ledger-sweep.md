# 1380 — Error-message ledger sweep: the automation surface

Story `tsk-fallow-pamphlet-pearls` (epic: Automation triggers & workflows —
hardening from the 2026-12-12 live exercise; project prj-rainy-crayon-sings).
Branch `adis/err-sweep` (worktree /workspace/lls-adis-4), based on
origin/main ea8accab6, then rebased onto 341b3fc2 (post-#2296/#2294) with no
conflicts.

## The contract

The 2026-12-12 exercise (REPORT.md + ERROR-MESSAGES.md, the ledger) graded
the trigger/workflow automation surface. This story is the ledger's quality
sweep: items 1–6 fixed with exact-message pins, item 7's four dead-code/
contract cleanups each fixed or justified. The bar the gate-script validators
set (field path + contract + got-type + remediation) is the target voice.

## Ledger item map (the PR walks the same list)

1. **Gin-internals leak on trigger create** — `Key: 'CreateTriggerRequest.Name'
   Error:Field validation for 'Name' failed on the 'required' tag` answered a
   caller for an empty name. The DTO's binding tags are gone; the handler's
   `validateTriggerCreateFields` answers platform messages ("trigger name is
   required", "sourceConfig is required", "invalid source type"); malformed
   bodies route through the codebase's `bindingErrorResponse` on create AND
   update — no validator/struct-path internals anywhere (a negative
   marker-scan test enforces the class, both verbs).
2. **Body-mode misclassification** — cron+`inputFrom:"body"` answered
   "input mapping requires a workflow target", which never says what is wrong
   with body mode. V2 now runs before V1 and answers one combined message:
   `inputFrom "body" requires a webhook trigger with a workflow target
   (workflowId); it is not valid for cron sources or routine targets`.
3. **sourceType patches silently ignored** (200, nothing applied) — the raw
   body probe mirrors the `targetWorkspaceId` create-only guard (camelCase +
   snake_case) and answers `400 sourceType is create-only: a trigger's fire
   source (cron/webhook) defines its identity — delete and recreate the
   trigger`.
4. **http-node failures bucketed as script failures** — http nodes dispatch
   through the scriptwrap envelope, so agentd reports them with the runtime's
   `script_failed`. executeNode remaps it to `http_request_failed` at the run
   surface (node-run error_code + run detail) for http nodes only; script
   nodes keep `script_failed`; the underlying error text is preserved
   verbatim; the transient-retry classification still reads agentd's raw
   code (a wrapped opencode 500/502/503 stays retryable either way).
5. **Terse concurrent-run 409** — `{"error":"already_running"}` now also
   carries `runId` (the in-flight run, attached by the store on the unique
   violation via `ConcurrentRunError`/`InFlightRunID`) + a poll hint; a
   lookup failure degrades to the bare sentinel shape (same 409, no runId).
6. **GET on the hook URL 404'd like an unrouted path** — the receiver
   registers the OpenAPI path-method set and the handler's method guard
   answers 405 + `Allow` + a sender hint before any store access. The six
   guard operations are documented in sdks/openapi.yaml (the router-contract
   test forced the spec side; CONNECT/TRACE stay unrouted — not OpenAPI
   path-item methods).
7. **Dead code / contract drift, fix-or-justify each**:
   - `unreachable_node` validation REMOVED (and `bfsReachable`): provably
     unfireable — after the dangling-edge and cycle gates (both early
     returns), every node's backward chain of incoming edges must terminate
     at an in-degree-0 node (a start), so every node is reachable from some
     start; a node with no incoming edge IS a start and trips
     `multiple_starts` first. The old "unreachable" test case actually
     minted `multiple_starts`; it is now pinned to exactly that.
   - `timed_out`/`output_oversize` REMOVED from the run error-code
     vocabulary: no emitting path (node timeouts surface as node_failed with
     agentd's per-node timeout detail; script outputs are uncapped by
     design — 3MB verified live). Implementing caps is a behavior change
     beyond this sweep; the DB CHECK stays a documented superset.
   - Two-envelope create response (webhook wraps + `webhookUrl`, cron bare):
     WONTFIX, documented and pinned by test — unifying is a breaking wire
     change for raw-API consumers; any future unification must be conscious.
   - `workflow_create`'s spec_yaml description claimed "YAML is converted
     server-side to canonical JSON": FALSE — both copies (pkg/mcp + the
     platform MCP tool) now state verbatim storage, both pinned.

## Born-red → green (the evidence)

Commit 148b0a8 is the failing test set, watched red at the branch tip
pre-fix: the item-1 table reproduced the live leak byte-for-byte
(`Key: 'CreateTriggerRequest.Name' …'required' tag`) plus the struct-path
leak on JSON-array bodies; the item-2 rows failed on the combined message;
the item-3 rows failed 200-vs-400 (the silent no-op reproduced); the
item-4 pin failed with `script_failed` where `http_request_failed` is
demanded; the item-5 pin failed on the missing runId; the item-6 rows failed
404/500-vs-405; the 7b/7d pins failed on the still-present vocabulary
values/conversion claim. Items 7a/7c are removal/documentation pins (no
behavior change — the dead code never fired, the envelope contract is
unchanged), green by design before and after.

## Review round 0 (the two findings, both folded)

- **test-integrity (rule:14)**: the store-side enrichment had zero
  automated execution per round 0's claim — the handler pins mock the
  store, and ci.yml's test job runs no PG. Fixed by
  `TestCreateWorkflowRun_ConcurrentRunErrorAttach` +
  `TestInFlightRunID_StatusSet` in the PG-gated suite (errors.As the typed
  error, ActiveRunID equality, the queued/running/terminal vocabulary).
  Round 1 corrected the premise: the secrets-integration lane's
  pre-existing Epic 64 step ("Run -tags=integration tests for
  pkg/workflows") already executed this package in CI — a step this PR
  briefly duplicated and then dropped (review round 1, style rule:2).
  The new tests alone close round 0; no workflow change was needed.
- **style (rule:9)**: this worklog.

## Gates

`go test ./api/... ./pkg/...` 0 failures; `go test ./cmd/workspace-agentd
-run TestMCP` green; the PG-gated store suite green against a live PG 16;
`make fmt-check` clean; golangci-lint v2.13.1 clean over
api/pkg-touched/agentd trees — including main's open Lint failure (gocyclo
66 on `TriggersHandler.create`, the #2294 review's style finding) which this
PR fixes via the `validateTriggerCreateFields` extraction. govulncheck fails
on GO-2026-7052 (x/net v0.62.0, indirect, 0-line go.mod diff vs main — a
main-inherited advisory; noted in the PR, not bumped: a dependency bump is
outside the story's blast radius).

## Deliberately NOT in scope (reported, not fixed)

- The webhook receiver's own `already_running` 409 (to external senders)
  stays terse: its skipped-fire row already records the reason, and ledger
  item 5 names the manual `workflow_run` site.
- The receiver's `GetTriggerByID` missing-row path answers 500 (it can only
  happen for a webhook row whose trigger was deleted — the orphan-delivery
  story, tsk-thematic-verdict-wiggles, owns that surface).
- x/net v0.62.0 → v0.64.0 (GO-2026-7052): a dependency bump belongs to its
  own change; main inherits the same failure.
