# Worklog — #2470 board workers never register in the session index (the spawner mints the 3-word name)

Lane: #2470 fix lane (orchestrator manual dispatch) · worktree `/workspace/wt-2470` · branch `fix/2470-spawner-registers` off origin/main @ b3545795a · 2026-12-23

## 1. The charter

Issue #2470 (read in full first, per the dispatch): board workers show up under their raw opencode IDs because they never get registered in the platform's session index. Root cause rooted in the issue with file:line refs:

- The index is what mints the 3-word name — `EnsureSessionRegistered`, `api/internal/services/database/short_session_ids.go:88`.
- **`board_spawner.go` never calls it** (verified first-hand: `newBoardSpawner`'s closure did exactly activate → dispatch → origin mark → retain; no registration anywhere).
- The background cleanup only fixes ALREADY-indexed sessions — verified: `ReconcileSessionIndex` → `runSessionIndexReconciliation` lists `h.sessionIndex.ListByWorkspace(...)` (`proxy_session_index.go:309`) and `backfillShortIDs` (`:518`) walks those rows only; a session with NO index row is invisible to the sweep by construction.
- The accidental registration is timing-dependent — verified: `ContextUsedWithInternal` (`proxy_usagestream.go:421`) and `translateSessionIDToPhrase` call `sessionIndex.Register` only when frames flow; #2367's lane tears kill that accident path (the #2469 lane's own COORDINATE row corroborates from the delivery plane: "the #2470 registration-gap shape is LIVE on the owner's fleet").

The issue's fix spec, followed literally: (1) the spawner registers at the MINT, before the claim is recorded; (2) the background cleanup sweeps unregistered board-claimed sessions (the reconciler knows the claims); (3) born-red pins per #2416 covering the three named behaviors.

## 2. The fix

### 2a. Leg 1 — the mint-time registration (`api/internal/app/board_spawner.go`)

New narrow seam `spawnSessionRegistrar` (the `spawnOriginRecorder` #1966 convention: small interface, nil ⇒ skipped), satisfied structurally by `*sessionindex.Service` — its `Register` is the best-effort wrapper over `EnsureSessionRegistered` (the ONE DB write path that can create a short id, design 0066 §4.2; the spawner never mints its own row). `newBoardSpawner` gains the registrar parameter and calls it AT THE MINT: immediately after `resp.SessionID` is validated (after the model-refusal and A8-degrade arms — the FINAL session id is the one registered, never an abandoned pre-degrade mint), BEFORE the #1966 origin mark and BEFORE returning to the engine whose `spawnAfter` → `writeAssigneeStamp` records the claim. Best-effort (#1915 discipline): a "" return logs a warn naming the sweep as the convergence leg and the spawn still succeeds.

Wired in `app.go:2003` (`sessionIndexSvc` — constructed at app.go:300, in scope) and into `spawnOpts` (`board.WithSessionIndexRegistrar`) which feeds BOTH the Service and the Reconciler (`app.go:2296` — `NewReconciler(boardPool, engineCfg, spawnOpts...)`).

### 2b. Leg 2 — the reconciler's index-gap sweep (`pkg/board/session_index_sweep.go`, NEW)

`rcSessionIndexRepair`: selects DISTINCT (workspace, assignee_session) for LIVE claims (`claim_token IS NOT NULL`, assignee non-empty, workspace non-null) whose session resolves in NO live index row — the predicate is the phantom reap's own resolution shape (`phantom_reap.go:134-139`: `si.session_id = assignee OR lower(si.short_id) = lower(assignee)`, `deleted_at IS NULL`), so the sweep and the reap can never disagree about the same claim. Two deliberate jurisdiction guards:

- A claim whose session has a DELETED index row (any form match) is NOT repaired — the mint cannot un-delete (`ON CONFLICT DO NOTHING` never clears `deleted_at`); re-counting that permanent gap every sweep would be noise, and the reap owns that verdict.
- A PHRASE-shaped assignee (`shortid.IsShortIDForm`) is never minted for — `Register(phrase)` would create the #1817 phantom-row class (a session row keyed by the phrase itself); that identity's death is the #1850/#1816 machinery's business.

Registration rides `SessionIndexRegistrar` (new Option `WithSessionIndexRegistrar`; the api's `sessionindex.Service` satisfies it structurally). Budget `sessionIndexRepairBudget = 25` per pass (the `shortIDBackfillBudget` posture), idempotent by the seam's mint, best-effort per row. The phase sits AFTER the persona claims and BEFORE the phantom reap (`fpIndexPre = "index.pre"` failpoint added), so a repairable gap heals before the reap judges the claim a phantom — that ordering is exactly the issue's cascade-3/4 killer (the `generation_unhealthy` spam and the ghost claims were this state level-triggered per sweep). `SweepResult` gains `SessionIndexRepairs` (additive JSON — the health panel feed).

## 3. The pins (born-red per #2416, docs/testing/bug-to-pin-procedure.md)

### 3a. Unit tier — `api/internal/app/board_spawner_register_pin_test.go` (NEW, 6 tests)

- `TestBoardSpawner_RegistersSpawnedSessionAtTheMint` — the core pin: the spawn registers the minted session exactly once, with the returned id.
- `TestBoardSpawner_RegistrationPrecedesTheOriginMark` — ordering over ONE shared event log: registration lands before the origin mark (the issue's "the 3-word name exists before any surface reads it").
- `TestBoardSpawner_RegistrationFailureNeverFailsTheSpawn` — best-effort: "" from the registrar, the spawn still returns the session id, the origin mark still lands.
- `TestBoardSpawner_DegradedEpisodeRegistersTheFinalSession` — the A8 re-dispatch registers the FINAL session id, never the abandoned mint.
- `TestBoardSpawner_NoRegistrationWithoutASession` — the model refusal, the model-apply refusal (#1470: the envelope's PRESERVED session id never reaches the seam — the hoisted-register mutation reds exactly this subtest first-hand), the dispatch error, and the empty envelope register NOTHING (no phantom rows).
- `TestBoardSpawner_NilRegistrarStillSpawns` — the nil-seam tolerance.

### 3b. Real-PG tier — `pkg/board/session_index_sweep_integration_test.go` (NEW, `//go:build integration`, BoardSuite)

The suite's fakeSpawner deliberately does NOT register (the pre-fix production shape preserved — the pin watches the SWEEP do the repair, never does it itself); the pins renew the suite's 200ms lease before every sweep (a lapsed lease is RC1's reclaim, which would clear the claim under observation):

- `TestPin_IndexSweepRegistersUnindexedBoardClaims` — the gap repairs exactly once, the minted row is 3-word phrase-form, only the claimed session was minted for, the second sweep repairs zero (idempotent).
- `TestPin_RegisteredClaimResolvesToThreeWordName` — issue pin 1 + 2: pre-state the read edge renders the RAW id + `assignee_session_deprecated=true` (the born-red arm — the #2420 symptom shape, asserted as present pre-sweep, cleared post-sweep); post-sweep the claim renders the 3-word phrase with no flag, and the repaired row is listable from the index (the registry pull / Workers group shape).
- `TestPin_RegisteredClaimSurvivesThePhantomVerdict` — issue pin 3: with the gap repaired, 0 phantom reaps and the live claim survives (pre-fix this reaped); then the DELETED-row arm: no re-registration (no resurrection), and the reap verdicts the genuinely-dead claim — the jurisdiction split pinned both ways.

### 3c. Born-red evidence (first-hand)

- **Mutation A/B (the stillborn-lane discipline)**: with the registration call muted (`if false && registrar != nil` — the exact pre-fix shape) the four registration-asserting pins go RED first-hand (`TestBoardSpawner_RegistersSpawnedSessionAtTheMint`, `..._RegistrationPrecedesTheOriginMark`, `..._RegistrationFailureNeverFailsTheSpawn`, `..._DegradedEpisodeRegistersTheFinalSession` — verified in this worktree, output in the run log below); the two arm-pins that must not move (`NoRegistrationWithoutASession`, `NilRegistrarStillSpawns`) stay green. Reverted; all green post-fix.
- **Compile-red honesty for the seam-addition shape**: against the pre-fix tree the unit pins do not compile (the registrar parameter did not exist) — that is the seam-addition fix's honest pre-fix shape, recorded here rather than papered over.
- **The real-PG tier**: no PG server exists in this lane's sandbox (only the psql client; the postgres binaries/containers from other lanes' /tmp runs are stale and were not restarted) — the three integration pins ride the CI PG lane (their run filter gains `TestPin_IndexSweep|TestPin_RegisteredClaim`, the #2420 lane's filter-extension precedent, ci.yml). Pre-fix they are behaviorally RED by construction: the sweep phase did not exist, so the index row never lands and `SweepResult.SessionIndexRepairs` is absent. The companion instance's real-test evidence (the issue's 9-sessions-vs-indexed_rows:4 datum) stays the issue-side live corroboration; the CI leg is this lane's reproducible real-PG execution.

## 4. Verification (first-hand, this worktree)

- `go build ./api/... ./pkg/board/... ./cmd/...` — clean.
- `gofmt -l` on every touched Go file — clean (reconciler.go/rows.go were formatted once after the first edit).
- `go vet ./pkg/board/ ./api/internal/app/` — clean; `go vet -tags integration ./pkg/board/` — clean (the integration pins type-check with the tag).
- `go test ./api/internal/app/ -count=1` — the FULL package green (51.5s), including the 16 pre-existing `newBoardSpawner` call sites (updated for the 5-arg signature) and all pre-existing spawner families (runid/origin/model-refusal/a8-degrade/model).
- `go test ./pkg/board/ -count=1` — the full unit tier green (4.3s).
- Environment note: the sandbox's `/sandbox-cache` build cache turned read-only mid-run (filled); the build cache was relocated to `/tmp/opencode/gocache` and ~2G of stale /tmp test artifacts (dead testbin dirs, the stopped postgres instances — no processes running, verified) were freed to unblock the builds. No other lane's live state touched.

## 5. The ledger

- CHANGELOG.md — [Unreleased] Fixed entry (the cascade, both legs, the pins).
- CI — `.github/workflows/ci.yml`: the BoardSuite PG lane's run filter gains the two new pin families.
- COORDINATE.md — the claim row (files, status, never-self-merge).
- No migration (the sweep writes through the existing index schema; no new tables/columns).

## 6. Review round 0 (github-actions, verdict request-changes @ 208fd59f4) — both findings FIXED

- **Finding 1 (test-integrity, session_index_sweep.go:113)**: the phrase-form skip had no test. FIXED with two BoardSuite pins: `TestPin_PhraseFormRowlessClaimIsNeverMintedFor` (a claim whose assignee is the PHRASE form and rowless → repairs=0, the registrar never called with the phrase id, NO phrase-keyed row appears — the #1817 ghost-row class cannot materialize — and the reap verdicts the claim: a regression removing the guard reds BOTH assertions) and `TestPin_PhraseFormResolvedClaimIsNotAGap` (the durable-identity arm: a phrase-form assignee whose identity RESOLVES through the index is not a gap and survives the phantom verdict — the dual-form resolution pinned both ways). The integration tier's born-red rides CI (no PG in this sandbox): removing the guard makes the repair count tick and a phrase-keyed row appear, reding both assertions by construction.
- **Finding 2 (test-integrity, board_spawner_register_pin_test.go:203)**: the doc comment named the `model_apply_failed` arm without a subtest. FIXED: `model_apply_failed_preserves_session_never_registers` — the #1470 shape (the envelope reports the preserved session id; the refusal is the verdict) asserts the preserved id NEVER reaches the registration seam. Born-red A/B first-hand: with the register call HOISTED above the refusal checks (the reviewer's named uncaught scenario), exactly this subtest REDs; reverted, all green.

## 7. Posture

PR `fix/2470-spawner-registers` Refs #2470, handed to the AI reviewer (APPROVED required); **never self-merge** — the review lane owns the merge.
