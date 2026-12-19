# Worklog: the REV-2 suites' live shakeout — the real-LLM calibration, the LOCAL-SPAWN mode, the 2.x compaction-evidence fix, and the statusprop 8-cell truth-plane fix

**Date:** 2026-12-18
**Session:** the tier-2/3 harness-behavior suites' first live shakeout against a real pod (workspace `6636ed00…`, opencode **2.4.5**, model `thekaocloud/glm-5.3`): the four suites' real-LLM arms had never run against a live pod (credential-skipped) — this session calibrated them live, fixed every suite-side root cause found, and carried the review rounds for PRs #2412 (the shakeout) and #2413 (the statusprop 8-cell fix).
**Status:** Complete

---

## Objective

Make the four REV-2 suites' real-LLM arms actually run — and pass honestly — against a live pod and a spawned local harness: root-cause every red cell (suite-side vs platform-side), keep every assertion intact (a SKIP is never a pass; no assertion weakened), land the platform-side fix the shakeout exposed (the 2.x compaction evidence), and carry both PRs' AI-review rounds to closure.

---

## Work Completed

### The live shakeout: findings → fixes (every finding root-caused; born-red where applicable)

| Finding | Root cause | Fix |
|---|---|---|
| ssereconnect cycle-1 busy-truth FAIL | the assertion assumed turns long enough to still be busy at reconnect (honest idle) | turn work lengthened + the cycle loop is **phase-gated** (busy arm only where genuinely busy; settled hands to the settle arm) — both arms keep full assertions |
| ssereconnect agentd-abi `SessionNotFoundError` | the leg lacked the create-session step; the delivery ledger is pod-wide (a constant entry id replayed a FAILED row) | `realABISessionID` mints via the registry-built adapter + run-unique entry ids + the live-turn gate |
| compaction `POST /session` 405 | the real driver constructed the RAW client — no generation dispatch (production dispatches via the Adapter's `isV2Server`, verified: 12+ sites) | the driver pins the server generation via `Capabilities()` (`/api/info` — the #2238 discipline) |
| longchain runaway | the open-ended endurance prompt invited real tool work (turn 1 ran the platform's MCP surface for minutes — the halt fired loud and correct) | bounded scripted turn + `LONGCHAIN_WINDOW_SCALE` (statusprop's window discipline); the #2175 wrong-arm guard |

### The 2.x compaction-evidence production fix (platform code, riding the branch)

- **fix(opencode): the 2.x compaction evidence** — on 2.4.5 pods the walk's compaction record rendered as `MessageSystem` and `session.compaction.started/.ended/.delta` fell to the unknown-drop default (**IC-5 invisible compaction**). Now: the typed record with its `summary` (one PartText part), the started/ended pair over the shared minted id (started's `inputID`; the ended frame carries only the summary — live-probed), deltas → part-delta. Live-verified on the pod (compaction suite PASS, 42.2s, full completion evidence); the tier-1 pins still pass. Files: `pkg/agent/opencode/{adapter.go,adapter_v2.go,client_v2.go,translate.go}` + `compaction_evidence_test.go`.
- The review round's robustness finding (the pair cursor was stream-local, losing the id on a mid-pair re-subscribe — the B6 reconnect class) → the cursor moved to the **adapter lifetime, session-keyed** (the pi translator's process-lifetime seq precedent), popped when the pair closes; pinned by `TestAdapterV2Stream_CompactionPairAcrossResubscribe`.

### The ONE busy vocabulary carries the 2.x presence word `running` — the follow-up CLOSED as a traced false alarm

- **fix(harness): the suite's vocabulary mirror** — the suite's ONE-busy-vocabulary table now carries the 2.x presence word `running` as a known input (the suite's P-D9 mirror).
- **The originally reported platform-side follow-up ("every production surface classifying through the lane-6 table still sees `running` as unknown") is CLOSED as a traced false alarm** (the #2413 r1 review's rule-11 finding: false alarms close with rationale, never as open follow-up). Trace: **no production surface classifies a live 2.x turn through the raw word** —
  - agentd's 2.x client maps active-map presence onto the vocabulary's `busy` word before any table sees it (`cmd/workspace-agentd/client.go`, `GetSessionActiveMap` — presence→busy is the mapping's whole job, so the lane-6 table (`session_status_vocab.go`) never receives `running`);
  - the 2.x SSE path derives busy/idle/error from the event TYPE, not the payload word (`pkg/agent/opencode/adapter_v2.go` — the `session.execution.started/.succeeded/.failed` switch);
  - the adapter's sole registry consumer treats unknown values conservatively-live (`pkg/agent/opencode/adapter.go`, `liveTurnStatus` — unknown never manufactures a false abort).
  The `running` word therefore exists only inside the suite's vocabulary mirror, where it is a known input by design. No platform change needed; closed with this trace.

### The LOCAL-SPAWN mode (the nightly goes real pod-less)

`<PREFIX>_HARNESS_SPAWN ∈ {local, pod}` per suite (`unset` resolves local when the pod-endpoint env is absent — the nightly's pod-less default); the spawn: binary via `OPENCODE_BINARY` → PATH → pinned 2.4.5 download; provider config written from `LLM_*`; boot health + generation via the one `/api/info` body-read. The platform machinery stays in-process (the newWiringEnv precedent). Pod-less green: ssereconnect adapter legs, compaction opencode leg, longchain opencode segment, the full statusprop matrix except the honest-red cells below. Stays pod-only (typed skips naming the piece): the agentd-ABI leg, the pi arms (the supervise-pi bridge), the L3 cluster arms / PVC restore / upgrade-mid-session (pod-e2e by design).

### The statusprop 8-cell truth-plane fix (PR #2413 — the tier-3 gate's last red)

The statusprop suite's 8 known-red real-LLM cells are green: **8/8 suite-side, zero platform defects** — the platform's wire behavior held at every probed edge. Root causes → fixes (live evidence, pod 2.4.5 + spawned 2.4.5; full table in the PR body):

- **the truth-plane discipline**: the fold folds status marks only when they carry a value (the valueless `inbox.delivered` mark erased the busy mark 50ms after landing); `Truth` renders ONE busy answer — live-verified on pod 2.4.5 + spawned 2.4.5;
- **bounded one-reply chat prompts** for the drive cells (the longchain `TurnPrompt` precedent): settle 1.2–2.6s, zero tool rounds (the open-ended drive prompt invited 13+ `finish=tool-calls` rounds; 16 leaked pod sessions confirmed every drive leaked);
- **the abort-timing race**: the interrupt fired 43ms before the prompt's inbox record existed → the cell rides `DriveTurn(PhaseFailed)`: hold → live-wait → abort → typed; the abort-timing map is 14/14 typed across 0–1000ms post-admission;
- **`settleClean` resolves the cell's own turn before cleanup** (restore/busy queued behind the in-flight re-drive turn);
- **`pumpFold` drops foreign-session frames; `attachFold` preserves marks + the in-flight slot across re-attach** (restore/failed: cross-session fold contamination + a fresh-fold re-subscribe discarding landed marks);
- **bounded prompts + `STATUSPROP_WINDOW_SCALE=4`** on the lanes (re-claim/settled: the provider-tail Send 5.4–6.9s vs the unscaled 5s window) — typed tier-gate skip, arms first.

En-route suite fixes (all would have bitten the tier-3 battery): one outcome slot per drive (double-close panic on cleanup drives); the exactly-once reader honors the contract's materialized `PartText` (the 2.4.5 V2 history's dual carrier — one message counted once); the leg bound rides the leg ctx (budget `CheckLeg` compared the RUN's clock — every leg after 90s of run time breached); `SkipShapes` pins built fixtures from the live env → `t.Setenv` the absent-gate condition (SIGSEGV on credentialed lanes).

### Review round records

- **#2412 r1 (AI review, `9e2ae8ca7`)**: 4 findings → all closed in that session's final commit: (1) the production fix's zero credential-free coverage → the three pins in `pkg/agent/opencode/compaction_evidence_test.go`; (2) the stream-local pair cursor → the adapter-lifetime session-keyed cursor + the across-resubscribe pin; (3) `Generation2`'s stale "drivers pin it" doc → corrected (boot evidence for the run log; the field's only consumer is the run log); (4) this worklog. Plus the pre-review CI lint round (8 golangci-lint issues in three suite files, all closed).
- **#2413 r1 (AI review, `776fb505f`)**: 5 findings → all closed this round: (1) **test-integrity** — the longchain real leg's `MinToolCalls: 100` contradicted its own no-tool prompt, and `withDefaults` force-fills every ≤0 value to the default, so the suite could not express "no bound": the carried ledger's designed cross-night resumption would type a guaranteed `LossToolDensity` red the day it completed → the explicit `NoToolDensityBound` sentinel (only the sentinel disables the bound; zero still fills the default — a config typo can never silently drop the contract's density bar), the real leg carries it, and the completion pin + born-red twin pin both shapes (`TestEndCondition_NoToolChainCompletes`); (2) **test-integrity** — the ssereconnect real legs could hand to the settle arm with the reconnect-while-busy arm never exercised (the silent zero-run) → the `busyArmFloorErr` coverage floor required after both legs' cycle loops + the born-red pin (`TestBusyArmFloor_ZeroCycleHandoverGoesRed`); (3) **docs-truth** — the PR body's "no platform code touched" bullet contradicted the branch (39 commits incl. the adapter-seam compaction-pair fix) → the bullet corrected in the PR body; (4) **docs-truth** — the `running` follow-up closed as a traced false alarm (the trace above); (5) **style** — this worklog restructured onto the mandated template.

---

## Key Decisions

- **The 2.x wire shapes are the live probe's, not the docs'** — validated on the pod 2026-12-18: `session.compaction.started → .delta → .ended` (NOT message.start/end over the record, the V1 shape); started carries `inputID`, ended carries only the summary text, the delta's text rides `text` (not `delta`); the walked record carries `{"type":"compaction","status":"completed","reason":"manual","summary":…}`. The credential-free pins (`pkg/agent/opencode/compaction_evidence_test.go`) lock exactly these shapes; defensive branches cover the ended-with-inputID shape.
- **The pair id's one-pair-one-id contract holds across subscription tears** — the pair cursor lives at the adapter lifetime, session-keyed; pinned by `TestAdapterV2Stream_CompactionPairAcrossResubscribe`.
- **The raw-client construction was the compaction 405's whole cause** — no production dispatch site constructs a raw client against a generation-sensitive route (verified across the 12+ dispatch sites); production is unaffected by the fix.
- **The statusprop 8 real-LLM cells' red is topology-independent** — identical failures on the pod and the spawned harness → suite-side truth-plane assumptions, NOT transport. **Honest red, documented, not weakened**: no assertion was loosened; they stood as reported evidence for the fix round. B3's mocked coverage (tier-1 + the fake matrix) is complete and green; CI's `-short` lane never runs the credential-gated cells.
- **Pod vs local posture is byte-identical for the shared machinery** — the spawn adds only the child process + provider config; the platform side rides the same in-process wiring both modes.
- **The no-tool real lane's density bound is disabled by an explicit sentinel, never by a zero** — `withDefaults` force-fills ≤0 to `DefaultMinToolCalls` so a config typo cannot silently drop the contract's density bar; only `NoToolDensityBound` turns it off, and the tier-1 mocked lane keeps its own 100-call bound (the #2387 decision stands).

## Blockers

None.

## Tests Run

- `go build ./...`, `go vet`, `gofmt` clean; `golangci-lint` clean on all touched packages; `-race` clean.
- Credential-free: `go test ./tests/harness/longchain/ ./tests/harness/ssereconnect/` (and the other three touched harness packages + `pkg/agent/opencode` pins) — **PASS** (52s full credential-free package set; the two review-fix packages re-run green after the r1 fixes: 1.9s / 10.0s).
- **Live pod** (2.4.5, scale 4): statusprop full package **PASS** (255s), per-cell table in the PR body — **no red**; ssereconnect **PASS** (14.8s, 105 events) / agentd-abi **PASS** (Deliver→PROMOTED, fold resyncs=6) / compaction **PASS** (42.2s, full completion evidence) / longchain **PASS** (50-turn segment, `partial_carried`).
- **Spawned local harness** (the tier-3 CI shape): statusprop real matrix **PASS, all 15 cells** (236s); ssereconnect **PASS** (126 events); compaction **PASS**; longchain **PASS**.
- The pi arms typed-skip (mismatch/bridge) in both modes — correct posture.
- New r1-fix pins: `TestEndCondition_NoToolChainCompletes` (both handles, green + born-red twins) **PASS**; `TestBusyArmFloor_ZeroCycleHandoverGoesRed` **PASS**.
- Logs: `/tmp/opencode/rev2-evidence/{rerun5,rerun7,rerun9,final_head_*}.log`.

## Next Steps

- After #2413 merges: run the **tier-3 fail-closed release gate** for the **0.44.53** tag (the gate this PR unblocks — the 8 statusprop cells were its last red).
- The nightly's pod-less LOCAL-SPAWN default carries the real-LLM arms from the next scheduled run; watch the first nightly for flake calibration drift (the count-to-800 turn-length calibration is fleet-bound).

## Files Modified

- `.github/workflows/harness-behavior-nightly.yml`, `.github/workflows/release.yml`
- `pkg/agent/opencode/adapter.go`, `pkg/agent/opencode/adapter_v2.go`, `pkg/agent/opencode/client_v2.go`, `pkg/agent/opencode/translate.go`, `pkg/agent/opencode/compaction_evidence_test.go`
- `tests/harness/README.md`
- `tests/harness/compaction/handle.go`, `tests/harness/compaction/harness_test.go`, `tests/harness/compaction/real_test.go`, `tests/harness/compaction/suite.go`
- `tests/harness/localspawn/localspawn.go`, `tests/harness/localspawn/localspawn_pins_test.go`
- `tests/harness/longchain/budget.go`, `tests/harness/longchain/chain.go`, `tests/harness/longchain/driver_pins_test.go`, `tests/harness/longchain/longchain_suite_test.go`, `tests/harness/longchain/realllm.go`, `tests/harness/longchain/realllm_test.go`
- `tests/harness/ssereconnect/credentials.go`, `tests/harness/ssereconnect/realllm_leg_test.go`, `tests/harness/ssereconnect/ssereconnect_entry_test.go`, `tests/harness/ssereconnect/ssereconnect_fake_test.go`
- `tests/harness/statusprop/budget.go`, `tests/harness/statusprop/cells.go`, `tests/harness/statusprop/driver.go`, `tests/harness/statusprop/edges_test.go`, `tests/harness/statusprop/real_test.go`
- `worklogs/NNNN_2026-12-18_rev2-harness-live-shakeout.md`
