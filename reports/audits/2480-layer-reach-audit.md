# The #2480 layer-reach audit — the per-layer × per-harness coverage matrix

AUDITOR-B, dispatched 2026-12-24. Read-only audit; the only writes are this
report and the worklog. Inputs: issue #2480's mists 1 + 4 (the behavioral
harness's ceiling — "its assertions stop at the agentd↔harness seam"; the
ABI-plane migration "shipped without a per-harness parity matrix") and
#2469's confirmed root cause (the emission id-join seam + the part
lifecycle's absence — the REAL 2.x wire's flat `session.text` family, no
part ids, unjoinable/unkeyed frames dropped at both folds).

The audit question: for EACH layer the live path crosses — does a test
exist at that layer's boundary (a), is it parameterized per harness
(opencode AND pi) (b), and does any of it run against the REAL binary's
stream rather than a fake or captured-shape fixture (c)? The #2469 mist
was exactly a missing cell of this matrix; the fill lanes (G1 #2481, G2
#2482, G3 #2483) landed — this audit re-derives the matrix from the tree,
names what is still missing, and states the fix's requirement per cell.

## The layers (the live path, harness wire → user's screen)

| # | Layer | Code site |
| --- | --- | --- |
| L1 | agentd↔harness seam (the harness's raw wire → agentd's ingestion entry) | `cmd/workspace-agentd/session_tracker.go` (opencode connectAndRead), `pi_bridge.go`/pi pump, parser seams in `sessionstate_wiring.go` / `sessionstate_pi_wiring.go` |
| L2 | internal fold (Ingest → the authority's projection) | `cmd/workspace-agentd/sessionstate/` (authority.go, projection) |
| L3 | ABI wire (harness event → the ABI emission) | `pkg/agent/opencode/translate_abi.go` (`ABITranslator.Parse`), `pkg/agent/pi/client_events.go` (`EventTranslator`) + `sessionstate_pi_wiring.go` `contractEventToABI`, emission via the authority's `Stream`/`wireEvent` |
| L4 | SSE proxy (`/contract-events`) | upstream half `api/internal/services/contractstream/manager.go` (`ConnectStream`), relay half `api/internal/handlers/proxy_contract_stream.go` |
| L5 | frontend fold | `frontend/src/session/fold.ts` (`applySequenced`); Go twin `pkg/abi/abiclient` |
| L6 | frontend render | `frontend/src/pages/ChatPage.tsx`, `frontend/src/components/chat/MessagePart.tsx`, `QuestionPrompt.tsx` |

## THE MATRIX — layer × harness

Verdicts: **COVERED** / **PARTIAL** / **MISSING**. Qualifier letters:
(a) tests present at the layer's boundary, (b) parameterized per harness,
(c) real-binary reach (the REAL binary's live stream — captured-shape
fixtures and route-mocked transports are explicitly NOT (c)).

| Layer | opencode | pi | Verdict |
| --- | --- | --- | --- |
| L1 agentd↔harness seam | (a) session_tracker/activity/sse_tracker/seam_routing tests; tier-1 battery harness-blind by directive (harness-behavior-contract §7). (b) yes — dedicated opencode seam tests. (c) **YES** — `livestream_real_binary_2469_test.go` (integration): the pinned real binary (localspawn 2.4.5) → tracker SSE → Ingest, asserted mid-turn; the iteration-2 runtime trace captured 2.4.5 + 2.5.1 verbatim; the tier-2/3 real arm resolves per harness via the registry | (a) `sessionstate_pi_wiring_test.go` (the REAL bridge + the scripted fixture binary), pi_bridge wire/status/dedupe, `TestPiUsageStreamMountsAndStreams` (pump subscribe → prompt → live frame). (b) yes — dedicated pi wiring legs. (c) **NO** — the fixture binary replays captured shapes (events_stream.jsonl, pinned 1.10.0, REFRESH.md); localspawn has no pi mode; pi-chat-e2e.sh R4 observes curl-level SSE presence only | **PARTIAL** — the pi cell lacks real-binary reach |
| L2 internal fold | (a) `authority_e2e_test.go`, `projection_fixture_integration_test.go` (production-captured opencode fixtures → real Ingest → State()), statusprop D9-matrix pins. (b) the standing suites are opencode-fixture-only; pi held by the parity matrix. (c) the real-binary pin crosses this plane live (opencode) | (a) the parity matrix's internal-fold cell is the only test asserting the pi PART-pipeline fold (the mid-turn part receipt — the announced part carrying the deltas' sum); the wiring suite ALSO pins the pi STATUS fold through real Ingest → `State()` (`TestPiInterrupterInterruptsPiTurn`'s busy/aborted-clear arms, `TestPiNotifierWakeDelivers`' busy→idle wake — hand-injected start/settle records, classified at L1's wiring pins). (b) matrix row only for the part pipeline — **no pi fixture leg in the standing suites**. (c) none | **PARTIAL** — the standing drift-net suites carry no pi fixtures |
| L3 ABI wire | (a) `translate_abi_test.go`, `translate_abi_golden_test.go`, `translate_text_stream_2469_test.go` (the part lifecycle: the announcing PART_START, deltas keyed by `derivedTextPartID`, the authoritative PART_END), `replay_capture_test.go` (real-captured replay). (b) yes. (c) the real-binary pin + the captured-replay suite | (a) the parity matrix's abi-wire cell (exact seq-ordered emission, the `pi-msg-N:cN` keyed family), `TestContract_Stream_TranslatesTheRun` (adapter Stream over the recorded fixture: the lifecycle spine + keyed deltas), `TestPiEventParserRecords`/`PartCorrelation`. (b) yes. (c) fixtures only | **COVERED** — minor: the parser test table omits the text-family arms (F4) |
| L4 SSE proxy | (a) `contractstream/manager_test.go` + `proxy_contract_stream_test.go` (mechanics, harness-agnostic by construction). (b) the parity matrix's sse-proxy cell: the REAL connect op over Basic auth + the protojson data-line encoding, per harness. (c) the real-binary pin drives Manager/ConnectStream live (opencode) | (a) same agnostic mechanics tests. (b) the matrix's pi sse-proxy cell (the frames exist on the wire, shaped per harness, the data-line the browser decodes). (c) none — pi-chat-e2e.sh never asserts a data-line's shape | **COVERED** — the pi real-pod shape assertion is the residual (rides F2's lane) |
| L5 frontend fold | (a) `fold.test.ts` (semantics + protojson wire compat), `fold.2469b.test.ts` (the real emission shapes: the unkeyed delta drop, keyed accumulate MID-STREAM, the authoritative ended), `fold_text_stream_2469_test.go` (the Go twin over the production translator's output), client_discard_rule property tests. (b) `parity-matrix-2480.test.ts` — BOTH harness legs through the REAL `applySequenced` via `fromJson`. (c) shapes real, transport synthetic | same — the pi leg is the matrix's plane-4 half; the Go matrix's sse-proxy cell and the TS leg pin the same shapes from each side, so the halves cannot drift silently | **COVERED** |
| L6 frontend render | (a) unit: MessagePart.2469/orphanAborted/toolErrors/toolInputMatrix, QuestionPrompt/2446, ChatPage.contractIdleBridge/midturnReconnect/optimistic-survival; e2e: `contract-stream-live-render-2469.spec.ts` (3 pins), `contract-chat-live-render-2480.spec.ts` (5 render-class pins, RC-1–RC-5). (b) **opencode-shaped only**. (c) shapes real (the REAL 2.x emission shapes), transport route-mocked | (a) **NONE** — no pi-shaped unit pin, no pi leg in any render e2e spec. (b) **NO**. (c) **NO** — pi-chat-e2e.sh R4 asserts SSE line presence at curl level; there is no browser, no render assertion, no pi frame shape | **MISSING** — the headline gap (F1) |

First-hand verification this audit: `go test ./cmd/workspace-agentd/
-run TestParityMatrix2480` — 7/7 PASS (6 cells + the
CoversBothProductionHarnessLegs completeness pin); `vitest run
parity-matrix-2480.test.ts` — 2/2 PASS. The landed matrix is green in
this tree at HEAD (ae2161865).

## The findings — the missing cells' inventory

### F1 (HIGH) — L6 frontend render × pi: no pi leg at any render tier
- **Missing coverage:** the eight live-render e2e pins (#2469's three,
  #2480's five render-class) and every render unit pin drive opencode 2.x
  emission shapes only. pi's distinct wire vocabulary — the
  `pi-msg-N:cN` keyed part identity, the MESSAGE_START/END pair riding
  every turn, `agent_start`/`agent_settled` liveness — never crosses a
  render assertion. The one pi browser-adjacent check (pi-chat-e2e.sh R4)
  is curl-level SSE presence; the render layer's own pins are named to
  the component/e2e layers by the contract's §2.10, and that layer has
  no pi cell.
- **Why it is the #2469 class:** the fold's APPLICATION of pi frames is
  pinned (L5, the matrix's plane-4 half), but everything the fold feeds —
  ChatPage's session gates, MessagePart's part arms, QuestionPrompt's ask
  path — is asserted only against opencode-shaped folded state. A
  pi-plane regression that survives the fold (part-id shape, message
  ordering, the message-pair envelope) is invisible to every tier — the
  exact "every layer stops at its own boundary" mist, one plane further
  down.
- **Fix's requirement:** parameterize the live-render e2e specs by
  harness shape — the only per-harness delta is the frame sequence the
  fold consumes, and each shape is already pinned by its matrix half
  (the Go sse-proxy cells and the TS matrix legs are the fixtures' source
  of truth) — or land a dedicated pi-leg spec. Born-red per #2416 (each
  pin proven red against its failure shape first-hand). The parity
  matrices stop at the fold BY DESIGN; the render cell closes the gap
  above them.

### F2 (HIGH) — L1 seam × pi: the real-binary reach is opencode-only
- **Missing coverage:** `localspawn` spawns the opencode binary only
  (`opencodeVersionPin` 2.4.5); the only REAL-binary livestream pin is
  the opencode chain. pi's seam tests ride the scripted fixture binary —
  captured REAL shapes (events_stream.jsonl from the pinned 1.10.0, the
  REFRESH.md procedure keeps them fresh) but never the live binary's
  stream; the nightly pi lane drives a real pod + real harness but stops
  at presence.
- **Why it is the #2469 class:** the iteration-1 lesson is that the fake
  never exercises the real stream's shape. pi's shapes are captured (not
  invented — better than iteration-1's fake), but a pinned-binary bump
  that changes the live emission (the 1.10.0 details → structuredContent
  rename is the precedent) is caught only when the fixtures are
  re-captured, not by a live pin.
- **Fix's requirement:** extend localspawn with a pi spawn mode (the
  pinned pi binary, rpc mode) and add the pi livestream real-binary pin —
  the opencode pin's mirror (pump → Ingest → Events → ConnectStream →
  fold, mid-turn asserted, LLM credentials never consulted, absent-binary
  skips LOUD naming the gate). Minimum acceptable bar: pi-chat-e2e.sh R4
  gains a shape assertion (the derived part identity + delta text on the
  data-line). The mirror pin is the honest bar.

### F3 (MEDIUM) — L2 internal fold × pi: the standing suites carry no pi fixture leg
- **Missing coverage:** `projection_fixture_integration_test.go` replays
  opencode testdata only (events-text-turn.txt / events-tool-turn.txt);
  `authority_e2e_test.go` constructs `&opencode.ABITranslator{}`. pi's
  authority-level PART-pipeline fold coverage is the parity matrix's
  single synthetic turn; the wiring suite's fold pins are status-arm
  only (`TestPiInterrupterInterruptsPiTurn`, `TestPiNotifierWakeDelivers`
  — hand-injected start/settle records, never a fixture replay). No pi
  fixture replay through the standing suites.
- **Why it matters:** the matrix holds the cell (one turn, both
  harnesses), but the standing suites are the regression drift-net —
  they replay RICH captured fixtures (tool turns, malformed frames,
  multi-part streams) that the matrix's one text turn does not model.
  pi has no equivalent replay through real Ingest → State().
- **Fix's requirement:** a pi fixture-replay cell in the projection
  suite (an events_stream.jsonl-derived fixture → real Ingest → State()
  assertions), or an explicit matrix-scope note recording the standing
  suites' opencode-only fixture family as a known bound. The replay cell
  is the drift-net fix; the note is the honest minimum.

### F4 (LOW) — L3 ABI wire × pi: the parser test table omits the text-family arms
- **Missing coverage:** `TestPiEventParserRecords`' case table covers
  agent_start/settled, message_end, tool parts, renames, errors, unknown
  and unattributed records — but has NO text_start/text_delta/text_end
  rows. The pi text family's parser contract is held transitively (the
  parity matrix + the adapter contract test), not at the parser's own
  layer.
- **Fix's requirement:** three case rows in the existing table — a
  five-minute fill that makes the layer self-contained.

### F5 (NOTE — recorded, not a missing cell) — the "real-binary" qualifier is honest only at L1–L4/opencode
- The e2e render tier's transport is route-mocked for BOTH harnesses
  (shapes real, transport synthetic — the documented contract-stream.spec
  harness shape; NOT a gap). The only test running a real binary's live
  stream through the production chain is the opencode integration pin,
  and its fold is the TS fold's Go MIRROR (not the browser). The
  browser-over-real-pod render leg does not exist for either harness
  (the nightly lanes observe SSE at curl level). Recorded so the matrix's
  (c) column is not over-claimed; a browser-over-real-pod leg, if ever
  chartered, belongs to #2480's G4 gate lane, not this audit.

## The audit's bottom line

The G1–G3 fills landed and hold: the render vocabulary exists (RC-1–RC-6),
the e2e tier carries eight live-render pins over the REAL 2.x shapes, and
the parity matrix asks "does every harness convert into every plane?" at
L2/L3/L4 (+L5 on the frontend side) for BOTH harnesses — the exact check
whose absence let #2469 through. What remains is the pi reach at the two
layers the matrices deliberately do not hold: the render layer (F1 — no
pi cell anywhere) and the seam's real-binary reach (F2 — opencode-only),
plus the standing suites' pi fixture leg (F3) and the parser table's text
arms (F4). Until F1 lands, a pi-shaped defect at the render layer has the
same coverage topology #2469 had at the ABI wire: every layer green, the
cell between them empty.

Refs #2480 (mists 1 + 4, the gap inventory's residual cells), #2469 (the
root cause the coverage topology must never re-admit).
