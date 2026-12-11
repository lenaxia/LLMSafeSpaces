# Worklog: the message-integrity class guard — the regression suite for every bug where server-side code mutates user-visible message content

**Date:** 2026-12-11
**Story:** tsk-quiet-marrow-integrity (branch `tests/message-integrity`, worktree `/workspace/lls-fleet`)
**Status:** Reworked onto the post-#2278 base (v0.44.39) after the round-0 review — test-only diff against origin/main, six pins + the reflection guard + a 16/16 born-red matrix, PR #2280 (never self-merge).
**Round-0 review:** https://github.com/lenaxia/LLMSafeSpaces/pull/2280 (CHANGES_REQUESTED, four findings — all remediated by the rework; see §6).
**Round-1 re-review:** APPROVED on cdd806bc7 (all four round-0 findings verified fixed, 16/16 reproduced by the reviewer; one new docs-truth advisory — the pod-local base-failure claim — remediated in the follow-up docs commit; see §6.5).

## 0. The task, in one sentence

Not fixing one instance: building the structural guard that closes the ENTIRE class of bugs where a component mutates user-visible message content between "user sends it" and "consumer reads it" — #2257's keyed marker embedded in prompt text (broke the LLM prompt, the history render, and the frontend's optimistic matcher), the mid-turn-kill orphaned tool calls, the SSE replay reordering.

## 1. What changed between round 0 and this head (the rework)

The round-0 PR was authored against pre-#2278 main, where the marker WAS the persisted design: it pinned that design's serve boundary with a `ServedUserText` strip (persist byte-intact, serve clean) and moved the #2257 keyed oracle onto the raw session file. Mid-review, the parallel lane MERGED: #2278 (#2273, v0.44.39) removed the marker from every write — the delivery key rides the delivery's METADATA (the admitter's `messageID` field + the `DeliveryLedger` record), the prompt is the bare text, `verifyScan` compares bare-to-bare, and the #2257 pin was restructured by that lane onto the ledger oracle.

This head REBASES onto that world. The production half of round 0 (the strip, the raw-file oracle, the restructured #2257 pin, the flipped sessionfile pin) is OBSOLETE — #2278 landed the same class closure at the write boundary, which is strictly better (a mutation can only enter the class at a WRITE) — so the rework drops all of it and ships the SUITE ONLY: six pins + the reflection guard + the mutation matrix, over #2278's post-merge code. The diff against origin/main is test files + the matrix script + this worklog: zero production lines.

## 2. The ruling the suite pins (and the round-0 provenance decision)

**The only place the class can enter is a WRITE, so the write boundary carries nothing but the user's text, and every SERVE boundary is byte-exact in BOTH directions.**

The round-0 review's merge-gating finding (validated live) was that the serve-boundary strip is PROVENANCE-BLIND: `ServedUserText` ate a bare user message's own trailing marker-grammar line — a clean trailing `[lls-delivery-id: …]` is indistinguishable from plumbing, so the "guard" was itself the exact mutation class it guarded. The provenance decision, resolved by the rebase onto #2278 and pinned as a contract here:

- **Nothing may strip.** A user who ends their message with the marker grammar keeps it, byte-exact, on every surface (the corpus carries the trailing shape in BOTH the pi and the API arms — the round-0 corpus claimed that text and lacked it; it is present and red-locked now).
- **Nothing may add.** No surface may re-embed internal data into a served body (M16 pins the add direction).
- **Legacy transcripts render byte-as-persisted, marker included.** Pre-#2273 sessions carry the marker in their .jsonl forever; a serve-time strip cannot distinguish that row from a user's typed line (provenance died with the old design), so the platform renders the record it holds — the documented #2278 upgrade trade-off, pinned by the suite's legacy arm so the choice stays conscious. A future fix is a one-time migration at the STORE, never a strip at serve.

## 3. The suite (pkg/agent/pi/ + api/internal/)

| the test | the consumer it holds | the guard it pins (born-red via) |
|---|---|---|
| `TestPromptPurity` (pi: 3 admission modes × 14 gnarly texts; api/handlers arm) | the LLM — the prompt is the user's words | `cmdPrompt`/`cmdSteer`/`cmdFollowUp` pass-through (M3), `extractPromptText`'s byte-exact join (M11); the admitter's write is pinned one layer up by #2278's own `TestPiAdmissionTextSurfacesAreBare` (M14) |
| `TestMessageRoundTrip` (pi, 4 serve paths × bare corpus + the LEGACY arm) | the history renderer — body unchanged | the pure pass-through at `translateEntry` (M1 strip / M16 add); the legacy arm pins the as-persisted contract |
| `TestOptimisticMatch` (pi: transcript + event arms; api/outbox arm) | the optimistic renderer — identity = role\|text | the pass-through at `translateEntry` (M1/M16) AND at `endMessage` (M2 — client_events.go carries no `strings` import, so the matrix's strip mutant is written inline, no helper); `Service.Accept`'s body (M12) |
| `TestMetadataIsolation` (pi: reflection walk + the enumerated channels; api/outbox arm) | the transcript/dedup system — keys in metadata, never in text | the #2278 metadata channels: the ledger record's own fields (M15), `stripIdentityStampsJSON` (M4), the outbox field separation (M12) |
| `TestKilledTurnRendersClean` (pi: 3 arms) | response rendering after a mid-turn kill | the `rec.Err` terminal event (M5), the result-less tool stays pending (M6), `classifyTurnTail`'s interrupted verdict (M7) |
| `TestSSEReplayOrdering` (pi: cold + warm paths; eventbroker arm) | the history renderer after reconnect | `ringDelta`'s append-after (M9), `sinceLocked`'s publish-order (M8) |
| `TestMessageTextPositionGuard` (THE reflection guard) | every future field | the exact contract inventory (M13: an unclassified new field goes red) + the reflection-exhaustive behavioral walk + self-pinning teeth arms |

The corpus: LF/CRLF, trailing newline, NUL and control bytes, multi-byte/combining/RTL/ZWJ unicode, JSON-hostile punctuation, 64KB stress, the marker grammar quoted MID-text AND as the FINAL line (two trailing shapes — the exact text the round-0 strip ate). The fixture gained `killStream` (the child's mid-stream death) and the fed-back-tail session.

## 4. The mutation matrix (16/16 RED — the born-red proof)

`scripts/message_integrity_mutation_matrix.sh`, rewritten for the post-#2278 base. Two rows are the round-0 review's own finding weaponized: M1/M2 re-invent the serve-boundary strip (the exact false-positive shape the reviewer validated live) and go RED on the trailing-grammar corpus texts — the suite now catches the guard that was the bug. Two rows pin #2278's lane from this side (M10: pass 1, the keyed metadata scan, removed → #2278's `TestPiRedeliveryResolvesByDeliveryKeyMetadata` goes red `fp1 ≠ fp2`; M14: the admitter re-embeds the marker → `TestPiAdmissionTextSurfacesAreBare` goes red) — the composition the round-0 coordination section promised, now verified rather than projected. Every `go test` in the script carries `-timeout 300s` (the README's hard rule — the round-0 advisory).

## 5. Verification (this head, post-rebase onto origin/main @ 750686bd3)

- The suite: `./pkg/agent/pi ./api/internal/handlers ./api/internal/services/outbox ./api/internal/services/eventbroker` — green.
- The #2278/#2257 pins the matrix leans on: `./cmd/workspace-agentd -run 'TestPiAdmissionTextSurfacesAreBare|TestPiRedeliveryResolvesByDeliveryKeyMetadata|TestPiRedeliveryAfterAnsweredTurnNoOps'` — green (12.2s).
- The matrix: 16/16 RED, clean revert (the script refuses a dirty tree).
- Full `go test ./pkg/... ./api/...` — 84 packages green. Two packages (`api/internal/app`, `api/internal/services/metering`) fail in THIS pod's sandbox — a POD-LOCAL artifact, not a base property (corrected per the round-1 review's unreproducible-claim finding): the pod's shared test database is stamped at migration v65 by in-flight work in the operator's main checkout (ahead of origin/main — this tree's migrations top out at 000058, so the roll-down to a pristine base cannot find v65 and every testharness-using test fails at setup). The authoritative signals: CI's Test lanes on this head PASSED (both `-short` and the full race suite), and the reviewer's pristine-worktree check in a clean environment passes both packages. Same class as the charter's TestPiRefreshEnv* warning: do not chase pod-local state, trust CI.
- golangci-lint 0 issues on the touched trees; gofmt/vet clean; gitleaks clean (the CI gate flagged the legacy arm's `const legacyKey = "msg_…"` shape — the generic-api-key rule fires on the identifier-plus-entropy shape alone, the PR #1323 precedent; renamed to `legacyMarker`, no rule change, no allow-list entry: the diff stays test-only); the suite green under `-race`.
- cmd/workspace-agentd's known sandbox failures (the spawn-env family reading this pod's live PI_*/GH_TOKEN env, the two signal-timing tests) are pre-existing on clean origin/main — unchanged by this diff (which touches zero production files).

## 6. The round-0 findings, remediated

1. **serve-strip-false-positive** (robustness, merge-gating) — the provenance decision is MADE and pinned: the strip does not exist; nothing may strip or add at any serve boundary; the trailing-grammar corpus texts lock the verbatim contract in the pi suite AND both API arms; the legacy arm pins as-persisted rendering as the documented trade-off. The mutation matrix's M1/M2 prove a re-invented strip goes red (§4).
2. **integrity-corpus-trailing-hole** (test-integrity, merge-gating) — the trailing marker-grammar text is present in `integrityTexts` (both trailing shapes: `\n`-joined and the legacy `\n\n` write shape) and in `apiIntegrityTexts`/`handlerIntegrityTexts`; the claimed edge case is real and red-locked.
3. **sessionfile-stale-strip-comment** (docs-truth, advisory) — moot by construction: the rework drops every production-file change, so the stale comment (which contradicted the shipped ruling) no longer exists in the diff; the base's own `firstUserText` comment (#2278's) states the correct no-strip rule.
4. **mutation-matrix-timeout** (style, advisory) — every `go test` in the rewritten script carries `-timeout 300s`, and the matrix refuses to run on a dirty tree.
5. **base-failure-claim-unreproducible** (round-1 re-review, docs-truth, advisory) — the round-1 re-review could not reproduce the "two packages fail on clean origin/main" claim in a clean environment (both pass there; migrations top out at 000058 on the base). Corrected: the failures are THIS pod's shared test-database state (stamped at migration v65 by in-flight work in the operator's main checkout, ahead of origin/main — the roll-down to a pristine base cannot find v65), a pod-local artifact of exactly the class the charter warned about — not a base property; CI's Test lanes (both PASSED) are the authoritative signal. The worklog §5 and the PR body now say so.

## 7. Honest limits

- The LLM's prompt purity is pinned at the adapter seam (byte-for-byte pass-through) plus #2278's admitter pins; the class's remaining entry points are all pinned (M3/M14 are the two write shapes, both red).
- Legacy pre-#2273 transcripts render their marker forever (the pinned trade-off, §2); the remediation is a store migration, deliberately not attempted here.
- The known same-class residual, documented rather than silently skipped: `withDiskNotice`'s pressure-gated disk notice prepends a system warning to the prompt text (a deliberate, pressure-gated product surface — the same class, out of this task's scope, recorded for a conscious follow-up).
