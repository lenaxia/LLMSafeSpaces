# Worklog: Session titles (opencode 2.x, board workers, pi) + subagent nesting

**Date:** 2026-12-27
**Session:** tsk-spurious-wagon-types — every top-level session in workspace raw-stone-80 (opencode 2.5.1) showed "New chat", subagent children rendered as top-level sidebar rows, and the workspace kept its generated name.
**Status:** Complete

---

## Objective

Find why opencode 2.5.1 generated no session titles, title board workers at creation, verify pi titles, nest subagent children under their parents, and answer whether workspace auto-naming exists.

---

## Work Completed

### Root cause: the 2.x seam's untitled create disarmed the binary's title agent

- The pinned binary (`/opencode/usr/local/bin/opencode`, v2.5.1) gates title generation on a predicate visible in the bundled JS: `function yX(t){return t.title===void 0||t.title===n({time:t.time})}` (where `n` renders `"New session - <created ISO>"`). The runner calls `U.generate(...)` only when `n0e(session)` holds (`n0e = (e)=>yX({title:e.title,...})`). The title has to be `undefined` or that exact default string.
- `Client.SessionCreateV2` (`pkg/agent/opencode/client_245.go`) always sent `{"title": title}`, so an untitled create sent `{"title":""}`. The binary stores `""` as given. `""` is neither undefined nor the default, so the title agent never ran and the title stayed `""`. That matches the observation: opencode's own `/api/session` shows `title: ""` and opencode.log has no title lines.
- `small_model` is not the cause. In the binary's config loader, `small_model` only sets `agent.title.model` when it is a string. When it is absent, the title agent uses the default model. The integration test below runs with no `small_model` and gets a generated title.
- Fix: an empty title now omits the key (`{}`).

### Board workers are titled at creation

- `boardSpawnRequest` (`api/internal/app/board_spawner.go`) puts `spec.title = "<short id> <story title>"` on the dispatch. The review lane gets `"<short id> review: <story title>"`. Whitespace is collapsed, the title is capped at 200 runes, and it falls back to the short id and then the task id, so it is never empty.
- `workflows.AgentNodeData.Title` is a new optional field (`pkg/workflows/spec.go`). `execAgentNode` passes it to `createOpencodeSession(ctx, password, title)`, which goes through the harness seam. That covers both opencode generations, and pi through `SeamBridgeClient.SessionCreate`, which calls `set_session_name`. An older agentd ignores the key.
- Title sync to the platform (#2495): the created session's `session.created` record carries the title through `translateSessionRecordEvent` to `Bridge.SessionTitle` and then `persistSessionMeta`.

### Subagent nesting: the parent link was dropped on 2.x pods

- The frontend nests correctly by `parentId`: `buildSessionTree`, the Sidebar's provenance partition, and the existing tests.
- The server dropped the link:
  - `SessionInfoV2` had no `ParentID`, and `sessionFromInfoV2` did not map it. Because of that, the parent backfill (`backfillSessionParents`) and the agentd session-state rows never carried a parent on 2.x.
  - The live event path dropped `parentID` on 2.x flat `session.created` data and on V1 `info.parentID`.
  - `usagestream` only bridged session updates that had a title, and its `SessionTitle` bridge passed parent `""`.
- Fix: map `ParentID` on the 2.x row, carry `ParentId` on the ABI session for both record shapes, and widen `Bridge.SessionTitle(ws, sid, title, parentID)` so it fires on title OR parent. `persistSessionMeta` now writes `UpsertParent`.

### Live-binary parent-link pin (review r0)

- `TestV2SessionParent_SubagentChildCarriesParentLink` (`-tags integration`) drives the pinned 2.5.1 binary's real `subagent` tool through a mock provider. It asserts the child's `GET /api/session` row and `sessionFromInfoV2` carry `parentID`, and that the child's live `session.created` frame, parsed by `ABITranslator`, carries `ParentId`.

### Live-binary title-sync pin (salvage, tsk-arctic-branch-paints)

- `TestV2SessionTitle_UntitledCreateGetsGeneratedTitle` now also subscribes to the binary's live `/api/event` stream and asserts that the frame carrying the generated title, parsed by `ABITranslator`, is a session update with that title. That ABI event is the usagestream consumer's `SessionTitle` bridge input, so the #2495 sync leg is pinned against the 2.5.1 wire, not only the spec fixtures. It is a regression pin (the sync leg was already correct), not born-red.

### Salvage pass 2 (tsk-arctic-branch-paints)

- Rebased onto main; restored the worklog's `NNNN_` sentinel. The r0 commit had renamed it to a picked number (`1502_`), which collided with main's `1502` and tripped numbering-gate. README-LLM says never pick a number.
- CI now runs both real-binary pins (`TestV2SessionTitle_|TestV2SessionParent_`) in the origin-plugin pin job against the Dockerfile-pinned binary, gated on `PIN_IS_2X` like the #2469 pin. Before this, no CI step ran them.
- `TestPiSessionTitle_SeamCreateNamesTheBoardWorker` covers the pi board-worker leg at the surface agentd calls (`SeamBridgeClient.SessionCreate` → `set_session_name`). It is a regression pin, not born-red.

### pi titles

- `ListSessions` already returned the session_info name, else the first user message.
- `GetSession` answered only from get_state's `sessionName`. That by-ID read is what the API's post-send title fetch uses, so an unnamed interactive pi session synced no title. It now falls back to the file's first user message. The lookup uses `scanFirstUserText`, an early-exit scan that keeps no entries, because it runs after every send (review r0). This is best-effort: an unreadable file leaves the title empty.

### Workspace auto-naming

- The feature exists: `frontend/src/pages/ChatPage.tsx` (the `hasAutoRenamedRef` effect) renames a workspace whose name matches `^[a-z]+-[a-z]+-\d+$` (for example `raw-stone-80`) to the viewed session's title. Its tests are in `ChatPage.autorename.test.tsx`.
- It never fired because `sessionTitle` was always empty (the root cause above). It needs no code change of its own; the title fix brings it back.

---

## Key Decisions

- Fixed the empty titles at the create wire (omit the key) rather than through `small_model` or a platform-derived title. The binary already generates titles with the session model when `small_model` is unset; the create body was the only thing disabling it.
- Worker titles travel as a spec key through agentd's existing create path, not as a post-create rename. A rename would race the first exchange and would add a second write.
- Auto-naming interaction (not changed): a board worker's creation title can now feed the workspace auto-rename if a worker session is the first titled session a user opens in an auto-named workspace. This is reported for the orchestrator to decide; it is not policed here.

---

## Blockers

None.

---

## Tests Run

See the PR body for the born-red evidence and command outputs.

---

## Next Steps

- After merge and rollout to a 2.5.1 workspace, confirm that a new interactive session shows its generated title in `/api/session` and in the sidebar.

---

## Files Modified

- api/internal/app/board_spawner.go, api/internal/app/board_spawner_title_test.go
- api/internal/handlers/proxy_usagestream.go, opencode_upgrade_test.go, proxy_test.go, proxy_usagestream_demotion_test.go (Bridge.SessionTitle signature)
- api/internal/services/usagestream/consumer.go, consumer_test.go, busy_truth_e2e_test.go
- cmd/workspace-agentd/workflow_execute.go, workflow_execute_test.go, workflow_execute_title_test.go, workflow_agent_node_model_test.go, session_register_at_mint_test.go
- pkg/agent/opencode/client_245.go, adapter_v2.go, translate_abi.go, session_title_v2_test.go, session_title_integration_test.go
- pkg/agent/pi/adapter.go, pkg/agent/pi/sessionfile.go, pkg/agent/pi/session_title_test.go
- pkg/workflows/spec.go
- .github/workflows/ci.yml (the real-binary title/parent pin step)
- frontend/src/components/layout/Sidebar.workers.test.tsx
- worklogs/NNNN_2026-12-27_session-titles-and-subagent-nesting.md
