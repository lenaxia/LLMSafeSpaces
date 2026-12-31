# Worklog — retire full/hashed session ids (tsk-thematic-deckhand-reprints)

Owner decision 2026-12-31: stop supporting the old full chat ids. The #1756
deprecation window ended on its own Sunset (2026-12-01, "removed in v0.41.0";
we are on 0.44.83). Code-dive 2026-12-31 C1. Builds on session anti-entropy
ID1 (#2714, the single session-registry writer).

## Outputs first (the blocker)

Every user/agent-facing surface now emits only the 3-word phrase. A session
the index does not know is observed through the registry (ID1 `Observe`: an
existing row's phrase, else the id is queued for the adopter, which probes the
harness and `Create`s the row only for a live session) and its field is
omitted until it has a phrase.

- **One scrub rule, shared** — `pkg/sessionref/scrub.go`: session-id-keyed
  values holding a harness full id (`ses_…`, pi's dashless UUID) render as
  the phrase or are deleted; `internal_session_id`/`internalSessionId` are
  deleted; `ses_` tokens in free text render as the phrase or
  `<unregistered session>`. Values under session-ish keys that are not
  session ids (opencode's message `parentID` is a `msg_` id) are left alone.
  A lookup-only leg (`KnownShortID`, no adopter side effect) handles a
  generic `id` holding a pi-shaped id.
- **API**: `middleware.SessionIDScrub` on the `/workspaces/:id` group (JSON
  responses buffered and scrubbed; streams pass through); the user and
  workspace SSE writers and `contract-events` scrub per frame. Source fixes
  where a scrub cannot see the shape: the session list drops unminted rows
  (after `Observe`) and clears raw parent links, `POST sessions/new` answers
  503 `session_registration_unavailable` instead of the raw id, busy snapshot
  rows / presence deltas without a phrase are omitted, board subscription
  `subscriber`/`attributed_session` render as phrases or are omitted,
  force-abort echoes the phrase, `/sessions/active` lists phrases.
  `X-Session-Ref-Resolved` now carries the phrase. Workflow run / trigger
  fire records are scrubbed per record workspace (`SessionIDScrubByRecord`).
- **Board** (`pkg/board/phrase_read.go`): `resolveSessionPhrases` = the index
  lookup, then the registrar's `Observe` for misses (bounded, 25 per read);
  unknown fields are omitted. `AssigneeSessionDeprecated` /
  `ImplementerSessionDeprecated` removed from `Task`/`HealthLease`; actor
  blobs and payload snapshots drop unknown ids instead of flagging them.
- **agentd**: `emitSessionID` = replica phrase, else synchronous
  registration at that point through `POST /internal/v1/session-register`
  (the registry's `Create(pod)`, rate-limited per id), else "" (omitted).
  Every `*_deprecated`/`deprecation` field is gone; session_list/session_read
  bodies and every tool result run the shared scrub.
- **pkg/mcp**: the degraded `session_create` result and `deprecatedSessionId`
  are gone (the API now 503s instead).

## Then inputs

- `sessionindex.ResolveSessionRef` answers `FormatRetired` for
  `shortid.IsRetiredInputForm` (full harness ids — opencode and pi — and
  #1745 hashed short ids); the edge answers 400
  `{"code":"session_id_format_retired"}` with the phrase guidance. The
  `Deprecation`/`Sunset` headers are gone from the session lane.
- agentd: `retiredSessionArgsCheck` refuses `session_id`/`sessionId`/
  `destination`/`sessionIds`/`session_ids` before dispatch;
  `resolveSessionRef` refuses too. Internal identities (the injected
  `lsp_injected_session` origin/caller) resolve through
  `resolveInternalSessionRef`, which keeps the harness-id passthrough.
- pkg/mcp `session_message`/`session_history` refuse with the same code.
- Board REST subscriptions refuse a retired `sessionId`.
- Tool schemas / OpenAPI / docs: the "accepted through one release" text is
  replaced by the refusal.

## Kept internal (deliberately)

Pod-internal `/internal/v1/session-*` routes, the pod automation seams'
injected caller identity, board store rows (`assignee_session` stays the
canonical harness id in the DB), the agentd→API contract stream (the API
consumes `internal_session_id` internally; only the outgoing edges scrub it).

## Not changed

The workspace NAME deprecation (`WorkspaceRefResolution`) still sends its own
`Deprecation`/`Sunset` pair — a different id family, out of this story's
scope.
