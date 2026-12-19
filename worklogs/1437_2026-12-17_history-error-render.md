# Worklog: Session history must render error-bearing assistant messages and model_switch events (#2385)

**Date:** 2026-12-17
**Session:** tsk-western-tiara-rambles (worktree `/workspace/wt-issue-2385`, branch `fix/2385-history-error-render`)
**Status:** Complete — 28 new pins green (24 transform + 4 render), full frontend suite 2927/2927, lint clean; PR open, hand off at APPROVED — never self-merge

---

## Objective

Fix the 2026-12-16 live defect (owner session surging-lavender-feels, 899 messages): every assistant message whose only payload is an error (8 provider_error 429 glm-5.3-flash messages, two bursts 21:05:46–21:06:04 + 21:13:46–21:14:02) and every model_switch event (2) rendered NOTHING in the session-history transcript — a dead turn read as a transcript stopping cleanly at its last tool call. The wire was CORRECT (`pkg/session.Message.Error`, contract_gen.go; the API handler marshals `[]session.Message` including `error` by design) — the loss was entirely in `frontend/src/api/messages.ts transformHistory`: (1) `ContractMessage` had no `error` field (the error typed out of existence), (2) the `.filter(m => m.parts.length > 0)` dropped error-bearing assistants (empty parts BECAUSE the turn failed), (3) the `.filter(m => m.type === "user" || m.type === "assistant")` dropped model_switch unconditionally. Both history paths (`getHistory` — useChatStream's fallback; `getHistoryPage` — useMessageHistory's infinite-query hot path) shared the transform, so both lost the same data.

---

## Salvage verification (the inherited state, verified not trusted)

The charter's salvage pointer named branch `fix/suspend-policy-board-veto` / PR #2399 / head 3b8b12e74269. Verified first-hand: that PR is **tsk-fuzzy-whistle-recants** (the idle-suspend veto lane) — a cross-lane mis-pointer, no relation to #2385. The REAL salvageable state was the deposed attempt's UNCOMMITTED work in this worktree: the `sessionErrorText` extraction to `frontend/src/lib/sessionErrorText.ts` (with ChatPage rewired to import it), the exported `ContractMessage`, the golden fixture `history-error-modelswitch.fixture.json`, and the two born-red test files. INHERITED, not redone. The transform fix itself was absent (the charter's fix points 1–3 not yet implemented) — implemented in this session. The pointer's `allowScripts` package.json entry was verified unused repo-wide (no reader in CI or tooling; installs work without it) and dropped to keep the diff minimal.

Environment note: the sandbox's frontend `node_modules` was a disk-full-truncated install (all 8 native `.node` binaries cut at exactly 1.9–2.0MB — SIGBUS on any vitest run; shiki/dist missing its JS; @xyflow/react, dom-accessibility-api, hermes-parser, lucide-react + 14 more packages missing type/entry files). All repaired by targeted `npm install` against the committed lockfile (package-lock.json untouched in the diff; `git status` clean of it).

---

## Work Completed

### 1. The error rides the view type — `frontend/src/api/types.ts`

`Message.role` widens to `"user" | "assistant" | "system"` (the divider role — never a chat bubble); two new fields: `error?: { code?: string; message?: string }` (the structured turn failure, mapped verbatim off the wire — the synthesized part carries the user-facing text, this field carries the WHY) and `systemText?: string` (the model_switch divider text). All existing `.role ===` consumers checked (useChatStream:175, composerHistory:28, MessageBubble:95, ChatPage:74/79/883) — all equality-narrowing reads, all safe.

### 2. The keep-list is a documented contract — `frontend/src/api/messages.ts`

- `ContractMessage` gains `error`, `fromModel`/`toModel` (model_switch endpoints ride dedicated contract fields, not parts), and the documented-drop shapes (`text`, `command`, `exitCode`, `fromAgent`, `toAgent`) so fixtures against the full wire shape stay honest.
- **The keep-list block**: every MessageType the frozen ABI can emit has a WRITTEN disposition — USER (survives with displayable parts; dropped only when no parts and no error), ASSISTANT (survives with parts OR an error — the fix point: empty parts BECAUSE the turn failed are kept), MODEL_SWITCH (survives as the system divider), SHELL / AGENT_SWITCH / COMPACTION / SYSTEM (dropped today, each with its reason — documented drops, not accidents). The enumerated keep-list IS the contract; no message registry, no render state machine (complexity check honored).
- **The total rule**: a surviving message carrying an error ALWAYS gets the bubble part, appended AFTER its real parts — the empty-parts dead turn (the 429 shape) becomes the bubble and nothing else; the partial-stream death shape (`AttachPartialTurnFailure`) keeps its content AND its failure marker. The contract only emits message-level errors on assistant messages, but the rule is total on purpose.
- **The bubble synthesizer** is ONE shared mapping: `⚠️ ${sessionErrorText(error.code ?? "", error.message ?? "")}` — the exact same expression the live SSE surface (ChatPage's `EventType.ERROR` handler, sessionErrors) renders. Extracted verbatim from ChatPage into `frontend/src/lib/sessionErrorText.ts` (the deposed attempt's extraction, adopted); both surfaces import from here — live and history are two views of one failure and cannot drift (fix point 5).
- **The model_switch divider**: `role: "system"` + `systemText` (`Switched model: a → b`; a missing endpoint renders `(unknown)` rather than being invented; both missing → "Model switched").
- The final filter keeps `role === "system"` OR parts-bearing messages; error-bearing assistants always carry the synthesized part so they survive it.

### 3. The render surfaces

- `frontend/src/components/chat/MessagePart.tsx`: the `part.type === "error"` branch (the ONE branch both the live sessionErrors bubble and the history transform's synthesized part flow through) gains `data-testid="message-error"` and the `text-destructive` class on the bubble element itself — the destructive language (`border-destructive/30 bg-destructive/10 text-destructive`) is now assertable on the shared surface.
- `frontend/src/components/chat/MessageList.tsx`: `role === "system"` messages render as a lightweight system divider (`data-testid="system-divider"`, hairline + muted label) instead of falling into MessageBubble — model changes are attributable in the transcript, never a silent drop.

### 4. The pins (all born-red, all green post-fix)

- `frontend/src/api/history-error-modelswitch.fixture.json` (NEW, from the deposed attempt, adopted): the golden history — the verbatim 429 wire payload from #2385 (byte-faithful id/createdAt/error: `429: {"message":"No deployments available for selected model, Try again in 300 seconds. Passed model=glm-5.3-flash. ..."}`), the dead turn's last completed tool call, a healthy user message, and a model_switch (fromModel/toModel on the dedicated fields).
- `frontend/src/api/messages.2385.test.ts` (NEW, 24 tests):
  - The golden fixture survives the transform — the 429 message kept WITH its `error` mapped onto the view, the synthesized `⚠️` bubble part carrying the gateway's own words; the model_switch kept as the system divider with both models; the last tool call and user message unregressed.
  - **Strengthening 1 — the keep-list CONTRACT test**: walks the generated ABI `MessageType` enum (the same generated enum ChatPage consumes); every serializable type must have a documented disposition (an undocumented future type throws), each disposition's survive/drop verdict must MATCH the transform's actual fate (a type slipping into the transform without a disposition — or a disposition drifting from the transform — reddens). Per-type behavior pinned: user drops when empty-and-errorless, assistant survives empty-with-error and drops empty-without-error, model_switch survives as the divider, the four documented drops drop.
  - **Strengthening 3 — the error-class matrix** (the adapter's error surface is the enumeration source, pkg/session/turnfailure.go): provider_error with the verbatim 429, provider_error with ZeroPartTurnReason, provider_error with PartialTurnReason, aborted (`ErrCodeAborted`), an unknown/other code (any error.code must surface), message-only, code-only (the code is the last honest text), empty error object (the generic failure line) — each kept as the `⚠️` bubble; the partial shape keeps parts + error part in order; the total rule fires on a user-shaped error too; the bubble text is byte-equal to `sessionErrorText` through the shared mapping.
  - **Fix point 4 — both history paths**: `getHistory` (useChatStream's fallback) and `getHistoryPage` (the infinite-query hot path) both fetched over a mocked wire serving the golden fixture; both preserve the 429 message, the error field, the bubble part, and the model_switch divider (getHistoryPage's `X-Next-Cursor` pagination untouched).
- `frontend/src/components/chat/MessageList.2385.test.tsx` (NEW, 4 render pins): the 429 bubble is VISIBLE in the history render (`getByTestId("message-error")`, `toBeVisible`, destructive classes + the verbatim gateway text); the model_switch renders as the visible `system-divider` with the switch text; the dead turn's last completed tool call + user message still render; **the live/history symmetry pin** — the live shape (a sessionErrors message) and the history shape (the fixture's transform) render through the same branch with byte-identical classNames, so the two views cannot disagree on whether a turn failed.

### 5. Strengthening 2 — the class boundary (stated in the PR body, restated here)

This fix covers the **RECORDED-BUT-DROPPED sub-class**: the error rode the wire and the store (the adapter carried `Message.Error` by design; `GetHistory` marshals it; the MCP `session_read` passes the same seam body through) and the FRONTEND transform dropped it. The **NEVER-RECORDED sub-class** — the envelope tear kills the lane before the error-bearing message is ever minted (the 2026-12-15 tear class) — is OUT OF SCOPE here; it is covered by the agentd tear-logging story (owning-pod ERROR + the correlated tear/re-establishment pair), the upstream pi fix filing (earendil-works/pi#13219 + the #2314 bridge), and the reconnect replay. The class is NOT falsely declared solved by this PR: a turn whose failure record never existed still cannot be rendered by any frontend fix.

### 6. Strengthening 4 — the MCP/store read path verified

The owner's evidence came through the agent-store MCP `session_read`. Verified in-tree: `cmd/workspace-agentd/mcp_server.go mcpSessionRead` → `client.SessionMessagesRaw` — a RAW passthrough of the seam's contract-message body (identity-stamp/image strips only), so the message-level `error` rides it BY CONSTRUCTION; the API `GetHistory` handler likewise marshals `[]session.Message` including `Error`. The three surfaces (MCP session_read, getHistory, getHistoryPage) therefore agree at the wire/data level on whether a turn failed; this fix closes the only divergent layer (the frontend transform both history paths share). Documented as agreement-by-wire, not a third frontend render surface — session_read is a raw JSON tool output, not a transcript UI.

---

## Born-red verification

The inherited pins plus this session's additions, transform UNFIXED (the five fix files checked out from origin/main, everything else intact — verified first-hand THIS session, superseding the inherited 17/22 count which predates the staged test additions): both pin files together = **22 failed / 6 passed of 28** (the 6 passing are the trivially-true documented-drop and clean-empty-drop pins) — the golden fixture's 429 message and model_switch DID NOT SURVIVE the transform, neither history path preserved them, and the render pins failed on the missing `message-error`/`system-divider` testids (the surfaces did not exist). Fix restored (git checkout HEAD of the five fix files): **28/28 green**. Full frontend unit suite: **252 files / 2927 tests, 0 failed** (re-run this session). Go: the store-side pin green, gofmt/vet clean. ESLint clean on all touched files (exit 0, this session).

CHANGELOG note: main carried a stranded mid-file `## [Unreleased]` (below 0.44.48) holding two merged-but-never-swept entries (the vite CVE fix, the D6 wake) — my correct top-of-file `[Unreleased]` tripped the repolint duplicate-heading guard. Fixed per the guard's own prescription ("collapse duplicates, bullets beneath"): ONE `[Unreleased]` at the top, my #2385 section first, the two stranded entries moved beneath (rescued — no release sweep could ever reach the mid-file heading); repolint all-checks-passed. The repair lanes (#2370/#2375) own the file-wide collapse; this lane touched only its own entries plus the mechanical rescue move.

---

## Artifacts

- Branch `fix/2385-history-error-render` → PR (see board evidence): 5 source/fixture/test files + this worklog + CHANGELOG [Unreleased] + COORDINATE.md row.
- Fix points map: (1) error on ContractMessage + Message view — §1/§2; (2) empty-parts survival + the visible bubble — §2/§3; (3) model_switch divider — §2/§3; (4) the born-red pins — §4; (5) the live/history symmetry — §2/§3/§4.

---

## Rebase leg (2026-12-18, the salvage-completion session)

The 2026-12-17 head `5163a508b` reached **CI all-green (45/45 checks: 35 success / 10 skip / 0 fail) + review round 0 APPROVED (findings none, REVIEW-LEDGER head 5163a508b)** — but the PR sat `mergeable: dirty`: main moved (016706ce1, PR #2403 the B1 send/settle suite) into the same CHANGELOG/COORDINATE region. Rebased in the worktree, first-hand:

- **CHANGELOG conflict resolved by carrying, not stacking**: main's new sendsettle `### Added` entry (born under the mid-file `[Unreleased]` this branch correctly collapsed) carried into the TOP `[Unreleased]` beneath the #2385 entry; the mid-file block stays deleted; exactly ONE `[Unreleased]`, zero duplicate `##` headings (repolint all-checks-passed re-run).
- **COORDINATE.md auto-merged** (both the #2403 row and this lane's row coexist); the row's worklog reference updated for the renumber.
- **post-rewrite renumber hook** renamed this worklog `NNNN_…` → `1437_…` and the rename + COORDINATE reference folded into the commit (the #2403 lane's renumber-leg precedent, one commit not two).
- **Re-verified on the rebased tree first-hand**: the 28 lane pins green (24 transform + 4 render), the pre-existing neighbors green (messages.test + messages.pagination.test + MessageList.test + MessagePart.test = 161 tests), the live-surface sibling MessagePart.toolErrors green (23 — the symmetry pair's other half), the Go store pin green, `make repolint` all-checks-passed. The fix source was untouched by the rebase (only CHANGELOG/COORDINATE/worklog-rename) — no re-run of the born-red A/B required; the round-0 review's born-red verification stands for the source.
- Pushed `224dcb7d5` (force-with-lease) to PR #2404; CI re-runs on the new head; hand off at APPROVED — never self-merge.

---

## Rebase leg 2 (2026-12-18, the dirty-main session)

The amended head `922eb738e` reached CI all-green (45/45: 35 success / 10 skip / 0 fail, verified first-hand via check-runs) + review round 1 APPROVED (github-actions, 2026-12-18T00:58:51Z, annotated `922eb738e`) — but the PR sat `mergeable: dirty` AGAIN: main moved (9591d40d6, PR #2378 the pi-upstream filing's docs legs) into COORDINATE.md's row region. Rebased in the worktree, first-hand:

- **COORDINATE.md conflict = the two-row coexist class, resolved by carrying both**: main updated the tsk-punctual-frontier-ambles row (its session-5..8 legs) while this branch adds its own row beneath the row's pre-update shape — resolved keeping main's UPDATED punctual row + this lane's row (zero conflict markers left; the auto-merged CHANGELOG kept exactly ONE `[Unreleased]`, repolint all-checks-passed re-run).
- **Re-verified on the rebased tree first-hand**: the 28 lane pins green (24 transform + 4 render), the pre-existing neighbors green (messages.test + messages.pagination.test + MessageList.test + MessagePart.test + MessagePart.toolErrors), the Go store pin green, `make repolint` all-checks-passed. The fix source was untouched by the rebase (COORDINATE.md only) — no born-red A/B re-run required; the round-0/round-1 reviews' born-red verification stands for the source.
- Pushed (force-with-lease) to PR #2404; CI re-runs on the new head; hand off at APPROVED — never self-merge.

---

## Merge leg (2026-12-19, the #2417 behavior-merge session)

The dirty-main class a third time — but now with REAL overlap: #2417 (squash `ef6087938`, released in 0.44.54) landed a fix in the SAME function (`transformHistory`) — the B2 render arm: the envelope threads verbatim onto `Message.error`, the zero-part assistant turn is kept and MARKED (canonical reason on drift), MessageBubble renders the turn-failure marker + verbatim reason, and `MessageBubble.turnFailure.test.tsx` is born-red 6/7. The merge (not a rebase — history-preserving) resolved the behavior union, first-hand:

- **The verification first**: main's landed transformHistory DOES render the #2385 error case — envelope-bearing assistant messages (the 429 shape) survive with the envelope verbatim; the marker renders even with partial content. So the ERROR half of this PR is superseded by #2417; the remaining delta is the model_switch divider + the keep-list contract walk + the Go store-side pin.
- **The one real behavior conflict**: this PR's synthesized ⚠️ `sessionErrorText` error PART would double-render every failed turn alongside #2417's landed `turn-failure` marker. Resolved by keeping the LANDED shape authoritative: the synthesis, its `sessionErrorText.ts` lib, the ChatPage extraction, and the MessagePart error-branch tweak were dropped (superseded scaffolding); the error-class matrix and render pins re-pointed at the envelope semantics (verbatim threading; empty-object drift → the canonical zero-part reason).
- **The union held, not regressed**: the unmarked zero-part shape stays KEPT + MARKED (#2417), compaction stays the TYPED record (#2417's B5 arm — this PR's old documented-drop disposition is superseded), model_switch now divides (#2385). The keep-list contract walk extended to the landed arms; #2417's born-red pins (MessageBubble.turnFailure.test.tsx) untouched and green.
- **types.ts**: #2417's stricter `error?: { code: string; message: string }` wins; this PR's `role: "system"` + `systemText` join it.
- **CHANGELOG**: the merged #2385 entry rewritten for the union under the TOP `[Unreleased]` (the #2417 supersession recorded in-entry); main's 0.44.54/0.44.53 sections verbatim; the mid-file stranded block stays collapsed (auto-merged to this branch's deletion); exactly ONE `[Unreleased]`.
- Pushed as a MERGE commit (no force push — the branch's history is preserved); CI + review re-run on the merge head; hand off at APPROVED — never self-merge.
- **Merge leg 2 (2026-12-19, the #2399 re-merge)**: main moved again (ce1e7ca2d, PR #2399 the idle-suspend veto — CONFLICTING in the shared CHANGELOG/COORDINATE region). Resolved: #2399's idle-suspend entry + #2415's stranded fan-out/wake-set entries carried into the TOP `[Unreleased]` (main's re-stranded mid-file block stays deleted — exactly ONE `[Unreleased]`, every entry once); COORDINATE the two-row keep-both (this lane's row + main's fuzzy-whistle row, both verbatim). Also first-hand: the round-0 full-suite race failure (`TestBoardWakeWorker_DeadSubscriberDropsLoudly`, api/internal/app board wake — zero delta relevance to this frontend lane) re-produced GREEN locally `-race -count=3` — the async-timing flake class under full-suite race load, re-rolled by this push.
