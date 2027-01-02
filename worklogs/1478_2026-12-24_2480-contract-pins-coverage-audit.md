# #2480 audit A — the contract-vs-executed-pins coverage audit (the G4 lane's manual instantiation)

**Date:** 2026-12-24
**Session:** AUDITOR-A, manually dispatched by the orchestrator (the audit's charter: the harness-behavior contract's enumerated behaviors × the executed pins' coverage — files / CI execution / born-red, first-hand)
**Branch:** `audit/2480-contract-pins-coverage` (worktree `wt-audit-a`, from origin/main `ae2161865`)

## §1 The method (first-hand verification, no doc-trusting)

Every audit dimension was verified with grep/execution on the landed head, never from the contract's prose alone:

- **(a) files** — every pin file the contract names (B0–B9 + RC-1–RC-6, docs/harness-behavior-contract.md rev 4 incl. §2.10's G1 render-class inventory — LANDED) was checked for existence on disk.
- **(b) CI execution** — the Makefile's tier-1 battery selectors were checked against real test funcs (the battery's own r1 rule), the workflows' invocations were read (ci.yml's `test-full` sweep, the origin-pin job, the vitest lanes, e2e-pr's Playwright lane, the nightly's tier-2, release.yml's fail-closed tier-3).
- **(c) born-red** — the pin files' headers and the lane worklogs (1469, 1472, 1473, 1474, 1475, 1465, 1435) were grepped for the first-hand A/B records.

## §2 The per-behavior coverage table (the audit's core output)

Legend — files / CI / born-red: ✅ present-and-verified; ⚠️ present with a named qualification; ❌ absent.

| Behavior | (a) Pins' files | (b) Pins' CI execution | (c) Born-red evidence | Verdict |
|---|---|---|---|---|
| **B0** never-silence (meta) | meta-rule — no standalone file (by design; every suite's zero-silence ledger assertion implements it) | every battery leg + `test-full`'s `./...` sweep (ci.yml:510, every PR — no path filters) | the sendsettle ledger's zero-silence arm (RED names every silent cell) | ✅ covered-by-construction |
| **B1** send/settle totality | `tests/harness/sendsettle/` + `admission_redelivery_2257_test.go` + `provider429_test.go`+golden + `board_subscription_matcher_test.go` + `board_2118_pins_test.go` — ALL EXIST | battery B1 legs (selectors verified against real funcs) + `test-full` | sendsettle's born-red empty-turn silence arm; the 2257 family's born-red record | ✅ |
| **B2** typed-failure fidelity | `pkg/session/turnfailure_test.go`, pi+opencode `turnfailure_pins_test.go`, `messages.test.ts`(:215/:234 verified in-tree), `MessageBubble.turnFailure.test.tsx`, `messages.2385.test.ts`, `MessageList.2385.test.tsx`, `history-error-modelswitch.fixture.json`, `MessagePart.toolInputMatrix.test.tsx` — ALL EXIST | battery B2 leg ran only `TestTurnFailure` (pkg/session) — **the adapters' translation matrix was NOT in the named battery** (rode `test-full` only) → **FIXED this audit** (battery leg added, 7 pi + 10 opencode pins verified green first-hand); vitest runs the L4 pins | 22/28 RED pre-fix (#2404's A/B, worklog 1473 + the merge record); born-red records in the pin files | ✅ after the fix |
| **B3** status truth | `session_status_vocab_test.go` (TestPin_D9_* verified), `busy_settle_1722_test.go` (TestCachedState_* verified), `slot_gate_live_pins_test.go`, `proxy_reconcile_state_test.go`, the SessionActivityProvider family (resyncBusy/busySnapshot/confirmBusy/sseStaleness/lane4b — ALL EXIST), `session-view-resume-matrix.spec.ts` | battery B3 leg + `test-full` + vitest + e2e-pr's unfiltered Playwright lane | the D9-matrix + reconcile-heal families' born-red records; the #2326/#2334 matrix's false-green guard | ✅ |
| **B4** long-chain endurance | `tests/harness/longchain/` (exists; no build tag → rides `test-full`) | battery's credential-free leg + tier-2 nightly (cron 04:00 UTC, verified) + tier-3 (release.yml needs-chain, fail-closed — verified) | born-red on the injected mid-chain halt (in-file record) | ✅ |
| **B5** compaction completion | `tests/harness/compaction/` + the seam compact-arm pins — EXIST; L4 render arm `MessageBubble.compactionRecord.test.tsx` EXISTS | battery B5 leg + suites leg + `test-full` + vitest (L4) | `TestBornRed_InjectedCompactionAbort` / `_BoundaryNeverFires` / `_SilentTruncation` / `_IncoherentContinuation` — THE born-red battery, in-file (verified) | ✅ |
| **B6** stream integrity | `user_broker_test.go`, `message_integrity_test.go`, `replay_test.go`, `client_resume_test.go` (pkg/abi has its own ci.yml race job :694), the corrupt-frame pins, `session-view-resume.spec.ts` — ALL EXIST | battery B6 leg + `test-full` + e2e-pr | born-red on the stale-busy-after-reconnect shape (in-file); the sse-reconnect suite's born-red record | ✅ |
| **B7** lifecycle-edge recovery | `turntail.go`+pins, the opencode turn-resume supervisor pins, `authority_orphan_sweep_test.go`, `control_socket_parity_gate_test.go`, `third_harness_proof_test.go`, `tests/harness/restartmidwork/`, L4 `MessagePart.orphanAborted.test.tsx` — ALL EXIST | battery B7 legs (turntail/reseed/parity/third-harness/restartmidwork — selectors verified) + `test-full` + vitest (L4) | `TestHarnessRestartMidWorkFailureModesBornRed` (verified func); the four failure modes' arm-contrast born-red | ✅ |
| **B8** history completeness | `proxy_history_pagination_test.go`, `paginate_contract_history_test.go`, `verifydelivery_test.go` (TestAdapter_CountMessages_* verified), L4 `messages.pagination.test.ts` — ALL EXIST | battery B8 leg ran only `TestAdapter_CountMessages` — **the API cursor-walk pins were NOT in the named battery** (rode `test-full` only) → **FIXED this audit** (battery leg added, verified green incl. the 410/502 reaper guards); `test-full` | the #987 born-red (TestBornRed_SilentTruncation, B5's suite) + the cursor-walk pins' records | ✅ after the fix |
| **B9** live streaming render (#2469) | `emission_register_pin_test.go`, `translate_text_stream_2469_test.go`, `fold_text_stream_2469_test.go`, `livestream_real_binary_2469_test.go`, `useContractStream.2469.test.tsx`, `MessagePart.2469.test.tsx`, `fold.2469b.test.ts`, e2e `contract-stream-live-render-2469.spec.ts` — ALL EXIST | origin-pin job WIRED (ci.yml:830, `TestPin_2469_RealBinaryLivestream`, `PIN_IS_2X`-gated with the documented disarm — verified); `test-full` reaches the Go pins; vitest reaches the component pins; e2e-pr's unfiltered `npx playwright test` runs the spec (playwright.config.ts: testDir ./tests/e2e, no filters — verified) — **but the named tier-1 battery had NO contract-B9 leg** (the battery's "B9-B13 fleet bounds" leg is a DIFFERENT numbering) → **FIXED this audit** (battery B9 leg added: TestPin_ER_ ×4 + TestPin_2469_ ×4 + ×3, all verified green first-hand) | `livestream_real_binary_2469_test.go:160` "BORN-RED first-hand on origin/main b3545795a" (0→8 mid-turn render states); `emission_register_pin_test.go` header (2/4 RED pre-fix → 4/4 GREEN, first-hand A/B); `MessagePart.2469.test.tsx:15` (2/4 RED pre-fix); worklogs 1469/1472 | ✅ after the fix |
| **RC-1** message appearance | `useContractStream.2469.test.tsx` + the e2e spec (`tokens_stream_live_no_reload_e2e`, `unjoinable_frames_never_render_e2e`) — EXIST | vitest + e2e-pr (unfiltered lane) | the pair-bearing heal A/B (worklog 1472; in-file pre-fix shape records) | ✅ |
| **RC-2** question render | `MessagePart.2469.test.tsx` + e2e `question_ask_live_e2e` — EXIST | vitest + e2e-pr | 2/4 RED pre-fix → 4/4 GREEN (file header + worklog 1472) | ✅ |
| **RC-3** buttons render | the e2e spec's `question_ask_live_e2e` + `useContractStream.2469.test.tsx` — EXIST | vitest + e2e-pr | the delayed-buttons shape (worklog 1472's runtime trace) | ✅ |
| **RC-4** error render | `MessageBubble.turnFailure.test.tsx`, `messages.test.ts:215/:234` (verified byte-level), `MessageList.2385.test.tsx`, the golden fixture, e2e `history-error-banner.spec.ts`, SUPPORTING `turnfailure_pins_test.go` — ALL EXIST | vitest + e2e-pr; `test-full` for the Go supporting pin | 22/28 RED pre-fix (#2417's born-red, demonstrated pre-fix per worklog 1435/1473) | ✅ |
| **RC-5** model-switch render | `messages.2385.test.ts` (keep-list contract), `MessageList.2385.test.tsx` — EXIST | vitest | 22/28 RED pre-fix → green (#2404, commit a949eac09 — verified first-hand in worklog 1473) | ✅ |
| **RC-6** ready-state render | `ChatPage.2446` / `QuestionPrompt.2446` / `PermissionPrompt.2446` / `ChatHistoryErrorBanner.2446` / `ModelSelector.2446` / `Sidebar.2446` / `Sidebar.harness` / `HarnessPickerDialog` — ALL EXIST | vitest (`npx vitest run`, full sweep) | 10 pins RED across 6 files → 18/18 GREEN (worklog 1465, first-hand A/B) | ✅ |
| **G2's e2e expansion (landed #2482)** | `contract-chat-live-render-2480.spec.ts` (the five render-class specs) — EXISTS | e2e-pr's unfiltered Playwright lane (frontend-touching PRs; the changes gate defaults to RUN — verified) | M1–M5 born-red first-hand, reverted → 5/5 green (commit 76960e1a2 + worklog 1474) | ✅ |
| **G3's parity matrix (landed #2483)** | `cmd/workspace-agentd/parity_matrix_2480_test.go` — EXISTS | `test-full`'s `./...` sweep (every PR) | the missing-cell detection IS the born-red (the opencode ABI-forwarding cell) | ✅ |

## §3 The gaps found (the findings inventory)

**F1 — the battery's enumeration omitted the contract's B9 (the streaming-render pins) [dimension b, GAP].**
`make harness-behavior-tier1` — the contract §6's named per-PR gate — enumerated B0–B8's pin families but had NO leg for the contract's B9: `emission_register_pin_test.go` (TestPin_ER_ ×4), `translate_text_stream_2469_test.go` (TestPin_2469_ ×4), `fold_text_stream_2469_test.go` (TestPin_2469_ ×3). The battery's "B9-B13 fleet bounds" leg is a DIFFERENT (incident-fix) numbering that happens to share the label. The pins were not dark (`test-full`'s `./...` sweep runs them every PR), but the named gate's per-behavior enumeration was incomplete — exactly the class G4's gate exists to catch. **Mechanical fix LANDED this audit:** the battery's B9 leg added (the real-binary pin stays ci.yml's origin-pin job — it needs the pinned binary, not the battery).

**F2 — the battery's B2 leg omitted the adapters' translation matrix [dimension b, GAP].**
The battery's B2 leg ran only `pkg/session`'s `TestTurnFailure`; the contract §6's B2 tier-1 cell names the pi+opencode zero-part/partial translation matrix as tier-1. The pins rode `test-full` only. **Mechanical fix LANDED:** the battery's B2 (cont.) legs added — pi `TestTranslateAssistant_|TestTranslateEntries_` (7 pins) + opencode's zero-part/turn-failure/V2 families (10 pins), selectors verified green first-hand.

**F3 — the battery's B8 leg omitted the API cursor-walk pins [dimension b, GAP].**
Same class: the battery ran `TestAdapter_CountMessages` only; §6's B8 tier-1 cell names the store+API cursor-walk pins. **Mechanical fix LANDED:** the battery's B8 (cont.) leg added — `api/internal/handlers` `TestGetHistory_|TestPaginateContractHistory_` (the #987 class's L3 arm), verified green first-hand (incl. the 410-reaper/502 guard arms).

**F4 — the G4 coverage-completeness gate does not exist in-tree [dimension b, GAP — NOT mechanically fixable in this audit's scope].**
No script, Makefile target, or CI step asserts "the contract's enumerated behaviors × the executed pins' coverage" (grep first-hand: zero hits for a coverage-completeness gate). THIS audit is the lane's manual instantiation; the permanent gate (deriving the pin inventory from the contract md and asserting presence + CI wiring at PR time) remains #2480's G4 charter. The battery-completion legs above are the gate's first mechanical fruit: the named battery now enumerates every behavior's families.

**F5 — residual risk (observation, not a gap): the e2e tier's changes-gate.**
e2e-pr's e2e job runs on frontend-touching PRs only (`^frontend/` detection). A backend-only PR that changed the contract stream's wire shape in a way the Go pins don't catch would skip the e2e render specs. The residual exposure is narrow (the real-binary pin + the translate/fold pins + `test-full` run on every PR and pin the backend half of the seam), and widening the gate's scope is a policy change beyond this audit's mechanical-fix charter. Recorded for the G4 gate's design (the gate should key the e2e lane on `pkg/abi`/`api/internal`/`cmd/workspace-agentd` changes too).

## §4 The mechanical fix (landed in this PR)

`Makefile` — the tier-1 battery's per-behavior enumeration completed (F1/F2/F3), every new selector verified against real funcs AND green on the landed head before landing (the battery's own r1 rule):

- B9 leg (NEW): `TestPin_ER_` (cmd/workspace-agentd, 4/4 PASS) + `TestPin_2469_` (pkg/agent/opencode, 4/4 PASS) + `TestPin_2469_` (pkg/abi/abiclient, 3/3 PASS).
- B2 (cont.) legs (NEW): pi 7/7 PASS + opencode 10/10 PASS.
- B8 (cont.) leg (NEW): api/internal/handlers PASS (ok, incl. TestGetHistory_Harness404_Returns410AndReapsIndexRow and the 502-guard arms).
- The battery's header comment records the audit's completion and the r1 verification.

## §5 The verdict

The contract's enumerated behaviors (B0–B9 + RC-1–RC-6, rev 4 with the G1 inventory) are **fully covered on the files dimension** (every named pin exists first-hand) and **fully covered on the born-red dimension** (every class's A/B record is first-hand, in-file or in its lane worklog). The **CI-execution dimension had three battery-enumeration gaps** (F1/F2/F3 — execution existed only via the `test-full` sweep, not the named gate) — **landed** — and one structural absence (F4 — the G4 gate itself), which is #2480's remaining charter and this audit's manual instantiation.

Refs: #2480 (the audited issue), #2469/#2482/#2483 (the landed lanes this audit verified).
