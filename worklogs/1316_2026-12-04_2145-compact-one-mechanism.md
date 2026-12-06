# Worklog: #2145 — /compact's unimplemented action root-caused to the capability gate; both compaction paths aligned on ONE mechanism

Task `tsk-junior-magnet-plumbs` (epic: Board reliability round 3 — lease
ladder v3 implementation, sensor consolidation; frontend/api lane). The
user-facing `/compact` slash command failed with `unimplemented` while the
MCP compaction tool worked on the same sessions — two parallel paths, one
broken. This lane root-caused the split, aligned both paths on the working
mechanism, and audited the full slash-command surface.

## Root cause (the unimplemented hop)

The failure is agentd's capability gate — BEFORE the harness is called:

1. Frontend: `slashCommands.ts` posts `{"compact":{}}` to
   `POST /workspaces/:id/sessions/:id/actions`. Correct.
2. API proxy: `proxy_actions.go` forwards the union verbatim to the pod's
   Act op. Correct (pinned by `TestSessionAction_UnionForwardedVerbatim`).
3. **The hop**: `sessionstate/actions.go` `act()` refuses any verb the
   boot capability report does not declare → `notSupported` →
   `connect.CodeUnimplemented` → the API maps it to 501 `not_supported`.
4. Why undeclared: the report comes from `opencodeActionSurface`, which
   declared `action.compact` only when `probeActionRoutes` measured the
   V2 `POST /api/session/:id/compact` route as present. Pinned opencode
   1.18.15 does not serve it (503 — the finding `mcp_tools.go` already
   documents for the MCP path). So the verb never entered the report.
   Even past the gate, the actor's Compact arm posted that same dead V2
   route.
5. Why the MCP tool worked: `mcpCompact` compacts via the V1 summarize
   route `POST /session/:id/summarize` (`loopback.go`
   `SessionSummarize`) — never V2.

## What shipped (PR #2147, branch fix/2145-compact-action)

- **ONE mechanism** — `compactSession` (`cmd/workspace-agentd/compact.go`):
  the V1 summarize route; model default = the session's current model;
  busy → detached run-at-boundary fire (the caller returns immediately),
  idle → synchronous. `mcpCompact` delegates to it (byte-compatible
  behavior, presentation kept in the wrapper); the opencode actor's
  Compact arm calls the same function. No ABI schema change — the frozen
  union and the empty `CompactResult{}` ride unchanged.
- **Declaration**: `ACTION_TYPE_COMPACT` declared unconditionally in the
  boot capability report (the V1-route confidence class the #1372
  sessions verbs established); `probeActionRoutes` drops the compact leg
  (switchAgent stays probed). A 404 from the summarize route surfaces as
  connect `CodeNotFound` (the typed pass-through class).
- **Audit**: every composer slash command tested end-to-end (table in the
  PR body with evidence per row). `/help`, `/model`, `/rename`, `/new`,
  `/abort` all work; `/compact` was the one broken command. The
  ai-comment workflows' GitHub command footer is a different surface —
  noted, deliberately untouched. No deferred user-relevant commands
  remained (nothing to file issues for).

## Born-red pins

- `compact_action_e2e_test.go` — the full agentd chain through PRODUCTION
  wiring (`newStateAuthority`: real probe, real report, real actor)
  against a V1-only harness (the 1.18.15 shape): the gate no longer
  answers unimplemented and the compaction lands on the wire
  (`TestAuthorityAct_Compact_EndToEnd`); busy schedules at the turn
  boundary without blocking Act (`_BusySchedules`).
- `TestOpencodeActor_Compact_V1SummarizeRoute` / `_BusyScheduled` /
  `_NotFoundTyped` — the actor's compact wire shapes, the detach, and the
  typed 404; the declaration/probe tests now pin compact unconditional
  (absent V2 routes no longer matter).
- `slashCommands.wiring.test.ts` — the frontend action-wiring layer: each
  command's run() through the REAL api adapters with only `fetch`
  stubbed — exact method/URL/body (the `{"compact":{}}` union member on
  the actions route; the PUT title body), the nested-501 error rendering
  through the real `ApiClientError`, plus a registry-completeness check
  (a command added to `SLASH_COMMANDS` without a wiring pin fails).
- Pre-existing legs cited as evidence: the API union-forward pin
  (`proxy_actions_test.go`), the abort/title/new route pins
  (`proxy_sessions_act_test.go`, `router_frontend_workspace_test.go`),
  the MCP compact suite (`TestMCPCompact_*`).

## Verification

- `go test ./cmd/workspace-agentd/...` green (only the pre-existing
  env-dependent `TestSupervisePiSubprocess_*` failures — reproduced on
  `origin/main`, untouched by this PR); `go vet` + `make fmt-check` clean.
- Frontend: full `vitest run` green (244 files / 2816 tests);
  `tsc --noEmit` clean.

## Notes for reviewers

- The compact action's HTTP result is the ABI's frozen empty
  `CompactResult{}` — scheduled-vs-compacted is NOT distinguishable at
  the action surface (by design; the schema is frozen). The frontend's
  notice text was updated to cover both outcomes ("runs when the current
  turn ends (or now if idle)").
- The busy-path detach uses `context.WithoutCancel` — the API request
  that carried the action may complete before the compaction runs at the
  turn boundary; the harness's compaction events land on the stream the
  same way the MCP tool's do.
