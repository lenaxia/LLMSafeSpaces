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
| **B2** typed-failure fidelity | `pkg/session/turnfailure_test.go`, pi+opencode `turnfailure_pins_test.go`, `messages.test.ts`(:215/:234 verified in-tree), `MessageBubble.turnFailure.test.tsx`, `messages.2385.test.ts`, `MessageList.2385.test.tsx`, `history-error-modelswitch.fixture.json`, `MessagePart.toolInputMatrix.test.tsx` — ALL EXIST | at the audit's base (ae2161865) the battery leg ran only `TestTurnFailure` (pkg/session) — **#2484 (c816c1ae2) landed the adapters' battery legs mid-audit** (its broader selectors `TestTranslateAssistant\|TestTranslateEntries` + `TestTranslateMessage\|TestTranslateV2Message\|TestTranslateV2History\|TestApplyV2IdleOutcome`, verified green on the resolved head); vitest runs the L4 pins | 22/28 RED pre-fix (#2404's A/B, worklog 1473 + the merge record); born-red records in the pin files | ✅ |
| **B3** status truth | `session_status_vocab_test.go` (TestPin_D9_* verified), `busy_settle_1722_test.go` (TestCachedState_* verified), `slot_gate_live_pins_test.go`, `proxy_reconcile_state_test.go`, the SessionActivityProvider family (resyncBusy/busySnapshot/confirmBusy/sseStaleness/lane4b — ALL EXIST), `session-view-resume-matrix.spec.ts` | battery B3 leg + `test-full` + vitest + e2e-pr's unfiltered Playwright lane | the D9-matrix + reconcile-heal families' born-red records; the #2326/#2334 matrix's false-green guard | ✅ |
| **B4** long-chain endurance | `tests/harness/longchain/` (exists; no build tag → rides `test-full`) | battery's credential-free leg + tier-2 nightly (cron 04:00 UTC, verified) + tier-3 (release.yml needs-chain, fail-closed — verified) | born-red on the injected mid-chain halt (in-file record) | ✅ |
| **B5** compaction completion | `tests/harness/compaction/` + the seam compact-arm pins — EXIST; L4 render arm `MessageBubble.compactionRecord.test.tsx` EXISTS | battery B5 leg + suites leg + `test-full` + vitest (L4) | `TestBornRed_InjectedCompactionAbort` / `_BoundaryNeverFires` / `_SilentTruncation` / `_IncoherentContinuation` — THE born-red battery, in-file (verified) | ✅ |
| **B6** stream integrity | `user_broker_test.go`, `message_integrity_test.go`, `replay_test.go`, `client_resume_test.go` (pkg/abi has its own ci.yml race job :694), the corrupt-frame pins, `session-view-resume.spec.ts` — ALL EXIST | battery B6 leg + `test-full` + e2e-pr | born-red on the stale-busy-after-reconnect shape (in-file); the sse-reconnect suite's born-red record | ✅ |
| **B7** lifecycle-edge recovery | `turntail.go`+pins, the opencode turn-resume supervisor pins, `authority_orphan_sweep_test.go`, `control_socket_parity_gate_test.go`, `third_harness_proof_test.go`, `tests/harness/restartmidwork/`, L4 `MessagePart.orphanAborted.test.tsx` — ALL EXIST | battery B7 legs (turntail/reseed/parity/third-harness/restartmidwork — selectors verified) + `test-full` + vitest (L4) | `TestHarnessRestartMidWorkFailureModesBornRed` (verified func); the four failure modes' arm-contrast born-red | ✅ |
| **B8** history completeness | `proxy_history_pagination_test.go`, `paginate_contract_history_test.go`, `verifydelivery_test.go` (TestAdapter_CountMessages_* verified), L4 `messages.pagination.test.ts` — ALL EXIST | at the audit's base the battery leg ran only `TestAdapter_CountMessages` — **#2484 landed the API/opencode cursor-walk legs mid-audit** (`TestGetHistory\|TestPaginateContractHistory` + `TestAdapter_CountMessages\|TestVerifyDelivery`, verified green on the resolved head); `test-full` | the #987 born-red (TestBornRed_SilentTruncation, B5's suite) + the cursor-walk pins' records | ✅ |
| **B9** live streaming render (#2469) | `emission_register_pin_test.go`, `translate_text_stream_2469_test.go`, `fold_text_stream_2469_test.go`, `livestream_real_binary_2469_test.go`, `useContractStream.2469.test.tsx`, `MessagePart.2469.test.tsx`, `fold.2469b.test.ts`, e2e `contract-stream-live-render-2469.spec.ts` — ALL EXIST | origin-pin job WIRED (ci.yml:830, `TestPin_2469_RealBinaryLivestream`, `PIN_IS_2X`-gated with the documented disarm — verified); `test-full` reaches the Go pins; vitest reaches the component pins; e2e-pr's unfiltered `npx playwright test` runs the spec (playwright.config.ts: testDir ./tests/e2e, no filters — verified) — **at the audit's base the named battery had NO contract-B9 leg; #2484 landed it mid-audit** (c816c1ae2's Makefile:745-748 — the identical `TestPin_ER_`/`TestPin_2469_` selectors, verified first-hand and green on the resolved head; the battery's "B9-B13 fleet bounds" leg is a different numbering) | `livestream_real_binary_2469_test.go:160` "BORN-RED first-hand on origin/main b3545795a" (0→8 mid-turn render states); `emission_register_pin_test.go` header (2/4 RED pre-fix → 4/4 GREEN, first-hand A/B); `MessagePart.2469.test.tsx:15` (2/4 RED pre-fix); worklogs 1469/1472 | ✅ |
| **RC-1** message appearance | `useContractStream.2469.test.tsx` + the e2e spec (`tokens_stream_live_no_reload_e2e`, `unjoinable_frames_never_render_e2e`) — EXIST | vitest + e2e-pr (unfiltered lane) | the pair-bearing heal A/B (worklog 1472; in-file pre-fix shape records) | ✅ |
| **RC-2** question render | `MessagePart.2469.test.tsx` + e2e `question_ask_live_e2e` — EXIST | vitest + e2e-pr | 2/4 RED pre-fix → 4/4 GREEN (file header + worklog 1472) | ✅ |
| **RC-3** buttons render | the e2e spec's `question_ask_live_e2e` + `useContractStream.2469.test.tsx` — EXIST | vitest + e2e-pr | the delayed-buttons shape (worklog 1472's runtime trace) | ✅ |
| **RC-4** error render | `MessageBubble.turnFailure.test.tsx`, `messages.test.ts:215/:234` (verified byte-level), `MessageList.2385.test.tsx`, the golden fixture, e2e `history-error-banner.spec.ts`, SUPPORTING `turnfailure_pins_test.go` — ALL EXIST | vitest + e2e-pr; `test-full` for the Go supporting pin | 22/28 RED pre-fix (#2417's born-red, demonstrated pre-fix per worklog 1435/1473) | ✅ |
| **RC-5** model-switch render | `messages.2385.test.ts` (keep-list contract), `MessageList.2385.test.tsx` — EXIST | vitest | 22/28 RED pre-fix → green (#2404, commit a949eac09 — verified first-hand in worklog 1473) | ✅ |
| **RC-6** ready-state render | `ChatPage.2446` / `QuestionPrompt.2446` / `PermissionPrompt.2446` / `ChatHistoryErrorBanner.2446` / `ModelSelector.2446` / `Sidebar.2446` / `Sidebar.harness` / `HarnessPickerDialog` — ALL EXIST | vitest (`npx vitest run`, full sweep) | 10 pins RED across 6 files → 18/18 GREEN (worklog 1465, first-hand A/B) | ✅ |
| **G2's e2e expansion (landed #2482)** | `contract-chat-live-render-2480.spec.ts` (the five render-class specs) — EXISTS | e2e-pr's unfiltered Playwright lane (frontend-touching PRs; the changes gate defaults to RUN — verified) | M1–M5 born-red first-hand, reverted → 5/5 green (commit 76960e1a2 + worklog 1474) | ✅ |
| **G3's parity matrix (landed #2483)** | `cmd/workspace-agentd/parity_matrix_2480_test.go` — EXISTS | `test-full`'s `./...` sweep (every PR) | the missing-cell detection IS the born-red (the opencode ABI-forwarding cell) | ✅ |

## §3 The gaps found (the findings inventory — AS CORRECTED BY THE REVIEW ROUND, §6)

**F1 — the battery's enumeration omitted the contract's B9 (the streaming-render pins) [dimension b, GAP at the audit's base — FIXED BY #2484 MID-AUDIT].**
`make harness-behavior-tier1` — the contract §6's named per-PR gate — enumerated B0–B8's pin families but had NO leg for the contract's B9 at the audit's base (ae2161865). While the audit was in flight, **#2484 (c816c1ae2) landed the B9 leg itself** (c816c1ae2's Makefile:745-748 — the identical `TestPin_ER_`/`TestPin_2469_` selectors, verified first-hand on the resolved head and green). The battery's "B9-B13 fleet bounds" leg is a DIFFERENT (incident-fix) numbering that happens to share the label — that finding stands.

**F2 — the battery's B2 leg omitted the adapters' translation matrix [dimension b, GAP at the audit's base — FIXED BY #2484 MID-AUDIT].**
At the audit's base the battery's B2 leg ran only `pkg/session`'s `TestTurnFailure`; the contract §6's B2 tier-1 cell names the pi+opencode zero-part/partial translation matrix as tier-1. **#2484 landed those legs** (its broader selectors `TestTranslateAssistant|TestTranslateEntries` + `TestTranslateMessage|TestTranslateV2Message|TestTranslateV2History|TestApplyV2IdleOutcome` — verified green on the resolved head).

**F3 — the battery's B8 leg omitted the API cursor-walk pins [dimension b, GAP at the audit's base — FIXED BY #2484 MID-AUDIT].**
Same class: at the audit's base the battery ran `TestAdapter_CountMessages` only; §6's B8 tier-1 cell names the store+API cursor-walk pins. **#2484 landed them** (`TestGetHistory|TestPaginateContractHistory` + `TestAdapter_CountMessages|TestVerifyDelivery` — verified green on the resolved head).

**F4 — the G4 coverage-completeness gate [SUPERSEDED — #2484 LANDED THE GATE].**
At the audit's base no gate asserted the contract's behaviors × the executed pins' coverage (grep verified on ae2161865). **#2484 landed exactly that gate while the audit was in flight**: `docs/harness-behavior-pins.json` (the per-behavior executed-pin manifest — one row per B0–B9, the pin files + the executing lane) + `pkg/repolint/harness_behavior_coverage.go` (the repolint check reddening a behavior's missing pins/lane at PR time). This audit's manual instantiation independently derived the same shape and corroborates the gate's premises (the coverage table above).

**F5 — residual risk (observation, stands): the e2e tier's changes-gate.**
e2e-pr's e2e job runs on frontend-touching PRs only (`^frontend/` detection). A backend-only PR that changed the contract stream's wire shape in a way the Go pins don't catch would skip the e2e render specs. The residual exposure is narrow (the real-binary pin + the translate/fold pins + `test-full` run on every PR and pin the backend half of the seam), and widening the gate's scope is a policy change beyond this audit's mechanical-fix charter. Recorded for the G4 gate's design (the gate should key the e2e lane on `pkg/abi`/`api/internal`/`cmd/workspace-agentd` changes too).

**F0 — the review round's correctness finding (this PR's own defect): the rebase collision.**
The audit branch was cut from ae2161865; #2484 merged to main mid-flight; the branch's re-parenting commit (f58167ec8) carried **six unresolved merge-conflict markers** in the Makefile's battery recipe (Makefile:733/737/742/756/761/767) — `make -n harness-behavior-tier1` failed "missing separator" at that head, killing every make target. **RESOLVED by dedupe** (not union): both conflict blocks resolved to #2484's landed forms — this PR's Makefile contribution is the conflict resolution + the r1 verification, NOT the legs (they are #2484's; my duplicate B2/B8 selector lines dropped; my duplicate B9 echo dropped — the B9 test lines are #2484's).

## §4 The mechanical fix (as landed — CORRECTED)

**#2484 is the fixer of F1/F2/F3/F4** (the battery legs + the G4 gate — verified first-hand at c816c1ae2). THIS PR's Makefile contribution is **the conflict resolution (F0)**: both conflict blocks resolved by dedupe to #2484's landed forms, zero markers remaining, and the battery's header comment corrected to credit #2484.

The verification record on the RESOLVED head (the review round's demanded evidence):

- `grep -c "^<<<<<<<\|^=======$\|^>>>>>>>" Makefile` → **0**
- `make -n harness-behavior-tier1` → **exit 0, parse-clean, 26 go-test legs**
- The B9 leg exactly as the battery runs it: `TestPin_ER_` (cmd/workspace-agentd, 4/4 PASS) + `TestPin_2469_` (pkg/agent/opencode, ok) + `TestPin_2469_` (pkg/abi/abiclient, ok)
- #2484's deduped selectors, green on the resolved head: pi `TestTranslateAssistant|TestTranslateEntries` (ok), opencode `TestTranslateMessage|TestTranslateV2Message|TestTranslateV2History|TestApplyV2IdleOutcome` (ok), handlers `TestGetHistory|TestPaginateContractHistory` (ok), opencode `TestAdapter_CountMessages|TestVerifyDelivery` (ok)

## §5 The verdict (as corrected)

The contract's enumerated behaviors (B0–B9 + RC-1–RC-6, rev 4 with the G1 inventory) are **fully covered on the files dimension** (every named pin exists first-hand) and **fully covered on the born-red dimension** (every class's A/B record is first-hand, in-file or in its lane worklog). The **CI-execution dimension's three battery-enumeration gaps (F1/F2/F3) and the G4 gate itself (F4) were fixed by #2484 while this audit was in flight** — this PR independently derived the same fixes (corroboration: identical B9 selectors), verified them green first-hand, resolved the rebase collision its branch edit produced (F0), and records the corrected attribution. F5 stands as an observation for the gate's design.

## §6 The review round (the AI reviewer's CHANGES_REQUESTED, resolved)

**Round 0 verdict: request-changes** (head f58167ec8; two findings):

1. **`correctness` — the six unresolved conflict markers** (Makefile:733/737/742/756/761/767; `make -n` dead at that head): **RESOLVED** — both blocks deduped to #2484's landed forms (not union — the reviewer's exact demand; the naive union would have double-run both selector sets); parse-clean `make -n` + the green targeted legs recorded in §4.
2. **`docs-truth` — the stale F1/F2/F3 "FIXED this audit" claims** (the worklog's B2/B8 rows): **RESOLVED** — the rows and §3/§4/§5 now credit #2484 as the fixer (with the deeper correction the review's verification missed: **#2484 landed the B9 leg too** — c816c1ae2:745-748 — so this PR's Makefile contribution is the conflict resolution alone, and F4's gate is also #2484's); the PR body corrected to match.

The audit's substantive verdicts (the files dimension, the born-red dimension, F5, and the battery's "B9-B13 fleet bounds" mislabel observation) were not challenged by the review and stand.

Refs: #2480 (the audited issue), #2469/#2482/#2483 (the landed lanes this audit verified).
