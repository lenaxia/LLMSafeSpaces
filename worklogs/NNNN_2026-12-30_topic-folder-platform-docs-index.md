# Worklog — topic-folder platform docs, version-stamped index, first-trigger note

2026-12-30 · branch `feat/docs-index` · PR #2724 · tsk-tidal-windmill-greets

Owner decisions 2026-12-29: no trigger lint or gating; after a workspace's
first trigger, `trigger_create` points at `/sandbox-runtime/docs/README.md`;
the docs get a SKILLS.md-style index covering all platform docs; docs ship
with the release (the agentd binary), never from the web.

## Assumptions checked

- The delivery mechanism stays: `docs/automation/` is the source of truth,
  agentd `go:embed`s a byte-identical copy, init-fs materializes it under
  `$runtimeDir/docs/` at boot. Now one tree (`embedded_docs/`), one embed,
  one whole-tree drift pin, instead of three separate embeds.
- `$runtimeDir/docs` is platform-owned tmpfs, so replacing old real files
  and directories at the legacy paths with symlinks is safe.
- The agentd build version is `pkg/version` (ldflags-stamped in the agentd
  Dockerfile); `version.String()` is the same identity `/v1/healthz` shows.
- "The workspace's triggers": the pod list route returns the OWNER's
  triggers across workspaces (`TriggersHandler.UserList`), so the count
  filters: a routine's `workspaceId`, or a workflow trigger whose
  workflow's `targetWorkspaceId` is this workspace (the workflow list is
  fetched only when needed). Create responses are the trigger object, or
  `{trigger, webhookUrl}` for webhooks (`triggers.go` create).
- `trigger_create` for both opencode and pi rides agentd's
  `mcpAutomation` (API loopback client, not harness-keyed).
- The admin prompt's platform tier source is `types.DefaultPlatformPrompt`;
  an admin-saved row overrides it, so existing instances with a saved row
  will not get the new line.

## Decisions

- Folders: `sprint-board/`, `workflows/`, `triggers/`, `ci/` (ci-event-delivery
  is now embedded too, so the index can point at it in the pod).
  `idempotency-and-gates.md` stays in `workflows/` (its header and
  cross-refs are workflow-catalog) and the triggers README cross-links it.
- Legacy redirects (symlinks) for one release: `legacyDocRedirects` in
  `gate_docs.go`; delete in the next release.
- The note is a top-level `"note"` JSON field (the response stays JSON);
  any list/parse failure means no note, never an error.
- Pattern 4 now catches only transient external error classes around the
  fetch; handler bugs raise and count toward auto-disable.

## Tests run

- `go test ./cmd/workspace-agentd/ -skip 'TestPiRefreshEnv|TestSupervisePiSubprocess'`
  green (the skipped pi tests fail identically on origin/main in this sandbox).
- `go test ./pkg/mcp/ ./pkg/types/ ./api/internal/services/prompt/ ./tests/ghaworkflows/` green.
- `golangci-lint run ./cmd/workspace-agentd/... ./pkg/types/...` 0 issues; `make fmt-check` clean.
