# Worklog: #2190 — the typed session-not-found sentinel at the seam boundary (retiring the "status 404:" substring match)

Branch `fix/2190-typed-session-not-found-sentinel` (isolated worktree `/workspace/2190-typed-sentinel-wt`,
based on origin/main `1c38e04d2` — the exact HEAD the round-2 audit verified). Issue #2190, story
tsk-polished-stovepipe-leaves. Round-2 audit (rich-ulster-puzzles, `/tmp/opencode/round2-audit.md`).

## The finding (verified at HEAD, one correction)

`isSessionNotFoundErr` (`cmd/workspace-agentd/session_suggest.go:116`) classified not-found by
SUBSTRING — `strings.Contains(msg, "status 404:") || strings.Contains(msg, "returned 404:")`. The
round-2 wave's other error boundaries went typed; this one didn't. It is the same rot-class as the
429-signature lesson: string-matched classification breaks the day an error shape changes, AND it
false-positives on any coincidental 404 text (the pre-fix matcher classified a session-LIST outage
as an id-typo verdict). Audit-path correction (same as the earlier `/fix` run's comment on the
issue): the function lives at `cmd/workspace-agentd/session_suggest.go:116`, not
`api/internal/handlers/` — the line number matches exactly, so it is the same finding.

## The supply side: which producers fed the matcher

The classifier guards 9 call sites (rename / archive single+bulk / platform delete single+bulk /
compact / abort / session_read / the ABI Compact action). Their verdicts arrive from:

- the **loopback seam client** (`pkg/agent/opencode/loopback.go`): session-addressed GET/POST/PATCH
  routes answer 404 as `agent.HTTPStatusError` ("GET /session/{id}/message: status 404: …") — NO
  sentinel (the adapter regime's `httpSessionError` types its 404s with `agent.ErrSessionNotFound`;
  the loopback arm never got the lesson);
- **`Client.Abort`** (`pkg/agent/opencode/client.go`): "POST /session/{id}/abort returned 404: …";
- the **automation twins** (`SessionArchive` / `PlatformSessionDelete`): the platform index's 404
  rendered as a plain `fmt.Errorf` ("automation API POST /internal/v1/session-archive: status
  404: …");
- the **pi arm**: already typed (`errPiSessionGone` wraps `agent.ErrSessionNotFound`) — the old
  matcher structurally couldn't see it (its text "pi session gone: session not found" carries no
  "status 404"), so pi pods never got the did-you-mean clause.

## The fix — wrap/unwrap at the adapter boundary

- **`pkg/agent/errors.go`**: `SessionNotFoundError{Err error}` — the DECLARED verdict carrier
  (#2190). `Error()` delegates to the wrapped error (caller-visible text is byte-identical);
  `Unwrap() []error` exposes BOTH `ErrSessionNotFound` (the verdict) and `Err` (the underlying
  shape — the status marker survives alongside, mirroring the sentinel's own "wraps ErrHTTPStatus
  on the V1 wire" contract).
- **`pkg/agent/opencode/loopback.go`**: `sessionStatusError` (statusError narrowed for
  SESSION-addressed routes: 404 ⇒ `&agent.SessionNotFoundError{Err: statusError(...)}`) applied at
  SessionRename, SessionSend, SessionSummarize, SessionMessagesRaw (SessionMessageCount inherits),
  SessionContextCount. `automationCall` now returns the typed `agent.HTTPStatusError` (same text,
  byte-exact — `Op` carries the "automation API %s %s" prefix); `sessionGoneVerdict` declares the
  verdict on the two session-addressed automation twins (SessionArchive, PlatformSessionDelete) —
  and only there (a trigger/board 404 is not a session verdict).
- **`pkg/agent/opencode/client.go`**: `Abort`'s 404 wraps the carrier around the byte-identical
  legacy error.
- **`cmd/workspace-agentd/session_suggest.go`**: `isSessionNotFoundErr` is now
  `errors.Is(err, agent.ErrSessionNotFound)` — typed, wrap-chain-walking, arm-agnostic. The
  404-class-only boundary discipline is explicit in the doc comment (list/create/exists/delete and
  non-session routes never carry the sentinel — design 0066).
- **`pkg/agent/seamclient.go`**: the SeamClient interface's error contract documented (classify
  with `errors.Is`, never by text; which verbs declare the verdict).
- **`api/internal/handlers/pod_session_archive.go`**: comment-truth (agentd's matcher is typed
  since #2190; the wire shape unchanged).

## Boundary discipline (what deliberately does NOT classify)

`SessionExists` (404 ⇒ `(false, nil)`), `SessionDelete` (404 ⇒ nil, idempotent), `SessionCreate`,
`SessionListRaw`/`SessionList` (a list outage is not an id-typo verdict — the pre-fix matcher
matched this; pinned eliminated), every non-session automation route (Trigger*/Board*), and a bare
`HTTPStatusError{Status:404}` WITHOUT the declared carrier (inference from shape was the rot).
Compact's list/status-read error paths inherit the discipline (their errors never carry the
sentinel).

## Behavior ledger (validated, not assumed)

- **opencode arm: zero behavior change.** Byte-exact text pins per route
  (`TestLoopback_GoneText_IsByteIdentical`) + all 8 integration suggest pins pass unchanged
  (send/origin-send/read/metadata/abort/archive/delete/rename/compact mistyped-id clauses, and the
  502-no-suggestion negative) + the list-failure-stays-silent pin.
- **pi arm: feature fix.** A pi session-gone verdict now classifies
  (`TestIsSessionNotFoundErr`'s cross-arm row) — pi pods get the did-you-mean clause for the first
  time (the old matcher structurally couldn't see the typed verdict).
- **False-positive elimination:** a session-LIST 404 and a trigger-lookup 404 no longer classify
  (pinned); a bare `HTTPStatusError{Status:404}` without the declared verdict does NOT classify
  (pinned — inference was the rot).

## TDD evidence

Born red: `agent.SessionNotFoundError` undefined (the carrier pin failed to compile — the exact
audit-named gap); the reshaped-error pins then failed where the verdict was missing. Green:
`pkg/agent/...` (all six packages), `cmd/workspace-agentd` full package — the ONLY failures are
`TestSupervisePiSubprocess_GracefulShutdown` + `TestSupervisePiSubprocess_RepeatSignalExitsAtOnce`,
verified IDENTICAL on stashed base HEAD `1c38e04d2` (environmental, the supervision/signal class —
untouched by this diff), `api/internal/handlers` (88s, comment-only touch), `go build ./...`,
`go vet`, `make fmt-check`, `make imports-check`, `make repolint` — all clean.

The reshaped-error pin the issue demands: producer-level
(`TestLoopback_SessionGoneWrappedStillClassifies` — a reworded 404 body AND caller re-wrapping both
still classify) and classifier-level (`TestIsSessionNotFoundErr` — arbitrary future text around
the sentinel still classifies; coincidental "status 404:" text without the carrier no longer does).

## Follow-up observation (not silently widened)

The adapter surface's non-read session routes (`RenameSession` via the opencode adapter's
`httpError`, the V2 prompt 404 wrapping only `ErrHTTPStatus`) remain unclassified — no consumer
classifies them today; if one appears, extend `httpSessionError` there.
