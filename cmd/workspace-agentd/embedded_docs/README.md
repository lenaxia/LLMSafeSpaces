# Platform docs — index

Platform version: `@@PLATFORM_VERSION@@`

These docs ship inside this workspace's agentd binary and match this
workspace's platform version: the same release as the MCP tools whose
descriptions point here. The repository's `main` branch on GitHub may be
newer or older than what this workspace runs, so prefer these files over
any copy on the web.

In a workspace pod this tree lives at `/sandbox-runtime/docs/`. Every
topic folder below has its own `README.md` with the same three parts:
what the folder is for, when to read it, and its files in reading order.

## Topic folders

| Folder | What it is for | Read it when |
|---|---|---|
| `sprint-board/` | Writing, driving, reviewing and inheriting Sprint Board stories: process rules, lifecycles, board shapes, one worked story per use case. | Before `board_create_story` or `board_import_plan`, before writing a charter, or when a story bounces or lapses. |
| `workflows/` | Building workflow DAGs (script, agent, http, condition nodes) and wiring them to triggers: placeholder rules, inputSchema enforcement, re-fire safety, canonical DAGs. | Before `workflow_create`, before wiring a trigger to a workflow, or when a run fails validation or renders a prompt wrong. |
| `triggers/` | Trigger gate scripts (the inline `script` that decides whether a fire proceeds) and the rules for a trigger that keeps firing for months. | Before your first `trigger_create`, before adding a gate script, or when `trigger_fires` shows skipped, failed or auto-disabled fires. |
| `ci/` | The CI event-delivery fault class: pushed pull-request heads that get no CI runs at all, the evidence, and the mitigations. | When a pull request's head shows no checks at all (absent, not failing or pending). |

## Files, in reading order

`sprint-board/`
1. `README.md`
2. `process-discipline.md`
3. `lifecycle-happy-path.md`, `lifecycle-fail-bounce.md`, `lifecycle-salvage.md`
4. `shape-single-story.md`, `shape-epic-plan.md`, `shape-prelim-story.md`, `shape-reviewer-checkable.md`
5. The use-case examples: `code-story.md`, `research-story.md`, `creative-writing-story.md`, `data-analytics-story.md`, `data-post-processing-story.md`, `batch-content-ops-story.md`

`workflows/`
1. `README.md`
2. `placeholder-rules.md`, `inputschema-gotchas.md`, `idempotency-and-gates.md`
3. The canonical DAGs: `weekly-research-digest.md`, `threshold-alert-summary.md`, `change-event-relay.md`, `content-batch-descriptions.md`, `data-pipeline-export.md`, `manual-chapter-pass.md`
4. `patterns-drift-validator.md`

`triggers/`
1. `README.md`
2. `gate-script-patterns.md`
3. `operational-triggers.md`

`ci/`
1. `README.md`
2. `ci-event-delivery.md`

## Finding things

The Sprint Board and workflow examples each start with a greppable
header. `grep -h '^Description:' /sandbox-runtime/docs/*/*.md` prints a
one-line catalog of every example.
