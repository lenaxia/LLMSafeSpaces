# Workflows — worked DAG patterns

**Purpose.** How to build workflow DAGs (the four node types: script,
agent, http, condition) and wire them to triggers: the placeholder rules,
the inputSchema enforcement map, re-fire safety, and canonical DAGs for
every trigger wiring.

**When to read.** Before `workflow_create` or wiring a trigger to a
workflow with `trigger_create` (`workflowId`), and when a run fails with
`validation_error` or a prompt renders wrong. Each file starts with a
greppable header; `grep '^Description:' *.md` here is the one-line
catalog.

**Files, in reading order:**

1. `placeholder-rules.md`: how agent-node prompt placeholders resolve.
2. `inputschema-gotchas.md`: which runs are validated, and the mismatches that fail them.
3. `idempotency-and-gates.md`: at-least-once delivery, marker dedup, and
   where gate scripts fit (with `../triggers/gate-script-patterns.md`).
4. The canonical DAGs (read the one closest to your wiring):
   `weekly-research-digest.md` (cron), `threshold-alert-summary.md`
   (webhook, envelope input), `change-event-relay.md` (webhook, body
   input), `content-batch-descriptions.md` (webhook, mapped input),
   `data-pipeline-export.md` (cron with http nodes),
   `manual-chapter-pass.md` (manual `workflow_run`).
5. `patterns-drift-validator.md`: the weekly workflow that checks these examples still hold.
