# opencode 2.4.5 port spike — live wire findings (1.18.35 → 2.4.5)

**Spike:** 2026-12-08, `port/opencode-2.4.5` (PR #2234 / #2238). Binary: upstream
`opencode-linux-x64` @ v2.4.5 (sha256 `2447043d446e…02181`, downloaded from the
release tarball, same channel as the Dockerfile). Rig: `opencode serve` on
127.0.0.1:40963, fully XDG-isolated, driven against an OpenAI-compatible mock
provider (two-round: tool call → text). Raw captures: `/tmp/opencode/port-245-spike/`
(spike-local, not committed); the load-bearing wire is committed as
`pkg/agent/opencode/testdata/sse_events_2_4_5_live.jsonl` (happy-path turn) and
`sse_events_2_4_5_asks_live.jsonl` (ask surfaces + interrupt).

Companion docs: the upgrade analysis (issue #2234's link) and
`pkg/agent/opencode/testdata/openapi-2.4.5.json` (the spec — the reference
contract). This doc records what the **binary actually does**, including where
it disagrees with the analysis.

## 1. The V1 breakage is silent-200-HTML, not 404

Every dead V1 route was probed on the live 2.4.5 server:

| V1 route | status | body |
|---|---|---|
| `GET /session`, `GET /session/{id}`, `GET /session/{id}/message`, `GET /session/status`, `GET /event`, `GET /question`, `GET /permission`, `GET /provider`, `GET /config/providers`, `GET /global/health`, `GET /agent` | **200** | **the V2 web-app HTML shell** (SPA catch-all) — even for bogus session IDs |
| `POST /session`, `POST /session/{id}/message`, `POST /session/{id}/summarize`, `POST /session/{id}/abort`, `POST /instance/dispose`, `PATCH /global/config` | **405** | empty |

**Consequence for the port:** route-presence / version detection CANNOT key off
HTTP status (the analysis's predicted "GET /session 404s → loud failure" is
wrong — the failure is a JSON decode error on a 200). The dual-stack version
check must probe `GET /api/info` (`{"version":"2.4.5",…}`, 200 JSON) — or detect
content-type `text/html` on a route that must be JSON. `local/opencode-binary-contract.sh`'s
B1 leg needs a 2.x variant for the same reason (its readiness loop polls `GET
/session`, which happily 200s forever on 2.x).

## 2. SSE stream — the real envelope

`GET /api/event` (and `?types=a&types=b` — **repeated query params**, the
comma-joined form filters nothing):

- Frames are **`data: {json}` only — there is NO `event:` field** (disproves
  the analysis's "the type rides the SSE `event:` field and the body"; it rides
  the body only). `: heartbeat` comments keep the connection alive.
- Body: `{id: evt_…, created?, metadata?, type, location?, data: {payload}, durable?}`.
  `durable: {aggregateID: ses_…, seq, version}` on persisted events — `seq` is
  per-session **strictly monotonic** (observed 0…19 contiguous), the store's
  event-log ordering. Ephemeral events (e.g. `session.usage.updated`,
  `permission.asked`, `form.replied`, `shell.*`) carry no `durable`.
- `server.connected {stream: uuid}` fires on connect.

### Observed event vocabulary (live, one happy turn + asks + interrupt)

```
server.connected, session.created, project.updated,
session.inbox.enqueued, session.inbox.delivered,
session.execution.started, session.execution.succeeded, session.execution.interrupted,
session.instructions.updated,
session.step.started, session.step.first-token, session.step.streamed, session.step.ended, session.step.failed,
session.text.started, session.text.delta, session.text.ended,
session.tool.input.started, session.tool.input.ended, session.tool.called, session.tool.progress, session.tool.success, session.tool.failed,
shell.created, shell.exited, experimental.job.updated,
session.usage.updated,
permission.asked, permission.replied,
form.created, form.replied,
session.compaction.started, session.compaction.delta, session.compaction.failed,
```

### Rename map for our load-bearing branches (V1 map 35 entries → 2.x)

| 1.18.35 event | 2.4.5 replacement |
|---|---|
| `session.next.prompt.admitted` | `session.inbox.enqueued` (durable) |
| `session.next.prompt.prompted` | `session.inbox.delivered` (durable) |
| `session.status {busy}` | `session.execution.started` (durable) + `GET /api/session/active` |
| `session.status {idle}` | `session.execution.succeeded` / `.failed` / `.interrupted` (per outcome) — no `session.status`/`session.idle` observed on this path |
| `message.part.updated` (tool) | `session.tool.input.started/ended`, `session.tool.called/success/failed/progress` |
| `message.part.updated` (text) | `session.text.started/ended` (+ `.delta` streaming, `ordinal`-keyed) |
| `message.part.delta` | `session.text.delta {delta}` |
| `session.updated` (usage) | `session.usage.updated {cost, tokens}` — **cumulative across rounds**, ephemeral |
| `question.asked/replied` | `form.created` / `form.replied` |
| `permission.asked/replied` | same names, fields renamed (below) |

## 3. Sessions / prompt / inbox

- `POST /api/session {title?}` → `200 {data: Session.Info}` — no `status`
  field; after a turn it carries `outcome: "succeeded"|"interrupted"|…` and
  `time: {created, updated, busy, idle}`.
- `GET /api/session` → `{data, cursor: {previous, next}}`; **default page = 50**
  (not the V1 100-cap; cursored). Cursor = base64 of `{"id","order","direction"}`
  (sessions) / `{"id","order","direction"}` (messages).
- `GET /api/session/{id}`: malformed id → 400; well-formed missing → **404 JSON**
  (not the SPA shell — the catch-all only fills non-`/api` paths).
- `POST /api/session/{id}/prompt {id?, text, delivery?: "steer"\|"queue", resume?: false}`
  → `200 {data: inbox item}` — `{id: msg_…, sessionID, time, type: "user",
  payload: {text}, delivery}`. **The prompt `id` MUST be `msg_`-prefixed**
  (`400 Expected a string starting with "msg_"`). Same id re-POST → the original
  item, no second turn. **Cross-session reuse → 409 `ConflictError`** with a
  `resource` field.
- `resume:false` → enqueue without run (item absent from the message list; no
  execution events). Delivery default: `steer`.
- `GET /api/session/active` → `{data: {sesID: {type: "running"}}}` — only
  running sessions; absence = idle. (The V1 5-value vocabulary collapses to
  presence + `session.execution.*` events.)
- `POST /api/session/{id}/model {model: {id, providerID}}` → **204**; wrong
  shape `{modelID}` → 400 `InvalidRequestError: Missing key at ["model"]["id"]`
  — **the exact message our capabilities.go probe regex matches (unchanged)**.
- `DELETE /api/session/{id}`: hit → **204**; miss → **404 with the typed
  `SessionNotFoundError` body** (spike-verified on the 2.4.5 rig) — the
  idempotent-miss classification maps straight onto V1's #2176 rule
  (delete-404 = no-op success). (An earlier draft of this doc attributed
  200+HTML delete responses to 2.4.5 — that evidence was actually taken
  against the 1.18.35 harness's revived V2 group; corrected.)
- `PATCH /api/session/{id} {title}` → 204.
- `POST /api/session/{id}/interrupt`: idle → **200 `{"interrupted":false}`**;
  mid-turn → **200 `{"interrupted":true}`** (NOT 204 — disproves the analysis).
  Mid-turn interrupt leaves `outcome: "interrupted"`, assistant `finish:
  "error"`, an `idle` item with `outcome: "interrupted"`, and events
  `session.tool.failed` + `session.step.failed` + `session.execution.interrupted`.
- `POST /api/session/{id}/compact {}` → `200 {data: inbox item type:"compaction"}`
  — compaction is an inbox entry; events `session.compaction.started` →
  `.delta` (ephemeral streaming) → `.completed|failed` (durable). The failure
  path was captured (mock summarizer); the success path needs a fixture-grade
  summarizer response.
- Errors are typed JSON: `{"_tag": "SessionNotFoundError", …}` (404),
  `{"_tag": "InvalidRequestError", "kind": "Payload", …}` (400),
  `{"_tag": "ConflictError", "resource": …}` (409). Port `isSessionNotFoundErr`
  to the `_tag` discriminant.

## 4. Message store

`GET /api/session/{id}/message?limit&order&cursor&type` → `{data, cursor}`.
Items are the typed union — observed live: `user` (top-level `text`),
`assistant` (`content[]` parts incl. `tool` with `state.status/input/content`,
`finish`, `rawFinish`, `tokens`, `cost`, `model`, `agent`), `idle`
(`{id, outcome, time}`), `system`, plus (per spec) `AgentSelected`,
`ModelSelected`, `LocationSwitched`, `Synthetic`, `Skill`, `Shell`, `Compaction`.
`GET /api/session/{id}/context` returns the context-window projection (same
item shapes).

**Tool naming:** `bash` no longer exists — 2.x renamed it `shell`, and a `bash`
call is **auto-repaired**: the tool result embeds a `<tool-repair>` text part
("There is no bash tool, so this ran as shell"). Harness tooling that names
`bash` degrades to repaired-but-working; the port should emit `shell`.

**Tool input keys (2026-12-13 addendum, the session-view degradation root
cause):** the file tools' path key renamed `filePath` → `path` — `write`
carries `{path, content}`, `edit` carries `{path, oldString, newString}`
(live-verified on the 2.4.5 rig; golden pin
`pkg/agent/opencode/testdata/history_2_4_5_store_tool.json`). Renderers
keying file-content rendering on `filePath` (the session view's write branch)
fall into the path-only rendering: tool name + output show, the file content
never does — the `[Tool: write] Output: …` degradation (issue #730 family).
The store tool part's `time` anchor is PART-level (sibling of `state`,
{created, ran, completed}), never inside `state`.

## 5. Ask surfaces (deny bound + pendingCoupling input)

**Permission** (`GET /api/session/{sid}/permission`, global
`/api/permission/request`): pending request shape
`{id: per_…, sessionID, action: "read", resources: [".env"], save: ["*"],
metadata: {}, source: {type: "tool", messageID, id: callID}, message?}` —
resources are **relative paths**, and V1's `patterns`→`resources`,
`permission`→`action`, `always`→`save`. Reply:
`POST /api/session/{sid}/permission/{requestID}/reply {decision: "once"|"always"|"reject", message?}`
→ **204** (V1's `reply` key renamed `decision`; values identical). Events:
`permission.asked` (durable), `permission.replied` (ephemeral).

**Forms** (replace `/question`): `GET /api/session/{sid}/form` → pending
`{id: frm_…, sessionID, title, metadata: {kind, tool: {messageID, id}},
fields: [{key: "q0", title, description, type: "string", options:
[{value, label, description}], custom: true}]}` — **fields are keyed by `key`,
not `id`**. Reply: `POST …/form/{formID}/reply {answer: {<fieldKey>: <value>}}`
→ **204**; the pending form vanishes from the list. Events: `form.created`
(durable), `form.replied` (ephemeral). The question tool's model-facing input
is now `{questions: [{question, header, options: [{label, description}],
multiple?}]}` (options are objects; V1 replies were `answers: string[][]`).

## 6. Config + provider surface

- The legacy `provider` (singular) config key **still loads** — 2.x normalizes
  it to `providers` with `{package: "aisdk:@ai-sdk/openai-compatible",
  settings, models}` and the string `model: "mock/mockmodel"` to the object
  `{"providerID":"mock","model":"mockmodel"}`. `GET /api/config` returns the
  **normalized documents** (a list of sources: every config file + dir).
  AgentConfigWriter output survives as-is; the config schema diff (analysis
  §1.2) already established zero removals.
- `GET /api/provider` lists providers whose package is loaded/connected;
  `GET /api/provider/{id}` works for configured-but-unlisted ones. The
  `/api/model` catalog entries carry `limit`/`capabilities`/`cost`.
- `GET /api/agent` → agents with the **new permission grammar**:
  `{action, resource, effect: "allow"|"ask"|"deny"}` (e.g. the default `build`
  agent: allow `*`/`*`, ask `read` `*.env`, deny `browser` `*`).
- `GET /api/experimental/migration/v1` is **GET-only** (status:
  `required | running | completed`); there is no POST trigger — migration runs
  at boot when required.

## 7. v1→v2 data migration — validated on a real volume

Snapshot (sqlite `.backup`) of this pod's live 1.18.35 session volume
(`/workspace/.local/opencode/opencode.db`, 273 v1 `session` rows, 24k `message`
+ 97k `part` rows, plus the v2-family tables the 1.18.35 event system writes):
a 2.4.5 server pointed at the snapshot boots, reports migration status
`completed`, **lists the sessions, and reads their messages and context
faithfully** (verified against the prior port-engineer session's own
transcript: system + assistant messages with reasoning/text/tool parts, the
original user prompt in `/context`). The 1.18.35→2.4.5 session-volume path is
real, not theoretical. Caveats: `DELETE /api/session/{id}` is not a hard purge
(soft-deleted rows persist in the DB); the migration status API is read-only.

## 8. Corrections & open questions vs the analysis

Corrections (analysis §3 vs observed): no `event:` SSE field (§3's envelope
claim); interrupt is 200+body, not 204; the prompt id is `msg_`-constrained
(the analysis's "idempotent by ID" needs the prefix); session list default
page is 50 (cursored — not "silently caps at 100"); compaction response is an
inbox item.

Open questions for the seam port:
1. **SSE resume**: does `/api/event` honor `Last-Event-ID` / a durable-seq
   cursor for replay after reconnect? (session_tracker's reconnect path; not
   probed — test in the port.)
2. A re-POST of a **completed** idempotent prompt fired a step-less
   `execution.started/succeeded` pair — benign but unexplained; look once the
   tracker folds live 2.x streams.
3. `session.compaction.completed` (success path) needs a fixture-grade
   summarizer response — capture during the consumer-port phase.
4. Suffix-tolerance (`message.part.updated.1` store form) — moot for 2.x (the
   types changed wholesale); re-pin the persisted-store fixture pair.
5. Keep-alive/ghost-socket behavior (the loopback no-keep-alive hack) —
   MCP-resilience default suggests re-verification on the seam port, not
   assumed.

## 9. What the seam port must change (the concrete checklist)

1. `client.go`/`loopback.go` route table: every V1 route in §1 → its `/api/*`
   replacement; version probe via `GET /api/info`; HTML-on-a-JSON-route as a
   hard classification error.
2. Wire envelope: `data:`-only parse survives; `{id, created, type, location,
   data, durable}` struct; the taxonomy table (35 → 102 map entries: the
   spec's 101-type filter enum plus server.connected) + rename map (§2);
   `wire.IsKnownEventType` + repolint literal table re-pin.
3. Inbox semantics for Send: `POST /prompt` flat body; per-prompt model
   override is GONE (SetSessionModel first — already `client_v2.go`'s
   posture); `msg_`-prefixed idempotency ids; queue delivery replaces
   queue-at-boundary.
4. Busy truth: `/api/session/active` presence + `session.execution.*`;
   re-derive the five-value vocabulary consumers (compact gate, #1722 settle,
   zombie sweep, statusz, mcp metadata).
5. Ask surfaces: permission `decision` key + `_tag` error taxonomy; forms
   (field `key`, answer `{key: value}`); the MCP question-shaped asks
   synthesize form posts.
6. Compact: `/api/session/{id}/compact` (model set first); compaction events.
7. History: typed-union message items, body-cursor pagination, `type` filter —
   `translate.go` third generation.
8. Config: unchanged writer output (verified); re-pin the schema copy.
9. Fixtures: `sse_events_2_4_5_live.jsonl` + `sse_events_2_4_5_asks_live.jsonl`
   (committed here) seed the goldens; regenerate the ABI goldens + the
   `ask_terminal_states` pin for the form/permission shapes.
