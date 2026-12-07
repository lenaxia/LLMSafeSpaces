# Worklog: #2219 — the pi transcript parity fixes (user messages, tool bodies, the compact tool's busy-path lie)

**Date:** 2026-12-07
**Related:** #2219 (this fix), #2208 (the pi first-turn family), the in-session investigation (claret-persimmon-endures, workspace 08d4585f)

---

## The investigation (answering the in-session agent's question)

The user pointed at the pi session's own forensics — its agent analyzed its JSONL vs the pasted DOM and concluded (correctly, from inside) that every rendered field maps to assistant-only shapes, but it could not see the frontend source. Platform-side tracing closed the loop:

- **The REST history is CORRECT**: `GET /workspaces/…/sessions/claret-persimmon-endures/message` returns all 35 rows — the 8 user messages properly interleaved (verified live). The JSONL translation was never the drop.
- **The drop is the frontend's history filter**: `transformHistory` (frontend/src/api/messages.ts) keeps only messages whose mapped `parts` array is non-empty — and the pi arm emitted user rows as `{id, type:"user", createdAt, text}` with NO parts. Every user bubble vanished; the DOM's 17 rows are all assistant-styled, with the model badge on every one (the render path structurally assumes the assistant shape). This is also the "out of order" experience: history renders assistant-only while the optimistic user bubble sits at the tail — the user's questions appear below (or nowhere amid) the replies.
- **The parity source**: opencode's `translateV2Message` materializes user text as a `PartText`; the pi arm's `session.UserMessage` set only `Text`. `UserMessage`'s only constructors are the pi paths (history + live events) — the fix at the source is pi-scoped in effect and restores the cross-harness contract.

## The four defects and their fixes

1. **User messages never render** — `session.UserMessage` now materializes the text as a `PartText` (Text stays populated). Born-red: `TestTranslate_UserMessagesCarryTextParts` (the fixture's user rows carried 0 parts pre-fix) + `TestUserMessageCarriesTextPart`; `TestMessageOmitesEmptyOptionalFields` moved to a bare message (the constructor now intentionally sets parts).
2. **Tool bodies render header-only** — the DOM's tool `<details>` are summary-only because the frontend renders tool output only as a JSON string; the pi arm emitted the content-block array. `toolResultOutput` now joins text-only blocks into one string (opencode's `translateV2Tool` discipline — "Output prefers the joined content texts"); image-carrying results keep the stripped array (the #1307 shape). Born-red: `TestTranslate_ToolOutputTextIsAString`; the two old array pins (`ToolFusion`, `ImageStripped`'s plain leg) updated to the parity contract deliberately.
3. **The compact tool's busy-path lie** — `mcp__llmsafespaces__compact` on a busy pi session returned `{"status":"scheduled"}` while the detached fire hit the pi seam's typed `ErrSeamUnsupported` and drowned in a sidecar WARN (the in-session transcript proves the dropped schedule: no compaction entry anywhere, message count kept growing). Fix: `SeamClient.SessionCompactionCapable() bool` (opencode true, pi false) and `compactSession` refuses BEFORE the busy branch — the loud-fail contract now holds on both paths. Born-red: `TestCompactSession_IncapableArm_RefusesEvenWhenBusy` (the tool answered "scheduled" pre-fix).
4. **The compact model fallback crossed id spaces** — busy-resolution emits phrases (#1816) while `SessionList` speaks harness ids: "has no current model" for a session whose model the list carried under the other key (the in-session transcript hit exactly this). Fix: the fallback translates the caller's ref through the short-id replica before matching. Born-red: `TestCompactSession_ModelLookupResolvesPhrase`.

## Verification

`go build`, `go vet`, golangci-lint clean; full `pkg/session`, `pkg/agent/pi`, `pkg/agent/opencode`, `cmd/workspace-agentd` (525s) suites green.

## Review round 1 (CHANGES_REQUESTED) — remediated

The reviewer's merge-gating finding (correctness): the id-space fix covered only the SessionList model match — the busy verdict (`busy[sessionID]`) and both `SessionSummarize` calls still consumed the caller's raw ref, and the **Act /compact route delivers the platform phrase verbatim** (no ref resolution in the Act chain; `SessionListItem.ID` IS the phrase; the frontend posts /compact from the phrase context). A phrase-addressed compact would read a BUSY session as idle (the busy map is `GET /session/status`-keyed by harness ids) and the synchronous `POST /session/{phrase}/summarize` would 404 on the real harness — the "no current model" defect recurring one step later as session-not-found, and the busy→scheduled contract degrading into a synchronous 404.

Remediation: the phrase→harness translation moved to `compactSession` ENTRY — one resolution, used by the busy verdict and both summarize calls (the caller's ref survives only in error text via emitID). The pin now asserts the summarize lands under the RESOLVED harness id (and NO phrase-keyed summarize hits the wire), plus the new `TestCompactSession_BusyPhraseResolvesToHarnessID` (a phrase-addressed BUSY target reads busy, schedules, and the detached fire lands under the harness id).
