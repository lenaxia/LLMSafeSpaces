# Worklog — #2480 G3: the parity matrix — the missing cell's detection

Lane: G3 (issue #2480, the coverage-gaps fill plan's parity-matrix lane) · worktree `/workspace/wt-g3` · branch `test/2480-parity-matrix` off origin/main @ 9ff8cf7ed · 2026-12-24

## 1. The charter

Issue #2480's G3: the per-harness × per-plane parity matrix. The #2469 mist was a MISSING CELL — the opencode harness's events reached the internal fold (the tier-1 battery's receipt assertions passed) but the harness→ABI-wire forwarding was never written, and NO check asked "does every harness have a conversion into every plane?" (the issue's mist 4: the ABI plane landed as a pi-specific fix and was standardized harness-wide with no per-harness parity check). The fill: the parity-matrix test — each cell asserted per harness. THE MATRIX: harnesses (opencode, pi) × planes (the internal fold, the ABI wire, the SSE proxy, the frontend fold); each cell asserts the harness's event at the plane's boundary; the test reddens when a harness×plane cell lacks the forwarding (the opencode ABI-forwarding absence: red pre-#2475). Pattern sources read in full first: `pkg/agent/opencode/translate_abi.go`'s PART_DELTA emission (the #2469 iteration-2 render-plane fix — the derived `txt_` part id) and `cmd/workspace-agentd/sessionstate_pi_wiring.go`'s `contractEventToABI` (the pi-only conversion the standardization rode).

## 2. The matrix — one implementation, parameterized by harness × plane

The bug-to-pin procedure's §6 rule (ONE implementation parameterized by the harness handle, no per-harness test files) governs the shape. The harness rows (`pmTurns`) carry ONLY what genuinely differs per harness; the planes are shared code asserting each cell at its own boundary:

**The harness rows** (the REAL wire shapes — the fake-shape lesson of #2469 iteration 1 governs here: a matrix over invented shapes would pass CI while the fleet broke):

- **opencode**: the 2.x flat `session.text.started/delta/ended` family (captured verbatim on the pinned 2.4.5 AND 2.5.1 binaries — the runtime trace) in the 2.x envelope (`data`, #2234) + the `session.status`/`session.idle` liveness pair. The part id is DERIVED — `derivedTextPartID("msg-g3-oc-1", 0)` = `txt_msg-g3-oc-1_0` — the family carries no part id on the wire; the translation reconstructs it from assistantMessageID + ordinal. Parser seam: `&opencode.ABITranslator{}` — sessionstate_wiring.go's exact production expression.
- **pi**: json.md's `message_update` records (`text_start`/`text_delta`/`text_end` at contentIndex 0) + `agent_start`/`agent_settled` + the `message_start`/`message_end` pair, each with the transport's `sessionId` injection (`pi.InjectSessionID` — the production pump annotation `piEventParser.Parse`'s attribution read keys on). The part id is the per-session translator's deterministic key `pi-msg-1:c0`. Parser seam: `newPiEventParser()` — sessionstate_pi_wiring.go's exact production composite (`pi.NewEventTranslator` + `contractEventToABI`).

Both seams are CONSTRUCTORS, not values — each cell (each authority construction) runs its own fresh instance, exactly as the pod does. This was not a stylistic choice: the first run SHARED one `*piEventParser` across the six subtests and the pi rows drifted (`pi-msg-3` — the streamTranslator's msgSeq carried across cells). The matrix is per-construction because the production seams are per-construction.

**The planes** (per harness row, each a subtest cell):

1. **internal-fold** — the harness's raw wire bytes → `Authority.Ingest` (the harness's own parser) → the projection's receipt, asserted MID-TURN (the deltas accumulated onto the announced part — `turn[:midTurn]` ingested before the tail: the part text reads the deltas' sum, the status BUSY — the exact checkpoint the pre-#2475 tree read as empty), then the tail's receipt (the idle arm closes the liveness pair).
2. **abi-wire** — the emission the ingest produces: a `Stream()` subscriber collects the frames and the cell asserts the EXACT seq-ordered sequence (nothing invented, nothing dropped, the ids/deltas/texts the folds key on per event): opencode = BUSY, PART_START(`txt_…`), DELTA("par"), DELTA("ity"), PART_END(full text), IDLE; pi = BUSY, MESSAGE_START(`pi-msg-1`), PART_START(`pi-msg-1:c0`), DELTA×2, PART_END, MESSAGE_END, IDLE.
3. **sse-proxy** — the same frames crossing the ABI connect surface the /contract-events proxy's upstream consumes: `Authority.Handler()` (the authenticated surface the pod mounts) + `abiconnect.NewHarnessABIServiceClient` over Basic auth (`agentd.AuthUsername`) — the `contractstream.ConnectStream` op verbatim (the livestream real-binary pin's own pattern; the Manager's refcount/fanout forwarding is its own suite's jurisdiction) — plus the protojson data-line encoding the proxy hands the browser (the handler's `MarshalOptions{UseProtoNames: false}` shape: `"type":"EVENT_TYPE_PART_DELTA"`, the keyed `partId`, the `delta` text, the `sessionId`). The proxy's manager→SSE relay half is pinned by the handlers suite (`proxy_contract_stream_test.go`); this cell pins the per-harness PARITY of what that relay has to relay.
4. **frontend-fold** — the frontend's own matrix (`frontend/src/session/parity-matrix-2480.test.ts`): the fold's application boundary is TS; a Go mirror would re-test the mirror, not the fold. Each harness's frames arrive as the SSE proxy's protojson data-line payloads and cross the production decode boundary (`fromJson(StreamFrameSchema)` — useContractStream's own op) into the REAL `applySequenced`; the cell asserts the mid-turn keyed accumulation (the part text reads "parity" before the tail — the pre-#2475 signature), the authoritative end, and the idle clear. The frame shapes are cross-referenced with the Go matrix's sse-proxy cells (a shape drift on either side reds its own cell first).

A third harness lands ONE `pmTurns` row and inherits every plane — the matrix is the check that asks the mist-4 question. `TestParityMatrix2480_CoversBothProductionHarnessLegs` additionally guards the matrix's own completeness: a production harness leg absent from `pmTurns` reds the pin (an unguarded harness is the #2480 class reproduced at meta level).

## 3. The born-red A/B — the missing-cell detection, first-hand (the #2416 discipline)

All four mutations were scratch edits to PRODUCTION seams, run and reverted; the tree at commit is clean (`git status` = the two new test files + the ledgers only). The mutated files were never committed in mutated form.

**M1 — THE PRE-#2475 ABSENCE (the issue's own named cell)**: `pkg/agent/opencode/translate_abi.go`'s flat `session.text.*` arm short-circuited to `return nil, false, nil` (the family untranslated — the forwarding never written):

```
--- FAIL: TestParityMatrix2480/harness=opencode/plane=internal-fold
    no in-flight part keyed "txt_msg-g3-oc-1_0" — the turn's text family
    never crossed the fold (mid-turn parts: [])
--- FAIL: TestParityMatrix2480/harness=opencode/plane=abi-wire
    frame drain timed out at 2/6 events (got: EVENT_TYPE_SESSION_STATUS,
    EVENT_TYPE_SESSION_STATUS)          ← busy + idle arrive; the text family is GONE
--- FAIL: TestParityMatrix2480/harness=opencode/plane=sse-proxy
    frame drain timed out at 2/6 events  ← the same absence at the proxy's boundary
```

ALL THREE opencode cells red, EVERY pi cell green — the matrix reds exactly at the missing harness's row, the detection property the issue demands. Reverted → 6/6 green (0.31s).

**M2 — the pi mirror**: `pkg/agent/pi/client_events.go`'s `ameTextDelta` arm muted (`return nil`):

```
--- FAIL: TestParityMatrix2480/harness=pi/plane=internal-fold
--- FAIL: TestParityMatrix2480/harness=pi/plane=abi-wire
--- FAIL: TestParityMatrix2480/harness=pi/plane=sse-proxy
```

The exact mirror image — pi row red, opencode row green. Reverted → green.

**M3 — the wire drop (the plane-separation proof)**: `cmd/workspace-agentd/sessionstate/authority.go`'s `applyLocked` fanned out everything EXCEPT PART_DELTA (the fold still projected):

```
--- FAIL: TestParityMatrix2480/harness=opencode/plane=abi-wire
--- FAIL: TestParityMatrix2480/harness=opencode/plane=sse-proxy
--- FAIL: TestParityMatrix2480/harness=pi/plane=abi-wire
--- FAIL: TestParityMatrix2480/harness=pi/plane=sse-proxy
```

BOTH harnesses' wire+proxy cells red while BOTH internal-fold cells stayed green — the cells assert their OWN boundaries (the fold's receipt is not a proxy for the wire's emission; the pre-#2475 lesson was precisely a receipt that never reached the wire). Reverted → green.

**M4 — the frontend fold's delta arm**: `frontend/src/session/fold.ts`'s `EventType.PART_DELTA` arm muted (`break` before the append):

```
 × harness=opencode/plane=frontend-fold
 × harness=pi/plane=frontend-fold
```

Both frontend cells red. Reverted → green (2/2).

The mutation matrix in one table:

| mutation | oc internal-fold | oc abi-wire | oc sse-proxy | pi internal-fold | pi abi-wire | pi sse-proxy | oc fold | pi fold |
|---|---|---|---|---|---|---|---|---|
| M1 pre-#2475 absence | RED | RED | RED | green | green | green | — | — |
| M2 pi delta muted | green | green | green | RED | RED | RED | — | — |
| M3 wire drop | green | RED | RED | green | RED | RED | — | — |
| M4 fold delta muted | — | — | — | — | — | — | RED | RED |

## 4. The wire-shape fidelity note (the iteration-1 lesson, held)

The opencode row's shapes are the REAL 2.x flat family (the runtime trace's captured vocabulary), NOT the `session.next.*` shapes the iteration-1 fake SSE spoke — the translator handles both, but only the flat family is what the pinned binaries emit. The matrix's sse-proxy cell asserts the derived `txt_` part id (`txt_msg-g3-oc-1_0`) exactly as the production `derivedTextPartID` reconstructs it — a future regression that loses the reconstruction (the pre-#2475 unkeyed-delta shape) reds the matrix at every opencode cell with the delta named in the failure. The pi row's shapes are json.md's records with the injection the production pump performs; `pi-msg-1:c0` is the translator's documented deterministic key.

The TS matrix's fixtures carry the same shapes from the other side (the protojson emission forms — including the discovery that Part's oneof members are TOP-LEVEL protojson fields, `{"text": ...}`, not the generated accessor's `{case, value}` shape: the first TS run failed decoding with `key "payload" is unknown` and the fixtures were corrected to the wire's true form — the boundary is the production decode, so the fixtures had to speak production protojson).

## 5. Verification (first-hand, this worktree)

- `gofmt -l cmd/workspace-agentd/` clean (the new file was formatted); `go vet ./cmd/workspace-agentd/` clean.
- `go test ./cmd/workspace-agentd/ -run TestParityMatrix2480 -v`: 6/6 cells PASS + the completeness pin, 0.20s (unit tier, no build tag — every CI Go lane runs it).
- `npx vitest run src/session/parity-matrix-2480.test.ts`: 2/2 PASS.
- `npx tsc --noEmit` clean; `npx eslint src/session/parity-matrix-2480.test.ts` clean.
- The FULL frontend suite green first-hand: 272 files / 3021 tests, 0 failures (332.8s — the matrix's 2 cells included; the recorded pre-lane baseline was 270/3014, the delta is this lane's matrix + sibling lanes' landed tests).
- The FULL `cmd/workspace-agentd` package suite — the honest record, first-hand across five runs:
  - The matrix's cells are green in EVERY run; no run's failure list contains a TestParityMatrix entry (grep-verified per run).
  - The package carries a MAIN-CARRIED, run-order-dependent sandbox interference class in the subprocess-spawning families (the supervisor/materialize/model-enricher tests that re-exec the test binary): the pristine origin/main baseline (a scratch worktree, same command, same sandbox) FAILED its own full run with 8 failures (TestSuperviseOpencode×5, TestMaterializeSubcommand×3, TestSupervise/TestResync/TestSupervisorSelfVerify/TestPiSupervisor/TestPiChildCmd stragglers), while this tree's full runs failed with 34 (a superset family-wise: TestSuperviseOpencode×9, TestMaterializeSubcommand×9, TestPiRefreshEnv×4, TestE2E_ModelEnricher×4, TestSupervisePiSubprocess×3 + stragglers) — the per-run variance of the same class, never a matrix entry.
  - The failing families PASS on BOTH trees when run outside the poisoned full-run order: the identical selective `-run` (all the failing families, ~26 tests) = 0 failures on THIS tree AND on the baseline, back-to-back at the same disk state. Spot-check: TestE2E_ModelEnricher_ModelsLandInAgentConfig passes alone on this tree (3.21s) after failing at 0.00s inside the full run — the 0.00s failures are subprocess-launch failures (the self-exec binary copy), the class that also explains the two 74M `/tmp/workspace-agentd-testbin-*` dirs.
  - The first 600s run's FAIL was the default `-timeout` shape (CI's full-suite lane is `-timeout 1500s -race ./...`); a later run's empty evidence file was a build-start failure (the GOTMPDIR vanished mid-lane — recreated; recorded here for the next reader who finds the file).
  - Classification: main-carried sandbox interference, NOT this diff. The recorded precedent is #2471's lane (a main-carried failure verified first-hand on a pristine-main worktree). CI's lanes run in clean containers with their own env; this class is sandbox-local.
- Environment notes (both recorded classes hit this lane): the sandbox build cache (/sandbox-cache) filled mid-lane (the #2470 recorded class) — build cache reused from `/tmp/opencode/gocache`, `GOTMPDIR` under it; `/tmp` hit 99% from concurrent builds (two lanes' full-suite runs overlapped) — stale `workspace-agentd-testbin` temps freed (~148M), no production file touched to work around either.
- Lane-provenance note: two orchestrator deposition-handoff commits landed this lane's files while the session idled mid-verification (4c937afb8 the matrix's files + ledgers, disclosed in-line; 3cf0651e7 the COORDINATE row) — content wholly the lane's; the lane then completed verification and rebases the branch onto the moved origin/main itself (G1's #2481 + G2's #2482 landed mid-lane — the CHANGELOG's [Unreleased] unioned, this lane's Added bullet joined the existing Added section beside G2's).

## 6. The scope boundary (what this lane does NOT own)

- No production behavior changed: the diff is the two test files + the ledgers (CHANGELOG [Unreleased], this worklog, COORDINATE.md). The born-red mutations were scratch-only.
- The id-join (phrase emission, #1817/#1821), the delivery ladder, the board seams: untouched — the matrix runs the heal-window posture (no IDTranslator; harness ids pass through), which is the production shape for any id the short-id replica has not converged on, and the phrase join's own pin families cover the rest.
- G1/G2/G4 (the render-class inventory, the e2e expansion, the coverage-completeness gate) are the fill plan's other lanes; the TS fold's render-class coverage beyond the fold plane's parity checkpoints is G1/G2's jurisdiction, not this matrix's.
- Never self-merge — the review lane owns the merge.
