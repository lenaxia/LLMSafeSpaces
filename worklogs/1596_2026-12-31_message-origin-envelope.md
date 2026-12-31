# Worklog — 2026-12-31 every message posted into a session names its sender

Task: `tsk-outland-yoke-covers`.

Owner request (2026-12-30): in 9e2704ef the owner could not tell whether a
"Continue" was theirs (it was); proving it took a worker 15 minutes of log
forensics.

## 1 — The envelope (extend v1, versioned)

`lsp:agent-message-v1` required `fromSession`, so the platform's own lines
(lease nudge, board wake, directive) were already "malformed v1" that parsers
read as plain text. v2 keeps the line grammar and makes `origin` the mandatory
key: `<!-- lsp:agent-message-v2 {"origin":…,"component":…,"eventId":…,"queuedAt":…} -->`,
plus `client`/`outboxId` for a human's send and the v1 keys. Writer payloads
(nudgeId, entity, directive…) ride after the known keys. Go
(`pkg/session/agentmessage/envelope.go`) and TS (`frontend/src/lib/agentMessage.ts`)
parse the same `envelope_*` / `stamp_*` goldens. v1 still parses; legacy v1
platform lines badge by their mode. `Compose` (send_message) now emits v2.

## 2 — One helper, lint-enforced

`agentmessage.Stamp` requires a registered origin and a component.
`pkg/lint/promptorigin` (`make promptorigin-lint`, CI Lint job) enumerates every
call into a session-input primitive (Send/SendAsync/SessionSend/SessionSendAgent/
ResumeTurn/actSend/outbox Accept/AnswerResumer, matched by shape) and fails a
call whose text is not provably stamped, forwarded by a sink, or marked
`//lsp:prompt-passthrough <reason>`. Inventory (`make promptorigin-inventory`):
35 sites — 19 stamped, 7 forwarded, 9 pass-through.

## 3 — Writers

user (outbox AcceptStamped / sync sends: UA + outbox id + accept time),
inbox late answer (ask_answer), lease nudge API + bus legs (board_nudge), board
wake (board_wake, queuedAt = record creation), directives (pause_directive),
bounce re-dispatch (board_redispatch), auto-resume opencode/pi/boot replay
(auto_resume), recovered ask answer (ask_answer, persisted stamped so a re-drive
keeps queuedAt), session notifier (session_notify), create_session,
call_with_model, workflow_execute (board_charter / trigger / workflow).
`resume_nudge` and `relay` are registered for writers not yet in main.

## 4 — Pass-through hops keep the original origin

The outbox worker, agentd's delivery ledger, the Act send, adapter wrappers and
pi's abort re-queue forward text verbatim; the disk-pressure notice now inserts
AFTER the envelope line. `TestAbort_RequeuePreservesOriginAndQueuedAt` pins pi.

## 5 — UI, agents, logs

"sent by <origin>" badge on automated messages; "queued 09:33, ran 12:18" when a
message ran ≥1 min late; the envelope is stripped from copy, composer history,
the optimistic-match key and queue pills. The platform prompt tells agents to
read it and never echo it. API send paths log `prompt send` at info with
origin/component/event_id/outbox_id/queued_at; agentd writers log `prompt write`.
