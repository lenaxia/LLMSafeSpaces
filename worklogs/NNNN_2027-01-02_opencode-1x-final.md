# Worklog: opencode 1.x removal — the last 1.x parsers, fixtures and a resurrection gate (PR 5)

Story `tsk-daring-council-greets`, the final PR of the 1.x collapse. It
stacks on PR 1 (#2837, 2.x only: agentd refuses 1.x at boot, the API
refuses it at resolve), PR 2 (#2841), PR 3 (#2842) and PR 4 (#2838).

## PR 2–4 in one paragraph each

- **PR 2 (#2841, pkg/agent/opencode):** `isV2Server` deleted; every
  dispatch site kept its 2.x body and lost the V1 branch, with the V1-only
  helpers it reached (`historyFromV1Store`, `readCountPage`,
  `translateSSEEvent`, the V1 ask list parsers, `fileChangeParts`,
  `mcpReadyV1`, `sendAgentTurn`, the `/config/providers` catalog join,
  `Client.ListModels`, `ParseHistoryWire`/`Stream`,
  `wire.ParseSessionUpdated*`, `Capabilities.ServerGenerationV2`) and the
  `history_1_15_12_nested_tool.json` fixture.
- **PR 3 (#2842, cmd/workspace-agentd):** `serverGenerationV2`,
  `ocAskGeneration` and every `gen` field deleted (the V1 admit path and its
  429 loop, the V1 actor arms, the V1 store-reader pages, the V1
  presence-tail decode, the zombie-sweep dispatchers, the boot credential
  sweep's 1.x/2.x split). `refuseUnsupportedServerGeneration` /
  `probeServerGeneration` stay.
- **PR 4 (#2838, pins/docs):** `opencode-version-bump.yml` refuses a 1.x
  target; `local/opencode-binary-contract.sh` and
  `local/us-63.1-v2-session-spike.sh` deleted; the release preflight, the
  Dockerfile pin comment, the release-bump checklist and the harness
  contract describe 2.x only.

## PR 5 — what changed

- **Deleted symbols** (all unreachable once PR 1–4 landed):
  `Dialect.EventStreamPath` / `ParseQuestionListItem` /
  `ParsePermissionListItem`; `ParseSessionWire`, `ParseMessageWire`,
  `translateMessage`, `translateCost` and the now-unused `ocMessage` /
  `ocInfo` / `ocInfoTime` wire types; `ParseProviderCatalog`,
  `modelVisionMeta` and its `supportsVision`; `agent.NoticePartABI` (its
  only caller was PR 3's deleted V1 admitter; the pi seam builds the ABI
  part inline).
- **Deleted fixtures:** `sse_events_1_18_{10,15,35}_live.jsonl`,
  `sse_events_1_19_5_live.jsonl`, `event_store_1_18_{10,15,35}.jsonl`,
  `event_store_1_19_5.jsonl`, their four `golden/*_abi.want.jsonl`,
  `session_{get,list}_1_18_10.json`, `history_1_18_10_flat_tool.json`,
  `ask_terminal_states_1_18_15.json`, `opencode-provider-recorded.json`,
  `opencode-config-providers-recorded.json`.
- **Kept:** `v2_messages_1_18_15.json`. It is the V2 message-store shape
  that the 2.x history arm still parses (`TestMessagesV2_RealShape`,
  `TestGetHistory_V2StoreBranch`, the tool-input matrix). The new check
  allow-lists it by exact path.
- **Tests:** the V1-only rows went (`TestTranslateMessage_*`,
  `TestParseSessionWire_*`, `TestParseMessageWire_*`,
  `TestParseProviderCatalog*`, the 1.x golden taxonomy/progress replays,
  the 1.x step-finish replay subtest, `TestProvider429_NoticePartABIShape`).
  Four kinds of test were rewritten instead:
  - `translatePart` is pinned directly (`TestTranslatePart_*`).
  - The session-record pins parse an inline 2.x `SessionsResponse`.
  - The models handler tests build their catalog with a test-local
    fixture parser.
  - The sessions-Act tests use an inline send result.
  `TestIsKnownEventType_CoversFixtures` now walks the 2.4.5 captures.
  `TestPortRouteMappingExhaustive` drops the `/event`, `/question` and
  `/config` rows, because no source references those V1 roots any more.
- **Refs:** `testdata/REFRESH.md` (the 1.x table rows and procedures),
  `local/epic71-3a-walkaway-e2e.sh`, the Makefile B2 battery selector and
  `docs/harness-behavior-pins.json` (the `TestTranslateMessage` alternative
  and the "ABI shape" note).
- **Comments:** the ones that still described the generation dispatch,
  latch, rollback path or mixed fleet are fixed in `adapter_v2.go`,
  `register.go`, `ask_v2.go`, `client_v2.go`, `loopback.go`, `wire.go`,
  `wire_v2.go`, agentd's `compact.go` and `session_tracker.go`, and the
  agentd test comments that named `WithServerGeneration` and the latch.
- **New repolint check `OpencodeV1GenerationCheck`**
  (`pkg/repolint/opencode_v1_generation.go`, wired in `cmd/repolint`
  after `RetiredDeliveryFlagsCheck`). It reports three things:
  - Non-test `.go` code naming one of `isV2Server`, `serverGenerationV2`,
    `WithServerGeneration`, `PinServerGeneration`, `withServerGeneration`,
    `agentdServerGeneration`, `ocAskGeneration`,
    `pinServerGenerationWhenKnown`, `reverifyServerGenerationWhileV1`,
    `resolveServerGeneration` or `OPENCODE_V1_BINARY`.
  - Any file under `pkg/agent/opencode/**/testdata/` whose name carries a
    1.x version marker (`1_<minor>_<patch>`) or is one of the deleted
    `opencode-{provider,config-providers}-recorded.json` captures (review
    r1: the 1.19.5 and unversioned captures are 1.x artifacts too).
  - Any `.github/workflows/*.y{a,}ml` line containing both `1.18.` and
    `version`.

  Exempt: `worklogs/`, `design/`, `reports/`, `CHANGELOG.md`, `.git`,
  `vendor`, `node_modules`, `dist`, and the check's own two files. The
  needles are built split so the file never matches itself. Tests:
  `TestOpencodeV1GenerationCheck_DetectsResurrection` (synthetic tree) and
  `TestOpencodeV1GenerationCheck_RepoTree` (the live pin).

## deadcode (`deadcode -test=false ./api/... ./pkg/... ./cmd/...`)

- main @ 9aecbc85e, before the story: 799 lines. The 1.x entries were
  `Adapter.getHistoryV1`, `AdapterV1.*`, `NewAdapterV1`, eight
  `Dialect.Session*Path` / `IsSession*`, `ParseHistoryWire`,
  `verifyDeliveryV1StoreResolved` and `wire.ParseSessionUpdated{,Props}`.
- After PR 1–4 (this branch's base): 781 lines. 1.x entries:
  `Dialect.EventStreamPath`, `Dialect.ParseQuestionListItem`,
  `Dialect.ParsePermissionListItem`, `ParseProviderCatalog`,
  `modelVisionMeta.supportsVision`, `translateMessage`, `translateCost`,
  `ParseSessionWire`, `ParseMessageWire` and `agent.NoticePartABI`.
- After PR 5: 771 lines, **no 1.x entries**. The diff against the base is
  exactly those ten removals, with nothing newly dead. The remaining
  `pkg/agent/opencode` entries were already on main and are not 1.x:
  `acpvocab`'s ACP Stage-A helpers, unused `DialectV2` methods, unused
  `wire_v2` parsers, adapter options and `permissionRulesV2ForDataDir`.

## Follow-ups found (not in this PR)

- The 1.x SSE event arms are still **reachable**, so deadcode does not flag
  them. They sit behind generation-neutral type switches and never match a
  2.x frame:
  - `wire.ParseMessageLevelProgress`, `ParseSessionError`,
    `ParseAssistantTurnEnd`, `ParseStepUsage*` (message.* / step-finish)
    and the 1.x `knownEventTypes` set.
  - agentd's `session_tracker` nested/`message.updated` legs and
    `turn_resume`'s V1 arms.
  - `translate_abi.go`'s 1.x event cases and `client_events.go`'s part
    bridge.

  Deleting them changes agentd behaviour tables, which is out of scope
  here. `wire.SessionIDFromProps` stays either way, because 2.x frames
  carry `sessionID` in the normalized payload too.
- `events-text-turn.txt` / `events-tool-turn.txt` are 1.x captures of the
  `session.next.*` family, with no version in the filename. agentd's
  sessionstate projection tests still read them.
- `cmd/workspace-agentd` takes about 735 s alone, which is over `go test`'s
  default 10 m timeout when it shares the machine with other packages.
