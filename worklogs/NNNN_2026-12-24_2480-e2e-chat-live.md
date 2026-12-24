# Worklog — #2480 G2: the e2e chat-live expansion (the render-class behaviors' e2e pins)

Lane: issue #2480's G2 (the e2e expansion lane) · worktree `/workspace/wt-g2` · branch `test/2480-e2e-chat-live` off origin/main @ 9ff8cf7ed · 2026-12-24

## 1. The charter

Issue #2480's gap inventory, G2: the e2e tier's chat-live coverage was ONE spec thin (`contract-stream-live-render-2469.spec.ts`, landed v0.44.73) — the chat's OTHER live render behaviors carried no e2e pins: the message appearance, the question render (the ✗+JSON dump shape — the owner's second symptom), the buttons render (the delayed-buttons shape), the error render, the model-switch render. Fill: the e2e specs for each enumerated render behavior, over the REAL binary's stream (the fake-harness lesson: the fake never exercises the real stream's shape — the #2469 iteration-2's real-binary coverage is the pattern), born-red per #2416.

Sibling lanes: G1 (the contract's render-class inventory) and G3/G4 (the parity matrix, the coverage gate) are separate lanes — this lane pins the behaviors at the e2e tier without touching the contract doc (no G1 claim filed at lane start; verified on origin/main @ 9ff8cf7ed: §2.9 carries B1–B9 with B9 the only landed live-render class — the e2e pins here are the executed evidence the later G1/G4 lanes can cite, not a contract edit).

## 2. The deliverable

`frontend/tests/e2e/contract-chat-live-render-2480.spec.ts` — five tests, one per render behavior, over the landed #2469 harness shape (route interception, the contract-stream mock, complete SSE bodies per connection, reconnects advancing the turn, every body opening with a snapshot frame, every snapshot row carrying the phrase+internal PAIR):

1. **`sent_message_appears_live_e2e`** — the composer's send renders the sent message IMMEDIATELY: the POST `/prompt` round-trip is deliberately HUNG in the mock (the request captured, never answered), the optimistic bubble is asserted visible while that round-trip is still in flight (history does not yet carry the message, so any render is the optimistic one — a render that waits for the round-trip cannot appear), the reply's keyed deltas render LIVE under the same hung POST, then the REAL wire's `MESSAGE_START` user echo reconciles the optimistic twin to EXACTLY ONE bubble after the stream's idle (the #447 eventual-consistency guard observed in both directions: mid-turn the echo's reconcile does NOT wipe the twin; post-idle the identity-keyed drop fires exactly once). No reload: the after-load marker + a main-frame navigation counter.
2. **`question_tool_card_never_json_dump_e2e`** — the question-shaped tool part renders the STRUCTURED question card, never the ✗+raw-JSON dump, on BOTH paths: LIVE (the ask arrives mid-turn as the `PART_TYPE_TOOL` part whose input is the questions payload — bytes on the ABI wire, base64 in protojson, exactly what the production emission serves over the real `session.tool.input.ended` family) and HISTORY (the owner's exact reported shape: the error-arm ask, `{questions: [...]}` wrapper, `state.status "error"` + `ask unresolved: session lost` — the card renders, the sibling error block renders, and the literal `"questions"` JSON key never leaks into the transcript text). The two real payload shapes both covered: the `{questions:[…]}` wrapper (history) and the single bare object (live); shape-keyed across the tool names (`question`, `ask_user`).
3. **`ask_buttons_render_live_e2e`** — the delayed-buttons shape closed: the snapshot row carries NO pending inputs, the ask exists ONLY as the live `INPUT_REQUEST` frame (`INPUT_KIND_QUESTION`, header/question/options `[{label, description}]`), and the ask's OPTION BUTTONS render within the live window (no idle ever served before the assertions), toggle (`aria-pressed`), and answer it: the submit POSTs the REAL reply route (`/question/:id/reply` — note: `inputApi.questionReply` does NOT hit the `inputs/*/reply` path the #2469 spec defensively mocked; this pin asserts the payload on the real route).
4. **`error_turn_renders_e2e`** — the error-bearing turn renders, never silence: the live `EVENT_TYPE_ERROR` frame (the translator's emission shape for the real `session.error` payload: `{code, message}`; the verbatim `429 No deployments available` — the 2026-12-13 zero-part-turn incident's message) surfaces the reason in the live window (the ⚠️ arm, inside `sessionErrorText`'s mapped arm so the verbatim substring is pinned); after the stream's idle the zero-part error-bearing history record (`pkg/session.Message.Error` riding the message — deliberately not a PartType; `error: {code: "provider_error", message}`) survives the stream-driven reconcile as the `TurnFailureMarker` (`data-testid="turn-failure"`, "Turn failed" + the verbatim reason) — what the live stream showed, the transcript still shows; never a clean empty completion; the user's own turn still renders beside it.
5. **`model_switch_divider_renders_e2e`** — the model_switch record renders the system divider through the stream-driven reconcile without a reload: BOTH wire shapes (the full `fromModel`+`toModel` record → "Switched model: glm-5.3-flash → glm-5.3"; the pi store's to-only shape → "Switched model: glm-4.7" — `modelSwitchDivider`'s every-endpoint honesty), count-pinned at 2 dividers, with the surrounding user/assistant bubbles intact. (The ABI has no live model-switch event — the record rides the transcript; the pin is that the record is attributable through the reconcile the STREAM drives, never waiting for a manual reload.)

### The real-wire fixture vocabulary (the fake-harness lesson applied)

Every frame a fixture carries is the PRODUCTION translator's emission shape over the REAL binary's captured stream, not an invented shape:

- text: `PART_START` announcing the **derived `txt_` identity** (`txt_msg_2480_stream_0` — `derivedTextPartID` = assistantMessageID + ordinal; the real 2.x `session.text.*` family carries NO part id), deltas KEYED to it, the authoritative `PART_END` (the #2469 iteration-2 shapes, verified against `pkg/agent/opencode/testdata/golden/sse_events_2_4_5_live_abi.want.jsonl` and the captured raw stream `testdata/sse_events_2_4_5_live.jsonl`).
- the echo: `MESSAGE_START` with the `MESSAGE_TYPE_USER` message (the binary's message-updated for the persisted send).
- the ask: the payload riding `ToolPart.input` as BYTES (`base64Of(payload)` in the fixture — protojson's bytes encoding; the browser's `fromJson(StreamFrameSchema)` decodes exactly this), verified against `contract.proto` (`ToolPart.input bytes = 3`) and the asks golden.
- the failure: `EVENT_TYPE_ERROR` `{code, message}` (the translator maps the real payload's `{type, message}` — `translateErrorPayload`, translate_abi.go:1428) and the zero-part history record with the `provider_error` envelope (the #2417/#2385 keep-list shapes).
- the switch: `MESSAGE_TYPE_MODEL_SWITCH` with `from_model`/`to_model` ModelRefs (contract.proto:196-198), the pi to-only shape per `messages.2385.test.ts:181`.

### The no-reload proof upgraded (honest marker)

The #2469 spec's reload marker (`page.addInitScript(() => { window.__noReload = true })`) re-arms on EVERY reload — a document that reloaded would still pass it. This spec keeps the idiom's intent but makes it honest: the flag is set via `page.evaluate` AFTER load (nothing re-arms it; a reload wipes it) PLUS a main-frame `framenavigated` counter registered after `goto` (asserted 0 at the end). A reload reddens the pin. (The #2469 spec's marker is left as-is — its lane's record; upgrading it is not this lane's file.)

## 3. Born-red — the mutation A/B (first-hand, per #2416)

Every pin verified RED against its behavior's failure shape (temporary source mutations, backed up to `/tmp/opencode/g2-bornred/`, NEVER committed; each reverted and the suite re-verified GREEN after):

| Mutation | The failure shape reintroduced | Result |
|---|---|---|
| M1 — `ChatPage.doSendNow`: the optimistic `setLocalMessages([..., userMsg])` muted | the sent message waits for the round-trip/history (the #2469 owner symptom's message-appearance class) | `sent_message_appears_live_e2e` RED (over the hung POST the bubble never renders) |
| M2 — `MessagePart.questionsInputOf` muted (`return null`; the pre-fix generic ToolDetails arm) | the ask renders ✗ + the raw-JSON dump (the owner's second symptom) | `question_tool_card_never_json_dump_e2e` RED |
| M3 — `ChatPage` fold→prompt mapping: `options: []` (the options dropped) | the delayed-buttons shape (the ask's options the late part) | `ask_buttons_render_live_e2e` RED |
| M4 — `transformHistory`: the pre-#2417 parts-length valve (`rawParts.length === 0 → null`, placed after the model_switch arm so it isolates the user/assistant valve) | error-bearing zero-part turns dropped at the history valve (the #2385 IC-1 class) | `error_turn_renders_e2e` RED (no TurnFailureMarker) |
| M5 — `transformHistory`: the keep-list's `model_switch` arm removed (the pre-#2385 type valve) | model switches silently swallowed | `model_switch_divider_renders_e2e` RED (no divider) |

Post-revert: the 5/5 suite GREEN (21–27s per focused run, 27.0s final). The mutation A/B discriminates: each mutation reddened EXACTLY its own pin; the other four stayed green (verified per run — each grep-scoped run executed only its pin, and the final post-revert run covers all five green).

## 4. Verification (first-hand)

- `tsc --noEmit` clean (the spec included; two draft-round TS errors fixed — an unused route param, a `noUncheckedIndexedAccess` array index replaced with an explicit construction).
- The spec: 5/5 GREEN (three times: post-fix, post-M-revert, final). Two draft failures were test-design, not behavior gaps, and are recorded for the next lane: (a) the live-window assertion must expect the keyed deltas' PARTIAL (the full text only lands on the authoritative `PART_END`) — the first draft asserted the full reply live; (b) the hung-POST discriminator requires the phase flag flip inside the route handler (the first draft never flipped `sent`, so the stream stayed idle forever); (c) the post-idle option count needs the live ask's TRANSCRIPT record in the post-turn history (the store persists the ask — the draft omitted it, so the live card's post-idle disappearance looked like a dup-loss); (d) `getByRole("button", {name: /Dismiss/i})` is a strict-mode violation (AgentPrompt's ✕ `aria-label="Dismiss"` + the footer button) — the Dismiss line dropped, the option buttons + Submit are the behavior's surface.
- Neighbors: the same-harness-shape specs 23/23 GREEN (`contract-stream-live-render-2469`, `contract-stream`, `streaming`, `live-update-1687`, `history-error-banner`, `tool-error-visibility`, `history-rendering`) — no interference.
- The full e2e tier: `npx playwright test` — result recorded in §6 below.
- Sandbox notes: `npm ci` (932 packages, 24s) with esbuild's postinstall blocked by the allowScripts gate — `node node_modules/esbuild/install.js` run by hand before anything vite-shaped would start; `npx playwright install chromium` (headless) for the browser. No repo file touched by either.

## 5. The honest boundaries

- The specs drive the contract stream through the PRODUCTION translator's emission SHAPES as fixtures; they do not spawn the real binary (that tier is the origin-pin job's REAL-BINARY pin, `livestream_real_binary_2469_test.go` — G2's charter is the e2e tier's render behaviors, and the #2469 iteration-2 lesson these fixtures implement is "speak only the real wire's shape", which is what killed the iteration-1 fake's invented `session.next.*` family).
- The G1 contract edit (the render-class inventory) is NOT this lane's file — no `docs/harness-behavior-contract.md` change here; the pins are ready to be cited by G1/G4's enumeration and gate.
- The #2469 spec's weak reload marker is documented (§2), not touched.

## 6. Files + runs

- `frontend/tests/e2e/contract-chat-live-render-2480.spec.ts` (NEW — the five pins above).
- `CHANGELOG.md` ([Unreleased] block), `COORDINATE.md` (the claim), this worklog. NOTHING else — no frontend source, no contract doc, no CI file (the e2e lane runs the whole `tests/e2e` dir; no run-filter change needed).
- Full e2e tier run: `npx playwright test --reporter=line` — **315 passed, 13 skipped, 0 failed** (13.6m, 328 tests collected incl. this lane's 5; workers 2, retries 1 — no flake needed a retry in this run). Recorded first-hand from the lane's completed full-tier run on this head, 2026-12-24.
