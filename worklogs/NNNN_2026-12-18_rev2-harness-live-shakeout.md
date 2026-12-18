# NNNN — 2026-12-18: the REV-2 suites' live shakeout (PR #2412) — the real-LLM calibration, the LOCAL-SPAWN mode, and the 2.x compaction-evidence fix

PR: https://github.com/lenaxia/LLMSafeSpaces/pull/2412 — the follow-up to #2410 (REV-2 implemented): the four tier-2/3 harness-behavior suites' real-LLM arms had never run against a live pod (credential-skipped); this session was the first live shakeout — workspace `6636ed00…`, opencode **2.4.5**, model `thekaocloud/glm-5.3`.

## Findings → fixes (every finding root-caused; born-red where applicable)

| Finding | Root cause | Fix |
|---|---|---|
| ssereconnect cycle-1 busy-truth FAIL | the assertion assumed turns long enough to still be busy at reconnect (honest idle) | turn work lengthened + the cycle loop is **phase-gated** (busy arm only where genuinely busy; settled hands to the settle arm) — both arms keep full assertions |
| ssereconnect agentd-abi `SessionNotFoundError` | the leg lacked the create-session step; the delivery ledger is pod-wide (a constant entry id replayed a FAILED row) | `realABISessionID` mints via the registry-built adapter + run-unique entry ids + the live-turn gate |
| compaction `POST /session` 405 | the real driver constructed the RAW client — no generation dispatch (production dispatches via the Adapter's `isV2Server`, verified: 12+ sites) | the driver pins the server generation via `Capabilities()` (`/api/info` — the #2238 discipline) |
| longchain runaway | the open-ended endurance prompt invited real tool work (turn 1 ran the platform's MCP surface for minutes — the halt fired loud and correct) | bounded scripted turn + `LONGCHAIN_WINDOW_SCALE` (statusprop's window discipline); the #2175 wrong-arm guard |

## Production fixes riding the PR

- **fix(opencode): the 2.x compaction evidence** — on 2.4.5 pods the walk's compaction record rendered as `MessageSystem` and `session.compaction.started/.ended/.delta` fell to the unknown-drop default (**IC-5 invisible compaction**). Now: the typed record with its `summary` (one PartText part), the started/ended pair over the shared minted id (started's `inputID`; the ended frame carries only the summary — live-probed), deltas → part-delta. Live-verified on the pod (compaction suite PASS, 42.2s, full completion evidence); the tier-1 pins still pass.
- **fix(harness): the ONE busy vocabulary carries the 2.x presence word `running`** (the suite's P-D9 mirror). **Platform-side follow-up reported, not changed here**: the owning table (`cmd/workspace-agentd/session_status_vocab.go`) and every production surface classifying through it still see `running` as unknown.

## The LOCAL-SPAWN mode (the nightly goes real pod-less)

`<PREFIX>_HARNESS_SPAWN ∈ {local, pod}` per suite (`unset` resolves local when the pod-endpoint env is absent — the nightly's pod-less default); the spawn: binary via `OPENCODE_BINARY` → PATH → pinned 2.4.5 download; provider config written from `LLM_*`; boot health + generation via the one `/api/info` body-read. The platform machinery stays in-process (the newWiringEnv precedent). Pod-less green: ssereconnect adapter legs, compaction opencode leg, longchain opencode segment, the full statusprop matrix except the honest-red cells below. Stays pod-only (typed skips naming the piece): the agentd-ABI leg, the pi arms (the supervise-pi bridge), the L3 cluster arms / PVC restore / upgrade-mid-session (pod-e2e by design).

## Assumptions + validations (rule 7)

- **The 2.x wire shapes are the live probe's, not the docs'** — validated on the pod 2026-12-18: `session.compaction.started → .delta → .ended` (NOT message.start/end over the record, the V1 shape); started carries `inputID`, ended carries only the summary text, the delta's text rides `text` (not `delta`); the walked record carries `{"type":"compaction","status":"completed","reason":"manual","summary":…}`. The credential-free pins (`pkg/agent/opencode/compaction_evidence_test.go`) lock exactly these shapes; defensive branches cover the ended-with-inputID shape.
- **The pair id's one-pair-one-id contract holds across subscription tears** — the pair cursor lives at the adapter lifetime, session-keyed (the pi translator's process-lifetime seq precedent), popped when the pair closes; pinned by `TestAdapterV2Stream_CompactionPairAcrossResubscribe` (review round 1's robustness finding: the original stream-local cursor lost the id on a mid-pair re-subscribe — the B6 reconnect class).
- **The raw-client construction was the compaction 405's whole cause** — no production dispatch site constructs a raw client against a generation-sensitive route (verified across the 12+ dispatch sites); production is unaffected by the fix.
- **The statusprop 8 real-LLM cells' red is topology-independent** — identical failures on the pod and the spawned harness (the settle arms' `AwaitTruth` predicates vs the real fold, e.g. "settled truth never propagated … busy=false streaming=false turns=0") → suite-side truth-plane assumptions, NOT transport. **Honest red, documented, not weakened**: no assertion was loosened; they stand as reported evidence for the follow-up fix round. B3's mocked coverage (tier-1 + the fake matrix) is complete and green; CI's `-short` lane never runs the credential-gated cells.
- **Pod vs local posture is byte-identical for the shared machinery** — the spawn adds only the child process + provider config; the platform side rides the same in-process wiring both modes.

## Verification

- `go build ./...`, `go vet`, `gofmt` clean; `golangci-lint` clean on all touched packages (the lint round: the driver ctx inheritance, the localspawn gosec verdicts, the doc-form fix); all six touched packages' tests green credential-free; `-race` clean.
- Live matrix (pod): ssereconnect **PASS** (14.8s, 105 events) / agentd-abi **PASS** (Deliver→PROMOTED, fold resyncs=6) / compaction **PASS** (42.2s, full completion evidence) / longchain **PASS** (50-turn segment, `partial_carried`). Local: ssereconnect **PASS** (126 events) / compaction **PASS** / longchain **PASS** / statusprop = the 8 honest-red cells above.
- The pi arms typed-skip (mismatch/bridge) in both modes — correct posture.

## Review round record

- Round 1 (AI review, `9e2ae8ca7`): 4 findings → all closed in this session's final commit: (1) the production fix's zero credential-free coverage → the three pins above; (2) the stream-local pair cursor → the adapter-lifetime session-keyed cursor + the across-resubscribe pin; (3) `Generation2`'s stale "drivers pin it" doc → corrected (boot evidence for the run log; the field's only consumer is the run log); (4) this worklog. Plus the pre-review CI lint round (8 golangci-lint issues in three suite files, all closed).
