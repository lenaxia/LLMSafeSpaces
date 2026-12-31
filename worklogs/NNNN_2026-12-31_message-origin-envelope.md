# Worklog: Every message posted into a session names its sender (v2 origin envelope)

**Date:** 2026-12-31
**Session:** tsk-outland-yoke-covers — structured origin on every user-role message, one required helper, a lint that enumerates every prompt writer, the UI badge and queued/ran display (PR #2752)
**Status:** In Progress (PR #2752 in review; review r1, r2 and r4 findings addressed)

---

## Objective

The owner could not tell whether a "Continue" in workspace 9e2704ef was theirs (it was); proving it took 15 minutes of log forensics. Every server- or agent-side writer of a user-role message must carry a structured origin (origin, component, event_id, queued_at; user sends add the client and outbox id) through one helper, as an extension of the existing `lsp:agent-message-v1` sentinel; the UI renders it as a badge; a lint enumerates every writer.

---

## Work Completed

### The envelope (v2)

v1 required `fromSession`, so the platform's own lines (lease nudge, board wake, directive) were already "malformed v1" that both parsers read as plain text. v2 keeps the line grammar; the mandatory key is `origin` (a closed registry in `pkg/session/agentmessage/envelope.go`); known optional keys `component`, `eventId`, `queuedAt`, `client`, `outboxId` plus the v1 keys; writer-specific keys follow. `Stamp` (origin + component required, strips any leading envelope, leaves `/commands` bare), `SentinelLine`, `ParseEnvelope` (v1 + v2 + legacy v1 platform modes), `InsertAfterEnvelope`, `LogAttrs`. TS port `parseMessageEnvelope` reads the same goldens. `Compose` (send_message) emits v2.

### Writers

user (outbox `AcceptStamped`: UA client, outbox id, accept time; sync SendMessage/syncSend), ask_answer (inbox late answer; recovered-ask resume stamped before it persists, via the `AnswerEnvelope` seam — the sessionstate module seal bars the import), board_nudge (API leg + bus leg), board_wake (user_wait_rewake included), pause_directive, board_redispatch, auto_resume (opencode, pi, boot replay), session_notify, session_create, model_call, agent_message, board_charter / trigger / workflow (workflow_execute by node id). resume_nudge and relay are registered for writers not yet on main.

### The lint (`pkg/lint/promptorigin`, `make promptorigin-lint`, CI Lint job)

Sinks matched by shape: any method (ctx, userID, workspaceID, sessionID, text, session.SendOpts) whatever its name (review r1: #2745's `SendForDelivery` was missed by the name list), `Requeue(ctx, …, texts []string)` (#2745's abort restore), `SessionSend`, `SessionSendAgent`, `ResumeTurn`, `actSend`, outbox `Accept`, `AnswerResumer`. A call passes only when its text is stamped (Stamp / a `//lsp:prompt-composer`), forwarded by a sink (`//lsp:prompt-sink <param>`), or marked `//lsp:prompt-passthrough <reason>`. Inventory after the rebase: 38 sites — 18 stamped, 8 forwarded, 12 pass-through.

### Pass-through hops; pi abort re-queue

The outbox worker, the delivery ledger (now `SendForDelivery`), the Act send, adapter wrappers and pi's `Requeue` (Abort, AbortHold) forward text verbatim — the original origin and queuedAt survive. `TestAbort_RequeuePreservesOriginAndQueuedAt` pins it. The disk-pressure notice inserts after the envelope line.

### UI, agents, logs

`MessageOriginBadge` ("sent by <origin>"; "queued X, ran Y" when ≥ 60 s late); the envelope is stripped from copy, composer history, the optimistic-match key and queue pills. Platform prompt "Message envelopes" section. API `prompt send` info lines (noticingAdapter chokepoint, sync/Act, outbox accepts, terminus); agentd `prompt write`.

### Review r1 (tonal-prospect-scores)

Rebased onto main (conflict: `sessionstate_pi_wiring.go` Send → SendForDelivery, kept #2745's call + the pass-through mark); shape-based sink + `Requeue` sink with testdata cases; worklog back to the NNNN sentinel in this template; analyzer doc no longer lists AcceptStamped as a sink.

### Review r2 (pitchy-quadrant-masks + the CI review bot)

- **The lint walks package-level func literals** (`var X = func(…){…}`, composite-literal fields): each outermost literal is its own scope. testdata `ClosureWriter` / `ClosureTable` (flagged) and `ClosureStamped` (clean) pin it. Inventory unchanged (38 sites — the tree had no such writer).
- **The recovered-ask envelope is required and tested on the real wiring.** A nil `AnswerEnvelope` now refuses the answer (`ErrNoAnswerEnvelope`; the card stays answerable) instead of sending bare text. `Authority.StampRecoveredAnswer` exposes the seam; `TestAnswerRecovered_RealWiringStampsAskAnswer` (package main) builds the authority with the real `newStateAuthority` and asserts origin `ask_answer`, the ask id as eventId and queuedAt. Mutation-checked: deleting the `AnswerEnvelope:` wiring line reddens it. `TestAsks_RedriveResendsTheFirstStampVerbatim` (sessionstate) proves a re-drive in a fresh process re-sends the FIRST stamp's bytes (one stamp total — the original queuedAt survives); `TestAsks_RecoveredAnswerWithoutEnvelopeSeamIsRefused` pins the refusal.

### Review r4 (rainy-nectar-thirsts) — correction to "UI, agents, logs" above

The entry above says the API's `prompt send` line rides the noticingAdapter chokepoint for every API send. That was wrong for the board: `boardSender` wraps the BARE harness router (app.go), not the systemnotices wrapper only the proxy handler gets, so wakes, lease nudges, directives and bounce re-dispatches logged nothing at info. Fixed: `boardResolvingSender.Send` — the one chokepoint every board send rides — logs `prompt send` (path board, origin, component, event_id, outbox_id, queued_at) at info. `TestBoardSend_WakeLogsOriginAndEventIDAtInfo` and `TestBoardSend_DirectiveLogsOriginAndAuditIDAtInfo` capture the real slog output through the production sender (mutation-checked: deleting the log line reddens both). The systemnotices doc comment now names only the proxy handler's sends.

---

## Key Decisions

- **v2, not more v1 keys**: making `fromSession` optional would change v1's parse contract; a new version keeps v1 parsers honest and both parsers support both.
- **Stamp in the text, at the originating writer**; hops never re-stamp — that is what makes re-queues and redeliveries keep the original origin/queuedAt, and keeps the outbox verifier's exact-text match consistent (the accept stores the stamped text).
- **User messages are stamped too** (the queued/ran display needs queuedAt in the transcript); slash commands stay bare because harnesses parse `/name` at position 0.
- **One PR, not A/B**: the frontend must strip v2 (optimistic match, composer history) before user sends carry it.
- **Sinks by shape** so a renamed send variant cannot slip past (the review r1 finding).

---

## Blockers

None. Pre-existing local failures unrelated to this change (fail on a clean origin/main checkout too): `TestPiRefreshEnv_AppliesDeltaToChildEnv`, `TestSupervisePiSubprocess_GracefulShutdown`, `TestSupervisePiSubprocess_RepeatSignalExitsAtOnce`.

---

## Tests Run

- `go test ./pkg/session/agentmessage/ ./pkg/lint/promptorigin/ ./pkg/agent/... ./api/internal/services/outbox/ ./api/internal/handlers/ ./api/internal/app/ ./cmd/workspace-agentd/...` — pass except the three pre-existing failures above.
- `go run ./cmd/promptoriginlint -test=false ./...` — clean; `-inventory` 38 sites.
- `npx vitest run src/components/chat/ src/lib/ src/hooks/ src/pages/ChatPage*` — pass (one MessageList scroll test flaked under load, passes alone); `tsc --noEmit`, eslint clean.

---

## Next Steps

- Watch PR #2752 CI to green after the rebase; answer review r2.
- When the post-restart resume nudge and any relay writer land, the lint will require them to stamp `resume_nudge` / `relay`.

---

## Files Modified

- `.github/workflows/ci.yml`
- `CHANGELOG.md`
- `Makefile`
- `README-LLM.md`
- `api/internal/app/board_directive_comms_test.go`
- `api/internal/app/board_liveness.go`
- `api/internal/app/board_liveness_test.go`
- `api/internal/app/board_quiet_wake_compose_test.go`
- `api/internal/app/board_sub_wake_e2e_integration_test.go`
- `api/internal/app/board_subscription_matcher_test.go`
- `api/internal/app/board_send_log_test.go`
- `api/internal/app/board_subscription_wake_surface_test.go`
- `api/internal/app/board_wake_restore.go`
- `api/internal/app/board_wake_worker.go`
- `api/internal/app/board_worker_comms.go`
- `api/internal/app/board_worker_comms_phrase_test.go`
- `api/internal/app/board_worker_comms_test.go`
- `api/internal/handlers/adapter_path_test.go`
- `api/internal/handlers/e2e_attachments_golden_test.go`
- `api/internal/handlers/prompt_origin.go`
- `api/internal/handlers/prompt_origin_test.go`
- `api/internal/handlers/proxy_attachments_test.go`
- `api/internal/handlers/proxy_batch2_migration_test.go`
- `api/internal/handlers/proxy_disk_pressure_test.go`
- `api/internal/handlers/proxy_handlers.go`
- `api/internal/handlers/proxy_inbox.go`
- `api/internal/handlers/proxy_lifecycle.go`
- `api/internal/handlers/proxy_outbox_test.go`
- `api/internal/handlers/proxy_sessions_act_test.go`
- `api/internal/services/outbox/accept_stamped_test.go`
- `api/internal/services/outbox/outbox.go`
- `cmd/promptoriginlint/main.go`
- `cmd/workspace-agentd/answer_envelope_wiring_test.go`
- `cmd/workspace-agentd/mcp_tools.go`
- `cmd/workspace-agentd/mcp_tools_test.go`
- `cmd/workspace-agentd/origin_plugin_e2e_integration_test.go`
- `cmd/workspace-agentd/send_message_file_test.go`
- `cmd/workspace-agentd/sentinel_phrase_1919_test.go`
- `cmd/workspace-agentd/session_notifier_bus_e2e_test.go`
- `cmd/workspace-agentd/session_notifier_delivery.go`
- `cmd/workspace-agentd/session_notifier_delivery_test.go`
- `cmd/workspace-agentd/session_notifier_wiring_e2e_test.go`
- `cmd/workspace-agentd/sessionstate/asks.go`
- `cmd/workspace-agentd/sessionstate/asks_internal_test.go`
- `cmd/workspace-agentd/sessionstate/authority.go`
- `cmd/workspace-agentd/sessionstate_pi_wiring.go`
- `cmd/workspace-agentd/sessionstate_wiring.go`
- `cmd/workspace-agentd/turn_resume.go`
- `cmd/workspace-agentd/turn_resume_boot_replay_test.go`
- `cmd/workspace-agentd/turn_resume_pi.go`
- `cmd/workspace-agentd/workflow_dedupe_test.go`
- `cmd/workspace-agentd/workflow_execute.go`
- `cmd/workspace-agentd/workspace_eventbus.go`
- `cmd/workspace-agentd/workspace_eventbus_test.go`
- `docs/runbooks/board-worker-directives.md`
- `frontend/src/components/chat/MessageBubble.tsx`
- `frontend/src/components/chat/MessageOriginBadge.test.tsx`
- `frontend/src/components/chat/MessageOriginBadge.tsx`
- `frontend/src/components/chat/MessagePart.tsx`
- `frontend/src/hooks/useMessageQueue.ts`
- `frontend/src/lib/agentMessage.test.ts`
- `frontend/src/lib/agentMessage.ts`
- `frontend/src/lib/composerHistory.ts`
- `frontend/src/pages/ChatPage.tsx`
- `pkg/agent/pi/abort_requeue_origin_test.go`
- `pkg/agent/pi/adapter.go`
- `pkg/agent/systemnotices/systemnotices.go`
- `pkg/lint/promptorigin/promptorigin.go`
- `pkg/lint/promptorigin/promptorigin_test.go`
- `pkg/lint/promptorigin/testdata/src/cases/cases.go`
- `pkg/lint/promptorigin/testdata/src/github.com/lenaxia/llmsafespaces/pkg/session/agentmessage/agentmessage.go`
- `pkg/lint/promptorigin/testdata/src/github.com/lenaxia/llmsafespaces/pkg/session/session.go`
- `pkg/session/agentmessage/agentmessage.go`
- `pkg/session/agentmessage/agentmessage_test.go`
- `pkg/session/agentmessage/envelope.go`
- `pkg/session/agentmessage/envelope_test.go`
- `pkg/session/agentmessage/testdata/ (envelope_*, stamp_*, compose_* goldens; parse_unknown_version → v9)`
- `pkg/types/agent_prompt.go`
- `tests/harness/longchain/chain.go`
- `worklogs/NNNN_2026-12-31_message-origin-envelope.md`
