# Worklog: opencode 2.x only — refuse 1.x at startup, constant generation latch (PR 1)

Story `tsk-daring-council-greets`, PR 1 of the 1.x collapse (stacked on
#2772). Owner decision 2026-12-31: opencode 1.x support is removed.

## What changed

- agentd `server_generation.go`: `refuseUnsupportedServerGeneration`
  replaces `pinServerGenerationWhenKnown` / `reverifyServerGenerationWhileV1`
  / `resolveServerGeneration` and the `agentdServerGeneration` latch. 1.x
  evidence on `/api/info` held unbroken for 10 s logs a FATAL line and
  exits 1; a 2.x answer ends the check; an unanswered harness gives up
  after 180 s without refusing (health checks own it). No-op for pi.
- `OpenCodeClient.serverGenerationV2` and `ocAskGeneration.v2` return true.
- opencode: `Client.isV2Server` returns true; `resolveWorkspaceClient`
  refuses a non-2.x pod (`ErrUnsupportedGeneration`);
  `WithServerGeneration` / `PinServerGeneration` / `withServerGeneration`
  deleted. The integration harness's download fallback is 2.5.1.
- 2.x gaps the test conversion surfaced, fixed minimally: typed
  `HTTPStatusError` / `ErrTurnUnparseable` from `promptRawV2`; a tagged 404
  on `postModel` is `SessionNotFoundError`; `modelCatalogV2` only knows the
  image capability when `capabilities.input` is present; the `running`
  active-map word is a live turn (`session_status_vocab.go`); the MCP
  `session_list` filters run on the 2.x `{data,cursor}` page's `data`;
  `harnessStatusOf` keeps the frozen "opencode returned N" wording for the
  engine's 5xx retry.
- Tests: 1.x-purpose rows deleted; V1-fake rows converted to the 2.x wire
  (shared fakes in `helpers_test.go`, `oc_v2_fake_test.go`,
  `opencode_v2_{store,models}_fake_test.go`, agentd's `fakeAgent`).
- CI: the 1.18.35 #1722 leg (ci.yml `origin-plugin-pin`, flake-nightly's
  `abort-1722`) and `abort_busy_clear_1722_integration_test.go` removed.

## Follow-ups found (not in this PR)

- `historyFromV2Store` fails the whole page on one malformed record (the
  1.x path rendered a system notice) — `TestE2E_Adapter_GetHistory_MalformedMessage_Returns200WithSystemNotice`
  is skipped as a known gap.
- `fetchSessionPromptTokens` and `PatchSessionPart` still call V1-only routes.
- The 2.x `SessionCreate` error is untyped (agentd reads the status from the
  text via `harnessStatusOf` meanwhile).

Next: PR 2 collapses the now-dead V1 arms in `pkg/agent/opencode`, PR 3 the
agentd sites, PR 4 fixtures/docs/pins.
