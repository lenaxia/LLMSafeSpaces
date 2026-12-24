# Worklog — #2469 iteration 2: the runtime trace — the deciding evidence and the render-plane delta join

Lane: tsk-2469-oc-live-streaming (iteration 2, the reopened issue) · worktree `/workspace/wt-2469b` · branch `fix/2469-iteration2-runtime-trace` off origin/main @ b3545795a · 2026-12-23

## 1. The charter and the state

The first attempt (#2471, merged in 0.44.71) fixed the emission id-join seam — real, pinned, approved — and the owner's symptom SURVIVED on the .71 fleet: opencode streaming still dead (responses appear only once completed). The reopened issue's remaining candidates: (a) the #1313 held-POST sequential window (deltas held/queued during a busy turn, flushing at the boundary), (b) an emission-path filter between the opencode Authority's output and the /contract-events SSE proxy. THE FIRST DELIVERABLE: the deciding evidence — observe the /contract-events SSE for a REAL opencode session MID-TURN and count PART_DELTA frames DURING the turn (not after), then bisect.

## 2. The deciding evidence — the runtime trace, first-hand over the REAL binaries

The harness (a scratch, never committed): the REAL opencode binary (the fleet's pinned releases, downloaded to `/tmp/opencode/opencode-{2.4.5,2.5.1}`) + the stub relay as the provider (`tests/harness/stubrelay`'s `SlowStream` — a paced 14-delta stream, a genuinely mid-turn window of ~7s; LLM credentials minted from the stub, none consulted) + the production chain composed from importable pieces: the verbatim tracker loop (`session_tracker.go`'s connectAndRead) → `Authority.Ingest` with the production parser (`opencode.ABITranslator`) → the authority's REAL connect `Events` handler → the REAL `/contract-events` proxy client (`contractstream.Manager` + `ConnectStream` — `buildContractStreamManager`'s exact wiring) → the reference fold (abiclient's apply, the TS fold's twin). The turn driven through the PRODUCTION admission path (`Authority.Deliver` → the delivery ledger → the admitter's 2.x arm — the held-POST seam included). Four timestamped witnesses, counted DURING vs AFTER the turn:

**2a. The candidates are REFUTED — the frames arrive LIVE, phrase-keyed, mid-turn (2.5.1, id-join fix in place, replica seeded):**

```
W1 raw /api/event:  44 events during / 0 after (24 delta-family)
W2 Authority.Events:  12 PART_DELTA during / 0 after (+ 3 MESSAGE_*, 3 SESSION_STATUS)
W3 contractstream:    12 PART_DELTA during / 0 after — frame-identical to W2
   every frame: key=ph-scratch-2469(internal=ses_…) — the #2471 emission shape
```

The deltas streamed at the stub's own 500ms cadence (t=+2.361s … +7.773s), seq-ordered, through BOTH the authority and the /contract-events proxy, while the turn ran. Candidate (a) (the held-POST window holds ADMISSION, never emission) and candidate (b) (no filter exists between the authority and the proxy) are dead.

**2b. The fold renders NOTHING — the residual class is the render join:**

```
W4 the reference fold over W3:  inFlight=0 visible="" for EVERY frame —
   the deltas arrive and never accumulate; the response appears only at
   MESSAGE_END + IDLE (the history/REST catch-up)
```

**2c. The real wire's vocabulary — the fake-SSE assumption exposed.** W1's raw stream (captured verbatim, both binaries): the text stream is the FLAT `session.text.started` / `session.text.delta` / `session.text.ended` family:

```
session.text.started {"sessionID","assistantMessageID","ordinal"}
session.text.delta   {"sessionID","assistantMessageID","ordinal","delta"}
session.text.ended   {"sessionID","assistantMessageID","ordinal","text"}   ← the FULL accumulated text
```

Plus `session.inbox.enqueued/delivered`, `session.execution.started/succeeded`, `session.step.started/first-token/ended/streamed`, `session.usage.updated`. **NO `message.part.*` events. NO `session.next.*` events.** The 2.4.5 binary speaks the SAME flat family — the vocabulary is the real 2.x wire on BOTH pinned releases, NOT a 2.5.1 rename. The `session.next.*` arms in the translator (and the iteration-1 fake SSE that spoke them, with part ids) describe a wire shape the real binaries NEVER emit — that is precisely how the iteration-1 e2e passed CI while the fleet's live path rendered nothing (the test-integrity lesson, now closed at the CI-observable layer: §4).

**2d. The root cause — the render-plane delta join, stacked downstream of the (real, necessary) id-join fix.** The translator's `session.text.delta` arm (#2234) emitted `EVENT_TYPE_PART_DELTA` with **PartId empty** ("the projection tolerates message-level deltas" — FALSE at both folds: the server projection's keyed-append arm (projection.go:291-303) needs a part id (its self-heal arm is `pid != ""`-gated too) and the frontend/reference folds append to an EXISTING part by id (fold.ts:91-103: `if (pid)`); and the part was never ANNOUNCED — `session.text.started`/`session.text.ended` fell to the known-taxonomy drop, so no PART_START ever created the part. Every delta dropped at both folds; the accumulated text landed nowhere; the completed turn appeared via MESSAGE_END + the history fetch. The owner's symptom EXACTLY — on BOTH pinned binaries, with the id-join fix working as designed.

**2e. The reasoning family — probed, NOT invented.** A reasoning probe (the stub relay extended with `ReasoningText` — `delta.reasoning_content` chunks preceding the content, the DeepSeek-style OpenAI-compatible wire) produced **zero** reasoning events on the real 2.5.1 binary — the provider/SDK mapping does not surface reasoning on this wire. No `session.reasoning.*` arms were added (the probe discipline: never an invented route); the 2.4.x `session.next.reasoning.*` arms stay for the older captures, and the flat reasoning family awaits a real capture (noted in the translator comment).

## 3. The fix — at the owning layer (the translator's vocabulary seam)

`pkg/agent/opencode/translate_abi.go`: the `session.text.delta` arm replaced by the three-event lifecycle:

- `session.text.started` → `EVENT_TYPE_PART_START` (the TEXT part, empty text) — the ANNOUNCEMENT;
- `session.text.delta` → `EVENT_TYPE_PART_DELTA` with `PartId = derivedTextPartID(assistantMessageID, ordinal)` — the KEYED join;
- `session.text.ended` → `EVENT_TYPE_PART_END` with the full text — the AUTHORITATIVE replace.

`derivedTextPartID` derives the part identity from exactly the wire's stable keys (assistantMessageID + the section ordinal — deterministic across started/delta/ended, which is the whole join; unique per text section, so a text→tool→text turn yields distinct parts; the `txt_` prefix cannot collide with harness-issued tool ids or the 2.4.x wire's own `tx_`/`rs_` ids). Frames missing either key are dropped (counted), never degenerate. The folds change NOTHING — the fix restores the lifecycle both folds already render natively (the same shape the 2.4.x `session.next.text.*` arms produced from the wire's own ids).

Post-fix trace, same harness (2.5.1): `PART_START txt_msg_…_0` → 12 keyed deltas → `PART_END` (full text) → `MESSAGE_END` → `IDLE`; **the reference fold renders token-by-token MID-TURN** (`visible="the"` → `"the st"` → … → the full text, inFlight=1 until the idle clear). Re-run on 2.4.5: identical. Generation-neutral, verified.

## 4. The pins — born-red per #2416, first-hand A/B against pristine origin/main (b3545795a)

- `pkg/agent/opencode/translate_text_stream_2469_test.go` (3 pins — the lifecycle joins the announced part, the sections are distinct parts, the ended repairs authoritatively; driven over the verbatim captured payloads): **3/3 RED on pristine main, 3/3 GREEN post-fix.**
- `pkg/abi/abiclient/fold_text_stream_2469_test.go` (2 pins — the REAL reference fold renders text MID-STREAM over the translator's output, and the ended repairs authoritatively): **2/2 RED on pristine main, 2/2 GREEN post-fix.**
- `cmd/workspace-agentd/livestream_real_binary_2469_test.go` (THE REAL-BINARY PIN — the charter's "the e2e pins must move to the REAL binary's stream shape", at the CI-observable layer): the pinned binary's OWN event stream through the production chain (the tracker's SSE subscription → `Authority.Ingest` with the production translator → `Authority.Events` via the exact connect client `ConnectStream` frames → the fold mirror of fold.ts's part arms), the turn driven through the PRODUCTION admission (Deliver → the ledger → the real admitter's 2.x arm against the binary), **the render asserted MID-TURN**: ≥2 distinct growing text states while BUSY, before the idle marker, ending at the stub's completion text. Gate: `localspawn.BinaryAvailable()` — the provider IS the stub relay (LLM_* never consulted); an absent binary skips LOUDLY naming the gate. **RED on pristine main over the real 2.5.1 binary (0 distinct mid-turn text states — the owner's symptom, CI-runnable), GREEN post-fix (8 states).** Wired into the origin-plugin-pin CI job (a new step, the Dockerfile-pinned binary).
- `frontend/src/session/fold.2469b.test.ts` (5 pins — the unkeyed delta's documented drop, the announced-part accumulation, the authoritative replace, the unknown-part drop, the idle clear): 5/5 GREEN; honest classification **pre-green documented-guard** (the fold's join semantics are UNCHANGED by the fix — the defect owned upstream; the born-red burden for the render behavior lives at the Go tiers above).
- `frontend/tests/e2e/contract-stream-live-render-2469.spec.ts`: the streaming leg's fixtures regenerated to the frames the production translator actually emits (the announced `txt_` part, the keyed deltas, the authoritative ended) with the provenance note — the invented part-id-bearing delta shape (the thing that masked the defect) is gone from the fixture surface.

## 5. The held-POST window and the V1 architecture question

The charter's conditional ("IF the root cause is the #1313 held-POST design: the fix is the V1 window's architecture change — LAND IT but FLAG the design change loudly") does NOT fire: the trace shows the deltas streaming live THROUGH the production admission window (the turn driven via Deliver while the witnesses counted), and the admission on the 2.x wire is fire-and-forget (the prompt POST returns the id; the turn runs). The held-POST window governs ADMISSION serialization (one in-flight prompt per session — the #1313/#2372 delivery contract), not emission. No architecture change; the V1 window's design stands.

## 6. The honest scope notes

- The iteration-1 scratch/e2e vocabulary claim is CORRECTED here: the fake SSE's `session.next.text.delta` shape and the translator's flat-family arm coexisted in the tree; the REAL binaries speak only the flat family. The first attempt's in-process proof (frames flow through the authority) was TRUE and remains true; its e2e fixture shape was the blind spot.
- The runtime trace's replica seeding: the scratch pre-seeded the short-id replica (the converged post-#2471 shape) — the phrase keying on the .71 fleet is #2471's own mechanism (the register arm), already pinned there; this lane's evidence isolates the RENDER join downstream of it.
- The `newStateAuthority` composition inside a test binary (the board/presence/generation-breaker seams' singletons, whose wiring main.go's boot owns) misbehaved in the first pin draft (the delivery's ledger marked turn_ended with zero provider calls); the pin constructs the authority with the production parser + the REAL admitter + the production delivery ledger directly and documents the board-plane seams as out of its scope (their own suites pin them). The FIRST ACTION of any future real-binary test in `cmd/workspace-agentd`: do not assume the boot's singleton wiring exists in a test binary.

## 7. Verification (recorded as run, this session, first-hand)

1. The runtime trace (scratch): 2.5.1 pre-fix (the deciding evidence — §2), 2.4.5 pre-fix (the same flat family — the bump-vocabulary theory falsified), 2.5.1 post-fix (the fold renders mid-turn), 2.4.5 post-fix (identical), the reasoning probe (no reasoning events — no invented arms).
2. The Go pins' A/B (§4): 5/5 RED → 5/5 GREEN (translator + reference fold); the real-binary pin RED (0 states) → GREEN (8 states) over the pinned 2.5.1.
3. `go build ./pkg/agent/opencode/`, `go vet -tags=integration ./cmd/workspace-agentd/`, `go vet ./api/internal/services/contractstream/` clean; gofmt clean on the touched files.
4. The frontend: `fold.2469b.test.ts` 5/5; the full suite + `tsc --noEmit` (results in the PR record).
5. The scratch files (`api/internal/services/contractstream/zz_scratch_2469b_trace_test.go`, the stubrelay `ReasoningText` probe field) — deleted/reverted before the PR (never committed; the stubrelay extension is REVERTED — the probe served its purpose).

## 8. Review round 0 (the AI reviewer's verdict: request-changes @ 46048b5d, ledger-validated) — the three findings, answered

1. **robustness (ci.yml:827)** — the real-binary step ran unconditionally while its prerequisite is version-agnostic (`BinaryAvailable` only stats the path) and the pin's posture is 2.x-only: at a 1.x Dockerfile pin the step would have run and deterministically reddened, violating the job's own disarm contract. FIXED: `if: env.PIN_IS_2X == 'true'` (the LEG4/LEG5 pattern), with the disarm ruling in the step comment. The yaml re-verified parse-clean.
2. **test-integrity (the abiclient pin rode a mirror)** — `fold2469Visible` reimplemented the fold semantics instead of driving the REAL `abiclient.applyEvent` (the production fold the usagestream/canary/lane_tear consumers ride). FIXED: the pin rewritten as an INTERNAL-package test (`package abiclient`) driving `applyEvent` directly over the translated lifecycle — mid-stream accumulation, the authoritative ended repair, AND the no-self-heal drop (a keyed delta for an unannounced part still drops — the real fold's contract, now directly covered for the first time). Honest A/B re-run on the fresh pristine worktree: 6/7 RED (the no-self-heal pin is pre-green BY DESIGN — the real fold never self-healed on either side of the fix; the documented-guard class), 7/7 GREEN post-fix.
3. **test-integrity (the arm's degrade shapes unpinned)** — FIXED: `TestPin_2469_TextStreamDegradedShapesDropLoudly` — a missing `sessionID` → ok=false (drop, counted); a missing `assistantMessageID` → ok=false; a malformed Properties payload → the `(nil, true, err)` contract (err governs over ok — the authority's recover wall owns it). RED pre-fix (the old arm accepted a delta with only a MessageId — the unkeyed shape — so the missing-key cases passed where they must drop), GREEN post-fix.

The re-verified gates: the scoped pins 7/7 GREEN; ci.yml parse-clean; gofmt clean; the A/B count recorded (6 RED on pristine main).

## 8b. Review round 1 (the AI reviewer's verdict: approve @ 610902d49, ledger-validated, lane full)

All three round-0 findings verified fixed first-hand by the reviewer itself: the PIN_IS_2X disarm gate (ci.yml:831, the LEG4/LEG5 pattern, PIN_IS_2X latched by the same pin-detection step that arms LEG4/LEG5), the internal-package REAL-fold pin (abiclient.applyEvent's PART_DELTA arm's first direct coverage; `fold2469Visible` remains only as a view helper over SessionState), and the degrade-shape pins (the drop predicate + the (nil, true, err) contract). The reviewer reproduced the born-red A/B itself on a fresh pristine worktree at b3545795a: 6/7 RED (the no-self-heal pin pre-green by design, exactly as the worklog classifies) → 7/7 GREEN on this head; the scoped pins 7/7; the full pkg/abi/abiclient + pkg/agent/opencode suites green; vet/gofmt/build clean; ci.yml parse-clean. The ledger: resolves ci-827-realbinary-robustness, abiclient-fold-67-mirror-test-integrity, translate-abi-605-unhappy-test-integrity; "The PR is approved — the review lane owns the merge."

## 9. Bookkeeping

CHANGELOG [Unreleased]; docs/harness-behavior-contract.md (the B9 row + the pinned-failure-class section's iteration-2 trace + the pins column); CI (the origin-pin job's real-binary step); COORDINATE.md claim row; this worklog (NNNN sentinel — the renumber bot owns the number). PR Refs #2469; AI reviewer to APPROVED; never self-merge.
