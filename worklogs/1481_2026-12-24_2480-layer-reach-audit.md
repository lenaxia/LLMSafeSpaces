# NNNN_2026-12-24_2480-layer-reach-audit

AUDITOR-B — the per-layer reach audit manually dispatched by the
orchestrator. Read-only audit; outputs: `reports/audits/2480-layer-reach-audit.md`
+ this worklog. Refs #2480 (mists 1 + 4), #2469.

## Inputs read in full first-hand
- Issue #2480 (the five mists; this audit holds mists 1 + 4: the harness's
  ceiling — assertions stop at the agentd↔harness seam; the ABI-plane
  migration without the per-harness parity matrix) + its gap inventory
  G1–G5.
- Issue #2469's confirmed root cause (worklog 1469 + 1472): the emission
  id-join seam (structurally unjoinable harness-keyed frames) + the part
  lifecycle's absence (the REAL 2.x wire's flat `session.text` family, no
  part ids — unkeyed deltas dropped at BOTH folds).
- The landed fills: #2481 (the RC-1–RC-6 render inventory, contract rev 4),
  #2482 (the five render-class e2e pins), #2483 (the parity matrix, Go +
  TS halves).

## Method
Six layers enumerated (seam → internal fold → ABI wire → SSE proxy →
frontend fold → render), each audited for (a) tests' presence at the
boundary, (b) per-harness parameterization (opencode AND pi), (c)
real-binary reach. Every cell's claim grounded in a named test file read
in this tree (worktree /workspace/wt-audit-b, branch audit/2480-layer-reach
off origin/main @ ae2161865).

## First-hand verification
- `go test ./cmd/workspace-agentd/ -run TestParityMatrix2480 -v`: 7/7 PASS
  (opencode × {internal-fold, abi-wire, sse-proxy}, pi × the same three
  planes, + the CoversBothProductionHarnessLegs completeness pin).
- `npx vitest run src/session/parity-matrix-2480.test.ts` (frontend, deps
  installed fresh in the worktree): 2/2 PASS (both harness legs through
  the REAL applySequenced via fromJson).

## The matrix's verdicts (the report carries the full table)
- opencode: COVERED at every layer; the ONLY real-binary reach in the
  repo (L1–L4 via the integration livestream pin, localspawn-pinned
  binary).
- pi: COVERED at L2/L3/L4/L5 through the parity matrix (+ the adapter
  contract test at L3 over the recorded fixture); PARTIAL at L1 (fixture
  shapes, never the live binary; the nightly lane is curl-level presence);
  **MISSING at L6** (no pi-shaped render coverage at unit OR e2e; no
  browser render assertion anywhere for pi).

## Findings (the missing cells' inventory — layer, harness, fix's requirement)
1. **F1 (HIGH) L6 × pi** — no pi leg at any render tier. Fix: parameterize
   the live-render e2e specs by harness shape (the shapes each matrix
   half already pins are the fixtures' source of truth) or land a
   pi-leg spec; born-red per #2416.
2. **F2 (HIGH) L1 × pi** — the real-binary reach is opencode-only
   (localspawn has no pi mode). Fix: the pi livestream real-binary pin —
   the opencode pin's mirror (pump → Ingest → Events → ConnectStream →
   fold, mid-turn); minimum bar: pi-chat-e2e.sh R4 gains a shape
   assertion.
3. **F3 (MEDIUM) L2 × pi** — the standing authority/projection suites
   replay opencode fixtures only; pi's authority-level PART-pipeline
   fold coverage is the matrix's single synthetic turn (the wiring
   suite's fold pins — TestPiInterrupterInterruptsPiTurn,
   TestPiNotifierWakeDelivers — are status-arm only, hand-injected
   start/settle records, never a fixture replay). Fix: a pi
   fixture-replay cell in the projection suite (or an explicit
   matrix-scope note as the honest minimum).
4. **F4 (LOW) L3 × pi** — `TestPiEventParserRecords` omits the
   text_start/text_delta/text_end arms (held transitively by the matrix +
   the contract test). Fix: three case rows.
5. **F5 (NOTE)** — the real-binary qualifier is honest only at
   L1–L4/opencode: the e2e transport is route-mocked for both harnesses
   (documented harness shape, not a gap), and the browser-over-real-pod
   render leg does not exist for either harness. Recorded to prevent
   over-claiming; belongs to G4's gate lane if ever chartered.

## Bottom line
The G1–G3 fills hold. The residual exposure is pi's reach at the two
layers the matrices deliberately do not hold: the render layer (F1) and
the seam's real-binary reach (F2). Until F1 lands, a pi-shaped defect at
the render layer has #2469's coverage topology: every layer green, the
cell between them empty.

## Review round 0 (github-actions[bot], CHANGES_REQUESTED — resolved)
One docs-truth finding: the L2 pi cell's "ONLY authority-level pi fold
test" claim was contradicted by the standing wiring suite's fold-level
pi assertions (`TestPiInterrupterInterruptsPiTurn`'s busy/aborted-clear
State() pins, `TestPiNotifierWakeDelivers`' busy→idle wake — verified
first-hand at cmd/workspace-agentd/sessionstate_pi_wiring_test.go:657
and :707 before correcting). The L2 pi cell reworded to scope the
exclusivity to what is actually unique — the matrix's cell is the only
test asserting the pi PART-pipeline fold (the mid-turn part receipt) —
and the wiring suite's status-arm fold pins named and classified at L1.
F3's fixture-leg conclusion re-anchored to the same scoping ("the
wiring pins are hand-injected start/settle records, not fixture
replays"); F3's conclusion and the L2 PARTIAL verdict unchanged. All
other claims verified by the reviewer against the tree first-hand
(both matrix-halves' test commands reproduced at this head).
