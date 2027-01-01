# Worklog: per-entry materialize skip reasons on the Workspace secretsDelivery status (#2759 item 3)

Story `tsk-crystal-bloom-refrains`, the follow-up to PR #2765. Refs #2759.

## The problem

agentd's materializer skips any batch entry it cannot apply. The issue's
example is an MCP server named `LiteLLM`, which fails
`validation.ValidateSecretName`. The skip was reported only by
`reportResult` on the init container's stderr. Nothing appeared on healthz,
in the CRD, or in the console.

## What changed

- **agentd:** both materialize paths (the boot `materialize` subcommand and
  the reload `applySecretsBatch`) write the non-materialized set to
  `<secrets-env>.materialize-skips.json`:
  - each record carries type, name, outcome and the redacted reason;
  - at most 32 entries, each reason at most 256 runes;
  - a clean run removes the file.
- **healthz:** reads the marker into a new `materializeSkips` field. Like
  `configConflicts`, each record also becomes a warning line. It never
  affects `Healthy`.
- **Controller:** mirrors the field into
  `status.secretsDelivery.skippedEntries`, capped at 32, with the same
  evidence rule as `configConflicts`. A clean scrape clears it, and an
  unreachable or unhealthy pod clears the whole surface. The warning lines
  already reach the AgentHealthy condition message.
- **CRD:** `skippedEntries` is added to `helm/crds/workspace.yaml` (with
  `maxItems: 32`) and to the flux mirror. Deepcopy is regenerated.

## Decisions

- **A file marker rather than in-memory state.** The boot materialize runs
  in the init container, a different process from the healthz server. The
  rev anchor already uses the same beside-the-secrets-env coordinate.
- **Skipped and failed outcomes are both reported.** Both mean an entry did
  not land.

## Tests

- `cmd/workspace-agentd/materialize_skips_test.go`:
  - a real `Materializer` skips `LiteLLM`, the marker records it, and
    healthz serves the field and the warning;
  - a clean run clears the marker;
  - the boot subcommand writes the marker;
  - the bounds hold, and an absent or corrupt marker counts as no evidence.
- `controller/internal/workspace/health_config_conflict_test.go`: the
  skip set is mirrored into `skippedEntries` and the condition message, a
  clean scrape leaves the field empty, and the cap holds.
